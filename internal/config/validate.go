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
)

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
