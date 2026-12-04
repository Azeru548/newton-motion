package sqlite

import (
	"context"
	"database/sql"

	"newton/internal/domain"
)

// ObservationRepo is the typed-fact store (§5.3). The unique key
// (segment_id, kind, extractor, extractor_version) is what makes a re-run an
// upsert: the same extractor at the same version replaces its own row and never
// accumulates duplicates.
type ObservationRepo struct {
	db *DB
}

// Observations returns the observation repository.
func (db *DB) Observations() *ObservationRepo { return &ObservationRepo{db: db} }

// Upsert writes observations, replacing a row with the same
// (segment, kind, extractor, version) key.
func (r *ObservationRepo) Upsert(ctx context.Context, observations []domain.Observation) error {
	for _, obs := range observations {
		if err := obs.Validate(); err != nil {
			return err
		}
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		const q = `INSERT INTO observation
			(segment_id, kind, schema_version, payload_json, confidence, extractor, extractor_version, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (segment_id, kind, extractor, extractor_version) DO UPDATE SET
				schema_version = excluded.schema_version,
				payload_json   = excluded.payload_json,
				confidence     = excluded.confidence,
				created_at     = excluded.created_at`
		for _, obs := range observations {
			_, err := r.db.writeExec(ctx).ExecContext(ctx, q,
				obs.SegmentID,
				string(obs.Kind),
				obs.SchemaVersion,
				string(obs.Payload),
				obs.Confidence,
				obs.Extractor,
				obs.ExtractorVersion,
				int64(obs.CreatedAt),
			)
			if err != nil {
				return domain.E(domain.CodeInternal, "upsert observation for %s: %v", obs.SegmentID, err).WithCause(err)
			}
		}
		return nil
	})
}

// ListForSegments returns every observation of the given segments, ordered by
// segment then kind so output is stable.
func (r *ObservationRepo) ListForSegments(ctx context.Context, segmentIDs []string) ([]domain.Observation, error) {
	if len(segmentIDs) == 0 {
		return nil, nil
	}
	// The id set is small (a shot plus its neighbours); building the IN list
	// explicitly keeps the query plan obvious and avoids a driver quirk with
	// variadic slice expansion.
	query := `SELECT id, segment_id, kind, schema_version, payload_json, confidence,
		extractor, extractor_version, created_at
		FROM observation WHERE segment_id IN (`
	args := make([]any, 0, len(segmentIDs))
	for i, id := range segmentIDs {
		if i > 0 {
			query += ", "
		}
		query += "?"
		args = append(args, id)
	}
	query += ") ORDER BY segment_id, kind, extractor"

	rows, err := r.db.readExec(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("list observations", err)
	}
	defer rows.Close()

	var out []domain.Observation
	for rows.Next() {
		obs, err := scanObservation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, obs)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list observations", err)
	}
	return out, nil
}

// ListForReference returns every observation of a reference by joining its
// segments. Used by `ref show` and by the index rebuild.
func (r *ObservationRepo) ListForReference(ctx context.Context, refID domain.ReferenceID) ([]domain.Observation, error) {
	const q = `SELECT o.id, o.segment_id, o.kind, o.schema_version, o.payload_json,
			o.confidence, o.extractor, o.extractor_version, o.created_at
		FROM observation o
		JOIN segment s ON s.id = o.segment_id
		WHERE s.reference_id = ?
		ORDER BY s.ordinal, o.kind, o.extractor`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q, refID.String())
	if err != nil {
		return nil, wrapQueryError("list reference observations", err)
	}
	defer rows.Close()

	var out []domain.Observation
	for rows.Next() {
		obs, err := scanObservation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, obs)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list reference observations", err)
	}
	return out, nil
}

// DeleteForSegment removes one segment's observations. Replacing a segment tree
// already cascades; this exists for a stage that recomputes one kind.
func (r *ObservationRepo) DeleteForSegment(ctx context.Context, segmentID string, kind domain.ObservationKind) error {
	const q = `DELETE FROM observation WHERE segment_id = ? AND kind = ?`
	if _, err := r.db.writeExec(ctx).ExecContext(ctx, q, segmentID, string(kind)); err != nil {
		return domain.E(domain.CodeInternal, "delete observations for %s: %v", segmentID, err).WithCause(err)
	}
	return nil
}

func scanObservation(row rowScanner) (domain.Observation, error) {
	var (
		obs       domain.Observation
		payload   string
		kind      string
		extractor string
		version   string
		createdAt int64
		schemaVer int64
	)
	if err := row.Scan(&obs.ID, &obs.SegmentID, &kind, &schemaVer, &payload,
		&obs.Confidence, &extractor, &version, &createdAt); err != nil {
		return domain.Observation{}, wrapQueryError("scan observation", err)
	}
	obs.Kind = domain.ObservationKind(kind)
	obs.SchemaVersion = int(schemaVer)
	obs.Payload = []byte(payload)
	obs.Extractor = extractor
	obs.ExtractorVersion = version
	obs.CreatedAt = domain.Millis(createdAt)
	return obs, nil
}
