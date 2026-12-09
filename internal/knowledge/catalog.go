// Package knowledge holds Newton's motion grammar: the primitive catalogue,
// recipe validation and composition, and the deterministic miner that turns
// reference observations into patterns and recipes. It is pure (domain and
// ports only) so the same rules run in tests and in the application.
package knowledge

import (
	"fmt"
	"sort"
	"strings"

	"newton/internal/domain"
)

// CatalogVersion is the semver of the primitive catalogue as a whole.
const CatalogVersion = "1.0.0"

// SchemaVersion is the recipe document schema this build understands.
const SchemaVersion = 1

// Catalog is the closed primitive set. Order is editorial and drives listings.
type Catalog struct {
	byName map[string]domain.Primitive
	order  []string
}

// DefaultCatalog returns the v1 catalogue. It is built once per call; callers
// that validate many recipes should keep the result.
func DefaultCatalog() *Catalog {
	c := &Catalog{byName: map[string]domain.Primitive{}}
	for _, p := range primitives() {
		c.byName[p.Name] = p
		c.order = append(c.order, p.Name)
	}
	return c
}

// Version returns the catalogue semver.
func (c *Catalog) Version() string { return CatalogVersion }

// List returns primitives in editorial order.
func (c *Catalog) List() []domain.Primitive {
	out := make([]domain.Primitive, 0, len(c.order))
	for _, name := range c.order {
		out = append(out, c.byName[name])
	}
	return out
}

// Names returns the primitive names in editorial order.
func (c *Catalog) Names() []string { return append([]string(nil), c.order...) }

// Get returns one primitive.
func (c *Catalog) Get(name string) (domain.Primitive, bool) {
	p, ok := c.byName[name]
	return p, ok
}

// Spec returns one parameter declaration of a primitive.
func Spec(p domain.Primitive, name string) (domain.ParamSpec, bool) {
	for _, spec := range p.Params {
		if spec.Name == name {
			return spec, true
		}
	}
	return domain.ParamSpec{}, false
}

func num(v float64) *float64 { return &v }

func prim(name string, group domain.PrimitiveGroup, summary string, params ...domain.ParamSpec) domain.Primitive {
	return domain.Primitive{Name: name, Version: CatalogVersion, Group: group, Summary: summary, Params: params}
}

func p(name string, typ domain.ParamType, required bool, description string, opts ...func(*domain.ParamSpec)) domain.ParamSpec {
	spec := domain.ParamSpec{Name: name, Type: typ, Required: required, Description: description}
	for _, opt := range opts {
		opt(&spec)
	}
	return spec
}

func min(v float64) func(*domain.ParamSpec) { return func(s *domain.ParamSpec) { s.Min = num(v) } }
func max(v float64) func(*domain.ParamSpec) { return func(s *domain.ParamSpec) { s.Max = num(v) } }
func def(v any) func(*domain.ParamSpec)     { return func(s *domain.ParamSpec) { s.Default = v } }
func enum(v ...string) func(*domain.ParamSpec) {
	return func(s *domain.ParamSpec) { s.Enum = v }
}

func primitives() []domain.Primitive {
	return []domain.Primitive{
		prim("set_transform", domain.GroupTransform,
			"Place a target with a static transform.",
			p("x", domain.ParamNumber, false, "horizontal offset in project pixels", def(0.0)),
			p("y", domain.ParamNumber, false, "vertical offset in project pixels", def(0.0)),
			p("scale", domain.ParamNumber, false, "uniform scale", min(0), def(1.0)),
			p("rotate", domain.ParamNumber, false, "rotation in degrees", min(-360), max(360), def(0.0)),
		),
		prim("animate", domain.GroupTransform,
			"Animate one transform property from a start value to an end value.",
			p("property", domain.ParamEnum, true, "property to animate", enum("translate_x", "translate_y", "scale", "rotate", "opacity", "blur")),
			p("from", domain.ParamNumber, true, "start value"),
			p("to", domain.ParamNumber, true, "end value"),
		),
		prim("opacity", domain.GroupAppearance,
			"Ramp a target's opacity.",
			p("from", domain.ParamNumber, false, "start opacity", min(0), max(1), def(0.0)),
			p("to", domain.ParamNumber, false, "end opacity", min(0), max(1), def(1.0)),
		),
		prim("blur", domain.GroupAppearance,
			"Ramp a blur radius.",
			p("from", domain.ParamNumber, false, "start radius in pixels", min(0), def(0.0)),
			p("to", domain.ParamNumber, false, "end radius in pixels", min(0), def(0.0)),
		),
		prim("rect", domain.GroupShape,
			"Draw a rectangle.",
			p("width", domain.ParamNumber, true, "width in pixels", min(1)),
			p("height", domain.ParamNumber, true, "height in pixels", min(1)),
			p("fill", domain.ParamColorRole, false, "palette role", def("surface")),
		),
		prim("rounded_rect", domain.GroupShape,
			"Draw a rectangle with a corner radius.",
			p("width", domain.ParamNumber, true, "width in pixels", min(1)),
			p("height", domain.ParamNumber, true, "height in pixels", min(1)),
			p("radius", domain.ParamNumber, false, "corner radius in pixels", min(0), def(12.0)),
			p("fill", domain.ParamColorRole, false, "palette role", def("surface")),
		),
		prim("clip", domain.GroupShape,
			"Clip a target to a rectangle.",
			p("width", domain.ParamNumber, true, "clip width in pixels", min(1)),
			p("height", domain.ParamNumber, true, "clip height in pixels", min(1)),
		),
		prim("place", domain.GroupImage,
			"Place an image or asset by anchor.",
			p("anchor", domain.ParamEnum, false, "anchor point", enum("center", "top", "bottom", "left", "right"), def("center")),
			p("fit", domain.ParamEnum, false, "fit mode", enum("contain", "cover", "fill"), def("contain")),
		),
		prim("ken_burns", domain.GroupImage,
			"Slow zoom and focus drift over a still.",
			p("zoom_from", domain.ParamNumber, false, "start zoom", min(1), def(1.0)),
			p("zoom_to", domain.ParamNumber, false, "end zoom", min(1), def(1.08)),
			p("focus_x", domain.ParamNumber, false, "focus x in [0,1]", min(0), max(1), def(0.5)),
			p("focus_y", domain.ParamNumber, false, "focus y in [0,1]", min(0), max(1), def(0.5)),
		),
		prim("mask_reveal", domain.GroupImage,
			"Reveal a target through a moving mask.",
			p("direction", domain.ParamEnum, false, "reveal direction", enum("left", "right", "up", "down"), def("right")),
			p("softness", domain.ParamNumber, false, "edge softness in pixels", min(0), max(256), def(0.0)),
		),
		prim("text", domain.GroupText,
			"Draw text with a resolved font reference.",
			p("content", domain.ParamString, true, "text content"),
			p("font", domain.ParamString, false, "font reference", def("display")),
			p("size", domain.ParamNumber, true, "font size in pixels", min(1)),
			p("tracking", domain.ParamNumber, false, "letter spacing in pixels", def(0.0)),
			p("leading", domain.ParamNumber, false, "line height multiple", min(0.5), def(1.1)),
			p("color", domain.ParamColorRole, false, "palette role", def("text")),
		),
		prim("typewriter", domain.GroupText,
			"Reveal text character by character.",
			p("chars_per_second", domain.ParamNumber, false, "typing speed", min(1), def(24.0)),
			p("cursor", domain.ParamBool, false, "show a cursor", def(true)),
		),
		prim("word_reveal", domain.GroupText,
			"Reveal words in a staggered sequence.",
			p("stagger_ms", domain.ParamDuration, false, "delay between words", min(0), def(40.0)),
			p("from", domain.ParamEnum, false, "reveal direction", enum("up", "down", "left", "right"), def("up")),
		),
		prim("counter", domain.GroupText,
			"Animate a numeric value.",
			p("from", domain.ParamNumber, false, "start value", def(0.0)),
			p("to", domain.ParamNumber, true, "end value"),
			p("format", domain.ParamEnum, false, "number format", enum("integer", "decimal", "percent"), def("integer")),
		),
		prim("group", domain.GroupUtility,
			"Group child targets so one transform applies to all.",
			p("name", domain.ParamString, true, "group name"),
		),
		prim("stagger", domain.GroupUtility,
			"Offset child timing by index.",
			p("count", domain.ParamNumber, true, "number of children", min(1)),
			p("delay_ms", domain.ParamDuration, false, "delay between children", min(0), def(60.0)),
			p("from", domain.ParamEnum, false, "stagger origin", enum("first", "last", "center"), def("first")),
		),
		prim("hold", domain.GroupUtility,
			"Keep a target unchanged for a duration.",
			p("duration_ms", domain.ParamDuration, true, "hold length", min(1)),
		),
		prim("sync_to_beat", domain.GroupUtility,
			"Quantise a step to a beat grid.",
			p("bpm", domain.ParamNumber, true, "beats per minute", min(1), max(400)),
			p("subdivision", domain.ParamEnum, false, "beat subdivision", enum("1", "2", "4", "8"), def("1")),
			p("offset_ms", domain.ParamDuration, false, "offset from the beat", def(0.0)),
		),
	}
}

// Finding helpers.

func errorFinding(code, path, format string, args ...any) domain.RecipeFinding {
	return domain.RecipeFinding{Severity: "error", Code: code, Path: path, Message: fmt.Sprintf(format, args...)}
}

func warningFinding(code, path, format string, args ...any) domain.RecipeFinding {
	return domain.RecipeFinding{Severity: "warning", Code: code, Path: path, Message: fmt.Sprintf(format, args...)}
}

// HasErrors reports whether any finding is fatal.
func HasErrors(findings []domain.RecipeFinding) bool {
	for _, f := range findings {
		if f.Severity == "error" {
			return true
		}
	}
	return false
}

var knownConstraints = map[string]bool{
	"no_text_overflow": true,
	"safe_area":        true,
	"preserve_aspect":  true,
	"reduce_motion":    true,
	"grid_align":       true,
}

// ValidateDocument checks structure, the primitive catalogue, slots, timing and
// provenance. Catalog lookups are case-sensitive on purpose: a primitive name
// is an API.
func ValidateDocument(doc domain.RecipeDocument, catalog *Catalog) []domain.RecipeFinding {
	if catalog == nil {
		catalog = DefaultCatalog()
	}
	var findings []domain.RecipeFinding
	add := func(f domain.RecipeFinding) { findings = append(findings, f) }

	if doc.SchemaVersion != SchemaVersion {
		add(errorFinding("schema_version", "schema_version",
			"schema version %d is not supported (need %d)", doc.SchemaVersion, SchemaVersion))
	}
	if strings.TrimSpace(doc.Name) == "" {
		add(errorFinding("name.empty", "name", "recipe name must not be empty"))
	}
	if !doc.Category.Valid() {
		add(errorFinding("category", "category", "unknown category %q", doc.Category))
	}
	for i, tag := range doc.Intent {
		if strings.TrimSpace(tag) == "" {
			add(errorFinding("intent.empty", fmt.Sprintf("intent[%d]", i), "intent tag must not be empty"))
		}
	}
	if err := checkRequirement(doc.Requires.Primitives, catalog.Version()); err != nil {
		add(errorFinding("requires", "requires.primitives", "%v", err))
	}

	d := doc.Duration
	switch {
	case d.MinMS < 0 || d.MaxMS <= 0:
		add(errorFinding("duration", "duration", "duration bounds must be positive and ordered"))
	case d.MinMS > d.MaxMS:
		add(errorFinding("duration", "duration", "min_ms %d exceeds max_ms %d", d.MinMS, d.MaxMS))
	case d.DefaultMS < d.MinMS || d.DefaultMS > d.MaxMS:
		add(errorFinding("duration", "duration", "default_ms %d is outside [%d,%d]", d.DefaultMS, d.MinMS, d.MaxMS))
	}

	slots := map[string]domain.Slot{}
	for i, slot := range doc.Slots {
		path := fmt.Sprintf("slots[%d]", i)
		if strings.TrimSpace(slot.Name) == "" {
			add(errorFinding("slot.name", path+".name", "slot name must not be empty"))
			continue
		}
		if _, dup := slots[slot.Name]; dup {
			add(errorFinding("slot.duplicate", path+".name", "duplicate slot %q", slot.Name))
			continue
		}
		if !slot.Type.Valid() {
			add(errorFinding("slot.type", path+".type", "unknown slot type %q", slot.Type))
		}
		if slot.Min != nil && slot.Max != nil && *slot.Min > *slot.Max {
			add(errorFinding("slot.range", path, "slot %q min exceeds max", slot.Name))
		}
		if slot.Default != nil {
			if err := checkValue(slot.Type, slot.Default, slot.Min, slot.Max, slot.Enum, slots); err != nil {
				add(errorFinding("slot.default", path+".default", "slot %q: %v", slot.Name, err))
			}
		}
		slots[slot.Name] = slot
	}

	if len(doc.Timeline) == 0 {
		add(errorFinding("timeline.empty", "timeline", "a recipe needs at least one step"))
	}
	type window struct{ from, to float64 }
	overlaps := map[string][]window{}
	for i, step := range doc.Timeline {
		path := fmt.Sprintf("timeline[%d]", i)
		primitive, ok := catalog.Get(step.Primitive)
		if !ok {
			add(errorFinding("primitive.unknown", path+".primitive", "unknown primitive %q", step.Primitive))
		}
		if strings.TrimSpace(step.Target) == "" {
			add(errorFinding("step.target", path+".target", "step target must not be empty"))
		}
		if step.FromT < 0 || step.FromT >= 1 || step.ToT <= 0 || step.ToT > 1 {
			add(errorFinding("step.time", path, "timeline window must be within [0,1] and non-empty, got [%v,%v]", step.FromT, step.ToT))
		} else if step.FromT >= step.ToT {
			add(errorFinding("step.time", path, "from_t %v must be before to_t %v", step.FromT, step.ToT))
		}
		if err := step.Easing.Validate(); err != nil {
			add(errorFinding("step.easing", path+".easing", "%v", err))
		}
		if ok {
			for _, spec := range primitive.Params {
				value, present := step.Params[spec.Name]
				if !present {
					if spec.Required && spec.Default == nil {
						add(errorFinding("param.required", path+".params."+spec.Name,
							"primitive %q requires parameter %q", primitive.Name, spec.Name))
					}
					continue
				}
				if slotName, isSlot := slotRef(value); isSlot {
					slot, ok := slots[slotName]
					if !ok {
						add(errorFinding("param.slot", path+".params."+spec.Name,
							"slot %q referenced by %q does not exist", slotName, spec.Name))
					} else if slot.Type != spec.Type && !compatibleTypes(slot.Type, spec.Type) {
						add(errorFinding("param.slot_type", path+".params."+spec.Name,
							"slot %q is %s but %q needs %s", slotName, slot.Type, spec.Name, spec.Type))
					}
					continue
				}
				if err := checkValue(spec.Type, value, spec.Min, spec.Max, spec.Enum, slots); err != nil {
					add(errorFinding("param.value", path+".params."+spec.Name,
						"parameter %q: %v", spec.Name, err))
				}
			}
			for name := range step.Params {
				if _, ok := Spec(primitive, name); !ok {
					add(errorFinding("param.unknown", path+".params."+name,
						"primitive %q has no parameter %q", primitive.Name, name))
				}
			}
		}
		key := step.Target + "|" + step.Primitive + "|" + fmt.Sprint(step.Params["property"])
		overlaps[key] = append(overlaps[key], window{step.FromT, step.ToT})
	}
	for key, windows := range overlaps {
		sort.Slice(windows, func(i, j int) bool { return windows[i].from < windows[j].from })
		for i := 1; i < len(windows); i++ {
			if windows[i].from < windows[i-1].to {
				add(warningFinding("timeline.overlap", "timeline",
					"steps for %q overlap in time ([%v,%v] and [%v,%v])",
					key, windows[i-1].from, windows[i-1].to, windows[i].from, windows[i].to))
			}
		}
	}

	for _, constraint := range doc.Constraints {
		base, args, ok := parseConstraint(constraint)
		if !ok || !knownConstraints[base] {
			add(warningFinding("constraint.unknown", "constraints", "unknown constraint %q", constraint))
			continue
		}
		if base == "grid_align" && (len(args) == 0 || args[0] <= 0) {
			add(errorFinding("constraint.args", "constraints", "grid_align needs a positive grid size"))
		}
	}
	if err := doc.Provenance.Validate(); err != nil {
		add(errorFinding("provenance", "provenance", "%v", err))
	}
	return findings
}

func slotRef(value any) (string, bool) {
	s, ok := value.(string)
	if !ok {
		return "", false
	}
	name, ok := strings.CutPrefix(s, "$slot:")
	return name, ok
}

func compatibleTypes(have, want domain.ParamType) bool {
	if have == want {
		return true
	}
	// A number slot can feed a duration or percent parameter; the units are
	// documented by the primitive, not encoded in the slot.
	return have == domain.ParamNumber && (want == domain.ParamDuration || want == domain.ParamPercent)
}

func checkValue(typ domain.ParamType, value any, lo, hi *float64, allowed []string, slots map[string]domain.Slot) error {
	switch typ {
	case domain.ParamNumber, domain.ParamDuration, domain.ParamPercent:
		v, ok := numberValue(value)
		if !ok {
			return fmt.Errorf("must be a number, got %T", value)
		}
		if lo != nil && v < *lo {
			return fmt.Errorf("%v is below minimum %v", v, *lo)
		}
		if hi != nil && v > *hi {
			return fmt.Errorf("%v is above maximum %v", v, *hi)
		}
	case domain.ParamString, domain.ParamColorRole, domain.ParamAssetRef:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("must be a string, got %T", value)
		}
	case domain.ParamBool:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("must be a boolean, got %T", value)
		}
	case domain.ParamEnum:
		s, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be a string enum, got %T", value)
		}
		if len(allowed) > 0 && !contains(allowed, s) {
			return fmt.Errorf("must be one of %s, got %q", strings.Join(allowed, ", "), s)
		}
	case domain.ParamEasing:
		m, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("must be an easing object, got %T", value)
		}
		if _, ok := m["type"]; !ok {
			return fmt.Errorf("easing object needs a type")
		}
	case domain.ParamSlot:
		if _, ok := slotRef(value); !ok {
			return fmt.Errorf("must be a $slot:<name> reference")
		}
	}
	return nil
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// parseConstraint accepts `name` or `name(8)`.
func parseConstraint(raw string) (string, []int, bool) {
	raw = strings.TrimSpace(raw)
	name, rest, ok := strings.Cut(raw, "(")
	if !ok {
		return raw, nil, raw != ""
	}
	rest = strings.TrimSuffix(rest, ")")
	var n int
	if _, err := fmt.Sscanf(rest, "%d", &n); err != nil {
		return name, nil, false
	}
	return name, []int{n}, name != ""
}

// checkRequirement understands a single comparator or a space-separated set.
func checkRequirement(expr, version string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("requires.primitives must state a version range")
	}
	for _, part := range strings.Fields(expr) {
		cmp := "="
		for _, prefix := range []string{">=", "<=", ">", "<", "="} {
			if strings.HasPrefix(part, prefix) {
				cmp = prefix
				part = strings.TrimSpace(strings.TrimPrefix(part, prefix))
				break
			}
		}
		want := normalizeVersion(part)
		got, err := domain.SemverCompare(version, want)
		if err != nil {
			return fmt.Errorf("%q: %w", part, err)
		}
		ok := false
		switch cmp {
		case ">=":
			ok = got >= 0
		case "<=":
			ok = got <= 0
		case ">":
			ok = got > 0
		case "<":
			ok = got < 0
		case "=":
			ok = got == 0
		}
		if !ok {
			return fmt.Errorf("catalogue %s does not satisfy %q", version, strings.TrimSpace(expr))
		}
	}
	return nil
}

func normalizeVersion(v string) string {
	if strings.Count(v, ".") == 1 {
		return v + ".0"
	}
	return v
}
