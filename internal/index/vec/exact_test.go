package vec

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/store/sqlite"
)

func testIndex(t *testing.T) (*Exact, *sqlite.DB, ports.EmbedderIdentity) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, sqlite.Options{
		Path:  filepath.Join(t.TempDir(), "newton.db"),
		Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	identity := ports.EmbedderIdentity{Model: "test", Revision: "1", Dim: 2, Modality: "text"}
	if err := db.Embeddings().Upsert(ctx, []sqlite.EmbeddingRecord{
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_a", Modality: "text", Model: "test", Revision: "1", Dim: 2, Vector: []float32{1, 0}},
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_b", Modality: "text", Model: "test", Revision: "1", Dim: 2, Vector: []float32{0, 1}},
		{OwnerKind: ports.OwnerRecipe, OwnerID: "rec_c", Modality: "text", Model: "test", Revision: "1", Dim: 2, Vector: []float32{1, 0.1}},
	}); err != nil {
		t.Fatalf("upsert embeddings: %v", err)
	}
	index := New(db)
	if err := index.Ensure(ctx, identity); err != nil {
		t.Fatalf("Ensure(): %v", err)
	}
	return index, db, identity
}

func TestQueryRanksByCosine(t *testing.T) {
	index, _, _ := testIndex(t)
	hits, err := index.Query(context.Background(), ports.VectorQuery{Vector: []float32{1, 0}, K: 3})
	if err != nil {
		t.Fatalf("Query(): %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(hits))
	}
	if hits[0].OwnerID != "seg_a" && hits[0].OwnerID != "rec_c" {
		t.Fatalf("top hit = %q, want an exact match", hits[0].OwnerID)
	}
	if hits[0].Rank != 1 || hits[1].Rank != 2 {
		t.Fatalf("ranks = %d,%d, want 1,2", hits[0].Rank, hits[1].Rank)
	}
}

func TestQueryIDSetSemantics(t *testing.T) {
	index, _, _ := testIndex(t)
	ctx := context.Background()

	// nil means every row.
	all, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 10, IDs: nil})
	if err != nil {
		t.Fatalf("Query(nil): %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("nil IDs returned %d hits, want 3", len(all))
	}

	// An empty non-nil set means nothing, not everything.
	none, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 10, IDs: []string{}})
	if err != nil {
		t.Fatalf("Query(empty): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("empty IDs returned %d hits, want 0", len(none))
	}

	only, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 10, IDs: []string{"seg_b"}})
	if err != nil {
		t.Fatalf("Query(one): %v", err)
	}
	if len(only) != 1 || only[0].OwnerID != "seg_b" {
		t.Fatalf("filtered hits = %+v, want only seg_b", only)
	}
}

func TestQueryHonoursOwnerKind(t *testing.T) {
	index, _, _ := testIndex(t)
	hits, err := index.Query(context.Background(), ports.VectorQuery{
		Vector: []float32{1, 0}, K: 10, OwnerKind: ports.OwnerRecipe,
	})
	if err != nil {
		t.Fatalf("Query(): %v", err)
	}
	if len(hits) != 1 || hits[0].OwnerID != "rec_c" {
		t.Fatalf("hits = %+v, want the recipe only", hits)
	}
}

func TestUpsertAndDeleteKeepTheIndexCurrent(t *testing.T) {
	index, _, identity := testIndex(t)
	ctx := context.Background()
	if err := index.Upsert(ctx, []ports.VectorItem{
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_d", Vector: []float32{0.9, 0.1}},
	}); err != nil {
		t.Fatalf("Upsert(): %v", err)
	}
	stats, err := index.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats(): %v", err)
	}
	if stats.Rows != 4 || stats.Dim != identity.Dim || stats.Backend != BackendName {
		t.Fatalf("stats = %+v, want 4 rows of dim %d", stats, identity.Dim)
	}
	if err := index.Delete(ctx, []string{"seg_d"}); err != nil {
		t.Fatalf("Delete(): %v", err)
	}
	stats, _ = index.Stats(ctx)
	if stats.Rows != 3 {
		t.Fatalf("rows after delete = %d, want 3", stats.Rows)
	}
}

func TestQueryRejectsWrongDimension(t *testing.T) {
	index, _, _ := testIndex(t)
	_, err := index.Query(context.Background(), ports.VectorQuery{Vector: []float32{1, 0, 0}})
	if err == nil {
		t.Fatal("Query() accepted a 3-dimensional vector for a 2-dimensional index")
	}
	if domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("code = %q, want validation", domain.CodeOf(err))
	}
}
