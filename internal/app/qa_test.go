package app

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	"newton/internal/domain"
)

func TestQARunAndProductionValidation(t *testing.T) {
	requireFFmpeg(t)
	service, project, render := renderQAStoryboard(t, 480, 270)
	report, err := service.RunQA(context.Background(), project.ID.String(), QARunOptions{
		RenderID: render.Render.ID.String(), Samples: 6,
	})
	if err != nil {
		t.Fatalf("RunQA: %v", err)
	}
	if report.Status != domain.QAPassed {
		t.Fatalf("qa status = %s, findings = %+v", report.Status, report.Findings)
	}
	if report.ContactSheet == nil || report.ContactSheet.Frames != len(report.Samples) || len(report.Samples) < 6 {
		t.Fatalf("report samples = %+v contact = %+v", report.Samples, report.ContactSheet)
	}
	if report.RenderHash != render.Render.Output.SHA256 || report.StoryboardHash != render.Render.ContentHash {
		t.Fatalf("report hashes do not bind render: %+v", report)
	}

	view, err := service.ShowQA(context.Background(), project.ID.String(), report.ID.String())
	if err != nil || view.Stale || view.Report.ID != report.ID {
		t.Fatalf("ShowQA = %+v, %v", view, err)
	}
	history, err := service.QAHistory(context.Background(), project.ID.String(), 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("QAHistory = %d, %v", len(history), err)
	}
	validation, err := service.ValidateProduction(context.Background(), project.ID.String(), "")
	if err != nil || !validation.Valid {
		t.Fatalf("ValidateProduction = %+v, %v", validation, err)
	}

	second, err := service.Render(context.Background(), project.ID.String(), RenderOptions{Width: 640, Height: 360})
	if err != nil {
		t.Fatalf("second render: %v", err)
	}
	if _, err := service.ValidateProduction(context.Background(), project.ID.String(), second.Render.ID.String()); domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("validation without a report = %v, want validation error", err)
	}
	view, err = service.ShowQA(context.Background(), project.ID.String(), report.ID.String())
	if err != nil || !view.Stale {
		t.Fatalf("old report should be stale: %+v, %v", view, err)
	}
}

func TestRefineFixesOverflowAndRevalidates(t *testing.T) {
	requireFFmpeg(t)
	service, project, render := renderQAStoryboard(t, 320, 180)
	failed, err := service.RunQA(context.Background(), project.ID.String(), QARunOptions{
		RenderID: render.Render.ID.String(), Samples: 4,
	})
	if err != nil {
		t.Fatalf("RunQA: %v", err)
	}
	if failed.Status != domain.QAFailed {
		t.Fatalf("expected deliberately oversized text to fail, got %s (%+v)", failed.Status, failed.Findings)
	}
	size := 48.0
	patch, err := json.Marshal(map[string]any{
		"schema_version": domain.RefinementPatchSchemaVersion,
		"rationale":      "shrink the title to its measured box",
		"operations": []map[string]any{{
			"op": "set_text_style", "scene_id": "scene_one", "layer_id": "title",
			"text": map[string]any{"size": size},
		}},
	})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	result, err := service.Refine(context.Background(), project.ID.String(), RefineOptions{
		QAReportID: failed.ID.String(), Patch: patch, Render: true,
		RenderOptions: RenderOptions{Width: 320, Height: 180},
	})
	if err != nil {
		t.Fatalf("Refine: %v", err)
	}
	if result.Refinement.Structural || !result.Refinement.AutoApproved || result.Refinement.Storyboard.Revision != 2 {
		t.Fatalf("refinement = %+v", result.Refinement)
	}
	if result.QA == nil || result.QA.Status != domain.QARevalidated {
		t.Fatalf("revalidated report = %+v", result.QA)
	}
	if result.QA.RefinedFrom != result.Refinement.Patch.ID {
		t.Fatalf("refined_from = %s, want %s", result.QA.RefinedFrom, result.Refinement.Patch.ID)
	}
	old, err := service.ShowQA(context.Background(), project.ID.String(), failed.ID.String())
	if err != nil || old.Report.Status != domain.QARefined {
		t.Fatalf("old report = %+v, %v", old, err)
	}
	if _, err := service.ValidateProduction(context.Background(), project.ID.String(), ""); err != nil {
		t.Fatalf("ValidateProduction after refine: %v", err)
	}
	history, err := service.RefinementHistory(context.Background(), project.ID.String(), 10)
	if err != nil || len(history) != 1 || history[0].Patch.ID != result.Refinement.Patch.ID {
		t.Fatalf("RefinementHistory = %+v, %v", history, err)
	}
}

func TestStructuralRefinementInvalidatesApproval(t *testing.T) {
	requireFFmpeg(t)
	service, project, render := renderQAStoryboard(t, 480, 270)
	report, err := service.RunQA(context.Background(), project.ID.String(), QARunOptions{
		RenderID: render.Render.ID.String(), Samples: 4,
	})
	if err != nil || report.Status != domain.QAPassed {
		t.Fatalf("RunQA = %+v, %v", report, err)
	}
	patch, err := json.Marshal(map[string]any{
		"operations": []map[string]any{{
			"op": "set_text_content", "scene_id": "scene_one", "layer_id": "title",
			"text": map[string]any{"content": "Changed"},
		}},
	})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	result, err := service.Refine(context.Background(), project.ID.String(), RefineOptions{
		QAReportID: report.ID.String(), Patch: patch, Rationale: "editorial change",
	})
	if err != nil {
		t.Fatalf("Refine: %v", err)
	}
	if !result.Refinement.Structural || result.Refinement.AutoApproved {
		t.Fatalf("structural refinement = %+v", result.Refinement)
	}
	if result.Refinement.Storyboard.Status != domain.StoryboardDraft {
		t.Fatalf("structural revision status = %s", result.Refinement.Storyboard.Status)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(),
		result.Refinement.Storyboard.ID.String()); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("PrepareProduction = %v, want approval_required", err)
	}
}

func renderQAStoryboard(t *testing.T, width, height int) (*Service, domain.Project, RenderResult) {
	t.Helper()
	planner := &fakeCreativePlanner{name: "fake"}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "Reference-driven motion")
	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("GenerateDirection: %v", err)
	}
	storyboard, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String())
	if err != nil {
		t.Fatalf("GenerateStoryboard: %v", err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: storyboard.Storyboard.ID.String(), Actor: "human:test",
	}); err != nil {
		t.Fatalf("ApproveStoryboard: %v", err)
	}
	render, err := service.Render(context.Background(), project.ID.String(), RenderOptions{Width: width, Height: height})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	return service, project, render
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not on PATH")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not on PATH")
	}
}
