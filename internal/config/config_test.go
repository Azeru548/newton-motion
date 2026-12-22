package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"newton/internal/domain"
)

// writeFile creates a file and its parents.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// projectDir returns a directory containing .newton/config.toml.
func projectDir(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".newton", "config.toml"), content)
	return dir
}

// loadWith loads with an isolated environment and work directory, so no test
// can see the real ~/.newton or the real NEWTON_* variables (AC14).
func loadWith(t *testing.T, opts Options) (Resolved, error) {
	t.Helper()
	if opts.Env == nil {
		opts.Env = []string{}
	}
	if opts.WorkDir == "" {
		opts.WorkDir = t.TempDir()
	}
	return Load(opts)
}

func TestLoadDefaults(t *testing.T) {
	home := t.TempDir()
	got, err := loadWith(t, Options{Home: home})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := Defaults(); !reflect.DeepEqual(got.Config, want) {
		t.Fatalf("Config = %+v, want defaults %+v", got.Config, want)
	}
	if got.ProjectRoot != "" {
		t.Fatalf("ProjectRoot = %q, want empty", got.ProjectRoot)
	}
	if got.Sources["render.crf"] != SourceDefault || got.Sources["project.fps"] != SourceDefault {
		t.Fatalf("Sources = %v, want every key from %q", got.Sources, SourceDefault)
	}

	// 31 default leaves: project.{fps,size}, analysis.{level,proxy_height,
	// scdet_threshold}, asr.{base_url,model,api_key_env,language,timeout_ms},
	// embed.{base_url,model,api_key_env,dim,revision,timeout_ms},
	// llm.{base_url,model,api_key_env,timeout_ms}, index.vector_backend,
	// render.{raster,codec,format,crf,preset,bitrate_kbps,keep_frames,
	// chrome_path}, qa.profile and budget.per_render_usd.
	if len(got.Sources) != 31 {
		t.Fatalf("Sources has %d keys, want 31: %v", len(got.Sources), got.Sources)
	}

	wantPaths := Paths{
		Home:     home,
		Config:   filepath.Join(home, "config.toml"),
		Database: filepath.Join(home, "newton.db"),
		Blobs:    filepath.Join(home, "blobs"),
		Cache:    filepath.Join(home, "cache"),
		Models:   filepath.Join(home, "models"),
	}
	if got.Paths != wantPaths {
		t.Fatalf("Paths = %+v, want %+v", got.Paths, wantPaths)
	}
}

func TestPrecedence(t *testing.T) {
	user := "[render]\ncrf = 20\n"
	project := "[render]\ncrf = 22\n"
	files := func(t *testing.T) string {
		return projectDir(t, project)
	}

	cases := []struct {
		name       string
		user       string
		project    bool
		env        []string
		wantCRF    int
		wantSource string
	}{
		{"defaults", "", false, nil, 18, SourceDefault},
		{"user", user, false, nil, 20, SourceUser},
		{"project over user", user, true, nil, 22, SourceProject},
		{"env over project", user, true, []string{"NEWTON_RENDER_CRF=24"}, 24, SourceEnv},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			if tt.user != "" {
				writeFile(t, filepath.Join(home, "config.toml"), tt.user)
			}
			opts := Options{Home: home, Env: tt.env, WorkDir: t.TempDir()}
			if tt.project {
				opts.WorkDir = files(t)
			}
			got, err := Load(opts)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got.Config.Render.CRF != tt.wantCRF {
				t.Fatalf("render.crf = %d, want %d", got.Config.Render.CRF, tt.wantCRF)
			}
			if source := got.Sources["render.crf"]; source != tt.wantSource {
				t.Fatalf("render.crf source = %q, want %q", source, tt.wantSource)
			}
		})
	}
}

func TestProjectIDFlagWinsOverProjectFile(t *testing.T) {
	fromFile := domain.NewProjectID().String()
	fromFlag := domain.NewProjectID().String()
	workDir := projectDir(t, "[project]\nid = \""+fromFile+"\"\nname = \"demo\"\n")

	got, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: workDir, ProjectID: fromFlag})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Config.Project.ID != fromFlag {
		t.Fatalf("project.id = %q, want the --project value %q", got.Config.Project.ID, fromFlag)
	}
	if got.Sources["project.id"] != SourceFlag {
		t.Fatalf("project.id source = %q, want %q", got.Sources["project.id"], SourceFlag)
	}
}

func TestProjectIDFromFileAndDiscovery(t *testing.T) {
	id := domain.NewProjectID().String()
	root := projectDir(t, "[project]\nid = \""+id+"\"\nname = \"demo\"\n")
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: deep})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Config.Project.ID != id {
		t.Fatalf("project.id = %q, want %q", got.Config.Project.ID, id)
	}
	if got.Sources["project.id"] != SourceProject {
		t.Fatalf("project.id source = %q, want %q", got.Sources["project.id"], SourceProject)
	}
	if got.ProjectRoot != filepath.Clean(root) {
		t.Fatalf("ProjectRoot = %q, want %q", got.ProjectRoot, filepath.Clean(root))
	}
}

func TestConfigPathOverridesUserConfigOnly(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), "[render]\ncrf = 20\n")
	alt := filepath.Join(t.TempDir(), "alt.toml")
	writeFile(t, alt, "[render]\ncrf = 30\n")
	project := projectDir(t, "")

	got, err := loadWith(t, Options{Home: home, ConfigPath: alt, WorkDir: project})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Config.Render.CRF != 30 {
		t.Fatalf("render.crf = %d, want 30 from --config", got.Config.Render.CRF)
	}
	if got.Paths.Config != alt {
		t.Fatalf("Paths.Config = %q, want %q", got.Paths.Config, alt)
	}
	if got.ProjectRoot == "" {
		t.Fatal("--config must not suppress project discovery")
	}
}

func TestConfigPathMustExist(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.toml")
	_, err := loadWith(t, Options{Home: t.TempDir(), ConfigPath: missing})
	if !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("err = %v, want a config error", err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("error %q does not name %s", err, missing)
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		wantKey string
	}{
		{"misspelled field", "[render]\nkeep_frame = true\n", "render.keep_frame"},
		{"unknown table", "[license]\nkey = \"x\"\n", "license"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dir := projectDir(t, tt.config)
			_, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: dir})
			if !errors.Is(err, domain.ErrConfig) {
				t.Fatalf("err = %v, want a config error", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.wantKey) {
				t.Fatalf("error %q does not name the key %q", msg, tt.wantKey)
			}
			projectPath := filepath.Join(dir, ".newton", "config.toml")
			if !strings.Contains(msg, projectPath) {
				t.Fatalf("error %q does not name the file %s", msg, projectPath)
			}
			var typed *domain.Error
			if !errors.As(err, &typed) || !strings.Contains(typed.Hint, "spelling") {
				t.Fatalf("error %v has no hint about spelling", err)
			}
		})
	}
}

func TestUnknownKeysAllReported(t *testing.T) {
	dir := projectDir(t, "[render]\nkeep_frame = true\nrastr = \"svg\"\n")
	_, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: dir})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, key := range []string{"render.keep_frame", "render.rastr"} {
		if !strings.Contains(err.Error(), key) {
			t.Fatalf("error %q does not name %q", err, key)
		}
	}
}

func TestWrongTypeNamesFileAndKey(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		want    string
		problem string
	}{
		{"integer field as string", "[render]\ncrf = \"18\"\n", "render.crf", "expected an integer, got string"},
		{"string field as integer", "[project]\nfps = 30\n", "project.fps", "expected a string, got integer"},
		{"size not a pair", "[project]\nsize = [1920]\n", "project.size", "exactly two integers"},
		{"size with float", "[project]\nsize = [1920, 1080.5]\n", "project.size", "two integers"},
		{"boolean as string", "[render]\nkeep_frames = \"no\"\n", "render.keep_frames", "expected true or false"},
		{"table as scalar", "render = 5\n", "render", "expected a table"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dir := projectDir(t, tt.config)
			_, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: dir})
			if !errors.Is(err, domain.ErrConfig) {
				t.Fatalf("err = %v, want a config error", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.want) {
				t.Fatalf("error %q does not name the key %q", msg, tt.want)
			}
			if !strings.Contains(msg, tt.problem) {
				t.Fatalf("error %q does not explain %q", msg, tt.problem)
			}
			if !strings.Contains(msg, filepath.Join(dir, ".newton", "config.toml")) {
				t.Fatalf("error %q does not name the file", msg)
			}
		})
	}
}

func TestSyntaxErrorNamesFile(t *testing.T) {
	dir := projectDir(t, "[render\ncrf = 18\n")
	_, err := loadWith(t, Options{Home: t.TempDir(), WorkDir: dir})
	if !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("err = %v, want a config error", err)
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, ".newton", "config.toml")) {
		t.Fatalf("error %q does not name the file", err)
	}
}

func TestExplain(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), "[render]\ncrf = 20\n")
	got, err := loadWith(t, Options{Home: home, Env: []string{"NEWTON_RENDER_CRF=24"}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	entries := got.Explain()
	if len(entries) != len(got.Sources) {
		t.Fatalf("Explain returned %d entries for %d sources", len(entries), len(got.Sources))
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Key >= entries[i].Key {
			t.Fatalf("Explain is not sorted: %q before %q", entries[i-1].Key, entries[i].Key)
		}
	}
	byKey := make(map[string]Entry, len(entries))
	for _, e := range entries {
		byKey[e.Key] = e
	}
	if e := byKey["render.crf"]; e.Value != "24" || e.Source != SourceEnv {
		t.Fatalf("render.crf = %+v, want value 24 from env", e)
	}
	if e := byKey["project.fps"]; e.Value != "30/1" || e.Source != SourceDefault {
		t.Fatalf("project.fps = %+v, want 30/1 from default", e)
	}
	if e := byKey["project.size"]; e.Value != "[1920, 1080]" {
		t.Fatalf("project.size = %+v, want [1920, 1080]", e)
	}
}

func TestExplainZeroResolved(t *testing.T) {
	if entries := (Resolved{}).Explain(); len(entries) != 0 {
		t.Fatalf("Explain on a zero Resolved = %v, want none", entries)
	}
}

func TestNewtonHomeIsolatesState(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), "[render]\ncrf = 40\n")

	got, err := loadWith(t, Options{Env: []string{"NEWTON_HOME=" + home}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Paths.Home != home {
		t.Fatalf("Paths.Home = %q, want %q", got.Paths.Home, home)
	}
	if got.Config.Render.CRF != 40 {
		t.Fatalf("render.crf = %d, want 40 from NEWTON_HOME config", got.Config.Render.CRF)
	}
	if strings.Contains(got.Paths.Database, ".newton") {
		t.Fatalf("Paths.Database = %q leaks the real home", got.Paths.Database)
	}
}

func TestFlagBeatsEnvForHome(t *testing.T) {
	flagged := t.TempDir()
	fromEnv := t.TempDir()
	got, err := loadWith(t, Options{Home: flagged, Env: []string{"NEWTON_HOME=" + fromEnv}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Paths.Home != flagged {
		t.Fatalf("Paths.Home = %q, want the --home value %q", got.Paths.Home, flagged)
	}
}

func TestDefaultsAreComplete(t *testing.T) {
	cfg := Defaults()
	if cfg.Project.FPS != "30/1" {
		t.Fatalf("project.fps = %q", cfg.Project.FPS)
	}
	if cfg.Project.Size != [2]int{1920, 1080} {
		t.Fatalf("project.size = %v", cfg.Project.Size)
	}
	if cfg.Analysis.Level != LevelStandard || cfg.Analysis.ProxyHeight != 720 || cfg.Analysis.ScdetThreshold != 12 {
		t.Fatalf("analysis = %+v", cfg.Analysis)
	}
	if cfg.Index.VectorBackend != VectorExact {
		t.Fatalf("index.vector_backend = %q", cfg.Index.VectorBackend)
	}
	if cfg.Render.Raster != RasterCanvas || cfg.Render.CRF != 18 || cfg.Render.KeepFrames {
		t.Fatalf("render = %+v", cfg.Render)
	}
	if cfg.Budget.PerRenderUSD != 2.00 {
		t.Fatalf("budget.per_render_usd = %v", cfg.Budget.PerRenderUSD)
	}
	if rate, err := cfg.Project.Rate(); err != nil || rate.String() != "30/1" {
		t.Fatalf("Project.Rate() = %v, %v", rate, err)
	}
}
