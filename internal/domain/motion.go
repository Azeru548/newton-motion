package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Motion knowledge is Newton's reusable understanding of how a reference moves:
// atomic primitives, validated recipes composed from them, and the evidence
// that a pattern was actually observed. The types here are the grammar; the
// primitive catalogue and extraction live in internal/knowledge.

// PatternID is the stable identity of one extracted motion pattern: "pat_"
// followed by 26 Crockford characters derived from its source and signature, so
// re-extraction replaces rather than duplicates.
type PatternID string

// RecipeID is the stable identity of a recipe. Extracted recipes derive it from
// their source scene and template, which is what makes extraction idempotent.
type RecipeID string

// PatternIDPrefix prefixes every pattern id.
const PatternIDPrefix = "pat_"

// RecipeIDPrefix prefixes every recipe id.
const RecipeIDPrefix = "rcp_"

const derivedIDLength = 26

// DerivePatternID returns the deterministic id of a pattern. seed must identify
// the source and extraction signature; the extractor version belongs in it.
func DerivePatternID(seed string) PatternID {
	return PatternID(deriveID(PatternIDPrefix, seed))
}

// DeriveRecipeID returns the deterministic id of an extracted recipe.
func DeriveRecipeID(seed string) RecipeID {
	return RecipeID(deriveID(RecipeIDPrefix, seed))
}

func deriveID(prefix, seed string) string {
	sum := sha256.Sum256([]byte(seed))
	var b [16]byte
	copy(b[:], sum[:16])
	return prefix + encodeULID(b)
}

// ParsePatternID validates a textual pattern id.
func ParsePatternID(s string) (PatternID, error) {
	if err := parseDerivedID(s, PatternIDPrefix, "pattern"); err != nil {
		return "", err
	}
	return PatternID(s), nil
}

// ParseRecipeID validates a textual recipe id.
func ParseRecipeID(s string) (RecipeID, error) {
	if err := parseDerivedID(s, RecipeIDPrefix, "recipe"); err != nil {
		return "", err
	}
	return RecipeID(s), nil
}

func parseDerivedID(s, prefix, what string) error {
	if !strings.HasPrefix(s, prefix) || len(s) != len(prefix)+derivedIDLength {
		return E(CodeValidation, "invalid %s id %q", what, s).
			WithDetail("%s ids are %q plus %d Crockford characters", what, prefix, derivedIDLength)
	}
	if _, err := decodeULID(s[len(prefix):]); err != nil {
		return E(CodeValidation, "invalid %s id %q", what, s).WithDetail("%v", err)
	}
	return nil
}

// String returns the canonical textual form.
func (p PatternID) String() string { return string(p) }

// IsZero reports whether the id is unset.
func (p PatternID) IsZero() bool { return p == "" }

// String returns the canonical textual form.
func (r RecipeID) String() string { return string(r) }

// IsZero reports whether the id is unset.
func (r RecipeID) IsZero() bool { return r == "" }

// PatternKind is the closed set of behaviours the extractor may claim.
type PatternKind string

// Pattern kinds.
const (
	PatternEntrance       PatternKind = "entrance"
	PatternExit           PatternKind = "exit"
	PatternTransition     PatternKind = "transition"
	PatternTransformation PatternKind = "transformation"
	PatternCamera         PatternKind = "camera"
	PatternTiming         PatternKind = "timing"
	PatternEasing         PatternKind = "easing"
)

// Valid reports whether k is a known pattern kind.
func (k PatternKind) Valid() bool {
	switch k {
	case PatternEntrance, PatternExit, PatternTransition, PatternTransformation,
		PatternCamera, PatternTiming, PatternEasing:
		return true
	}
	return false
}

// PatternBasis separates what was measured from what a model inferred. It is
// not a confidence band: an inferred claim never becomes observed by repetition.
type PatternBasis string

// Pattern bases.
const (
	BasisObserved PatternBasis = "observed"
	BasisInferred PatternBasis = "inferred"
)

// Valid reports whether b is a known basis.
func (b PatternBasis) Valid() bool { return b == BasisObserved || b == BasisInferred }

// Evidence is one citation behind a pattern. Kind names what it is
// ("observation", "keyframe" or "model"), Ref is the observation kind or blob
// digest, and Detail carries the measured value in prose for inspection.
type Evidence struct {
	Kind       string  `json:"kind"`
	Ref        string  `json:"ref,omitempty"`
	Citation   string  `json:"citation"`
	Start      Millis  `json:"start_ms"`
	End        Millis  `json:"end_ms"`
	Confidence float64 `json:"confidence"`
	Observed   bool    `json:"observed"`
	Detail     string  `json:"detail,omitempty"`
}

// Validate checks one evidence item.
func (e Evidence) Validate() error {
	var problems []error
	if e.Kind == "" {
		problems = append(problems, E(CodeValidation, "evidence.kind: must not be empty"))
	}
	if strings.TrimSpace(e.Citation) == "" {
		problems = append(problems, E(CodeValidation, "evidence.citation: must not be empty"))
	}
	if e.End < e.Start {
		problems = append(problems, E(CodeValidation, "evidence.range: end %s is before start %s", e.End, e.Start))
	}
	if math.IsNaN(e.Confidence) || e.Confidence < 0 || e.Confidence > 1 {
		problems = append(problems, E(CodeValidation, "evidence.confidence: must be within [0,1], got %v", e.Confidence))
	}
	return errors.Join(problems...)
}

// MotionPattern is an extracted behaviour with timestamps, confidence and
// citations. Basis says whether it was measured or inferred.
type MotionPattern struct {
	SchemaVersion    int          `json:"schema_version"`
	ID               PatternID    `json:"id"`
	ReferenceID      ReferenceID  `json:"reference_id"`
	SegmentID        string       `json:"segment_id"`
	Kind             PatternKind  `json:"kind"`
	Behavior         string       `json:"behavior"`
	Citation         string       `json:"citation"`
	Start            Millis       `json:"start_ms"`
	End              Millis       `json:"end_ms"`
	Confidence       float64      `json:"confidence"`
	Basis            PatternBasis `json:"basis"`
	Extractor        string       `json:"extractor"`
	ExtractorVersion string       `json:"extractor_version"`
	Evidence         []Evidence   `json:"evidence"`
	CreatedAt        Millis       `json:"created_at"`
}

// Validate checks a pattern and its evidence.
func (p MotionPattern) Validate() error {
	var problems []error
	if p.SchemaVersion <= 0 {
		problems = append(problems, E(CodeValidation, "pattern.schema_version: must be positive"))
	}
	if p.ID.IsZero() {
		problems = append(problems, E(CodeValidation, "pattern.id: must not be empty"))
	}
	if p.ReferenceID.IsZero() {
		problems = append(problems, E(CodeValidation, "pattern.reference_id: must not be empty"))
	}
	if strings.TrimSpace(p.SegmentID) == "" {
		problems = append(problems, E(CodeValidation, "pattern.segment_id: must not be empty"))
	}
	if !p.Kind.Valid() {
		problems = append(problems, E(CodeValidation, "pattern.kind: unknown kind %q", p.Kind))
	}
	if strings.TrimSpace(p.Behavior) == "" {
		problems = append(problems, E(CodeValidation, "pattern.behavior: must not be empty"))
	}
	if strings.TrimSpace(p.Citation) == "" {
		problems = append(problems, E(CodeValidation, "pattern.citation: must not be empty"))
	}
	if p.End < p.Start {
		problems = append(problems, E(CodeValidation, "pattern.range: end %s is before start %s", p.End, p.Start))
	}
	if math.IsNaN(p.Confidence) || p.Confidence < 0 || p.Confidence > 1 {
		problems = append(problems, E(CodeValidation, "pattern.confidence: must be within [0,1], got %v", p.Confidence))
	}
	if !p.Basis.Valid() {
		problems = append(problems, E(CodeValidation, "pattern.basis: unknown basis %q", p.Basis))
	}
	if p.Extractor == "" || p.ExtractorVersion == "" {
		problems = append(problems, E(CodeValidation, "pattern.extractor: name and version are required"))
	}
	if len(p.Evidence) == 0 {
		problems = append(problems, E(CodeValidation, "pattern.evidence: at least one citation is required"))
	}
	for i, evidence := range p.Evidence {
		if err := evidence.Validate(); err != nil {
			problems = append(problems, E(CodeValidation, "pattern.evidence[%d]: %v", i, err).WithCause(err))
		}
		if p.Basis == BasisObserved && !evidence.Observed {
			problems = append(problems, E(CodeValidation,
				"pattern.evidence[%d]: an observed pattern cannot cite unobserved evidence", i))
		}
	}
	return errors.Join(problems...)
}

// EasingType names a closed easing family.
type EasingType string

// Easing types.
const (
	EasingLinear EasingType = "linear"
	EasingCubic  EasingType = "cubic"
	EasingSpring EasingType = "spring"
)

// Easing is evaluated analytically, so frame N does not depend on wall-clock
// rendering time. Cubic uses the CSS cubic-bezier control points; spring uses a
// damped oscillator normalised to reach 1 at t=1.
type Easing struct {
	Type      EasingType `json:"type"`
	P         [4]float64 `json:"p,omitempty"`
	Stiffness float64    `json:"stiffness,omitempty"`
	Damping   float64    `json:"damping,omitempty"`
	Mass      float64    `json:"mass,omitempty"`
}

// Validate checks the parameters for the selected easing family.
func (e Easing) Validate() error {
	switch e.Type {
	case EasingLinear:
		return nil
	case EasingCubic:
		for i, v := range e.P {
			if math.IsNaN(v) || v < 0 || v > 1 {
				return E(CodeValidation, "easing.p[%d]: cubic control points must be within [0,1], got %v", i, v)
			}
		}
		return nil
	case EasingSpring:
		if !(e.Stiffness > 0) || !(e.Damping > 0) {
			return E(CodeValidation, "easing: spring stiffness and damping must be positive")
		}
		if e.Mass == 0 {
			return nil // defaulted to 1
		}
		if e.Mass < 0 {
			return E(CodeValidation, "easing.mass: must be positive, got %v", e.Mass)
		}
		return nil
	default:
		return E(CodeValidation, "easing.type: unknown easing %q", e.Type)
	}
}

// Evaluate returns the eased progress for t in [0,1]. Values outside the range
// are clamped; the function is pure and deterministic.
func (e Easing) Evaluate(t float64) float64 {
	switch e.Type {
	case EasingLinear:
		return clamp01(t)
	case EasingCubic:
		return cubicBezier(e.P, clamp01(t))
	case EasingSpring:
		return springProgress(e, clamp01(t))
	default:
		return clamp01(t)
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// cubicBezier solves x(u)=t for u by bisection, then evaluates y(u). Bisection
// has a fixed iteration count, so identical inputs always give identical bits.
func cubicBezier(p [4]float64, t float64) float64 {
	if t == 0 || t == 1 {
		return t
	}
	lo, hi := 0.0, 1.0
	for i := 0; i < 48; i++ {
		mid := (lo + hi) / 2
		if bezier(p[0], p[2], mid) < t {
			lo = mid
		} else {
			hi = mid
		}
	}
	return bezier(p[1], p[3], (lo+hi)/2)
}

func bezier(a, b, u float64) float64 {
	// Cubic bezier with endpoints 0 and 1.
	inv := 1 - u
	return 3*inv*inv*u*a + 3*inv*u*u*b + u*u*u
}

func springProgress(e Easing, t float64) float64 {
	mass := e.Mass
	if mass <= 0 {
		mass = 1
	}
	omega := math.Sqrt(e.Stiffness / mass)
	zeta := e.Damping / (2 * math.Sqrt(e.Stiffness*mass))
	if zeta >= 1 {
		// Critically/over-damped: no oscillation, just approach the target.
		return 1 - math.Exp(-omega*t)*(1+omega*t)
	}
	wd := omega * math.Sqrt(1-zeta*zeta)
	decay := math.Exp(-zeta * omega * t)
	value := 1 - decay*(math.Cos(wd*t)+zeta*omega/wd*math.Sin(wd*t))
	return clamp01(value)
}

// PrimitiveGroup groups the catalogue for documentation and listings.
type PrimitiveGroup string

// Primitive groups.
const (
	GroupTransform  PrimitiveGroup = "transform"
	GroupAppearance PrimitiveGroup = "appearance"
	GroupShape      PrimitiveGroup = "shape"
	GroupImage      PrimitiveGroup = "image"
	GroupText       PrimitiveGroup = "text"
	GroupUtility    PrimitiveGroup = "utility"
)

// ParamType is the closed type system of primitive parameters.
type ParamType string

// Parameter types.
const (
	ParamNumber    ParamType = "number"
	ParamDuration  ParamType = "duration"
	ParamPercent   ParamType = "percent"
	ParamColorRole ParamType = "color_role"
	ParamAssetRef  ParamType = "asset_ref"
	ParamString    ParamType = "string"
	ParamBool      ParamType = "bool"
	ParamEnum      ParamType = "enum"
	ParamEasing    ParamType = "easing"
	ParamSlot      ParamType = "slot"
)

// Valid reports whether t is a known parameter type.
func (t ParamType) Valid() bool {
	switch t {
	case ParamNumber, ParamDuration, ParamPercent, ParamColorRole, ParamAssetRef,
		ParamString, ParamBool, ParamEnum, ParamEasing, ParamSlot:
		return true
	}
	return false
}

// ParamSpec declares one primitive parameter and its constraints. Min/Max nil
// means the numeric bounds are not constrained.
type ParamSpec struct {
	Name        string    `json:"name"`
	Type        ParamType `json:"type"`
	Required    bool      `json:"required,omitempty"`
	Min         *float64  `json:"min,omitempty"`
	Max         *float64  `json:"max,omitempty"`
	Default     any       `json:"default,omitempty"`
	Enum        []string  `json:"enum,omitempty"`
	Description string    `json:"description,omitempty"`
}

// Primitive is one atomic, deterministic animation behaviour. The catalogue is
// code; its JSON is the contract recipes are validated against.
type Primitive struct {
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Group       PrimitiveGroup `json:"group"`
	Summary     string         `json:"summary"`
	Params      []ParamSpec    `json:"params"`
	Constraints []string       `json:"constraints,omitempty"`
}

// Slot declares a recipe parameter that is resolved at composition time.
type Slot struct {
	Name    string    `json:"name"`
	Type    ParamType `json:"type"`
	Role    string    `json:"role,omitempty"`
	Min     *float64  `json:"min,omitempty"`
	Max     *float64  `json:"max,omitempty"`
	Default any       `json:"default,omitempty"`
	Enum    []string  `json:"enum,omitempty"`
}

// DurationSpec bounds a recipe's nominal duration.
type DurationSpec struct {
	DefaultMS int64 `json:"default_ms"`
	MinMS     int64 `json:"min_ms"`
	MaxMS     int64 `json:"max_ms"`
}

// PrimitiveRequirement is the semver range a recipe needs from the catalogue.
type PrimitiveRequirement struct {
	Primitives string `json:"primitives"`
}

// RecipeCategory is the creative use of a recipe. It is the coarse retrieval
// axis; Intent tags carry the fine one.
type RecipeCategory string

// Recipe categories.
const (
	CategoryTransition    RecipeCategory = "transition"
	CategoryTypography    RecipeCategory = "typography"
	CategoryProduct       RecipeCategory = "product_reveal"
	CategoryCamera        RecipeCategory = "camera"
	CategoryComposition   RecipeCategory = "composition"
	CategoryEmphasis      RecipeCategory = "emphasis"
	CategoryUncategorised RecipeCategory = "uncategorised"
)

// Valid reports whether c is a known category.
func (c RecipeCategory) Valid() bool {
	switch c {
	case CategoryTransition, CategoryTypography, CategoryProduct, CategoryCamera,
		CategoryComposition, CategoryEmphasis, CategoryUncategorised:
		return true
	}
	return false
}

// RecipeStep is one primitive invocation on the normalised timeline. Params may
// contain a "$slot:<name>" string; the expression language is closed to slot
// references because arbitrary evaluation is not allowed (ADR-009).
type RecipeStep struct {
	Primitive string         `json:"primitive"`
	Target    string         `json:"target"`
	Params    map[string]any `json:"params,omitempty"`
	FromT     float64        `json:"from_t"`
	ToT       float64        `json:"to_t"`
	Easing    Easing         `json:"easing"`
}

// Provenance links a recipe or pattern back to the source it came from.
type Provenance struct {
	ReferenceIDs []string     `json:"reference_ids,omitempty"`
	SegmentIDs   []string     `json:"segment_ids,omitempty"`
	PatternIDs   []string     `json:"pattern_ids,omitempty"`
	Citations    []string     `json:"citations,omitempty"`
	Generator    string       `json:"generator,omitempty"`
	Basis        PatternBasis `json:"basis,omitempty"`
}

// Validate checks that provenance is resolvable in principle.
func (p Provenance) Validate() error {
	var problems []error
	if len(p.ReferenceIDs) == 0 && len(p.Citations) == 0 {
		problems = append(problems, E(CodeValidation, "provenance: a recipe must cite a reference or citation"))
	}
	for _, ref := range p.ReferenceIDs {
		if _, err := ParseReferenceID(ref); err != nil {
			problems = append(problems, E(CodeValidation, "provenance.reference_ids: %v", err).WithCause(err))
		}
	}
	if p.Basis != "" && !p.Basis.Valid() {
		problems = append(problems, E(CodeValidation, "provenance.basis: unknown basis %q", p.Basis))
	}
	return errors.Join(problems...)
}

// RecipeDocument is the versioned, data-only recipe body (ADR-009). It is
// validated before persistence and never executed.
type RecipeDocument struct {
	SchemaVersion int                  `json:"schema_version"`
	Name          string               `json:"name"`
	Category      RecipeCategory       `json:"category"`
	Intent        []string             `json:"intent"`
	Summary       string               `json:"summary"`
	Requires      PrimitiveRequirement `json:"requires"`
	Duration      DurationSpec         `json:"duration"`
	Slots         []Slot               `json:"slots,omitempty"`
	Timeline      []RecipeStep         `json:"timeline"`
	Constraints   []string             `json:"constraints,omitempty"`
	Provenance    Provenance           `json:"provenance"`
}

// RecipeStatus is the lifecycle state. A rejected recipe keeps its findings so
// a failure is inspectable rather than discarded.
type RecipeStatus string

// Recipe statuses.
const (
	RecipeDraft        RecipeStatus = "draft"
	RecipeValidated    RecipeStatus = "validated"
	RecipePromoted     RecipeStatus = "promoted"
	RecipeRejected     RecipeStatus = "rejected"
	RecipeIncompatible RecipeStatus = "incompatible"
)

// Valid reports whether s is a known status.
func (s RecipeStatus) Valid() bool {
	switch s {
	case RecipeDraft, RecipeValidated, RecipePromoted, RecipeRejected, RecipeIncompatible:
		return true
	}
	return false
}

// RecipeOrigin says where a recipe came from.
type RecipeOrigin string

// Recipe origins.
const (
	OriginExtracted RecipeOrigin = "extracted"
	OriginAuthored  RecipeOrigin = "authored"
	OriginImported  RecipeOrigin = "imported"
)

// Valid reports whether o is known.
func (o RecipeOrigin) Valid() bool {
	return o == OriginExtracted || o == OriginAuthored || o == OriginImported
}

// RecipeFinding is one validation result. Severity "error" rejects; "warning"
// is recorded without rejecting.
type RecipeFinding struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Path     string `json:"path"`
	Message  string `json:"message"`
}

// Recipe is the stored metadata plus its validated document.
type Recipe struct {
	ID            RecipeID
	ProjectID     ProjectID
	Name          string
	Category      RecipeCategory
	IntentTags    []string
	Version       string
	SchemaVersion int
	Document      RecipeDocument
	ContentHash   string
	Status        RecipeStatus
	Origin        RecipeOrigin
	Provenance    Provenance
	DurationMS    Millis
	UsageCount    int
	Findings      []RecipeFinding
	CreatedAt     Millis
	UpdatedAt     Millis
}

// ContentHash returns the canonical digest of the document. The caller supplies
// the canonical JSON encoding so the hash and the stored bytes agree.
func (r Recipe) ContentHashOf(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// InferenceScene is the measured context one optional interpretation call may
// read. Images are the scene's already-extracted keyframes; they are evidence
// the interpreter may describe, never ground truth it can overwrite.
type InferenceScene struct {
	SegmentID     string           `json:"segment_id"`
	Citation      string           `json:"citation"`
	Start         Millis           `json:"start_ms"`
	End           Millis           `json:"end_ms"`
	Summary       string           `json:"summary"`
	Motion        string           `json:"motion"`
	TransitionIn  string           `json:"transition_in,omitempty"`
	TransitionOut string           `json:"transition_out,omitempty"`
	Text          bool             `json:"text,omitempty"`
	Images        []InferenceImage `json:"-"`
}

// InferenceImage is one keyframe offered to a multimodal interpreter.
type InferenceImage struct {
	SegmentID string `json:"segment_id"`
	At        Millis `json:"at_ms"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"-"`
}

// MotionInferenceInput is the complete, bounded request an interpreter sees.
// Patterns are supplied so the model can add easing or interpretation without
// being asked to re-derive the measured facts.
type MotionInferenceInput struct {
	ReferenceID ReferenceID      `json:"reference_id"`
	Scenes      []InferenceScene `json:"scenes"`
	Patterns    []MotionPattern  `json:"patterns"`
}

// InferredPattern is one model claim. It must name a supplied scene; the app
// attaches the citation and marks it inferred, so a model cannot invent a
// source or turn a claim into an observation.
type InferredPattern struct {
	SegmentID  string      `json:"segment_id"`
	Kind       PatternKind `json:"kind"`
	Behavior   string      `json:"behavior"`
	Start      Millis      `json:"start_ms"`
	End        Millis      `json:"end_ms"`
	Confidence float64     `json:"confidence"`
	Rationale  string      `json:"rationale"`
}

// MotionInference is a validated model response.
type MotionInference struct {
	Model    string            `json:"model"`
	Patterns []InferredPattern `json:"patterns"`
	Summary  string            `json:"summary,omitempty"`
}

// VersionParts parses a semantic version string.
func VersionParts(v string) ([3]int, error) {
	var out [3]int
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("version %q is not MAJOR.MINOR.PATCH", v)
	}
	for i, part := range parts {
		if part == "" {
			return out, fmt.Errorf("version %q has an empty component", v)
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return out, fmt.Errorf("version %q has a non-numeric component", v)
			}
		}
		// Reject "01".
		if len(part) > 1 && part[0] == '0' {
			return out, fmt.Errorf("version %q has a leading zero", v)
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, fmt.Errorf("version %q has a non-numeric component", v)
		}
		out[i] = n
	}
	return out, nil
}

// SemverCompare compares two MAJOR.MINOR.PATCH versions.
func SemverCompare(a, b string) (int, error) {
	av, err := VersionParts(a)
	if err != nil {
		return 0, err
	}
	bv, err := VersionParts(b)
	if err != nil {
		return 0, err
	}
	for i := 0; i < 3; i++ {
		if av[i] < bv[i] {
			return -1, nil
		}
		if av[i] > bv[i] {
			return 1, nil
		}
	}
	return 0, nil
}
