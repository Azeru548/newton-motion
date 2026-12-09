package cli_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"newton/internal/app"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/iface/cli"
	"newton/internal/ports/fakes"
)

func seedKnowledgeReference(t *testing.T, home, work string) domain.Reference {
	t.Helper()
	resolved, err := config.Load(config.Options{Home: home, WorkDir: work, Env: []string{}})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	service, err := app.New(app.Deps{Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)), Config: resolved})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	defer func() { _ = service.Close() }()
	projectID, err := domain.ParseProjectID(resolved.Config.Project.ID)
	if err != nil {
		t.Fatalf("project id: %v", err)
	}
	ctx := context.Background()
	db, err := service.DB(ctx)
	if err != nil {
		t.Fatalf("db: %v", err)
	}
	now := domain.Millis(service.Clock().Now().UnixMilli())
	ref := domain.Reference{
		ID: domain.NewReferenceID(), ProjectID: projectID, Kind: domain.ReferenceVideo,
		SourceURI: "clip.mp4", SHA256: strings.Repeat("d", 64), Bytes: 10,
		Status: domain.ReferenceReady, Rights: domain.Rights{License: "test"},
		Media:     domain.MediaInfo{Duration: 1600, Rate: domain.Rate{Num: 30, Den: 1}, Width: 320, Height: 180},
		CreatedAt: now,
	}
	if err := db.References().Create(ctx, ref); err != nil {
		t.Fatalf("create reference: %v", err)
	}
	rootID := domain.SegmentID(ref.ID, domain.SegmentRoot, 0)
	shotID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	segments := []domain.Segment{
		{ID: rootID, ReferenceID: ref.ID, Kind: domain.SegmentRoot, Range: domain.TimeRange{Start: 0, End: 1600}},
		{ID: shotID, ReferenceID: ref.ID, ParentID: rootID, Kind: domain.SegmentShot,
			Range: domain.TimeRange{Start: 0, End: 1600}},
	}
	if err := db.Segments().ReplaceForReference(ctx, ref.ID, segments); err != nil {
		t.Fatalf("segments: %v", err)
	}
	scene := domain.SceneAnalysis{
		SchemaVersion: 1, ReferenceID: ref.ID.String(), SegmentID: shotID,
		Range: domain.SpanOf(segments[1].Range), Confidence: 0.9,
		Motion:       domain.MotionPayload{Category: domain.MotionPanRight, Confidence: 0.85, DX: 0.2},
		Energy:       domain.EnergyPayload{Mean: 0.03},
		TransitionIn: domain.TransitionFadeIn, TransitionOut: domain.TransitionFadeOut,
	}
	payload, err := json.Marshal(scene)
	if err != nil {
		t.Fatalf("scene json: %v", err)
	}
	if err := db.Observations().Upsert(ctx, []domain.Observation{{
		SegmentID: shotID, Kind: domain.ObservationComposition, SchemaVersion: 1,
		Payload: payload, Confidence: 0.9, Extractor: "scene", ExtractorVersion: "1", CreatedAt: now,
	}}); err != nil {
		t.Fatalf("observations: %v", err)
	}
	return ref
}

func TestKnowledgeCLIExtractListAndRecipes(t *testing.T) {
	home, work := initProject(t)
	ref := seedKnowledgeReference(t, home, work)

	res := run(t, "knowledge", "extract", ref.ID.String(), "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("extract exit = %d\nstdout=%s\nstderr=%s", res.code, res.stdout, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	var extraction struct {
		Patterns int `json:"patterns"`
		Recipes  int `json:"recipes"`
	}
	if err := json.Unmarshal(env.Data, &extraction); err != nil {
		t.Fatalf("extract data: %v", err)
	}
	if extraction.Patterns == 0 || extraction.Recipes == 0 {
		t.Fatalf("extraction = %+v", extraction)
	}

	list := run(t, "knowledge", "list", "--reference", ref.ID.String(), "--home", home, "--json")
	if list.code != cli.ExitOK {
		t.Fatalf("knowledge list exit = %d: %s", list.code, list.stderr)
	}
	var patterns []struct {
		ID       string `json:"id"`
		Behavior string `json:"behavior"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, list.stdout).Data, &patterns); err != nil {
		t.Fatalf("patterns: %v", err)
	}
	if len(patterns) != extraction.Patterns {
		t.Fatalf("patterns = %d, want %d", len(patterns), extraction.Patterns)
	}
	show := run(t, "knowledge", "show", patterns[0].ID, "--home", home, "--json")
	if show.code != cli.ExitOK {
		t.Fatalf("knowledge show exit = %d: %s", show.code, show.stderr)
	}

	recipes := run(t, "recipe", "list", "--home", home, "--json")
	if recipes.code != cli.ExitOK {
		t.Fatalf("recipe list exit = %d: %s", recipes.code, recipes.stderr)
	}
	var recipeViews []struct {
		ID       string `json:"id"`
		Category string `json:"category"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, recipes.stdout).Data, &recipeViews); err != nil {
		t.Fatalf("recipes: %v", err)
	}
	if len(recipeViews) != extraction.Recipes {
		t.Fatalf("recipes = %d, want %d", len(recipeViews), extraction.Recipes)
	}
	recipeShow := run(t, "recipe", "show", recipeViews[0].ID, "--home", home, "--json")
	if recipeShow.code != cli.ExitOK {
		t.Fatalf("recipe show exit = %d: %s", recipeShow.code, recipeShow.stderr)
	}
	search := run(t, "recipe", "search", "pan", "--home", home, "--json")
	if search.code != cli.ExitOK {
		t.Fatalf("recipe search exit = %d: %s", search.code, search.stderr)
	}
}

func TestPrimitiveListAndShowCLI(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "primitive", "list", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("primitive list exit = %d: %s", res.code, res.stderr)
	}
	var primitives []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, res.stdout).Data, &primitives); err != nil {
		t.Fatalf("primitives: %v", err)
	}
	if len(primitives) < 18 {
		t.Fatalf("primitives = %d, want at least 18", len(primitives))
	}
	show := run(t, "primitive", "show", "animate", "--home", home, "--json")
	if show.code != cli.ExitOK {
		t.Fatalf("primitive show exit = %d: %s", show.code, show.stderr)
	}
	missing := run(t, "primitive", "show", "nope", "--home", home)
	if missing.code != cli.ExitError {
		t.Fatalf("missing primitive exit = %d, want %d", missing.code, cli.ExitError)
	}
}
