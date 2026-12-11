package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Quality assurance is deterministic and evidence-bound. A report names the
// exact render digest and storyboard hash it inspected, and every finding points
// at a scene, frame or media property. Subjective aesthetics are deliberately
// outside this type: there is no "looks good" score to mistake for verification.

// QAReportID identifies one persisted QA run.
type QAReportID string

// RefinementID identifies one applied typed patch set.
type RefinementID string

// ValidationID identifies one production validation decision.
type ValidationID string

const (
	QAReportIDPrefix   = "qar_"
	RefinementIDPrefix = "rfp_"
	ValidationIDPrefix = "qav_"
)

// NewQAReportID mints a report id.
func NewQAReportID() QAReportID { return QAReportID(newULIDID(QAReportIDPrefix)) }

// NewRefinementID mints a refinement id.
func NewRefinementID() RefinementID { return RefinementID(newULIDID(RefinementIDPrefix)) }

// NewValidationID mints a validation id.
func NewValidationID() ValidationID { return ValidationID(newULIDID(ValidationIDPrefix)) }

func parseQAID(s, prefix, kind string) error { return parseULIDID(s, prefix, kind) }

// ParseQAReportID validates a QA report id.
func ParseQAReportID(s string) (QAReportID, error) {
	if err := parseQAID(s, QAReportIDPrefix, "qa report"); err != nil {
		return "", err
	}
	return QAReportID(s), nil
}

// ParseRefinementID validates a refinement id.
func ParseRefinementID(s string) (RefinementID, error) {
	if err := parseQAID(s, RefinementIDPrefix, "refinement"); err != nil {
		return "", err
	}
	return RefinementID(s), nil
}

// ParseValidationID validates a validation id.
func ParseValidationID(s string) (ValidationID, error) {
	if err := parseQAID(s, ValidationIDPrefix, "validation"); err != nil {
		return "", err
	}
	return ValidationID(s), nil
}

func (q QAReportID) String() string   { return string(q) }
func (r RefinementID) String() string { return string(r) }
func (v ValidationID) String() string { return string(v) }

func (q QAReportID) IsZero() bool   { return q == "" }
func (r RefinementID) IsZero() bool { return r == "" }
func (v ValidationID) IsZero() bool { return v == "" }

// QAStatus is the production QA lifecycle.
type QAStatus string

const (
	QAPending     QAStatus = "pending"
	QAPassed      QAStatus = "passed"
	QAFailed      QAStatus = "failed"
	QARefined     QAStatus = "refined"
	QARevalidated QAStatus = "revalidated"
)

// Valid reports whether s is known.
func (s QAStatus) Valid() bool {
	switch s {
	case QAPending, QAPassed, QAFailed, QARefined, QARevalidated:
		return true
	}
	return false
}

// Transition reports whether a stored report may move from one state to the
// next. Terminal reports never move backwards.
func (s QAStatus) Transition(next QAStatus) bool {
	switch s {
	case QAPending:
		return next == QAPassed || next == QAFailed || next == QARevalidated
	case QAFailed:
		return next == QARefined
	case QARefined:
		return next == QARevalidated
	case QAPassed, QARevalidated:
		return next == QARefined
	}
	return false
}

// QASeverity orders findings. Fail thresholds are configured by profile.
type QASeverity string

const (
	QAInfo     QASeverity = "info"
	QAWarning  QASeverity = "warning"
	QAError    QASeverity = "error"
	QACritical QASeverity = "critical"
)

// Valid reports whether s is known.
func (s QASeverity) Valid() bool {
	switch s {
	case QAInfo, QAWarning, QAError, QACritical:
		return true
	}
	return false
}

// Rank gives a comparable order.
func (s QASeverity) Rank() int {
	switch s {
	case QAInfo:
		return 0
	case QAWarning:
		return 1
	case QAError:
		return 2
	case QACritical:
		return 3
	}
	return -1
}

// QACheck names one deterministic check.
type QACheck string

const (
	CheckBlankFrames      QACheck = "blank_frames"
	CheckClipping         QACheck = "clipping"
	CheckOverflow         QACheck = "overflow"
	CheckMissingAssets    QACheck = "missing_assets"
	CheckTextCollisions   QACheck = "text_collisions"
	CheckAbruptTransition QACheck = "abrupt_transitions"
	CheckFrozenMotion     QACheck = "frozen_motion"
	CheckTimeline         QACheck = "timeline"
	CheckResolution       QACheck = "resolution"
	CheckFrameRate        QACheck = "frame_rate"
	CheckDuration         QACheck = "duration"
	CheckAudioSync        QACheck = "audio_sync"
	CheckEncoding         QACheck = "encoding"
	CheckOutputHash       QACheck = "output_hash"
)

// AllQAChecks is the fixed order a report records.
var AllQAChecks = []QACheck{
	CheckBlankFrames, CheckClipping, CheckOverflow, CheckMissingAssets,
	CheckTextCollisions, CheckAbruptTransition, CheckFrozenMotion, CheckTimeline,
	CheckResolution, CheckFrameRate, CheckDuration, CheckAudioSync,
	CheckEncoding, CheckOutputHash,
}

// Valid reports whether c is a known check.
func (c QACheck) Valid() bool {
	for _, known := range AllQAChecks {
		if known == c {
			return true
		}
	}
	return false
}

// QACheckStatus is the outcome of one check.
type QACheckStatus string

const (
	QACheckPassed  QACheckStatus = "passed"
	QACheckFailed  QACheckStatus = "failed"
	QACheckSkipped QACheckStatus = "skipped"
)

func (s QACheckStatus) Valid() bool {
	return s == QACheckPassed || s == QACheckFailed || s == QACheckSkipped
}

// QAProfile selects a threshold set and fail threshold.
type QAProfile string

const (
	QAStandard QAProfile = "standard"
	QAStrict   QAProfile = "strict"
	QARelaxed  QAProfile = "relaxed"
	QACustom   QAProfile = "custom"
)

func (p QAProfile) Valid() bool {
	return p == QAStandard || p == QAStrict || p == QARelaxed || p == QACustom
}

// QAThresholds are explicit, testable limits. They are copied into each report
// so a historical verdict can be reinterpreted after defaults change.
type QAThresholds struct {
	BlankVarianceMax     float64    `json:"blank_variance_max"`
	ClippingRatioMax     float64    `json:"clipping_ratio_max"`
	TextOverflowRatioMax float64    `json:"text_overflow_ratio_max"`
	TextCollisionRatio   float64    `json:"text_collision_ratio"`
	AbruptTransitionMS   int64      `json:"abrupt_transition_ms"`
	FrozenDifferenceMax  float64    `json:"frozen_difference_max"`
	FrozenMinIntervalMS  int64      `json:"frozen_min_interval_ms"`
	MaxAudioDriftMS      int64      `json:"max_audio_drift_ms"`
	MaxDurationDriftMS   int64      `json:"max_duration_drift_ms"`
	MaxRateDrift         float64    `json:"max_rate_drift"`
	FailOn               QASeverity `json:"fail_on"`
}

// DefaultQAThresholds returns the named profile's limits.
func DefaultQAThresholds(profile QAProfile) QAThresholds {
	base := QAThresholds{
		BlankVarianceMax: 0.0002, ClippingRatioMax: 0.15,
		TextOverflowRatioMax: 0.05, TextCollisionRatio: 0.08,
		AbruptTransitionMS: 120, FrozenDifferenceMax: 0.0008,
		FrozenMinIntervalMS: 350, MaxAudioDriftMS: 80,
		MaxDurationDriftMS: 100, MaxRateDrift: 0.001, FailOn: QAError,
	}
	switch profile {
	case QAStrict:
		base.BlankVarianceMax = 0.0004
		base.ClippingRatioMax = 0.05
		base.TextOverflowRatioMax = 0.01
		base.TextCollisionRatio = 0.03
		base.AbruptTransitionMS = 180
		base.FrozenDifferenceMax = 0.002
		base.MaxAudioDriftMS = 40
		base.MaxDurationDriftMS = 50
		base.MaxRateDrift = 0.0005
		base.FailOn = QAWarning
	case QARelaxed:
		base.BlankVarianceMax = 0.0001
		base.ClippingRatioMax = 0.35
		base.TextOverflowRatioMax = 0.15
		base.TextCollisionRatio = 0.15
		base.AbruptTransitionMS = 60
		base.FrozenDifferenceMax = 0.0002
		base.MaxAudioDriftMS = 200
		base.MaxDurationDriftMS = 250
		base.MaxRateDrift = 0.005
		base.FailOn = QACritical
	}
	return base
}

// Validate checks threshold ranges.
func (t QAThresholds) Validate() error {
	var problems []error
	add := func(ok bool, name, message string) {
		if !ok {
			problems = append(problems, E(CodeValidation, "qa_thresholds.%s: %s", name, message))
		}
	}
	add(t.BlankVarianceMax >= 0 && t.BlankVarianceMax <= 0.25, "blank_variance_max", "must be within [0,0.25]")
	add(t.ClippingRatioMax >= 0 && t.ClippingRatioMax <= 1, "clipping_ratio_max", "must be within [0,1]")
	add(t.TextOverflowRatioMax >= 0 && t.TextOverflowRatioMax <= 5, "text_overflow_ratio_max", "must be within [0,5]")
	add(t.TextCollisionRatio >= 0 && t.TextCollisionRatio <= 1, "text_collision_ratio", "must be within [0,1]")
	add(t.AbruptTransitionMS >= 0 && t.AbruptTransitionMS <= 2000, "abrupt_transition_ms", "must be within [0,2000]")
	add(t.FrozenDifferenceMax >= 0 && t.FrozenDifferenceMax <= 1, "frozen_difference_max", "must be within [0,1]")
	add(t.FrozenMinIntervalMS >= 0 && t.FrozenMinIntervalMS <= 10000, "frozen_min_interval_ms", "must be within [0,10000]")
	add(t.MaxAudioDriftMS >= 0 && t.MaxAudioDriftMS <= 5000, "max_audio_drift_ms", "must be within [0,5000]")
	add(t.MaxDurationDriftMS >= 0 && t.MaxDurationDriftMS <= 5000, "max_duration_drift_ms", "must be within [0,5000]")
	add(t.MaxRateDrift >= 0 && t.MaxRateDrift <= 1, "max_rate_drift", "must be within [0,1]")
	add(t.FailOn.Valid(), "fail_on", "must be info, warning, error or critical")
	return errors.Join(problems...)
}

// SeverityFails reports whether a finding at severity s fails the profile.
func (t QAThresholds) SeverityFails(s QASeverity) bool {
	return s.Valid() && s.Rank() >= t.FailOn.Rank()
}

// QAFinding is one actionable observation.
type QAFinding struct {
	Code       string          `json:"code"`
	Check      QACheck         `json:"check"`
	Severity   QASeverity      `json:"severity"`
	SceneID    string          `json:"scene_id,omitempty"`
	LayerID    string          `json:"layer_id,omitempty"`
	Frame      int             `json:"frame"`
	TimeMS     Millis          `json:"time_ms"`
	Message    string          `json:"message"`
	Evidence   map[string]any  `json:"evidence,omitempty"`
	Suggestion *PatchOperation `json:"suggested_patch,omitempty"`
}

// Validate checks the finding's required fields.
func (f QAFinding) Validate() error {
	var problems []error
	if strings.TrimSpace(f.Code) == "" || len(f.Code) > 96 {
		problems = append(problems, E(CodeValidation, "qa_finding.code: must be 1-96 characters"))
	}
	if !f.Check.Valid() {
		problems = append(problems, E(CodeValidation, "qa_finding.check: unknown check %q", f.Check))
	}
	if !f.Severity.Valid() {
		problems = append(problems, E(CodeValidation, "qa_finding.severity: unknown severity %q", f.Severity))
	}
	if f.Frame < 0 {
		problems = append(problems, E(CodeValidation, "qa_finding.frame: must be non-negative"))
	}
	if strings.TrimSpace(f.Message) == "" || len([]rune(f.Message)) > 2000 {
		problems = append(problems, E(CodeValidation, "qa_finding.message: must be 1-2000 characters"))
	}
	return errors.Join(problems...)
}

// QACheckResult records whether one check ran and how many findings it produced.
type QACheckResult struct {
	Check    QACheck       `json:"check"`
	Status   QACheckStatus `json:"status"`
	Findings int           `json:"findings"`
	Message  string        `json:"message,omitempty"`
}

// QASample is one extracted representative frame.
type QASample struct {
	Frame  int    `json:"frame"`
	TimeMS Millis `json:"time_ms"`
	Scene  string `json:"scene_id,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// QAContactSheet is the stored visual overview.
type QAContactSheet struct {
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Columns int    `json:"columns"`
	Frames  int    `json:"frames"`
}

// QAReport is one immutable QA inspection bound to exact hashes.
type QAReport struct {
	SchemaVersion  int             `json:"schema_version"`
	ID             QAReportID      `json:"id"`
	ProjectID      ProjectID       `json:"project_id"`
	RenderID       RenderID        `json:"render_id"`
	StoryboardID   StoryboardID    `json:"storyboard_id"`
	StoryboardHash string          `json:"storyboard_hash"`
	RenderHash     string          `json:"render_hash"`
	FrameHashes    string          `json:"frame_hashes"`
	Profile        QAProfile       `json:"profile"`
	Thresholds     QAThresholds    `json:"thresholds"`
	Status         QAStatus        `json:"status"`
	Checks         []QACheckResult `json:"checks"`
	Findings       []QAFinding     `json:"findings,omitempty"`
	Samples        []QASample      `json:"samples,omitempty"`
	ContactSheet   *QAContactSheet `json:"contact_sheet,omitempty"`
	RefinedFrom    RefinementID    `json:"refined_from,omitempty"`
	CreatedAt      Millis          `json:"created_at"`
	UpdatedAt      Millis          `json:"updated_at"`
}

// QAReportSchemaVersion is the report schema.
const QAReportSchemaVersion = 1

// Validate checks identity, hashes and findings.
func (r QAReport) Validate() error {
	var problems []error
	if r.SchemaVersion != QAReportSchemaVersion {
		problems = append(problems, E(CodeValidation, "qa_report.schema_version: must be %d", QAReportSchemaVersion))
	}
	if _, err := ParseQAReportID(r.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "qa_report.id: %v", err))
	}
	if r.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "qa_report.project_id: must not be empty"))
	}
	if _, err := ParseRenderID(r.RenderID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "qa_report.render_id: %v", err))
	}
	if _, err := ParseStoryboardID(r.StoryboardID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "qa_report.storyboard_id: %v", err))
	}
	if len(r.StoryboardHash) != 64 {
		problems = append(problems, E(CodeValidation, "qa_report.storyboard_hash: must be a 64-character digest"))
	}
	if len(r.RenderHash) != 64 {
		problems = append(problems, E(CodeValidation, "qa_report.render_hash: must be a 64-character digest"))
	}
	if !r.Profile.Valid() {
		problems = append(problems, E(CodeValidation, "qa_report.profile: unknown profile %q", r.Profile))
	}
	if err := r.Thresholds.Validate(); err != nil {
		problems = append(problems, err)
	}
	if !r.Status.Valid() {
		problems = append(problems, E(CodeValidation, "qa_report.status: unknown status %q", r.Status))
	}
	for i, check := range r.Checks {
		if !check.Check.Valid() || !check.Status.Valid() {
			problems = append(problems, E(CodeValidation, "qa_report.checks[%d]: invalid check/status", i))
		}
	}
	for i, finding := range r.Findings {
		if err := finding.Validate(); err != nil {
			problems = append(problems, E(CodeValidation, "qa_report.findings[%d]: %v", i, err))
		}
	}
	for i, sample := range r.Samples {
		if sample.Frame < 0 || sample.TimeMS < 0 || sample.Width < 0 || sample.Height < 0 {
			problems = append(problems, E(CodeValidation, "qa_report.samples[%d]: negative coordinate", i))
		}
	}
	return errors.Join(problems...)
}

// WorstSeverity returns the highest finding severity, or "" when there are none.
func (r QAReport) WorstSeverity() QASeverity {
	worst := QASeverity("")
	for _, f := range r.Findings {
		if !worst.Valid() || f.Severity.Rank() > worst.Rank() {
			worst = f.Severity
		}
	}
	return worst
}

// Counts returns finding counts by severity.
func (r QAReport) Counts() map[QASeverity]int {
	out := map[QASeverity]int{}
	for _, f := range r.Findings {
		out[f.Severity]++
	}
	return out
}

// Passed reports whether the report's status is a release pass.
func (r QAReport) Passed() bool { return r.Status == QAPassed || r.Status == QARevalidated }

// RefinementPatch is a bounded, typed edit set. It is never a program and may
// only touch the fields its operations name.
type RefinementPatch struct {
	SchemaVersion    int              `json:"schema_version"`
	ID               RefinementID     `json:"id"`
	QAReportID       QAReportID       `json:"qa_report_id"`
	ProjectID        ProjectID        `json:"project_id"`
	BaseStoryboardID StoryboardID     `json:"base_storyboard_id"`
	BaseHash         string           `json:"base_hash"`
	Rationale        string           `json:"rationale"`
	Operations       []PatchOperation `json:"operations"`
	CreatedAt        Millis           `json:"created_at"`
}

// RefinementPatchSchemaVersion is the patch schema.
const RefinementPatchSchemaVersion = 1

// PatchOp is the closed operation set.
type PatchOp string

const (
	PatchSceneDuration PatchOp = "set_scene_duration"
	PatchLayerBox      PatchOp = "set_layer_box"
	PatchTextStyle     PatchOp = "set_text_style"
	PatchTextContent   PatchOp = "set_text_content"
	PatchMotionParam   PatchOp = "set_motion_param"
	PatchDeleteParam   PatchOp = "delete_motion_param"
	PatchMotionTiming  PatchOp = "set_motion_timing"
	PatchMotionEasing  PatchOp = "set_motion_easing"
	PatchSetTransition PatchOp = "set_transition"
	PatchAsset         PatchOp = "set_asset"
)

func (o PatchOp) Valid() bool {
	switch o {
	case PatchSceneDuration, PatchLayerBox, PatchTextStyle, PatchTextContent,
		PatchMotionParam, PatchDeleteParam, PatchMotionTiming, PatchMotionEasing,
		PatchSetTransition, PatchAsset:
		return true
	}
	return false
}

// Structural reports whether applying this operation changes the approved
// structure and therefore requires explicit re-approval.
func (o PatchOp) Structural() bool {
	return o == PatchTextContent || o == PatchAsset || o == PatchSetTransition
}

// PatchText carries optional typography fields. A zero Size keeps the value.
type PatchText struct {
	Content string   `json:"content,omitempty"`
	Font    string   `json:"font,omitempty"`
	Color   string   `json:"color,omitempty"`
	Align   string   `json:"align,omitempty"`
	Size    *float64 `json:"size,omitempty"`
}

// PatchTransition carries a transition edit.
type PatchTransition struct {
	Kind       string `json:"kind"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
}

// PatchOperation is one targeted edit inside a SceneGraph.
type PatchOperation struct {
	Op          PatchOp          `json:"op"`
	SceneID     string           `json:"scene_id"`
	LayerID     string           `json:"layer_id,omitempty"`
	MotionIndex *int             `json:"motion_index,omitempty"`
	Box         *Box             `json:"box,omitempty"`
	DurationMS  *int64           `json:"duration_ms,omitempty"`
	StartMS     *int64           `json:"start_ms,omitempty"`
	EndMS       *int64           `json:"end_ms,omitempty"`
	Param       string           `json:"param,omitempty"`
	Value       any              `json:"value,omitempty"`
	Text        *PatchText       `json:"text,omitempty"`
	Easing      *Easing          `json:"easing,omitempty"`
	Transition  *PatchTransition `json:"transition,omitempty"`
	AssetID     string           `json:"asset_id,omitempty"`
}

// Validate checks operation shape and bounds without mutating a graph.
func (o PatchOperation) Validate() error {
	var problems []error
	add := func(ok bool, format string, args ...any) {
		if !ok {
			problems = append(problems, E(CodeValidation, format, args...))
		}
	}
	add(o.Op.Valid(), "patch.op: unknown operation %q", o.Op)
	add(validIdentifier(o.SceneID), "patch.scene_id: must be a scene token")
	if o.Op == PatchLayerBox || o.Op == PatchTextStyle || o.Op == PatchTextContent || o.Op == PatchAsset {
		add(validIdentifier(o.LayerID), "patch.layer_id: required for %s", o.Op)
	}
	if o.Op == PatchLayerBox {
		add(o.Box != nil, "patch.box: required for set_layer_box")
		if o.Box != nil {
			add(o.Box.X >= 0 && o.Box.Y >= 0 && o.Box.W > 0 && o.Box.H > 0 &&
				o.Box.X+o.Box.W <= 1.0001 && o.Box.Y+o.Box.H <= 1.0001,
				"patch.box: must lie within the normalised frame with positive size")
		}
	}
	if o.Op == PatchSceneDuration {
		add(o.DurationMS != nil && *o.DurationMS > 0 && *o.DurationMS <= MaxBriefDurationMS,
			"patch.duration_ms: must be within 1-%d", MaxBriefDurationMS)
	}
	if o.Op == PatchTextStyle || o.Op == PatchTextContent {
		add(o.Text != nil, "patch.text: required for %s", o.Op)
		if o.Text != nil {
			if o.Text.Size != nil {
				add(*o.Text.Size > 0 && *o.Text.Size <= 512, "patch.text.size: must be within (0,512]")
			}
			if o.Text.Font != "" {
				add(validIdentifier(o.Text.Font), "patch.text.font: must be a font role token")
			}
			if o.Text.Color != "" {
				add(validIdentifier(o.Text.Color), "patch.text.color: must be a palette role token")
			}
			if o.Text.Align != "" {
				add(o.Text.Align == "left" || o.Text.Align == "center" || o.Text.Align == "right",
					"patch.text.align: must be left, center or right")
			}
			if o.Op == PatchTextContent {
				add(strings.TrimSpace(o.Text.Content) != "" && len([]rune(o.Text.Content)) <= 1000,
					"patch.text.content: must be 1-1000 characters")
			}
		}
	}
	if o.Op == PatchMotionParam || o.Op == PatchDeleteParam || o.Op == PatchMotionTiming || o.Op == PatchMotionEasing {
		add(o.MotionIndex != nil && *o.MotionIndex >= 0, "patch.motion_index: must be a non-negative index")
	}
	if o.Op == PatchMotionParam {
		add(validIdentifier(o.Param), "patch.param: must be a parameter name")
		add(scalarValue(o.Value), "patch.value: must be a string, number or boolean")
	}
	if o.Op == PatchDeleteParam {
		add(validIdentifier(o.Param), "patch.param: must be a parameter name")
	}
	if o.Op == PatchMotionTiming {
		add(o.StartMS != nil && o.EndMS != nil && *o.StartMS >= 0 && *o.EndMS > *o.StartMS,
			"patch timing: start_ms and end_ms must form a positive range")
	}
	if o.Op == PatchMotionEasing {
		add(o.Easing != nil, "patch.easing: required for set_motion_easing")
		if o.Easing != nil {
			add(o.Easing.Validate() == nil, "patch.easing: %v", o.Easing.Validate())
		}
	}
	if o.Op == PatchSetTransition {
		add(o.Transition != nil && ValidTransitionKind(o.Transition.Kind),
			"patch.transition: kind must be cut, fade, dissolve, slide, whip or match_cut")
		if o.Transition != nil && o.Transition.DurationMS != nil {
			add(*o.Transition.DurationMS >= 0 && *o.Transition.DurationMS <= 10000,
				"patch.transition.duration_ms: must be within 0-10000")
		}
	}
	if o.Op == PatchAsset {
		add(validIdentifier(o.AssetID), "patch.asset_id: must be an asset token")
	}
	return errors.Join(problems...)
}

func scalarValue(v any) bool {
	switch v.(type) {
	case string, bool, float64, float32, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return true
	}
	return false
}

// ValidTransitionKind is the canonical transition allowlist.
func ValidTransitionKind(kind string) bool { return transitionKinds[kind] }

// Structural reports whether any operation invalidates approval.
func (p RefinementPatch) Structural() bool {
	for _, op := range p.Operations {
		if op.Op.Structural() {
			return true
		}
	}
	return false
}

// Validate checks patch identity, base hash and every operation.
func (p RefinementPatch) Validate() error {
	var problems []error
	if p.SchemaVersion != RefinementPatchSchemaVersion {
		problems = append(problems, E(CodeValidation, "refinement.schema_version: must be %d", RefinementPatchSchemaVersion))
	}
	if _, err := ParseRefinementID(p.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "refinement.id: %v", err))
	}
	if _, err := ParseQAReportID(p.QAReportID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "refinement.qa_report_id: %v", err))
	}
	if p.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "refinement.project_id: must not be empty"))
	}
	if _, err := ParseStoryboardID(p.BaseStoryboardID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "refinement.base_storyboard_id: %v", err))
	}
	if len(p.BaseHash) != 64 {
		problems = append(problems, E(CodeValidation, "refinement.base_hash: must be a 64-character digest"))
	}
	if strings.TrimSpace(p.Rationale) == "" || len([]rune(p.Rationale)) > 1000 {
		problems = append(problems, E(CodeValidation, "refinement.rationale: must be 1-1000 characters"))
	}
	if len(p.Operations) == 0 || len(p.Operations) > 64 {
		problems = append(problems, E(CodeValidation, "refinement.operations: must have 1-64 operations"))
	}
	for i, op := range p.Operations {
		if err := op.Validate(); err != nil {
			problems = append(problems, E(CodeValidation, "refinement.operations[%d]: %v", i, err))
		}
	}
	return errors.Join(problems...)
}

// ApplyRefinement validates the patch against the graph and returns a deep,
// independent edited graph plus the affected scene ids. It performs no I/O and
// saves no revision.
func ApplyRefinement(graph SceneGraph, patch RefinementPatch) (SceneGraph, []string, error) {
	if err := patch.Validate(); err != nil {
		return SceneGraph{}, nil, err
	}
	out := cloneSceneGraph(graph)
	affected := map[string]bool{}
	for i, op := range patch.Operations {
		sceneIndex := -1
		for j := range out.Scenes {
			if out.Scenes[j].ID == op.SceneID {
				sceneIndex = j
				break
			}
		}
		if sceneIndex < 0 {
			return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: scene %q does not exist", i, op.SceneID)
		}
		scene := &out.Scenes[sceneIndex]
		switch op.Op {
		case PatchSceneDuration:
			scene.DurationMS = *op.DurationMS
		case PatchLayerBox:
			layer, err := findLayer(scene, op.LayerID)
			if err != nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: %v", i, err)
			}
			layer.Box = *op.Box
		case PatchTextStyle:
			layer, err := findLayer(scene, op.LayerID)
			if err != nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: %v", i, err)
			}
			if layer.Kind != LayerText || layer.Text == nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: layer %s is not text", i, op.LayerID)
			}
			if op.Text.Font != "" {
				layer.Text.Font = op.Text.Font
			}
			if op.Text.Color != "" {
				layer.Text.Color = op.Text.Color
			}
			if op.Text.Align != "" {
				layer.Text.Align = op.Text.Align
			}
			if op.Text.Size != nil {
				layer.Text.Size = *op.Text.Size
			}
		case PatchTextContent:
			layer, err := findLayer(scene, op.LayerID)
			if err != nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: %v", i, err)
			}
			if layer.Kind != LayerText || layer.Text == nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: layer %s is not text", i, op.LayerID)
			}
			layer.Text.Content = op.Text.Content
		case PatchMotionParam, PatchDeleteParam, PatchMotionTiming, PatchMotionEasing:
			if op.MotionIndex == nil || *op.MotionIndex < 0 || *op.MotionIndex >= len(scene.Motion) {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: motion index is out of range", i)
			}
			motion := &scene.Motion[*op.MotionIndex]
			switch op.Op {
			case PatchMotionParam:
				if motion.Params == nil {
					motion.Params = map[string]any{}
				}
				motion.Params[op.Param] = op.Value
			case PatchDeleteParam:
				delete(motion.Params, op.Param)
			case PatchMotionTiming:
				motion.StartMS = *op.StartMS
				motion.EndMS = *op.EndMS
			case PatchMotionEasing:
				motion.Easing = *op.Easing
			}
		case PatchSetTransition:
			transitionIndex, err := transitionIndexForScene(out, sceneIndex)
			if err != nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: %v", i, err)
			}
			if transitionIndex < 0 {
				from := out.Scenes[sceneIndex-1].ID
				out.Transitions = append(out.Transitions, SceneTransition{
					FromSceneID: from, ToSceneID: scene.ID, Kind: "cut",
				})
				transitionIndex = len(out.Transitions) - 1
			}
			transition := &out.Transitions[transitionIndex]
			transition.Kind = op.Transition.Kind
			if op.Transition.DurationMS != nil {
				transition.DurationMS = *op.Transition.DurationMS
			}
		case PatchAsset:
			layer, err := findLayer(scene, op.LayerID)
			if err != nil {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: %v", i, err)
			}
			if layer.Kind != LayerImage {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: layer %s is not an image", i, op.LayerID)
			}
			found := false
			for _, asset := range out.Assets {
				if asset.ID == op.AssetID {
					found = true
					break
				}
			}
			if !found {
				return SceneGraph{}, nil, E(CodeValidation, "refinement.operations[%d]: asset %q is not declared", i, op.AssetID)
			}
			layer.AssetID = op.AssetID
		}
		affected[scene.ID] = true
	}
	ids := make([]string, 0, len(affected))
	for _, scene := range out.Scenes {
		if affected[scene.ID] {
			ids = append(ids, scene.ID)
		}
	}
	return out, ids, nil
}

func findLayer(scene *Scene, id string) (*Layer, error) {
	for i := range scene.Layers {
		if scene.Layers[i].ID == id {
			return &scene.Layers[i], nil
		}
	}
	return nil, fmt.Errorf("layer %q does not exist in scene %q", id, scene.ID)
}

func transitionIndexForScene(graph SceneGraph, sceneIndex int) (int, error) {
	if sceneIndex == 0 {
		return -1, fmt.Errorf("the first scene has no incoming transition")
	}
	from := graph.Scenes[sceneIndex-1].ID
	to := graph.Scenes[sceneIndex].ID
	for i := range graph.Transitions {
		if graph.Transitions[i].FromSceneID == from && graph.Transitions[i].ToSceneID == to {
			return i, nil
		}
	}
	return -1, nil
}

func cloneSceneGraph(graph SceneGraph) SceneGraph {
	out := graph
	out.Assets = append([]Asset(nil), graph.Assets...)
	out.Scenes = make([]Scene, len(graph.Scenes))
	for i, scene := range graph.Scenes {
		out.Scenes[i] = scene
		out.Scenes[i].Layers = make([]Layer, len(scene.Layers))
		for j, layer := range scene.Layers {
			out.Scenes[i].Layers[j] = layer
			if layer.Text != nil {
				text := *layer.Text
				out.Scenes[i].Layers[j].Text = &text
			}
			if layer.Shape != nil {
				shape := *layer.Shape
				out.Scenes[i].Layers[j].Shape = &shape
			}
		}
		out.Scenes[i].Motion = make([]MotionSpec, len(scene.Motion))
		for j, motion := range scene.Motion {
			out.Scenes[i].Motion[j] = motion
			out.Scenes[i].Motion[j].Params = cloneParams(motion.Params)
		}
		out.Scenes[i].Recipes = append([]RecipeBinding(nil), scene.Recipes...)
	}
	out.Transitions = append([]SceneTransition(nil), graph.Transitions...)
	return out
}

func cloneParams(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// AppliedRefinement is the immutable result of one patch application.
type AppliedRefinement struct {
	Patch          RefinementPatch `json:"patch"`
	Storyboard     Storyboard      `json:"storyboard"`
	AffectedScenes []string        `json:"affected_scenes"`
	Structural     bool            `json:"structural"`
	AutoApproved   bool            `json:"auto_approved"`
}

// ValidationResult is one persisted production gate decision.
type ValidationResult struct {
	SchemaVersion  int          `json:"schema_version"`
	ID             ValidationID `json:"id"`
	ProjectID      ProjectID    `json:"project_id"`
	RenderID       RenderID     `json:"render_id"`
	QAReportID     QAReportID   `json:"qa_report_id"`
	StoryboardHash string       `json:"storyboard_hash"`
	RenderHash     string       `json:"render_hash"`
	Valid          bool         `json:"valid"`
	Reason         string       `json:"reason,omitempty"`
	CreatedAt      Millis       `json:"created_at"`
}

// ValidationSchemaVersion is the validation record schema.
const ValidationSchemaVersion = 1

// Validate checks a validation record.
func (v ValidationResult) Validate() error {
	var problems []error
	if v.SchemaVersion != ValidationSchemaVersion {
		problems = append(problems, E(CodeValidation, "validation.schema_version: must be %d", ValidationSchemaVersion))
	}
	if _, err := ParseValidationID(v.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "validation.id: %v", err))
	}
	if v.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "validation.project_id: must not be empty"))
	}
	if len(v.RenderHash) != 64 {
		problems = append(problems, E(CodeValidation, "validation.render_hash: must be a 64-character digest"))
	}
	if len(v.StoryboardHash) != 64 {
		problems = append(problems, E(CodeValidation, "validation.storyboard_hash: must be a 64-character digest"))
	}
	if v.Valid && v.Reason != "" {
		problems = append(problems, E(CodeValidation, "validation.reason: must be empty when valid"))
	}
	return errors.Join(problems...)
}

// Finite reports whether a float is usable evidence.
func Finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
