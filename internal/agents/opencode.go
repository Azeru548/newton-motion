package agents

import (
	"bufio"
	"context"
	"encoding/json"
	"strings"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports"
)

// opencodeAgent exercises the verified OpenCode 1.19 CLI:
//
//	opencode run --format json --dir <workspace> [-m provider/model] [--auto] <prompt>
//
// The JSON event stream is retained as Output and a best-effort text summary is
// extracted. OpenCode can approve its own edits only when --auto is passed;
// Newton passes it only for an explicitly workspace-write task with
// auto_approve enabled.
type opencodeAgent struct {
	name string
	cfg  config.AgentConfig
}

func (a *opencodeAgent) Name() string { return a.name }
func (a *opencodeAgent) Kind() string { return "opencode" }

func (a *opencodeAgent) Capabilities() ports.AgentCapabilities {
	return ports.AgentCapabilities{
		StructuredOutput: true,
		FileEdits:        true,
		Shell:            true,
		ModelSelection:   true,
		Permissions:      []ports.AgentPermission{ports.AgentReadOnly, ports.AgentWorkspaceWrite},
	}
}

func (a *opencodeAgent) Run(ctx context.Context, task ports.AgentTask) (ports.AgentResult, error) {
	prompt := taskPrompt(task)
	if strings.TrimSpace(prompt) == "" {
		return ports.AgentResult{}, domain.E(domain.CodeValidation, "agent task is empty")
	}
	// OpenCode takes the prompt as a positional argument; POSIX limits one
	// argument to 128 KiB even when the total argv limit is larger.
	if len(prompt) > 64<<10 {
		return ports.AgentResult{}, domain.E(domain.CodeValidation,
			"opencode prompt exceeds 64 KiB; attach a file inside the workspace instead")
	}
	args := []string{"run", "--format", "json", "--dir", task.Workspace}
	args = append(args, a.cfg.Args...)
	model := task.Model
	if model == "" {
		model = a.cfg.Model
	}
	if model != "" {
		args = append(args, "-m", model)
	}
	if task.Permission == ports.AgentWorkspaceWrite && a.cfg.AutoApprove {
		args = append(args, "--auto")
	}
	args = append(args, prompt)
	out, err := runProcess(ctx, invocation{
		Executable: a.cfg.Executable, Args: args, Dir: task.Workspace,
		Env: task.Env, Timeout: task.Timeout, MaxOutput: a.cfg.MaxOutputBytes,
	})
	if err != nil {
		return ports.AgentResult{}, err
	}
	result := resultFromProcess(a.name, a.Kind(), invocation{Dir: task.Workspace, Timeout: task.Timeout}, out)
	result.Permission = task.Permission
	result.Model = model
	if data, ok := parseOpenCodeEvents(out.Stdout); ok {
		result.Output = data
	}
	return result, nil
}

// parseOpenCodeEvents accepts the JSONL stream emitted by --format json. It
// keeps every valid event and extracts text from the common event shapes
// without rejecting unknown event types.
func parseOpenCodeEvents(stdout string) (json.RawMessage, bool) {
	scanner := bufio.NewScanner(strings.NewReader(stdout))
	scanner.Buffer(make([]byte, 64*1024), 2<<20)
	var events []json.RawMessage
	var texts []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !json.Valid([]byte(line)) {
			continue
		}
		events = append(events, json.RawMessage(append([]byte(nil), line...)))
		var event struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content string `json:"content"`
			Part    struct {
				Text string `json:"text"`
			} `json:"part"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		text := event.Text
		if text == "" {
			text = event.Part.Text
		}
		if text == "" {
			text = event.Content
		}
		if text == "" {
			text = event.Message.Content
		}
		if text != "" && (event.Type == "" || strings.Contains(strings.ToLower(event.Type), "text")) {
			texts = append(texts, text)
		}
	}
	if len(events) == 0 {
		return nil, false
	}
	data, err := json.Marshal(struct {
		Text   string            `json:"text,omitempty"`
		Events []json.RawMessage `json:"events"`
	}{Text: strings.Join(texts, ""), Events: events})
	if err != nil {
		return nil, false
	}
	return data, true
}
