package knowledge

import (
	"strings"
	"testing"

	"newton/internal/domain"
)

func testStoryboardGraph() domain.SceneGraph {
	return domain.SceneGraph{
		SchemaVersion: domain.SceneGraphSchemaVersion,
		Scenes: []domain.Scene{{
			ID: "scene_one", Intent: domain.BeatEstablish, Summary: "Reveal",
			DurationMS: 1200, Background: "bg",
			Layers: []domain.Layer{{
				ID: "title", Kind: domain.LayerText,
				Box: domain.Box{X: 0.1, Y: 0.1, W: 0.8, H: 0.2}, Z: 1, Opacity: 1,
				Text: &domain.TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 96, Align: "left"},
			}},
			Motion: []domain.MotionSpec{{
				Primitive: "opacity", TargetLayerID: "title",
				Params:  map[string]any{"from": 0.0, "to": 1.0},
				StartMS: 0, EndMS: 400, Easing: domain.Easing{Type: domain.EasingLinear},
			}},
			Recipes: []domain.RecipeBinding{{
				RecipeID: domain.DeriveRecipeID("test-story").String(), TargetLayerID: "title",
				DurationMS: 1000, Slots: map[string]any{"subject": "title", "from": 0.2},
			}},
		}},
	}
}

func testRecipeDocument() domain.RecipeDocument {
	return domain.RecipeDocument{
		SchemaVersion: SchemaVersion,
		Name:          "test_reveal", Category: domain.CategoryProduct,
		Intent: []string{"reveal"}, Summary: "test",
		Requires: domain.PrimitiveRequirement{Primitives: ">=1.0 <2.0"},
		Duration: domain.DurationSpec{DefaultMS: 1000, MinMS: 200, MaxMS: 2000},
		Slots: []domain.Slot{
			{Name: "subject", Type: domain.ParamAssetRef},
			{Name: "from", Type: domain.ParamNumber, Default: 0.5},
		},
		Timeline: []domain.RecipeStep{{
			Primitive: "opacity", Target: "slot:subject",
			Params: map[string]any{"from": "$slot:from", "to": 1.0},
			FromT:  0, ToT: 1, Easing: domain.Easing{Type: domain.EasingLinear},
		}},
		Provenance: domain.Provenance{
			ReferenceIDs: []string{domain.NewReferenceID().String()},
			Basis:        domain.BasisObserved,
		},
	}
}

func TestValidateSceneGraphChecksPrimitivesAndRecipeBindings(t *testing.T) {
	graph := testStoryboardGraph()
	recipeID := graph.Scenes[0].Recipes[0].RecipeID
	doc := testRecipeDocument()
	recipe := domain.Recipe{ID: domain.RecipeID(recipeID), Status: domain.RecipeValidated, Document: doc}
	findings := ValidateSceneGraph(graph, domain.Rate{Num: 30, Den: 1}, 1200,
		map[string]domain.Recipe{recipeID: recipe}, DefaultCatalog())
	if HasErrors(findings) {
		t.Fatalf("valid graph rejected: %+v", findings)
	}

	bad := testStoryboardGraph()
	bad.Scenes[0].Motion[0].Primitive = "shell"
	findings = ValidateSceneGraph(bad, domain.Rate{Num: 30, Den: 1}, 1200, nil, DefaultCatalog())
	if !HasErrors(findings) || !strings.Contains(strings.Join(FindingsMessages(findings), " "), "unknown primitive") {
		t.Fatalf("unknown primitive findings = %+v", findings)
	}

	bad = testStoryboardGraph()
	bad.Scenes[0].Motion[0].Params["from"] = 9.0
	findings = ValidateSceneGraph(bad, domain.Rate{Num: 30, Den: 1}, 1200, nil, DefaultCatalog())
	if !HasErrors(findings) {
		t.Fatal("out-of-range primitive parameter accepted")
	}

	bad = testStoryboardGraph()
	bad.Scenes[0].Recipes[0].Slots["from"] = "not-a-number"
	findings = ValidateSceneGraph(bad, domain.Rate{Num: 30, Den: 1}, 1200,
		map[string]domain.Recipe{recipeID: recipe}, DefaultCatalog())
	if !HasErrors(findings) {
		t.Fatal("out-of-range recipe slot accepted")
	}

	findings = ValidateSceneGraph(graph, domain.Rate{Num: 30, Den: 1}, 1200, nil, DefaultCatalog())
	if !HasErrors(findings) {
		t.Fatal("unknown recipe accepted")
	}
}
