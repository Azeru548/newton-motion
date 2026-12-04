package sqlite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"math"

	"newton/internal/domain"
	"newton/internal/ports"
)

// EmbeddingRecord is one row of the authoritative vector table (§5.3). The
// vector stays float32 little-endian on disk, which is the format the exact
// adapter reads back into its resident matrix.
type EmbeddingRecord struct {
	OwnerKind string
	OwnerID   string
	Modality  string
	Model     string
	Revision  string
	Dim       int
	Vector    []float32
	CreatedAt domain.Millis
}

// EmbeddingRepo persists vectors. It is the system of record for vector search;
// every index adapter derives from it (§6, ADR-003).
type EmbeddingRepo struct {
	db *DB
}

// Embeddings returns the embedding repository.
func (db *DB) Embeddings() *EmbeddingRepo { return &EmbeddingRepo{db: db} }

// Upsert writes records for one embedder identity. A row with the same
// (owner, modality, model, revision) is replaced, so re-embedding after an
// analysis rerun does not accumulate history.
func (r *EmbeddingRepo) Upsert(ctx context.Context, records []EmbeddingRecord) error {
	for _, rec := range records {
		if rec.OwnerKind == "" || rec.OwnerID == "" {
			return domain.E(domain.CodeValidation, "embedding: owner kind and id are required")
		}
		if rec.Model == "" || rec.Revision == "" {
			return domain.E(domain.CodeValidation, "embedding: model and revision are required")
		}
		if rec.Dim <= 0 || len(rec.Vector) != rec.Dim {
			return domain.E(domain.CodeValidation,
				"embedding: dim %d does not match vector length %d", rec.Dim, len(rec.Vector))
		}
		for _, v := range rec.Vector {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return domain.E(domain.CodeValidation, "embedding: vector contains a non-finite value")
			}
		}
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		const q = `INSERT INTO embedding
			(owner_kind, owner_id, modality, model, revision, dim, vector, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (owner_kind, owner_id, modality, model, revision) DO UPDATE SET
				dim        = excluded.dim,
				vector     = excluded.vector,
				created_at = excluded.created_at`
		for _, rec := range records {
			_, err := r.db.writeExec(ctx).ExecContext(ctx, q,
				rec.OwnerKind, rec.OwnerID, rec.Modality, rec.Model, rec.Revision,
				rec.Dim, encodeVector(rec.Vector), int64(rec.CreatedAt),
			)
			if err != nil {
				return domain.E(domain.CodeInternal, "upsert embedding for %s: %v", rec.OwnerID, err).WithCause(err)
			}
		}
		return nil
	})
}

// DeleteForOwners removes the vectors of the given owners for an identity. An
// empty owner list is a no-op rather than "delete everything", matching the
// index contract that an empty id set means nothing.
func (r *EmbeddingRepo) DeleteForOwners(ctx context.Context, identity ports.EmbedderIdentity, ownerKind string, ownerIDs []string) error {
	if len(ownerIDs) == 0 {
		return nil
	}
	query := `DELETE FROM embedding WHERE owner_kind = ? AND modality = ? AND model = ? AND revision = ? AND owner_id IN (`
	args := []any{ownerKind, identity.Modality, identity.Model, identity.Revision}
	for i, id := range ownerIDs {
		if i > 0 {
			query += ", "
		}
		query += "?"
		args = append(args, id)
	}
	query += ")"
	if _, err := r.db.writeExec(ctx).ExecContext(ctx, query, args...); err != nil {
		return domain.E(domain.CodeInternal, "delete embeddings: %v", err).WithCause(err)
	}
	return nil
}

// Load returns the vectors for one identity, optionally restricted to an owner
// id set. ownerIDs == nil means every row for the identity; an empty non-nil
// slice means nothing, which is the contract ports.VectorQuery relies on.
func (r *EmbeddingRepo) Load(ctx context.Context, identity ports.EmbedderIdentity, ownerIDs []string) ([]EmbeddingRecord, error) {
	if ownerIDs != nil && len(ownerIDs) == 0 {
		return nil, nil
	}
	query := `SELECT owner_kind, owner_id, modality, model, revision, dim, vector, created_at
		FROM embedding WHERE modality = ? AND model = ? AND revision = ?`
	args := []any{identity.Modality, identity.Model, identity.Revision}
	if ownerIDs != nil {
		query += " AND owner_id IN ("
		for i, id := range ownerIDs {
			if i > 0 {
				query += ", "
			}
			query += "?"
			args = append(args, id)
		}
		query += ")"
	}
	query += " ORDER BY owner_id"

	rows, err := r.db.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("load embeddings", err)
	}
	defer rows.Close()

	var out []EmbeddingRecord
	for rows.Next() {
		var (
			rec     EmbeddingRecord
			raw     []byte
			created int64
			dim     int64
		)
		if err := rows.Scan(&rec.OwnerKind, &rec.OwnerID, &rec.Modality, &rec.Model,
			&rec.Revision, &dim, &raw, &created); err != nil {
			return nil, wrapQueryError("scan embedding", err)
		}
		if len(raw) != int(dim)*4 {
			return nil, domain.E(domain.CodeInternal,
				"embedding %s: blob is %d bytes, dim %d needs %d", rec.OwnerID, len(raw), dim, dim*4)
		}
		rec.Dim = int(dim)
		rec.Vector = decodeVector(raw, int(dim))
		rec.CreatedAt = domain.Millis(created)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("load embeddings", err)
	}
	return out, nil
}

// Count reports how many vectors an identity has.
func (r *EmbeddingRepo) Count(ctx context.Context, identity ports.EmbedderIdentity) (int, error) {
	var n int
	const q = `SELECT COUNT(*) FROM embedding WHERE modality = ? AND model = ? AND revision = ?`
	if err := r.db.reader.QueryRowContext(ctx, q, identity.Modality, identity.Model, identity.Revision).Scan(&n); err != nil {
		return 0, wrapQueryError("count embeddings", err)
	}
	return n, nil
}

func encodeVector(vec []float32) []byte {
	out := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(v))
	}
	return out
}

func decodeVector(raw []byte, dim int) []float32 {
	out := make([]float32, dim)
	for i := 0; i < dim; i++ {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out
}
