package llm

import (
	"errors"
	"testing"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/obs"
)

func testConfig() config.Config {
	cfg := config.Defaults()
	cfg.LLM = config.LLMConfig{}
	cfg.Providers = map[string]config.ProviderConfig{}
	cfg.Roles = map[string]string{}
	return cfg
}

func TestResolveMultipleProviderInstances(t *testing.T) {
	cfg := testConfig()
	cfg.Providers["local"] = config.ProviderConfig{BaseURL: "http://127.0.0.1:11434/v1"}
	cfg.Providers["hosted"] = config.ProviderConfig{
		BaseURL: "https://example.test/v1", APIKeyEnv: "NEWTON_TEST_HOSTED_KEY",
	}
	cfg.Roles["plan"] = "hosted/planner"
	cfg.Roles["extract"] = "local/small"
	reg, err := NewWithEnv(cfg, nil, func(name string) string {
		if name == "NEWTON_TEST_HOSTED_KEY" {
			return "sk-test"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	plan, err := reg.Resolve("plan")
	if err != nil {
		t.Fatalf("Resolve plan: %v", err)
	}
	if plan.Provider != "hosted" || plan.Model != "planner" {
		t.Fatalf("plan = %+v", plan)
	}
	if got := plan.LLM.Identity(); got.Provider != "hosted" || got.Model != "planner" {
		t.Fatalf("identity = %+v", got)
	}
	extract, err := reg.Resolve("extract")
	if err != nil {
		t.Fatalf("Resolve extract: %v", err)
	}
	if extract.Provider != "local" || extract.Model != "small" {
		t.Fatalf("extract = %+v", extract)
	}
	if !plan.LLM.Capabilities().StructuredOutput || !plan.LLM.Capabilities().Vision {
		t.Fatalf("capabilities = %+v", plan.LLM.Capabilities())
	}
	obs.ResetSecrets()
}

func TestLegacyLLMIsDefaultPlanAndExtract(t *testing.T) {
	cfg := testConfig()
	cfg.LLM = config.LLMConfig{
		BaseURL: "http://127.0.0.1:1234/v1", Model: "legacy",
		APIKeyEnv: "NEWTON_TEST_LEGACY_KEY", TimeoutMS: 5000,
	}
	// The default source means a missing key is treated like the historical
	// keyless local-endpoint configuration.
	reg, err := NewWithEnv(cfg, map[string]string{"llm.api_key_env": config.SourceDefault}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, role := range []string{"plan", "extract"} {
		binding, err := reg.Resolve(role)
		if err != nil {
			t.Fatalf("Resolve %s: %v", role, err)
		}
		if binding.Provider != "openai" || binding.Model != "legacy" {
			t.Fatalf("%s = %+v", role, binding)
		}
	}
}

func TestMissingExplicitCredentialIsTyped(t *testing.T) {
	cfg := testConfig()
	cfg.Providers["hosted"] = config.ProviderConfig{
		BaseURL: "https://example.test/v1", APIKeyEnv: "NEWTON_TEST_ABSENT_KEY",
	}
	cfg.Roles["plan"] = "hosted/model"
	reg, err := NewWithEnv(cfg, nil, func(string) string { return "" })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = reg.Resolve("plan")
	if err == nil {
		t.Fatal("Resolve succeeded without credentials")
	}
	var typed *domain.Error
	if !errors.As(err, &typed) || typed.Code != domain.CodeConfig {
		t.Fatalf("error = %v, want CodeConfig", err)
	}
}

func TestMissingRoleIsTyped(t *testing.T) {
	reg, err := NewWithEnv(testConfig(), nil, func(string) string { return "" })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = reg.Resolve("caption")
	var typed *domain.Error
	if !errors.As(err, &typed) || typed.Code != domain.CodeConfig {
		t.Fatalf("error = %v, want CodeConfig", err)
	}
}

func TestResolvedKeyIsRegisteredForRedaction(t *testing.T) {
	obs.ResetSecrets()
	t.Cleanup(obs.ResetSecrets)
	cfg := testConfig()
	cfg.Providers["hosted"] = config.ProviderConfig{
		BaseURL: "https://example.test/v1", APIKeyEnv: "NEWTON_TEST_REDACT_KEY",
	}
	cfg.Roles["plan"] = "hosted/model"
	reg, err := NewWithEnv(cfg, nil, func(string) string { return "secret-value" })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := reg.Resolve("plan"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if obs.Secrets() == 0 {
		t.Fatal("resolved credential was not registered with the redactor")
	}
	if got := obs.RedactString("prefix secret-value suffix"); got != "prefix "+obs.Redacted+" suffix" {
		t.Fatalf("redacted = %q", got)
	}
}
