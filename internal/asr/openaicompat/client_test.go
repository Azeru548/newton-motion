package openaicompat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"newton/internal/domain"
	"newton/internal/ports"
)

func TestTranscribeMapsVerboseJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("path = %q, want /v1/audio/transcriptions", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
		}
		if r.FormValue("model") != "whisper-1" {
			t.Errorf("model = %q", r.FormValue("model"))
		}
		if r.FormValue("response_format") != "verbose_json" {
			t.Errorf("response_format = %q", r.FormValue("response_format"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"text": "hello world",
			"language": "en",
			"segments": [
				{"start": 0.0, "end": 1.25, "text": "hello"},
				{"start": 1.25, "end": 2.5, "text": "world"}
			]
		}`))
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL + "/v1", Model: "whisper-1"})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	transcript, err := client.Transcribe(context.Background(), strings.NewReader("audio"), "clip.wav", ports.TranscribeOptions{})
	if err != nil {
		t.Fatalf("Transcribe(): %v", err)
	}
	if transcript.Text != "hello world" || transcript.Language != "en" || transcript.Model != "whisper-1" {
		t.Fatalf("transcript = %+v", transcript)
	}
	if len(transcript.Segments) != 2 {
		t.Fatalf("segments = %d, want 2", len(transcript.Segments))
	}
	if transcript.Segments[1].Start != 1250 || transcript.Segments[1].End != 2500 {
		t.Fatalf("second cue = %+v, want 1250-2500 ms", transcript.Segments[1])
	}
}

func TestNewRejectsIncompleteConfiguration(t *testing.T) {
	if _, err := New(Options{Model: "whisper-1"}); !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("missing base URL error = %v, want config", err)
	}
	if _, err := New(Options{BaseURL: "https://example.test/v1"}); !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("missing model error = %v, want config", err)
	}
	if _, err := New(Options{BaseURL: "not a url", Model: "m"}); !errors.Is(err, domain.ErrConfig) {
		t.Fatalf("bad URL error = %v, want config", err)
	}
}

func TestTranscribeMapsHTTPFailures(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   domain.Code
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, want: domain.CodeConfig},
		{name: "forbidden", status: http.StatusForbidden, want: domain.CodeConfig},
		{name: "throttled", status: http.StatusTooManyRequests, want: domain.CodeRateLimited},
		{name: "server error", status: http.StatusInternalServerError, want: domain.CodeTransient},
		{name: "no route", status: http.StatusNotFound, want: domain.CodeCapability},
		{name: "bad request", status: http.StatusBadRequest, want: domain.CodeValidation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"provider said no"}}`))
			}))
			defer server.Close()

			client, err := New(Options{BaseURL: server.URL, Model: "m"})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			_, err = client.Transcribe(context.Background(), strings.NewReader("audio"), "a.wav", ports.TranscribeOptions{})
			if err == nil {
				t.Fatal("Transcribe() succeeded, want an error")
			}
			if got := domain.CodeOf(err); got != tt.want {
				t.Fatalf("code = %q, want %q (%v)", got, tt.want, err)
			}
		})
	}
}

func TestTranscribeHonoursCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, Model: "m"})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Transcribe(ctx, strings.NewReader("audio"), "a.wav", ports.TranscribeOptions{})
	if err == nil {
		t.Fatal("Transcribe() succeeded with a canceled context")
	}
	if !errors.Is(err, domain.ErrCanceled) {
		t.Fatalf("error = %v, want canceled", err)
	}
}
