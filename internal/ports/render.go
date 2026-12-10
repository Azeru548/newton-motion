package ports

import (
	"context"
	"image"

	"newton/internal/domain"
)

// Renderer paints one resolved FramePlan. It is pure and deterministic: the
// same plan and the same asset bytes must produce the same RGBA buffer in two
// processes. A backend must fail on an unknown draw op rather than skip it.
//
// Assets are encoded image bytes keyed by the storyboard asset id. Passing them
// separately keeps FramePlan a pure value that can be hashed and logged.
type Renderer interface {
	Name() string
	Render(ctx context.Context, plan domain.FramePlan, assets map[string][]byte) (*image.RGBA, error)
}

// FrameProducer writes frames in order to the supplied callback. Returning an
// error stops production and is returned unchanged, so cancellation does not
// finish encoding a stream that is already doomed.
type FrameProducer func(yield func(*image.RGBA) error) error

// AudioInput is one already-resolved audio file to mix into the output.
type AudioInput struct {
	AssetID string
	Path    string
}

// EncodeRequest is the closed encoding request. Every field comes from a
// validated RenderSpec; no caller supplies a raw FFmpeg argument.
type EncodeRequest struct {
	Spec   domain.RenderSpec
	Audio  []AudioInput
	Output string
}

// VideoEncoder turns a frame sequence into a container. The adapter owns the
// FFmpeg argv, progress parsing and process cleanup; the executor owns frame
// production and cancellation.
type VideoEncoder interface {
	Name() string
	Encode(ctx context.Context, req EncodeRequest, frames FrameProducer) error
}
