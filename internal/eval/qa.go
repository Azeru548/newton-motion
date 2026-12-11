// Package eval implements Newton's deterministic quality checks. It reads
// frames and media metadata; it never asks a model and never treats taste as a
// test result. Every finding is evidence-backed and points at a graph property
// or an output-frame timestamp.
package eval

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"sort"
	"strings"

	"newton/internal/domain"
)

// Frame is one representative decoded output frame. Plan may be nil when a
// caller only has pixels.
type Frame struct {
	Index  int
	TimeMS domain.Millis
	Image  image.Image
	Plan   *domain.FramePlan
}

// Input is the complete evidence one deterministic QA pass may read.
type Input struct {
	Graph        domain.SceneGraph
	Spec         domain.RenderSpec
	Output       domain.RenderOutput
	Manifest     domain.RenderManifest
	Media        domain.MediaInfo
	Frames       []Frame
	Thresholds   domain.QAThresholds
	HashVerified bool
}

// Result is the evaluator's pure output.
type Result struct {
	Checks   []domain.QACheckResult
	Findings []domain.QAFinding
}

// Run executes every check in fixed order.
func Run(in Input) Result {
	if err := in.Thresholds.Validate(); err != nil {
		in.Thresholds = domain.DefaultQAThresholds(domain.QAStandard)
	}
	var result Result
	run := func(check domain.QACheck, fn func() []domain.QAFinding) {
		findings := fn()
		status := domain.QACheckPassed
		message := ""
		if len(findings) > 0 {
			status = domain.QACheckFailed
			message = fmt.Sprintf("%d finding(s)", len(findings))
		}
		result.Checks = append(result.Checks, domain.QACheckResult{
			Check: check, Status: status, Findings: len(findings), Message: message,
		})
		result.Findings = append(result.Findings, findings...)
	}
	run(domain.CheckBlankFrames, func() []domain.QAFinding { return checkBlank(in) })
	run(domain.CheckClipping, func() []domain.QAFinding { return checkClipping(in) })
	run(domain.CheckOverflow, func() []domain.QAFinding { return checkOverflow(in) })
	run(domain.CheckMissingAssets, func() []domain.QAFinding { return checkMissingAssets(in) })
	run(domain.CheckTextCollisions, func() []domain.QAFinding { return checkCollisions(in) })
	run(domain.CheckAbruptTransition, func() []domain.QAFinding { return checkTransitions(in) })
	run(domain.CheckFrozenMotion, func() []domain.QAFinding { return checkFrozen(in) })
	run(domain.CheckTimeline, func() []domain.QAFinding { return checkTimeline(in) })
	run(domain.CheckResolution, func() []domain.QAFinding { return checkResolution(in) })
	run(domain.CheckFrameRate, func() []domain.QAFinding { return checkFrameRate(in) })
	run(domain.CheckDuration, func() []domain.QAFinding { return checkDuration(in) })
	run(domain.CheckAudioSync, func() []domain.QAFinding { return checkAudio(in) })
	run(domain.CheckEncoding, func() []domain.QAFinding { return checkEncoding(in) })
	run(domain.CheckOutputHash, func() []domain.QAFinding { return checkHash(in) })
	return result
}

// Status decides pass/fail from findings and the configured fail threshold.
func Status(findings []domain.QAFinding, thresholds domain.QAThresholds) domain.QAStatus {
	for _, finding := range findings {
		if thresholds.SeverityFails(finding.Severity) {
			return domain.QAFailed
		}
	}
	return domain.QAPassed
}

func checkHash(in Input) []domain.QAFinding {
	if in.HashVerified {
		return nil
	}
	return []domain.QAFinding{{
		Code: "output.hash_mismatch", Check: domain.CheckOutputHash, Severity: domain.QACritical,
		Message:  "the stored render bytes do not match the render manifest digest",
		Evidence: map[string]any{"render_hash": in.Output.SHA256},
	}}
}

func checkEncoding(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	base := map[string]any{"format": in.Media.Format, "video_codec": in.Media.VideoCodec}
	if in.Output.Bytes <= 0 {
		out = append(out, domain.QAFinding{
			Code: "encoding.empty_output", Check: domain.CheckEncoding, Severity: domain.QACritical,
			Message: "the encoded output has no bytes", Evidence: base,
		})
	}
	expectedCodec := map[string]string{"h264": "h264", "hevc": "hevc", "vp9": "vp9"}[in.Spec.Codec]
	if expectedCodec != "" && !strings.EqualFold(in.Media.VideoCodec, expectedCodec) {
		base["expected_codec"] = expectedCodec
		out = append(out, domain.QAFinding{
			Code: "encoding.codec_mismatch", Check: domain.CheckEncoding, Severity: domain.QAError,
			Message:  fmt.Sprintf("container reports video codec %q, expected %q", in.Media.VideoCodec, expectedCodec),
			Evidence: base,
		})
	}
	if in.Media.Format != "" && !strings.Contains(strings.ToLower(in.Media.Format), strings.ToLower(in.Spec.Format)) {
		base["expected_format"] = in.Spec.Format
		out = append(out, domain.QAFinding{
			Code: "encoding.format_mismatch", Check: domain.CheckEncoding, Severity: domain.QAError,
			Message:  fmt.Sprintf("container reports %q, expected %q", in.Media.Format, in.Spec.Format),
			Evidence: base,
		})
	}
	return out
}

func checkResolution(in Input) []domain.QAFinding {
	if in.Media.Width == in.Spec.Width && in.Media.Height == in.Spec.Height &&
		in.Output.Width == in.Spec.Width && in.Output.Height == in.Spec.Height {
		return nil
	}
	return []domain.QAFinding{{
		Code: "media.resolution_mismatch", Check: domain.CheckResolution, Severity: domain.QAError,
		Message: fmt.Sprintf("decoded %dx%d (recorded %dx%d), expected %dx%d",
			in.Media.Width, in.Media.Height, in.Output.Width, in.Output.Height, in.Spec.Width, in.Spec.Height),
		Evidence: map[string]any{
			"actual_width": in.Media.Width, "actual_height": in.Media.Height,
			"expected_width": in.Spec.Width, "expected_height": in.Spec.Height,
		},
	}}
}

func checkFrameRate(in Input) []domain.QAFinding {
	if in.Media.Rate.Validate() != nil {
		return []domain.QAFinding{{
			Code: "media.rate_missing", Check: domain.CheckFrameRate, Severity: domain.QAError,
			Message: "the rendered file has no usable frame rate",
		}}
	}
	actual := float64(in.Media.Rate.Num) / float64(in.Media.Rate.Den)
	want := float64(in.Spec.Rate.Num) / float64(in.Spec.Rate.Den)
	drift := math.Abs(actual-want) / want
	if drift <= in.Thresholds.MaxRateDrift {
		return nil
	}
	return []domain.QAFinding{{
		Code: "media.frame_rate_drift", Check: domain.CheckFrameRate, Severity: domain.QAError,
		Message:  fmt.Sprintf("frame rate is %.6f, expected %.6f (drift %.4f%%)", actual, want, drift*100),
		Evidence: map[string]any{"actual": actual, "expected": want, "drift": drift},
	}}
}

func checkDuration(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	specMS := in.Spec.DurationMS
	maxDrift := in.Thresholds.MaxDurationDriftMS
	for _, item := range []struct {
		name  string
		value domain.Millis
	}{
		{"media", in.Media.Duration},
		{"output", in.Output.DurationMS},
	} {
		drift := absMillis(item.value - specMS)
		if int64(drift) > maxDrift {
			out = append(out, domain.QAFinding{
				Code: "media.duration_mismatch", Check: domain.CheckDuration, Severity: domain.QAError,
				TimeMS:   item.value,
				Message:  fmt.Sprintf("%s duration is %s, expected %s", item.name, item.value, specMS),
				Evidence: map[string]any{"source": item.name, "actual_ms": item.value, "expected_ms": specMS, "drift_ms": drift},
			})
		}
	}
	return out
}

func checkAudio(in Input) []domain.QAFinding {
	if len(in.Spec.AudioAssets) == 0 {
		return nil
	}
	if !in.Media.HasAudio() {
		return []domain.QAFinding{{
			Code: "audio.missing_stream", Check: domain.CheckAudioSync, Severity: domain.QAError,
			Message:  "the spec declares audio assets but the output has no audio stream",
			Evidence: map[string]any{"audio_assets": in.Spec.AudioAssets},
		}}
	}
	var out []domain.QAFinding
	if in.Media.AudioDuration > 0 && in.Media.VideoDuration > 0 {
		drift := absMillis(in.Media.AudioDuration - in.Media.VideoDuration)
		if int64(drift) > in.Thresholds.MaxAudioDriftMS {
			out = append(out, domain.QAFinding{
				Code: "audio.duration_drift", Check: domain.CheckAudioSync, Severity: domain.QAWarning,
				TimeMS: in.Media.AudioDuration,
				Message: fmt.Sprintf("audio is %s and video is %s; drift %s exceeds %d ms",
					in.Media.AudioDuration, in.Media.VideoDuration, drift, in.Thresholds.MaxAudioDriftMS),
				Evidence: map[string]any{
					"audio_ms": in.Media.AudioDuration, "video_ms": in.Media.VideoDuration,
					"drift_ms": drift, "max_ms": in.Thresholds.MaxAudioDriftMS,
				},
			})
		}
	}
	return out
}

func checkTimeline(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	total := in.Graph.TotalDuration()
	if drift := absMillis(total - in.Spec.DurationMS); drift > domain.FrameTolerance(in.Spec.Rate) {
		out = append(out, domain.QAFinding{
			Code: "timeline.duration_mismatch", Check: domain.CheckTimeline, Severity: domain.QAError,
			Message:  fmt.Sprintf("graph duration %s does not match spec %s", total, in.Spec.DurationMS),
			Evidence: map[string]any{"graph_ms": total, "spec_ms": in.Spec.DurationMS, "drift_ms": drift},
		})
	}
	if in.Output.Frames != in.Spec.TotalFrames() {
		out = append(out, domain.QAFinding{
			Code: "timeline.frame_count_mismatch", Check: domain.CheckTimeline, Severity: domain.QAError,
			Message:  fmt.Sprintf("output records %d frames, spec requires %d", in.Output.Frames, in.Spec.TotalFrames()),
			Evidence: map[string]any{"actual": in.Output.Frames, "expected": in.Spec.TotalFrames()},
		})
	}
	if len(in.Manifest.Scenes) != len(in.Graph.Scenes) {
		out = append(out, domain.QAFinding{
			Code: "timeline.scene_count_mismatch", Check: domain.CheckTimeline, Severity: domain.QAError,
			Message:  fmt.Sprintf("manifest has %d scene ranges, graph has %d", len(in.Manifest.Scenes), len(in.Graph.Scenes)),
			Evidence: map[string]any{"manifest": len(in.Manifest.Scenes), "graph": len(in.Graph.Scenes)},
		})
	}
	next := 0
	for i, digest := range in.Manifest.Scenes {
		if digest.StartFrame != next {
			out = append(out, domain.QAFinding{
				Code: "timeline.scene_gap", Check: domain.CheckTimeline, Severity: domain.QAError,
				Frame:    digest.StartFrame,
				Message:  fmt.Sprintf("scene %s starts at frame %d, expected %d", digest.ID, digest.StartFrame, next),
				Evidence: map[string]any{"scene": digest.ID, "start": digest.StartFrame, "expected": next},
			})
		}
		if digest.EndFrame <= digest.StartFrame {
			out = append(out, domain.QAFinding{
				Code: "timeline.empty_scene", Check: domain.CheckTimeline, Severity: domain.QAError,
				Frame: digest.StartFrame, SceneID: digest.ID,
				Message: fmt.Sprintf("scene %s has no frames", digest.ID),
			})
		}
		if i < len(in.Graph.Scenes) && digest.ID != in.Graph.Scenes[i].ID {
			out = append(out, domain.QAFinding{
				Code: "timeline.scene_order", Check: domain.CheckTimeline, Severity: domain.QAError,
				Frame: digest.StartFrame, SceneID: digest.ID,
				Message: fmt.Sprintf("manifest scene %q is at position %d, graph has %q", digest.ID, i, in.Graph.Scenes[i].ID),
			})
		}
		next = digest.EndFrame
	}
	if len(in.Manifest.Scenes) > 0 && next != in.Spec.TotalFrames() {
		out = append(out, domain.QAFinding{
			Code: "timeline.scene_coverage", Check: domain.CheckTimeline, Severity: domain.QAError,
			Message:  fmt.Sprintf("scene ranges end at frame %d, expected %d", next, in.Spec.TotalFrames()),
			Evidence: map[string]any{"end_frame": next, "expected": in.Spec.TotalFrames()},
		})
	}
	sceneIndex := map[string]int{}
	for i, scene := range in.Graph.Scenes {
		sceneIndex[scene.ID] = i
	}
	for _, transition := range in.Graph.Transitions {
		from, okFrom := sceneIndex[transition.FromSceneID]
		to, okTo := sceneIndex[transition.ToSceneID]
		if !okFrom || !okTo || to != from+1 {
			out = append(out, domain.QAFinding{
				Code: "timeline.transition_not_adjacent", Check: domain.CheckTimeline, Severity: domain.QAError,
				SceneID: transition.ToSceneID,
				Message: fmt.Sprintf("transition %s -> %s does not join adjacent scenes", transition.FromSceneID, transition.ToSceneID),
			})
			continue
		}
		if transition.DurationMS > in.Graph.Scenes[to].DurationMS {
			out = append(out, domain.QAFinding{
				Code: "timeline.transition_overrun", Check: domain.CheckTimeline, Severity: domain.QAError,
				SceneID: transition.ToSceneID,
				Message: fmt.Sprintf("transition lasts %d ms, scene %s is %d ms",
					transition.DurationMS, transition.ToSceneID, in.Graph.Scenes[to].DurationMS),
			})
		}
	}
	return out
}

func checkTransitions(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	min := in.Thresholds.AbruptTransitionMS
	for _, transition := range in.Graph.Transitions {
		if transition.Kind == "cut" || transition.Kind == "match_cut" || transition.DurationMS >= min {
			continue
		}
		out = append(out, domain.QAFinding{
			Code: "transition.too_abrupt", Check: domain.CheckAbruptTransition, Severity: domain.QAWarning,
			SceneID: transition.ToSceneID,
			Message: fmt.Sprintf("%s transition from %s lasts %d ms, below %d ms",
				transition.Kind, transition.FromSceneID, transition.DurationMS, min),
			Evidence: map[string]any{"kind": transition.Kind, "duration_ms": transition.DurationMS, "minimum_ms": min},
			Suggestion: &domain.PatchOperation{
				Op: domain.PatchSetTransition, SceneID: transition.ToSceneID,
				Transition: &domain.PatchTransition{Kind: transition.Kind, DurationMS: int64Ptr(maxInt64(transition.DurationMS, min))},
			},
		})
	}
	return out
}

func checkBlank(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	for _, frame := range in.Frames {
		mean, variance := imageStats(frame.Image)
		if variance <= in.Thresholds.BlankVarianceMax {
			out = append(out, domain.QAFinding{
				Code: "frame.blank", Check: domain.CheckBlankFrames, Severity: domain.QAError,
				Frame: frame.Index, TimeMS: frame.TimeMS, SceneID: sceneAtFrame(in.Graph, frame.TimeMS),
				Message:  fmt.Sprintf("frame %d at %s is visually uniform", frame.Index, frame.TimeMS),
				Evidence: map[string]any{"mean_luma": mean, "variance": variance, "max_variance": in.Thresholds.BlankVarianceMax},
			})
		}
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func checkClipping(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	seen := map[string]bool{}
	for _, frame := range in.Frames {
		if frame.Plan == nil {
			continue
		}
		for _, op := range frame.Plan.Ops {
			if op.Clip != nil || op.Opacity <= 0 || (op.Kind != domain.DrawText && op.Kind != domain.DrawImage) {
				continue
			}
			key := op.LayerID + "|" + string(op.Kind)
			if seen[key] {
				continue
			}
			ratio := clippedRatio(op.X, op.Y, op.W, op.H, float64(frame.Plan.Width), float64(frame.Plan.Height))
			if ratio <= in.Thresholds.ClippingRatioMax {
				continue
			}
			seen[key] = true
			out = append(out, domain.QAFinding{
				Code: "layout.clipped", Check: domain.CheckClipping, Severity: domain.QAWarning,
				LayerID: op.LayerID, Frame: frame.Index, TimeMS: frame.TimeMS,
				SceneID: sceneAtFrame(in.Graph, frame.TimeMS),
				Message: fmt.Sprintf("layer %s has %.0f%% outside the frame", op.LayerID, ratio*100),
				Evidence: map[string]any{
					"x": op.X, "y": op.Y, "w": op.W, "h": op.H, "clipped_ratio": ratio,
					"max_ratio": in.Thresholds.ClippingRatioMax,
				},
			})
		}
	}
	return out
}

func checkOverflow(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	seen := map[string]bool{}
	for _, frame := range in.Frames {
		if frame.Plan == nil {
			continue
		}
		for _, op := range frame.Plan.Ops {
			if op.Kind != domain.DrawText {
				continue
			}
			key := op.LayerID + "|" + op.Text
			if seen[key] {
				continue
			}
			estimated := estimateTextWidth(op)
			limit := op.W
			if limit <= 0 {
				limit = float64(frame.Plan.Width) - op.X
			}
			if limit <= 0 {
				continue
			}
			overflow := (estimated - limit) / limit
			if overflow <= in.Thresholds.TextOverflowRatioMax {
				continue
			}
			seen[key] = true
			out = append(out, domain.QAFinding{
				Code: "text.overflow", Check: domain.CheckOverflow, Severity: domain.QAError,
				LayerID: op.LayerID, Frame: frame.Index, TimeMS: frame.TimeMS,
				SceneID: sceneAtFrame(in.Graph, frame.TimeMS),
				Message: fmt.Sprintf("text layer %s needs about %.0f px but its box is %.0f px", op.LayerID, estimated, limit),
				Evidence: map[string]any{
					"estimated_width": estimated, "box_width": limit, "overflow_ratio": overflow,
					"max_ratio": in.Thresholds.TextOverflowRatioMax, "text": op.Text,
				},
				Suggestion: &domain.PatchOperation{
					Op: domain.PatchTextStyle, SceneID: sceneAtFrame(in.Graph, frame.TimeMS), LayerID: op.LayerID,
					Text: &domain.PatchText{Size: float64Ptr(math.Max(1, math.Floor(op.FontSize*limit/estimated)))},
				},
			})
		}
	}
	return out
}

func checkMissingAssets(in Input) []domain.QAFinding {
	declared := map[string]bool{}
	for _, asset := range in.Graph.Assets {
		declared[asset.ID] = true
	}
	rendered := map[string]bool{}
	for _, asset := range in.Manifest.Assets {
		rendered[asset.ID] = true
	}
	var out []domain.QAFinding
	seen := map[string]bool{}
	for _, scene := range in.Graph.Scenes {
		for _, layer := range scene.Layers {
			if layer.Kind != domain.LayerImage || seen[layer.AssetID] {
				continue
			}
			seen[layer.AssetID] = true
			if !declared[layer.AssetID] {
				out = append(out, domain.QAFinding{
					Code: "asset.not_declared", Check: domain.CheckMissingAssets, Severity: domain.QAError,
					SceneID: scene.ID, LayerID: layer.ID,
					Message:  fmt.Sprintf("image layer %s references undeclared asset %q", layer.ID, layer.AssetID),
					Evidence: map[string]any{"asset_id": layer.AssetID},
				})
			}
			if !rendered[layer.AssetID] {
				out = append(out, domain.QAFinding{
					Code: "asset.not_rendered", Check: domain.CheckMissingAssets, Severity: domain.QAError,
					SceneID: scene.ID, LayerID: layer.ID,
					Message:  fmt.Sprintf("asset %q is missing from the render manifest", layer.AssetID),
					Evidence: map[string]any{"asset_id": layer.AssetID},
				})
			}
		}
	}
	return out
}

func checkCollisions(in Input) []domain.QAFinding {
	var out []domain.QAFinding
	for _, scene := range in.Graph.Scenes {
		var texts []domain.Layer
		for _, layer := range scene.Layers {
			if layer.Kind == domain.LayerText && layer.Opacity > 0 {
				texts = append(texts, layer)
			}
		}
		for i := 0; i < len(texts); i++ {
			for j := i + 1; j < len(texts); j++ {
				overlap := overlapRatio(texts[i].Box, texts[j].Box)
				if overlap <= in.Thresholds.TextCollisionRatio {
					continue
				}
				out = append(out, domain.QAFinding{
					Code: "text.collision", Check: domain.CheckTextCollisions, Severity: domain.QAWarning,
					SceneID: scene.ID, LayerID: texts[i].ID,
					Message: fmt.Sprintf("text layers %s and %s overlap by %.0f%%", texts[i].ID, texts[j].ID, overlap*100),
					Evidence: map[string]any{
						"other_layer_id": texts[j].ID, "overlap_ratio": overlap,
						"max_ratio": in.Thresholds.TextCollisionRatio,
					},
				})
			}
		}
	}
	return out
}

func checkFrozen(in Input) []domain.QAFinding {
	if len(in.Frames) < 2 {
		return nil
	}
	frames := append([]Frame(nil), in.Frames...)
	sort.Slice(frames, func(i, j int) bool { return frames[i].TimeMS < frames[j].TimeMS })
	var out []domain.QAFinding
	for i := 1; i < len(frames); i++ {
		start, end := frames[i-1], frames[i]
		interval := end.TimeMS - start.TimeMS
		if interval < domain.Millis(in.Thresholds.FrozenMinIntervalMS) {
			continue
		}
		if !motionExpectedBetween(in.Graph, start.TimeMS, end.TimeMS) {
			continue
		}
		difference := imageDifference(start.Image, end.Image)
		if difference > in.Thresholds.FrozenDifferenceMax {
			continue
		}
		out = append(out, domain.QAFinding{
			Code: "motion.frozen", Check: domain.CheckFrozenMotion, Severity: domain.QAWarning,
			Frame: end.Index, TimeMS: start.TimeMS, SceneID: sceneAtFrame(in.Graph, start.TimeMS),
			Message: fmt.Sprintf("frames %d-%d are nearly identical while motion is scheduled", start.Index, end.Index),
			Evidence: map[string]any{
				"start_ms": start.TimeMS, "end_ms": end.TimeMS, "difference": difference,
				"max_difference": in.Thresholds.FrozenDifferenceMax, "interval_ms": interval,
			},
		})
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func sceneAtFrame(graph domain.SceneGraph, at domain.Millis) string {
	if len(graph.Scenes) == 0 {
		return ""
	}
	var cursor domain.Millis
	for _, scene := range graph.Scenes {
		next := cursor + domain.Millis(scene.DurationMS)
		if at < next || next == cursor {
			return scene.ID
		}
		cursor = next
	}
	return graph.Scenes[len(graph.Scenes)-1].ID
}

func motionExpectedBetween(graph domain.SceneGraph, start, end domain.Millis) bool {
	var cursor domain.Millis
	for _, scene := range graph.Scenes {
		sceneStart := cursor
		sceneEnd := cursor + domain.Millis(scene.DurationMS)
		cursor = sceneEnd
		if end <= sceneStart || start >= sceneEnd {
			continue
		}
		for _, motion := range scene.Motion {
			motionStart := sceneStart + domain.Millis(motion.StartMS)
			motionEnd := sceneStart + domain.Millis(motion.EndMS)
			if motionEnd <= start || motionStart >= end {
				continue
			}
			switch motion.Primitive {
			case "hold", "group", "stagger", "sync_to_beat":
				continue
			}
			return true
		}
	}
	return false
}

func imageStats(img image.Image) (mean, variance float64) {
	if img == nil {
		return 0, 0
	}
	b := img.Bounds()
	step := sampleStep(b.Dx(), b.Dy())
	var sum, sumSquares float64
	var count float64
	for y := b.Min.Y; y < b.Max.Y; y += step {
		for x := b.Min.X; x < b.Max.X; x += step {
			luma := colorLuma(img.At(x, y))
			sum += luma
			sumSquares += luma * luma
			count++
		}
	}
	if count == 0 {
		return 0, 0
	}
	mean = sum / count
	variance = math.Max(0, sumSquares/count-mean*mean)
	return mean, variance
}

func imageDifference(a, b image.Image) float64 {
	if a == nil || b == nil {
		return 1
	}
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		return 1
	}
	step := sampleStep(ab.Dx(), ab.Dy())
	var sum float64
	var count float64
	for y := 0; y < ab.Dy(); y += step {
		for x := 0; x < ab.Dx(); x += step {
			ca := color.NRGBAModel.Convert(a.At(ab.Min.X+x, ab.Min.Y+y)).(color.NRGBA)
			cb := color.NRGBAModel.Convert(b.At(bb.Min.X+x, bb.Min.Y+y)).(color.NRGBA)
			sum += (math.Abs(float64(ca.R)-float64(cb.R)) +
				math.Abs(float64(ca.G)-float64(cb.G)) +
				math.Abs(float64(ca.B)-float64(cb.B))) / (3 * 255)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / count
}

func colorLuma(c color.Color) float64 {
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	return (0.2126*float64(n.R) + 0.7152*float64(n.G) + 0.0722*float64(n.B)) / 255
}

func sampleStep(width, height int) int {
	pixels := width * height
	if pixels <= 50000 {
		return 1
	}
	return int(math.Ceil(math.Sqrt(float64(pixels) / 50000)))
}

func clippedRatio(x, y, w, h, frameW, frameH float64) float64 {
	if w <= 0 || h <= 0 {
		return 0
	}
	visibleW := math.Max(0, math.Min(x+w, frameW)-math.Max(x, 0))
	visibleH := math.Max(0, math.Min(y+h, frameH)-math.Max(y, 0))
	return 1 - (visibleW*visibleH)/(w*h)
}

func estimateTextWidth(op domain.DrawOp) float64 {
	lines := strings.Split(op.Text, "\n")
	longest := 0
	for _, line := range lines {
		if n := len([]rune(line)); n > longest {
			longest = n
		}
	}
	if longest == 0 {
		return 0
	}
	width := float64(longest) * op.FontSize * 0.62
	if op.Tracking != 0 && longest > 1 {
		width += float64(longest-1) * op.Tracking
	}
	return width
}

func overlapRatio(a, b domain.Box) float64 {
	w := math.Min(a.X+a.W, b.X+b.W) - math.Max(a.X, b.X)
	h := math.Min(a.Y+a.H, b.Y+b.H) - math.Max(a.Y, b.Y)
	if w <= 0 || h <= 0 {
		return 0
	}
	smaller := math.Min(a.W*a.H, b.W*b.H)
	if smaller <= 0 {
		return 0
	}
	return w * h / smaller
}

func absMillis(v domain.Millis) domain.Millis {
	if v < 0 {
		return -v
	}
	return v
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

// ContactSheet tiles representative frames in row-major order. It is pure and
// deterministic; captions are intentionally absent because drawing text would
// add a font dependency to the evaluator.
func ContactSheet(frames []Frame, columns, thumbWidth int) (*image.RGBA, error) {
	if len(frames) == 0 {
		return nil, errors.New("contact sheet needs at least one frame")
	}
	if columns <= 0 || columns > 12 {
		return nil, errors.New("contact sheet columns must be within 1-12")
	}
	if thumbWidth < 16 || thumbWidth > 2048 {
		return nil, errors.New("contact sheet thumbnail width must be within 16-2048")
	}
	first := frames[0].Image.Bounds()
	if first.Dx() <= 0 || first.Dy() <= 0 {
		return nil, errors.New("contact sheet frame has no pixels")
	}
	thumbHeight := int(math.Round(float64(thumbWidth) * float64(first.Dy()) / float64(first.Dx())))
	if thumbHeight < 1 {
		thumbHeight = 1
	}
	const gap = 8
	rows := (len(frames) + columns - 1) / columns
	width := gap + columns*(thumbWidth+gap)
	height := gap + rows*(thumbHeight+gap)
	sheet := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 24, G: 24, B: 28, A: 255}}, image.Point{}, draw.Src)
	for i, frame := range frames {
		if frame.Image == nil {
			continue
		}
		src := frame.Image.Bounds()
		dstX := gap + (i%columns)*(thumbWidth+gap)
		dstY := gap + (i/columns)*(thumbHeight+gap)
		for y := 0; y < thumbHeight; y++ {
			sy := src.Min.Y + y*src.Dy()/thumbHeight
			for x := 0; x < thumbWidth; x++ {
				sx := src.Min.X + x*src.Dx()/thumbWidth
				sheet.Set(dstX+x, dstY+y, frame.Image.At(sx, sy))
			}
		}
	}
	return sheet, nil
}
