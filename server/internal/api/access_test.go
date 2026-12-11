package api

import (
	"testing"

	"github.com/ls1intum/proposal-checker/server/internal/db"
)

func rev(user string, student, supervisor string) *db.ReviewRow {
	r := &db.ReviewRow{UserID: user}
	if student != "" {
		r.StudentID, r.SupervisorID = &student, &supervisor
	}
	return r
}

func TestReadersCovered(t *testing.T) {
	cases := []struct {
		name     string
		r, prev  *db.ReviewRow
		expected bool
	}{
		{"same owner", rev("s", "", ""), rev("s", "", ""), true},
		{"other owner", rev("a", "", ""), rev("b", "", ""), false},
		// Version 1 by the student with the supervisor assigned, version 2 by the supervisor.
		{"supervisor uploads the next version", rev("p", "s", "p"), rev("s", "s", "p"), true},
		// A supervisor's uploads for two different students must not mix.
		{"same supervisor, other student", rev("p", "b", "p"), rev("p", "a", "p"), false},
		// A new reader (supervisor assigned later) could not read the older version.
		{"reader added later", rev("s", "s", "p"), rev("s", "", ""), false},
		{"missing previous", rev("s", "", ""), nil, false},
	}
	for _, c := range cases {
		if got := readersCovered(c.r, c.prev); got != c.expected {
			t.Errorf("%s: got %v, want %v", c.name, got, c.expected)
		}
	}
}

func TestSameDocument(t *testing.T) {
	cases := []struct {
		name     string
		r, prev  *db.ReviewRow
		expected bool
	}{
		{"supervisor uploads the student's next version", rev("p", "s", "p"), rev("s", "s", "p"), true},
		// The supervisor can read both, but the earlier file is the student's.
		{"supervisor's own file after a student's file", rev("p", "", ""), rev("p", "s", "p"), false},
		{"same supervisor, other student", rev("p", "b", "p"), rev("p", "a", "p"), false},
		{"same owner", rev("s", "", ""), rev("s", "", ""), true},
	}
	for _, c := range cases {
		if got := sameDocument(c.r, c.prev); got != c.expected {
			t.Errorf("%s: got %v, want %v", c.name, got, c.expected)
		}
	}
}
