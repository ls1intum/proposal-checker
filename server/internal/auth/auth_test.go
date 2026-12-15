package auth

import "testing"

func TestSafeReturn(t *testing.T) {
	cases := map[string]string{
		"":                 "/",
		"/reviews":         "/reviews",
		"/review/abc?x=1":  "/review/abc?x=1",
		"//evil.example":   "/",
		"https://evil":     "/",
		"/\\evil":          "/",
		"/\t/evil.example": "/",
		"/\n/evil.example": "/",
		"evil":             "/",
	}
	for in, want := range cases {
		if got := safeReturn(in); got != want {
			t.Errorf("safeReturn(%q) = %q, want %q", in, got, want)
		}
	}
}
