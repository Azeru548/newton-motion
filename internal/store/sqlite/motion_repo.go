package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"newton/internal/domain"
)

// PatternFilter narrows motion-pattern retrieval. Zero values mean "any".
type PatternFilter struct {
	ProjectID      domain.ProjectID
	ReferenceID    domain.ReferenceID
	Kind           domain.PatternKind
	BehaviorPrefix string
	MinConfidence  float64
	MinDurationMS  int64
	MaxDurationMS  int64
	Limit          int
	Offset         int
}

// MotionPatternRepo persists extracted evidence. It does not infer anything;
// the extractor owns the rules and this repository owns exact round-tripping.
type MotionPatternRepo struct {
	db *DB
}

// Patterns returns the motion-pattern repository.
func (db *DB) Patterns() *MotionPatternRepo { return &MotionPatternRepo{db: db} }

// ReplaceForReference removes the reference's previous patterns and writes the
// new extraction in one transaction. Re-extraction is a replacement, not an
// accumulation of near-duplicates.
func (r *MotionPatternRepo) ReplaceForReference(ctx context.Context, refID domain.ReferenceID,
	projectID domain.ProjectID, patterns []domain.MotionPattern) error {
	for _, pattern := range patterns {
		if err := pattern.Validate(); err != nil {
			return err
		}
		if pattern.ReferenceID != refID {
			return domain.E(domain.CodeInternal, "pattern %s belongs to %s, not %s",
				pattern.ID, pattern.ReferenceID, refID)
		}
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`DELETE FROM motion_pattern WHERE reference_id = ?`, refID.String()); err != nil {
			return domain.E(domain.CodeInternal, "clear patterns for %s: %v", refID, err).WithCause(err)
		}
		for _, pattern := range patterns {
			if err := r.insert(ctx, projectID, pattern); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *MotionPatternRepo) insert(ctx context.Context, projectID domain.ProjectID, pattern domain.MotionPattern) error {
	evidence, err := json.Marshal(pattern.Evidence)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode evidence for %s: %v", pattern.ID, err).WithCause(err)
	}
	var project any
	if !projectID.IsZero() {
		project = projectID.String()
	}
	const q = `INSERT INTO motion_pattern
		(id, project_id, reference_id, segment_id, kind, behavior, citation, start_ms, end_ms,
		 confidence, basis, extractor, extractor_version, schema_version, evidence_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			project_id = excluded.project_id,
			evidence_json = excluded.evidence_json,
			confidence = excluded.confidence,
			created_at = excluded.created_at`
	if _, err := r.db.writeExec(ctx).ExecContext(ctx, q,
		pattern.ID.String(), project, pattern.ReferenceID.String(), pattern.SegmentID,
		string(pattern.Kind), pattern.Behavior, pattern.Citation,
		int64(pattern.Start), int64(pattern.End), pattern.Confidence, string(pattern.Basis),
		pattern.Extractor, pattern.ExtractorVersion, pattern.SchemaVersion, string(evidence),
		int64(pattern.CreatedAt),
	); err != nil {
		return domain.E(domain.CodeInternal, "insert pattern %s: %v", pattern.ID, err).WithCause(err)
	}
	return nil
}

// Get loads one pattern.
func (r *MotionPatternRepo) Get(ctx context.Context, id domain.PatternID) (domain.MotionPattern, error) {
	const q = `SELECT id, project_id, reference_id, segment_id, kind, behavior, citation,
		start_ms, end_ms, confidence, basis, extractor, extractor_version, schema_version,
		evidence_json, created_at FROM motion_pattern WHERE id = ?`
	row := r.db.readExec(ctx).QueryRowContext(ctx, q, id.String())
	pattern, err := scanPattern(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.MotionPattern{}, domain.E(domain.CodeNotFound, "pattern %s does not exist", id)
		}
		return domain.MotionPattern{}, err
	}
	return pattern, nil
}

// List returns patterns matching the filter, oldest first within a reference.
func (r *MotionPatternRepo) List(ctx context.Context, f PatternFilter) ([]domain.MotionPattern, error) {
	query := `SELECT id, project_id, reference_id, segment_id, kind, behavior, citation,
		start_ms, end_ms, confidence, basis, extractor, extractor_version, schema_version,
		evidence_json, created_at FROM motion_pattern WHERE 1=1`
	var args []any
	if !f.ProjectID.IsZero() {
		query += ` AND (project_id = ? OR project_id IS NULL)`
		args = append(args, f.ProjectID.String())
	}
	if !f.ReferenceID.IsZero() {
		query += ` AND reference_id = ?`
		args = append(args, f.ReferenceID.String())
	}
	if f.Kind != "" {
		query += ` AND kind = ?`
		args = append(args, string(f.Kind))
	}
	if f.BehaviorPrefix != "" {
		query += ` AND behavior LIKE ? ESCAPE '\'`
		args = append(args, escapeLike(f.BehaviorPrefix)+"%")
	}
	if f.MinConfidence > 0 {
		query += ` AND confidence >= ?`
		args = append(args, f.MinConfidence)
	}
	if f.MinDurationMS > 0 {
		query += ` AND (end_ms - start_ms) >= ?`
		args = append(args, f.MinDurationMS)
	}
	if f.MaxDurationMS > 0 {
		query += ` AND (end_ms - start_ms) <= ?`
		args = append(args, f.MaxDurationMS)
	}
	query += ` ORDER BY reference_id, start_ms, kind, behavior, id`
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, f.Limit, max(f.Offset, 0))
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("list motion patterns", err)
	}
	defer rows.Close()
	var out []domain.MotionPattern
	for rows.Next() {
		pattern, err := scanPattern(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pattern)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list motion patterns", err)
	}
	return out, nil
}

// CountForReference reports how many patterns an extraction left behind.
func (r *MotionPatternRepo) CountForReference(ctx context.Context, refID domain.ReferenceID) (int, error) {
	var n int
	if err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM motion_pattern WHERE reference_id = ?`, refID.String()).Scan(&n); err != nil {
		return 0, wrapQueryError("count motion patterns", err)
	}
	return n, nil
}

// PrimitiveRepo persists the code catalogue as a queryable snapshot.
type PrimitiveRepo struct {
	db *DB
}

// Primitives returns the primitive-catalogue repository.
func (db *DB) Primitives() *PrimitiveRepo { return &PrimitiveRepo{db: db} }

// Sync writes the catalogue, updating only entries whose version or definition
// changed. It returns how many rows were inserted or updated.
func (r *PrimitiveRepo) Sync(ctx context.Context, primitives []domain.Primitive, now domain.Millis) (int, error) {
	changed := 0
	err := r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		for _, primitive := range primitives {
			raw, err := json.Marshal(primitive)
			if err != nil {
				return domain.E(domain.CodeInternal, "encode primitive %s: %v", primitive.Name, err).WithCause(err)
			}
			var version, definition string
			err = r.db.readExec(ctx).QueryRowContext(ctx,
				`SELECT version, definition_json FROM motion_primitive WHERE name = ?`,
				primitive.Name).Scan(&version, &definition)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return wrapQueryError("read primitive", err)
			}
			if err == nil && version == primitive.Version && definition == string(raw) {
				continue
			}
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`INSERT INTO motion_primitive (name, version, grp, definition_json, synced_at)
				 VALUES (?, ?, ?, ?, ?)
				 ON CONFLICT (name) DO UPDATE SET
					version = excluded.version, grp = excluded.grp,
					definition_json = excluded.definition_json, synced_at = excluded.synced_at`,
				primitive.Name, primitive.Version, string(primitive.Group), string(raw), int64(now),
			); err != nil {
				return domain.E(domain.CodeInternal, "sync primitive %s: %v", primitive.Name, err).WithCause(err)
			}
			changed++
		}
		return nil
	})
	return changed, err
}

// List returns the persisted catalogue in name order.
func (r *PrimitiveRepo) List(ctx context.Context) ([]domain.Primitive, error) {
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT definition_json FROM motion_primitive ORDER BY name`)
	if err != nil {
		return nil, wrapQueryError("list primitives", err)
	}
	defer rows.Close()
	var out []domain.Primitive
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapQueryError("scan primitive", err)
		}
		var primitive domain.Primitive
		if err := json.Unmarshal([]byte(raw), &primitive); err != nil {
			return nil, domain.E(domain.CodeInternal, "decode primitive: %v", err).WithCause(err)
		}
		out = append(out, primitive)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list primitives", err)
	}
	return out, nil
}

// Get returns one persisted primitive.
func (r *PrimitiveRepo) Get(ctx context.Context, name string) (domain.Primitive, error) {
	var raw string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT definition_json FROM motion_primitive WHERE name = ?`, name).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Primitive{}, domain.E(domain.CodeNotFound, "primitive %q does not exist", name)
		}
		return domain.Primitive{}, wrapQueryError("get primitive", err)
	}
	var primitive domain.Primitive
	if err := json.Unmarshal([]byte(raw), &primitive); err != nil {
		return domain.Primitive{}, domain.E(domain.CodeInternal, "decode primitive: %v", err).WithCause(err)
	}
	return primitive, nil
}

func scanPattern(row rowScanner) (domain.MotionPattern, error) {
	var (
		pattern   domain.MotionPattern
		id        string
		project   sql.NullString
		reference string
		kind      string
		basis     string
		evidence  string
		start     int64
		end       int64
		created   int64
		schema    int64
	)
	if err := row.Scan(&id, &project, &reference, &pattern.SegmentID, &kind, &pattern.Behavior,
		&pattern.Citation, &start, &end, &pattern.Confidence, &basis, &pattern.Extractor,
		&pattern.ExtractorVersion, &schema, &evidence, &created); err != nil {
		return domain.MotionPattern{}, wrapQueryError("scan motion pattern", err)
	}
	pattern.ID = domain.PatternID(id)
	pattern.ReferenceID = domain.ReferenceID(reference)
	pattern.Kind = domain.PatternKind(kind)
	pattern.Basis = domain.PatternBasis(basis)
	pattern.Start = domain.Millis(start)
	pattern.End = domain.Millis(end)
	pattern.SchemaVersion = int(schema)
	pattern.CreatedAt = domain.Millis(created)
	if err := json.Unmarshal([]byte(evidence), &pattern.Evidence); err != nil {
		return domain.MotionPattern{}, domain.E(domain.CodeInternal, "decode pattern evidence: %v", err).WithCause(err)
	}
	return pattern, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
