package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/ports"
)

// makeReferenceClip builds a short deterministic multi-shot clip with audio so
// the Phase 6C integration test exercises the real FFmpeg ingest pipeline.
func makeReferenceClip(t *testing.T, path string, colors []string, frequency int) {
	t.Helper()
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	for _, color := range colors {
		args = append(args, "-f", "lavfi", "-i",
			fmt.Sprintf("color=c=%s:s=320x180:d=1:r=30", color))
	}
	args = append(args, "-f", "lavfi", "-i",
		fmt.Sprintf("sine=frequency=%d:duration=%d", frequency, len(colors)))
	var filter strings.Builder
	for i := range colors {
		fmt.Fprintf(&filter, "[%d:v]", i)
	}
	fmt.Fprintf(&filter, "concat=n=%d:v=1:a=0,format=yuv420p[v]", len(colors))
	args = append(args,
		"-filter_complex", filter.String(),
		"-map", "[v]", "-map", fmt.Sprintf("%d:a", len(colors)),
		"-shortest", path,
	)
	cmd := exec.Command("ffmpeg", args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate reference clip: %v\n%s", err, output)
	}
}

func TestPhase6CReferenceToExportWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("Phase 6C end-to-end test uses FFmpeg and rendering")
	}
	requireFFmpeg(t)
	ctx := context.Background()

	img := image.NewRGBA(image.Rect(0, 0, 32, 18))
	for y := 0; y < 18; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: 17, G: 24, B: 39, A: 255})
		}
	}
	var heroPNG bytes.Buffer
	if err := png.Encode(&heroPNG, img); err != nil {
		t.Fatalf("encode hero PNG: %v", err)
	}
	heroBytes := heroPNG.Bytes()
	runner := &fakeAgentRunner{infos: []ports.AgentInfo{fakeAgentInfo("builder")}}
	runner.run = func(_ context.Context, name string, task ports.AgentTask) (ports.AgentResult, error) {
		if err := os.WriteFile(filepath.Join(task.Workspace, "hero.png"), heroBytes, 0o644); err != nil {
			return ports.AgentResult{}, err
		}
		return ports.AgentResult{
			RunID: domain.NewAgentRunID().String(), Agent: name, Kind: "command",
			Status: ports.AgentSucceeded, Workspace: task.Workspace, Permission: task.Permission,
		}, nil
	}
	configure := func(cfg *config.Config) {
		cfg.Agents = map[string]config.AgentConfig{
			"builder": {Kind: "command", Executable: "fake", TaskTypes: []string{"asset.create"}},
		}
	}
	planner := &fakeCreativePlanner{name: "grounded-planner"}
	service, work := newOrchestrationService(t, configure, runner, nil)
	service.planner = planner
	project := mustProject(t, service, work)

	// 1-3. Ingest two real reference videos, analyse shots/audio and mine
	// observations, patterns and reusable recipes.
	clipA := filepath.Join(t.TempDir(), "reference-a.mp4")
	clipB := filepath.Join(t.TempDir(), "reference-b.mp4")
	makeReferenceClip(t, clipA, []string{"red", "blue", "green"}, 440)
	makeReferenceClip(t, clipB, []string{"yellow", "purple"}, 660)
	var refs []domain.Reference
	for _, clip := range []string{clipA, clipB} {
		imported, err := service.ImportReference(ctx, ImportRequest{
			Path: clip, ProjectRef: project.ID.String(),
			Rights: domain.Rights{License: "generated"}, NoSpeech: true,
		})
		if err != nil {
			t.Fatalf("ImportReference(%s): %v", clip, err)
		}
		if !imported.Created || imported.Segments < 2 {
			t.Fatalf("import %s = %+v, want a created multi-shot reference", clip, imported)
		}
		stages := map[string]string{}
		for _, stage := range imported.Stages {
			stages[stage.Stage] = stage.State
		}
		if stages[StageAudio] != "succeeded" {
			t.Fatalf("audio stage for %s = %q (stages %+v)", clip, stages[StageAudio], imported.Stages)
		}
		detail, err := service.GetReference(ctx, imported.Reference.ID.String())
		if err != nil {
			t.Fatalf("GetReference(%s): %v", clip, err)
		}
		if len(detail.Scenes) < 2 || len(detail.Keyframes) == 0 {
			t.Fatalf("reference %s analysis: scenes=%d keyframes=%d", clip, len(detail.Scenes), len(detail.Keyframes))
		}
		refs = append(refs, imported.Reference)
	}
	extracted, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{ReferenceID: refs[0].ID.String()})
	if err != nil {
		t.Fatalf("ExtractKnowledge(ref 0): %v", err)
	}
	if extracted.Patterns == 0 || extracted.Recipes == 0 {
		t.Fatalf("reference 0 extraction = %+v, want patterns and recipes", extracted)
	}
	if _, err := service.ExtractKnowledge(ctx, KnowledgeExtractionRequest{ReferenceID: refs[1].ID.String()}); err != nil {
		t.Fatalf("ExtractKnowledge(ref 1): %v", err)
	}
	patterns, err := service.ListPatterns(ctx, KnowledgeFilter{ProjectRef: project.ID.String()})
	if err != nil || len(patterns) == 0 {
		t.Fatalf("ListPatterns = %d, %v", len(patterns), err)
	}
	patternCitations := map[string]bool{}
	for _, pattern := range patterns {
		if pattern.Citation == "" || len(pattern.Evidence) == 0 {
			t.Fatalf("pattern lost provenance: %+v", pattern)
		}
		patternCitations[pattern.Citation] = true
	}
	recipes, err := service.ListRecipes(ctx, RecipeFilter{ProjectRef: project.ID.String()})
	if err != nil || len(recipes) == 0 {
		t.Fatalf("ListRecipes = %d, %v", len(recipes), err)
	}
	for _, recipe := range recipes {
		if len(recipe.Document.Provenance.Citations) == 0 || len(recipe.Document.Provenance.ReferenceIDs) == 0 {
			t.Fatalf("recipe lost provenance: %+v", recipe.Provenance)
		}
	}

	// 4-5. Submit a distinct brief and retrieve relevant reference evidence.
	brief := domain.CreativeBrief{
		SchemaVersion: domain.BriefSchemaVersion, Product: "Newton", Audience: "motion designers",
		Objective: "launch", KeyMessage: "reference-driven production", DurationMS: 3000,
		Format: domain.Aspect16x9, VisualPreferences: []string{"editorial"},
		Assets: []domain.BriefAsset{{ID: "hero", Kind: domain.AssetImage, Label: "Hero"}},
	}
	briefResult, err := service.SetBrief(ctx, project.ID.String(), brief)
	if err != nil {
		t.Fatalf("SetBrief: %v", err)
	}
	hits, err := service.SearchRecipes(ctx, RecipeSearchRequest{
		ProjectRef: project.ID.String(), Query: "camera hold movement", K: 5,
	})
	if err != nil || hits.Returned == 0 {
		t.Fatalf("SearchRecipes retrieval = %+v, %v", hits, err)
	}

	// 6. Direction must cite the retrieved Newton library IDs and carry
	// reference citations into persisted decisions.
	planner.propose = func(attempt int, req domain.DirectionRequest) (domain.DirectionProposal, error) {
		if len(req.Patterns) == 0 || len(req.Recipes) == 0 {
			return domain.DirectionProposal{}, fmt.Errorf("planner received no reference evidence: patterns=%d recipes=%d", len(req.Patterns), len(req.Recipes))
		}
		proposal := validDirectionProposal()
		proposal.Decisions[0].PatternIDs = []string{req.Patterns[0].ID}
		proposal.Decisions[0].RecipeIDs = []string{req.Recipes[0].ID}
		return proposal, nil
	}
	// 7. Typed storyboard uses the approved brief asset and the tailored title
	// that deliberately fails QA at 320x180 until the bounded refinement.
	planner.draft = func(_ int, req domain.StoryboardRequest) (domain.SceneGraph, error) {
		graph := validStoryboardGraph(3000, "Reference-grounded hero reveal")
		graph.Assets = []domain.Asset{{ID: "hero", Kind: domain.AssetImage, Label: "Hero"}}
		graph.Scenes[0].Layers = append(graph.Scenes[0].Layers, domain.Layer{
			ID: "hero", Kind: domain.LayerImage, AssetID: "hero",
			Box: domain.Box{X: 0.58, Y: 0.1, W: 0.32, H: 0.32}, Z: 1, Opacity: 1,
		})
		return graph, nil
	}

	// 7-8. First workflow produces direction/storyboard and stops at approval.
	first, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{Render: true})
	if err != nil || first.Status != "awaiting_storyboard_approval" {
		t.Fatalf("first workflow = %+v, %v", first, err)
	}
	if first.Render != nil || first.Direction == nil || first.Storyboard == nil {
		t.Fatalf("workflow produced before approval: %+v", first)
	}
	direction := *first.Direction
	if direction.BriefHash != briefResult.BriefHash {
		t.Fatalf("direction brief hash = %s, want %s", direction.BriefHash, briefResult.BriefHash)
	}
	grounded := false
	for _, decision := range direction.Decisions {
		for _, evidence := range decision.Evidence {
			if evidence.Kind == "pattern" && evidence.Citation != "" && patternCitations[evidence.Citation] {
				grounded = true
			}
			if evidence.Kind == "recipe" && evidence.Citation != "" {
				grounded = true
			}
		}
	}
	if !grounded {
		t.Fatalf("direction decisions lost reference evidence: %+v", direction.Decisions)
	}
	storyboard := *first.Storyboard
	if storyboard.DirectionID != direction.ID || storyboard.BriefHash != briefResult.BriefHash {
		t.Fatalf("storyboard provenance = direction:%s brief:%s", storyboard.DirectionID, storyboard.BriefHash)
	}
	if _, err := service.ApproveStoryboard(ctx, ApprovalRequest{
		ProjectRef: project.ID.String(), StoryboardID: storyboard.ID.String(), Actor: "human:producer",
	}); err != nil {
		t.Fatalf("ApproveStoryboard: %v", err)
	}

	// 9-11. Delegate asset creation, stop for explicit acceptance, reject first,
	// then delegate and accept a second task.
	workspaceA := t.TempDir()
	delegateInput, _ := json.Marshal(domain.DelegationInput{
		Instructions: "Create the hero PNG asset for the approved storyboard.",
		AssetID:      "hero", AssetKind: domain.AssetImage, ExpectedFiles: []string{"hero.png"},
	})
	second, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, Delegate: &WorkflowDelegate{
			Type: domain.TaskTypeAssetCreate, Input: delegateInput, Workspace: workspaceA,
		},
	})
	if err != nil || second.Status != "awaiting_task_approval" || second.Task == nil {
		t.Fatalf("delegation workflow = %+v, %v", second, err)
	}
	if second.Task.Validation == nil || !second.Task.Validation.Valid {
		t.Fatalf("delegated validation = %+v", second.Task.Validation)
	}
	if second.Render != nil || second.QA != nil {
		t.Fatalf("unaccepted delegated output entered production: %+v", second)
	}
	installedPath := filepath.Join(service.paths.Home, "assets", project.ID.String(), "hero.png")
	if _, err := os.Stat(installedPath); !os.IsNotExist(err) {
		t.Fatalf("pending asset was installed before acceptance: %v", err)
	}
	pending, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, Delegate: &WorkflowDelegate{ExistingTaskID: second.Task.ID.String()},
	})
	if err != nil || pending.Status != "awaiting_task_approval" || pending.Render != nil {
		t.Fatalf("pending workflow = %+v, %v", pending, err)
	}
	if _, err := service.RejectTask(ctx, TaskReviewOptions{
		TaskID: second.Task.ID.String(), Actor: "human:producer", Notes: "rejected fixture",
	}); err != nil {
		t.Fatalf("RejectTask: %v", err)
	}
	rejected, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, Delegate: &WorkflowDelegate{ExistingTaskID: second.Task.ID.String()},
	})
	if err != nil || rejected.Status != "task_rejected" || rejected.Render != nil {
		t.Fatalf("rejected workflow = %+v, %v", rejected, err)
	}
	if _, err := os.Stat(installedPath); !os.IsNotExist(err) {
		t.Fatalf("rejected asset was installed: %v", err)
	}

	workspaceB := t.TempDir()
	third, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, Delegate: &WorkflowDelegate{
			Type: domain.TaskTypeAssetCreate, Input: delegateInput, Workspace: workspaceB,
		},
	})
	if err != nil || third.Status != "awaiting_task_approval" || third.Task == nil {
		t.Fatalf("second delegation = %+v, %v", third, err)
	}
	acceptedTask, err := service.AcceptTask(ctx, TaskReviewOptions{
		TaskID: third.Task.ID.String(), Actor: "human:producer",
	})
	if err != nil || acceptedTask.Status != domain.TaskAccepted {
		t.Fatalf("AcceptTask = %+v, %v", acceptedTask, err)
	}
	installed, err := os.ReadFile(installedPath)
	if err != nil || !bytes.Equal(installed, heroBytes) {
		t.Fatalf("installed asset digest mismatch: %v", err)
	}

	// Accepted artifacts cannot be modified unnoticed: a tampered installed
	// asset fails closed before any render row is created.
	if err := os.WriteFile(installedPath, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("tamper asset: %v", err)
	}
	tampered, tamperErr := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, RenderOptions: RenderOptions{Width: 320, Height: 180},
		Delegate: &WorkflowDelegate{ExistingTaskID: acceptedTask.ID.String()},
	})
	if tamperErr == nil || tampered.Render != nil || !strings.Contains(tamperErr.Error(), "modified after acceptance") {
		t.Fatalf("tampered asset workflow = %+v, err=%v", tampered, tamperErr)
	}
	if err := os.WriteFile(installedPath, heroBytes, 0o644); err != nil {
		t.Fatalf("restore asset: %v", err)
	}

	// 12-15. Render, fail QA, apply a bounded non-structural refinement,
	// revalidate and export the final video.
	size := 48.0
	refinePatch, err := json.Marshal(map[string]any{
		"schema_version": domain.RefinementPatchSchemaVersion,
		"rationale":      "shrink the title to its measured box",
		"operations": []map[string]any{{
			"op": "set_text_style", "scene_id": "scene_one", "layer_id": "title",
			"text": map[string]any{"size": size},
		}},
	})
	if err != nil {
		t.Fatalf("marshal refinement patch: %v", err)
	}
	exportedPath := filepath.Join(t.TempDir(), "reference-to-export.mp4")
	final, err := service.RunProductionWorkflow(ctx, project.ID.String(), WorkflowOptions{
		Render: true, RenderOptions: RenderOptions{Width: 320, Height: 180},
		QA:          QARunOptions{Samples: 4},
		Delegate:    &WorkflowDelegate{ExistingTaskID: acceptedTask.ID.String()},
		RefinePatch: refinePatch, RefineRationale: "shrink the title to its measured box",
		ExportPath: exportedPath,
	})
	if err != nil {
		t.Fatalf("final workflow: %v", err)
	}
	if final.Status != "completed" || final.Render == nil || final.QA == nil || final.Validation == nil {
		t.Fatalf("final workflow = %+v", final)
	}
	if final.QA.Status != domain.QARevalidated {
		t.Fatalf("final QA status = %s, want revalidated after refinement (%+v)", final.QA.Status, final.QA)
	}
	if !final.Validation.Valid || final.ExportPath != exportedPath {
		t.Fatalf("final validation/export = %+v / %q", final.Validation, final.ExportPath)
	}
	db, err := service.DB(ctx)
	if err != nil {
		t.Fatalf("DB: %v", err)
	}
	latestStoryboard, err := db.Storyboards().LatestStoryboard(ctx, project.ID)
	if err != nil {
		t.Fatalf("LatestStoryboard: %v", err)
	}
	if latestStoryboard.Revision != 2 || latestStoryboard.DirectionID != direction.ID || latestStoryboard.BriefHash != briefResult.BriefHash {
		t.Fatalf("final storyboard = %+v", latestStoryboard)
	}
	render := final.Render.Render
	manifest := final.Render.Manifest
	if render.StoryboardID != latestStoryboard.ID || render.ContentHash != latestStoryboard.ContentHash {
		t.Fatalf("render storyboard binding = %s/%s, want %s/%s", render.StoryboardID, render.ContentHash, latestStoryboard.ID, latestStoryboard.ContentHash)
	}
	if manifest == nil || manifest.Storyboard.ID != latestStoryboard.ID ||
		manifest.Storyboard.ContentHash != latestStoryboard.ContentHash ||
		manifest.Storyboard.BriefHash != briefResult.BriefHash ||
		manifest.Storyboard.DirectionID != direction.ID {
		t.Fatalf("manifest provenance = %+v", manifest)
	}
	if final.QA.StoryboardID != latestStoryboard.ID || final.QA.StoryboardHash != latestStoryboard.ContentHash ||
		final.QA.RenderHash != render.Output.SHA256 || final.Validation.RenderHash != render.Output.SHA256 ||
		final.Validation.StoryboardHash != latestStoryboard.ContentHash || final.Validation.QAReportID != final.QA.ID {
		t.Fatalf("validation/QA provenance mismatch: qa=%+v validation=%+v output=%+v", final.QA, final.Validation, render.Output)
	}
	artifacts, err := db.Orchestration().ListArtifacts(ctx, project.ID)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	var heroArtifact *domain.TaskArtifact
	for i := range artifacts {
		if artifacts[i].AssetID == "hero" {
			heroArtifact = &artifacts[i]
			break
		}
	}
	if heroArtifact == nil || heroArtifact.TaskID != acceptedTask.ID || heroArtifact.InstalledPath != installedPath {
		t.Fatalf("accepted hero artifact = %+v", heroArtifact)
	}
	manifestHero := false
	for _, asset := range manifest.Assets {
		if asset.ID == "hero" {
			if asset.TaskID != acceptedTask.ID || asset.SHA256 != heroArtifact.SHA256 {
				t.Fatalf("manifest hero provenance = %+v, artifact=%+v", asset, heroArtifact)
			}
			manifestHero = true
		}
	}
	if !manifestHero {
		t.Fatalf("manifest assets missing hero: %+v", manifest.Assets)
	}
	exportDigest, exportSize, err := hashFile(exportedPath)
	if err != nil || exportDigest != render.Output.SHA256 || exportSize != render.Output.Bytes {
		t.Fatalf("exported file digest = %s/%d, render output = %s/%d, err=%v",
			exportDigest, exportSize, render.Output.SHA256, render.Output.Bytes, err)
	}
	allStages := map[string]string{}
	for _, stage := range final.Stages {
		allStages[stage.Name] = stage.Status
	}
	if allStages["delegate"] != "accepted" || allStages["refinement"] == "" || allStages["export"] != "exported" {
		t.Fatalf("final workflow stages = %+v", final.Stages)
	}
}
