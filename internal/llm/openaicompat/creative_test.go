package openaicompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"newton/internal/domain"
)

func TestCreativeCallsRequestStructuredJSON(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "creative-test",
			"choices": []any{map[string]any{"message": map[string]any{
				"content": "```json\n" + `{"name":"Editorial","thesis":"t"}` + "\n```",
			}}},
		})
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL, Model: "creative-test", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	proposal, err := client.ProposeDirection(context.Background(), domain.DirectionRequest{})
	if err != nil {
		t.Fatalf("ProposeDirection: %v", err)
	}
	if proposal.Name != "Editorial" || proposal.Thesis != "t" {
		t.Fatalf("proposal = %+v", proposal)
	}
	format, ok := body["response_format"].(map[string]any)
	if !ok || format["type"] != "json_object" {
		t.Fatalf("response_format = %#v", body["response_format"])
	}
	if body["model"] != "creative-test" {
		t.Fatalf("model = %v", body["model"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %#v", messages)
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || !strings.Contains(first["content"].(string), "Cite only") {
		t.Fatalf("system prompt = %#v", first)
	}
}

func TestCreativeRejectsMalformedModelOutput(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"not json", "here is a plan"},
		{"wrong shape", `[]`},
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"content": tc.content}}},
				})
			}))
			defer server.Close()
			client, err := New(Options{BaseURL: server.URL, Model: "m"})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = client.DraftStoryboard(context.Background(), domain.StoryboardRequest{})
			if domain.CodeOf(err) != domain.CodeCapability {
				t.Fatalf("error code = %v, want capability", err)
			}
		})
	}
}

func TestCreativeHTTPFailureIsTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"busy"}`))
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL, Model: "m"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.ProposeDirection(context.Background(), domain.DirectionRequest{})
	if err == nil {
		t.Fatal("HTTP 503 was accepted")
	}
	if domain.CodeOf(err) != domain.CodeTransient {
		t.Fatalf("error = %v, want transient", err)
	}
}
