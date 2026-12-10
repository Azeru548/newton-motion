package compose

import (
	"reflect"
	"testing"

	"newton/internal/domain"
)

func testGraph() domain.SceneGraph {
	return domain.SceneGraph{
		SchemaVersion: domain.SceneGraphSchemaVersion,
		Scenes: []domain.Scene{
			{
				ID: "one", Intent: domain.BeatEstablish, Summary: "open", DurationMS: 1000, Background: "bg",
				Layers: []domain.Layer{{
					ID: "title", Kind: domain.LayerText, Box: domain.Box{X: 0.1, Y: 0.2, W: 0.8, H: 0.3},
					Opacity: 1, Text: &domain.TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 48, Align: "left"},
				}},
				Motion: []domain.MotionSpec{{
					Primitive: "opacity", TargetLayerID: "title", StartMS: 0, EndMS: 500,
					Params: map[string]any{"from": 0.0, "to": 1.0}, Easing: domain.Easing{Type: domain.EasingLinear},
				}},
			},
			{
				ID: "two", Intent: domain.BeatReveal, Summary: "reveal", DurationMS: 1000,
				Background: "linear-gradient(#000000,#ffffff)",
				Layers: []domain.Layer{{
					ID: "panel", Kind: domain.LayerShape, Box: domain.Box{X: 0.2, Y: 0.2, W: 0.6, H: 0.4},
					Opacity: 1, Shape: &domain.ShapeContent{Kind: "ellipse", Fill: "accent", Radius: 8},
				}},
			},
		},
		Transitions: []domain.SceneTransition{{FromSceneID: "one", ToSceneID: "two", Kind: "fade", DurationMS: 500}},
	}
}

func testSpec() domain.RenderSpec {
	return domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
		Width: 320, Height: 180, Rate: domain.Rate{Num: 30, Den: 1}, DurationMS: 2000,
		Codec: "h264", CRF: 18, Format: "mp4",
	}
}

func compileTest(t *testing.T) *Compiled {
	t.Helper()
	theme := domain.DefaultTheme(320, 180)
	compiled, err := Compile(testGraph(), theme, domain.Rate{Num: 30, Den: 1}, testSpec(), nil)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return compiled
}

func TestCompileTimelineAndBoundaries(t *testing.T) {
	compiled := compileTest(t)
	if compiled.TotalFrames != 60 {
		t.Fatalf("TotalFrames = %d, want 60", compiled.TotalFrames)
	}
	if len(compiled.Scenes) != 2 || compiled.Scenes[0].StartFrame != 0 || compiled.Scenes[0].EndFrame != 30 ||
		compiled.Scenes[1].StartFrame != 30 || compiled.Scenes[1].EndFrame != 60 {
		t.Fatalf("scene ranges = %+v", compiled.Scenes)
	}
	if scene, _ := compiled.SceneAt(29); scene.ID != "one" {
		t.Fatalf("frame 29 scene = %s", scene.ID)
	}
	if scene, _ := compiled.SceneAt(30); scene.ID != "two" {
		t.Fatalf("frame 30 scene = %s", scene.ID)
	}
	if err := compiled.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestEvaluateIsDeterministicAndInterpolates(t *testing.T) {
	compiled := compileTest(t)
	first, err := compiled.Evaluate(0)
	if err != nil {
		t.Fatalf("Evaluate(0): %v", err)
	}
	again, err := compiled.Evaluate(0)
	if err != nil {
		t.Fatalf("Evaluate(0) again: %v", err)
	}
	if !reflect.DeepEqual(first, again) {
		t.Fatal("two evaluations of frame 0 differ")
	}
	if first.Ops[0].Kind != domain.DrawRect || first.Ops[0].Opacity != 1 {
		t.Fatalf("background op = %+v", first.Ops[0])
	}
	var textOp *domain.DrawOp
	for i := range first.Ops {
		if first.Ops[i].Kind == domain.DrawText {
			textOp = &first.Ops[i]
		}
	}
	if textOp == nil {
		t.Fatal("frame 0 has no text op")
	}
	if textOp.Opacity != 0 {
		t.Fatalf("frame 0 text opacity = %v, want 0", textOp.Opacity)
	}
	mid, err := compiled.Evaluate(8) // 266ms: linear 0.533
	if err != nil {
		t.Fatalf("Evaluate(8): %v", err)
	}
	for _, op := range mid.Ops {
		if op.Kind == domain.DrawText {
			if op.Opacity < 0.45 || op.Opacity > 0.62 {
				t.Fatalf("frame 8 text opacity = %v", op.Opacity)
			}
		}
	}
	end, _ := compiled.Evaluate(15)
	for _, op := range end.Ops {
		if op.Kind == domain.DrawText && op.Opacity != 1 {
			t.Fatalf("frame 15 text opacity = %v, want 1", op.Opacity)
		}
	}
}

func TestTransitionComposesBothScenesDuringIncomingStart(t *testing.T) {
	compiled := compileTest(t)
	plan, err := compiled.Evaluate(37) // 233ms into the incoming scene
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(plan.Scenes) != 2 || plan.Scenes[0] != "one" || plan.Scenes[1] != "two" {
		t.Fatalf("transition scenes = %v", plan.Scenes)
	}
	var outgoing, incoming bool
	for _, op := range plan.Ops {
		if op.Kind == domain.DrawText && op.LayerID == "title" {
			outgoing = true
		}
		if op.Kind == domain.DrawEllipse && op.LayerID == "panel" {
			incoming = true
		}
	}
	if !outgoing || !incoming {
		t.Fatalf("transition lacks both scenes: text=%v shape=%v", outgoing, incoming)
	}
}

func TestEvaluateLastFrameClamps(t *testing.T) {
	compiled := compileTest(t)
	plan, err := compiled.Evaluate(999)
	if err != nil {
		t.Fatalf("Evaluate(999): %v", err)
	}
	if plan.Frame != 59 {
		t.Fatalf("frame = %d, want 59", plan.Frame)
	}
	if plan.Scenes[0] != "two" {
		t.Fatalf("scenes = %v", plan.Scenes)
	}
}

func TestRecipeMotionsAreAppended(t *testing.T) {
	motions := map[string][]domain.MotionSpec{"one": {{
		Primitive: "animate", TargetLayerID: "title", StartMS: 0, EndMS: 1000,
		Params: map[string]any{"property": "translate_x", "from": 20.0, "to": 20.0},
		Easing: domain.Easing{Type: domain.EasingLinear},
	}}}
	compiled, err := Compile(testGraph(), domain.DefaultTheme(320, 180), domain.Rate{Num: 30, Den: 1}, testSpec(), motions)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if got := len(compiled.Scenes[0].Motions); got != 2 {
		t.Fatalf("scene one motions = %d, want 2", got)
	}
}

func TestEveryPrimitiveCompilesAndEvaluates(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
	}{
		{"set_transform", map[string]any{"x": 10.0, "y": 5.0, "scale": 1.1, "rotate": 3.0}},
		{"animate", map[string]any{"property": "opacity", "from": 0.0, "to": 1.0}},
		{"opacity", map[string]any{"from": 0.0, "to": 1.0}},
		{"blur", map[string]any{"from": 0.0, "to": 4.0}},
		{"rect", map[string]any{"width": 100.0, "height": 40.0, "fill": "accent"}},
		{"rounded_rect", map[string]any{"width": 100.0, "height": 40.0, "radius": 8.0, "fill": "surface"}},
		{"clip", map[string]any{"width": 100.0, "height": 40.0}},
		{"place", map[string]any{"anchor": "center", "fit": "contain"}},
		{"ken_burns", map[string]any{"zoom_from": 1.0, "zoom_to": 1.1, "focus_x": 0.5, "focus_y": 0.5}},
		{"mask_reveal", map[string]any{"direction": "right", "softness": 0.0}},
		{"text", map[string]any{"content": "hello", "font": "display", "size": 32.0, "tracking": 1.0, "leading": 1.1, "color": "ink"}},
		{"typewriter", map[string]any{"chars_per_second": 24.0, "cursor": true}},
		{"word_reveal", map[string]any{"stagger_ms": 40.0, "from": "up"}},
		{"counter", map[string]any{"from": 0.0, "to": 10.0, "format": "integer"}},
		{"group", map[string]any{"name": "g"}},
		{"stagger", map[string]any{"count": 2.0, "delay_ms": 60.0, "from": "first"}},
		{"hold", map[string]any{"duration_ms": 200.0}},
		{"sync_to_beat", map[string]any{"bpm": 120.0, "subdivision": "2", "offset_ms": 0.0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			graph := testGraph()
			graph.Transitions = nil
			graph.Scenes = graph.Scenes[:1]
			graph.Scenes[0].Motion = append(graph.Scenes[0].Motion, domain.MotionSpec{
				Primitive: tc.name, TargetLayerID: "title", StartMS: 0, EndMS: 500,
				Params: tc.params, Easing: domain.Easing{Type: domain.EasingLinear},
			})
			spec := testSpec()
			spec.DurationMS = 1000
			compiled, err := Compile(graph, domain.DefaultTheme(320, 180), domain.Rate{Num: 30, Den: 1}, spec, nil)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if _, err := compiled.Evaluate(15); err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
		})
	}
}
