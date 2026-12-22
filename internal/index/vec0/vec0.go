// Package vec0 is Newton's optional sqlite-vec adapter (ADR-003). The
// `embedding` table remains the system of record; the vec0 virtual table and
// its row map are derived and rebuilt from it. It is selected only when
// index.vector_backend = "vec0".
package vec0

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"sync"

	_ "modernc.org/sqlite/vec"

	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// BackendName is reported by Stats and doctor.
const BackendName = "vec0"

// Index is a disk-backed vec0 adapter keyed by embedder identity and dimension.
type Index struct {
	db *sqlite.DB

	mu       sync.RWMutex
	identity ports.EmbedderIdentity
	rows     int
}

var _ ports.VectorIndex = (*Index)(nil)

// New returns a vec0 index over db. Ensure builds its derived table.
func New(db *sqlite.DB) *Index { return &Index{db: db} }

func tableName(dim int) string { return fmt.Sprintf("vec_d%d", dim) }

// Ensure validates identity and rebuilds the derived table from embedding rows.
func (v *Index) Ensure(ctx context.Context, identity ports.EmbedderIdentity) error {
	if !identity.Valid() {
		return domain.E(domain.CodeValidation, "vec0 index: incomplete embedder identity").
			WithDetail("model=%q revision=%q dim=%d modality=%q",
				identity.Model, identity.Revision, identity.Dim, identity.Modality)
	}
	v.mu.Lock()
	v.identity = identity
	v.rows = 0
	v.mu.Unlock()
	_, err := v.Rebuild(ctx)
	return err
}

// Rebuild drops and recreates the derived vec0 table from the authoritative
// embedding table for the current identity.
func (v *Index) Rebuild(ctx context.Context) (ports.VectorStats, error) {
	if err := ctx.Err(); err != nil {
		return ports.VectorStats{}, domain.E(domain.CodeCanceled, "vec0 index: context done").WithCause(err)
	}
	v.mu.RLock()
	identity := v.identity
	v.mu.RUnlock()
	if !identity.Valid() {
		return ports.VectorStats{}, domain.E(domain.CodeInternal, "vec0 index: Ensure has not run")
	}
	records, err := v.db.Embeddings().Load(ctx, identity, nil)
	if err != nil {
		return ports.VectorStats{}, err
	}
	table := tableName(identity.Dim)
	err = v.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if _, err := v.db.ExecContext(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
			return domain.E(domain.CodeInternal, "drop %s: %v", table, err).WithCause(err)
		}
		ddl := fmt.Sprintf(`CREATE VIRTUAL TABLE %s USING vec0(
			embedding float[%d] distance_metric=cosine,
			owner_kind text)`, table, identity.Dim)
		if _, err := v.db.ExecContext(ctx, ddl); err != nil {
			return domain.E(domain.CodeInternal, "create %s: %v", table, err).WithCause(err)
		}
		if _, err := v.db.ExecContext(ctx, `DELETE FROM vec0_map`); err != nil {
			return domain.E(domain.CodeInternal, "clear vec0 map: %v", err).WithCause(err)
		}
		for _, rec := range records {
			if rec.Dim != identity.Dim {
				continue
			}
			res, err := v.db.ExecContext(ctx,
				`INSERT INTO vec0_map(owner_kind, owner_id) VALUES (?, ?)`, rec.OwnerKind, rec.OwnerID)
			if err != nil {
				return domain.E(domain.CodeInternal, "insert vec0 map for %s: %v", rec.OwnerID, err).WithCause(err)
			}
			rowid, err := res.LastInsertId()
			if err != nil {
				return domain.E(domain.CodeInternal, "read vec0 row id: %v", err).WithCause(err)
			}
			if _, err := v.db.ExecContext(ctx,
				fmt.Sprintf(`INSERT INTO %s(rowid, embedding, owner_kind) VALUES (?, ?, ?)`, table),
				rowid, encodeVector(rec.Vector), rec.OwnerKind); err != nil {
				return domain.E(domain.CodeInternal, "insert vec0 row for %s: %v", rec.OwnerID, err).WithCause(err)
			}
		}
		return nil
	})
	if err != nil {
		return ports.VectorStats{}, err
	}
	rows := 0
	for _, rec := range records {
		if rec.Dim == identity.Dim {
			rows++
		}
	}
	v.mu.Lock()
	v.rows = rows
	v.mu.Unlock()
	return v.stats(identity, rows), nil
}

// Upsert writes vectors to the authoritative table and rebuilds the derived
// vec0 table.
func (v *Index) Upsert(ctx context.Context, items []ports.VectorItem) error {
	if len(items) == 0 {
		return nil
	}
	v.mu.RLock()
	identity := v.identity
	v.mu.RUnlock()
	if !identity.Valid() {
		return domain.E(domain.CodeInternal, "vec0 index: Ensure must run before Upsert")
	}
	records := make([]sqlite.EmbeddingRecord, 0, len(items))
	for _, item := range items {
		if len(item.Vector) != identity.Dim {
			return domain.E(domain.CodeValidation,
				"vec0 index: item %s has %d dimensions, identity expects %d",
				item.OwnerID, len(item.Vector), identity.Dim)
		}
		if item.OwnerKind == "" {
			return domain.E(domain.CodeValidation, "vec0 index: item %s has no owner kind", item.OwnerID)
		}
		records = append(records, sqlite.EmbeddingRecord{
			OwnerKind: item.OwnerKind, OwnerID: item.OwnerID,
			Modality: identity.Modality, Model: identity.Model, Revision: identity.Revision,
			Dim: identity.Dim, Vector: item.Vector,
			CreatedAt: domain.Millis(v.db.Clock().Now().UnixMilli()),
		})
	}
	if err := v.db.Embeddings().Upsert(ctx, records); err != nil {
		return err
	}
	_, err := v.Rebuild(ctx)
	return err
}

// Delete removes owner vectors from the authoritative table and rebuilds.
func (v *Index) Delete(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	v.mu.RLock()
	identity := v.identity
	v.mu.RUnlock()
	if !identity.Valid() {
		return domain.E(domain.CodeInternal, "vec0 index: Ensure must run before Delete")
	}
	if err := v.db.Embeddings().DeleteForOwners(ctx, identity, ports.OwnerSegment, ids); err != nil {
		return err
	}
	_, err := v.Rebuild(ctx)
	return err
}

// Query runs a vec0 KNN query and then applies the caller's pre-resolved id
// set. ids == nil means every row of the identity; an empty non-nil set means
// no hits.
func (v *Index) Query(ctx context.Context, q ports.VectorQuery) ([]ports.VectorHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "vec0 query: context done").WithCause(err)
	}
	v.mu.RLock()
	identity := v.identity
	v.mu.RUnlock()
	if !identity.Valid() {
		return nil, domain.E(domain.CodeInternal, "vec0 index: Ensure must run before Query")
	}
	if len(q.Vector) != identity.Dim {
		return nil, domain.E(domain.CodeValidation,
			"vec0 query has %d dimensions, index expects %d", len(q.Vector), identity.Dim)
	}
	if q.IDs != nil && len(q.IDs) == 0 {
		return nil, nil
	}
	k := q.K
	if k <= 0 {
		k = 10
	}
	if k > 100 {
		k = 100
	}
	limit := k * 4
	if q.IDs != nil && len(q.IDs) > limit {
		limit = len(q.IDs)
	}
	if limit > 4096 {
		limit = 4096
	}
	allowed := map[string]bool(nil)
	if q.IDs != nil {
		allowed = make(map[string]bool, len(q.IDs))
		for _, id := range q.IDs {
			allowed[id] = true
		}
	}
	table := tableName(identity.Dim)
	query := fmt.Sprintf(`SELECT rowid, distance FROM %s
		WHERE embedding MATCH ? AND k = ?`, table)
	args := []any{encodeVector(q.Vector), limit}
	if q.OwnerKind != "" {
		query += ` AND owner_kind = ?`
		args = append(args, q.OwnerKind)
	}
	query += ` ORDER BY distance`
	rows, err := v.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "vec0 query: %v", err).WithCause(err)
	}
	defer rows.Close()
	type rawHit struct {
		rowid int64
		dist  float64
	}
	var raw []rawHit
	for rows.Next() {
		var h rawHit
		if err := rows.Scan(&h.rowid, &h.dist); err != nil {
			return nil, domain.E(domain.CodeInternal, "scan vec0 hit: %v", err).WithCause(err)
		}
		raw = append(raw, h)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.E(domain.CodeInternal, "read vec0 hits: %v", err).WithCause(err)
	}
	_ = rows.Close()

	// Resolve rowids to owner ids. The map is small and derived, so loading it
	// here keeps the query itself a single vec0 scan.
	mapRows, err := v.db.QueryContext(ctx, `SELECT rowid, owner_id FROM vec0_map`)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "read vec0 map: %v", err).WithCause(err)
	}
	defer mapRows.Close()
	ownerByRow := map[int64]string{}
	for mapRows.Next() {
		var rowid int64
		var ownerID string
		if err := mapRows.Scan(&rowid, &ownerID); err != nil {
			return nil, domain.E(domain.CodeInternal, "scan vec0 map: %v", err).WithCause(err)
		}
		ownerByRow[rowid] = ownerID
	}
	if err := mapRows.Err(); err != nil {
		return nil, domain.E(domain.CodeInternal, "read vec0 map: %v", err).WithCause(err)
	}
	hits := make([]ports.VectorHit, 0, k)
	for _, h := range raw {
		owner, ok := ownerByRow[h.rowid]
		if !ok || allowed != nil && !allowed[owner] {
			continue
		}
		score := 1 - h.dist
		if math.IsNaN(score) || math.IsInf(score, 0) {
			continue
		}
		hits = append(hits, ports.VectorHit{OwnerID: owner, Score: score})
		if len(hits) >= k {
			break
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].OwnerID < hits[j].OwnerID
	})
	for i := range hits {
		hits[i].Rank = i + 1
	}
	return hits, nil
}

// Stats reports the derived table's row count and identity.
func (v *Index) Stats(ctx context.Context) (ports.VectorStats, error) {
	if err := ctx.Err(); err != nil {
		return ports.VectorStats{}, domain.E(domain.CodeCanceled, "vec0 stats: context done").WithCause(err)
	}
	v.mu.RLock()
	identity := v.identity
	rows := v.rows
	v.mu.RUnlock()
	if !identity.Valid() {
		return ports.VectorStats{Backend: BackendName}, nil
	}
	return v.stats(identity, rows), nil
}

func (v *Index) stats(identity ports.EmbedderIdentity, rows int) ports.VectorStats {
	return ports.VectorStats{
		Backend: BackendName, Dim: identity.Dim, Rows: rows,
		Bytes: 0, Identity: identity,
	}
}

func encodeVector(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, f := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}
