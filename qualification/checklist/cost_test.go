// Package checklist measures, with the real review code, the risk checklist a
// developer's first prompt gains from each qualification task's spec (#1722
// AC37: the checklist's added first-pass cost, in bytes, beside tokens).
package checklist

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/review"
)

type cost struct {
	Task  string `json:"task"`
	Items int    `json:"items"`
	Bytes int    `json:"bytes"`
	First string `json:"first_rule"`
}

func measure(spec string) cost {
	items := review.RiskChecklist(spec, nil)
	c := cost{Items: len(items)}
	if lines := review.RiskLines(items); lines != "" {
		c.Bytes = len("\n" + strings.TrimRight(lines, "\n") + "\n") // as the prompt adds it
		c.First = items[0].Rule
	}
	return c
}

// TestChecklistCost bounds the block for a sample spec, and with TRIAL_SPECS_DIR
// and TRIAL_CHECKLIST_OUT set it writes one row per spec file there.
func TestChecklistCost(t *testing.T) {
	sample := "**PM spec:** x\n- [ ] AC1. Existing tests still pass\n- [ ] AC2. `truncate_title(title, limit)` keeps at most `limit` UTF-8 bytes\n"
	c := measure(sample)
	if c.Items != 2 || c.Bytes == 0 || c.Bytes > review.RiskBlockMaxBytes+2 || !strings.Contains(c.First, "UTF-8 bytes") {
		t.Fatalf("sample checklist: %+v", c)
	}
	if got := measure("**PM spec:** no criteria here\n"); got.Bytes != 0 || got.Items != 0 {
		t.Fatalf("a spec without criteria added a checklist: %+v", got)
	}
	dir, out := os.Getenv("TRIAL_SPECS_DIR"), os.Getenv("TRIAL_CHECKLIST_OUT")
	if dir == "" || out == "" {
		return
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no specs in %s: %v", dir, err)
	}
	sort.Strings(files)
	var rows []cost
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		c := measure("**PM spec:** " + string(data))
		c.Task = strings.TrimSuffix(filepath.Base(f), ".md")
		rows = append(rows, c)
	}
	data, _ := json.MarshalIndent(rows, "", "  ")
	if err := os.WriteFile(out, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}
