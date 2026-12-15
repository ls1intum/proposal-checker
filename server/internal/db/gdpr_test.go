package db

import "testing"

func TestJSTimestamps(t *testing.T) {
	in := `[{"id":"x","created_at":"2026-12-11T22:28:16.071978+00:00","b":"2026-12-11T23:28:16+01:00","note":"2026-12-11"}]`
	want := `[{"id":"x","created_at":"2026-12-11T22:28:16.071Z","b":"2026-12-11T22:28:16.000Z","note":"2026-12-11"}]`
	if got := string(jsTimestamps([]byte(in))); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
