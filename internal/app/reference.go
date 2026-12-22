package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"newton/internal/asr/openaicompat"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/media/ffmpeg"
	"newton/internal/media/ffprobe"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// MediaOps is the media surface ingestion needs. *ffmpeg.Runner implements it;
// declaring it here keeps the pipeline testable without a real FFmpeg binary,
// and keeps app from depending on anything the runner does not expose.
type MediaOps interface {
	Proxy(ctx context.Context, src, out string, opt ffmpeg.ProxyOptions) error
	DetectCuts(ctx context.Context, video string, threshold int) ([]domain.Cut, error)
	ExtractJPEG(ctx context.Context, video string, at domain.Millis, width int, out string) error
	ExtractPNG(ctx context.Context, video string, at domain.Millis, width int, out string) error
	StreamGray(ctx context.Context, video string, opt ffmpeg.GrayOptions, fn func(frame []byte) error) error
	ExtractWAV(ctx context.Context, video, out string) error
	Loudness(ctx context.Context, video string) (meanDB, peakDB float64, err error)
}

// ImportRequest is the validated input of `newton ref add`.
type ImportRequest struct {
	// Path is the local source file.
	Path string
	// ProjectRef is --project or the project file's id; ingestion needs a
	// project because rights and search are project-scoped.
	ProjectRef string
	Rights     domain.Rights
	// Reanalyze re-runs the pipeline for an already-registered source. Without
	// it, adding the same bytes is a no-op that returns the existing row,
	// which is what makes ingestion idempotent.
	Reanalyze bool
	// Level overrides analysis.level for this reference.
	Level config.AnalysisLevel
	// NoSpeech skips the optional transcription stage even when ASR is
	// configured.
	NoSpeech bool
}

// AnalyzeOptions selects a targeted repair or a full re-analysis.
type AnalyzeOptions struct {
	// Stage is "" for the full pipeline, or one of StageSpeech / StageIndex.
	Stage    string
	Level    config.AnalysisLevel
	NoSpeech bool
}

// Stage names, in pipeline order. They are the keys written to stage_run and
// the values `analyze --stage` accepts.
const (
	StageProbe     = "probe"
	StageProxy     = "proxy"
	StageCuts      = "cuts"
	StageSegments  = "segments"
	StageKeyframes = "keyframes"
	StageMotion    = "motion"
	StageVisual    = "visual"
	StageAudio     = "audio"
	StageSpeech    = "speech"
	StageScenes    = "scenes"
	StageIndex     = "index"
)

// StageOrder is the reporting order of a normal ingest.
var StageOrder = []string{
	StageProbe, StageProxy, StageCuts, StageSegments, StageKeyframes,
	StageMotion, StageVisual, StageAudio, StageSpeech, StageScenes, StageIndex,
}

// StageStatus is one stage's outcome, in pipeline order.
type StageStatus struct {
	Stage      string `json:"stage"`
	State      string `json:"state"`
	Detail     string `json:"detail,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Cached     bool   `json:"cached,omitempty"`
}

// ImportResult is what `ref add` and `analyze` return.
type ImportResult struct {
	Reference domain.Reference `json:"reference"`
	Created   bool             `json:"created"`
	Segments  int              `json:"segments"`
	Keyframes int              `json:"keyframes"`
	Stages    []StageStatus    `json:"stages"`
	Degraded  bool             `json:"degraded"`
}

// ReferenceDetail is the full read model of one reference.
type ReferenceDetail struct {
	Reference  domain.Reference          `json:"reference"`
	Segments   []domain.Segment          `json:"segments"`
	Scenes     []domain.SceneAnalysis    `json:"scenes"`
	Transcript *domain.TranscriptPayload `json:"transcript,omitempty"`
	Stages     []StageStatus             `json:"stages"`
	Keyframes  []domain.Keyframe         `json:"keyframes"`
}

// ImportReference registers a source file, probes it and runs the analysis
// pipeline. The order is a decision (§7.2): the bytes are hashed and stored
// before anything is written, the reference row is created before analysis so a
// crash leaves a resumable row rather than an orphaned blob, and the status
// moves through real states instead of a string convention.
func (s *Service) ImportReference(ctx context.Context, req ImportRequest) (ImportResult, error) {
	if err := ctx.Err(); err != nil {
		return ImportResult{}, domain.E(domain.CodeCanceled, "import: context done").WithCause(err)
	}
	path, err := resolveSourcePath(req.Path)
	if err != nil {
		return ImportResult{}, err
	}
	projectRef := strings.TrimSpace(req.ProjectRef)
	if projectRef == "" {
		projectRef = s.cfg.Config.Project.ID
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return ImportResult{}, err
	}
	rights := req.Rights
	if strings.TrimSpace(rights.License) == "" {
		rights.License = "unspecified"
	}
	if err := rights.Validate(); err != nil {
		return ImportResult{}, err
	}
	level, err := levelOrDefault(req.Level, s.cfg.Config.Analysis.Level)
	if err != nil {
		return ImportResult{}, err
	}

	file, err := os.Open(path)
	if err != nil {
		return ImportResult{}, domain.E(domain.CodeValidation, "cannot read %s", path).
			WithDetail("%v", err).
			WithCause(err)
	}
	blob, putErr := s.blobs.Put(ctx, file)
	closeErr := file.Close()
	if putErr != nil {
		return ImportResult{}, putErr
	}
	if closeErr != nil {
		return ImportResult{}, domain.E(domain.CodeInternal, "close %s", path).WithCause(closeErr)
	}

	db, err := s.DB(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	existing, found, err := db.References().GetBySHA(ctx, project.ID, blob.Hex())
	if err != nil {
		return ImportResult{}, err
	}
	// Only a completed pass is idempotent. A row left registered, analyzing
	// or failed by an interrupted run must be retried, not mistaken for a
	// finished import that happens to have no analysis.
	completed := existing.Status == domain.ReferenceReady || existing.Status == domain.ReferenceDegraded
	if found && completed && !req.Reanalyze {
		shots, err := s.shotSegmentIDs(ctx, existing.ID)
		if err != nil {
			return ImportResult{}, err
		}
		return ImportResult{
			Reference: existing,
			Created:   false,
			Segments:  len(shots),
			Keyframes: s.referenceKeyframeCount(ctx, existing.ID),
			Stages:    s.referenceStages(ctx, existing.ID),
			Degraded:  existing.Status == domain.ReferenceDegraded,
		}, nil
	}

	ref := domain.Reference{
		ID:        domain.NewReferenceID(),
		ProjectID: project.ID,
		Kind:      domain.ReferenceVideo,
		SourceURI: path,
		SHA256:    blob.Hex(),
		Bytes:     blob.Size,
		Status:    domain.ReferenceRegistered,
		Rights:    rights,
		CreatedAt: domain.Millis(s.clock.Now().UnixMilli()),
	}
	var oldShotIDs []string
	if found {
		// Re-analysis keeps the identity: segments, embeddings and citations
		// must not change because a user asked for a better pass.
		ref = existing
		ref.SourceURI = path
		oldShotIDs, err = s.shotSegmentIDs(ctx, ref.ID)
		if err != nil {
			return ImportResult{}, err
		}
		if err := db.References().SetStatus(ctx, ref.ID, domain.ReferenceAnalyzing); err != nil {
			return ImportResult{}, err
		}
	} else {
		if err := db.References().Create(ctx, ref); err != nil {
			return ImportResult{}, err
		}
	}

	p := &pipeline{
		svc:        s,
		ref:        ref,
		sourcePath: path,
		level:      level,
		noSpeech:   req.NoSpeech,
		oldShotIDs: oldShotIDs,
	}
	result, err := p.run(ctx)
	if err != nil {
		_ = db.References().SetStatus(context.WithoutCancel(ctx), ref.ID, domain.ReferenceFailed)
		_ = db.Jobs().SetJobState(context.WithoutCancel(ctx), p.jobID, "failed", firstMessage(err))
		return ImportResult{}, err
	}
	result.Created = !found
	return result, nil
}

// AnalyzeReference re-runs one stage of an existing reference (`analyze
// --stage`) or the full pipeline when no stage is given.
func (s *Service) AnalyzeReference(ctx context.Context, id string, opts AnalyzeOptions) (ImportResult, error) {
	// Validate the stage before touching the library: an unknown stage is a
	// usage mistake regardless of whether the reference exists.
	switch opts.Stage {
	case "", StageIndex, StageSpeech:
	default:
		return ImportResult{}, domain.E(domain.CodeValidation, "unknown stage %q", opts.Stage).
			WithHint("repairable stages are %q and %q", StageSpeech, StageIndex)
	}
	refID, err := parseReferenceID(id)
	if err != nil {
		return ImportResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	ref, err := db.References().Get(ctx, refID)
	if err != nil {
		return ImportResult{}, err
	}
	switch opts.Stage {
	case StageIndex:
		return s.repairIndex(ctx, ref)
	case StageSpeech:
		return s.repairSpeech(ctx, ref, opts)
	case "":
		return s.ImportReference(ctx, ImportRequest{
			Path: ref.SourceURI, ProjectRef: ref.ProjectID.String(),
			Rights: ref.Rights, Reanalyze: true,
			Level: opts.Level, NoSpeech: opts.NoSpeech,
		})
	}
	return ImportResult{}, domain.E(domain.CodeInternal, "unreachable stage %q", opts.Stage)
}

// ListReferences returns a project's references, oldest first.
func (s *Service) ListReferences(ctx context.Context, projectRef string) ([]domain.Reference, error) {
	if strings.TrimSpace(projectRef) == "" {
		projectRef = s.cfg.Config.Project.ID
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.References().List(ctx, project.ID)
}

// GetReference loads one reference with its segments, scene analyses, stage
// checkpoints and keyframes. It is a read: it never re-runs analysis.
func (s *Service) GetReference(ctx context.Context, id string) (ReferenceDetail, error) {
	refID, err := parseReferenceID(id)
	if err != nil {
		return ReferenceDetail{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return ReferenceDetail{}, err
	}
	ref, err := db.References().Get(ctx, refID)
	if err != nil {
		return ReferenceDetail{}, err
	}
	segments, err := db.Segments().ListForReference(ctx, refID)
	if err != nil {
		return ReferenceDetail{}, err
	}
	observations, err := db.Observations().ListForReference(ctx, refID)
	if err != nil {
		return ReferenceDetail{}, err
	}
	detail := ReferenceDetail{Reference: ref, Segments: segments}
	for _, obs := range observations {
		switch obs.Kind {
		case domain.ObservationComposition:
			var scene domain.SceneAnalysis
			if err := json.Unmarshal(obs.Payload, &scene); err != nil {
				return ReferenceDetail{}, domain.E(domain.CodeInternal,
					"decode scene for segment %s: %v", obs.SegmentID, err).WithCause(err)
			}
			if scene.SegmentID == "" {
				scene.SegmentID = obs.SegmentID
			}
			detail.Scenes = append(detail.Scenes, scene)
		case domain.ObservationTranscript:
			var transcript domain.TranscriptPayload
			if err := json.Unmarshal(obs.Payload, &transcript); err != nil {
				return ReferenceDetail{}, domain.E(domain.CodeInternal,
					"decode transcript for %s: %v", obs.SegmentID, err).WithCause(err)
			}
			detail.Transcript = &transcript
		}
	}
	sort.SliceStable(detail.Scenes, func(i, j int) bool {
		return detail.Scenes[i].Range.Start < detail.Scenes[j].Range.Start
	})
	runs, err := db.Jobs().Stages(ctx, sqliteIngestJobID(refID))
	if err != nil {
		return ReferenceDetail{}, err
	}
	detail.Stages = stageStatuses(runs)
	detail.Keyframes = keyframesFromRuns(runs)
	return detail, nil
}

// DeleteReference removes a reference and everything derived from it. The
// artifacts stay in the blob store until GC, because their liveness is derived
// from the rows that just disappeared (decision A6).
func (s *Service) DeleteReference(ctx context.Context, id string) error {
	refID, err := parseReferenceID(id)
	if err != nil {
		return err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	// The row delete cascades to segments and observations. Embeddings have no
	// foreign key (they are a derived index), so they are removed explicitly.
	shotIDs, err := s.shotSegmentIDs(ctx, refID)
	if err != nil {
		return err
	}
	identity := s.embedderIdentity()
	if err := db.Embeddings().DeleteForOwners(ctx, identity, ports.OwnerSegment, shotIDs); err != nil {
		return err
	}
	if searchIndex, err := s.ftsIndex(ctx); err == nil {
		if err := searchIndex.Delete(ctx, ports.OwnerSegment, shotIDs); err != nil {
			return err
		}
	}
	return db.References().Delete(ctx, refID)
}

func resolveSourcePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", domain.E(domain.CodeValidation, "no source path given").
			WithHint("pass a video file, e.g. newton ref add clip.mp4")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", domain.E(domain.CodeValidation, "cannot resolve %q", raw).WithCause(err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", domain.E(domain.CodeValidation, "%s does not exist", raw)
		}
		return "", domain.E(domain.CodeValidation, "cannot inspect %s", raw).WithCause(err)
	}
	if info.IsDir() {
		return "", domain.E(domain.CodeValidation, "%s is a directory", raw).
			WithHint("pass a video file; directory import is not part of Phase 1")
	}
	if info.Size() == 0 {
		return "", domain.E(domain.CodeValidation, "%s is empty", raw)
	}
	return abs, nil
}

func parseReferenceID(raw string) (domain.ReferenceID, error) {
	id, err := domain.ParseReferenceID(strings.TrimSpace(raw))
	if err != nil {
		return "", domain.E(domain.CodeValidation, "invalid reference id %q", raw).
			WithDetail("%s", firstMessage(err)).
			WithHint("reference ids look like ref_<26 uppercase Crockford characters>")
	}
	return id, nil
}

func levelOrDefault(level, fallback config.AnalysisLevel) (config.AnalysisLevel, error) {
	if level == "" {
		level = fallback
	}
	switch level {
	case config.LevelStructural, config.LevelStandard, config.LevelDeep:
		return level, nil
	default:
		return "", domain.E(domain.CodeValidation, "unknown analysis level %q", level).
			WithHint("levels are %q, %q or %q", config.LevelStructural, config.LevelStandard, config.LevelDeep)
	}
}

// proberAdapter resolves FFprobe on first use.
func (s *Service) proberAdapter() (ports.Prober, error) {
	if s.prober != nil {
		return s.prober, nil
	}
	prober, err := ffprobe.New("")
	if err != nil {
		return nil, err
	}
	s.prober = prober
	return prober, nil
}

// mediaAdapter resolves FFmpeg on first use.
func (s *Service) mediaAdapter() (MediaOps, error) {
	if s.media != nil {
		return s.media, nil
	}
	runner, err := ffmpeg.New("")
	if err != nil {
		return nil, err
	}
	s.media = runner
	return runner, nil
}

// newTranscriber returns nil when ASR is not configured; the speech stage then
// reports `skipped` instead of degrading the reference with a fabricated error.
func (s *Service) newTranscriber() (ports.Transcriber, error) {
	cfg := s.cfg.Config.ASR
	if !cfg.Enabled() {
		return nil, nil
	}
	key := ""
	if cfg.APIKeyEnv != "" {
		key = os.Getenv(cfg.APIKeyEnv)
	}
	client, err := openaicompat.New(openaicompat.Options{
		BaseURL:  cfg.BaseURL,
		Model:    cfg.Model,
		APIKey:   key,
		Language: cfg.Language,
		Timeout:  timeMillis(cfg.TimeoutMS),
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func sqliteIngestJobID(ref domain.ReferenceID) string { return "ingest:" + ref.String() }

func timeMillis(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// referenceStages returns the recorded stages of a reference without loading
// segments or scenes.
func (s *Service) referenceStages(ctx context.Context, refID domain.ReferenceID) []StageStatus {
	db, err := s.DB(ctx)
	if err != nil {
		return nil
	}
	runs, err := db.Jobs().Stages(ctx, sqliteIngestJobID(refID))
	if err != nil {
		return nil
	}
	return stageStatuses(runs)
}

// referenceKeyframeCount reports how many keyframes a finished pass recorded.
// The artifact is the only durable list; the blobs themselves carry no count.
func (s *Service) referenceKeyframeCount(ctx context.Context, refID domain.ReferenceID) int {
	db, err := s.DB(ctx)
	if err != nil {
		return 0
	}
	runs, err := db.Jobs().Stages(ctx, sqliteIngestJobID(refID))
	if err != nil {
		return 0
	}
	return len(keyframesFromRuns(runs))
}

func (s *Service) shotSegmentIDs(ctx context.Context, refID domain.ReferenceID) ([]string, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	segments, err := db.Segments().ListForReference(ctx, refID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, seg := range segments {
		if seg.Kind == domain.SegmentShot {
			ids = append(ids, seg.ID)
		}
	}
	return ids, nil
}

// stageStatuses maps persisted checkpoints back to the CLI shape, in pipeline
// order.
func stageStatuses(runs []sqlite.StageRun) []StageStatus {
	byStage := make(map[string]sqlite.StageRun, len(runs))
	for _, run := range runs {
		byStage[run.Stage] = run
	}
	order := append([]string(nil), StageOrder...)
	for stage := range byStage {
		if !containsString(order, stage) {
			order = append(order, stage)
		}
	}
	out := make([]StageStatus, 0, len(byStage))
	for _, stage := range order {
		run, ok := byStage[stage]
		if !ok {
			continue
		}
		status := StageStatus{Stage: run.Stage, State: run.State, Detail: run.Artifact.Error}
		if run.StartedAt != nil && run.FinishedAt != nil {
			status.DurationMS = int64(*run.FinishedAt - *run.StartedAt)
		}
		out = append(out, status)
	}
	return out
}

func keyframesFromRuns(runs []sqlite.StageRun) []domain.Keyframe {
	for _, run := range runs {
		if run.Stage != StageKeyframes {
			continue
		}
		var frames []domain.Keyframe
		if err := json.Unmarshal(run.Artifact.Data, &frames); err != nil {
			return nil
		}
		for i := range frames {
			ref, err := domain.ParseBlobRef(frames[i].SHA256, frames[i].Bytes)
			if err == nil {
				frames[i].Blob = ref
			}
		}
		sort.SliceStable(frames, func(i, j int) bool {
			if frames[i].SegmentID == frames[j].SegmentID {
				return frames[i].Index < frames[j].Index
			}
			return frames[i].Time < frames[j].Time
		})
		return frames
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
