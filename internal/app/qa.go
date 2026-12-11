package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"newton/internal/compose"
	"newton/internal/domain"
	"newton/internal/eval"
	"newton/internal/knowledge"
	"newton/internal/media/ffmpeg"
	"newton/internal/media/ffprobe"
	sqlstore "newton/internal/store/sqlite"
)

// QARunOptions selects a render and the deterministic profile to apply.
type QARunOptions struct {
	// RenderID defaults to the newest successful render.
	RenderID string
	// Profile overrides the configured profile; zero uses configuration.
	Profile domain.QAProfile
	// Thresholds overrides every profile setting when non-nil.
	Thresholds *domain.QAThresholds
	// Samples bounds representative frames; zero chooses a deterministic
	// default between 4 and 48.
	Samples int
}

// QAShowResult is a report plus whether it still describes production.
type QAShowResult struct {
	Report domain.QAReport `json:"report"`
	Stale  bool            `json:"stale"`
	Reason string          `json:"stale_reason,omitempty"`
}

// RefineOptions applies a typed patch to the report's storyboard revision.
type RefineOptions struct {
	QAReportID string
	Patch      []byte
	Rationale  string
	Actor      string
	// Render re-renders after applying the patch and re-runs QA.
	Render        bool
	RenderOptions RenderOptions
}

// RefineResult records the revision, the optional new render and its report.
type RefineResult struct {
	Refinement domain.AppliedRefinement `json:"refinement"`
	Render     *RenderResult            `json:"render,omitempty"`
	QA         *domain.QAReport         `json:"qa,omitempty"`
}

// RunQA extracts representative frames, evaluates every deterministic check
// and stores an immutable report bound to the render and storyboard hashes.
func (s *Service) RunQA(ctx context.Context, projectRef string, opts QARunOptions) (domain.QAReport, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.QAReport{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.QAReport{}, err
	}
	render, err := s.qaRender(ctx, db, project.ID, opts.RenderID)
	if err != nil {
		return domain.QAReport{}, err
	}
	storyboard, err := db.Storyboards().GetStoryboard(ctx, render.StoryboardID)
	if err != nil {
		return domain.QAReport{}, err
	}
	if render.Manifest == nil || render.Output == nil {
		return domain.QAReport{}, domain.E(domain.CodeConflict,
			"render %s has no manifest or output", render.ID).
			WithHint("render the storyboard first")
	}
	graphHash, err := storyboard.Graph.GraphHash()
	if err != nil {
		return domain.QAReport{}, err
	}
	if graphHash != storyboard.ContentHash || storyboard.ContentHash != render.ContentHash ||
		render.Manifest.Storyboard.ContentHash != storyboard.ContentHash {
		return domain.QAReport{}, domain.E(domain.CodeConflict,
			"render %s does not match storyboard %s", render.ID, storyboard.ID).
			WithHint("re-render the current revision before running QA")
	}
	thresholds, profile, err := s.qaThresholds(opts)
	if err != nil {
		return domain.QAReport{}, err
	}
	now := domain.Millis(s.clock.Now().UnixMilli())
	report := domain.QAReport{
		SchemaVersion:  domain.QAReportSchemaVersion,
		ID:             domain.NewQAReportID(),
		ProjectID:      project.ID,
		RenderID:       render.ID,
		StoryboardID:   storyboard.ID,
		StoryboardHash: storyboard.ContentHash,
		RenderHash:     render.Output.SHA256,
		FrameHashes:    render.Manifest.FrameHashes,
		Profile:        profile,
		Thresholds:     thresholds,
		Status:         domain.QAPending,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := db.QA().CreateReport(ctx, report); err != nil {
		return domain.QAReport{}, err
	}
	fail := func(err error) (domain.QAReport, error) {
		// The pending row is durable so an operator can see the interrupted
		// attempt; a canceled context must not prevent the state change.
		_, _ = db.QA().UpdateStatus(context.WithoutCancel(ctx), report.ID, domain.QAFailed)
		return domain.QAReport{}, err
	}

	ref, err := domain.ParseBlobRef(render.Output.SHA256, render.Output.Bytes)
	if err != nil {
		return fail(err)
	}
	video := s.blobs.Path(ref)
	if _, err := os.Stat(video); err != nil {
		return fail(domain.E(domain.CodeNotFound, "render output for %s is missing", render.ID).
			WithDetail("%v", err).WithHint("re-render the storyboard"))
	}
	actualHash, actualBytes, err := hashFile(video)
	if err != nil {
		return fail(err)
	}
	hashVerified := actualHash == render.Output.SHA256 && actualBytes == render.Output.Bytes

	prober := s.prober
	if prober == nil {
		p, err := ffprobe.New("")
		if err != nil {
			return fail(err)
		}
		prober = p
	}
	mediaInfo, err := prober.Probe(ctx, video)
	if err != nil {
		return fail(fmt.Errorf("probe render %s at %s: %w", render.ID, video, err))
	}

	media := s.media
	if media == nil {
		runner, err := ffmpeg.New("")
		if err != nil {
			return fail(err)
		}
		media = runner
	}
	motions, err := recipeMotions(ctx, db, project.ID, storyboard.Graph)
	if err != nil {
		return fail(err)
	}
	compiled, err := compose.Compile(storyboard.Graph, project.Tokens, project.Rate, render.Spec, motions)
	if err != nil {
		return fail(err)
	}
	if err := compiled.Validate(); err != nil {
		return fail(err)
	}

	times := qaSampleTimes(storyboard.Graph, render.Spec, opts.Samples)
	dir, err := os.MkdirTemp("", "newton-qa-*")
	if err != nil {
		return fail(domain.E(domain.CodeInternal, "create qa workspace: %v", err).WithCause(err))
	}
	defer os.RemoveAll(dir)

	width := render.Spec.Width
	if width > 640 {
		width = 640
	}
	frames := make([]eval.Frame, 0, len(times))
	samples := make([]domain.QASample, 0, len(times))
	for i, at := range times {
		path := filepath.Join(dir, fmt.Sprintf("frame-%03d.png", i))
		if err := media.ExtractPNG(ctx, video, at, width, path); err != nil {
			return fail(err)
		}
		file, err := os.Open(path)
		if err != nil {
			return fail(domain.E(domain.CodeInternal, "open extracted frame: %v", err).WithCause(err))
		}
		img, decodeErr := png.Decode(file)
		closeErr := file.Close()
		if decodeErr != nil {
			return fail(domain.E(domain.CodeInternal, "decode qa frame at %s: %v", at, decodeErr).WithCause(decodeErr))
		}
		if closeErr != nil {
			return fail(domain.E(domain.CodeInternal, "close qa frame: %v", closeErr).WithCause(closeErr))
		}
		digest, _, err := hashFile(path)
		if err != nil {
			return fail(err)
		}
		frameIndex := int(int64(at) * int64(render.Spec.Rate.Num) / (1000 * int64(render.Spec.Rate.Den)))
		plan, err := compiled.Evaluate(domain.Frame(frameIndex))
		if err != nil {
			return fail(err)
		}
		frames = append(frames, eval.Frame{Index: frameIndex, TimeMS: at, Image: img, Plan: &plan})
		bounds := img.Bounds()
		samples = append(samples, domain.QASample{
			Frame: frameIndex, TimeMS: at, Scene: sceneAtTime(storyboard.Graph, at),
			SHA256: digest, Width: bounds.Dx(), Height: bounds.Dy(),
		})
	}
	report.Samples = samples

	columns := len(frames)
	if columns > 4 {
		columns = 4
	}
	thumbWidth := width
	if thumbWidth > 320 {
		thumbWidth = 320
	}
	sheet, err := eval.ContactSheet(frames, columns, thumbWidth)
	if err != nil {
		return fail(domain.E(domain.CodeInternal, "build contact sheet: %v", err).WithCause(err))
	}
	var sheetBytes bytes.Buffer
	if err := png.Encode(&sheetBytes, sheet); err != nil {
		return fail(domain.E(domain.CodeInternal, "encode contact sheet: %v", err).WithCause(err))
	}
	sheetRef, err := s.blobs.Put(ctx, bytes.NewReader(sheetBytes.Bytes()))
	if err != nil {
		return fail(err)
	}
	sheetBounds := sheet.Bounds()
	report.ContactSheet = &domain.QAContactSheet{
		SHA256: sheetRef.Hex(), Bytes: sheetRef.Size, Width: sheetBounds.Dx(),
		Height: sheetBounds.Dy(), Columns: columns, Frames: len(frames),
	}

	result := eval.Run(eval.Input{
		Graph: storyboard.Graph, Spec: render.Spec, Output: *render.Output,
		Manifest: *render.Manifest, Media: mediaInfo, Frames: frames,
		Thresholds: thresholds, HashVerified: hashVerified,
	})
	report.Checks = result.Checks
	report.Findings = result.Findings
	report.Status = eval.Status(result.Findings, thresholds)
	if report.Status == domain.QAPassed {
		if refinement, err := latestRefinementForStoryboard(ctx, db, project.ID, storyboard.ID); err == nil && refinement != nil {
			report.Status = domain.QARevalidated
			report.RefinedFrom = refinement.Patch.ID
		}
	}
	report.UpdatedAt = domain.Millis(s.clock.Now().UnixMilli())
	if err := db.QA().FinalizeReport(ctx, report); err != nil {
		return domain.QAReport{}, err
	}
	return report, nil
}

func (s *Service) qaRender(ctx context.Context, db *sqlstore.DB, projectID domain.ProjectID, id string) (domain.Render, error) {
	if strings.TrimSpace(id) != "" {
		parsed, err := domain.ParseRenderID(id)
		if err != nil {
			return domain.Render{}, err
		}
		render, err := db.Renders().Get(ctx, parsed)
		if err != nil {
			return domain.Render{}, err
		}
		if render.ProjectID != projectID {
			return domain.Render{}, domain.E(domain.CodeNotFound, "render %s does not belong to this project", id)
		}
		if render.State != domain.RenderSucceeded {
			return domain.Render{}, domain.E(domain.CodeConflict, "render %s is %s", id, render.State)
		}
		return render, nil
	}
	renders, err := db.Renders().List(ctx, projectID, 100)
	if err != nil {
		return domain.Render{}, err
	}
	for _, render := range renders {
		if render.State == domain.RenderSucceeded && render.Output != nil && render.Manifest != nil {
			return render, nil
		}
	}
	return domain.Render{}, domain.E(domain.CodeNotFound, "project has no successful render").
		WithHint("run newton render first")
}

func (s *Service) qaThresholds(opts QARunOptions) (domain.QAThresholds, domain.QAProfile, error) {
	if opts.Thresholds != nil {
		thresholds := *opts.Thresholds
		if err := thresholds.Validate(); err != nil {
			return domain.QAThresholds{}, "", err
		}
		profile := opts.Profile
		if profile == "" {
			profile = s.cfg.Config.QA.Profile
		}
		if profile == "" {
			profile = domain.QAStandard
		}
		if !profile.Valid() {
			return domain.QAThresholds{}, "", domain.E(domain.CodeValidation, "unknown qa profile %q", profile)
		}
		return thresholds, profile, nil
	}
	if opts.Profile != "" {
		if !opts.Profile.Valid() {
			return domain.QAThresholds{}, "", domain.E(domain.CodeValidation, "unknown qa profile %q", opts.Profile)
		}
		thresholds := domain.DefaultQAThresholds(opts.Profile)
		return thresholds, opts.Profile, nil
	}
	thresholds, err := s.cfg.Config.QA.Thresholds()
	if err != nil {
		return domain.QAThresholds{}, "", err
	}
	profile := s.cfg.Config.QA.Profile
	if profile == "" {
		profile = domain.QAStandard
	}
	return thresholds, profile, nil
}

func qaSampleTimes(graph domain.SceneGraph, spec domain.RenderSpec, requested int) []domain.Millis {
	total := spec.TotalFrames()
	if total <= 0 {
		return []domain.Millis{0}
	}
	if requested <= 0 {
		requested = total / 8
		if requested < 12 {
			requested = 12
		}
		if requested > 24 {
			requested = 24
		}
	}
	if requested < 4 {
		requested = 4
	}
	if requested > 48 {
		requested = 48
	}
	seen := map[domain.Millis]bool{}
	var times []domain.Millis
	add := func(ms domain.Millis) {
		if ms < 0 {
			ms = 0
		}
		if ms > spec.DurationMS {
			ms = spec.DurationMS
		}
		if seen[ms] {
			return
		}
		seen[ms] = true
		times = append(times, ms)
	}
	for i := 0; i < requested; i++ {
		frame := 0
		if requested > 1 {
			frame = i * (total - 1) / (requested - 1)
		}
		add(frameTime(spec.Rate, frame))
	}
	start := domain.Millis(0)
	for _, scene := range graph.Scenes {
		add(start)
		add(start + domain.Millis(scene.DurationMS/2))
		start += domain.Millis(scene.DurationMS)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	if len(times) > 48 {
		stride := float64(len(times)) / 48
		capped := make([]domain.Millis, 0, 48)
		for i := 0; i < 48; i++ {
			capped = append(capped, times[int(float64(i)*stride)])
		}
		times = capped
	}
	return times
}

func frameTime(rate domain.Rate, frame int) domain.Millis {
	if rate.Num <= 0 || rate.Den <= 0 {
		return 0
	}
	return domain.Millis(int64(frame) * 1000 * int64(rate.Den) / int64(rate.Num))
}

func sceneAtTime(graph domain.SceneGraph, at domain.Millis) string {
	start := domain.Millis(0)
	for _, scene := range graph.Scenes {
		if at < start+domain.Millis(scene.DurationMS) {
			return scene.ID
		}
		start += domain.Millis(scene.DurationMS)
	}
	if len(graph.Scenes) > 0 {
		return graph.Scenes[len(graph.Scenes)-1].ID
	}
	return ""
}

func latestRefinementForStoryboard(ctx context.Context, db *sqlstore.DB, projectID domain.ProjectID, storyboardID domain.StoryboardID) (*domain.AppliedRefinement, error) {
	refinements, err := db.QA().ListRefinements(ctx, projectID, 100)
	if err != nil {
		return nil, err
	}
	for i := range refinements {
		if refinements[i].Storyboard.ID == storyboardID {
			return &refinements[i], nil
		}
	}
	return nil, nil
}

// ShowQA returns one report, or the newest report when id is empty, and marks
// it stale when a newer render or storyboard revision exists.
func (s *Service) ShowQA(ctx context.Context, projectRef, id string) (QAShowResult, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return QAShowResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return QAShowResult{}, err
	}
	var report domain.QAReport
	if strings.TrimSpace(id) == "" {
		report, err = db.QA().LatestReport(ctx, project.ID, "")
	} else {
		reportID, parseErr := domain.ParseQAReportID(id)
		if parseErr != nil {
			return QAShowResult{}, parseErr
		}
		report, err = db.QA().GetReport(ctx, reportID)
		if err == nil && report.ProjectID != project.ID {
			return QAShowResult{}, domain.E(domain.CodeNotFound, "qa report %s does not belong to this project", id)
		}
	}
	if err != nil {
		return QAShowResult{}, err
	}
	out := QAShowResult{Report: report}
	latest, err := db.Renders().Latest(ctx, project.ID)
	if err == nil && latest.ID != report.RenderID {
		out.Stale = true
		out.Reason = fmt.Sprintf("a newer render %s exists", latest.ID)
	}
	current, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err == nil && current.ID != report.StoryboardID {
		out.Stale = true
		if out.Reason != "" {
			out.Reason += "; "
		}
		out.Reason += fmt.Sprintf("storyboard revision %d is newer", current.Revision)
	}
	return out, nil
}

// QAHistory returns a project's reports newest first.
func (s *Service) QAHistory(ctx context.Context, projectRef string, limit int) ([]domain.QAReport, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.QA().ListReports(ctx, project.ID, limit)
}

// Refine applies one typed patch, preserves the prior revision, and either
// auto-approves wire-identical structure or leaves the revision for a human.
func (s *Service) Refine(ctx context.Context, projectRef string, opts RefineOptions) (RefineResult, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return RefineResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return RefineResult{}, err
	}
	reportID, err := domain.ParseQAReportID(opts.QAReportID)
	if err != nil {
		return RefineResult{}, err
	}
	report, err := db.QA().GetReport(ctx, reportID)
	if err != nil {
		return RefineResult{}, err
	}
	if report.ProjectID != project.ID {
		return RefineResult{}, domain.E(domain.CodeNotFound, "qa report %s does not belong to this project", reportID)
	}
	if report.Status != domain.QAFailed && report.Status != domain.QAPassed && report.Status != domain.QARevalidated {
		return RefineResult{}, domain.E(domain.CodeConflict, "qa report %s is %s", reportID, report.Status)
	}
	base, err := db.Storyboards().GetStoryboard(ctx, report.StoryboardID)
	if err != nil {
		return RefineResult{}, err
	}
	latestStoryboard, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err != nil {
		return RefineResult{}, err
	}
	if latestStoryboard.ID != base.ID {
		return RefineResult{}, domain.E(domain.CodeConflict,
			"qa report targets revision %d but revision %d is current", base.Revision, latestStoryboard.Revision).
			WithHint("re-run qa on the current render")
	}
	if base.ContentHash != report.StoryboardHash {
		return RefineResult{}, domain.E(domain.CodeConflict, "qa report storyboard hash is stale")
	}
	var patch domain.RefinementPatch
	if err := json.Unmarshal(opts.Patch, &patch); err != nil {
		return RefineResult{}, domain.E(domain.CodeValidation, "parse refinement patch: %v", err).
			WithHint("expected a typed JSON object with operations")
	}
	if patch.SchemaVersion == 0 {
		patch.SchemaVersion = domain.RefinementPatchSchemaVersion
	}
	patch.ID = domain.NewRefinementID()
	patch.QAReportID = report.ID
	patch.ProjectID = project.ID
	patch.BaseStoryboardID = base.ID
	patch.BaseHash = base.ContentHash
	patch.CreatedAt = domain.Millis(s.clock.Now().UnixMilli())
	if strings.TrimSpace(opts.Rationale) != "" {
		patch.Rationale = opts.Rationale
	}
	if err := patch.Validate(); err != nil {
		return RefineResult{}, err
	}
	graph, affected, err := domain.ApplyRefinement(base.Graph, patch)
	if err != nil {
		return RefineResult{}, err
	}
	if err := s.validateRefinedGraph(ctx, db, project, graph); err != nil {
		return RefineResult{}, err
	}
	structural := patch.Structural()
	storyboard := domain.Storyboard{
		SchemaVersion: domain.StoryboardSchemaVersion,
		ProjectID:     project.ID,
		DirectionID:   base.DirectionID,
		BriefHash:     base.BriefHash,
		Graph:         graph,
		Status:        domain.StoryboardDraft,
		Generator:     "refinement:" + patch.ID.String(),
		CreatedAt:     domain.Millis(s.clock.Now().UnixMilli()),
		UpdatedAt:     domain.Millis(s.clock.Now().UnixMilli()),
	}
	actor := strings.TrimSpace(opts.Actor)
	if actor == "" {
		actor = "agent:qa-refinement"
	}
	applied := domain.AppliedRefinement{
		Patch: patch, AffectedScenes: affected, Structural: structural,
		AutoApproved: !structural,
	}
	err = db.WithTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		if err := db.Storyboards().SaveRevision(ctx, &storyboard); err != nil {
			return err
		}
		applied.Storyboard = storyboard
		if !structural {
			if err := db.Storyboards().RecordApproval(ctx, domain.Approval{
				StoryboardID: storyboard.ID, ContentHash: storyboard.ContentHash,
				Actor: actor, Decision: domain.ApprovalApproved,
				Notes:     "automatic approval: typed refinement preserves storyboard structure",
				CreatedAt: domain.Millis(s.clock.Now().UnixMilli()),
			}); err != nil {
				return err
			}
			storyboard.Status = domain.StoryboardApproved
			applied.Storyboard = storyboard
		}
		if err := db.QA().CreateRefinement(ctx, applied); err != nil {
			return err
		}
		_, err := db.QA().UpdateStatus(ctx, report.ID, domain.QARefined)
		return err
	})
	if err != nil {
		return RefineResult{}, err
	}
	result := RefineResult{Refinement: applied}
	if opts.Render {
		renderOpts := opts.RenderOptions
		renderOpts.StoryboardID = storyboard.ID.String()
		rendered, err := s.Render(ctx, project.ID.String(), renderOpts)
		if err != nil {
			return result, err
		}
		result.Render = &rendered
		qa, err := s.RunQA(ctx, project.ID.String(), QARunOptions{RenderID: rendered.Render.ID.String()})
		if err != nil {
			return result, err
		}
		result.QA = &qa
	}
	return result, nil
}

func (s *Service) validateRefinedGraph(ctx context.Context, db *sqlstore.DB, project domain.Project, graph domain.SceneGraph) error {
	briefResult, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		return err
	}
	recipes := map[string]domain.Recipe{}
	for _, scene := range graph.Scenes {
		for _, binding := range scene.Recipes {
			if _, ok := recipes[binding.RecipeID]; ok {
				continue
			}
			id, err := domain.ParseRecipeID(binding.RecipeID)
			if err != nil {
				return err
			}
			recipe, err := db.Recipes().Get(ctx, id, "")
			if err != nil {
				return err
			}
			recipes[binding.RecipeID] = recipe
		}
	}
	if findings := knowledge.ValidateSceneGraph(graph, project.Rate, domain.Millis(briefResult.Brief.DurationMS), recipes, nil); len(findings) > 0 {
		return domain.E(domain.CodeValidation, "refined storyboard is invalid: %s",
			strings.Join(knowledge.FindingsMessages(findings), "; "))
	}
	return nil
}

// RefinementHistory returns applied patch sets newest first.
func (s *Service) RefinementHistory(ctx context.Context, projectRef string, limit int) ([]domain.AppliedRefinement, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.QA().ListRefinements(ctx, project.ID, limit)
}

// ValidateProduction checks that the current render has a passing, non-stale
// report bound to the exact storyboard and output bytes. Every decision is
// persisted so a release gate can be audited later.
func (s *Service) ValidateProduction(ctx context.Context, projectRef, renderID string) (domain.ValidationResult, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.ValidationResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.ValidationResult{}, err
	}
	render, err := s.qaRender(ctx, db, project.ID, renderID)
	if err != nil {
		return domain.ValidationResult{}, err
	}
	result := domain.ValidationResult{
		SchemaVersion: domain.ValidationSchemaVersion,
		ID:            domain.NewValidationID(),
		ProjectID:     project.ID,
		RenderID:      render.ID,
		CreatedAt:     domain.Millis(s.clock.Now().UnixMilli()),
	}
	fail := func(format string, args ...any) (domain.ValidationResult, error) {
		result.Valid = false
		result.Reason = fmt.Sprintf(format, args...)
		if result.StoryboardHash == "" {
			result.StoryboardHash = render.ContentHash
		}
		if result.RenderHash == "" && render.Output != nil {
			result.RenderHash = render.Output.SHA256
		}
		if err := db.QA().RecordValidation(ctx, result); err != nil {
			return domain.ValidationResult{}, err
		}
		return result, domain.E(domain.CodeValidation, "production validation failed: %s", result.Reason)
	}
	if render.Output == nil || render.Manifest == nil {
		return fail("render has no output")
	}
	result.RenderHash = render.Output.SHA256
	result.StoryboardHash = render.ContentHash
	if latest, err := s.qaRender(ctx, db, project.ID, ""); err != nil || latest.ID != render.ID {
		return fail("render %s is not the latest successful render", render.ID)
	}
	report, err := db.QA().LatestReport(ctx, project.ID, render.ID)
	if err != nil {
		if domain.CodeOf(err) == domain.CodeNotFound {
			return fail("no qa report for render %s", render.ID)
		}
		return domain.ValidationResult{}, err
	}
	result.QAReportID = report.ID
	if report.Status != domain.QAPassed && report.Status != domain.QARevalidated {
		return fail("qa report %s is %s", report.ID, report.Status)
	}
	if report.StoryboardHash != render.ContentHash || report.StoryboardID != render.StoryboardID ||
		report.RenderHash != render.Output.SHA256 {
		return fail("qa report hashes do not match the render")
	}
	currentStoryboard, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err != nil {
		return domain.ValidationResult{}, err
	}
	if currentStoryboard.ID != render.StoryboardID {
		return fail("render targets revision %d but revision %d is current",
			currentStoryboard.Revision-1, currentStoryboard.Revision)
	}
	ref, err := domain.ParseBlobRef(render.Output.SHA256, render.Output.Bytes)
	if err != nil {
		return fail("render output reference is invalid")
	}
	actual, size, err := hashFile(s.blobs.Path(ref))
	if err != nil || actual != render.Output.SHA256 || size != render.Output.Bytes {
		return fail("render output bytes changed after qa")
	}
	result.Valid = true
	if err := db.QA().RecordValidation(ctx, result); err != nil {
		return domain.ValidationResult{}, err
	}
	return result, nil
}

// ExportQAContactSheet writes the stored contact sheet to path.
func (s *Service) ExportQAContactSheet(ctx context.Context, projectRef, reportID, path string, overwrite bool) error {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	id, err := domain.ParseQAReportID(reportID)
	if err != nil {
		return err
	}
	report, err := db.QA().GetReport(ctx, id)
	if err != nil {
		return err
	}
	if report.ProjectID != project.ID {
		return domain.E(domain.CodeNotFound, "qa report %s does not belong to this project", reportID)
	}
	if report.ContactSheet == nil {
		return domain.E(domain.CodeNotFound, "qa report %s has no contact sheet", reportID)
	}
	if _, err := os.Stat(path); err == nil && !overwrite {
		return domain.E(domain.CodeConflict, "%s already exists", path).WithHint("pass --force to overwrite")
	}
	ref, err := domain.ParseBlobRef(report.ContactSheet.SHA256, report.ContactSheet.Bytes)
	if err != nil {
		return err
	}
	in, err := s.blobs.Open(ctx, ref)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return domain.E(domain.CodeInternal, "create %s: %v", path, err).WithCause(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return domain.E(domain.CodeInternal, "write %s: %v", path, err).WithCause(err)
	}
	if err := out.Close(); err != nil {
		return domain.E(domain.CodeInternal, "close %s: %v", path, err).WithCause(err)
	}
	return nil
}
