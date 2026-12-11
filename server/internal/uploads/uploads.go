// Package uploads stores uploaded PDFs on disk (port of src/lib/uploads.ts).
package uploads

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MaxFileAge is how long PDFs are kept for retries.
const MaxFileAge = 24 * time.Hour

// Store is the upload directory.
type Store struct{ dir string }

// New creates the directory and resolves its real path.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		return nil, err
	}
	return &Store{dir: abs}, nil
}

// Dir returns the resolved directory.
func (s *Store) Dir() string { return s.dir }

var unsafeID = regexp.MustCompile(`[^a-zA-Z0-9-]`)

// ValidatePath checks that p lies inside the upload directory.
func (s *Store) ValidatePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(abs, s.dir+string(filepath.Separator)) && abs != s.dir {
		return "", errors.New("Invalid file path: outside upload directory")
	}
	return abs, nil
}

// Save writes the PDF as <id>.pdf and returns its path.
func (s *Store) Save(id string, data []byte) (string, error) {
	p := filepath.Join(s.dir, unsafeID.ReplaceAllString(id, "")+".pdf")
	return p, os.WriteFile(p, data, 0o640)
}

// Read returns the PDF at a stored path, or nil if it no longer exists.
func (s *Store) Read(p string) ([]byte, error) {
	v, err := s.ValidatePath(p)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(v)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// Delete removes a stored PDF and its page directory. Missing files are not an error.
func (s *Store) Delete(p string) error {
	v, err := s.ValidatePath(p)
	if err != nil {
		return err
	}
	if err := os.Remove(v); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.RemoveAll(strings.TrimSuffix(v, ".pdf") + "-pages")
	return nil
}

// Cleanup deletes PDFs and page directories older than MaxFileAge.
func (s *Store) Cleanup() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		slog.Error("upload cleanup failed", "error", err)
		return
	}
	cleaned := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) <= MaxFileAge {
			continue
		}
		p := filepath.Join(s.dir, e.Name())
		switch {
		case strings.HasSuffix(e.Name(), ".pdf"):
			if os.Remove(p) == nil {
				cleaned++
			}
		case strings.HasSuffix(e.Name(), "-pages") && e.IsDir():
			if os.RemoveAll(p) == nil {
				cleaned++
			}
		}
	}
	if cleaned > 0 {
		slog.Info("cleaned up expired PDF files", "count", cleaned)
	}
}
