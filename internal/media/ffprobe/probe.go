// Package ffprobe turns a source file into Newton's typed MediaInfo
// (NEWTON_ARCHITECTURE.md §7.2 stage 2). It shells out to `ffprobe`, parses the
// machine-readable JSON, and validates the result: a partially understood
// source is an error, never a half-filled MediaInfo.
//
// The adapter never invokes a shell and never interpolates a path into a
// command string: argv is a list, so a filename containing quotes or `;` is
// just a filename.
package ffprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"newton/internal/domain"
)

// DefaultTimeout bounds one probe. Probing reads headers, not frames, so a
// source that takes longer than this is broken or on a dead network share.
const DefaultTimeout = 60 * time.Second

// Prober is the ports.Prober adapter.
type Prober struct {
	bin string
}

// New returns a prober using bin (or "ffprobe" when bin is empty). It resolves
// the binary now: a missing FFprobe is a tool_missing error at construction,
// which is where a caller can offer an install hint instead of failing a job.
func New(bin string) (*Prober, error) {
	if strings.TrimSpace(bin) == "" {
		bin = "ffprobe"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, domain.E(domain.CodeToolMissing, "ffprobe was not found on PATH").
			WithDetail("%v", err).
			WithHint("install ffmpeg (it ships ffprobe) and put it on PATH; newton doctor checks this").
			WithCause(err)
	}
	return &Prober{bin: path}, nil
}

// Bin returns the resolved binary path, for logs and doctor output.
func (p *Prober) Bin() string { return p.bin }

// Probe runs ffprobe and maps the result. The context bounds the process; a
// cancellation is reported as CodeCanceled so a caller can distinguish it from
// a broken file.
func (p *Prober) Probe(ctx context.Context, path string) (domain.MediaInfo, error) {
	if err := ctx.Err(); err != nil {
		return domain.MediaInfo{}, domain.E(domain.CodeCanceled, "probe: context done").WithCause(err)
	}
	if strings.TrimSpace(path) == "" {
		return domain.MediaInfo{}, domain.E(domain.CodeValidation, "probe: no path given")
	}

	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()

	args := []string{
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_error",
		path,
	}
	cmd := exec.CommandContext(ctx, p.bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return domain.MediaInfo{}, domain.E(domain.CodeTransient, "ffprobe timed out after %s", DefaultTimeout).
				WithHint("check that the file is a readable local video")
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return domain.MediaInfo{}, domain.E(domain.CodeCanceled, "ffprobe canceled").WithCause(ctx.Err())
		}
		return domain.MediaInfo{}, domain.E(domain.CodeValidation, "ffprobe could not read the source").
			WithDetail("%s", trimStderr(stderr.Bytes())).
			WithHint("check that the file is a video and is not corrupt").
			WithCause(runErr)
	}
	return Parse(stdout.Bytes())
}

// probeStream is one FFprobe stream. Unknown fields are ignored on purpose:
// FFmpeg adds them between releases, and a strict decoder would turn a tool
// upgrade into an outage.
type probeStream struct {
	CodecType    string `json:"codec_type"`
	CodecName    string `json:"codec_name"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	RFrameRate   string `json:"r_frame_rate"`
	AvgFrameRate string `json:"avg_frame_rate"`
	Duration     string `json:"duration"`
	StartTime    string `json:"start_time"`
	Channels     int    `json:"channels"`
	SampleRate   string `json:"sample_rate"`
	Disposition  struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
	Tags struct {
		Rotate string `json:"rotate"`
	} `json:"tags"`
	SideDataList []struct {
		SideDataType string  `json:"side_data_type"`
		Rotation     float64 `json:"rotation"`
	} `json:"side_data_list"`
}

// probeOutput is the subset of ffprobe's JSON Newton reads.
type probeOutput struct {
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
		BitRate    string `json:"bit_rate"`
		StartTime  string `json:"start_time"`
	} `json:"format"`
	Streams []probeStream `json:"streams"`
	Error   *struct {
		Code   int    `json:"code"`
		String string `json:"string"`
	} `json:"error"`
}

// Parse maps ffprobe's JSON to MediaInfo. It is exported so tests can pin the
// mapping without a binary, which is what §15.1 asks for.
func Parse(raw []byte) (domain.MediaInfo, error) {
	var out probeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return domain.MediaInfo{}, domain.E(domain.CodeInternal, "ffprobe returned invalid JSON").
			WithDetail("%v", err).
			WithCause(err)
	}
	if out.Error != nil && out.Error.String != "" {
		return domain.MediaInfo{}, domain.E(domain.CodeValidation, "ffprobe: %s", out.Error.String).
			WithHint("check that the file is a video and is not corrupt")
	}

	video, audio := -1, -1
	for i, stream := range out.Streams {
		switch stream.CodecType {
		case "video":
			// Cover art is a video stream to FFprobe but not a video to
			// Newton, so an attached picture never becomes the analysis input.
			if video < 0 && stream.Disposition.AttachedPic == 0 {
				video = i
			}
		case "audio":
			if audio < 0 {
				audio = i
			}
		}
	}
	if video < 0 {
		return domain.MediaInfo{}, domain.E(domain.CodeValidation, "the source has no video stream").
			WithHint("newton ref add currently accepts video files; stills and audio arrive later")
	}
	v := out.Streams[video]
	if v.Width <= 0 || v.Height <= 0 {
		return domain.MediaInfo{}, domain.E(domain.CodeValidation,
			"the video stream reports a %dx%d size", v.Width, v.Height)
	}

	rate, variable, err := frameRate(v.RFrameRate, v.AvgFrameRate)
	if err != nil {
		return domain.MediaInfo{}, err
	}
	durationMS, err := secondsMS(firstNonEmpty(out.Format.Duration, v.Duration), "duration")
	if err != nil {
		return domain.MediaInfo{}, err
	}
	startMS, err := secondsMS(firstNonEmpty(v.StartTime, out.Format.StartTime), "start_time")
	if err != nil {
		return domain.MediaInfo{}, err
	}
	info := domain.MediaInfo{
		Duration:          durationMS,
		Rate:              rate,
		Width:             v.Width,
		Height:            v.Height,
		Rotation:          rotation(v.SideDataList, v.Tags.Rotate),
		StartTime:         startMS,
		VariableFrameRate: variable,
		VideoCodec:        v.CodecName,
		Format:            out.Format.FormatName,
	}
	if bitRate, err := strconv.ParseInt(strings.TrimSpace(out.Format.BitRate), 10, 64); err == nil {
		info.BitRate = bitRate
	}
	if duration, err := secondsMS(v.Duration, "video duration"); err == nil {
		info.VideoDuration = duration
	}
	if audio >= 0 {
		a := out.Streams[audio]
		info.AudioCodec = a.CodecName
		info.AudioChannels = a.Channels
		if rate, err := strconv.Atoi(strings.TrimSpace(a.SampleRate)); err == nil {
			info.SampleRate = rate
		}
		if duration, err := secondsMS(a.Duration, "audio duration"); err == nil {
			info.AudioDuration = duration
		}
	}
	if err := info.Validate(); err != nil {
		return domain.MediaInfo{}, err
	}
	return info, nil
}

// frameRate prefers the average rate (what a VFR source actually plays at) and
// falls back to r_frame_rate. Disagreement beyond a frame per thousand marks the
// source as variable, which is why every downstream timestamp comes from PTS
// (§7.2).
func frameRate(rRate, avgRate string) (domain.Rate, bool, error) {
	avg, avgOK := parseRational(avgRate)
	r, rOK := parseRational(rRate)
	switch {
	case avgOK:
		variable := rOK && math.Abs(float64(r.Num)/float64(r.Den)-float64(avg.Num)/float64(avg.Den)) > 0.001
		return avg, variable, nil
	case rOK:
		return r, false, nil
	}
	return domain.Rate{}, false, domain.E(domain.CodeValidation,
		"the source has no usable frame rate (r_frame_rate=%q avg_frame_rate=%q)", rRate, avgRate).
		WithHint("newton needs a constant or average frame rate to plan cuts")
}

// parseRational parses FFprobe's "num/den" rates, tolerating "0/0".
func parseRational(raw string) (domain.Rate, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return domain.Rate{}, false
	}
	numStr, denStr, found := strings.Cut(raw, "/")
	if !found {
		denStr = "1"
	}
	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return domain.Rate{}, false
	}
	den, err := strconv.ParseInt(denStr, 10, 64)
	if err != nil || den == 0 || num <= 0 {
		return domain.Rate{}, false
	}
	rate := domain.Rate{Num: num, Den: den}
	if rate.Validate() != nil {
		return domain.Rate{}, false
	}
	return rate, true
}

func secondsMS(raw, field string) (domain.Millis, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "N/A" {
		return 0, nil
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 0, domain.E(domain.CodeValidation, "ffprobe reported an unusable %s %q", field, raw)
	}
	return domain.Millis(math.Round(seconds * 1000)), nil
}

// rotation prefers the modern side-data tag and falls back to the legacy
// `rotate` metadata field. Negative and 360-degree values are normalised.
func rotation(side []struct {
	SideDataType string  `json:"side_data_type"`
	Rotation     float64 `json:"rotation"`
}, legacy string) int {
	value := 0.0
	found := false
	for _, item := range side {
		// FFmpeg spells this "Display Matrix" in most builds and
		// "displaymatrix" in others; the space is not meaningful.
		normalised := strings.ReplaceAll(strings.TrimSpace(item.SideDataType), " ", "")
		if strings.EqualFold(normalised, "displaymatrix") {
			value, found = item.Rotation, true
			break
		}
	}
	if !found {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(legacy), 64); err == nil {
			value, found = parsed, true
		}
	}
	if !found {
		return 0
	}
	deg := int(math.Round(value)) % 360
	if deg < 0 {
		deg += 360
	}
	switch deg {
	case 90, 180, 270:
		return deg
	}
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func trimStderr(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 600 {
		s = s[len(s)-600:]
	}
	return s
}
