package knowledge

import (
	"testing"

	"newton/internal/domain"
)

func testScene(ref domain.ReferenceID, id string, start, end domain.Millis,
	motion domain.MotionCategory, in, out domain.TransitionKind) SceneSource {
	segment := domain.Segment{
		ID: id, ReferenceID: ref, Kind: domain.SegmentShot,
		Range: domain.TimeRange{Start: start, End: end},
	}
	scene := domain.SceneAnalysis{
		SchemaVersion: 1, ReferenceID: ref.String(), SegmentID: id, Ordinal: 0,
		Range:         domain.SpanOf(segment.Range),
		Motion:        domain.MotionPayload{SchemaVersion: 1, Category: motion, Confidence: 0.8, DX: -0.1},
		Energy:        domain.EnergyPayload{SchemaVersion: 1, Mean: 0.05},
		TransitionIn:  in,
		TransitionOut: out,
	}
	return SceneSource{Segment: segment, Scene: scene}
}

func TestExtractIsDeterministicAndCitesObservedEvidence(t *testing.T) {
	ref := domain.NewReferenceID()
	scenes := []SceneSource{
		testScene(ref, "seg_one", 0, 800, domain.MotionPanLeft,
			domain.TransitionFadeIn, domain.TransitionDissolve),
		testScene(ref, "seg_two", 800, 1600, domain.MotionZoomIn,
			domain.TransitionDissolve, domain.TransitionFadeOut),
	}
	now := domain.Millis(1000)
	first, err := Extract(scenes, now)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	second, err := Extract(scenes, now)
	if err != nil {
		t.Fatalf("Extract second: %v", err)
	}
	if len(first.Patterns) != len(second.Patterns) {
		t.Fatalf("pattern counts differ: %d vs %d", len(first.Patterns), len(second.Patterns))
	}
	for i := range first.Patterns {
		if first.Patterns[i].ID != second.Patterns[i].ID {
			t.Fatalf("pattern %d id is not deterministic: %s vs %s",
				i, first.Patterns[i].ID, second.Patterns[i].ID)
		}
		if first.Patterns[i].Basis != domain.BasisObserved {
			t.Fatalf("pattern %d basis = %s, want observed", i, first.Patterns[i].Basis)
		}
		for _, evidence := range first.Patterns[i].Evidence {
			if !evidence.Observed {
				t.Fatalf("observed pattern cites unobserved evidence: %+v", evidence)
			}
			if evidence.Citation == "" {
				t.Fatalf("pattern %s has evidence without a citation", first.Patterns[i].ID)
			}
		}
	}
	if len(first.Recipes) == 0 {
		t.Fatal("pan/zoom/fade scenes should produce recipes")
	}
	for _, recipe := range first.Recipes {
		if len(recipe.Findings) > 0 && HasErrors(recipe.Findings) {
			t.Fatalf("recipe %s rejected: %+v", recipe.ID, recipe.Findings)
		}
		if recipe.ContentHash == "" {
			t.Fatalf("recipe %s has no content hash", recipe.ID)
		}
		if len(recipe.Provenance.PatternIDs) == 0 || len(recipe.Provenance.Citations) == 0 {
			t.Fatalf("recipe %s lost provenance: %+v", recipe.ID, recipe.Provenance)
		}
	}
}

func TestExtractSkipsUnsupportedBehavioursInsteadOfInventingThem(t *testing.T) {
	ref := domain.NewReferenceID()
	scene := testScene(ref, "seg_cut", 0, 500, domain.MotionStatic,
		domain.TransitionCut, domain.TransitionCut)
	got, err := Extract([]SceneSource{scene}, 10)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	for _, pattern := range got.Patterns {
		if pattern.Kind == domain.PatternEntrance || pattern.Kind == domain.PatternExit {
			t.Fatalf("a cut must not be reported as an entrance or exit: %+v", pattern)
		}
	}
	for _, recipe := range got.Recipes {
		if recipe.Category == domain.CategoryTransition {
			t.Fatalf("a cut must not produce a transition recipe: %+v", recipe.Document.Name)
		}
	}
}

func TestResolveBindsSlotsAndDuration(t *testing.T) {
	ref := domain.NewReferenceID()
	extracted, err := Extract([]SceneSource{
		testScene(ref, "seg_pan", 0, 900, domain.MotionPanRight,
			domain.TransitionNone, domain.TransitionNone),
	}, 10)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	var doc domain.RecipeDocument
	for _, recipe := range extracted.Recipes {
		if recipe.Document.Name != "" && len(recipe.Document.Slots) > 0 {
			doc = recipe.Document
			break
		}
	}
	if doc.Name == "" {
		t.Fatal("no parameterised recipe was extracted")
	}
	resolved, err := Resolve(doc, map[string]any{"distance": 12.0, "duration": 600.0})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.DurationMS != 600 {
		t.Fatalf("duration = %d, want 600", resolved.DurationMS)
	}
	if len(resolved.Steps) == 0 || resolved.Steps[0].Params["to"] != 12.0 {
		t.Fatalf("slot binding was not applied: %+v", resolved.Steps)
	}
	if _, err := Resolve(doc, map[string]any{"unknown": 1.0}); err == nil {
		t.Fatal("unknown slot must be refused")
	}
	if _, err := Resolve(doc, map[string]any{"duration": 10.0}); err == nil {
		t.Fatal("out-of-range duration must be refused")
	}
}

func TestValidateRejectsUnknownPrimitiveAndBadSlot(t *testing.T) {
	doc := domain.RecipeDocument{
		SchemaVersion: SchemaVersion, Name: "bad", Category: domain.CategoryCamera,
		Intent:   []string{"test"},
		Requires: domain.PrimitiveRequirement{Primitives: ">=1.0.0 <2.0.0"},
		Duration: domain.DurationSpec{DefaultMS: 300, MinMS: 100, MaxMS: 1000},
		Timeline: []domain.RecipeStep{{
			Primitive: "not_a_primitive", Target: "subject",
			Params: map[string]any{"missing": "$slot:nope"},
			FromT:  0, ToT: 1, Easing: domain.Easing{Type: domain.EasingLinear},
		}},
		Provenance: domain.Provenance{ReferenceIDs: []string{domain.NewReferenceID().String()}},
	}
	findings := ValidateDocument(doc, DefaultCatalog())
	if !HasErrors(findings) {
		t.Fatalf("invalid recipe produced no errors: %+v", findings)
	}
	foundUnknown := false
	for _, finding := range findings {
		if finding.Code == "primitive.unknown" {
			foundUnknown = true
		}
	}
	if !foundUnknown {
		t.Fatalf("findings do not name the unknown primitive: %+v", findings)
	}
}

func TestCatalogIsClosedAndTyped(t *testing.T) {
	catalog := DefaultCatalog()
	if catalog.Version() != CatalogVersion {
		t.Fatalf("catalogue version = %s", catalog.Version())
	}
	names := catalog.Names()
	if len(names) < 18 {
		t.Fatalf("catalogue has %d primitives, want at least 18", len(names))
	}
	for _, primitive := range catalog.List() {
		if primitive.Version != CatalogVersion {
			t.Fatalf("%s version = %s", primitive.Name, primitive.Version)
		}
		if primitive.Summary == "" {
			t.Fatalf("%s has no summary", primitive.Name)
		}
		for _, spec := range primitive.Params {
			if !spec.Type.Valid() {
				t.Fatalf("%s.%s has unknown type %q", primitive.Name, spec.Name, spec.Type)
			}
		}
	}
}
