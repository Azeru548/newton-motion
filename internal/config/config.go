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
	Index    IndexConfig       `toml:"index"`
	Render   RenderConfig      `toml:"render"`
	Budget   BudgetConfig      `toml:"budget"`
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

// IndexConfig selects the vector backend.
type IndexConfig struct {
	VectorBackend VectorBackend `toml:"vector_backend"`
}

// RenderConfig controls rasterisation and encoding.
type RenderConfig struct {
	Raster     Raster `toml:"raster"`
	CRF        int    `toml:"crf"`
	KeepFrames bool   `toml:"keep_frames"`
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
		"index": map[string]any{
			"vector_backend": string(VectorExact),
		},
		"render": map[string]any{
			"raster":      string(RasterCanvas),
			"crf":         int64(18),
			"keep_frames": false,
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
