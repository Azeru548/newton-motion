package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// OrchestrationRepo persists orchestration tasks, their append-only event
// history and explicitly accepted artifacts. Task bodies are canonical JSON
// documents; identity and status columns exist only for filtering.
type OrchestrationRepo struct {
	db *DB
}

// Orchestration returns the orchestration repository.
func (db *DB) Orchestration() *OrchestrationRepo { return &OrchestrationRepo{db: db} }

// CreateTask inserts a task and its first event atomically.
func (r *OrchestrationRepo) CreateTask(ctx context.Context, task domain.Task, event domain.TaskEvent) error {
	if err := task.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode orchestration task: %v", err).WithCause(err)
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		_, err := r.db.writeExec(ctx).ExecContext(ctx,
			`INSERT INTO orchestration_task (id, project_id, type, status, created_at, updated_at, task_json)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			task.ID.String(), task.ProjectID.String(), string(task.Type), string(task.Status),
			int64(task.CreatedAt), int64(task.UpdatedAt), string(raw))
		if err != nil {
			if isUniqueViolation(err) {
				return domain.E(domain.CodeConflict, "task %s already exists", task.ID).WithCause(err)
			}
			return domain.E(domain.CodeInternal, "insert orchestration task: %v", err).WithCause(err)
		}
		event.TaskID = task.ID
		return r.appendEvent(ctx, &event)
	})
}

// SaveTask updates a task and optionally appends one event atomically.
func (r *OrchestrationRepo) SaveTask(ctx context.Context, task domain.Task, event *domain.TaskEvent) error {
	if err := task.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode orchestration task: %v", err).WithCause(err)
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		result, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE orchestration_task SET status = ?, updated_at = ?, task_json = ? WHERE id = ?`,
			string(task.Status), int64(task.UpdatedAt), string(raw), task.ID.String())
		if err != nil {
			return domain.E(domain.CodeInternal, "update orchestration task: %v", err).WithCause(err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return domain.E(domain.CodeInternal, "update orchestration task: %v", err).WithCause(err)
		}
		if affected == 0 {
			return domain.E(domain.CodeNotFound, "task %s does not exist", task.ID)
		}
		if event != nil {
			event.TaskID = task.ID
			if err := r.appendEvent(ctx, event); err != nil {
				return err
			}
		}
		return nil
	})
}

// AcceptTask saves the accepted task, inserts its artifacts and appends the
// review event in one transaction. No other code path inserts artifacts.
func (r *OrchestrationRepo) AcceptTask(ctx context.Context, task domain.Task, artifacts []domain.TaskArtifact, event domain.TaskEvent) error {
	if err := task.Validate(); err != nil {
		return err
	}
	if task.Status != domain.TaskAccepted {
		return domain.E(domain.CodeValidation, "task %s must be accepted before artifacts are recorded", task.ID)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode orchestration task: %v", err).WithCause(err)
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		result, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE orchestration_task SET status = ?, updated_at = ?, task_json = ? WHERE id = ?`,
			string(task.Status), int64(task.UpdatedAt), string(raw), task.ID.String())
		if err != nil {
			return domain.E(domain.CodeInternal, "update orchestration task: %v", err).WithCause(err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return domain.E(domain.CodeInternal, "update orchestration task: %v", err).WithCause(err)
		}
		if affected == 0 {
			return domain.E(domain.CodeNotFound, "task %s does not exist", task.ID)
		}
		for _, artifact := range artifacts {
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`INSERT INTO orchestration_artifact
				 (task_id, project_id, asset_id, kind, workspace_path, installed_path, sha256, bytes, accepted_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				artifact.TaskID.String(), artifact.ProjectID.String(), artifact.AssetID, artifact.Kind,
				artifact.WorkspacePath, artifact.InstalledPath, artifact.SHA256, artifact.Bytes,
				int64(artifact.AcceptedAt)); err != nil {
				return domain.E(domain.CodeInternal, "insert orchestration artifact: %v", err).WithCause(err)
			}
		}
		event.TaskID = task.ID
		return r.appendEvent(ctx, &event)
	})
}

func (r *OrchestrationRepo) appendEvent(ctx context.Context, event *domain.TaskEvent) error {
	if event.Kind == "" {
		return domain.E(domain.CodeValidation, "task event kind must not be empty")
	}
	var next int
	if err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM orchestration_event WHERE task_id = ?`,
		event.TaskID.String()).Scan(&next); err != nil {
		return domain.E(domain.CodeInternal, "read task event sequence: %v", err).WithCause(err)
	}
	event.Seq = next
	detail := ""
	if len(event.Detail) > 0 {
		if !json.Valid(event.Detail) {
			return domain.E(domain.CodeValidation, "task event detail is not valid JSON")
		}
		detail = string(event.Detail)
	}
	if _, err := r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO orchestration_event (task_id, seq, at, kind, message, detail_json)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		event.TaskID.String(), event.Seq, int64(event.At), event.Kind, event.Message, detail); err != nil {
		return domain.E(domain.CodeInternal, "insert task event: %v", err).WithCause(err)
	}
	return nil
}

// GetTask loads one task.
func (r *OrchestrationRepo) GetTask(ctx context.Context, id domain.TaskID) (domain.Task, error) {
	var raw string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT task_json FROM orchestration_task WHERE id = ?`, id.String()).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Task{}, domain.E(domain.CodeNotFound, "task %s does not exist", id)
		}
		return domain.Task{}, wrapQueryError("load orchestration task", err)
	}
	var task domain.Task
	if err := json.Unmarshal([]byte(raw), &task); err != nil {
		return domain.Task{}, domain.E(domain.CodeInternal, "decode orchestration task %s: %v", id, err).WithCause(err)
	}
	return task, nil
}

// ListTasks returns a project's tasks newest first, optionally filtered by
// status. limit <= 0 means no limit.
func (r *OrchestrationRepo) ListTasks(ctx context.Context, projectID domain.ProjectID, status domain.TaskStatus, limit int) ([]domain.Task, error) {
	query := `SELECT task_json FROM orchestration_task WHERE project_id = ?`
	args := []any{projectID.String()}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, string(status))
	}
	query += ` ORDER BY created_at DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("list orchestration tasks", err)
	}
	defer rows.Close()
	var tasks []domain.Task
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapQueryError("scan orchestration task", err)
		}
		var task domain.Task
		if err := json.Unmarshal([]byte(raw), &task); err != nil {
			return nil, domain.E(domain.CodeInternal, "decode orchestration task: %v", err).WithCause(err)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list orchestration tasks", err)
	}
	return tasks, nil
}

// ListEvents returns one task's event history in append order.
func (r *OrchestrationRepo) ListEvents(ctx context.Context, taskID domain.TaskID) ([]domain.TaskEvent, error) {
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT task_id, seq, at, kind, message, COALESCE(detail_json, '')
		 FROM orchestration_event WHERE task_id = ? ORDER BY seq`, taskID.String())
	if err != nil {
		return nil, wrapQueryError("list task events", err)
	}
	defer rows.Close()
	var events []domain.TaskEvent
	for rows.Next() {
		var (
			ev     domain.TaskEvent
			id     string
			at     int64
			detail string
		)
		if err := rows.Scan(&id, &ev.Seq, &at, &ev.Kind, &ev.Message, &detail); err != nil {
			return nil, wrapQueryError("scan task event", err)
		}
		ev.TaskID = domain.TaskID(id)
		ev.At = domain.Millis(at)
		if detail != "" {
			ev.Detail = json.RawMessage(detail)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list task events", err)
	}
	return events, nil
}

// ListArtifacts returns accepted artifacts newest first, optionally filtered
// by project.
func (r *OrchestrationRepo) ListArtifacts(ctx context.Context, projectID domain.ProjectID) ([]domain.TaskArtifact, error) {
	query := `SELECT task_id, project_id, asset_id, kind, workspace_path, installed_path, sha256, bytes, accepted_at
	          FROM orchestration_artifact`
	args := []any{}
	if !projectID.IsZero() {
		query += ` WHERE project_id = ?`
		args = append(args, projectID.String())
	}
	query += ` ORDER BY accepted_at DESC, task_id DESC, workspace_path`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapQueryError("list orchestration artifacts", err)
	}
	defer rows.Close()
	var artifacts []domain.TaskArtifact
	for rows.Next() {
		var (
			a       domain.TaskArtifact
			id, pid string
			at      int64
		)
		if err := rows.Scan(&id, &pid, &a.AssetID, &a.Kind, &a.WorkspacePath, &a.InstalledPath,
			&a.SHA256, &a.Bytes, &at); err != nil {
			return nil, wrapQueryError("scan orchestration artifact", err)
		}
		a.TaskID = domain.TaskID(id)
		a.ProjectID = domain.ProjectID(pid)
		a.AcceptedAt = domain.Millis(at)
		artifacts = append(artifacts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list orchestration artifacts", err)
	}
	return artifacts, nil
}
