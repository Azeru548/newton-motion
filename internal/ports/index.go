package ports

import (
	"context"
)

// EmbedderIdentity names the model, revision and shape of an embedding. It is
// part of every vector's identity: rows written by a different model or
// dimension are excluded rather than silently compared (§6, ADR-003).
type EmbedderIdentity struct {
	Model    string
	Revision string
	Dim      int
	Modality string // text|image
}

// Valid reports whether the identity is complete enough to key rows by.
func (i EmbedderIdentity) Valid() bool {
	return i.Model != "" && i.Revision != "" && i.Dim > 0 && i.Modality != ""
}

// Embedder turns text into normalised vectors. Adapters must return exactly
// len(batch) vectors or an error, and must never reorder them (§6).
type Embedder interface {
	Identity() EmbedderIdentity
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// VectorItem is one vector to index. OwnerKind/OwnerID name the row the vector
// belongs to; the port never sees a domain type it would have to interpret.
type VectorItem struct {
	OwnerKind string
	OwnerID   string
	Vector    []float32
}

// VectorQuery is a scored nearest-neighbour request.
//
// IDs is the pre-resolved candidate set: `knowledge` (or, in Phase 1, the
// analysis pipeline) turns filters into SQL and passes the resulting ids. It is
// the only narrowing the exact adapter honours, and nil means "every row for
// this identity" while an empty non-nil slice means "nothing" (§6, revision 2).
type VectorQuery struct {
	Vector    []float32
	K         int
	IDs       []string
	OwnerKind string
}

// VectorHit is one ranked result.
type VectorHit struct {
	OwnerID string
	Score   float64
	Rank    int
}

// VectorStats reports residency so doctor can show the real memory cost.
type VectorStats struct {
	Backend  string
	Dim      int
	Rows     int
	Bytes    int64
	Identity EmbedderIdentity
}

// VectorIndex is the derived, rebuildable vector index (§6, ADR-003). It is not
// the system of record: the `embedding` table is, and Rebuild reloads from it.
type VectorIndex interface {
	Ensure(ctx context.Context, identity EmbedderIdentity) error
	Upsert(ctx context.Context, items []VectorItem) error
	Delete(ctx context.Context, ids []string) error
	Query(ctx context.Context, q VectorQuery) ([]VectorHit, error)
	Rebuild(ctx context.Context) (VectorStats, error)
	Stats(ctx context.Context) (VectorStats, error)
}

// SegmentSource is what the Phase 1 analysis pipeline hands the index: a
// segment's derived text, already composed from its observations.
type SegmentSource interface {
	SegmentText(ctx context.Context, segmentID string) (string, error)
}

// Owner kinds shared by the pipeline and the index, so the strings are defined
// once instead of in two packages that must agree.
const (
	OwnerSegment   = "segment"
	OwnerRecipe    = "recipe"
	OwnerReference = "reference"
)
