package app

import (
	"context"
	"encoding/json"
	"time"

	"newton/internal/agents"
	"newton/internal/domain"
	"newton/internal/ports"
)

// AgentRunOptions is one explicit terminal-agent delegation.
type AgentRunOptions struct {
	Name       string
	Workspace  string
	Task       string
	Context    json.RawMessage
	Model      string
	Timeout    time.Duration
	Permission ports.AgentPermission
	Env        map[string]string
	Metadata   map[string]string
}

// AgentRunResult pairs the execution with its audit record path.
type AgentRunResult struct {
	Result     ports.AgentResult `json:"result"`
	RecordPath string            `json:"record_path"`
}

func (s *Service) agentRegistry() (*agents.Registry, error) {
	return agents.New(s.cfg.Config, s.paths.Home)
}

// ListAgents reports configured agent executables and their availability.
func (s *Service) ListAgents(ctx context.Context) ([]ports.AgentInfo, error) {
	registry, err := s.agentRegistry()
	if err != nil {
		return nil, err
	}
	return registry.List(ctx), nil
}

// RunAgent executes one task and always persists an audit record before
// returning. The result never enters the trusted production pipeline; callers
// must validate any proposed change separately.
func (s *Service) RunAgent(ctx context.Context, opts AgentRunOptions) (AgentRunResult, error) {
	registry, err := s.agentRegistry()
	if err != nil {
		return AgentRunResult{}, err
	}
	task := ports.AgentTask{
		Task: opts.Task, Context: opts.Context, Workspace: opts.Workspace,
		Model: opts.Model, Env: opts.Env, Timeout: opts.Timeout,
		Permission: opts.Permission, Metadata: opts.Metadata,
	}
	result, err := registry.Run(ctx, opts.Name, task)
	if err != nil {
		return AgentRunResult{}, err
	}
	result.RunID = domain.NewAgentRunID().String()
	if result.StartedAt.IsZero() {
		result.StartedAt = s.clock.Now()
	}
	if result.FinishedAt.IsZero() {
		result.FinishedAt = s.clock.Now()
	}
	record := agents.NewRecord(result, task)
	path, err := agents.WriteRecord(agents.RecordDir(s.paths.Home), record)
	if err != nil {
		return AgentRunResult{}, err
	}
	return AgentRunResult{Result: result, RecordPath: path}, nil
}

// AgentRun returns one persisted execution record.
func (s *Service) AgentRun(id string) (agents.Record, error) {
	return agents.ReadRecord(agents.RecordDir(s.paths.Home), id)
}

// AgentRuns lists persisted execution records, newest first.
func (s *Service) AgentRuns() ([]agents.Record, error) {
	return agents.ListRecords(agents.RecordDir(s.paths.Home))
}
