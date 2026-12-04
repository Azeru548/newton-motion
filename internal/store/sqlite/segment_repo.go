package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"newton/internal/domain"
)

// SegmentRepo is the segment tree's persistence (§5.3). Segmentation is a
// replacement operation: re-analysing a reference deletes its segments and
// writes the new tree in one transaction, because a partial tree would make
// ordinals lie.
type SegmentRepo struct {
	db *DB
}

// Segments returns the segment repository.
func (db *DB) Segments() *SegmentRepo { return &SegmentRepo{db: db} }

// ReplaceForReference deletes every segment of refID and inserts segments.
// Both steps run in one transaction, so a failure leaves the previous analysis
// intact rather than half-replaced.
func (r *SegmentRepo) ReplaceForReference(ctx context.Context, refID domain.ReferenceID, segments []domain.Segment) error {
	for _, seg := range segments {
		if err := seg.Validate(); err != nil {
			return err
		}
		if seg.ReferenceID != refID {
			return domain.E(domain.CodeInternal, "segment %s belongs to %s, not %s",
				seg.ID, seg.ReferenceID, refID)
		}
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		const del = `DELETE FROM segment WHERE reference_id = ?`
		if _, err := r.db.writeExec(ctx).ExecContext(ctx, del, refID.String()); err != nil {
			return domain.E(domain.CodeInternal, "clear segments for %s: %v", refID, err).WithCause(err)
		}
		const insert = `INSERT INTO segment (id, reference_id, parent_id, kind, ordinal, start_ms, end_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`
		for _, seg := range segments {
			_, err := r.db.writeExec(ctx).ExecContext(ctx, insert,
				seg.ID,
				seg.ReferenceID.String(),
				nullString(stringPtrOrNil(seg.ParentID)),
				string(seg.Kind),
				seg.Ordinal,
				int64(seg.Range.Start),
				int64(seg.Range.End),
			)
			if err != nil {
				return domain.E(domain.CodeInternal, "insert segment %s: %v", seg.ID, err).WithCause(err)
			}
		}
		return nil
	})
}

// ListForReference returns a reference's segments ordered by kind priority and
// ordinal: the root first, then scenes, then shots. The ordering is explicit so
// callers never depend on insertion order.
func (r *SegmentRepo) ListForReference(ctx context.Context, refID domain.ReferenceID) ([]domain.Segment, error) {
	const q = `SELECT id, reference_id, parent_id, kind, ordinal, start_ms, end_ms
		FROM segment WHERE reference_id = ?
		ORDER BY CASE kind WHEN 'root' THEN 0 WHEN 'scene' THEN 1 WHEN 'shot' THEN 2 ELSE 3 END,
			ordinal`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q, refID.String())
	if err != nil {
		return nil, wrapQueryError("list segments", err)
	}
	defer rows.Close()

	var out []domain.Segment
	for rows.Next() {
		seg, err := scanSegment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list segments", err)
	}
	return out, nil
}

// Get loads one segment.
func (r *SegmentRepo) Get(ctx context.Context, id string) (domain.Segment, error) {
	const q = `SELECT id, reference_id, parent_id, kind, ordinal, start_ms, end_ms
		FROM segment WHERE id = ?`
	seg, err := scanSegment(r.db.readExec(ctx).QueryRowContext(ctx, q, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Segment{}, domain.E(domain.CodeNotFound, "segment %s does not exist", id)
		}
		return domain.Segment{}, err
	}
	return seg, nil
}

// CountForReference reports how many segments a reference has, which is what
// makes "already analysed" cheap to check.
func (r *SegmentRepo) CountForReference(ctx context.Context, refID domain.ReferenceID) (int, error) {
	var n int
	const q = `SELECT COUNT(*) FROM segment WHERE reference_id = ?`
	if err := r.db.readExec(ctx).QueryRowContext(ctx, q, refID.String()).Scan(&n); err != nil {
		return 0, wrapQueryError("count segments", err)
	}
	return n, nil
}

func scanSegment(row rowScanner) (domain.Segment, error) {
	var (
		seg      domain.Segment
		id       string
		refID    string
		parentID sql.NullString
		kind     string
		ordinal  int64
		startMS  int64
		endMS    int64
	)
	if err := row.Scan(&id, &refID, &parentID, &kind, &ordinal, &startMS, &endMS); err != nil {
		return domain.Segment{}, wrapQueryError("scan segment", err)
	}
	seg.ID = id
	seg.ReferenceID = domain.ReferenceID(refID)
	seg.ParentID = parentID.String
	seg.Kind = domain.SegmentKind(kind)
	seg.Ordinal = int(ordinal)
	seg.Range = domain.TimeRange{Start: domain.Millis(startMS), End: domain.Millis(endMS)}
	return seg, nil
}
