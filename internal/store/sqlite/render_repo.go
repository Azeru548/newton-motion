package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"newton/internal/domain"
)

// RenderRepo persists production runs. A row is created before the first frame
// and updated at each stage boundary, so an interrupted run is inspectable
// rather than invisible.
type RenderRepo struct {
	db *DB
}

// Renders returns the render repository.
func (db *DB) Renders() *RenderRepo { return &RenderRepo{db: db} }

// Create inserts a queued render.
func (r *RenderRepo) Create(ctx context.Context, render domain.Render) error {
	if err := render.Validate(); err != nil {
		return err
	}
	spec, err := json.Marshal(render.Spec)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode render spec: %v", err).WithCause(err)
	}
	state := render.State
	if state == "" {
		state = domain.RenderQueued
	}
	const q = `INSERT INTO render (id, project_id, storyboard_id, state, manifest_json,
		output_path, created_at, finished_at, content_hash, spec_json, updated_at)
		VALUES (?, ?, ?, ?, NULL, NULL, ?, NULL, ?, ?, ?)`
	_, err = r.db.writeExec(ctx).ExecContext(ctx, q,
		render.ID.String(), render.ProjectID.String(), render.StoryboardID.String(),
		string(state), render.CreatedAt, render.ContentHash, string(spec), render.CreatedAt)
	if err != nil {
		return domain.E(domain.CodeInternal, "create render %s: %v", render.ID, err).WithCause(err)
	}
	return nil
}

// SetState moves a run to a new state and records a bounded error message.
// Terminal states stamp finished_at.
func (r *RenderRepo) SetState(ctx context.Context, id domain.RenderID, state domain.RenderState, message string) error {
	if !state.Valid() {
		return domain.E(domain.CodeValidation, "render %s: unknown state %q", id, state)
	}
	now := r.db.clock.Now().UnixMilli()
	var finished any
	switch state {
	case domain.RenderSucceeded, domain.RenderFailed, domain.RenderCanceled:
		finished = now
	}
	const q = `UPDATE render SET state = ?, error_text = ?, finished_at = ?, updated_at = ? WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q, string(state),
		nullString(stringPtrOrNil(message)), finished, now, id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "update render %s: %v", id, err).WithCause(err)
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return domain.E(domain.CodeNotFound, "render %s does not exist", id)
	}
	return nil
}

// Finish records a successful output and its manifest.
func (r *RenderRepo) Finish(ctx context.Context, id domain.RenderID,
	manifest domain.RenderManifest, output domain.RenderOutput) error {
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode render manifest: %v", err).WithCause(err)
	}
	rawOutput, err := json.Marshal(output)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode render output: %v", err).WithCause(err)
	}
	now := r.db.clock.Now().UnixMilli()
	const q = `UPDATE render SET state = ?, manifest_json = ?, output_json = ?,
		output_blob = ?, output_bytes = ?, finished_at = ?, updated_at = ? WHERE id = ?`
	result, err := r.db.writeExec(ctx).ExecContext(ctx, q, string(domain.RenderSucceeded),
		string(rawManifest), string(rawOutput), output.SHA256, output.Bytes, now, now, id.String())
	if err != nil {
		return domain.E(domain.CodeInternal, "finish render %s: %v", id, err).WithCause(err)
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return domain.E(domain.CodeNotFound, "render %s does not exist", id)
	}
	return nil
}

// Get loads one render.
func (r *RenderRepo) Get(ctx context.Context, id domain.RenderID) (domain.Render, error) {
	row := r.db.reader.QueryRowContext(ctx, selectRender+` WHERE r.id = ?`, id.String())
	return scanRender(row)
}

// List returns a project's renders newest first. A zero limit means 50.
func (r *RenderRepo) List(ctx context.Context, projectID domain.ProjectID, limit int) ([]domain.Render, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.reader.QueryContext(ctx, selectRender+
		` WHERE r.project_id = ? ORDER BY r.created_at DESC, r.id DESC LIMIT ?`,
		projectID.String(), limit)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "list renders: %v", err).WithCause(err)
	}
	defer rows.Close()
	var out []domain.Render
	for rows.Next() {
		render, err := scanRender(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, render)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.E(domain.CodeInternal, "list renders: %v", err).WithCause(err)
	}
	return out, nil
}

// Latest returns the newest render for a project.
func (r *RenderRepo) Latest(ctx context.Context, projectID domain.ProjectID) (domain.Render, error) {
	row := r.db.reader.QueryRowContext(ctx, selectRender+
		` WHERE r.project_id = ? ORDER BY r.created_at DESC, r.id DESC LIMIT 1`, projectID.String())
	return scanRender(row)
}

const selectRender = `SELECT r.id, r.project_id, r.storyboard_id, r.state,
	r.manifest_json, r.output_path, r.created_at, r.finished_at,
	r.content_hash, r.spec_json, r.output_json, r.output_blob, r.output_bytes,
	r.error_text FROM render r`

type renderScanner interface {
	Scan(dest ...any) error
}

func scanRender(row renderScanner) (domain.Render, error) {
	var (
		render                      domain.Render
		id, projectID, storyboardID string
		state                       string
		manifest, outputPath        sql.NullString
		createdAt                   int64
		finishedAt                  sql.NullInt64
		contentHash, specJSON       string
		outputJSON, outputBlob      sql.NullString
		outputBytes                 sql.NullInt64
		errorText                   sql.NullString
	)
	err := row.Scan(&id, &projectID, &storyboardID, &state, &manifest, &outputPath,
		&createdAt, &finishedAt, &contentHash, &specJSON, &outputJSON, &outputBlob,
		&outputBytes, &errorText)
	if err != nil {
		if err == sql.ErrNoRows {
			return domain.Render{}, domain.E(domain.CodeNotFound, "render was not found")
		}
		return domain.Render{}, domain.E(domain.CodeInternal, "scan render: %v", err).WithCause(err)
	}
	render.ID = domain.RenderID(id)
	render.ProjectID = domain.ProjectID(projectID)
	render.StoryboardID = domain.StoryboardID(storyboardID)
	render.State = domain.RenderState(state)
	render.ContentHash = contentHash
	render.CreatedAt = domain.Millis(createdAt)
	if finishedAt.Valid {
		value := domain.Millis(finishedAt.Int64)
		render.FinishedAt = &value
	}
	if errorText.Valid {
		render.Error = errorText.String
	}
	if specJSON != "" {
		if err := json.Unmarshal([]byte(specJSON), &render.Spec); err != nil {
			return domain.Render{}, domain.E(domain.CodeInternal, "decode render spec: %v", err).WithCause(err)
		}
	}
	if manifest.Valid && manifest.String != "" {
		var decoded domain.RenderManifest
		if err := json.Unmarshal([]byte(manifest.String), &decoded); err != nil {
			return domain.Render{}, domain.E(domain.CodeInternal, "decode render manifest: %v", err).WithCause(err)
		}
		render.Manifest = &decoded
	}
	if outputJSON.Valid && outputJSON.String != "" {
		var decoded domain.RenderOutput
		if err := json.Unmarshal([]byte(outputJSON.String), &decoded); err != nil {
			return domain.Render{}, domain.E(domain.CodeInternal, "decode render output: %v", err).WithCause(err)
		}
		render.Output = &decoded
	}
	return render, nil
}
