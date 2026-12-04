package cli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/iface/cli"
)

func initProject(t *testing.T) (home, work string) {
	t.Helper()
	cleanEnv(t)
	home = t.TempDir()
	work = t.TempDir()
	t.Chdir(work)
	if res := run(t, "init", "demo", "--home", home, "--json"); res.code != cli.ExitOK {
		t.Fatalf("init exit = %d, stderr=%s", res.code, res.stderr)
	}
	return home, work
}

func TestRefListEmptyProject(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "ref", "list", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("ref list exit = %d, stderr=%s", res.code, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	if !env.OK {
		t.Fatalf("ok = false: %s", res.stdout)
	}
	var refs []json.RawMessage
	if err := json.Unmarshal(env.Data, &refs); err != nil {
		t.Fatalf("data is not a reference list: %v", err)
	}
	if len(refs) != 0 {
		t.Fatalf("refs = %d, want 0", len(refs))
	}
}

func TestSearchEmptyProject(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "search", "pan left", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("search exit = %d, stderr=%s", res.code, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	var data struct {
		Candidates int `json:"candidates"`
		Returned   int `json:"returned"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("data: %v", err)
	}
	if data.Candidates != 0 || data.Returned != 0 {
		t.Fatalf("search = %+v, want no candidates", data)
	}
}

func TestRefAddMissingFileIsValidation(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "ref", "add", filepath.Join(t.TempDir(), "missing.mp4"), "--home", home)
	if res.code != cli.ExitValidation {
		t.Fatalf("exit = %d, want %d\nstdout=%s\nstderr=%s", res.code, cli.ExitValidation, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "does not exist") {
		t.Fatalf("stderr does not explain the missing file: %q", res.stderr)
	}
}

func TestAnalyzeUnknownStageIsValidation(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "analyze", "ref_01ARZ3NDEKTSV4RRFFQ69G5FAV", "--stage", "nonsense", "--home", home)
	if res.code != cli.ExitValidation {
		t.Fatalf("exit = %d, want %d\nstderr=%s", res.code, cli.ExitValidation, res.stderr)
	}
}

func TestSearchRejectsNonNumericDuration(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "search", "--min-duration", "soon", "--home", home)
	if res.code != cli.ExitUsage {
		t.Fatalf("exit = %d, want %d", res.code, cli.ExitUsage)
	}
}
