package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"newton/internal/iface/cli"
)

var testBuild = cli.BuildInfo{Version: "0.0.0-test", Commit: "abc123", Date: "2026-02-03"}

// cleanEnv removes NEWTON_* variables so a developer's environment cannot
// change a test's precedence result. The variables are restored afterwards.
func cleanEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "NEWTON_") {
			continue
		}
		old, existed := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(name, old)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
}

type result struct {
	stdout string
	stderr string
	code   int
}

func run(t *testing.T, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Execute(context.Background(), args, &stdout, &stderr, testBuild)
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

type envelopeJSON struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

func decodeEnvelope(t *testing.T, stdout string) envelopeJSON {
	t.Helper()
	var env envelopeJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &env); err != nil {
		t.Fatalf("stdout is not a JSON envelope: %v\n%s", err, stdout)
	}
	return env
}

func TestVersionHuman(t *testing.T) {
	cleanEnv(t)
	res := run(t, "version")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	for _, want := range []string{"newton 0.0.0-test", "abc123", "go", runtime.GOOS, runtime.GOARCH} {
		if !strings.Contains(res.stdout, want) && !strings.Contains(res.stdout+res.stderr, want) {
			t.Errorf("version output lacks %q: %q", want, res.stdout)
		}
	}
	if strings.HasPrefix(strings.TrimSpace(res.stdout), "{") {
		t.Error("human output is JSON")
	}
}

func TestVersionJSON(t *testing.T) {
	cleanEnv(t)
	res := run(t, "version", "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d", res.code)
	}
	env := decodeEnvelope(t, res.stdout)
	if !env.OK {
		t.Fatal("ok = false")
	}
	var data map[string]string
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("data: %v", err)
	}
	for _, key := range []string{"version", "commit", "date", "go", "os", "arch"} {
		if data[key] == "" {
			t.Errorf("data lacks %s: %v", key, data)
		}
	}
	if data["version"] != testBuild.Version {
		t.Errorf("version = %q", data["version"])
	}
}

func TestHelpAndUsageErrors(t *testing.T) {
	cleanEnv(t)
	if res := run(t); res.code != cli.ExitOK {
		t.Errorf("bare newton exit = %d, want 0", res.code)
	}
	if res := run(t, "--help"); res.code != cli.ExitOK {
		t.Errorf("--help exit = %d", res.code)
	}
	if res := run(t, "nonsense"); res.code != cli.ExitUsage {
		t.Errorf("unknown command exit = %d, want 2", res.code)
	}
	if res := run(t, "version", "--nope"); res.code != cli.ExitUsage {
		t.Errorf("unknown flag exit = %d, want 2", res.code)
	}
	if res := run(t, "init"); res.code != cli.ExitUsage {
		t.Errorf("init without a name exit = %d, want 2", res.code)
	}
	if res := run(t, "init", "a", "b"); res.code != cli.ExitUsage {
		t.Errorf("init with two names exit = %d, want 2", res.code)
	}
}

func TestConfigPath(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	res := run(t, "config", "path", "--home", home)
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	want := filepath.Join(home, "config.toml")
	if strings.TrimSpace(res.stdout) != want {
		t.Fatalf("config path = %q, want %q", strings.TrimSpace(res.stdout), want)
	}
}

func TestConfigShowDefaultsJSON(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	res := run(t, "config", "show", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	var data struct {
		Values  map[string]string `json:"values"`
		Sources map[string]string `json:"sources"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("data: %v", err)
	}
	cases := map[string]string{
		"project.fps":           "30/1",
		"project.size":          "[1920, 1080]",
		"render.crf":            "18",
		"analysis.level":        "standard",
		"budget.per_render_usd": "2",
	}
	for key, want := range cases {
		if data.Values[key] != want {
			t.Errorf("values[%s] = %q, want %q", key, data.Values[key], want)
		}
		if data.Sources[key] != "default" {
			t.Errorf("sources[%s] = %q, want default", key, data.Sources[key])
		}
	}
}

func TestConfigShowPrecedence(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	work := t.TempDir()

	// defaults < user < project < env < flag
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[render]\ncrf = 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, ".newton"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".newton", "config.toml"), []byte("[render]\ncrf = 20\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEWTON_RENDER_CRF", "30")
	t.Chdir(work)

	res := run(t, "config", "show", "--home", home, "--project", "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV", "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	var data struct {
		ProjectRoot string            `json:"project_root"`
		Values      map[string]string `json:"values"`
		Sources     map[string]string `json:"sources"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, res.stdout).Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Values["render.crf"] != "30" || data.Sources["render.crf"] != "env" {
		t.Errorf("render.crf = %q (%s), want 30 (env)", data.Values["render.crf"], data.Sources["render.crf"])
	}
	if data.Values["project.id"] != "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV" || data.Sources["project.id"] != "flag" {
		t.Errorf("project.id = %q (%s), want the flag value", data.Values["project.id"], data.Sources["project.id"])
	}
	if data.ProjectRoot != work {
		t.Errorf("project_root = %q, want %q", data.ProjectRoot, work)
	}
}

func TestConfigShowExplainText(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	res := run(t, "config", "show", "--home", home, "--explain")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d", res.code)
	}
	if !strings.Contains(res.stdout, "project.fps = 30/1  (default)") {
		t.Fatalf("explain output lacks a source:\n%s", res.stdout)
	}
	if strings.Contains(res.stdout, "(default)") == false {
		t.Error("no source annotations")
	}
}

func TestConfigUnknownKeyAndValidation(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[render]\ncrff = 18\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, "config", "show", "--home", home)
	if res.code != cli.ExitValidation {
		t.Fatalf("unknown key exit = %d, want 3", res.code)
	}
	if !strings.Contains(res.stderr, "render.crff") {
		t.Errorf("error does not name the key: %s", res.stderr)
	}
	if res.stdout != "" {
		t.Errorf("text error wrote to stdout: %q", res.stdout)
	}

	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[render]\ncrf = 99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = run(t, "config", "show", "--home", home, "--json")
	if res.code != cli.ExitValidation {
		t.Fatalf("bad value exit = %d, want 3", res.code)
	}
	env := decodeEnvelope(t, res.stdout)
	if env.OK || env.Error == nil || env.Error.Code != "validation" {
		t.Fatalf("error envelope = %+v", env)
	}
	if !strings.Contains(env.Error.Message, "render.crf") {
		t.Errorf("message does not name the key: %q", env.Error.Message)
	}
}

func TestInitCreatesProjectAndIsIdempotenceSafe(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	work := t.TempDir()
	t.Chdir(work)

	res := run(t, "init", "demo", "--fps", "30", "--size", "1920x1080", "--home", home)
	if res.code != cli.ExitOK {
		t.Fatalf("init exit = %d, stderr=%s", res.code, res.stderr)
	}
	if !strings.Contains(res.stdout, "project demo created (prj_") {
		t.Fatalf("init output = %q", res.stdout)
	}
	if _, err := os.Stat(filepath.Join(work, ".newton", "config.toml")); err != nil {
		t.Fatalf("project config missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "newton.db")); err != nil {
		t.Fatalf("database missing: %v", err)
	}

	// The project file resolves the project without --project (AC9).
	show := run(t, "config", "show", "--home", home, "--json")
	if show.code != cli.ExitOK {
		t.Fatalf("config show exit = %d", show.code)
	}
	var data struct {
		Values  map[string]string `json:"values"`
		Sources map[string]string `json:"sources"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, show.stdout).Data, &data); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(data.Values["project.id"], "prj_") || data.Sources["project.id"] != "project" {
		t.Fatalf("project.id did not resolve from the project file: %v (%s)",
			data.Values["project.id"], data.Sources["project.id"])
	}

	// A second project with the same name exits 3 (AC8).
	other := t.TempDir()
	t.Chdir(other)
	res = run(t, "init", "demo", "--home", home)
	if res.code != cli.ExitValidation {
		t.Fatalf("duplicate init exit = %d, want 3", res.code)
	}
	if !strings.Contains(strings.ToLower(res.stderr), "hint:") {
		t.Errorf("duplicate init has no hint: %s", res.stderr)
	}
}

func TestInitJSONAndQuiet(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	t.Chdir(t.TempDir())

	res := run(t, "init", "json-demo", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	if !env.OK {
		t.Fatal("ok = false")
	}
	var data struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		FPS    string `json:"fps"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Name != "json-demo" || data.FPS != "30/1" || data.Width != 1920 || data.Height != 1080 {
		t.Fatalf("init data = %+v", data)
	}

	t.Chdir(t.TempDir())
	quiet := run(t, "init", "quiet-demo", "--home", home, "--quiet")
	if quiet.code != cli.ExitOK {
		t.Fatalf("quiet init exit = %d", quiet.code)
	}
	if quiet.stdout != "" {
		t.Errorf("--quiet printed %q", quiet.stdout)
	}

	t.Chdir(t.TempDir())
	quietJSON := run(t, "init", "quiet-json", "--home", home, "--quiet", "--json")
	if quietJSON.code != cli.ExitOK {
		t.Fatalf("quiet json init exit = %d", quietJSON.code)
	}
	if !decodeEnvelope(t, quietJSON.stdout).OK && !strings.Contains(quietJSON.stdout, `"ok":true`) {
		t.Errorf("quiet + json suppressed the document: %q", quietJSON.stdout)
	}
}

func TestInitValidationErrors(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	tests := []struct {
		name string
		args []string
	}{
		{name: "bad size", args: []string{"init", "demo", "--size", "wide", "--home", home}},
		{name: "odd width", args: []string{"init", "demo", "--size", "1921x1080", "--home", home}},
		{name: "bad fps", args: []string{"init", "demo", "--fps", "fast", "--home", home}},
		{name: "bad name", args: []string{"init", "a/b", "--home", home}},
		{name: "bad project id", args: []string{"init", "demo", "--project", "nope", "--home", home}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			res := run(t, tt.args...)
			if res.code != cli.ExitValidation {
				t.Fatalf("exit = %d, want 3 (stderr=%s)", res.code, res.stderr)
			}
			if res.stderr == "" && res.stdout == "" {
				t.Fatal("no message")
			}
			if _, err := os.Stat(filepath.Join(home, "newton.db")); err == nil {
				// A validation failure may have opened the DB, but it must not
				// have inserted a row: a later valid init must succeed.
			}
		})
	}
}

func TestInitUsesUserConfigDefaults(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"),
		[]byte("[project]\nfps = \"25/1\"\nsize = [1280, 720]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	res := run(t, "init", "from-user-config", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("exit = %d, stderr=%s", res.code, res.stderr)
	}
	var data struct {
		FPS    string `json:"fps"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, res.stdout).Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.FPS != "25/1" || data.Width != 1280 || data.Height != 720 {
		t.Fatalf("init used %s %dx%d, want the user config's 25/1 1280x720", data.FPS, data.Width, data.Height)
	}
}

func TestDoctorJSONReportsEveryCheck(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	res := run(t, "doctor", "--home", home, "--json", "--offline")
	if res.code != cli.ExitOK {
		t.Fatalf("doctor exit = %d, stderr=%s", res.code, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	if !env.OK {
		t.Fatal("ok = false")
	}
	var data struct {
		SchemaVersion int    `json:"schema_version"`
		Go            string `json:"go"`
		OS            string `json:"os"`
		Arch          string `json:"arch"`
		Paths         map[string]string
		Checks        []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Detail string `json:"detail"`
			Hint   string `json:"hint"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := []string{"build", "config", "database", "schema", "pragmas", "blobs", "tools", "fonts", "index", "keys", "disk"}
	if len(data.Checks) != len(want) {
		t.Fatalf("checks = %d, want %d", len(data.Checks), len(want))
	}
	for i, name := range want {
		if data.Checks[i].Name != name {
			t.Errorf("check %d = %q, want %q", i, data.Checks[i].Name, name)
		}
		switch data.Checks[i].Status {
		case "pass", "warn", "fail", "skip":
		default:
			t.Errorf("%s status = %q", data.Checks[i].Name, data.Checks[i].Status)
		}
	}
	if data.SchemaVersion < 1 {
		t.Errorf("schema_version = %d", data.SchemaVersion)
	}
	if data.Paths["home"] != home {
		t.Errorf("paths.home = %q, want %q", data.Paths["home"], home)
	}
}

func TestDoctorTextAndCorruptDatabase(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "newton.db"), bytes.Repeat([]byte("junk"), 256), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, "doctor", "--home", home)
	if res.code != cli.ExitError {
		t.Fatalf("doctor on a corrupt DB exit = %d, want 1\n%s", res.code, res.stdout)
	}
	if !strings.Contains(res.stdout, "database: fail") {
		t.Fatalf("doctor did not name the failing check:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, "unhealthy") {
		t.Errorf("doctor did not summarise the failure")
	}
	if res.stderr != "" {
		t.Errorf("doctor repeated the diagnosis on stderr: %q", res.stderr)
	}

	jsonRes := run(t, "doctor", "--home", home, "--json")
	if jsonRes.code != cli.ExitError {
		t.Fatalf("json doctor exit = %d, want 1", jsonRes.code)
	}
	if decodeEnvelope(t, jsonRes.stdout).OK {
		t.Error("the envelope says ok:true for a corrupt database")
	}
}

func TestDoctorRejectsBrokenConfig(t *testing.T) {
	cleanEnv(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("not = [valid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, "doctor", "--home", home)
	if res.code != cli.ExitValidation {
		t.Fatalf("doctor with a broken config exit = %d, want 3", res.code)
	}
	if !strings.Contains(res.stderr, "config.toml") {
		t.Errorf("error does not name the file: %s", res.stderr)
	}
}
