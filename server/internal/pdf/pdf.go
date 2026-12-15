// Package pdf extracts text and renders pages with poppler-utils
// (pdfinfo, pdftotext, pdftoppm), and runs the preflight heuristics.
package pdf

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Extraction is the extracted text of a PDF.
type Extraction struct {
	Pages     []string
	FullText  string
	PageCount int
}

// Hash returns the SHA-256 hex digest used for duplicate detection.
func Hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func withTempFile(data []byte, fn func(dir, path string) error) error {
	dir, err := os.MkdirTemp("", "pdf-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "input.pdf")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return err
	}
	return fn(dir, p)
}

var pagesRe = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%s failed: %v %s", name, err, msg)
	}
	return out, nil
}

// Extract returns per-page text joined with "=== PAGE N ===" markers.
func Extract(ctx context.Context, data []byte) (*Extraction, error) {
	var ex Extraction
	err := withTempFile(data, func(_, p string) error {
		info, err := run(ctx, "pdfinfo", p)
		if err != nil {
			return err
		}
		m := pagesRe.FindSubmatch(info)
		if m == nil {
			return errors.New("pdfinfo: page count not found")
		}
		ex.PageCount, _ = strconv.Atoi(string(m[1]))
		text, err := run(ctx, "pdftotext", "-enc", "UTF-8", p, "-")
		if err != nil {
			return err
		}
		parts := strings.Split(string(text), "\f")
		for i := 0; i < ex.PageCount && i < len(parts); i++ {
			ex.Pages = append(ex.Pages, strings.TrimRight(parts[i], "\n"))
		}
		if len(ex.Pages) == 0 {
			ex.Pages = []string{strings.TrimSpace(string(text))}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	blocks := make([]string, len(ex.Pages))
	for i, t := range ex.Pages {
		blocks[i] = fmt.Sprintf("=== PAGE %d ===\n%s", i+1, t)
	}
	ex.FullText = strings.Join(blocks, "\n\n")
	return &ex, nil
}

// RenderedPage is one PNG page.
type RenderedPage struct {
	Number int
	PNG    []byte
}

// Render renders all pages as PNG at 200 dpi.
func Render(ctx context.Context, data []byte) ([]RenderedPage, error) {
	var pages []RenderedPage
	err := withTempFile(data, func(dir, p string) error {
		if _, err := run(ctx, "pdftoppm", "-png", "-r", "200", p, filepath.Join(dir, "page")); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		var names []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "page-") && strings.HasSuffix(e.Name(), ".png") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			num, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(n, "page-"), ".png"))
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil {
				return err
			}
			pages = append(pages, RenderedPage{Number: num, PNG: b})
		}
		return nil
	})
	return pages, err
}
