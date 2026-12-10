package app

import (
	"context"
	"strings"
	"testing"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports/fakes"
	"time"
)

type fakeCreativePlanner struct {
	name         string
	propose      func(int, domain.DirectionRequest) (domain.DirectionProposal, error)
	draft        func(int, domain.StoryboardRequest) (domain.SceneGraph, error)
	proposeCalls int
	draftCalls   int
	lastFeedback []string
}

func (f *fakeCreativePlanner) Name() string { return f.name }

func (f *fakeCreativePlanner) ProposeDirection(_ context.Context, req domain.DirectionRequest) (domain.DirectionProposal, error) {
	f.proposeCalls++
	f.lastFeedback = append([]string(nil), req.Feedback...)
	if f.propose != nil {
		return f.propose(f.proposeCalls, req)
	}
	return validDirectionProposal(), nil
}

func (f *fakeCreativePlanner) DraftStoryboard(_ context.Context, req domain.StoryboardRequest) (domain.SceneGraph, error) {
	f.draftCalls++
	f.lastFeedback = append([]string(nil), req.Feedback...)
	if f.draft != nil {
		return f.draft(f.draftCalls, req)
	}
	return validStoryboardGraph(3000, "one"), nil
}

func validDirectionProposal() domain.DirectionProposal {
	p := domain.DirectionProposal{
		Name: "Editorial reveal", Thesis: "Product as sculpture, no decoration.",
		VisualLanguage: []string{"high contrast", "single accent"},
		Pacing:         domain.DirectionPacing{Character: "decisive", CutsPerTenSeconds: 3, CutOnBeat: false},
		Transitions:    []domain.TransitionChoice{{Kind: "cut", Use: "between proof beats"}},
		Typography:     domain.DirectionTypography{Strategy: "one display line", DisplayRole: "display", BodyRole: "body"},
		Composition:    domain.DirectionComposition{Strategy: "centred", Grid: "12", NegativeSpace: "generous"},
		Narrative: []domain.NarrativeBeat{
			{Intent: domain.BeatEstablish, Summary: "Set the stage", Share: 0.4},
			{Intent: domain.BeatReveal, Summary: "Reveal the product", Share: 0.3},
			{Intent: domain.BeatClose, Summary: "Close on the mark", Share: 0.3},
		},
	}
	for _, area := range []string{"visual_language", "pacing", "transitions", "typography", "composition", "narrative"} {
		p.Decisions = append(p.Decisions, domain.ProposedDecision{
			Area: area, Choice: area, Rationale: "supported by the motion library",
			Primitives: []string{"opacity"},
		})
	}
	return p
}

func validStoryboardGraph(duration int64, summary string) domain.SceneGraph {
	return domain.SceneGraph{
		SchemaVersion: domain.SceneGraphSchemaVersion,
		Scenes: []domain.Scene{{
			ID: "scene_one", Intent: domain.BeatEstablish, Summary: summary,
			DurationMS: duration, Background: "bg",
			Layers: []domain.Layer{{
				ID: "title", Kind: domain.LayerText,
				Box: domain.Box{X: 0.1, Y: 0.15, W: 0.8, H: 0.2}, Z: 1, Opacity: 1,
				Text: &domain.TextContent{Content: "Newton", Font: "display", Color: "ink", Size: 96, Align: "left"},
			}},
		}},
	}
}

func newCreativeService(t *testing.T, planner *fakeCreativePlanner) (*Service, string) {
	t.Helper()
	home := t.TempDir()
	work := t.TempDir()
	resolved := config.Resolved{
		Config: config.Defaults(), Paths: testPaths(home), ProjectRoot: work,
	}
	deps := Deps{Clock: fakes.NewFixedClock(time.Unix(1700000000, 0)), Config: resolved}
	if planner != nil {
		deps.Planner = planner
	}
	service, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, work
}

func setTestBrief(t *testing.T, service *Service, project domain.Project, message string) {
	t.Helper()
	brief := domain.CreativeBrief{
		SchemaVersion: domain.BriefSchemaVersion,
		Product:       "Newton", Audience: "motion designers",
		Objective: "launch", KeyMessage: message,
		DurationMS: 3000, Format: domain.Aspect16x9,
		VisualPreferences: []string{"editorial"},
	}
	if _, err := service.SetBrief(context.Background(), project.ID.String(), brief); err != nil {
		t.Fatalf("SetBrief: %v", err)
	}
}

func TestCreativeDirectionStoryboardAndApprovalGate(t *testing.T) {
	planner := &fakeCreativePlanner{name: "fake-planner"}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "Reference-driven motion")

	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("GenerateDirection: %v", err)
	}
	if direction.BriefHash == "" || len(direction.Decisions) != 6 {
		t.Fatalf("direction = %+v", direction)
	}
	for _, decision := range direction.Decisions {
		if len(decision.Evidence) == 0 {
			t.Fatalf("decision %s has no resolved evidence", decision.Area)
		}
	}
	loaded, err := service.LatestDirection(context.Background(), project.ID.String())
	if err != nil || loaded.ID != direction.ID {
		t.Fatalf("LatestDirection = %+v, %v", loaded, err)
	}

	first, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String())
	if err != nil {
		t.Fatalf("GenerateStoryboard: %v", err)
	}
	if first.Storyboard.Revision != 1 || first.Attempts != 1 {
		t.Fatalf("first storyboard = %+v", first)
	}
	if first.Storyboard.ContentHash == "" || first.Storyboard.Status != domain.StoryboardDraft {
		t.Fatalf("first metadata = %+v", first.Storyboard)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), first.Storyboard.ID.String()); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("production before approval = %v, want approval_required", err)
	}
	approved, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: first.Storyboard.ID.String(), Actor: "human:test",
	})
	if err != nil {
		t.Fatalf("ApproveStoryboard: %v", err)
	}
	if approved.Approval.ContentHash != first.Storyboard.ContentHash {
		t.Fatal("approval did not bind the storyboard hash")
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), first.Storyboard.ID.String()); err != nil {
		t.Fatalf("approved storyboard rejected by production: %v", err)
	}

	planner.draft = func(_ int, _ domain.StoryboardRequest) (domain.SceneGraph, error) {
		return validStoryboardGraph(3000, "two"), nil
	}
	second, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String())
	if err != nil {
		t.Fatalf("second GenerateStoryboard: %v", err)
	}
	if second.Storyboard.Revision != 2 {
		t.Fatalf("second revision = %d, want 2", second.Storyboard.Revision)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), first.Storyboard.ID.String()); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("superseded production = %v, want approval_required", err)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), ""); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("new draft production = %v, want approval_required", err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: first.Storyboard.ID.String(), Actor: "human:test",
	}); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("approving old revision = %v, want conflict", err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), Actor: "human:test",
	}); err != nil {
		t.Fatalf("approve current revision: %v", err)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), ""); err != nil {
		t.Fatalf("current approved production: %v", err)
	}

	if _, err := service.RejectStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), Actor: "human:test", Notes: "not on message",
	}); err != nil {
		t.Fatalf("RejectStoryboard: %v", err)
	}
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), ""); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("rejected production = %v, want approval_required", err)
	}
}

func TestBriefChangeInvalidatesProduction(t *testing.T) {
	planner := &fakeCreativePlanner{name: "fake"}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "first message")
	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("direction: %v", err)
	}
	storyboard, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String())
	if err != nil {
		t.Fatalf("storyboard: %v", err)
	}
	if _, err := service.ApproveStoryboard(context.Background(), ApprovalRequest{
		ProjectRef: project.ID.String(), Actor: "human:test",
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	setTestBrief(t, service, project, "second message")
	if _, err := service.PrepareProduction(context.Background(), project.ID.String(), storyboard.Storyboard.ID.String()); domain.CodeOf(err) != domain.CodeApprovalRequired {
		t.Fatalf("production after brief change = %v, want approval_required", err)
	}
}

func TestCreativeRetriesValidationFailuresWithFeedback(t *testing.T) {
	planner := &fakeCreativePlanner{name: "retrying"}
	planner.propose = func(call int, req domain.DirectionRequest) (domain.DirectionProposal, error) {
		if call == 1 {
			bad := validDirectionProposal()
			bad.Decisions[0].Primitives = []string{"does_not_exist"}
			return bad, nil
		}
		return validDirectionProposal(), nil
	}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "motion")
	if _, err := service.GenerateDirection(context.Background(), project.ID.String()); err != nil {
		t.Fatalf("GenerateDirection: %v", err)
	}
	if planner.proposeCalls != 2 {
		t.Fatalf("propose calls = %d, want 2", planner.proposeCalls)
	}
	if len(planner.lastFeedback) == 0 || !strings.Contains(strings.Join(planner.lastFeedback, " "), "does_not_exist") {
		t.Fatalf("feedback = %v", planner.lastFeedback)
	}
}

func TestCreativeNeverFallsBackToInvalidContent(t *testing.T) {
	planner := &fakeCreativePlanner{name: "bad"}
	planner.propose = func(int, domain.DirectionRequest) (domain.DirectionProposal, error) {
		bad := validDirectionProposal()
		bad.Narrative = nil
		return bad, nil
	}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "motion")
	_, err := service.GenerateDirection(context.Background(), project.ID.String())
	if domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("invalid direction error = %v, want capability", err)
	}
	if planner.proposeCalls != maxCreativeAttempts {
		t.Fatalf("attempts = %d, want %d", planner.proposeCalls, maxCreativeAttempts)
	}
	if _, err := service.LatestDirection(context.Background(), project.ID.String()); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("failed generation persisted a direction: %v", err)
	}

	planner.propose = nil
	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("valid direction: %v", err)
	}
	planner.draft = func(int, domain.StoryboardRequest) (domain.SceneGraph, error) {
		return validStoryboardGraph(1000, "wrong duration"), nil
	}
	if _, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String()); domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("invalid storyboard error = %v, want capability", err)
	}
	if _, err := service.StoryboardRevision(context.Background(), project.ID.String(), 0); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("failed generation persisted a storyboard: %v", err)
	}
}

func TestStoryboardRetriesAndReportsFeedback(t *testing.T) {
	planner := &fakeCreativePlanner{name: "retrying"}
	planner.draft = func(call int, req domain.StoryboardRequest) (domain.SceneGraph, error) {
		if call == 1 {
			return validStoryboardGraph(1000, "short"), nil
		}
		return validStoryboardGraph(3000, "fixed"), nil
	}
	service, work := newCreativeService(t, planner)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "motion")
	direction, err := service.GenerateDirection(context.Background(), project.ID.String())
	if err != nil {
		t.Fatalf("direction: %v", err)
	}
	result, err := service.GenerateStoryboard(context.Background(), project.ID.String(), direction.ID.String())
	if err != nil {
		t.Fatalf("storyboard: %v", err)
	}
	if result.Attempts != 2 || planner.draftCalls != 2 {
		t.Fatalf("attempts = %d, calls = %d", result.Attempts, planner.draftCalls)
	}
	if len(planner.lastFeedback) == 0 || !strings.Contains(strings.Join(planner.lastFeedback, " "), "duration") {
		t.Fatalf("feedback = %v", planner.lastFeedback)
	}
}

func TestCreativeWithoutPlannerConfigurationFailsExplicitly(t *testing.T) {
	service, work := newCreativeService(t, nil)
	project := mustProject(t, service, work)
	setTestBrief(t, service, project, "motion")
	_, err := service.GenerateDirection(context.Background(), project.ID.String())
	if domain.CodeOf(err) != domain.CodeConfig {
		t.Fatalf("unconfigured direction error = %v, want config", err)
	}
}
