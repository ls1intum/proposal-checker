package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Text from the document or the provider must not reach the logs, also when
// the fix retry failed too and the error is wrapped.
func TestLogSafeDropsModelAndProviderText(t *testing.T) {
	const secret = "Confidential thesis sentence"
	var raw any
	_ = json.Unmarshal([]byte(`{"findings":[{"category":"`+secret+`"}]}`), &raw)
	_, verr := ValidateCheckOutput(raw)
	if verr == nil || !strings.Contains(verr.Error(), secret) {
		t.Fatalf("test setup: validation error should quote the value, got %v", verr)
	}
	cases := []error{
		&StructuredOutputError{Cause: verr},
		fmt.Errorf("check: %w", &StructuredOutputError{Cause: verr}),
		&APIError{Status: 400, Body: `{"error":{"message":"` + secret + `"}}`},
		&APIError{Status: 502, Body: secret},
		&ProviderError{Message: secret},
	}
	for _, err := range cases {
		got := LogSafe(err)
		if strings.Contains(got, secret) || got == "" {
			t.Errorf("LogSafe(%T) = %q", err, got)
		}
	}
	if !strings.Contains(LogSafe(&APIError{Status: 429}), "429") {
		t.Error("status code missing")
	}
	// The user-facing text is unchanged.
	if !strings.HasPrefix((&StructuredOutputError{Cause: verr}).Error(), "Failed to get valid structured output after retry: ") {
		t.Error("Error() text changed")
	}
}
