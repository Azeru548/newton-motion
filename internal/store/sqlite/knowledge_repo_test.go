package sqlite

import (
	"context"
	"strings"
	"testing"

	"newton/internal/domain"
	"newton/internal/knowledge"
)

func seedReference(t *testing.T, db *DB, project domain.Project) domain.Reference {
	t.Helper()
	ctx := context.Background()
	if err := db.Projects().Create(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	ref := domain.Reference{
		ID: domain.NewReferenceID(), ProjectID: project.ID, Kind: domain.ReferenceVideo,
		SourceURI: "/tmp/reference.mp4", SHA256: strings.Repeat("a", 64), Bytes: 1024,
		Status:    domain.ReferenceReady,
		Rights:    domain.Rights{License: "test"},
		CreatedAt: domain.Millis(fixedTime.UnixMilli()),
	}
	if err := db.References().Create(ctx, ref); err != nil {
		t.Fatalf("create reference: %v", err)
	}
	return ref
}

func samplePattern(t *testing.T, ref domain.Reference, behavior string) domain.MotionPattern {
	t.Helper()
	pattern := domain.MotionPattern{
		SchemaVersion: 1, ID: domain.DerivePatternID(ref.ID.String() + behavior),
		ReferenceID: ref.ID, SegmentID: "seg_test", Kind: domain.PatternCamera,
		Behavior: behavior, Citation: "ref:" + ref.ID.String() + "#0-1000/seg_test",
		Start: 0, End: 1000, Confidence: 0.8, Basis: domain.BasisObserved,
		Extractor: "motion.deterministic", ExtractorVersion: "1.0.0",
		Evidence: []domain.Evidence{{
			Kind: "observation", Ref: "camera", Citation: "ref:" + ref.ID.String() + "#0-1000/seg_test",
			Start: 0, End: 1000, Confidence: 0.8, Observed: true,
		}},
		CreatedAt: domain.Millis(fixedTime.UnixMilli()),
	}
	if err := pattern.Validate(); err != nil {
		t.Fatalf("sample pattern: %v", err)
	}
	return pattern
}

func TestPatternRepositoryReplaceAndFilter(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "patterns")
	ref := seedReference(t, db, project)

	first := samplePattern(t, ref, "camera.pan_l")
	second := samplePattern(t, ref, "camera.static")
	if err := db.Patterns().ReplaceForReference(ctx, ref.ID, project.ID,
		[]domain.MotionPattern{first, second}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	n, err := db.Patterns().CountForReference(ctx, ref.ID)
	if err != nil || n != 2 {
		t.Fatalf("count = %d, %v; want 2", n, err)
	}
	got, err := db.Patterns().Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Behavior != "camera.pan_l" || len(got.Evidence) != 1 || !got.Evidence[0].Observed {
		t.Fatalf("round-trip lost evidence: %+v", got)
	}
	patterns, err := db.Patterns().List(ctx, PatternFilter{
		ProjectID: project.ID, Kind: domain.PatternCamera, BehaviorPrefix: "camera.pan",
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(patterns) != 1 || patterns[0].ID != first.ID {
		t.Fatalf("filtered list = %+v", patterns)
	}
	// Replacement must not accumulate the old extraction.
	if err := db.Patterns().ReplaceForReference(ctx, ref.ID, project.ID,
		[]domain.MotionPattern{second}); err != nil {
		t.Fatalf("second replace: %v", err)
	}
	patterns, err = db.Patterns().List(ctx, PatternFilter{ReferenceID: ref.ID})
	if err != nil {
		t.Fatalf("list after replace: %v", err)
	}
	if len(patterns) != 1 || patterns[0].ID != second.ID {
		t.Fatalf("patterns after replace = %+v", patterns)
	}
}

func TestPatternRepositoryRejectsForeignReference(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "foreign")
	ref := seedReference(t, db, project)
	pattern := samplePattern(t, ref, "camera.static")
	other := domain.NewReferenceID()
	pattern.ReferenceID = other
	if err := db.Patterns().ReplaceForReference(ctx, ref.ID, project.ID,
		[]domain.MotionPattern{pattern}); err == nil {
		t.Fatal("pattern from another reference was accepted")
	}
}

func sampleRecipe(t *testing.T, ref domain.Reference, hash string) domain.Recipe {
	t.Helper()
	doc := domain.RecipeDocument{
		SchemaVersion: 1, Name: "camera_pan_left", Category: domain.CategoryCamera,
		Intent: []string{"camera_movement"}, Summary: "test",
		Requires: domain.PrimitiveRequirement{Primitives: ">=1.0.0 <2.0.0"},
		Duration: domain.DurationSpec{DefaultMS: 800, MinMS: 100, MaxMS: 2400},
		Timeline: []domain.RecipeStep{{
			Primitive: "animate", Target: "subject",
			Params: map[string]any{"property": "translate_x", "from": 0.0, "to": 8.0},
			FromT:  0, ToT: 1, Easing: domain.Easing{Type: domain.EasingLinear},
		}},
		Provenance: domain.Provenance{
			ReferenceIDs: []string{ref.ID.String()}, PatternIDs: []string{"pat_x"},
			Citations: []string{"ref:" + ref.ID.String() + "#0-800/seg_test"},
			Basis:     domain.BasisObserved,
		},
	}
	return domain.Recipe{
		ID: domain.DeriveRecipeID(ref.ID.String() + "camera_pan_left"), Name: doc.Name,
		ProjectID: ref.ProjectID, Category: doc.Category, IntentTags: doc.Intent,
		Version: "1.0.0", SchemaVersion: 1, Document: doc, ContentHash: hash,
		Status: domain.RecipeValidated, Origin: domain.OriginExtracted,
		Provenance: doc.Provenance, DurationMS: 800,
		CreatedAt: domain.Millis(fixedTime.UnixMilli()), UpdatedAt: domain.Millis(fixedTime.UnixMilli()),
	}
}

func TestRecipeRepositoryVersionsAndPromotion(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "recipes")
	ref := seedReference(t, db, project)
	recipe := sampleRecipe(t, ref, strings.Repeat("a", 64))

	created, bumped, err := db.Recipes().Save(ctx, &recipe)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !created || bumped || recipe.Version != "1.0.0" {
		t.Fatalf("first save created=%v bumped=%v version=%s", created, bumped, recipe.Version)
	}
	// Identical content is a no-op version-wise.
	again := recipe
	created, bumped, err = db.Recipes().Save(ctx, &again)
	if err != nil {
		t.Fatalf("second save: %v", err)
	}
	if created || bumped || again.Version != "1.0.0" {
		t.Fatalf("idempotent save created=%v bumped=%v version=%s", created, bumped, again.Version)
	}

	// A changed document appends a PATCH revision.
	changed := recipe
	changed.ContentHash = strings.Repeat("b", 64)
	changed.Document.Summary = "a changed document"
	created, bumped, err = db.Recipes().Save(ctx, &changed)
	if err != nil {
		t.Fatalf("changed save: %v", err)
	}
	if created || !bumped || changed.Version != "1.0.1" {
		t.Fatalf("changed save created=%v bumped=%v version=%s", created, bumped, changed.Version)
	}
	versions, err := db.Recipes().Versions(ctx, recipe.ID)
	if err != nil {
		t.Fatalf("versions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions = %d, want 2", len(versions))
	}
	old, err := db.Recipes().Get(ctx, recipe.ID, "1.0.0")
	if err != nil {
		t.Fatalf("get old: %v", err)
	}
	if old.ContentHash != strings.Repeat("a", 64) {
		t.Fatalf("historical content hash = %s", old.ContentHash)
	}
	if _, err := db.Recipes().Promote(ctx, recipe.ID); err != nil {
		t.Fatalf("promote: %v", err)
	}
	promoted, err := db.Recipes().Get(ctx, recipe.ID, "")
	if err != nil {
		t.Fatalf("get promoted: %v", err)
	}
	if promoted.Status != domain.RecipePromoted {
		t.Fatalf("status = %s, want promoted", promoted.Status)
	}
	// Re-saving the same content must not undo the promotion.
	third := changed
	if _, _, err := db.Recipes().Save(ctx, &third); err != nil {
		t.Fatalf("save after promote: %v", err)
	}
	if third.Status != domain.RecipePromoted {
		t.Fatalf("save after promote changed status to %s", third.Status)
	}
}

func TestRecipeRepositoryFilters(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	project := sampleProject(t, db.Clock(), "filters")
	ref := seedReference(t, db, project)
	recipe := sampleRecipe(t, ref, strings.Repeat("c", 64))
	if _, _, err := db.Recipes().Save(ctx, &recipe); err != nil {
		t.Fatalf("save: %v", err)
	}
	hits, err := db.Recipes().List(ctx, RecipeFilter{
		ProjectID: project.ID, IncludeGlobal: true, Category: domain.CategoryCamera,
		Intent: "camera_movement", Status: domain.RecipeValidated,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != recipe.ID {
		t.Fatalf("hits = %+v", hits)
	}
	if len(hits[0].Document.Timeline) != 1 {
		t.Fatalf("list did not load the current document: %+v", hits[0].Document)
	}
	none, err := db.Recipes().List(ctx, RecipeFilter{Category: domain.CategoryTypography})
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("unexpected hits: %+v", none)
	}
}

func TestPrimitiveRepositorySync(t *testing.T) {
	db := migratedTestDB(t)
	ctx := context.Background()
	catalog := knowledge.DefaultCatalog().List()
	changed, err := db.Primitives().Sync(ctx, catalog, domain.Millis(fixedTime.UnixMilli()))
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if changed != len(catalog) {
		t.Fatalf("synced %d primitives, want %d", changed, len(catalog))
	}
	again, err := db.Primitives().Sync(ctx, catalog, domain.Millis(fixedTime.UnixMilli()))
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if again != 0 {
		t.Fatalf("idempotent sync changed %d rows", again)
	}
	primitive, err := db.Primitives().Get(ctx, "animate")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(primitive.Params) == 0 {
		t.Fatalf("persisted primitive lost parameters: %+v", primitive)
	}
}
