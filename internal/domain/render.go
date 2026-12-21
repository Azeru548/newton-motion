package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Production is the deterministic half of Newton: an approved SceneGraph is
// compiled into a frame plan, painted by a raster backend and encoded by
// FFmpeg. Nothing in this file is executable. The types are the interchange
// between compose (which decides), raster (which paints) and render (which
// schedules), so a backend swap or a manifest can be inspected without running
// a frame.

// RenderID identifies one production run.
type RenderID string

// RenderIDPrefix prefixes every render id.
const RenderIDPrefix = "rnd_"

// NewRenderID mints a render id.
func NewRenderID() RenderID { return RenderID(newULIDID(RenderIDPrefix)) }

// ParseRenderID validates a render id.
func ParseRenderID(s string) (RenderID, error) {
	if err := parseULIDID(s, RenderIDPrefix, "render"); err != nil {
		return "", err
	}
	return RenderID(s), nil
}

// String returns the canonical textual form.
func (r RenderID) String() string { return string(r) }

// IsZero reports whether the id is unset.
func (r RenderID) IsZero() bool { return r == "" }

// RenderState is the lifecycle of a production run.
type RenderState string

// Render states, matching render.state.
const (
	RenderQueued    RenderState = "queued"
	RenderRunning   RenderState = "running"
	RenderSucceeded RenderState = "succeeded"
	RenderFailed    RenderState = "failed"
	RenderCanceled  RenderState = "canceled"
)

// Valid reports whether s is known.
func (s RenderState) Valid() bool {
	switch s {
	case RenderQueued, RenderRunning, RenderSucceeded, RenderFailed, RenderCanceled:
		return true
	}
	return false
}

// RenderMode selects the review or delivery profile.
type RenderMode string

// Render modes.
const (
	RenderFinal RenderMode = "final"
	RenderProxy RenderMode = "proxy"
)

// Valid reports whether m is known.
func (m RenderMode) Valid() bool { return m == RenderFinal || m == RenderProxy }

// RGBA is one unpremultiplied colour. It is a value type so a FramePlan is
// comparable, hashable and independent of any drawing library.
type RGBA struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
	A uint8 `json:"a"`
}

// ParseHexColor parses #RGB, #RRGGBB or #RRGGBBAA.
func ParseHexColor(s string) (RGBA, bool) {
	t := strings.TrimSpace(s)
	t = strings.TrimPrefix(t, "#")
	switch len(t) {
	case 3:
		t = string([]byte{t[0], t[0], t[1], t[1], t[2], t[2]})
	case 6:
		t += "ff"
	case 8:
	default:
		return RGBA{}, false
	}
	var out RGBA
	for i, dst := range []*uint8{&out.R, &out.G, &out.B, &out.A} {
		hi, ok1 := hexNibble(t[i*2])
		lo, ok2 := hexNibble(t[i*2+1])
		if !ok1 || !ok2 {
			return RGBA{}, false
		}
		*dst = hi<<4 | lo
	}
	return out, true
}

func hexNibble(c byte) (uint8, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// GradientStop is one stop in a linear gradient. Pos is clamped to [0,1].
type GradientStop struct {
	Pos   float64 `json:"pos"`
	Color RGBA    `json:"color"`
}

// Gradient is a linear gradient in output pixels.
type Gradient struct {
	X0    float64        `json:"x0"`
	Y0    float64        `json:"y0"`
	X1    float64        `json:"x1"`
	Y1    float64        `json:"y1"`
	Stops []GradientStop `json:"stops"`
}

// DrawOpKind is the closed set of display-list operations. A renderer that does
// not know a kind must fail, never silently skip it.
type DrawOpKind string

// Draw operations.
const (
	DrawRect     DrawOpKind = "rect"
	DrawEllipse  DrawOpKind = "ellipse"
	DrawText     DrawOpKind = "text"
	DrawImage    DrawOpKind = "image"
	DrawGradient DrawOpKind = "gradient"
	DrawLine     DrawOpKind = "line"
)

// Valid reports whether k is known.
func (k DrawOpKind) Valid() bool {
	switch k {
	case DrawRect, DrawEllipse, DrawText, DrawImage, DrawGradient, DrawLine:
		return true
	}
	return false
}

// Rect is a pixel clip rectangle. A nil clip means the frame bounds.
type Rect struct {
	X, Y, W, H float64
}

// DrawOp is one resolved draw command in output pixels. Coordinates are
// top-left origin, y down, exactly like the storyboard's normalised boxes after
// scaling. Rotation and scale are about the op's centre.
//
// The op is intentionally a flat struct rather than an interface: it is data
// that can be logged, hashed and compared, and a new backend only has to switch
// on Kind.
type DrawOp struct {
	Kind     DrawOpKind `json:"kind"`
	X        float64    `json:"x"`
	Y        float64    `json:"y"`
	W        float64    `json:"w"`
	H        float64    `json:"h"`
	Radius   float64    `json:"radius,omitempty"`
	Fill     RGBA       `json:"fill"`
	Opacity  float64    `json:"opacity"`
	Rotate   float64    `json:"rotate,omitempty"`
	Scale    float64    `json:"scale,omitempty"`
	Blur     float64    `json:"blur,omitempty"`
	Text     string     `json:"text,omitempty"`
	Font     string     `json:"font,omitempty"`
	FontSize float64    `json:"font_size,omitempty"`
	Bold     bool       `json:"bold,omitempty"`
	Tracking float64    `json:"tracking,omitempty"`
	Align    string     `json:"align,omitempty"`
	AssetID  string     `json:"asset_id,omitempty"`
	Fit      string     `json:"fit,omitempty"`
	Clip     *Rect      `json:"clip,omitempty"`
	Gradient *Gradient  `json:"gradient,omitempty"`
	LayerID  string     `json:"layer_id,omitempty"`
}

// Validate checks one op without consulting a renderer.
func (o DrawOp) Validate() error {
	var problems []error
	if !o.Kind.Valid() {
		problems = append(problems, E(CodeValidation, "draw_op.kind: unknown kind %q", o.Kind))
	}
	if o.Opacity < 0 || o.Opacity > 1 || math.IsNaN(o.Opacity) {
		problems = append(problems, E(CodeValidation, "draw_op.opacity: must be within [0,1], got %v", o.Opacity))
	}
	if o.W < 0 || o.H < 0 || math.IsNaN(o.W) || math.IsNaN(o.H) {
		problems = append(problems, E(CodeValidation, "draw_op.size: must be non-negative"))
	}
	switch o.Kind {
	case DrawText:
		if strings.TrimSpace(o.Text) == "" {
			problems = append(problems, E(CodeValidation, "draw_op.text: must not be empty"))
		}
		if o.FontSize <= 0 || math.IsNaN(o.FontSize) {
			problems = append(problems, E(CodeValidation, "draw_op.font_size: must be positive"))
		}
	case DrawImage:
		if strings.TrimSpace(o.AssetID) == "" {
			problems = append(problems, E(CodeValidation, "draw_op.asset_id: must not be empty"))
		}
	case DrawGradient:
		if o.Gradient == nil || len(o.Gradient.Stops) < 2 {
			problems = append(problems, E(CodeValidation, "draw_op.gradient: at least two stops are required"))
		} else {
			for i, stop := range o.Gradient.Stops {
				if stop.Pos < 0 || stop.Pos > 1 || math.IsNaN(stop.Pos) {
					problems = append(problems, E(CodeValidation, "draw_op.gradient.stops[%d]: position must be within [0,1]", i))
				}
			}
		}
	}
	return errors.Join(problems...)
}

// FramePlan is the complete, resolved display list for one output frame. It is
// a pure function of the compiled graph and the frame index; two evaluations of
// the same inputs must be identical.
type FramePlan struct {
	SchemaVersion int      `json:"schema_version"`
	Width         int      `json:"width"`
	Height        int      `json:"height"`
	Rate          Rate     `json:"rate"`
	Frame         Frame    `json:"frame"`
	TimeMS        Millis   `json:"time_ms"`
	Scenes        []string `json:"scenes,omitempty"`
	Ops           []DrawOp `json:"ops"`
}

// FramePlanSchemaVersion is the display-list schema.
const FramePlanSchemaVersion = 1

// Validate checks a plan before a renderer is asked to paint it.
func (p FramePlan) Validate() error {
	var problems []error
	if p.SchemaVersion != FramePlanSchemaVersion {
		problems = append(problems, E(CodeValidation, "frame_plan.schema_version: must be %d", FramePlanSchemaVersion))
	}
	if p.Width < MinDimension || p.Height < MinDimension || p.Width > MaxDimension || p.Height > MaxDimension {
		problems = append(problems, E(CodeValidation, "frame_plan.size: %dx%d is outside %d-%d",
			p.Width, p.Height, MinDimension, MaxDimension))
	}
	if p.Frame < 0 {
		problems = append(problems, E(CodeValidation, "frame_plan.frame: must be non-negative"))
	}
	for i, op := range p.Ops {
		if err := op.Validate(); err != nil {
			problems = append(problems, E(CodeValidation, "frame_plan.ops[%d]: %v", i, err))
		}
	}
	return errors.Join(problems...)
}

// RenderSpec is the deterministic recipe for one encode. Codec and container
// are names from a closed set, never raw FFmpeg arguments (ADR-009).
type RenderSpec struct {
	SchemaVersion int        `json:"schema_version"`
	Mode          RenderMode `json:"mode"`
	Width         int        `json:"width"`
	Height        int        `json:"height"`
	Rate          Rate       `json:"rate"`
	DurationMS    Millis     `json:"duration_ms"`
	Codec         string     `json:"codec"`
	CRF           int        `json:"crf"`
	Preset        string     `json:"preset,omitempty"`
	BitrateKbps   int        `json:"bitrate_kbps,omitempty"`
	Format        string     `json:"format"`
	AudioAssets   []string   `json:"audio_assets,omitempty"`
}

// RenderSpecSchemaVersion is the spec schema.
const RenderSpecSchemaVersion = 1

var codecContainers = map[string][]string{
	"h264": {"mp4", "mov"},
	"hevc": {"mp4", "mov"},
	"vp9":  {"webm"},
}

var encoderPresets = map[string]bool{
	"ultrafast": true, "superfast": true, "veryfast": true, "faster": true,
	"fast": true, "medium": true, "slow": true, "slower": true, "veryslow": true,
}

// Validate checks the encode spec.
func (s RenderSpec) Validate() error {
	var problems []error
	if s.SchemaVersion != RenderSpecSchemaVersion {
		problems = append(problems, E(CodeValidation, "render_spec.schema_version: must be %d", RenderSpecSchemaVersion))
	}
	if !s.Mode.Valid() {
		problems = append(problems, E(CodeValidation, "render_spec.mode: must be final or proxy"))
	}
	if s.Width < MinDimension || s.Width > MaxDimension || s.Height < MinDimension || s.Height > MaxDimension {
		problems = append(problems, E(CodeValidation, "render_spec.size: %dx%d is outside %d-%d",
			s.Width, s.Height, MinDimension, MaxDimension))
	}
	if s.Width%2 != 0 || s.Height%2 != 0 {
		problems = append(problems, E(CodeValidation, "render_spec.size: H.264 4:2:0 requires even dimensions"))
	}
	if err := s.Rate.Validate(); err != nil {
		problems = append(problems, err)
	}
	if s.DurationMS <= 0 {
		problems = append(problems, E(CodeValidation, "render_spec.duration_ms: must be positive"))
	}
	containers, ok := codecContainers[s.Codec]
	if !ok {
		problems = append(problems, E(CodeValidation, "render_spec.codec: must be h264, hevc or vp9"))
	} else {
		allowed := false
		for _, container := range containers {
			if container == s.Format {
				allowed = true
			}
		}
		if !allowed {
			problems = append(problems, E(CodeValidation, "render_spec.format: %q is not a container for %s", s.Format, s.Codec))
		}
	}
	if s.CRF < 0 || s.CRF > 51 {
		problems = append(problems, E(CodeValidation, "render_spec.crf: must be 0-51, got %d", s.CRF))
	}
	if s.Preset != "" && !encoderPresets[s.Preset] {
		problems = append(problems, E(CodeValidation, "render_spec.preset: unknown preset %q", s.Preset))
	}
	if s.BitrateKbps < 0 || s.BitrateKbps > 200_000 {
		problems = append(problems, E(CodeValidation, "render_spec.bitrate_kbps: must be 0-200000, got %d", s.BitrateKbps))
	}
	for i, id := range s.AudioAssets {
		if !validIdentifier(id) {
			problems = append(problems, E(CodeValidation, "render_spec.audio_assets[%d]: must be an asset id", i))
		}
	}
	return errors.Join(problems...)
}

// TotalFrames is the integer frame count for the spec. It rounds half up so the
// plan and the encoder agree on the exact stream length.
func (s RenderSpec) TotalFrames() int {
	if s.Rate.Num <= 0 || s.Rate.Den <= 0 || s.DurationMS <= 0 {
		return 0
	}
	// frames = duration_ms * num / (1000 * den)
	num := int64(s.DurationMS) * s.Rate.Num
	den := int64(1000) * s.Rate.Den
	return int((num + den/2) / den)
}

// FrameTime returns the presentation time of a frame index.
func (s RenderSpec) FrameTime(frame Frame) Millis {
	if s.Rate.Num <= 0 {
		return 0
	}
	return Millis(int64(frame) * 1000 * s.Rate.Den / s.Rate.Num)
}

// RenderAsset records one input's identity in the manifest.
type RenderAsset struct {
	ID     string    `json:"id"`
	Kind   AssetKind `json:"kind"`
	SHA256 string    `json:"sha256"`
	Bytes  int64     `json:"bytes"`
	// TaskID links an accepted orchestration artifact to the render manifest.
	TaskID TaskID `json:"task_id,omitempty"`
}

// SceneDigest records the rendered frame range and hash of one scene.
type SceneDigest struct {
	ID         string `json:"id"`
	StartFrame int    `json:"start_frame"`
	EndFrame   int    `json:"end_frame"`
	FramesHash string `json:"frames_hash"`
	SHA256     string `json:"sha256,omitempty"`
}

// RenderTools records the external identities a render depended on.
type RenderTools struct {
	FFmpeg string `json:"ffmpeg,omitempty"`
	Raster string `json:"raster"`
	Newton string `json:"newton,omitempty"`
	Chrome string `json:"chrome,omitempty"`
}

// RenderManifest is the reproducibility contract of §11.3.
type RenderManifest struct {
	SchemaVersion int           `json:"schema_version"`
	RenderID      RenderID      `json:"render_id"`
	ProjectID     ProjectID     `json:"project_id"`
	Storyboard    StoryboardRef `json:"storyboard"`
	Spec          RenderSpec    `json:"spec"`
	Assets        []RenderAsset `json:"assets,omitempty"`
	Scenes        []SceneDigest `json:"scenes,omitempty"`
	FrameHashes   string        `json:"frame_hashes"`
	Tools         RenderTools   `json:"tools"`
	CreatedAt     Millis        `json:"created_at"`
}

// StoryboardRef is the exact approved revision a render consumed.
type StoryboardRef struct {
	ID          StoryboardID `json:"id"`
	Revision    int          `json:"revision"`
	ContentHash string       `json:"content_hash"`
	BriefHash   string       `json:"brief_hash"`
	DirectionID DirectionID  `json:"direction_id,omitempty"`
}

// RenderOutput is the stored artifact metadata.
type RenderOutput struct {
	SHA256     string `json:"sha256"`
	Bytes      int64  `json:"bytes"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Rate       Rate   `json:"rate"`
	DurationMS Millis `json:"duration_ms"`
	Frames     int    `json:"frames"`
	Codec      string `json:"codec"`
	Format     string `json:"format"`
}

// Render is one persisted production row.
type Render struct {
	ID           RenderID        `json:"id"`
	ProjectID    ProjectID       `json:"project_id"`
	StoryboardID StoryboardID    `json:"storyboard_id"`
	ContentHash  string          `json:"content_hash"`
	State        RenderState     `json:"state"`
	Spec         RenderSpec      `json:"spec"`
	Manifest     *RenderManifest `json:"manifest,omitempty"`
	Output       *RenderOutput   `json:"output,omitempty"`
	Error        string          `json:"error,omitempty"`
	CreatedAt    Millis          `json:"created_at"`
	FinishedAt   *Millis         `json:"finished_at,omitempty"`
}

// Validate checks a render row's immutable identity and state.
func (r Render) Validate() error {
	var problems []error
	if _, err := ParseRenderID(r.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "render.id: %v", err))
	}
	if r.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "render.project_id: must not be empty"))
	}
	if _, err := ParseStoryboardID(r.StoryboardID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "render.storyboard_id: %v", err))
	}
	if !r.State.Valid() {
		problems = append(problems, E(CodeValidation, "render.state: unknown state %q", r.State))
	}
	if err := r.Spec.Validate(); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// RenderProgress is reported by the executor while frames are produced.
type RenderProgress struct {
	Frame int
	Total int
	Stage string
}

// FormatDimensions renders "1920x1080" without importing fmt at call sites.
func FormatDimensions(width, height int) string { return fmt.Sprintf("%dx%d", width, height) }
