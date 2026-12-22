package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"newton/internal/app"
	"newton/internal/domain"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type mcpOutput struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *mcpOutput) writeResponse(id json.RawMessage, result any, rpcErr *mcpError) error {
	resp := mcpResponse{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr}
	if len(resp.ID) == 0 {
		resp.ID = json.RawMessage("null")
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.out.Write(append(raw, '\n'))
	return err
}

func (w *mcpOutput) notify(method string, params any) error {
	raw, err := json.Marshal(mcpNotification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.out.Write(append(raw, '\n'))
	return err
}

// mcpServer holds per-connection state: the output lock and the set of running
// asynchronous jobs that can be cancelled or awaited on shutdown.
type mcpServer struct {
	ctx        context.Context
	a          *appCLI
	service    *app.Service
	projectRef string
	out        *mcpOutput

	mu      sync.Mutex
	running map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func serveMCP(ctx context.Context, in io.Reader, out io.Writer, a *appCLI, service *app.Service, projectRef string) error {
	s := &mcpServer{
		ctx: ctx, a: a, service: service, projectRef: projectRef,
		out: &mcpOutput{out: out}, running: map[string]context.CancelFunc{},
	}
	defer s.shutdown()

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var req mcpRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if err := s.out.writeResponse(nil, nil, &mcpError{Code: -32700, Message: "parse error: " + err.Error()}); err != nil {
				return err
			}
			continue
		}
		if req.JSONRPC != "" && req.JSONRPC != "2.0" {
			if len(req.ID) > 0 {
				_ = s.out.writeResponse(req.ID, nil, &mcpError{Code: -32600, Message: "invalid request"})
			}
			continue
		}
		notification := len(req.ID) == 0
		if notification {
			// Notifications never get a response. Only initialized/cancelled are
			// meaningful; tool calls sent as notifications are ignored.
			continue
		}
		result, rpcErr := s.dispatch(req.Method, req.Params)
		if err := s.out.writeResponse(req.ID, result, rpcErr); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *mcpServer) shutdown() {
	s.mu.Lock()
	for _, cancel := range s.running {
		cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *mcpServer) dispatch(method string, params json.RawMessage) (any, *mcpError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
				"prompts":   map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{"name": "newton", "version": s.a.build.Version},
		}, nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpTools()}, nil
	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		}
		if err := json.Unmarshal(params, &call); err != nil {
			return nil, &mcpError{Code: -32602, Message: "invalid params: " + err.Error()}
		}
		if call.Name == "" {
			return nil, &mcpError{Code: -32602, Message: "missing tool name"}
		}
		return s.callTool(context.WithoutCancel(s.ctx), call.Name, call.Arguments, call.Meta), nil
	case "resources/list":
		resources, err := s.listResources(context.WithoutCancel(s.ctx))
		if err != nil {
			return nil, &mcpError{Code: -32603, Message: err.Error()}
		}
		return map[string]any{"resources": resources}, nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": mcpResourceTemplates()}, nil
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
			return nil, &mcpError{Code: -32602, Message: "invalid params: uri is required"}
		}
		data, err := s.readResource(context.WithoutCancel(s.ctx), p.URI)
		if err != nil {
			return nil, &mcpError{Code: -32602, Message: err.Error()}
		}
		raw, _ := json.Marshal(data)
		return map[string]any{"contents": []map[string]any{{
			"uri": p.URI, "mimeType": "application/json", "text": string(raw),
		}}}, nil
	case "prompts/list":
		return map[string]any{"prompts": mcpPrompts()}, nil
	case "prompts/get":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &mcpError{Code: -32602, Message: "invalid params: " + err.Error()}
		}
		prompt, err := mcpPromptGet(p.Name, p.Arguments)
		if err != nil {
			return nil, &mcpError{Code: -32602, Message: err.Error()}
		}
		return prompt, nil
	default:
		return nil, &mcpError{Code: -32601, Message: "method not found: " + method}
	}
}

func (s *mcpServer) callTool(ctx context.Context, name string, args map[string]any, meta map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	var progressToken any
	if meta != nil {
		progressToken = meta["progressToken"]
	}
	notify := func(progress, total int, message string) {
		if progressToken == nil {
			return
		}
		_ = s.out.notify("notifications/progress", map[string]any{
			"progressToken": progressToken,
			"progress":      progress,
			"total":         total,
			"message":       message,
		})
	}
	if name == "job.cancel" {
		data, err := s.cancelJob(ctx, args)
		return mcpToolResult(data, err)
	}
	if isAsyncMCPTool(name) {
		data, err := s.startJob(ctx, name, args, notify)
		return mcpToolResult(data, err)
	}
	data, err := runMCPTool(ctx, s.a, s.service, s.projectRef, name, args)
	return mcpToolResult(data, err)
}

func isAsyncMCPTool(name string) bool {
	switch name {
	case "reference.add", "analysis.start", "direction.propose", "storyboard.generate", "render.start":
		return true
	default:
		return false
	}
}

func newMCPJobID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "job_fallback"
	}
	return "job_" + hex.EncodeToString(b[:])
}

func (s *mcpServer) startJob(ctx context.Context, name string, args map[string]any, notify func(int, int, string)) (any, error) {
	idempotency := strings.TrimSpace(argString(args, "idempotency_key", ""))
	if idempotency != "" {
		existing, found, err := s.service.FindJobByIdempotency(ctx, idempotency)
		if err != nil {
			return nil, err
		}
		if found {
			return map[string]any{
				"ok": true, "job_id": existing.ID, "state": existing.State, "kind": existing.Kind,
				"deduplicated": true,
			}, nil
		}
	}
	projectID := ""
	if project := argString(args, "project", s.projectRef); project != "" {
		if opened, err := s.service.OpenProject(ctx, project); err == nil {
			projectID = opened.ID.String()
		}
	}
	payload, _ := json.Marshal(args)
	id := newMCPJobID()
	rec := app.JobRecord{
		ID: id, Kind: name, ProjectID: projectID, Payload: payload,
		State: app.JobQueued, Idempotency: idempotency,
	}
	if err := s.service.EnqueueJob(ctx, rec); err != nil {
		return nil, err
	}
	jobCtx, cancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.running[id] = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
			cancel()
		}()
		notify(5, 100, "running")
		_ = s.service.UpdateJobProgress(context.Background(), id, app.JobRunning, 5, "running")
		result, runErr := runMCPTool(jobCtx, s.a, s.service, s.projectRef, name, args)
		if runErr != nil {
			state := app.JobFailed
			if jobCtx.Err() != nil {
				state = app.JobCanceled
			}
			_ = s.service.FinishJob(context.Background(), id, state, nil, state, runErr.Error())
			notify(100, 100, state)
			return
		}
		raw, err := json.Marshal(result)
		if err != nil {
			_ = s.service.FinishJob(context.Background(), id, app.JobFailed, nil, "encode result", err.Error())
			notify(100, 100, "failed")
			return
		}
		_ = s.service.FinishJob(context.Background(), id, app.JobSucceeded, raw, "succeeded", "")
		notify(100, 100, "succeeded")
	}()
	return map[string]any{"ok": true, "job_id": id, "state": "queued", "kind": name}, nil
}

func (s *mcpServer) cancelJob(ctx context.Context, args map[string]any) (any, error) {
	id := argString(args, "job_id", argString(args, "id", ""))
	if id == "" {
		return nil, domain.E(domain.CodeValidation, "job.cancel requires a job_id")
	}
	rec, err := s.service.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	cancel := s.running[id]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		_ = s.service.UpdateJobProgress(ctx, id, app.JobCanceled, rec.Progress, "canceled")
	} else if rec.State == app.JobQueued || rec.State == app.JobRunning {
		if err := s.service.FinishJob(ctx, id, app.JobCanceled, nil, "canceled", ""); err != nil {
			return nil, err
		}
	}
	return s.service.GetJob(ctx, id)
}

// Resource and prompt types are intentionally small JSON shapes matching the
// MCP protocol; Newton's resources are JSON documents addressed by URI.

type mcpResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType"`
}

type mcpResourceTemplate struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType"`
}

func mcpResourceTemplates() []mcpResourceTemplate {
	return []mcpResourceTemplate{
		{URITemplate: "newton://project/{id}", Name: "project", Description: "Project summary", MIMEType: "application/json"},
		{URITemplate: "newton://project/{id}/storyboard/{rev}", Name: "storyboard", Description: "Storyboard revision", MIMEType: "application/json"},
		{URITemplate: "newton://reference/{id}/segment/{segment}", Name: "reference-segment", Description: "Reference segment and scene analysis", MIMEType: "application/json"},
		{URITemplate: "newton://render/{id}/manifest", Name: "render-manifest", Description: "Render record and manifest", MIMEType: "application/json"},
		{URITemplate: "newton://recipe/{id}", Name: "recipe", Description: "Recipe document", MIMEType: "application/json"},
	}
}

func (s *mcpServer) listResources(ctx context.Context) ([]mcpResource, error) {
	projects, err := s.service.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var out []mcpResource
	for _, p := range projects {
		out = append(out, mcpResource{
			URI: "newton://project/" + p.ID.String(), Name: p.Name,
			Description: "Project " + p.ID.String(), MIMEType: "application/json",
		})
		if versions, err := s.service.StoryboardVersions(ctx, p.ID.String()); err == nil {
			for _, sb := range versions {
				out = append(out, mcpResource{
					URI:         fmt.Sprintf("newton://project/%s/storyboard/%d", p.ID, sb.Revision),
					Name:        fmt.Sprintf("%s storyboard r%d", p.Name, sb.Revision),
					Description: string(sb.Status), MIMEType: "application/json",
				})
			}
		}
		if renders, err := s.service.ProductionList(ctx, p.ID.String(), 20); err == nil {
			for _, r := range renders {
				out = append(out, mcpResource{
					URI:         "newton://render/" + r.ID.String() + "/manifest",
					Name:        fmt.Sprintf("%s render %s", p.Name, r.ID),
					Description: string(r.State), MIMEType: "application/json",
				})
			}
		}
	}
	return out, nil
}

func (s *mcpServer) readResource(ctx context.Context, uri string) (any, error) {
	rest, ok := strings.CutPrefix(uri, "newton://")
	if !ok {
		return nil, domain.E(domain.CodeValidation, "unsupported resource URI %q", uri)
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	for _, p := range parts {
		if p == "" {
			return nil, domain.E(domain.CodeValidation, "invalid resource URI %q", uri)
		}
	}
	switch {
	case len(parts) == 2 && parts[0] == "project":
		return s.service.OpenProject(ctx, parts[1])
	case len(parts) == 4 && parts[0] == "project" && parts[2] == "storyboard":
		rev, err := strconv.Atoi(parts[3])
		if err != nil || rev <= 0 {
			return nil, domain.E(domain.CodeValidation, "invalid storyboard revision %q", parts[3])
		}
		return s.service.StoryboardRevision(ctx, parts[1], rev)
	case len(parts) == 4 && parts[0] == "reference" && parts[2] == "segment":
		detail, err := s.service.GetReference(ctx, parts[1])
		if err != nil {
			return nil, err
		}
		var segment *domain.Segment
		for i := range detail.Segments {
			if detail.Segments[i].ID == parts[3] {
				segment = &detail.Segments[i]
				break
			}
		}
		if segment == nil {
			return nil, domain.E(domain.CodeNotFound, "segment %q not found in reference %s", parts[3], parts[1])
		}
		var scene *domain.SceneAnalysis
		for i := range detail.Scenes {
			if detail.Scenes[i].SegmentID == parts[3] {
				scene = &detail.Scenes[i]
				break
			}
		}
		return map[string]any{"reference": detail.Reference, "segment": segment, "scene": scene}, nil
	case len(parts) == 3 && parts[0] == "render" && parts[2] == "manifest":
		projects, err := s.service.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range projects {
			render, err := s.service.ProductionShow(ctx, p.ID.String(), parts[1])
			if err == nil {
				return render, nil
			}
		}
		return nil, domain.E(domain.CodeNotFound, "render %q not found", parts[1])
	case len(parts) == 2 && parts[0] == "recipe":
		return s.service.GetRecipe(ctx, parts[1], "")
	default:
		return nil, domain.E(domain.CodeValidation, "unsupported resource URI %q", uri)
	}
}

type mcpPrompt struct {
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Arguments   []map[string]string `json:"arguments,omitempty"`
}

func mcpPrompts() []mcpPrompt {
	return []mcpPrompt{
		{
			Name: "launch-video", Description: "End-to-end Newton workflow: reference evidence, brief, direction, storyboard, approval, render, QA and export.",
			Arguments: []map[string]string{
				{"name": "project", "description": "project name or id", "required": "true"},
				{"name": "objective", "description": "optional campaign objective", "required": "false"},
			},
		},
		{
			Name: "analyse-reference", Description: "Ingest and analyse a reference video, then inspect its cited scenes and search hits.",
			Arguments: []map[string]string{
				{"name": "reference", "description": "reference id or source path", "required": "true"},
			},
		},
	}
}

func mcpPromptGet(name string, args map[string]string) (map[string]any, error) {
	project := args["project"]
	if project == "" {
		project = "(configured project)"
	}
	text := ""
	switch name {
	case "launch-video":
		text = fmt.Sprintf(`Use Newton to produce a launch video for project %s.

1. List references and search the library for relevant evidence.
2. Set the creative brief with brief.set%s.
3. Propose a direction with direction.propose and wait for the job result.
4. Generate a storyboard with storyboard.generate and wait for the job result.
5. Show the storyboard and ask the human to approve it with storyboard.approve.
6. Start render.start, poll job.status, run doctor if a check fails, and export with render.export.
Keep citations attached to every retrieved reference. Never approve on the human's behalf.
`, project, objectiveSuffix(args["objective"]))
	case "analyse-reference":
		ref := args["reference"]
		if ref == "" {
			return nil, domain.E(domain.CodeValidation, "prompt analyse-reference needs a reference argument")
		}
		text = fmt.Sprintf(`Analyse reference %s with Newton.

If it is a local file, call reference.add (asynchronous); otherwise call analysis.start for an existing id.
Poll job.status until the job reaches succeeded or failed. Then read reference.get, list the shots with citations,
and call search with the motion, framing and text filters that describe the clips you need.
`, ref)
	default:
		return nil, domain.E(domain.CodeValidation, "unknown prompt %q", name)
	}
	return map[string]any{
		"description": "Newton workflow prompt",
		"messages": []map[string]any{{
			"role": "user", "content": map[string]any{"type": "text", "text": text},
		}},
	}, nil
}

func objectiveSuffix(objective string) string {
	if strings.TrimSpace(objective) == "" {
		return ""
	}
	return fmt.Sprintf(" with objective %q", objective)
}
