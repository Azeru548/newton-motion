package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"newton/internal/domain"
)

func testDirection(t *testing.T, project domain.Project) domain.CreativeDirection {
	t.Helper()
	direction := domain.CreativeDirection{
		SchemaVersion: domain.DirectionSchemaVersion,
		ID:            domain.NewDirectionID(), ProjectID: project.ID,
		BriefHash: strings.Repeat("b", 64),
		Name:      "Editorial", Thesis: "Product as sculpture.",
		VisualLanguage: []string{"high contrast"},
		Pacing:         domain.DirectionPacing{Character: "decisive", CutsPerTenSeconds: 3},
		Transitions:    []domain.TransitionChoice{{Kind: "cut", Use: "proof"}},
		Typography:     domain.DirectionTypography{Strategy: "one line", DisplayRole: "display", BodyRole: "body"},
		Composition:    domain.DirectionComposition{Strategy: "centred", Grid: "12", NegativeSpace: "generous"},
		Narrative: []domain.NarrativeBeat{
			{Intent: domain.BeatEstablish, Summary: "open", Share: 0.5},
			{Intent: domain.BeatClose, Summary: "close", Share: 0.5},
		},
		Generator: "test", CreatedAt: 10,
	}
	for _, area := range []string{"visual_language", "pacing", "transitions", "typography", "composition", "narrative"} {
		direction.Decisions = append(direction.Decisions, domain.DirectionDecision{
			Area: area, Choice: area, Rationale: "because", Primitives: []string{"opacity"},
		})
	}
	hash, err := direction.DirectionHash()
	if err != nil {
		t.Fatalf("direction hash: %v", err)
	}
	direction.ContentHash = hash
	if err := direction.Validate(); err != nil {
		t.Fatalf("test direction: %v", err)
	}
	return direction
}

func testStoryboard(t *testing.T, project domain.Project, direction domain.CreativeDirection) domain.Storyboard {
	t.Helper()
	graph := domain.SceneGraph{
		SchemaVersion: domain.SceneGraphSchemaVersion,
		Scenes: []domain.Scene{{
			ID: "one", Intent: domain.BeatEstablish, Summary: "one", DurationMS: 1000,
			Background: "bg",
			Layers: []domain.Layer{{
				ID: "title", Kind: domain.LayerText,
				Box: domain.Box{X: 0.1, Y: 0.1, W: 0.8, H: 0.2}, Z: 1, Opacity: 1,
				Text: &domain.TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 96, Align: "left"},
			}},
		}},
	}
	hash, err := graph.GraphHash()
	if err != nil {
		t.Fatalf("graph hash: %v", err)
	}
	storyboard := domain.Storyboard{
		SchemaVersion: domain.StoryboardSchemaVersion,
		ID:            domain.NewStoryboardID(), ProjectID: project.ID, Revision: 1,
		DirectionID: direction.ID, BriefHash: direction.BriefHash,
		Graph: graph, ContentHash: hash, Status: domain.StoryboardDraft,
		Generator: "test", CreatedAt: domain.Millis(fixedTime.UnixMilli()),
		UpdatedAt: domain.Millis(fixedTime.UnixMilli()),
	}
	if err := storyboard.Validate(); err != nil {
		t.Fatalf("test storyboard: %v", err)
	}
	return storyboard
}

func TestCreativeDirectionAndStoryboardRevisions(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "creative-db")
	if err := db.Projects().Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	direction := testDirection(t, project)
	if err := db.Directions().SaveDirection(ctx, direction); err != nil {
		t.Fatalf("save direction: %v", err)
	}
	loaded, err := db.Directions().GetDirection(ctx, direction.ID)
	if err != nil || loaded.ContentHash != direction.ContentHash {
		t.Fatalf("get direction = %+v, %v", loaded, err)
	}
	latest, err := db.Directions().LatestDirection(ctx, project.ID)
	if err != nil || latest.ID != direction.ID {
		t.Fatalf("latest direction = %+v, %v", latest, err)
	}

	first := testStoryboard(t, project, direction)
	if err := db.Storyboards().SaveRevision(ctx, &first); err != nil {
		t.Fatalf("save first revision: %v", err)
	}
	if first.Revision != 1 {
		t.Fatalf("first revision = %d, want 1", first.Revision)
	}
	approval := domain.Approval{
		StoryboardID: first.ID, ContentHash: first.ContentHash,
		Actor: "human:test", Decision: domain.ApprovalApproved,
		CreatedAt: domain.Millis(fixedTime.UnixMilli()),
	}
	if err := db.Storyboards().RecordApproval(ctx, approval); err != nil {
		t.Fatalf("approve: %v", err)
	}
	approved, err := db.Storyboards().GetStoryboard(ctx, first.ID)
	if err != nil || approved.Status != domain.StoryboardApproved {
		t.Fatalf("approved storyboard = %+v, %v", approved, err)
	}

	second := testStoryboard(t, project, direction)
	second.Graph.Scenes[0].Summary = "two"
	second.ContentHash = ""
	if err := db.Storyboards().SaveRevision(ctx, &second); err != nil {
		t.Fatalf("save second revision: %v", err)
	}
	if second.Revision != 2 {
		t.Fatalf("second revision = %d, want 2", second.Revision)
	}
	old, err := db.Storyboards().GetStoryboard(ctx, first.ID)
	if err != nil {
		t.Fatalf("old revision: %v", err)
	}
	if old.Status != domain.StoryboardSuperseded {
		t.Fatalf("old revision status = %s, want superseded", old.Status)
	}
	all, err := db.Storyboards().ListRevisions(ctx, project.ID)
	if err != nil || len(all) != 2 {
		t.Fatalf("revisions = %d, %v", len(all), err)
	}

	stale := approval
	stale.StoryboardID = second.ID
	if err := db.Storyboards().RecordApproval(ctx, stale); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale-hash approval error = %v, want conflict", err)
	}
	recorded, found, err := db.Storyboards().LatestApproval(ctx, first.ID, first.ContentHash)
	if err != nil || !found || recorded.Decision != domain.ApprovalApproved {
		t.Fatalf("latest approval = %+v, %v, %v", recorded, found, err)
	}
}

func TestProjectBriefRoundTrip(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "brief-db")
	if err := db.Projects().Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	raw := `{"schema_version":1}`
	if err := db.Projects().SaveBrief(ctx, project.ID, raw, 99); err != nil {
		t.Fatalf("save brief: %v", err)
	}
	got, ok, err := db.Projects().LoadBrief(ctx, project.ID)
	if err != nil || !ok || got != raw {
		t.Fatalf("load brief = %q, %v, %v", got, ok, err)
	}
}
