package domain

import (
	"encoding/hex"
	"strings"
)

// BlobRef identifies a content-addressed blob by the SHA-256 of its bytes and
// its size. It is a value type: no I/O, no filesystem knowledge.
type BlobRef struct {
	SHA256 [32]byte
	Size   int64
}

// Hex returns the lowercase hex digest.
func (b BlobRef) Hex() string { return hex.EncodeToString(b.SHA256[:]) }

// String returns "sha256:<hex>".
func (b BlobRef) String() string { return "sha256:" + b.Hex() }

// ParseBlobRef parses a hex digest, with or without the "sha256:" prefix, and
// requires a non-negative size.
func ParseBlobRef(s string, size int64) (BlobRef, error) {
	h := strings.TrimPrefix(s, "sha256:")
	if len(h) != 64 {
		return BlobRef{}, E(CodeValidation, "invalid blob digest %q", s).
			WithDetail("expected 64 hex characters, got %d", len(h))
	}
	var ref BlobRef
	if _, err := hex.Decode(ref.SHA256[:], []byte(h)); err != nil {
		return BlobRef{}, E(CodeValidation, "invalid blob digest %q", s).
			WithDetail("not hexadecimal")
	}
	if size < 0 {
		return BlobRef{}, E(CodeValidation, "invalid blob size %d", size).
			WithDetail("size must be non-negative")
	}
	ref.Size = size
	return ref, nil
}
