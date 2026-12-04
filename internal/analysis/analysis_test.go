package analysis

import (
	"image"
	"image/color"
	"math"
	"testing"

	"newton/internal/domain"
)

const (
	testW = 160
	testH = 90
)

// gradientFrame paints a deterministic vertical-edge pattern used to generate
// known translations.
func gradientFrame(shift int) []byte {
	frame := make([]byte, testW*testH)
	for y := 0; y < testH; y++ {
		for x := 0; x < testW; x++ {
			src := x - shift
			v := 40
			if src >= 0 && (src/8)%2 == 0 {
				v = 200
			}
			frame[y*testW+x] = byte(v)
		}
	}
	return frame
}

func TestEstimatorDetectsPanRight(t *testing.T) {
	est := NewEstimator(testW, testH)
	// Each frame's content sits 4 px to the right of the previous one.
	for i := 0; i < 8; i++ {
		if err := est.Add(gradientFrame(i * 4)); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	series := est.Series()
	if len(series) != 7 {
		t.Fatalf("series length = %d, want 7 (one per frame pair)", len(series))
	}
	if series[0].DX <= 0 {
		t.Fatalf("DX = %v, want a positive translation for content moving right", series[0].DX)
	}

	motion, energy := Summarize(series)
	if motion.Category != domain.MotionPanRight {
		t.Fatalf("category = %q, want %q (dx=%v dy=%v)", motion.Category, domain.MotionPanRight, motion.DX, motion.DY)
	}
	if motion.Confidence <= 0 || motion.Confidence > 1 {
		t.Fatalf("confidence = %v, want (0,1]", motion.Confidence)
	}
	if energy.Mean < 0 || energy.Peak < 0 || energy.P95 < 0 {
		t.Fatalf("energy = %+v, want non-negative values", energy)
	}
}

func TestEstimatorStaticFrames(t *testing.T) {
	est := NewEstimator(testW, testH)
	static := make([]byte, testW*testH)
	for i := range static {
		static[i] = 128
	}
	for i := 0; i < 5; i++ {
		if err := est.Add(static); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	motion, energy := Summarize(est.Series())
	if motion.Category != domain.MotionStatic {
		t.Fatalf("category = %q, want static", motion.Category)
	}
	if motion.DX != 0 || motion.DY != 0 {
		t.Fatalf("translation = (%v,%v), want zero", motion.DX, motion.DY)
	}
	if energy.Mean != 0 {
		t.Fatalf("energy = %v, want 0 for identical frames", energy.Mean)
	}
}

func TestEstimatorRejectsWrongFrameSize(t *testing.T) {
	est := NewEstimator(testW, testH)
	err := est.Add(make([]byte, 10))
	if err == nil {
		t.Fatal("Add accepted a short frame")
	}
	if domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("code = %q, want validation", domain.CodeOf(err))
	}
}

// testImage builds an image from a pixel function.
func testImage(w, h int, px func(x, y int) color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, px(x, y))
		}
	}
	return img
}

func TestPaletteFindsBothHalves(t *testing.T) {
	img := testImage(64, 64, func(x, _ int) color.RGBA {
		if x < 32 {
			return color.RGBA{0, 0, 0, 255}
		}
		return color.RGBA{255, 255, 255, 255}
	})
	payload, err := Palette(img, 2)
	if err != nil {
		t.Fatalf("Palette: %v", err)
	}
	if len(payload.Colors) != 2 {
		t.Fatalf("colors = %d, want 2", len(payload.Colors))
	}
	var weightSum float64
	for _, c := range payload.Colors {
		weightSum += c.Weight
	}
	if math.Abs(weightSum-1) > 0.01 {
		t.Fatalf("weights sum to %v, want 1", weightSum)
	}
	if math.Abs(payload.MeanLuminance-0.5) > 0.05 {
		t.Fatalf("mean luminance = %v, want ~0.5 for half black, half white", payload.MeanLuminance)
	}
	// A pure black/white frame is not chromatic, so no colour can be an accent.
	if payload.Accent != "#000000" && payload.Accent != "#FFFFFF" {
		t.Fatalf("accent = %q, want one of the two clusters", payload.Accent)
	}
}

func TestPaletteDarkFrame(t *testing.T) {
	img := testImage(32, 32, func(x, _ int) color.RGBA {
		return color.RGBA{byte(x % 8), 0, 0, 255}
	})
	payload, err := Palette(img, 6)
	if err != nil {
		t.Fatalf("Palette: %v", err)
	}
	if !payload.Dark {
		t.Fatalf("Dark = false, want true for a near-black frame (mean L %v)", payload.MeanLuminance)
	}
	if len(payload.Colors) == 0 {
		t.Fatal("no colours returned")
	}
}

func TestCompositionCentresASubject(t *testing.T) {
	img := testImage(64, 64, func(x, y int) color.RGBA {
		if x >= 22 && x < 42 && y >= 22 && y < 42 {
			return color.RGBA{255, 255, 255, 255}
		}
		return color.RGBA{20, 20, 20, 255}
	})
	payload, err := Composition(img)
	if err != nil {
		t.Fatalf("Composition: %v", err)
	}
	if math.Abs(payload.SubjectX-0.5) > 0.08 || math.Abs(payload.SubjectY-0.5) > 0.08 {
		t.Fatalf("subject at (%v,%v), want the centre", payload.SubjectX, payload.SubjectY)
	}
	if payload.SubjectArea <= 0.05 || payload.SubjectArea >= 0.6 {
		t.Fatalf("subject area = %v, want a mid-sized subject", payload.SubjectArea)
	}
	if payload.ShotSize == domain.ShotUnknown {
		t.Fatal("shot size was not classified")
	}
	if payload.MeanLuminance <= 0 || payload.Contrast <= 0 {
		t.Fatalf("composition = %+v, want non-zero luma and contrast", payload)
	}
}

func TestTextOverlaysDetectAStripedBlock(t *testing.T) {
	img := testImage(128, 72, func(x, y int) color.RGBA {
		// Dense high-contrast stripes in the top-left: text-like.
		if x < 60 && y < 24 && (x/2)%2 == 0 {
			return color.RGBA{255, 255, 255, 255}
		}
		return color.RGBA{0, 0, 0, 255}
	})
	payload, err := TextOverlays(img)
	if err != nil {
		t.Fatalf("TextOverlays: %v", err)
	}
	if !payload.Detected {
		t.Fatal("Detected = false, want true for a readable image")
	}
	if len(payload.Boxes) == 0 {
		t.Fatalf("boxes = 0, want at least one text block (coverage %v)", payload.Coverage)
	}
	if payload.Coverage <= 0 || payload.Coverage > 1 {
		t.Fatalf("coverage = %v, want (0,1]", payload.Coverage)
	}
}

func TestTextOverlaysFlatFrameHasNoText(t *testing.T) {
	img := testImage(64, 64, func(int, int) color.RGBA { return color.RGBA{90, 90, 90, 255} })
	payload, err := TextOverlays(img)
	if err != nil {
		t.Fatalf("TextOverlays: %v", err)
	}
	if len(payload.Boxes) != 0 {
		t.Fatalf("boxes = %d, want 0 on a flat frame", len(payload.Boxes))
	}
}

func TestClassifyCutsSeparatesHardCutFromDissolve(t *testing.T) {
	hard := ClassifyCuts([]domain.Cut{{Time: 1000, Score: 0.9}})
	if len(hard) != 1 || hard[0].Kind != domain.CutHard {
		t.Fatalf("hard cut = %+v, want one CutHard", hard)
	}
	// Three candidates inside 250 ms are one gradual transition.
	dissolve := ClassifyCuts([]domain.Cut{
		{Time: 1000, Score: 0.2},
		{Time: 1100, Score: 0.25},
		{Time: 1200, Score: 0.22},
	})
	if len(dissolve) != 1 || dissolve[0].Kind != domain.CutDissolve {
		t.Fatalf("dissolve = %+v, want one CutDissolve", dissolve)
	}
}

func TestShotsCoverTheWholeReference(t *testing.T) {
	cuts := []domain.Cut{{Time: 1000}, {Time: 2500}}
	shots := Shots(cuts, 4000)
	if len(shots) != 3 {
		t.Fatalf("shots = %d, want 3", len(shots))
	}
	if shots[0].Start != 0 || shots[0].End != 1000 {
		t.Fatalf("first shot = %v", shots[0])
	}
	if shots[2].End != 4000 {
		t.Fatalf("last shot ends at %v, want 4000", shots[2].End)
	}
	for i := 1; i < len(shots); i++ {
		if shots[i].Start != shots[i-1].End {
			t.Fatalf("shots are not contiguous: %v then %v", shots[i-1], shots[i])
		}
	}
}

func TestShotsIgnoreCutsOutsideTheReference(t *testing.T) {
	shots := Shots([]domain.Cut{{Time: 0}, {Time: 5000}}, 3000)
	if len(shots) != 1 || shots[0].End != 3000 {
		t.Fatalf("shots = %v, want one full-length shot", shots)
	}
}

func TestAudioSummarySlicesTheTranscript(t *testing.T) {
	transcript := &domain.Transcript{Model: "test", Segments: []domain.TranscriptSegment{
		{Start: 0, End: 900, Text: "first"},
		{Start: 1000, End: 1900, Text: "second"},
	}}
	first := AudioSummary(domain.TimeRange{Start: 0, End: 1000}, -20, -3, transcript)
	if !first.HasSpeech || first.Speech != "first" || first.Cues != 1 {
		t.Fatalf("first shot audio = %+v", first)
	}
	second := AudioSummary(domain.TimeRange{Start: 1000, End: 2000}, -20, -3, transcript)
	if second.Speech != "second" {
		t.Fatalf("second shot speech = %q, want %q", second.Speech, "second")
	}
	none := AudioSummary(domain.TimeRange{Start: 2000, End: 3000}, -60, -3, transcript)
	if none.HasSpeech || none.Cues != 0 {
		t.Fatalf("silent shot audio = %+v, want no speech", none)
	}
	if !none.Silent {
		t.Fatal("Silent = false, want true for a shot with no cues and quiet audio")
	}
}

func TestBuildSceneCarriesTimingAndTags(t *testing.T) {
	scene := BuildScene(SceneInput{
		ReferenceID:   "ref_test",
		Ordinal:       2,
		Range:         domain.TimeRange{Start: 500, End: 1200},
		Composition:   domain.CompositionPayload{SchemaVersion: 1, ShotSize: domain.ShotClose, Confidence: 0.8},
		Motion:        domain.MotionPayload{SchemaVersion: 1, Category: domain.MotionZoomIn, Confidence: 0.9},
		Energy:        domain.EnergyPayload{SchemaVersion: 1, Mean: 0.05},
		TransitionIn:  domain.TransitionCut,
		TransitionOut: domain.TransitionNone,
		Text:          domain.TextOverlayPayload{Detected: true},
		Audio:         domain.AudioPayload{SchemaVersion: 1, HasSpeech: true},
	})
	if scene.Range.Duration != 700 || scene.Range.Start != 500 {
		t.Fatalf("timing = %+v", scene.Range)
	}
	if len(scene.Tags) == 0 {
		t.Fatal("no tags derived")
	}
	want := map[string]bool{"motion:zoom_in": false, "size:close": false}
	for _, tag := range scene.Tags {
		if _, ok := want[tag]; ok {
			want[tag] = true
		}
	}
	for tag, seen := range want {
		if !seen {
			t.Fatalf("tags %v missing %q", scene.Tags, tag)
		}
	}
}
