package config

import "testing"

func TestWithSSL(t *testing.T) {
	cases := []struct {
		url  string
		ssl  bool
		want string
	}{
		{"postgres://u@h/db", false, "postgres://u@h/db"},
		{"postgres://u@h/db", true, "postgres://u@h/db?sslmode=verify-full"},
		{"postgres://u@h/db?x=1", true, "postgres://u@h/db?x=1&sslmode=verify-full"},
		{"postgres://u@h/db?sslmode=disable", true, "postgres://u@h/db?sslmode=disable"},
	}
	for _, c := range cases {
		if got := withSSL(c.url, c.ssl); got != c.want {
			t.Errorf("withSSL(%q, %v) = %q, want %q", c.url, c.ssl, got, c.want)
		}
	}
}
