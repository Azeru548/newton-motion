package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/domain"
)

func TestMergeKeepsLowerLayers(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"),
		"[render]\nraster = \"chrome\"\n\n[roles]\nplan = \"openai/gpt\"\n")
	dir := projectDir(t,
		"[render]\ncrf = 22\n\n[roles]\ncaption = \"local/qwen\"\n")

	got, err := loadWith(t, Options{Home: home, WorkDir: dir})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Tables merge, so the user's raster survives a project layer that only
	// touches crf.
	if got.Config.Render.Raster != RasterChrome {
		t.Fatalf("render.raster = %q, want chrome from the user layer", got.Config.Render.Raster)
	}
	if got.Config.Render.CRF != 22 {
		t.Fatalf("render.crf = %d, want 22 from the project layer", got.Config.Render.CRF)
	}
	if got.Sources["render.raster"] != SourceUser || got.Sources["render.crf"] != SourceProject {
		t.Fatalf("Sources = %v", got.Sources)
	}
	// Map entries are tracked individually, not as one "roles" blob.
	want := map[string]string{"plan": "openai/gpt", "caption": "local/qwen"}
	for role, binding := range want {
		if got.Config.Roles[role] != binding {
			t.Fatalf("roles.%s = %q, want %q", role, got.Config.Roles[role], binding)
		}
	}
	if got.Sources["roles.plan"] != SourceUser || got.Sources["roles.caption"] != SourceProject {
		t.Fatalf("role sources = %v", got.Sources)
	}
}

func TestMergeReplacesArrays(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), "[project]\nsize = [1280, 720]\n")
	dir := projectDir(t, "[project]\nsize = [640, 480]\n")

	got, err := loadWith(t, Options{Home: home, WorkDir: dir})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Config.Project.Size != [2]int{640, 480} {
		t.Fatalf("project.size = %v, want the project layer's [640 480] (arrays replace, never merge)",
			got.Config.Project.Size)
	}
	if got.Sources["project.size"] != SourceProject {
		t.Fatalf("project.size source = %q", got.Sources["project.size"])
	}
}

func TestEnvLayerParsesTypes(t *testing.T) {
	cases := []struct {
		name  string
		env   []string
		check func(t *testing.T, cfg Config)
	}{
		{"rate stays a string and is parsed by domain", []string{"NEWTON_PROJECT_FPS=29.97"},
			func(t *testing.T, cfg Config) {
				if cfg.Project.FPS != "29.97" {
					t.Fatalf("project.fps = %q", cfg.Project.FPS)
				}
				rate, err := cfg.Project.Rate()
				if err != nil || rate.String() != "2997/100" {
					t.Fatalf("rate = %v, %v", rate, err)
				}
			}},
		{"size uses WxH", []string{"NEWTON_PROJECT_SIZE=1280x720"},
			func(t *testing.T, cfg Config) {
				if cfg.Project.Size != [2]int{1280, 720} {
					t.Fatalf("project.size = %v", cfg.Project.Size)
				}
			}},
		{"integer", []string{"NEWTON_ANALYSIS_PROXY_HEIGHT=1080"},
			func(t *testing.T, cfg Config) {
				if cfg.Analysis.ProxyHeight != 1080 {
					t.Fatalf("proxy_height = %d", cfg.Analysis.ProxyHeight)
				}
			}},
		{"boolean true", []string{"NEWTON_RENDER_KEEP_FRAMES=true"},
			func(t *testing.T, cfg Config) {
				if !cfg.Render.KeepFrames {
					t.Fatal("keep_frames = false, want true")
				}
			}},
		{"boolean 1", []string{"NEWTON_RENDER_KEEP_FRAMES=1"},
			func(t *testing.T, cfg Config) {
				if !cfg.Render.KeepFrames {
					t.Fatal("keep_frames = false, want true")
				}
			}},
		{"float", []string{"NEWTON_BUDGET_PER_RENDER_USD=0.25"},
			func(t *testing.T, cfg Config) {
				if cfg.Budget.PerRenderUSD != 0.25 {
					t.Fatalf("per_render_usd = %v", cfg.Budget.PerRenderUSD)
				}
			}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got, err := loadWith(t, Options{Home: t.TempDir(), Env: tt.env})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			tt.check(t, got.Config)
		})
	}

	got, err := loadWith(t, Options{Home: t.TempDir(), Env: []string{"NEWTON_PROJECT_SIZE=1280x720"}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if source := got.Sources["project.size"]; source != SourceEnv {
		t.Fatalf("project.size source = %q, want env", source)
	}
}

func TestEnvUnparseableNamesVariableAndShape(t *testing.T) {
	cases := []struct {
		name     string
		env      []string
		wantVar  string
		wantHint string
	}{
		{"integer", []string{"NEWTON_RENDER_CRF=high"}, "NEWTON_RENDER_CRF", "an integer"},
		{"boolean", []string{"NEWTON_RENDER_KEEP_FRAMES=maybe"}, "NEWTON_RENDER_KEEP_FRAMES", "true or false"},
		{"size without separator", []string{"NEWTON_PROJECT_SIZE=1920"}, "NEWTON_PROJECT_SIZE", "WxH"},
		{"size non-integer", []string{"NEWTON_PROJECT_SIZE=hd"}, "NEWTON_PROJECT_SIZE", "WxH"},
		{"float", []string{"NEWTON_BUDGET_PER_RENDER_USD=cheap"}, "NEWTON_BUDGET_PER_RENDER_USD", "a number"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadWith(t, Options{Home: t.TempDir(), Env: tt.env})
			if !errors.Is(err, domain.ErrConfig) {
				t.Fatalf("err = %v, want a config error", err)
			}
			var typed *domain.Error
			if !errors.As(err, &typed) {
				t.Fatalf("err = %v, want a *domain.Error", err)
			}
			if !strings.Contains(err.Error(), tt.wantVar) {
				t.Fatalf("error %q does not name %s", err, tt.wantVar)
			}
			if !strings.Contains(typed.Hint, tt.wantHint) {
				t.Fatalf("hint = %q, want it to mention %q", typed.Hint, tt.wantHint)
			}
		})
	}
}

func TestEnvIgnoresUnmappedNewtonVariables(t *testing.T) {
	home := t.TempDir()
	got, err := loadWith(t, Options{
		// Home comes from NEWTON_HOME, which is a control variable, not a key.
		Env: []string{
			"NEWTON_HOME=" + home,
			"NEWTON_PROJECT=demo",
			"NEWTON_RENDER_UNKNOWN=1",
			"PATH=/usr/bin",
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Paths.Home != home {
		t.Fatalf("Paths.Home = %q, want %q", got.Paths.Home, home)
	}
	if want := Defaults(); got.Config.Render.CRF != want.Render.CRF || got.Config.Budget.PerRenderUSD != want.Budget.PerRenderUSD {
		t.Fatalf("Config = %+v, want untouched defaults", got.Config)
	}
}

func TestEnvValidationStillApplies(t *testing.T) {
	_, err := loadWith(t, Options{Home: t.TempDir(), Env: []string{"NEWTON_RENDER_CRF=99"}})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want a validation error", err)
	}
	if !strings.Contains(err.Error(), "render.crf") {
		t.Fatalf("error %q does not name render.crf", err)
	}
}

func TestReadEnv(t *testing.T) {
	env, err := readEnv([]string{"A=1", "B=two=three", "A=4"})
	if err != nil {
		t.Fatalf("readEnv: %v", err)
	}
	if env["A"] != "4" {
		t.Fatalf("A = %q, want the last entry", env["A"])
	}
	if env["B"] != "two=three" {
		t.Fatalf("B = %q, want the value split on the first =", env["B"])
	}

	if _, err := readEnv([]string{"NOEQUALS"}); !errors.Is(err, domain.ErrInternal) {
		t.Fatalf("err = %v, want an internal error for a malformed entry", err)
	}
}

func TestEnvNameMapping(t *testing.T) {
	cases := map[string]string{
		"render.crf":            "NEWTON_RENDER_CRF",
		"analysis.proxy_height": "NEWTON_ANALYSIS_PROXY_HEIGHT",
		"budget.per_render_usd": "NEWTON_BUDGET_PER_RENDER_USD",
		"index.vector_backend":  "NEWTON_INDEX_VECTOR_BACKEND",
	}
	for path, want := range cases {
		if got := envName(path); got != want {
			t.Fatalf("envName(%q) = %q, want %q", path, got, want)
		}
	}
}
