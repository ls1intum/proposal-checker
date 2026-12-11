// Package tokens counts tokens with the o200k_base encoding (port of src/lib/llm/tokens.ts).
// The encoding file is embedded (sha256 446a9538...a2d, as published by OpenAI) so no
// network access is needed at runtime.
package tokens

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/base64"
	"strconv"
	"strings"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

//go:embed o200k_base.tiktoken.gz
var o200kGz []byte

type loader struct{}

func (loader) LoadTiktokenBpe(string) (map[string]int, error) {
	zr, err := gzip.NewReader(bytes.NewReader(o200kGz))
	if err != nil {
		return nil, err
	}
	ranks := make(map[string]int, 200000)
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		parts := strings.Fields(sc.Text())
		if len(parts) != 2 {
			continue
		}
		tok, err := base64.StdEncoding.DecodeString(parts[0])
		if err != nil {
			return nil, err
		}
		r, err := strconv.Atoi(parts[1])
		if err != nil {
			return nil, err
		}
		ranks[string(tok)] = r
	}
	return ranks, sc.Err()
}

var (
	once sync.Once
	enc  *tiktoken.Tiktoken
	err  error
)

// Count returns the number of o200k_base tokens in text (0 if the encoder failed to load).
func Count(text string) int {
	once.Do(func() {
		tiktoken.SetBpeLoader(loader{})
		enc, err = tiktoken.GetEncoding("o200k_base")
	})
	if err != nil {
		return 0
	}
	return len(enc.Encode(text, nil, nil))
}
