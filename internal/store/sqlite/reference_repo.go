package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// referenceMediaDoc is the JSON shape of reference.media_json. It carries only
// probe facts that are not columns; the queryable ones stay in the v1 columns.
type referenceMediaDoc struct {
	Rotation          int    `json:"rotation"`
	StartTimeMS       int64  `json:"start_time_ms"`
	VariableFrameRate bool   `json:"variable_frame_rate"`
	VideoCodec        string `json:"video_codec,omitempty"`
	AudioCodec        string `json:"audio_codec,omitempty"`
	AudioChannels     int    `json:"audio_channels,omitempty"`
	SampleRate        int    `json:"sample_rate,omitempty"`
	Format            string `json:"format,omitempty"`
	BitRate           int64  `json:"bit_rate,omitempty"`
}

type referenceRightsDoc struct {
	License     string `json:"license"`
	Attribution string `json:"attribution,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
	TermsNote   string `json:"terms_note,omitempty"`
}

// ReferenceRepo is the reference aggregate's persistence (§5.2). It maps rows
// explicitly and decides nothing about ingestion order: that is app's job.
type ReferenceRepo struct {
	db *DB
}

// References returns the reference repository.
func (db *DB) References() *ReferenceRepo { return &ReferenceRepo{db: db} }

const referenceColumns = `id, project_id, kind, source_uri, sha256, bytes,
	duration_ms, fps_num, fps_den, width, height, media_json, status,
	rights_json, created_at`

// Create inserts r. A duplicate (project_id, sha256) is CodeConflict: ingestion
// resolves the existing row first, so a conflict here means a concurrent import
// won the race, and the caller re-reads instead of writing twice.
func (r *ReferenceRepo) Create(ctx context.Context, ref domain.Reference) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	media, err := encodeReferenceMedia(ref.Media)
	if err != nil {
		return err
	}
	rights, err := json.Marshal(referenceRightsDoc{
		License:     ref.Rights.License,
		Attribution: ref.Rights.Attribution,
		SourceURL:   ref.Rights.SourceURL,
		TermsNote:   ref.Rights.TermsNote,
	})
	if err != nil {
		return domain.E(domain.CodeInternal, "encode rights_json: %v", err).WithCause(err)
	}
	const q = `INSERT INTO reference (` + referenceColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err = r.db.writeExec(ctx).ExecContext(ctx, q,
		ref.ID.String(),
		ref.ProjectID.String(),
		string(ref.Kind),
		nullString(stringPtrOrNil(ref.SourceURI)),
		ref.SHA256,
		ref.Bytes,
		nullInt64(millisOrNil(ref.Media.Duration, ref.Media.Duration > 0)),
		nullInt64(rateNum(ref.Media)),
		nullInt64(rateDen(ref.Media)),
		nullInt64(positiveOrNil(ref.Media.Width)),
		nullInt64(positiveOrNil(ref.Media.Height)),
		media,
		string(ref.Status),
		string(rights),
		int64(ref.CreatedAt),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict,
				"reference %s is already registered for this project", ref.SHA256[:12]).
				WithCause(err)
		}
		return domain.E(domain.CodeInternal, "create reference %s: %v", ref.ID, err).WithCause(err)
	}
	return nil
}

// Get loads one reference by id.
func (r *ReferenceRepo) Get(ctx context.Context, id domain.ReferenceID) (domain.Reference, error) {
	const q = `SELECT ` + referenceColumns + ` FROM reference WHERE id = ?`
	ref, err := scanReference(r.db.readExec(ctx).QueryRowContext(ctx, q, id.String()))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Reference{}, domain.E(domain.CodeNotFound, "reference %s does not exist", id).
				WithHint("list references with newton ref list")
		}
		return domain.Reference{}, err
	}
	return ref, nil
}

// GetBySHA loads the reference for content in a project. found is false when
// the project has never seen these bytes, which is what makes `ref add`
// idempotent rather than an error.
func (r *ReferenceRepo) GetBySHA(ctx context.Context, projectID domain.ProjectID, sha string) (domain.Reference, bool, error) {
	const q = `SELECT ` + referenceColumns + ` FROM reference WHERE project_id = ? AND sha256 = ?`
	ref, err := scanReference(r.db.readExec(ctx).QueryRowContext(ctx, q, projectID.String(), sha))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Reference{}, false, nil
		}
		return domain.Reference{}, false, err
	}
	return ref, true, nil
}

// List returns a project's references, newest first. An empty projectID lists
// library-global rows (project_id IS NULL), which is what a library-wide search
// needs.
func (r *ReferenceRepo) List(ctx context.Context, projectID domain.ProjectID) ([]domain.Reference, error) {
	q := `SELECT ` + referenceColumns + ` FROM reference WHERE project_id = ? ORDER BY created_at, id`
	var args []any
	if projectID.IsZero() {
		q = `SELECT ` + referenceColumns + ` FROM reference WHERE project_id IS NULL ORDER BY created_at, id`
	} else {
		args = append(args, projectID.String())
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, wrapQueryError("list references", err)
	}
	defer rows.Close()

	var out []domain.Reference
	for rows.Next() {
		ref, err := scanReference(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list references", err)
	}
	return out, nil
}

// UpdateMedia records a probe result and the status it implies. The JSON and
// the columns are written together so a half-probed row cannot exist.
func (r *ReferenceRepo) UpdateMedia(ctx context.Context, ref domain.Reference) error {
	media, err := encodeReferenceMedia(ref.Media)
	if err != nil {
		return err
	}
	const q = `UPDATE reference SET duration_ms = ?, fps_num = ?, fps_den = ?, width = ?,
		height = ?, media_json = ?, status = ? WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q,
		nullInt64(millisOrNil(ref.Media.Duration, ref.Media.Duration > 0)),
		nullInt64(rateNum(ref.Media)),
		nullInt64(rateDen(ref.Media)),
		nullInt64(positiveOrNil(ref.Media.Width)),
		nullInt64(positiveOrNil(ref.Media.Height)),
		media,
		string(ref.Status),
		ref.ID.String(),
	)
	if err != nil {
		return domain.E(domain.CodeInternal, "update reference %s: %v", ref.ID, err).WithCause(err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return domain.E(domain.CodeNotFound, "reference %s does not exist", ref.ID)
	}
	return nil
}

// SetStatus moves a reference through its lifecycle.
func (r *ReferenceRepo) SetStatus(ctx context.Context, id domain.ReferenceID, status domain.ReferenceStatus) error {
	if !status.Valid() {
		return domain.E(domain.CodeValidation, "reference.status: unknown status %q", status)
	}
	const q = `UPDATE reference SET status = ? WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q, string(status), id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "set reference %s status: %v", id, err).WithCause(err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return domain.E(domain.CodeNotFound, "reference %s does not exist", id)
	}
	return nil
}

// Delete removes a reference. Segments, observations and embeddings that hang
// off it are removed by the schema's cascades (no soft delete, §5.2).
func (r *ReferenceRepo) Delete(ctx context.Context, id domain.ReferenceID) error {
	const q = `DELETE FROM reference WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q, id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "delete reference %s: %v", id, err).WithCause(err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return domain.E(domain.CodeNotFound, "reference %s does not exist", id)
	}
	return nil
}

// Count returns how many references a project has, which doctor and `ref list`
// both want without loading rows.
func (r *ReferenceRepo) Count(ctx context.Context, projectID domain.ProjectID) (int, error) {
	var n int
	const q = `SELECT COUNT(*) FROM reference WHERE project_id = ?`
	if err := r.db.readExec(ctx).QueryRowContext(ctx, q, projectID.String()).Scan(&n); err != nil {
		return 0, wrapQueryError("count references", err)
	}
	return n, nil
}

func encodeReferenceMedia(m domain.MediaInfo) (string, error) {
	raw, err := json.Marshal(referenceMediaDoc{
		Rotation:          m.Rotation,
		StartTimeMS:       int64(m.StartTime),
		VariableFrameRate: m.VariableFrameRate,
		VideoCodec:        m.VideoCodec,
		AudioCodec:        m.AudioCodec,
		AudioChannels:     m.AudioChannels,
		SampleRate:        m.SampleRate,
		Format:            m.Format,
		BitRate:           m.BitRate,
	})
	if err != nil {
		return "", domain.E(domain.CodeInternal, "encode media_json: %v", err).WithCause(err)
	}
	return string(raw), nil
}

func decodeReferenceMedia(raw sql.NullString) (domain.MediaInfo, error) {
	var doc referenceMediaDoc
	if raw.Valid && raw.String != "" {
		if err := json.Unmarshal([]byte(raw.String), &doc); err != nil {
			return domain.MediaInfo{}, domain.E(domain.CodeInternal, "decode media_json: %v", err).WithCause(err)
		}
	}
	return domain.MediaInfo{
		Rotation:          doc.Rotation,
		StartTime:         domain.Millis(doc.StartTimeMS),
		VariableFrameRate: doc.VariableFrameRate,
		VideoCodec:        doc.VideoCodec,
		AudioCodec:        doc.AudioCodec,
		AudioChannels:     doc.AudioChannels,
		SampleRate:        doc.SampleRate,
		Format:            doc.Format,
		BitRate:           doc.BitRate,
	}, nil
}

func scanReference(row rowScanner) (domain.Reference, error) {
	var (
		ref        domain.Reference
		id         string
		projectID  string
		kind       string
		sourceURI  sql.NullString
		durationMS sql.NullInt64
		fpsNum     sql.NullInt64
		fpsDen     sql.NullInt64
		width      sql.NullInt64
		height     sql.NullInt64
		mediaJSON  sql.NullString
		status     string
		rightsJSON string
		createdAt  int64
	)
	if err := row.Scan(&id, &projectID, &kind, &sourceURI, &ref.SHA256, &ref.Bytes,
		&durationMS, &fpsNum, &fpsDen, &width, &height, &mediaJSON, &status,
		&rightsJSON, &createdAt); err != nil {
		return domain.Reference{}, wrapQueryError("scan reference", err)
	}
	media, err := decodeReferenceMedia(mediaJSON)
	if err != nil {
		return domain.Reference{}, err
	}
	if durationMS.Valid {
		media.Duration = domain.Millis(durationMS.Int64)
	}
	if fpsNum.Valid && fpsDen.Valid && fpsDen.Int64 > 0 {
		media.Rate = domain.Rate{Num: fpsNum.Int64, Den: fpsDen.Int64}
	}
	if width.Valid {
		media.Width = int(width.Int64)
	}
	if height.Valid {
		media.Height = int(height.Int64)
	}

	var rights referenceRightsDoc
	if rightsJSON != "" {
		if err := json.Unmarshal([]byte(rightsJSON), &rights); err != nil {
			return domain.Reference{}, domain.E(domain.CodeInternal, "decode rights_json: %v", err).WithCause(err)
		}
	}
	ref.ID = domain.ReferenceID(id)
	ref.ProjectID = domain.ProjectID(projectID)
	ref.Kind = domain.ReferenceKind(kind)
	ref.SourceURI = sourceURI.String
	ref.Media = media
	ref.Status = domain.ReferenceStatus(status)
	ref.Rights = domain.Rights{
		License:     rights.License,
		Attribution: rights.Attribution,
		SourceURL:   rights.SourceURL,
		TermsNote:   rights.TermsNote,
	}
	ref.CreatedAt = domain.Millis(createdAt)
	return ref, nil
}

func rateNum(m domain.MediaInfo) *int64 {
	if m.Rate.Num == 0 || m.Rate.Den == 0 {
		return nil
	}
	n := m.Rate.Num
	return &n
}

func rateDen(m domain.MediaInfo) *int64 {
	if m.Rate.Num == 0 || m.Rate.Den == 0 {
		return nil
	}
	d := m.Rate.Den
	return &d
}

func positiveOrNil(v int) *int64 {
	if v <= 0 {
		return nil
	}
	n := int64(v)
	return &n
}

func millisOrNil(v domain.Millis, ok bool) *int64 {
	if !ok {
		return nil
	}
	n := int64(v)
	return &n
}
