package llm

import (
	"errors"
	"fmt"
	"strings"
)

// StructuredOutputError is returned when the model gave no valid JSON even
// after the fix retry. Error() keeps the former text (shown to the user and
// stored with the review); LogSafe logs only the kind of problem.
type StructuredOutputError struct{ Cause error }

func (e *StructuredOutputError) Error() string {
	return "Failed to get valid structured output after retry: " + e.Cause.Error()
}

func (e *StructuredOutputError) Unwrap() error { return e.Cause }

// ProviderError is an error message sent by the provider inside a stream.
type ProviderError struct{ Message string }

func (e *ProviderError) Error() string { return e.Message }

// LogSafe describes err for the logs without text that may come from the
// model or the provider: model output can quote the document, and provider
// messages can echo the request. Our own error texts are kept.
func LogSafe(err error) string {
	if err == nil {
		return ""
	}
	var so *StructuredOutputError
	if errors.As(err, &so) {
		return "no valid structured output after retry: " + LogSafe(so.Cause)
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		return "invalid model output: " + strings.Join(ve.LogSummary(), ", ")
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return fmt.Sprintf("provider returned HTTP %d", ae.Status)
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return "provider reported an error in the stream"
	}
	return err.Error()
}
