// Package obs configures Newton's logging (NEWTON_ARCHITECTURE.md §14.5,
// NEWTON_PHASE_0_PLAN.md §10). It owns exactly three things: the slog handler
// setup, the context-carried correlation fields, and the secret redaction that
// makes it safe to log a request that carries a provider key.
//
// It deliberately does not import config or domain: config logs through obs,
// so the dependency would be circular, and a small Options struct is enough.
// No package is imported beyond the standard library.
package obs

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Environment variables read by the CLI when no flag overrides them.
const (
	// EnvFormat selects the handler: "json" turns the JSON handler on.
	EnvFormat = "NEWTON_LOG"
	// EnvLevel sets the minimum level.
	EnvLevel = "NEWTON_LOG_LEVEL"
)

// DefaultLevel keeps stderr readable for a CLI whose normal output is a few
// facts on stdout: informational records are noise unless asked for (§10).
const DefaultLevel = slog.LevelWarn

// Options describes the handler to build.
type Options struct {
	// Level is the minimum level. The zero value is LevelInfo, so callers
	// that want the CLI default must pass DefaultLevel explicitly.
	Level slog.Level
	// JSON selects the JSON handler (also implied by NEWTON_LOG=json).
	JSON bool
	// Writer receives records; nil means os.Stderr. stdout is data (§9.2),
	// so a logger writing to stdout would corrupt `| jq`.
	Writer io.Writer
}

// Setup builds the logger: context fields outermost, then redaction, then the
// text or JSON handler. Redaction must wrap the output handler so that attrs
// attached by WithAttrs and by the context are both scrubbed.
func Setup(opts Options) *slog.Logger {
	w := opts.Writer
	if w == nil {
		w = os.Stderr
	}
	handlerOpts := &slog.HandlerOptions{Level: opts.Level}
	var handler slog.Handler
	if opts.JSON {
		handler = slog.NewJSONHandler(w, handlerOpts)
	} else {
		handler = slog.NewTextHandler(w, handlerOpts)
	}
	return slog.New(NewContextHandler(NewRedactingHandler(handler)))
}

// ParseLevel parses a --log-level or NEWTON_LOG_LEVEL value. The empty string
// means DefaultLevel, because an unset variable should not be an error.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return DefaultLevel, nil
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q (use debug, info, warn or error)", s)
}

// JSONFromEnv reports whether NEWTON_LOG asks for JSON output.
func JSONFromEnv(getenv func(string) string) bool {
	return strings.EqualFold(strings.TrimSpace(getenv(EnvFormat)), "json")
}

// LevelFromEnv resolves the level from NEWTON_LOG_LEVEL, falling back to
// DefaultLevel when it is unset.
func LevelFromEnv(getenv func(string) string) (slog.Level, error) {
	return ParseLevel(getenv(EnvLevel))
}
