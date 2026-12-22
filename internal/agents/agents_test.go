package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newton/internal/config"
	"newton/internal/obs"
	"newton/internal/ports"
)

// TestAgentHelperProcess is a real child process for the execution tests. It
// only acts when the test sets GO_WANT_AGENT_HELPER, so a normal `go test` run
// simply returns.
func TestAgentHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_AGENT_HELPER") != "1" {
		return
	}
	switch os.Getenv("AGENT_HELPER_MODE") {
	case "fail":
		fmt.Fprint(os.Stderr, "boom")
		os.Exit(7)
	case "big":
		fmt.Print(strings.Repeat("x", 1000))
	case "sleep":
		time.Sleep(5 * time.Second)
	case "args":
		fmt.Print(strings.Join(os.Args, "|"))
	case "env":
		fmt.Printf("injected=%s provider=%s cwd=%s",
			os.Getenv("AGENT_ECHO"), os.Getenv("OPENAI_API_KEY"), mustGetwd())
	case "json":
		fmt.Println(`{"type":"text","part":{"text":"hello "}}`)
		fmt.Println(`{"type":"text","part":{"text":"world"}}`)
	default:
		fmt.Print("hello")
	}
	os.Exit(0)
}

func mustGetwd() string {
	dir, _ := os.Getwd()
	return dir
}

func helperInvocation(mode string, max int64) invocation {
	env := map[string]string{"GO_WANT_AGENT_HELPER": "1", "AGENT_HELPER_MODE": mode}
	return invocation{
		Executable: os.Args[0],
		Args:       []string{"-test.run=TestAgentHelperProcess"},
		Env:        env,
		MaxOutput:  max,
	}
}

func TestRunProcessSuccessAndExitCode(t *testing.T) {
	out, err := runProcess(context.Background(), helperInvocation("ok", 1024))
	if err != nil {
		t.Fatalf("runProcess: %v", err)
	}
	if out.ExitCode != 0 || out.Stdout != "hello" || out.Stderr != "" {
		t.Fatalf("result = %+v", out)
	}

	out, err = runProcess(context.Background(), helperInvocation("fail", 1024))
	if err != nil {
		t.Fatalf("runProcess fail: %v", err)
	}
	if out.ExitCode != 7 || out.Stderr != "boom" {
		t.Fatalf("result = %+v", out)
	}
}

func TestRunProcessBoundsOutput(t *testing.T) {
	out, err := runProcess(context.Background(), helperInvocation("big", 64))
	if err != nil {
		t.Fatalf("runProcess: %v", err)
	}
	if !out.OutLimit || len(out.Stdout) != 64 {
		t.Fatalf("truncated=%v len=%d", out.OutLimit, len(out.Stdout))
	}
}

func TestRunProcessTimeoutAndCancellation(t *testing.T) {
	start := time.Now()
	out, err := runProcess(context.Background(), invocation{
		Executable: os.Args[0], Args: []string{"-test.run=TestAgentHelperProcess"},
		Env:     map[string]string{"GO_WANT_AGENT_HELPER": "1", "AGENT_HELPER_MODE": "sleep"},
		Timeout: 150 * time.Millisecond, MaxOutput: 1024,
	})
	if err != nil {
		t.Fatalf("timeout: %v", err)
	}
	if !out.TimedOut || time.Since(start) > 3*time.Second {
		t.Fatalf("timed_out=%v elapsed=%s", out.TimedOut, time.Since(start))
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	out, err = runProcess(ctx, invocation{
		Executable: os.Args[0], Args: []string{"-test.run=TestAgentHelperProcess"},
		Env:       map[string]string{"GO_WANT_AGENT_HELPER": "1", "AGENT_HELPER_MODE": "sleep"},
		MaxOutput: 1024,
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if !out.Canceled {
		t.Fatalf("canceled = false, result=%+v", out)
	}
}

func TestAgentEnvironmentIsControlled(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "must-not-leak")
	out, err := runProcess(context.Background(), invocation{
		Executable: os.Args[0], Args: []string{"-test.run=TestAgentHelperProcess"},
		Env: map[string]string{
			"GO_WANT_AGENT_HELPER": "1", "AGENT_HELPER_MODE": "env",
			"AGENT_ECHO": "visible",
		},
		Dir: t.TempDir(), MaxOutput: 2048,
	})
	if err != nil {
		t.Fatalf("runProcess: %v", err)
	}
	if !strings.Contains(out.Stdout, "injected=visible") {
		t.Fatalf("injected env missing: %q", out.Stdout)
	}
	if strings.Contains(out.Stdout, "must-not-leak") {
		t.Fatalf("provider key leaked: %q", out.Stdout)
	}
}

func TestWorkspaceBoundary(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	if _, err := ValidateWorkspace(workspace, home); err != nil {
		t.Fatalf("valid workspace: %v", err)
	}
	if _, err := ValidateWorkspace(home, home); err == nil {
		t.Fatal("state directory accepted as workspace")
	}
	if _, err := ValidateWorkspace(filepath.Dir(home), home); err == nil {
		t.Fatal("workspace containing state directory accepted")
	}
	if _, err := ValidateWorkspace("/", home); err == nil {
		t.Fatal("filesystem root accepted")
	}
}

func TestRegistryRunsCommandAgentAndRecords(t *testing.T) {
	cfg := config.Defaults()
	cfg.Agents = map[string]config.AgentConfig{
		"fake": {
			Kind: "command", Executable: os.Args[0],
			Args: []string{"-test.run=TestAgentHelperProcess"},
			Env:  map[string]string{"GO_WANT_AGENT_HELPER": "1"}, TimeoutMS: 10000,
		},
	}
	home := t.TempDir()
	reg, err := New(cfg, home)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	workspace := t.TempDir()
	result, err := reg.Run(context.Background(), "fake", ports.AgentTask{
		Task: "say hello", Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != ports.AgentSucceeded || result.Stdout != "hello" {
		t.Fatalf("result = %+v", result)
	}
	if result.RunID != "" {
		t.Fatalf("registry should not invent a run id: %q", result.RunID)
	}
	if len(result.EnvKeys) != 1 || result.EnvKeys[0] != "GO_WANT_AGENT_HELPER" {
		t.Fatalf("env keys = %v", result.EnvKeys)
	}
}

func TestRegistryOpenCodeInvocationAndEvents(t *testing.T) {
	cfg := config.Defaults()
	cfg.Agents = map[string]config.AgentConfig{
		"oc": {
			Kind: "opencode", Executable: os.Args[0],
			Args: []string{"-test.run=TestAgentHelperProcess"},
			Env:  map[string]string{"GO_WANT_AGENT_HELPER": "1", "AGENT_HELPER_MODE": "args"},
		},
	}
	reg, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	workspace := t.TempDir()
	result, err := reg.Run(context.Background(), "oc", ports.AgentTask{
		Task: "do work", Workspace: workspace, Model: "provider/model",
		Permission: ports.AgentWorkspaceWrite,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{"run", "--format", "json", "--dir", workspace, "-m", "provider/model", "do work"} {
		if !strings.Contains(result.Stdout, want) {
			t.Fatalf("args missing %q: %s", want, result.Stdout)
		}
	}
}

// TestOpenCodeLiveIntegration exercises a real OpenCode CLI process. It is
// opt-in because it needs the executable and network access to a model.
// Set NEWTON_TEST_OPENCODE to the absolute opencode path to run it.
func TestOpenCodeLiveIntegration(t *testing.T) {
	exe := os.Getenv("NEWTON_TEST_OPENCODE")
	if exe == "" {
		t.Skip("set NEWTON_TEST_OPENCODE to the OpenCode executable to run the live test")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := config.Defaults()
	cfg.Agents = map[string]config.AgentConfig{
		"opencode": {
			Kind: "opencode", Executable: exe, AutoApprove: true,
			TimeoutMS: 90000, MaxOutputBytes: 4 << 20,
		},
	}
	reg, err := New(cfg, home)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	workspace := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	result, err := reg.Run(ctx, "opencode", ports.AgentTask{
		Task:      "Create a file named agent-proof.txt in the current directory containing exactly: newton-opencode-live\nThen reply with exactly: done",
		Workspace: workspace, Permission: ports.AgentWorkspaceWrite,
		Timeout: 90 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != ports.AgentSucceeded {
		t.Fatalf("status = %s, error=%s, stderr=%s", result.Status, result.Error, result.Stderr)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "agent-proof.txt"))
	if err != nil {
		t.Fatalf("agent did not create workspace file: %v", err)
	}
	if strings.TrimSpace(string(data)) != "newton-opencode-live" {
		t.Fatalf("workspace file = %q", data)
	}
	if !strings.Contains(result.Stdout, "agent-proof.txt") && !strings.Contains(result.Stdout, "done") {
		t.Fatalf("stdout has no expected output: %s", result.Stdout)
	}
	if len(result.Output) == 0 || !strings.Contains(string(result.Output), `"events"`) {
		t.Fatalf("parsed events missing: %s", result.Output)
	}
	if result.Workspace != workspace || result.Agent != "opencode" {
		t.Fatalf("result metadata = %+v", result)
	}
}

func TestParseOpenCodeEvents(t *testing.T) {
	data, ok := parseOpenCodeEvents("{\"type\":\"text\",\"part\":{\"text\":\"hello \"}}\nnot json\n{\"type\":\"text\",\"part\":{\"text\":\"world\"}}\n")
	if !ok {
		t.Fatal("events not parsed")
	}
	if !strings.Contains(string(data), `"text":"hello world"`) {
		t.Fatalf("data = %s", data)
	}
}

func TestAuditRecordRoundTripAndRedaction(t *testing.T) {
	obs.ResetSecrets()
	t.Cleanup(obs.ResetSecrets)
	obs.AddSecret("secret-token")
	dir := RecordDir(t.TempDir())
	result := ports.AgentResult{
		RunID: "agr_01ARZ3NDEKTSV4RRFFQ69G5FAV", Agent: "fake", Kind: "command",
		Status: ports.AgentSucceeded, Stdout: "token secret-token", Workspace: "/tmp/ws",
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}
	task := ports.AgentTask{Task: "do it", Env: map[string]string{"MODE": "test"}}
	path, err := WriteRecord(dir, NewRecord(result, task))
	if err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	rec, err := ReadRecord(dir, result.RunID)
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	if strings.Contains(rec.Stdout, "secret-token") || !strings.Contains(rec.Stdout, obs.Redacted) {
		t.Fatalf("stdout was not redacted: %q", rec.Stdout)
	}
	if len(rec.EnvKeys) != 1 || rec.EnvKeys[0] != "MODE" {
		t.Fatalf("env keys = %v", rec.EnvKeys)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("record file: %v", err)
	}
}
