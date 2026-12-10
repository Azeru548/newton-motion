package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/iface/cli"
)

func TestBriefSetAndShowJSONAndHuman(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "brief", "set", "--product", "Newton", "--audience", "designers",
		"--objective", "launch", "--key-message", "Motion from reference",
		"--duration", "2.5", "--format", "9:16", "--visual", "editorial",
		"--constraint", "no price", "--asset", "logo=logo:Newton mark",
		"--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("brief set exit = %d\nstdout=%s\nstderr=%s", res.code, res.stdout, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	var set struct {
		Brief struct {
			Product    string   `json:"product"`
			DurationMS int64    `json:"duration_ms"`
			Format     string   `json:"format"`
			Visual     []string `json:"visual_preferences"`
			Assets     []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} `json:"assets"`
		} `json:"brief"`
		BriefHash string `json:"brief_hash"`
	}
	if err := json.Unmarshal(env.Data, &set); err != nil {
		t.Fatalf("brief data: %v", err)
	}
	if set.Brief.DurationMS != 2500 || set.Brief.Format != "9:16" || len(set.Brief.Assets) != 1 {
		t.Fatalf("brief = %+v", set.Brief)
	}
	if len(set.BriefHash) != 64 {
		t.Fatalf("brief hash = %q", set.BriefHash)
	}

	show := run(t, "brief", "show", "--home", home, "--json")
	if show.code != cli.ExitOK {
		t.Fatalf("brief show exit = %d: %s", show.code, show.stderr)
	}
	var shown struct {
		BriefHash string `json:"brief_hash"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, show.stdout).Data, &shown); err != nil {
		t.Fatalf("shown data: %v", err)
	}
	if shown.BriefHash != set.BriefHash {
		t.Fatalf("shown hash = %q, want %q", shown.BriefHash, set.BriefHash)
	}

	human := run(t, "brief", "show", "--home", home)
	if human.code != cli.ExitOK || !strings.Contains(human.stdout, "Motion from reference") {
		t.Fatalf("human briefly = %d %q", human.code, human.stdout)
	}
}

func TestBriefFileValidation(t *testing.T) {
	home, _ := initProject(t)
	path := filepath.Join(t.TempDir(), "brief.json")
	raw := `{"product":"Newton","audience":"all","objective":"launch","key_message":"one","duration_ms":1000,"format":"1:1"}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("write brief: %v", err)
	}
	res := run(t, "brief", "set", "--file", path, "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("file brief exit = %d: %s", res.code, res.stderr)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"product":"x","command":"rm -rf /"}`), 0o644); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	res = run(t, "brief", "set", "--file", bad, "--home", home, "--json")
	if res.code != cli.ExitValidation {
		t.Fatalf("unknown brief field exit = %d, want validation", res.code)
	}
	if env := decodeEnvelope(t, res.stdout); env.Error == nil || env.Error.Code != "validation" {
		t.Fatalf("unknown field envelope = %s", res.stdout)
	}
	res = run(t, "brief", "set", "--file", path, "--product", "other", "--home", home, "--json")
	if res.code != cli.ExitValidation {
		t.Fatalf("mixed input exit = %d, want validation", res.code)
	}
}

func TestCreativeCommandsWithoutPlannerFailExplicitly(t *testing.T) {
	home, _ := initProject(t)
	res := run(t, "brief", "set", "--product", "Newton", "--audience", "all",
		"--objective", "launch", "--key-message", "one", "--duration", "1", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("brief exit = %d: %s", res.code, res.stderr)
	}
	res = run(t, "direct", "--home", home, "--json")
	if res.code == cli.ExitOK {
		t.Fatal("direct without planner configuration succeeded")
	}
	env := decodeEnvelope(t, res.stdout)
	if env.Error == nil || env.Error.Code != "config" {
		t.Fatalf("direct error = %s", res.stdout)
	}
	res = run(t, "storyboard", "versions", "--home", home, "--json")
	if res.code != cli.ExitOK {
		t.Fatalf("versions exit = %d: %s", res.code, res.stderr)
	}
	var versions []json.RawMessage
	if err := json.Unmarshal(decodeEnvelope(t, res.stdout).Data, &versions); err != nil || len(versions) != 0 {
		t.Fatalf("versions = %d, %v", len(versions), err)
	}
}
