package blob

import (
	"context"
	"os"

	"newton/internal/domain"
)

// Stats describes the store's contents. Orphan counts are only meaningful when
// a liveness predicate is supplied, which doctor does from
// reference.sha256 (decision A6).
type Stats struct {
	Files       int64
	Bytes       int64
	OrphanFiles int64
	OrphanBytes int64
}

// Stats counts blobs and, when live is non-nil, the bytes no database row
// references. Doctor uses it to warn without deleting anything (decision A15).
func (s *Store) Stats(ctx context.Context, live func(domain.BlobRef) bool) (Stats, error) {
	blobs, _, err := s.scan(ctx)
	if err != nil {
		return Stats{}, err
	}
	var stats Stats
	for _, blob := range blobs {
		stats.Files++
		stats.Bytes += blob.ref.Size
		if live != nil && !live(blob.ref) {
			stats.OrphanFiles++
			stats.OrphanBytes += blob.ref.Size
		}
	}
	return stats, nil
}

// GC deletes every blob for which live returns false and reports the bytes
// freed (§6). Liveness is the caller's decision, so the store keeps no refcount
// that could drift from reference.sha256.
//
// Stale temp files from an interrupted Put are also removed: they are not
// blobs, no reader can see them, and leaving them behind grows the store
// silently. Their bytes count as freed.
func (s *Store) GC(ctx context.Context, live func(domain.BlobRef) bool) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, domain.E(domain.CodeCanceled, "gc blobs: context done").WithCause(err)
	}
	if live == nil {
		return 0, domain.E(domain.CodeInternal, "gc blobs: nil live predicate")
	}
	blobs, temps, err := s.scan(ctx)
	if err != nil {
		return 0, err
	}

	var freed int64
	for _, path := range temps {
		info, statErr := os.Stat(path)
		if statErr == nil {
			freed += info.Size()
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return freed, domain.E(domain.CodeInternal, "gc blobs: remove %s", path).WithCause(err)
		}
	}
	for _, blob := range blobs {
		if err := ctx.Err(); err != nil {
			return freed, domain.E(domain.CodeCanceled, "gc blobs: context done").WithCause(err)
		}
		if live(blob.ref) {
			continue
		}
		if err := os.Remove(blob.path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return freed, domain.E(domain.CodeInternal, "gc blobs: remove %s", blob.path).WithCause(err)
		}
		freed += blob.ref.Size
	}
	return freed, nil
}
