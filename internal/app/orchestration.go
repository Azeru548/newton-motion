package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"newton/internal/agents"
	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/llm"
	"newton/internal/obs"
	"newton/internal/ports"
	sqlstore "newton/internal/store/sqlite"
)

const (
	maxSnapshotFiles    = 4000
	maxSnapshotFileSize = 32 << 20
	maxSnapshotTotal    = 128 << 20
	maxAcceptFileSize   = 64 << 20
)

// SubmitTaskOptions is the typed request to create an orchestration task.
type SubmitTaskOptions struct {
	ProjectRef  string
	Type        domain.TaskType
	Title       string
	Input       json.RawMessage
	Workspace   string
	Agent       string
	TimeoutMS   int64
	MaxAttempts int
	RetryOn     []string
	DependsOn   []string
}

// TaskDetailResult groups the task, its event history and accepted artifacts.
type TaskDetailResult struct {
	Task      domain.Task           `json:"task"`
	Events    []domain.TaskEvent    `json:"events"`
	Artifacts []domain.TaskArtifact `json:"artifacts,omitempty"`
}

// TaskReviewOptions is the explicit human decision on a pending task.
type TaskReviewOptions struct {
	TaskID  string
	Actor   string
	Notes   string
	Replace bool
}

// AdvanceResult reports the tasks an advance pass ran and the remainder.
type AdvanceResult struct {
	Ran     []domain.Task `json:"ran"`
	Waiting []domain.Task `json:"waiting,omitempty"`
	Blocked []domain.Task `json:"blocked,omitempty"`
	Failed  []domain.Task `json:"failed,omitempty"`
}

func (s *Service) agentRunner() (AgentRunner, error) {
	if s.agents != nil {
		return s.agents, nil
	}
	reg, err := agents.New(s.cfg.Config, s.paths.Home)
	if err != nil {
		return nil, err
	}
	return reg, nil
}

type defaultLLMBinder struct{ registry *llm.Registry }

func (b defaultLLMBinder) Resolve(role string) (LLMBinding, error) {
	binding, err := b.registry.Resolve(role)
	if err != nil {
		return LLMBinding{}, err
	}
	return LLMBinding{Role: binding.Role, Provider: binding.Provider, Model: binding.Model, LLM: binding.LLM}, nil
}

func (s *Service) llmBinder() (LLMBinder, error) {
	if s.llm != nil {
		return s.llm, nil
	}
	reg, err := llm.New(s.cfg.Config, s.cfg.Sources)
	if err != nil {
		return nil, err
	}
	return defaultLLMBinder{registry: reg}, nil
}

func (s *Service) nowMillis() domain.Millis { return domain.Millis(s.clock.Now().UnixMilli()) }

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

func (s *Service) event(taskID domain.TaskID, kind, message string, detail any) domain.TaskEvent {
	ev := domain.TaskEvent{TaskID: taskID, At: s.nowMillis(), Kind: kind, Message: message}
	if detail != nil {
		if raw, err := json.Marshal(detail); err == nil {
			ev.Detail = raw
		}
	}
	return ev
}

// SubmitTask validates the typed input, selects a compatible provider or agent
// and persists the task in pending state. Selection is deterministic and never
// names a specific product.
func (s *Service) SubmitTask(ctx context.Context, opts SubmitTaskOptions) (domain.Task, error) {
	if err := ctx.Err(); err != nil {
		return domain.Task{}, domain.E(domain.CodeCanceled, "submit task: context done").WithCause(err)
	}
	def, ok := domain.TaskDefinitionFor(opts.Type)
	if !ok {
		return domain.Task{}, domain.E(domain.CodeValidation, "unknown task type %q", opts.Type).
			WithHint("run newton orchestrate types to list supported task types")
	}
	project, err := s.OpenProject(ctx, opts.ProjectRef)
	if err != nil {
		return domain.Task{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = def.Description
	}
	if utf8.RuneCountInString(title) > 200 {
		return domain.Task{}, domain.E(domain.CodeValidation, "task title exceeds 200 characters")
	}
	if len(bytes.TrimSpace(opts.Input)) == 0 || !json.Valid(opts.Input) {
		return domain.Task{}, domain.E(domain.CodeValidation, "task input must be a valid JSON object")
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 2
	}
	if maxAttempts < 1 || maxAttempts > 5 {
		return domain.Task{}, domain.E(domain.CodeValidation, "max_attempts must be 1-5, got %d", maxAttempts)
	}
	retryOn := make([]string, 0, len(opts.RetryOn))
	seenRetry := map[string]bool{}
	for _, class := range opts.RetryOn {
		class = strings.TrimSpace(class)
		if !domain.ValidFailureClass(class) {
			return domain.Task{}, domain.E(domain.CodeValidation, "unknown retry failure class %q", class)
		}
		if !seenRetry[class] {
			seenRetry[class] = true
			retryOn = append(retryOn, class)
		}
	}
	sort.Strings(retryOn)
	timeoutMS := opts.TimeoutMS
	if timeoutMS == 0 {
		timeoutMS = def.DefaultTimeoutMS
	}
	if timeoutMS < 1 || timeoutMS > 1_800_000 {
		return domain.Task{}, domain.E(domain.CodeValidation, "timeout_ms must be 1-1800000, got %d", timeoutMS)
	}

	task := domain.Task{
		SchemaVersion:   domain.OrchestrationSchemaVersion,
		ID:              domain.NewTaskID(),
		ProjectID:       project.ID,
		Type:            opts.Type,
		Title:           title,
		Status:          domain.TaskPending,
		Target:          def.Target,
		Attempt:         0,
		MaxAttempts:     maxAttempts,
		RetryOn:         retryOn,
		TimeoutMS:       timeoutMS,
		ExpectedOutputs: append([]string(nil), def.ExpectedOutputs...),
		Input:           append(json.RawMessage(nil), bytes.TrimSpace(opts.Input)...),
		CreatedAt:       s.nowMillis(),
		UpdatedAt:       s.nowMillis(),
	}
	capabilities := append([]string(nil), def.RequiredCapabilities...)
	selected := ""
	workspace := ""

	switch def.Target {
	case domain.TargetProvider:
		if strings.TrimSpace(opts.Workspace) != "" {
			return domain.Task{}, domain.E(domain.CodeValidation, "provider task %s does not use a workspace", opts.Type)
		}
		var in domain.ProviderTaskInput
		if err := decodeStrict(task.Input, &in); err != nil {
			return domain.Task{}, domain.E(domain.CodeValidation, "decode input for %s: %v", opts.Type, err)
		}
		if err := in.Validate(); err != nil {
			return domain.Task{}, err
		}
		role := in.Role
		if role == "" {
			role = def.Role
		}
		binder, err := s.llmBinder()
		if err != nil {
			return domain.Task{}, err
		}
		binding, err := binder.Resolve(role)
		if err != nil {
			return domain.Task{}, err
		}
		if err := matchProviderCapabilities(binding.Role, binding.LLM, capabilities); err != nil {
			return domain.Task{}, err
		}
		task.Role = binding.Role
		selected = binding.Provider + "/" + binding.Model
		normalized, _ := json.Marshal(in)
		task.Input = normalized
	case domain.TargetAgent:
		var in domain.DelegationInput
		if err := decodeStrict(task.Input, &in); err != nil {
			return domain.Task{}, domain.E(domain.CodeValidation, "decode input for %s: %v", opts.Type, err)
		}
		if err := in.Validate(opts.Type); err != nil {
			return domain.Task{}, err
		}
		if strings.TrimSpace(opts.Workspace) == "" {
			return domain.Task{}, domain.E(domain.CodeValidation, "agent task %s requires an explicit workspace", opts.Type)
		}
		resolved, err := agents.ValidateWorkspace(opts.Workspace, s.paths.Home)
		if err != nil {
			return domain.Task{}, err
		}
		workspace = resolved
		capabilities = append(capabilities, in.Capabilities...)
		task.Workspace = workspace
		task.Permission = def.DefaultPermission
		runner, err := s.agentRunner()
		if err != nil {
			return domain.Task{}, err
		}
		name, err := s.selectAgent(ctx, runner, def, opts.Type, capabilities, task.Permission, opts.Agent)
		if err != nil {
			return domain.Task{}, err
		}
		selected = name
		normalized, _ := json.Marshal(in)
		task.Input = normalized
	}
	normalizedCaps := normalizeCapabilities(capabilities)
	task.RequiredCapabilities = normalizedCaps
	task.Selected = selected

	for _, raw := range opts.DependsOn {
		id, err := domain.ParseTaskID(strings.TrimSpace(raw))
		if err != nil {
			return domain.Task{}, domain.E(domain.CodeValidation, "depends_on: %v", err)
		}
		if id == task.ID {
			return domain.Task{}, domain.E(domain.CodeValidation, "task cannot depend on itself")
		}
		dep, err := db.Orchestration().GetTask(ctx, id)
		if err != nil {
			return domain.Task{}, err
		}
		if dep.ProjectID != project.ID {
			return domain.Task{}, domain.E(domain.CodeValidation, "dependency %s belongs to another project", id)
		}
		task.Dependencies = append(task.Dependencies, id)
	}
	if err := task.Validate(); err != nil {
		return domain.Task{}, err
	}
	event := s.event(task.ID, "submitted", "task submitted", map[string]any{
		"type": string(task.Type), "target": string(task.Target), "selected": selected,
		"timeout_ms": task.TimeoutMS, "max_attempts": task.MaxAttempts, "retry_on": task.RetryOn,
		"dependencies": task.Dependencies,
	})
	if err := db.Orchestration().CreateTask(ctx, task, event); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

func normalizeCapabilities(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		cap := strings.ToLower(strings.TrimSpace(raw))
		if cap == "" || seen[cap] {
			continue
		}
		seen[cap] = true
		out = append(out, cap)
	}
	sort.Strings(out)
	return out
}

func matchProviderCapabilities(role string, llmPort ports.LLM, required []string) error {
	if llmPort == nil {
		return domain.E(domain.CodeConfig, "LLM role %q resolved to no provider adapter", role)
	}
	caps := llmPort.Capabilities()
	for _, cap := range normalizeCapabilities(required) {
		var ok bool
		switch cap {
		case "structured-output":
			ok = caps.StructuredOutput
		case "json-schema":
			ok = caps.JSONSchema
		case "streaming":
			ok = caps.Streaming
		case "vision":
			ok = caps.Vision
		case "tools":
			ok = caps.Tools
		default:
			return domain.E(domain.CodeValidation, "provider capability %q is not a known provider capability", cap)
		}
		if !ok {
			return domain.E(domain.CodeCapability, "LLM role %q does not support required capability %q", role, cap).
				WithHint("choose a different role in [roles] or task input.role")
		}
	}
	return nil
}

func agentCapabilitySet(info ports.AgentInfo, cfg config.AgentConfig) map[string]bool {
	set := map[string]bool{}
	caps := info.Capabilities
	if caps.StructuredOutput {
		set["structured-output"] = true
	}
	if caps.Streaming {
		set["streaming"] = true
	}
	if caps.FileEdits {
		set["file-edits"] = true
	}
	if caps.Shell {
		set["shell"] = true
	}
	if caps.ModelSelection {
		set["model-selection"] = true
	}
	for _, perm := range caps.Permissions {
		set[string(perm)] = true
		set["permission:"+string(perm)] = true
	}
	if perm := strings.TrimSpace(cfg.Permissions); perm != "" {
		set[perm] = true
		set["permission:"+perm] = true
	}
	for _, tag := range cfg.Capabilities {
		if tag = strings.ToLower(strings.TrimSpace(tag)); tag != "" {
			set[tag] = true
		}
	}
	return set
}

func agentSupportsPermission(info ports.AgentInfo, cfg config.AgentConfig, permission string) bool {
	for _, perm := range info.Capabilities.Permissions {
		if string(perm) == permission {
			return true
		}
	}
	if strings.TrimSpace(cfg.Permissions) == permission {
		return true
	}
	return false
}

func agentAllowsTaskType(cfg config.AgentConfig, taskType domain.TaskType) bool {
	if len(cfg.TaskTypes) == 0 {
		return true
	}
	for _, allowed := range cfg.TaskTypes {
		if allowed == string(taskType) {
			return true
		}
	}
	return false
}

func (s *Service) selectAgent(ctx context.Context, runner AgentRunner, def domain.TaskDefinition, taskType domain.TaskType, caps []string, permission, explicit string) (string, error) {
	infos := runner.List(ctx)
	required := normalizeCapabilities(caps)
	explicit = strings.TrimSpace(explicit)
	var candidates, reasons []string
	byName := map[string]ports.AgentInfo{}
	for _, info := range infos {
		byName[info.Name] = info
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	if explicit != "" {
		info, ok := byName[explicit]
		if !ok {
			return "", domain.E(domain.CodeNotFound, "agent %q is not configured", explicit).
				WithHint("run newton agent list to see configured agents")
		}
		if !info.Available {
			msg := info.Error
			if msg == "" {
				msg = "executable was not found"
			}
			return "", domain.E(domain.CodeCapability, "agent %q is not available: %s", explicit, msg)
		}
		cfg := s.cfg.Config.Agents[explicit]
		if err := s.agentCompatibility(info, cfg, def, taskType, required, permission); err != "" {
			return "", domain.E(domain.CodeCapability, "agent %q cannot run this task: %s", explicit, err)
		}
		return explicit, nil
	}
	for _, name := range names {
		info := byName[name]
		cfg, ok := s.cfg.Config.Agents[name]
		if !ok {
			continue
		}
		if !info.Available {
			reasons = append(reasons, name+": not available")
			continue
		}
		if problem := s.agentCompatibility(info, cfg, def, taskType, required, permission); problem != "" {
			reasons = append(reasons, name+": "+problem)
			continue
		}
		candidates = append(candidates, name)
	}
	if len(candidates) == 0 {
		err := domain.E(domain.CodeCapability, "no configured agent matches task type %s with capabilities %v", taskType, required).
			WithHint("configure [agents.<name>] task_types/capabilities or pass --agent; the task can also be run by a provider role where supported")
		if len(reasons) > 0 {
			err = err.WithDetail("rejected: %s", strings.Join(reasons, "; "))
		}
		return "", err
	}
	return candidates[0], nil
}

func (s *Service) agentCompatibility(info ports.AgentInfo, cfg config.AgentConfig, def domain.TaskDefinition, taskType domain.TaskType, required []string, permission string) string {
	if !agentAllowsTaskType(cfg, taskType) {
		return "task type is not in task_types"
	}
	if !agentSupportsPermission(info, cfg, permission) {
		return "permission " + permission + " is not supported"
	}
	set := agentCapabilitySet(info, cfg)
	for _, cap := range required {
		if strings.HasPrefix(cap, "permission:") {
			if !set[cap] {
				return "missing " + cap
			}
			continue
		}
		if !set[cap] {
			return "missing capability " + cap
		}
	}
	return ""
}

// ListTasks returns a project's tasks, newest first.
func (s *Service) ListTasks(ctx context.Context, projectRef string, status domain.TaskStatus, limit int) ([]domain.Task, error) {
	if status != "" && !status.Valid() {
		return nil, domain.E(domain.CodeValidation, "unknown task status %q", status)
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Orchestration().ListTasks(ctx, project.ID, status, limit)
}

// GetTask loads one task with its history and accepted artifacts.
func (s *Service) GetTask(ctx context.Context, taskRef string) (TaskDetailResult, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(taskRef))
	if err != nil {
		return TaskDetailResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return TaskDetailResult{}, err
	}
	task, err := db.Orchestration().GetTask(ctx, id)
	if err != nil {
		return TaskDetailResult{}, err
	}
	events, err := db.Orchestration().ListEvents(ctx, id)
	if err != nil {
		return TaskDetailResult{}, err
	}
	artifacts, err := db.Orchestration().ListArtifacts(ctx, task.ProjectID)
	if err != nil {
		return TaskDetailResult{}, err
	}
	mine := make([]domain.TaskArtifact, 0)
	for _, artifact := range artifacts {
		if artifact.TaskID == id {
			mine = append(mine, artifact)
		}
	}
	return TaskDetailResult{Task: task, Events: events, Artifacts: mine}, nil
}

// TaskHistory returns one task's append-only event history.
func (s *Service) TaskHistory(ctx context.Context, taskRef string) ([]domain.TaskEvent, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(taskRef))
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := db.Orchestration().GetTask(ctx, id); err != nil {
		return nil, err
	}
	return db.Orchestration().ListEvents(ctx, id)
}

// ListPendingTasks lists tasks awaiting an explicit human decision.
func (s *Service) ListPendingTasks(ctx context.Context, projectRef string) ([]domain.Task, error) {
	return s.ListTasks(ctx, projectRef, domain.TaskAwaitingApproval, 0)
}

// ListAcceptedArtifacts lists only artifacts from accepted tasks.
func (s *Service) ListAcceptedArtifacts(ctx context.Context, projectRef string) ([]domain.TaskArtifact, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Orchestration().ListArtifacts(ctx, project.ID)
}

// buildTaskContract gathers Newton's established reference evidence, citations,
// recipes and brief constraints for one task. It reads only stored Newton
// facts; it never invents evidence.
func (s *Service) buildTaskContract(ctx context.Context, task domain.Task) (domain.TaskContract, []byte, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return domain.TaskContract{}, nil, err
	}
	contract := domain.TaskContract{
		SchemaVersion:   domain.OrchestrationSchemaVersion,
		TaskID:          task.ID,
		ProjectID:       task.ProjectID,
		TaskType:        task.Type,
		Title:           task.Title,
		Authority:       domain.ContractAuthority,
		ExpectedOutputs: append([]string(nil), task.ExpectedOutputs...),
		Workspace:       task.Workspace,
		Permission:      task.Permission,
	}
	citationSet := map[string]bool{}
	addCitation := func(c string) {
		c = strings.TrimSpace(c)
		if c == "" || citationSet[c] {
			return
		}
		citationSet[c] = true
		contract.Citations = append(contract.Citations, c)
	}

	var brief domain.CreativeBrief
	var briefHash string
	if raw, ok, err := db.Projects().LoadBrief(ctx, task.ProjectID); err != nil {
		return domain.TaskContract{}, nil, err
	} else if ok {
		if err := json.Unmarshal([]byte(raw), &brief); err != nil {
			return domain.TaskContract{}, nil, domain.E(domain.CodeInternal, "decode stored brief: %v", err).WithCause(err)
		}
		hash, err := brief.BriefHash()
		if err != nil {
			return domain.TaskContract{}, nil, err
		}
		briefHash = hash
		contract.Constraints = append(contract.Constraints, brief.Constraints...)
		if contextRaw, err := json.Marshal(map[string]any{
			"brief": brief, "brief_hash": briefHash,
		}); err == nil {
			contract.ProjectContext = contextRaw
		}
	}

	refs, err := db.References().List(ctx, task.ProjectID)
	if err != nil {
		return domain.TaskContract{}, nil, err
	}
	for _, ref := range refs {
		cite := "ref:" + ref.ID.String()
		addCitation(cite)
		contract.Evidence = append(contract.Evidence, domain.ContractEvidence{
			Kind: "reference", ReferenceID: ref.ID.String(), Citation: cite,
			Observed: true, Detail: string(ref.Kind) + ": " + ref.SourceURI,
		})
		segments, err := db.Segments().ListForReference(ctx, ref.ID)
		if err != nil {
			return domain.TaskContract{}, nil, err
		}
		ranges := map[string]domain.TimeRange{}
		for _, seg := range segments {
			ranges[seg.ID] = seg.Range
		}
		observations, err := db.Observations().ListForReference(ctx, ref.ID)
		if err != nil {
			return domain.TaskContract{}, nil, err
		}
		for _, obs := range observations {
			cite := "ref:" + ref.ID.String() + "#seg:" + obs.SegmentID + ":" + string(obs.Kind)
			addCitation(cite)
			rng := ranges[obs.SegmentID]
			detail := observationSummary(obs.Payload)
			contract.Evidence = append(contract.Evidence, domain.ContractEvidence{
				Kind: "observation", ReferenceID: ref.ID.String(), SegmentID: obs.SegmentID,
				ObservationKind: string(obs.Kind), Citation: cite,
				StartMS: int64(rng.Start), EndMS: int64(rng.End),
				Confidence: obs.Confidence, Observed: true,
				Extractor: obs.Extractor, Detail: detail,
			})
		}
	}
	recipes, err := db.Recipes().List(ctx, sqlstore.RecipeFilter{
		ProjectID: task.ProjectID, IncludeGlobal: true,
		Status: domain.RecipePromoted, Limit: 64,
	})
	if err != nil {
		return domain.TaskContract{}, nil, err
	}
	for _, recipe := range recipes {
		cite := "recipe:" + string(recipe.ID) + "@" + recipe.Version
		addCitation(cite)
		contract.Evidence = append(contract.Evidence, domain.ContractEvidence{
			Kind: "recipe", Citation: cite, Observed: false, Extractor: "newton",
			Detail: recipe.Name + " (" + string(recipe.Category) + ")",
		})
	}

	var in domain.DelegationInput
	if task.Target == domain.TargetAgent {
		if err := json.Unmarshal(task.Input, &in); err != nil {
			return domain.TaskContract{}, nil, domain.E(domain.CodeInternal, "decode task input: %v", err).WithCause(err)
		}
		contract.Instructions = in.Instructions
		contract.ExpectedFiles = append([]string(nil), in.ExpectedFiles...)
		contract.AssetID = in.AssetID
		contract.AssetKind = string(in.AssetKind)
		contract.Constraints = append(contract.Constraints, in.Constraints...)
	} else {
		var pin domain.ProviderTaskInput
		if err := json.Unmarshal(task.Input, &pin); err != nil {
			return domain.TaskContract{}, nil, domain.E(domain.CodeInternal, "decode task input: %v", err).WithCause(err)
		}
		contract.Instructions = pin.Prompt
	}
	raw, err := json.Marshal(contract)
	if err != nil {
		return domain.TaskContract{}, nil, domain.E(domain.CodeInternal, "encode task contract: %v", err).WithCause(err)
	}
	return contract, raw, nil
}

func observationSummary(payload []byte) string {
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err == nil {
		for _, key := range []string{"summary", "description", "text", "label", "value"} {
			if v, ok := obj[key]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return truncateString(s, 300)
				}
			}
		}
	}
	return truncateString(strings.TrimSpace(string(payload)), 300)
}

func truncateString(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func (s *Service) saveTaskWithEvent(ctx context.Context, task *domain.Task, kind, message string, detail any) error {
	task.UpdatedAt = s.nowMillis()
	if task.UpdatedAt < task.CreatedAt {
		task.UpdatedAt = task.CreatedAt
	}
	ev := s.event(task.ID, kind, message, detail)
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	return db.Orchestration().SaveTask(ctx, *task, &ev)
}

// RunTask executes one pending task once, validating its output and applying
// the retry policy. Agent outputs always stop in awaiting_approval; only a
// provider output that passes deterministic JSON validation is auto-accepted.
func (s *Service) RunTask(ctx context.Context, taskRef string) (domain.Task, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(taskRef))
	if err != nil {
		return domain.Task{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	task, err := db.Orchestration().GetTask(ctx, id)
	if err != nil {
		return domain.Task{}, err
	}
	if task.Status != domain.TaskPending {
		return task, domain.E(domain.CodeConflict, "task %s is %s, not pending", task.ID, task.Status)
	}
	for _, depID := range task.Dependencies {
		dep, err := db.Orchestration().GetTask(ctx, depID)
		if err != nil {
			return task, err
		}
		if dep.Status != domain.TaskAccepted {
			return task, domain.E(domain.CodeConflict, "task %s depends on %s which is %s, not accepted", task.ID, depID, dep.Status).
				WithHint("accept the dependency, or run newton orchestrate advance after review")
		}
	}
	task.Status = domain.TaskRunning
	task.Attempt++
	task.StatusReason = ""
	task.FailureClass = ""
	started := s.nowMillis()
	task.StartedAt = &started
	task.FinishedAt = nil
	task.Result = nil
	task.Validation = nil
	task.Review = nil
	if err := s.saveTaskWithEvent(ctx, &task, "started", "attempt started", map[string]any{"attempt": task.Attempt}); err != nil {
		return domain.Task{}, err
	}
	contract, contractRaw, err := s.buildTaskContract(ctx, task)
	if err != nil {
		task.Status = domain.TaskFailed
		task.FailureClass = domain.FailureConfig
		task.StatusReason = err.Error()
		finished := s.nowMillis()
		task.FinishedAt = &finished
		_ = s.saveTaskWithEvent(ctx, &task, "failed", "contract build failed", map[string]any{"failure_class": task.FailureClass})
		return task, err
	}
	contractHash, err := domain.HashJSON(contract)
	if err != nil {
		return domain.Task{}, err
	}
	if task.Target == domain.TargetProvider {
		return s.runProviderTask(ctx, &task, contractRaw, contractHash)
	}
	return s.runAgentTask(ctx, &task, contractRaw, contractHash)
}

func (s *Service) finishFailure(ctx context.Context, task *domain.Task, status domain.TaskStatus, failureClass, reason string, detail any) (domain.Task, error) {
	task.Status = status
	task.FailureClass = failureClass
	task.StatusReason = truncateString(reason, 500)
	finished := s.nowMillis()
	task.FinishedAt = &finished
	if failureClass != domain.FailureCanceled && task.ShouldRetry(failureClass) && status.CanTransitionTo(domain.TaskPending) {
		task.Status = domain.TaskPending
		task.FinishedAt = nil
		task.StatusReason = "retry scheduled after " + failureClass + " failure"
		if err := s.saveTaskWithEvent(ctx, task, "retry_scheduled", "bounded retry policy scheduled another attempt", map[string]any{
			"failure_class": failureClass, "attempt": task.Attempt, "max_attempts": task.MaxAttempts, "detail": detail,
		}); err != nil {
			return *task, err
		}
		return *task, nil
	}
	if err := s.saveTaskWithEvent(ctx, task, string(status), task.StatusReason, detail); err != nil {
		return *task, err
	}
	return *task, domain.E(domain.CodeTransient, "task %s %s: %s", task.ID, status, task.StatusReason)
}

func runWithCancelMarker(ctx context.Context, marker string, timeout time.Duration, parent context.Context) (context.Context, context.CancelFunc) {
	runCtx, cancelRun := context.WithCancel(parent)
	timeoutCtx, cancelTimeout := context.WithTimeout(runCtx, timeout)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-timeoutCtx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(marker); err == nil {
					cancelRun()
					return
				}
			}
		}
	}()
	return timeoutCtx, func() {
		close(done)
		cancelTimeout()
		cancelRun()
	}
}

func classifyContextError(ctx context.Context, runCtx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return domain.FailureTimeout
	}
	if ctx.Err() != nil {
		return domain.FailureCanceled
	}
	if runCtx.Err() != nil {
		return domain.FailureCanceled
	}
	return ""
}

func classifyAgentError(runErr error) string {
	if runErr == nil {
		return ""
	}
	switch domain.CodeOf(runErr) {
	case domain.CodeCanceled:
		return domain.FailureCanceled
	case domain.CodeTransient, domain.CodeRateLimited:
		return domain.FailureTransient
	case domain.CodeConfig, domain.CodeCapability:
		return domain.FailureConfig
	case domain.CodeValidation:
		return domain.FailureValidation
	default:
		return domain.FailureStart
	}
}

func classifyLLMError(runErr error) string {
	if runErr == nil {
		return ""
	}
	switch domain.CodeOf(runErr) {
	case domain.CodeCanceled:
		return domain.FailureCanceled
	case domain.CodeTransient, domain.CodeRateLimited:
		return domain.FailureTransient
	case domain.CodeConfig, domain.CodeCapability:
		return domain.FailureConfig
	case domain.CodeValidation:
		return domain.FailureValidation
	default:
		return domain.FailureExit
	}
}

func (s *Service) runProviderTask(parent context.Context, task *domain.Task, contractRaw []byte, contractHash string) (domain.Task, error) {
	var in domain.ProviderTaskInput
	if err := json.Unmarshal(task.Input, &in); err != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureValidation, "decode provider input: "+err.Error(), nil)
	}
	binder, err := s.llmBinder()
	if err != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureConfig, err.Error(), nil)
	}
	binding, err := binder.Resolve(task.Role)
	if err != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureConfig, err.Error(), nil)
	}
	timeout := time.Duration(task.TimeoutMS) * time.Millisecond
	runCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	system := strings.TrimSpace(in.System)
	if system == "" {
		system = "You are a structured reasoning helper for Newton."
	}
	system += "\n\n" + domain.ContractAuthority
	prompt := in.Prompt + "\n\nNewton task contract (JSON):\n" + string(contractRaw)
	req := ports.LLMRequest{
		System:         system,
		Messages:       []ports.LLMMessage{{Role: "user", Content: prompt}},
		MaxTokens:      in.MaxTokens,
		ResponseFormat: "json",
	}
	resp, callErr := binding.LLM.Complete(runCtx, req)
	if callErr != nil {
		class := classifyContextError(parent, runCtx)
		if class == "" {
			class = classifyLLMError(callErr)
		}
		status := domain.TaskFailed
		switch class {
		case domain.FailureTimeout:
			status = domain.TaskTimedOut
		case domain.FailureCanceled:
			status = domain.TaskCanceled
		}
		task.Result = &domain.TaskResult{
			ContractSHA256: contractHash, Citations: append([]string(nil), contractCitations(contractRaw)...),
			BriefHash: contractBriefHash(contractRaw),
		}
		task.Validation = &domain.TaskValidation{
			Valid: false, ExpectedOutputs: append([]string(nil), task.ExpectedOutputs...),
			Problems: []string{firstMessage(callErr)}, CheckedAt: s.nowMillis(),
		}
		return s.finishFailure(parent, task, status, class, firstMessage(callErr), map[string]any{
			"failure_class": class, "provider": binding.Provider, "model": binding.Model,
		})
	}
	contentHash := sha256String(resp.Content)
	identity := resp.Identity
	if identity.Provider == "" {
		identity.Provider = binding.Provider
	}
	if identity.Model == "" {
		identity.Model = binding.Model
	}
	exec := &domain.ProviderExecution{
		Role: binding.Role, Provider: identity.Provider, Model: identity.Model,
		Content: resp.Content, ContentSHA256: contentHash,
		PromptTokens: resp.Usage.PromptTokens, CompletionTokens: resp.Usage.CompletionTokens,
		TotalTokens: resp.Usage.TotalTokens,
	}
	result := &domain.TaskResult{
		Text: resp.Content, Provider: exec, ContractSHA256: contractHash,
		BriefHash: contractBriefHash(contractRaw),
	}
	result.Output, result.Citations, result.EvidenceCount, result.ReferenceCount,
		result.ObservationCount, result.RecipeCount = contractResultMetadata(contractRaw)
	task.Result = result
	output, problems := domain.ParseRequiredKeys(resp.Content, in.RequiredKeys)
	if len(problems) == 0 {
		problems = append(problems, s.validateTypedProviderOutput(runCtx, task, output)...)
	}
	validation := &domain.TaskValidation{
		Valid: len(problems) == 0, ExpectedOutputs: append([]string(nil), task.ExpectedOutputs...),
		Problems: problems, CheckedAt: s.nowMillis(),
	}
	task.Validation = validation
	if !validation.Valid {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureValidation,
			strings.Join(problems, "; "), map[string]any{"problems": problems})
	}
	result.Output = output
	finished := s.nowMillis()
	task.Status = domain.TaskAccepted
	task.FailureClass = ""
	task.StatusReason = "accepted after deterministic output validation"
	task.FinishedAt = &finished
	if err := s.saveTaskWithEvent(parent, task, "accepted", task.StatusReason, map[string]any{
		"provider": identity.Provider, "model": identity.Model, "validation": validation,
	}); err != nil {
		return *task, err
	}
	return *task, nil
}

// decodeStrictJSON decodes one JSON object and rejects unknown fields and
// trailing tokens. Typed provider outputs use the same domain contracts as
// generated creative artifacts.
func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func (s *Service) validateTypedProviderOutput(ctx context.Context, task *domain.Task, output json.RawMessage) []string {
	switch task.Type {
	case domain.TaskTypeCreativeDirection:
		return s.validateDirectionTaskOutput(ctx, task.ProjectID, output)
	case domain.TaskTypeCreativeInterpret:
		return s.validateInterpretTaskOutput(ctx, task.ProjectID, output)
	default:
		return nil
	}
}

// validateDirectionTaskOutput enforces the typed direction proposal contract
// and requires every cited recipe, pattern and primitive to exist in Newton's
// stored library for the project.
func (s *Service) validateDirectionTaskOutput(ctx context.Context, projectID domain.ProjectID, output json.RawMessage) []string {
	var proposal domain.DirectionProposal
	if err := decodeStrictJSON(output, &proposal); err != nil {
		return []string{"direction output is not a typed direction proposal: " + err.Error()}
	}
	var problems []string
	if err := proposal.ValidateProposal(); err != nil {
		problems = append(problems, "direction proposal: "+err.Error())
	}
	db, err := s.DB(ctx)
	if err != nil {
		return append(problems, "load creative library: "+err.Error())
	}
	allRecipes, err := db.Recipes().List(ctx, sqlstore.RecipeFilter{ProjectID: projectID, IncludeGlobal: true})
	if err != nil {
		return append(problems, "load recipes: "+err.Error())
	}
	recipeSet := map[string]bool{}
	for _, recipe := range allRecipes {
		if recipe.Status == domain.RecipeValidated || recipe.Status == domain.RecipePromoted {
			recipeSet[recipe.ID.String()] = true
		}
	}
	patterns, err := db.Patterns().List(ctx, sqlstore.PatternFilter{ProjectID: projectID})
	if err != nil {
		return append(problems, "load patterns: "+err.Error())
	}
	patternSet := map[string]bool{}
	for _, pattern := range patterns {
		patternSet[pattern.ID.String()] = true
	}
	primitives, err := s.ListPrimitives(ctx)
	if err != nil {
		return append(problems, "load primitives: "+err.Error())
	}
	primitiveSet := map[string]domain.Primitive{}
	for _, primitive := range primitives {
		primitiveSet[primitive.Name] = primitive
	}
	problems = append(problems, validateProposalReferences(proposal, recipeSet, patternSet, primitiveSet)...)
	return problems
}

// validateInterpretTaskOutput enforces the typed motion-inference contract and
// requires every claim to cite a real segment inside this project's references.
func (s *Service) validateInterpretTaskOutput(ctx context.Context, projectID domain.ProjectID, output json.RawMessage) []string {
	var inference domain.MotionInference
	if err := decodeStrictJSON(output, &inference); err != nil {
		return []string{"interpret output is not a typed motion inference: " + err.Error()}
	}
	var problems []string
	if len(inference.Patterns) == 0 && strings.TrimSpace(inference.Summary) == "" {
		problems = append(problems, "interpret output has no patterns or summary")
	}
	if len(inference.Patterns) > 64 {
		problems = append(problems, "interpret output exceeds 64 patterns")
	}
	db, err := s.DB(ctx)
	if err != nil {
		return append(problems, "load reference segments: "+err.Error())
	}
	refs, err := db.References().List(ctx, projectID)
	if err != nil {
		return append(problems, "load references: "+err.Error())
	}
	segments := map[string]domain.Segment{}
	for _, ref := range refs {
		items, err := db.Segments().ListForReference(ctx, ref.ID)
		if err != nil {
			return append(problems, "load segments: "+err.Error())
		}
		for _, segment := range items {
			segments[segment.ID] = segment
		}
	}
	for i, claim := range inference.Patterns {
		segment, ok := segments[claim.SegmentID]
		if !ok {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: unknown segment_id "+strconv.Quote(claim.SegmentID))
			continue
		}
		if !claim.Kind.Valid() {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: unknown kind "+strconv.Quote(string(claim.Kind)))
		}
		behavior := strings.TrimSpace(claim.Behavior)
		if behavior == "" || strings.ContainsAny(behavior, " \t\n") {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: invalid behavior "+strconv.Quote(claim.Behavior))
		}
		if claim.Start < segment.Range.Start || claim.End > segment.Range.End || claim.End <= claim.Start {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: range is outside segment "+claim.SegmentID)
		}
		if claim.Confidence <= 0 || claim.Confidence > 1 {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: confidence is outside (0,1]")
		}
		if strings.TrimSpace(claim.Rationale) == "" {
			problems = append(problems, "patterns["+strconv.Itoa(i)+"]: rationale is empty")
		}
	}
	return problems
}

func contractCitations(raw []byte) []string {
	var contract domain.TaskContract
	if json.Unmarshal(raw, &contract) != nil {
		return nil
	}
	return contract.Citations
}
func contractBriefHash(raw []byte) string {
	var contract domain.TaskContract
	if json.Unmarshal(raw, &contract) != nil {
		return ""
	}
	var ctx struct {
		BriefHash string `json:"brief_hash"`
	}
	if len(contract.ProjectContext) > 0 {
		_ = json.Unmarshal(contract.ProjectContext, &ctx)
	}
	return ctx.BriefHash
}
func contractResultMetadata(raw []byte) (json.RawMessage, []string, int, int, int, int) {
	var contract domain.TaskContract
	if json.Unmarshal(raw, &contract) != nil {
		return nil, nil, 0, 0, 0, 0
	}
	refs, obs, recipes := 0, 0, 0
	for _, ev := range contract.Evidence {
		switch ev.Kind {
		case "reference":
			refs++
		case "observation":
			obs++
		case "recipe":
			recipes++
		}
	}
	return nil, contract.Citations, len(contract.Evidence), refs, obs, recipes
}

func (s *Service) runAgentTask(parent context.Context, task *domain.Task, contractRaw []byte, contractHash string) (domain.Task, error) {
	var in domain.DelegationInput
	if err := json.Unmarshal(task.Input, &in); err != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureValidation, "decode delegation input: "+err.Error(), nil)
	}
	baseline, snapErr := snapshotWorkspace(task.Workspace)
	if snapErr != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureValidation, "workspace baseline: "+snapErr.Error(), nil)
	}
	runner, err := s.agentRunner()
	if err != nil {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureConfig, err.Error(), nil)
	}
	prompt := task.Title + "\n\n" + in.Instructions
	agentTask := ports.AgentTask{
		Task: prompt, Context: contractRaw, Workspace: task.Workspace,
		Timeout:    time.Duration(task.TimeoutMS) * time.Millisecond,
		Permission: ports.AgentPermission(task.Permission),
		Metadata: map[string]string{
			"newton_task_id": task.ID.String(), "newton_task_type": string(task.Type),
			"newton_contract_sha256": contractHash,
		},
	}
	marker := filepath.Join(s.paths.Home, "orchestration", "cancel", task.ID.String()+".cancel")
	_ = os.Remove(marker)
	timeout := time.Duration(task.TimeoutMS) * time.Millisecond
	runCtx, cancel := runWithCancelMarker(parent, marker, timeout, parent)
	defer func() {
		cancel()
		_ = os.Remove(marker)
	}()
	result, runErr := runner.Run(runCtx, task.Selected, agentTask)
	if runErr == nil {
		if result.RunID == "" {
			result.RunID = domain.NewAgentRunID().String()
		}
		if result.StartedAt.IsZero() {
			result.StartedAt = s.clock.Now()
		}
		if result.FinishedAt.IsZero() {
			result.FinishedAt = s.clock.Now()
		}
	}
	command := make([]string, len(result.Command))
	for i, arg := range result.Command {
		command[i] = obs.RedactString(arg)
	}
	exec := &domain.AgentExecution{
		RunID: result.RunID, Agent: result.Agent, Kind: result.Kind, Version: result.Version,
		Status: string(result.Status), ExitCode: result.ExitCode,
		Stdout: obs.RedactString(result.Stdout), Stderr: obs.RedactString(result.Stderr),
		StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated,
		Output: result.Output, Command: command, Workspace: result.Workspace,
		Permission: string(result.Permission), Model: result.Model,
		DurationMS: result.Duration.Milliseconds(), Error: obs.RedactString(result.Error),
	}
	if runErr == nil {
		record := agents.NewRecord(result, agentTask)
		if path, werr := agents.WriteRecord(agents.RecordDir(s.paths.Home), record); werr == nil {
			exec.RecordPath = path
		} else {
			runErr = werr
		}
	}
	if exec.Agent == "" {
		exec.Agent = task.Selected
	}
	if exec.Workspace == "" {
		exec.Workspace = task.Workspace
	}
	if exec.Permission == "" {
		exec.Permission = task.Permission
	}
	taskResult := &domain.TaskResult{Agent: exec, ContractSHA256: contractHash}
	var output json.RawMessage
	output, taskResult.Citations, taskResult.EvidenceCount, taskResult.ReferenceCount,
		taskResult.ObservationCount, taskResult.RecipeCount = contractResultMetadata(contractRaw)
	taskResult.Output = output
	taskResult.BriefHash = contractBriefHash(contractRaw)
	taskResult.Files = nil

	validation := &domain.TaskValidation{
		ExpectedOutputs: append([]string(nil), task.ExpectedOutputs...),
		CheckedAt:       s.nowMillis(),
	}
	post, postErr := snapshotWorkspace(task.Workspace)
	if postErr == nil {
		validation.Changes = workspaceChanges(baseline, post)
	} else {
		validation.Problems = append(validation.Problems, "workspace snapshot after execution: "+postErr.Error())
	}

	failureClass := ""
	failureStatus := domain.TaskFailed
	reason := ""
	switch {
	case runErr != nil:
		failureClass = classifyContextError(parent, runCtx)
		if failureClass == "" {
			failureClass = classifyAgentError(runErr)
		}
		reason = firstMessage(runErr)
		if failureClass == domain.FailureTimeout {
			failureStatus = domain.TaskTimedOut
		} else if failureClass == domain.FailureCanceled {
			failureStatus = domain.TaskCanceled
		}
	case result.Status != ports.AgentSucceeded:
		switch result.Status {
		case ports.AgentTimedOut:
			failureClass = domain.FailureTimeout
			failureStatus = domain.TaskTimedOut
		case ports.AgentCanceled:
			failureClass = domain.FailureCanceled
			failureStatus = domain.TaskCanceled
		default:
			failureClass = classifyContextError(parent, runCtx)
			if failureClass == "" {
				failureClass = domain.FailureExit
			}
		}
		reason = result.Error
		if reason == "" {
			reason = "agent finished with status " + string(result.Status)
		}
	}
	if failureClass != "" {
		validation.Valid = false
		validation.Problems = append(validation.Problems, "agent execution failed: "+reason)
		task.Result = taskResult
		task.Validation = validation
		return s.finishFailure(parent, task, failureStatus, failureClass, reason, map[string]any{
			"failure_class": failureClass, "run_id": exec.RunID, "agent": exec.Agent,
			"exit_code": exec.ExitCode, "changes": len(validation.Changes),
		})
	}

	if result.StdoutTruncated || result.StderrTruncated {
		validation.Warnings = append(validation.Warnings, "agent output was truncated at the configured limit")
	}
	changeByPath := map[string]string{}
	for _, change := range validation.Changes {
		changeByPath[change.Path] = change.Change
	}
	expected := make([]string, 0, len(in.ExpectedFiles))
	for _, rawPath := range in.ExpectedFiles {
		rel := filepath.ToSlash(filepath.Clean(rawPath))
		expected = append(expected, rel)
		file, data, problem := readWorkspaceOutput(task.Workspace, rel)
		if problem != "" {
			validation.Problems = append(validation.Problems, problem)
			continue
		}
		file.Change = changeByPath[rel]
		if file.Change == "" {
			file.Change = "unchanged"
		}
		validation.Outputs = append(validation.Outputs, file)
		if assetTask(task.Type) {
			validation.Problems = append(validation.Problems, validateAssetBytes(in.AssetKind, rel, data)...)
		}
		taskResult.Files = append(taskResult.Files, file)
	}
	if len(validation.Changes) == 0 {
		validation.Warnings = append(validation.Warnings, "no workspace file changes were observed since the task started")
	}
	validation.Valid = len(validation.Problems) == 0
	task.Result = taskResult
	task.Validation = validation
	if !validation.Valid {
		return s.finishFailure(parent, task, domain.TaskFailed, domain.FailureValidation,
			strings.Join(validation.Problems, "; "), map[string]any{"problems": validation.Problems})
	}
	finished := s.nowMillis()
	task.Status = domain.TaskAwaitingApproval
	task.FailureClass = ""
	task.StatusReason = "awaiting human approval"
	task.FinishedAt = &finished
	if err := s.saveTaskWithEvent(parent, task, "awaiting_approval", task.StatusReason, map[string]any{
		"agent": exec.Agent, "run_id": exec.RunID, "changes": len(validation.Changes),
		"outputs": len(validation.Outputs),
	}); err != nil {
		return *task, err
	}
	return *task, nil
}

func assetTask(t domain.TaskType) bool {
	return t == domain.TaskTypeAssetCreate || t == domain.TaskTypeAssetModify
}

func validateAssetBytes(kind domain.AssetKind, rel string, data []byte) []string {
	if kind != domain.AssetImage && kind != domain.AssetLogo {
		return nil
	}
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif":
		if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
			return []string{"expected image file " + rel + " is not a valid image: " + err.Error()}
		}
	case ".webp":
		if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return []string{"expected image file " + rel + " is not a valid WebP image"}
		}
	case ".svg":
		if !bytes.Contains(bytes.ToLower(data), []byte("<svg")) {
			return []string{"expected image file " + rel + " does not contain an <svg> element"}
		}
	default:
		return []string{"expected image file " + rel + " has an unsupported extension " + ext}
	}
	return nil
}

type fileState struct {
	size int64
	hash string
}

func snapshotWorkspace(root string) (map[string]fileState, error) {
	files := map[string]fileState{}
	total := int64(0)
	count := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		count++
		if count > maxSnapshotFiles {
			return domain.E(domain.CodeValidation, "workspace has more than %d files", maxSnapshotFiles)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if info.Size() > maxSnapshotFileSize {
			return domain.E(domain.CodeValidation, "workspace file %s exceeds %d bytes", rel, maxSnapshotFileSize)
		}
		total += info.Size()
		if total > maxSnapshotTotal {
			return domain.E(domain.CodeValidation, "workspace exceeds %d bytes", maxSnapshotTotal)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = fileState{size: int64(len(data)), hash: sha256String(string(data))}
		return nil
	})
	if err != nil {
		if code := domain.CodeOf(err); code != "" {
			return nil, err
		}
		return nil, domain.E(domain.CodeInternal, "walk workspace: %v", err).WithCause(err)
	}
	return files, nil
}

func workspaceChanges(before, after map[string]fileState) []domain.TaskFile {
	paths := map[string]bool{}
	for p := range before {
		paths[p] = true
	}
	for p := range after {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	var changes []domain.TaskFile
	for _, p := range sorted {
		b, hadBefore := before[p]
		a, hasAfter := after[p]
		switch {
		case !hadBefore && hasAfter:
			changes = append(changes, domain.TaskFile{Path: p, SHA256: a.hash, Bytes: a.size, Change: "created"})
		case hadBefore && !hasAfter:
			changes = append(changes, domain.TaskFile{Path: p, SHA256: b.hash, Bytes: b.size, Change: "deleted"})
		case b.hash != a.hash:
			changes = append(changes, domain.TaskFile{Path: p, SHA256: a.hash, Bytes: a.size, Change: "modified"})
		}
	}
	return changes
}

func withinRoot(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readWorkspaceOutput(root, rel string) (domain.TaskFile, []byte, string) {
	joined := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(joined)
	if err != nil {
		if os.IsNotExist(err) {
			return domain.TaskFile{}, nil, "expected output file " + rel + " does not exist"
		}
		return domain.TaskFile{}, nil, "expected output file " + rel + " cannot be read: " + err.Error()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return domain.TaskFile{}, nil, "expected output file " + rel + " is a symlink"
	}
	if !info.Mode().IsRegular() {
		return domain.TaskFile{}, nil, "expected output file " + rel + " is not a regular file"
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil || !withinRoot(root, resolved) {
		return domain.TaskFile{}, nil, "expected output file " + rel + " escapes the workspace"
	}
	if info.Size() == 0 {
		return domain.TaskFile{}, nil, "expected output file " + rel + " is empty"
	}
	if info.Size() > maxAcceptFileSize {
		return domain.TaskFile{}, nil, "expected output file " + rel + " exceeds the size limit"
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return domain.TaskFile{}, nil, "read expected output file " + rel + ": " + err.Error()
	}
	return domain.TaskFile{Path: rel, SHA256: sha256String(string(data)), Bytes: int64(len(data))}, data, ""
}

// AcceptTask is the explicit human approval that moves a validated agent
// output into Newton's trusted store. It re-hashes every expected output first;
// changed or missing files fail closed.
func (s *Service) AcceptTask(ctx context.Context, opts TaskReviewOptions) (domain.Task, error) {
	task, review, err := s.loadTaskForReview(ctx, opts, domain.ReviewAccepted)
	if err != nil {
		return domain.Task{}, err
	}
	if task.Validation == nil || !task.Validation.Valid {
		return domain.Task{}, domain.E(domain.CodeValidation, "task %s has no valid output validation; it cannot be accepted", task.ID)
	}
	if len(task.Validation.Problems) > 0 {
		return domain.Task{}, domain.E(domain.CodeValidation, "task %s validation has unresolved problems", task.ID)
	}
	var in domain.DelegationInput
	if err := json.Unmarshal(task.Input, &in); err != nil {
		return domain.Task{}, domain.E(domain.CodeInternal, "decode task input: %v", err).WithCause(err)
	}
	byPath := map[string]domain.TaskFile{}
	for _, file := range task.Validation.Outputs {
		byPath[file.Path] = file
	}
	artifacts := make([]domain.TaskArtifact, 0, len(in.ExpectedFiles))
	now := s.nowMillis()
	primary := in.PrimaryOutput
	if primary == "" && len(in.ExpectedFiles) > 0 {
		primary = in.ExpectedFiles[0]
	}
	var primaryData []byte
	for _, rawPath := range in.ExpectedFiles {
		rel := filepath.ToSlash(filepath.Clean(rawPath))
		recorded, ok := byPath[rel]
		if !ok {
			return domain.Task{}, domain.E(domain.CodeConflict, "expected output %s is missing from validation; run the task again", rel)
		}
		current, data, problem := readWorkspaceOutput(task.Workspace, rel)
		if problem != "" {
			return domain.Task{}, domain.E(domain.CodeConflict, "workspace changed before acceptance: %s", problem).
				WithHint("rerun the task; unaccepted files cannot enter production")
		}
		if current.SHA256 != recorded.SHA256 || current.Bytes != recorded.Bytes {
			return domain.Task{}, domain.E(domain.CodeConflict, "workspace file %s changed after validation; rerun the task", rel).
				WithHint("acceptance requires the validated bytes")
		}
		if assetTask(task.Type) {
			if problems := validateAssetBytes(in.AssetKind, rel, data); len(problems) > 0 {
				return domain.Task{}, domain.E(domain.CodeValidation, "%s", strings.Join(problems, "; "))
			}
		}
		artifact := domain.TaskArtifact{
			TaskID: task.ID, ProjectID: task.ProjectID, Kind: "workspace-file",
			WorkspacePath: rel, SHA256: current.SHA256, Bytes: current.Bytes, AcceptedAt: now,
		}
		if rel == primary {
			artifact.AssetID = in.AssetID
			if in.AssetID != "" {
				artifact.Kind = string(in.AssetKind)
			}
			primaryData = data
		}
		artifacts = append(artifacts, artifact)
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	installedPath := ""
	var installedPrevious []byte
	installedHadExisting := false
	installIndex := -1
	if in.AssetID != "" {
		if len(primaryData) == 0 {
			return domain.Task{}, domain.E(domain.CodeValidation, "primary asset output %s was not validated", primary)
		}
		dest := filepath.Join(s.paths.Home, "assets", task.ProjectID.String(), in.AssetID+strings.ToLower(filepath.Ext(primary)))
		dest, err = safeAssetDestination(s.paths.Home, dest)
		if err != nil {
			return domain.Task{}, err
		}
		info, statErr := os.Lstat(dest)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				return domain.Task{}, domain.E(domain.CodeConflict, "asset destination %s is not a regular file", dest)
			}
			existing, readErr := os.ReadFile(dest)
			if readErr != nil {
				return domain.Task{}, domain.E(domain.CodeInternal, "read existing asset: %v", readErr).WithCause(readErr)
			}
			installedHadExisting = true
			installedPrevious = existing
			if sha256String(string(existing)) != sha256String(string(primaryData)) && !opts.Replace {
				return domain.Task{}, domain.E(domain.CodeConflict, "asset %s already exists with different content", in.AssetID).
					WithHint("pass --replace to install the accepted output over the existing asset")
			}
		} else if !os.IsNotExist(statErr) {
			return domain.Task{}, domain.E(domain.CodeInternal, "inspect existing asset: %v", statErr).WithCause(statErr)
		}
		if err := writeFileAtomic(dest, primaryData, 0o644); err != nil {
			return domain.Task{}, err
		}
		check, _, problem := readWorkspaceOutput(filepath.Dir(dest), filepath.Base(dest))
		if problem != "" || check.SHA256 != sha256String(string(primaryData)) {
			if installedHadExisting {
				_ = writeFileAtomic(dest, installedPrevious, 0o644)
			} else {
				_ = os.Remove(dest)
			}
			return domain.Task{}, domain.E(domain.CodeInternal, "installed asset failed hash verification")
		}
		installedPath = dest
		for i := range artifacts {
			if artifacts[i].WorkspacePath == primary {
				installIndex = i
			}
		}
	}
	if installIndex >= 0 {
		artifacts[installIndex].InstalledPath = installedPath
	}
	finished := s.nowMillis()
	task.Status = domain.TaskAccepted
	task.Review = &review
	task.StatusReason = "accepted by " + review.Actor
	task.UpdatedAt = now
	task.FinishedAt = &finished
	if err := task.Validate(); err != nil {
		return domain.Task{}, err
	}
	ev := s.event(task.ID, "accepted", "output accepted by "+review.Actor, map[string]any{
		"actor": review.Actor, "notes": review.Notes, "artifacts": artifacts, "installed_path": installedPath,
	})
	if err := db.Orchestration().AcceptTask(ctx, task, artifacts, ev); err != nil {
		if installedPath != "" {
			if installedHadExisting {
				_ = writeFileAtomic(installedPath, installedPrevious, 0o644)
			} else {
				_ = os.Remove(installedPath)
			}
		}
		return domain.Task{}, err
	}
	return task, nil
}

func safeAssetDestination(home, dest string) (string, error) {
	root, err := filepath.EvalSymlinks(filepath.Join(home, "assets"))
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Join(home, "assets"), 0o755); err != nil {
				return "", domain.E(domain.CodeInternal, "create assets directory: %v", err).WithCause(err)
			}
			root, err = filepath.EvalSymlinks(filepath.Join(home, "assets"))
		}
		if err != nil {
			return "", domain.E(domain.CodeInternal, "resolve assets directory: %v", err).WithCause(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", domain.E(domain.CodeInternal, "create asset directory: %v", err).WithCause(err)
	}
	resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return "", domain.E(domain.CodeInternal, "resolve asset directory: %v", err).WithCause(err)
	}
	if !withinRoot(root, filepath.Join(resolvedDir, filepath.Base(dest))) {
		return "", domain.E(domain.CodeValidation, "asset destination escapes the assets directory")
	}
	return filepath.Join(resolvedDir, filepath.Base(dest)), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".newton-asset-*")
	if err != nil {
		return domain.E(domain.CodeInternal, "create temporary asset: %v", err).WithCause(err)
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return domain.E(domain.CodeInternal, "write temporary asset: %v", err).WithCause(err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return domain.E(domain.CodeInternal, "chmod temporary asset: %v", err).WithCause(err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return domain.E(domain.CodeInternal, "sync temporary asset: %v", err).WithCause(err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return domain.E(domain.CodeInternal, "close temporary asset: %v", err).WithCause(err)
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return domain.E(domain.CodeInternal, "install asset: %v", err).WithCause(err)
	}
	return nil
}

// RejectTask records an explicit human rejection. Validated workspace files
// stay in the agent workspace and never enter production.
func (s *Service) RejectTask(ctx context.Context, opts TaskReviewOptions) (domain.Task, error) {
	task, review, err := s.loadTaskForReview(ctx, opts, domain.ReviewRejected)
	if err != nil {
		return domain.Task{}, err
	}
	finished := s.nowMillis()
	task.Status = domain.TaskRejected
	task.Review = &review
	task.StatusReason = "rejected by " + review.Actor
	task.UpdatedAt = finished
	task.FinishedAt = &finished
	if err := task.Validate(); err != nil {
		return domain.Task{}, err
	}
	if err := s.saveTaskWithEvent(ctx, &task, "rejected", "output rejected by "+review.Actor, map[string]any{
		"actor": review.Actor, "notes": review.Notes,
	}); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

func (s *Service) loadTaskForReview(ctx context.Context, opts TaskReviewOptions, decision domain.TaskReviewDecision) (domain.Task, domain.TaskReview, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(opts.TaskID))
	if err != nil {
		return domain.Task{}, domain.TaskReview{}, err
	}
	review := domain.TaskReview{
		Decision: decision, Actor: strings.TrimSpace(opts.Actor), Notes: strings.TrimSpace(opts.Notes),
		CreatedAt: s.nowMillis(),
	}
	if err := review.Validate(); err != nil {
		return domain.Task{}, domain.TaskReview{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, domain.TaskReview{}, err
	}
	task, err := db.Orchestration().GetTask(ctx, id)
	if err != nil {
		return domain.Task{}, domain.TaskReview{}, err
	}
	if task.Status != domain.TaskAwaitingApproval {
		return domain.Task{}, domain.TaskReview{}, domain.E(domain.CodeConflict,
			"task %s is %s, not awaiting approval", task.ID, task.Status)
	}
	return task, review, nil
}

// CancelTask cancels a pending or waiting task immediately. A running task gets
// a cancellation request marker that its execution goroutine polls; the
// goroutine then records the cancel outcome itself.
func (s *Service) CancelTask(ctx context.Context, taskRef, reason string) (domain.Task, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(taskRef))
	if err != nil {
		return domain.Task{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	task, err := db.Orchestration().GetTask(ctx, id)
	if err != nil {
		return domain.Task{}, err
	}
	reason = truncateString(strings.TrimSpace(reason), 300)
	if reason == "" {
		reason = "canceled by user"
	}
	switch task.Status {
	case domain.TaskCanceled:
		return task, nil
	case domain.TaskPending, domain.TaskAwaitingApproval:
		if !task.Status.CanTransitionTo(domain.TaskCanceled) {
			return task, domain.E(domain.CodeConflict, "task %s cannot be canceled from %s", task.ID, task.Status)
		}
		finished := s.nowMillis()
		task.Status = domain.TaskCanceled
		task.StatusReason = reason
		task.UpdatedAt = finished
		task.FinishedAt = &finished
		if err := s.saveTaskWithEvent(ctx, &task, "canceled", reason, nil); err != nil {
			return domain.Task{}, err
		}
		return task, nil
	case domain.TaskRunning:
		marker := filepath.Join(s.paths.Home, "orchestration", "cancel", task.ID.String()+".cancel")
		if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
			return domain.Task{}, domain.E(domain.CodeInternal, "create cancel marker directory: %v", err).WithCause(err)
		}
		if err := os.WriteFile(marker, []byte(reason), 0o600); err != nil {
			return domain.Task{}, domain.E(domain.CodeInternal, "write cancel marker: %v", err).WithCause(err)
		}
		task.StatusReason = "cancellation requested: " + reason
		if err := s.saveTaskWithEvent(ctx, &task, "cancel_requested", reason, nil); err != nil {
			return domain.Task{}, err
		}
		return task, nil
	default:
		return task, domain.E(domain.CodeConflict, "task %s is %s and cannot be canceled", task.ID, task.Status)
	}
}

// RetryTask explicitly returns a failed, timed-out, canceled or rejected task
// to pending while attempts remain. Accepted tasks never return to pending.
func (s *Service) RetryTask(ctx context.Context, taskRef string) (domain.Task, error) {
	id, err := domain.ParseTaskID(strings.TrimSpace(taskRef))
	if err != nil {
		return domain.Task{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	task, err := db.Orchestration().GetTask(ctx, id)
	if err != nil {
		return domain.Task{}, err
	}
	if !task.Status.CanTransitionTo(domain.TaskPending) || task.Status == domain.TaskPending {
		return task, domain.E(domain.CodeConflict, "task %s is %s and cannot be retried", task.ID, task.Status)
	}
	if task.Attempt >= task.MaxAttempts {
		return task, domain.E(domain.CodeConflict, "task %s has used all %d attempts", task.ID, task.MaxAttempts).
			WithHint("submit a new task to run it again")
	}
	previous := map[string]any{
		"previous_status": task.Status, "failure_class": task.FailureClass,
		"attempt": task.Attempt, "result": task.Result, "validation": task.Validation,
	}
	task.Status = domain.TaskPending
	task.FailureClass = ""
	task.StatusReason = "explicit retry requested"
	task.FinishedAt = nil
	task.Review = nil
	if err := s.saveTaskWithEvent(ctx, &task, "retry_requested", "explicit retry requested", previous); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

// AdvanceTasks runs every pending task whose dependencies are accepted, in
// deterministic order. A task whose dependency is still pending, awaiting
// review or failed stays blocked and is reported.
func (s *Service) AdvanceTasks(ctx context.Context, projectRef string) (AdvanceResult, error) {
	if err := ctx.Err(); err != nil {
		return AdvanceResult{}, domain.E(domain.CodeCanceled, "advance tasks: context done").WithCause(err)
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return AdvanceResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return AdvanceResult{}, err
	}
	result := AdvanceResult{}
	for pass := 0; pass < 100; pass++ {
		tasks, err := db.Orchestration().ListTasks(ctx, project.ID, domain.TaskPending, 0)
		if err != nil {
			return result, err
		}
		// ListTasks is newest first; run oldest first and by id for determinism.
		sort.Slice(tasks, func(i, j int) bool {
			if tasks[i].CreatedAt != tasks[j].CreatedAt {
				return tasks[i].CreatedAt < tasks[j].CreatedAt
			}
			return tasks[i].ID < tasks[j].ID
		})
		ranOne := false
		for _, candidate := range tasks {
			ready := true
			for _, depID := range candidate.Dependencies {
				dep, err := db.Orchestration().GetTask(ctx, depID)
				if err != nil {
					return result, err
				}
				if dep.Status != domain.TaskAccepted {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			ranOne = true
			task, runErr := s.RunTask(ctx, candidate.ID.String())
			result.Ran = append(result.Ran, task)
			if runErr != nil {
				result.Failed = append(result.Failed, task)
				// Auto-retry leaves the task pending; continue so it can run.
				if task.Status == domain.TaskPending {
					continue
				}
			}
			break
		}
		if !ranOne {
			break
		}
	}
	all, err := db.Orchestration().ListTasks(ctx, project.ID, "", 0)
	if err != nil {
		return result, err
	}
	for _, task := range all {
		switch task.Status {
		case domain.TaskAwaitingApproval:
			result.Waiting = append(result.Waiting, task)
		case domain.TaskPending:
			blocked := false
			for _, depID := range task.Dependencies {
				dep, err := db.Orchestration().GetTask(ctx, depID)
				if err != nil {
					return result, err
				}
				if dep.Status != domain.TaskAccepted {
					blocked = true
					break
				}
			}
			if blocked {
				result.Blocked = append(result.Blocked, task)
			}
		}
	}
	sort.Slice(result.Waiting, func(i, j int) bool { return result.Waiting[i].CreatedAt < result.Waiting[j].CreatedAt })
	sort.Slice(result.Blocked, func(i, j int) bool { return result.Blocked[i].CreatedAt < result.Blocked[j].CreatedAt })
	return result, nil
}

func sha256String(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
