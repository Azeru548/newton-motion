package sqlite

import (
	"context"
	"strings"
	"testing"

	"newton/internal/domain"
)

func TestQARepositoryLifecycleAndImmutableFinalization(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "qa-repo")
	if err := db.Projects().Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	direction := testDirection(t, project)
	if err := db.Directions().SaveDirection(ctx, direction); err != nil {
		t.Fatalf("save direction: %v", err)
	}
	storyboard := testStoryboard(t, project, direction)
	if err := db.Storyboards().SaveRevision(ctx, &storyboard); err != nil {
		t.Fatalf("save storyboard: %v", err)
	}
	renderID := testQARender(t, db, project, storyboard)
	report := testQAReport(t, project, renderID, storyboard)
	report.ContactSheet = &domain.QAContactSheet{
		SHA256: strings.Repeat("e", 64), Bytes: 128, Width: 320, Height: 180, Columns: 4, Frames: 4,
	}

	if err := db.QA().CreateReport(ctx, report); err != nil {
		t.Fatalf("CreateReport: %v", err)
	}
	refs, err := db.LiveBlobRefs(ctx)
	if err != nil {
		t.Fatalf("LiveBlobRefs: %v", err)
	}
	found := false
	for _, ref := range refs {
		if ref.Hex() == report.ContactSheet.SHA256 {
			found = true
		}
	}
	if !found {
		t.Fatal("qa contact sheet is not a live blob")
	}
	loaded, err := db.QA().GetReport(ctx, report.ID)
	if err != nil || loaded.Status != domain.QAPending {
		t.Fatalf("GetReport = %+v, %v", loaded, err)
	}
	report.Status = domain.QAFailed
	report.Findings = []domain.QAFinding{{
		Code: "frame.blank", Check: domain.CheckBlankFrames, Severity: domain.QAError,
		Frame: 2, TimeMS: 66, Message: "frame is uniform",
		Evidence: map[string]any{"variance": 0.0},
	}}
	report.Checks = []domain.QACheckResult{{Check: domain.CheckBlankFrames, Status: domain.QACheckFailed, Findings: 1}}
	report.UpdatedAt = 2
	if err := db.QA().FinalizeReport(ctx, report); err != nil {
		t.Fatalf("FinalizeReport: %v", err)
	}
	if err := db.QA().FinalizeReport(ctx, report); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("second finalize error = %v, want conflict", err)
	}
	loaded, err = db.QA().GetReport(ctx, report.ID)
	if err != nil || loaded.Status != domain.QAFailed || len(loaded.Findings) != 1 {
		t.Fatalf("stored report = %+v, %v", loaded, err)
	}
	if _, err := db.QA().UpdateStatus(ctx, report.ID, domain.QARefined); err != nil {
		t.Fatalf("UpdateStatus refined: %v", err)
	}
	if _, err := db.QA().UpdateStatus(ctx, report.ID, domain.QAPending); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("backwards transition error = %v, want conflict", err)
	}
	latest, err := db.QA().LatestReport(ctx, project.ID, renderID)
	if err != nil || latest.ID != report.ID || latest.Status != domain.QARefined {
		t.Fatalf("LatestReport = %+v, %v", latest, err)
	}
	list, err := db.QA().ListReports(ctx, project.ID, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListReports = %d, %v", len(list), err)
	}
}

func TestQARepositoryRefinementAndValidationHistory(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "qa-repo-history")
	if err := db.Projects().Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	direction := testDirection(t, project)
	if err := db.Directions().SaveDirection(ctx, direction); err != nil {
		t.Fatalf("save direction: %v", err)
	}
	storyboard := testStoryboard(t, project, direction)
	if err := db.Storyboards().SaveRevision(ctx, &storyboard); err != nil {
		t.Fatalf("save storyboard: %v", err)
	}
	renderID := testQARender(t, db, project, storyboard)
	report := testQAReport(t, project, renderID, storyboard)
	if err := db.QA().CreateReport(ctx, report); err != nil {
		t.Fatalf("CreateReport: %v", err)
	}
	report.Status = domain.QAFailed
	report.UpdatedAt = 2
	if err := db.QA().FinalizeReport(ctx, report); err != nil {
		t.Fatalf("FinalizeReport: %v", err)
	}
	newStoryboard := storyboard
	newStoryboard.ID = domain.NewStoryboardID()
	newStoryboard.CreatedAt, newStoryboard.UpdatedAt = 5, 5
	if err := db.Storyboards().SaveRevision(ctx, &newStoryboard); err != nil {
		t.Fatalf("save refined storyboard: %v", err)
	}
	applied := domain.AppliedRefinement{
		Patch: domain.RefinementPatch{
			SchemaVersion: domain.RefinementPatchSchemaVersion, ID: domain.NewRefinementID(),
			QAReportID: report.ID, ProjectID: project.ID,
			BaseStoryboardID: storyboard.ID, BaseHash: storyboard.ContentHash,
			Rationale: "fix timing",
			Operations: []domain.PatchOperation{{
				Op: domain.PatchSceneDuration, SceneID: "one", DurationMS: int64Pointer(1200),
			}},
			CreatedAt: 3,
		},
		AffectedScenes: []string{"one"}, Structural: false, AutoApproved: true,
		Storyboard: newStoryboard,
	}
	if err := db.QA().CreateRefinement(ctx, applied); err != nil {
		t.Fatalf("CreateRefinement: %v", err)
	}
	refinements, err := db.QA().ListRefinements(ctx, project.ID, 10)
	if err != nil || len(refinements) != 1 || refinements[0].Storyboard.ID != newStoryboard.ID {
		t.Fatalf("ListRefinements = %+v, %v", refinements, err)
	}
	validation := domain.ValidationResult{
		SchemaVersion: domain.ValidationSchemaVersion, ID: domain.NewValidationID(),
		ProjectID: project.ID, RenderID: renderID, QAReportID: report.ID,
		StoryboardHash: strings.Repeat("a", 64), RenderHash: strings.Repeat("b", 64),
		Valid: false, Reason: "report failed", CreatedAt: 4,
	}
	if err := db.QA().RecordValidation(ctx, validation); err != nil {
		t.Fatalf("RecordValidation: %v", err)
	}
	validations, err := db.QA().ListValidations(ctx, project.ID, 10)
	if err != nil || len(validations) != 1 || validations[0].Valid {
		t.Fatalf("ListValidations = %+v, %v", validations, err)
	}
}

func testQARender(t *testing.T, db *DB, project domain.Project, storyboard domain.Storyboard) domain.RenderID {
	t.Helper()
	ctx := context.Background()
	row := domain.Render{
		ID: domain.NewRenderID(), ProjectID: project.ID, StoryboardID: storyboard.ID,
		ContentHash: storyboard.ContentHash, State: domain.RenderQueued,
		Spec: domain.RenderSpec{
			SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
			Width: 320, Height: 180, Rate: domain.Rate{Num: 30, Den: 1}, DurationMS: 1000,
			Codec: "h264", CRF: 18, Format: "mp4",
		},
		CreatedAt: domain.Millis(db.Clock().Now().UnixMilli()),
	}
	if err := db.Renders().Create(ctx, row); err != nil {
		t.Fatalf("create qa render: %v", err)
	}
	manifest := domain.RenderManifest{
		SchemaVersion: 1, RenderID: row.ID, ProjectID: project.ID,
		Storyboard: domain.StoryboardRef{ID: storyboard.ID, Revision: storyboard.Revision,
			ContentHash: storyboard.ContentHash},
	}
	output := domain.RenderOutput{
		SHA256: strings.Repeat("c", 64), Bytes: 128, Width: 320, Height: 180,
		Rate: row.Spec.Rate, DurationMS: 1000, Frames: 30, Codec: "h264", Format: "mp4",
	}
	if err := db.Renders().Finish(ctx, row.ID, manifest, output); err != nil {
		t.Fatalf("finish qa render: %v", err)
	}
	return row.ID
}

func testQAReport(t *testing.T, project domain.Project, renderID domain.RenderID, storyboard domain.Storyboard) domain.QAReport {
	t.Helper()
	report := domain.QAReport{
		SchemaVersion: domain.QAReportSchemaVersion, ID: domain.NewQAReportID(),
		ProjectID: project.ID, RenderID: renderID, StoryboardID: storyboard.ID,
		StoryboardHash: storyboard.ContentHash, RenderHash: strings.Repeat("c", 64),
		FrameHashes: strings.Repeat("d", 64), Profile: domain.QAStandard,
		Thresholds: domain.DefaultQAThresholds(domain.QAStandard),
		Status:     domain.QAPending, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := report.Validate(); err != nil {
		t.Fatalf("test qa report: %v", err)
	}
	return report
}

func int64Pointer(v int64) *int64 { return &v }
