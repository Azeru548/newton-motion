package vec0

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/store/sqlite"
)

func testIndex(t *testing.T) (*Index, *sqlite.DB, ports.EmbedderIdentity) {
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
	index := New(db)
	if err := index.Ensure(ctx, identity); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if err := index.Upsert(ctx, []ports.VectorItem{
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_a", Vector: []float32{1, 0}},
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_b", Vector: []float32{0, 1}},
		{OwnerKind: ports.OwnerRecipe, OwnerID: "rec_c", Vector: []float32{1, 0.1}},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	return index, db, identity
}

func TestVec0QueryRanksAndFilters(t *testing.T) {
	index, _, _ := testIndex(t)
	ctx := context.Background()
	hits, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 3})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(hits) != 3 || hits[0].OwnerID != "seg_a" || hits[0].Rank != 1 {
		t.Fatalf("hits = %+v, want seg_a first", hits)
	}
	only, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 3, IDs: []string{"seg_b"}})
	if err != nil {
		t.Fatalf("Query filtered: %v", err)
	}
	if len(only) != 1 || only[0].OwnerID != "seg_b" {
		t.Fatalf("filtered = %+v, want seg_b", only)
	}
	none, err := index.Query(ctx, ports.VectorQuery{Vector: []float32{1, 0}, K: 3, IDs: []string{}})
	if err != nil || len(none) != 0 {
		t.Fatalf("empty IDs = %+v, %v", none, err)
	}
	stats, err := index.Stats(ctx)
	if err != nil || stats.Backend != BackendName || stats.Rows != 3 {
		t.Fatalf("Stats = %+v, %v", stats, err)
	}
	if err := index.Delete(ctx, []string{"seg_b"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	hits, err = index.Query(ctx, ports.VectorQuery{Vector: []float32{0, 1}, K: 3})
	if err != nil {
		t.Fatalf("Query after delete: %v", err)
	}
	for _, h := range hits {
		if h.OwnerID == "seg_b" {
			t.Fatalf("deleted segment returned: %+v", hits)
		}
	}
}
