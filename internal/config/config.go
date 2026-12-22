// Package config loads Newton's configuration from its layers — built-in
// defaults, the user file, the project file, NEWTON_* environment variables
// and flags — and records where every resolved value came from
// (NEWTON_PHASE_0_PLAN.md §6, NEWTON_ARCHITECTURE.md §14.1).
//
// The v1 struct is deliberately complete: fields whose consumers arrive in a
// later phase (Roles, Analysis, Index, Render, Budget) are validated now and
// read by nothing yet, so a forward-looking config is not rejected by a
// Phase 0 binary (plan §6.2, decision A5).
package config

import (
	"fmt"
	"strconv"

	"newton/internal/domain"
)

// AnalysisLevel selects how much analysis a project gets.
type AnalysisLevel string

// Analysis levels accepted by v1.
const (
	LevelStructural AnalysisLevel = "structural"
	LevelStandard   AnalysisLevel = "standard"
	LevelDeep       AnalysisLevel = "deep"
)

// VectorBackend selects the vector-search adapter (ADR-003).
type VectorBackend string

// Vector backends accepted by v1.
const (
	VectorExact VectorBackend = "exact"
	VectorVec0  VectorBackend = "vec0"
)

// Raster selects the rendering backend.
type Raster string

// Raster backends accepted by v1.
const (
	RasterCanvas Raster = "canvas"
	RasterChrome Raster = "chrome"
)

// Config is the complete v1 configuration (plan §6.2). It is the merged,
// decoded form of every layer; the string-keyed view lives in Resolved.Sources.
type Config struct {
	Project  ProjectConfig     `toml:"project"`
	Roles    map[string]string `toml:"roles"`
	Analysis AnalysisConfig    `toml:"analysis"`
	ASR      ASRConfig         `toml:"asr"`
	Embed    EmbedConfig       `toml:"embed"`
	LLM      LLMConfig         `toml:"llm"`
	// Providers are independently configured model-provider instances. A
	// role in [roles] names one as "provider/model". Only the
	// openai-compatible kind is implemented in Phase 6A; the table is
	// deliberately open so native adapters can be added without changing
	// role bindings.
	Providers map[string]ProviderConfig `toml:"providers"`
	// Agents are independently configured terminal-agent executables. They
	// are not model providers: Newton invokes them as child processes.
	Agents map[string]AgentConfig `toml:"agents"`
	Index  IndexConfig            `toml:"index"`
	Render RenderConfig           `toml:"render"`
	QA     QAConfig               `toml:"qa"`
	Budget BudgetConfig           `toml:"budget"`
}

// ProjectConfig identifies the project a command operates on. ID is written by
// `newton init` into the project file and is also readable from the database,
// so a stale copy is detectable rather than authoritative (decision A2).
type ProjectConfig struct {
	ID   string `toml:"id"`
	Name string `toml:"name"`
	// FPS is kept as the literal string so the single rate parser
	// (domain.ParseRate) is the only thing that interprets it (decision A8).
	// Use Rate to get the parsed value.
	FPS  string `toml:"fps"`
	Size [2]int `toml:"size"`
}

// Rate parses and returns the project frame rate. Load validates it, so this
// only fails for a Config assembled by hand.
func (p ProjectConfig) Rate() (domain.Rate, error) { return domain.ParseRate(p.FPS) }

// AnalysisConfig controls the knowledge plane's analysis depth.
type AnalysisConfig struct {
	Level          AnalysisLevel `toml:"level"`
	ProxyHeight    int           `toml:"proxy_height"`
	ScdetThreshold int           `toml:"scdet_threshold"`
}

// ASRConfig configures the optional speech-to-text stage (§7.2 stage 10). It is
// empty by default: Phase 1 must work with no network, and an unconfigured
// endpoint degrades a reference rather than failing ingestion.
//
// The key itself is never in a config file. APIKeyEnv names the environment
// variable that holds it (ADR-010), so a config file can be shared and a log can
// never contain the secret.
type ASRConfig struct {
	BaseURL   string `toml:"base_url"`
	Model     string `toml:"model"`
	APIKeyEnv string `toml:"api_key_env"`
	Language  string `toml:"language"`
	TimeoutMS int    `toml:"timeout_ms"`
}

// Enabled reports whether a transcription endpoint is configured.
func (a ASRConfig) Enabled() bool { return a.BaseURL != "" }

// EmbedConfig configures the optional OpenAI-compatible embedding endpoint.
// When BaseURL is empty Newton uses its deterministic hash embedder. Dim is
// required for a hosted model so the vector index can reject mismatched rows
// instead of mixing incompatible identities.
type EmbedConfig struct {
	BaseURL   string `toml:"base_url"`
	Model     string `toml:"model"`
	APIKeyEnv string `toml:"api_key_env"`
	Dim       int    `toml:"dim"`
	Revision  string `toml:"revision"`
	TimeoutMS int    `toml:"timeout_ms"`
}

// Enabled reports whether a hosted embedding endpoint is configured.
func (e EmbedConfig) Enabled() bool { return e.BaseURL != "" }

// LLMConfig is the Phase 0–5 single-endpoint configuration. It remains a
// complete, backward-compatible provider definition: when it is enabled it
// becomes the implicit "openai" provider and the default binding for the plan
// and extract roles. New configurations should use [providers.<id>] and
// [roles] instead.
type LLMConfig struct {
	BaseURL   string `toml:"base_url"`
	Model     string `toml:"model"`
	APIKeyEnv string `toml:"api_key_env"`
	TimeoutMS int    `toml:"timeout_ms"`
}

// Enabled reports whether an interpretation endpoint is configured.
func (l LLMConfig) Enabled() bool { return l.BaseURL != "" && l.Model != "" }

// ProviderConfig is one model-provider instance. BaseURL includes the API
// version; the adapter appends its endpoint path. APIKeyEnv names the
// environment variable holding the key; a provider may omit it for an
// unauthenticated local endpoint.
type ProviderConfig struct {
	Kind      string            `toml:"kind"`
	BaseURL   string            `toml:"base_url"`
	Model     string            `toml:"model"`
	APIKeyEnv string            `toml:"api_key_env"`
	TimeoutMS int               `toml:"timeout_ms"`
	Headers   map[string]string `toml:"headers"`
}

// AgentConfig is one terminal-agent executable. Workspace is selected per
// task; WorkingDir is only a configured default. Permissions are the
// adapter's declared request ("read-only" or "workspace-write"), not an OS
// sandbox guarantee.
type AgentConfig struct {
	Kind           string            `toml:"kind"`
	Executable     string            `toml:"executable"`
	Args           []string          `toml:"args"`
	WorkingDir     string            `toml:"working_dir"`
	Env            map[string]string `toml:"env"`
	TimeoutMS      int               `toml:"timeout_ms"`
	MaxOutputBytes int64             `toml:"max_output_bytes"`
	Permissions    string            `toml:"permissions"`
	Model          string            `toml:"model"`
	PromptVia      string            `toml:"prompt_via"`
	AutoApprove    bool              `toml:"auto_approve"`
	// Capabilities are extra capability tags advertised to the orchestrator
	// (for example "blender" or "video"). Structural capabilities such as
	// file-edits and shell still come from the adapter itself.
	Capabilities []string `toml:"capabilities"`
	// TaskTypes limits which orchestration task types this agent may receive.
	// Empty means every task type whose required capabilities match.
	TaskTypes []string `toml:"task_types"`
}

// IndexConfig selects the vector backend.
type IndexConfig struct {
	VectorBackend VectorBackend `toml:"vector_backend"`
}

// RenderConfig controls rasterisation and encoding.
type RenderConfig struct {
	Raster      Raster `toml:"raster"`
	Codec       string `toml:"codec"`
	Format      string `toml:"format"`
	CRF         int    `toml:"crf"`
	Preset      string `toml:"preset"`
	BitrateKbps int    `toml:"bitrate_kbps"`
	KeepFrames  bool   `toml:"keep_frames"`
	ChromePath  string `toml:"chrome_path"`
}

// QAConfig selects a deterministic quality profile. Threshold pointers are
// optional overrides; nil keeps the profile default, so upgrading a profile
// cannot silently reuse a number copied from another profile.
type QAConfig struct {
	Profile              domain.QAProfile  `toml:"profile"`
	FailOn               domain.QASeverity `toml:"fail_on"`
	BlankVarianceMax     *float64          `toml:"blank_variance_max"`
	ClippingRatioMax     *float64          `toml:"clipping_ratio_max"`
	TextOverflowRatioMax *float64          `toml:"text_overflow_ratio_max"`
	TextCollisionRatio   *float64          `toml:"text_collision_ratio"`
	AbruptTransitionMS   *int64            `toml:"abrupt_transition_ms"`
	FrozenDifferenceMax  *float64          `toml:"frozen_difference_max"`
	FrozenMinIntervalMS  *int64            `toml:"frozen_min_interval_ms"`
	MaxAudioDriftMS      *int64            `toml:"max_audio_drift_ms"`
	MaxDurationDriftMS   *int64            `toml:"max_duration_drift_ms"`
	MaxRateDrift         *float64          `toml:"max_rate_drift"`
}

// Thresholds resolves the selected profile plus explicit overrides.
func (q QAConfig) Thresholds() (domain.QAThresholds, error) {
	profile := q.Profile
	if profile == "" {
		profile = domain.QAStandard
	}
	if !profile.Valid() {
		return domain.QAThresholds{}, domain.E(domain.CodeConfig, "qa.profile: unknown profile %q", profile)
	}
	out := domain.DefaultQAThresholds(profile)
	if q.FailOn != "" {
		out.FailOn = q.FailOn
	}
	if q.BlankVarianceMax != nil {
		out.BlankVarianceMax = *q.BlankVarianceMax
	}
	if q.ClippingRatioMax != nil {
		out.ClippingRatioMax = *q.ClippingRatioMax
	}
	if q.TextOverflowRatioMax != nil {
		out.TextOverflowRatioMax = *q.TextOverflowRatioMax
	}
	if q.TextCollisionRatio != nil {
		out.TextCollisionRatio = *q.TextCollisionRatio
	}
	if q.AbruptTransitionMS != nil {
		out.AbruptTransitionMS = *q.AbruptTransitionMS
	}
	if q.FrozenDifferenceMax != nil {
		out.FrozenDifferenceMax = *q.FrozenDifferenceMax
	}
	if q.FrozenMinIntervalMS != nil {
		out.FrozenMinIntervalMS = *q.FrozenMinIntervalMS
	}
	if q.MaxAudioDriftMS != nil {
		out.MaxAudioDriftMS = *q.MaxAudioDriftMS
	}
	if q.MaxDurationDriftMS != nil {
		out.MaxDurationDriftMS = *q.MaxDurationDriftMS
	}
	if q.MaxRateDrift != nil {
		out.MaxRateDrift = *q.MaxRateDrift
	}
	if err := out.Validate(); err != nil {
		return domain.QAThresholds{}, domain.E(domain.CodeConfig, "qa thresholds: %v", err).WithCause(err)
	}
	return out, nil
}

// BudgetConfig bounds what a single render may spend.
type BudgetConfig struct {
	PerRenderUSD float64 `toml:"per_render_usd"`
}

// Defaults returns the built-in configuration layer. Every layer is merged
// over this one, so the result is always complete.
func Defaults() Config {
	cfg, _, err := decodeLayer(defaultLayer())
	if err != nil {
		// The defaults are a compile-time constant; a failure here is a bug,
		// not user input, and must not be reported as a config error.
		panic("config: built-in defaults do not decode: " + err.Error())
	}
	return cfg
}

// defaultLayer is the single source of truth for defaults: Defaults decodes it
// and Load merges it, so the two cannot drift.
func defaultLayer() map[string]any {
	return map[string]any{
		"project": map[string]any{
			"fps":  "30/1",
			"size": []any{int64(1920), int64(1080)},
		},
		"analysis": map[string]any{
			"level":           string(LevelStandard),
			"proxy_height":    int64(720),
			"scdet_threshold": int64(12),
		},
		"asr": map[string]any{
			"base_url":    "",
			"model":       "whisper-1",
			"api_key_env": "OPENAI_API_KEY",
			"language":    "",
			"timeout_ms":  int64(120000),
		},
		"embed": map[string]any{
			"base_url":    "",
			"model":       "",
			"api_key_env": "OPENAI_API_KEY",
			"dim":         int64(0),
			"revision":    "1",
			"timeout_ms":  int64(60000),
		},
		"llm": map[string]any{
			"base_url":    "",
			"model":       "",
			"api_key_env": "OPENAI_API_KEY",
			"timeout_ms":  int64(120000),
		},
		"providers": map[string]any{},
		"agents":    map[string]any{},
		"index": map[string]any{
			"vector_backend": string(VectorExact),
		},
		"render": map[string]any{
			"raster":       string(RasterCanvas),
			"codec":        "h264",
			"format":       "mp4",
			"crf":          int64(18),
			"preset":       "medium",
			"bitrate_kbps": int64(0),
			"keep_frames":  false,
			"chrome_path":  "",
		},
		"qa": map[string]any{
			"profile": string(domain.QAStandard),
		},
		"budget": map[string]any{
			"per_render_usd": 2.0,
		},
	}
}

// formatValue renders a merged value for config show --explain.
func formatValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case []any:
		out := "["
		for i, e := range t {
			if i > 0 {
				out += ", "
			}
			out += formatValue(e)
		}
		return out + "]"
	}
	return fmt.Sprint(v)
}
