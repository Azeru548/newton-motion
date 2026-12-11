package eval

import (
	"image"
	"image/color"
	"testing"

	"newton/internal/domain"
)

func TestRunDetectsBlankFrameAndHashMismatch(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 36))
	for y := 0; y < 36; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 20, G: 20, B: 20, A: 255})
		}
	}
	result := Run(Input{
		Graph:  domain.SceneGraph{SchemaVersion: domain.SceneGraphSchemaVersion},
		Spec:   testSpec(),
		Output: domain.RenderOutput{SHA256: "declared", Bytes: 100, Width: 64, Height: 36, Frames: 30, DurationMS: 1000},
		Frames: []Frame{{Index: 0, TimeMS: 0, Image: img}},
		Media: domain.MediaInfo{
			Width: 64, Height: 36, Rate: domain.Rate{Num: 30, Den: 1},
			Duration: 1000, VideoDuration: 1000, Format: "mp4", VideoCodec: "h264",
		},
		Thresholds:   domain.DefaultQAThresholds(domain.QAStandard),
		HashVerified: false,
	})
	if !hasFinding(result.Findings, "frame.blank") {
		t.Fatalf("blank frame not detected: %+v", result.Findings)
	}
	if !hasFinding(result.Findings, "output.hash_mismatch") {
		t.Fatalf("hash mismatch not detected: %+v", result.Findings)
	}
	if Status(result.Findings, domain.DefaultQAThresholds(domain.QAStandard)) != domain.QAFailed {
		t.Fatal("critical findings should fail the report")
	}
	if len(result.Checks) != len(domain.AllQAChecks) {
		t.Fatalf("checks = %d, want %d", len(result.Checks), len(domain.AllQAChecks))
	}
}

func TestRunDetectsClipping(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{R: 255, G: 0, B: 0, A: 255})
		}
	}
	result := Run(Input{
		Graph:  domain.SceneGraph{SchemaVersion: domain.SceneGraphSchemaVersion},
		Spec:   testSpec(),
		Output: domain.RenderOutput{SHA256: "x", Bytes: 1, Width: 40, Height: 40, Frames: 30, DurationMS: 1000},
		Frames: []Frame{{Index: 0, TimeMS: 0, Image: img, Plan: &domain.FramePlan{
			Width: 40, Height: 40,
			Ops: []domain.DrawOp{{Kind: domain.DrawText, LayerID: "title", Text: "Newton",
				X: 30, Y: 0, W: 40, H: 10, Opacity: 1, FontSize: 18}},
		}}},
		Media:      domain.MediaInfo{Width: 40, Height: 40, Rate: domain.Rate{Num: 30, Den: 1}, Duration: 1000, VideoDuration: 1000, Format: "mp4", VideoCodec: "h264"},
		Thresholds: domain.DefaultQAThresholds(domain.QAStandard),
	})
	if !hasFinding(result.Findings, "layout.clipped") {
		t.Fatalf("clipping not detected: %+v", result.Findings)
	}
}

func TestContactSheetIsDeterministic(t *testing.T) {
	frames := make([]Frame, 4)
	for i := range frames {
		img := image.NewRGBA(image.Rect(0, 0, 32, 18))
		for y := 0; y < 18; y++ {
			for x := 0; x < 32; x++ {
				img.Set(x, y, color.RGBA{R: uint8(20 + i*40), G: 30, B: 40, A: 255})
			}
		}
		frames[i] = Frame{Index: i * 10, TimeMS: domain.Millis(i * 333), Image: img}
	}
	first, err := ContactSheet(frames, 2, 32)
	if err != nil {
		t.Fatalf("ContactSheet: %v", err)
	}
	second, err := ContactSheet(frames, 2, 32)
	if err != nil {
		t.Fatalf("ContactSheet second: %v", err)
	}
	if first.Bounds() != second.Bounds() {
		t.Fatalf("bounds differ: %v vs %v", first.Bounds(), second.Bounds())
	}
	if !equalRGBA(first, second) {
		t.Fatal("contact sheet is not deterministic")
	}
}

func testSpec() domain.RenderSpec {
	return domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
		Width: 64, Height: 36, Rate: domain.Rate{Num: 30, Den: 1},
		DurationMS: 1000, Codec: "h264", CRF: 18, Format: "mp4",
	}
}

func hasFinding(findings []domain.QAFinding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func equalRGBA(a, b *image.RGBA) bool {
	if len(a.Pix) != len(b.Pix) {
		return false
	}
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			return false
		}
	}
	return true
}
