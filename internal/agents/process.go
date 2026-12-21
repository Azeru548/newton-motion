package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"newton/internal/domain"
	"newton/internal/obs"
	"newton/internal/ports"
)

// defaultOutputBytes bounds each captured stream when configuration is silent.
const defaultOutputBytes = 1 << 20

// invocation is the process layer's provider-neutral input.
type invocation struct {
	Executable string
	Args       []string
	Stdin      string
	Dir        string
	Env        map[string]string
	Timeout    time.Duration
	MaxOutput  int64
}

type processResult struct {
	Stdout     string
	Stderr     string
	OutLimit   bool
	ErrLimit   bool
	ExitCode   int
	StartedAt  time.Time
	FinishedAt time.Time
	TimedOut   bool
	Canceled   bool
	Command    []string
}

// runProcess is the only place Newton starts an agent executable. It never
// uses a shell, never inherits provider keys, and always drains the pipes even
// after the capture limit is reached.
func runProcess(ctx context.Context, inv invocation) (processResult, error) {
	if strings.TrimSpace(inv.Executable) == "" {
		return processResult{}, domain.E(domain.CodeConfig, "agent executable is empty")
	}
	path, err := exec.LookPath(inv.Executable)
	if err != nil {
		code := domain.CodeToolMissing
		if !errors.Is(err, exec.ErrNotFound) {
			code = domain.CodeConfig
		}
		return processResult{}, domain.E(code, "agent executable %q was not found", inv.Executable).
			WithHint("install the agent or set agents.<name>.executable to an absolute path").
			WithCause(err)
	}
	limit := inv.MaxOutput
	if limit <= 0 {
		limit = defaultOutputBytes
	}
	runCtx := ctx
	cancel := func() {}
	if inv.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, inv.Timeout)
	}
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, inv.Args...)
	cmd.Dir = inv.Dir
	cmd.Env = agentEnv(inv.Env)
	cmd.WaitDelay = 2 * time.Second
	if inv.Stdin != "" {
		cmd.Stdin = strings.NewReader(inv.Stdin)
	}
	stdout := &limitedBuffer{limit: limit}
	stderr := &limitedBuffer{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureProcess(cmd)

	out := processResult{
		StartedAt: time.Now(),
		Command:   append([]string{path}, inv.Args...),
	}
	if err := cmd.Start(); err != nil {
		out.FinishedAt = time.Now()
		return out, domain.E(domain.CodeInternal, "start agent %q: %v", inv.Executable, err).WithCause(err)
	}
	waitErr := cmd.Wait()
	out.FinishedAt = time.Now()
	out.Stdout = stdout.String()
	out.Stderr = stderr.String()
	out.OutLimit = stdout.truncated
	out.ErrLimit = stderr.truncated
	out.ExitCode = exitCode(waitErr)
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		out.TimedOut = true
	case errors.Is(runCtx.Err(), context.Canceled):
		out.Canceled = true
	}
	if waitErr != nil && !out.TimedOut && !out.Canceled {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return out, domain.E(domain.CodeTransient, "wait for agent %q: %v", inv.Executable, waitErr).
				WithCause(waitErr)
		}
	}
	return out, nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// agentEnv builds a deliberately small environment. Provider keys and NEWTON_*
// control variables are not inherited; an agent receives PATH/HOME/locale plus
// explicitly configured variables.
func agentEnv(injected map[string]string) []string {
	allow := map[string]bool{
		"PATH": true, "HOME": true, "TMPDIR": true, "TMP": true, "TEMP": true,
		"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TERM": true,
		"USER": true, "LOGNAME": true, "SHELL": true,
		"SYSTEMROOT": true, "COMSPEC": true, "PATHEXT": true,
		"USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true,
	}
	env := make(map[string]string, len(injected))
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if ok && allow[name] {
			env[name] = value
		}
	}
	for name, value := range injected {
		env[name] = value
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+env[name])
	}
	return out
}

// limitedBuffer keeps at most limit bytes, counts the rest, and never blocks
// the child by refusing writes.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	written   int64
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.written += int64(len(p))
	remaining := b.limit - int64(b.buf.Len())
	if remaining > 0 {
		if int64(len(p)) > remaining {
			b.truncated = true
			_, _ = b.buf.Write(p[:remaining])
		} else {
			_, _ = b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// resultFromProcess maps a process result to the public agent result.
func resultFromProcess(agent, kind string, inv invocation, out processResult) ports.AgentResult {
	status := ports.AgentSucceeded
	errText := ""
	switch {
	case out.TimedOut:
		status = ports.AgentTimedOut
		errText = fmt.Sprintf("agent exceeded its %s timeout", inv.Timeout)
	case out.Canceled:
		status = ports.AgentCanceled
		errText = "agent execution was canceled"
	case out.ExitCode != 0:
		status = ports.AgentFailed
		errText = fmt.Sprintf("agent exited with code %d", out.ExitCode)
	}
	// Captured output is recorded and displayed; registered provider secrets
	// must never survive that path.
	stdout := obs.RedactString(out.Stdout)
	stderr := obs.RedactString(out.Stderr)
	return ports.AgentResult{
		Agent: agent, Kind: kind, Status: status, ExitCode: out.ExitCode,
		Stdout: stdout, Stderr: stderr,
		StdoutTruncated: out.OutLimit, StderrTruncated: out.ErrLimit,
		Command: out.Command, Workspace: inv.Dir, StartedAt: out.StartedAt,
		FinishedAt: out.FinishedAt, Duration: out.FinishedAt.Sub(out.StartedAt),
		Error: errText,
	}
}

// taskPrompt serializes the instruction and optional typed context. It is the
// adapter boundary: future adapters may use a different protocol.
func taskPrompt(task ports.AgentTask) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(task.Task))
	if len(task.Context) > 0 {
		b.WriteString("\n\nContext (JSON):\n")
		b.Write(task.Context)
	}
	return b.String()
}

// copyEnv returns a defensive copy.
func copyEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// discard is used by version probes; it keeps io imported for the writer
// contract in tests and documents that output is intentionally bounded.
var _ io.Writer = (*limitedBuffer)(nil)
