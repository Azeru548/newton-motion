package ffmpeg

import (
	"context"
	"math"
	"regexp"
	"strconv"

	"newton/internal/domain"
)

// ExtractWAV writes the audio stream as 16 kHz mono PCM, which is what hosted
// ASR endpoints accept and what a transcript's word timings refer to (§7.2
// stage 10). The extraction is deterministic; only the transcription is not.
func (r *Runner) ExtractWAV(ctx context.Context, video, out string) error {
	args := []string{"-hide_banner", "-nostdin", "-y", "-i", video,
		"-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "wav", out}
	if _, err := r.run(ctx, "", args...); err != nil {
		return err
	}
	return requireOutput(out)
}

// volumedetectLine matches FFmpeg's volumedetect summary lines. Parsing the
// numbers rather than the whole line keeps this independent of log prefixes
// that differ between builds.
var volumedetectLine = regexp.MustCompile(`(mean|max)_volume:\s*(-?[0-9.]+|-inf)\s*dB`)

// Loudness measures mean and peak volume with volumedetect. A silent stream
// reports -inf, which is mapped to a large negative number so downstream
// comparisons and JSON stay finite. This is the audio context that is always
// available, unlike ASR (§7.2 stage 9).
func (r *Runner) Loudness(ctx context.Context, video string) (meanDB, peakDB float64, err error) {
	args := []string{"-hide_banner", "-nostdin", "-i", video,
		"-vn", "-af", "volumedetect", "-f", "null", "-"}
	stderr, err := r.run(ctx, "", args...)
	if err != nil {
		return 0, 0, err
	}
	mean, peak := math.Inf(-1), math.Inf(-1)
	found := false
	for _, match := range volumedetectLine.FindAllStringSubmatch(stderr, -1) {
		value := parseDB(match[2])
		found = true
		switch match[1] {
		case "mean":
			mean = value
		case "max":
			peak = value
		}
	}
	if !found {
		return 0, 0, domain.E(domain.CodeInternal, "ffmpeg volumedetect produced no measurement").
			WithDetail("%s", tailText(stderr))
	}
	return finite(mean), finite(peak), nil
}

func parseDB(raw string) float64 {
	if raw == "-inf" {
		return math.Inf(-1)
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return math.Inf(-1)
	}
	return value
}

// finite clamps -inf to a value JSON can represent.
func finite(v float64) float64 {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return -100
	}
	return v
}
