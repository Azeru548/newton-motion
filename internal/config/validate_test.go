package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/domain"
)

func TestValidateDefaultsPass(t *testing.T) {
	if err := Defaults().Validate(); err != nil {
		t.Fatalf("defaults are invalid: %v", err)
	}
}

func TestValidateRules(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		key    string
		// problem is a fragment of the expected explanation.
		problem string
	}{
		{"project id", func(c *Config) { c.Project.ID = "prj_notaulid" }, "project.id", "not a valid project id"},
		{"project name too long", func(c *Config) { c.Project.Name = strings.Repeat("a", 65) }, "project.name", "at most 64"},
		{"project name separator", func(c *Config) { c.Project.Name = "a/b" }, "project.name", "path separator"},
		{"fps zero", func(c *Config) { c.Project.FPS = "0" }, "project.fps", "invalid frame rate"},
		{"fps too high", func(c *Config) { c.Project.FPS = "241" }, "project.fps", "maximum"},
		{"fps garbage", func(c *Config) { c.Project.FPS = "abc" }, "project.fps", "invalid frame rate"},
		{"width odd", func(c *Config) { c.Project.Size = [2]int{1921, 1080} }, "project.size", "H.264 4:2:0"},
		{"height odd", func(c *Config) { c.Project.Size = [2]int{1920, 1081} }, "project.size", "H.264 4:2:0"},
		{"width too small", func(c *Config) { c.Project.Size = [2]int{10, 1080} }, "project.size", "outside 16-7680"},
		{"height too large", func(c *Config) { c.Project.Size = [2]int{1920, 8000} }, "project.size", "outside 16-7680"},
		{"role without model", func(c *Config) { c.Roles = map[string]string{"plan": "openai"} }, "roles.plan", `"provider/model"`},
		{"role empty", func(c *Config) { c.Roles = map[string]string{"plan": ""} }, "roles.plan", `"provider/model"`},
		{"analysis level", func(c *Config) { c.Analysis.Level = "basic" }, "analysis.level", "structural, standard or deep"},
		{"proxy height low", func(c *Config) { c.Analysis.ProxyHeight = 100 }, "analysis.proxy_height", "144-2160"},
		{"proxy height high", func(c *Config) { c.Analysis.ProxyHeight = 4000 }, "analysis.proxy_height", "144-2160"},
		{"proxy height odd", func(c *Config) { c.Analysis.ProxyHeight = 721 }, "analysis.proxy_height", "even"},
		{"scdet high", func(c *Config) { c.Analysis.ScdetThreshold = 101 }, "analysis.scdet_threshold", "0-100"},
		{"scdet negative", func(c *Config) { c.Analysis.ScdetThreshold = -1 }, "analysis.scdet_threshold", "0-100"},
		{"vector backend", func(c *Config) { c.Index.VectorBackend = "ann" }, "index.vector_backend", "exact or vec0"},
		{"raster", func(c *Config) { c.Render.Raster = "svg" }, "render.raster", "canvas or chrome"},
		{"crf high", func(c *Config) { c.Render.CRF = 52 }, "render.crf", "0-51"},
		{"crf negative", func(c *Config) { c.Render.CRF = -1 }, "render.crf", "0-51"},
		{"budget negative", func(c *Config) { c.Budget.PerRenderUSD = -0.01 }, "budget.per_render_usd", "zero or more"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Defaults()
			tt.mutate(&cfg)
			err := cfg.Validate()
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.key) {
				t.Fatalf("error %q does not name %q", msg, tt.key)
			}
			if !strings.Contains(msg, tt.problem) {
				t.Fatalf("error %q does not explain %q", msg, tt.problem)
			}
		})
	}
}

func TestValidateBoundariesPass(t *testing.T) {
	cfg := Defaults()
	cfg.Project.ID = domain.NewProjectID().String()
	cfg.Project.Name = strings.Repeat("a", 64)
	cfg.Project.FPS = "240"
	cfg.Project.Size = [2]int{16, 7680}
	cfg.Roles = map[string]string{"plan": "openaicompat/gpt-5-mini"}
	cfg.Analysis.Level = LevelDeep
	cfg.Analysis.ProxyHeight = 2160
	cfg.Analysis.ScdetThreshold = 100
	cfg.Index.VectorBackend = VectorVec0
	cfg.Render.Raster = RasterChrome
	cfg.Render.CRF = 51
	cfg.Budget.PerRenderUSD = 0

	if err := cfg.Validate(); err != nil {
		t.Fatalf("boundary values rejected: %v", err)
	}
}

func TestValidateReportsEveryFailure(t *testing.T) {
	cfg := Defaults()
	cfg.Project.FPS = "abc"
	cfg.Project.Size = [2]int{1921, 1081}
	cfg.Render.CRF = 99
	cfg.Index.VectorBackend = "ann"

	err := cfg.Validate()
	if err == nil {
		t.Fatal("want an error")
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("err = %T, want a joined error", err)
	}
	// project.size fails twice (odd width and odd height).
	if got, want := len(joined.Unwrap()), 5; got != want {
		t.Fatalf("validation reported %d problems, want %d: %v", got, want, err)
	}
}

func TestValidateNamesFileInLoad(t *testing.T) {
	dir := projectDir(t, "[render]\ncrf = 99\n")
	_, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: dir})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want a validation error", err)
	}
	msg := err.Error()
	projectPath := filepath.Join(dir, ".newton", "config.toml")
	if !strings.Contains(msg, projectPath) {
		t.Fatalf("error %q does not name the file", msg)
	}
	if !strings.Contains(msg, "render.crf") {
		t.Fatalf("error %q does not name the key", msg)
	}
}

func TestValidateLabelsDefaultSource(t *testing.T) {
	cfg := Defaults()
	cfg.Render.CRF = 99
	if msg := cfg.Validate().Error(); !strings.Contains(msg, "config: render.crf: ") {
		t.Fatalf("error %q, want it to start with the label and key", msg)
	}
}

func TestIsRoleBinding(t *testing.T) {
	cases := map[string]bool{
		"openai/gpt":            true,
		"local/qwen3:8b":        true,
		"openai/":               false,
		"/gpt":                  false,
		"openai":                false,
		"open ai/gpt":           false,
		"openai/gpt with space": false,
	}
	for binding, want := range cases {
		if got := isRoleBinding(binding); got != want {
			t.Fatalf("isRoleBinding(%q) = %v, want %v", binding, got, want)
		}
	}
}
