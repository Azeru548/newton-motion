package knowledge

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"newton/internal/domain"
)

// MinerVersion is the version of the deterministic extraction rules. It is part
// of every pattern and recipe id, so improving the miner creates new rows
// instead of silently rewriting the meaning of old ones.
const MinerVersion = "1.0.0"

// SceneSource is the deterministic Phase 1 material the miner reads. Keyframes
// are not needed for extraction; they exist for the optional interpreter.
type SceneSource struct {
	Segment domain.Segment
	Scene   domain.SceneAnalysis
}

// Extraction is the deterministic result before persistence.
type Extraction struct {
	Patterns []domain.MotionPattern
	Recipes  []domain.Recipe
}

// Extract mines supported motion behaviours from analysed scenes. It invents no
// evidence: every pattern cites the observation it came from, and behaviours
// the stored aggregates cannot establish are simply absent.
func Extract(scenes []SceneSource, now domain.Millis) (Extraction, error) {
	catalog := DefaultCatalog()
	var out Extraction
	seen := map[domain.PatternID]bool{}
	add := func(pattern domain.MotionPattern) error {
		if seen[pattern.ID] {
			return nil
		}
		if err := pattern.Validate(); err != nil {
			return fmt.Errorf("pattern %s: %w", pattern.ID, err)
		}
		seen[pattern.ID] = true
		out.Patterns = append(out.Patterns, pattern)
		return nil
	}

	for _, source := range scenes {
		if pattern := cameraPattern(source, now); pattern != nil {
			if err := add(*pattern); err != nil {
				return Extraction{}, err
			}
		}
		for _, pattern := range transitionPatterns(source, now) {
			if err := add(pattern); err != nil {
				return Extraction{}, err
			}
		}
		for _, pattern := range timingPatterns(source, now) {
			if err := add(pattern); err != nil {
				return Extraction{}, err
			}
		}
	}
	sort.SliceStable(out.Patterns, func(i, j int) bool {
		if out.Patterns[i].ReferenceID != out.Patterns[j].ReferenceID {
			return out.Patterns[i].ReferenceID < out.Patterns[j].ReferenceID
		}
		if out.Patterns[i].Start != out.Patterns[j].Start {
			return out.Patterns[i].Start < out.Patterns[j].Start
		}
		return out.Patterns[i].ID < out.Patterns[j].ID
	})

	for _, pattern := range out.Patterns {
		recipe, ok := recipeFor(pattern)
		if !ok {
			continue
		}
		doc := recipe.Document
		findings := ValidateDocument(doc, catalog)
		recipe.Findings = findings
		recipe.Status = domain.RecipeValidated
		if HasErrors(findings) {
			recipe.Status = domain.RecipeRejected
		}
		hash, err := ContentHash(doc)
		if err != nil {
			return Extraction{}, err
		}
		recipe.ContentHash = hash
		recipe.SchemaVersion = doc.SchemaVersion
		recipe.DurationMS = domain.Millis(doc.Duration.DefaultMS)
		recipe.UpdatedAt = now
		out.Recipes = append(out.Recipes, recipe)
	}
	sort.SliceStable(out.Recipes, func(i, j int) bool { return out.Recipes[i].ID < out.Recipes[j].ID })
	return out, nil
}

func evidenceFor(source SceneSource, kind domain.ObservationKind, detail string, confidence float64) domain.Evidence {
	return domain.Evidence{
		Kind: "observation", Ref: string(kind), Citation: source.Segment.Citation(),
		Start: source.Segment.Range.Start, End: source.Segment.Range.End,
		Confidence: clampUnit(confidence), Observed: true, Detail: detail,
	}
}

func basePattern(source SceneSource, kind domain.PatternKind, behavior string,
	confidence float64, now domain.Millis) domain.MotionPattern {
	seed := strings.Join([]string{
		source.Segment.ReferenceID.String(), source.Segment.ID,
		string(kind), behavior, MinerVersion,
	}, "|")
	return domain.MotionPattern{
		SchemaVersion: 1,
		ID:            domain.DerivePatternID(seed),
		ReferenceID:   source.Segment.ReferenceID,
		SegmentID:     source.Segment.ID,
		Kind:          kind, Behavior: behavior,
		Citation:         source.Segment.Citation(),
		Start:            source.Segment.Range.Start,
		End:              source.Segment.Range.End,
		Confidence:       clampUnit(confidence),
		Basis:            domain.BasisObserved,
		Extractor:        "motion.deterministic",
		ExtractorVersion: MinerVersion,
		CreatedAt:        now,
	}
}

func cameraPattern(source SceneSource, now domain.Millis) *domain.MotionPattern {
	motion := source.Scene.Motion
	if motion.Category == "" || !motion.Category.Valid() {
		return nil
	}
	behavior := "camera." + string(motion.Category)
	pattern := basePattern(source, domain.PatternCamera, behavior, motion.Confidence, now)
	pattern.Evidence = []domain.Evidence{evidenceFor(source, domain.ObservationCamera,
		fmt.Sprintf("dx=%.4f dy=%.4f zoom=%.4f jitter=%.4f", motion.DX, motion.DY, motion.Zoom, motion.Jitter),
		motion.Confidence)}
	return &pattern
}

func transitionPatterns(source SceneSource, now domain.Millis) []domain.MotionPattern {
	var out []domain.MotionPattern
	add := func(kind domain.TransitionKind, at domain.Millis, field string) {
		if kind == "" || kind == domain.TransitionNone {
			return
		}
		behavior := "transition." + string(kind)
		if kind == domain.TransitionFadeIn {
			behavior = "entrance.fade"
		}
		if kind == domain.TransitionFadeOut {
			behavior = "exit.fade"
		}
		pattern := basePattern(source, patternKindFor(kind), behavior, source.Scene.Confidence, now)
		pattern.Evidence = []domain.Evidence{evidenceFor(source, domain.ObservationComposition,
			fmt.Sprintf("%s=%s", field, kind), source.Scene.Confidence)}
		if kind == domain.TransitionFadeIn || kind == domain.TransitionFadeOut {
			pattern.Kind = patternKindFor(kind)
		}
		out = append(out, pattern)
	}
	add(source.Scene.TransitionIn, source.Segment.Range.Start, "transition_in")
	add(source.Scene.TransitionOut, source.Segment.Range.End, "transition_out")

	// A zoom is an observed transformation as well as camera movement.
	motion := source.Scene.Motion
	if motion.Category == domain.MotionZoomIn || motion.Category == domain.MotionZoomOut {
		pattern := basePattern(source, domain.PatternTransformation,
			"transformation."+string(motion.Category), motion.Confidence*0.9, now)
		pattern.Evidence = []domain.Evidence{evidenceFor(source, domain.ObservationCamera,
			fmt.Sprintf("zoom=%.4f", motion.Zoom), motion.Confidence)}
		out = append(out, pattern)
	}
	return out
}

func patternKindFor(kind domain.TransitionKind) domain.PatternKind {
	switch kind {
	case domain.TransitionFadeIn:
		return domain.PatternEntrance
	case domain.TransitionFadeOut:
		return domain.PatternExit
	default:
		return domain.PatternTransition
	}
}

func timingPatterns(source SceneSource, now domain.Millis) []domain.MotionPattern {
	duration := source.Segment.Range.Duration()
	band := "medium"
	switch {
	case duration < 400:
		band = "short"
	case duration > 1500:
		band = "long"
	}
	confidence := math.Max(0.5, clampUnit(source.Scene.Confidence))
	durationPattern := basePattern(source, domain.PatternTiming, "timing.duration."+band, confidence, now)
	durationPattern.Evidence = []domain.Evidence{evidenceFor(source, domain.ObservationComposition,
		fmt.Sprintf("duration_ms=%d", duration), confidence)}
	out := []domain.MotionPattern{durationPattern}

	energy := source.Scene.Energy.Mean
	energyBand := "low"
	switch {
	case energy >= 0.08:
		energyBand = "high"
	case energy >= 0.02:
		energyBand = "medium"
	}
	energyPattern := basePattern(source, domain.PatternTiming, "timing.energy."+energyBand, 0.7, now)
	energyPattern.Evidence = []domain.Evidence{evidenceFor(source, domain.ObservationEnergy,
		fmt.Sprintf("mean_energy=%.4f", energy), 0.7)}
	out = append(out, energyPattern)
	return out
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// recipeFor maps one supported pattern to a parameterised template. It returns
// false for timing-only and bare-cut patterns, which are knowledge but not an
// animation to apply.
func recipeFor(pattern domain.MotionPattern) (domain.Recipe, bool) {
	motion := strings.TrimPrefix(pattern.Behavior, "camera.")
	duration := int64(pattern.End - pattern.Start)
	if duration <= 0 {
		return domain.Recipe{}, false
	}
	defaultMS := clampFloat(float64(duration), 120, 4000)
	minMS := int64(math.Min(120, float64(duration)))
	maxMS := int64(math.Max(4000, float64(duration)))
	if minMS < 1 {
		minMS = 1
	}
	if maxMS <= int64(defaultMS) {
		maxMS = int64(defaultMS) + 120
	}

	var (
		name, summary string
		category      domain.RecipeCategory
		intent        []string
		slots         []domain.Slot
		timeline      []domain.RecipeStep
		constraints   []string
	)

	linear := domain.Easing{Type: domain.EasingLinear}
	easeOut := domain.Easing{Type: domain.EasingCubic, P: [4]float64{0.22, 1, 0.36, 1}}
	step := func(primitive, target string, params map[string]any, from, to float64, easing domain.Easing) {
		timeline = append(timeline, domain.RecipeStep{
			Primitive: primitive, Target: target, Params: params,
			FromT: from, ToT: to, Easing: easing,
		})
	}

	switch {
	case pattern.Kind == domain.PatternCamera && strings.HasPrefix(pattern.Behavior, "camera.pan"):
		direction := "left"
		sign := -1.0
		if motion == string(domain.MotionPanRight) {
			direction = "right"
			sign = 1
		}
		distance := round1(8 * sign)
		slots = []domain.Slot{{
			Name: "distance", Type: domain.ParamNumber, Role: "movement",
			Min: num(-40), Max: num(40), Default: distance,
		}}
		name = "camera_pan_" + direction
		category = domain.CategoryCamera
		intent = []string{"camera_movement", "pan"}
		summary = "Fitted from an observed " + direction + " pan; distance is a template default in percent of frame."
		step("animate", "subject", map[string]any{"property": "translate_x", "from": 0.0, "to": "$slot:distance"}, 0, 1, linear)
		constraints = []string{"safe_area"}

	case pattern.Kind == domain.PatternCamera && strings.HasPrefix(pattern.Behavior, "camera.tilt"):
		direction := "up"
		sign := -1.0
		if motion == string(domain.MotionTiltDown) {
			direction = "down"
			sign = 1
		}
		slots = []domain.Slot{{
			Name: "distance", Type: domain.ParamNumber, Role: "movement",
			Min: num(-40), Max: num(40), Default: round1(6 * sign),
		}}
		name = "camera_tilt_" + direction
		category = domain.CategoryCamera
		intent = []string{"camera_movement", "tilt"}
		summary = "Fitted from an observed " + direction + " tilt; distance is a template default in percent of frame."
		step("animate", "subject", map[string]any{"property": "translate_y", "from": 0.0, "to": "$slot:distance"}, 0, 1, linear)
		constraints = []string{"safe_area"}

	case pattern.Kind == domain.PatternCamera && strings.HasPrefix(pattern.Behavior, "camera.zoom"):
		out := motion == string(domain.MotionZoomOut)
		from, to := 1.04, 1.0
		name = "camera_push_in"
		summary = "Fitted from an observed push in; the scale range is a template default."
		if out {
			from, to = 1.0, 1.04
			name = "camera_pull_out"
			summary = "Fitted from an observed pull out; the scale range is a template default."
		}
		slots = []domain.Slot{{
			Name: "scale_from", Type: domain.ParamNumber, Min: num(1), Max: num(1.5), Default: from,
		}, {
			Name: "scale_to", Type: domain.ParamNumber, Min: num(1), Max: num(1.5), Default: to,
		}}
		category = domain.CategoryCamera
		intent = []string{"camera_movement", "zoom"}
		step("animate", "subject", map[string]any{"property": "scale", "from": "$slot:scale_from", "to": "$slot:scale_to"}, 0, 1, linear)

	case pattern.Kind == domain.PatternCamera &&
		(pattern.Behavior == "camera.static" || pattern.Behavior == "camera.handheld" || pattern.Behavior == "camera.whip"):
		name = "camera_" + motion + "_hold"
		category = domain.CategoryCamera
		intent = []string{"camera_movement", motion}
		summary = "A hold fitted from an observed " + motion + " shot; no easing is inferred."
		slots = []domain.Slot{{
			Name: "hold_ms", Type: domain.ParamDuration, Role: "duration",
			Min: num(1), Max: num(10000), Default: float64(duration),
		}}
		step("hold", "subject", map[string]any{"duration_ms": "$slot:hold_ms"}, 0, 1, linear)
		constraints = []string{"reduce_motion"}

	case pattern.Kind == domain.PatternTransformation:
		zoomOut := strings.HasSuffix(pattern.Behavior, string(domain.MotionZoomOut))
		from, to := 1.0, 1.06
		name = "scale_in_reveal"
		summary = "Fitted from an observed zoom in; the scale range is a template default."
		if zoomOut {
			from, to = 1.06, 1.0
			name = "scale_out_settle"
			summary = "Fitted from an observed zoom out; the scale range is a template default."
		}
		slots = []domain.Slot{{
			Name: "scale_from", Type: domain.ParamNumber, Min: num(0.5), Max: num(2), Default: from,
		}, {
			Name: "scale_to", Type: domain.ParamNumber, Min: num(0.5), Max: num(2), Default: to,
		}}
		category = domain.CategoryProduct
		intent = []string{"reveal", "scale"}
		step("animate", "subject", map[string]any{"property": "scale", "from": "$slot:scale_from", "to": "$slot:scale_to"}, 0, 1, easeOut)

	case pattern.Behavior == "entrance.fade":
		name = "fade_in_entrance"
		category = domain.CategoryTransition
		intent = []string{"reveal", "fade"}
		summary = "Fitted from an observed fade-in transition; opacity endpoints are the observation."
		step("opacity", "subject", map[string]any{"from": 0.0, "to": 1.0}, 0, 1, easeOut)

	case pattern.Behavior == "exit.fade":
		name = "fade_out_exit"
		category = domain.CategoryTransition
		intent = []string{"exit", "fade"}
		summary = "Fitted from an observed fade-out transition; opacity endpoints are the observation."
		step("opacity", "subject", map[string]any{"from": 1.0, "to": 0.0}, 0, 1, easeOut)

	case pattern.Behavior == "transition.dissolve":
		name = "dissolve_transition"
		category = domain.CategoryTransition
		intent = []string{"transition", "dissolve"}
		summary = "Fitted from an observed dissolve; the crossfade is expressed as an opacity ramp."
		step("opacity", "subject", map[string]any{"from": 0.0, "to": 1.0}, 0, 1, linear)

	case pattern.Behavior == "transition.whip":
		name = "whip_transition"
		category = domain.CategoryTransition
		intent = []string{"transition", "whip"}
		summary = "Fitted from an observed whip transition; distance is a template default."
		slots = []domain.Slot{{
			Name: "distance", Type: domain.ParamNumber, Min: num(-100), Max: num(100), Default: 35.0,
		}}
		step("animate", "subject", map[string]any{"property": "translate_x", "from": "$slot:distance", "to": 0.0}, 0, 1,
			domain.Easing{Type: domain.EasingCubic, P: [4]float64{0.4, 0, 1, 1}})

	default:
		return domain.Recipe{}, false
	}

	seed := strings.Join([]string{
		pattern.ReferenceID.String(), pattern.SegmentID, "recipe", name, MinerVersion,
	}, "|")
	id := domain.DeriveRecipeID(seed)
	doc := domain.RecipeDocument{
		SchemaVersion: SchemaVersion,
		Name:          name + "_" + strconv.Itoa(int(pattern.Start)),
		Category:      category,
		Intent:        append([]string(nil), intent...),
		Summary:       summary,
		Requires:      domain.PrimitiveRequirement{Primitives: ">=1.0.0 <2.0.0"},
		Duration: domain.DurationSpec{
			DefaultMS: int64(defaultMS), MinMS: minMS, MaxMS: maxMS,
		},
		Slots:       slots,
		Timeline:    timeline,
		Constraints: constraints,
		Provenance: domain.Provenance{
			ReferenceIDs: []string{pattern.ReferenceID.String()},
			SegmentIDs:   []string{pattern.SegmentID},
			PatternIDs:   []string{pattern.ID.String()},
			Citations:    []string{pattern.Citation},
			Generator:    "deterministic-miner/" + MinerVersion,
			Basis:        domain.BasisObserved,
		},
	}
	return domain.Recipe{
		ID: id, Name: doc.Name, Category: doc.Category, IntentTags: doc.Intent,
		Version: "1.0.0", Document: doc, Origin: domain.OriginExtracted,
		Provenance: doc.Provenance,
		CreatedAt:  pattern.CreatedAt, UpdatedAt: pattern.CreatedAt,
	}, true
}
