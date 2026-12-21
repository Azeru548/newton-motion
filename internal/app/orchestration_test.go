package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports"
	"newton/internal/ports/fakes"
)

type fakeAgentRunner struct {
	infos []ports.AgentInfo
	run   func(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error)
	calls int
}

func (f *fakeAgentRunner) List(context.Context) []ports.AgentInfo { return f.infos }

func (f *fakeAgentRunner) Run(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
	f.calls++
	if f.run != nil {
		return f.run(ctx, name, task)
	}
	return ports.AgentResult{
		RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
		Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission,
	}, nil
}

func fakeAgentInfo(name string) ports.AgentInfo {
	return ports.AgentInfo{
		Name: name, Kind: "command", Available: true,
		Capabilities: ports.AgentCapabilities{
			FileEdits: true, Shell: true, StructuredOutput: true,
			Permissions: []ports.AgentPermission{ports.AgentReadOnly, ports.AgentWorkspaceWrite},
		},
	}
}

type fakeLLM struct {
	caps     ports.LLMCapabilities
	complete func(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error)
	requests []ports.LLMRequest
}

func (f *fakeLLM) Identity() ports.LLMIdentity {
	return ports.LLMIdentity{Provider: "fake", Model: "model-1"}
}
func (f *fakeLLM) Capabilities() ports.LLMCapabilities {
	if f.caps == (ports.LLMCapabilities{}) {
		return ports.LLMCapabilities{StructuredOutput: true}
	}
	return f.caps
}
func (f *fakeLLM) Complete(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	f.requests = append(f.requests, req)
	if f.complete != nil {
		return f.complete(ctx, req)
	}
	content, _ := json.Marshal(validDirectionProposal())
	return ports.LLMResponse{
		Identity: f.Identity(), Content: string(content),
		Usage: ports.LLMUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}, nil
}

type fakeBinder struct {
	binding LLMBinding
	err     error
}

func (f fakeBinder) Resolve(role string) (LLMBinding, error) {
	if f.err != nil {
		return LLMBinding{}, f.err
	}
	b := f.binding
	if b.Role == "" {
		b.Role = role
	}
	return b, nil
}

func newOrchestrationService(t *testing.T, configure func(*config.Config), runner AgentRunner, binder LLMBinder) (*Service, string) {
	t.Helper()
	home := t.TempDir()
	work := t.TempDir()
	cfg := config.Defaults()
	if configure != nil {
		configure(&cfg)
	}
	resolved := config.Resolved{Config: cfg, Paths: testPaths(home), ProjectRoot: work}
	service, err := New(Deps{
		Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)), Config: resolved,
		Agents: runner, LLM: binder,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, work
}

func TestOrchestrationProviderTaskValidatesAndAutoAccepts(t *testing.T) {
	llm := &fakeLLM{}
	service, work := newOrchestrationService(t, nil, nil, fakeBinder{binding: LLMBinding{Provider: "fake", Model: "model-1", LLM: llm}})
	project := mustProject(t, service, work)
	brief := domain.CreativeBrief{
		SchemaVersion: domain.BriefSchemaVersion, Product: "Newton", Audience: "editors",
		Objective: "launch", KeyMessage: "reference-driven motion", DurationMS: 3000,
		Format: domain.Aspect16x9, Constraints: []string{"no neon colors"},
	}
	if _, err := service.SetBrief(context.Background(), project.ID.String(), brief); err != nil {
		t.Fatalf("SetBrief: %v", err)
	}
	ref := mustReference(t, service, project, []byte("reference-bytes"))
	setShots(t, service, ref, shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 4000}, scene: domain.SceneAnalysis{
		Composition: domain.CompositionPayload{ShotSize: domain.ShotWide},
		Motion:      domain.MotionPayload{Category: domain.MotionStatic},
	}})

	input, _ := json.Marshal(domain.ProviderTaskInput{
		Prompt: "Propose a direction JSON object.", RequiredKeys: []string{"name", "decisions"},
	})
	task, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection, Input: input,
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if task.Status != domain.TaskPending || task.Selected != "fake/model-1" || task.Role != "plan" {
		t.Fatalf("submitted task = %+v", task)
	}
	done, err := service.RunTask(context.Background(), task.ID.String())
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if done.Status != domain.TaskAccepted || done.Review != nil {
		t.Fatalf("provider task = %+v", done)
	}
	if done.Result == nil || done.Result.Provider == nil || done.Result.Provider.ContentSHA256 == "" {
		t.Fatalf("provider result = %+v", done.Result)
	}
	if string(done.Result.Output) == "" || done.Validation == nil || !done.Validation.Valid {
		t.Fatalf("validation = %+v output=%s", done.Validation, done.Result.Output)
	}
	// The contract must carry Newton's brief constraints, reference citations
	// and observed evidence passed to the model prompt.
	if len(llm.requests) != 1 {
		t.Fatalf("LLM requests = %d", len(llm.requests))
	}
	prompt := llm.requests[0].Messages[0].Content
	for _, want := range []string{"no neon colors", "ref:" + ref.ID.String(), "reference_evidence", "Do not invent reference evidence"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
	if done.Result.ReferenceCount != 1 || done.Result.ObservationCount != 1 || done.Result.EvidenceCount < 2 {
		t.Fatalf("provenance counts = refs:%d obs:%d evidence:%d", done.Result.ReferenceCount, done.Result.ObservationCount, done.Result.EvidenceCount)
	}
	foundCitation := false
	for _, c := range done.Result.Citations {
		if c == "ref:"+ref.ID.String() {
			foundCitation = true
		}
	}
	if !foundCitation {
		t.Fatalf("citations = %v", done.Result.Citations)
	}

	// Missing required keys fail deterministic validation and never accept.
	llm.complete = func(context.Context, ports.LLMRequest) (ports.LLMResponse, error) {
		return ports.LLMResponse{Identity: llm.Identity(), Content: `{"direction":"editorial"}`}, nil
	}
	badInput, _ := json.Marshal(domain.ProviderTaskInput{Prompt: "Propose", RequiredKeys: []string{"direction", "cited"}})
	badTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeInterpret, Input: badInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask bad: %v", err)
	}
	badDone, runErr := service.RunTask(context.Background(), badTask.ID.String())
	if runErr == nil || badDone.Status != domain.TaskFailed || badDone.FailureClass != domain.FailureValidation {
		t.Fatalf("bad provider result = %+v, err=%v", badDone, runErr)
	}
	if badDone.Validation == nil || badDone.Validation.Valid {
		t.Fatalf("bad validation = %+v", badDone.Validation)
	}
}

func TestOrchestrationProviderTypedValidationRejectsInvalidContracts(t *testing.T) {
	llm := &fakeLLM{}
	service, work := newOrchestrationService(t, nil, nil, fakeBinder{binding: LLMBinding{Provider: "fake", Model: "model-1", LLM: llm}})
	project := mustProject(t, service, work)
	ref := mustReference(t, service, project, []byte("typed-validation"))
	setShots(t, service, ref, shotSpec{ordinal: 0, r: domain.TimeRange{Start: 0, End: 4000}, scene: domain.SceneAnalysis{
		Composition: domain.CompositionPayload{ShotSize: domain.ShotWide},
		Motion:      domain.MotionPayload{Category: domain.MotionStatic},
	}})
	shotID := domain.SegmentID(ref.ID, domain.SegmentShot, 0)
	ctx := context.Background()

	// A direction proposal with a fabricated recipe citation has the required
	// keys and valid shape, but fails Newton's library reference check.
	proposal := validDirectionProposal()
	proposal.Decisions[0].RecipeIDs = []string{"rcp_fabricated"}
	badDirection, _ := json.Marshal(proposal)
	llm.complete = func(context.Context, ports.LLMRequest) (ports.LLMResponse, error) {
		return ports.LLMResponse{Identity: llm.Identity(), Content: string(badDirection)}, nil
	}
	dirInput, _ := json.Marshal(domain.ProviderTaskInput{Prompt: "Direction", RequiredKeys: []string{"name", "decisions"}})
	dirTask, err := service.SubmitTask(ctx, SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection, Input: dirInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask direction: %v", err)
	}
	dirDone, err := service.RunTask(ctx, dirTask.ID.String())
	if err == nil || dirDone.Status != domain.TaskFailed || dirDone.FailureClass != domain.FailureValidation {
		t.Fatalf("fabricated direction = %+v, err=%v", dirDone, err)
	}
	if dirDone.Validation == nil || !strings.Contains(strings.Join(dirDone.Validation.Problems, ";"), "unknown recipe_id") {
		t.Fatalf("direction problems = %+v", dirDone.Validation)
	}

	// Unknown fields are rejected by the typed direction contract.
	llm.complete = func(context.Context, ports.LLMRequest) (ports.LLMResponse, error) {
		return ports.LLMResponse{Identity: llm.Identity(), Content: `{"name":"x","decisions":[],"extra":true}`}, nil
	}
	extraTask, err := service.SubmitTask(ctx, SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection, Input: dirInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask extra field: %v", err)
	}
	extraDone, err := service.RunTask(ctx, extraTask.ID.String())
	if err == nil || extraDone.Status != domain.TaskFailed || !strings.Contains(strings.Join(extraDone.Validation.Problems, ";"), "unknown field") {
		t.Fatalf("unknown field direction = %+v, err=%v", extraDone, err)
	}

	// Interpretation claims must name a real project segment and stay inside
	// its range; a valid typed claim is accepted.
	interpInput, _ := json.Marshal(domain.ProviderTaskInput{Prompt: "Interpret", RequiredKeys: []string{"patterns"}})
	llm.complete = func(context.Context, ports.LLMRequest) (ports.LLMResponse, error) {
		return ports.LLMResponse{Identity: llm.Identity(), Content: `{"model":"m","patterns":[{"segment_id":"seg_missing","kind":"camera","behavior":"camera.static","start_ms":0,"end_ms":1000,"confidence":0.5,"rationale":"test"}]}`}, nil
	}
	badInterpTask, err := service.SubmitTask(ctx, SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeInterpret, Input: interpInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask interpret: %v", err)
	}
	badInterp, err := service.RunTask(ctx, badInterpTask.ID.String())
	if err == nil || badInterp.Status != domain.TaskFailed || !strings.Contains(strings.Join(badInterp.Validation.Problems, ";"), "unknown segment_id") {
		t.Fatalf("bad interpretation = %+v, err=%v", badInterp, err)
	}
	llm.complete = func(context.Context, ports.LLMRequest) (ports.LLMResponse, error) {
		return ports.LLMResponse{Identity: llm.Identity(), Content: `{"model":"m","patterns":[{"segment_id":"` + shotID + `","kind":"camera","behavior":"camera.static","start_ms":0,"end_ms":4000,"confidence":0.8,"rationale":"static framing"}]}`}, nil
	}
	goodInterpTask, err := service.SubmitTask(ctx, SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeInterpret, Input: interpInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask good interpret: %v", err)
	}
	goodInterp, err := service.RunTask(ctx, goodInterpTask.ID.String())
	if err != nil || goodInterp.Status != domain.TaskAccepted || goodInterp.Validation == nil || !goodInterp.Validation.Valid {
		t.Fatalf("good interpretation = %+v, err=%v", goodInterp, err)
	}
}

func TestOrchestrationAgentLifecycleApprovalAndAssetIsolation(t *testing.T) {
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("builder"), fakeAgentInfo("other")}}
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if name != "builder" {
			t.Fatalf("selected agent = %q, want builder", name)
		}
		dir := filepath.Join(task.Workspace, "out")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return ports.AgentResult{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, "hero.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{
			RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission,
			Stdout: "created hero.svg",
		}, nil
	}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{
			"builder": {Kind: "command", Executable: "fake", TaskTypes: []string{"asset.create"}},
			"other":   {Kind: "command", Executable: "fake"},
		}
	}
	service, work := newOrchestrationService(t, configure, runner, nil)
	project := mustProject(t, service, work)
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "old.txt"), []byte("before"), 0o644); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.MkdirAll(filepath.Join(task.Workspace, "out"), 0o755); err != nil {
			return ports.AgentResult{}, err
		}
		if err := os.WriteFile(filepath.Join(task.Workspace, "out", "hero.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		if err := os.WriteFile(filepath.Join(task.Workspace, "old.txt"), []byte("after"), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{
			RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Stdout: "created hero.svg", Workspace: task.Workspace, Permission: task.Permission,
		}, nil
	}
	input, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create an SVG hero asset.", AssetID: "hero", AssetKind: domain.AssetImage,
		ExpectedFiles: []string{"out/hero.svg"}, PrimaryOutput: "out/hero.svg",
	})
	task, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate,
		Title: "Hero asset", Input: input, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if task.Selected != "builder" {
		t.Fatalf("selected = %q, want deterministic capability match builder", task.Selected)
	}
	done, err := service.RunTask(context.Background(), task.ID.String())
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if done.Status != domain.TaskAwaitingApproval {
		t.Fatalf("status = %s, reason=%s", done.Status, done.StatusReason)
	}
	if done.Validation == nil || !done.Validation.Valid || len(done.Validation.Outputs) != 1 {
		t.Fatalf("validation = %+v", done.Validation)
	}
	changes := map[string]string{}
	for _, c := range done.Validation.Changes {
		changes[c.Path] = c.Change
	}
	if changes["out/hero.svg"] != "created" || changes["old.txt"] != "modified" {
		t.Fatalf("workspace changes = %+v", done.Validation.Changes)
	}
	if done.Result == nil || done.Result.Agent == nil || done.Result.Agent.RecordPath == "" || done.Result.Agent.Stdout != "created hero.svg" {
		t.Fatalf("agent result = %+v", done.Result)
	}
	if _, err := os.Stat(done.Result.Agent.RecordPath); err != nil {
		t.Fatalf("audit record: %v", err)
	}
	installed := filepath.Join(service.Paths().Home, "assets", project.ID.String(), "hero.svg")
	if _, err := os.Stat(installed); !os.IsNotExist(err) {
		t.Fatalf("unaccepted asset exists in trusted store: %v", err)
	}
	// Workspace files are not accepted artifacts before human review.
	artifacts, err := service.ListAcceptedArtifacts(context.Background(), project.ID.String())
	if err != nil || len(artifacts) != 0 {
		t.Fatalf("accepted artifacts before review = %+v, %v", artifacts, err)
	}
	if _, err := service.AcceptTask(context.Background(), TaskReviewOptions{TaskID: task.ID.String()}); domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("accept without actor = %v, want validation", err)
	}

	// Tampering after validation is detected fail-closed.
	heroPath := filepath.Join(workspace, "out", "hero.svg")
	original, _ := os.ReadFile(heroPath)
	if err := os.WriteFile(heroPath, []byte(`<svg>tampered</svg>`), 0o644); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := service.AcceptTask(context.Background(), TaskReviewOptions{TaskID: task.ID.String(), Actor: "human:alice"}); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("accept tampered = %v, want conflict", err)
	}
	if err := os.WriteFile(heroPath, original, 0o644); err != nil {
		t.Fatalf("restore: %v", err)
	}
	accepted, err := service.AcceptTask(context.Background(), TaskReviewOptions{TaskID: task.ID.String(), Actor: "human:alice", Notes: "looks good"})
	if err != nil {
		t.Fatalf("AcceptTask: %v", err)
	}
	if accepted.Status != domain.TaskAccepted || accepted.Review == nil || accepted.Review.Actor != "human:alice" {
		t.Fatalf("accepted task = %+v", accepted)
	}
	data, err := os.ReadFile(installed)
	if err != nil || len(data) != len(original) {
		t.Fatalf("installed asset = %q, %v", data, err)
	}
	artifacts, err = service.ListAcceptedArtifacts(context.Background(), project.ID.String())
	if err != nil || len(artifacts) != 1 || artifacts[0].AssetID != "hero" || artifacts[0].InstalledPath != installed {
		t.Fatalf("accepted artifacts = %+v, %v", artifacts, err)
	}
	detail, err := service.GetTask(context.Background(), task.ID.String())
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(detail.Artifacts) != 1 || len(detail.Events) < 4 {
		t.Fatalf("detail = %+v", detail)
	}
	seen := map[string]bool{}
	for _, ev := range detail.Events {
		seen[ev.Kind] = true
	}
	for _, kind := range []string{"submitted", "started", "awaiting_approval", "accepted"} {
		if !seen[kind] {
			t.Fatalf("history missing %q: %+v", kind, detail.Events)
		}
	}

	// A rejected task never installs its output.
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "out", "hero.svg"), []byte(`<svg>rejected</svg>`), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	input2, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create a second hero asset.", AssetID: "hero2", AssetKind: domain.AssetImage,
		ExpectedFiles: []string{"out/hero.svg"},
	})
	task2, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate, Input: input2, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask 2: %v", err)
	}
	ran2, err := service.RunTask(context.Background(), task2.ID.String())
	if err != nil || ran2.Status != domain.TaskAwaitingApproval {
		t.Fatalf("RunTask 2 = %+v, %v", ran2, err)
	}
	rejected, err := service.RejectTask(context.Background(), TaskReviewOptions{TaskID: task2.ID.String(), Actor: "human:bob", Notes: "wrong"})
	if err != nil || rejected.Status != domain.TaskRejected {
		t.Fatalf("RejectTask = %+v, %v", rejected, err)
	}
	if _, err := os.Stat(filepath.Join(service.Paths().Home, "assets", project.ID.String(), "hero2.svg")); !os.IsNotExist(err) {
		t.Fatalf("rejected asset installed: %v", err)
	}
	artifacts, _ = service.ListAcceptedArtifacts(context.Background(), project.ID.String())
	if len(artifacts) != 1 {
		t.Fatalf("artifacts after reject = %+v", artifacts)
	}
}

func TestOrchestrationRejectsMissingAndInvalidOutputs(t *testing.T) {
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("builder")}}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{"builder": {Kind: "command", Executable: "fake"}}
	}
	service, work := newOrchestrationService(t, configure, runner, nil)
	project := mustProject(t, service, work)
	workspace := t.TempDir()

	// Missing expected file.
	missingInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Write a file", AssetID: "hero", AssetKind: domain.AssetImage,
		ExpectedFiles: []string{"hero.png"},
	})
	missingTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate, Input: missingInput, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask missing: %v", err)
	}
	missingDone, runErr := service.RunTask(context.Background(), missingTask.ID.String())
	if runErr == nil || missingDone.Status != domain.TaskFailed || missingDone.FailureClass != domain.FailureValidation {
		t.Fatalf("missing output = %+v, err=%v", missingDone, runErr)
	}
	if missingDone.Validation == nil || missingDone.Validation.Valid || len(missingDone.Validation.Problems) == 0 {
		t.Fatalf("missing validation = %+v", missingDone.Validation)
	}

	// Invalid image bytes under an image extension fail content validation.
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "hero.png"), []byte("not a png"), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	invalidInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Write a PNG", AssetID: "hero", AssetKind: domain.AssetImage,
		ExpectedFiles: []string{"hero.png"},
	})
	invalidTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate, Input: invalidInput, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask invalid: %v", err)
	}
	invalidDone, runErr := service.RunTask(context.Background(), invalidTask.ID.String())
	if runErr == nil || invalidDone.Status != domain.TaskFailed || invalidDone.FailureClass != domain.FailureValidation {
		t.Fatalf("invalid image = %+v, err=%v", invalidDone, runErr)
	}
	if invalidDone.Validation == nil || !strings.Contains(strings.Join(invalidDone.Validation.Problems, ";"), "not a valid image") {
		t.Fatalf("invalid image problems = %+v", invalidDone.Validation)
	}
	// Expected files that are symlinks or paths escaping the workspace are rejected.
	symlinkInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Write a supported file", ExpectedFiles: []string{"clip.txt"},
	})
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		outside := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		if err := os.Symlink(outside, filepath.Join(task.Workspace, "clip.txt")); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	symlinkTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: symlinkInput, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask symlink: %v", err)
	}
	symlinkDone, runErr := service.RunTask(context.Background(), symlinkTask.ID.String())
	if runErr == nil || symlinkDone.Status != domain.TaskFailed {
		t.Fatalf("symlink output = %+v, err=%v", symlinkDone, runErr)
	}
	if symlinkDone.Validation == nil || !strings.Contains(strings.Join(symlinkDone.Validation.Problems, ";"), "symlink") {
		t.Fatalf("symlink problems = %+v", symlinkDone.Validation)
	}
}

func TestOrchestrationRoutingTaskTypesAndDependencies(t *testing.T) {
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("a"), fakeAgentInfo("b")}}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{
			"a": {Kind: "command", Executable: "fake", TaskTypes: []string{"script.generate"}, Capabilities: []string{"python"}},
			"b": {Kind: "command", Executable: "fake", TaskTypes: []string{"asset.create"}, Capabilities: []string{"blender", "svg"}},
		}
	}
	service, work := newOrchestrationService(t, configure, runner, fakeBinder{binding: LLMBinding{Provider: "p", Model: "m", LLM: &fakeLLM{}}})
	project := mustProject(t, service, work)
	workspace := t.TempDir()

	scriptInput, _ := json.Marshal(domain.DelegationInput{Instructions: "Write a script", ExpectedFiles: []string{"tool.txt"}})
	scriptTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: scriptInput, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask script: %v", err)
	}
	if scriptTask.Selected != "a" {
		t.Fatalf("script selected = %q, want a", scriptTask.Selected)
	}
	// Explicit agent violating task_types is rejected.
	if _, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: scriptInput,
		Workspace: workspace, Agent: "b",
	}); domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("explicit incompatible agent = %v, want capability", err)
	}
	// Required extra capability filters agents.
	capInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create a logo", AssetID: "logo", AssetKind: domain.AssetLogo,
		ExpectedFiles: []string{"logo.svg"}, Capabilities: []string{"blender"},
	})
	capTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate, Input: capInput, Workspace: workspace,
	})
	if err != nil || capTask.Selected != "b" {
		t.Fatalf("capability route = %+v, %v", capTask, err)
	}
	if _, err := service.CancelTask(context.Background(), capTask.ID.String(), "test setup"); err != nil {
		t.Fatalf("cancel cap task: %v", err)
	}
	if _, err := service.CancelTask(context.Background(), scriptTask.ID.String(), "test setup"); err != nil {
		t.Fatalf("cancel script task: %v", err)
	}
	// No agent matches an unknown requested capability.
	noMatchInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create a logo", AssetID: "logo", AssetKind: domain.AssetLogo,
		ExpectedFiles: []string{"logo.svg"}, Capabilities: []string{"after-effects"},
	})
	if _, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeAssetCreate, Input: noMatchInput, Workspace: workspace,
	}); domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("no-match route = %v, want capability", err)
	}
	if _, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection,
		Input: json.RawMessage(`{"prompt":"x","workspace":"no"}`), Workspace: workspace,
	}); domain.CodeOf(err) != domain.CodeValidation {
		t.Fatalf("provider task with workspace = %v, want validation", err)
	}

	// Dependencies: a task cannot run until its dependency is accepted.
	providerInput, _ := json.Marshal(domain.ProviderTaskInput{Prompt: "Plan", RequiredKeys: []string{"name", "decisions"}})
	depTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection, Input: providerInput,
	})
	if err != nil {
		t.Fatalf("SubmitTask dep: %v", err)
	}
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "tool.txt"), []byte("print('ok')\n"), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	dependent, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: scriptInput,
		Workspace: workspace, DependsOn: []string{depTask.ID.String()},
	})
	if err != nil {
		t.Fatalf("SubmitTask dependent: %v", err)
	}
	if _, err := service.RunTask(context.Background(), dependent.ID.String()); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("run blocked dependent = %v, want conflict", err)
	}
	// Advance runs the provider dep first; the agent becomes dependency-ready
	// only after the provider accepted, and still waits for human approval.
	advanced, err := service.AdvanceTasks(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("AdvanceTasks: %v", err)
	}
	if len(advanced.Ran) != 2 {
		t.Fatalf("advanced ran = %+v", advanced.Ran)
	}
	ranByType := map[domain.TaskType]domain.TaskStatus{}
	for _, ran := range advanced.Ran {
		ranByType[ran.Type] = ran.Status
	}
	if ranByType[domain.TaskTypeCreativeDirection] != domain.TaskAccepted ||
		ranByType[domain.TaskTypeScriptGenerate] != domain.TaskAwaitingApproval {
		t.Fatalf("advanced statuses = %+v", ranByType)
	}
	if len(advanced.Waiting) != 1 || advanced.Waiting[0].ID != dependent.ID {
		t.Fatalf("advanced waiting = %+v", advanced.Waiting)
	}

	// A pending task whose dependency is awaiting approval is reported blocked.
	blockedInput, _ := json.Marshal(domain.ProviderTaskInput{Prompt: "Later", RequiredKeys: []string{"direction"}})
	blocked, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeInterpret, Input: blockedInput,
		DependsOn: []string{dependent.ID.String()},
	})
	if err != nil {
		t.Fatalf("SubmitTask blocked: %v", err)
	}
	pass, err := service.AdvanceTasks(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("AdvanceTasks blocked: %v", err)
	}
	foundBlocked := false
	for _, task := range pass.Blocked {
		if task.ID == blocked.ID {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("blocked tasks = %+v", pass.Blocked)
	}
}

func TestOrchestrationRetryTimeoutCancelAndCapabilities(t *testing.T) {
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("builder")}}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{"builder": {Kind: "command", Executable: "fake"}}
	}
	service, work := newOrchestrationService(t, configure, runner, fakeBinder{binding: LLMBinding{Provider: "p", Model: "m", LLM: &fakeLLM{caps: ports.LLMCapabilities{Streaming: true}}}})
	project := mustProject(t, service, work)
	workspace := t.TempDir()

	// Provider capability mismatch fails before a task exists.
	if _, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeCreativeDirection,
		Input: json.RawMessage(`{"prompt":"plan"}`),
	}); domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("provider capability mismatch = %v, want capability", err)
	}

	// Auto retry on exit failure, bounded by MaxAttempts.
	input, _ := json.Marshal(domain.DelegationInput{Instructions: "Write file", ExpectedFiles: []string{"out.txt"}})
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentFailed, ExitCode: 2, Error: "boom", Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	retryTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: input,
		Workspace: workspace, MaxAttempts: 2, RetryOn: []string{"exit"},
	})
	if err != nil {
		t.Fatalf("SubmitTask retry: %v", err)
	}
	afterFirst, err := service.RunTask(context.Background(), retryTask.ID.String())
	if err != nil || afterFirst.Status != domain.TaskPending || afterFirst.Attempt != 1 || afterFirst.FinishedAt != nil {
		t.Fatalf("auto retry first = %+v, err=%v", afterFirst, err)
	}
	if !strings.Contains(afterFirst.StatusReason, "retry scheduled") {
		t.Fatalf("retry reason = %q", afterFirst.StatusReason)
	}
	afterSecond, runErr := service.RunTask(context.Background(), retryTask.ID.String())
	if runErr == nil || afterSecond.Status != domain.TaskFailed || afterSecond.Attempt != 2 || afterSecond.FailureClass != domain.FailureExit {
		t.Fatalf("auto retry second = %+v, err=%v", afterSecond, runErr)
	}
	if _, err := service.RetryTask(context.Background(), retryTask.ID.String()); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("retry beyond max attempts = %v, want conflict", err)
	}

	// Explicit retry after validation failure succeeds on a new attempt.
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	explicitTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: input,
		Workspace: workspace, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatalf("SubmitTask explicit: %v", err)
	}
	failed, runErr := service.RunTask(context.Background(), explicitTask.ID.String())
	if runErr == nil || failed.Status != domain.TaskFailed {
		t.Fatalf("validation failure = %+v, err=%v", failed, runErr)
	}
	retried, err := service.RetryTask(context.Background(), explicitTask.ID.String())
	if err != nil || retried.Status != domain.TaskPending || retried.Attempt != 1 {
		t.Fatalf("explicit retry = %+v, err=%v", retried, err)
	}
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "out.txt"), []byte("ok"), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	recovered, err := service.RunTask(context.Background(), explicitTask.ID.String())
	if err != nil || recovered.Status != domain.TaskAwaitingApproval || recovered.Attempt != 2 {
		t.Fatalf("recovered = %+v, err=%v", recovered, err)
	}

	// Timeout produces timed_out with timeout failure class.
	runner.run = func(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		<-ctx.Done()
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentTimedOut, Error: "timed out", Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	timeoutTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: input,
		Workspace: workspace, TimeoutMS: 60,
	})
	if err != nil {
		t.Fatalf("SubmitTask timeout: %v", err)
	}
	timedOut, runErr := service.RunTask(context.Background(), timeoutTask.ID.String())
	if runErr == nil || timedOut.Status != domain.TaskTimedOut || timedOut.FailureClass != domain.FailureTimeout {
		t.Fatalf("timeout result = %+v, err=%v", timedOut, runErr)
	}

	// Cancel a running task through the cancellation marker path.
	cancelStarted := make(chan struct{})
	runner.run = func(ctx context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		close(cancelStarted)
		<-ctx.Done()
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentCanceled, Error: "canceled", Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	cancelTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: input,
		Workspace: workspace, TimeoutMS: 5000, MaxAttempts: 2, RetryOn: []string{"canceled"},
	})
	if err != nil {
		t.Fatalf("SubmitTask cancel: %v", err)
	}
	type runOutcome struct {
		task domain.Task
		err  error
	}
	done := make(chan runOutcome, 1)
	go func() {
		task, err := service.RunTask(context.Background(), cancelTask.ID.String())
		done <- runOutcome{task, err}
	}()
	select {
	case <-cancelStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not start")
	}
	requested, err := service.CancelTask(context.Background(), cancelTask.ID.String(), "stop now")
	if err != nil || !strings.Contains(requested.StatusReason, "cancellation requested") {
		t.Fatalf("CancelTask running = %+v, %v", requested, err)
	}
	var outcome runOutcome
	select {
	case outcome = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("running task did not cancel")
	}
	if outcome.err == nil || outcome.task.Status != domain.TaskCanceled || outcome.task.FailureClass != domain.FailureCanceled {
		t.Fatalf("cancel outcome = %+v, err=%v", outcome.task, outcome.err)
	}
	final, err := service.GetTask(context.Background(), cancelTask.ID.String())
	if err != nil || final.Task.Status != domain.TaskCanceled {
		t.Fatalf("final canceled task = %+v, %v", final.Task, err)
	}

	// Cancel a pending task immediately.
	pendingTask, err := service.SubmitTask(context.Background(), SubmitTaskOptions{
		ProjectRef: project.ID.String(), Type: domain.TaskTypeScriptGenerate, Input: input, Workspace: workspace,
	})
	if err != nil {
		t.Fatalf("SubmitTask pending cancel: %v", err)
	}
	canceled, err := service.CancelTask(context.Background(), pendingTask.ID.String(), "")
	if err != nil || canceled.Status != domain.TaskCanceled {
		t.Fatalf("cancel pending = %+v, %v", canceled, err)
	}
	// Invalid transitions are refused.
	if _, err := service.RunTask(context.Background(), canceled.ID.String()); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("run canceled = %v, want conflict", err)
	}
}

func TestOrchestrationWorkflowGatesBeforeProduction(t *testing.T) {
	planner := &fakeCreativePlanner{name: "fake"}
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("builder")}}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{"builder": {Kind: "command", Executable: "fake", TaskTypes: []string{"asset.create"}}}
	}
	service, work := newOrchestrationService(t, configure, runner, nil)
	service.planner = planner
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "Reference-driven motion")
	workspace := t.TempDir()
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "hero.svg"), []byte(`<svg>workflow</svg>`), 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission}, nil
	}
	delegateInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create hero asset for the storyboard", AssetID: "hero", AssetKind: domain.AssetImage,
		ExpectedFiles: []string{"hero.svg"},
	})
	delegate := &WorkflowDelegate{Type: domain.TaskTypeAssetCreate, Input: delegateInput, Workspace: workspace}

	first, err := service.RunProductionWorkflow(context.Background(), project.ID.String(), WorkflowOptions{Render: true, Delegate: delegate})
	if err != nil {
		t.Fatalf("workflow first: %v", err)
	}
	if first.Status != "awaiting_storyboard_approval" {
		t.Fatalf("first status = %s", first.Status)
	}
	if first.Render != nil || first.Task != nil {
		t.Fatalf("workflow changed production before approval: %+v", first)
	}
	tasks, err := service.ListTasks(context.Background(), project.ID.String(), "", 0)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks before approval = %+v, %v", tasks, err)
	}
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB: %v", err)
	}
	storyboard, err := db.Storyboards().LatestStoryboard(context.Background(), project.ID)
	if err != nil {
		t.Fatalf("LatestStoryboard: %v", err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: storyboard.ID.String(), Actor: "human:test",
	}); err != nil {
		t.Fatalf("ApproveStoryboard: %v", err)
	}
	second, err := service.RunProductionWorkflow(context.Background(), project.ID.String(), WorkflowOptions{Render: true, Delegate: delegate})
	if err != nil {
		t.Fatalf("workflow second: %v", err)
	}
	if second.Status != "awaiting_task_approval" || second.Task == nil || second.Task.Status != domain.TaskAwaitingApproval {
		t.Fatalf("second workflow = %+v task=%+v", second, second.Task)
	}
	if second.Render != nil || second.QA != nil || second.Storyboard == nil || second.Storyboard.ID != storyboard.ID {
		t.Fatalf("workflow rendered unaccepted output: %+v", second)
	}
	if _, err := service.AcceptTask(context.Background(), TaskReviewOptions{TaskID: second.Task.ID.String(), Actor: "human:test"}); err != nil {
		t.Fatalf("AcceptTask: %v", err)
	}
	third, err := service.RunProductionWorkflow(context.Background(), project.ID.String(), WorkflowOptions{
		Render: false, Delegate: &WorkflowDelegate{ExistingTaskID: second.Task.ID.String()},
	})
	if err != nil {
		t.Fatalf("workflow third: %v", err)
	}
	if third.Status != "completed" || third.Render != nil {
		t.Fatalf("third workflow = %+v", third)
	}
	if third.Task == nil || third.Task.ID != second.Task.ID || third.Task.Status != domain.TaskAccepted {
		t.Fatalf("third task = %+v", third.Task)
	}
}

func TestOrchestrationWorkflowRenderQAPassed(t *testing.T) {
	requireFFmpeg(t)
	planner := &fakeCreativePlanner{name: "fake"}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "Reference-driven motion")
	first, err := service.RunProductionWorkflow(context.Background(), project.ID.String(), WorkflowOptions{Render: true})
	if err != nil || first.Status != "awaiting_storyboard_approval" {
		t.Fatalf("first workflow = %+v, %v", first, err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: first.Storyboard.ID.String(), Actor: "human:test",
	}); err != nil {
		t.Fatalf("ApproveStoryboard: %v", err)
	}
	exported := filepath.Join(t.TempDir(), "workflow.mp4")
	second, err := service.RunProductionWorkflow(context.Background(), project.ID.String(), WorkflowOptions{
		Render: true, RenderOptions: RenderOptions{Width: 480, Height: 270},
		QA: QARunOptions{Samples: 4}, ExportPath: exported,
	})
	if err != nil {
		t.Fatalf("second workflow: %v", err)
	}
	if second.Status != "completed" || second.Render == nil || second.QA == nil || second.QA.Status != domain.QAPassed {
		t.Fatalf("workflow result = status:%s render:%+v qa:%+v", second.Status, second.Render, second.QA)
	}
	if second.Validation == nil || !second.Validation.Valid || second.ExportPath == "" {
		t.Fatalf("validation/export = %+v / %q", second.Validation, second.ExportPath)
	}
	if _, err := os.Stat(second.ExportPath); err != nil {
		t.Fatalf("exported file: %v", err)
	}
	foundStages := map[string]string{}
	for _, stage := range second.Stages {
		foundStages[stage.Name] = stage.Status
	}
	if foundStages["render"] != string(domain.RenderSucceeded) || foundStages["qa"] != string(domain.QAPassed) &&
		foundStages["qa"] != string(domain.QARevalidated) {
		t.Fatalf("stages = %+v", second.Stages)
	}
}
