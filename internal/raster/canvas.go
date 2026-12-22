// Package raster contains Newton's renderer backends. The canvas backend is
// the default: pure Go, no browser, no CGO. It paints a domain.FramePlan into an
// RGBA buffer; scheduling and encoding belong to internal/render.
package raster

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"

	"github.com/tdewolff/canvas"
	"github.com/tdewolff/canvas/renderers/rasterizer"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"

	"newton/internal/domain"
	"newton/internal/ports"
)

// CanvasVersion is recorded in the render manifest. It names the backend, not
// the module's pseudo-version, so a dependency bump is a visible manifest diff.
const CanvasVersion = "canvas/1"

// Canvas is the default pure-Go renderer.
type Canvas struct {
	regular *canvas.Font
	bold    *canvas.Font
}

var _ ports.Renderer = (*Canvas)(nil)

// NewCanvas loads the embedded display faces. The bytes are compiled into the
// binary, so a render never depends on a system font.
func NewCanvas() (*Canvas, error) {
	regular, err := canvas.LoadFont(goregular.TTF, 0, canvas.FontRegular)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "load embedded regular font: %v", err).WithCause(err)
	}
	bold, err := canvas.LoadFont(gobold.TTF, 0, canvas.FontBold)
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "load embedded bold font: %v", err).WithCause(err)
	}
	return &Canvas{regular: regular, bold: bold}, nil
}

// Name returns the backend identity recorded in a manifest.
func (c *Canvas) Name() string { return CanvasVersion }

// Render paints one frame.
func (c *Canvas) Render(ctx context.Context, plan domain.FramePlan, assets map[string][]byte) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.E(domain.CodeCanceled, "canvas: context done").WithCause(err)
	}
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	decoded := map[string]image.Image{}
	out := image.NewRGBA(image.Rect(0, 0, plan.Width, plan.Height))
	for i, op := range plan.Ops {
		if err := ctx.Err(); err != nil {
			return nil, domain.E(domain.CodeCanceled, "canvas: context done").WithCause(err)
		}
		if op.Opacity <= 0 {
			continue
		}
		layer, err := c.renderOp(plan, op, assets, decoded)
		if err != nil {
			return nil, domain.E(domain.CodeValidation, "canvas: op %d (%s): %v", i, op.Kind, err).WithCause(err)
		}
		applyClip(layer, op.Clip)
		if op.Blur > 0 {
			boxBlur(layer, int(math.Round(op.Blur)))
		}
		draw.Draw(out, out.Bounds(), layer, image.Point{}, draw.Over)
	}
	return out, nil
}

func (c *Canvas) renderOp(plan domain.FramePlan, op domain.DrawOp, assets map[string][]byte, decoded map[string]image.Image) (*image.RGBA, error) {
	width, height := plan.Width, plan.Height
	cv := canvas.New(float64(width), float64(height))
	ctx := canvas.NewContext(cv)

	cx := op.X + op.W/2
	cyUp := float64(height) - (op.Y + op.H/2)
	ctx.Push()
	if op.Rotate != 0 {
		ctx.RotateAbout(-op.Rotate, cx, cyUp)
	}
	if op.Scale != 0 && op.Scale != 1 {
		ctx.ScaleAbout(op.Scale, op.Scale, cx, cyUp)
	}
	defer ctx.Pop()

	yUp := func(y, h float64) float64 { return float64(height) - y - h }

	switch op.Kind {
	case domain.DrawRect:
		fill := canvas.ToOpacity(toColor(op.Fill), op.Opacity)
		ctx.SetFillColor(fill)
		path := canvas.Rectangle(op.W, op.H)
		if op.Radius > 0 {
			path = canvas.RoundedRectangle(op.W, op.H, op.Radius)
		}
		ctx.DrawPath(op.X, yUp(op.Y, op.H), path)
		ctx.Fill()
	case domain.DrawEllipse:
		ctx.SetFillColor(canvas.ToOpacity(toColor(op.Fill), op.Opacity))
		ctx.DrawPath(op.X+op.W/2, float64(height)-(op.Y+op.H/2), canvas.Circle(op.W/2))
		ctx.Fill()
	case domain.DrawLine:
		ctx.SetStrokeColor(canvas.ToOpacity(toColor(op.Fill), op.Opacity))
		ctx.SetStrokeWidth(2)
		ctx.DrawPath(op.X, yUp(op.Y, 0), canvas.Line(op.W, 0))
		ctx.Stroke()
	case domain.DrawGradient:
		if op.Gradient == nil || len(op.Gradient.Stops) < 2 {
			return nil, fmt.Errorf("gradient needs two stops")
		}
		originY := yUp(op.Y, op.H)
		gradient := canvas.NewLinearGradient(
			canvas.Point{X: op.Gradient.X0 - op.X, Y: (float64(height) - op.Gradient.Y0) - originY},
			canvas.Point{X: op.Gradient.X1 - op.X, Y: (float64(height) - op.Gradient.Y1) - originY},
		)
		for _, stop := range op.Gradient.Stops {
			gradient.Add(stop.Pos, canvas.ToOpacity(toColor(stop.Color), op.Opacity))
		}
		ctx.SetFillGradient(gradient)
		ctx.DrawPath(op.X, yUp(op.Y, op.H), canvas.Rectangle(op.W, op.H))
		ctx.Fill()
	case domain.DrawText:
		face := c.face(op)
		baseline := op.Y + ascentPixels(face)
		if op.Tracking != 0 {
			c.drawTracked(ctx, face, op, baseline, height)
			break
		}
		text := canvas.NewTextLine(face, op.Text, textAlign(op.Align))
		x := op.X
		switch op.Align {
		case "center":
			x = op.X + op.W/2
		case "right":
			x = op.X + op.W
		}
		ctx.DrawText(x, float64(height)-baseline, text)
	case domain.DrawImage:
		raw, ok := assets[op.AssetID]
		if !ok {
			return nil, fmt.Errorf("asset %q is not available", op.AssetID)
		}
		src, ok := decoded[op.AssetID]
		if !ok {
			img, err := decodeImage(raw)
			if err != nil {
				return nil, fmt.Errorf("asset %q: %w", op.AssetID, err)
			}
			decoded[op.AssetID] = img
			src = img
		}
		scaled := fitImage(src, int(math.Round(op.W)), int(math.Round(op.H)), op.Fit)
		applyOpacity(scaled, op.Opacity)
		ctx.DrawImage(op.X, yUp(op.Y, float64(scaled.Bounds().Dy())), scaled, canvas.DPMM(1))
	default:
		return nil, fmt.Errorf("unknown draw op %q", op.Kind)
	}

	return rasterizer.Draw(cv, canvas.DPMM(1), canvas.SRGBColorSpace{}), nil
}

func (c *Canvas) face(op domain.DrawOp) *canvas.FontFace {
	font := c.regular
	if op.Bold {
		font = c.bold
	}
	return font.Face(op.FontSize*72.0/25.4, canvas.ToOpacity(toColor(op.Fill), op.Opacity))
}

// drawTracked places each rune individually so letter spacing is honoured.
// Canvas has no tracking control, and per-rune placement is deterministic.
func (c *Canvas) drawTracked(ctx *canvas.Context, face *canvas.FontFace, op domain.DrawOp, baseline float64, height int) {
	runes := []rune(op.Text)
	cursor := op.X
	if op.Align == "center" || op.Align == "right" {
		total := 0.0
		for i, r := range runes {
			total += face.TextWidth(string(r))
			if i < len(runes)-1 {
				total += op.Tracking
			}
		}
		if op.Align == "center" {
			cursor = op.X + (op.W-total)/2
		} else {
			cursor = op.X + op.W - total
		}
	}
	for i, r := range runes {
		line := canvas.NewTextLine(face, string(r), canvas.Left)
		ctx.DrawText(cursor, float64(height)-baseline, line)
		cursor += face.TextWidth(string(r))
		if i < len(runes)-1 {
			cursor += op.Tracking
		}
	}
}

func ascentPixels(face *canvas.FontFace) float64 {
	return face.Metrics().Ascent * 72.0 / 25.4
}

func textAlign(align string) canvas.TextAlign {
	switch align {
	case "center":
		return canvas.Center
	case "right":
		return canvas.Right
	default:
		return canvas.Left
	}
}

func toColor(c domain.RGBA) color.RGBA {
	return color.RGBA{R: c.R, G: c.G, B: c.B, A: c.A}
}

func decodeImage(raw []byte) (image.Image, error) {
	if img, err := png.Decode(bytes.NewReader(raw)); err == nil {
		return img, nil
	}
	if img, err := jpeg.Decode(bytes.NewReader(raw)); err == nil {
		return img, nil
	}
	if bytes.Contains(bytes.ToLower(raw), []byte("<svg")) {
		cv, err := canvas.ParseSVG(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("decode SVG: %w", err)
		}
		if cv == nil || cv.W <= 0 || cv.H <= 0 {
			return nil, fmt.Errorf("decode SVG: missing width or height")
		}
		// ParseSVG keeps SVG user units as millimetres on the canvas. A
		// resolution of 96/25.4 reproduces the normal 96-DPI pixel size.
		svgDPMM := canvas.DPMM(96.0 / 25.4)
		return rasterizer.Draw(cv, svgDPMM, canvas.SRGBColorSpace{}), nil
	}
	return nil, fmt.Errorf("unsupported image format (want PNG, JPEG or SVG)")
}

// fitImage scales src into a transparent box of exactly w*h pixels using
// contain, cover or fill. Cover crops the source; contain letterboxes.
func fitImage(src image.Image, w, h int, fit string) *image.RGBA {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return dst
	}
	scaleX := float64(w) / float64(sw)
	scaleY := float64(h) / float64(sh)
	switch fit {
	case "fill":
	case "cover":
		s := math.Max(scaleX, scaleY)
		scaleX, scaleY = s, s
	default: // contain
		s := math.Min(scaleX, scaleY)
		scaleX, scaleY = s, s
	}
	dw := int(math.Round(float64(sw) * scaleX))
	dh := int(math.Round(float64(sh) * scaleY))
	scaled := image.NewRGBA(image.Rect(0, 0, dw, dh))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, b, draw.Over, nil)
	// Centre, cropping when cover overflows.
	ox := (w - dw) / 2
	oy := (h - dh) / 2
	draw.Draw(dst, image.Rect(ox, oy, ox+dw, oy+dh), scaled, image.Point{}, draw.Over)
	return dst
}

// applyOpacity scales an image's alpha. Canvas paints an image at full opacity,
// unlike a colour paint, so the display-list opacity has to be applied here.
func applyOpacity(img *image.RGBA, opacity float64) {
	if opacity >= 1 {
		return
	}
	if opacity < 0 {
		opacity = 0
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(float64(img.Pix[i]) * opacity)
		// image.RGBA is premultiplied, so the colour channels scale too.
		img.Pix[i-3] = uint8(float64(img.Pix[i-3]) * opacity)
		img.Pix[i-2] = uint8(float64(img.Pix[i-2]) * opacity)
		img.Pix[i-1] = uint8(float64(img.Pix[i-1]) * opacity)
	}
}

// applyClip zeroes alpha outside the clip rectangle (screen coordinates).
func applyClip(img *image.RGBA, clip *domain.Rect) {
	if clip == nil {
		return
	}
	minX := int(math.Round(clip.X))
	minY := int(math.Round(clip.Y))
	maxX := int(math.Round(clip.X + clip.W))
	maxY := int(math.Round(clip.Y + clip.H))
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			if x < minX || x >= maxX || y < minY || y >= maxY {
				offset := y*img.Stride + x*4
				img.Pix[offset] = 0
				img.Pix[offset+1] = 0
				img.Pix[offset+2] = 0
				img.Pix[offset+3] = 0
			}
		}
	}
}

// boxBlur applies a separable box blur to RGBA. Three passes approximate a
// Gaussian; integer accumulation keeps the result identical across machines.
func boxBlur(img *image.RGBA, radius int) {
	if radius < 1 {
		return
	}
	if radius > 64 {
		radius = 64
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	tmp := image.NewRGBA(img.Rect)
	for pass := 0; pass < 3; pass++ {
		boxPass(img, tmp, w, h, radius, true)
		boxPass(tmp, img, w, h, radius, false)
	}
}

func boxPass(src, dst *image.RGBA, w, h, radius int, horizontal bool) {
	window := radius*2 + 1
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var sum [4]int
			for d := -radius; d <= radius; d++ {
				sx, sy := x, y
				if horizontal {
					sx += d
				} else {
					sy += d
				}
				if sx < 0 || sx >= w || sy < 0 || sy >= h {
					continue
				}
				offset := sy*src.Stride + sx*4
				sum[0] += int(src.Pix[offset])
				sum[1] += int(src.Pix[offset+1])
				sum[2] += int(src.Pix[offset+2])
				sum[3] += int(src.Pix[offset+3])
			}
			offset := y*dst.Stride + x*4
			dst.Pix[offset] = uint8(sum[0] / window)
			dst.Pix[offset+1] = uint8(sum[1] / window)
			dst.Pix[offset+2] = uint8(sum[2] / window)
			dst.Pix[offset+3] = uint8(sum[3] / window)
		}
	}
}
