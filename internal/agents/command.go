package agents

import (
	"context"

	"newton/internal/config"
	"newton/internal/ports"
)

// commandAgent runs any executable that reads a prompt from stdin or takes it
// as a final argument. It makes no protocol assumptions beyond that.
type commandAgent struct {
	name string
	cfg  config.AgentConfig
}

func (a *commandAgent) Name() string { return a.name }
func (a *commandAgent) Kind() string { return "command" }

func (a *commandAgent) Capabilities() ports.AgentCapabilities {
	return ports.AgentCapabilities{
		FileEdits:   true,
		Shell:       true,
		Permissions: []ports.AgentPermission{ports.AgentReadOnly, ports.AgentWorkspaceWrite},
	}
}

func (a *commandAgent) Run(ctx context.Context, task ports.AgentTask) (ports.AgentResult, error) {
	prompt := taskPrompt(task)
	args := append([]string(nil), a.cfg.Args...)
	stdin := ""
	if a.cfg.PromptVia == "arg" {
		args = append(args, prompt)
	} else {
		stdin = prompt
	}
	out, err := runProcess(ctx, invocation{
		Executable: a.cfg.Executable, Args: args, Stdin: stdin,
		Dir: task.Workspace, Env: task.Env, Timeout: task.Timeout,
		MaxOutput: a.cfg.MaxOutputBytes,
	})
	if err != nil {
		return ports.AgentResult{}, err
	}
	result := resultFromProcess(a.name, a.Kind(), invocation{Dir: task.Workspace, Timeout: task.Timeout}, out)
	result.Permission = task.Permission
	result.Model = task.Model
	return result, nil
}
