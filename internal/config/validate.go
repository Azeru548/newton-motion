package config

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"newton/internal/domain"
)

// Limits from plan §6.3. They are named so the error messages, the docs and
// the tests cannot disagree.
const (
	minDimension  = 16
	maxDimension  = 7680
	minProxy      = 144
	maxProxy      = 2160
	maxScdet      = 100
	minCRF        = 0
	maxCRF        = 51
	maxNameLength = 64
	// minASRTimeoutMS and maxASRTimeoutMS bound one transcription request.
	minASRTimeoutMS = 1000
	maxASRTimeoutMS = 1_800_000
)

// urlProblem validates an http(s) URL without importing net/url into the
// package's hot path; the ASR adapter parses it again for real.
func urlProblem(raw string) string {
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "must start with http:// or https://"
	}
	if strings.ContainsAny(raw, " \t\n") {
		return "must not contain whitespace"
	}
	return ""
}

// isEnvName accepts the portable subset of environment variable names.
func isEnvName(name string) bool {
	for i, r := range name {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return name != ""
}

// Validate checks every field that is set and returns all failures joined, so
// one run reports every bad key instead of one per attempt (plan §6.3). Keys
// are reported without a file because a standalone Config has no provenance;
// Load validates with its own source labels.
func (c Config) Validate() error {
	return c.validate(func(string) string { return "config" })
}

// validate renders each failure as `<file>:<key>: <problem>`, which is what
// the CLI prints before exiting 3.
func (c Config) validate(label func(key string) string) error {
	var problems []error
	add := func(key, format string, args ...any) {
		problems = append(problems, domain.E(domain.CodeValidation,
			"%s: %s: %s", label(key), key, fmt.Sprintf(format, args...)))
	}
	addHint := func(key, hint, format string, args ...any) {
		problems = append(problems, domain.E(domain.CodeValidation,
			"%s: %s: %s", label(key), key, fmt.Sprintf(format, args...)).WithHint("%s", hint))
	}

	// project.id and project.name are optional at load time: a user config
	// legitimately predates `newton init`. They are validated when present.
	if c.Project.ID != "" {
		if _, err := domain.ParseProjectID(c.Project.ID); err != nil {
			addHint("project.id", "run newton init to create a project id",
				"not a valid project id (%s)", problemText(err))
		}
	}
	if c.Project.Name != "" {
		switch {
		case len([]rune(c.Project.Name)) > maxNameLength:
			add("project.name", "must be at most %d characters, got %d",
				maxNameLength, len([]rune(c.Project.Name)))
		case strings.ContainsAny(c.Project.Name, `/\`):
			add("project.name", "must not contain a path separator")
		}
	}
	if c.Project.FPS != "" {
		if _, err := domain.ParseRate(c.Project.FPS); err != nil {
			addHint("project.fps", "use 30, 30/1, 30000/1001 or 29.97",
				"%s", problemText(err))
		}
	}
	for _, dimension := range []struct {
		name  string
		value int
	}{
		{"width", c.Project.Size[0]},
		{"height", c.Project.Size[1]},
	} {
		switch {
		case dimension.value < minDimension || dimension.value > maxDimension:
			add("project.size", "%s %d is outside %d-%d",
				dimension.name, dimension.value, minDimension, maxDimension)
		case dimension.value%2 != 0:
			add("project.size", "%s %d is odd; H.264 4:2:0 requires even dimensions",
				dimension.name, dimension.value)
		}
	}

	for _, role := range sortedKeys(c.Roles) {
		if strings.TrimSpace(role) == "" {
			add("roles", "role name must not be empty")
			continue
		}
		if !isRoleBinding(c.Roles[role]) {
			add("roles."+role, `must be "provider/model", got %q`, c.Roles[role])
		}
	}

	switch c.Analysis.Level {
	case LevelStructural, LevelStandard, LevelDeep:
	default:
		add("analysis.level", "must be structural, standard or deep, got %q", c.Analysis.Level)
	}
	switch {
	case c.Analysis.ProxyHeight < minProxy || c.Analysis.ProxyHeight > maxProxy:
		add("analysis.proxy_height", "must be %d-%d, got %d",
			minProxy, maxProxy, c.Analysis.ProxyHeight)
	case c.Analysis.ProxyHeight%2 != 0:
		add("analysis.proxy_height", "must be even, got %d", c.Analysis.ProxyHeight)
	}
	if c.Analysis.ScdetThreshold < 0 || c.Analysis.ScdetThreshold > maxScdet {
		add("analysis.scdet_threshold", "must be 0-%d, got %d",
			maxScdet, c.Analysis.ScdetThreshold)
	}

	// ASR is optional. When a base URL is set, the rest of the section must be
	// usable: a half-configured endpoint fails at load, not mid-ingestion.
	if c.ASR.BaseURL != "" {
		if problem := urlProblem(c.ASR.BaseURL); problem != "" {
			add("asr.base_url", "%s", problem)
		}
		if strings.TrimSpace(c.ASR.Model) == "" {
			add("asr.model", "must not be empty when asr.base_url is set")
		}
	}
	if strings.TrimSpace(c.ASR.APIKeyEnv) != "" && !isEnvName(c.ASR.APIKeyEnv) {
		add("asr.api_key_env", "must be an environment variable name, got %q", c.ASR.APIKeyEnv)
	}
	if len([]rune(c.ASR.Language)) > 8 {
		add("asr.language", "must be at most 8 characters, got %d", len([]rune(c.ASR.Language)))
	}
	if c.ASR.TimeoutMS < minASRTimeoutMS || c.ASR.TimeoutMS > maxASRTimeoutMS {
		add("asr.timeout_ms", "must be %d-%d, got %d", minASRTimeoutMS, maxASRTimeoutMS, c.ASR.TimeoutMS)
	}

	// The LLM section is optional and only read by explicit --interpret. A
	// half-configured endpoint is still a load error, so interpretation never
	// silently falls back to fabricating knowledge.
	if c.LLM.BaseURL != "" {
		if problem := urlProblem(c.LLM.BaseURL); problem != "" {
			add("llm.base_url", "%s", problem)
		}
		if strings.TrimSpace(c.LLM.Model) == "" {
			add("llm.model", "must not be empty when llm.base_url is set")
		}
	}
	if strings.TrimSpace(c.LLM.APIKeyEnv) != "" && !isEnvName(c.LLM.APIKeyEnv) {
		add("llm.api_key_env", "must be an environment variable name, got %q", c.LLM.APIKeyEnv)
	}
	if c.LLM.TimeoutMS < minASRTimeoutMS || c.LLM.TimeoutMS > maxASRTimeoutMS {
		add("llm.timeout_ms", "must be %d-%d, got %d", minASRTimeoutMS, maxASRTimeoutMS, c.LLM.TimeoutMS)
	}

	switch c.Index.VectorBackend {
	case VectorExact, VectorVec0:
	default:
		add("index.vector_backend", "must be exact or vec0, got %q", c.Index.VectorBackend)
	}

	switch c.Render.Raster {
	case RasterCanvas, RasterChrome:
	default:
		add("render.raster", "must be canvas or chrome, got %q", c.Render.Raster)
	}
	if c.Render.CRF < minCRF || c.Render.CRF > maxCRF {
		add("render.crf", "must be %d-%d, got %d", minCRF, maxCRF, c.Render.CRF)
	}
	switch c.Render.Codec {
	case "h264", "hevc", "vp9":
	default:
		add("render.codec", "must be h264, hevc or vp9, got %q", c.Render.Codec)
	}
	switch c.Render.Format {
	case "mp4", "mov", "webm":
	default:
		add("render.format", "must be mp4, mov or webm, got %q", c.Render.Format)
	}
	switch {
	case c.Render.Codec == "vp9" && c.Render.Format != "webm":
		add("render.format", "vp9 requires webm")
	case c.Render.Codec != "vp9" && c.Render.Format == "webm":
		add("render.format", "%s requires mp4 or mov", c.Render.Codec)
	}
	if c.Render.BitrateKbps < 0 || c.Render.BitrateKbps > 200000 {
		add("render.bitrate_kbps", "must be 0-200000, got %d", c.Render.BitrateKbps)
	}
	if c.Render.Preset != "" {
		switch c.Render.Preset {
		case "ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow":
		default:
			add("render.preset", "unknown preset %q", c.Render.Preset)
		}
	}

	if c.QA.Profile != "" && !c.QA.Profile.Valid() {
		add("qa.profile", "must be standard, strict, relaxed or custom, got %q", c.QA.Profile)
	}
	if c.QA.FailOn != "" && !c.QA.FailOn.Valid() {
		add("qa.fail_on", "must be info, warning, error or critical, got %q", c.QA.FailOn)
	}
	if _, err := c.QA.Thresholds(); err != nil {
		add("qa", "%s", problemText(err))
	}

	switch {
	case math.IsNaN(c.Budget.PerRenderUSD):
		add("budget.per_render_usd", "must be a number")
	case c.Budget.PerRenderUSD < 0:
		add("budget.per_render_usd", "must be zero or more, got %g", c.Budget.PerRenderUSD)
	}

	return errors.Join(problems...)
}

// isRoleBinding accepts "provider/model": both halves non-empty and neither
// containing whitespace.
func isRoleBinding(binding string) bool {
	provider, model, ok := strings.Cut(binding, "/")
	if !ok {
		return false
	}
	if provider == "" || model == "" {
		return false
	}
	return !strings.ContainsAny(binding, " \t\n")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// problemText renders a domain error's message without its code prefix, so a
// validation failure reads as one sentence.
func problemText(err error) string {
	var typed *domain.Error
	if errors.As(err, &typed) && typed.Message != "" {
		return typed.Message
	}
	return err.Error()
}
