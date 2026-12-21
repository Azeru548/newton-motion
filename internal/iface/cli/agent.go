package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"newton/internal/agents"
	"newton/internal/app"
	"newton/internal/domain"
	"newton/internal/ports"
)

func (a *appCLI) newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Discover and run configured terminal-agent executables",
		Long: `Terminal agents are child processes Newton delegates a task to. They are
distinct from model providers: they can edit files and run commands, so they
receive an explicit workspace, a bounded timeout and a small environment. Their
output is audited but never automatically accepted into the production pipeline.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newAgentListCmd())
	cmd.AddCommand(a.newAgentRunCmd())
	cmd.AddCommand(a.newAgentShowCmd())
	cmd.AddCommand(a.newAgentRunsCmd())
	return cmd
}

func (a *appCLI) newAgentListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured agents and whether their executables resolve",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			infos, err := service.ListAgents(cmd.Context())
			if err != nil {
				return err
			}
			a.emitSuccess(infos, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tKIND\tAVAILABLE\tVERSION\tEXECUTABLE")
				for _, info := range infos {
					available := "no"
					if info.Available {
						available = "yes"
					}
					version := info.Version
					if version == "" {
						version = "-"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
						info.Name, info.Kind, available, version, info.Executable)
				}
				_ = tw.Flush()
			})
			return nil
		},
	}
}

func (a *appCLI) newAgentRunCmd() *cobra.Command {
	var (
		name       string
		workspace  string
		task       string
		taskFile   string
		contextRaw string
		model      string
		timeout    time.Duration
		permission string
		envs       []string
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Delegate one task to a configured terminal agent",
		Long: `Run an agent synchronously with an explicit workspace. The task can be given
with --task or read from --task-file. A JSON object in the task file may contain
{"task": "...", "context": {...}}; --context supplies structured JSON separately.

The agent's output and exit status are returned; its file changes are not
accepted or validated by this command.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return domain.E(domain.CodeValidation, "--name is required")
			}
			if strings.TrimSpace(workspace) == "" {
				return domain.E(domain.CodeValidation, "--workspace is required").
					WithHint("agents only run in a directory you assign explicitly")
			}
			taskText, contextJSON, err := agentTaskInput(task, taskFile, contextRaw)
			if err != nil {
				return err
			}
			env, err := parseAgentEnv(envs)
			if err != nil {
				return err
			}
			perm := ports.AgentPermission(permission)
			if permission == "" {
				perm = "" // fall back to the configured agent permission
			}
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			result, err := service.RunAgent(cmd.Context(), app.AgentRunOptions{
				Name: name, Workspace: workspace, Task: taskText,
				Context: contextJSON, Model: model, Timeout: timeout,
				Permission: perm, Env: env,
			})
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				printAgentResult(w, result.Result, result.RecordPath)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "configured agent name")
	cmd.Flags().StringVar(&workspace, "workspace", "", "explicit directory the agent may work in")
	cmd.Flags().StringVar(&task, "task", "", "task instruction")
	cmd.Flags().StringVar(&taskFile, "task-file", "", "read the task from a file (or - for stdin)")
	cmd.Flags().StringVar(&contextRaw, "context", "", "structured JSON context for the task")
	cmd.Flags().StringVar(&model, "model", "", "model override passed to the agent")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "execution timeout (default from config)")
	cmd.Flags().StringVar(&permission, "permission", "", "read-only or workspace-write (default from config)")
	cmd.Flags().StringArrayVar(&envs, "env", nil, "environment variable KEY=VALUE (repeatable)")
	return cmd
}

func (a *appCLI) newAgentShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <run-id>",
		Short: "Show one persisted agent execution record",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			record, err := service.AgentRun(args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(record, func(w io.Writer) { printAgentRecord(w, record) })
			return nil
		},
	}
}

func (a *appCLI) newAgentRunsCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List persisted agent execution records",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			records, err := service.AgentRuns()
			if err != nil {
				return err
			}
			if limit > 0 && len(records) > limit {
				records = records[:limit]
			}
			a.emitSuccess(records, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "RUN\tAGENT\tSTATUS\tEXIT\tFINISHED")
				for _, rec := range records {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n",
						rec.RunID, rec.Agent, rec.Status, rec.ExitCode,
						rec.FinishedAt.Format(time.RFC3339))
				}
				_ = tw.Flush()
			})
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum records to show (0 for all)")
	return cmd
}

func agentTaskInput(task, taskFile, contextRaw string) (string, json.RawMessage, error) {
	if strings.TrimSpace(task) != "" && strings.TrimSpace(taskFile) != "" {
		return "", nil, domain.E(domain.CodeValidation, "--task and --task-file are mutually exclusive")
	}
	var context json.RawMessage
	if strings.TrimSpace(contextRaw) != "" {
		if !json.Valid([]byte(contextRaw)) {
			return "", nil, domain.E(domain.CodeValidation, "--context is not valid JSON")
		}
		context = json.RawMessage(contextRaw)
	}
	if taskFile == "" {
		if strings.TrimSpace(task) == "" {
			return "", nil, domain.E(domain.CodeValidation, "a task is required (--task or --task-file)")
		}
		return task, context, nil
	}
	raw, err := readSmallFile(taskFile, 1<<20)
	if err != nil {
		return "", nil, err
	}
	var document struct {
		Task    string          `json:"task"`
		Context json.RawMessage `json:"context"`
	}
	if json.Valid(raw) && json.Unmarshal(raw, &document) == nil && strings.TrimSpace(document.Task) != "" {
		if context == nil {
			context = document.Context
		}
		return document.Task, context, nil
	}
	return string(raw), context, nil
}

func parseAgentEnv(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(values))
	for _, value := range values {
		name, content, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, domain.E(domain.CodeValidation, "environment must be KEY=VALUE, got %q", value)
		}
		out[strings.TrimSpace(name)] = content
	}
	return out, nil
}

func printAgentResult(w io.Writer, result ports.AgentResult, recordPath string) {
	fmt.Fprintf(w, "run:        %s\n", result.RunID)
	fmt.Fprintf(w, "agent:      %s (%s)\n", result.Agent, result.Kind)
	fmt.Fprintf(w, "status:     %s\n", result.Status)
	fmt.Fprintf(w, "exit:       %d\n", result.ExitCode)
	fmt.Fprintf(w, "workspace:  %s\n", result.Workspace)
	fmt.Fprintf(w, "permission: %s\n", result.Permission)
	if result.Model != "" {
		fmt.Fprintf(w, "model:      %s\n", result.Model)
	}
	fmt.Fprintf(w, "duration:   %s\n", result.Duration.Round(time.Millisecond))
	fmt.Fprintf(w, "record:     %s\n", recordPath)
	if result.StdoutTruncated || result.StderrTruncated {
		fmt.Fprintln(w, "capture:    truncated at the configured limit")
	}
	if result.Error != "" {
		fmt.Fprintf(w, "error:      %s\n", result.Error)
	}
	if result.Stdout != "" {
		fmt.Fprintf(w, "\nstdout:\n%s\n", result.Stdout)
	}
	if result.Stderr != "" {
		fmt.Fprintf(w, "\nstderr:\n%s\n", result.Stderr)
	}
}

func printAgentRecord(w io.Writer, rec agents.Record) {
	fmt.Fprintf(w, "run:        %s\n", rec.RunID)
	fmt.Fprintf(w, "agent:      %s (%s)\n", rec.Agent, rec.Kind)
	if rec.Version != "" {
		fmt.Fprintf(w, "version:    %s\n", rec.Version)
	}
	fmt.Fprintf(w, "status:     %s\n", rec.Status)
	fmt.Fprintf(w, "exit:       %d\n", rec.ExitCode)
	fmt.Fprintf(w, "workspace:  %s\n", rec.Workspace)
	fmt.Fprintf(w, "permission: %s\n", rec.Permission)
	fmt.Fprintf(w, "started:    %s\n", rec.StartedAt.Format(time.RFC3339))
	fmt.Fprintf(w, "finished:   %s\n", rec.FinishedAt.Format(time.RFC3339))
	fmt.Fprintf(w, "task sha:   %s\n", rec.TaskSHA256)
	if rec.Error != "" {
		fmt.Fprintf(w, "error:      %s\n", rec.Error)
	}
}
