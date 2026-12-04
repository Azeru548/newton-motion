// Package ffmpeg is Newton's media back end (ADR-008). It builds argv lists,
// runs FFmpeg under a concurrency limit, and validates what came back: FFmpeg is
// a tool, never a composition engine, and its human-oriented log is never the
// parseable interface when a machine-readable one exists.
//
// No function here accepts a shell string. Every argument is a list element, so
// a path containing spaces, quotes or `;` cannot become another argument.
package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"newton/internal/domain"
)

// maxConcurrent bounds simultaneous FFmpeg processes to min(NumCPU, 4): FFmpeg
// already threads internally, and oversubscribing is the most common
// self-inflicted slowdown (§7.6).
func maxConcurrent() int {
	n := runtime.NumCPU()
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	return n
}

// stderrLimit is how much of FFmpeg's log is kept for error messages. The log
// can be megabytes on a corrupt file; the useful line is at the end.
const stderrLimit = 4096

// Runner invokes the ffmpeg binary.
type Runner struct {
	bin string
	sem chan struct{}
}

// New returns a runner for bin (or "ffmpeg" when bin is empty). A missing
// binary is a typed tool_missing error here, so a command can fail with an
// install hint before touching a source.
func New(bin string) (*Runner, error) {
	if strings.TrimSpace(bin) == "" {
		bin = "ffmpeg"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, domain.E(domain.CodeToolMissing, "ffmpeg was not found on PATH").
			WithDetail("%v", err).
			WithHint("install ffmpeg >= 6.0 (with ffprobe) and put it on PATH").
			WithCause(err)
	}
	return &Runner{bin: path, sem: make(chan struct{}, maxConcurrent())}, nil
}

// Bin returns the resolved binary path.
func (r *Runner) Bin() string { return r.bin }

// run executes ffmpeg and returns its captured stderr. dir sets the working
// directory, which is how the scene-detector's metadata file avoids having to
// escape a Windows path inside a filter argument.
func (r *Runner) run(ctx context.Context, dir string, args ...string) (string, error) {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return "", domain.E(domain.CodeCanceled, "ffmpeg: context done").WithCause(ctx.Err())
	}
	defer func() { <-r.sem }()

	if err := ctx.Err(); err != nil {
		return "", domain.E(domain.CodeCanceled, "ffmpeg: context done").WithCause(err)
	}
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Dir = dir
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	tail := stderr.String()
	if runErr == nil {
		return tail, nil
	}
	return tail, r.mapError(ctx, runErr, tail, args)
}

// mapError converts a failed process into a typed error. Cancellation is not a
// failure of the source; a missing codec is a capability problem with a
// different fix than corrupt input.
func (r *Runner) mapError(ctx context.Context, runErr error, stderr string, args []string) error {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return domain.E(domain.CodeCanceled, "ffmpeg canceled").WithCause(ctx.Err())
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return domain.E(domain.CodeTransient, "ffmpeg timed out").WithCause(ctx.Err())
	}
	lower := strings.ToLower(stderr)
	for _, marker := range []string{"unknown encoder", "no such filter", "encoder not found", "unknown filter"} {
		if strings.Contains(lower, marker) {
			return domain.E(domain.CodeCapability, "this ffmpeg build lacks a required feature").
				WithDetail("%s", tailText(stderr)).
				WithHint("install a full ffmpeg build (libx264, scdet and the scale filter are required)").
				WithCause(runErr)
		}
	}
	op := "ffmpeg failed"
	if len(args) > 0 {
		op = "ffmpeg " + firstVerb(args)
	}
	return domain.E(domain.CodeInternal, "%s: %v", op, runErr).
		WithDetail("%s", tailText(stderr)).
		WithCause(runErr)
}

// firstVerb names the subcommand in the error without echoing a path.
func firstVerb(args []string) string {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") && len(arg) < 32 {
			return arg
		}
	}
	return "run"
}

func tailText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 800 {
		return s[len(s)-800:]
	}
	return s
}

// limitedBuffer keeps only the last stderrLimit bytes written to it.
type limitedBuffer struct {
	buf bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= stderrLimit {
		b.buf.Reset()
		_, _ = b.buf.Write(p[n-stderrLimit:])
		return n, nil
	}
	if b.buf.Len()+n > stderrLimit {
		data := b.buf.Bytes()
		keep := stderrLimit - n
		b.buf.Reset()
		_, _ = b.buf.Write(data[len(data)-keep:])
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// requireOutput fails when a tool reported success but wrote nothing: a zero-byte
// proxy or JPEG would silently poison every later stage.
func requireOutput(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return domain.E(domain.CodeInternal, "ffmpeg did not write %s", path).WithCause(err)
	}
	if info.Size() == 0 {
		return domain.E(domain.CodeInternal, "ffmpeg wrote an empty file %s", path)
	}
	return nil
}

// rateArg formats a rational rate for -r.
func rateArg(rate domain.Rate) string {
	return fmt.Sprintf("%d/%d", rate.Num, rate.Den)
}
