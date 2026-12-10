package compose

import (
	"math"
	"strconv"
	"strings"

	"newton/internal/domain"
)

// Evaluate flattens the compiled graph at one frame into a display list. It is
// pure and cheap: the only work is sampling the layer properties and appending
// draw ops in paint order.
func (c *Compiled) Evaluate(frame domain.Frame) (domain.FramePlan, error) {
	if c.TotalFrames <= 0 {
		return domain.FramePlan{}, domain.E(domain.CodeInternal, "compose: nothing to render")
	}
	index := int(frame)
	if index < 0 {
		index = 0
	}
	if index >= c.TotalFrames {
		index = c.TotalFrames - 1
	}
	plan := domain.FramePlan{
		SchemaVersion: domain.FramePlanSchemaVersion,
		Width:         c.Width, Height: c.Height, Rate: c.Rate,
		Frame: domain.Frame(index), TimeMS: c.frameTime(index),
	}
	scene, ok := c.SceneAt(domain.Frame(index))
	if !ok {
		return plan, domain.E(domain.CodeInternal, "compose: no scene at frame %d", index)
	}

	if tr, ok := c.Incoming[scene.ID]; ok && (tr.Kind == "fade" || tr.Kind == "dissolve" ||
		tr.Kind == "slide" || tr.Kind == "whip") && index < scene.StartFrame+tr.Frames {
		outgoing, found := c.SceneByID(tr.From)
		if found {
			progress := (float64(index-scene.StartFrame) + 0.5) / float64(tr.Frames)
			progress = clamp(progress, 0, 1)
			outOps := c.renderScene(outgoing, outgoing.EndFrame-1, outgoing.DurationMS-1)
			inOps := c.renderScene(scene, index, c.frameTime(index)-scene.StartMS)

			switch tr.Kind {
			case "fade", "dissolve":
				applyTransition(outOps, 1-progress, 0, 0, 1, 0)
				applyTransition(inOps, progress, 0, 0, 1, 0)
			case "slide":
				applyTransition(outOps, 1, -float64(c.Width)*progress*0.4, 0, 1, 0)
				applyTransition(inOps, 1, float64(c.Width)*(1-progress), 0, 1, 0)
			case "whip":
				applyTransition(outOps, 1-progress, -float64(c.Width)*0.35*progress, 0, 1, 18*progress)
				applyTransition(inOps, 1, float64(c.Width)*0.35*(1-progress), 0, 1, 18*(1-progress))
			}
			plan.Scenes = []string{outgoing.ID, scene.ID}
			plan.Ops = append(outOps, inOps...)
			if err := plan.Validate(); err != nil {
				return domain.FramePlan{}, err
			}
			return plan, nil
		}
	}

	plan.Scenes = []string{scene.ID}
	plan.Ops = c.renderScene(scene, index, c.frameTime(index)-scene.StartMS)
	if err := plan.Validate(); err != nil {
		return domain.FramePlan{}, err
	}
	return plan, nil
}

func (c *Compiled) frameTime(index int) domain.Millis {
	if c.Rate.Num <= 0 {
		return 0
	}
	return domain.Millis(int64(index) * 1000 * c.Rate.Den / c.Rate.Num)
}

func (c *Compiled) renderScene(scene Scene, frame int, localMS domain.Millis) []domain.DrawOp {
	if localMS < 0 {
		localMS = 0
	}
	if localMS >= scene.DurationMS {
		localMS = scene.DurationMS - 1
	}
	var ops []domain.DrawOp

	background := ParseBackground(scene.Background, c.Theme)
	background.W = float64(c.Width)
	background.H = float64(c.Height)
	if background.Kind == domain.DrawGradient && background.Gradient != nil {
		background.Gradient.X0, background.Gradient.Y0 = 0, 0
		background.Gradient.X1, background.Gradient.Y1 = 0, float64(c.Height)
	}
	ops = append(ops, background)

	for _, layer := range SortLayers(scene.Layers) {
		ops = append(ops, c.renderLayer(layer, scene, localMS)...)
	}
	return ops
}

// layerState is the sampled, resolved state of one layer at one instant.
type layerState struct {
	x, y, w, h     float64
	scale, rotate  float64
	opacity, blur  float64
	fill           domain.RGBA
	radius         float64
	font           string
	fontSize       float64
	tracking       float64
	align          string
	text           string
	fit            string
	focusX, focusY float64
	clip           *domain.Rect
	wordReveal     *wordReveal
}

type wordReveal struct {
	staggerMS float64
	elapsedMS float64
	from      string
}

func (c *Compiled) renderLayer(layer domain.Layer, scene Scene, localMS domain.Millis) []domain.DrawOp {
	state := layerState{
		x: layer.Box.X * float64(c.Width), y: layer.Box.Y * float64(c.Height),
		w: layer.Box.W * float64(c.Width), h: layer.Box.H * float64(c.Height),
		scale: 1, opacity: layer.Opacity, fill: ResolveColor("accent", c.Theme),
		align: "left", fit: "contain", focusX: 0.5, focusY: 0.5,
	}
	switch layer.Kind {
	case domain.LayerText:
		if layer.Text != nil {
			state.text = layer.Text.Content
			state.font = layer.Text.Font
			state.fontSize = layer.Text.Size
			state.align = layer.Text.Align
			state.fill = ResolveColor(layer.Text.Color, c.Theme)
		}
		state.radius = 0
	case domain.LayerShape:
		if layer.Shape != nil {
			state.fill = ResolveColor(layer.Shape.Fill, c.Theme)
			state.radius = layer.Shape.Radius
		}
	case domain.LayerImage:
		state.radius = 0
	case domain.LayerGroup:
		return nil
	}

	c.applyMotions(&state, layer.ID, scene.Motions, localMS)

	var ops []domain.DrawOp
	clip := state.clip
	if layer.Kind == domain.LayerText {
		if state.wordReveal != nil {
			ops = append(ops, c.wordOps(layer, state, clip)...)
		} else {
			op := domain.DrawOp{
				Kind: domain.DrawText, X: state.x, Y: state.y, W: state.w, H: state.h,
				Fill: state.fill, Opacity: state.opacity, Rotate: state.rotate, Scale: state.scale,
				Blur: state.blur, Text: state.text, Font: state.font, FontSize: state.fontSize,
				Bold: isBold(state.font), Tracking: state.tracking, Align: state.align,
				Clip: clip, LayerID: layer.ID,
			}
			if strings.TrimSpace(op.Text) != "" {
				ops = append(ops, op)
			}
		}
		return ops
	}

	switch layer.Kind {
	case domain.LayerShape:
		kind := domain.DrawRect
		if layer.Shape != nil {
			switch layer.Shape.Kind {
			case "ellipse":
				kind = domain.DrawEllipse
			case "line":
				kind = domain.DrawLine
			}
		}
		op := domain.DrawOp{
			Kind: kind, X: state.x, Y: state.y, W: state.w, H: state.h,
			Radius: state.radius, Fill: state.fill, Opacity: state.opacity,
			Rotate: state.rotate, Scale: state.scale, Blur: state.blur,
			Clip: clip, LayerID: layer.ID,
		}
		ops = append(ops, op)
	case domain.LayerImage:
		op := domain.DrawOp{
			Kind: domain.DrawImage, X: state.x, Y: state.y, W: state.w, H: state.h,
			Fill: state.fill, Opacity: state.opacity, Rotate: state.rotate, Scale: state.scale,
			Blur: state.blur, AssetID: layer.AssetID, Fit: state.fit, Clip: clip,
			LayerID: layer.ID,
		}
		ops = append(ops, op)
	}
	return ops
}

// applyMotions samples every started motion in document order. Later steps
// override earlier ones, which is how a recipe's timeline composes. A step that
// has not started yet is ignored, so a property keeps its base value until its
// first animation begins.
func (c *Compiled) applyMotions(state *layerState, layerID string, motions []domain.MotionSpec, localMS domain.Millis) {
	for _, motion := range motions {
		if motion.TargetLayerID != layerID || localMS < domain.Millis(motion.StartMS) {
			continue
		}
		duration := float64(motion.EndMS - motion.StartMS)
		progress := 0.0
		if duration > 0 {
			progress = float64(int64(localMS)-motion.StartMS) / duration
		}
		progress = clamp(progress, 0, 1)
		eased := motion.Easing.Evaluate(progress)
		t := float64(int64(localMS) - motion.StartMS)

		switch motion.Primitive {
		case "set_transform":
			state.x += number(motion.Params, "x", 0)
			state.y += number(motion.Params, "y", 0)
			if s, ok := paramNumber(motion.Params, "scale"); ok && s > 0 {
				state.scale = s
			}
			state.rotate += number(motion.Params, "rotate", 0)
		case "animate":
			from := number(motion.Params, "from", 0)
			to := number(motion.Params, "to", 0)
			value := from + (to-from)*eased
			switch text(motion.Params, "property", "") {
			case "translate_x":
				state.x += value
			case "translate_y":
				state.y += value
			case "scale":
				if value > 0 {
					state.scale = value
				}
			case "rotate":
				state.rotate += value
			case "opacity":
				state.opacity = clamp(value, 0, 1)
			case "blur":
				state.blur = math.Max(0, value)
			}
		case "opacity":
			from := number(motion.Params, "from", 0)
			to := number(motion.Params, "to", 1)
			state.opacity = clamp(from+(to-from)*eased, 0, 1)
		case "blur":
			from := number(motion.Params, "from", 0)
			to := number(motion.Params, "to", 0)
			state.blur = math.Max(0, from+(to-from)*eased)
		case "rect":
			state.w = number(motion.Params, "width", state.w)
			state.h = number(motion.Params, "height", state.h)
			state.fill = ResolveColor(text(motion.Params, "fill", "accent"), c.Theme)
		case "rounded_rect":
			state.w = number(motion.Params, "width", state.w)
			state.h = number(motion.Params, "height", state.h)
			state.radius = number(motion.Params, "radius", 12)
			state.fill = ResolveColor(text(motion.Params, "fill", "accent"), c.Theme)
		case "clip":
			w := number(motion.Params, "width", state.w)
			h := number(motion.Params, "height", state.h)
			state.clip = &domain.Rect{X: state.x, Y: state.y, W: w, H: h}
		case "place":
			state.fit = text(motion.Params, "fit", "contain")
			switch text(motion.Params, "anchor", "center") {
			case "top":
				state.focusY = 0
			case "bottom":
				state.focusY = 1
			case "left":
				state.focusX = 0
			case "right":
				state.focusX = 1
			}
		case "ken_burns":
			zoomFrom := number(motion.Params, "zoom_from", 1)
			zoomTo := number(motion.Params, "zoom_to", 1.08)
			state.scale *= zoomFrom + (zoomTo-zoomFrom)*eased
			state.focusX = number(motion.Params, "focus_x", 0.5)
			state.focusY = number(motion.Params, "focus_y", 0.5)
		case "mask_reveal":
			direction := text(motion.Params, "direction", "right")
			state.clip = revealClip(state, direction, eased)
		case "text":
			if content, ok := motion.Params["content"].(string); ok {
				state.text = content
			}
			if font, ok := motion.Params["font"].(string); ok {
				state.font = font
			}
			if size, ok := paramNumber(motion.Params, "size"); ok {
				state.fontSize = size
			}
			if tracking, ok := paramNumber(motion.Params, "tracking"); ok {
				state.tracking = tracking
			}
			if color, ok := motion.Params["color"].(string); ok {
				state.fill = ResolveColor(color, c.Theme)
			}
		case "typewriter":
			cps := number(motion.Params, "chars_per_second", 24)
			runes := []rune(state.text)
			count := int(cps * t / 1000)
			if count < 0 {
				count = 0
			}
			if count > len(runes) {
				count = len(runes)
			}
			visible := string(runes[:count])
			if boolean(motion.Params, "cursor", true) && count < len(runes) {
				visible += "\u258c"
			}
			state.text = visible
		case "word_reveal":
			state.wordReveal = &wordReveal{
				staggerMS: number(motion.Params, "stagger_ms", 40),
				elapsedMS: t,
				from:      text(motion.Params, "from", "up"),
			}
		case "counter":
			from := number(motion.Params, "from", 0)
			to := number(motion.Params, "to", 0)
			value := from + (to-from)*eased
			state.text = formatCounter(value, text(motion.Params, "format", "integer"))
		case "group", "stagger", "hold", "sync_to_beat":
			// Structural/timing helpers. They affect the plan via the
			// motions they qualify, not by drawing anything themselves.
		}
	}
}

func revealClip(state *layerState, direction string, progress float64) *domain.Rect {
	progress = clamp(progress, 0, 1)
	r := &domain.Rect{X: state.x, Y: state.y, W: state.w, H: state.h}
	switch direction {
	case "left":
		r.X = state.x + state.w*(1-progress)
		r.W = state.w * progress
	case "up":
		r.Y = state.y + state.h*(1-progress)
		r.H = state.h * progress
	case "down":
		r.H = state.h * progress
	default: // right
		r.W = state.w * progress
	}
	return r
}

func (c *Compiled) wordOps(layer domain.Layer, state layerState, clip *domain.Rect) []domain.DrawOp {
	words := strings.Fields(state.text)
	if len(words) == 0 {
		return nil
	}
	advance := state.fontSize*0.58 + state.tracking
	space := state.fontSize * 0.30
	lineWidth := 0.0
	for i, word := range words {
		lineWidth += float64(len([]rune(word))) * advance
		if i < len(words)-1 {
			lineWidth += space
		}
	}
	startX := state.x
	switch state.align {
	case "center":
		startX = state.x + (state.w-lineWidth)/2
	case "right":
		startX = state.x + state.w - lineWidth
	}
	var ops []domain.DrawOp
	cursor := startX
	// Each word begins after its stagger offset and fades over 180 ms. The
	// sampling is a pure function of elapsed time, never a wall clock.
	stagger := state.wordReveal.staggerMS
	if stagger < 0 {
		stagger = 0
	}
	for i, word := range words {
		wordProgress := clamp((state.wordReveal.elapsedMS-float64(i)*stagger)/180, 0, 1)
		offsetX, offsetY := 0.0, 0.0
		switch state.wordReveal.from {
		case "down":
			offsetY = 16 * (1 - wordProgress)
		case "left":
			offsetX = -16 * (1 - wordProgress)
		case "right":
			offsetX = 16 * (1 - wordProgress)
		default:
			offsetY = 16 * (1 - wordProgress)
		}
		ops = append(ops, domain.DrawOp{
			Kind: domain.DrawText, X: cursor + offsetX, Y: state.y + offsetY, W: float64(len([]rune(word))) * advance,
			H: state.h, Fill: state.fill, Opacity: state.opacity * wordProgress, Rotate: state.rotate,
			Scale: state.scale, Blur: state.blur, Text: word, Font: state.font,
			FontSize: state.fontSize, Bold: isBold(state.font), Tracking: state.tracking,
			Align: "left", Clip: clip, LayerID: layer.ID,
		})
		cursor += float64(len([]rune(word)))*advance + space
	}
	return ops
}

func applyTransition(ops []domain.DrawOp, opacity, dx, dy, scale, blur float64) {
	for i := range ops {
		op := &ops[i]
		op.Opacity = clamp(op.Opacity*opacity, 0, 1)
		op.X += dx
		op.Y += dy
		if op.Clip != nil {
			op.Clip.X += dx
			op.Clip.Y += dy
		}
		if scale != 1 {
			if op.Scale == 0 {
				op.Scale = 1
			}
			op.Scale *= scale
		}
		op.Blur += blur
	}
}

func isBold(font string) bool {
	f := strings.ToLower(font)
	return strings.Contains(f, "display") || strings.Contains(f, "bold") ||
		strings.Contains(f, "700")
}

func formatCounter(value float64, format string) string {
	switch format {
	case "decimal":
		return strconv.FormatFloat(value, 'f', 2, 64)
	case "percent":
		return strconv.FormatFloat(value, 'f', 0, 64) + "%"
	default:
		return strconv.FormatInt(int64(math.Round(value)), 10)
	}
}

func number(params map[string]any, key string, fallback float64) float64 {
	if v, ok := paramNumber(params, key); ok {
		return v
	}
	return fallback
}

func paramNumber(params map[string]any, key string) (float64, bool) {
	if params == nil {
		return 0, false
	}
	switch v := params[key].(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint64:
		return float64(v), true
	}
	return 0, false
}

func text(params map[string]any, key, fallback string) string {
	if params == nil {
		return fallback
	}
	if v, ok := params[key].(string); ok {
		return v
	}
	return fallback
}

func boolean(params map[string]any, key string, fallback bool) bool {
	if params == nil {
		return fallback
	}
	if v, ok := params[key].(bool); ok {
		return v
	}
	return fallback
}

func clamp(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
