package blob_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/porttest"
	"newton/internal/store/blob"
)

func newStore(t *testing.T) *blob.Store {
	t.Helper()
	return blob.New(t.TempDir())
}

func TestBlobStoreContract(t *testing.T) {
	porttest.BlobStore(t, func(t *testing.T) ports.BlobStore { return newStore(t) })
}

// blobsOnDisk counts files whose name is a digest, ignoring temp files and
// directories.
func blobsOnDisk(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return paths
}

func TestPutLeavesNoTempFileBehind(t *testing.T) {
	store := newStore(t)
	for i := 0; i < 5; i++ {
		if _, err := store.Put(context.Background(), bytes.NewReader([]byte("same"))); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	paths := blobsOnDisk(t, store.Root())
	if len(paths) != 1 {
		t.Fatalf("store holds %d files, want 1: %v", len(paths), paths)
	}
	if base := filepath.Base(paths[0]); len(base) != 64 {
		t.Fatalf("blob file name %q is not a digest", base)
	}
}

func TestPathIsSharded(t *testing.T) {
	store := newStore(t)
	ref, err := store.Put(context.Background(), bytes.NewReader([]byte("shard me")))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	hex := ref.Hex()
	want := filepath.Join(store.Root(), hex[0:2], hex[2:4], hex)
	if got := store.Path(ref); got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("blob is not at the sharded path: %v", err)
	}
}

func TestPutRefusesWrongSizedExistingBlob(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	data := []byte("short content")
	ref, err := store.Put(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	// Corrupt the stored blob: same digest name, fewer bytes.
	if err := os.WriteFile(store.Path(ref), data[:3], 0o644); err != nil {
		t.Fatalf("corrupt blob: %v", err)
	}
	if _, err := store.Put(ctx, bytes.NewReader(data)); !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("Put over a corrupt blob = %v, want CodeInternal", err)
	}
}

func TestOpenRejectsTruncatedBlob(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	data := []byte("a blob that will be truncated")
	ref, err := store.Put(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := os.WriteFile(store.Path(ref), data[:4], 0o644); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	rc, err := store.Open(ctx, ref)
	if err == nil {
		rc.Close()
		t.Fatal("Open of a truncated blob succeeded")
	}
	if !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("Open error = %v, want CodeInternal", err)
	}
}

func TestOpenAcceptsDigestWithPrefixlessReference(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	data := []byte("round trip")
	ref, err := store.Put(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	rc, err := store.Open(ctx, ref)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Open content = %q, %v", got, err)
	}
	if want := sha256.Sum256(data); ref.SHA256 != want {
		t.Fatalf("ref digest = %x, want %x", ref.SHA256, want)
	}
}

func TestPutHonorsContextCancellation(t *testing.T) {
	store := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Put(ctx, bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrCanceled) {
		t.Fatalf("Put error = %v, want CodeCanceled", err)
	}
}

func TestOpenMissingStoreDirectoryIsNotFound(t *testing.T) {
	store := blob.New(filepath.Join(t.TempDir(), "absent"))
	ref := domain.BlobRef{SHA256: sha256.Sum256([]byte("nope")), Size: 4}
	if _, err := store.Open(context.Background(), ref); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Open error = %v, want CodeNotFound", err)
	}
}
