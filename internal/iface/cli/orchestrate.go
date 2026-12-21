package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/domain"
)

func (a *appCLI) newOrchestrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "orchestrate",
		Short: "Submit, run and review delegated orchestration tasks",
		Long: `Orchestration routes structured reasoning to model providers and bounded
file or creative work to configured terminal agents. Workflow integration keeps
Newton's deterministic pipeline, storyboard approval gate, renderer and QA in
place. Agent output is validated and never enters production until a human
accepts it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(
		a.newOrchestrateTypesCmd(),
		a.newOrchestrateSubmitCmd(),
		a.newOrchestrateRunCmd(),
		a.newOrchestrateAdvanceCmd(),
		a.newOrchestrateWorkflowCmd(),
		a.newOrchestrateTasksCmd(),
		a.newOrchestrateShowCmd(),
		a.newOrchestrateHistoryCmd(),
		a.newOrchestratePendingCmd(),
		a.newOrchestrateAcceptCmd(),
		a.newOrchestrateRejectCmd(),
		a.newOrchestrateCancelCmd(),
		a.newOrchestrateRetryCmd(),
		a.newOrchestrateArtifactsCmd(),
	)
	return cmd
}

func (a *appCLI) orchestrationService(cmd *cobra.Command) (*app.Service, error) {
	resolved, err := a.loadConfig()
	if err != nil {
		return nil, err
	}
	a.orchestrationProject = a.projectRef(resolved)
	service, err := a.newService(resolved)
	if err != nil {
		return nil, err
	}
	previous := cmd.PostRunE
	cmd.PostRunE = func(cmd *cobra.Command, args []string) error {
		_ = service.Close()
		if previous != nil {
			return previous(cmd, args)
		}
		return nil
	}
	return service, nil
}

func (a *appCLI) newOrchestrateTypesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "types",
		Short: "List supported task types and their contracts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var rows []map[string]any
			for _, taskType := range domain.TaskTypes() {
				def, ok := domain.TaskDefinitionFor(taskType)
				if !ok {
					continue
				}
				rows = append(rows, map[string]any{
					"type": def.Type, "target": def.Target, "role": def.Role,
					"required_capabilities": def.RequiredCapabilities,
					"expected_outputs":      def.ExpectedOutputs,
					"approval_required":     def.ApprovalRequired,
					"default_timeout_ms":    def.DefaultTimeoutMS,
					"description":           def.Description,
				})
			}
			a.emitSuccess(rows, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "TYPE\tTARGET\tROLE\tCAPABILITIES\tOUTPUTS\tAPPROVAL\tDESCRIPTION")
				for _, taskType := range domain.TaskTypes() {
					def, _ := domain.TaskDefinitionFor(taskType)
					role := def.Role
					if role == "" {
						role = "-"
					}
					approval := "yes"
					if !def.ApprovalRequired {
						approval = "auto-after-validation"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
						def.Type, def.Target, role, strings.Join(def.RequiredCapabilities, ","),
						strings.Join(def.ExpectedOutputs, ","), approval, def.Description)
				}
				_ = tw.Flush()
			})
			return nil
		},
	}
}

func readOrchestrationInput(path, raw string) (json.RawMessage, error) {
	path = strings.TrimSpace(path)
	raw = strings.TrimSpace(raw)
	if path != "" && raw != "" {
		return nil, domain.E(domain.CodeValidation, "pass either --input or --input-json, not both")
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, domain.E(domain.CodeValidation, "read input file %s: %v", path, err).WithCause(err)
		}
		raw = string(data)
	}
	if raw == "" {
		return nil, domain.E(domain.CodeValidation, "task input is required").WithHint("pass --input <file.json> or --input-json '<json>'")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(raw)); err != nil {
		return nil, domain.E(domain.CodeValidation, "task input is not valid JSON: %v", err)
	}
	return json.RawMessage(compact.Bytes()), nil
}

func (a *appCLI) newOrchestrateSubmitCmd() *cobra.Command {
	var (
		taskType    string
		title       string
		inputPath   string
		inputJSON   string
		workspace   string
		agentName   string
		timeout     time.Duration
		maxAttempts int
		retryOn     []string
		dependsOn   []string
	)
	cmd := &cobra.Command{
		Use:   "submit",
		Short: "Validate and submit one orchestration task",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			input, err := readOrchestrationInput(inputPath, inputJSON)
			if err != nil {
				return err
			}
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			opts := app.SubmitTaskOptions{
				ProjectRef: a.orchestrationProject, Type: domain.TaskType(taskType), Title: title,
				Input: input, Workspace: workspace, Agent: agentName,
				TimeoutMS: int64(timeout / time.Millisecond), MaxAttempts: maxAttempts,
				RetryOn: retryOn, DependsOn: dependsOn,
			}
			task, err := service.SubmitTask(cmd.Context(), opts)
			if err != nil {
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
	cmd.Flags().StringVar(&taskType, "type", "", "task type (see newton orchestrate types)")
	cmd.Flags().StringVar(&title, "title", "", "short task title")
	cmd.Flags().StringVar(&inputPath, "input", "", "path to a JSON input document")
	cmd.Flags().StringVar(&inputJSON, "input-json", "", "JSON input document inline")
	cmd.Flags().StringVar(&workspace, "workspace", "", "explicit workspace directory for agent tasks")
	cmd.Flags().StringVar(&agentName, "agent", "", "configured agent name (default: capability match)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "execution timeout (default: task type default)")
	cmd.Flags().IntVar(&maxAttempts, "max-attempts", 0, "maximum attempts 1-5 (default 2)")
	cmd.Flags().StringSliceVar(&retryOn, "retry-on", nil, "failure classes that auto-retry: transient,timeout,exit,validation,start_failed,canceled,config")
	cmd.Flags().StringSliceVar(&dependsOn, "depends-on", nil, "task ids that must be accepted first")
	return cmd
}

func (a *appCLI) newOrchestrateRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "run <task-id>",
		Short: "Execute one pending task and validate its output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			task, err := service.RunTask(cmd.Context(), args[0])
			if err != nil {
				if task.ID.IsZero() {
					return err
				}
				a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
}

func (a *appCLI) newOrchestrateAdvanceCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "advance",
		Short: "Run pending tasks whose dependencies are accepted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			result, err := service.AdvanceTasks(cmd.Context(), a.orchestrationProject)
			if err != nil {
				return err
			}
			a.emitSuccess(result, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATUS\tTYPE\tSELECTED")
				for _, task := range result.Ran {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", task.ID, task.Status, task.Type, task.Selected)
				}
				_ = tw.Flush()
				if len(result.Waiting) > 0 {
					fmt.Fprintf(w, "awaiting approval: %d\n", len(result.Waiting))
				}
				if len(result.Blocked) > 0 {
					fmt.Fprintf(w, "blocked by dependencies: %d\n", len(result.Blocked))
				}
				if len(result.Failed) > 0 {
					fmt.Fprintf(w, "failed: %d\n", len(result.Failed))
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newOrchestrateWorkflowCmd() *cobra.Command {
	var (
		delegateType    string
		delegateTitle   string
		delegateInput   string
		delegateJSON    string
		delegateWS      string
		delegateAgent   string
		existingTask    string
		noRender        bool
		renderWS        string
		width, height   int
		exportPath      string
		exportOverwrite bool
		refinePatch     string
		refineRationale string
		actor           string
	)
	_ = renderWS
	cmd := &cobra.Command{
		Use:   "workflow",
		Short: "Run the reference-to-export workflow with optional delegation",
		Long: `Runs direction, storyboard generation, the storyboard approval gate, optional
delegated task, render, QA, optional refinement and export. A storyboard that is
not approved stops the workflow. Delegated agent output that is not accepted
stops the workflow before render.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			opts := app.WorkflowOptions{
				Render: !noRender,
				RenderOptions: app.RenderOptions{
					Width: width, Height: height,
				},
				RefineRationale: refineRationale,
				Actor:           actor,
				ExportPath:      exportPath,
				ExportOverwrite: exportOverwrite,
			}
			if strings.TrimSpace(refinePatch) != "" {
				patch, err := os.ReadFile(refinePatch)
				if err != nil {
					return domain.E(domain.CodeValidation, "read refine patch %s: %v", refinePatch, err).WithCause(err)
				}
				opts.RefinePatch = patch
			}
			if delegateType != "" || existingTask != "" || strings.TrimSpace(delegateInput) != "" || strings.TrimSpace(delegateJSON) != "" {
				opts.Delegate = &app.WorkflowDelegate{
					ExistingTaskID: existingTask, Type: domain.TaskType(delegateType),
					Title: delegateTitle, Workspace: delegateWS, Agent: delegateAgent,
				}
				if existingTask == "" {
					input, err := readOrchestrationInput(delegateInput, delegateJSON)
					if err != nil {
						return err
					}
					opts.Delegate.Input = input
				}
			}
			result, err := service.RunProductionWorkflow(cmd.Context(), a.orchestrationProject, opts)
			if err != nil {
				if result.Status != "" {
					a.emitSuccess(result, func(w io.Writer) { printWorkflowResult(w, result) })
				}
				return err
			}
			a.emitSuccess(result, func(w io.Writer) { printWorkflowResult(w, result) })
			return nil
		},
	}
	cmd.Flags().StringVar(&delegateType, "delegate-type", "", "task type to delegate in the production stage")
	cmd.Flags().StringVar(&delegateTitle, "delegate-title", "", "title for the delegated task")
	cmd.Flags().StringVar(&delegateInput, "delegate-input", "", "path to a JSON input for the delegated task")
	cmd.Flags().StringVar(&delegateJSON, "delegate-input-json", "", "inline JSON input for the delegated task")
	cmd.Flags().StringVar(&delegateWS, "workspace", "", "explicit workspace for the delegated agent task")
	cmd.Flags().StringVar(&delegateAgent, "agent", "", "configured agent for the delegated task")
	cmd.Flags().StringVar(&existingTask, "task", "", "existing orchestration task id to include in the workflow")
	cmd.Flags().BoolVar(&noRender, "no-render", false, "stop after approval and delegation without rendering")
	cmd.Flags().IntVar(&width, "width", 0, "render width override")
	cmd.Flags().IntVar(&height, "height", 0, "render height override")
	cmd.Flags().StringVar(&exportPath, "export", "", "export the validated render to this path")
	cmd.Flags().BoolVar(&exportOverwrite, "export-overwrite", false, "overwrite an existing export file")
	cmd.Flags().StringVar(&refinePatch, "refine-patch", "", "path to a SceneGraph patch JSON applied if QA fails")
	cmd.Flags().StringVar(&refineRationale, "refine-rationale", "", "rationale for the optional refinement")
	cmd.Flags().StringVar(&actor, "actor", "", "actor recorded for an optional refinement")
	return cmd
}

func (a *appCLI) newOrchestrateTasksCmd() *cobra.Command {
	var (
		status string
		limit  int
	)
	cmd := &cobra.Command{
		Use:   "tasks",
		Short: "List orchestration tasks for the project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			tasks, err := service.ListTasks(cmd.Context(), a.orchestrationProject, domain.TaskStatus(status), limit)
			if err != nil {
				return err
			}
			a.emitSuccess(tasks, func(w io.Writer) { printOrchestrationTasks(w, tasks) })
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "filter by status")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum tasks to list (0 = all)")
	return cmd
}

func (a *appCLI) newOrchestrateShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <task-id>",
		Short: "Show one task with validation, review and artifacts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			detail, err := service.GetTask(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(detail, func(w io.Writer) {
				printOrchestrationTask(w, detail.Task)
				if detail.Task.Validation != nil {
					v := detail.Task.Validation
					fmt.Fprintf(w, "\nvalidation: valid=%t outputs=%d changes=%d\n", v.Valid, len(v.Outputs), len(v.Changes))
					for _, p := range v.Problems {
						fmt.Fprintf(w, "  problem: %s\n", p)
					}
					for _, warning := range v.Warnings {
						fmt.Fprintf(w, "  warning: %s\n", warning)
					}
					for _, f := range v.Outputs {
						fmt.Fprintf(w, "  output: %s sha256=%s bytes=%d change=%s\n", f.Path, f.SHA256, f.Bytes, f.Change)
					}
				}
				if len(detail.Artifacts) > 0 {
					fmt.Fprintln(w, "\naccepted artifacts:")
					for _, artifact := range detail.Artifacts {
						fmt.Fprintf(w, "  %s kind=%s sha256=%s workspace=%s installed=%s\n",
							artifact.AssetID, artifact.Kind, artifact.SHA256, artifact.WorkspacePath, artifact.InstalledPath)
					}
				}
				fmt.Fprintln(w, "\nhistory:")
				for _, ev := range detail.Events {
					fmt.Fprintf(w, "  #%d %s %s\n", ev.Seq, ev.Kind, ev.Message)
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newOrchestrateHistoryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "history <task-id>",
		Short: "Show a task's append-only event history",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			events, err := service.TaskHistory(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(events, func(w io.Writer) {
				for _, ev := range events {
					fmt.Fprintf(w, "#%d %s %s\n", ev.Seq, ev.Kind, ev.Message)
				}
			})
			return nil
		},
	}
}

func (a *appCLI) newOrchestratePendingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pending",
		Short: "List tasks awaiting explicit human review",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			tasks, err := service.ListPendingTasks(cmd.Context(), a.orchestrationProject)
			if err != nil {
				return err
			}
			a.emitSuccess(tasks, func(w io.Writer) { printOrchestrationTasks(w, tasks) })
			return nil
		},
	}
}

func (a *appCLI) newOrchestrateAcceptCmd() *cobra.Command {
	var (
		actor   string
		notes   string
		replace bool
	)
	cmd := &cobra.Command{
		Use:   "accept <task-id>",
		Short: "Explicitly accept a validated task output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			task, err := service.AcceptTask(cmd.Context(), app.TaskReviewOptions{
				TaskID: args[0], Actor: actor, Notes: notes, Replace: replace,
			})
			if err != nil {
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
	cmd.Flags().StringVar(&actor, "actor", "", "human or role accepting the output (required)")
	cmd.Flags().StringVar(&notes, "notes", "", "review notes")
	cmd.Flags().BoolVar(&replace, "replace", false, "replace an existing asset with different content")
	return cmd
}

func (a *appCLI) newOrchestrateRejectCmd() *cobra.Command {
	var (
		actor string
		notes string
	)
	cmd := &cobra.Command{
		Use:   "reject <task-id>",
		Short: "Explicitly reject a task output",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			task, err := service.RejectTask(cmd.Context(), app.TaskReviewOptions{
				TaskID: args[0], Actor: actor, Notes: notes,
			})
			if err != nil {
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
	cmd.Flags().StringVar(&actor, "actor", "", "human or role rejecting the output (required)")
	cmd.Flags().StringVar(&notes, "notes", "", "review notes")
	return cmd
}

func (a *appCLI) newOrchestrateCancelCmd() *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "cancel <task-id>",
		Short: "Cancel a pending, running or waiting task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			task, err := service.CancelTask(cmd.Context(), args[0], reason)
			if err != nil {
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "cancellation reason")
	return cmd
}

func (a *appCLI) newOrchestrateRetryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "retry <task-id>",
		Short: "Explicitly retry a failed, timed-out, canceled or rejected task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			task, err := service.RetryTask(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.emitSuccess(task, func(w io.Writer) { printOrchestrationTask(w, task) })
			return nil
		},
	}
}

func (a *appCLI) newOrchestrateArtifactsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "artifacts",
		Short: "List accepted artifacts only",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := a.orchestrationService(cmd)
			if err != nil {
				return err
			}
			artifacts, err := service.ListAcceptedArtifacts(cmd.Context(), a.orchestrationProject)
			if err != nil {
				return err
			}
			a.emitSuccess(artifacts, func(w io.Writer) {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "TASK\tASSET\tKIND\tSHA256\tWORKSPACE\tINSTALLED")
				for _, artifact := range artifacts {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", artifact.TaskID, artifact.AssetID,
						artifact.Kind, artifact.SHA256, artifact.WorkspacePath, artifact.InstalledPath)
				}
				_ = tw.Flush()
			})
			return nil
		},
	}
}

func printOrchestrationTasks(w io.Writer, tasks []domain.Task) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tTYPE\tTARGET\tSELECTED\tATTEMPT\tTITLE")
	for _, task := range tasks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%s\n",
			task.ID, task.Status, task.Type, task.Target, task.Selected, task.Attempt, task.MaxAttempts, task.Title)
	}
	_ = tw.Flush()
}

func printOrchestrationTask(w io.Writer, task domain.Task) {
	fmt.Fprintf(w, "task: %s\n", task.ID)
	fmt.Fprintf(w, "status: %s\n", task.Status)
	fmt.Fprintf(w, "type: %s\ntarget: %s\nselected: %s\n", task.Type, task.Target, task.Selected)
	fmt.Fprintf(w, "attempt: %d/%d\n", task.Attempt, task.MaxAttempts)
	if task.FailureClass != "" {
		fmt.Fprintf(w, "failure_class: %s\n", task.FailureClass)
	}
	if task.StatusReason != "" {
		fmt.Fprintf(w, "reason: %s\n", task.StatusReason)
	}
	if task.Workspace != "" {
		fmt.Fprintf(w, "workspace: %s\n", task.Workspace)
	}
	if task.Result != nil && task.Result.Agent != nil {
		fmt.Fprintf(w, "agent_run: %s (record %s)\n", task.Result.Agent.RunID, task.Result.Agent.RecordPath)
	}
	if task.Result != nil && task.Result.Provider != nil {
		fmt.Fprintf(w, "provider: %s/%s\n", task.Result.Provider.Provider, task.Result.Provider.Model)
	}
	if task.Review != nil {
		fmt.Fprintf(w, "review: %s by %s\n", task.Review.Decision, task.Review.Actor)
	}
}

func printWorkflowResult(w io.Writer, result app.WorkflowResult) {
	fmt.Fprintf(w, "workflow: %s (project %s)\n", result.Status, result.ProjectID)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STAGE\tSTATUS\tDETAIL")
	for _, stage := range result.Stages {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", stage.Name, stage.Status, stage.Detail)
	}
	_ = tw.Flush()
	if result.ExportPath != "" {
		fmt.Fprintf(w, "exported: %s\n", result.ExportPath)
	}
}
