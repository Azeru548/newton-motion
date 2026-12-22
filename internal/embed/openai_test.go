package embed

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"newton/internal/domain"
)

func TestOpenAIEmbedOrdersAndNormalisesVectors(t *testing.T) {
	var got struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float32{0, 2}},
				{"index": 0, "embedding": []float32{3, 4}},
			},
		})
	}))
	defer server.Close()

	client, err := NewOpenAI(OpenAIOptions{
		BaseURL: server.URL + "/v1", Model: "embed-small", Dim: 2,
		APIKey: "test-key", Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewOpenAI: %v", err)
	}
	vectors, err := client.Embed(context.Background(), []string{"first", "second"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if got.Model != "embed-small" || len(got.Input) != 2 || got.Input[0] != "first" || got.Input[1] != "second" {
		t.Fatalf("request = %+v", got)
	}
	if len(vectors) != 2 || len(vectors[0]) != 2 || len(vectors[1]) != 2 {
		t.Fatalf("vectors = %v", vectors)
	}
	if math.Abs(float64(vectors[0][0])-0.6) > 1e-6 || math.Abs(float64(vectors[0][1])-0.8) > 1e-6 {
		t.Fatalf("first vector = %v, want normalised [0.6, 0.8]", vectors[0])
	}
	if math.Abs(float64(vectors[1][0])) > 1e-6 || math.Abs(float64(vectors[1][1])-1) > 1e-6 {
		t.Fatalf("second vector = %v, want [0, 1]", vectors[1])
	}
	id := client.Identity()
	if id.Model != "embed-small" || id.Revision != "1" || id.Dim != 2 || id.Modality != "text" {
		t.Fatalf("identity = %+v", id)
	}
}

func TestOpenAIEmbedRejectsWrongDimension(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float32{1, 0, 0}}},
		})
	}))
	defer server.Close()
	client, err := NewOpenAI(OpenAIOptions{BaseURL: server.URL, Model: "m", Dim: 2})
	if err != nil {
		t.Fatalf("NewOpenAI: %v", err)
	}
	_, err = client.Embed(context.Background(), []string{"x"})
	if err == nil || domain.CodeOf(err) != domain.CodeCapability {
		t.Fatalf("Embed error = %v, want capability error", err)
	}
}
