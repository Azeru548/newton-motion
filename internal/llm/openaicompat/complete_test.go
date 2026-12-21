package openaicompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"newton/internal/ports"
)

func TestCompleteUsesGenericRequestAndHeaders(t *testing.T) {
	var gotPath, gotTenant, gotAuth string
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotTenant = r.Header.Get("X-Tenant")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "m",
			"choices": []any{map[string]any{
				"message": map[string]any{"content": `{"ok":true}`},
			}},
			"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
		})
	}))
	defer server.Close()

	client, err := New(Options{
		Provider: "test", BaseURL: server.URL + "/v1", Model: "m", APIKey: "key",
		Headers: map[string]string{"X-Tenant": "newton"}, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	temperature := 0.1
	gotResp, err := client.Complete(context.Background(), ports.LLMRequest{
		System:         "system",
		Messages:       []ports.LLMMessage{{Role: "user", Content: "hello"}},
		Temperature:    &temperature,
		MaxTokens:      100,
		ResponseFormat: "json",
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotTenant != "newton" || gotAuth != "Bearer key" {
		t.Fatalf("headers tenant=%q auth=%q", gotTenant, gotAuth)
	}
	if gotResp.Content != `{"ok":true}` || gotResp.Usage.TotalTokens != 7 {
		t.Fatalf("response = %+v", gotResp)
	}
	if gotResp.Identity.Provider != "test" || gotResp.Identity.Model != "m" {
		t.Fatalf("identity = %+v", gotResp.Identity)
	}
	if got["max_tokens"] != float64(100) {
		t.Fatalf("max_tokens = %v", got["max_tokens"])
	}
	if _, ok := got["response_format"]; !ok {
		t.Fatal("response_format missing for json request")
	}
}

func TestCompleteOmitsResponseFormatForText(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": "plain"}}},
		})
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL, Model: "m"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.Complete(context.Background(), ports.LLMRequest{
		Messages: []ports.LLMMessage{{Role: "user", Content: "hello"}},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if _, ok := got["response_format"]; ok {
		t.Fatalf("response_format = %v, want omitted", got["response_format"])
	}
}

func TestCompleteRejectsUnsupportedJSONSchema(t *testing.T) {
	client, err := New(Options{BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Complete(context.Background(), ports.LLMRequest{
		Messages:       []ports.LLMMessage{{Role: "user", Content: "hello"}},
		ResponseFormat: "json_schema",
		JSONSchema:     json.RawMessage(`{"type":"object"}`),
	})
	if err == nil {
		t.Fatal("json_schema request succeeded without capability")
	}
}
