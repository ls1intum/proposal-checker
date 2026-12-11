package llm

import (
	"reflect"
	"strings"
	"testing"
)

// Ported from tests/provider-config.test.mjs (former TypeScript implementation).

var logosCloud = Env{"CLOUD_LLM_BASE_URL": "https://logos.aet.cit.tum.de/v1/", "CLOUD_LLM_API_KEY": "test-key"}
var azureCloud = Env{"CLOUD_LLM_BASE_URL": "https://example.openai.azure.com/", "CLOUD_LLM_API_KEY": "test-key"}

func mustErr(t *testing.T, err error, sub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("want error containing %q, got %v", sub, err)
	}
}

func TestAzureBaseURL(t *testing.T) {
	for _, in := range []string{"https://example.openai.azure.com", "https://example.openai.azure.com/", "https://example.openai.azure.com/openai/v1/"} {
		got, err := AzureV1BaseURL(in)
		if err != nil || got != "https://example.openai.azure.com/openai/v1" {
			t.Fatalf("%s -> %s %v", in, got, err)
		}
	}
	_, err := AzureV1BaseURL("example.openai.azure.com")
	if _, ok := err.(*ConfigError); !ok {
		t.Fatalf("want ConfigError, got %v", err)
	}
	_, err = AzureV1BaseURL("http://example.openai.azure.com")
	mustErr(t, err, "must use HTTPS")
	_, err = AzureV1BaseURL("https://example.openai.azure.com/unexpected")
	mustErr(t, err, "resource endpoint")
}

func TestIsAzureHost(t *testing.T) {
	cases := map[string]bool{
		"https://example.openai.azure.com/": true, "https://example.cognitiveservices.azure.com": true,
		"https://logos.aet.cit.tum.de/v1": false, "https://openai.azure.com.evil.example/v1": false, "not a url": false,
	}
	for in, want := range cases {
		if IsAzureHost(in) != want {
			t.Errorf("IsAzureHost(%q) != %v", in, want)
		}
	}
}

func TestCloudModelsForRole(t *testing.T) {
	if DefaultCloudInstructorModel != "gpt-6.1-sol" || DefaultCloudStudentModel != "gpt-6-luna" {
		t.Fatal("defaults changed")
	}
	if CloudModelsForRole("admin", Env{})[0] != DefaultCloudInstructorModel || CloudModelsForRole("phd", Env{})[0] != DefaultCloudInstructorModel {
		t.Fatal("instructor default")
	}
	if CloudModelsForRole("student", Env{"CLOUD_LLM_STUDENT_MODEL": "student-custom"})[0] != "student-custom" {
		t.Fatal("student override")
	}
	if !reflect.DeepEqual(CloudModelsForRole("admin", Env{}), []string{DefaultCloudInstructorModel, DefaultCloudStudentModel}) ||
		!reflect.DeepEqual(CloudModelsForRole("student", Env{}), []string{DefaultCloudStudentModel}) {
		t.Fatal("allowlists")
	}
}

func TestResolveModels(t *testing.T) {
	if m, err := ResolveCloudModelForRole("phd", DefaultCloudStudentModel, Env{}); err != nil || m != DefaultCloudStudentModel {
		t.Fatal(m, err)
	}
	_, err := ResolveCloudModelForRole("student", DefaultCloudInstructorModel, Env{})
	mustErr(t, err, "not allowed for role student")
	_, err = ResolveCloudModelForRole("admin", "gpt-anything-else", Env{})
	mustErr(t, err, "not allowed for role admin")
	_, err = GetProviderConfig("cloud", logosCloud, "student", DefaultCloudInstructorModel)
	mustErr(t, err, "not allowed for role student")

	s := func(v string) *string { return &v }
	if ResolveStoredCloudModel("admin", s("gpt-5.6-sol"), Env{}) != DefaultCloudInstructorModel ||
		ResolveStoredCloudModel("student", s("gpt-5.6-luna"), Env{}) != DefaultCloudStudentModel ||
		ResolveStoredCloudModel("phd", nil, Env{}) != DefaultCloudInstructorModel ||
		ResolveStoredCloudModel("phd", s(DefaultCloudStudentModel), Env{}) != DefaultCloudStudentModel ||
		ResolveStoredCloudModel("student", s(DefaultCloudInstructorModel), Env{}) != DefaultCloudStudentModel {
		t.Fatal("stored model fallback")
	}
	cfg, err := GetStoredReviewProviderConfig("cloud", "admin", s("gpt-5.6-sol"), logosCloud)
	if err != nil || cfg.Model != DefaultCloudInstructorModel {
		t.Fatal(cfg, err)
	}
	if CloudReasoningEffort(DefaultCloudStudentModel, Env{}) != "max" || CloudReasoningEffort(DefaultCloudInstructorModel, Env{}) != "high" {
		t.Fatal("reasoning effort")
	}
}

func TestCloudConfigs(t *testing.T) {
	got, err := GetProviderConfig("cloud", logosCloud, "student", "")
	want := &ProviderConfig{Provider: "cloud", APIKey: "test-key", BaseURL: "https://logos.aet.cit.tum.de/v1", Model: DefaultCloudStudentModel}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("logos: %+v %v", got, err)
	}
	got, err = GetProviderConfig("cloud", azureCloud, "student", "")
	want = &ProviderConfig{Provider: "cloud", APIKey: "test-key", BaseURL: "https://example.openai.azure.com/openai/v1", AzureAPIVersion: AzureV1APIVersion, Model: DefaultCloudStudentModel}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("azure: %+v %v", got, err)
	}
	env := Env{"CLOUD_LLM_API_VERSION": "2025-04-01-preview"}
	for k, v := range azureCloud {
		env[k] = v
	}
	_, err = GetProviderConfig("cloud", env, "admin", "")
	mustErr(t, err, "must be preview or v1")
}

func TestOpenWeightConfigs(t *testing.T) {
	logos, err := GetProviderConfig("logos-local", Env{"LOGOS_LLM_API_KEY": "logos-key"}, "", "")
	if err != nil || !reflect.DeepEqual(logos, &ProviderConfig{Provider: "logos-local", APIKey: "logos-key", BaseURL: DefaultLogosBaseURL, Model: DefaultLogosModel}) || logos.Model != "Qwen/Qwen3.8-27B" {
		t.Fatalf("logos %+v %v", logos, err)
	}
	m, err := GetProviderConfig("morpheus", Env{"MORPHEUS_LLM_API_KEY": "morpheus-key"}, "", "")
	if err != nil || !reflect.DeepEqual(m, &ProviderConfig{Provider: "morpheus", APIKey: "morpheus-key", BaseURL: DefaultMorpheusBaseURL, Model: DefaultMorpheusModel}) {
		t.Fatalf("morpheus %+v %v", m, err)
	}
	env := Env{"LOGOS_LLM_API_KEY": "k", "MORPHEUS_LLM_API_KEY": "k"}
	if c, _ := GetProviderConfig("logos-local", env, "student", "gpt-6.1-sol"); c.Model != DefaultLogosModel {
		t.Fatal("client model must be ignored")
	}
	s := "openai/gpt-oss-120b"
	if c, _ := GetStoredReviewProviderConfig("logos-local", "student", &s, env); c.Model != DefaultLogosModel {
		t.Fatal("stored model must be ignored")
	}
	c, err := GetProviderConfig("logos-local", Env{"LOGOS_LLM_API_KEY": "k", "LOGOS_LLM_BASE_URL": "https://llm.example/v1/", "LOGOS_LLM_MODEL": "openai/gpt-oss-120b"}, "", "")
	if err != nil || c.BaseURL != "https://llm.example/v1" || c.Model != "openai/gpt-oss-120b" {
		t.Fatalf("override %+v %v", c, err)
	}
	_, err = GetProviderConfig("morpheus", Env{"MORPHEUS_LLM_API_KEY": "k", "MORPHEUS_LLM_BASE_URL": "http://insecure/v1"}, "", "")
	mustErr(t, err, "MORPHEUS_LLM_BASE_URL must be a valid HTTPS URL")
}

func TestMissingSettings(t *testing.T) {
	_, err := GetProviderConfig("cloud", Env{"CLOUD_LLM_BASE_URL": "https://logos.aet.cit.tum.de/v1"}, "", "")
	mustErr(t, err, "CLOUD_LLM_API_KEY is missing")
	_, err = GetProviderConfig("cloud", Env{"CLOUD_LLM_API_KEY": "k"}, "", "")
	mustErr(t, err, "CLOUD_LLM_BASE_URL is missing")
	_, err = GetProviderConfig("logos-local", Env{}, "", "")
	mustErr(t, err, "LOGOS_LLM_API_KEY is missing")
	_, err = GetProviderConfig("morpheus", Env{}, "", "")
	mustErr(t, err, "MORPHEUS_LLM_API_KEY is missing")
}
