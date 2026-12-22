package app

import (
	"context"
	"encoding/json"
	"strings"

	"newton/internal/store/sqlite"
)

// JobRecord and the state constants are re-exported from the store so
// interfaces never import store/sqlite directly (architecture §2.2).
type JobRecord = sqlite.JobRecord

// Durable job states.
const (
	JobQueued    = "queued"
	JobRunning   = sqlite.JobRunning
	JobSucceeded = sqlite.JobSucceeded
	JobFailed    = sqlite.JobFailed
	JobCanceled  = sqlite.JobCanceled
)

// EnqueueJob inserts a durable queued job.
func (s *Service) EnqueueJob(ctx context.Context, rec JobRecord) error {
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	return db.Jobs().EnqueueJob(ctx, rec)
}

// UpdateJobProgress records state, progress percent and a human message.
func (s *Service) UpdateJobProgress(ctx context.Context, id, state string, progress int, message string) error {
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	return db.Jobs().UpdateJobProgress(ctx, id, state, progress, message)
}

// FinishJob records a terminal state and result or error document.
func (s *Service) FinishJob(ctx context.Context, id, state string, result json.RawMessage, message, errText string) error {
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	return db.Jobs().FinishJob(ctx, id, state, result, message, errText)
}

// FindJobByIdempotency returns the job for a non-empty retry key.
func (s *Service) FindJobByIdempotency(ctx context.Context, key string) (JobRecord, bool, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return JobRecord{}, false, err
	}
	return db.Jobs().FindJobByIdempotency(ctx, key)
}

// GetJob loads one durable job by id.
func (s *Service) GetJob(ctx context.Context, id string) (JobRecord, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return JobRecord{}, err
	}
	return db.Jobs().GetJob(ctx, id)
}

// ListJobs returns recent jobs, optionally filtered to one project reference.
func (s *Service) ListJobs(ctx context.Context, projectRef string, limit int) ([]JobRecord, error) {
	projectID := ""
	if strings.TrimSpace(projectRef) != "" {
		project, err := s.OpenProject(ctx, projectRef)
		if err != nil {
			return nil, err
		}
		projectID = project.ID.String()
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Jobs().ListJobs(ctx, projectID, limit)
}
