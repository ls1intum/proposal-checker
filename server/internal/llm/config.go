package llm

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Defaults (port of src/lib/llm/provider-config.ts).
const (
	DefaultCloudInstructorModel = "gpt-6.1-sol"
	DefaultCloudStudentModel    = "gpt-6-luna"
	AzureV1APIVersion           = "preview"
	DefaultLogosBaseURL         = "https://logos.aet.cit.tum.de/v1"
	DefaultLogosModel           = "Qwen/Qwen3.8-27B"
	DefaultMorpheusBaseURL      = "https://morpheus.cit.tum.de/api/v1"
	DefaultMorpheusModel        = "cyankiwi/Qwen3.8-Flash-Next-AWQ-INT4"
)

// Providers lists the provider ids.
var Providers = []string{"cloud", "logos-local", "morpheus"}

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
	Provider        string
	APIKey          string
	BaseURL         string
	AzureAPIVersion string // set only for Azure hosts
	Model           string
}

// Env is the environment lookup.
type Env map[string]string

func (e Env) get(k string) string { return strings.TrimSpace(e[k]) }

var openWeight = map[string]struct{ prefix, baseURL, model string }{
	"logos-local": {"LOGOS_LLM", DefaultLogosBaseURL, DefaultLogosModel},
	"morpheus":    {"MORPHEUS_LLM", DefaultMorpheusBaseURL, DefaultMorpheusModel},
}

var azureSuffixes = []string{".openai.azure.com", ".cognitiveservices.azure.com", ".services.ai.azure.com"}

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

// IsAzureHost reports whether the URL host is an Azure OpenAI host.
func IsAzureHost(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, s := range azureSuffixes {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	return false
}

var trailingSlashes = regexp.MustCompile(`/+$`)

// AzureV1BaseURL normalizes an Azure resource endpoint to .../openai/v1.
func AzureV1BaseURL(endpoint string) (string, error) {
	trimmed := trailingSlashes.ReplaceAllString(strings.TrimSpace(endpoint), "")
	if trimmed == "" {
		return "", &ConfigError{"cloud", "CLOUD_LLM_BASE_URL is missing"}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", &ConfigError{"cloud", "CLOUD_LLM_BASE_URL is not a valid URL"}
	}
	if u.Scheme != "https" {
		return "", &ConfigError{"cloud", "CLOUD_LLM_BASE_URL must use HTTPS"}
	}
	p := trailingSlashes.ReplaceAllString(u.Path, "")
	if p != "" && p != "/openai/v1" {
		return "", &ConfigError{"cloud", "An Azure CLOUD_LLM_BASE_URL must be the resource endpoint or end in /openai/v1"}
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = "/openai/v1", "", "", ""
	return strings.TrimSuffix(u.String(), "/"), nil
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

// GetProviderConfig resolves a provider. For cloud, role (if set) enforces the model allowlist.
func GetProviderConfig(provider string, env Env, role, model string) (*ProviderConfig, error) {
	if provider == "cloud" {
		rawBase, err := required(env, provider, "CLOUD_LLM_BASE_URL")
		if err != nil {
			return nil, err
		}
		key, err := required(env, provider, "CLOUD_LLM_API_KEY")
		if err != nil {
			return nil, err
		}
		cfg := &ProviderConfig{Provider: provider, APIKey: key}
		if IsAzureHost(rawBase) {
			if cfg.BaseURL, err = AzureV1BaseURL(rawBase); err != nil {
				return nil, err
			}
			v := env.get("CLOUD_LLM_API_VERSION")
			if v == "" {
				v = AzureV1APIVersion
			}
			if v != "preview" && v != "v1" {
				return nil, &ConfigError{"cloud", "CLOUD_LLM_API_VERSION must be preview or v1 for the /openai/v1 endpoint"}
			}
			cfg.AzureAPIVersion = v
		} else if cfg.BaseURL, err = normalizedBaseURL(rawBase, provider, "CLOUD_LLM_BASE_URL"); err != nil {
			return nil, err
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
	d, ok := openWeight[provider]
	if !ok {
		return nil, &ConfigError{provider, "unknown provider " + provider}
	}
	key, err := required(env, provider, d.prefix+"_API_KEY")
	if err != nil {
		return nil, err
	}
	baseName := d.prefix + "_BASE_URL"
	rawBase := env.get(baseName)
	if rawBase == "" {
		rawBase = d.baseURL
	}
	base, err := normalizedBaseURL(rawBase, provider, baseName)
	if err != nil {
		return nil, err
	}
	m := env.get(d.prefix + "_MODEL")
	if m == "" {
		m = d.model
	}
	return &ProviderConfig{Provider: provider, APIKey: key, BaseURL: base, Model: m}, nil
}

// GetStoredReviewProviderConfig resolves the provider for a retry or new version.
func GetStoredReviewProviderConfig(provider, role string, stored *string, env Env) (*ProviderConfig, error) {
	if provider == "cloud" {
		return GetProviderConfig(provider, env, role, ResolveStoredCloudModel(role, stored, env))
	}
	return GetProviderConfig(provider, env, "", "")
}
