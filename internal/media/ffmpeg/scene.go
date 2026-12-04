package ffmpeg

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"newton/internal/domain"
)

// DetectCuts runs FFmpeg's scdet filter and reads its scores from the
// machine-readable metadata file rather than from the human log (§7.2).
//
// Timestamps come from the filter's own `lavfi.scd.time`, which FFmpeg derives
// from the stream's PTS. Frame numbers are never used: on a variable-frame-rate
// source `frame * (1/fps)` is simply the wrong time, and the error grows with
// the clip length.
func (r *Runner) DetectCuts(ctx context.Context, video string, threshold int) ([]domain.Cut, error) {
	if threshold < 1 || threshold > 100 {
		return nil, domain.E(domain.CodeValidation,
			"scdet threshold %d is outside 1-100", threshold).
			WithHint("the documented useful range is 8-14")
	}
	dir, err := os.MkdirTemp("", "newton-scdet-")
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "create scdet workspace").WithCause(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	const metaName = "scdet.txt"
	filter := "scdet=threshold=" + strconv.Itoa(threshold) + ",metadata=print:file=" + metaName
	args := []string{"-hide_banner", "-nostdin", "-i", video, "-an",
		"-vf", filter, "-f", "null", "-"}
	// cmd.Dir makes metaName relative, so no path is ever embedded in the
	// filter string (a Windows drive colon would need escaping there).
	if _, err := r.run(ctx, dir, args...); err != nil {
		return nil, err
	}

	raw, err := os.ReadFile(filepath.Join(dir, metaName))
	if err != nil {
		if os.IsNotExist(err) {
			// No metadata file means no candidate reached the threshold.
			return nil, nil
		}
		return nil, domain.E(domain.CodeInternal, "read scdet metadata").WithCause(err)
	}
	return parseScdet(string(raw))
}

// parseScdet reads the `lavfi.scd.score` / `lavfi.scd.time` pairs FFmpeg
// prints, one per candidate. The format is stable and documented; a line it
// does not recognise is skipped rather than aborting the whole detection, so a
// newer FFmpeg that adds a field still works.
func parseScdet(raw string) ([]domain.Cut, error) {
	var (
		cuts  []domain.Cut
		score = -1.0
	)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "lavfi.scd.score="):
			if value, err := strconv.ParseFloat(strings.TrimPrefix(line, "lavfi.scd.score="), 64); err == nil {
				score = value
			}
		case strings.HasPrefix(line, "lavfi.scd.time="):
			value, err := strconv.ParseFloat(strings.TrimPrefix(line, "lavfi.scd.time="), 64)
			if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
				score = -1
				continue
			}
			if score < 0 {
				score = 0
			}
			cuts = append(cuts, domain.Cut{
				Time:  domain.Millis(math.Round(value * 1000)),
				Score: math.Round(score*1000) / 1000,
			})
			score = -1
		}
	}
	return normalizeCuts(cuts), nil
}

// normalizeCuts sorts, deduplicates and drops cut points that are not usable
// boundaries. Candidates closer than minCutGapMS are one transition: scdet
// reports several frames for a dissolve, and two shots 20 ms long are not two
// shots.
const minCutGapMS = 80

func normalizeCuts(cuts []domain.Cut) []domain.Cut {
	sort.SliceStable(cuts, func(i, j int) bool { return cuts[i].Time < cuts[j].Time })
	out := make([]domain.Cut, 0, len(cuts))
	for _, cut := range cuts {
		if cut.Time <= 0 {
			continue
		}
		if len(out) > 0 && cut.Time-out[len(out)-1].Time < minCutGapMS {
			if cut.Score > out[len(out)-1].Score {
				out[len(out)-1] = cut
			}
			continue
		}
		out = append(out, cut)
	}
	return out
}
