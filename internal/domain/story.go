package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Creative direction and storyboards are data, not programs. The types in this
// file are the validated intermediate representation between a brief, the
// motion knowledge library, an optional model proposal and production. Nothing
// here is executable: timings, layers, primitive names, recipe bindings and
// safe parameter maps only.

// DirectionID identifies one persisted creative direction.
type DirectionID string

// StoryboardID identifies one persisted storyboard revision.
type StoryboardID string

const (
	// DirectionIDPrefix prefixes every direction id.
	DirectionIDPrefix = "dir_"
	// StoryboardIDPrefix prefixes every storyboard revision id.
	StoryboardIDPrefix = "sb_"
)

// NewDirectionID mints a direction id.
func NewDirectionID() DirectionID { return DirectionID(newULIDID(DirectionIDPrefix)) }

// NewStoryboardID mints a storyboard revision id.
func NewStoryboardID() StoryboardID { return StoryboardID(newULIDID(StoryboardIDPrefix)) }

// ParseDirectionID validates a direction id.
func ParseDirectionID(s string) (DirectionID, error) {
	if err := parseULIDID(s, DirectionIDPrefix, "direction"); err != nil {
		return "", err
	}
	return DirectionID(s), nil
}

// ParseStoryboardID validates a storyboard id.
func ParseStoryboardID(s string) (StoryboardID, error) {
	if err := parseULIDID(s, StoryboardIDPrefix, "storyboard"); err != nil {
		return "", err
	}
	return StoryboardID(s), nil
}

// String returns the canonical textual form.
func (d DirectionID) String() string { return string(d) }

// IsZero reports whether the id is unset.
func (d DirectionID) IsZero() bool { return d == "" }

// String returns the canonical textual form.
func (s StoryboardID) String() string { return string(s) }

// IsZero reports whether the id is unset.
func (s StoryboardID) IsZero() bool { return s == "" }

// Aspect is a supported output format.
type Aspect string

// Supported aspects.
const (
	Aspect16x9 Aspect = "16:9"
	Aspect9x16 Aspect = "9:16"
	Aspect1x1  Aspect = "1:1"
)

// Valid reports whether a is a supported aspect.
func (a Aspect) Valid() bool { return a == Aspect16x9 || a == Aspect9x16 || a == Aspect1x1 }

// Dimensions returns the width and height for a 1080-class frame.
func (a Aspect) Dimensions() (int, int) {
	switch a {
	case Aspect9x16:
		return 1080, 1920
	case Aspect1x1:
		return 1080, 1080
	default:
		return 1920, 1080
	}
}

// AssetKind is the closed set of asset roles a brief may declare.
type AssetKind string

// Asset kinds.
const (
	AssetImage AssetKind = "image"
	AssetVideo AssetKind = "video"
	AssetAudio AssetKind = "audio"
	AssetLogo  AssetKind = "logo"
)

// Valid reports whether k is known.
func (k AssetKind) Valid() bool {
	return k == AssetImage || k == AssetVideo || k == AssetAudio || k == AssetLogo
}

// BriefAsset declares a user-supplied asset by id. It deliberately carries no
// URL or filesystem path: a model chooses a declared id, never a location.
type BriefAsset struct {
	ID    string    `json:"id"`
	Kind  AssetKind `json:"kind"`
	Label string    `json:"label"`
}

// CreativeBrief is the validated input to direction generation. The fields are
// the brief the user asked for (product, audience, objective, message,
// duration, format, preferences and constraints); assets are optional.
type CreativeBrief struct {
	SchemaVersion     int          `json:"schema_version"`
	Product           string       `json:"product"`
	Audience          string       `json:"audience"`
	Objective         string       `json:"objective"`
	KeyMessage        string       `json:"key_message"`
	DurationMS        int64        `json:"duration_ms"`
	Format            Aspect       `json:"format"`
	VisualPreferences []string     `json:"visual_preferences,omitempty"`
	Constraints       []string     `json:"constraints,omitempty"`
	Assets            []BriefAsset `json:"assets,omitempty"`
}

// Brief schema and bounds.
const (
	BriefSchemaVersion = 1
	MinBriefDurationMS = 500
	MaxBriefDurationMS = 600_000
	MaxBriefListItems  = 32
	MaxBriefStringLen  = 500
	MaxBriefAssetCount = 32
)

// Validate checks the brief. All failures are joined.
func (b CreativeBrief) Validate() error {
	var problems []error
	if b.SchemaVersion != BriefSchemaVersion {
		problems = append(problems, E(CodeValidation, "brief.schema_version: must be %d, got %d", BriefSchemaVersion, b.SchemaVersion))
	}
	for _, field := range []struct{ key, value string }{
		{"product", b.Product}, {"audience", b.Audience},
		{"objective", b.Objective}, {"key_message", b.KeyMessage},
	} {
		if strings.TrimSpace(field.value) == "" {
			problems = append(problems, E(CodeValidation, "brief.%s: must not be empty", field.key))
		} else if len([]rune(field.value)) > MaxBriefStringLen {
			problems = append(problems, E(CodeValidation, "brief.%s: must be at most %d characters", field.key, MaxBriefStringLen))
		}
	}
	if b.DurationMS < MinBriefDurationMS || b.DurationMS > MaxBriefDurationMS {
		problems = append(problems, E(CodeValidation, "brief.duration_ms: must be %d-%d, got %d",
			MinBriefDurationMS, MaxBriefDurationMS, b.DurationMS))
	}
	if !b.Format.Valid() {
		problems = append(problems, E(CodeValidation, "brief.format: must be one of 16:9, 9:16 or 1:1, got %q", b.Format))
	}
	problems = append(problems, stringListProblems("brief.visual_preferences", b.VisualPreferences)...)
	problems = append(problems, stringListProblems("brief.constraints", b.Constraints)...)
	if len(b.Assets) > MaxBriefAssetCount {
		problems = append(problems, E(CodeValidation, "brief.assets: at most %d assets are allowed", MaxBriefAssetCount))
	}
	seen := map[string]bool{}
	for i, asset := range b.Assets {
		path := fmt.Sprintf("brief.assets[%d]", i)
		if !validIdentifier(asset.ID) {
			problems = append(problems, E(CodeValidation, "%s.id: must be 1-64 letters, digits, '_' or '-'", path))
		} else if seen[asset.ID] {
			problems = append(problems, E(CodeValidation, "%s.id: duplicate asset %q", path, asset.ID))
		}
		seen[asset.ID] = true
		if !asset.Kind.Valid() {
			problems = append(problems, E(CodeValidation, "%s.kind: unknown asset kind %q", path, asset.Kind))
		}
		if strings.TrimSpace(asset.Label) == "" || len([]rune(asset.Label)) > 200 {
			problems = append(problems, E(CodeValidation, "%s.label: must be 1-200 characters", path))
		}
	}
	return errors.Join(problems...)
}

func stringListProblems(path string, values []string) []error {
	if len(values) > MaxBriefListItems {
		return []error{E(CodeValidation, "%s: at most %d entries are allowed", path, MaxBriefListItems)}
	}
	var problems []error
	for i, value := range values {
		if strings.TrimSpace(value) == "" {
			problems = append(problems, E(CodeValidation, "%s[%d]: must not be empty", path, i))
		} else if len([]rune(value)) > MaxBriefStringLen {
			problems = append(problems, E(CodeValidation, "%s[%d]: must be at most %d characters", path, i, MaxBriefStringLen))
		}
	}
	return problems
}

// BriefHash returns the canonical content hash of a brief.
func (b CreativeBrief) BriefHash() (string, error) { return digestJSON(b) }

func digestJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", E(CodeInternal, "encode canonical document: %v", err).WithCause(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// BeatIntent is the narrative job of a direction beat or storyboard scene.
type BeatIntent string

// Beat intents.
const (
	BeatEstablish  BeatIntent = "establish"
	BeatReveal     BeatIntent = "reveal"
	BeatProve      BeatIntent = "prove"
	BeatTransition BeatIntent = "transition"
	BeatClose      BeatIntent = "close"
)

// Valid reports whether i is known.
func (i BeatIntent) Valid() bool {
	switch i {
	case BeatEstablish, BeatReveal, BeatProve, BeatTransition, BeatClose:
		return true
	}
	return false
}

// DirectionPacing is a tokenised pacing proposal.
type DirectionPacing struct {
	Character         string  `json:"character"`
	CutsPerTenSeconds float64 `json:"cuts_per_ten_seconds"`
	CutOnBeat         bool    `json:"cut_on_beat"`
}

// DirectionTypography is the typography strategy.
type DirectionTypography struct {
	Strategy    string `json:"strategy"`
	DisplayRole string `json:"display_role"`
	BodyRole    string `json:"body_role"`
}

// DirectionComposition is the composition strategy.
type DirectionComposition struct {
	Strategy      string `json:"strategy"`
	Grid          string `json:"grid"`
	NegativeSpace string `json:"negative_space"`
}

// TransitionChoice names a transition family and where it is used.
type TransitionChoice struct {
	Kind string `json:"kind"`
	Use  string `json:"use"`
}

// NarrativeBeat is one planned narrative unit with a share of total duration.
type NarrativeBeat struct {
	Intent  BeatIntent `json:"intent"`
	Summary string     `json:"summary"`
	Share   float64    `json:"share"`
}

// ProposedDecision is a model proposal before the application attaches
// resolvable evidence. It may only name ids the request supplied.
type ProposedDecision struct {
	Area       string   `json:"area"`
	Choice     string   `json:"choice"`
	Rationale  string   `json:"rationale"`
	RecipeIDs  []string `json:"recipe_ids,omitempty"`
	PatternIDs []string `json:"pattern_ids,omitempty"`
	Primitives []string `json:"primitives,omitempty"`
}

// DirectionProposal is the structured model output for a direction.
type DirectionProposal struct {
	Name           string               `json:"name"`
	Thesis         string               `json:"thesis"`
	VisualLanguage []string             `json:"visual_language"`
	Pacing         DirectionPacing      `json:"pacing"`
	Transitions    []TransitionChoice   `json:"transitions"`
	Typography     DirectionTypography  `json:"typography"`
	Composition    DirectionComposition `json:"composition"`
	Narrative      []NarrativeBeat      `json:"narrative"`
	Decisions      []ProposedDecision   `json:"decisions"`
}

// DirectionDecision is a decision with citations the application resolved from
// the supplied library. A model cannot add evidence directly.
type DirectionDecision struct {
	Area       string     `json:"area"`
	Choice     string     `json:"choice"`
	Rationale  string     `json:"rationale"`
	RecipeIDs  []string   `json:"recipe_ids,omitempty"`
	PatternIDs []string   `json:"pattern_ids,omitempty"`
	Primitives []string   `json:"primitives,omitempty"`
	Evidence   []Evidence `json:"evidence,omitempty"`
}

// CreativeDirection is the persisted, fully referenced direction.
type CreativeDirection struct {
	SchemaVersion  int                  `json:"schema_version"`
	ID             DirectionID          `json:"id"`
	ProjectID      ProjectID            `json:"project_id"`
	BriefHash      string               `json:"brief_hash"`
	Name           string               `json:"name"`
	Thesis         string               `json:"thesis"`
	VisualLanguage []string             `json:"visual_language"`
	Pacing         DirectionPacing      `json:"pacing"`
	Transitions    []TransitionChoice   `json:"transitions"`
	Typography     DirectionTypography  `json:"typography"`
	Composition    DirectionComposition `json:"composition"`
	Narrative      []NarrativeBeat      `json:"narrative"`
	Decisions      []DirectionDecision  `json:"decisions"`
	Generator      string               `json:"generator"`
	ContentHash    string               `json:"content_hash"`
	CreatedAt      Millis               `json:"created_at"`
}

// Direction schema and bounds.
const (
	DirectionSchemaVersion = 1
	MaxDirectionDecisions  = 24
	MaxNarrativeBeats      = 12
)

var directionAreas = map[string]bool{
	"visual_language": true, "pacing": true, "transitions": true,
	"typography": true, "composition": true, "narrative": true,
}

// ValidateProposal checks the shape of model output that has not yet been
// resolved against the library. Reference existence is checked by app.
func (p DirectionProposal) ValidateProposal() error {
	var problems []error
	if strings.TrimSpace(p.Name) == "" || len([]rune(p.Name)) > 120 {
		problems = append(problems, E(CodeValidation, "direction.name: must be 1-120 characters"))
	}
	if strings.TrimSpace(p.Thesis) == "" || len([]rune(p.Thesis)) > 1000 {
		problems = append(problems, E(CodeValidation, "direction.thesis: must be 1-1000 characters"))
	}
	problems = append(problems, stringListProblems("direction.visual_language", p.VisualLanguage)...)
	if len(p.VisualLanguage) == 0 {
		problems = append(problems, E(CodeValidation, "direction.visual_language: at least one token is required"))
	}
	if strings.TrimSpace(p.Pacing.Character) == "" {
		problems = append(problems, E(CodeValidation, "direction.pacing.character: must not be empty"))
	}
	if math.IsNaN(p.Pacing.CutsPerTenSeconds) || p.Pacing.CutsPerTenSeconds < 0 || p.Pacing.CutsPerTenSeconds > 30 {
		problems = append(problems, E(CodeValidation, "direction.pacing.cuts_per_ten_seconds: must be within [0,30]"))
	}
	if len(p.Transitions) == 0 {
		problems = append(problems, E(CodeValidation, "direction.transitions: at least one transition choice is required"))
	}
	for i, transition := range p.Transitions {
		if !validIdentifier(transition.Kind) {
			problems = append(problems, E(CodeValidation, "direction.transitions[%d].kind: must be a token", i))
		}
		if strings.TrimSpace(transition.Use) == "" {
			problems = append(problems, E(CodeValidation, "direction.transitions[%d].use: must not be empty", i))
		}
	}
	if strings.TrimSpace(p.Typography.Strategy) == "" || strings.TrimSpace(p.Typography.DisplayRole) == "" ||
		strings.TrimSpace(p.Typography.BodyRole) == "" {
		problems = append(problems, E(CodeValidation, "direction.typography: strategy and both font roles are required"))
	}
	if strings.TrimSpace(p.Composition.Strategy) == "" || strings.TrimSpace(p.Composition.Grid) == "" ||
		strings.TrimSpace(p.Composition.NegativeSpace) == "" {
		problems = append(problems, E(CodeValidation, "direction.composition: strategy, grid and negative_space are required"))
	}
	if len(p.Narrative) < 2 || len(p.Narrative) > MaxNarrativeBeats {
		problems = append(problems, E(CodeValidation, "direction.narrative: must have 2-%d beats", MaxNarrativeBeats))
	}
	shares := 0.0
	for i, beat := range p.Narrative {
		if !beat.Intent.Valid() {
			problems = append(problems, E(CodeValidation, "direction.narrative[%d].intent: unknown intent %q", i, beat.Intent))
		}
		if strings.TrimSpace(beat.Summary) == "" {
			problems = append(problems, E(CodeValidation, "direction.narrative[%d].summary: must not be empty", i))
		}
		if math.IsNaN(beat.Share) || beat.Share <= 0 || beat.Share > 1 {
			problems = append(problems, E(CodeValidation, "direction.narrative[%d].share: must be within (0,1]", i))
		}
		shares += beat.Share
	}
	if len(p.Narrative) > 0 && math.Abs(shares-1) > 0.02 {
		problems = append(problems, E(CodeValidation, "direction.narrative: shares sum to %.4f, want 1.0", shares))
	}
	if len(p.Decisions) == 0 || len(p.Decisions) > MaxDirectionDecisions {
		problems = append(problems, E(CodeValidation, "direction.decisions: must have 1-%d entries", MaxDirectionDecisions))
	}
	areas := map[string]bool{}
	for i, decision := range p.Decisions {
		path := fmt.Sprintf("direction.decisions[%d]", i)
		if !directionAreas[decision.Area] {
			problems = append(problems, E(CodeValidation, "%s.area: unknown area %q", path, decision.Area))
		}
		areas[decision.Area] = true
		if strings.TrimSpace(decision.Choice) == "" || strings.TrimSpace(decision.Rationale) == "" {
			problems = append(problems, E(CodeValidation, "%s: choice and rationale are required", path))
		}
		if len(decision.RecipeIDs)+len(decision.PatternIDs)+len(decision.Primitives) == 0 {
			problems = append(problems, E(CodeValidation, "%s: at least one recipe, pattern or primitive citation is required", path))
		}
	}
	for area := range directionAreas {
		if !areas[area] {
			problems = append(problems, E(CodeValidation, "direction.decisions: missing a %s decision", area))
		}
	}
	return errors.Join(problems...)
}

// Validate checks a resolved, persisted direction.
func (d CreativeDirection) Validate() error {
	var problems []error
	if d.SchemaVersion != DirectionSchemaVersion {
		problems = append(problems, E(CodeValidation, "direction.schema_version: must be %d", DirectionSchemaVersion))
	}
	if _, err := ParseDirectionID(d.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "direction.id: %v", err))
	}
	if d.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "direction.project_id: must not be empty"))
	}
	if len(d.BriefHash) != 64 {
		problems = append(problems, E(CodeValidation, "direction.brief_hash: must be a 64-character digest"))
	}
	proposal := DirectionProposal{
		Name: d.Name, Thesis: d.Thesis, VisualLanguage: d.VisualLanguage,
		Pacing: d.Pacing, Transitions: d.Transitions, Typography: d.Typography,
		Composition: d.Composition, Narrative: d.Narrative,
		Decisions: make([]ProposedDecision, len(d.Decisions)),
	}
	for i, decision := range d.Decisions {
		proposal.Decisions[i] = ProposedDecision{
			Area: decision.Area, Choice: decision.Choice, Rationale: decision.Rationale,
			RecipeIDs: decision.RecipeIDs, PatternIDs: decision.PatternIDs, Primitives: decision.Primitives,
		}
		for _, evidence := range decision.Evidence {
			if err := evidence.Validate(); err != nil {
				problems = append(problems, E(CodeValidation, "direction.decisions[%d].evidence: %v", i, err))
			}
		}
	}
	if err := proposal.ValidateProposal(); err != nil {
		problems = append(problems, err)
	}
	if strings.TrimSpace(d.Generator) == "" {
		problems = append(problems, E(CodeValidation, "direction.generator: must not be empty"))
	}
	if len(d.ContentHash) != 64 {
		problems = append(problems, E(CodeValidation, "direction.content_hash: must be a 64-character digest"))
	}
	return errors.Join(problems...)
}

// DirectionHash returns the canonical content hash of a direction.
func (d CreativeDirection) DirectionHash() (string, error) {
	copy := d
	copy.ContentHash = ""
	return digestJSON(copy)
}

// Asset declares a logical asset available to a storyboard. Like BriefAsset it
// has no path: production resolves the id through the project's asset store.
type Asset struct {
	ID    string    `json:"id"`
	Kind  AssetKind `json:"kind"`
	Label string    `json:"label"`
}

// LayerKind is the closed set of scene layer types.
type LayerKind string

// Layer kinds.
const (
	LayerText  LayerKind = "text"
	LayerImage LayerKind = "image"
	LayerShape LayerKind = "shape"
	LayerGroup LayerKind = "group"
)

// Valid reports whether k is known.
func (k LayerKind) Valid() bool {
	return k == LayerText || k == LayerImage || k == LayerShape || k == LayerGroup
}

// Box is a normalised layout rectangle in [0,1].
type Box struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// TextContent is declarative copy and styling. Font names are role references,
// not filesystem paths.
type TextContent struct {
	Content string  `json:"content"`
	Font    string  `json:"font"`
	Color   string  `json:"color"`
	Size    float64 `json:"size"`
	Align   string  `json:"align"`
}

// ShapeContent is optional styling for a shape layer. Its absence means a
// plain rectangle in the theme's accent colour, which keeps older storyboards
// valid.
type ShapeContent struct {
	Kind   string  `json:"kind"`             // rect|ellipse|line
	Fill   string  `json:"fill,omitempty"`   // palette role or #RRGGBB
	Radius float64 `json:"radius,omitempty"` // corner radius in pixels
}

// Valid reports whether the shape kind is known.
func (s ShapeContent) Valid() bool {
	switch s.Kind {
	case "", "rect", "ellipse", "line":
		return true
	}
	return false
}

// Layer is one drawable element.
type Layer struct {
	ID      string        `json:"id"`
	Kind    LayerKind     `json:"kind"`
	AssetID string        `json:"asset_id,omitempty"`
	Box     Box           `json:"box"`
	Z       int           `json:"z"`
	Opacity float64       `json:"opacity"`
	Text    *TextContent  `json:"text,omitempty"`
	Shape   *ShapeContent `json:"shape,omitempty"`
}

// MotionSpec is a primitive invocation inside a scene. Params are checked
// against the primitive catalogue by knowledge.ValidateSceneGraph.
type MotionSpec struct {
	Primitive     string         `json:"primitive"`
	TargetLayerID string         `json:"target_layer_id"`
	Params        map[string]any `json:"params,omitempty"`
	StartMS       int64          `json:"start_ms"`
	EndMS         int64          `json:"end_ms"`
	Easing        Easing         `json:"easing"`
}

// RecipeBinding instantiates a stored recipe with slot values.
type RecipeBinding struct {
	RecipeID      string         `json:"recipe_id"`
	TargetLayerID string         `json:"target_layer_id"`
	DurationMS    int64          `json:"duration_ms"`
	Slots         map[string]any `json:"slots,omitempty"`
}

// Scene is one timed storyboard unit.
type Scene struct {
	ID         string          `json:"id"`
	Intent     BeatIntent      `json:"intent"`
	Summary    string          `json:"summary"`
	DurationMS int64           `json:"duration_ms"`
	Background string          `json:"background"`
	Layers     []Layer         `json:"layers"`
	Motion     []MotionSpec    `json:"motion,omitempty"`
	Recipes    []RecipeBinding `json:"recipes,omitempty"`
}

// SceneTransition describes a transition between adjacent scenes.
type SceneTransition struct {
	FromSceneID string `json:"from_scene_id"`
	ToSceneID   string `json:"to_scene_id"`
	Kind        string `json:"kind"`
	DurationMS  int64  `json:"duration_ms"`
}

// SceneGraph is the typed, data-only storyboard document.
type SceneGraph struct {
	SchemaVersion int               `json:"schema_version"`
	Assets        []Asset           `json:"assets,omitempty"`
	Scenes        []Scene           `json:"scenes"`
	Transitions   []SceneTransition `json:"transitions,omitempty"`
}

// SceneGraph schema and bounds.
const (
	SceneGraphSchemaVersion = 1
	MaxScenes               = 64
	MaxLayersPerScene       = 128
	MaxMotionPerScene       = 128
	MaxRecipesPerScene      = 32
)

var transitionKinds = map[string]bool{
	"cut": true, "fade": true, "dissolve": true, "slide": true, "whip": true, "match_cut": true,
}

// TotalDuration sums scene durations.
func (g SceneGraph) TotalDuration() Millis {
	var total Millis
	for _, scene := range g.Scenes {
		total += Millis(scene.DurationMS)
	}
	return total
}

// FrameTolerance is the allowed duration error: two output frames, expressed in
// milliseconds and rounded up.
func FrameTolerance(rate Rate) Millis {
	if rate.Validate() != nil {
		return 1
	}
	ms := (2000*rate.Den + rate.Num - 1) / rate.Num
	if ms < 1 {
		ms = 1
	}
	return Millis(ms)
}

// Validate checks structural invariants and the total timeline. It does not
// consult the primitive catalogue or recipe store; knowledge.ValidateSceneGraph
// performs those deterministic checks with those stores available.
func (g SceneGraph) Validate(rate Rate, targetDuration Millis) error {
	var problems []error
	if g.SchemaVersion != SceneGraphSchemaVersion {
		problems = append(problems, E(CodeValidation, "scene_graph.schema_version: must be %d", SceneGraphSchemaVersion))
	}
	if len(g.Scenes) == 0 || len(g.Scenes) > MaxScenes {
		problems = append(problems, E(CodeValidation, "scene_graph.scenes: must have 1-%d scenes", MaxScenes))
	}
	assets := map[string]Asset{}
	for i, asset := range g.Assets {
		path := fmt.Sprintf("scene_graph.assets[%d]", i)
		if !validIdentifier(asset.ID) {
			problems = append(problems, E(CodeValidation, "%s.id: must be a token", path))
		} else if _, ok := assets[asset.ID]; ok {
			problems = append(problems, E(CodeValidation, "%s.id: duplicate asset %q", path, asset.ID))
		}
		assets[asset.ID] = asset
		if !asset.Kind.Valid() {
			problems = append(problems, E(CodeValidation, "%s.kind: unknown asset kind %q", path, asset.Kind))
		}
		if strings.TrimSpace(asset.Label) == "" {
			problems = append(problems, E(CodeValidation, "%s.label: must not be empty", path))
		}
	}
	scenes := map[string]int{}
	layers := map[string]string{}
	total := Millis(0)
	for i, scene := range g.Scenes {
		path := fmt.Sprintf("scene_graph.scenes[%d]", i)
		if !validIdentifier(scene.ID) {
			problems = append(problems, E(CodeValidation, "%s.id: must be a token", path))
		} else if _, ok := scenes[scene.ID]; ok {
			problems = append(problems, E(CodeValidation, "%s.id: duplicate scene %q", path, scene.ID))
		}
		scenes[scene.ID] = i
		if !scene.Intent.Valid() {
			problems = append(problems, E(CodeValidation, "%s.intent: unknown intent %q", path, scene.Intent))
		}
		if strings.TrimSpace(scene.Summary) == "" {
			problems = append(problems, E(CodeValidation, "%s.summary: must not be empty", path))
		}
		if scene.DurationMS <= 0 {
			problems = append(problems, E(CodeValidation, "%s.duration_ms: must be positive", path))
		}
		total += Millis(scene.DurationMS)
		if strings.TrimSpace(scene.Background) == "" {
			problems = append(problems, E(CodeValidation, "%s.background: must not be empty", path))
		}
		if len(scene.Layers) == 0 || len(scene.Layers) > MaxLayersPerScene {
			problems = append(problems, E(CodeValidation, "%s.layers: must have 1-%d layers", path, MaxLayersPerScene))
		}
		sceneLayers := map[string]bool{}
		for j, layer := range scene.Layers {
			lpath := fmt.Sprintf("%s.layers[%d]", path, j)
			if !validIdentifier(layer.ID) {
				problems = append(problems, E(CodeValidation, "%s.id: must be a token", lpath))
			} else if _, ok := layers[layer.ID]; ok {
				problems = append(problems, E(CodeValidation, "%s.id: duplicate layer %q across scenes", lpath, layer.ID))
			}
			layers[layer.ID] = scene.ID
			sceneLayers[layer.ID] = true
			if !layer.Kind.Valid() {
				problems = append(problems, E(CodeValidation, "%s.kind: unknown layer kind %q", lpath, layer.Kind))
			}
			if layer.Box.W <= 0 || layer.Box.H <= 0 || layer.Box.X < 0 || layer.Box.Y < 0 ||
				layer.Box.X+layer.Box.W > 1.0001 || layer.Box.Y+layer.Box.H > 1.0001 {
				problems = append(problems, E(CodeValidation, "%s.box: must lie within the normalised frame", lpath))
			}
			if layer.Z < 0 {
				problems = append(problems, E(CodeValidation, "%s.z: must be non-negative", lpath))
			}
			if math.IsNaN(layer.Opacity) || layer.Opacity < 0 || layer.Opacity > 1 {
				problems = append(problems, E(CodeValidation, "%s.opacity: must be within [0,1]", lpath))
			}
			switch layer.Kind {
			case LayerText:
				if layer.Text == nil || strings.TrimSpace(layer.Text.Content) == "" {
					problems = append(problems, E(CodeValidation, "%s.text: text layers need content", lpath))
				} else {
					if strings.TrimSpace(layer.Text.Font) == "" || strings.TrimSpace(layer.Text.Color) == "" {
						problems = append(problems, E(CodeValidation, "%s.text: font and color roles are required", lpath))
					}
					if layer.Text.Size <= 0 || layer.Text.Size > 512 {
						problems = append(problems, E(CodeValidation, "%s.text.size: must be within (0,512]", lpath))
					}
					if !validIdentifier(layer.Text.Align) {
						problems = append(problems, E(CodeValidation, "%s.text.align: must be a token", lpath))
					}
				}
			case LayerImage:
				if _, ok := assets[layer.AssetID]; !ok {
					problems = append(problems, E(CodeValidation, "%s.asset_id: image layer references undeclared asset %q", lpath, layer.AssetID))
				}
			case LayerShape:
				if layer.Shape != nil {
					if !layer.Shape.Valid() {
						problems = append(problems, E(CodeValidation, "%s.shape.kind: unknown shape %q", lpath, layer.Shape.Kind))
					}
					if layer.Shape.Radius < 0 || layer.Shape.Radius > 4096 {
						problems = append(problems, E(CodeValidation, "%s.shape.radius: must be within [0,4096]", lpath))
					}
				}
			}
		}
		if len(scene.Motion) > MaxMotionPerScene {
			problems = append(problems, E(CodeValidation, "%s.motion: at most %d entries", path, MaxMotionPerScene))
		}
		for j, motion := range scene.Motion {
			mpath := fmt.Sprintf("%s.motion[%d]", path, j)
			if !validIdentifier(motion.Primitive) {
				problems = append(problems, E(CodeValidation, "%s.primitive: must be a token", mpath))
			}
			if !sceneLayers[motion.TargetLayerID] {
				problems = append(problems, E(CodeValidation, "%s.target_layer_id: unknown layer %q", mpath, motion.TargetLayerID))
			}
			if motion.StartMS < 0 || motion.EndMS <= motion.StartMS || motion.EndMS > scene.DurationMS {
				problems = append(problems, E(CodeValidation, "%s: window %d-%dms must lie inside 0-%dms", mpath, motion.StartMS, motion.EndMS, scene.DurationMS))
			}
			if err := motion.Easing.Validate(); err != nil {
				problems = append(problems, E(CodeValidation, "%s.easing: %v", mpath, err))
			}
		}
		if len(scene.Recipes) > MaxRecipesPerScene {
			problems = append(problems, E(CodeValidation, "%s.recipes: at most %d entries", path, MaxRecipesPerScene))
		}
		for j, binding := range scene.Recipes {
			rpath := fmt.Sprintf("%s.recipes[%d]", path, j)
			if _, err := ParseRecipeID(binding.RecipeID); err != nil {
				problems = append(problems, E(CodeValidation, "%s.recipe_id: %v", rpath, err))
			}
			if !sceneLayers[binding.TargetLayerID] {
				problems = append(problems, E(CodeValidation, "%s.target_layer_id: unknown layer %q", rpath, binding.TargetLayerID))
			}
			if binding.DurationMS <= 0 || binding.DurationMS > scene.DurationMS {
				problems = append(problems, E(CodeValidation, "%s.duration_ms: must be within (0,%d]", rpath, scene.DurationMS))
			}
		}
	}
	seenTransitions := map[string]bool{}
	for i, transition := range g.Transitions {
		path := fmt.Sprintf("scene_graph.transitions[%d]", i)
		if !transitionKinds[transition.Kind] {
			problems = append(problems, E(CodeValidation, "%s.kind: unknown transition %q", path, transition.Kind))
		}
		from, okFrom := scenes[transition.FromSceneID]
		to, okTo := scenes[transition.ToSceneID]
		if !okFrom || !okTo {
			problems = append(problems, E(CodeValidation, "%s: transition references unknown scenes", path))
			continue
		}
		if to != from+1 {
			problems = append(problems, E(CodeValidation, "%s: transition must join adjacent scenes", path))
		}
		key := transition.FromSceneID + "|" + transition.ToSceneID
		if seenTransitions[key] {
			problems = append(problems, E(CodeValidation, "%s: duplicate transition for the same scene pair", path))
		}
		seenTransitions[key] = true
		if transition.DurationMS <= 0 {
			problems = append(problems, E(CodeValidation, "%s.duration_ms: must be positive", path))
		}
		if okFrom && okTo && transition.DurationMS > minInt64(g.Scenes[from].DurationMS, g.Scenes[to].DurationMS) {
			problems = append(problems, E(CodeValidation, "%s.duration_ms: exceeds the shorter adjacent scene", path))
		}
	}
	if targetDuration > 0 && len(g.Scenes) > 0 {
		tolerance := FrameTolerance(rate)
		if absInt64(int64(total-targetDuration)) > int64(tolerance) {
			problems = append(problems, E(CodeValidation,
				"scene_graph.duration: %dms does not match the brief's %dms (±%dms)",
				total, targetDuration, tolerance).
				WithHint("adjust scene durations so the total matches the brief"))
		}
	}
	return errors.Join(problems...)
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// GraphHash returns the canonical content hash of the graph.
func (g SceneGraph) GraphHash() (string, error) { return digestJSON(g) }

// StoryboardStatus is the lifecycle of one revision.
type StoryboardStatus string

// Storyboard statuses.
const (
	StoryboardDraft      StoryboardStatus = "draft"
	StoryboardApproved   StoryboardStatus = "approved"
	StoryboardRejected   StoryboardStatus = "rejected"
	StoryboardSuperseded StoryboardStatus = "superseded"
)

// Valid reports whether s is known.
func (s StoryboardStatus) Valid() bool {
	switch s {
	case StoryboardDraft, StoryboardApproved, StoryboardRejected, StoryboardSuperseded:
		return true
	}
	return false
}

// Storyboard is one immutable revision. ContentHash is the graph hash that an
// approval binds; revision metadata is not part of the hash.
type Storyboard struct {
	SchemaVersion int              `json:"schema_version"`
	ID            StoryboardID     `json:"id"`
	ProjectID     ProjectID        `json:"project_id"`
	Revision      int              `json:"revision"`
	DirectionID   DirectionID      `json:"direction_id"`
	BriefHash     string           `json:"brief_hash"`
	Graph         SceneGraph       `json:"scene_graph"`
	ContentHash   string           `json:"content_hash"`
	Status        StoryboardStatus `json:"status"`
	Generator     string           `json:"generator"`
	CreatedAt     Millis           `json:"created_at"`
	UpdatedAt     Millis           `json:"updated_at"`
}

// Storyboard schema.
const StoryboardSchemaVersion = 1

// Validate checks revision metadata and that the stored hash matches the graph.
func (s Storyboard) Validate() error {
	var problems []error
	if s.SchemaVersion != StoryboardSchemaVersion {
		problems = append(problems, E(CodeValidation, "storyboard.schema_version: must be %d", StoryboardSchemaVersion))
	}
	if _, err := ParseStoryboardID(s.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "storyboard.id: %v", err))
	}
	if s.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "storyboard.project_id: must not be empty"))
	}
	if s.Revision <= 0 {
		problems = append(problems, E(CodeValidation, "storyboard.revision: must be positive"))
	}
	if _, err := ParseDirectionID(s.DirectionID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "storyboard.direction_id: %v", err))
	}
	if len(s.BriefHash) != 64 {
		problems = append(problems, E(CodeValidation, "storyboard.brief_hash: must be a 64-character digest"))
	}
	if !s.Status.Valid() {
		problems = append(problems, E(CodeValidation, "storyboard.status: unknown status %q", s.Status))
	}
	if strings.TrimSpace(s.Generator) == "" {
		problems = append(problems, E(CodeValidation, "storyboard.generator: must not be empty"))
	}
	hash, err := s.Graph.GraphHash()
	if err != nil {
		problems = append(problems, err)
	} else if s.ContentHash != hash {
		problems = append(problems, E(CodeValidation, "storyboard.content_hash: does not match the scene graph"))
	}
	return errors.Join(problems...)
}

// ApprovalDecision is the closed approval outcome.
type ApprovalDecision string

// Approval decisions.
const (
	ApprovalApproved ApprovalDecision = "approved"
	ApprovalRejected ApprovalDecision = "rejected"
)

// Valid reports whether d is known.
func (d ApprovalDecision) Valid() bool { return d == ApprovalApproved || d == ApprovalRejected }

// Approval is an explicit decision bound to one storyboard hash.
type Approval struct {
	StoryboardID StoryboardID     `json:"storyboard_id"`
	ContentHash  string           `json:"content_hash"`
	Actor        string           `json:"actor"`
	Decision     ApprovalDecision `json:"decision"`
	Notes        string           `json:"notes,omitempty"`
	CreatedAt    Millis           `json:"created_at"`
}

// Validate checks an approval record.
func (a Approval) Validate() error {
	var problems []error
	if _, err := ParseStoryboardID(a.StoryboardID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "approval.storyboard_id: %v", err))
	}
	if len(a.ContentHash) != 64 {
		problems = append(problems, E(CodeValidation, "approval.content_hash: must be a 64-character digest"))
	}
	if strings.TrimSpace(a.Actor) == "" || len([]rune(a.Actor)) > 128 {
		problems = append(problems, E(CodeValidation, "approval.actor: must be 1-128 characters"))
	}
	if !a.Decision.Valid() {
		problems = append(problems, E(CodeValidation, "approval.decision: must be approved or rejected"))
	}
	if len([]rune(a.Notes)) > 2000 {
		problems = append(problems, E(CodeValidation, "approval.notes: at most 2000 characters"))
	}
	return errors.Join(problems...)
}

// DirectionRecipe is the bounded recipe view supplied to a planner.
type DirectionRecipe struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Category   string   `json:"category"`
	Summary    string   `json:"summary"`
	Intent     []string `json:"intent,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	MinMS      int64    `json:"min_ms,omitempty"`
	MaxMS      int64    `json:"max_ms,omitempty"`
	Slots      []Slot   `json:"slots,omitempty"`
	Citations  []string `json:"citations,omitempty"`
}

// DirectionPattern is the bounded reference-scene evidence supplied to a
// planner.
type DirectionPattern struct {
	ID         string      `json:"id"`
	Kind       PatternKind `json:"kind"`
	Behavior   string      `json:"behavior"`
	Citation   string      `json:"citation"`
	Reference  string      `json:"reference_id"`
	Start      Millis      `json:"start_ms"`
	End        Millis      `json:"end_ms"`
	Confidence float64     `json:"confidence"`
}

// DirectionRequest is the complete, bounded input of one direction proposal.
type DirectionRequest struct {
	Brief      CreativeBrief      `json:"brief"`
	Theme      Theme              `json:"theme"`
	Recipes    []DirectionRecipe  `json:"recipes"`
	Primitives []Primitive        `json:"primitives"`
	Patterns   []DirectionPattern `json:"reference_patterns"`
	Feedback   []string           `json:"validation_feedback,omitempty"`
}

// StoryboardRequest is the complete, bounded input of one storyboard draft.
type StoryboardRequest struct {
	Brief      CreativeBrief     `json:"brief"`
	Theme      Theme             `json:"theme"`
	Direction  CreativeDirection `json:"direction"`
	Recipes    []DirectionRecipe `json:"recipes"`
	Primitives []Primitive       `json:"primitives"`
	Feedback   []string          `json:"validation_feedback,omitempty"`
}

func validIdentifier(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.' || r == ':':
		default:
			return false
		}
	}
	return true
}

// SortedAreas is useful in diagnostics without importing sort at call sites.
func SortedAreas() []string {
	out := make([]string, 0, len(directionAreas))
	for area := range directionAreas {
		out = append(out, area)
	}
	sort.Strings(out)
	return out
}
