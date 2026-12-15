package llm

import (
	"fmt"
	"net/url"
	"strings"
)

// Defaults (port of src/lib/llm/provider-config.ts).
const (
	DefaultCloudInstructorModel = "gpt-6.1-sol"
	DefaultCloudStudentModel    = "gpt-6-luna"
	DefaultLogosBaseURL         = "https://logos.aet.cit.tum.de/v1"
	DefaultLogosModel           = "Qwen/Qwen3.8-27B"
)

// Providers lists the provider ids. Both run through the Logos gateway with
// one key (LOGOS_LLM_API_KEY): "cloud" uses the hosted GPT models over the
// Responses API, "logos-local" the open-weight model over chat completions.
var Providers = []string{"cloud", "logos-local"}

// IsProvider reports whether s is a known provider.
func IsProvider(s string) bool {
	for _, p := range Providers {
		if p == s {
			return true
		}
	}
	return false
}

// ConfigError mirrors ProviderConfigurationError.
type ConfigError struct {
	Provider string
	Msg      string
}

func (e *ConfigError) Error() string { return e.Msg }

// ProviderConfig is the resolved configuration of one provider.
type ProviderConfig struct {
	Provider string
	APIKey   string
	BaseURL  string
	Model    string
}

// Env is the environment lookup.
type Env map[string]string

func (e Env) get(k string) string { return strings.TrimSpace(e[k]) }

func studentModel(env Env) string {
	if v := env.get("CLOUD_LLM_STUDENT_MODEL"); v != "" {
		return v
	}
	return DefaultCloudStudentModel
}

// CloudModelsForRole returns the cloud models a role may select, default first.
func CloudModelsForRole(role string, env Env) []string {
	luna := studentModel(env)
	if role == "student" {
		return []string{luna}
	}
	sol := env.get("CLOUD_LLM_INSTRUCTOR_MODEL")
	if sol == "" {
		sol = DefaultCloudInstructorModel
	}
	if sol == luna {
		return []string{sol}
	}
	return []string{sol, luna}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ResolveCloudModelForRole checks a requested model against the role allowlist.
func ResolveCloudModelForRole(role, requested string, env Env) (string, error) {
	allowed := CloudModelsForRole(role, env)
	requested = strings.TrimSpace(requested)
	if requested != "" && !contains(allowed, requested) {
		return "", &ConfigError{"cloud", fmt.Sprintf("Cloud model %s is not allowed for role %s", requested, role)}
	}
	if requested != "" {
		return requested, nil
	}
	return allowed[0], nil
}

// ResolveStoredCloudModel keeps a stored model if still allowed, else the role default.
func ResolveStoredCloudModel(role string, stored *string, env Env) string {
	allowed := CloudModelsForRole(role, env)
	if stored != nil {
		if s := strings.TrimSpace(*stored); s != "" && contains(allowed, s) {
			return s
		}
	}
	return allowed[0]
}

// CloudReasoningEffort uses max for the student model and high otherwise.
func CloudReasoningEffort(model string, env Env) string {
	if model == studentModel(env) {
		return "max"
	}
	return "high"
}

func required(env Env, provider, name string) (string, error) {
	v := env.get(name)
	if v == "" {
		return "", &ConfigError{provider, name + " is missing"}
	}
	return v, nil
}

func normalizedBaseURL(raw, provider, name string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", &ConfigError{provider, name + " must be a valid HTTPS URL"}
	}
	s := u.String()
	if u.Path == "" && u.RawQuery == "" && u.Fragment == "" {
		s += "/"
	}
	return strings.TrimSuffix(s, "/"), nil
}

// logosConnection returns the Logos key and base URL shared by all providers.
func logosConnection(env Env, provider string) (key, base string, err error) {
	if key, err = required(env, provider, "LOGOS_LLM_API_KEY"); err != nil {
		return "", "", err
	}
	rawBase := env.get("LOGOS_LLM_BASE_URL")
	if rawBase == "" {
		rawBase = DefaultLogosBaseURL
	}
	if base, err = normalizedBaseURL(rawBase, provider, "LOGOS_LLM_BASE_URL"); err != nil {
		return "", "", err
	}
	return key, base, nil
}

// GetProviderConfig resolves a provider. For cloud, role (if set) enforces the model allowlist.
func GetProviderConfig(provider string, env Env, role, model string) (*ProviderConfig, error) {
	if !IsProvider(provider) {
		return nil, &ConfigError{provider, "unknown provider " + provider}
	}
	key, base, err := logosConnection(env, provider)
	if err != nil {
		return nil, err
	}
	cfg := &ProviderConfig{Provider: provider, APIKey: key, BaseURL: base}
	if provider == "logos-local" {
		if cfg.Model = env.get("LOGOS_LLM_MODEL"); cfg.Model == "" {
			cfg.Model = DefaultLogosModel
		}
		return cfg, nil
	}
	switch {
	case role != "":
		if cfg.Model, err = ResolveCloudModelForRole(role, model, env); err != nil {
			return nil, err
		}
	case strings.TrimSpace(model) != "":
		cfg.Model = strings.TrimSpace(model)
	case env.get("CLOUD_LLM_INSTRUCTOR_MODEL") != "":
		cfg.Model = env.get("CLOUD_LLM_INSTRUCTOR_MODEL")
	default:
		cfg.Model = DefaultCloudInstructorModel
	}
	return cfg, nil
}

// GetStoredReviewProviderConfig resolves the provider for a retry or new version.
func GetStoredReviewProviderConfig(provider, role string, stored *string, env Env) (*ProviderConfig, error) {
	if provider == "cloud" {
		return GetProviderConfig(provider, env, role, ResolveStoredCloudModel(role, stored, env))
	}
	return GetProviderConfig(provider, env, "", "")
}
