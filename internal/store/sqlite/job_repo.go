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
