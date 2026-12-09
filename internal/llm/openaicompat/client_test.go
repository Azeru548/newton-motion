package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"newton/internal/domain"
)

func inferenceInput() domain.MotionInferenceInput {
	return domain.MotionInferenceInput{
		ReferenceID: domain.NewReferenceID(),
		Scenes: []domain.InferenceScene{{
			SegmentID: "seg_a", Citation: "ref:test#0-1000/seg_a",
			Start: 0, End: 1000, Summary: "static shot",
			Images: []domain.InferenceImage{{SegmentID: "seg_a", At: 500, MediaType: "image/jpeg", Data: []byte{1, 2, 3}}},
		}},
	}
}

func TestInterpretValidatesAndReturnsClaims(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "vision-test",
			"choices": []any{map[string]any{"message": map[string]any{
				"content": "```json\n" + `{"patterns":[{"segment_id":"seg_a","kind":"easing","behavior":"easing.cubic_out","start_ms":0,"end_ms":1000,"confidence":0.7,"rationale":"settles softly"}],"summary":"ok"}` + "\n```",
			}}},
		})
	}))
	defer server.Close()
	client, err := New(Options{
		BaseURL: server.URL + "/v1", Model: "vision-test", APIKey: "secret",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := client.Interpret(context.Background(), inferenceInput())
	if err != nil {
		t.Fatalf("Interpret: %v", err)
	}
	if got.Model != "vision-test" || len(got.Patterns) != 1 {
		t.Fatalf("inference = %+v", got)
	}
	if got.Patterns[0].Behavior != "easing.cubic_out" || got.Patterns[0].End != 1000 {
		t.Fatalf("claim = %+v", got.Patterns[0])
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotBody["model"] != "vision-test" {
		t.Fatalf("request model = %v", gotBody["model"])
	}
	// The keyframe is sent as a data URL, not silently dropped.
	raw, _ := json.Marshal(gotBody)
	if !strings.Contains(string(raw), "data:image/jpeg;base64,") {
		t.Fatalf("image was not included: %s", raw)
	}
}

func TestInterpretRejectsUnsupportedClaims(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"unknown segment", `{"patterns":[{"segment_id":"seg_missing","kind":"easing","behavior":"easing.linear","confidence":0.5,"rationale":"x"}]}`, "unknown segment"},
		{"unknown kind", `{"patterns":[{"segment_id":"seg_a","kind":"nonsense","behavior":"x","confidence":0.5,"rationale":"x"}]}`, "unknown kind"},
		{"outside range", `{"patterns":[{"segment_id":"seg_a","kind":"easing","behavior":"x","confidence":0.5,"rationale":"x","start_ms":0,"end_ms":9999}]}`, "outside scene"},
		{"no rationale", `{"patterns":[{"segment_id":"seg_a","kind":"easing","behavior":"x","confidence":0.5}]}`, "no rationale"},
		{"not json", `not json`, "requested JSON"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"content": tt.content}}},
				})
			}))
			defer server.Close()
			client, err := New(Options{BaseURL: server.URL, Model: "m"})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, err = client.Interpret(context.Background(), inferenceInput())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestInterpretHTTPErrorsAreTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL, Model: "m"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Interpret(context.Background(), inferenceInput())
	if err == nil {
		t.Fatal("HTTP 401 was accepted")
	}
	if !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("error = %v, want CodeConfig", err)
	}
}

func TestNewRequiresConfiguration(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without base URL succeeded")
	}
	if _, err := New(Options{BaseURL: "http://example.test/v1"}); err == nil {
		t.Fatal("New without model succeeded")
	}
	if _, err := New(Options{BaseURL: "file:///tmp/x", Model: "m"}); err == nil {
		t.Fatal("New with a non-HTTP URL succeeded")
	}
}
