package tokens

import "testing"

// Expected counts come from js-tiktoken (o200k_base), the former implementation.
func TestCountMatchesJS(t *testing.T) {
	for text, want := range jsCounts {
		if got := Count(text); got != want {
			t.Errorf("Count(%q) = %d, want %d", text, got, want)
		}
	}
}
