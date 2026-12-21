// Package render executes a compiled SceneGraph: it evaluates every frame,
// paints it, streams it to FFmpeg and stores the resulting container in the blob
// store. It is deterministic and LLM-free: the only inputs are a validated
// spec, a compiled plan and asset bytes.
package render

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"

	"newton/internal/compose"
	"newton/internal/domain"
	"newton/internal/ports"
)

// Request is one production run's immutable inputs.
type Request struct {
	RenderID   domain.RenderID
	ProjectID  domain.ProjectID
	Storyboard domain.Storyboard
	Spec       domain.RenderSpec
	Compiled   *compose.Compiled
	Assets     map[string][]byte
	Inputs     []domain.RenderAsset
	Audio      []ports.AudioInput
	Tools      domain.RenderTools
	TempRoot   string
}

// Result is the stored output plus its manifest.
type Result struct {
	Output   domain.RenderOutput
	Manifest domain.RenderManifest
}

// Executor owns the render loop. Renderer and Encoder are ports so both
// backends and a fake can be tested without FFmpeg.
type Executor struct {
	Renderer ports.Renderer
	Encoder  ports.VideoEncoder
	Blobs    ports.BlobStore
	Clock    ports.Clock
	Progress func(domain.RenderProgress)
}

// Render evaluates, paints, encodes and stores one run. A failure removes its
// temporary container; a canceled run returns CodeCanceled.
func (e *Executor) Render(ctx context.Context, req Request) (Result, error) {
	if req.Compiled == nil {
		return Result{}, domain.E(domain.CodeInternal, "render: no compiled graph")
	}
	if err := req.Spec.Validate(); err != nil {
		return Result{}, err
	}
	if req.Compiled.TotalFrames != req.Spec.TotalFrames() {
		return Result{}, domain.E(domain.CodeValidation,
			"render: compiled graph has %d frames, spec says %d",
			req.Compiled.TotalFrames, req.Spec.TotalFrames())
	}
	if e.Renderer == nil || e.Encoder == nil || e.Blobs == nil || e.Clock == nil {
		return Result{}, domain.E(domain.CodeInternal, "render: executor is missing a dependency")
	}
	if closer, ok := e.Renderer.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	if err := req.Compiled.Validate(); err != nil {
		return Result{}, err
	}
	if req.Assets == nil {
		req.Assets = map[string][]byte{}
	}

	root := req.TempRoot
	if root == "" {
		dir, err := os.MkdirTemp("", "newton-render-")
		if err != nil {
			return Result{}, domain.E(domain.CodeInternal, "create render workspace").WithCause(err)
		}
		root = dir
		defer func() { _ = os.RemoveAll(root) }()
	}
	outputPath := filepath.Join(root, req.RenderID.String()+"."+req.Spec.Format)
	defer func() { _ = os.Remove(outputPath) }()

	frameHashes := sha256.New()
	sceneHashes := make([]hash.Hash, len(req.Compiled.Scenes))
	for i := range sceneHashes {
		sceneHashes[i] = sha256.New()
	}

	producer := func(yield func(*image.RGBA) error) error {
		for i := 0; i < req.Compiled.TotalFrames; i++ {
			if err := ctx.Err(); err != nil {
				return domain.E(domain.CodeCanceled, "render canceled at frame %d", i).WithCause(err)
			}
			plan, err := req.Compiled.Evaluate(domain.Frame(i))
			if err != nil {
				return err
			}
			frame, err := e.Renderer.Render(ctx, plan, req.Assets)
			if err != nil {
				return err
			}
			if frame.Rect.Dx() != req.Spec.Width || frame.Rect.Dy() != req.Spec.Height {
				return domain.E(domain.CodeInternal,
					"render: renderer produced %v, expected %dx%d", frame.Bounds(), req.Spec.Width, req.Spec.Height)
			}
			digest := hashFrame(frame)
			frameHashes.Write(digest)
			for _, sceneID := range plan.Scenes {
				if scene, ok := req.Compiled.SceneByID(sceneID); ok {
					sceneHashes[scene.Index].Write(digest)
				}
			}
			if err := yield(frame); err != nil {
				return err
			}
			if e.Progress != nil {
				e.Progress(domain.RenderProgress{Frame: i + 1, Total: req.Compiled.TotalFrames, Stage: "frames"})
			}
		}
		return nil
	}

	if err := e.Encoder.Encode(ctx, ports.EncodeRequest{
		Spec: req.Spec, Audio: req.Audio, Output: outputPath,
	}, producer); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, domain.E(domain.CodeCanceled, "render canceled after encode").WithCause(err)
	}

	file, err := os.Open(outputPath)
	if err != nil {
		return Result{}, domain.E(domain.CodeInternal, "open encoded output").WithCause(err)
	}
	ref, putErr := e.Blobs.Put(ctx, file)
	closeErr := file.Close()
	if putErr != nil {
		return Result{}, putErr
	}
	if closeErr != nil {
		return Result{}, domain.E(domain.CodeInternal, "close encoded output").WithCause(closeErr)
	}

	output := domain.RenderOutput{
		SHA256: ref.Hex(), Bytes: ref.Size, Width: req.Spec.Width, Height: req.Spec.Height,
		Rate: req.Spec.Rate, DurationMS: req.Spec.DurationMS, Frames: req.Compiled.TotalFrames,
		Codec: req.Spec.Codec, Format: req.Spec.Format,
	}
	scenes := make([]domain.SceneDigest, 0, len(req.Compiled.Scenes))
	for _, scene := range req.Compiled.Scenes {
		scenes = append(scenes, domain.SceneDigest{
			ID: scene.ID, StartFrame: scene.StartFrame, EndFrame: scene.EndFrame,
			FramesHash: hex.EncodeToString(sceneHashes[scene.Index].Sum(nil)),
		})
	}
	manifest := domain.RenderManifest{
		SchemaVersion: 1, RenderID: req.RenderID, ProjectID: req.ProjectID,
		Storyboard: domain.StoryboardRef{
			ID: req.Storyboard.ID, Revision: req.Storyboard.Revision,
			ContentHash: req.Storyboard.ContentHash, BriefHash: req.Storyboard.BriefHash,
			DirectionID: req.Storyboard.DirectionID,
		},
		Spec: req.Spec, Assets: req.Inputs, Scenes: scenes,
		FrameHashes: hex.EncodeToString(frameHashes.Sum(nil)),
		Tools:       req.Tools, CreatedAt: domain.Millis(e.Clock.Now().UnixMilli()),
	}
	return Result{Output: output, Manifest: manifest}, nil
}

// hashFrame returns the SHA-256 of a frame's raw RGBA bytes.
func hashFrame(img *image.RGBA) []byte {
	sum := sha256.Sum256(img.Pix)
	return sum[:]
}

// FrameHash is the hex digest of one rendered frame, used by determinism tests
// and `newton render verify`.
func FrameHash(img *image.RGBA) string {
	return hex.EncodeToString(hashFrame(img))
}

// EvaluateFrames returns frame hashes without encoding. It is the cheap path a
// test or a preview uses to prove two runs agree.
func EvaluateFrames(ctx context.Context, renderer ports.Renderer, compiled *compose.Compiled,
	assets map[string][]byte, frames int) ([]string, error) {
	if renderer == nil || compiled == nil {
		return nil, domain.E(domain.CodeInternal, "evaluate frames: missing renderer or plan")
	}
	if frames <= 0 || frames > compiled.TotalFrames {
		frames = compiled.TotalFrames
	}
	hashes := make([]string, 0, frames)
	for i := 0; i < frames; i++ {
		if err := ctx.Err(); err != nil {
			return nil, domain.E(domain.CodeCanceled, "evaluate frames canceled").WithCause(err)
		}
		plan, err := compiled.Evaluate(domain.Frame(i))
		if err != nil {
			return nil, err
		}
		img, err := renderer.Render(ctx, plan, assets)
		if err != nil {
			return nil, err
		}
		hashes = append(hashes, FrameHash(img))
	}
	return hashes, nil
}

// ErrorSummary is used by a repository to store a bounded error message without
// a stack of wrapped details.
func ErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	text := strings.TrimSpace(err.Error())
	if len(text) > 2000 {
		text = text[:2000]
	}
	return text
}

// JoinErrors is re-exported for tests that need to compare wrapped failures.
func JoinErrors(errs ...error) error { return errors.Join(errs...) }

// CheckOutputExists is a small helper shared by the tests: verify the blob a
// manifest claims is actually readable.
func CheckOutputExists(ctx context.Context, blobs ports.BlobStore, output domain.RenderOutput) error {
	ref, err := domain.ParseBlobRef(output.SHA256, output.Bytes)
	if err != nil {
		return err
	}
	reader, err := blobs.Open(ctx, ref)
	if err != nil {
		return err
	}
	defer reader.Close()
	n, err := io.Copy(io.Discard, reader)
	if err != nil {
		return err
	}
	if n != output.Bytes {
		return fmt.Errorf("blob has %d bytes, expected %d", n, output.Bytes)
	}
	return nil
}
