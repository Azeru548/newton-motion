package analysis

import (
	"math"
	"sort"
	"strings"

	"newton/internal/domain"
)

// ClassifyCuts turns scdet candidates into typed boundaries (§7.2 note on stage
// 4). A single high score is a hard cut; a run of nearby low scores is a
// dissolve or fade, because a gradual change trips the detector over several
// frames instead of one.
func ClassifyCuts(candidates []domain.Cut) []domain.Cut {
	if len(candidates) == 0 {
		return nil
	}
	sorted := append([]domain.Cut(nil), candidates...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Time < sorted[j].Time })

	out := make([]domain.Cut, 0, len(sorted))
	for i := 0; i < len(sorted); {
		group := []domain.Cut{sorted[i]}
		j := i + 1
		for j < len(sorted) && sorted[j].Time-group[len(group)-1].Time <= 250 {
			group = append(group, sorted[j])
			j++
		}
		// The group's boundary is its strongest candidate.
		best := group[0]
		for _, candidate := range group[1:] {
			if candidate.Score > best.Score {
				best = candidate
			}
		}
		kind := domain.CutHard
		switch {
		case len(group) >= 2:
			kind = domain.CutDissolve
		case best.Score < 0.35:
			kind = domain.CutDissolve
		}
		best.Kind = kind
		out = append(out, best)
		i = j
	}
	return out
}

// Shots derives half-open shot ranges from classified cuts. The first shot
// starts at zero (content time), the last ends at duration; a cut at or beyond
// the duration is ignored rather than producing an empty shot.
func Shots(cuts []domain.Cut, duration domain.Millis) []domain.TimeRange {
	if duration <= 0 {
		return nil
	}
	var out []domain.TimeRange
	start := domain.Millis(0)
	for _, cut := range cuts {
		if cut.Time <= start || cut.Time >= duration {
			continue
		}
		out = append(out, domain.TimeRange{Start: start, End: cut.Time})
		start = cut.Time
	}
	if start < duration {
		out = append(out, domain.TimeRange{Start: start, End: duration})
	}
	return out
}

// FramesIn returns the motion frames whose time falls inside a shot. The
// estimator samples at a fixed rate, so the index is derived from time rather
// than assumed to line up with cuts.
func FramesIn(frames []FrameMotion, fps float64, r domain.TimeRange) []FrameMotion {
	if len(frames) == 0 || fps <= 0 {
		return nil
	}
	first := int(math.Floor(float64(r.Start) / 1000 * fps))
	last := int(math.Ceil(float64(r.End) / 1000 * fps))
	if first < 0 {
		first = 0
	}
	if last > len(frames) {
		last = len(frames)
	}
	if first >= last {
		return nil
	}
	return frames[first:last]
}

// TransitionFor maps a classified cut to the transition a shot boundary uses.
func TransitionFor(cut *domain.Cut) domain.TransitionKind {
	if cut == nil {
		return domain.TransitionNone
	}
	switch cut.Kind {
	case domain.CutDissolve:
		return domain.TransitionDissolve
	case domain.CutWhip:
		return domain.TransitionWhip
	default:
		return domain.TransitionCut
	}
}

// AudioSummary builds the per-shot audio context: loudness is measured for the
// whole reference (a per-shot volumedetect would cost one FFmpeg run per shot),
// while speech is sliced exactly by the transcript cues that overlap the shot.
func AudioSummary(r domain.TimeRange, meanDB, peakDB float64, transcript *domain.Transcript) domain.AudioPayload {
	payload := domain.AudioPayload{
		SchemaVersion: 1,
		MeanVolumeDB:  round3(meanDB),
		PeakVolumeDB:  round3(peakDB),
		Silent:        meanDB < -50,
	}
	if transcript == nil {
		return payload
	}
	var parts []string
	for _, cue := range transcript.Segments {
		cueRange := domain.TimeRange{Start: cue.Start, End: cue.End}
		if !cueRange.Overlaps(r) {
			continue
		}
		payload.Cues++
		text := strings.TrimSpace(cue.Text)
		if text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) > 0 {
		payload.HasSpeech = true
		payload.Speech = strings.Join(parts, " ")
		payload.SpeechChars = len([]rune(payload.Speech))
	}
	return payload
}

// SceneInput is everything the assembly step needs for one shot. Passing the
// already-measured payloads keeps the assembly pure: it decides text and tags,
// it never touches a pixel or a file.
type SceneInput struct {
	ReferenceID   string
	Ordinal       int
	Range         domain.TimeRange
	Composition   domain.CompositionPayload
	Palette       domain.PalettePayload
	Motion        domain.MotionPayload
	Energy        domain.EnergyPayload
	TransitionIn  domain.TransitionKind
	TransitionOut domain.TransitionKind
	Text          domain.TextOverlayPayload
	Audio         domain.AudioPayload
}

// BuildScene assembles the structured scene document. Tags are derived here so
// the index writes one canonical vocabulary rather than each caller inventing
// its own.
func BuildScene(in SceneInput) domain.SceneAnalysis {
	scene := domain.SceneAnalysis{
		SchemaVersion: 1,
		ReferenceID:   in.ReferenceID,
		Ordinal:       in.Ordinal,
		Range:         domain.SpanOf(in.Range),
		Composition:   in.Composition,
		Motion:        in.Motion,
		Energy:        in.Energy,
		TransitionIn:  in.TransitionIn,
		TransitionOut: in.TransitionOut,
		Text: domain.TextSummary{
			Present:  len(in.Text.Boxes) > 0,
			Detected: in.Text.Detected,
			Boxes:    len(in.Text.Boxes),
			Coverage: in.Text.Coverage,
		},
		Audio:      in.Audio,
		Confidence: round3(clamp01(0.4*in.Composition.Confidence + 0.6*in.Motion.Confidence)),
	}
	scene.Composition.DominantColors = nil
	for _, color := range in.Palette.Colors {
		if len(scene.Composition.DominantColors) >= 3 {
			break
		}
		scene.Composition.DominantColors = append(scene.Composition.DominantColors, color.Hex)
	}
	scene.Tags = scene.DeriveTags()
	if in.Palette.Dark {
		scene.Tags = append(scene.Tags, "palette:dark")
	}
	for _, color := range in.Palette.Colors {
		if len(scene.Tags) >= 12 {
			break
		}
		if color.Weight >= 0.2 {
			scene.Tags = append(scene.Tags, "color:"+color.Hex)
		}
	}
	return scene
}
