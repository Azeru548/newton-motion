package app

import (
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"

	"newton/internal/domain"
	"newton/internal/knowledge"
	"newton/internal/llm"
	"newton/internal/ports"
	"newton/internal/store/sqlite"
)

// KnowledgeExtractionRequest is one deterministic mining pass over a reference,
// optionally followed by a configured interpreter.
type KnowledgeExtractionRequest struct {
	ReferenceID string
	Interpret   bool
}

// KnowledgeExtractionResult reports what was written. Counts are exact for this
// pass; running the same pass twice returns the same ids and bumps no version.
type KnowledgeExtractionResult struct {
	ReferenceID      string `json:"reference_id"`
	Patterns         int    `json:"patterns"`
	PatternsObserved int    `json:"patterns_observed"`
	PatternsInferred int    `json:"patterns_inferred"`
	Recipes          int    `json:"recipes"`
	RecipesCreated   int    `json:"recipes_created"`
	RecipeVersions   int    `json:"recipe_versions"`
	PrimitivesSynced int    `json:"primitives_synced"`
	Interpreted      bool   `json:"interpreted"`
	Model            string `json:"model,omitempty"`
}

// KnowledgeFilter narrows pattern listing by visual behaviour and timing.
type KnowledgeFilter struct {
	ProjectRef    string
	ReferenceID   string
	Kind          string
	Behavior      string
	MinConfidence float64
	MinDurationMS int64
	MaxDurationMS int64
	Limit         int
	Offset        int
}

// RecipeFilter narrows recipe listing.
type RecipeFilter struct {
	ProjectRef    string
	Category      string
	Intent        string
	Status        string
	NamePrefix    string
	MaxDurationMS int64
	Limit         int
	Offset        int
}

// RecipeSearchRequest retrieves recipes by filters plus optional semantic
// similarity. Filters resolve candidates first; ranking never reintroduces a
// recipe the filters excluded.
type RecipeSearchRequest struct {
	ProjectRef    string
	Query         string
	Category      string
	Intent        string
	Status        string
	MaxDurationMS int64
	K             int
}

// RecipeHit is one ranked recipe.
type RecipeHit struct {
	Recipe domain.Recipe `json:"recipe"`
	Score  float64       `json:"score"`
}

// RecipeSearchResult is the retrieval answer with candidate counts.
type RecipeSearchResult struct {
	Query      string      `json:"query"`
	Candidates int         `json:"candidates"`
	Returned   int         `json:"returned"`
	Hits       []RecipeHit `json:"hits"`
}

// ExtractKnowledge mines supported motion behaviours from stored scene
// observations, validates recipes, persists them, and indexes recipe text.
//
// Deterministic extraction always runs first. --interpret is the only way to
// call a model; its claims are stored with basis "inferred" and can never be
// mistaken for measurements.
func (s *Service) ExtractKnowledge(ctx context.Context, req KnowledgeExtractionRequest) (KnowledgeExtractionResult, error) {
	if err := ctx.Err(); err != nil {
		return KnowledgeExtractionResult{}, domain.E(domain.CodeCanceled, "knowledge extraction: context done").WithCause(err)
	}
	refID, err := parseReferenceID(req.ReferenceID)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}
	ref, err := db.References().Get(ctx, refID)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}
	segments, err := db.Segments().ListForReference(ctx, refID)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}
	observations, err := db.Observations().ListForReference(ctx, refID)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}
	scenes := map[string]domain.SceneAnalysis{}
	for _, obs := range observations {
		if obs.Kind != domain.ObservationComposition {
			continue
		}
		var scene domain.SceneAnalysis
		if err := jsonUnmarshal(obs.Payload, &scene); err != nil {
			return KnowledgeExtractionResult{}, domain.E(domain.CodeInternal,
				"decode scene %s: %v", obs.SegmentID, err).WithCause(err)
		}
		if scene.SegmentID == "" {
			scene.SegmentID = obs.SegmentID
		}
		scenes[obs.SegmentID] = scene
	}
	var sources []knowledge.SceneSource
	for _, segment := range segments {
		if segment.Kind != domain.SegmentShot {
			continue
		}
		scene, ok := scenes[segment.ID]
		if !ok {
			continue
		}
		sources = append(sources, knowledge.SceneSource{Segment: segment, Scene: scene})
	}
	if len(sources) == 0 {
		return KnowledgeExtractionResult{}, domain.E(domain.CodeValidation,
			"reference %s has no analysed shots", refID).
			WithHint("run newton analyze %s to analyse it first", refID)
	}
	now := domain.Millis(s.clock.Now().UnixMilli())
	extraction, err := knowledge.Extract(sources, now)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}

	result := KnowledgeExtractionResult{ReferenceID: refID.String()}
	result.PrimitivesSynced, err = db.Primitives().Sync(ctx, knowledge.DefaultCatalog().List(), now)
	if err != nil {
		return KnowledgeExtractionResult{}, err
	}

	if req.Interpret {
		inferred, model, err := s.interpretMotion(ctx, refID, sources, extraction.Patterns)
		if err != nil {
			return KnowledgeExtractionResult{}, err
		}
		result.Interpreted = true
		result.Model = model
		extraction.Patterns = append(extraction.Patterns, inferred...)
		sort.SliceStable(extraction.Patterns, func(i, j int) bool {
			if extraction.Patterns[i].Start != extraction.Patterns[j].Start {
				return extraction.Patterns[i].Start < extraction.Patterns[j].Start
			}
			return extraction.Patterns[i].ID < extraction.Patterns[j].ID
		})
	}
	for _, pattern := range extraction.Patterns {
		if pattern.Basis == domain.BasisInferred {
			result.PatternsInferred++
		} else {
			result.PatternsObserved++
		}
	}
	result.Patterns = len(extraction.Patterns)
	if err := db.Patterns().ReplaceForReference(ctx, refID, ref.ProjectID, extraction.Patterns); err != nil {
		return KnowledgeExtractionResult{}, err
	}

	result.Recipes = len(extraction.Recipes)
	var recipeIDs []string
	var recipeTexts []string
	for i := range extraction.Recipes {
		recipe := &extraction.Recipes[i]
		recipe.ProjectID = ref.ProjectID
		recipe.CreatedAt = now
		recipe.UpdatedAt = now
		created, bumped, err := db.Recipes().Save(ctx, recipe)
		if err != nil {
			return KnowledgeExtractionResult{}, err
		}
		if bumped {
			result.RecipeVersions++
		}
		if created {
			result.RecipesCreated++
		}
		if recipe.Status == domain.RecipeValidated || recipe.Status == domain.RecipePromoted {
			recipeIDs = append(recipeIDs, recipe.ID.String())
			recipeTexts = append(recipeTexts, knowledge.RecipeEmbeddingText(recipe.Document))
		}
	}
	if len(recipeIDs) > 0 {
		if err := s.indexRecipes(ctx, recipeIDs, recipeTexts); err != nil {
			return KnowledgeExtractionResult{}, err
		}
	}
	return result, nil
}

func (s *Service) interpretMotion(ctx context.Context, refID domain.ReferenceID,
	sources []knowledge.SceneSource, patterns []domain.MotionPattern) ([]domain.MotionPattern, string, error) {
	interpreter, err := s.newInterpreter()
	if err != nil {
		return nil, "", err
	}
	detail, err := s.GetReference(ctx, refID.String())
	if err != nil {
		return nil, "", err
	}
	frames := map[string][]domain.Keyframe{}
	for _, frame := range detail.Keyframes {
		frames[frame.SegmentID] = append(frames[frame.SegmentID], frame)
	}
	input := domain.MotionInferenceInput{ReferenceID: refID, Patterns: patterns}
	for i, source := range sources {
		if i >= 20 {
			break
		}
		scene := source.Scene
		in := domain.InferenceScene{
			SegmentID: source.Segment.ID, Citation: source.Segment.Citation(),
			Start: source.Segment.Range.Start, End: source.Segment.Range.End,
			Summary: scene.Summary(), Motion: string(scene.Motion.Category),
			TransitionIn: string(scene.TransitionIn), TransitionOut: string(scene.TransitionOut),
			Text: scene.Text.Present,
		}
		if sceneFrames := frames[source.Segment.ID]; len(sceneFrames) > 0 {
			frame := sceneFrames[len(sceneFrames)/2]
			data, err := s.readBlob(ctx, frame.Blob)
			if err != nil {
				return nil, "", err
			}
			in.Images = []domain.InferenceImage{{SegmentID: source.Segment.ID, At: frame.Time,
				MediaType: "image/jpeg", Data: data}}
		}
		input.Scenes = append(input.Scenes, in)
	}
	inference, err := interpreter.Interpret(ctx, input)
	if err != nil {
		return nil, "", err
	}
	bySegment := make(map[string]knowledge.SceneSource, len(sources))
	for _, source := range sources {
		bySegment[source.Segment.ID] = source
	}
	var out []domain.MotionPattern
	seen := map[domain.PatternID]bool{}
	now := domain.Millis(s.clock.Now().UnixMilli())
	for _, claim := range inference.Patterns {
		source, ok := bySegment[claim.SegmentID]
		if !ok {
			continue
		}
		seed := strings.Join([]string{
			"s", refID.String(), claim.SegmentID, string(claim.Kind), claim.Behavior,
			inference.Model, claim.Rationale,
		}, "|")
		pattern := domain.MotionPattern{
			SchemaVersion: 1,
			ID:            domain.DerivePatternID(seed),
			ReferenceID:   refID, SegmentID: claim.SegmentID,
			Kind: claim.Kind, Behavior: claim.Behavior,
			Citation: source.Segment.Citation(), Start: claim.Start, End: claim.End,
			Confidence: clampConfidence(claim.Confidence),
			Basis:      domain.BasisInferred,
			Extractor:  "llm.openaicompat", ExtractorVersion: inference.Model,
			Evidence: []domain.Evidence{{
				Kind: "model", Ref: inference.Model, Citation: source.Segment.Citation(),
				Start: claim.Start, End: claim.End, Confidence: clampConfidence(claim.Confidence),
				Observed: false, Detail: claim.Rationale,
			}},
			CreatedAt: now,
		}
		if seen[pattern.ID] {
			continue
		}
		if err := pattern.Validate(); err != nil {
			return nil, "", domain.E(domain.CodeCapability,
				"interpreter returned an invalid claim: %v", err).WithCause(err)
		}
		seen[pattern.ID] = true
		out = append(out, pattern)
	}
	return out, inference.Model, nil
}

func (s *Service) readBlob(ctx context.Context, ref domain.BlobRef) ([]byte, error) {
	reader, err := s.blobs.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, 4<<20))
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "read keyframe %s: %v", ref.Hex(), err).WithCause(err)
	}
	return data, nil
}

func (s *Service) newInterpreter() (ports.MotionInterpreter, error) {
	registry, err := llm.New(s.cfg.Config, s.cfg.Sources)
	if err != nil {
		return nil, err
	}
	binding, err := registry.Resolve("extract")
	if err != nil {
		return nil, err
	}
	interpreter, ok := binding.LLM.(ports.MotionInterpreter)
	if !ok {
		return nil, domain.E(domain.CodeCapability,
			"provider %s cannot interpret motion claims", binding.Provider).
			WithHint("bind the extract role to an adapter that implements motion interpretation")
	}
	return interpreter, nil
}

func (s *Service) indexRecipes(ctx context.Context, ids, texts []string) error {
	index, embedder, err := s.vectorIndex(ctx)
	if err != nil {
		return err
	}
	vectors, err := embedder.Embed(ctx, texts)
	if err != nil {
		return err
	}
	items := make([]ports.VectorItem, len(ids))
	for i := range ids {
		items[i] = ports.VectorItem{OwnerKind: ports.OwnerRecipe, OwnerID: ids[i], Vector: vectors[i]}
	}
	return index.Upsert(ctx, items)
}

// ListPrimitives returns the primitive catalogue, syncing the persisted
// snapshot first so a fresh library is inspectable without an extraction.
func (s *Service) ListPrimitives(ctx context.Context) ([]domain.Primitive, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	now := domain.Millis(s.clock.Now().UnixMilli())
	if _, err := db.Primitives().Sync(ctx, knowledge.DefaultCatalog().List(), now); err != nil {
		return nil, err
	}
	return db.Primitives().List(ctx)
}

// GetPrimitive returns one catalogue entry, syncing first like ListPrimitives.
func (s *Service) GetPrimitive(ctx context.Context, name string) (domain.Primitive, error) {
	if _, ok := knowledge.DefaultCatalog().Get(strings.TrimSpace(name)); !ok {
		return domain.Primitive{}, domain.E(domain.CodeNotFound, "primitive %q does not exist", name)
	}
	if _, err := s.ListPrimitives(ctx); err != nil {
		return domain.Primitive{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Primitive{}, err
	}
	return db.Primitives().Get(ctx, strings.TrimSpace(name))
}

// ListPatterns returns extracted patterns, optionally scoped to a reference.
func (s *Service) ListPatterns(ctx context.Context, filter KnowledgeFilter) ([]domain.MotionPattern, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	project, err := s.optionalProject(ctx, filter.ProjectRef)
	if err != nil {
		return nil, err
	}
	var refID domain.ReferenceID
	if filter.ReferenceID != "" {
		refID, err = parseReferenceID(filter.ReferenceID)
		if err != nil {
			return nil, err
		}
	}
	var kind domain.PatternKind
	if filter.Kind != "" {
		kind = domain.PatternKind(strings.TrimSpace(filter.Kind))
		if !kind.Valid() {
			return nil, domain.E(domain.CodeValidation, "unknown pattern kind %q", filter.Kind).
				WithHint("kinds are entrance, exit, transition, transformation, camera, timing or easing")
		}
	}
	return db.Patterns().List(ctx, sqlite.PatternFilter{
		ProjectID: project, ReferenceID: refID, Kind: kind,
		BehaviorPrefix: strings.TrimSpace(filter.Behavior),
		MinConfidence:  filter.MinConfidence,
		MinDurationMS:  filter.MinDurationMS, MaxDurationMS: filter.MaxDurationMS,
		Limit: filter.Limit, Offset: filter.Offset,
	})
}

// GetPattern loads one pattern.
func (s *Service) GetPattern(ctx context.Context, id string) (domain.MotionPattern, error) {
	pid, err := domain.ParsePatternID(strings.TrimSpace(id))
	if err != nil {
		return domain.MotionPattern{}, domain.E(domain.CodeValidation, "invalid pattern id %q", id).
			WithDetail("%s", firstMessage(err)).
			WithHint("pattern ids look like pat_<26 uppercase Crockford characters>")
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.MotionPattern{}, err
	}
	return db.Patterns().Get(ctx, pid)
}

// ListRecipes returns recipes scoped to the project plus the shared library.
func (s *Service) ListRecipes(ctx context.Context, filter RecipeFilter) ([]domain.Recipe, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	project, err := s.optionalProject(ctx, filter.ProjectRef)
	if err != nil {
		return nil, err
	}
	status := domain.RecipeStatus(strings.TrimSpace(filter.Status))
	if status != "" && !status.Valid() {
		return nil, domain.E(domain.CodeValidation, "unknown recipe status %q", filter.Status)
	}
	category := domain.RecipeCategory(strings.TrimSpace(filter.Category))
	if category != "" && !category.Valid() {
		return nil, domain.E(domain.CodeValidation, "unknown recipe category %q", filter.Category)
	}
	return db.Recipes().List(ctx, sqlite.RecipeFilter{
		ProjectID: project, IncludeGlobal: true, Category: category,
		Intent: strings.TrimSpace(filter.Intent), Status: status,
		NamePrefix: strings.TrimSpace(filter.NamePrefix), MaxDurationMS: filter.MaxDurationMS,
		Limit: filter.Limit, Offset: filter.Offset,
	})
}

// GetRecipe loads one recipe revision.
func (s *Service) GetRecipe(ctx context.Context, id, version string) (domain.Recipe, error) {
	rid, err := domain.ParseRecipeID(strings.TrimSpace(id))
	if err != nil {
		return domain.Recipe{}, domain.E(domain.CodeValidation, "invalid recipe id %q", id).
			WithDetail("%s", firstMessage(err)).
			WithHint("recipe ids look like rcp_<26 uppercase Crockford characters>")
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Recipe{}, err
	}
	recipe, err := db.Recipes().Get(ctx, rid, strings.TrimSpace(version))
	if err != nil {
		return domain.Recipe{}, err
	}
	return recipe, nil
}

// RecipeVersions lists every stored revision.
func (s *Service) RecipeVersions(ctx context.Context, id string) ([]sqlite.RecipeVersion, error) {
	rid, err := domain.ParseRecipeID(strings.TrimSpace(id))
	if err != nil {
		return nil, domain.E(domain.CodeValidation, "invalid recipe id %q", id).WithDetail("%s", firstMessage(err))
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Recipes().Versions(ctx, rid)
}

// PromoteRecipe marks the current revision promoted after checking ownership.
// A recipe from another project is not silently promoted.
func (s *Service) PromoteRecipe(ctx context.Context, id, projectRef string) (string, error) {
	recipe, err := s.GetRecipe(ctx, id, "")
	if err != nil {
		return "", err
	}
	project, err := s.optionalProject(ctx, projectRef)
	if err != nil {
		return "", err
	}
	if !recipe.ProjectID.IsZero() && !project.IsZero() && recipe.ProjectID != project {
		return "", domain.E(domain.CodeConflict,
			"recipe %s belongs to project %s", recipe.ID, recipe.ProjectID)
	}
	db, err := s.DB(ctx)
	if err != nil {
		return "", err
	}
	return db.Recipes().Promote(ctx, recipe.ID)
}

// SearchRecipes retrieves recipes by category, intent and optional semantic
// similarity. An empty query returns filtered recipes newest first.
func (s *Service) SearchRecipes(ctx context.Context, req RecipeSearchRequest) (RecipeSearchResult, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return RecipeSearchResult{}, err
	}
	project, err := s.optionalProject(ctx, req.ProjectRef)
	if err != nil {
		return RecipeSearchResult{}, err
	}
	status := domain.RecipeStatus(strings.TrimSpace(req.Status))
	if status != "" && !status.Valid() {
		return RecipeSearchResult{}, domain.E(domain.CodeValidation, "unknown recipe status %q", req.Status)
	}
	category := domain.RecipeCategory(strings.TrimSpace(req.Category))
	if category != "" && !category.Valid() {
		return RecipeSearchResult{}, domain.E(domain.CodeValidation, "unknown recipe category %q", req.Category)
	}
	recipes, err := db.Recipes().List(ctx, sqlite.RecipeFilter{
		ProjectID: project, IncludeGlobal: true, Category: category,
		Intent: strings.TrimSpace(req.Intent), Status: status,
		MaxDurationMS: req.MaxDurationMS,
	})
	if err != nil {
		return RecipeSearchResult{}, err
	}
	k := req.K
	if k <= 0 {
		k = 10
	}
	if k > 100 {
		k = 100
	}
	result := RecipeSearchResult{Query: strings.TrimSpace(req.Query), Candidates: len(recipes)}
	if len(recipes) == 0 {
		return result, nil
	}
	if result.Query == "" {
		for i := 0; i < len(recipes) && i < k; i++ {
			result.Hits = append(result.Hits, RecipeHit{Recipe: recipes[i]})
		}
		result.Returned = len(result.Hits)
		return result, nil
	}
	index, embedder, err := s.vectorIndex(ctx)
	if err != nil {
		return RecipeSearchResult{}, err
	}
	vectors, err := embedder.Embed(ctx, []string{result.Query})
	if err != nil {
		return RecipeSearchResult{}, err
	}
	ids := make([]string, len(recipes))
	byID := make(map[string]domain.Recipe, len(recipes))
	for i, recipe := range recipes {
		ids[i] = recipe.ID.String()
		byID[recipe.ID.String()] = recipe
	}
	hits, err := index.Query(ctx, ports.VectorQuery{
		Vector: vectors[0], K: k, IDs: ids, OwnerKind: ports.OwnerRecipe,
	})
	if err != nil {
		return RecipeSearchResult{}, err
	}
	for _, hit := range hits {
		recipe, ok := byID[hit.OwnerID]
		if !ok {
			continue
		}
		result.Hits = append(result.Hits, RecipeHit{Recipe: recipe, Score: round3(hit.Score)})
	}
	result.Returned = len(result.Hits)
	return result, nil
}

// ResolveRecipe binds slot values and returns concrete steps. It never
// executes the document; bindings are type-checked against the slots.
func (s *Service) ResolveRecipe(ctx context.Context, id, version string, bindings map[string]any) (knowledge.ResolvedRecipe, domain.Recipe, error) {
	recipe, err := s.GetRecipe(ctx, id, version)
	if err != nil {
		return knowledge.ResolvedRecipe{}, domain.Recipe{}, err
	}
	resolved, err := knowledge.Resolve(recipe.Document, bindings)
	if err != nil {
		return knowledge.ResolvedRecipe{}, domain.Recipe{}, domain.E(domain.CodeValidation,
			"recipe %s@%s cannot be resolved: %v", recipe.ID, recipe.Version, err).WithCause(err)
	}
	return resolved, recipe, nil
}

func (s *Service) optionalProject(ctx context.Context, ref string) (domain.ProjectID, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		ref = s.cfg.Config.Project.ID
	}
	if ref == "" {
		// No project selected or configured: query the shared library only.
		return "", nil
	}
	project, err := s.OpenProject(ctx, ref)
	if err != nil {
		return "", err
	}
	return project.ID, nil
}

func jsonUnmarshal(raw []byte, v any) error {
	return json.Unmarshal(raw, v)
}

func clampConfidence(v float64) float64 {
	if v < 0.01 {
		return 0.01
	}
	if v > 0.9 {
		return 0.9
	}
	return v
}
