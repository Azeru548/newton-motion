package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"newton/internal/domain"
	"newton/internal/ports"
)

// Encoder is the FFmpeg frame-to-container adapter. It accepts raw RGBA over a
// pipe, so a frame never has to be written to disk first.
type Encoder struct {
	runner *Runner
}

var _ ports.VideoEncoder = (*Encoder)(nil)

// NewEncoder returns an encoder over the resolved ffmpeg binary.
func NewEncoder(runner *Runner) *Encoder { return &Encoder{runner: runner} }

// Name returns the adapter identity for a manifest.
func (e *Encoder) Name() string { return "ffmpeg" }

// Encode streams frames to FFmpeg and muxes optional audio. Every argument is a
// list element from a closed mapping; no model output reaches argv.
func (e *Encoder) Encode(ctx context.Context, req ports.EncodeRequest, frames ports.FrameProducer) error {
	if err := req.Spec.Validate(); err != nil {
		return err
	}
	if req.Output == "" {
		return domain.E(domain.CodeInternal, "encode: no output path")
	}
	r := e.runner
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return domain.E(domain.CodeCanceled, "encode: context done").WithCause(ctx.Err())
	}
	defer func() { <-r.sem }()

	args, err := encodeArgs(req)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.bin, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return domain.E(domain.CodeInternal, "encode: open stdin").WithCause(err)
	}
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return domain.E(domain.CodeToolMissing, "encode: start ffmpeg: %v", err).WithCause(err)
	}

	writer := bufio.NewWriterSize(stdin, 1<<20)
	frameBytes := req.Spec.Width * req.Spec.Height * 4
	produceErr := frames(func(img *image.RGBA) error {
		if img == nil || img.Rect.Dx() != req.Spec.Width || img.Rect.Dy() != req.Spec.Height {
			return domain.E(domain.CodeInternal,
				"encode: frame is %v, expected %dx%d", img.Bounds(), req.Spec.Width, req.Spec.Height)
		}
		if len(img.Pix) < frameBytes || img.Stride != req.Spec.Width*4 {
			return domain.E(domain.CodeInternal, "encode: frame buffer has the wrong stride")
		}
		if _, err := writer.Write(img.Pix[:frameBytes]); err != nil {
			return domain.E(domain.CodeInternal, "encode: write frame: %v", err).WithCause(err)
		}
		return nil
	})
	flushErr := writer.Flush()
	_ = stdin.Close()
	waitErr := cmd.Wait()

	if errors.Is(ctx.Err(), context.Canceled) {
		return domain.E(domain.CodeCanceled, "encode canceled").WithCause(ctx.Err())
	}
	if produceErr != nil {
		return produceErr
	}
	if flushErr != nil {
		return domain.E(domain.CodeInternal, "encode: flush frames: %v", flushErr).WithCause(flushErr)
	}
	if waitErr != nil {
		return r.mapError(ctx, waitErr, stderr.String(), args)
	}
	return nil
}

func encodeArgs(req ports.EncodeRequest) ([]string, error) {
	spec := req.Spec
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	args := []string{
		"-hide_banner", "-nostdin", "-y",
		"-f", "rawvideo", "-pix_fmt", "rgba",
		"-s", strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height),
		"-r", spec.Rate.String(),
		"-i", "-",
	}
	for _, audio := range req.Audio {
		if audio.Path == "" {
			return nil, domain.E(domain.CodeValidation, "encode: audio asset %q has no path", audio.AssetID)
		}
		args = append(args, "-i", audio.Path)
	}

	codec, ok := map[string]string{"h264": "libx264", "hevc": "libx265", "vp9": "libvpx-vp9"}[spec.Codec]
	if !ok {
		return nil, domain.E(domain.CodeValidation, "encode: unsupported codec %q", spec.Codec)
	}
	args = append(args, "-map", "0:v:0", "-c:v", codec, "-pix_fmt", "yuv420p")
	if spec.Preset != "" && spec.Codec != "vp9" {
		args = append(args, "-preset", spec.Preset)
	}
	if spec.BitrateKbps > 0 {
		args = append(args, "-b:v", strconv.Itoa(spec.BitrateKbps)+"k")
	} else {
		args = append(args, "-crf", strconv.Itoa(spec.CRF))
	}
	if spec.Codec == "h264" || spec.Codec == "hevc" {
		args = append(args, "-movflags", "+faststart")
	}
	if spec.Codec == "hevc" {
		args = append(args, "-tag:v", "hvc1")
	}

	if len(req.Audio) > 0 {
		audioCodec := "aac"
		if spec.Format == "webm" {
			audioCodec = "libopus"
		}
		if len(req.Audio) == 1 {
			args = append(args, "-map", "1:a:0", "-c:a", audioCodec, "-b:a", "192k")
		} else {
			var filter strings.Builder
			var labels strings.Builder
			for i := range req.Audio {
				fmt.Fprintf(&labels, "[%d:a]", i+1)
			}
			filter.WriteString(labels.String())
			filter.WriteString("amix=inputs=" + strconv.Itoa(len(req.Audio)) + ":duration=longest[aout]")
			args = append(args, "-filter_complex", filter.String(), "-map", "[aout]",
				"-c:a", audioCodec, "-b:a", "192k")
		}
	}

	args = append(args, "-t", strconv.FormatFloat(float64(spec.DurationMS)/1000, 'f', 3, 64), req.Output)
	return args, nil
}

// Version returns the FFmpeg build string, recorded in the manifest.
func (r *Runner) Version(ctx context.Context) string {
	cmd := exec.CommandContext(ctx, r.bin, "-version")
	raw, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	line := strings.SplitN(string(raw), "\n", 2)[0]
	return strings.TrimSpace(strings.TrimPrefix(line, "ffmpeg version "))
}

// EncodeFrameCount is a small helper for error messages and tests.
func EncodeFrameCount(reader io.Reader, frameBytes int) (int, error) {
	scratch := make([]byte, frameBytes)
	count := 0
	for {
		_, err := io.ReadFull(reader, scratch)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		count++
	}
}
