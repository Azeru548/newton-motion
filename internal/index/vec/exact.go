// Package vec is Newton's default vector index: an in-process exact cosine
// scan over the authoritative `embedding` table (ADR-003). There is no recall
// tuning and no staleness, because the matrix is loaded from the same rows the
// rest of the system reads and is rebuilt by reloading them.
//
// The adapter honours an id set, never a predicate. Filtering is SQL's job —
// one explainable implementation instead of one per backend (§6).
package vec

import (
	"context"
	"math"
	"sort"
	"sync"

	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// BackendName is reported by Stats and doctor.
const BackendName = "exact"

// Exact is a resident matrix keyed by embedder identity.
type Exact struct {
	db *sqlite.DB

	mu       sync.RWMutex
	identity ports.EmbedderIdentity
	ids      []string
	kinds    []string
	vectors  []float32
	rows     int
}

var _ ports.VectorIndex = (*Exact)(nil)

// New returns an index over db. It loads nothing until Ensure.
func New(db *sqlite.DB) *Exact { return &Exact{db: db} }

// Ensure loads the matrix for identity. Loading at open time is what makes the
// first query cheap (§6); a reload from a different identity replaces the
// matrix rather than mixing dimensions.
func (e *Exact) Ensure(ctx context.Context, identity ports.EmbedderIdentity) error {
	if !identity.Valid() {
		return domain.E(domain.CodeValidation, "vector index: incomplete embedder identity").
			WithDetail("model=%q revision=%q dim=%d modality=%q",
				identity.Model, identity.Revision, identity.Dim, identity.Modality)
	}
	e.mu.Lock()
	e.identity = identity
	e.ids, e.kinds, e.vectors, e.rows = nil, nil, nil, 0
	e.mu.Unlock()
	_, err := e.Rebuild(ctx)
	return err
}

// Rebuild reloads every row for the current identity. It reads the embedding
// table only, so it is safe to run at any time and is what
// `newton index rebuild` would call.
func (e *Exact) Rebuild(ctx context.Context) (ports.VectorStats, error) {
	e.mu.RLock()
	identity := e.identity
	e.mu.RUnlock()
	if !identity.Valid() {
		return ports.VectorStats{}, domain.E(domain.CodeInternal, "vector index: Ensure has not run")
	}
	records, err := e.db.Embeddings().Load(ctx, identity, nil)
	if err != nil {
		return ports.VectorStats{}, err
	}
	ids := make([]string, 0, len(records))
	kinds := make([]string, 0, len(records))
	vectors := make([]float32, 0, len(records)*identity.Dim)
	for _, rec := range records {
		// A row of a different dimension belongs to a different identity in
		// practice; exclude it instead of mis-indexing it.
		if rec.Dim != identity.Dim {
			continue
		}
		ids = append(ids, rec.OwnerID)
		kinds = append(kinds, rec.OwnerKind)
		vectors = append(vectors, rec.Vector...)
	}
	e.mu.Lock()
	e.ids, e.kinds, e.vectors = ids, kinds, vectors
	e.rows = len(ids)
	e.mu.Unlock()
	return e.stats(identity, len(ids)), nil
}

// Upsert writes vectors to the authoritative table and updates the resident
// view. The row is written first: a crash between the two costs a reload, never
// correctness (§6).
func (e *Exact) Upsert(ctx context.Context, items []ports.VectorItem) error {
	if len(items) == 0 {
		return nil
	}
	e.mu.RLock()
	identity := e.identity
	e.mu.RUnlock()
	if !identity.Valid() {
		return domain.E(domain.CodeInternal, "vector index: Ensure must run before Upsert")
	}
	records := make([]sqlite.EmbeddingRecord, 0, len(items))
	for _, item := range items {
		if len(item.Vector) != identity.Dim {
			return domain.E(domain.CodeValidation,
				"vector index: item %s has %d dimensions, identity expects %d",
				item.OwnerID, len(item.Vector), identity.Dim)
		}
		if item.OwnerKind == "" {
			return domain.E(domain.CodeValidation, "vector index: item %s has no owner kind", item.OwnerID)
		}
		records = append(records, sqlite.EmbeddingRecord{
			OwnerKind: item.OwnerKind,
			OwnerID:   item.OwnerID,
			Modality:  identity.Modality,
			Model:     identity.Model,
			Revision:  identity.Revision,
			Dim:       identity.Dim,
			Vector:    item.Vector,
			CreatedAt: domain.Millis(e.db.Clock().Now().UnixMilli()),
		})
	}
	if err := e.db.Embeddings().Upsert(ctx, records); err != nil {
		return err
	}
	_, err := e.Rebuild(ctx)
	return err
}

// Delete removes vectors from the table and the resident view.
func (e *Exact) Delete(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	e.mu.RLock()
	identity := e.identity
	e.mu.RUnlock()
	if !identity.Valid() {
		return domain.E(domain.CodeInternal, "vector index: Ensure must run before Delete")
	}
	if err := e.db.Embeddings().DeleteForOwners(ctx, identity, ports.OwnerSegment, ids); err != nil {
		return err
	}
	_, err := e.Rebuild(ctx)
	return err
}

// Query ranks the candidate set by cosine similarity. IDs == nil means every
// row of this identity; an empty non-nil set means nothing, which is the port's
// contract and the reason a filter that matches no rows returns no hits instead
// of the whole library.
func (e *Exact) Query(ctx context.Context, q ports.VectorQuery) ([]ports.VectorHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "vector query: context done").WithCause(err)
	}
	e.mu.RLock()
	identity := e.identity
	dim := identity.Dim
	ids := e.ids
	kinds := e.kinds
	vectors := e.vectors
	e.mu.RUnlock()

	if !identity.Valid() {
		return nil, domain.E(domain.CodeInternal, "vector index: Ensure must run before Query")
	}
	if len(q.Vector) != dim {
		return nil, domain.E(domain.CodeValidation,
			"vector query has %d dimensions, index expects %d", len(q.Vector), dim)
	}
	if len(q.IDs) == 0 && q.IDs != nil {
		return nil, nil
	}
	allowed := map[string]bool(nil)
	if q.IDs != nil {
		allowed = make(map[string]bool, len(q.IDs))
		for _, id := range q.IDs {
			allowed[id] = true
		}
	}

	norm := math.Sqrt(dot(q.Vector, q.Vector))
	hits := make([]ports.VectorHit, 0, len(ids))
	for i, id := range ids {
		if allowed != nil && !allowed[id] {
			continue
		}
		if q.OwnerKind != "" && kinds[i] != q.OwnerKind {
			continue
		}
		vec := vectors[i*dim : (i+1)*dim]
		denom := norm * math.Sqrt(dot(vec, vec))
		if denom == 0 {
			continue
		}
		hits = append(hits, ports.VectorHit{OwnerID: id, Score: dot(q.Vector, vec) / denom})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].OwnerID < hits[j].OwnerID // deterministic ties
	})
	k := q.K
	if k <= 0 {
		k = 10
	}
	if k > 100 {
		k = 100
	}
	if len(hits) > k {
		hits = hits[:k]
	}
	for i := range hits {
		hits[i].Rank = i + 1
	}
	return hits, nil
}

// Stats reports the resident matrix so doctor can show its real cost.
func (e *Exact) Stats(ctx context.Context) (ports.VectorStats, error) {
	if err := ctx.Err(); err != nil {
		return ports.VectorStats{}, domain.E(domain.CodeCanceled, "vector stats: context done").WithCause(err)
	}
	e.mu.RLock()
	identity := e.identity
	rows := e.rows
	e.mu.RUnlock()
	if !identity.Valid() {
		return ports.VectorStats{Backend: BackendName}, nil
	}
	return e.stats(identity, rows), nil
}

func (e *Exact) stats(identity ports.EmbedderIdentity, rows int) ports.VectorStats {
	bytes := int64(rows) * int64(identity.Dim) * 4
	// ids, kinds and slice headers are the other resident cost; reporting the
	// estimate beats reporting only the matrix and being wrong by ~20%.
	bytes += int64(rows) * 48
	return ports.VectorStats{
		Backend:  BackendName,
		Dim:      identity.Dim,
		Rows:     rows,
		Bytes:    bytes,
		Identity: identity,
	}
}

func dot(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
