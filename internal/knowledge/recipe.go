package knowledge

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"newton/internal/domain"
)

// ResolvedStep is a recipe step with slots bound and its normalised window
// converted to milliseconds. It is data for the renderer, never code.
type ResolvedStep struct {
	Primitive string
	Target    string
	Params    map[string]any
	FromT     float64
	ToT       float64
	StartMS   int64
	EndMS     int64
	Easing    domain.Easing
}

// ResolvedRecipe is a recipe bound to concrete slot values.
type ResolvedRecipe struct {
	Name       string
	Category   domain.RecipeCategory
	DurationMS int64
	Steps      []ResolvedStep
}

// CanonicalJSON returns a deterministic encoding of a recipe document.
// encoding/json sorts map keys, so equal documents produce equal bytes.
func CanonicalJSON(doc domain.RecipeDocument) ([]byte, error) {
	return json.Marshal(doc)
}

// ContentHash returns the digest of a document's canonical encoding.
func ContentHash(doc domain.RecipeDocument) (string, error) {
	raw, err := CanonicalJSON(doc)
	if err != nil {
		return "", fmt.Errorf("encode recipe: %w", err)
	}
	return domain.Recipe{}.ContentHashOf(raw), nil
}

// Resolve binds slot values and converts a validated document to concrete
// steps. bindings override slot defaults. Unknown binding keys are refused so a
// typo cannot silently produce a different animation.
func Resolve(doc domain.RecipeDocument, bindings map[string]any) (ResolvedRecipe, error) {
	findings := ValidateDocument(doc, DefaultCatalog())
	if HasErrors(findings) {
		return ResolvedRecipe{}, fmt.Errorf("recipe is invalid: %s", firstFinding(findings))
	}
	slots := make(map[string]any, len(doc.Slots))
	for _, slot := range doc.Slots {
		slots[slot.Name] = slot.Default
	}
	for name, value := range bindings {
		slot, ok := slotByName(doc.Slots, name)
		if !ok {
			if name == "duration" {
				continue
			}
			return ResolvedRecipe{}, fmt.Errorf("unknown slot %q", name)
		}
		if err := checkValue(slot.Type, value, slot.Min, slot.Max, slot.Enum, nil); err != nil {
			return ResolvedRecipe{}, fmt.Errorf("slot %q: %w", name, err)
		}
		slots[name] = value
	}
	duration := doc.Duration.DefaultMS
	if raw, ok := bindings["duration"]; ok {
		v, ok := numberValue(raw)
		if !ok {
			return ResolvedRecipe{}, fmt.Errorf("duration must be a number")
		}
		duration = int64(math.Round(v))
	}
	if duration < doc.Duration.MinMS || duration > doc.Duration.MaxMS {
		return ResolvedRecipe{}, fmt.Errorf("duration %dms is outside [%d,%d]",
			duration, doc.Duration.MinMS, doc.Duration.MaxMS)
	}

	out := ResolvedRecipe{Name: doc.Name, Category: doc.Category, DurationMS: duration}
	for i, step := range doc.Timeline {
		primitive, ok := DefaultCatalog().Get(step.Primitive)
		if !ok {
			return ResolvedRecipe{}, fmt.Errorf("timeline[%d]: unknown primitive %q", i, step.Primitive)
		}
		params := map[string]any{}
		for _, spec := range primitive.Params {
			raw, present := step.Params[spec.Name]
			if !present {
				if spec.Default != nil {
					params[spec.Name] = spec.Default
				}
				continue
			}
			if name, isSlot := slotRef(raw); isSlot {
				value, ok := slots[name]
				if !ok || value == nil {
					return ResolvedRecipe{}, fmt.Errorf("timeline[%d].%s: slot %q has no value", i, spec.Name, name)
				}
				params[spec.Name] = value
				continue
			}
			params[spec.Name] = raw
		}
		start := int64(math.Round(step.FromT * float64(duration)))
		end := int64(math.Round(step.ToT * float64(duration)))
		if end <= start {
			end = start + 1
		}
		out.Steps = append(out.Steps, ResolvedStep{
			Primitive: step.Primitive, Target: step.Target, Params: params,
			FromT: step.FromT, ToT: step.ToT, StartMS: start, EndMS: end, Easing: step.Easing,
		})
	}
	return out, nil
}

// RecipeEmbeddingText is the stable semantic text indexed for a recipe. It
// names the behaviour, category and intent rather than arbitrary prose, so a
// query for "push in on the product" can retrieve a camera recipe.
func RecipeEmbeddingText(doc domain.RecipeDocument) string {
	parts := []string{
		"recipe", doc.Name, string(doc.Category),
		strings.Join(doc.Intent, " "), doc.Summary,
	}
	for _, step := range doc.Timeline {
		parts = append(parts, step.Primitive, step.Target, string(step.Easing.Type))
		for name := range step.Params {
			parts = append(parts, name)
		}
	}
	parts = append(parts, doc.Constraints...)
	return strings.Join(parts, " ")
}

// SlotNames returns declared slot names in order, for CLI help.
func SlotNames(doc domain.RecipeDocument) []string {
	out := make([]string, len(doc.Slots))
	for i, slot := range doc.Slots {
		out[i] = slot.Name
	}
	return out
}

func slotByName(slots []domain.Slot, name string) (domain.Slot, bool) {
	for _, slot := range slots {
		if slot.Name == name {
			return slot, true
		}
	}
	return domain.Slot{}, false
}

func firstFinding(findings []domain.RecipeFinding) string {
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Path < findings[j].Path })
	for _, f := range findings {
		if f.Severity == "error" {
			return f.Path + ": " + f.Message
		}
	}
	return "unknown validation failure"
}
