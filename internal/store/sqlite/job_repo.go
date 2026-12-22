package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// Stage states, matching stage_run.state (§5.3, §7.1). `skipped` is a real
// state: an optional stage that could not run (no ASR endpoint) is recorded, so
// `newton analyze --stage speech` can repair it later instead of the failure
// being invisible.
const (
	StageRunning   = "running"
	StageSucceeded = "succeeded"
	StageFailed    = "failed"
	StageSkipped   = "skipped"
)

// Job states (§5.3).
const (
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
	JobCanceled  = "canceled"
)

// ArtifactBlob is one content-addressed artifact a stage produced: a keyframe,
// a thumbnail or an extracted audio track. Recording it makes the blob live for
// GC (§5.4) without a refcount column.
type ArtifactBlob struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// StageArtifact is the typed shape of stage_run.artifact_json. Data is the
// stage's own document (shot list, palette, series) and is never interpreted by
// the store.
type StageArtifact struct {
	Blobs []ArtifactBlob  `json:"blobs,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

// StageRun is one stage of one ingest run.
type StageRun struct {
	JobID      string
	Stage      string
	CacheKey   string
	State      string
	Artifact   StageArtifact
	StartedAt  *domain.Millis
	FinishedAt *domain.Millis
}

// JobRecord is one durable job row exposed by the job API. Payload and Result
// are JSON documents; Error is a redacted human-readable message.
type JobRecord struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	ProjectID   string          `json:"project_id,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	State       string          `json:"state"`
	Progress    int             `json:"progress"`
	Message     string          `json:"message,omitempty"`
	Error       string          `json:"error,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Idempotency string          `json:"idempotency_key,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	UpdatedAt   int64           `json:"updated_at"`
}

// JobRepo persists ingest runs and their stage checkpoints. Phase 1 uses the
// job row as the stable, queryable identity of a reference's analysis:
// `ingest:<reference id>` is deterministic, so a re-run updates the same row
// instead of creating a second, unattached history.
type JobRepo struct {
	db *DB
}

// Jobs returns the job repository.
func (db *DB) Jobs() *JobRepo { return &JobRepo{db: db} }

// IngestJobID is the deterministic job id for a reference's analysis.
func IngestJobID(refID domain.ReferenceID) string { return "ingest:" + refID.String() }

// UpsertJob creates or updates the ingest job row.
func (r *JobRepo) UpsertJob(ctx context.Context, jobID, projectID string, payload []byte, state string) error {
	now := int64(r.db.clock.Now().UnixMilli())
	const q = `INSERT INTO job (id, kind, project_id, payload_json, state, priority,
			attempts, progress, created_at, updated_at)
		VALUES (?, 'reference.ingest', ?, ?, ?, 0, 0, 0, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			payload_json = excluded.payload_json,
			state        = excluded.state,
			attempts     = job.attempts + 1,
			updated_at   = excluded.updated_at`
	_, err := r.db.writeExec(ctx).ExecContext(ctx, q, jobID, projectID, string(payload), state, now, now)
	if err != nil {
		return domain.E(domain.CodeInternal, "upsert ingest job %s: %v", jobID, err).WithCause(err)
	}
	return nil
}

// EnqueueJob inserts a new queued job. id and kind are required.
func (r *JobRepo) EnqueueJob(ctx context.Context, rec JobRecord) error {
	if rec.ID == "" || rec.Kind == "" {
		return domain.E(domain.CodeValidation, "job id and kind are required")
	}
	if len(rec.Payload) == 0 {
		rec.Payload = json.RawMessage(`{}`)
	}
	now := r.db.clock.Now().UnixMilli()
	if rec.CreatedAt == 0 {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	if rec.State == "" {
		rec.State = "queued"
	}
	_, err := r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO job (id, kind, project_id, payload_json, idempotency_key, state,
			priority, attempts, progress, message, error_json, result_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?, NULL, ?, ?)`,
		rec.ID, rec.Kind, nullString(stringPtrOrNil(rec.ProjectID)), string(rec.Payload),
		nullString(stringPtrOrNil(rec.Idempotency)), rec.State, float64(rec.Progress),
		nullString(stringPtrOrNil(rec.Message)), nullString(stringPtrOrNil(rec.Error)),
		rec.CreatedAt, rec.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict, "job %s already exists", rec.ID).WithCause(err)
		}
		return domain.E(domain.CodeInternal, "enqueue job %s: %v", rec.ID, err).WithCause(err)
	}
	return nil
}

// UpdateJobProgress updates state, progress percent, and message.
func (r *JobRepo) UpdateJobProgress(ctx context.Context, id, state string, progress int, message string) error {
	_, err := r.db.writeExec(ctx).ExecContext(ctx,
		`UPDATE job SET state = ?, progress = ?, message = ?, updated_at = ? WHERE id = ?`,
		state, float64(progress), nullString(stringPtrOrNil(message)), r.db.clock.Now().UnixMilli(), id)
	if err != nil {
		return domain.E(domain.CodeInternal, "update job %s progress: %v", id, err).WithCause(err)
	}
	return nil
}

// FinishJob records a terminal state and result or error document. A successful
// job records 100 percent progress; failures keep the last progress value.
func (r *JobRepo) FinishJob(ctx context.Context, id, state string, result json.RawMessage, message, errText string) error {
	if len(result) == 0 {
		result = json.RawMessage(`{}`)
	}
	progress := 100.0
	if state == JobFailed || state == JobCanceled {
		progress = -1 // sentinel: leave progress unchanged via CASE below
	}
	const q = `UPDATE job SET state = ?, result_json = ?, message = ?, error_json = ?,
		progress = CASE WHEN ? < 0 THEN progress ELSE ? END,
		attempts = attempts + 1, updated_at = ? WHERE id = ?`
	_, err := r.db.writeExec(ctx).ExecContext(ctx, q, state, string(result),
		nullString(stringPtrOrNil(message)), nullString(stringPtrOrNil(errText)),
		progress, progress, r.db.clock.Now().UnixMilli(), id)
	if err != nil {
		return domain.E(domain.CodeInternal, "finish job %s: %v", id, err).WithCause(err)
	}
	return nil
}

// FindJobByIdempotency returns the job for a non-empty idempotency key.
func (r *JobRepo) FindJobByIdempotency(ctx context.Context, key string) (JobRecord, bool, error) {
	if key == "" {
		return JobRecord{}, false, nil
	}
	const q = `SELECT id, kind, COALESCE(project_id, ''), payload_json,
		COALESCE(idempotency_key, ''), state, progress, COALESCE(message, ''),
		COALESCE(error_json, ''), COALESCE(result_json, ''), created_at, updated_at
		FROM job WHERE idempotency_key = ?`
	rec, err := scanJob(r.db.readExec(ctx).QueryRowContext(ctx, q, key))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return JobRecord{}, false, nil
		}
		return JobRecord{}, false, err
	}
	return rec, true, nil
}

// GetJob loads one job by id.
func (r *JobRepo) GetJob(ctx context.Context, id string) (JobRecord, error) {
	const q = `SELECT id, kind, COALESCE(project_id, ''), payload_json,
		COALESCE(idempotency_key, ''), state, progress, COALESCE(message, ''),
		COALESCE(error_json, ''), COALESCE(result_json, ''), created_at, updated_at
		FROM job WHERE id = ?`
	rec, err := scanJob(r.db.readExec(ctx).QueryRowContext(ctx, q, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return JobRecord{}, domain.E(domain.CodeNotFound, "job %s does not exist", id)
		}
		return JobRecord{}, err
	}
	return rec, nil
}

// ListJobs returns recent jobs, newest first. limit <= 0 defaults to 20.
func (r *JobRepo) ListJobs(ctx context.Context, projectID string, limit int) ([]JobRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	const q = `SELECT id, kind, COALESCE(project_id, ''), payload_json,
		COALESCE(idempotency_key, ''), state, progress, COALESCE(message, ''),
		COALESCE(error_json, ''), COALESCE(result_json, ''), created_at, updated_at
		FROM job WHERE (? = '' OR project_id = ?)
		ORDER BY created_at DESC, id DESC LIMIT ?`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q, projectID, projectID, limit)
	if err != nil {
		return nil, wrapQueryError("list jobs", err)
	}
	defer rows.Close()
	var out []JobRecord
	for rows.Next() {
		rec, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list jobs", err)
	}
	return out, nil
}

func scanJob(row rowScanner) (JobRecord, error) {
	var (
		rec       JobRecord
		payload   sql.NullString
		state     string
		progress  float64
		errorText string
		result    sql.NullString
	)
	if err := row.Scan(&rec.ID, &rec.Kind, &rec.ProjectID, &payload, &rec.Idempotency,
		&state, &progress, &rec.Message, &errorText, &result, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return JobRecord{}, wrapQueryError("scan job", err)
	}
	rec.State = state
	rec.Progress = int(progress)
	rec.Error = errorText
	if payload.Valid {
		rec.Payload = json.RawMessage(payload.String)
	}
	if result.Valid && result.String != "" {
		rec.Result = json.RawMessage(result.String)
	}
	return rec, nil
}

// SetJobState records the terminal state of an ingest run. message is stored as
// the job's human-readable line; it must be free of secrets.
func (r *JobRepo) SetJobState(ctx context.Context, jobID, state, message string) error {
	const q = `UPDATE job SET state = ?, message = ?, updated_at = ? WHERE id = ?`
	_, err := r.db.writeExec(ctx).ExecContext(ctx, q, state, nullString(stringPtrOrNil(message)),
		r.db.clock.Now().UnixMilli(), jobID)
	if err != nil {
		return domain.E(domain.CodeInternal, "set job %s state: %v", jobID, err).WithCause(err)
	}
	return nil
}

// PutStage writes a stage checkpoint. The stage_run primary key (job_id, stage)
// makes this an upsert, which is what resume relies on.
func (r *JobRepo) PutStage(ctx context.Context, run StageRun) error {
	artifact := run.Artifact
	if len(artifact.Data) == 0 && len(artifact.Blobs) == 0 && artifact.Error == "" {
		artifact.Data = json.RawMessage("{}")
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode stage artifact: %v", err).WithCause(err)
	}
	const q = `INSERT INTO stage_run (job_id, stage, cache_key, state, artifact_json, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (job_id, stage) DO UPDATE SET
			cache_key     = excluded.cache_key,
			state         = excluded.state,
			artifact_json = excluded.artifact_json,
			started_at    = excluded.started_at,
			finished_at   = excluded.finished_at`
	_, err = r.db.writeExec(ctx).ExecContext(ctx, q, run.JobID, run.Stage, run.CacheKey,
		run.State, string(raw), millisPtrNull(run.StartedAt), millisPtrNull(run.FinishedAt))
	if err != nil {
		return domain.E(domain.CodeInternal, "put stage %s: %v", run.Stage, err).WithCause(err)
	}
	return nil
}

// Stage loads one checkpoint. found is false when the stage never ran.
func (r *JobRepo) Stage(ctx context.Context, jobID, stage string) (StageRun, bool, error) {
	const q = `SELECT job_id, stage, cache_key, state, artifact_json, started_at, finished_at
		FROM stage_run WHERE job_id = ? AND stage = ?`
	run, err := scanStageRun(r.db.readExec(ctx).QueryRowContext(ctx, q, jobID, stage))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return StageRun{}, false, nil
		}
		return StageRun{}, false, err
	}
	return run, true, nil
}

// Stages returns every checkpoint of a job in stage order. Stage order is the
// order the pipeline declared them, which is the primary key order only by
// accident; callers re-sort with their own stage list.
func (r *JobRepo) Stages(ctx context.Context, jobID string) ([]StageRun, error) {
	const q = `SELECT job_id, stage, cache_key, state, artifact_json, started_at, finished_at
		FROM stage_run WHERE job_id = ? ORDER BY stage`
	rows, err := r.db.readExec(ctx).QueryContext(ctx, q, jobID)
	if err != nil {
		return nil, wrapQueryError("list stage runs", err)
	}
	defer rows.Close()

	var out []StageRun
	for rows.Next() {
		run, err := scanStageRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list stage runs", err)
	}
	return out, nil
}

func scanStageRun(row rowScanner) (StageRun, error) {
	var (
		run       StageRun
		artifact  sql.NullString
		startedAt sql.NullInt64
		finished  sql.NullInt64
	)
	if err := row.Scan(&run.JobID, &run.Stage, &run.CacheKey, &run.State, &artifact,
		&startedAt, &finished); err != nil {
		return StageRun{}, wrapQueryError("scan stage run", err)
	}
	if artifact.Valid && artifact.String != "" {
		if err := json.Unmarshal([]byte(artifact.String), &run.Artifact); err != nil {
			return StageRun{}, domain.E(domain.CodeInternal,
				"decode stage %s artifact: %v", run.Stage, err).WithCause(err)
		}
	}
	if startedAt.Valid {
		t := domain.Millis(startedAt.Int64)
		run.StartedAt = &t
	}
	if finished.Valid {
		t := domain.Millis(finished.Int64)
		run.FinishedAt = &t
	}
	return run, nil
}

func millisPtrNull(v *domain.Millis) *int64 {
	if v == nil {
		return nil
	}
	n := int64(*v)
	return &n
}

// artifactBlobRefs returns every blob a stage recorded as its output. GC
// liveness is derived from this set, so an artifact is never collected while
// its stage_run row exists (decision A6, extended to Phase 1 artifacts).
func (db *DB) artifactBlobRefs(ctx context.Context, exec execer) ([]domain.BlobRef, error) {
	const q = `SELECT artifact_json FROM stage_run WHERE artifact_json IS NOT NULL`
	rows, err := exec.QueryContext(ctx, q)
	if err != nil {
		if isMissingTable(err) {
			return nil, nil
		}
		return nil, wrapQueryError("list artifact blobs", err)
	}
	defer rows.Close()

	var refs []domain.BlobRef
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapQueryError("list artifact blobs", err)
		}
		var artifact StageArtifact
		if err := json.Unmarshal([]byte(raw), &artifact); err != nil {
			// A malformed artifact must not make GC delete live files.
			return nil, domain.E(domain.CodeInternal, "decode stage artifact for GC: %v", err).WithCause(err)
		}
		for _, blob := range artifact.Blobs {
			ref, err := domain.ParseBlobRef(blob.SHA256, blob.Bytes)
			if err != nil {
				return nil, err
			}
			refs = append(refs, ref)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list artifact blobs", err)
	}
	return refs, nil
}
