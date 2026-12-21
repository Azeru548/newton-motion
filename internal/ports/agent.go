package ports

import (
	"context"
	"encoding/json"
	"time"
)

// AgentPermission is the requested execution boundary for a terminal agent.
// It is a request to the adapter, not an OS sandbox: a generic child process
// still has the user's filesystem and network access. Adapters document which
// parts they can enforce.
type AgentPermission string

const (
	// AgentReadOnly asks the adapter not to approve writes.
	AgentReadOnly AgentPermission = "read-only"
	// AgentWorkspaceWrite permits edits inside the assigned workspace.
	AgentWorkspaceWrite AgentPermission = "workspace-write"
)

// AgentCapabilities describes an adapter's invocation surface.
type AgentCapabilities struct {
	StructuredOutput bool
	Streaming        bool
	FileEdits        bool
	Shell            bool
	ModelSelection   bool
	Permissions      []AgentPermission
}

// AgentTask is a structured delegation request. Task is the instruction;
// Context is optional typed input the adapter may serialize for the agent.
// Workspace is always explicit (the application validates it).
type AgentTask struct {
	Task       string
	Context    json.RawMessage
	Workspace  string
	Model      string
	Env        map[string]string
	Timeout    time.Duration
	Permission AgentPermission
	Metadata   map[string]string
}

// AgentStatus is the terminal state of one execution.
type AgentStatus string

const (
	AgentQueued    AgentStatus = "queued"
	AgentRunning   AgentStatus = "running"
	AgentSucceeded AgentStatus = "succeeded"
	AgentFailed    AgentStatus = "failed"
	AgentTimedOut  AgentStatus = "timed_out"
	AgentCanceled  AgentStatus = "canceled"
)

// AgentResult is the structured, auditable outcome. Output is provider- or
// adapter-parsed data when the adapter can produce it; Stdout/Stderr always
// contain the bounded raw capture. Command records the executable and
// arguments used (including the prompt) for provenance.
type AgentResult struct {
	RunID           string          `json:"run_id"`
	Agent           string          `json:"agent"`
	Kind            string          `json:"kind"`
	Version         string          `json:"version,omitempty"`
	Status          AgentStatus     `json:"status"`
	ExitCode        int             `json:"exit_code"`
	Stdout          string          `json:"stdout"`
	Stderr          string          `json:"stderr"`
	StdoutTruncated bool            `json:"stdout_truncated"`
	StderrTruncated bool            `json:"stderr_truncated"`
	Output          json.RawMessage `json:"output,omitempty"`
	Command         []string        `json:"command"`
	Workspace       string          `json:"workspace"`
	Permission      AgentPermission `json:"permission"`
	Model           string          `json:"model,omitempty"`
	EnvKeys         []string        `json:"env_keys,omitempty"`
	StartedAt       time.Time       `json:"started_at"`
	FinishedAt      time.Time       `json:"finished_at"`
	Duration        time.Duration   `json:"duration_ns"`
	Error           string          `json:"error,omitempty"`
}

// Agent executes one task. Implementations must bound output, honor context
// cancellation and return a result even for a non-zero exit; a Go error is
// reserved for an execution that could not be started or observed.
type Agent interface {
	Name() string
	Kind() string
	Capabilities() AgentCapabilities
	Run(ctx context.Context, task AgentTask) (AgentResult, error)
}

// AgentInfo is the discovery view used by the CLI and doctor. Available means
// the executable resolves on PATH; Version is best-effort.
type AgentInfo struct {
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Executable   string            `json:"executable"`
	ResolvedPath string            `json:"resolved_path,omitempty"`
	Available    bool              `json:"available"`
	Version      string            `json:"version,omitempty"`
	Capabilities AgentCapabilities `json:"capabilities"`
	Error        string            `json:"error,omitempty"`
}
