// Package blob is Newton's content-addressed artifact store
// (NEWTON_ARCHITECTURE.md §5.4). SQLite holds metadata and vectors; immutable
// bytes live here, sharded by the SHA-256 of their content:
//
//	<root>/ab/cd/abcdef…
//
// The reference is derived from the content, so storing the same bytes twice
// is a dedupe, not a race. Atomicity comes from writing a temp file, syncing
// it, and renaming it into place; the temp file never becomes visible as a
// blob because its name is not a 64-character digest.
package blob

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"newton/internal/domain"
	"newton/internal/ports"
)

// Store is a ports.BlobStore rooted at a directory. It holds no index: the
// filesystem is the index, which is what makes it survive a lost database.
type Store struct {
	root string
}

var _ ports.BlobStore = (*Store)(nil)

// New returns a store rooted at root. The directory is created lazily by Put,
// so constructing a store for a read-only command creates nothing.
func New(root string) *Store { return &Store{root: root} }

// Root returns the directory the store owns.
func (s *Store) Root() string { return s.root }

// Path returns the sharded location of ref: the first two bytes of the digest
// then the next two. Two levels keep directory sizes manageable at 4K scale
// without the inode cost of one directory per blob.
func (s *Store) Path(ref domain.BlobRef) string {
	hex := ref.Hex()
	return filepath.Join(s.root, hex[0:2], hex[2:4], hex)
}

// Put streams r through a SHA-256, writes it to a temp file and renames it into
// place. The content is never buffered whole, so a 4 GB source does not need
// 4 GB of memory.
func (s *Store) Put(ctx context.Context, r io.Reader) (domain.BlobRef, error) {
	if err := ctx.Err(); err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeCanceled, "put blob: context done").WithCause(err)
	}
	if r == nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: nil reader")
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: create store %s", s.root).
			WithCause(err)
	}

	tmp, err := os.CreateTemp(s.root, ".tmp-*")
	if err != nil {
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: create temp file").WithCause(err)
	}
	tmpPath := tmp.Name()
	// removeTemp is best effort: a leftover temp file is invisible to readers
	// and collected by GC, so it must never mask the real error.
	removeTemp := func() { _ = os.Remove(tmpPath) }

	hasher := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(tmp, hasher), &ctxReader{ctx: ctx, r: r})
	if copyErr != nil {
		_ = tmp.Close()
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: read source").WithCause(copyErr)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: sync temp file").WithCause(err)
	}
	if err := tmp.Close(); err != nil {
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: close temp file").WithCause(err)
	}

	var digest [32]byte
	copy(digest[:], hasher.Sum(nil))
	ref := domain.BlobRef{SHA256: digest, Size: size}

	final := s.Path(ref)
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: create shard directory").
			WithCause(err)
	}

	// Dedupe is the normal case. Checking first (rather than relying on the
	// rename) is also what makes this work on Windows, where os.Rename over
	// an existing file fails.
	if info, err := os.Stat(final); err == nil {
		removeTemp()
		if info.Size() != ref.Size {
			return domain.BlobRef{}, domain.E(domain.CodeInternal,
				"blob %s exists with %d bytes, expected %d", ref, info.Size(), ref.Size).
				WithHint("the blob store is corrupt; remove the file and re-ingest the source")
		}
		return ref, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: stat %s", final).WithCause(err)
	}

	if err := os.Rename(tmpPath, final); err != nil {
		// A concurrent writer may have won the race. That is a dedupe, not a
		// failure, as long as the bytes agree.
		if info, statErr := os.Stat(final); statErr == nil && info.Size() == ref.Size {
			removeTemp()
			return ref, nil
		}
		removeTemp()
		return domain.BlobRef{}, domain.E(domain.CodeInternal, "put blob: rename into place").WithCause(err)
	}
	return ref, nil
}

// Open returns the blob's content. The size is checked before the reader is
// handed out: a truncated blob must fail here, not inside FFmpeg.
func (s *Store) Open(ctx context.Context, ref domain.BlobRef) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "open blob: context done").WithCause(err)
	}
	path := s.Path(ref)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, domain.E(domain.CodeNotFound, "blob %s is not in the store", ref)
		}
		return nil, domain.E(domain.CodeInternal, "open blob %s", ref).WithCause(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, domain.E(domain.CodeInternal, "stat blob %s", ref).WithCause(err)
	}
	if info.Size() != ref.Size {
		_ = f.Close()
		return nil, domain.E(domain.CodeInternal,
			"blob %s is %d bytes, expected %d", ref, info.Size(), ref.Size)
	}
	return f, nil
}

// ctxReader turns a canceled context into a read error, so a long Put is
// interruptible without closing the caller's reader.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// String renders the store for diagnostics.
func (s *Store) String() string { return fmt.Sprintf("blob(%s)", s.root) }

// isDigestName reports whether name is a lowercase 64-character hex digest,
// the only file shape that is a blob. Temp files and stray files fail this.
func isDigestName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// blobFile is one file found under the root.
type blobFile struct {
	ref  domain.BlobRef
	path string
}

// scan walks the store, returning blobs and the stale temp files a crashed Put
// may have left behind. A missing root is an empty store, not an error.
func (s *Store) scan(ctx context.Context) ([]blobFile, []string, error) {
	var blobs []blobFile
	var temps []string
	entries := 0
	err := filepath.WalkDir(s.root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		entries++
		if entries%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".tmp-") {
			temps = append(temps, path)
			return nil
		}
		if !isDigestName(name) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		ref, err := domain.ParseBlobRef(name, info.Size())
		if err != nil {
			return err
		}
		blobs = append(blobs, blobFile{ref: ref, path: path})
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, domain.E(domain.CodeCanceled, "scan blobs: context done").WithCause(err)
		}
		return nil, nil, domain.E(domain.CodeInternal, "scan blob store %s", s.root).WithCause(err)
	}
	return blobs, temps, nil
}
