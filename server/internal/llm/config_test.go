package llm

import (
	"reflect"
	"strings"
	"testing"
)

// Ported from tests/provider-config.test.mjs (former TypeScript implementation).

var logosCloud = Env{"LOGOS_LLM_BASE_URL": "https://logos.aet.cit.tum.de/v1/", "LOGOS_LLM_API_KEY": "test-key"}

func mustErr(t *testing.T, err error, sub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("want error containing %q, got %v", sub, err)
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
	// Both providers share the one Logos key and base URL.
	logos, err := GetProviderConfig("logos-local", logosCloud, "", "")
	if err != nil || logos.APIKey != got.APIKey || logos.BaseURL != got.BaseURL {
		t.Fatalf("shared connection: %+v %+v %v", got, logos, err)
	}
	// Settings of the removed separate cloud connection are ignored.
	_, err = GetProviderConfig("cloud", Env{"CLOUD_LLM_API_KEY": "k", "CLOUD_LLM_BASE_URL": "https://example.openai.azure.com/"}, "admin", "")
	mustErr(t, err, "LOGOS_LLM_API_KEY is missing")
}

func TestOpenWeightConfigs(t *testing.T) {
	logos, err := GetProviderConfig("logos-local", Env{"LOGOS_LLM_API_KEY": "logos-key"}, "", "")
	if err != nil || !reflect.DeepEqual(logos, &ProviderConfig{Provider: "logos-local", APIKey: "logos-key", BaseURL: DefaultLogosBaseURL, Model: DefaultLogosModel}) || logos.Model != "Qwen/Qwen3.8-27B" {
		t.Fatalf("logos %+v %v", logos, err)
	}
	env := Env{"LOGOS_LLM_API_KEY": "k"}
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
	_, err = GetProviderConfig("cloud", Env{"LOGOS_LLM_API_KEY": "k", "LOGOS_LLM_BASE_URL": "http://insecure/v1"}, "admin", "")
	mustErr(t, err, "LOGOS_LLM_BASE_URL must be a valid HTTPS URL")
}

func TestMissingSettings(t *testing.T) {
	_, err := GetProviderConfig("cloud", Env{"LOGOS_LLM_BASE_URL": "https://logos.aet.cit.tum.de/v1"}, "", "")
	mustErr(t, err, "LOGOS_LLM_API_KEY is missing")
	c, err := GetProviderConfig("cloud", Env{"LOGOS_LLM_API_KEY": "k"}, "", "")
	if err != nil || c.BaseURL != DefaultLogosBaseURL {
		t.Fatalf("default base URL %+v %v", c, err)
	}
	_, err = GetProviderConfig("logos-local", Env{}, "", "")
	mustErr(t, err, "LOGOS_LLM_API_KEY is missing")
	// Morpheus was removed; old reviews may still name it.
	if IsProvider("morpheus") {
		t.Fatal("morpheus must not be a provider")
	}
	_, err = GetProviderConfig("morpheus", Env{"LOGOS_LLM_API_KEY": "k", "MORPHEUS_LLM_API_KEY": "k"}, "", "")
	mustErr(t, err, "unknown provider morpheus")
}
