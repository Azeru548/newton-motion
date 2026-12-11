package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ReferenceKind is what a reference is, matching reference.kind (§5.3).
type ReferenceKind string

// Reference kinds accepted by v1.
const (
	ReferenceVideo ReferenceKind = "video"
	ReferenceImage ReferenceKind = "image"
	ReferenceAudio ReferenceKind = "audio"
	ReferenceText  ReferenceKind = "text"
	ReferenceURL   ReferenceKind = "url"
)

// Valid reports whether k is a known kind.
func (k ReferenceKind) Valid() bool {
	switch k {
	case ReferenceVideo, ReferenceImage, ReferenceAudio, ReferenceText, ReferenceURL:
		return true
	}
	return false
}

// ReferenceStatus is the ingestion state machine of §7.1. `degraded` is a real
// state, not a warning: an optional stage failed and the reason is recorded, so
// a later `newton analyze --stage` can repair it.
type ReferenceStatus string

// Reference lifecycle states.
const (
	ReferenceRegistered ReferenceStatus = "registered"
	ReferenceProbing    ReferenceStatus = "probing"
	ReferenceAnalyzing  ReferenceStatus = "analyzing"
	ReferenceReady      ReferenceStatus = "ready"
	ReferenceDegraded   ReferenceStatus = "degraded"
	ReferenceFailed     ReferenceStatus = "failed"
	ReferenceRejected   ReferenceStatus = "rejected"
)

// Valid reports whether s is one of the lifecycle states.
func (s ReferenceStatus) Valid() bool {
	switch s {
	case ReferenceRegistered, ReferenceProbing, ReferenceAnalyzing, ReferenceReady,
		ReferenceDegraded, ReferenceFailed, ReferenceRejected:
		return true
	}
	return false
}

// Rights is the provenance every reference carries (§5.1). A system that learns
// from other people's videos records licensing as data, not in a README.
type Rights struct {
	License     string
	Attribution string
	SourceURL   string
	TermsNote   string
}

// Validate checks the rights document. Only the licence is required: an
// attribution or a source URL is optional, but a statement of terms is what
// makes ingestion defensible.
func (r Rights) Validate() error {
	if strings.TrimSpace(r.License) == "" {
		return E(CodeValidation, "reference.rights.license must not be empty").
			WithHint("state where the material comes from, e.g. --license own-work")
	}
	if len(r.License) > 128 {
		return E(CodeValidation, "reference.rights.license is too long (%d characters, max 128)", len(r.License))
	}
	return nil
}

// MediaInfo is the typed result of probing a source (§7.2 stage 2). It is
// persisted in the reference columns; MediaInfo is the domain value, the row is
// the storage shape, and the mapping is explicit (§5.2).
type MediaInfo struct {
	Duration  Millis // content duration, start_time already excluded
	Rate      Rate   // rational frame rate; the average rate for VFR sources
	Width     int
	Height    int
	Rotation  int    // display rotation in degrees: 0, 90, 180 or 270
	StartTime Millis // container start PTS, kept so a source seek can be offset
	// VariableFrameRate reports that the nominal and average rates disagree,
	// which is why every timestamp in the pipeline comes from PTS and never
	// from a frame index (§7.2).
	VariableFrameRate bool
	VideoCodec        string
	AudioCodec        string
	AudioChannels     int
	SampleRate        int
	Format            string
	BitRate           int64
	// VideoDuration and AudioDuration are per-stream durations. They are zero
	// when the container does not report one, and let QA check A/V drift
	// without a second probe format.
	VideoDuration Millis
	AudioDuration Millis
}

// HasAudio reports whether the source has an audio stream.
func (m MediaInfo) HasAudio() bool { return m.AudioCodec != "" }

// DisplayWidth and DisplayHeight account for rotation, so a 1080×1920 portrait
// phone clip reports portrait dimensions even when the stream is coded
// landscape with a rotation side-data tag.
func (m MediaInfo) DisplayWidth() int {
	if m.Rotation == 90 || m.Rotation == 270 {
		return m.Height
	}
	return m.Width
}

// DisplayHeight is the rotated height; see DisplayWidth.
func (m MediaInfo) DisplayHeight() int {
	if m.Rotation == 90 || m.Rotation == 270 {
		return m.Width
	}
	return m.Height
}

// Validate checks the probe result.
func (m MediaInfo) Validate() error {
	var problems []error
	if m.Duration < 0 {
		problems = append(problems, E(CodeValidation, "media.duration: must be non-negative, got %s", m.Duration))
	}
	if m.VideoDuration < 0 || m.AudioDuration < 0 {
		problems = append(problems, E(CodeValidation, "media.stream_duration: must be non-negative"))
	}
	if m.Width < 0 || m.Height < 0 {
		problems = append(problems, E(CodeValidation, "media.size: must be non-negative, got %dx%d", m.Width, m.Height))
	}
	if m.Width > 0 && m.Height > 0 {
		if err := m.Rate.Validate(); err != nil {
			problems = append(problems, E(CodeValidation, "media.fps: %v", err).WithCause(err))
		}
	}
	switch m.Rotation {
	case 0, 90, 180, 270:
	default:
		problems = append(problems, E(CodeValidation, "media.rotation: must be 0, 90, 180 or 270, got %d", m.Rotation))
	}
	if m.StartTime < 0 {
		problems = append(problems, E(CodeValidation, "media.start_time: must be non-negative, got %s", m.StartTime))
	}
	return errors.Join(problems...)
}

// SeekTime maps a content-relative timestamp to the input timestamp of the
// original container. A broadcast MP4 with a non-zero start PTS silently shifts
// every seek if this is skipped (§7.2).
func (m MediaInfo) SeekTime(t Millis) Millis { return t + m.StartTime }

// String renders the media for logs and CLI output.
func (m MediaInfo) String() string {
	return strconv.Itoa(m.DisplayWidth()) + "x" + strconv.Itoa(m.DisplayHeight()) +
		" " + m.Rate.String() + " " + m.Duration.String()
}

// String renders a duration as a clock value (mm:ss.mmm, or h:mm:ss.mmm).
func (m Millis) String() string {
	ms := int64(m)
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	ms -= hours * 3_600_000
	minutes := ms / 60_000
	ms -= minutes * 60_000
	seconds := ms / 1000
	ms -= seconds * 1000
	out := ""
	if hours > 0 {
		out += strconv.FormatInt(hours, 10) + ":"
	}
	out += pad2(minutes) + ":" + pad2(seconds) + "." + pad3(ms)
	return out
}

func pad2(v int64) string {
	if v < 10 {
		return "0" + strconv.FormatInt(v, 10)
	}
	return strconv.FormatInt(v, 10)
}

func pad3(v int64) string {
	switch {
	case v < 10:
		return "00" + strconv.FormatInt(v, 10)
	case v < 100:
		return "0" + strconv.FormatInt(v, 10)
	}
	return strconv.FormatInt(v, 10)
}

// Reference is a registered source video and its ingestion state.
type Reference struct {
	ID        ReferenceID
	ProjectID ProjectID
	Kind      ReferenceKind
	SourceURI string
	SHA256    string
	Bytes     int64
	Media     MediaInfo
	Status    ReferenceStatus
	Rights    Rights
	CreatedAt Millis
}

// Validate checks the reference invariants.
func (r Reference) Validate() error {
	var problems []error
	if r.ID.IsZero() {
		problems = append(problems, E(CodeValidation, "reference.id: must not be empty"))
	}
	if r.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "reference.project_id: must not be empty"))
	}
	if !r.Kind.Valid() {
		problems = append(problems, E(CodeValidation, "reference.kind: unknown kind %q", r.Kind))
	}
	if len(r.SHA256) != 64 {
		problems = append(problems, E(CodeValidation, "reference.sha256: must be a 64-character hex digest, got %d characters", len(r.SHA256)))
	}
	if r.Bytes < 0 {
		problems = append(problems, E(CodeValidation, "reference.bytes: must be non-negative, got %d", r.Bytes))
	}
	if !r.Status.Valid() {
		problems = append(problems, E(CodeValidation, "reference.status: unknown status %q", r.Status))
	}
	if err := r.Rights.Validate(); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// SegmentKind is one level of the segment tree (§5.1).
type SegmentKind string

// Segment kinds.
const (
	SegmentRoot   SegmentKind = "root"
	SegmentScene  SegmentKind = "scene"
	SegmentShot   SegmentKind = "shot"
	SegmentSub    SegmentKind = "subshot"
	SegmentSpeech SegmentKind = "speech"
	SegmentSilent SegmentKind = "silence"
)

// Valid reports whether k is a known segment kind.
func (k SegmentKind) Valid() bool {
	switch k {
	case SegmentRoot, SegmentScene, SegmentShot, SegmentSub, SegmentSpeech, SegmentSilent:
		return true
	}
	return false
}

// Segment is a time range in a reference. IDs are derived from the reference,
// kind and ordinal, so re-analysing the same source produces the same IDs and
// an upsert is a replacement rather than a duplicate (§7.1, idempotence).
type Segment struct {
	ID          string
	ReferenceID ReferenceID
	ParentID    string
	Kind        SegmentKind
	Ordinal     int
	Range       TimeRange
}

// Validate checks the segment invariants.
func (s Segment) Validate() error {
	var problems []error
	if s.ID == "" {
		problems = append(problems, E(CodeValidation, "segment.id: must not be empty"))
	}
	if s.ReferenceID.IsZero() {
		problems = append(problems, E(CodeValidation, "segment.reference_id: must not be empty"))
	}
	if !s.Kind.Valid() {
		problems = append(problems, E(CodeValidation, "segment.kind: unknown kind %q", s.Kind))
	}
	if s.Ordinal < 0 {
		problems = append(problems, E(CodeValidation, "segment.ordinal: must be non-negative, got %d", s.Ordinal))
	}
	if !s.Range.Valid() {
		problems = append(problems, E(CodeValidation, "segment.range: end %s is before start %s", s.Range.End, s.Range.Start))
	}
	return errors.Join(problems...)
}

// Duration returns the segment length.
func (s Segment) Duration() Millis { return s.Range.Duration() }

// Citation is the resolvable reference §8.3 requires: a hit carries an ID a
// caller can open, not a number the model had to invent.
func (s Segment) Citation() string {
	return "ref:" + s.ReferenceID.String() + "#" + strconv.FormatInt(int64(s.Range.Start), 10) +
		"-" + strconv.FormatInt(int64(s.Range.End), 10) + "/" + s.ID
}

// SegmentID derives the stable id of a segment.
func SegmentID(ref ReferenceID, kind SegmentKind, ordinal int) string {
	sum := sha256.Sum256([]byte(ref.String() + "|" + string(kind) + "|" + strconv.Itoa(ordinal)))
	return "seg_" + hex.EncodeToString(sum[:12])
}

// ObservationKind names an observation type (§5.3). The set is closed: a new
// kind needs a payload type and an extractor version, so it is a deliberate
// change rather than a string a caller can invent.
type ObservationKind string

// Observation kinds produced in Phase 1.
const (
	ObservationCut         ObservationKind = "cut"
	ObservationCamera      ObservationKind = "camera_motion"
	ObservationEnergy      ObservationKind = "motion_energy"
	ObservationPalette     ObservationKind = "palette"
	ObservationText        ObservationKind = "text_overlay"
	ObservationTranscript  ObservationKind = "transcript"
	ObservationCaption     ObservationKind = "caption"
	ObservationComposition ObservationKind = "composition"
	ObservationBeat        ObservationKind = "beat"
)

// Valid reports whether k is a known observation kind.
func (k ObservationKind) Valid() bool {
	switch k {
	case ObservationCut, ObservationCamera, ObservationEnergy, ObservationPalette,
		ObservationText, ObservationTranscript, ObservationCaption,
		ObservationComposition, ObservationBeat:
		return true
	}
	return false
}

// Observation is one typed fact about a segment. Payload is the encoded,
// versioned typed payload; the store keeps JSON, callers keep structs (§5.2).
type Observation struct {
	ID               int64
	SegmentID        string
	Kind             ObservationKind
	SchemaVersion    int
	Payload          []byte
	Confidence       float64
	Extractor        string
	ExtractorVersion string
	CreatedAt        Millis
}

// Validate checks the observation invariants.
func (o Observation) Validate() error {
	var problems []error
	if o.SegmentID == "" {
		problems = append(problems, E(CodeValidation, "observation.segment_id: must not be empty"))
	}
	if !o.Kind.Valid() {
		problems = append(problems, E(CodeValidation, "observation.kind: unknown kind %q", o.Kind))
	}
	if o.SchemaVersion <= 0 {
		problems = append(problems, E(CodeValidation, "observation.schema_version: must be positive, got %d", o.SchemaVersion))
	}
	if len(o.Payload) == 0 {
		problems = append(problems, E(CodeValidation, "observation.payload: must not be empty"))
	}
	if o.Extractor == "" || o.ExtractorVersion == "" {
		problems = append(problems, E(CodeValidation, "observation.extractor: name and version are required"))
	}
	if math.IsNaN(o.Confidence) || o.Confidence < 0 || o.Confidence > 1 {
		problems = append(problems, E(CodeValidation, "observation.confidence: must be within [0,1], got %v", o.Confidence))
	}
	return errors.Join(problems...)
}

// ShotSize is the coarse framing class of a shot (§7.5).
type ShotSize string

// Shot sizes.
const (
	ShotExtremeClose ShotSize = "extreme_close"
	ShotClose        ShotSize = "close"
	ShotMedium       ShotSize = "medium"
	ShotWide         ShotSize = "wide"
	ShotExtremeWide  ShotSize = "extreme_wide"
	ShotUnknown      ShotSize = "unknown"
)

// MotionCategory is the deterministic classification of §7.3.
type MotionCategory string

// Motion categories.
const (
	MotionStatic   MotionCategory = "static"
	MotionPanLeft  MotionCategory = "pan_l"
	MotionPanRight MotionCategory = "pan_r"
	MotionTiltUp   MotionCategory = "tilt_u"
	MotionTiltDown MotionCategory = "tilt_d"
	MotionZoomIn   MotionCategory = "zoom_in"
	MotionZoomOut  MotionCategory = "zoom_out"
	MotionHandheld MotionCategory = "handheld"
	MotionWhip     MotionCategory = "whip"
)

// Valid reports whether c is a known motion category.
func (c MotionCategory) Valid() bool {
	switch c {
	case MotionStatic, MotionPanLeft, MotionPanRight, MotionTiltUp, MotionTiltDown,
		MotionZoomIn, MotionZoomOut, MotionHandheld, MotionWhip:
		return true
	}
	return false
}

// TransitionKind classifies how a shot begins or ends. `scdet` finds candidates;
// the classification is the deterministic part that makes transition recipes
// possible (§7.2).
type TransitionKind string

// Transition kinds.
const (
	TransitionCut      TransitionKind = "cut"
	TransitionDissolve TransitionKind = "dissolve"
	TransitionFadeIn   TransitionKind = "fade_in"
	TransitionFadeOut  TransitionKind = "fade_out"
	TransitionWhip     TransitionKind = "whip"
	TransitionNone     TransitionKind = "none"
)

// CutKind separates a hard cut from a gradual change. The detection score alone
// cannot: a dissolve is a low score spread over frames, a cut is a spike.
type CutKind string

// Cut kinds.
const (
	CutHard     CutKind = "cut"
	CutDissolve CutKind = "dissolve"
	CutWhip     CutKind = "whip"
)

// Cut is one detected structural boundary in source time.
type Cut struct {
	Time  Millis
	Score float64
	Kind  CutKind
}

// Keyframe is one extracted still: three per shot, at 10%, 50% and 90% of its
// length, stored in the content-addressed artifact store (§7.2 stage 6).
type Keyframe struct {
	SegmentID string  `json:"segment_id"`
	Index     int     `json:"index"`   // 0, 1, 2 within the shot
	Time      Millis  `json:"time_ms"` // source time
	Blob      BlobRef `json:"-"`
	SHA256    string  `json:"sha256"`
	Bytes     int64   `json:"bytes"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
}

// PaletteColor is one cluster of the OKLab palette (§7.4). Luminance is stored
// so contrast checks never need to re-analyse the frame.
type PaletteColor struct {
	Hex       string  `json:"hex"`
	Weight    float64 `json:"weight"`
	L         float64 `json:"l"`
	A         float64 `json:"a"`
	B         float64 `json:"b"`
	Luminance float64 `json:"luminance"`
}

// PalettePayload is the payload of an ObservationPalette.
type PalettePayload struct {
	SchemaVersion int            `json:"schema_version"`
	Colors        []PaletteColor `json:"colors"`
	Accent        string         `json:"accent"`
	Dark          bool           `json:"dark"`
	MeanLuminance float64        `json:"mean_luminance"`
}

// MotionPayload is the payload of an ObservationCamera. Values are per-shot
// aggregates of the per-frame series; the series itself stays in the stage
// artifact so the database does not grow per frame.
type MotionPayload struct {
	SchemaVersion int            `json:"schema_version"`
	Category      MotionCategory `json:"category"`
	Confidence    float64        `json:"confidence"`
	DX            float64        `json:"dx"`
	DY            float64        `json:"dy"`
	Zoom          float64        `json:"zoom"`
	Rotation      float64        `json:"rotation"`
	Jitter        float64        `json:"jitter"`
	Frames        int            `json:"frames"`
}

// EnergyPayload is the payload of an ObservationEnergy: motion energy after
// global-motion compensation, normalised by frame area (§7.3).
type EnergyPayload struct {
	SchemaVersion int     `json:"schema_version"`
	Mean          float64 `json:"mean"`
	Peak          float64 `json:"peak"`
	P95           float64 `json:"p95"`
}

// CutPayload is the payload of an ObservationCut.
type CutPayload struct {
	SchemaVersion int     `json:"schema_version"`
	Time          Millis  `json:"time_ms"`
	Score         float64 `json:"score"`
	Kind          CutKind `json:"kind"`
	FromOrdinal   int     `json:"from_ordinal"`
	ToOrdinal     int     `json:"to_ordinal"`
}

// CompositionPayload is the deterministic part of the vision contract: framing,
// brightness and subject placement measured in Go, not guessed by a model §7.5.
type CompositionPayload struct {
	SchemaVersion  int      `json:"schema_version"`
	ShotSize       ShotSize `json:"shot_size"`
	SubjectX       float64  `json:"subject_x"` // 0..1, weighted luma centroid
	SubjectY       float64  `json:"subject_y"`
	SubjectArea    float64  `json:"subject_area"` // 0..1
	Symmetry       float64  `json:"symmetry"`
	MeanLuminance  float64  `json:"mean_luminance"`
	Contrast       float64  `json:"contrast"`
	DominantColors []string `json:"dominant_colors,omitempty"`
	Confidence     float64  `json:"confidence"`
}

// TranscriptPayload is the payload of an ObservationTranscript (§7.2 stage 10).
type TranscriptPayload struct {
	SchemaVersion int                 `json:"schema_version"`
	Text          string              `json:"text"`
	Language      string              `json:"language,omitempty"`
	Model         string              `json:"model"`
	Segments      []TranscriptSegment `json:"segments"`
}

// TranscriptSegment is one ASR cue. Times are source-media milliseconds.
type TranscriptSegment struct {
	Start      Millis  `json:"start_ms"`
	End        Millis  `json:"end_ms"`
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence,omitempty"`
}

// Transcript is the typed ASR result crossing ports.Transcriber.
type Transcript struct {
	Text     string
	Language string
	Model    string
	Segments []TranscriptSegment
}

// Validate checks that cues are ordered, inside the media and non-empty.
func (t Transcript) Validate() error {
	var problems []error
	if strings.TrimSpace(t.Model) == "" {
		problems = append(problems, E(CodeValidation, "transcript.model: must not be empty"))
	}
	prev := Millis(0)
	for i, cue := range t.Segments {
		if cue.Start < 0 || cue.End < cue.Start {
			problems = append(problems, E(CodeValidation, "transcript.segments[%d]: invalid range %s-%s", i, cue.Start, cue.End))
		}
		if cue.Start < prev {
			problems = append(problems, E(CodeValidation, "transcript.segments[%d]: cues are not ordered", i))
		}
		prev = cue.Start
	}
	return errors.Join(problems...)
}

// AudioPayload is the payload of an ObservationBeat: the loudness and silence
// context a shot sits in (§7.2 stage 9). ASR is optional; this is not.
type AudioPayload struct {
	SchemaVersion int     `json:"schema_version"`
	MeanVolumeDB  float64 `json:"mean_volume_db"`
	PeakVolumeDB  float64 `json:"peak_volume_db"`
	Silent        bool    `json:"silent"`
	HasSpeech     bool    `json:"has_speech"`
	Speech        string  `json:"speech,omitempty"` // transcript slice overlapping the segment
	SpeechChars   int     `json:"speech_chars"`
	Cues          int     `json:"cues"`
}

// SceneAnalysis is the structured, scene-level document the phase requires:
// timing, composition, motion, transition, text and audio context in one
// versioned payload. It is assembled deterministically from the other
// observations; no model writes it (§7.5).
type SceneAnalysis struct {
	SchemaVersion int                `json:"schema_version"`
	ReferenceID   string             `json:"reference_id"`
	SegmentID     string             `json:"segment_id"`
	Ordinal       int                `json:"ordinal"`
	Range         TimeSpan           `json:"timing"`
	Composition   CompositionPayload `json:"composition"`
	Motion        MotionPayload      `json:"motion"`
	Energy        EnergyPayload      `json:"energy"`
	TransitionIn  TransitionKind     `json:"transition_in"`
	TransitionOut TransitionKind     `json:"transition_out"`
	Text          TextSummary        `json:"text"`
	Audio         AudioPayload       `json:"audio"`
	Confidence    float64            `json:"confidence"`
	Tags          []string           `json:"tags"`
}

// TimeSpan is the JSON shape of a segment's timing.
type TimeSpan struct {
	Start    Millis `json:"start_ms"`
	End      Millis `json:"end_ms"`
	Duration Millis `json:"duration_ms"`
}

// SpanOf converts a range to its JSON shape.
func SpanOf(r TimeRange) TimeSpan {
	return TimeSpan{Start: r.Start, End: r.End, Duration: r.Duration()}
}

// TextSummary is the text-overlay context of a shot. Phase 1 detects presence
// and coverage from edge density; OCR is a later, optional stage (§7.4), so a
// shot without OCR reports `present` honestly rather than "no text".
type TextSummary struct {
	Present  bool    `json:"present"`
	Detected bool    `json:"detected"` // false = OCR unsupported, presence unknown
	Boxes    int     `json:"boxes"`
	Coverage float64 `json:"coverage"`
}

// DeriveTags returns the retrieval tags a scene contributes: motion category,
// shot size, transition kinds, text and speech presence, and palette darkness.
func (s SceneAnalysis) DeriveTags() []string {
	tags := []string{"motion:" + string(s.Motion.Category), "size:" + string(s.Composition.ShotSize)}
	if s.TransitionIn != TransitionNone && s.TransitionIn != "" {
		tags = append(tags, "in:"+string(s.TransitionIn))
	}
	if s.TransitionOut != TransitionNone && s.TransitionOut != "" {
		tags = append(tags, "out:"+string(s.TransitionOut))
	}
	if s.Text.Present {
		tags = append(tags, "text")
	}
	if s.Audio.HasSpeech {
		tags = append(tags, "speech")
	}
	if s.Audio.Silent {
		tags = append(tags, "silent")
	}
	return tags
}

// TextOverlayPayload is the payload of an ObservationText.
type TextOverlayPayload struct {
	SchemaVersion int       `json:"schema_version"`
	Detected      bool      `json:"detected"`
	Boxes         []TextBox `json:"boxes,omitempty"`
	Coverage      float64   `json:"coverage"`
}

// TextBox is a rectangle normalised to [0,1] plus its edge density.
type TextBox struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	Density float64 `json:"density"`
}

// Summary renders a shot's framing for prompts and listings.
func (s SceneAnalysis) Summary() string {
	parts := []string{strconv.Itoa(int(s.Range.Duration)) + "ms", string(s.Composition.ShotSize), string(s.Motion.Category)}
	if s.TransitionIn != TransitionNone {
		parts = append(parts, "in:"+string(s.TransitionIn))
	}
	if s.Text.Present {
		parts = append(parts, "text")
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

// truncateRunes returns s limited to n runes, for prompt-adjacent storage.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n])
}
