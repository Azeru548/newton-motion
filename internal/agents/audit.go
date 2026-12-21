package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"newton/internal/domain"
	"newton/internal/obs"
	"newton/internal/ports"
)

// Record is the durable audit entry for one execution. It deliberately stores
// environment variable names, never their values, and redacts captured output.
type Record struct {
	RunID           string    `json:"run_id"`
	Agent           string    `json:"agent"`
	Kind            string    `json:"kind"`
	Version         string    `json:"version,omitempty"`
	Workspace       string    `json:"workspace"`
	Permission      string    `json:"permission"`
	Model           string    `json:"model,omitempty"`
	TaskSHA256      string    `json:"task_sha256"`
	ContextSHA256   string    `json:"context_sha256,omitempty"`
	Command         []string  `json:"command"`
	EnvKeys         []string  `json:"env_keys,omitempty"`
	Status          string    `json:"status"`
	ExitCode        int       `json:"exit_code"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	DurationMS      int64     `json:"duration_ms"`
	StdoutSHA256    string    `json:"stdout_sha256"`
	StderrSHA256    string    `json:"stderr_sha256"`
	StdoutBytes     int       `json:"stdout_bytes"`
	StderrBytes     int       `json:"stderr_bytes"`
	StdoutTruncated bool      `json:"stdout_truncated"`
	StderrTruncated bool      `json:"stderr_truncated"`
	Stdout          string    `json:"stdout,omitempty"`
	Stderr          string    `json:"stderr,omitempty"`
	Output          string    `json:"output,omitempty"`
	Error           string    `json:"error,omitempty"`
}

// NewRecord converts a result into an audit record. The task supplies the
// digests and environment names; its values were never passed to this layer.
func NewRecord(result ports.AgentResult, task ports.AgentTask) Record {
	rec := Record{
		RunID: result.RunID, Agent: result.Agent, Kind: result.Kind, Version: result.Version,
		Workspace: result.Workspace, Permission: string(result.Permission), Model: result.Model,
		TaskSHA256: hashString(task.Task), Command: redactArgs(result.Command),
		Status: string(result.Status), ExitCode: result.ExitCode,
		StartedAt: result.StartedAt, FinishedAt: result.FinishedAt,
		DurationMS:   result.Duration.Milliseconds(),
		StdoutSHA256: hashString(result.Stdout), StderrSHA256: hashString(result.Stderr),
		StdoutBytes: len(result.Stdout), StderrBytes: len(result.Stderr),
		StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated,
		Stdout: obs.RedactString(result.Stdout), Stderr: obs.RedactString(result.Stderr),
		Error: obs.RedactString(result.Error),
	}
	rec.EnvKeys = result.EnvKeys
	if len(rec.EnvKeys) == 0 {
		rec.EnvKeys = envKeys(task.Env)
	}
	if len(task.Context) > 0 {
		rec.ContextSHA256 = hashString(string(task.Context))
	}
	if len(result.Output) > 0 {
		rec.Output = obs.RedactString(string(result.Output))
	}
	return rec
}

func redactArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = obs.RedactString(arg)
	}
	return out
}

func envKeys(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// WriteRecord atomically persists rec under dir/<run_id>.json. The directory is
// private; the file is read-only to other users.
func WriteRecord(dir string, rec Record) (string, error) {
	if rec.RunID == "" {
		return "", domain.E(domain.CodeInternal, "agent record has no run id")
	}
	if _, err := domain.ParseAgentRunID(rec.RunID); err != nil {
		return "", domain.E(domain.CodeInternal, "agent record has an invalid run id").WithCause(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", domain.E(domain.CodeInternal, "create agent record directory: %v", err).WithCause(err)
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", domain.E(domain.CodeInternal, "encode agent record: %v", err).WithCause(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(dir, rec.RunID+".json")
	tmp, err := os.CreateTemp(dir, ".record-*")
	if err != nil {
		return "", domain.E(domain.CodeInternal, "create agent record: %v", err).WithCause(err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", domain.E(domain.CodeInternal, "protect agent record: %v", err).WithCause(err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", domain.E(domain.CodeInternal, "write agent record: %v", err).WithCause(err)
	}
	if err := tmp.Close(); err != nil {
		return "", domain.E(domain.CodeInternal, "close agent record: %v", err).WithCause(err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", domain.E(domain.CodeInternal, "publish agent record: %v", err).WithCause(err)
	}
	return path, nil
}

// ReadRecord loads one record by id.
func ReadRecord(dir, id string) (Record, error) {
	if _, err := domain.ParseAgentRunID(id); err != nil {
		return Record{}, domain.E(domain.CodeValidation, "invalid agent run id %q", id).WithCause(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return Record{}, domain.E(domain.CodeNotFound, "agent run %s was not found", id).WithCause(err)
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Record{}, domain.E(domain.CodeInternal, "decode agent record %s: %v", id, err).WithCause(err)
	}
	return rec, nil
}

// ListRecords returns records newest first. A malformed record fails the list
// rather than being silently skipped: an audit trail with holes is worse than
// an explicit error.
func ListRecords(dir string) ([]Record, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, domain.E(domain.CodeInternal, "read agent records: %v", err).WithCause(err)
	}
	var records []Record
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		rec, err := ReadRecord(dir, id)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].FinishedAt.Equal(records[j].FinishedAt) {
			return records[i].RunID > records[j].RunID
		}
		return records[i].FinishedAt.After(records[j].FinishedAt)
	})
	return records, nil
}

// RecordDir is Newton's private directory for agent audit records.
func RecordDir(home string) string { return filepath.Join(home, "agent-runs") }
