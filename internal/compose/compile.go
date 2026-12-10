// Package compose turns an approved SceneGraph into a deterministic frame plan.
// It is pure: no I/O, no wall clock, no global RNG. Compile resolves the graph's
// fixed structure once; Evaluate is then a cheap function of the frame index.
//
// The package deliberately knows nothing about recipes, the store or a model.
// The application resolves recipe bindings into concrete MotionSpecs and passes
// them in, which keeps this package to domain types only.
package compose

import (
	"fmt"
	"sort"
	"strings"

	"newton/internal/domain"
)

// Compiled is a scene graph with timing resolved to output frames.
type Compiled struct {
	Width       int
	Height      int
	Rate        domain.Rate
	DurationMS  domain.Millis
	TotalFrames int
	Theme       domain.Theme
	Scenes      []Scene
	Transitions map[string]Transition
	Incoming    map[string]Transition
}

// Scene is one timed scene with its frame range.
type Scene struct {
	ID         string
	Index      int
	StartMS    domain.Millis
	DurationMS domain.Millis
	StartFrame int
	EndFrame   int
	Background string
	Layers     []domain.Layer
	Motions    []domain.MotionSpec
}

// Transition joins two adjacent scenes.
type Transition struct {
	From       string
	To         string
	Kind       string
	DurationMS domain.Millis
	Frames     int
}

// Compile validates the graph's timeline and resolves scene frame ranges.
// recipeMotions are extra primitive invocations (already slot-bound) keyed by
// scene id. They are appended after the scene's own motion so later steps win.
func Compile(graph domain.SceneGraph, theme domain.Theme, rate domain.Rate, spec domain.RenderSpec,
	recipeMotions map[string][]domain.MotionSpec) (*Compiled, error) {
	if err := rate.Validate(); err != nil {
		return nil, err
	}
	if err := graph.Validate(rate, 0); err != nil {
		return nil, err
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if spec.Width <= 0 || spec.Height <= 0 {
		return nil, domain.E(domain.CodeValidation, "compose: render size must be positive")
	}
	duration := graph.TotalDuration()
	if duration <= 0 {
		return nil, domain.E(domain.CodeValidation, "compose: the graph has no duration")
	}
	tolerance := domain.FrameTolerance(rate)
	if diff := int64(duration) - int64(spec.DurationMS); diff > int64(tolerance) || -diff > int64(tolerance) {
		return nil, domain.E(domain.CodeValidation,
			"compose: graph duration %s does not match the render spec's %s (±%s)",
			duration, spec.DurationMS, tolerance)
	}

	compiled := &Compiled{
		Width: spec.Width, Height: spec.Height, Rate: rate,
		DurationMS: duration, TotalFrames: spec.TotalFrames(), Theme: theme,
		Transitions: map[string]Transition{},
		Incoming:    map[string]Transition{},
	}

	// Frame boundaries come from absolute milliseconds, so rounding cannot
	// accumulate across scenes and the last frame always lands on TotalFrames.
	startMS := domain.Millis(0)
	for i, scene := range graph.Scenes {
		endMS := startMS + domain.Millis(scene.DurationMS)
		startFrame := frameAt(startMS, rate)
		endFrame := frameAt(endMS, rate)
		if i == len(graph.Scenes)-1 {
			endFrame = compiled.TotalFrames
		}
		if endFrame > compiled.TotalFrames {
			endFrame = compiled.TotalFrames
		}
		if endFrame <= startFrame {
			return nil, domain.E(domain.CodeValidation,
				"compose: scene %q occupies no frames at %s", scene.ID, rate)
		}
		motions := append([]domain.MotionSpec(nil), scene.Motion...)
		motions = append(motions, recipeMotions[scene.ID]...)
		compiled.Scenes = append(compiled.Scenes, Scene{
			ID: scene.ID, Index: i, StartMS: startMS, DurationMS: domain.Millis(scene.DurationMS),
			StartFrame: startFrame, EndFrame: endFrame, Background: scene.Background,
			Layers: append([]domain.Layer(nil), scene.Layers...), Motions: motions,
		})
		startMS = endMS
	}
	if compiled.TotalFrames <= 0 {
		return nil, domain.E(domain.CodeValidation, "compose: the render spec yields no frames")
	}

	for _, transition := range graph.Transitions {
		frames := frameSpan(domain.Millis(transition.DurationMS), rate)
		if frames < 1 {
			frames = 1
		}
		tr := Transition{
			From: transition.FromSceneID, To: transition.ToSceneID, Kind: transition.Kind,
			DurationMS: domain.Millis(transition.DurationMS), Frames: frames,
		}
		compiled.Transitions[transition.FromSceneID] = tr
		compiled.Incoming[transition.ToSceneID] = tr
	}
	return compiled, nil
}

// frameAt returns the frame whose presentation time is nearest to ms.
func frameAt(ms domain.Millis, rate domain.Rate) int {
	if rate.Num <= 0 {
		return 0
	}
	num := int64(ms) * rate.Num
	den := int64(1000) * rate.Den
	return int((num + den/2) / den)
}

func frameSpan(ms domain.Millis, rate domain.Rate) int {
	if rate.Num <= 0 || ms <= 0 {
		return 0
	}
	num := int64(ms) * rate.Num
	den := int64(1000) * rate.Den
	return int((num + den/2) / den)
}

// SceneAt returns the scene containing frame.
func (c *Compiled) SceneAt(frame domain.Frame) (Scene, bool) {
	index := int(frame)
	for _, scene := range c.Scenes {
		if index >= scene.StartFrame && index < scene.EndFrame {
			return scene, true
		}
	}
	if len(c.Scenes) == 0 {
		return Scene{}, false
	}
	return c.Scenes[len(c.Scenes)-1], true
}

// SceneByID returns a scene by id.
func (c *Compiled) SceneByID(id string) (Scene, bool) {
	for _, scene := range c.Scenes {
		if scene.ID == id {
			return scene, true
		}
	}
	return Scene{}, false
}

// Validate checks internal consistency, which compile already enforces. It is
// exported so a test can assert a compiled graph without re-running compile.
func (c *Compiled) Validate() error {
	if c.TotalFrames <= 0 {
		return domain.E(domain.CodeInternal, "compiled graph has no frames")
	}
	last := 0
	for _, scene := range c.Scenes {
		if scene.StartFrame < last || scene.EndFrame <= scene.StartFrame {
			return domain.E(domain.CodeInternal, "scene %q has an invalid frame range %d-%d",
				scene.ID, scene.StartFrame, scene.EndFrame)
		}
		last = scene.EndFrame
	}
	if last != c.TotalFrames {
		return domain.E(domain.CodeInternal, "scene frames end at %d, want %d", last, c.TotalFrames)
	}
	return nil
}

// SortLayers returns the scene's layers in paint order: z, then authored order.
func SortLayers(layers []domain.Layer) []domain.Layer {
	out := append([]domain.Layer(nil), layers...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Z != out[j].Z {
			return out[i].Z < out[j].Z
		}
		return i < j
	})
	return out
}

// ResolveColor maps a short role or hex string to a colour using the theme.
// Unknown roles fall back to the theme background, which is deterministic but
// visible: the caller can log a warning if it cares.
func ResolveColor(role string, theme domain.Theme) domain.RGBA {
	t := strings.ToLower(strings.TrimSpace(role))
	switch t {
	case "bg", "background", "base":
		return mustColor(theme.Palette.BG)
	case "ink", "text", "foreground":
		return mustColor(theme.Palette.Ink)
	case "accent", "highlight":
		return mustColor(theme.Palette.Accent)
	case "surface", "panel":
		c := mustColor(theme.Palette.Ink)
		c.A = 24
		return c
	}
	if color, ok := domain.ParseHexColor(t); ok {
		return color
	}
	return mustColor(theme.Palette.BG)
}

func mustColor(hex string) domain.RGBA {
	if color, ok := domain.ParseHexColor(hex); ok {
		return color
	}
	return domain.RGBA{A: 255}
}

// ParseBackground turns a scene background token into a full-frame draw op.
// Supported forms: a role, #RRGGBB, or "linear-gradient(#a,#b[,#c])".
func ParseBackground(token string, theme domain.Theme) domain.DrawOp {
	trimmed := strings.TrimSpace(token)
	if strings.HasPrefix(strings.ToLower(trimmed), "linear-gradient(") &&
		strings.HasSuffix(trimmed, ")") {
		inner := trimmed[len("linear-gradient(") : len(trimmed)-1]
		parts := strings.Split(inner, ",")
		var stops []domain.GradientStop
		for _, part := range parts {
			color := ResolveColor(strings.TrimSpace(part), theme)
			stops = append(stops, domain.GradientStop{Pos: position(len(stops), len(parts)), Color: color})
		}
		if len(stops) >= 2 {
			return domain.DrawOp{Kind: domain.DrawGradient, X: 0, Y: 0, W: 1, H: 1,
				Opacity: 1, Gradient: &domain.Gradient{X0: 0, Y0: 0, X1: 0, Y1: 1, Stops: stops}}
		}
	}
	return domain.DrawOp{Kind: domain.DrawRect, X: 0, Y: 0, W: 1, H: 1, Opacity: 1,
		Fill: ResolveColor(trimmed, theme)}
}

func position(index, count int) float64 {
	if count <= 1 {
		return 0
	}
	return float64(index) / float64(count-1)
}

// Describe renders a short debug label for a compiled plan.
func Describe(c *Compiled) string {
	return fmt.Sprintf("%dx%d @ %s, %d frames, %d scenes",
		c.Width, c.Height, c.Rate, c.TotalFrames, len(c.Scenes))
}
