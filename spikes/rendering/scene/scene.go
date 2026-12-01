// Package scene defines the single test scene used by BOTH rendering spikes.
//
// The point of this package is fairness: the canvas and Chrome renderers do not
// each author "a similar-looking" card, they both interpret this exact op list.
// Any difference in output is therefore a difference between the engines, not
// between the test inputs.
package scene

import (
	"math"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

const (
	Width  = 1920
	Height = 1080
	FPS    = 30
	Frames = 90 // 3.0 s
)

// Fonts returns the identical TTF bytes embedded by both renderers (Go fonts,
// OFL-licensed, shipped inside golang.org/x/image as byte slices). Using one
// embedded font removes system-font and fallback differences from the
// comparison.
func Fonts() (regular, bold []byte) { return goregular.TTF, gobold.TTF }

type RGBA struct{ R, G, B, A uint8 }

type GradStop struct {
	Pos   float64
	Color RGBA
}

// Grad is a linear gradient in pixel space, from (X0,Y0) to (X1,Y1).
type Grad struct {
	X0, Y0, X1, Y1 float64
	Stops          []GradStop
}

type Stroke struct {
	Width float64
	Color RGBA
}

// Op is one draw operation. Fields are interpreted per Kind:
//
//	Kind "rect"      X,Y,W,H, Radius, Fill, Stroke, Opacity, Rotate, Scale
//	Kind "circle"    X,Y,W,H (bounding box), Fill
//	Kind "gradient"  X,Y,W,H, Grad, MaskR (>0 clips to a centred circle), Opacity
//	Kind "path"      X,Y (origin), PathD (SVG path data), Fill, Stroke, Scale, Rotate
//	Kind "text"      X (left), Y (baseline), Text, FontSize, Bold, Tracking, Align
type Op struct {
	Kind     string
	Z        float64
	X, Y     float64
	W, H     float64
	Radius   float64
	Fill     RGBA
	Stroke   *Stroke
	PathD    string
	Text     string
	FontSize float64
	Bold     bool
	Tracking float64
	Align    string // "left" | "center"
	Opacity  float64
	Rotate   float64 // degrees, clockwise, about the op's centre
	Scale    float64
	Grad     *Grad
	MaskR    float64
}

// Frame builds the scene at time t (seconds). Both renderers call this with
// t = frame/FPS, so motion is derived from the frame index only — never from a
// wall clock or a browser animation timeline.
func Frame(t float64) []Op {
	f := t * FPS
	// Card: 18-frame ease-out-back entrance (overshoot then settle).
	p := clamp(f/18, 0, 1)
	cardScale := 0.86 + 0.14*easeOutBack(p, 1.34)
	// Title: fades and rises over 10 frames.
	tp := clamp(f/10, 0, 1)
	titleDY := 40 * (1 - easeOutCubic(tp))
	// Accent bar: sweeps across the lower third over the whole clip.
	bp := easeInOut(clamp(f/(Frames-1), 0, 1))
	barX := 300 + 900*bp
	return []Op{
		// 0. Background gradient.
		{Kind: "gradient", Z: 0, X: 0, Y: 0, W: Width, H: Height, Opacity: 1,
			Grad: &Grad{X0: 0, Y0: 0, X1: 0, Y1: Height, Stops: []GradStop{
				{0.0, RGBA{0x0B, 0x0B, 0x0C, 0xFF}},
				{1.0, RGBA{0x17, 0x18, 0x1C, 0xFF}},
			}}},

		// 1-3. Alpha-compositing calibration on a known black plate.
		//      A 50% white square over black must be 128; a second 50% white
		//      square overlapping it must be 192.
		{Kind: "rect", Z: 1, X: 60, Y: 900, W: 420, H: 140, Fill: RGBA{0, 0, 0, 0xFF}, Opacity: 1},
		{Kind: "rect", Z: 2, X: 80, Y: 920, W: 90, H: 90, Fill: RGBA{0xFF, 0xFF, 0xFF, 0xFF}, Opacity: 0.5},
		{Kind: "rect", Z: 3, X: 130, Y: 950, W: 90, H: 90, Fill: RGBA{0xFF, 0xFF, 0xFF, 0xFF}, Opacity: 0.5},

		// 4. Glass card, entered with an overshoot.
		{Kind: "rect", Z: 4, X: 240, Y: 260, W: 1440, H: 520, Radius: 48,
			Fill:   RGBA{0xFF, 0xFF, 0xFF, 0xFF},
			Stroke: &Stroke{Width: 2, Color: RGBA{0xFF, 0xFF, 0xFF, 0x2E}},
			Opacity: 0.06, Scale: cardScale, Rotate: 0},

		// 5. Circular mask over a gradient (proves masks, not just alpha).
		{Kind: "gradient", Z: 5, X: 1450, Y: 330, W: 200, H: 200,
			Grad: &Grad{X0: 1450, Y0: 330, X1: 1650, Y1: 530, Stops: []GradStop{
				{0.0, RGBA{0xE4, 0x57, 0x2E, 0xFF}},
				{1.0, RGBA{0x2E, 0x6E, 0xE4, 0xFF}},
			}}, MaskR: 100, Opacity: 1},

		// 6. SVG path (chevron), stroked and filled differently.
		{Kind: "path", Z: 6, X: 320, Y: 360, Scale: 1.0,
			PathD:  "M 0 110 L 55 0 L 110 110 L 78 110 L 55 52 L 32 110 Z",
			Fill:   RGBA{0xE4, 0x57, 0x2E, 0xFF},
			Stroke: &Stroke{Width: 3, Color: RGBA{0xF4, 0xF1, 0xEA, 0xFF}},
			Opacity: 1},

		// 7. Display title.
		{Kind: "text", Z: 7, X: 300, Y: 620 + titleDY, Text: "MOTION, COMPILED",
			FontSize: 96, Bold: true, Tracking: -1.5, Align: "left",
			Fill: RGBA{0xF4, 0xF1, 0xEA, 0xFF}, Opacity: tp},

		// 8. Body line (small size is the hard case for hinting/AA).
		{Kind: "text", Z: 8, X: 300, Y: 690, Text: "Reference-driven production  ·  30 fps  ·  deterministic",
			FontSize: 30, Tracking: 0.4, Align: "left",
			Fill: RGBA{0xF4, 0xF1, 0xEA, 0xCC}, Opacity: tp},

		// 9. Rotated opaque square (transform + layer order).
		{Kind: "rect", Z: 9, X: 1520, Y: 640, W: 160, H: 160, Rotate: 15,
			Fill: RGBA{0xE4, 0x57, 0x2E, 0xFF}, Opacity: 1},

		// 10. Animated accent bar.
		{Kind: "rect", Z: 10, X: barX, Y: 830, W: 220, H: 10,
			Fill: RGBA{0xE4, 0x57, 0x2E, 0xFF}, Opacity: 1},
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func easeOutCubic(p float64) float64 { return 1 - math.Pow(1-p, 3) }

func easeInOut(p float64) float64 {
	if p < 0.5 {
		return 4 * p * p * p
	}
	return 1 - math.Pow(-2*p+2, 3)/2
}

// easeOutBack overshoots past 1 before settling. BacksSolve constants are the
// standard Penner formulation.
func easeOutBack(p, s float64) float64 {
	p = p - 1
	return p*p*((s+1)*p+s) + 1
}
