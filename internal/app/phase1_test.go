package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/fakes"
)

func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	home := t.TempDir()
	work := t.TempDir()
	resolved := config.Resolved{
		Config:      config.Defaults(),
		Paths:       testPaths(home),
		ProjectRoot: work,
	}
	service, err := New(Deps{
		Clock:  fakes.NewFixedClock(time.Unix(1700000000, 0)),
		Config: resolved,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, work
}

func testPaths(home string) config.Paths {
	return config.Paths{
		Home:     home,
		Config:   filepath.Join(home, "config.toml"),
		Database: filepath.Join(home, "newton.db"),
		Blobs:    filepath.Join(home, "blobs"),
		Cache:    filepath.Join(home, "cache"),
		Models:   filepath.Join(home, "models"),
	}
}

func mustProject(t *testing.T, service *Service, work string) domain.Project {
	t.Helper()
	project, err := service.InitProject(context.Background(), InitRequest{Name: "demo", WorkDir: work})
	if err != nil {
		t.Fatalf("InitProject(): %v", err)
	}
	return project
}

func mustReference(t *testing.T, service *Service, project domain.Project, data []byte) domain.Reference {
	t.Helper()
	sum := sha256.Sum256(data)
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB(): %v", err)
	}
	ref := domain.Reference{
		ID:        domain.NewReferenceID(),
		ProjectID: project.ID,
		Kind:      domain.ReferenceVideo,
		SourceURI: "original.mp4",
		SHA256:    hex.EncodeToString(sum[:]),
		Bytes:     int64(len(data)),
		Status:    domain.ReferenceReady,
		Rights:    domain.Rights{License: "own-work"},
		Media:     domain.MediaInfo{Duration: 4000, Rate: domain.Rate{Num: 30, Den: 1}, Width: 320, Height: 180},
		CreatedAt: domain.Millis(service.Clock().Now().UnixMilli()),
	}
	if err := db.References().Create(context.Background(), ref); err != nil {
		t.Fatalf("create reference: %v", err)
	}
	return ref
}

type shotSpec struct {
	ordinal int
	r       domain.TimeRange
	scene   domain.SceneAnalysis
}

// setShots replaces the reference's segment tree once and writes one scene
// observation per shot. A replacement cascades, so adding shots one call at a
// time would delete the observations of the previous call.
func setShots(t *testing.T, service *Service, ref domain.Reference, specs ...shotSpec) {
	t.Helper()
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB(): %v", err)
	}
	rootID := domain.SegmentID(ref.ID, domain.SegmentRoot, 0)
	segments := []domain.Segment{{
		ID: rootID, ReferenceID: ref.ID, Kind: domain.SegmentRoot,
		Range: domain.TimeRange{Start: 0, End: ref.Media.Duration},
	}}
	var observations []domain.Observation
	now := domain.Millis(service.Clock().Now().UnixMilli())
	for _, spec := range specs {
		shotID := domain.SegmentID(ref.ID, domain.SegmentShot, spec.ordinal)
		segments = append(segments, domain.Segment{
			ID: shotID, ReferenceID: ref.ID, ParentID: rootID,
			Kind: domain.SegmentShot, Ordinal: spec.ordinal, Range: spec.r,
		})
		scene := spec.scene
		scene.SchemaVersion = 1
		scene.SegmentID = shotID
		scene.Ordinal = spec.ordinal
		scene.Range = domain.SpanOf(spec.r)
		if len(scene.Tags) == 0 {
			scene.Tags = scene.DeriveTags()
		}
		obs, err := makeObservation(shotID, domain.ObservationComposition, "scene", "1", 0.9, scene, now)
		if err != nil {
			t.Fatalf("make observation: %v", err)
		}
		observations = append(observations, obs)
	}
	if err := db.Segments().ReplaceForReference(context.Background(), ref.ID, segments); err != nil {
		t.Fatalf("replace segments: %v", err)
	}
	if err := db.Observations().Upsert(context.Background(), observations); err != nil {
		t.Fatalf("upsert observations: %v", err)
	}
}

func TestImportReferenceIsIdempotent(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)

	dir := t.TempDir()
	source := filepath.Join(dir, "clip.mp4")
	data := []byte("identical bytes, not actually a video")
	if err := os.WriteFile(source, data, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	ref := mustReference(t, service, project, data)
	setShots(t, service, ref, shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 4000}, scene: domain.SceneAnalysis{
		Composition: domain.CompositionPayload{ShotSize: domain.ShotWide},
		Motion:      domain.MotionPayload{Category: domain.MotionStatic},
	}})

	result, err := service.ImportReference(context.Background(), ImportRequest{
		Path: source, ProjectRef: project.ID.String(),
	})
	if err != nil {
		t.Fatalf("ImportReference(): %v", err)
	}
	if result.Created {
		t.Fatal("Created = true for a source that is already registered")
	}
	if result.Reference.ID != ref.ID {
		t.Fatalf("reference id = %s, want the existing %s", result.Reference.ID, ref.ID)
	}
	if result.Segments != 1 {
		t.Fatalf("segments = %d, want 1", result.Segments)
	}
}

func TestImportReferenceRejectsMissingFile(t *testing.T) {
	service, work := newTestService(t)
	mustProject(t, service, work)
	_, err := service.ImportReference(context.Background(), ImportRequest{
		Path: filepath.Join(t.TempDir(), "nope.mp4"),
	})
	if err == nil {
		t.Fatal("ImportReference() accepted a missing file")
	}
	if domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("code = %q, want validation", domain.CodeOf(err))
	}
}

type failingProber struct{}

func (failingProber) Probe(context.Context, string) (domain.MediaInfo, error) {
	return domain.MediaInfo{}, domain.E(domain.CodeToolMissing, "ffprobe was not found on PATH")
}

func TestImportReferenceRetriesAFailedRow(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	source := filepath.Join(t.TempDir(), "clip.mp4")
	data := []byte("retry bytes")
	if err := os.WriteFile(source, data, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	ref := mustReference(t, service, project, data)
	db, _ := service.DB(context.Background())
	if err := db.References().SetStatus(context.Background(), ref.ID, domain.ReferenceFailed); err != nil {
		t.Fatalf("set status: %v", err)
	}

	// Make the retry reach the probe deterministically rather than depending
	// on whether this machine has FFmpeg installed.
	service.prober = failingProber{}
	_, err := service.ImportReference(context.Background(), ImportRequest{
		Path: source, ProjectRef: project.ID.String(),
	})
	if err == nil {
		t.Fatal("ImportReference() returned a failed reference as an idempotent success")
	}
	if domain.CodeOf(err) != domain.CodeToolMissing {
		t.Fatalf("code = %q, want missing_dependency; err = %v", domain.CodeOf(err), err)
	}
	updated, err := db.References().Get(context.Background(), ref.ID)
	if err != nil {
		t.Fatalf("Get(): %v", err)
	}
	if updated.Status != domain.ReferenceFailed {
		t.Fatalf("status = %q, want failed", updated.Status)
	}
}

func TestImportReferenceRejectsUnknownLevel(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	source := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(source, []byte("level bytes"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	_, err := service.ImportReference(context.Background(), ImportRequest{
		Path: source, ProjectRef: project.ID.String(), Level: "cinematic",
	})
	if err == nil {
		t.Fatal("ImportReference() accepted an unknown level")
	}
	if domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("code = %q, want validation", domain.CodeOf(err))
	}
}

func TestSearchAppliesFiltersBeforeRanking(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("search bytes"))

	setShots(t, service, ref,
		shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 1000}, scene: domain.SceneAnalysis{
			Composition: domain.CompositionPayload{ShotSize: domain.ShotClose, DominantColors: []string{"#0B0B0C"}},
			Motion:      domain.MotionPayload{Category: domain.MotionPanLeft},
			Audio:       domain.AudioPayload{HasSpeech: true},
			Tags:        []string{"motion:pan_l", "size:close", "palette:dark", "speech"},
		}},
		shotSpec{ordinal: 1, r: domain.TimeRange{Start: 1000, End: 4000}, scene: domain.SceneAnalysis{
			Composition: domain.CompositionPayload{ShotSize: domain.ShotWide},
			Motion:      domain.MotionPayload{Category: domain.MotionStatic},
		}},
	)

	result, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(),
		Filters:    SearchFilters{Dark: true},
	})
	if err != nil {
		t.Fatalf("Search(): %v", err)
	}
	if result.Candidates != 1 || len(result.Hits) != 1 {
		t.Fatalf("dark search = %d candidates, %d hits; want 1 and 1", result.Candidates, len(result.Hits))
	}
	if result.Hits[0].Motion != string(domain.MotionPanLeft) {
		t.Fatalf("hit motion = %q, want pan_l", result.Hits[0].Motion)
	}
	if result.Hits[0].ReferenceID != ref.ID.String() {
		t.Fatalf("hit reference = %q", result.Hits[0].ReferenceID)
	}

	result, err = service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(),
		Filters:    SearchFilters{MinDurationMS: 2000},
	})
	if err != nil {
		t.Fatalf("Search(): %v", err)
	}
	if result.Candidates != 1 || len(result.Hits) != 1 || result.Hits[0].DurationMS != 3000 {
		t.Fatalf("duration search = %+v, want only the 3s shot", result.Hits)
	}

	result, err = service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(),
		Filters:    SearchFilters{Motion: "pan"},
	})
	if err != nil {
		t.Fatalf("Search(): %v", err)
	}
	if result.Candidates != 1 || len(result.Hits) != 1 || result.Hits[0].Motion != "pan_l" {
		t.Fatalf("motion family search = %+v, want the pan shot", result.Hits)
	}

	result, err = service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(),
		Filters:    SearchFilters{Speech: true},
	})
	if err != nil {
		t.Fatalf("Search(): %v", err)
	}
	if result.Candidates != 1 || len(result.Hits) != 1 || !result.Hits[0].Speech {
		t.Fatalf("speech search = %+v, want the speaking shot", result.Hits)
	}
}

func TestSearchRejectsAnUnimplementedBackend(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	service.cfg.Config.Index.VectorBackend = config.VectorVec0
	_, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(), Query: "anything",
	})
	if err == nil {
		t.Fatal("Search() used the exact backend despite index.vector_backend = vec0")
	}
	if domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("code = %q, want capability", domain.CodeOf(err))
	}
}

func TestSearchRanksWithTheVectorIndex(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("rank bytes"))
	pan := domain.SceneAnalysis{
		SchemaVersion: 1,
		Composition:   domain.CompositionPayload{ShotSize: domain.ShotWide},
		Motion:        domain.MotionPayload{Category: domain.MotionPanRight},
	}
	still := domain.SceneAnalysis{
		SchemaVersion: 1,
		Composition:   domain.CompositionPayload{ShotSize: domain.ShotWide},
		Motion:        domain.MotionPayload{Category: domain.MotionStatic},
	}
	setShots(t, service, ref,
		shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 1000}, scene: pan},
		shotSpec{ordinal: 1, r: domain.TimeRange{Start: 1000, End: 2000}, scene: still},
	)

	// Read the stored scenes back so the embedded text is exactly what search
	// would have indexed.
	db, _ := service.DB(context.Background())
	observations, err := db.Observations().ListForReference(context.Background(), ref.ID)
	if err != nil {
		t.Fatalf("list observations: %v", err)
	}
	scenes := map[string]domain.SceneAnalysis{}
	for _, obs := range observations {
		if obs.Kind != domain.ObservationComposition {
			continue
		}
		var scene domain.SceneAnalysis
		if err := json.Unmarshal(obs.Payload, &scene); err != nil {
			t.Fatalf("decode scene: %v", err)
		}
		scenes[obs.SegmentID] = scene
	}

	index, embedder, err := service.vectorIndex(context.Background())
	if err != nil {
		t.Fatalf("vectorIndex(): %v", err)
	}
	panID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	stillID := domain.SegmentID(ref.ID, domain.SegmentShot, 1)
	texts := []string{sceneEmbeddingText(scenes[panID]), sceneEmbeddingText(scenes[stillID])}
	vectors, err := embedder.Embed(context.Background(), texts)
	if err != nil {
		t.Fatalf("Embed(): %v", err)
	}
	if err := index.Upsert(context.Background(), []ports.VectorItem{
		{OwnerKind: ports.OwnerSegment, OwnerID: panID, Vector: vectors[0]},
		{OwnerKind: ports.OwnerSegment, OwnerID: stillID, Vector: vectors[1]},
	}); err != nil {
		t.Fatalf("Upsert(): %v", err)
	}

	result, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(),
		Query:      "pan right wide shot motion",
	})
	if err != nil {
		t.Fatalf("Search(): %v", err)
	}
	if len(result.Hits) == 0 {
		t.Fatal("Search() returned no hits")
	}
	if result.Hits[0].Motion != string(domain.MotionPanRight) {
		t.Fatalf("top hit motion = %q, want pan_r", result.Hits[0].Motion)
	}
	if result.Hits[0].Citation != "ref:"+ref.ID.String()+"#0-1000/"+panID {
		t.Fatalf("citation = %q", result.Hits[0].Citation)
	}
	if result.Hits[0].Score == 0 {
		t.Fatalf("hit has no score: %+v", result.Hits[0])
	}
}
