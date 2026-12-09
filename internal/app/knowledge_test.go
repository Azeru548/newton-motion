package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"newton/internal/domain"
)

func knowledgeScene(payload domain.MotionPayload, in, out domain.TransitionKind) domain.SceneAnalysis {
	return domain.SceneAnalysis{
		Motion: payload, Energy: domain.EnergyPayload{Mean: 0.05},
		TransitionIn: in, TransitionOut: out,
		Confidence:  0.9,
		Composition: domain.CompositionPayload{ShotSize: domain.ShotMedium},
	}
}

func TestExtractKnowledgePersistsIdempotentlyAndRetrieves(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("knowledge-reference"))
	setShots(t, service, ref,
		shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 900}, scene: knowledgeScene(
			domain.MotionPayload{Category: domain.MotionPanLeft, Confidence: 0.8, DX: -0.2},
			domain.TransitionFadeIn, domain.TransitionDissolve)},
		shotSpec{ordinal: 1, r: domain.TimeRange{Start: 900, End: 1800}, scene: knowledgeScene(
			domain.MotionPayload{Category: domain.MotionZoomIn, Confidence: 0.85, Zoom: 0.1},
			domain.TransitionDissolve, domain.TransitionFadeOut)},
	)
	ctx := context.Background()
	first, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{ReferenceID: ref.ID.String()})
	if err != nil {
		t.Fatalf("ExtractKnowledge: %v", err)
	}
	if first.Patterns == 0 || first.Recipes == 0 {
		t.Fatalf("extraction produced no knowledge: %+v", first)
	}
	if first.PatternsInferred != 0 || first.Interpreted {
		t.Fatalf("deterministic extraction claimed inference: %+v", first)
	}
	patterns, err := service.ListPatterns(ctx, KnowledgeFilter{ReferenceID: ref.ID.String()})
	if err != nil {
		t.Fatalf("ListPatterns: %v", err)
	}
	if len(patterns) != first.Patterns {
		t.Fatalf("stored patterns = %d, want %d", len(patterns), first.Patterns)
	}
	ids := make([]string, len(patterns))
	for i, pattern := range patterns {
		ids[i] = pattern.ID.String()
	}
	recipes, err := service.ListRecipes(ctx, RecipeFilter{ProjectRef: project.ID.String()})
	if err != nil {
		t.Fatalf("ListRecipes: %v", err)
	}
	if len(recipes) != first.Recipes {
		t.Fatalf("stored recipes = %d, want %d", len(recipes), first.Recipes)
	}

	second, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{ReferenceID: ref.ID.String()})
	if err != nil {
		t.Fatalf("second ExtractKnowledge: %v", err)
	}
	if second.Patterns != first.Patterns {
		t.Fatalf("patterns changed on re-extraction: %d vs %d", second.Patterns, first.Patterns)
	}
	if second.RecipesCreated != 0 || second.RecipeVersions != 0 {
		t.Fatalf("re-extraction was not idempotent: %+v", second)
	}
	again, err := service.ListPatterns(ctx, KnowledgeFilter{ReferenceID: ref.ID.String()})
	if err != nil {
		t.Fatalf("ListPatterns again: %v", err)
	}
	for i := range again {
		if again[i].ID.String() != ids[i] {
			t.Fatalf("pattern %d id changed: %s vs %s", i, again[i].ID, ids[i])
		}
	}

	// Retrieval by behaviour and timing, then semantic recipe search.
	pan, err := service.ListPatterns(ctx, KnowledgeFilter{
		ReferenceID: ref.ID.String(), Behavior: "camera.pan",
	})
	if err != nil {
		t.Fatalf("filtered patterns: %v", err)
	}
	if len(pan) != 1 || pan[0].Behavior != "camera.pan_l" {
		t.Fatalf("pan filter = %+v", pan)
	}
	timing, err := service.ListPatterns(ctx, KnowledgeFilter{
		ReferenceID: ref.ID.String(), Kind: string(domain.PatternTiming), MaxDurationMS: 1000,
	})
	if err != nil {
		t.Fatalf("timing patterns: %v", err)
	}
	if len(timing) == 0 {
		t.Fatal("timing filter returned no patterns")
	}
	hits, err := service.SearchRecipes(ctx, RecipeSearchRequest{
		ProjectRef: project.ID.String(), Query: "camera pan movement", K: 5,
	})
	if err != nil {
		t.Fatalf("SearchRecipes: %v", err)
	}
	if hits.Returned == 0 {
		t.Fatalf("semantic recipe search returned nothing: %+v", hits)
	}
	recipe, err := service.GetRecipe(ctx, recipes[0].ID.String(), "")
	if err != nil {
		t.Fatalf("GetRecipe: %v", err)
	}
	if recipe.ContentHash == "" || len(recipe.Document.Timeline) == 0 {
		t.Fatalf("recipe round-trip incomplete: %+v", recipe)
	}
	bound, _, err := service.ResolveRecipe(ctx, recipes[0].ID.String(), "", nil)
	if err != nil {
		t.Fatalf("ResolveRecipe: %v", err)
	}
	if bound.DurationMS <= 0 || len(bound.Steps) == 0 {
		t.Fatalf("resolved recipe = %+v", bound)
	}
}

func TestExtractKnowledgeRefusesUnanalysedReference(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("no-shots"))
	_, err := service.ExtractKnowledge(context.Background(), KnowledgeExtractionRequest{
		ReferenceID: ref.ID.String(),
	})
	if err == nil {
		t.Fatal("extraction without scenes succeeded")
	}
}

func TestInterpretRequiresConfigurationAndMarksClaimsInferred(t *testing.T) {
	service, work := newTestService(t)
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("interpret"))
	setShots(t, service, ref, shotSpec{
		ordinal: 0, r: domain.TimeRange{Start: 0, End: 800},
		scene: knowledgeScene(domain.MotionPayload{Category: domain.MotionStatic, Confidence: 0.8},
			domain.TransitionNone, domain.TransitionNone),
	})
	ctx := context.Background()
	if _, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{
		ReferenceID: ref.ID.String(), Interpret: true,
	}); err == nil {
		t.Fatal("--interpret without [llm] configuration succeeded")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "test-vision",
			"choices": []any{map[string]any{
				"message": map[string]any{"content": fmt.Sprintf(`{"patterns":[{
					"segment_id":%q,"kind":"easing","behavior":"easing.ease_out",
					"start_ms":0,"end_ms":800,"confidence":0.6,
					"rationale":"the measured hold ends with a soft settle"}],
					"summary":"one easing claim"}`, domain.SegmentID(ref.ID, domain.SegmentShot, 0))},
			}},
		})
	}))
	defer server.Close()
	service.cfg.Config.LLM.BaseURL = server.URL + "/v1"
	service.cfg.Config.LLM.Model = "test-vision"
	service.cfg.Config.LLM.TimeoutMS = 5000

	result, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{
		ReferenceID: ref.ID.String(), Interpret: true,
	})
	if err != nil {
		t.Fatalf("interpreted extraction: %v", err)
	}
	if !result.Interpreted || result.PatternsInferred != 1 || result.Model != "test-vision" {
		t.Fatalf("interpreted result = %+v", result)
	}
	patterns, err := service.ListPatterns(ctx, KnowledgeFilter{ReferenceID: ref.ID.String()})
	if err != nil {
		t.Fatalf("ListPatterns: %v", err)
	}
	found := false
	for _, pattern := range patterns {
		if pattern.Basis != domain.BasisInferred {
			continue
		}
		found = true
		if pattern.Evidence[0].Observed {
			t.Fatalf("inferred pattern has observed evidence: %+v", pattern)
		}
		if pattern.Citation == "" {
			t.Fatalf("inferred pattern lost the scene citation: %+v", pattern)
		}
		if pattern.ExtractorVersion != "test-vision" {
			t.Fatalf("inferred pattern model = %s", pattern.ExtractorVersion)
		}
	}
	if !found {
		t.Fatal("inferred claim was not stored")
	}
}
