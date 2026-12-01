package fakes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"sync"

	"newton/internal/domain"
	"newton/internal/ports"
)

// MemBlobStore is an in-memory ports.BlobStore. It follows the same contract as
// the real content-addressed store (dedupe, ref-derived paths, typed errors,
// GC reporting freed bytes) so a test can exercise callers without touching a
// filesystem, and it can be used as the reference implementation when the real
// store's contract tests are written in S6.
type MemBlobStore struct {
	mu    sync.Mutex
	blobs map[domain.BlobRef][]byte
}

var _ ports.BlobStore = (*MemBlobStore)(nil)

// NewMemBlobStore returns an empty store.
func NewMemBlobStore() *MemBlobStore {
	return &MemBlobStore{blobs: make(map[domain.BlobRef][]byte)}
}

// Put reads r fully and stores the content under its SHA-256. Storing the same
// bytes twice is the normal case, not an error, and yields the same reference.
func (s *MemBlobStore) Put(ctx context.Context, r io.Reader) (domain.BlobRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeCanceled, "put blob: context done").WithCause(err)
	}
	if r == nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: nil reader")
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: read source").WithCause(err)
	}
	ref := domain.BlobRef{SHA256: sha256.Sum256(data), Size: int64(len(data))}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.blobs[ref]; !ok {
		s.blobs[ref] = bytes.Clone(data)
	}
	return ref, nil
}

// Open returns the stored content. A missing blob is CodeNotFound, and a
// stored size that disagrees with ref is CodeInternal: a truncated blob must
// fail here rather than downstream.
func (s *MemBlobStore) Open(ctx context.Context, ref domain.BlobRef) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "open blob: context done").WithCause(err)
	}
	s.mu.Lock()
	data, ok := s.blobs[ref]
	s.mu.Unlock()
	if !ok {
		return nil, domain.E(domain.CodeNotFound, "blob %s is not in the store", ref)
	}
	if int64(len(data)) != ref.Size {
		return nil, domain.E(domain.CodeInternal,
			"blob %s is %d bytes, expected %d", ref, len(data), ref.Size)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Path returns a stable pseudo-path for ref. It is not openable: tests that
// need a real file use the store/blob adapter.
func (s *MemBlobStore) Path(ref domain.BlobRef) string {
	return "mem://" + ref.String()
}

// GC deletes every blob for which live returns false and reports the bytes
// freed. It never consults a refcount: liveness is the caller's decision (A6).
func (s *MemBlobStore) GC(ctx context.Context, live func(domain.BlobRef) bool) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, domain.E(domain.CodeCanceled, "gc blobs: context done").WithCause(err)
	}
	if live == nil {
		return 0, domain.E(domain.CodeInternal, "gc blobs: nil live predicate")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var freed int64
	for ref := range s.blobs {
		if live(ref) {
			continue
		}
		freed += ref.Size
		delete(s.blobs, ref)
	}
	return freed, nil
}
