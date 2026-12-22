package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/index/fts"
	"newton/internal/ports"
)

func TestSearchUsesFTSHybridWhenVectorsAreAbsent(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("fts bytes"))
	setShots(t, service, ref,
		shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 1000}, scene: domain.SceneAnalysis{
			Composition: domain.CompositionPayload{ShotSize: domain.ShotClose},
			Motion:      domain.MotionPayload{Category: domain.MotionPanLeft},
			Tags:        []string{"palette:dark"},
		}},
		shotSpec{ordinal: 1, r: domain.TimeRange{Start: 1000, End: 2000}, scene: domain.SceneAnalysis{
			Composition: domain.CompositionPayload{ShotSize: domain.ShotWide},
			Motion:      domain.MotionPayload{Category: domain.MotionStatic},
		}},
	)
	searchIndex, err := service.ftsIndex(context.Background())
	if err != nil {
		t.Fatalf("ftsIndex: %v", err)
	}
	panID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	stillID := domain.SegmentID(ref.ID, domain.SegmentShot, 1)
	if err := searchIndex.Upsert(context.Background(), []fts.Doc{
		{OwnerKind: ports.OwnerSegment, OwnerID: panID, Text: "shot close motion pan_left palette dark"},
		{OwnerKind: ports.OwnerSegment, OwnerID: stillID, Text: "shot wide motion static"},
	}); err != nil {
		t.Fatalf("fts Upsert: %v", err)
	}

	result, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(), Query: "pan left dark", Filters: SearchFilters{Dark: true},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if result.Candidates != 1 || len(result.Hits) != 1 {
		t.Fatalf("result = %+v, want one filtered lexical hit", result)
	}
	if result.Hits[0].SegmentID != panID || result.Hits[0].Motion != string(domain.MotionPanLeft) {
		t.Fatalf("hit = %+v, want pan shot", result.Hits[0])
	}
}

func TestSearchWithVec0Backend(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	service.cfg.Config.Index.VectorBackend = config.VectorVec0
	ref := mustReference(t, service, project, []byte("vec0 bytes"))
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
	index, embedder, err := service.vectorIndex(context.Background())
	if err != nil {
		t.Fatalf("vectorIndex: %v", err)
	}
	texts := []string{sceneEmbeddingText(pan), sceneEmbeddingText(still)}
	vectors, err := embedder.Embed(context.Background(), texts)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	panID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	stillID := domain.SegmentID(ref.ID, domain.SegmentShot, 1)
	if err := index.Upsert(context.Background(), []ports.VectorItem{
		{OwnerKind: ports.OwnerSegment, OwnerID: panID, Vector: vectors[0]},
		{OwnerKind: ports.OwnerSegment, OwnerID: stillID, Vector: vectors[1]},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	result, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(), Query: "pan right wide shot motion",
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Hits) == 0 || result.Hits[0].Motion != string(domain.MotionPanRight) {
		t.Fatalf("hits = %+v, want pan_right first", result.Hits)
	}
}

func TestConfiguredHostedEmbedderDrivesSearchAndDelete(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected request %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
			return
		}
		calls++
		data := make([]map[string]any, len(body.Input))
		for i, text := range body.Input {
			vec := []float32{0, 1}
			if strings.Contains(text, "pan_r") || strings.Contains(text, "pan right") {
				vec = []float32{1, 0}
			}
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	service, work := newTestService(t)
	t.Setenv("NEWTON_TEST_EMBED_KEY", "test-key")
	service.cfg.Config.Embed = config.EmbedConfig{
		BaseURL: server.URL + "/v1", Model: "hosted-small", APIKeyEnv: "NEWTON_TEST_EMBED_KEY",
		Dim: 2, Revision: "r1", TimeoutMS: 5000,
	}
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("hosted bytes"))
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
	index, embedder, err := service.vectorIndex(context.Background())
	if err != nil {
		t.Fatalf("vectorIndex: %v", err)
	}
	if id := embedder.Identity(); id.Model != "hosted-small" || id.Dim != 2 || id.Revision != "r1" {
		t.Fatalf("identity = %+v", id)
	}
	vectors, err := embedder.Embed(context.Background(), []string{sceneEmbeddingText(pan), sceneEmbeddingText(still)})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	panID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	stillID := domain.SegmentID(ref.ID, domain.SegmentShot, 1)
	if err := index.Upsert(context.Background(), []ports.VectorItem{
		{OwnerKind: ports.OwnerSegment, OwnerID: panID, Vector: vectors[0]},
		{OwnerKind: ports.OwnerSegment, OwnerID: stillID, Vector: vectors[1]},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	result, err := service.Search(context.Background(), SearchRequest{
		ProjectRef: project.ID.String(), Query: "pan right wide",
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Hits) == 0 || result.Hits[0].SegmentID != panID {
		t.Fatalf("hits = %+v, want hosted pan hit", result.Hits)
	}
	if calls < 2 {
		t.Fatalf("embedding calls = %d, want docs + query", calls)
	}
	if err := service.DeleteReference(context.Background(), ref.ID.String()); err != nil {
		t.Fatalf("DeleteReference: %v", err)
	}
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB: %v", err)
	}
	records, err := db.Embeddings().Load(context.Background(), embedder.Identity(), nil)
	if err != nil {
		t.Fatalf("Load embeddings: %v", err)
	}
	if len(records) != 0 {
		t.Fatalf("embeddings after delete = %d, want 0", len(records))
	}
}
