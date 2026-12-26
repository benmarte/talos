package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func usageFixture(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Append after the snapshot was taken but before Display starts Watch.
type followWriter struct {
	path   string
	cancel context.CancelFunc
	bytes.Buffer
}

func (w *followWriter) Write(p []byte) (int, error) {
	if w.Len() == 0 {
		f, err := os.OpenFile(w.path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return 0, err
		}
		_, err = io.WriteString(f, "3}\n{\"issue\":2,\"id\":4}\n")
		f.Close()
		if err != nil {
			return 0, err
		}
	} else {
		w.cancel()
	}
	return w.Buffer.Write(p)
}

func TestDisplayFollowHandoff(t *testing.T) {
	path := usageFixture(t, t.TempDir(), "log", "bad\n"+`{"issue":1,"id":1}
{"issue":1,"id":2}
{"issue":2,"id":9}
{"issue":1,"id":`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	out := &followWriter{path: path, cancel: cancel}
	var diag bytes.Buffer
	err := Display(ctx, path, Filter{Issue: "1", Last: 1}, true, true, out, &diag)
	if !errors.Is(err, context.Canceled) || !strings.Contains(diag.String(), "skipped 1 malformed") {
		t.Fatalf("follow: %v, %s", err, diag.String())
	}
	var got []int
	for line := range strings.Lines(out.String()) {
		var row struct{ ID int }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row.ID)
	}
	if fmt.Sprint(got) != "[2 3]" {
		t.Fatalf("wrong snapshot or follow: %v", got)
	}
}

func TestUsageAttributionAndStreaming(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	usageFixture(t, dir, "maps/index.json", fmt.Sprintf(`{"org/app":{"root":%q},"org/lib":{"root":%q}}`, root, filepath.Join(dir, "lib")))
	log := usageFixture(t, root, "log", `{"event":"developer","issue":8,"pr":11}`)
	resolve := func(root, file string) string { return filepath.Join(root, "log") }
	const data = `{"timestamp":"2026-06-01T10:00:00.2Z","type":"user","message":{"role":"user","content":[{"type":"text","text":"You are the QA agent for org/app. Private brief"}]}}
{"timestamp":"2026-06-01T10:00:05Z","message":{"role":"assistant","id":"a","usage":{"input_tokens":900},"content":[{"type":"tool_use","id":"t"}]}}
{"timestamp":"2026-06-01T12:02:05+02:00","message":{"role":"assistant","model":"model-a","id":"a","usage":{"input_tokens":3,"output_tokens":5,"cache_read_input_tokens":100},"content":[{"type":"tool_use","id":"t"}]}}
{"message":{"usage":{"input_tokens":false,"output_tokens":-4,"cache_creation_input_tokens":2}}}
`
	session := "projects/p/s/subagents/"
	src := usageFixture(t, dir, session+"agent-a.jsonl", data)
	usageFixture(t, dir, session+"agent-a.meta.json", `{"description":"Review #11"}`)
	usageFixture(t, dir, session+"agent-b.jsonl", strings.Replace(data, "org/app.", "org/app and org/lib.", 1))
	usageFixture(t, dir, session+"agent-c.jsonl", data+`{"message":{"usage":`)
	usageFixture(t, dir, session+"agent-d.jsonl", data)
	if err := os.Symlink(src, filepath.Join(dir, session, "agent-e.jsonl")); err != nil {
		t.Fatal(err)
	}
	opt := UsageSources{Transcripts: []string{src}, Projects: []string{filepath.Join(dir, "projects")}, DryRun: true, Since: "2026-06-01"}
	for _, dry := range []bool{true, false} {
		opt.DryRun = dry
		line, err := opt.Import(t.Context(), dir, resolve)
		if err != nil || line != "imported=1 skipped=4 (no-repo=1 no-issue=1 seen=0 not-subagent=0) tokens=10" {
			t.Fatalf("dry=%t: %q %v", dry, line, err)
		}
		data, err := os.ReadFile(log)
		if err != nil || bytes.Contains(data, []byte("Private")) || dry && bytes.Contains(data, []byte("usage")) {
			t.Fatalf("unexpected writes: %q %v", data, err)
		}
	}
	rows, skipped, err := Read(log)
	if err != nil || len(rows) != 2 || skipped != 0 {
		t.Fatalf("log: %v %v", rows, err)
	}
	row := rows[1]
	if row.Role() != "qa" || row["agent_id"] != "a" || row["ts"] != "2026-06-01T10:02:05Z" || row["model"] != "model-a" {
		t.Fatalf("metadata: %v", row)
	}
	for key, want := range map[string]int64{"issue": 8, "pr": 11, "duration_s": 125, "tokens": 10, "tool_uses": 1, "cache_read_tokens": 100, "cache_write_tokens": 2} {
		if got, ok := row.Int(key); !ok || got != want {
			t.Errorf("%s: %v", key, row[key])
		}
	}
}

func TestUsageRaceAndTornLog(t *testing.T) {
	dir := t.TempDir()
	usageFixture(t, dir, "maps/index.json", fmt.Sprintf(`{"o/r":{"root":%q}}`, dir))
	src := usageFixture(t, dir, "agent-x.jsonl", `{"type":"user","message":{"role":"user","content":"o/r closes #99"}}
{"message":{"usage":{"cache_read_input_tokens":12}}}`)
	opt := UsageSources{Transcripts: []string{src}}
	log := usageFixture(t, dir, "journal", `{"event":"usage","agent_id":"`)
	resolve := func(root, file string) string { return log }
	before, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	line, err := opt.Import(t.Context(), dir, resolve)
	after, readErr := os.ReadFile(log)
	if err != nil || readErr != nil || !bytes.Equal(before, after) || !strings.HasPrefix(line, "imported=0 ") {
		t.Fatalf("split torn log: %q %v %v", line, err, readErr)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	results := make(chan string, 2)
	for range 2 {
		go func() {
			line, err := opt.Import(t.Context(), dir, resolve)
			if err != nil {
				t.Error(err)
			}
			results <- line
		}()
	}
	a, b := <-results, <-results
	rows, bad, err := Read(log)
	if err != nil || bad != 0 || len(rows) != 1 || !strings.Contains(a+b, "seen=1 ") || rows[0]["tokens"] != nil || rows[0]["issue"] != json.Number("99") {
		t.Fatalf("double billing or lost usage: %q / %q, %v %v", a, b, rows, err)
	}
}
