package fts

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/store/sqlite"
)

func testIndex(t *testing.T) *Index {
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
	index := New(db)
	if err := index.Upsert(ctx, []Doc{
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_a", Text: "shot close motion pan_right palette dark"},
		{OwnerKind: ports.OwnerSegment, OwnerID: "seg_b", Text: "shot wide motion static text overlay"},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	return index
}

func TestQueryFiltersByOwnerAndIDs(t *testing.T) {
	index := testIndex(t)
	ctx := context.Background()
	hits, err := index.Query(ctx, ports.OwnerSegment, "pan right", nil, 5)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(hits) != 1 || hits[0].OwnerID != "seg_a" || hits[0].Rank != 1 {
		t.Fatalf("hits = %+v, want seg_a", hits)
	}
	none, err := index.Query(ctx, ports.OwnerSegment, "pan right", []string{}, 5)
	if err != nil || len(none) != 0 {
		t.Fatalf("empty IDs = %+v, %v; want none", none, err)
	}
	filtered, err := index.Query(ctx, ports.OwnerSegment, "shot", []string{"seg_b"}, 5)
	if err != nil {
		t.Fatalf("Query filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].OwnerID != "seg_b" {
		t.Fatalf("filtered = %+v, want seg_b", filtered)
	}
}

func TestUpsertAndDeleteReplaceRows(t *testing.T) {
	index := testIndex(t)
	ctx := context.Background()
	if err := index.Upsert(ctx, []Doc{{OwnerKind: ports.OwnerSegment, OwnerID: "seg_b", Text: "zoom whip transition"}}); err != nil {
		t.Fatalf("Upsert replace: %v", err)
	}
	old, err := index.Query(ctx, ports.OwnerSegment, "overlay", nil, 5)
	if err != nil || len(old) != 0 {
		t.Fatalf("replaced text still matches: %+v, %v", old, err)
	}
	found, err := index.Query(ctx, ports.OwnerSegment, "whip", nil, 5)
	if err != nil || len(found) != 1 || found[0].OwnerID != "seg_b" {
		t.Fatalf("new text = %+v, %v", found, err)
	}
	if err := index.Delete(ctx, ports.OwnerSegment, []string{"seg_a"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	gone, err := index.Query(ctx, ports.OwnerSegment, "pan", nil, 5)
	if err != nil || len(gone) != 0 {
		t.Fatalf("deleted row still matches: %+v, %v", gone, err)
	}
	n, err := index.Stats(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Stats = %d, %v; want 1", n, err)
	}
}

func TestFTSQueryIgnoresOperators(t *testing.T) {
	if got := ftsQuery(`"pan" OR NEAR(static) *`); got != `"pan" OR "or" OR "near" OR "static"` {
		t.Fatalf("ftsQuery = %q", got)
	}
}
