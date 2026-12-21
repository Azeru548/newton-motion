package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIOrchestrationAgentHelper(t *testing.T) {
	if os.Getenv("GO_WANT_CLI_ORCH_AGENT") != "1" {
		return
	}
	if err := os.WriteFile("hero.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
		fmt.Fprint(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print("orchestration-ok")
	os.Exit(0)
}

func TestOrchestrateCLISubmitRunAccept(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()
	workspace := t.TempDir()
	configPath := filepath.Join(home, "config.toml")
	config := fmt.Sprintf(`
[agents.fake]
kind = "command"
executable = %q
args = ["-test.run=TestCLIOrchestrationAgentHelper"]
env = { GO_WANT_CLI_ORCH_AGENT = "1" }
timeout_ms = 5000
task_types = ["asset.create"]
`, os.Args[0])
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Chdir(projectDir)

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		full := append([]string{"--config", configPath, "--home", home, "--json"}, args...)
		code := Execute(context.Background(), full, &stdout, &stderr, BuildInfo{Version: "test"})
		return code, stdout.String(), stderr.String()
	}

	if code, out, errOut := run("orchestrate", "types"); code != 0 || !strings.Contains(out, "asset.create") {
		t.Fatalf("types exit=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := run("init", "demo"); code != 0 || !strings.Contains(out, `"id"`) {
		t.Fatalf("init exit=%d out=%s err=%s", code, out, errOut)
	}
	inputPath := filepath.Join(home, "input.json")
	input := `{"instructions":"Create a hero SVG","asset_id":"hero","asset_kind":"image","expected_files":["hero.svg"]}`
	if err := os.WriteFile(inputPath, []byte(input), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	code, out, errOut := run("orchestrate", "submit", "--type", "asset.create", "--input", inputPath,
		"--workspace", workspace, "--title", "CLI hero", "--retry-on", "exit")
	if code != 0 {
		t.Fatalf("submit exit=%d out=%s err=%s", code, out, errOut)
	}
	var submitEnvelope struct {
		OK   bool `json:"ok"`
		Data struct {
			ID       string `json:"id"`
			Status   string `json:"status"`
			Selected string `json:"selected"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &submitEnvelope); err != nil {
		t.Fatalf("decode submit: %v (%s)", err, out)
	}
	if !submitEnvelope.OK || submitEnvelope.Data.ID == "" || submitEnvelope.Data.Status != "pending" || submitEnvelope.Data.Selected != "fake" {
		t.Fatalf("submit envelope = %+v", submitEnvelope)
	}
	taskID := submitEnvelope.Data.ID

	code, out, errOut = run("orchestrate", "run", taskID)
	if code != 0 || !strings.Contains(out, `"status":"awaiting_approval"`) {
		t.Fatalf("run exit=%d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "assets")); !os.IsNotExist(err) {
		t.Fatalf("assets directory exists before acceptance: %v", err)
	}
	code, out, errOut = run("orchestrate", "pending")
	if code != 0 || !strings.Contains(out, taskID) {
		t.Fatalf("pending exit=%d out=%s err=%s", code, out, errOut)
	}
	code, _, errOut = run("orchestrate", "accept", taskID)
	if code != ExitValidation {
		t.Fatalf("accept without actor exit=%d err=%s, want %d", code, errOut, ExitValidation)
	}
	code, out, errOut = run("orchestrate", "accept", taskID, "--actor", "human:cli", "--notes", "ok")
	if code != 0 || !strings.Contains(out, `"status":"accepted"`) {
		t.Fatalf("accept exit=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = run("orchestrate", "artifacts")
	if code != 0 || !strings.Contains(out, `"asset_id":"hero"`) || !strings.Contains(out, "hero.svg") {
		t.Fatalf("artifacts exit=%d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "assets")); err != nil {
		t.Fatalf("installed asset directory: %v", err)
	}
	code, out, errOut = run("orchestrate", "show", taskID)
	if code != 0 || !strings.Contains(out, `"status":"accepted"`) || !strings.Contains(out, "accepted") {
		t.Fatalf("show exit=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = run("orchestrate", "history", taskID)
	if code != 0 || !strings.Contains(out, `"kind":"awaiting_approval"`) {
		t.Fatalf("history exit=%d out=%s err=%s", code, out, errOut)
	}
}
