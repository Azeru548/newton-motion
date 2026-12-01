//go:build cli_e2e

// End-to-end test of the built binary (`go test -tags cli_e2e ./cmd/newton`).
// It is opt-in because it compiles and executes the real command, which is the
// only place exit codes, stream separation and the stored database are
// observed together (plan §11.1, integration layer).
package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	name := "newton"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

type runResult struct {
	stdout, stderr string
	code           int
}

func runBinary(t *testing.T, bin, home, dir string, args ...string) runResult {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NEWTON_HOME="+home)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v", args, err)
	}
	return runResult{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func TestBinaryInitThenDoctor(t *testing.T) {
	bin := buildBinary(t)
	home := t.TempDir()
	work := t.TempDir()

	init := runBinary(t, bin, home, work, "init", "demo", "--fps", "30", "--size", "1920x1080")
	if init.code != 0 {
		t.Fatalf("init exit = %d\nstdout: %s\nstderr: %s", init.code, init.stdout, init.stderr)
	}
	if !strings.Contains(init.stdout, "project demo created (prj_") {
		t.Fatalf("init output = %q", init.stdout)
	}
	if _, err := os.Stat(filepath.Join(home, "newton.db")); err != nil {
		t.Fatalf("database was not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, ".newton", "config.toml")); err != nil {
		t.Fatalf("project file was not created: %v", err)
	}

	doctor := runBinary(t, bin, home, work, "doctor", "--offline", "--json")
	if doctor.code != 0 {
		t.Fatalf("doctor exit = %d\nstdout: %s\nstderr: %s", doctor.code, doctor.stdout, doctor.stderr)
	}
	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			SchemaVersion int `json:"schema_version"`
			Checks        []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(doctor.stdout), &envelope); err != nil {
		t.Fatalf("doctor stdout is not JSON: %v\n%s", err, doctor.stdout)
	}
	if !envelope.OK || envelope.Data.SchemaVersion < 1 {
		t.Fatalf("doctor report = %+v", envelope)
	}
	if len(envelope.Data.Checks) != 11 {
		t.Fatalf("doctor reported %d checks, want 11", len(envelope.Data.Checks))
	}

	// AC8: the second init of the same name exits 3.
	again := runBinary(t, bin, home, t.TempDir(), "init", "demo")
	if again.code != 3 {
		t.Fatalf("duplicate init exit = %d, want 3\nstderr: %s", again.code, again.stderr)
	}
	if !strings.Contains(strings.ToLower(again.stderr), "hint:") {
		t.Errorf("duplicate init has no hint: %s", again.stderr)
	}

	// AC9: config resolves the project from the file, without --project.
	show := runBinary(t, bin, home, work, "config", "show", "--json")
	if show.code != 0 {
		t.Fatalf("config show exit = %d\nstderr: %s", show.code, show.stderr)
	}
	var view struct {
		Data struct {
			Sources map[string]string `json:"sources"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(show.stdout), &view); err != nil {
		t.Fatalf("config show is not JSON: %v", err)
	}
	if view.Data.Sources["project.id"] != "project" {
		t.Fatalf("project.id source = %q, want project", view.Data.Sources["project.id"])
	}
}

func TestBinaryUnknownCommandExitsTwo(t *testing.T) {
	bin := buildBinary(t)
	res := runBinary(t, bin, t.TempDir(), t.TempDir(), "nonsense")
	if res.code != 2 {
		t.Fatalf("unknown command exit = %d, want 2", res.code)
	}
	if res.stdout != "" {
		t.Errorf("usage error wrote to stdout: %q", res.stdout)
	}
}
