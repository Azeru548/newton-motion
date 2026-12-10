package render

import (
	"context"
	"image"
	"os"
	"testing"
	"time"

	"newton/internal/compose"
	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/fakes"
	"newton/internal/store/blob"
)

type solidRenderer struct{ calls int }

func (r *solidRenderer) Name() string { return "solid/1" }

func (r *solidRenderer) Render(ctx context.Context, plan domain.FramePlan, assets map[string][]byte) (*image.RGBA, error) {
	r.calls++
	img := image.NewRGBA(image.Rect(0, 0, plan.Width, plan.Height))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(plan.Frame * 10)
		img.Pix[i+3] = 255
	}
	return img, nil
}

type fileEncoder struct {
	frames int
	data   string
	err    error
}

func (e *fileEncoder) Name() string { return "fake" }

func (e *fileEncoder) Encode(ctx context.Context, req ports.EncodeRequest, frames ports.FrameProducer) error {
	if e.err != nil {
		return e.err
	}
	file, err := os.Create(req.Output)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := frames(func(*image.RGBA) error { e.frames++; return nil }); err != nil {
		return err
	}
	_, err = file.WriteString(e.data)
	return err
}

func testCompiled() *compose.Compiled {
	theme := domain.DefaultTheme(16, 16)
	return &compose.Compiled{
		Width: 16, Height: 16, Rate: domain.Rate{Num: 2, Den: 1}, DurationMS: 1000,
		TotalFrames: 2, Theme: theme,
		Scenes: []compose.Scene{{
			ID: "one", Index: 0, StartMS: 0, DurationMS: 1000, StartFrame: 0, EndFrame: 2,
			Background: "bg",
			Layers: []domain.Layer{{
				ID: "box", Kind: domain.LayerShape, Box: domain.Box{X: 0.1, Y: 0.1, W: 0.5, H: 0.5},
				Opacity: 1, Shape: &domain.ShapeContent{Kind: "rect", Fill: "accent"},
			}},
		}},
	}
}

func testRequest(t *testing.T) Request {
	t.Helper()
	return Request{
		RenderID: domain.NewRenderID(), ProjectID: "prj_test",
		Storyboard: domain.Storyboard{
			ID: "stb_test", Revision: 1, ContentHash: "hash", BriefHash: "brief",
		},
		Spec: domain.RenderSpec{
			SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
			Width: 16, Height: 16, Rate: domain.Rate{Num: 2, Den: 1}, DurationMS: 1000,
			Codec: "h264", CRF: 18, Format: "mp4",
		},
		Compiled: testCompiled(), Assets: map[string][]byte{},
		Tools: domain.RenderTools{Raster: "solid/1", FFmpeg: "test"},
	}
}

func TestExecutorStoresOutputAndManifest(t *testing.T) {
	req := testRequest(t)
	blobs := blob.New(t.TempDir())
	encoder := &fileEncoder{data: "encoded bytes"}
	executor := &Executor{
		Renderer: &solidRenderer{}, Encoder: encoder, Blobs: blobs,
		Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)),
	}
	result, err := executor.Render(context.Background(), req)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if encoder.frames != 2 {
		t.Fatalf("encoded %d frames, want 2", encoder.frames)
	}
	if result.Output.Frames != 2 || result.Output.SHA256 == "" || result.Output.Bytes != int64(len("encoded bytes")) {
		t.Fatalf("output = %+v", result.Output)
	}
	if result.Manifest.FrameHashes == "" || len(result.Manifest.Scenes) != 1 {
		t.Fatalf("manifest = %+v", result.Manifest)
	}
	if result.Manifest.Scenes[0].FramesHash == "" {
		t.Fatal("scene digest is empty")
	}
	if err := CheckOutputExists(context.Background(), blobs, result.Output); err != nil {
		t.Fatalf("output blob: %v", err)
	}
}

func TestExecutorHonoursCancellation(t *testing.T) {
	req := testRequest(t)
	blobs := blob.New(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	executor := &Executor{
		Renderer: &solidRenderer{}, Encoder: &fileEncoder{data: "x"}, Blobs: blobs,
		Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)),
	}
	_, err := executor.Render(ctx, req)
	if domain.CodeOf(err) != domain.CodeCanceled {
		t.Fatalf("Render error = %v, want canceled", err)
	}
}

func TestFrameHashIsStable(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	copy(img.Pix, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	first := FrameHash(img)
	second := FrameHash(img)
	if first != second || len(first) != 64 {
		t.Fatalf("hashes = %q, %q", first, second)
	}
}
