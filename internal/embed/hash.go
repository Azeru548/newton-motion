// Package embed holds embedding adapters. Phase 1 ships one deterministic
// lexical embedder so retrieval can be exercised end to end with no network and
// no model; hosted embedders arrive in Phase 2 behind the same port.
package embed

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"unicode"

	"newton/internal/domain"
	"newton/internal/ports"
)

// hashVersion is part of the identity, so changing the algorithm invalidates
// old rows instead of silently comparing incompatible vectors.
const hashVersion = "1"

// Hash is a feature-hashing embedder over words and character trigrams. It is
// deterministic across runs and platforms (FNV-1a, fixed dim), which is what
// golden retrieval tests need.
//
// It is deliberately not a semantic model: "fast zoom" and "quick push-in"
// share no tokens, so exact-vector retrieval over it is lexical. The port and
// the identity column are the upgrade path — a hosted embedder replaces this
// value, and rows from the old model are excluded rather than mixed.
type Hash struct {
	dim int
}

var _ ports.Embedder = (*Hash)(nil)

// DefaultDim is the default vector size. 256 dimensions is enough to keep hash
// collisions rare on shot-length text while staying tiny in memory.
const DefaultDim = 256

// NewHash returns a hash embedder of the given dimension (DefaultDim when 0).
func NewHash(dim int) *Hash {
	if dim <= 0 {
		dim = DefaultDim
	}
	return &Hash{dim: dim}
}

// Identity names the embedder for the embedding table.
func (h *Hash) Identity() ports.EmbedderIdentity {
	return ports.EmbedderIdentity{
		Model:    "newton-hash",
		Revision: hashVersion,
		Dim:      h.dim,
		Modality: "text",
	}
}

// Embed hashes every text independently. The result length always equals
// len(texts); an empty text yields a zero vector rather than a missing entry.
func (h *Hash) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "embed: context done").WithCause(err)
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i] = h.vector(text)
	}
	return out, nil
}

func (h *Hash) vector(text string) []float32 {
	vec := make([]float32, h.dim)
	for _, token := range tokens(text) {
		h.add(vec, token, 1)
		// Character trigrams keep "zoom"/"zooming" near each other and give
		// short tags some overlap.
		runes := []rune(token)
		for i := 0; i+3 <= len(runes); i++ {
			h.add(vec, string(runes[i:i+3]), 0.5)
		}
	}
	normalise(vec)
	return vec
}

func (h *Hash) add(vec []float32, token string, weight float32) {
	sum := fnv.New64a()
	_, _ = sum.Write([]byte(token))
	v := sum.Sum64()
	idx := int(v % uint64(h.dim))
	// The sign is taken from a different bit so two tokens colliding in the
	// bucket do not always reinforce each other.
	if v&(1<<63) != 0 {
		vec[idx] -= weight
	} else {
		vec[idx] += weight
	}
}

func normalise(vec []float32) {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	if sum == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range vec {
		vec[i] *= inv
	}
}

// tokens lowercases and splits on anything that is not a letter or a digit.
func tokens(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := fields[:0]
	for _, field := range fields {
		if field != "" {
			out = append(out, field)
		}
	}
	return out
}
