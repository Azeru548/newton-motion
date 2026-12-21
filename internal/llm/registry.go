// Package llm resolves configured provider instances to provider-neutral LLM
// bindings. It is deliberately separate from the OpenAI-compatible transport:
// roles name a provider and model, and later adapters can be added without
// changing creative planning or interpretation.
package llm

import (
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"newton/internal/config"
	"newton/internal/domain"
	"newton/internal/llm/openaicompat"
	"newton/internal/obs"
	"newton/internal/ports"
)

// DefaultTimeout is used when neither a provider nor the legacy [llm] section
// supplies one.
const DefaultTimeout = 120 * time.Second

// Provider is one resolved provider instance.
type Provider struct {
	ID         string
	Kind       string
	BaseURL    string
	Model      string
	APIKeyEnv  string
	Timeout    time.Duration
	Headers    map[string]string
	requireKey bool
}

// Binding is a role resolved to a provider instance and model.
type Binding struct {
	Role     string
	Provider string
	Model    string
	LLM      ports.LLM
}

// Registry holds independently configured providers and role bindings. It is
// immutable after construction and safe for concurrent Resolve calls.
type Registry struct {
	providers map[string]Provider
	roles     map[string]string
	legacy    string
	getenv    func(string) string
}

// New builds a registry from the merged configuration. sources is the
// provenance map from config.Resolved; it distinguishes an explicitly
// configured key variable from the built-in default so a local, keyless
// endpoint keeps working.
func New(cfg config.Config, sources map[string]string) (*Registry, error) {
	return NewWithEnv(cfg, sources, os.Getenv)
}

// NewWithEnv is New with an injectable environment reader for tests.
func NewWithEnv(cfg config.Config, sources map[string]string, getenv func(string) string) (*Registry, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	r := &Registry{
		providers: make(map[string]Provider, len(cfg.Providers)),
		roles:     make(map[string]string, len(cfg.Roles)),
		getenv:    getenv,
	}
	for id, p := range cfg.Providers {
		if err := validateProvider(id, p); err != nil {
			return nil, err
		}
		r.providers[id] = Provider{
			ID: id, Kind: providerKind(p.Kind), BaseURL: strings.TrimSpace(p.BaseURL),
			Model: strings.TrimSpace(p.Model), APIKeyEnv: strings.TrimSpace(p.APIKeyEnv),
			Timeout: timeoutMillis(p.TimeoutMS), Headers: copyStrings(p.Headers),
			requireKey: p.APIKeyEnv != "",
		}
	}
	// The Phase 0–5 [llm] section remains a complete provider definition. An
	// explicit [providers.openai] wins over it field by field.
	if cfg.LLM.Enabled() {
		legacy := Provider{
			ID: "openai", Kind: "openai-compatible",
			BaseURL: strings.TrimSpace(cfg.LLM.BaseURL), Model: strings.TrimSpace(cfg.LLM.Model),
			APIKeyEnv: strings.TrimSpace(cfg.LLM.APIKeyEnv), Timeout: timeoutMillis(cfg.LLM.TimeoutMS),
			requireKey: explicitKey(cfg, sources),
		}
		if existing, ok := r.providers["openai"]; ok {
			if existing.BaseURL == "" {
				existing.BaseURL = legacy.BaseURL
			}
			if existing.Model == "" {
				existing.Model = legacy.Model
			}
			if existing.APIKeyEnv == "" {
				existing.APIKeyEnv = legacy.APIKeyEnv
			}
			if existing.Timeout == 0 {
				existing.Timeout = legacy.Timeout
			}
			if existing.Kind == "" {
				existing.Kind = legacy.Kind
			}
			r.providers["openai"] = existing
		} else {
			r.providers["openai"] = legacy
		}
		r.legacy = "openai/" + legacy.Model
	}
	for role, binding := range cfg.Roles {
		r.roles[role] = binding
	}
	return r, nil
}

// Resolve returns the binding for a role. Roles plan and extract fall back to
// the legacy [llm] section so existing configurations keep working; all other
// roles require an explicit [roles] entry.
func (r *Registry) Resolve(role string) (Binding, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		return Binding{}, domain.E(domain.CodeConfig, "LLM role is empty")
	}
	binding, ok := r.roles[role]
	if !ok {
		if (role == "plan" || role == "extract") && r.legacy != "" {
			binding = r.legacy
		} else {
			return Binding{}, domain.E(domain.CodeConfig, "LLM role %q is not configured", role).
				WithHint("set [roles] %s = \"provider/model\"", role)
		}
	}
	providerID, model, ok := strings.Cut(binding, "/")
	if !ok || strings.TrimSpace(providerID) == "" || strings.TrimSpace(model) == "" {
		return Binding{}, domain.E(domain.CodeConfig,
			"role %s binding %q must be \"provider/model\"", role, binding)
	}
	providerID, model = strings.TrimSpace(providerID), strings.TrimSpace(model)
	provider, ok := r.providers[providerID]
	if !ok {
		return Binding{}, domain.E(domain.CodeConfig,
			"role %s names unknown provider %q", role, providerID).
			WithHint("add [providers.%s] or fix [roles] %s", providerID, role)
	}
	key, err := resolveCredential(provider, r.getenv)
	if err != nil {
		return Binding{}, err
	}
	if key != "" {
		obs.AddSecret(key)
	}
	timeout := provider.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	client, err := openaicompat.New(openaicompat.Options{
		Provider: provider.ID, BaseURL: provider.BaseURL, Model: model,
		APIKey: key, Timeout: timeout, Headers: provider.Headers,
	})
	if err != nil {
		return Binding{}, err
	}
	return Binding{Role: role, Provider: provider.ID, Model: model, LLM: client}, nil
}

// ProviderIDs returns the configured provider names in stable order.
func (r *Registry) ProviderIDs() []string {
	ids := make([]string, 0, len(r.providers))
	for id := range r.providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// HasRole reports whether a role is explicitly configured.
func (r *Registry) HasRole(role string) bool {
	_, ok := r.roles[role]
	return ok
}

func resolveCredential(provider Provider, getenv func(string) string) (string, error) {
	if provider.APIKeyEnv == "" {
		return "", nil
	}
	key := strings.TrimSpace(getenv(provider.APIKeyEnv))
	if key == "" {
		if provider.requireKey && !isLoopbackURL(provider.BaseURL) {
			return "", domain.E(domain.CodeConfig,
				"provider %s needs credentials but %s is not set", provider.ID, provider.APIKeyEnv).
				WithHint("export %s, or remove api_key_env for an unauthenticated local endpoint",
					provider.APIKeyEnv)
		}
		return "", nil
	}
	if strings.ContainsRune(key, 0) {
		return "", domain.E(domain.CodeConfig,
			"credential from %s contains NUL", provider.APIKeyEnv)
	}
	return key, nil
}

func validateProvider(id string, p config.ProviderConfig) error {
	if strings.TrimSpace(id) == "" {
		return domain.E(domain.CodeConfig, "provider name is empty")
	}
	if strings.TrimSpace(p.BaseURL) == "" {
		return domain.E(domain.CodeConfig, "provider %s has no base_url", id)
	}
	if kind := providerKind(p.Kind); kind != "openai-compatible" {
		return domain.E(domain.CodeConfig,
			"provider %s has unsupported kind %q", id, p.Kind)
	}
	return nil
}

func providerKind(kind string) string {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return "openai-compatible"
	}
	return kind
}

func timeoutMillis(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

func isLoopbackURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func copyStrings(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// explicitKey reports whether [llm] api_key_env was set by a user layer rather
// than by the built-in default. Missing default credentials stay non-fatal for
// backward compatibility with keyless local endpoints.
func explicitKey(cfg config.Config, sources map[string]string) bool {
	if strings.TrimSpace(cfg.LLM.APIKeyEnv) == "" {
		return false
	}
	source := ""
	if sources != nil {
		source = sources["llm.api_key_env"]
	}
	return source != "" && source != config.SourceDefault
}

// Describe is used by doctor and tests without exposing credentials.
func (b Binding) Describe() string {
	return fmt.Sprintf("%s (%s/%s)", b.Role, b.Provider, b.Model)
}
