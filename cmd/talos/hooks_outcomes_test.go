package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/projectmap"
)

func TestHookTitleCacheExpiry(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"github","repo":"owner/project"}}`)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("TALOS_NOW", "1700000000")
	cfg, code := loadConfig(t.Context(), os.Environ(), io.Discard, true)
	if code != 0 {
		t.Fatalf("config: %d", code)
	}
	project, err := projectmap.Resolve(t.Context(), dir, os.Environ(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := promptFile(t, dir, "talos/meta/owner%2Fproject.issue.7", "old title\n")
	for _, age := range []time.Duration{6*time.Hour - time.Second, 6 * time.Hour} {
		stamp := time.Unix(1700000000, 0).Add(-age)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		project.RefreshTitle(t.Context(), 7, func(context.Context, int) (string, error) { return "updated title", nil })
		title, err := os.ReadFile(path)
		if err != nil || (string(title) == "updated title\n") != (age == 6*time.Hour) {
			t.Fatalf("age=%s: %q, %v", age, title, err)
		}
	}
}

func TestHookFindingsAndScheduledJudge(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file","repo":"owner/project"}}`)
	t.Setenv("TALOS_DISPATCH_SHA", "")
	prev := promptFile(t, dir, "prev", "- [Important] x.go:1 — missing validation\n")
	now := promptFile(t, dir, "current", "- [Important] x.go:8 — still missing validation\n")
	reply := promptFile(t, dir, "replies", "FINDING x.go:1 fixed test-gap: added tests\n")
	var diag bytes.Buffer
	args := []string{"finding_outcome", "security", "2", "--pr", "3", "--prev-file", prev, "--now-file", now, "--reply-file", reply}
	if code := runHooks(t.Context(), args, nil, io.Discard, &diag); code != 0 {
		t.Fatalf("findings: %d %s", code, &diag)
	}
	args = []string{"score_event", "2", "--pr", "3", "--scorer", "safety", "--label", "pass", "--score", "0.8", "--pass-score", "0.8", "--runner", "claude", "--model", "fast", "--stage", "security", "--quality-batch", strings.Repeat("a", 32), "--judge-usage"}
	in := strings.NewReader("diagnostic\ntalos:usage runner=claude tokens=3 input=2 output=1 cache_write=0 cache_read=null\ntalos:usage runner=codex tokens=4 input=2 output=2 cache_write=0 cache_read=0\n")
	if code := runHooks(t.Context(), args, in, io.Discard, &diag); code != 0 {
		t.Fatalf("score: %d %s", code, &diag)
	}
	rows, _, err := events.Read(filepath.Join(dir, ".git", events.DefaultPath))
	if err != nil || len(rows) != 2 {
		t.Fatalf("receipts: %v %v", rows, err)
	}
	if rows[0]["outcome"] != "unclassified" || rows[0]["cause"] != "test-gap" {
		t.Fatalf("unverified fix: %v", rows[0])
	}
	score := rows[1]
	total, _ := score.Int("judge_tokens")
	if _, reported := score["judge_cache_read_tokens"]; reported || total != 7 || score["pass"] != true || score["runner"] != "codex" || score["model"] != nil {
		t.Fatalf("judge: %v", score)
	}
}
