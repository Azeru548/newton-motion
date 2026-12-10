package app

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"newton/internal/domain"
	"newton/internal/media/ffprobe"
)

func TestRenderApprovedStoryboardToVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not on PATH")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not on PATH")
	}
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

	result, err := service.Render(context.Background(), project.ID.String(), RenderOptions{
		Width: 320, Height: 180,
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if result.Render.State != domain.RenderSucceeded || result.Render.Output == nil {
		t.Fatalf("render = %+v", result.Render)
	}
	if result.Render.Output.Frames != 90 || result.Render.Output.DurationMS != 3000 {
		t.Fatalf("output = %+v", result.Render.Output)
	}
	if result.Manifest == nil || result.Manifest.FrameHashes == "" || len(result.Manifest.Scenes) == 0 {
		t.Fatalf("manifest = %+v", result.Manifest)
	}

	exported := filepath.Join(t.TempDir(), "out.mp4")
	if _, err := service.ExportRender(context.Background(), project.ID.String(), result.Render.ID.String(), exported, false); err != nil {
		t.Fatalf("ExportRender: %v", err)
	}
	prober, err := ffprobe.New("")
	if err != nil {
		t.Fatalf("ffprobe.New: %v", err)
	}
	info, err := prober.Probe(context.Background(), exported)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.Width != 320 || info.Height != 180 || info.Duration < 2900 || info.Duration > 3100 || info.VideoCodec != "h264" {
		t.Fatalf("probe = %+v", info)
	}

	again, err := service.Render(context.Background(), project.ID.String(), RenderOptions{
		Width: 320, Height: 180,
	})
	if err != nil {
		t.Fatalf("second Render: %v", err)
	}
	if again.Manifest.FrameHashes != result.Manifest.FrameHashes {
		t.Fatalf("frame hashes differ: %s vs %s", result.Manifest.FrameHashes, again.Manifest.FrameHashes)
	}

	renders, err := service.ProductionList(context.Background(), project.ID.String(), 10)
	if err != nil || len(renders) != 2 {
		t.Fatalf("ProductionList = %d, %v", len(renders), err)
	}
}

func TestRenderRejectsUnapprovedStoryboard(t *testing.T) {
	planner := &fakeCreativePlanner{name: "fake"}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "motion")
	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("direction: %v", err)
	}
	if _, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String()); err != nil {
		t.Fatalf("storyboard: %v", err)
	}
	_, err = service.Render(context.Background(), project.ID.String(), RenderOptions{Width: 320, Height: 180})
	if domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("Render error = %v, want approval_required", err)
	}
}
