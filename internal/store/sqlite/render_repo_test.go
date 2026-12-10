package sqlite

import (
	"context"
	"testing"

	"newton/internal/domain"
)

func TestRenderRepositoryLifecycle(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "render-test")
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
	row := domain.Render{
		ID: domain.NewRenderID(), ProjectID: project.ID,
		StoryboardID: storyboard.ID,
		ContentHash:  "content", State: domain.RenderQueued,
		Spec: domain.RenderSpec{
			SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
			Width: 320, Height: 180, Rate: domain.Rate{Num: 30, Den: 1}, DurationMS: 1000,
			Codec: "h264", CRF: 18, Format: "mp4",
		},
		CreatedAt: domain.Millis(db.Clock().Now().UnixMilli()),
	}
	if err := db.Renders().Create(ctx, row); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := db.Renders().SetState(ctx, row.ID, domain.RenderRunning, ""); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	manifest := domain.RenderManifest{SchemaVersion: 1, RenderID: row.ID, ProjectID: project.ID}
	output := domain.RenderOutput{
		SHA256: "abc", Bytes: 12, Width: 320, Height: 180,
		Rate: row.Spec.Rate, DurationMS: 1000, Frames: 30, Codec: "h264", Format: "mp4",
	}
	if err := db.Renders().Finish(ctx, row.ID, manifest, output); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	got, err := db.Renders().Get(ctx, row.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.State != domain.RenderSucceeded || got.Output == nil || got.Output.SHA256 != "abc" ||
		got.Manifest == nil || got.FinishedAt == nil || got.ContentHash != "content" {
		t.Fatalf("stored render = %+v", got)
	}
	latest, err := db.Renders().Latest(ctx, project.ID)
	if err != nil || latest.ID != row.ID {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}
	list, err := db.Renders().List(ctx, project.ID, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %d, %v", len(list), err)
	}
	if err := db.Renders().SetState(ctx, domain.NewRenderID(), domain.RenderFailed, "missing"); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("SetState missing = %v, want not_found", err)
	}
}
