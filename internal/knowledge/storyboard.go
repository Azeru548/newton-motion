package knowledge

import (
	"fmt"
	"sort"
	"strings"

	"newton/internal/domain"
)

// ValidateSceneGraph runs deterministic storyboard checks that need the
// primitive catalogue and the stored recipe documents. Structural invariants
// and the total timeline are enforced first by domain.SceneGraph.Validate.
// Findings are returned rather than the first error so a repair attempt can see
// every fix that is needed.
func ValidateSceneGraph(graph domain.SceneGraph, rate domain.Rate, targetDuration domain.Millis,
	recipes map[string]domain.Recipe, catalog *Catalog) []domain.RecipeFinding {
	if catalog == nil {
		catalog = DefaultCatalog()
	}
	var findings []domain.RecipeFinding
	add := func(f domain.RecipeFinding) { findings = append(findings, f) }

	if err := graph.Validate(rate, targetDuration); err != nil {
		add(domain.RecipeFinding{
			Severity: "error", Code: "scene_graph", Path: "scene_graph",
			Message: err.Error(),
		})
	}

	for i, scene := range graph.Scenes {
		for j, motion := range scene.Motion {
			path := fmt.Sprintf("scenes[%d].motion[%d]", i, j)
			primitive, ok := catalog.Get(motion.Primitive)
			if !ok {
				add(errorFinding("primitive.unknown", path+".primitive",
					"unknown primitive %q", motion.Primitive))
				continue
			}
			for _, spec := range primitive.Params {
				value, present := motion.Params[spec.Name]
				if !present {
					if spec.Required && spec.Default == nil {
						add(errorFinding("param.required", path+".params."+spec.Name,
							"primitive %q requires parameter %q", primitive.Name, spec.Name))
					}
					continue
				}
				if _, isSlot := slotRef(value); isSlot {
					add(errorFinding("param.slot", path+".params."+spec.Name,
						"storyboard parameters must be concrete, not slot references"))
					continue
				}
				if err := checkValue(spec.Type, value, spec.Min, spec.Max, spec.Enum, nil); err != nil {
					add(errorFinding("param.value", path+".params."+spec.Name,
						"parameter %q: %v", spec.Name, err))
				}
			}
			for name := range motion.Params {
				if _, ok := Spec(primitive, name); !ok {
					add(errorFinding("param.unknown", path+".params."+name,
						"primitive %q has no parameter %q", primitive.Name, name))
				}
			}
		}

		for j, binding := range scene.Recipes {
			path := fmt.Sprintf("scenes[%d].recipes[%d]", i, j)
			recipe, ok := recipes[binding.RecipeID]
			if !ok {
				add(errorFinding("recipe.unknown", path+".recipe_id",
					"recipe %q is not available in this project or its shared library", binding.RecipeID))
				continue
			}
			if recipe.Status == domain.RecipeRejected || recipe.Status == domain.RecipeIncompatible {
				add(errorFinding("recipe.unavailable", path+".recipe_id",
					"recipe %q is %s", binding.RecipeID, recipe.Status))
				continue
			}
			bindings := make(map[string]any, len(binding.Slots)+1)
			for key, value := range binding.Slots {
				bindings[key] = value
			}
			bindings["duration"] = float64(binding.DurationMS)
			resolved, err := Resolve(recipe.Document, bindings)
			if err != nil {
				add(errorFinding("recipe.binding", path,
					"recipe %s cannot be bound: %v", binding.RecipeID, err))
				continue
			}
			if resolved.DurationMS != binding.DurationMS {
				add(errorFinding("recipe.duration", path+".duration_ms",
					"recipe %s resolves to %dms, not %dms", binding.RecipeID,
					resolved.DurationMS, binding.DurationMS))
			}
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Code < findings[j].Code
	})
	return findings
}

// FindingsMessages renders findings as bounded repair feedback for a planner.
func FindingsMessages(findings []domain.RecipeFinding) []string {
	var out []string
	seen := map[string]bool{}
	for _, finding := range findings {
		if finding.Severity != "error" {
			continue
		}
		text := strings.TrimSpace(finding.Path + ": " + finding.Message)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, text)
		if len(out) >= 32 {
			break
		}
	}
	return out
}
