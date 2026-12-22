package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"newton/internal/app"
	"newton/internal/config"
	"newton/internal/domain"
)

// mcpTool is one tool advertised by `newton mcp` and `newton schema tools`.
type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (a *appCLI) newMCPCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run the Model Context Protocol server on stdio",
		Long: `Run a Model Context Protocol (MCP) server over stdin/stdout.

The server uses newline-delimited JSON-RPC 2.0 framing. It exposes Newton's
core project, reference, search, brief, direction, storyboard, approval and
render operations as tools. Protocol messages go to stdout; diagnostics and
logs go to stderr.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := a.loadConfig()
			if err != nil {
				return err
			}
			service, err := a.newService(resolved)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()
			return serveMCP(cmd.Context(), cmd.InOrStdin(), a.stdout, a, service, a.projectRef(resolved))
		},
	}
}

func (a *appCLI) newSchemaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Export machine-readable capability schemas",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "tools",
		Short: "Print the MCP tool definitions and JSON input schemas",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			defs := mcpTools()
			a.emitSuccess(defs, func(w io.Writer) {
				for _, def := range defs {
					fmt.Fprintf(w, "%s: %s\n", def.Name, def.Description)
				}
			})
			return nil
		},
	})
	return cmd
}

func mcpToolResult(data any, err error) map[string]any {
	if err != nil {
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": err.Error()}},
			"isError": true,
		}
	}
	raw, _ := json.Marshal(data)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(raw)}},
		"structuredContent": data,
		"isError":           false,
	}
}

func callMCPTool(ctx context.Context, a *appCLI, service *app.Service, defaultProject, name string, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	data, err := runMCPTool(ctx, a, service, defaultProject, name, args)
	return mcpToolResult(data, err)
}

func runMCPTool(ctx context.Context, a *appCLI, service *app.Service, defaultProject, name string, args map[string]any) (any, error) {
	project := argString(args, "project", defaultProject)
	switch name {
	case "project.list":
		return service.ListProjects(ctx)
	case "project.get":
		return service.OpenProject(ctx, project)
	case "reference.list":
		return service.ListReferences(ctx, project)
	case "reference.get":
		return service.GetReference(ctx, argString(args, "reference", ""))
	case "search":
		req := app.SearchRequest{
			ProjectRef: project,
			Query:      argString(args, "query", ""),
			K:          argInt(args, "k", 10),
			Filters: app.SearchFilters{
				Motion:        argString(args, "motion", ""),
				ShotSize:      argString(args, "shot_size", ""),
				MinDurationMS: int64(argInt(args, "min_duration_ms", 0)),
				MaxDurationMS: int64(argInt(args, "max_duration_ms", 0)),
				Dark:          argBool(args, "dark", false),
				Text:          argBool(args, "text", false),
				Speech:        argBool(args, "speech", false),
			},
		}
		return service.Search(ctx, req)
	case "reference.add":
		return service.ImportReference(ctx, app.ImportRequest{
			Path:       argString(args, "path", ""),
			ProjectRef: project,
			Rights: domain.Rights{
				License:     argString(args, "license", "unspecified"),
				Attribution: argString(args, "attribution", ""),
				SourceURL:   argString(args, "source_url", ""),
				TermsNote:   argString(args, "terms_note", ""),
			},
			Reanalyze: argBool(args, "reanalyze", false),
			Level:     config.AnalysisLevel(argString(args, "level", "")),
			NoSpeech:  argBool(args, "no_speech", false),
		})
	case "analysis.start":
		return service.AnalyzeReference(ctx, argString(args, "reference", argString(args, "id", "")), app.AnalyzeOptions{
			Stage:    argString(args, "stage", ""),
			Level:    config.AnalysisLevel(argString(args, "level", "")),
			NoSpeech: argBool(args, "no_speech", false),
		})
	case "brief.get":
		return service.GetBrief(ctx, project)
	case "brief.set":
		rawBrief, ok := args["brief"]
		if !ok {
			return nil, domain.E(domain.CodeValidation, "brief.set requires a brief object")
		}
		raw, err := json.Marshal(rawBrief)
		if err != nil {
			return nil, domain.E(domain.CodeValidation, "invalid brief: %v", err).WithCause(err)
		}
		var brief domain.CreativeBrief
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&brief); err != nil {
			return nil, domain.E(domain.CodeValidation, "invalid brief: %v", err).WithCause(err)
		}
		if brief.SchemaVersion == 0 {
			brief.SchemaVersion = domain.BriefSchemaVersion
		}
		return service.SetBrief(ctx, project, brief)
	case "direction.propose":
		return service.GenerateDirection(ctx, project)
	case "direction.latest":
		return service.LatestDirection(ctx, project)
	case "storyboard.generate":
		return service.GenerateStoryboard(ctx, project, argString(args, "direction_id", ""))
	case "storyboard.get":
		if id := argString(args, "id", ""); id != "" {
			return service.GetStoryboard(ctx, id)
		}
		if revision := argInt(args, "revision", 0); revision > 0 {
			return service.StoryboardRevision(ctx, project, revision)
		}
		versions, err := service.StoryboardVersions(ctx, project)
		if err != nil {
			return nil, err
		}
		if len(versions) == 0 {
			return nil, domain.E(domain.CodeValidation, "project has no storyboard revisions")
		}
		return versions[len(versions)-1], nil
	case "storyboard.approve":
		return service.ApproveStoryboard(ctx, approvalArgs(project, args))
	case "storyboard.reject":
		return service.RejectStoryboard(ctx, approvalArgs(project, args))
	case "render.start":
		opts := app.RenderOptions{
			StoryboardID: argString(args, "storyboard_id", ""),
			Mode:         domain.RenderMode(argString(args, "mode", "")),
			Codec:        argString(args, "codec", ""),
			Format:       argString(args, "format", ""),
			Preset:       argString(args, "preset", ""),
			Width:        argInt(args, "width", 0),
			Height:       argInt(args, "height", 0),
			CRF:          argInt(args, "crf", 0),
			BitrateKbps:  argInt(args, "bitrate_kbps", 0),
			NoAudio:      argBool(args, "no_audio", false),
			Raster:       argString(args, "raster", ""),
		}
		return service.Render(ctx, project, opts)
	case "render.list":
		return service.ProductionList(ctx, project, argInt(args, "limit", 20))
	case "render.get":
		return service.ProductionShow(ctx, project, argString(args, "render_id", ""))
	case "render.export":
		path, err := service.ExportRender(ctx, project, argString(args, "render_id", ""), argString(args, "path", ""), argBool(args, "overwrite", false))
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": path}, nil
	case "doctor":
		return service.Doctor(ctx, app.DoctorOptions{Offline: argBool(args, "offline", false)})
	case "job.status":
		id := argString(args, "job_id", argString(args, "id", ""))
		if id == "" {
			return nil, domain.E(domain.CodeValidation, "job.status requires a job_id")
		}
		return service.GetJob(ctx, id)
	case "job.list":
		return service.ListJobs(ctx, project, argInt(args, "limit", 20))
	default:
		return nil, domain.E(domain.CodeValidation, "unknown tool %q", name)
	}
}

func approvalArgs(project string, args map[string]any) app.ApprovalRequest {
	return app.ApprovalRequest{
		ProjectRef:   project,
		StoryboardID: argString(args, "id", ""),
		Revision:     argInt(args, "revision", 0),
		Actor:        argString(args, "actor", ""),
		Notes:        argString(args, "notes", ""),
	}
}

func argString(args map[string]any, key, fallback string) string {
	if value, ok := args[key]; ok {
		if s, ok := value.(string); ok {
			return s
		}
	}
	return fallback
}

func argInt(args map[string]any, key string, fallback int) int {
	if value, ok := args[key]; ok {
		switch n := value.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return fallback
}

func argBool(args map[string]any, key string, fallback bool) bool {
	if value, ok := args[key]; ok {
		if b, ok := value.(bool); ok {
			return b
		}
	}
	return fallback
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpTools() []mcpTool {
	project := stringProp("project name or id; defaults to the configured project")
	return []mcpTool{
		{Name: "project.list", Description: "List Newton projects.", InputSchema: objectSchema(map[string]any{})},
		{Name: "project.get", Description: "Show one project.", InputSchema: objectSchema(map[string]any{"project": project})},
		{Name: "reference.add", Description: "Ingest and analyse a local reference file as an asynchronous job.", InputSchema: objectSchema(map[string]any{
			"project": project, "path": stringProp("local source video path"), "license": stringProp("rights license, e.g. own-work"),
			"attribution": stringProp("credit line"), "source_url": stringProp("source URL"), "terms_note": stringProp("rights note"),
			"reanalyze": map[string]any{"type": "boolean"}, "level": stringProp("structural, standard or deep"),
			"no_speech": map[string]any{"type": "boolean"}, "idempotency_key": stringProp("optional retry key"),
		}, "path")},
		{Name: "reference.list", Description: "List references in a project.", InputSchema: objectSchema(map[string]any{"project": project})},
		{Name: "reference.get", Description: "Show a reference, its segments and analysis summary.", InputSchema: objectSchema(map[string]any{"reference": stringProp("reference id")}, "reference")},
		{Name: "search", Description: "Search analysed reference scenes with optional filters.", InputSchema: objectSchema(map[string]any{
			"project": project, "query": stringProp("search query"), "k": map[string]any{"type": "integer"},
			"motion": stringProp("motion family or category"), "shot_size": stringProp("framing"),
			"min_duration_ms": map[string]any{"type": "integer"}, "max_duration_ms": map[string]any{"type": "integer"},
			"dark": map[string]any{"type": "boolean"}, "text": map[string]any{"type": "boolean"}, "speech": map[string]any{"type": "boolean"},
		})},
		{Name: "analysis.start", Description: "Run or repair reference analysis as an asynchronous job.", InputSchema: objectSchema(map[string]any{
			"project": project, "reference": stringProp("reference id"), "stage": stringProp("empty for full, or speech/index"),
			"level": stringProp("structural, standard or deep"), "no_speech": map[string]any{"type": "boolean"},
			"idempotency_key": stringProp("optional retry key"),
		}, "reference")},
		{Name: "brief.get", Description: "Read the stored creative brief.", InputSchema: objectSchema(map[string]any{"project": project})},
		{Name: "brief.set", Description: "Validate and store a creative brief.", InputSchema: objectSchema(map[string]any{
			"project": project, "brief": map[string]any{"type": "object", "description": "CreativeBrief JSON object"},
		}, "brief")},
		{Name: "direction.propose", Description: "Generate a cited creative direction as an asynchronous job.", InputSchema: objectSchema(map[string]any{"project": project, "idempotency_key": stringProp("optional retry key")})},
		{Name: "direction.latest", Description: "Read the latest creative direction.", InputSchema: objectSchema(map[string]any{"project": project})},
		{Name: "storyboard.generate", Description: "Generate a storyboard revision from a direction as an asynchronous job.", InputSchema: objectSchema(map[string]any{
			"project": project, "direction_id": stringProp("direction id; defaults to latest"),
			"idempotency_key": stringProp("optional retry key"),
		})},
		{Name: "storyboard.get", Description: "Read a storyboard by id or revision, or the latest revision.", InputSchema: objectSchema(map[string]any{
			"project": project, "id": stringProp("storyboard id"), "revision": map[string]any{"type": "integer"},
		})},
		{Name: "storyboard.approve", Description: "Bind explicit human approval to the current storyboard hash.", InputSchema: objectSchema(map[string]any{
			"project": project, "id": stringProp("storyboard id"), "revision": map[string]any{"type": "integer"},
			"actor": stringProp("approver identity"), "notes": stringProp("approval notes"),
		}, "actor")},
		{Name: "storyboard.reject", Description: "Reject the current storyboard revision with a reason.", InputSchema: objectSchema(map[string]any{
			"project": project, "id": stringProp("storyboard id"), "revision": map[string]any{"type": "integer"},
			"actor": stringProp("reviewer identity"), "notes": stringProp("rejection reason"),
		}, "actor")},
		{Name: "render.start", Description: "Render an approved storyboard as an asynchronous job; poll job.status.", InputSchema: objectSchema(map[string]any{
			"project": project, "storyboard_id": stringProp("storyboard id"), "mode": stringProp("proxy or final"),
			"idempotency_key": stringProp("optional retry key"),
			"codec":           stringProp("codec"), "format": stringProp("container format"), "preset": stringProp("encoder preset"),
			"width": map[string]any{"type": "integer"}, "height": map[string]any{"type": "integer"},
			"crf": map[string]any{"type": "integer"}, "bitrate_kbps": map[string]any{"type": "integer"},
			"no_audio": map[string]any{"type": "boolean"}, "raster": stringProp("canvas or chrome"),
		})},
		{Name: "render.list", Description: "List render records.", InputSchema: objectSchema(map[string]any{"project": project, "limit": map[string]any{"type": "integer"}})},
		{Name: "render.get", Description: "Show one render record and manifest.", InputSchema: objectSchema(map[string]any{"project": project, "render_id": stringProp("render id")}, "render_id")},
		{Name: "render.export", Description: "Copy a validated render to a path.", InputSchema: objectSchema(map[string]any{
			"project": project, "render_id": stringProp("render id"), "path": stringProp("destination path"), "overwrite": map[string]any{"type": "boolean"},
		}, "render_id", "path")},
		{Name: "doctor", Description: "Run installation health checks.", InputSchema: objectSchema(map[string]any{"offline": map[string]any{"type": "boolean"}})},
		{Name: "job.status", Description: "Read one durable job's state, progress and result.", InputSchema: objectSchema(map[string]any{"job_id": stringProp("job id")}, "job_id")},
		{Name: "job.list", Description: "List recent durable jobs, newest first.", InputSchema: objectSchema(map[string]any{"project": project, "limit": map[string]any{"type": "integer"}})},
		{Name: "job.cancel", Description: "Cancel a queued or running job.", InputSchema: objectSchema(map[string]any{"job_id": stringProp("job id")}, "job_id")},
	}
}
