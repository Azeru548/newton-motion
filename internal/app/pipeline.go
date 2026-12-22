package app

import (
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"newton/internal/analysis"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/media/ffmpeg"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// pipeline holds one ingest run's intermediate results. It is not safe for
// concurrent use and never escapes ImportReference.
type pipeline struct {
	svc        *Service
	ref        domain.Reference
	sourcePath string
	level      config.AnalysisLevel
	noSpeech   bool
	oldShotIDs []string

	jobID    string
	media    domain.MediaInfo
	dir      string
	proxy    string
	cuts     []domain.Cut
	shots    []domain.TimeRange
	rootID   string
	shotIDs  []string
	frames   [][]domain.Keyframe
	transcr  *domain.Transcript
	meanDB   float64
	peakDB   float64
	motion   []domain.MotionPayload
	energy   []domain.EnergyPayload
	palette  []domain.PalettePayload
	comp     []domain.CompositionPayload
	text     []domain.TextOverlayPayload
	scenes   []domain.SceneAnalysis
	stages   []StageStatus
	degraded bool
}

// stageOutcome is what one stage returns. A non-empty skipped value records the
// stage as skipped (with the reason) instead of succeeded, which is how an
// unconfigured ASR endpoint stays visible without failing ingestion.
type stageOutcome struct {
	data    any
	blobs   []sqlite.ArtifactBlob
	skipped string
}

func (p *pipeline) run(ctx context.Context) (ImportResult, error) {
	db, err := p.svc.DB(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	p.jobID = sqlite.IngestJobID(p.ref.ID)
	payload, _ := json.Marshal(map[string]any{"reference_id": p.ref.ID.String(), "level": p.level})
	if err := db.Jobs().UpsertJob(ctx, p.jobID, p.ref.ProjectID.String(), payload, sqlite.JobRunning); err != nil {
		return ImportResult{}, err
	}

	if err := os.MkdirAll(p.svc.paths.Cache, 0o755); err != nil {
		return ImportResult{}, domain.E(domain.CodeInternal, "create cache directory").WithCause(err)
	}
	dir, err := os.MkdirTemp(p.svc.paths.Cache, "ingest-")
	if err != nil {
		return ImportResult{}, domain.E(domain.CodeInternal, "create ingest workspace").WithCause(err)
	}
	p.dir = dir
	defer func() { _ = os.RemoveAll(dir) }()

	if err := p.stage(ctx, StageProbe, p.probe); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageProxy, p.makeProxy); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageCuts, p.detectCuts); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageSegments, p.persistSegments); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageKeyframes, p.extractKeyframes); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageMotion, p.measureMotion); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageVisual, p.measureVisual); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageAudio, p.measureAudio); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageSpeech, p.transcribe); err != nil {
		// Transcription is optional: a failing endpoint degrades the
		// reference and records the reason, it never fails ingestion.
		p.degraded = true
	}
	if err := p.stage(ctx, StageScenes, p.persistScenes); err != nil {
		return p.result(), err
	}
	if err := p.stage(ctx, StageIndex, p.indexScenes); err != nil {
		return p.result(), err
	}

	status := domain.ReferenceReady
	message := "analysis complete"
	if p.degraded {
		status = domain.ReferenceDegraded
		message = "analysis complete with a degraded optional stage"
	}
	if err := db.References().SetStatus(ctx, p.ref.ID, status); err != nil {
		return p.result(), err
	}
	p.ref.Status = status
	if err := db.Jobs().SetJobState(ctx, p.jobID, sqlite.JobSucceeded, message); err != nil {
		return p.result(), err
	}
	return p.result(), nil
}

// stage runs fn, records its outcome in stage_run and appends the CLI status.
// The checkpoint is written even on failure, so `ref show` can explain what
// went wrong and a later run can see what already succeeded.
func (p *pipeline) stage(ctx context.Context, name string, fn func(context.Context) (stageOutcome, error)) error {
	started := domain.Millis(p.svc.clock.Now().UnixMilli())
	outcome, runErr := fn(ctx)
	finished := domain.Millis(p.svc.clock.Now().UnixMilli())

	state := sqlite.StageSucceeded
	detail := ""
	if outcome.skipped != "" {
		state = sqlite.StageSkipped
		detail = outcome.skipped
	}
	if runErr != nil {
		state = sqlite.StageFailed
		detail = firstMessage(runErr)
	}
	status := StageStatus{
		Stage: name, State: state, Detail: detail,
		DurationMS: int64(finished - started),
	}
	p.stages = append(p.stages, status)

	artifact := sqlite.StageArtifact{Blobs: outcome.blobs, Error: detail}
	if outcome.data != nil {
		raw, err := json.Marshal(outcome.data)
		if err != nil {
			return domain.E(domain.CodeInternal, "encode %s artifact: %v", name, err).WithCause(err)
		}
		artifact.Data = raw
	}
	// Bookkeeping must survive the cancellation that stopped the stage: the
	// checkpoint is how a failed or interrupted run explains itself.
	book := context.WithoutCancel(ctx)
	db, err := p.svc.DB(book)
	if err != nil {
		return err
	}
	if err := db.Jobs().PutStage(book, sqlite.StageRun{
		JobID: p.jobID, Stage: name, CacheKey: p.cacheKey(name),
		State: state, Artifact: artifact,
		StartedAt: &started, FinishedAt: &finished,
	}); err != nil {
		return err
	}
	return runErr
}

func (p *pipeline) cacheKey(stage string) string {
	// The cache key names the inputs a stage is a function of. A re-analysis
	// of the same bytes with the same settings can therefore reuse a stage;
	// a different scdet threshold or proxy height invalidates it.
	switch stage {
	case StageCuts:
		return p.ref.SHA256 + ":scdet=" + strconv.Itoa(p.svc.cfg.Config.Analysis.ScdetThreshold)
	case StageProxy:
		return p.ref.SHA256 + ":proxy=" + strconv.Itoa(p.svc.cfg.Config.Analysis.ProxyHeight)
	default:
		return p.ref.SHA256
	}
}

func (p *pipeline) result() ImportResult {
	return ImportResult{
		Reference: p.ref,
		Segments:  len(p.shots),
		Keyframes: countKeyframes(p.frames),
		Stages:    p.stages,
		Degraded:  p.degraded,
	}
}

func (p *pipeline) probe(ctx context.Context) (stageOutcome, error) {
	prober, err := p.svc.proberAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	info, err := prober.Probe(ctx, p.sourcePath)
	if err != nil {
		return stageOutcome{}, err
	}
	if info.Duration <= 0 {
		return stageOutcome{}, domain.E(domain.CodeValidation,
			"the source reports a duration of %s", info.Duration).
			WithHint("a zero-length video cannot be analysed")
	}
	p.media = info
	p.ref.Media = info
	p.ref.Status = domain.ReferenceAnalyzing
	db, err := p.svc.DB(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	if err := db.References().UpdateMedia(ctx, p.ref); err != nil {
		return stageOutcome{}, err
	}
	return stageOutcome{data: info}, nil
}

func (p *pipeline) makeProxy(ctx context.Context) (stageOutcome, error) {
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	p.proxy = filepath.Join(p.dir, "proxy.mp4")
	opt := ffmpeg.ProxyOptions{
		Height: p.svc.cfg.Config.Analysis.ProxyHeight,
		Rate:   p.media.Rate,
		CRF:    23,
	}
	if err := media.Proxy(ctx, p.sourcePath, p.proxy, opt); err != nil {
		return stageOutcome{}, err
	}
	return stageOutcome{data: map[string]any{"height": opt.Height, "rate": p.media.Rate.String()}}, nil
}

func (p *pipeline) detectCuts(ctx context.Context) (stageOutcome, error) {
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	candidates, err := media.DetectCuts(ctx, p.proxy, p.svc.cfg.Config.Analysis.ScdetThreshold)
	if err != nil {
		return stageOutcome{}, err
	}
	p.cuts = analysis.ClassifyCuts(candidates)
	p.shots = analysis.Shots(p.cuts, p.media.Duration)
	if len(p.shots) == 0 {
		return stageOutcome{}, domain.E(domain.CodeInternal, "shot detection produced no shots")
	}
	return stageOutcome{data: map[string]any{"cuts": p.cuts, "shots": p.shots}}, nil
}

func (p *pipeline) persistSegments(ctx context.Context) (stageOutcome, error) {
	db, err := p.svc.DB(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	p.rootID = domain.SegmentID(p.ref.ID, domain.SegmentRoot, 0)
	segments := []domain.Segment{{
		ID: p.rootID, ReferenceID: p.ref.ID, Kind: domain.SegmentRoot, Ordinal: 0,
		Range: domain.TimeRange{Start: 0, End: p.media.Duration},
	}}
	p.shotIDs = make([]string, 0, len(p.shots))
	for i, shot := range p.shots {
		id := domain.SegmentID(p.ref.ID, domain.SegmentShot, i)
		p.shotIDs = append(p.shotIDs, id)
		segments = append(segments, domain.Segment{
			ID: id, ReferenceID: p.ref.ID, ParentID: p.rootID,
			Kind: domain.SegmentShot, Ordinal: i, Range: shot,
		})
	}
	if err := db.Segments().ReplaceForReference(ctx, p.ref.ID, segments); err != nil {
		return stageOutcome{}, err
	}
	return stageOutcome{data: map[string]any{"segments": len(segments)}}, nil
}

func (p *pipeline) extractKeyframes(ctx context.Context) (stageOutcome, error) {
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	p.frames = make([][]domain.Keyframe, len(p.shots))
	var blobs []sqlite.ArtifactBlob
	var all []domain.Keyframe
	for i, shot := range p.shots {
		for index, fraction := range []float64{0.1, 0.5, 0.9} {
			at := timeAt(shot, fraction)
			path := filepath.Join(p.dir, "shot-"+strconv.Itoa(i)+"-"+strconv.Itoa(index)+".jpg")
			if err := media.ExtractJPEG(ctx, p.proxy, at, 320, path); err != nil {
				return stageOutcome{}, err
			}
			width, height := jpegSize(path)
			ref, err := p.putFile(ctx, path)
			if err != nil {
				return stageOutcome{}, err
			}
			frame := domain.Keyframe{
				SegmentID: p.shotIDs[i], Index: index, Time: at,
				Blob: ref, SHA256: ref.Hex(), Bytes: ref.Size,
				Width: width, Height: height,
			}
			p.frames[i] = append(p.frames[i], frame)
			all = append(all, frame)
			blobs = append(blobs, sqlite.ArtifactBlob{SHA256: ref.Hex(), Bytes: ref.Size})
		}
	}
	return stageOutcome{data: all, blobs: blobs}, nil
}

func (p *pipeline) measureMotion(ctx context.Context) (stageOutcome, error) {
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	fps := analysisFPS(p.media)
	estimator := analysis.NewEstimator(160, 90)
	if err := media.StreamGray(ctx, p.proxy, ffmpeg.GrayOptions{Width: 160, Height: 90, FPS: fps}, estimator.Add); err != nil {
		return stageOutcome{}, err
	}
	series := estimator.Series()
	p.motion = make([]domain.MotionPayload, len(p.shots))
	p.energy = make([]domain.EnergyPayload, len(p.shots))
	for i, shot := range p.shots {
		p.motion[i], p.energy[i] = analysis.Summarize(analysis.FramesIn(series, fps, shot))
	}
	return stageOutcome{data: map[string]any{"frames": len(series), "fps": fps}}, nil
}

func (p *pipeline) measureVisual(ctx context.Context) (stageOutcome, error) {
	p.palette = make([]domain.PalettePayload, len(p.shots))
	p.comp = make([]domain.CompositionPayload, len(p.shots))
	p.text = make([]domain.TextOverlayPayload, len(p.shots))
	for i, frames := range p.frames {
		if len(frames) == 0 {
			return stageOutcome{}, domain.E(domain.CodeInternal, "shot %d has no keyframe", i)
		}
		middle := frames[len(frames)/2]
		img, err := p.decodeBlob(ctx, middle.Blob)
		if err != nil {
			return stageOutcome{}, err
		}
		palette, err := analysis.Palette(img, 6)
		if err != nil {
			return stageOutcome{}, err
		}
		comp, err := analysis.Composition(img)
		if err != nil {
			return stageOutcome{}, err
		}
		text, err := analysis.TextOverlays(img)
		if err != nil {
			return stageOutcome{}, err
		}
		p.palette[i], p.comp[i], p.text[i] = palette, comp, text
	}
	return stageOutcome{data: map[string]any{"shots": len(p.shots)}}, nil
}

func (p *pipeline) measureAudio(ctx context.Context) (stageOutcome, error) {
	if !p.media.HasAudio() {
		p.meanDB, p.peakDB = -100, -100
		return stageOutcome{data: domain.AudioPayload{SchemaVersion: 1, Silent: true}}, nil
	}
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	meanDB, peakDB, err := media.Loudness(ctx, p.sourcePath)
	if err != nil {
		return stageOutcome{}, err
	}
	p.meanDB, p.peakDB = meanDB, peakDB
	return stageOutcome{data: domain.AudioPayload{
		SchemaVersion: 1, MeanVolumeDB: round3(meanDB), PeakVolumeDB: round3(peakDB),
		Silent: meanDB < -50,
	}}, nil
}

func (p *pipeline) transcribe(ctx context.Context) (stageOutcome, error) {
	if p.noSpeech || p.level == config.LevelStructural {
		return stageOutcome{skipped: "speech analysis was disabled for this run"}, nil
	}
	if !p.media.HasAudio() {
		return stageOutcome{skipped: "the source has no audio stream"}, nil
	}
	transcriber, err := p.svc.newTranscriber()
	if err != nil {
		return stageOutcome{}, err
	}
	if transcriber == nil {
		return stageOutcome{skipped: "no ASR endpoint is configured ([asr] base_url is empty)"}, nil
	}
	media, err := p.svc.mediaAdapter()
	if err != nil {
		return stageOutcome{}, err
	}
	wav := filepath.Join(p.dir, "audio.wav")
	if err := media.ExtractWAV(ctx, p.sourcePath, wav); err != nil {
		return stageOutcome{}, err
	}
	file, err := os.Open(wav)
	if err != nil {
		return stageOutcome{}, domain.E(domain.CodeInternal, "open extracted audio").WithCause(err)
	}
	defer func() { _ = file.Close() }()
	transcript, err := transcriber.Transcribe(ctx, file, "audio.wav", ports.TranscribeOptions{})
	if err != nil {
		return stageOutcome{}, err
	}
	p.transcr = &transcript
	payload := domain.TranscriptPayload{
		SchemaVersion: 1, Text: transcript.Text, Language: transcript.Language,
		Model: transcript.Model, Segments: transcript.Segments,
	}
	return stageOutcome{data: payload}, nil
}

func (p *pipeline) persistScenes(ctx context.Context) (stageOutcome, error) {
	db, err := p.svc.DB(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	now := domain.Millis(p.svc.clock.Now().UnixMilli())
	p.scenes = make([]domain.SceneAnalysis, len(p.shots))
	var observations []domain.Observation
	for i, shot := range p.shots {
		cutIn := cutAt(p.cuts, shot.Start)
		scene := analysis.BuildScene(analysis.SceneInput{
			ReferenceID:   p.ref.ID.String(),
			Ordinal:       i,
			Range:         shot,
			Composition:   p.comp[i],
			Palette:       p.palette[i],
			Motion:        p.motion[i],
			Energy:        p.energy[i],
			TransitionIn:  analysis.TransitionFor(cutIn),
			TransitionOut: analysis.TransitionFor(cutAt(p.cuts, shot.End)),
			Text:          p.text[i],
			Audio:         analysis.AudioSummary(shot, p.meanDB, p.peakDB, p.transcr),
		})
		scene.SegmentID = p.shotIDs[i]
		p.scenes[i] = scene

		add := func(kind domain.ObservationKind, extractor string, confidence float64, payload any) error {
			obs, err := makeObservation(p.shotIDs[i], kind, extractor, "1", confidence, payload, now)
			if err != nil {
				return err
			}
			observations = append(observations, obs)
			return nil
		}
		if err := add(domain.ObservationCamera, "motion", p.motion[i].Confidence, p.motion[i]); err != nil {
			return stageOutcome{}, err
		}
		if err := add(domain.ObservationEnergy, "motion", 0.8, p.energy[i]); err != nil {
			return stageOutcome{}, err
		}
		if err := add(domain.ObservationPalette, "palette", 0.9, p.palette[i]); err != nil {
			return stageOutcome{}, err
		}
		if err := add(domain.ObservationText, "text", 0.6, p.text[i]); err != nil {
			return stageOutcome{}, err
		}
		if err := add(domain.ObservationComposition, "scene", scene.Confidence, scene); err != nil {
			return stageOutcome{}, err
		}
		if cutIn != nil {
			payload := domain.CutPayload{
				SchemaVersion: 1, Time: cutIn.Time, Score: cutIn.Score, Kind: cutIn.Kind,
				FromOrdinal: i - 1, ToOrdinal: i,
			}
			if err := add(domain.ObservationCut, "cut", 0.7, payload); err != nil {
				return stageOutcome{}, err
			}
		}
	}
	if p.transcr != nil {
		payload := domain.TranscriptPayload{
			SchemaVersion: 1, Text: p.transcr.Text, Language: p.transcr.Language,
			Model: p.transcr.Model, Segments: p.transcr.Segments,
		}
		obs, err := makeObservation(p.rootID, domain.ObservationTranscript, "asr", p.transcr.Model, 0.9, payload, now)
		if err != nil {
			return stageOutcome{}, err
		}
		observations = append(observations, obs)
	}
	if err := db.Observations().Upsert(ctx, observations); err != nil {
		return stageOutcome{}, err
	}
	return stageOutcome{data: p.scenes}, nil
}

func (p *pipeline) indexScenes(ctx context.Context) (stageOutcome, error) {
	if len(p.scenes) == 0 {
		return stageOutcome{skipped: "there are no scenes to index"}, nil
	}
	db, err := p.svc.DB(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	index, embedder, err := p.svc.vectorIndex(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	searchIndex, err := p.svc.ftsIndex(ctx)
	if err != nil {
		return stageOutcome{}, err
	}
	// Embeddings and search documents are derived indexes with no foreign key
	// to segment, so stale rows from a previous, longer shot list are removed
	// explicitly.
	if len(p.oldShotIDs) > 0 {
		if err := db.Embeddings().DeleteForOwners(ctx, embedder.Identity(), ports.OwnerSegment, p.oldShotIDs); err != nil {
			return stageOutcome{}, err
		}
		if err := searchIndex.Delete(ctx, ports.OwnerSegment, p.oldShotIDs); err != nil {
			return stageOutcome{}, err
		}
	}
	texts := make([]string, len(p.scenes))
	for i, scene := range p.scenes {
		texts[i] = sceneEmbeddingText(scene)
	}
	vectors, err := embedder.Embed(ctx, texts)
	if err != nil {
		return stageOutcome{}, err
	}
	items := make([]ports.VectorItem, len(vectors))
	for i, vector := range vectors {
		items[i] = ports.VectorItem{
			OwnerKind: ports.OwnerSegment, OwnerID: p.shotIDs[i], Vector: vector,
		}
	}
	if err := index.Upsert(ctx, items); err != nil {
		return stageOutcome{}, err
	}
	if err := searchIndex.Upsert(ctx, sceneSearchDocs(p.shotIDs, p.scenes)); err != nil {
		return stageOutcome{}, err
	}
	return stageOutcome{data: map[string]any{"rows": len(items), "model": embedder.Identity().Model}}, nil
}

// repairIndex rebuilds embeddings from stored scene observations. It needs no
// media tooling, so it works on a library whose source has moved.
func (s *Service) repairIndex(ctx context.Context, ref domain.Reference) (ImportResult, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	segments, err := db.Segments().ListForReference(ctx, ref.ID)
	if err != nil {
		return ImportResult{}, err
	}
	shotIDs := make(map[string]bool)
	for _, seg := range segments {
		if seg.Kind == domain.SegmentShot {
			shotIDs[seg.ID] = true
		}
	}
	observations, err := db.Observations().ListForReference(ctx, ref.ID)
	if err != nil {
		return ImportResult{}, err
	}
	var scenes []domain.SceneAnalysis
	for _, obs := range observations {
		if obs.Kind != domain.ObservationComposition || !shotIDs[obs.SegmentID] {
			continue
		}
		var scene domain.SceneAnalysis
		if err := json.Unmarshal(obs.Payload, &scene); err != nil {
			return ImportResult{}, domain.E(domain.CodeInternal, "decode scene %s: %v", obs.SegmentID, err).WithCause(err)
		}
		if scene.SegmentID == "" {
			scene.SegmentID = obs.SegmentID
		}
		scenes = append(scenes, scene)
	}
	if len(scenes) == 0 {
		return ImportResult{}, domain.E(domain.CodeValidation,
			"reference %s has no analysed scenes to index", ref.ID).
			WithHint("run newton analyze %s to analyse it first", ref.ID)
	}
	index, embedder, err := s.vectorIndex(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	searchIndex, err := s.ftsIndex(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	texts := make([]string, len(scenes))
	for i, scene := range scenes {
		texts[i] = sceneEmbeddingText(scene)
	}
	vectors, err := embedder.Embed(ctx, texts)
	if err != nil {
		return ImportResult{}, err
	}
	items := make([]ports.VectorItem, len(vectors))
	for i, vector := range vectors {
		items[i] = ports.VectorItem{OwnerKind: ports.OwnerSegment, OwnerID: scenes[i].SegmentID, Vector: vector}
	}
	if err := index.Upsert(ctx, items); err != nil {
		return ImportResult{}, err
	}
	ids := make([]string, len(scenes))
	for i, scene := range scenes {
		ids[i] = scene.SegmentID
	}
	if err := searchIndex.Upsert(ctx, sceneSearchDocs(ids, scenes)); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Reference: ref, Segments: len(scenes), Stages: s.referenceStages(ctx, ref.ID)}, nil
}

// repairSpeech re-runs only transcription and folds the result into the stored
// scenes. It is the recovery path for a reference ingested without an ASR
// endpoint.
func (s *Service) repairSpeech(ctx context.Context, ref domain.Reference, opts AnalyzeOptions) (ImportResult, error) {
	if strings.TrimSpace(ref.SourceURI) == "" {
		return ImportResult{}, domain.E(domain.CodeValidation,
			"reference %s has no recorded source path", ref.ID)
	}
	path, err := resolveSourcePath(ref.SourceURI)
	if err != nil {
		return ImportResult{}, err
	}
	if !ref.Media.HasAudio() {
		return ImportResult{}, domain.E(domain.CodeValidation,
			"reference %s has no audio stream", ref.ID)
	}
	transcriber, err := s.newTranscriber()
	if err != nil {
		return ImportResult{}, err
	}
	if transcriber == nil {
		return ImportResult{}, domain.E(domain.CodeConfig, "no ASR endpoint is configured").
			WithHint("set [asr] base_url and model in config.toml")
	}
	media, err := s.mediaAdapter()
	if err != nil {
		return ImportResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	dir, err := os.MkdirTemp(s.paths.Cache, "speech-")
	if err != nil {
		return ImportResult{}, domain.E(domain.CodeInternal, "create speech workspace").WithCause(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	wav := filepath.Join(dir, "audio.wav")
	if err := media.ExtractWAV(ctx, path, wav); err != nil {
		return ImportResult{}, err
	}
	file, err := os.Open(wav)
	if err != nil {
		return ImportResult{}, domain.E(domain.CodeInternal, "open extracted audio").WithCause(err)
	}
	defer func() { _ = file.Close() }()
	transcript, err := transcriber.Transcribe(ctx, file, "audio.wav", ports.TranscribeOptions{})
	if err != nil {
		return ImportResult{}, err
	}

	segments, err := db.Segments().ListForReference(ctx, ref.ID)
	if err != nil {
		return ImportResult{}, err
	}
	observations, err := db.Observations().ListForReference(ctx, ref.ID)
	if err != nil {
		return ImportResult{}, err
	}
	now := domain.Millis(s.clock.Now().UnixMilli())
	var updates []domain.Observation
	for _, obs := range observations {
		if obs.Kind != domain.ObservationComposition {
			continue
		}
		var scene domain.SceneAnalysis
		if err := json.Unmarshal(obs.Payload, &scene); err != nil {
			return ImportResult{}, domain.E(domain.CodeInternal, "decode scene %s: %v", obs.SegmentID, err).WithCause(err)
		}
		var shot domain.TimeRange
		for _, seg := range segments {
			if seg.ID == obs.SegmentID {
				shot = seg.Range
				break
			}
		}
		if shot.Duration() <= 0 {
			continue
		}
		scene.Audio = analysis.AudioSummary(shot, scene.Audio.MeanVolumeDB, scene.Audio.PeakVolumeDB, &transcript)
		scene.Tags = scene.DeriveTags()
		update, err := makeObservation(obs.SegmentID, domain.ObservationComposition, "scene", "1", scene.Confidence, scene, now)
		if err != nil {
			return ImportResult{}, err
		}
		updates = append(updates, update)
	}
	rootID := domain.SegmentID(ref.ID, domain.SegmentRoot, 0)
	payload := domain.TranscriptPayload{
		SchemaVersion: 1, Text: transcript.Text, Language: transcript.Language,
		Model: transcript.Model, Segments: transcript.Segments,
	}
	update, err := makeObservation(rootID, domain.ObservationTranscript, "asr", transcript.Model, 0.9, payload, now)
	if err != nil {
		return ImportResult{}, err
	}
	updates = append(updates, update)
	if err := db.Observations().Upsert(ctx, updates); err != nil {
		return ImportResult{}, err
	}
	if err := db.References().SetStatus(ctx, ref.ID, domain.ReferenceReady); err != nil {
		return ImportResult{}, err
	}
	ref.Status = domain.ReferenceReady
	shots := 0
	for _, seg := range segments {
		if seg.Kind == domain.SegmentShot {
			shots++
		}
	}
	return ImportResult{Reference: ref, Segments: shots, Stages: s.referenceStages(ctx, ref.ID)}, nil
}

func (p *pipeline) putFile(ctx context.Context, path string) (domain.BlobRef, error) {
	file, err := os.Open(path)
	if err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "open %s", path).WithCause(err)
	}
	defer func() { _ = file.Close() }()
	return p.svc.blobs.Put(ctx, file)
}

func (p *pipeline) decodeBlob(ctx context.Context, ref domain.BlobRef) (image.Image, error) {
	reader, err := p.svc.blobs.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	img, _, err := image.Decode(reader)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "decode keyframe %s: %v", ref.Hex(), err).WithCause(err)
	}
	return img, nil
}

func makeObservation(segmentID string, kind domain.ObservationKind, extractor, version string,
	confidence float64, payload any, now domain.Millis) (domain.Observation, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return domain.Observation{}, domain.E(domain.CodeInternal,
			"encode %s observation: %v", kind, err).WithCause(err)
	}
	return domain.Observation{
		SegmentID: segmentID, Kind: kind, SchemaVersion: 1, Payload: raw,
		Confidence: confidence, Extractor: extractor, ExtractorVersion: version,
		CreatedAt: now,
	}, nil
}

// timeAt returns a source time at a fraction of a shot, kept strictly inside
// the half-open range.
func timeAt(r domain.TimeRange, fraction float64) domain.Millis {
	duration := r.Duration()
	at := r.Start + domain.Millis(float64(duration)*fraction)
	if at >= r.End {
		at = r.End - 1
	}
	if at < r.Start {
		at = r.Start
	}
	return at
}

func jpegSize(path string) (int, int) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer func() { _ = file.Close() }()
	cfg, _, err := image.DecodeConfig(file)
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func analysisFPS(m domain.MediaInfo) float64 {
	if m.Rate.Num <= 0 || m.Rate.Den <= 0 {
		return 8
	}
	fps := float64(m.Rate.Num) / float64(m.Rate.Den)
	if fps > 8 {
		fps = 8
	}
	if fps < 1 {
		fps = 1
	}
	return fps
}

func cutAt(cuts []domain.Cut, at domain.Millis) *domain.Cut {
	for i := range cuts {
		if cuts[i].Time == at {
			return &cuts[i]
		}
	}
	return nil
}

func countKeyframes(frames [][]domain.Keyframe) int {
	total := 0
	for _, shot := range frames {
		total += len(shot)
	}
	return total
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
