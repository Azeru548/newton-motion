package app

import (
	"context"
	"encoding/json"
	"strings"

	"newton/internal/domain"
)

// WorkflowDelegate describes optional bounded delegation inside the production
// workflow. Either ExistingTaskID names an already-submitted task or the
// remaining fields submit a new one. The task contract receives the project's
// references, observations and constraints.
type WorkflowDelegate struct {
	ExistingTaskID string
	Type           domain.TaskType
	Title          string
	Input          json.RawMessage
	Workspace      string
	Agent          string
	TimeoutMS      int64
	MaxAttempts    int
	RetryOn        []string
	DependsOn      []string
}

// WorkflowOptions controls RunProductionWorkflow. Render defaults to the
// caller's flag; approval is never bypassed.
type WorkflowOptions struct {
	Delegate        *WorkflowDelegate
	Render          bool
	RenderOptions   RenderOptions
	QA              QARunOptions
	RefinePatch     []byte
	RefineRationale string
	Actor           string
	ExportPath      string
	ExportOverwrite bool
}

// WorkflowStage records one stage outcome for audit and display.
type WorkflowStage struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Detail       string `json:"detail,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	DirectionID  string `json:"direction_id,omitempty"`
	StoryboardID string `json:"storyboard_id,omitempty"`
	RenderID     string `json:"render_id,omitempty"`
	QAReportID   string `json:"qa_report_id,omitempty"`
	ExportPath   string `json:"export_path,omitempty"`
}

// WorkflowResult is the durable, printable outcome of one workflow run.
type WorkflowResult struct {
	ProjectID  string                    `json:"project_id"`
	Status     string                    `json:"status"`
	BriefHash  string                    `json:"brief_hash,omitempty"`
	Stages     []WorkflowStage           `json:"stages"`
	Task       *domain.Task              `json:"task,omitempty"`
	Direction  *domain.CreativeDirection `json:"direction,omitempty"`
	Storyboard *domain.Storyboard        `json:"storyboard,omitempty"`
	Render     *RenderResult             `json:"render,omitempty"`
	QA         *domain.QAReport          `json:"qa,omitempty"`
	Validation *domain.ValidationResult  `json:"validation,omitempty"`
	ExportPath string                    `json:"export_path,omitempty"`
}

// RunProductionWorkflow integrates Newton's reference-driven pipeline with
// orchestration: direction, storyboard, optional approved delegation, render,
// QA, optional refinement and export. Unaccepted delegated output and
// unapproved storyboards stop the workflow before any production change.
func (s *Service) RunProductionWorkflow(ctx context.Context, projectRef string, opts WorkflowOptions) (WorkflowResult, error) {
	result := WorkflowResult{}
	add := func(stage WorkflowStage) { result.Stages = append(result.Stages, stage) }
	if err := ctx.Err(); err != nil {
		return result, domain.E(domain.CodeCanceled, "workflow: context done").WithCause(err)
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return result, err
	}
	result.ProjectID = project.ID.String()
	db, err := s.DB(ctx)
	if err != nil {
		return result, err
	}
	briefResult, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		result.Status = "failed"
		add(WorkflowStage{Name: "brief", Status: "failed", Detail: firstMessage(err)})
		return result, err
	}
	result.BriefHash = briefResult.BriefHash
	add(WorkflowStage{Name: "brief", Status: "ok", Detail: "brief hash " + briefResult.BriefHash})

	// Direction: reuse a stored direction for the current brief, otherwise
	// generate one through the configured planner.
	var direction domain.CreativeDirection
	latestDir, dirErr := s.LatestDirection(ctx, project.ID.String())
	if dirErr == nil && latestDir.BriefHash == briefResult.BriefHash {
		direction = latestDir
		add(WorkflowStage{Name: "direction", Status: "reused", DirectionID: direction.ID.String()})
	} else {
		if dirErr != nil && domain.CodeOf(dirErr) != domain.CodeNotFound {
			return result, dirErr
		}
		direction, err = s.GenerateDirection(ctx, project.ID.String())
		if err != nil {
			result.Status = "failed"
			add(WorkflowStage{Name: "direction", Status: "failed", Detail: firstMessage(err)})
			return result, err
		}
		add(WorkflowStage{Name: "direction", Status: "generated", DirectionID: direction.ID.String()})
	}
	result.Direction = &direction

	var storyboard domain.Storyboard
	latestSB, sbErr := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if sbErr == nil && latestSB.DirectionID == direction.ID && latestSB.BriefHash == briefResult.BriefHash && latestSB.Status != domain.StoryboardRejected {
		storyboard = latestSB
		add(WorkflowStage{Name: "storyboard", Status: "reused", StoryboardID: storyboard.ID.String(), Detail: string(storyboard.Status)})
	} else {
		if sbErr != nil && domain.CodeOf(sbErr) != domain.CodeNotFound {
			return result, sbErr
		}
		generated, genErr := s.GenerateStoryboard(ctx, project.ID.String(), direction.ID.String())
		if genErr != nil {
			result.Status = "failed"
			add(WorkflowStage{Name: "storyboard", Status: "failed", Detail: firstMessage(genErr)})
			return result, genErr
		}
		storyboard = generated.Storyboard
		add(WorkflowStage{Name: "storyboard", Status: "generated", StoryboardID: storyboard.ID.String()})
	}
	result.Storyboard = &storyboard

	if storyboard.Status != domain.StoryboardApproved {
		result.Status = "awaiting_storyboard_approval"
		add(WorkflowStage{Name: "approval", Status: "awaiting", StoryboardID: storyboard.ID.String(),
			Detail: "storyboard approval is required before production"})
		return result, nil
	}
	add(WorkflowStage{Name: "approval", Status: "approved", StoryboardID: storyboard.ID.String()})

	if opts.Delegate != nil {
		task, taskErr := s.runWorkflowDelegation(ctx, project.ID.String(), opts.Delegate)
		if task != nil {
			result.Task = task
		}
		if taskErr != nil {
			result.Status = "failed"
			add(WorkflowStage{Name: "delegate", Status: "failed", Detail: firstMessage(taskErr), TaskID: taskIDString(task)})
			return result, taskErr
		}
		switch task.Status {
		case domain.TaskAwaitingApproval:
			result.Status = "awaiting_task_approval"
			add(WorkflowStage{Name: "delegate", Status: "awaiting_approval", TaskID: task.ID.String(),
				Detail: "delegated output needs explicit human acceptance before rendering"})
			return result, nil
		case domain.TaskAccepted:
			add(WorkflowStage{Name: "delegate", Status: "accepted", TaskID: task.ID.String()})
		default:
			result.Status = "task_" + string(task.Status)
			add(WorkflowStage{Name: "delegate", Status: string(task.Status), TaskID: task.ID.String(), Detail: task.StatusReason})
			return result, nil
		}
	}

	if !opts.Render {
		add(WorkflowStage{Name: "render", Status: "skipped", Detail: "render disabled"})
		result.Status = "completed"
		return result, nil
	}
	renderOpts := opts.RenderOptions
	if renderOpts.StoryboardID == "" {
		renderOpts.StoryboardID = storyboard.ID.String()
	}
	renderResult, err := s.Render(ctx, project.ID.String(), renderOpts)
	if err != nil {
		result.Status = "failed"
		add(WorkflowStage{Name: "render", Status: "failed", Detail: firstMessage(err)})
		return result, err
	}
	result.Render = &renderResult
	add(WorkflowStage{Name: "render", Status: string(renderResult.Render.State), RenderID: renderResult.Render.ID.String()})

	qaOpts := opts.QA
	qaOpts.RenderID = renderResult.Render.ID.String()
	report, err := s.RunQA(ctx, project.ID.String(), qaOpts)
	if err != nil {
		result.Status = "failed"
		add(WorkflowStage{Name: "qa", Status: "failed", Detail: firstMessage(err)})
		return result, err
	}
	result.QA = &report
	add(WorkflowStage{Name: "qa", Status: string(report.Status), QAReportID: report.ID.String()})

	if report.Status == domain.QAFailed && len(opts.RefinePatch) > 0 {
		refined, refineErr := s.Refine(ctx, project.ID.String(), RefineOptions{
			QAReportID: report.ID.String(), Patch: opts.RefinePatch,
			Rationale: opts.RefineRationale, Actor: opts.Actor,
			Render: true, RenderOptions: renderOpts,
		})
		if refineErr != nil {
			result.Status = "failed"
			add(WorkflowStage{Name: "refinement", Status: "failed", Detail: firstMessage(refineErr)})
			return result, refineErr
		}
		if refined.Render != nil {
			result.Render = refined.Render
		}
		if refined.QA != nil {
			result.QA = refined.QA
		}
		status := "applied"
		if refined.QA != nil {
			status = "applied; qa " + string(refined.QA.Status)
		}
		add(WorkflowStage{Name: "refinement", Status: status})
	} else {
		add(WorkflowStage{Name: "refinement", Status: "skipped", Detail: "no refinement needed or supplied"})
	}
	if result.QA != nil && result.QA.Status != domain.QAPassed && result.QA.Status != domain.QARevalidated {
		result.Status = "qa_failed"
		return result, nil
	}
	if result.Render == nil || result.Render.Render.ID.IsZero() {
		result.Status = "failed"
		return result, domain.E(domain.CodeInternal, "workflow has no successful render after QA")
	}
	validation, err := s.ValidateProduction(ctx, project.ID.String(), result.Render.Render.ID.String())
	if err != nil {
		result.Status = "failed"
		add(WorkflowStage{Name: "validate", Status: "failed", Detail: firstMessage(err)})
		return result, err
	}
	result.Validation = &validation
	add(WorkflowStage{Name: "validate", Status: "valid"})
	if strings.TrimSpace(opts.ExportPath) != "" {
		exported, err := s.ExportRender(ctx, project.ID.String(), result.Render.Render.ID.String(), opts.ExportPath, opts.ExportOverwrite)
		if err != nil {
			result.Status = "failed"
			add(WorkflowStage{Name: "export", Status: "failed", Detail: firstMessage(err)})
			return result, err
		}
		result.ExportPath = exported
		add(WorkflowStage{Name: "export", Status: "exported", ExportPath: exported})
	} else {
		add(WorkflowStage{Name: "export", Status: "skipped", Detail: "no export path"})
	}
	result.Status = "completed"
	return result, nil
}

func (s *Service) runWorkflowDelegation(ctx context.Context, projectRef string, d *WorkflowDelegate) (*domain.Task, error) {
	if id := strings.TrimSpace(d.ExistingTaskID); id != "" {
		detail, err := s.GetTask(ctx, id)
		if err != nil {
			return nil, err
		}
		if detail.Task.ProjectID.String() != projectRef {
			return nil, domain.E(domain.CodeValidation, "task %s belongs to another project", id)
		}
		task := detail.Task
		if task.Status == domain.TaskPending {
			ran, err := s.RunTask(ctx, task.ID.String())
			return &ran, err
		}
		return &task, nil
	}
	task, err := s.SubmitTask(ctx, SubmitTaskOptions{
		ProjectRef: projectRef, Type: d.Type, Title: d.Title, Input: d.Input,
		Workspace: d.Workspace, Agent: d.Agent, TimeoutMS: d.TimeoutMS,
		MaxAttempts: d.MaxAttempts, RetryOn: d.RetryOn, DependsOn: d.DependsOn,
	})
	if err != nil {
		return nil, err
	}
	ran, err := s.RunTask(ctx, task.ID.String())
	if err != nil {
		return &ran, err
	}
	return &ran, nil
}

func taskIDString(task *domain.Task) string {
	if task == nil {
		return ""
	}
	return task.ID.String()
}
