package config

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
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
	// Agent timeouts and output caps are deliberately bounded: an agent is a
	// child process whose output is captured in memory.
	minAgentTimeoutMS = 1000
	maxAgentTimeoutMS = 1_800_000
	minAgentOutput    = 1024
	maxAgentOutput    = 16 << 20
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

	knownProviders := map[string]bool{}
	for id := range c.Providers {
		knownProviders[id] = true
	}
	if c.LLM.Enabled() {
		knownProviders["openai"] = true
	}
	for _, role := range sortedKeys(c.Roles) {
		if strings.TrimSpace(role) == "" {
			add("roles", "role name must not be empty")
			continue
		}
		if !isRoleBinding(c.Roles[role]) {
			add("roles."+role, `must be "provider/model", got %q`, c.Roles[role])
			continue
		}
		// Historical configs may contain [roles] while no provider is
		// configured at all; those bindings were inert. Once a provider
		// exists, an unknown name is a real configuration error.
		if len(knownProviders) > 0 {
			provider, _, _ := strings.Cut(c.Roles[role], "/")
			if !knownProviders[provider] {
				add("roles."+role, "names unknown provider %q", provider)
			}
		}
	}
	c.validateProviders(add)
	c.validateAgents(add)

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

	// Embed is optional. A half-configured endpoint fails at load, not on the
	// first analysis or search that needs an embedding.
	if c.Embed.BaseURL != "" {
		if problem := urlProblem(c.Embed.BaseURL); problem != "" {
			add("embed.base_url", "%s", problem)
		}
		if strings.TrimSpace(c.Embed.Model) == "" {
			add("embed.model", "must not be empty when embed.base_url is set")
		}
		if c.Embed.Dim < 1 || c.Embed.Dim > 8192 {
			add("embed.dim", "must be 1-8192 when embed.base_url is set, got %d", c.Embed.Dim)
		}
	}
	if strings.TrimSpace(c.Embed.APIKeyEnv) != "" && !isEnvName(c.Embed.APIKeyEnv) {
		add("embed.api_key_env", "must be an environment variable name, got %q", c.Embed.APIKeyEnv)
	}
	if len(c.Embed.Revision) > 64 {
		add("embed.revision", "must be at most 64 characters, got %d", len(c.Embed.Revision))
	}
	if c.Embed.TimeoutMS < minASRTimeoutMS || c.Embed.TimeoutMS > maxASRTimeoutMS {
		add("embed.timeout_ms", "must be %d-%d, got %d", minASRTimeoutMS, maxASRTimeoutMS, c.Embed.TimeoutMS)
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

// validateProviders checks every independently configured provider instance.
// Unknown fields are rejected by the strict decode; this checks values.
func (c Config) validateProviders(add func(key, format string, args ...any)) {
	for _, id := range sortedStringKeys(c.Providers) {
		p := c.Providers[id]
		key := "providers." + id
		if problem := tableIDProblem(id); problem != "" {
			add(key, "%s", problem)
		}
		kind := p.Kind
		if kind == "" {
			kind = "openai-compatible"
		}
		if kind != "openai-compatible" {
			add(key+".kind", "must be openai-compatible in this phase, got %q", p.Kind)
		}
		if p.BaseURL == "" {
			add(key+".base_url", "must be set")
		} else if problem := urlProblem(p.BaseURL); problem != "" {
			add(key+".base_url", "%s", problem)
		}
		if p.APIKeyEnv != "" && !isEnvName(p.APIKeyEnv) {
			add(key+".api_key_env", "must be an environment variable name, got %q", p.APIKeyEnv)
		}
		if p.TimeoutMS != 0 && (p.TimeoutMS < minASRTimeoutMS || p.TimeoutMS > maxASRTimeoutMS) {
			add(key+".timeout_ms", "must be %d-%d, got %d", minASRTimeoutMS, maxASRTimeoutMS, p.TimeoutMS)
		}
		for _, header := range sortedStringKeys(p.Headers) {
			if strings.TrimSpace(header) == "" {
				add(key+".headers", "header name must not be empty")
			}
			if strings.ContainsAny(header+p.Headers[header], "\r\n") {
				add(key+".headers."+header, "must not contain a newline")
			}
		}
	}
}

// validateAgents checks terminal-agent executable configuration. Presence of
// the executable is checked at run time, not load time, so a shared config can
// be used on a machine where an agent is not installed.
func (c Config) validateAgents(add func(key, format string, args ...any)) {
	for _, id := range sortedStringKeys(c.Agents) {
		a := c.Agents[id]
		key := "agents." + id
		if problem := tableIDProblem(id); problem != "" {
			add(key, "%s", problem)
		}
		kind := a.Kind
		if kind == "" {
			kind = "command"
		}
		switch kind {
		case "command", "opencode":
		default:
			add(key+".kind", "must be command or opencode, got %q", a.Kind)
		}
		if strings.TrimSpace(a.Executable) == "" {
			add(key+".executable", "must be set")
		} else if strings.ContainsRune(a.Executable, 0) {
			add(key+".executable", "must not contain NUL")
		} else if strings.ContainsAny(a.Executable, `/\\`) && !filepath.IsAbs(a.Executable) {
			add(key+".executable", "must be an absolute path or a bare executable name")
		}
		if a.WorkingDir != "" && !filepath.IsAbs(a.WorkingDir) {
			add(key+".working_dir", "must be an absolute path")
		}
		if a.TimeoutMS != 0 && (a.TimeoutMS < minAgentTimeoutMS || a.TimeoutMS > maxAgentTimeoutMS) {
			add(key+".timeout_ms", "must be %d-%d, got %d", minAgentTimeoutMS, maxAgentTimeoutMS, a.TimeoutMS)
		}
		if a.MaxOutputBytes != 0 && (a.MaxOutputBytes < minAgentOutput || a.MaxOutputBytes > maxAgentOutput) {
			add(key+".max_output_bytes", "must be %d-%d, got %d", minAgentOutput, maxAgentOutput, a.MaxOutputBytes)
		}
		switch a.Permissions {
		case "", "read-only", "workspace-write":
		default:
			add(key+".permissions", "must be read-only or workspace-write, got %q", a.Permissions)
		}
		switch a.PromptVia {
		case "", "stdin", "arg":
		default:
			add(key+".prompt_via", "must be stdin or arg, got %q", a.PromptVia)
		}
		for _, capability := range a.Capabilities {
			if !validCapabilityTag(capability) {
				add(key+".capabilities", "capability %q must be lowercase letters, digits, - or _", capability)
			}
		}
		for _, taskType := range a.TaskTypes {
			switch taskType {
			case "creative.direction", "creative.interpret", "asset.create", "asset.modify",
				"script.generate", "component.build", "creative.production":
			default:
				add(key+".task_types", "unknown task type %q", taskType)
			}
		}
		for _, env := range sortedStringKeys(a.Env) {
			if !isEnvName(env) {
				add(key+".env."+env, "must be a valid environment variable name")
			}
			if reservedAgentEnv[env] {
				add(key+".env."+env, "must not override a process-control variable")
			}
			if strings.ContainsRune(a.Env[env], 0) {
				add(key+".env."+env, "must not contain NUL")
			}
		}
	}
}

func validCapabilityTag(tag string) bool {
	if strings.TrimSpace(tag) == "" || tag != strings.ToLower(tag) || len(tag) > 48 {
		return false
	}
	for _, r := range tag {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

var reservedAgentEnv = map[string]bool{
	"PATH": true, "HOME": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true,
	"DYLD_INSERT_LIBRARIES": true, "NODE_OPTIONS": true,
}

// tableIDProblem rejects names that would make a dotted key or a role binding
// ambiguous.
func tableIDProblem(id string) string {
	switch {
	case strings.TrimSpace(id) == "":
		return "name must not be empty"
	case len([]rune(id)) > maxNameLength:
		return fmt.Sprintf("name must be at most %d characters", maxNameLength)
	case strings.ContainsAny(id, " .\\/\t\r\n"):
		return "name must not contain whitespace, a dot, or a path separator"
	}
	return ""
}

func sortedStringKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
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
