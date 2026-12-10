package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"newton/internal/domain"
	"newton/internal/knowledge"
	"newton/internal/llm/openaicompat"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// maxCreativeAttempts bounds validation repair. The application never silently
// falls back to fabricated content when a model cannot produce a valid
// document within this budget.
const maxCreativeAttempts = 3

// BriefResult is the stored brief and the hash directions bind to.
type BriefResult struct {
	Brief     domain.CreativeBrief `json:"brief"`
	BriefHash string               `json:"brief_hash"`
	ProjectID string               `json:"project_id"`
}

// SetBrief validates and persists the project's creative brief.
func (s *Service) SetBrief(ctx context.Context, projectRef string, brief domain.CreativeBrief) (BriefResult, error) {
	if err := ctx.Err(); err != nil {
		return BriefResult{}, domain.E(domain.CodeCanceled, "set brief: context done").WithCause(err)
	}
	if brief.SchemaVersion == 0 {
		brief.SchemaVersion = domain.BriefSchemaVersion
	}
	if err := brief.Validate(); err != nil {
		return BriefResult{}, err
	}
	hash, err := brief.BriefHash()
	if err != nil {
		return BriefResult{}, err
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return BriefResult{}, err
	}
	raw, err := json.Marshal(brief)
	if err != nil {
		return BriefResult{}, domain.E(domain.CodeInternal, "encode brief: %v", err).WithCause(err)
	}
	db, err := s.DB(ctx)
	if err != nil {
		return BriefResult{}, err
	}
	if err := db.Projects().SaveBrief(ctx, project.ID, string(raw), domain.Millis(s.clock.Now().UnixMilli())); err != nil {
		return BriefResult{}, err
	}
	return BriefResult{Brief: brief, BriefHash: hash, ProjectID: project.ID.String()}, nil
}

// GetBrief loads and revalidates the project's brief.
func (s *Service) GetBrief(ctx context.Context, projectRef string) (BriefResult, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return BriefResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return BriefResult{}, err
	}
	raw, ok, err := db.Projects().LoadBrief(ctx, project.ID)
	if err != nil {
		return BriefResult{}, err
	}
	if !ok {
		return BriefResult{}, domain.E(domain.CodeNotFound, "project %s has no creative brief", project.ID).
			WithHint("run newton brief set to create one")
	}
	var brief domain.CreativeBrief
	if err := json.Unmarshal([]byte(raw), &brief); err != nil {
		return BriefResult{}, domain.E(domain.CodeInternal, "decode stored brief: %v", err).WithCause(err)
	}
	if err := brief.Validate(); err != nil {
		return BriefResult{}, domain.E(domain.CodeInternal, "stored brief is invalid: %v", err).WithCause(err)
	}
	hash, err := brief.BriefHash()
	if err != nil {
		return BriefResult{}, err
	}
	return BriefResult{Brief: brief, BriefHash: hash, ProjectID: project.ID.String()}, nil
}

// GenerateDirection retrieves the project's motion knowledge and asks the
// configured planner for one cited direction. Invalid references and schema
// failures are retried with bounded feedback.
func (s *Service) GenerateDirection(ctx context.Context, projectRef string) (domain.CreativeDirection, error) {
	if err := ctx.Err(); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeCanceled, "generate direction: context done").WithCause(err)
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	briefResult, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	recipes, patterns, primitives, err := s.creativeLibrary(ctx, project.ID, briefResult.Brief)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	planner, err := s.creativePlanner()
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	request := domain.DirectionRequest{
		Brief: briefResult.Brief, Theme: project.Tokens,
		Recipes: directionRecipes(recipes), Primitives: primitives,
		Patterns: directionPatterns(patterns),
	}
	recipeSet := map[string]bool{}
	for _, recipe := range recipes {
		recipeSet[recipe.ID.String()] = true
	}
	patternSet := map[string]bool{}
	for _, pattern := range patterns {
		patternSet[pattern.ID.String()] = true
	}
	primitiveSet := map[string]domain.Primitive{}
	for _, primitive := range primitives {
		primitiveSet[primitive.Name] = primitive
	}

	var (
		proposal domain.DirectionProposal
		feedback []string
		lastErr  error
	)
	for attempt := 1; attempt <= maxCreativeAttempts; attempt++ {
		request.Feedback = feedback
		proposal, lastErr = planner.ProposeDirection(ctx, request)
		if lastErr != nil {
			if !retryableCreative(lastErr) || attempt == maxCreativeAttempts {
				return domain.CreativeDirection{}, lastErr
			}
			feedback = []string{"previous response failed: " + bounded(lastErr.Error(), 500)}
			continue
		}
		problems := validateProposalReferences(proposal, recipeSet, patternSet, primitiveSet)
		if err := proposal.ValidateProposal(); err != nil {
			problems = append(problems, errorFeedback(err)...)
		}
		if len(problems) == 0 {
			lastErr = nil
			break
		}
		lastErr = domain.E(domain.CodeValidation, "direction proposal failed validation: %s", bounded(problems[0], 500))
		feedback = problems
		if attempt == maxCreativeAttempts {
			return domain.CreativeDirection{}, domain.E(domain.CodeCapability,
				"planner did not produce a valid direction after %d attempts", maxCreativeAttempts).
				WithDetail("%s", bounded(strings.Join(problems, "; "), 1200)).
				WithCause(lastErr)
		}
	}
	if lastErr != nil {
		return domain.CreativeDirection{}, lastErr
	}

	now := domain.Millis(s.clock.Now().UnixMilli())
	direction := domain.CreativeDirection{
		SchemaVersion:  domain.DirectionSchemaVersion,
		ID:             domain.NewDirectionID(),
		ProjectID:      project.ID,
		BriefHash:      briefResult.BriefHash,
		Name:           strings.TrimSpace(proposal.Name),
		Thesis:         strings.TrimSpace(proposal.Thesis),
		VisualLanguage: append([]string(nil), proposal.VisualLanguage...),
		Pacing:         proposal.Pacing,
		Transitions:    proposal.Transitions,
		Typography:     proposal.Typography,
		Composition:    proposal.Composition,
		Narrative:      proposal.Narrative,
		Generator:      planner.Name(),
		CreatedAt:      now,
	}
	for _, decision := range proposal.Decisions {
		direction.Decisions = append(direction.Decisions, domain.DirectionDecision{
			Area: decision.Area, Choice: decision.Choice, Rationale: decision.Rationale,
			RecipeIDs: decision.RecipeIDs, PatternIDs: decision.PatternIDs,
			Primitives: decision.Primitives,
			Evidence:   decisionEvidence(decision, recipes, patterns, primitiveSet),
		})
	}
	hash, err := direction.DirectionHash()
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	direction.ContentHash = hash
	if err := direction.Validate(); err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeInternal,
			"constructed direction is invalid: %v", err).WithCause(err)
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	if err := db.Directions().SaveDirection(ctx, direction); err != nil {
		return domain.CreativeDirection{}, err
	}
	return direction, nil
}

// GetDirection loads one direction by id.
func (s *Service) GetDirection(ctx context.Context, id string) (domain.CreativeDirection, error) {
	did, err := domain.ParseDirectionID(strings.TrimSpace(id))
	if err != nil {
		return domain.CreativeDirection{}, domain.E(domain.CodeValidation, "invalid direction id %q", id).WithDetail("%s", firstMessage(err))
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	return db.Directions().GetDirection(ctx, did)
}

// LatestDirection returns the newest direction for a project.
func (s *Service) LatestDirection(ctx context.Context, projectRef string) (domain.CreativeDirection, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.CreativeDirection{}, err
	}
	return db.Directions().LatestDirection(ctx, project.ID)
}

// GeneratedStoryboard is the persisted result of one generation pass.
type GeneratedStoryboard struct {
	Storyboard domain.Storyboard `json:"storyboard"`
	Attempts   int               `json:"attempts"`
}

// GenerateStoryboard turns a stored direction into a validated SceneGraph and
// stores it as a new immutable revision. Every retry is a fresh proposal passed
// back through the same deterministic validators.
func (s *Service) GenerateStoryboard(ctx context.Context, projectRef, directionID string) (GeneratedStoryboard, error) {
	if err := ctx.Err(); err != nil {
		return GeneratedStoryboard{}, domain.E(domain.CodeCanceled, "generate storyboard: context done").WithCause(err)
	}
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	briefResult, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	var direction domain.CreativeDirection
	if strings.TrimSpace(directionID) == "" {
		direction, err = s.LatestDirection(ctx, project.ID.String())
	} else {
		direction, err = s.GetDirection(ctx, directionID)
	}
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	if direction.ProjectID != project.ID {
		return GeneratedStoryboard{}, domain.E(domain.CodeConflict,
			"direction %s belongs to project %s", direction.ID, direction.ProjectID)
	}
	if direction.BriefHash != briefResult.BriefHash {
		return GeneratedStoryboard{}, domain.E(domain.CodeConflict,
			"direction %s was generated from an older brief", direction.ID).
			WithHint("run newton direct again for the current brief")
	}
	recipes, _, primitives, err := s.creativeLibrary(ctx, project.ID, briefResult.Brief)
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	recipeByID := make(map[string]domain.Recipe, len(recipes))
	for _, recipe := range recipes {
		recipeByID[recipe.ID.String()] = recipe
	}
	planner, err := s.creativePlanner()
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	request := domain.StoryboardRequest{
		Brief: briefResult.Brief, Theme: project.Tokens, Direction: direction,
		Recipes: directionRecipes(recipes), Primitives: primitives,
	}
	allowedAssets := map[string]domain.AssetKind{}
	for _, asset := range briefResult.Brief.Assets {
		allowedAssets[asset.ID] = asset.Kind
	}
	catalog := knowledge.DefaultCatalog()

	var (
		graph    domain.SceneGraph
		feedback []string
		lastErr  error
		attempts int
	)
	for attempt := 1; attempt <= maxCreativeAttempts; attempt++ {
		attempts = attempt
		request.Feedback = feedback
		graph, lastErr = planner.DraftStoryboard(ctx, request)
		if lastErr != nil {
			if !retryableCreative(lastErr) || attempt == maxCreativeAttempts {
				return GeneratedStoryboard{}, lastErr
			}
			feedback = []string{"previous response failed: " + bounded(lastErr.Error(), 500)}
			continue
		}
		problems := assetProblems(graph, allowedAssets)
		findings := knowledge.ValidateSceneGraph(graph, project.Rate,
			domain.Millis(briefResult.Brief.DurationMS), recipeByID, catalog)
		problems = append(problems, knowledge.FindingsMessages(findings)...)
		if len(problems) == 0 {
			lastErr = nil
			break
		}
		lastErr = domain.E(domain.CodeValidation, "storyboard proposal failed validation: %s", bounded(problems[0], 500))
		feedback = problems
		if attempt == maxCreativeAttempts {
			return GeneratedStoryboard{}, domain.E(domain.CodeCapability,
				"planner did not produce a valid storyboard after %d attempts", maxCreativeAttempts).
				WithDetail("%s", bounded(strings.Join(problems, "; "), 1200)).
				WithCause(lastErr)
		}
	}
	if lastErr != nil {
		return GeneratedStoryboard{}, lastErr
	}
	hash, err := graph.GraphHash()
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	now := domain.Millis(s.clock.Now().UnixMilli())
	storyboard := domain.Storyboard{
		SchemaVersion: domain.StoryboardSchemaVersion,
		ID:            domain.NewStoryboardID(),
		ProjectID:     project.ID,
		DirectionID:   direction.ID,
		BriefHash:     briefResult.BriefHash,
		Graph:         graph,
		ContentHash:   hash,
		Status:        domain.StoryboardDraft,
		Generator:     planner.Name(),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	db, err := s.DB(ctx)
	if err != nil {
		return GeneratedStoryboard{}, err
	}
	if err := db.Storyboards().SaveRevision(ctx, &storyboard); err != nil {
		return GeneratedStoryboard{}, err
	}
	return GeneratedStoryboard{Storyboard: storyboard, Attempts: attempts}, nil
}

// StoryboardRevision loads one revision, or the latest when revision is zero.
func (s *Service) StoryboardRevision(ctx context.Context, projectRef string, revision int) (domain.Storyboard, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.Storyboard{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Storyboard{}, err
	}
	if revision <= 0 {
		return db.Storyboards().LatestStoryboard(ctx, project.ID)
	}
	return db.Storyboards().GetRevision(ctx, project.ID, revision)
}

// GetStoryboard loads one storyboard by its revision id.
func (s *Service) GetStoryboard(ctx context.Context, id string) (domain.Storyboard, error) {
	sid, err := domain.ParseStoryboardID(strings.TrimSpace(id))
	if err != nil {
		return domain.Storyboard{}, domain.E(domain.CodeValidation, "invalid storyboard id %q", id).WithDetail("%s", firstMessage(err))
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Storyboard{}, err
	}
	return db.Storyboards().GetStoryboard(ctx, sid)
}

// StoryboardVersions returns every revision for a project, newest first.
func (s *Service) StoryboardVersions(ctx context.Context, projectRef string) ([]domain.Storyboard, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Storyboards().ListRevisions(ctx, project.ID)
}

// ApprovalRequest identifies the exact revision and records the actor.
type ApprovalRequest struct {
	ProjectRef   string
	StoryboardID string
	Revision     int
	Actor        string
	Notes        string
}

// ApprovalResult is the decision plus the storyboard revision it bound.
type ApprovalResult struct {
	Approval   domain.Approval   `json:"approval"`
	Storyboard domain.Storyboard `json:"storyboard"`
}

// ApproveStoryboard records explicit approval bound to the current revision's
// exact content hash.
func (s *Service) ApproveStoryboard(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
	return s.decideStoryboard(ctx, req, domain.ApprovalApproved)
}

// RejectStoryboard records an explicit rejection bound to the current
// revision's exact content hash.
func (s *Service) RejectStoryboard(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
	return s.decideStoryboard(ctx, req, domain.ApprovalRejected)
}

func (s *Service) decideStoryboard(ctx context.Context, req ApprovalRequest, decision domain.ApprovalDecision) (ApprovalResult, error) {
	storyboard, err := s.currentStoryboardForDecision(ctx, req)
	if err != nil {
		return ApprovalResult{}, err
	}
	approval := domain.Approval{
		StoryboardID: storyboard.ID,
		ContentHash:  storyboard.ContentHash,
		Actor:        strings.TrimSpace(req.Actor),
		Decision:     decision,
		Notes:        strings.TrimSpace(req.Notes),
		CreatedAt:    domain.Millis(s.clock.Now().UnixMilli()),
	}
	if err := approval.Validate(); err != nil {
		return ApprovalResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return ApprovalResult{}, err
	}
	if err := db.Storyboards().RecordApproval(ctx, approval); err != nil {
		return ApprovalResult{}, err
	}
	project, err := s.OpenProject(ctx, req.ProjectRef)
	if err != nil {
		return ApprovalResult{}, err
	}
	status := domain.StatusApproved
	if decision == domain.ApprovalRejected {
		status = domain.StatusDirecting
	}
	if err := db.Projects().SetStatus(ctx, project.ID, status, approval.CreatedAt); err != nil {
		return ApprovalResult{}, err
	}
	storyboard.Status = domain.StoryboardApproved
	if decision == domain.ApprovalRejected {
		storyboard.Status = domain.StoryboardRejected
	}
	storyboard.UpdatedAt = approval.CreatedAt
	return ApprovalResult{Approval: approval, Storyboard: storyboard}, nil
}

func (s *Service) currentStoryboardForDecision(ctx context.Context, req ApprovalRequest) (domain.Storyboard, error) {
	project, err := s.OpenProject(ctx, req.ProjectRef)
	if err != nil {
		return domain.Storyboard{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Storyboard{}, err
	}
	var storyboard domain.Storyboard
	switch {
	case strings.TrimSpace(req.StoryboardID) != "":
		storyboard, err = s.GetStoryboard(ctx, req.StoryboardID)
		if err != nil {
			return domain.Storyboard{}, err
		}
		if storyboard.ProjectID != project.ID {
			return domain.Storyboard{}, domain.E(domain.CodeConflict,
				"storyboard %s belongs to project %s", storyboard.ID, storyboard.ProjectID)
		}
	case req.Revision > 0:
		storyboard, err = db.Storyboards().GetRevision(ctx, project.ID, req.Revision)
		if err != nil {
			return domain.Storyboard{}, err
		}
	default:
		storyboard, err = db.Storyboards().LatestStoryboard(ctx, project.ID)
		if err != nil {
			return domain.Storyboard{}, err
		}
	}
	latest, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err != nil {
		return domain.Storyboard{}, err
	}
	if latest.ID != storyboard.ID {
		return domain.Storyboard{}, domain.E(domain.CodeConflict,
			"storyboard %s is revision %d; revision %d is current", storyboard.ID,
			storyboard.Revision, latest.Revision).
			WithHint("approve or reject the current revision")
	}
	return storyboard, nil
}

// PrepareProduction is the production-facing gate. It refuses a storyboard
// unless it is the current revision, still matches its content hash, still
// matches the current brief, and has an approval for exactly that hash.
func (s *Service) PrepareProduction(ctx context.Context, projectRef, storyboardID string) (domain.Storyboard, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.Storyboard{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Storyboard{}, err
	}
	var storyboard domain.Storyboard
	if strings.TrimSpace(storyboardID) == "" {
		storyboard, err = db.Storyboards().LatestStoryboard(ctx, project.ID)
	} else {
		storyboard, err = s.GetStoryboard(ctx, storyboardID)
	}
	if err != nil {
		return domain.Storyboard{}, err
	}
	if storyboard.ProjectID != project.ID {
		return domain.Storyboard{}, domain.E(domain.CodeConflict,
			"storyboard %s belongs to project %s", storyboard.ID, storyboard.ProjectID)
	}
	latest, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err != nil {
		return domain.Storyboard{}, err
	}
	if latest.ID != storyboard.ID || storyboard.Status == domain.StoryboardSuperseded {
		return domain.Storyboard{}, approvalRequired("storyboard revision %d is not current", storyboard.Revision)
	}
	hash, err := storyboard.Graph.GraphHash()
	if err != nil {
		return domain.Storyboard{}, err
	}
	if hash != storyboard.ContentHash {
		return domain.Storyboard{}, approvalRequired("storyboard content no longer matches its approved hash")
	}
	brief, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		return domain.Storyboard{}, err
	}
	if storyboard.BriefHash != brief.BriefHash {
		return domain.Storyboard{}, approvalRequired("storyboard was generated from an older brief")
	}
	approval, found, err := db.Storyboards().LatestApproval(ctx, storyboard.ID, hash)
	if err != nil {
		return domain.Storyboard{}, err
	}
	if !found || approval.Decision != domain.ApprovalApproved || storyboard.Status != domain.StoryboardApproved {
		return domain.Storyboard{}, approvalRequired("storyboard %s has no approval for hash %s", storyboard.ID, shortHash(hash))
	}
	return storyboard, nil
}

func approvalRequired(format string, args ...any) error {
	return domain.E(domain.CodeApprovalRequired, format, args...).
		WithHint("approve the current storyboard revision with its exact content hash")
}

func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

func (s *Service) creativePlanner() (ports.CreativePlanner, error) {
	if s.planner != nil {
		return s.planner, nil
	}
	cfg := s.cfg.Config.LLM
	if !cfg.Enabled() {
		return nil, domain.E(domain.CodeConfig, "no creative planner endpoint is configured").
			WithHint("set [llm] base_url and model in config.toml; Phase 3 never fabricates a direction or storyboard")
	}
	key := ""
	if cfg.APIKeyEnv != "" {
		key = os.Getenv(cfg.APIKeyEnv)
	}
	return openaicompat.New(openaicompat.Options{
		BaseURL: cfg.BaseURL, Model: cfg.Model, APIKey: key,
		Timeout: timeMillis(cfg.TimeoutMS),
	})
}

func (s *Service) creativeLibrary(ctx context.Context, projectID domain.ProjectID, brief domain.CreativeBrief) ([]domain.Recipe, []domain.MotionPattern, []domain.Primitive, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	allRecipes, err := db.Recipes().List(ctx, sqlite.RecipeFilter{ProjectID: projectID, IncludeGlobal: true})
	if err != nil {
		return nil, nil, nil, err
	}
	var recipes []domain.Recipe
	for _, recipe := range allRecipes {
		if recipe.Status == domain.RecipeValidated || recipe.Status == domain.RecipePromoted {
			recipes = append(recipes, recipe)
		}
	}
	sort.SliceStable(recipes, func(i, j int) bool {
		si, sj := recipeRelevance(brief, recipes[i]), recipeRelevance(brief, recipes[j])
		if si != sj {
			return si > sj
		}
		return recipes[i].ID.String() < recipes[j].ID.String()
	})
	if len(recipes) > 32 {
		recipes = recipes[:32]
	}
	patterns, err := db.Patterns().List(ctx, sqlite.PatternFilter{ProjectID: projectID, Limit: 200})
	if err != nil {
		return nil, nil, nil, err
	}
	sort.SliceStable(patterns, func(i, j int) bool {
		si, sj := patternRelevance(brief, patterns[i]), patternRelevance(brief, patterns[j])
		if si != sj {
			return si > sj
		}
		if patterns[i].Confidence != patterns[j].Confidence {
			return patterns[i].Confidence > patterns[j].Confidence
		}
		return patterns[i].ID < patterns[j].ID
	})
	if len(patterns) > 32 {
		patterns = patterns[:32]
	}
	primitives, err := s.ListPrimitives(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return recipes, patterns, primitives, nil
}

func directionRecipes(recipes []domain.Recipe) []domain.DirectionRecipe {
	out := make([]domain.DirectionRecipe, 0, len(recipes))
	for _, recipe := range recipes {
		citations := append([]string(nil), recipe.Document.Provenance.Citations...)
		if len(citations) == 0 {
			citations = []string{"recipe:" + recipe.ID.String()}
		}
		out = append(out, domain.DirectionRecipe{
			ID: recipe.ID.String(), Name: recipe.Name, Category: string(recipe.Category),
			Summary: recipe.Document.Summary, Intent: recipe.IntentTags,
			DurationMS: int64(recipe.DurationMS), MinMS: recipe.Document.Duration.MinMS,
			MaxMS: recipe.Document.Duration.MaxMS, Slots: recipe.Document.Slots,
			Citations: citations,
		})
	}
	return out
}

func directionPatterns(patterns []domain.MotionPattern) []domain.DirectionPattern {
	out := make([]domain.DirectionPattern, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, domain.DirectionPattern{
			ID: pattern.ID.String(), Kind: pattern.Kind, Behavior: pattern.Behavior,
			Citation: pattern.Citation, Reference: pattern.ReferenceID.String(),
			Start: pattern.Start, End: pattern.End, Confidence: pattern.Confidence,
		})
	}
	return out
}

func decisionEvidence(decision domain.ProposedDecision, recipes []domain.Recipe,
	patterns []domain.MotionPattern, primitives map[string]domain.Primitive) []domain.Evidence {
	recipeByID := map[string]domain.Recipe{}
	for _, recipe := range recipes {
		recipeByID[recipe.ID.String()] = recipe
	}
	patternByID := map[string]domain.MotionPattern{}
	for _, pattern := range patterns {
		patternByID[pattern.ID.String()] = pattern
	}
	var evidence []domain.Evidence
	for _, id := range decision.RecipeIDs {
		recipe := recipeByID[id]
		citation := "recipe:" + id
		if len(recipe.Document.Provenance.Citations) > 0 {
			citation = recipe.Document.Provenance.Citations[0]
		}
		evidence = append(evidence, domain.Evidence{
			Kind: "recipe", Ref: id, Citation: citation, Confidence: 1,
			Observed: false, Detail: recipe.Name + " (" + string(recipe.Category) + ")",
		})
	}
	for _, id := range decision.PatternIDs {
		pattern := patternByID[id]
		evidence = append(evidence, domain.Evidence{
			Kind: "pattern", Ref: id, Citation: pattern.Citation,
			Start: pattern.Start, End: pattern.End, Confidence: pattern.Confidence,
			Observed: pattern.Basis == domain.BasisObserved,
			Detail:   string(pattern.Kind) + " " + pattern.Behavior,
		})
	}
	for _, name := range decision.Primitives {
		primitive := primitives[name]
		evidence = append(evidence, domain.Evidence{
			Kind: "primitive", Ref: name,
			Citation:   "primitive:" + name + "@" + primitive.Version,
			Confidence: 1, Observed: false, Detail: primitive.Summary,
		})
	}
	return evidence
}

func validateProposalReferences(p domain.DirectionProposal, recipes, patterns map[string]bool,
	primitives map[string]domain.Primitive) []string {
	var problems []string
	for i, decision := range p.Decisions {
		for _, id := range decision.RecipeIDs {
			if !recipes[id] {
				problems = append(problems, fmt.Sprintf("decisions[%d]: unknown recipe_id %q", i, id))
			}
		}
		for _, id := range decision.PatternIDs {
			if !patterns[id] {
				problems = append(problems, fmt.Sprintf("decisions[%d]: unknown pattern_id %q", i, id))
			}
		}
		for _, name := range decision.Primitives {
			if _, ok := primitives[name]; !ok {
				problems = append(problems, fmt.Sprintf("decisions[%d]: unknown primitive %q", i, name))
			}
		}
	}
	return problems
}

func assetProblems(graph domain.SceneGraph, allowed map[string]domain.AssetKind) []string {
	var problems []string
	for _, asset := range graph.Assets {
		kind, ok := allowed[asset.ID]
		if !ok {
			problems = append(problems, fmt.Sprintf("assets: %q is not declared in the brief", asset.ID))
			continue
		}
		if kind != asset.Kind {
			problems = append(problems, fmt.Sprintf("assets: %q is %s in the brief, not %s", asset.ID, kind, asset.Kind))
		}
	}
	for _, scene := range graph.Scenes {
		for _, layer := range scene.Layers {
			if layer.Kind != domain.LayerImage {
				continue
			}
			kind, ok := allowed[layer.AssetID]
			if ok && kind != domain.AssetImage && kind != domain.AssetLogo {
				problems = append(problems, fmt.Sprintf(
					"layers: image layer %q references %s asset %q", layer.ID, kind, layer.AssetID))
			}
		}
	}
	return problems
}

func errorFeedback(err error) []string {
	if err == nil {
		return nil
	}
	lines := strings.Split(err.Error(), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, bounded(line, 500))
		if len(out) >= 32 {
			break
		}
	}
	return out
}

func retryableCreative(err error) bool {
	code := domain.CodeOf(err)
	return code == domain.CodeCapability || code == domain.CodeTransient ||
		code == domain.CodeRateLimited || code == domain.CodeValidation
}

func bounded(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func recipeRelevance(brief domain.CreativeBrief, recipe domain.Recipe) int {
	return textRelevance(brief, recipe.Name+" "+recipe.Document.Summary+" "+
		strings.Join(recipe.IntentTags, " ")+" "+string(recipe.Category))
}

func patternRelevance(brief domain.CreativeBrief, pattern domain.MotionPattern) int {
	return textRelevance(brief, pattern.Behavior+" "+string(pattern.Kind))
}

func textRelevance(brief domain.CreativeBrief, text string) int {
	terms := strings.Fields(strings.ToLower(strings.Join([]string{
		brief.Product, brief.Objective, brief.KeyMessage, brief.Audience,
		strings.Join(brief.VisualPreferences, " "),
	}, " ")))
	text = strings.ToLower(text)
	score := 0
	for _, term := range terms {
		term = strings.Trim(term, ".,;:!?()[]{}\"'")
		if len(term) < 3 {
			continue
		}
		if strings.Contains(text, term) {
			score++
		}
	}
	return score
}
