package llm

import (
	"encoding/json"
	"os"
	"testing"
)

// expected-prompts.json was generated from the former TypeScript getCheckGroupPrompts().
func TestPromptsMatchFormerServer(t *testing.T) {
	b, err := os.ReadFile("testdata/expected-prompts.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]string
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"proposal", "thesis"} {
		got := CheckGroupPrompts(mode)
		if len(got) != len(want[mode]) {
			t.Fatalf("%s: %d prompts, want %d", mode, len(got), len(want[mode]))
		}
		for g, p := range want[mode] {
			if got[g] != p {
				t.Errorf("%s/%s differs", mode, g)
			}
		}
	}
}
