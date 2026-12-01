package blob_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"newton/internal/domain"
	"newton/internal/store/blob"
)

func TestGCNopOnEmptyStore(t *testing.T) {
	store := blob.New(filepath.Join(t.TempDir(), "absent"))
	freed, err := store.GC(context.Background(), func(domain.BlobRef) bool { return false })
	if err != nil {
		t.Fatalf("GC on a missing store: %v", err)
	}
	if freed != 0 {
		t.Fatalf("GC freed %d bytes on an empty store", freed)
	}
	stats, err := store.Stats(context.Background(), nil)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats != (blob.Stats{}) {
		t.Fatalf("Stats = %+v, want zero", stats)
	}
}

func TestStatsReportsOrphans(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	live, err := store.Put(ctx, bytes.NewReader(bytes.Repeat([]byte("l"), 100)))
	if err != nil {
		t.Fatalf("Put live: %v", err)
	}
	if _, err := store.Put(ctx, bytes.NewReader(bytes.Repeat([]byte("o"), 30))); err != nil {
		t.Fatalf("Put orphan: %v", err)
	}

	stats, err := store.Stats(ctx, func(ref domain.BlobRef) bool { return ref == live })
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Files != 2 || stats.Bytes != 130 {
		t.Fatalf("Stats = %+v, want 2 files / 130 bytes", stats)
	}
	if stats.OrphanFiles != 1 || stats.OrphanBytes != 30 {
		t.Fatalf("orphans = %d files / %d bytes, want 1 / 30", stats.OrphanFiles, stats.OrphanBytes)
	}

	// Stats never deletes.
	after, err := store.Stats(ctx, func(ref domain.BlobRef) bool { return ref == live })
	if err != nil {
		t.Fatalf("Stats after: %v", err)
	}
	if after.Files != 2 {
		t.Fatalf("Stats deleted files: %d remain", after.Files)
	}
}

func TestGCRemovesStaleTempFiles(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := os.MkdirAll(store.Root(), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	temp := filepath.Join(store.Root(), ".tmp-crashed")
	if err := os.WriteFile(temp, []byte("partial"), 0o644); err != nil {
		t.Fatalf("write temp: %v", err)
	}
	freed, err := store.GC(ctx, func(domain.BlobRef) bool { return true })
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if freed != int64(len("partial")) {
		t.Fatalf("GC freed %d bytes, want the temp file's 7", freed)
	}
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("stale temp file still exists: %v", err)
	}
}

func TestGCHonorsCanceledContext(t *testing.T) {
	store := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.GC(ctx, func(domain.BlobRef) bool { return false }); err == nil {
		t.Fatal("GC with a canceled context succeeded")
	}
}
