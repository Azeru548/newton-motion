package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"newton/internal/compose"
	"newton/internal/domain"
	"newton/internal/knowledge"
	"newton/internal/media/ffmpeg"
	"newton/internal/ports"
	"newton/internal/raster"
	"newton/internal/render"
	sqlstore "newton/internal/store/sqlite"
)

// RenderOptions are the user's per-run overrides. Empty fields fall back to
// config, project and brief; nothing is accepted as a raw FFmpeg argument.
type RenderOptions struct {
	StoryboardID string
	Mode         domain.RenderMode
	Codec        string
	Format       string
	Preset       string
	Width        int
	Height       int
	CRF          int
	BitrateKbps  int
	// Assets overrides the conventional asset lookup by id.
	Assets map[string]string
	// NoAudio drops every declared audio input.
	NoAudio bool
	// Raster overrides the configured backend for this run (canvas or chrome).
	Raster string
}

// RenderResult is what the CLI prints and what the repository stored.
type RenderResult struct {
	Render   domain.Render          `json:"render"`
	Manifest *domain.RenderManifest `json:"manifest,omitempty"`
}

// Render compiles an approved SceneGraph, renders it and stores the container.
// Every rejection happens before a render row is created.
func (s *Service) Render(ctx context.Context, projectRef string, opts RenderOptions) (RenderResult, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return RenderResult{}, err
	}
	storyboard, err := s.PrepareProduction(ctx, project.ID.String(), opts.StoryboardID)
	if err != nil {
		return RenderResult{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return RenderResult{}, err
	}
	briefResult, err := s.GetBrief(ctx, project.ID.String())
	if err != nil {
		return RenderResult{}, err
	}

	spec, err := s.buildRenderSpec(project, briefResult.Brief, storyboard.Graph, opts)
	if err != nil {
		return RenderResult{}, err
	}
	assets, inputs, audio, err := s.resolveRenderAssets(ctx, project, briefResult.Brief, storyboard.Graph, opts)
	if err != nil {
		return RenderResult{}, err
	}
	motions, err := recipeMotions(ctx, db, project.ID, storyboard.Graph)
	if err != nil {
		return RenderResult{}, err
	}
	compiled, err := compose.Compile(storyboard.Graph, project.Tokens, project.Rate, spec, motions)
	if err != nil {
		return RenderResult{}, err
	}
	if err := compiled.Validate(); err != nil {
		return RenderResult{}, err
	}

	renderer, err := s.rendererFor(opts.Raster)
	if err != nil {
		return RenderResult{}, err
	}
	runner, err := ffmpeg.New("")
	if err != nil {
		return RenderResult{}, err
	}
	encoder := ffmpeg.NewEncoder(runner)

	id := domain.NewRenderID()
	row := domain.Render{
		ID: id, ProjectID: project.ID, StoryboardID: storyboard.ID,
		ContentHash: storyboard.ContentHash, State: domain.RenderQueued,
		Spec: spec, CreatedAt: domain.Millis(s.clock.Now().UnixMilli()),
	}
	if err := db.Renders().Create(ctx, row); err != nil {
		return RenderResult{}, err
	}
	if err := db.Renders().SetState(ctx, id, domain.RenderRunning, ""); err != nil {
		return RenderResult{}, err
	}

	tools := domain.RenderTools{
		FFmpeg: runner.Version(ctx),
		Raster: renderer.Name(),
	}
	if strings.HasPrefix(renderer.Name(), raster.ChromeVersionPrefix) {
		tools.Chrome = renderer.Name()
	}
	executor := &render.Executor{Renderer: renderer, Encoder: encoder, Blobs: s.blobs, Clock: s.clock}
	result, err := executor.Render(ctx, render.Request{
		RenderID: id, ProjectID: project.ID, Storyboard: storyboard, Spec: spec,
		Compiled: compiled, Assets: assets, Inputs: inputs, Audio: audio, Tools: tools,
	})
	if err != nil {
		state := domain.RenderFailed
		if ctx.Err() != nil {
			state = domain.RenderCanceled
		}
		// A canceled context must still leave a terminal row; otherwise an
		// interrupted run looks permanently active.
		_ = db.Renders().SetState(context.WithoutCancel(ctx), id, state, render.ErrorSummary(err))
		return RenderResult{}, err
	}
	if err := db.Renders().Finish(ctx, id, result.Manifest, result.Output); err != nil {
		return RenderResult{}, err
	}
	stored, err := db.Renders().Get(ctx, id)
	if err != nil {
		return RenderResult{}, err
	}
	return RenderResult{Render: stored, Manifest: &result.Manifest}, nil
}

func (s *Service) buildRenderSpec(project domain.Project, brief domain.CreativeBrief,
	graph domain.SceneGraph, opts RenderOptions) (domain.RenderSpec, error) {
	mode := opts.Mode
	if mode == "" {
		mode = domain.RenderFinal
	}
	width, height := opts.Width, opts.Height
	if width == 0 || height == 0 {
		width, height = brief.Format.Dimensions()
	}
	if mode == domain.RenderProxy {
		width = (width / 2) &^ 1
		height = (height / 2) &^ 1
	}
	codec := strings.TrimSpace(opts.Codec)
	format := strings.TrimSpace(opts.Format)
	cfg := s.cfg.Config.Render
	if codec == "" {
		codec = cfg.Codec
	}
	if format == "" {
		format = cfg.Format
	}
	// A codec override without a container picks its default container; a
	// container override without a codec keeps the configured codec only when
	// the pair is legal, which Validate then checks.
	if opts.Codec != "" && opts.Format == "" {
		if codec == "vp9" {
			format = "webm"
		} else {
			format = "mp4"
		}
	}
	crf := opts.CRF
	if crf == 0 {
		crf = cfg.CRF
	}
	preset := strings.TrimSpace(opts.Preset)
	if preset == "" {
		preset = cfg.Preset
	}
	bitrate := opts.BitrateKbps
	if bitrate == 0 {
		bitrate = cfg.BitrateKbps
	}
	var audioIDs []string
	if !opts.NoAudio {
		seen := map[string]bool{}
		for _, asset := range brief.Assets {
			if asset.Kind == domain.AssetAudio && !seen[asset.ID] {
				seen[asset.ID] = true
				audioIDs = append(audioIDs, asset.ID)
			}
		}
		for _, asset := range graph.Assets {
			if asset.Kind == domain.AssetAudio && !seen[asset.ID] {
				seen[asset.ID] = true
				audioIDs = append(audioIDs, asset.ID)
			}
		}
	}
	spec := domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion,
		Mode:          mode, Width: width, Height: height, Rate: project.Rate,
		DurationMS: graph.TotalDuration(), Codec: codec, CRF: crf,
		Preset: preset, BitrateKbps: bitrate, Format: format, AudioAssets: audioIDs,
	}
	if err := spec.Validate(); err != nil {
		return domain.RenderSpec{}, err
	}
	return spec, nil
}

// recipeMotions resolves every scene's recipe bindings into concrete motion
// specs. A binding is refused when its recipe is not usable; a missing recipe
// must not silently render a different animation.
func recipeMotions(ctx context.Context, db *sqlstore.DB, projectID domain.ProjectID,
	graph domain.SceneGraph) (map[string][]domain.MotionSpec, error) {
	out := map[string][]domain.MotionSpec{}
	repo := db.Recipes()
	for _, scene := range graph.Scenes {
		for _, binding := range scene.Recipes {
			id, err := domain.ParseRecipeID(binding.RecipeID)
			if err != nil {
				return nil, domain.E(domain.CodeValidation, "scene %s recipe %q: %v",
					scene.ID, binding.RecipeID, err)
			}
			recipe, err := repo.Get(ctx, id, "")
			if err != nil {
				return nil, err
			}
			if recipe.ProjectID != "" && recipe.ProjectID != projectID {
				return nil, domain.E(domain.CodeValidation,
					"scene %s binds recipe %s from another project", scene.ID, id)
			}
			if recipe.Status != domain.RecipePromoted && recipe.Status != domain.RecipeValidated {
				return nil, domain.E(domain.CodeValidation,
					"scene %s binds recipe %s in status %s", scene.ID, id, recipe.Status).
					WithHint("promote the recipe before rendering")
			}
			slots := map[string]any{}
			for key, value := range binding.Slots {
				slots[key] = value
			}
			slots["duration"] = binding.DurationMS
			resolved, err := knowledge.Resolve(recipe.Document, slots)
			if err != nil {
				return nil, domain.E(domain.CodeValidation,
					"scene %s recipe %s: %v", scene.ID, id, err)
			}
			layerIDs := map[string]bool{}
			for _, layer := range scene.Layers {
				layerIDs[layer.ID] = true
			}
			for _, step := range resolved.Steps {
				target := binding.TargetLayerID
				if step.Target != "" && step.Target != "$target" && layerIDs[step.Target] {
					target = step.Target
				}
				out[scene.ID] = append(out[scene.ID], domain.MotionSpec{
					Primitive: step.Primitive, TargetLayerID: target, Params: step.Params,
					StartMS: step.StartMS, EndMS: step.EndMS, Easing: step.Easing,
				})
			}
		}
	}
	return out, nil
}

func (s *Service) rendererFor(override string) (ports.Renderer, error) {
	backend := override
	if backend == "" {
		backend = string(s.cfg.Config.Render.Raster)
	}
	switch backend {
	case "canvas", "":
		return raster.NewCanvas()
	case "chrome":
		return raster.NewChrome(s.cfg.Config.Render.ChromePath)
	default:
		return nil, domain.E(domain.CodeValidation, "unknown render raster %q", backend).
			WithHint("use canvas or chrome")
	}
}

// resolveRenderAssets reads every image/logo a scene references and every audio
// input, and records digests for the manifest. The lookup is deterministic:
// an explicit override, then <project>/assets/<id>.<ext>, then
// <home>/assets/<projectID>/<id>.<ext>.
func (s *Service) resolveRenderAssets(ctx context.Context, project domain.Project,
	brief domain.CreativeBrief, graph domain.SceneGraph, opts RenderOptions) (map[string][]byte, []domain.RenderAsset, []ports.AudioInput, error) {
	db, err := s.DB(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	artifacts, err := db.Orchestration().ListArtifacts(ctx, project.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	acceptedAssets := map[string]domain.TaskArtifact{}
	for _, artifact := range artifacts {
		if artifact.AssetID == "" || artifact.InstalledPath == "" {
			continue
		}
		if _, seen := acceptedAssets[artifact.AssetID]; !seen {
			acceptedAssets[artifact.AssetID] = artifact
		}
	}
	declared := map[string]domain.AssetKind{}
	for _, asset := range brief.Assets {
		declared[asset.ID] = asset.Kind
	}
	for _, asset := range graph.Assets {
		declared[asset.ID] = asset.Kind
	}
	needed := map[string]domain.AssetKind{}
	for _, scene := range graph.Scenes {
		for _, layer := range scene.Layers {
			if layer.Kind == domain.LayerImage && strings.TrimSpace(layer.AssetID) != "" {
				needed[layer.AssetID] = domain.AssetImage
			}
		}
	}
	ids := make([]string, 0, len(needed)+len(graph.Assets))
	for id := range needed {
		ids = append(ids, id)
	}
	for _, asset := range brief.Assets {
		if asset.Kind == domain.AssetAudio {
			ids = append(ids, asset.ID)
		}
	}
	for _, asset := range graph.Assets {
		if asset.Kind == domain.AssetAudio {
			ids = append(ids, asset.ID)
		}
	}
	sort.Strings(ids)

	assets := map[string][]byte{}
	var inputs []domain.RenderAsset
	var audio []ports.AudioInput
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		kind := declared[id]
		if kind == "" {
			kind = needed[id]
		}
		path, err := s.assetPath(project, id, opts.Assets)
		if err != nil {
			return nil, nil, nil, err
		}
		artifact, hasArtifact := acceptedAssets[id]
		if hasArtifact {
			if !sameFilePath(path, artifact.InstalledPath) {
				return nil, nil, nil, domain.E(domain.CodeValidation,
					"asset %q: accepted artifact from task %s must be rendered from %s, not %s",
					id, artifact.TaskID, artifact.InstalledPath, path).
					WithHint("remove the conflicting asset or use a different asset id")
			}
		}
		verifyAccepted := func(digest string, size int64) error {
			if !hasArtifact {
				return nil
			}
			if digest != artifact.SHA256 || size != artifact.Bytes {
				return domain.E(domain.CodeValidation,
					"asset %q: accepted artifact from task %s was modified after acceptance", id, artifact.TaskID).
					WithHint("re-run and accept the task to restore the validated bytes")
			}
			return nil
		}
		if kind == domain.AssetAudio {
			digest, size, err := hashFile(path)
			if err != nil {
				return nil, nil, nil, err
			}
			if err := verifyAccepted(digest, size); err != nil {
				return nil, nil, nil, err
			}
			inputs = append(inputs, domain.RenderAsset{ID: id, Kind: kind, SHA256: digest, Bytes: size, TaskID: artifact.TaskID})
			audio = append(audio, ports.AudioInput{AssetID: id, Path: path})
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, nil, domain.E(domain.CodeValidation, "asset %q: cannot read %s", id, path).WithCause(err)
		}
		if len(raw) > 64<<20 {
			return nil, nil, nil, domain.E(domain.CodeValidation, "asset %q exceeds 64 MiB", id)
		}
		sum := sha256.Sum256(raw)
		digest := hex.EncodeToString(sum[:])
		if err := verifyAccepted(digest, int64(len(raw))); err != nil {
			return nil, nil, nil, err
		}
		inputs = append(inputs, domain.RenderAsset{
			ID: id, Kind: kind, SHA256: digest, Bytes: int64(len(raw)), TaskID: artifact.TaskID,
		})
		assets[id] = raw
	}
	return assets, inputs, audio, nil
}

func (s *Service) assetPath(project domain.Project, id string, overrides map[string]string) (string, error) {
	if path := strings.TrimSpace(overrides[id]); path != "" {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return "", domain.E(domain.CodeValidation, "asset %q: %s is not a readable file", id, path)
		}
		return path, nil
	}
	var roots []string
	if root := s.cfg.ProjectRoot; root != "" {
		roots = append(roots, filepath.Join(root, "assets"))
	}
	roots = append(roots, filepath.Join(s.paths.Home, "assets", project.ID.String()))
	for _, root := range roots {
		pattern := filepath.Join(root, id+".*")
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return "", domain.E(domain.CodeValidation, "asset %q: bad lookup %s", id, pattern).WithCause(err)
		}
		sort.Strings(matches)
		if len(matches) > 0 {
			return matches[0], nil
		}
	}
	return "", domain.E(domain.CodeValidation, "asset %q was not found", id).
		WithHint("place it at <project>/assets/%s.<ext>, in %s, or pass --asset id=path",
			id, filepath.Join(s.paths.Home, "assets", project.ID.String()))
}

func sameFilePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, errA := filepath.EvalSymlinks(a)
	if errA != nil {
		ra = a
	}
	rb, errB := filepath.EvalSymlinks(b)
	if errB != nil {
		rb = b
	}
	ra, errA = filepath.Abs(ra)
	rb, errB = filepath.Abs(rb)
	if errA != nil || errB != nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return ra == rb
}

func hashFile(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, domain.E(domain.CodeValidation, "cannot open %s", path).WithCause(err)
	}
	defer file.Close()
	h := sha256.New()
	n, err := io.Copy(h, file)
	if err != nil {
		return "", 0, domain.E(domain.CodeInternal, "read %s", path).WithCause(err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Renders returns a project's production history.
func (s *Service) ProductionList(ctx context.Context, projectRef string, limit int) ([]domain.Render, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return nil, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return nil, err
	}
	return db.Renders().List(ctx, project.ID, limit)
}

// ProductionShow returns one render by id, or the project's latest when id is
// empty.
func (s *Service) ProductionShow(ctx context.Context, projectRef, id string) (domain.Render, error) {
	project, err := s.OpenProject(ctx, projectRef)
	if err != nil {
		return domain.Render{}, err
	}
	db, err := s.DB(ctx)
	if err != nil {
		return domain.Render{}, err
	}
	if strings.TrimSpace(id) != "" {
		renderID, err := domain.ParseRenderID(id)
		if err != nil {
			return domain.Render{}, err
		}
		row, err := db.Renders().Get(ctx, renderID)
		if err != nil {
			return domain.Render{}, err
		}
		if row.ProjectID != project.ID {
			return domain.Render{}, domain.E(domain.CodeNotFound,
				"render %s does not belong to project %s", renderID, project.ID)
		}
		return row, nil
	}
	return db.Renders().Latest(ctx, project.ID)
}

// ExportRender copies a stored output to path. It refuses to overwrite unless
// asked, and verifies the blob digest while copying.
func (s *Service) ExportRender(ctx context.Context, projectRef, id, path string, overwrite bool) (string, error) {
	row, err := s.ProductionShow(ctx, projectRef, id)
	if err != nil {
		return "", err
	}
	if row.Output == nil {
		return "", domain.E(domain.CodeValidation, "render %s has no output", row.ID)
	}
	if path == "" {
		path = row.ID.String() + "." + row.Output.Format
	}
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			return "", domain.E(domain.CodeConflict, "%s already exists", path).
				WithHint("pass --force to overwrite")
		}
	}
	ref, err := domain.ParseBlobRef(row.Output.SHA256, row.Output.Bytes)
	if err != nil {
		return "", err
	}
	reader, err := s.blobs.Open(ctx, ref)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", domain.E(domain.CodeInternal, "create export directory").WithCause(err)
	}
	tmp := path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return "", domain.E(domain.CodeInternal, "create %s", tmp).WithCause(err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, h), reader)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return "", domain.E(domain.CodeInternal, "write %s", path).WithCause(firstNonNil(copyErr, closeErr))
	}
	if n != row.Output.Bytes || hex.EncodeToString(h.Sum(nil)) != row.Output.SHA256 {
		_ = os.Remove(tmp)
		return "", domain.E(domain.CodeInternal, "render %s output failed digest verification", row.ID)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", domain.E(domain.CodeInternal, "publish %s", path).WithCause(err)
	}
	return path, nil
}

func firstNonNil(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
