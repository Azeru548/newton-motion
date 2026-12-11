package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"

	"newton/internal/domain"
)

// ExtractJPEG writes one still at source time `at` to out.
//
// `-ss` is placed after `-i` on purpose: input seeking lands on a keyframe and
// would return a different frame than the timestamp promises. Accuracy matters
// more than the few milliseconds an accurate seek costs, because keyframes are
// what palette and composition are measured from.
func (r *Runner) ExtractJPEG(ctx context.Context, video string, at domain.Millis, width int, out string) error {
	if at < 0 {
		return domain.E(domain.CodeValidation, "frame time must be non-negative, got %s", at)
	}
	if width < 0 {
		return domain.E(domain.CodeValidation, "frame width must be non-negative, got %d", width)
	}
	seconds := strconv.FormatFloat(float64(at)/1000, 'f', 3, 64)
	args := []string{"-hide_banner", "-nostdin", "-y", "-i", video,
		"-ss", seconds, "-frames:v", "1"}
	if width > 0 {
		args = append(args, "-vf", "scale="+strconv.Itoa(width)+":-2:flags=bicubic")
	}
	args = append(args, "-q:v", "3", out)
	if _, err := r.run(ctx, "", args...); err != nil {
		return err
	}
	return requireOutput(out)
}

// ExtractPNG writes one lossless still at source time `at` to out. QA uses it
// because blank and collision checks must not treat compression artifacts as
// content.
func (r *Runner) ExtractPNG(ctx context.Context, video string, at domain.Millis, width int, out string) error {
	if at < 0 {
		return domain.E(domain.CodeValidation, "frame time must be non-negative, got %s", at)
	}
	if width < 0 {
		return domain.E(domain.CodeValidation, "frame width must be non-negative, got %d", width)
	}
	seconds := strconv.FormatFloat(float64(at)/1000, 'f', 3, 64)
	args := []string{"-hide_banner", "-nostdin", "-y", "-i", video,
		"-ss", seconds, "-frames:v", "1"}
	if width > 0 {
		args = append(args, "-vf", "scale="+strconv.Itoa(width)+":-2:flags=bicubic")
	}
	args = append(args, "-pix_fmt", "rgba", out)
	if _, err := r.run(ctx, "", args...); err != nil {
		return err
	}
	return requireOutput(out)
}

// GrayOptions describes the low-resolution grey stream motion estimation reads.
type GrayOptions struct {
	Width  int
	Height int
	FPS    float64
}

// StreamGray decodes frames to raw 8-bit grey and calls fn once per frame. It is
// the deterministic alternative to optical flow (§7.3): a 160×90 stream is a few
// hundred kilobytes per second, and the estimate is arithmetic, not a model.
//
// fn's error stops the decode and is returned unchanged, so a canceled pipeline
// does not finish decoding a long reference first.
func (r *Runner) StreamGray(ctx context.Context, video string, opt GrayOptions, fn func(frame []byte) error) error {
	if opt.Width <= 0 || opt.Height <= 0 {
		return domain.E(domain.CodeValidation, "grey stream needs a positive size, got %dx%d", opt.Width, opt.Height)
	}
	if opt.Width%2 != 0 || opt.Height%2 != 0 {
		return domain.E(domain.CodeValidation, "grey stream size must be even, got %dx%d", opt.Width, opt.Height)
	}
	if opt.FPS <= 0 || opt.FPS > 60 {
		return domain.E(domain.CodeValidation, "grey stream fps must be within (0,60], got %g", opt.FPS)
	}
	fps := strconv.FormatFloat(opt.FPS, 'f', 3, 64)
	filter := "fps=" + fps + ",scale=" + strconv.Itoa(opt.Width) + ":" + strconv.Itoa(opt.Height) +
		":flags=bilinear,format=gray"

	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return domain.E(domain.CodeCanceled, "ffmpeg grey stream: context done").WithCause(ctx.Err())
	}
	defer func() { <-r.sem }()

	cmd := exec.CommandContext(ctx, r.bin,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-i", video, "-an", "-vf", filter,
		"-f", "rawvideo", "-pix_fmt", "gray", "-")
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return domain.E(domain.CodeInternal, "open ffmpeg grey stream").WithCause(err)
	}
	if err := cmd.Start(); err != nil {
		return domain.E(domain.CodeInternal, "start ffmpeg grey stream: %v", err).WithCause(err)
	}

	frameSize := opt.Width * opt.Height
	reader := bufio.NewReaderSize(stdout, frameSize)
	frame := make([]byte, frameSize)
	var readErr error
	for {
		if _, err := io.ReadFull(reader, frame); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break // a trailing partial frame is not an error
			}
			readErr = err
			break
		}
		if err := fn(frame); err != nil {
			readErr = err
			// Kill the process so Wait does not block on a full pipe.
			_ = cmd.Process.Kill()
			break
		}
	}
	waitErr := cmd.Wait()

	if readErr != nil {
		return readErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.E(domain.CodeCanceled, "ffmpeg grey stream canceled").WithCause(ctxErr)
	}
	if waitErr != nil {
		return domain.E(domain.CodeInternal, "ffmpeg grey stream: %v", waitErr).
			WithDetail("%s", tailText(stderr.String())).
			WithCause(waitErr)
	}
	return nil
}
