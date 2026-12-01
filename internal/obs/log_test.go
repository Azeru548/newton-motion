package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"newton/internal/obs"
)

// decode reads the buffer as newline-delimited JSON records.
func decode(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("record is not JSON: %v (%s)", err, line)
		}
		out = append(out, record)
	}
	return out
}

func TestJSONHandlerEmitsDocumentedFields(t *testing.T) {
	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelInfo, JSON: true, Writer: &buf})

	ctx := obs.WithProjectID(context.Background(), "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV")
	ctx = obs.WithJobID(ctx, "job_1")
	ctx = obs.WithStage(ctx, "analyze")
	ctx = obs.WithRefID(ctx, "ref_1")
	logger.InfoContext(ctx, "stage finished", "duration_ms", 12)

	records := decode(t, &buf)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	got := records[0]
	for key, want := range map[string]any{
		"msg":         "stage finished",
		"level":       "INFO",
		"project_id":  "prj_01ARZ3NDEKTSV4RRFFQ69G5FAV",
		"job_id":      "job_1",
		"stage":       "analyze",
		"ref_id":      "ref_1",
		"duration_ms": float64(12),
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if _, ok := got["time"]; !ok {
		t.Error("record has no time field")
	}
}

func TestContextFieldReplacesRatherThanDuplicates(t *testing.T) {
	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelInfo, JSON: true, Writer: &buf})

	ctx := obs.WithProjectID(context.Background(), "first")
	ctx = obs.WithProjectID(ctx, "second")
	logger.WarnContext(ctx, "hello")

	line := strings.TrimSpace(buf.String())
	if strings.Count(line, `"project_id"`) != 1 {
		t.Fatalf("project_id appears %d times in %s", strings.Count(line, `"project_id"`), line)
	}
	records := decode(t, &buf)
	if records[0]["project_id"] != "second" {
		t.Errorf("project_id = %v, want the latest value", records[0]["project_id"])
	}
}

func TestRedactionMasksMessageAndAttrs(t *testing.T) {
	obs.ResetSecrets()
	t.Cleanup(obs.ResetSecrets)
	const secret = "sk-live-1234567890"
	obs.AddSecret(secret)

	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelInfo, JSON: true, Writer: &buf})
	logger.Info("calling provider",
		"api_key", secret,
		"note", "prefix "+secret+" suffix",
		slog.Any("err", errors.New("boom "+secret)),
		slog.Group("nested", "key", secret),
	)

	line := strings.TrimSpace(buf.String())
	if strings.Contains(line, secret) {
		t.Fatalf("secret leaked: %s", line)
	}
	records := decode(t, &buf)
	if records[0]["api_key"] != obs.Redacted {
		t.Errorf("api_key = %v, want %s", records[0]["api_key"], obs.Redacted)
	}
	if records[0]["note"] != "prefix "+obs.Redacted+" suffix" {
		t.Errorf("note = %v", records[0]["note"])
	}
	if records[0]["err"] != "boom "+obs.Redacted {
		t.Errorf("err = %v", records[0]["err"])
	}
	nested, ok := records[0]["nested"].(map[string]any)
	if !ok || nested["key"] != obs.Redacted {
		t.Errorf("nested group = %v", records[0]["nested"])
	}
}

func TestRedactionCoversHandlerAttrs(t *testing.T) {
	obs.ResetSecrets()
	t.Cleanup(obs.ResetSecrets)
	obs.AddSecret("hunter2")

	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelInfo, JSON: true, Writer: &buf}).
		With("password", "hunter2")
	logger.Info("login")

	if strings.Contains(buf.String(), "hunter2") {
		t.Fatalf("secret leaked from handler attrs: %s", buf.String())
	}
}

func TestEmptySecretIsIgnored(t *testing.T) {
	obs.ResetSecrets()
	t.Cleanup(obs.ResetSecrets)
	obs.AddSecret("")
	if obs.Secrets() != 0 {
		t.Errorf("empty secret registered: %d", obs.Secrets())
	}
}

func TestLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelWarn, JSON: true, Writer: &buf})
	logger.Info("dropped")
	logger.Warn("kept")
	records := decode(t, &buf)
	if len(records) != 1 || records[0]["msg"] != "kept" {
		t.Fatalf("records = %v, want only the warn record", records)
	}
}

func TestTextHandlerByDefault(t *testing.T) {
	var buf bytes.Buffer
	logger := obs.Setup(obs.Options{Level: slog.LevelInfo, Writer: &buf})
	logger.Info("plain", "k", "v")
	line := buf.String()
	if !strings.Contains(line, "msg=plain") || !strings.Contains(line, "k=v") {
		t.Fatalf("text handler output = %q", line)
	}
	if strings.HasPrefix(strings.TrimSpace(line), "{") {
		t.Fatalf("text handler emitted JSON: %q", line)
	}
}

func TestParseLevel(t *testing.T) {
	tests := []struct {
		in      string
		want    slog.Level
		wantErr bool
	}{
		{in: "", want: obs.DefaultLevel},
		{in: "debug", want: slog.LevelDebug},
		{in: "INFO", want: slog.LevelInfo},
		{in: "warn", want: slog.LevelWarn},
		{in: "warning", want: slog.LevelWarn},
		{in: "error", want: slog.LevelError},
		{in: "verbose", wantErr: true},
	}
	for _, tt := range tests {
		got, err := obs.ParseLevel(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseLevel(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && got != tt.want {
			t.Errorf("ParseLevel(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestEnvHelpers(t *testing.T) {
	getenv := func(name string) string {
		switch name {
		case obs.EnvFormat:
			return "JSON"
		case obs.EnvLevel:
			return "debug"
		}
		return ""
	}
	if !obs.JSONFromEnv(getenv) {
		t.Error("JSONFromEnv did not detect JSON")
	}
	level, err := obs.LevelFromEnv(getenv)
	if err != nil || level != slog.LevelDebug {
		t.Fatalf("LevelFromEnv = %v, %v", level, err)
	}
}
