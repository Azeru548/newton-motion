package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// DirectionRepo persists fully cited creative directions.
type DirectionRepo struct {
	db *DB
}

// Directions returns the creative-direction repository.
func (db *DB) Directions() *DirectionRepo { return &DirectionRepo{db: db} }

// SaveDirection inserts one direction. Ids are immutable; a second insert with
// the same id is a conflict rather than an overwrite.
func (r *DirectionRepo) SaveDirection(ctx context.Context, direction domain.CreativeDirection) error {
	if err := direction.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(direction)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode direction %s: %v", direction.ID, err).WithCause(err)
	}
	_, err = r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO creative_direction
		 (id, project_id, brief_hash, content_hash, document_json, generator, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		direction.ID.String(), direction.ProjectID.String(), direction.BriefHash,
		direction.ContentHash, string(raw), direction.Generator, int64(direction.CreatedAt))
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict, "direction %s already exists", direction.ID).WithCause(err)
		}
		return domain.E(domain.CodeInternal, "insert direction %s: %v", direction.ID, err).WithCause(err)
	}
	return nil
}

// GetDirection loads one direction by id.
func (r *DirectionRepo) GetDirection(ctx context.Context, id domain.DirectionID) (domain.CreativeDirection, error) {
	var raw string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json FROM creative_direction WHERE id = ?`, id.String()).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.CreativeDirection{}, domain.E(domain.CodeNotFound, "direction %s does not exist", id)
		}
		return domain.CreativeDirection{}, wrapQueryError("get direction", err)
	}
	var direction domain.CreativeDirection
	if err := json.Unmarshal([]byte(raw), &direction); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeInternal, "decode direction %s: %v", id, err).WithCause(err)
	}
	if err := direction.Validate(); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeInternal,
			"stored direction %s is invalid: %v", id, err).WithCause(err)
	}
	return direction, nil
}

// LatestDirection returns the newest direction for a project.
func (r *DirectionRepo) LatestDirection(ctx context.Context, projectID domain.ProjectID) (domain.CreativeDirection, error) {
	var raw string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json FROM creative_direction WHERE project_id = ?
		 ORDER BY created_at DESC, id DESC LIMIT 1`, projectID.String()).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.CreativeDirection{}, domain.E(domain.CodeNotFound,
				"project %s has no creative direction", projectID).
				WithHint("run newton direct to generate one")
		}
		return domain.CreativeDirection{}, wrapQueryError("latest direction", err)
	}
	var direction domain.CreativeDirection
	if err := json.Unmarshal([]byte(raw), &direction); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeInternal, "decode latest direction: %v", err).WithCause(err)
	}
	if err := direction.Validate(); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeInternal,
			"stored direction is invalid: %v", err).WithCause(err)
	}
	return direction, nil
}

// StoryboardRepo persists immutable revisions and hash-bound approvals.
type StoryboardRepo struct {
	db *DB
}

// Storyboards returns the storyboard repository.
func (db *DB) Storyboards() *StoryboardRepo { return &StoryboardRepo{db: db} }

// SaveRevision appends one revision. The repository owns revision numbering and
// supersedes prior non-rejected revisions in the same transaction. The caller's
// Revision, CreatedAt and UpdatedAt are set to the stored values.
func (r *StoryboardRepo) SaveRevision(ctx context.Context, storyboard *domain.Storyboard) error {
	if storyboard == nil {
		return domain.E(domain.CodeInternal, "save storyboard: nil storyboard")
	}
	if storyboard.ID.IsZero() {
		storyboard.ID = domain.NewStoryboardID()
	}
	if storyboard.Status == "" {
		storyboard.Status = domain.StoryboardDraft
	}
	hash, err := storyboard.Graph.GraphHash()
	if err != nil {
		return err
	}
	storyboard.ContentHash = hash
	if storyboard.SchemaVersion == 0 {
		storyboard.SchemaVersion = domain.StoryboardSchemaVersion
	}

	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		var revision int
		if err := r.db.readExec(ctx).QueryRowContext(ctx,
			`SELECT COALESCE(MAX(revision), 0) FROM storyboard WHERE project_id = ?`,
			storyboard.ProjectID.String()).Scan(&revision); err != nil {
			return wrapQueryError("next storyboard revision", err)
		}
		storyboard.Revision = revision + 1
		if storyboard.CreatedAt == 0 {
			storyboard.CreatedAt = domain.Millis(r.db.clock.Now().UnixMilli())
		}
		if storyboard.UpdatedAt == 0 {
			storyboard.UpdatedAt = storyboard.CreatedAt
		}
		if err := storyboard.Validate(); err != nil {
			return err
		}
		raw, err := json.Marshal(storyboard)
		if err != nil {
			return domain.E(domain.CodeInternal, "encode storyboard %s: %v", storyboard.ID, err).WithCause(err)
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE storyboard SET status = ?, updated_at = ?
			 WHERE project_id = ? AND status <> ?`,
			string(domain.StoryboardSuperseded), int64(storyboard.UpdatedAt),
			storyboard.ProjectID.String(), string(domain.StoryboardRejected)); err != nil {
			return domain.E(domain.CodeInternal, "supersede prior storyboard revisions: %v", err).WithCause(err)
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`INSERT INTO storyboard
			 (id, project_id, revision, document_json, content_hash, status, created_at,
			  direction_id, brief_hash, generator, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			storyboard.ID.String(), storyboard.ProjectID.String(), storyboard.Revision,
			string(raw), storyboard.ContentHash, string(storyboard.Status),
			int64(storyboard.CreatedAt), storyboard.DirectionID.String(),
			storyboard.BriefHash, storyboard.Generator, int64(storyboard.UpdatedAt)); err != nil {
			if isUniqueViolation(err) {
				return domain.E(domain.CodeConflict,
					"storyboard revision %d already exists for project %s",
					storyboard.Revision, storyboard.ProjectID).WithCause(err)
			}
			return domain.E(domain.CodeInternal, "insert storyboard %s: %v", storyboard.ID, err).WithCause(err)
		}
		return nil
	})
}

// GetStoryboard loads one revision by id.
func (r *StoryboardRepo) GetStoryboard(ctx context.Context, id domain.StoryboardID) (domain.Storyboard, error) {
	var raw, status string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json, status FROM storyboard WHERE id = ?`, id.String()).Scan(&raw, &status)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Storyboard{}, domain.E(domain.CodeNotFound, "storyboard %s does not exist", id)
		}
		return domain.Storyboard{}, wrapQueryError("get storyboard", err)
	}
	return decodeStoryboardStatus(raw, status)
}

// GetRevision loads one project revision.
func (r *StoryboardRepo) GetRevision(ctx context.Context, projectID domain.ProjectID, revision int) (domain.Storyboard, error) {
	var raw, status string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json, status FROM storyboard WHERE project_id = ? AND revision = ?`,
		projectID.String(), revision).Scan(&raw, &status)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Storyboard{}, domain.E(domain.CodeNotFound,
				"project %s has no storyboard revision %d", projectID, revision)
		}
		return domain.Storyboard{}, wrapQueryError("get storyboard revision", err)
	}
	return decodeStoryboardStatus(raw, status)
}

// LatestStoryboard loads the newest revision for a project.
func (r *StoryboardRepo) LatestStoryboard(ctx context.Context, projectID domain.ProjectID) (domain.Storyboard, error) {
	var raw, status string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT document_json, status FROM storyboard WHERE project_id = ?
		 ORDER BY revision DESC LIMIT 1`, projectID.String()).Scan(&raw, &status)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Storyboard{}, domain.E(domain.CodeNotFound,
				"project %s has no storyboard", projectID).
				WithHint("run newton storyboard generate to create one")
		}
		return domain.Storyboard{}, wrapQueryError("latest storyboard", err)
	}
	return decodeStoryboardStatus(raw, status)
}

// ListRevisions returns every revision for a project, newest first.
func (r *StoryboardRepo) ListRevisions(ctx context.Context, projectID domain.ProjectID) ([]domain.Storyboard, error) {
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT document_json, status FROM storyboard WHERE project_id = ?
		 ORDER BY revision DESC`, projectID.String())
	if err != nil {
		return nil, wrapQueryError("list storyboard revisions", err)
	}
	defer rows.Close()
	var out []domain.Storyboard
	for rows.Next() {
		var raw, status string
		if err := rows.Scan(&raw, &status); err != nil {
			return nil, wrapQueryError("scan storyboard revision", err)
		}
		storyboard, err := decodeStoryboardStatus(raw, status)
		if err != nil {
			return nil, err
		}
		out = append(out, storyboard)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list storyboard revisions", err)
	}
	return out, nil
}

// RecordApproval writes a decision bound to the storyboard's exact content hash
// and updates that revision's status. A stale or modified hash is refused
// before any row is written.
func (r *StoryboardRepo) RecordApproval(ctx context.Context, approval domain.Approval) error {
	if err := approval.Validate(); err != nil {
		return err
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		var storedHash string
		err := r.db.readExec(ctx).QueryRowContext(ctx,
			`SELECT content_hash FROM storyboard WHERE id = ?`,
			approval.StoryboardID.String()).Scan(&storedHash)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.E(domain.CodeNotFound, "storyboard %s does not exist", approval.StoryboardID)
			}
			return wrapQueryError("read storyboard hash", err)
		}
		if storedHash != approval.ContentHash {
			return domain.E(domain.CodeConflict,
				"approval targets hash %s but storyboard %s is %s",
				approval.ContentHash, approval.StoryboardID, storedHash).
				WithHint("reload the current revision and approve its hash")
		}
		if approval.CreatedAt == 0 {
			approval.CreatedAt = domain.Millis(r.db.clock.Now().UnixMilli())
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`INSERT INTO approval (storyboard_id, content_hash, actor, decision, notes, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			approval.StoryboardID.String(), approval.ContentHash, approval.Actor,
			string(approval.Decision), approval.Notes, int64(approval.CreatedAt)); err != nil {
			return domain.E(domain.CodeInternal, "insert approval: %v", err).WithCause(err)
		}
		status := domain.StoryboardApproved
		if approval.Decision == domain.ApprovalRejected {
			status = domain.StoryboardRejected
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE storyboard SET status = ?, updated_at = ? WHERE id = ? AND content_hash = ?`,
			string(status), int64(approval.CreatedAt), approval.StoryboardID.String(),
			approval.ContentHash); err != nil {
			return domain.E(domain.CodeInternal, "update storyboard status: %v", err).WithCause(err)
		}
		return nil
	})
}

// LatestApproval returns the most recent decision for one storyboard hash.
func (r *StoryboardRepo) LatestApproval(ctx context.Context, id domain.StoryboardID, hash string) (domain.Approval, bool, error) {
	var (
		approval domain.Approval
		decision string
		created  int64
	)
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT content_hash, actor, decision, COALESCE(notes, ''), created_at
		 FROM approval WHERE storyboard_id = ? AND content_hash = ?
		 ORDER BY created_at DESC, id DESC LIMIT 1`,
		id.String(), hash).Scan(&approval.ContentHash, &approval.Actor, &decision, &approval.Notes, &created)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Approval{}, false, nil
		}
		return domain.Approval{}, false, wrapQueryError("latest approval", err)
	}
	approval.StoryboardID = id
	approval.Decision = domain.ApprovalDecision(decision)
	approval.CreatedAt = domain.Millis(created)
	return approval, true, nil
}

func decodeStoryboard(raw string) (domain.Storyboard, error) {
	var storyboard domain.Storyboard
	if err := json.Unmarshal([]byte(raw), &storyboard); err != nil {
		return domain.Storyboard{}, domain.E(domain.CodeInternal, "decode storyboard: %v", err).WithCause(err)
	}
	if err := storyboard.Validate(); err != nil {
		return domain.Storyboard{}, domain.E(domain.CodeInternal,
			"stored storyboard %s is invalid: %v", storyboard.ID, err).WithCause(err)
	}
	return storyboard, nil
}

// decodeStoryboardStatus overlays the repository-owned status column. The
// document is the immutable graph revision; approval and supersession only
// change the column, so returning the document's old status would report a
// stale draft after an approval.
func decodeStoryboardStatus(raw, status string) (domain.Storyboard, error) {
	storyboard, err := decodeStoryboard(raw)
	if err != nil {
		return storyboard, err
	}
	if status != "" {
		storyboard.Status = domain.StoryboardStatus(status)
	}
	return storyboard, nil
}
