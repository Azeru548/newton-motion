package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"newton/internal/app"
)

func TestMCPStdioInitializeToolsAndBrief(t *testing.T) {
	home := t.TempDir()
	a := &appCLI{home: home, started: time.Now(), build: BuildInfo{Version: "test"}}
	resolved, err := a.loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	service, err := a.newService(resolved)
	if err != nil {
		t.Fatalf("newService: %v", err)
	}
	defer func() { _ = service.Close() }()
	const projectID = "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if _, err := service.InitProject(context.Background(), app.InitRequest{Name: "demo", ProjectID: projectID, WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("InitProject: %v", err)
	}

	brief := map[string]any{
		"schema_version": 1, "product": "Widget", "audience": "Teams",
		"objective": "Launch", "key_message": "Fast", "duration_ms": 15000,
		"format": "16:9", "visual_preferences": []string{"clean"},
		"constraints": []string{"no text"},
	}
	requests := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}},
		{"jsonrpc": "2.0", "method": "notifications/initialized"},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "brief.set", "arguments": map[string]any{"brief": brief}}},
		{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{"name": "brief.get", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": map[string]any{"name": "search", "arguments": map[string]any{"query": "blue", "k": 5}}},
		{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{"name": "no.such.tool", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 7, "method": "ping"},
	}
	var input strings.Builder
	for _, req := range requests {
		raw, _ := json.Marshal(req)
		input.Write(raw)
		input.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := serveMCP(context.Background(), strings.NewReader(input.String()), &out, a, service, projectID); err != nil {
		t.Fatalf("serveMCP: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("got %d responses, want 7: %s", len(lines), out.String())
	}
	type response struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *mcpError       `json:"error"`
	}
	responses := make([]response, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &responses[i]); err != nil {
			t.Fatalf("response %d is not JSON: %v (%s)", i, err, line)
		}
		if responses[i].Error != nil {
			t.Fatalf("response %d error: %+v", i, responses[i].Error)
		}
	}
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(responses[0].Result, &initResult); err != nil {
		t.Fatalf("initialize result: %v", err)
	}
	if initResult.ProtocolVersion != "2025-06-18" || initResult.ServerInfo.Name != "newton" || initResult.Capabilities.Tools == nil {
		t.Fatalf("initialize result = %+v", initResult)
	}
	var toolsResult struct {
		Tools []mcpTool `json:"tools"`
	}
	if err := json.Unmarshal(responses[1].Result, &toolsResult); err != nil {
		t.Fatalf("tools/list result: %v", err)
	}
	if len(toolsResult.Tools) < 15 {
		t.Fatalf("tool count = %d", len(toolsResult.Tools))
	}
	for _, want := range []string{"brief.set", "search", "storyboard.approve", "render.start"} {
		found := false
		for _, tool := range toolsResult.Tools {
			if tool.Name == want && tool.InputSchema != nil {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("tools/list missing %s with input schema", want)
		}
	}
	var setResult, getResult, searchResult, unknownResult struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	for _, tc := range []struct {
		idx int
		out *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
	}{
		{2, &setResult}, {3, &getResult}, {4, &searchResult}, {5, &unknownResult},
	} {
		if err := json.Unmarshal(responses[tc.idx].Result, tc.out); err != nil {
			t.Fatalf("tool result %d: %v", tc.idx, err)
		}
	}
	if setResult.IsError || !strings.Contains(setResult.Content[0].Text, "Widget") {
		t.Fatalf("brief.set result = %+v", setResult)
	}
	if getResult.IsError || !strings.Contains(getResult.Content[0].Text, "Widget") {
		t.Fatalf("brief.get result = %+v", getResult)
	}
	if searchResult.IsError || !strings.Contains(searchResult.Content[0].Text, "hits") {
		t.Fatalf("search result = %+v", searchResult)
	}
	if !unknownResult.IsError || !strings.Contains(unknownResult.Content[0].Text, "unknown tool") {
		t.Fatalf("unknown tool result = %+v", unknownResult)
	}
}

func TestSchemaToolsExportsDefinitions(t *testing.T) {
	home := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), []string{"--home", home, "--json", "schema", "tools"}, &stdout, &stderr, BuildInfo{Version: "test"})
	if code != ExitOK {
		t.Fatalf("schema tools exit=%d stderr=%s", code, stderr.String())
	}
	var env struct {
		OK   bool      `json:"ok"`
		Data []mcpTool `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("decode schema: %v (%s)", err, stdout.String())
	}
	if !env.OK || len(env.Data) < 15 {
		t.Fatalf("schema envelope = ok %v, tools %d", env.OK, len(env.Data))
	}
	found := false
	for _, tool := range env.Data {
		if tool.Name == "brief.set" && tool.InputSchema != nil {
			found = true
		}
	}
	if !found {
		t.Fatal("schema tools lacks brief.set")
	}
}

func TestMCPResourcesPromptsAndAsyncJobProgress(t *testing.T) {
	home := t.TempDir()
	a := &appCLI{home: home, started: time.Now(), build: BuildInfo{Version: "test"}}
	resolved, err := a.loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	service, err := a.newService(resolved)
	if err != nil {
		t.Fatalf("newService: %v", err)
	}
	defer func() { _ = service.Close() }()
	const projectID = "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if _, err := service.InitProject(context.Background(), app.InitRequest{Name: "demo", ProjectID: projectID, WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("InitProject: %v", err)
	}
	requests := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 2, "method": "resources/templates/list"},
		{"jsonrpc": "2.0", "id": 3, "method": "resources/read", "params": map[string]any{"uri": "newton://project/" + projectID}},
		{"jsonrpc": "2.0", "id": 4, "method": "prompts/list"},
		{"jsonrpc": "2.0", "id": 5, "method": "prompts/get", "params": map[string]any{"name": "launch-video", "arguments": map[string]any{"project": "demo"}}},
		{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{
			"name": "analysis.start", "arguments": map[string]any{"reference": "ref_missing", "idempotency_key": "test-key-1"},
			"_meta": map[string]any{"progressToken": "p1"},
		}},
		{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{
			"name": "analysis.start", "arguments": map[string]any{"reference": "ref_missing", "idempotency_key": "test-key-1"},
		}},
	}
	var input strings.Builder
	for _, req := range requests {
		raw, _ := json.Marshal(req)
		input.Write(raw)
		input.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := serveMCP(context.Background(), strings.NewReader(input.String()), &out, a, service, projectID); err != nil {
		t.Fatalf("serveMCP: %v", err)
	}
	type line struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Params json.RawMessage `json:"params"`
		Error  *mcpError       `json:"error"`
	}
	byID := map[string]line{}
	progressFinal := false
	progressEvents := 0
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var msg line
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			t.Fatalf("invalid JSON line %q: %v", raw, err)
		}
		if msg.Error != nil {
			t.Fatalf("unexpected error response: %+v", msg.Error)
		}
		if msg.Method == "notifications/progress" {
			var p struct {
				ProgressToken any `json:"progressToken"`
				Progress      int `json:"progress"`
				Total         int `json:"total"`
			}
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				t.Fatalf("progress params: %v", err)
			}
			if p.ProgressToken == "p1" {
				progressEvents++
				if p.Progress == 100 && p.Total == 100 {
					progressFinal = true
				}
			}
			continue
		}
		byID[string(msg.ID)] = msg
	}
	initCaps := string(byID["1"].Result)
	for _, want := range []string{`"resources"`, `"prompts"`} {
		if !strings.Contains(initCaps, want) {
			t.Fatalf("initialize capabilities lack %s: %s", want, initCaps)
		}
	}
	if !strings.Contains(string(byID["2"].Result), "newton://project/{id}/storyboard/{rev}") {
		t.Fatalf("templates = %s", byID["2"].Result)
	}
	if !strings.Contains(string(byID["3"].Result), projectID) || !strings.Contains(string(byID["3"].Result), "demo") {
		t.Fatalf("project resource = %s", byID["3"].Result)
	}
	if !strings.Contains(string(byID["4"].Result), "launch-video") || !strings.Contains(string(byID["4"].Result), "analyse-reference") {
		t.Fatalf("prompts = %s", byID["4"].Result)
	}
	if !strings.Contains(string(byID["5"].Result), "Newton") {
		t.Fatalf("prompt get = %s", byID["5"].Result)
	}
	var tool struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(byID["6"].Result, &tool); err != nil || len(tool.Content) == 0 {
		t.Fatalf("job tool result = %s, %v", byID["6"].Result, err)
	}
	var started map[string]any
	if err := json.Unmarshal([]byte(tool.Content[0].Text), &started); err != nil {
		t.Fatalf("decode job start: %v", err)
	}
	jobID, _ := started["job_id"].(string)
	if jobID == "" || started["state"] != "queued" {
		t.Fatalf("job start = %+v", started)
	}
	var dedup struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(byID["7"].Result, &dedup)
	var again map[string]any
	_ = json.Unmarshal([]byte(dedup.Content[0].Text), &again)
	if again["job_id"] != jobID || again["deduplicated"] != true {
		t.Fatalf("idempotent retry = %+v, want same job %s", again, jobID)
	}
	if progressEvents < 2 || !progressFinal {
		t.Fatalf("progress events = %d, final=%v; want start and 100%%", progressEvents, progressFinal)
	}
	db, err := service.DB(context.Background())
	if err != nil {
		t.Fatalf("DB: %v", err)
	}
	job, err := db.Jobs().GetJob(context.Background(), jobID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if (job.State != "failed" && job.State != "canceled") || job.Error == "" || job.Kind != "analysis.start" {
		t.Fatalf("job = %+v, want terminal analysis.start with error", job)
	}
}
