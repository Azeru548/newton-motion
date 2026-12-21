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

// TestCLIAgentHelper is the child process used by the end-to-end CLI test.
func TestCLIAgentHelper(t *testing.T) {
	if os.Getenv("GO_WANT_CLI_AGENT") != "1" {
		return
	}
	fmt.Print("cli-ok")
	os.Exit(0)
}

func TestAgentRunCLIProducesAuditRecord(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	configPath := filepath.Join(home, "config.toml")
	config := fmt.Sprintf(`
[agents.fake]
kind = "command"
executable = %q
args = ["-test.run=TestCLIAgentHelper"]
env = { GO_WANT_CLI_AGENT = "1" }
timeout_ms = 5000
`, os.Args[0])
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), []string{
		"--config", configPath, "--home", home, "--json",
		"agent", "run", "--name", "fake", "--workspace", workspace,
		"--task", "say hello",
	}, &stdout, &stderr, BuildInfo{Version: "test"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), `"status":"succeeded"`) ||
		!strings.Contains(stdout.String(), `"stdout":"cli-ok"`) {
		t.Fatalf("stdout = %s", stdout.String())
	}
	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			RecordPath string `json:"record_path"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if !envelope.OK || envelope.Data.RecordPath == "" {
		t.Fatalf("envelope = %+v", envelope)
	}
	if _, err := os.Stat(envelope.Data.RecordPath); err != nil {
		t.Fatalf("record path: %v", err)
	}
}
