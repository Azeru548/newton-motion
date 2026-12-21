package agents

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/obs"
	"newton/internal/ports"
)

const (
	defaultAgentTimeout = 5 * time.Minute
	maxAgentTimeout     = 30 * time.Minute
	maxPromptBytes      = 256 << 10
)

// Registry is the configured set of terminal-agent adapters. It is immutable
// and safe for concurrent use.
type Registry struct {
	home   string
	agents map[string]ports.Agent
	specs  map[string]config.AgentConfig
}

// New constructs adapters from [agents.*]. Unknown kinds are rejected even when
// a caller bypasses Config.Validate.
func New(cfg config.Config, home string) (*Registry, error) {
	r := &Registry{
		home:   home,
		agents: make(map[string]ports.Agent, len(cfg.Agents)),
		specs:  make(map[string]config.AgentConfig, len(cfg.Agents)),
	}
	for name, raw := range cfg.Agents {
		if strings.TrimSpace(name) == "" {
			return nil, domain.E(domain.CodeConfig, "agent name is empty")
		}
		spec, err := effectiveSpec(raw)
		if err != nil {
			return nil, domain.E(domain.CodeConfig, "agent %s: %v", name, err).WithCause(err)
		}
		r.specs[name] = spec
		switch spec.Kind {
		case "opencode":
			r.agents[name] = &opencodeAgent{name: name, cfg: spec}
		case "command":
			r.agents[name] = &commandAgent{name: name, cfg: spec}
		default:
			return nil, domain.E(domain.CodeConfig, "agent %s has unsupported kind %q", name, spec.Kind)
		}
	}
	return r, nil
}

func effectiveSpec(a config.AgentConfig) (config.AgentConfig, error) {
	if strings.TrimSpace(a.Kind) == "" {
		a.Kind = "command"
	}
	if strings.TrimSpace(a.Executable) == "" {
		return a, domain.E(domain.CodeConfig, "executable must be set")
	}
	if strings.ContainsRune(a.Executable, 0) {
		return a, domain.E(domain.CodeConfig, "executable must not contain NUL")
	}
	if a.TimeoutMS == 0 {
		a.TimeoutMS = int(defaultAgentTimeout / time.Millisecond)
	}
	if a.MaxOutputBytes == 0 {
		a.MaxOutputBytes = defaultOutputBytes
	}
	if a.Permissions == "" {
		a.Permissions = string(ports.AgentReadOnly)
	}
	if a.PromptVia == "" {
		a.PromptVia = "stdin"
	}
	if a.PromptVia != "stdin" && a.PromptVia != "arg" {
		return a, domain.E(domain.CodeConfig, "prompt_via must be stdin or arg")
	}
	if a.Permissions != string(ports.AgentReadOnly) && a.Permissions != string(ports.AgentWorkspaceWrite) {
		return a, domain.E(domain.CodeConfig, "permissions must be read-only or workspace-write")
	}
	return a, nil
}

// List returns configured agents with availability and best-effort versions.
func (r *Registry) List(ctx context.Context) []ports.AgentInfo {
	names := make([]string, 0, len(r.specs))
	for name := range r.specs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]ports.AgentInfo, 0, len(names))
	for _, name := range names {
		out = append(out, r.info(ctx, name))
	}
	return out
}

// Info returns one agent's discovery view.
func (r *Registry) Info(ctx context.Context, name string) (ports.AgentInfo, error) {
	if _, ok := r.specs[name]; !ok {
		return ports.AgentInfo{}, domain.E(domain.CodeNotFound, "agent %q is not configured", name)
	}
	return r.info(ctx, name), nil
}

func (r *Registry) info(ctx context.Context, name string) ports.AgentInfo {
	spec := r.specs[name]
	agent := r.agents[name]
	info := ports.AgentInfo{
		Name: name, Kind: spec.Kind, Executable: spec.Executable,
		Capabilities: agent.Capabilities(),
	}
	path, err := exec.LookPath(spec.Executable)
	if err != nil {
		info.Error = "executable was not found"
		return info
	}
	info.Available = true
	info.ResolvedPath = path
	if version, err := probeVersion(ctx, path); err == nil {
		info.Version = version
	}
	return info
}

func probeVersion(ctx context.Context, path string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := runProcess(probeCtx, invocation{
		Executable: path, Args: []string{"--version"}, MaxOutput: 4096,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("version probe exited %d", result.ExitCode)
	}
	line := strings.TrimSpace(strings.SplitN(result.Stdout, "\n", 2)[0])
	if len(line) > 120 {
		line = line[:120]
	}
	return obs.RedactString(line), nil
}

// Run validates and executes one task. A non-zero agent exit is returned in the
// result, not as a Go error; configuration and start failures are errors.
func (r *Registry) Run(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
	agent, ok := r.agents[name]
	if !ok {
		return ports.AgentResult{}, domain.E(domain.CodeNotFound, "agent %q is not configured", name).
			WithHint("run newton agent list to see configured agents")
	}
	spec := r.specs[name]
	if strings.TrimSpace(task.Task) == "" {
		return ports.AgentResult{}, domain.E(domain.CodeValidation, "agent task is empty")
	}
	if len(task.Task) > maxPromptBytes || len(task.Context) > maxPromptBytes {
		return ports.AgentResult{}, domain.E(domain.CodeValidation,
			"agent task or context exceeds %d bytes", maxPromptBytes)
	}
	workspace := task.Workspace
	if strings.TrimSpace(workspace) == "" {
		workspace = spec.WorkingDir
	}
	resolved, err := ValidateWorkspace(workspace, r.home)
	if err != nil {
		return ports.AgentResult{}, err
	}
	task.Workspace = resolved
	if task.Permission == "" {
		task.Permission = ports.AgentPermission(spec.Permissions)
	}
	if task.Permission != ports.AgentReadOnly && task.Permission != ports.AgentWorkspaceWrite {
		return ports.AgentResult{}, domain.E(domain.CodeValidation,
			"agent permission must be read-only or workspace-write")
	}
	env, err := mergeAgentEnv(spec.Env, task.Env)
	if err != nil {
		return ports.AgentResult{}, err
	}
	task.Env = env
	timeout := task.Timeout
	if timeout <= 0 {
		timeout = time.Duration(spec.TimeoutMS) * time.Millisecond
	}
	if timeout <= 0 {
		timeout = defaultAgentTimeout
	}
	if timeout > maxAgentTimeout {
		return ports.AgentResult{}, domain.E(domain.CodeValidation,
			"agent timeout exceeds %s", maxAgentTimeout)
	}
	task.Timeout = timeout
	if task.Model == "" {
		task.Model = spec.Model
	}
	result, err := agent.Run(ctx, task)
	if err != nil {
		return result, err
	}
	result.Agent = name
	result.Kind = agent.Kind()
	result.Workspace = resolved
	result.Permission = task.Permission
	result.Model = task.Model
	result.EnvKeys = envKeys(task.Env)
	if path, err := exec.LookPath(spec.Executable); err == nil {
		if version, err := probeVersion(ctx, path); err == nil {
			result.Version = version
		}
	}
	return result, nil
}

var reservedAgentEnvironment = map[string]bool{
	"PATH": true, "HOME": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true,
	"DYLD_INSERT_LIBRARIES": true, "NODE_OPTIONS": true,
}

func mergeAgentEnv(base, override map[string]string) (map[string]string, error) {
	out := copyEnv(base)
	if out == nil {
		out = map[string]string{}
	}
	for key, value := range override {
		if err := validateAgentEnv(key, value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	for key, value := range out {
		if err := validateAgentEnv(key, value); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateAgentEnv(key, value string) error {
	if !validEnvName(key) {
		return domain.E(domain.CodeValidation, "invalid agent environment variable %q", key)
	}
	if reservedAgentEnvironment[key] {
		return domain.E(domain.CodeValidation,
			"agent environment must not override process-control variable %s", key)
	}
	if strings.ContainsRune(value, 0) {
		return domain.E(domain.CodeValidation, "agent environment %s contains NUL", key)
	}
	return nil
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
