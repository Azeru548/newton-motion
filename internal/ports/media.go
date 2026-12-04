package ports

import (
	"context"
	"io"
	"time"

	"newton/internal/domain"
)

// Prober is the typed FFprobe boundary (§6). An adapter must never return a
// partially decoded MediaInfo: a source without a video stream is an error, and
// a duration of zero is suspicious rather than "empty".
type Prober interface {
	Probe(ctx context.Context, path string) (domain.MediaInfo, error)
}

// TranscribeOptions is a consumer-shaped ASR request. The model is resolved by
// configuration, not by the caller, so a stage cannot silently pick a different
// model than the one recorded in the observation's extractor version.
type TranscribeOptions struct {
	// Language is an optional ISO-639-1 hint; empty means auto-detect.
	Language string
	// Prompt biases spelling of names the reference is known to contain.
	Prompt string
	// Timeout bounds the whole HTTP exchange. Zero means the adapter default.
	Timeout time.Duration
}

// Transcriber turns audio into a timed transcript (§6, §7.2 stage 10). It is an
// optional stage: an unavailable endpoint degrades a reference, it does not fail
// ingestion. The reader must be fully consumed or closed by the adapter; the
// caller keeps ownership of closing.
type Transcriber interface {
	Transcribe(ctx context.Context, audio io.Reader, filename string, opt TranscribeOptions) (domain.Transcript, error)
	// Identity names the model and revision, which becomes the observation's
	// extractor_version so a transcript can be invalidated by a model upgrade.
	Identity() string
}
