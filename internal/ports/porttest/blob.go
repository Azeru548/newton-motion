// Package porttest holds the reusable contract suites for Newton's ports.
//
// One suite per port runs against every implementation: a fake in
// internal/ports/fakes, the real adapter under internal/store. A behaviour that
// only one implementation has is then a test failure, not a documented
// difference (NEWTON_ARCHITECTURE.md §15.2, "adapter contract").
package porttest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"

	"newton/internal/domain"
	"newton/internal/ports"
)

// NewStore returns a fresh, empty blob store for one subtest.
type NewStore func(t *testing.T) ports.BlobStore

// BlobStore runs the ports.BlobStore contract. It asserts the behaviour the
// port documents — content-derived refs, dedupe, typed errors, caller-supplied
// liveness — and nothing about where the bytes live.
func BlobStore(t *testing.T, newStore NewStore) {
	t.Helper()
	ctx := context.Background()

	t.Run("put returns the content hash and size", func(t *testing.T) {
		store := newStore(t)
		data := []byte("newton blob contract")
		ref, err := store.Put(ctx, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		if want := sha256.Sum256(data); ref.SHA256 != want {
			t.Fatalf("Put hash = %x, want %x", ref.SHA256, want)
		}
		if ref.Size != int64(len(data)) {
			t.Fatalf("Put size = %d, want %d", ref.Size, len(data))
		}
		if !strings.HasPrefix(ref.String(), "sha256:") {
			t.Fatalf("ref.String() = %q, want a sha256: prefix", ref)
		}
	})

	t.Run("same bytes dedupe to one reference", func(t *testing.T) {
		store := newStore(t)
		data := bytes.Repeat([]byte("x"), 4096)
		first, err := store.Put(ctx, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("first Put: %v", err)
		}
		second, err := store.Put(ctx, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("second Put: %v", err)
		}
		if first != second {
			t.Fatalf("Put of identical bytes returned %s then %s", first, second)
		}
		if store.Path(first) != store.Path(second) {
			t.Fatalf("identical refs mapped to different paths: %q, %q", store.Path(first), store.Path(second))
		}
		// A duplicate must not be counted twice at collection time.
		freed, err := store.GC(ctx, func(domain.BlobRef) bool { return false })
		if err != nil {
			t.Fatalf("GC: %v", err)
		}
		if freed != int64(len(data)) {
			t.Fatalf("GC freed %d bytes for a deduped blob, want %d", freed, len(data))
		}
	})

	t.Run("open round-trips the content", func(t *testing.T) {
		store := newStore(t)
		data := []byte{0x00, 0x01, 0xfe, 0xff}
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
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("Open returned %x, want %x", got, data)
		}
	})

	t.Run("empty content is a valid blob", func(t *testing.T) {
		store := newStore(t)
		ref, err := store.Put(ctx, bytes.NewReader(nil))
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		if ref.Size != 0 || ref.SHA256 != sha256.Sum256(nil) {
			t.Fatalf("empty Put = %s, want sha256 of zero bytes", ref)
		}
		rc, err := store.Open(ctx, ref)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer rc.Close()
		if n, err := io.Copy(io.Discard, rc); err != nil || n != 0 {
			t.Fatalf("reading empty blob = %d bytes, %v", n, err)
		}
	})

	t.Run("open of a missing blob is not_found", func(t *testing.T) {
		store := newStore(t)
		missing := domain.BlobRef{SHA256: sha256.Sum256([]byte("absent")), Size: 6}
		rc, err := store.Open(ctx, missing)
		if err == nil {
			rc.Close()
			t.Fatal("Open of a missing blob succeeded")
		}
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("Open error = %v, want CodeNotFound", err)
		}
	})

	t.Run("gc keeps live blobs and frees dead ones", func(t *testing.T) {
		store := newStore(t)
		kept, err := store.Put(ctx, bytes.NewReader([]byte("keep me")))
		if err != nil {
			t.Fatalf("Put keep: %v", err)
		}
		dead, err := store.Put(ctx, bytes.NewReader([]byte("drop me")))
		if err != nil {
			t.Fatalf("Put drop: %v", err)
		}
		freed, err := store.GC(ctx, func(ref domain.BlobRef) bool { return ref == kept })
		if err != nil {
			t.Fatalf("GC: %v", err)
		}
		if freed != dead.Size {
			t.Fatalf("GC freed %d bytes, want %d", freed, dead.Size)
		}
		rc, err := store.Open(ctx, kept)
		if err != nil {
			t.Fatalf("live blob was deleted: %v", err)
		}
		rc.Close()
		if _, err := store.Open(ctx, dead); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("dead blob Open error = %v, want CodeNotFound", err)
		}
		// Nothing left to collect: a second pass with the same liveness
		// reads as a no-op.
		if freed, err := store.GC(ctx, func(ref domain.BlobRef) bool { return ref == kept }); err != nil || freed != 0 {
			t.Fatalf("second GC = %d, %v; want 0, nil", freed, err)
		}
		// Dropping liveness now frees the surviving blob.
		if freed, err := store.GC(ctx, func(domain.BlobRef) bool { return false }); err != nil || freed != kept.Size {
			t.Fatalf("final GC = %d, %v; want %d, nil", freed, err, kept.Size)
		}
	})

	t.Run("gc without a live predicate is an internal error", func(t *testing.T) {
		store := newStore(t)
		if _, err := store.GC(ctx, nil); !errors.Is(err, domain.ErrInternal) {
			t.Fatalf("GC(nil) error = %v, want CodeInternal", err)
		}
	})

	t.Run("canceled context is reported as canceled", func(t *testing.T) {
		store := newStore(t)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := store.Put(canceled, bytes.NewReader([]byte("x"))); !errors.Is(err, domain.ErrCanceled) {
			t.Fatalf("Put error = %v, want CodeCanceled", err)
		}
		if _, err := store.GC(canceled, func(domain.BlobRef) bool { return false }); !errors.Is(err, domain.ErrCanceled) {
			t.Fatalf("GC error = %v, want CodeCanceled", err)
		}
	})

	t.Run("path is stable and ref-derived", func(t *testing.T) {
		store := newStore(t)
		ref, err := store.Put(ctx, bytes.NewReader([]byte("path")))
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		first := store.Path(ref)
		if first == "" {
			t.Fatal("Path returned an empty string")
		}
		if second := store.Path(ref); second != first {
			t.Fatalf("Path is not stable: %q then %q", first, second)
		}
		if !strings.Contains(first, ref.Hex()) {
			t.Fatalf("Path %q does not contain the content hash %q", first, ref.Hex())
		}
	})
}
