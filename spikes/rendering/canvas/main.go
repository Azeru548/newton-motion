// Command canvas renders the shared scene with pure-Go tdewolff/canvas.
//
// This is a spike, not production code. It exists to measure typography, SVG,
// gradients, masks, alpha compositing, transforms, layer order, per-frame cost
// and determinism for the backend choice in NEWTON_ARCHITECTURE.md §19-U1.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/tdewolff/canvas"
	"github.com/tdewolff/canvas/renderers"

	"newton.local/spike/rendering/scene"
)

func main() {
	out := flag.String("out", "out/canvas", "output directory")
	frames := flag.Int("frames", scene.Frames, "number of frames")
	keepAll := flag.Bool("keep-all", true, "write every frame as PNG")
	fast := flag.Bool("fast-png", false, "use png.BestSpeed (measures encode cost share)")
	flag.Parse()

	if err := os.MkdirAll(*out, 0o755); err != nil {
		panic(err)
	}

	regBytes, boldBytes := scene.Fonts()
	reg, err := canvas.LoadFont(regBytes, 0, canvas.FontRegular)
	if err != nil {
		panic(fmt.Errorf("load regular font: %w", err))
	}
	bold, err := canvas.LoadFont(boldBytes, 0, canvas.FontBold)
	if err != nil {
		panic(fmt.Errorf("load bold font: %w", err))
	}

	fonts := map[bool]*canvas.Font{false: reg, true: bold}

	type frameResult struct {
		Frame    int     `json:"frame"`
		Ms       float64 `json:"ms"`
		RasterMs float64 `json:"raster_ms"`
		DecodeMs float64 `json:"decode_ms"`
		Hash     string  `json:"hash"`
		Bytes    int     `json:"png_bytes"`
	}
	var results []frameResult

	var total time.Duration
	start := time.Now()
	for f := 0; f < *frames; f++ {
		t0 := time.Now()
		ops := scene.Frame(float64(f) / float64(scene.FPS))
		raw, err := renderFrame(ops, fonts, *fast)
		if err != nil {
			panic(fmt.Errorf("frame %d: %w", f, err))
		}
		rasterMs := time.Since(t0)

		t1 := time.Now()
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			panic(err)
		}
		decodeMs := time.Since(t1)
		elapsed := time.Since(t0)

		h := hashImage(img)
		if *keepAll {
			path := filepath.Join(*out, fmt.Sprintf("frame_%03d.png", f))
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				panic(err)
			}
		}
		total += elapsed
		results = append(results, frameResult{f, ms(elapsed), ms(rasterMs), ms(decodeMs), h, len(raw)})
	}
	wall := time.Since(start)

	// Determinism: render the same frame a second time, in the same process,
	// from a fresh canvas. A mismatch here is an engine-level nondeterminism.
	decode := func(raw []byte) image.Image {
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			panic(err)
		}
		return img
	}
	d1, err := renderFrame(scene.Frame(45.0/float64(scene.FPS)), fonts, *fast)
	if err != nil {
		panic(err)
	}
	d2, err := renderFrame(scene.Frame(45.0/float64(scene.FPS)), fonts, *fast)
	if err != nil {
		panic(err)
	}
	h1, h2 := hashImage(decode(d1)), hashImage(decode(d2))

	var lats, rasters []float64
	for _, r := range results {
		lats = append(lats, r.Ms)
		rasters = append(rasters, r.RasterMs)
	}
	sort.Float64s(lats)
	sort.Float64s(rasters)

	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)

	summary := map[string]any{
		"backend":            "tdewolff/canvas",
		"frames":             *frames,
		"width":              scene.Width,
		"height":             scene.Height,
		"fps":                scene.FPS,
		"wall_ms":            ms64(wall),
		"mean_frame_ms":      mean(lats),
		"p50_frame_ms":       pct(lats, 0.50),
		"p95_frame_ms":       pct(lats, 0.95),
		"mean_raster_ms":     mean(rasters),
		"p50_raster_ms":      pct(rasters, 0.50),
		"p95_raster_ms":      pct(rasters, 0.95),
		"max_frame_ms":       lats[len(lats)-1],
		"determinism_same":   h1 == h2,
		"frame45_hash":       h1,
		"heap_alloc_bytes":   m.HeapAlloc,
		"heap_sys_bytes":     m.HeapSys,
		"total_alloc_bytes":  m.TotalAlloc,
		"num_gc":             m.NumGC,
		"process_working_set": workingSetBytes(),
		"frames_detail":      results,
	}
	b, _ := json.MarshalIndent(summary, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "metrics.json"), b, 0o644); err != nil {
		panic(err)
	}

	fmt.Printf("backend=canvas frames=%d wall=%.1fms mean=%.2fms p50=%.2fms p95=%.2fms raster_p95=%.2fms deterministic=%v\n",
		*frames, ms64(wall), mean(lats), pct(lats, .5), pct(lats, .95), pct(rasters, .95), h1 == h2)
	fmt.Printf("heap_alloc=%.1fMB total_alloc=%.1fMB gc=%d\n",
		float64(m.HeapAlloc)/1e6, float64(m.TotalAlloc)/1e6, m.NumGC)
}

func renderFrame(ops []scene.Op, fonts map[bool]*canvas.Font, fast bool) ([]byte, error) {
	c := canvas.New(scene.Width, scene.Height)
	ctx := canvas.NewContext(c)

	for _, op := range ops {
		drawOp(ctx, op, fonts)
	}

	// Rasterize at 1 pixel per millimetre so 1 canvas unit == 1 pixel.
	var buf bytes.Buffer
	opts := []interface{}{canvas.DPMM(1)}
	if fast {
		opts = append(opts, png.Encoder{CompressionLevel: png.BestSpeed})
	}
	if err := c.Write(&buf, renderers.PNG(opts...)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func drawOp(ctx *canvas.Context, op scene.Op, fonts map[bool]*canvas.Font) {
	// The scene is authored in screen coordinates (y down). canvas is
	// mathematical (y up), so convert every position once, here.
	yUp := func(y, h float64) float64 { return float64(scene.Height) - y - h }

	cx := op.X + op.W/2
	cyUp := float64(scene.Height) - (op.Y + op.H/2)

	ctx.Push()
	if op.Rotate != 0 {
		// canvas rotates in degrees, counter-clockwise; the scene is authored
		// clockwise-positive in screen space, so the sign flips with the y axis.
		ctx.RotateAbout(-op.Rotate, cx, cyUp)
	}
	if op.Scale != 0 && op.Scale != 1 {
		ctx.ScaleAbout(op.Scale, op.Scale, cx, cyUp)
	}

	switch op.Kind {
	case "rect":
		fill := canvas.ToOpacity(toColor(op.Fill), op.Opacity)
		p := canvas.Rectangle(op.W, op.H)
		if op.Radius > 0 {
			p = canvas.RoundedRectangle(op.W, op.H, op.Radius)
		}
		ctx.SetFillColor(fill)
		if op.Stroke != nil {
			ctx.SetStrokeColor(toColor(op.Stroke.Color))
			ctx.SetStrokeWidth(op.Stroke.Width)
		}
		ctx.DrawPath(op.X, yUp(op.Y, op.H), p)
		if op.Stroke != nil {
			ctx.FillStroke()
		} else {
			ctx.Fill()
		}

	case "circle":
		ctx.SetFillColor(canvas.ToOpacity(toColor(op.Fill), op.Opacity))
		ctx.DrawPath(op.X+op.W/2, float64(scene.Height)-(op.Y+op.H/2), canvas.Circle(op.W/2))
		ctx.Fill()

	case "gradient":
		// Empirically, canvas resolves gradient coordinates in the path's local
		// space (DrawPath translates the path), so the origin is subtracted here.
		ox, oy := op.X, float64(scene.Height)-op.Y-op.H
		if op.MaskR > 0 {
			ox, oy = op.X+op.W/2, float64(scene.Height)-(op.Y+op.H/2)
		}
		g := canvas.NewLinearGradient(
			canvas.Point{X: op.Grad.X0 - ox, Y: (float64(scene.Height) - op.Grad.Y0) - oy},
			canvas.Point{X: op.Grad.X1 - ox, Y: (float64(scene.Height) - op.Grad.Y1) - oy},
		)
		for _, s := range op.Grad.Stops {
			g.Add(s.Pos, toColor(s.Color))
		}
		ctx.SetFillGradient(g)
		if op.MaskR > 0 {
			// Filling a circle with a gradient defined in absolute coordinates is
			// exactly "gradient clipped to a circle".
			ctx.DrawPath(op.X+op.W/2, float64(scene.Height)-(op.Y+op.H/2), canvas.Circle(op.MaskR))
		} else {
			ctx.DrawPath(op.X, yUp(op.Y, op.H), canvas.Rectangle(op.W, op.H))
		}
		ctx.Fill()

	case "path":
		p, err := canvas.ParseSVGPath(op.PathD)
		if err != nil {
			return
		}
		fill := canvas.ToOpacity(toColor(op.Fill), op.Opacity)
		ctx.SetFillColor(fill)
		if op.Stroke != nil {
			ctx.SetStrokeColor(toColor(op.Stroke.Color))
			ctx.SetStrokeWidth(op.Stroke.Width)
		}
		// SVG paths are y-down; flip locally so they match the screen-space spec.
		ctx.Push()
		ctx.Translate(op.X, float64(scene.Height)-op.Y)
		ctx.Scale(1, -1)
		ctx.DrawPath(0, 0, p)
		if op.Stroke != nil {
			ctx.FillStroke()
		} else {
			ctx.Fill()
		}
		ctx.Pop()

	case "text":
		// Face takes typographic points; the scene is authored in pixels, and the
		// canvas is rasterised at 1 px/mm, so px -> pt is the only conversion.
		face := fonts[op.Bold].Face(op.FontSize*72.0/25.4, canvas.ToOpacity(toColor(op.Fill), op.Opacity))
		txt := canvas.NewTextLine(face, op.Text, canvas.Left)
		// DrawText places the text baseline at y.
		ctx.DrawText(op.X, float64(scene.Height)-op.Y, txt)
	}
	ctx.Pop()
}

func toColor(c scene.RGBA) color.RGBA {
	return canvas.RGBA(float64(c.R)/255, float64(c.G)/255, float64(c.B)/255, float64(c.A)/255)
}

func hashImage(img image.Image) string {
	b := img.Bounds()
	h := sha256.New()
	var px [4]byte
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			px = [4]byte{byte(r >> 8), byte(g >> 8), byte(bl >> 8), byte(a >> 8)}
			h.Write(px[:])
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
func ms64(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}
