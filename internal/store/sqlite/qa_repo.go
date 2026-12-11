package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"newton/internal/domain"
)

// QARepo persists QA reports, their findings, refinements and validations.
type QARepo struct {
	db *DB
}

// QA returns the visual-QA repository.
func (db *DB) QA() *QARepo { return &QARepo{db: db} }

// CreateReport inserts a pending report. Finalisation is a separate write so an
// interrupted run remains visible instead of disappearing.
func (r *QARepo) CreateReport(ctx context.Context, report domain.QAReport) error {
	if report.Status == "" {
		report.Status = domain.QAPending
	}
	if report.Status != domain.QAPending {
		return domain.E(domain.CodeValidation, "qa report %s: new reports must be pending", report.ID)
	}
	if err := report.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode qa report: %v", err).WithCause(err)
	}
	_, err = r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO qa_report (id, project_id, render_id, storyboard_id, storyboard_hash,
		 render_hash, profile, status, report_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		report.ID.String(), report.ProjectID.String(), report.RenderID.String(),
		report.StoryboardID.String(), report.StoryboardHash, report.RenderHash,
		string(report.Profile), string(report.Status), string(raw),
		int64(report.CreatedAt), int64(report.UpdatedAt))
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict, "qa report %s already exists", report.ID).WithCause(err)
		}
		return domain.E(domain.CodeInternal, "insert qa report: %v", err).WithCause(err)
	}
	return nil
}

// FinalizeReport writes the completed report and its finding rows exactly once.
func (r *QARepo) FinalizeReport(ctx context.Context, report domain.QAReport) error {
	if report.Status != domain.QAPassed && report.Status != domain.QAFailed && report.Status != domain.QARevalidated {
		return domain.E(domain.CodeValidation, "qa report %s: final status must be passed, failed or revalidated", report.ID)
	}
	if err := report.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode qa report: %v", err).WithCause(err)
	}
	return r.db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		var status string
		err := r.db.readExec(ctx).QueryRowContext(ctx,
			`SELECT status FROM qa_report WHERE id = ?`, report.ID.String()).Scan(&status)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.E(domain.CodeNotFound, "qa report %s does not exist", report.ID)
			}
			return wrapQueryError("load qa report status", err)
		}
		if status != string(domain.QAPending) {
			return domain.E(domain.CodeConflict, "qa report %s is already %s", report.ID, status)
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`UPDATE qa_report SET status = ?, report_json = ?, updated_at = ? WHERE id = ?`,
			string(report.Status), string(raw), int64(report.UpdatedAt), report.ID.String()); err != nil {
			return domain.E(domain.CodeInternal, "finalize qa report: %v", err).WithCause(err)
		}
		if _, err := r.db.writeExec(ctx).ExecContext(ctx,
			`DELETE FROM qa_finding WHERE report_id = ?`, report.ID.String()); err != nil {
			return domain.E(domain.CodeInternal, "clear qa findings: %v", err).WithCause(err)
		}
		for i, finding := range report.Findings {
			evidence, err := json.Marshal(finding.Evidence)
			if err != nil {
				return domain.E(domain.CodeInternal, "encode qa finding evidence: %v", err).WithCause(err)
			}
			if _, err := r.db.writeExec(ctx).ExecContext(ctx,
				`INSERT INTO qa_finding (report_id, ordinal, code, check_name, severity,
				 scene_id, layer_id, frame, time_ms, message, evidence_json)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				report.ID.String(), i, finding.Code, string(finding.Check), string(finding.Severity),
				nullText(finding.SceneID), nullText(finding.LayerID), finding.Frame,
				int64(finding.TimeMS), finding.Message, string(evidence)); err != nil {
				return domain.E(domain.CodeInternal, "insert qa finding: %v", err).WithCause(err)
			}
		}
		return nil
	})
}

// UpdateStatus advances a report through the lifecycle. The transition table is
// enforced, so a passed report cannot be edited back to pending.
func (r *QARepo) UpdateStatus(ctx context.Context, id domain.QAReportID, next domain.QAStatus) (domain.QAReport, error) {
	report, err := r.GetReport(ctx, id)
	if err != nil {
		return domain.QAReport{}, err
	}
	if report.Status == next {
		return report, nil
	}
	if !report.Status.Transition(next) {
		return domain.QAReport{}, domain.E(domain.CodeConflict,
			"qa report %s cannot move from %s to %s", id, report.Status, next)
	}
	report.Status = next
	report.UpdatedAt = domain.Millis(r.db.clock.Now().UnixMilli())
	raw, err := json.Marshal(report)
	if err != nil {
		return domain.QAReport{}, domain.E(domain.CodeInternal, "encode qa report: %v", err).WithCause(err)
	}
	if _, err := r.db.writeExec(ctx).ExecContext(ctx,
		`UPDATE qa_report SET status = ?, report_json = ?, updated_at = ? WHERE id = ?`,
		string(next), string(raw), int64(report.UpdatedAt), id.String()); err != nil {
		return domain.QAReport{}, domain.E(domain.CodeInternal, "update qa report status: %v", err).WithCause(err)
	}
	return report, nil
}

// GetReport loads one report.
func (r *QARepo) GetReport(ctx context.Context, id domain.QAReportID) (domain.QAReport, error) {
	var raw string
	err := r.db.readExec(ctx).QueryRowContext(ctx,
		`SELECT report_json FROM qa_report WHERE id = ?`, id.String()).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.QAReport{}, domain.E(domain.CodeNotFound, "qa report %s does not exist", id)
		}
		return domain.QAReport{}, wrapQueryError("get qa report", err)
	}
	return decodeQAReport(raw)
}

// LatestReport returns the newest report for a project, optionally scoped to a
// render when renderID is not empty.
func (r *QARepo) LatestReport(ctx context.Context, projectID domain.ProjectID, renderID domain.RenderID) (domain.QAReport, error) {
	query := `SELECT report_json FROM qa_report WHERE project_id = ?`
	args := []any{projectID.String()}
	if !renderID.IsZero() {
		query += ` AND render_id = ?`
		args = append(args, renderID.String())
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT 1`
	var raw string
	if err := r.db.readExec(ctx).QueryRowContext(ctx, query, args...).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.QAReport{}, domain.E(domain.CodeNotFound,
				"project %s has no qa report", projectID).
				WithHint("run newton qa run")
		}
		return domain.QAReport{}, wrapQueryError("latest qa report", err)
	}
	return decodeQAReport(raw)
}

// ListReports returns a project's reports newest first.
func (r *QARepo) ListReports(ctx context.Context, projectID domain.ProjectID, limit int) ([]domain.QAReport, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT report_json FROM qa_report WHERE project_id = ?
		 ORDER BY created_at DESC, id DESC LIMIT ?`, projectID.String(), limit)
	if err != nil {
		return nil, wrapQueryError("list qa reports", err)
	}
	defer rows.Close()
	var out []domain.QAReport
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapQueryError("scan qa report", err)
		}
		report, err := decodeQAReport(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, report)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list qa reports", err)
	}
	return out, nil
}

func decodeQAReport(raw string) (domain.QAReport, error) {
	var report domain.QAReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return domain.QAReport{}, domain.E(domain.CodeInternal, "decode qa report: %v", err).WithCause(err)
	}
	if err := report.Validate(); err != nil {
		return domain.QAReport{}, domain.E(domain.CodeInternal, "stored qa report is invalid: %v", err).WithCause(err)
	}
	return report, nil
}

// CreateRefinement records one applied patch set.
func (r *QARepo) CreateRefinement(ctx context.Context, applied domain.AppliedRefinement) error {
	patch := applied.Patch
	if err := patch.Validate(); err != nil {
		return err
	}
	rawPatch, err := json.Marshal(patch)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode refinement patch: %v", err).WithCause(err)
	}
	rawAffected, err := json.Marshal(applied.AffectedScenes)
	if err != nil {
		return domain.E(domain.CodeInternal, "encode affected scenes: %v", err).WithCause(err)
	}
	_, err = r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO refinement (id, project_id, qa_report_id, base_storyboard_id,
		 base_hash, new_storyboard_id, new_hash, structural, auto_approved,
		 patch_json, affected_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		patch.ID.String(), patch.ProjectID.String(), patch.QAReportID.String(),
		patch.BaseStoryboardID.String(), patch.BaseHash, applied.Storyboard.ID.String(),
		applied.Storyboard.ContentHash, boolInt(applied.Structural), boolInt(applied.AutoApproved),
		string(rawPatch), string(rawAffected), int64(patch.CreatedAt))
	if err != nil {
		if isUniqueViolation(err) {
			return domain.E(domain.CodeConflict, "refinement %s already exists", patch.ID).WithCause(err)
		}
		return domain.E(domain.CodeInternal, "insert refinement: %v", err).WithCause(err)
	}
	return nil
}

// ListRefinements returns a project's patch history newest first.
func (r *QARepo) ListRefinements(ctx context.Context, projectID domain.ProjectID, limit int) ([]domain.AppliedRefinement, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT patch_json, affected_json, structural, auto_approved, new_storyboard_id, new_hash
		 FROM refinement WHERE project_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
		projectID.String(), limit)
	if err != nil {
		return nil, wrapQueryError("list refinements", err)
	}
	defer rows.Close()
	var out []domain.AppliedRefinement
	for rows.Next() {
		var patchJSON, affectedJSON, storyboardID, hash string
		var structural, autoApproved int
		if err := rows.Scan(&patchJSON, &affectedJSON, &structural, &autoApproved, &storyboardID, &hash); err != nil {
			return nil, wrapQueryError("scan refinement", err)
		}
		var patch domain.RefinementPatch
		if err := json.Unmarshal([]byte(patchJSON), &patch); err != nil {
			return nil, domain.E(domain.CodeInternal, "decode refinement patch: %v", err).WithCause(err)
		}
		var affected []string
		if err := json.Unmarshal([]byte(affectedJSON), &affected); err != nil {
			return nil, domain.E(domain.CodeInternal, "decode affected scenes: %v", err).WithCause(err)
		}
		out = append(out, domain.AppliedRefinement{
			Patch: patch, AffectedScenes: affected, Structural: structural != 0,
			AutoApproved: autoApproved != 0,
			Storyboard: domain.Storyboard{
				ID: domain.StoryboardID(storyboardID), ContentHash: hash,
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list refinements", err)
	}
	return out, nil
}

// RecordValidation persists one production gate decision.
func (r *QARepo) RecordValidation(ctx context.Context, validation domain.ValidationResult) error {
	if err := validation.Validate(); err != nil {
		return err
	}
	_, err := r.db.writeExec(ctx).ExecContext(ctx,
		`INSERT INTO qa_validation (id, project_id, render_id, qa_report_id,
		 storyboard_hash, render_hash, valid, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		validation.ID.String(), validation.ProjectID.String(), validation.RenderID.String(),
		nullText(validation.QAReportID.String()), validation.StoryboardHash, validation.RenderHash,
		boolInt(validation.Valid), validation.Reason, int64(validation.CreatedAt))
	if err != nil {
		return domain.E(domain.CodeInternal, "insert production validation: %v", err).WithCause(err)
	}
	return nil
}

// ListValidations returns validation decisions newest first.
func (r *QARepo) ListValidations(ctx context.Context, projectID domain.ProjectID, limit int) ([]domain.ValidationResult, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.readExec(ctx).QueryContext(ctx,
		`SELECT id, project_id, render_id, qa_report_id, storyboard_hash, render_hash,
		 valid, reason, created_at FROM qa_validation WHERE project_id = ?
		 ORDER BY created_at DESC, id DESC LIMIT ?`, projectID.String(), limit)
	if err != nil {
		return nil, wrapQueryError("list validations", err)
	}
	defer rows.Close()
	var out []domain.ValidationResult
	for rows.Next() {
		var id, project, render, storyboardHash, renderHash, reason string
		var report sql.NullString
		var valid int
		var created int64
		if err := rows.Scan(&id, &project, &render, &report, &storyboardHash,
			&renderHash, &valid, &reason, &created); err != nil {
			return nil, wrapQueryError("scan validation", err)
		}
		out = append(out, domain.ValidationResult{
			SchemaVersion: domain.ValidationSchemaVersion,
			ID:            domain.ValidationID(id), ProjectID: domain.ProjectID(project),
			RenderID: domain.RenderID(render), QAReportID: domain.QAReportID(report.String),
			StoryboardHash: storyboardHash, RenderHash: renderHash,
			Valid: valid != 0, Reason: reason, CreatedAt: domain.Millis(created),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, wrapQueryError("list validations", err)
	}
	return out, nil
}

func nullText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
