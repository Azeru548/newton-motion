package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// OrchestrationSchemaVersion is the version of the task, contract and result
// documents persisted by Phase 6B.
const OrchestrationSchemaVersion = 1

// TaskID identifies one orchestration task.
type TaskID string

// TaskIDPrefix prefixes every orchestration task id.
const TaskIDPrefix = "tsk_"

// NewTaskID mints a fresh orchestration task id.
func NewTaskID() TaskID { return TaskID(newULIDID(TaskIDPrefix)) }

// ParseTaskID validates s as a canonical orchestration task id.
func ParseTaskID(s string) (TaskID, error) {
	if err := parseULIDID(s, TaskIDPrefix, "task"); err != nil {
		return "", err
	}
	return TaskID(s), nil
}

// String returns the canonical textual form.
func (t TaskID) String() string { return string(t) }

// IsZero reports whether the id is unset.
func (t TaskID) IsZero() bool { return t == "" }

// TaskType is the closed set of orchestration task kinds. A type declares
// whether Newton routes the task to a model provider or a terminal agent and
// which capabilities are required.
type TaskType string

const (
	TaskTypeCreativeDirection  TaskType = "creative.direction"
	TaskTypeCreativeInterpret  TaskType = "creative.interpret"
	TaskTypeAssetCreate        TaskType = "asset.create"
	TaskTypeAssetModify        TaskType = "asset.modify"
	TaskTypeScriptGenerate     TaskType = "script.generate"
	TaskTypeComponentBuild     TaskType = "component.build"
	TaskTypeCreativeProduction TaskType = "creative.production"
)

// TaskTarget is the execution lane a task definition selects.
type TaskTarget string

const (
	// TargetProvider runs the task through a configured ports.LLM role.
	TargetProvider TaskTarget = "provider"
	// TargetAgent runs the task through a configured terminal-agent adapter.
	TargetAgent TaskTarget = "agent"
)

// TaskDefinition is the fixed contract for one task type. RequiredCapabilities
// are matched against provider capabilities or to an agent's adapter and
// configured capability tags.
type TaskDefinition struct {
	Type                 TaskType
	Target               TaskTarget
	Role                 string
	RequiredCapabilities []string
	ExpectedOutputs      []string
	DefaultTimeoutMS     int64
	DefaultPermission    string
	ApprovalRequired     bool
	Description          string
}

// TaskDefinitionFor returns the definition of a supported task type.
func TaskDefinitionFor(t TaskType) (TaskDefinition, bool) {
	def, ok := taskDefinitions[t]
	return def, ok
}

// TaskTypes returns every supported task type in stable order.
func TaskTypes() []TaskType {
	return []TaskType{
		TaskTypeCreativeDirection,
		TaskTypeCreativeInterpret,
		TaskTypeAssetCreate,
		TaskTypeAssetModify,
		TaskTypeScriptGenerate,
		TaskTypeComponentBuild,
		TaskTypeCreativeProduction,
	}
}

var taskDefinitions = map[TaskType]TaskDefinition{
	TaskTypeCreativeDirection: {
		Type: TaskTypeCreativeDirection, Target: TargetProvider, Role: "plan",
		RequiredCapabilities: []string{"structured-output"},
		ExpectedOutputs:      []string{"json"}, DefaultTimeoutMS: 120_000,
		Description: "Structured creative-direction reasoning through the configured plan role.",
	},
	TaskTypeCreativeInterpret: {
		Type: TaskTypeCreativeInterpret, Target: TargetProvider, Role: "extract",
		RequiredCapabilities: []string{"structured-output"},
		ExpectedOutputs:      []string{"json"}, DefaultTimeoutMS: 120_000,
		Description: "Structured interpretation reasoning through the configured extract role.",
	},
	TaskTypeAssetCreate: {
		Type: TaskTypeAssetCreate, Target: TargetAgent,
		RequiredCapabilities: []string{"file-edits", "workspace-write"},
		ExpectedOutputs:      []string{"files", "workspace-changes"},
		DefaultTimeoutMS:     300_000, DefaultPermission: "workspace-write",
		ApprovalRequired: true,
		Description:      "Create a production asset inside an explicit workspace.",
	},
	TaskTypeAssetModify: {
		Type: TaskTypeAssetModify, Target: TargetAgent,
		RequiredCapabilities: []string{"file-edits", "workspace-write"},
		ExpectedOutputs:      []string{"files", "workspace-changes"},
		DefaultTimeoutMS:     300_000, DefaultPermission: "workspace-write",
		ApprovalRequired: true,
		Description:      "Modify an existing production asset inside an explicit workspace.",
	},
	TaskTypeScriptGenerate: {
		Type: TaskTypeScriptGenerate, Target: TargetAgent,
		RequiredCapabilities: []string{"file-edits", "shell", "workspace-write"},
		ExpectedOutputs:      []string{"files", "workspace-changes"},
		DefaultTimeoutMS:     300_000, DefaultPermission: "workspace-write",
		ApprovalRequired: true,
		Description:      "Generate a supporting script or implementation artifact.",
	},
	TaskTypeComponentBuild: {
		Type: TaskTypeComponentBuild, Target: TargetAgent,
		RequiredCapabilities: []string{"file-edits", "shell", "workspace-write"},
		ExpectedOutputs:      []string{"files", "workspace-changes"},
		DefaultTimeoutMS:     300_000, DefaultPermission: "workspace-write",
		ApprovalRequired: true,
		Description:      "Build a complex visual component inside an explicit workspace.",
	},
	TaskTypeCreativeProduction: {
		Type: TaskTypeCreativeProduction, Target: TargetAgent,
		RequiredCapabilities: []string{"file-edits", "workspace-write"},
		ExpectedOutputs:      []string{"files", "workspace-changes"},
		DefaultTimeoutMS:     300_000, DefaultPermission: "workspace-write",
		ApprovalRequired: true,
		Description:      "Bounded creative-production work that needs terminal tools.",
	},
}

// TaskStatus is one lifecycle state of an orchestration task.
type TaskStatus string

const (
	TaskPending          TaskStatus = "pending"
	TaskRunning          TaskStatus = "running"
	TaskAwaitingApproval TaskStatus = "awaiting_approval"
	TaskAccepted         TaskStatus = "accepted"
	TaskRejected         TaskStatus = "rejected"
	TaskFailed           TaskStatus = "failed"
	TaskTimedOut         TaskStatus = "timed_out"
	TaskCanceled         TaskStatus = "canceled"
)

// Valid reports whether s is a known task state.
func (s TaskStatus) Valid() bool {
	switch s {
	case TaskPending, TaskRunning, TaskAwaitingApproval, TaskAccepted,
		TaskRejected, TaskFailed, TaskTimedOut, TaskCanceled:
		return true
	}
	return false
}

// Terminal reports whether s is an end state that only explicit retry can leave.
func (s TaskStatus) Terminal() bool {
	switch s {
	case TaskAccepted, TaskRejected, TaskFailed, TaskTimedOut, TaskCanceled:
		return true
	}
	return false
}

// CanTransitionTo enforces the task state machine. Explicit retry transitions
// a failed, timed-out, canceled or rejected task back to pending; accepted is
// the only state that permits artifacts into Newton's trusted pipeline.
func (s TaskStatus) CanTransitionTo(next TaskStatus) bool {
	if s == next {
		return true
	}
	switch s {
	case TaskPending:
		return next == TaskRunning || next == TaskCanceled
	case TaskRunning:
		return next == TaskAwaitingApproval || next == TaskAccepted ||
			next == TaskFailed || next == TaskTimedOut || next == TaskCanceled
	case TaskAwaitingApproval:
		return next == TaskAccepted || next == TaskRejected || next == TaskCanceled
	case TaskFailed, TaskTimedOut, TaskCanceled, TaskRejected:
		return next == TaskPending
	case TaskAccepted:
		return false
	}
	return false
}

// Failure classes used by bounded retry policies.
const (
	FailureTransient  = "transient"
	FailureTimeout    = "timeout"
	FailureExit       = "exit"
	FailureValidation = "validation"
	FailureStart      = "start_failed"
	FailureCanceled   = "canceled"
	FailureConfig     = "config"
)

// ValidFailureClass reports whether class is a known failure class.
func ValidFailureClass(class string) bool {
	switch class {
	case FailureTransient, FailureTimeout, FailureExit, FailureValidation,
		FailureStart, FailureCanceled, FailureConfig:
		return true
	}
	return false
}

// DelegationInput is the typed input for terminal-agent task types.
type DelegationInput struct {
	Instructions  string          `json:"instructions"`
	AssetID       string          `json:"asset_id,omitempty"`
	AssetKind     AssetKind       `json:"asset_kind,omitempty"`
	PrimaryOutput string          `json:"primary_output,omitempty"`
	ExpectedFiles []string        `json:"expected_files"`
	Constraints   []string        `json:"constraints,omitempty"`
	Capabilities  []string        `json:"capabilities,omitempty"`
	Context       json.RawMessage `json:"context,omitempty"`
}

// Validate checks the typed delegation input for taskType. Asset tasks require
// an asset id and kind; every agent task must declare at least one expected
// file so output validation is meaningful.
func (in DelegationInput) Validate(taskType TaskType) error {
	var problems []error
	if strings.TrimSpace(in.Instructions) == "" {
		problems = append(problems, E(CodeValidation, "input.instructions must not be empty"))
	} else if len(in.Instructions) > 32<<10 {
		problems = append(problems, E(CodeValidation, "input.instructions exceeds 32 KiB"))
	}
	if len(in.ExpectedFiles) == 0 {
		problems = append(problems, E(CodeValidation, "input.expected_files must declare at least one file"))
	}
	if len(in.ExpectedFiles) > 32 {
		problems = append(problems, E(CodeValidation, "input.expected_files exceeds 32 entries"))
	}
	seen := map[string]bool{}
	for _, file := range in.ExpectedFiles {
		clean, err := validateRelativeOutput(file)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if seen[clean] {
			problems = append(problems, E(CodeValidation, "input.expected_files contains duplicate %q", clean))
		}
		seen[clean] = true
	}
	if in.PrimaryOutput != "" {
		clean, err := validateRelativeOutput(in.PrimaryOutput)
		if err != nil {
			problems = append(problems, E(CodeValidation, "input.primary_output: %v", err))
		} else if !seen[clean] {
			problems = append(problems, E(CodeValidation, "input.primary_output %q is not in expected_files", clean))
		}
	}
	assetTask := taskType == TaskTypeAssetCreate || taskType == TaskTypeAssetModify
	if assetTask {
		if strings.TrimSpace(in.AssetID) == "" {
			problems = append(problems, E(CodeValidation, "input.asset_id is required for %s", taskType))
		}
		if !in.AssetKind.Valid() {
			problems = append(problems, E(CodeValidation, "input.asset_kind must be image, video, audio or logo"))
		}
	}
	if in.AssetID != "" {
		if problem := assetIDProblem(in.AssetID); problem != "" {
			problems = append(problems, E(CodeValidation, "input.asset_id %s", problem))
		}
		if !in.AssetKind.Valid() {
			problems = append(problems, E(CodeValidation, "input.asset_kind must be image, video, audio or logo when asset_id is set"))
		}
	}
	if len(in.Constraints) > 32 {
		problems = append(problems, E(CodeValidation, "input.constraints exceeds 32 entries"))
	}
	for _, constraint := range in.Constraints {
		if strings.TrimSpace(constraint) == "" {
			problems = append(problems, E(CodeValidation, "input.constraints must not contain empty entries"))
		} else if len(constraint) > 500 {
			problems = append(problems, E(CodeValidation, "input.constraints entry exceeds 500 characters"))
		}
	}
	if len(in.Context) > 64<<10 {
		problems = append(problems, E(CodeValidation, "input.context exceeds 64 KiB"))
	}
	if len(in.Context) > 0 && !json.Valid(in.Context) {
		problems = append(problems, E(CodeValidation, "input.context is not valid JSON"))
	}
	if len(in.Capabilities) > 16 {
		problems = append(problems, E(CodeValidation, "input.capabilities exceeds 16 entries"))
	}
	for _, capability := range in.Capabilities {
		if !validCapabilityName(capability) {
			problems = append(problems, E(CodeValidation, "input.capabilities contains invalid name %q", capability))
		}
	}
	return joinProblems(problems)
}

// ProviderTaskInput is the typed input for provider-backed task types.
type ProviderTaskInput struct {
	Prompt       string          `json:"prompt"`
	System       string          `json:"system,omitempty"`
	Role         string          `json:"role,omitempty"`
	MaxTokens    int             `json:"max_tokens,omitempty"`
	RequiredKeys []string        `json:"required_keys,omitempty"`
	Context      json.RawMessage `json:"context,omitempty"`
}

// Validate checks the typed provider input.
func (in ProviderTaskInput) Validate() error {
	var problems []error
	if strings.TrimSpace(in.Prompt) == "" {
		problems = append(problems, E(CodeValidation, "input.prompt must not be empty"))
	} else if len(in.Prompt) > 32<<10 {
		problems = append(problems, E(CodeValidation, "input.prompt exceeds 32 KiB"))
	}
	if len(in.System) > 16<<10 {
		problems = append(problems, E(CodeValidation, "input.system exceeds 16 KiB"))
	}
	if in.Role != "" && (strings.ContainsAny(in.Role, " \t\r\n/") || len(in.Role) > 64) {
		problems = append(problems, E(CodeValidation, "input.role is not a valid role name"))
	}
	if in.MaxTokens < 0 || in.MaxTokens > 32_768 {
		problems = append(problems, E(CodeValidation, "input.max_tokens must be 0-32768, got %d", in.MaxTokens))
	}
	if len(in.RequiredKeys) > 32 {
		problems = append(problems, E(CodeValidation, "input.required_keys exceeds 32 entries"))
	}
	for _, key := range in.RequiredKeys {
		if strings.TrimSpace(key) == "" {
			problems = append(problems, E(CodeValidation, "input.required_keys must not contain empty keys"))
		}
	}
	if len(in.Context) > 64<<10 {
		problems = append(problems, E(CodeValidation, "input.context exceeds 64 KiB"))
	}
	if len(in.Context) > 0 && !json.Valid(in.Context) {
		problems = append(problems, E(CodeValidation, "input.context is not valid JSON"))
	}
	return joinProblems(problems)
}

// Task is the durable orchestration record. Result, Validation and Review are
// nil until the corresponding lifecycle stage has run.
type Task struct {
	SchemaVersion        int             `json:"schema_version"`
	ID                   TaskID          `json:"id"`
	ProjectID            ProjectID       `json:"project_id"`
	Type                 TaskType        `json:"type"`
	Title                string          `json:"title"`
	Status               TaskStatus      `json:"status"`
	Target               TaskTarget      `json:"target"`
	Role                 string          `json:"role,omitempty"`
	Selected             string          `json:"selected,omitempty"`
	Attempt              int             `json:"attempt"`
	MaxAttempts          int             `json:"max_attempts"`
	RetryOn              []string        `json:"retry_on,omitempty"`
	TimeoutMS            int64           `json:"timeout_ms"`
	Workspace            string          `json:"workspace,omitempty"`
	Permission           string          `json:"permission,omitempty"`
	Input                json.RawMessage `json:"input"`
	ExpectedOutputs      []string        `json:"expected_outputs"`
	RequiredCapabilities []string        `json:"required_capabilities,omitempty"`
	Dependencies         []TaskID        `json:"dependencies,omitempty"`
	FailureClass         string          `json:"failure_class,omitempty"`
	StatusReason         string          `json:"status_reason,omitempty"`
	Result               *TaskResult     `json:"result,omitempty"`
	Validation           *TaskValidation `json:"validation,omitempty"`
	Review               *TaskReview     `json:"review,omitempty"`
	CreatedAt            Millis          `json:"created_at"`
	UpdatedAt            Millis          `json:"updated_at"`
	StartedAt            *Millis         `json:"started_at,omitempty"`
	FinishedAt           *Millis         `json:"finished_at,omitempty"`
}

// Validate checks the task invariants.
func (t Task) Validate() error {
	var problems []error
	if _, err := ParseTaskID(t.ID.String()); err != nil {
		problems = append(problems, E(CodeValidation, "task.id: %v", err))
	}
	if t.ProjectID.IsZero() {
		problems = append(problems, E(CodeValidation, "task.project_id must not be empty"))
	}
	if _, ok := TaskDefinitionFor(t.Type); !ok {
		problems = append(problems, E(CodeValidation, "task.type: unknown type %q", t.Type))
	}
	if strings.TrimSpace(t.Title) == "" {
		problems = append(problems, E(CodeValidation, "task.title must not be empty"))
	}
	if !t.Status.Valid() {
		problems = append(problems, E(CodeValidation, "task.status: unknown status %q", t.Status))
	}
	if t.Target != TargetProvider && t.Target != TargetAgent {
		problems = append(problems, E(CodeValidation, "task.target: must be provider or agent"))
	}
	if t.Attempt < 0 {
		problems = append(problems, E(CodeValidation, "task.attempt must be non-negative"))
	}
	if t.MaxAttempts < 1 || t.MaxAttempts > 5 {
		problems = append(problems, E(CodeValidation, "task.max_attempts must be 1-5, got %d", t.MaxAttempts))
	}
	for _, class := range t.RetryOn {
		if !ValidFailureClass(class) {
			problems = append(problems, E(CodeValidation, "task.retry_on: unknown failure class %q", class))
		}
	}
	if t.TimeoutMS <= 0 || t.TimeoutMS > 1_800_000 {
		problems = append(problems, E(CodeValidation, "task.timeout_ms must be 1-1800000, got %d", t.TimeoutMS))
	}
	if len(t.Input) == 0 || !json.Valid(t.Input) {
		problems = append(problems, E(CodeValidation, "task.input must be valid JSON"))
	}
	if len(t.ExpectedOutputs) == 0 {
		problems = append(problems, E(CodeValidation, "task.expected_outputs must not be empty"))
	}
	if t.UpdatedAt < t.CreatedAt {
		problems = append(problems, E(CodeValidation, "task.updated_at is before created_at"))
	}
	if t.Status.Terminal() && t.FinishedAt == nil {
		problems = append(problems, E(CodeValidation, "task.finished_at is required for terminal status %s", t.Status))
	}
	return joinProblems(problems)
}

// ShouldRetry reports whether the task's retry policy allows another attempt
// after failureClass.
func (t Task) ShouldRetry(failureClass string) bool {
	if t.Attempt >= t.MaxAttempts {
		return false
	}
	for _, allowed := range t.RetryOn {
		if allowed == failureClass {
			return true
		}
	}
	return false
}

// TaskResult is the structured, validated output summary. Agent and Provider
// carry the lane-specific provenance; only one is set.
type TaskResult struct {
	Output           json.RawMessage    `json:"output,omitempty"`
	Text             string             `json:"text,omitempty"`
	Agent            *AgentExecution    `json:"agent,omitempty"`
	Provider         *ProviderExecution `json:"provider,omitempty"`
	Files            []TaskFile         `json:"files,omitempty"`
	ContractSHA256   string             `json:"contract_sha256,omitempty"`
	Citations        []string           `json:"citations,omitempty"`
	EvidenceCount    int                `json:"evidence_count,omitempty"`
	ReferenceCount   int                `json:"reference_count,omitempty"`
	ObservationCount int                `json:"observation_count,omitempty"`
	RecipeCount      int                `json:"recipe_count,omitempty"`
	BriefHash        string             `json:"brief_hash,omitempty"`
}

// AgentExecution is Newton's plain record of one terminal-agent process run.
type AgentExecution struct {
	RunID           string          `json:"run_id"`
	Agent           string          `json:"agent"`
	Kind            string          `json:"kind"`
	Version         string          `json:"version,omitempty"`
	Status          string          `json:"status"`
	ExitCode        int             `json:"exit_code"`
	Stdout          string          `json:"stdout,omitempty"`
	Stderr          string          `json:"stderr,omitempty"`
	StdoutTruncated bool            `json:"stdout_truncated,omitempty"`
	StderrTruncated bool            `json:"stderr_truncated,omitempty"`
	Output          json.RawMessage `json:"output,omitempty"`
	Command         []string        `json:"command,omitempty"`
	Workspace       string          `json:"workspace,omitempty"`
	Permission      string          `json:"permission,omitempty"`
	Model           string          `json:"model,omitempty"`
	DurationMS      int64           `json:"duration_ms"`
	Error           string          `json:"error,omitempty"`
	RecordPath      string          `json:"record_path,omitempty"`
}

// ProviderExecution is Newton's plain record of one model-provider response.
type ProviderExecution struct {
	Role             string `json:"role"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	Content          string `json:"content"`
	ContentSHA256    string `json:"content_sha256"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
	TotalTokens      int    `json:"total_tokens,omitempty"`
}

// TaskFile is one workspace file observed at validation time.
type TaskFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Change string `json:"change,omitempty"`
}

// TaskValidation is the deterministic check of expected outputs and workspace
// changes. Outputs lists the expected files that were present and hashed;
// Changes lists every created, modified or deleted file since the baseline.
type TaskValidation struct {
	Valid           bool       `json:"valid"`
	ExpectedOutputs []string   `json:"expected_outputs"`
	Outputs         []TaskFile `json:"outputs,omitempty"`
	Changes         []TaskFile `json:"changes,omitempty"`
	Problems        []string   `json:"problems,omitempty"`
	Warnings        []string   `json:"warnings,omitempty"`
	CheckedAt       Millis     `json:"checked_at"`
}

// TaskReviewDecision is an explicit human decision on a pending task.
type TaskReviewDecision string

const (
	ReviewAccepted TaskReviewDecision = "accepted"
	ReviewRejected TaskReviewDecision = "rejected"
)

// TaskReview records who accepted or rejected a task and when.
type TaskReview struct {
	Decision  TaskReviewDecision `json:"decision"`
	Actor     string             `json:"actor"`
	Notes     string             `json:"notes,omitempty"`
	CreatedAt Millis             `json:"created_at"`
}

// Validate checks the review invariants.
func (r TaskReview) Validate() error {
	var problems []error
	if r.Decision != ReviewAccepted && r.Decision != ReviewRejected {
		problems = append(problems, E(CodeValidation, "review.decision must be accepted or rejected"))
	}
	if strings.TrimSpace(r.Actor) == "" {
		problems = append(problems, E(CodeValidation, "review.actor must not be empty"))
	}
	if len(r.Notes) > 2000 {
		problems = append(problems, E(CodeValidation, "review.notes exceeds 2000 characters"))
	}
	return joinProblems(problems)
}

// TaskArtifact is one accepted output file. InstalledPath is set only for the
// primary asset installed into Newton's trusted asset store; unaccepted
// workspace files are never listed here.
type TaskArtifact struct {
	TaskID        TaskID    `json:"task_id"`
	ProjectID     ProjectID `json:"project_id"`
	AssetID       string    `json:"asset_id,omitempty"`
	Kind          string    `json:"kind"`
	WorkspacePath string    `json:"workspace_path"`
	InstalledPath string    `json:"installed_path,omitempty"`
	SHA256        string    `json:"sha256"`
	Bytes         int64     `json:"bytes"`
	AcceptedAt    Millis    `json:"accepted_at"`
}

// TaskEvent is one append-only audit entry in a task's history.
type TaskEvent struct {
	TaskID  TaskID          `json:"task_id"`
	Seq     int             `json:"seq"`
	At      Millis          `json:"at"`
	Kind    string          `json:"kind"`
	Message string          `json:"message,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
}

// TaskDetail is a task with its history and accepted artifacts.
type TaskDetail struct {
	Task      Task           `json:"task"`
	Events    []TaskEvent    `json:"events"`
	Artifacts []TaskArtifact `json:"artifacts,omitempty"`
}

// ContractEvidence is one Newton-established fact supplied to a delegated task.
// Agents may cite these entries; they may not invent reference evidence.
type ContractEvidence struct {
	Kind            string  `json:"kind"`
	ReferenceID     string  `json:"reference_id,omitempty"`
	SegmentID       string  `json:"segment_id,omitempty"`
	ObservationKind string  `json:"observation_kind,omitempty"`
	Citation        string  `json:"citation"`
	StartMS         int64   `json:"start_ms,omitempty"`
	EndMS           int64   `json:"end_ms,omitempty"`
	Confidence      float64 `json:"confidence,omitempty"`
	Observed        bool    `json:"observed"`
	Extractor       string  `json:"extractor,omitempty"`
	Detail          string  `json:"detail,omitempty"`
}

// TaskContract is the structured context Newton gives a provider or agent. It
// carries only reference evidence, citations and creative constraints Newton
// already established.
type TaskContract struct {
	SchemaVersion   int                `json:"schema_version"`
	TaskID          TaskID             `json:"task_id"`
	ProjectID       ProjectID          `json:"project_id"`
	TaskType        TaskType           `json:"task_type"`
	Title           string             `json:"title"`
	Instructions    string             `json:"instructions"`
	Authority       string             `json:"authority"`
	Constraints     []string           `json:"constraints,omitempty"`
	Citations       []string           `json:"citations,omitempty"`
	Evidence        []ContractEvidence `json:"reference_evidence,omitempty"`
	ExpectedOutputs []string           `json:"expected_outputs"`
	ExpectedFiles   []string           `json:"expected_files,omitempty"`
	AssetID         string             `json:"asset_id,omitempty"`
	AssetKind       string             `json:"asset_kind,omitempty"`
	Workspace       string             `json:"workspace,omitempty"`
	Permission      string             `json:"permission,omitempty"`
	ProjectContext  json.RawMessage    `json:"project_context,omitempty"`
}

// ContractAuthority is included in every contract so an agent is told which
// facts it may rely on.
const ContractAuthority = "Newton is the orchestrator and source of truth. Use only the reference evidence, citations and constraints in this contract. Do not invent reference evidence or claim you observed something Newton did not establish. Newton validates and a human reviews your output before it enters production."

// Hash returns the canonical SHA-256 of any JSON-serialisable value.
func HashJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", E(CodeInternal, "encode canonical json: %v", err).WithCause(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func validateRelativeOutput(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", E(CodeValidation, "expected file path must not be empty")
	}
	if strings.ContainsRune(raw, 0) {
		return "", E(CodeValidation, "expected file path must not contain NUL")
	}
	if strings.ContainsRune(raw, '\\') {
		return "", E(CodeValidation, "expected file path %q must use forward slashes", raw)
	}
	clean := path.Clean(raw)
	if clean == "." || clean == "" || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", E(CodeValidation, "expected file path %q must be relative to the workspace", raw)
	}
	return clean, nil
}

func assetIDProblem(id string) string {
	switch {
	case strings.TrimSpace(id) != id || id == "":
		return "must not be empty or have surrounding whitespace"
	case len(id) > 64:
		return "must be at most 64 characters"
	case strings.ContainsAny(id, "/\\ \t\r\n.:"):
		return "must not contain whitespace, path separators, a dot or a colon"
	}
	return ""
}

func validCapabilityName(name string) bool {
	if strings.TrimSpace(name) == "" || name != strings.ToLower(name) || len(name) > 48 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func joinProblems(problems []error) error {
	if len(problems) == 0 {
		return nil
	}
	parts := make([]string, 0, len(problems))
	for _, problem := range problems {
		if typed, ok := problem.(*Error); ok && typed.Message != "" {
			parts = append(parts, typed.Message)
			continue
		}
		parts = append(parts, problem.Error())
	}
	return E(CodeValidation, "%s", strings.Join(parts, "; "))
}

// ParseRequiredKeys decodes a model response as a JSON object and returns the
// missing top-level keys. When content is not an object, the problem is
// returned as the single missing requirement "json_object".
func ParseRequiredKeys(content string, required []string) (json.RawMessage, []string) {
	trimmed := strings.TrimSpace(content)
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &object); err != nil || object == nil {
		return nil, []string{"response must be a JSON object"}
	}
	var problems []string
	for _, key := range required {
		if _, ok := object[key]; !ok {
			problems = append(problems, fmt.Sprintf("response is missing required key %q", key))
		}
	}
	return json.RawMessage(trimmed), problems
}
