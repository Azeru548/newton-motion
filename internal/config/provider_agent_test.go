package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLLMEnvironmentOverride(t *testing.T) {
	got, err := loadWith(t, Options{
		Home: t.TempDir(),
		Env: []string{
			"NEWTON_LLM_BASE_URL=http://127.0.0.1:8080/v1",
			"NEWTON_LLM_MODEL=local-model",
			"NEWTON_LLM_TIMEOUT_MS=5000",
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Config.LLM.BaseURL != "http://127.0.0.1:8080/v1" {
		t.Fatalf("llm.base_url = %q", got.Config.LLM.BaseURL)
	}
	if got.Config.LLM.Model != "local-model" {
		t.Fatalf("llm.model = %q", got.Config.LLM.Model)
	}
	if got.Config.LLM.TimeoutMS != 5000 {
		t.Fatalf("llm.timeout_ms = %d", got.Config.LLM.TimeoutMS)
	}
	if got.Sources["llm.model"] != SourceEnv {
		t.Fatalf("llm.model source = %q", got.Sources["llm.model"])
	}
}

func TestProvidersAndRolesDecode(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[providers.local]
base_url = "http://127.0.0.1:11434/v1"
model = "qwen3"
timeout_ms = 30000
headers = { "X-Tenant" = "newton" }

[providers.hosted]
base_url = "https://api.example.com/v1"
api_key_env = "EXAMPLE_KEY"

[roles]
plan = "local/qwen3"
extract = "hosted/small"
`)
	got, err := loadWith(t, Options{Home: home})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got.Config.Providers) != 2 {
		t.Fatalf("providers = %v", got.Config.Providers)
	}
	if got.Config.Providers["local"].Headers["X-Tenant"] != "newton" {
		t.Fatalf("headers = %v", got.Config.Providers["local"].Headers)
	}
	if got.Config.Roles["plan"] != "local/qwen3" {
		t.Fatalf("roles = %v", got.Config.Roles)
	}
}

func TestRoleUnknownProviderRejected(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[providers.local]
base_url = "http://127.0.0.1:11434/v1"

[roles]
plan = "missing/model"
`)
	_, err := loadWith(t, Options{Home: home})
	if err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("Load error = %v, want unknown provider", err)
	}
}

func TestAgentConfigValidation(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[agents.fake]
kind = "command"
executable = "/bin/echo"
args = ["--json"]
permissions = "workspace-write"
env = { MODE = "test" }
max_output_bytes = 2048
timeout_ms = 5000
`)
	got, err := loadWith(t, Options{Home: home})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	agent := got.Config.Agents["fake"]
	if agent.Permissions != "workspace-write" || agent.Env["MODE"] != "test" || len(agent.Args) != 1 {
		t.Fatalf("agent = %+v", agent)
	}
}

func TestAgentCapabilitiesAndTaskTypesConfig(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[agents.fake]
executable = "/bin/echo"
capabilities = ["blender", "video"]
task_types = ["asset.create", "creative.production"]
`)
	got, err := loadWith(t, Options{Home: home})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	agent := got.Config.Agents["fake"]
	if len(agent.Capabilities) != 2 || agent.Capabilities[0] != "blender" || len(agent.TaskTypes) != 2 {
		t.Fatalf("agent = %+v", agent)
	}
	for _, bad := range []string{"capabilities = [\"Blender\"]", "task_types = [\"unknown.type\"]"} {
		badHome := t.TempDir()
		writeFile(t, filepath.Join(badHome, "config.toml"), "[agents.fake]\nexecutable = \"/bin/echo\"\n"+bad+"\n")
		if _, err := loadWith(t, Options{Home: badHome}); err == nil {
			t.Fatalf("Load accepted %q", bad)
		}
	}
}

func TestAgentReservedEnvironmentRejected(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[agents.fake]
executable = "/bin/echo"
env = { PATH = "/tmp" }
`)
	_, err := loadWith(t, Options{Home: home})
	if err == nil || !strings.Contains(err.Error(), "process-control") {
		t.Fatalf("Load error = %v, want reserved environment error", err)
	}
}

func TestAgentRelativeExecutableRejected(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.toml"), `
[agents.fake]
executable = "./agent"
`)
	_, err := loadWith(t, Options{Home: home})
	if err == nil || !strings.Contains(err.Error(), "absolute path or a bare executable") {
		t.Fatalf("Load error = %v", err)
	}
}
