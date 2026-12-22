package raster

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
	"time"

	"newton/internal/domain"
)

func testAsset(t testing.TB, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 8; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode asset: %v", err)
	}
	return buf.Bytes()
}

func testPlan() domain.FramePlan {
	return domain.FramePlan{
		SchemaVersion: domain.FramePlanSchemaVersion,
		Width:         160, Height: 90, Rate: domain.Rate{Num: 30, Den: 1}, Frame: 0,
		Ops: []domain.DrawOp{
			{Kind: domain.DrawRect, W: 160, H: 90, Fill: domain.RGBA{A: 255}, Opacity: 1},
			{Kind: domain.DrawGradient, X: 10, Y: 10, W: 80, H: 40, Opacity: 1,
				Gradient: &domain.Gradient{X0: 10, Y0: 10, X1: 90, Y1: 10, Stops: []domain.GradientStop{
					{Pos: 0, Color: domain.RGBA{R: 255, A: 255}},
					{Pos: 1, Color: domain.RGBA{B: 255, A: 255}},
				}}},
			{Kind: domain.DrawEllipse, X: 100, Y: 10, W: 30, H: 30, Fill: domain.RGBA{G: 255, A: 255}, Opacity: 1},
			{Kind: domain.DrawText, X: 12, Y: 55, W: 120, H: 30, Fill: domain.RGBA{R: 255, G: 255, B: 255, A: 255},
				Opacity: 1, Text: "Newton", FontSize: 18, Bold: true, Tracking: 1},
			{Kind: domain.DrawImage, X: 110, Y: 55, W: 24, H: 12, Opacity: 1, AssetID: "logo", Fit: "contain"},
			{Kind: domain.DrawRect, X: 0, Y: 0, W: 160, H: 90, Fill: domain.RGBA{R: 255, A: 64}, Opacity: 0.5,
				Blur: 2},
		},
	}
}

func TestCanvasRendersDeterministically(t *testing.T) {
	backend, err := NewCanvas()
	if err != nil {
		t.Fatalf("NewCanvas: %v", err)
	}
	assets := map[string][]byte{"logo": testAsset(t, color.RGBA{R: 255, G: 128, A: 255})}
	plan := testPlan()
	first, err := backend.Render(context.Background(), plan, assets)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	second, err := backend.Render(context.Background(), plan, assets)
	if err != nil {
		t.Fatalf("Render again: %v", err)
	}
	if first.Bounds().Dx() != plan.Width || first.Bounds().Dy() != plan.Height {
		t.Fatalf("bounds = %v", first.Bounds())
	}
	if !bytes.Equal(first.Pix, second.Pix) {
		t.Fatal("two renders of the same plan differ")
	}
	opaque := 0
	for i := 3; i < len(first.Pix); i += 4 {
		if first.Pix[i] == 255 {
			opaque++
		}
	}
	if opaque == 0 {
		t.Fatal("render is fully transparent")
	}
}

func TestCanvasRendersSVGImages(t *testing.T) {
	backend, err := NewCanvas()
	if err != nil {
		t.Fatalf("NewCanvas: %v", err)
	}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20" viewBox="0 0 40 20"><rect width="40" height="20" fill="#ff0000"/></svg>`)
	plan := domain.FramePlan{
		SchemaVersion: domain.FramePlanSchemaVersion, Width: 40, Height: 20,
		Rate: domain.Rate{Num: 30, Den: 1},
		Ops: []domain.DrawOp{
			{Kind: domain.DrawRect, W: 40, H: 20, Fill: domain.RGBA{A: 255}, Opacity: 1},
			{Kind: domain.DrawImage, X: 0, Y: 0, W: 40, H: 20, Opacity: 1, AssetID: "hero", Fit: "fill"},
		},
	}
	img, err := backend.Render(context.Background(), plan, map[string][]byte{"hero": svg})
	if err != nil {
		t.Fatalf("Render SVG: %v", err)
	}
	got := img.RGBAAt(20, 10)
	if got.R < 200 || got.G > 40 || got.B > 40 || got.A != 255 {
		t.Fatalf("SVG pixel = %+v, want opaque red", got)
	}
}

func TestCanvasHonoursClipAndMissingAsset(t *testing.T) {
	backend, _ := NewCanvas()
	plan := domain.FramePlan{
		SchemaVersion: domain.FramePlanSchemaVersion, Width: 40, Height: 40,
		Rate: domain.Rate{Num: 30, Den: 1},
		Ops: []domain.DrawOp{
			{Kind: domain.DrawRect, W: 40, H: 40, Fill: domain.RGBA{A: 255}, Opacity: 1},
			{Kind: domain.DrawRect, X: 20, Y: 0, W: 20, H: 40, Fill: domain.RGBA{R: 255, A: 255},
				Opacity: 1, Clip: &domain.Rect{X: 0, Y: 0, W: 20, H: 40}},
		},
	}
	img, err := backend.Render(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if got := img.RGBAAt(30, 20); got.R != 0 {
		t.Fatalf("clipped pixel = %+v, want background", got)
	}
	plan.Ops = append(plan.Ops, domain.DrawOp{Kind: domain.DrawImage, W: 10, H: 10, Opacity: 1, AssetID: "missing"})
	if _, err := backend.Render(context.Background(), plan, nil); err == nil {
		t.Fatal("missing asset did not fail")
	}
}

func TestChromeBackendWhenAvailable(t *testing.T) {
	if os.Getenv("NEWTON_TEST_CHROME") != "1" {
		t.Skip("set NEWTON_TEST_CHROME=1 to exercise the optional browser backend")
	}
	backend, err := NewChrome("")
	if err != nil {
		t.Skipf("headless Chrome unavailable: %v", err)
	}
	defer backend.Close()
	if backend.Name() == ChromeVersionPrefix+"unknown" {
		t.Skip("Chrome version could not be determined")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	plan := testPlan()
	img, err := backend.Render(ctx, plan, map[string][]byte{"logo": testAsset(t, color.RGBA{B: 255, A: 255})})
	if err != nil {
		t.Fatalf("chrome render: %v", err)
	}
	if img.Bounds().Dx() != plan.Width || img.Bounds().Dy() != plan.Height {
		t.Fatalf("bounds = %v", img.Bounds())
	}
}
