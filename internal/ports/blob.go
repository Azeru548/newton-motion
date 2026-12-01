package ports

import (
	"context"
	"io"

	"newton/internal/domain"
)

// BlobStore is content-addressed storage for immutable bytes (§6, §5.4). The
// reference is derived from the content, so Put is idempotent: storing the same
// bytes twice yields the same BlobRef and one copy on disk.
//
// The port intentionally mentions no filesystem type: a remote or object-store
// CAS can replace the local one without changing a caller. Path is exposed
// because external tools (FFmpeg) need to open a blob by path; an adapter with
// no path of its own must materialise one or refuse the call.
//
// Errors crossing this port are typed (domain.CodeNotFound, domain.CodeInternal,
// domain.CodeTransient) rather than raw driver errors, so callers decide with
// errors.Is instead of by string.
type BlobStore interface {
	// Put streams r to storage and returns the reference of the content.
	Put(ctx context.Context, r io.Reader) (domain.BlobRef, error)

	// Open returns the content for ref. A truncated or missing blob is an
	// error; a short read must never reach a downstream tool.
	Open(ctx context.Context, ref domain.BlobRef) (io.ReadCloser, error)

	// Path returns the location of ref for tools that read by path.
	Path(ref domain.BlobRef) string

	// GC deletes blobs for which live returns false and reports the number of
	// bytes freed. Liveness is derived by the caller from the database (A6):
	// the store keeps no refcount, so it cannot drift.
	GC(ctx context.Context, live func(domain.BlobRef) bool) (int64, error)
}
