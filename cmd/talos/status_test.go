package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOfflineStatusDraw(t *testing.T) {
	root := configDir(t)
	t.Setenv("TALOS_STATUSLINE_LINKS", "0")
	t.Setenv("TALOS_PROFILE", "local")
	git := exec.CommandContext(t.Context(), "git", "init", "--template=", "-q", "-b", "feat/issue-7-greeting")
	git.Dir = root
	if err := git.Run(); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	draw := func(path, want string) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"cwd": root, "transcript_path": path})
		var buf bytes.Buffer
		runStatus(t.Context(), bytes.NewReader(data), &buf)
		if got := strings.TrimSpace(buf.String()); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	draw("", "")
	config := filepath.Join(root, "talos.pipeline.json")
	write(config, `{"dashboard":{"autostart":false}}`)
	draw("", "talos idle · profile: local")
	now := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	log := filepath.Join(root, ".git", "talos", "events.jsonl")
	base := `{"event":"developer","role":"developer","issue":7,"tokens":4000}
{"event":"reviewer","role":"reviewer","issue":7,"verdict":"APPROVED","tokens":3000}
{"event":"qa","role":"qa","issue":7,"verdict":"FAIL","tokens":2000}
{"event":"stage_start","stage":"security","role":"orchestrator","issue":7,"ts":"2001-01-01T00:00:00Z"}
{"event":"merged","issue":19}
`
	write(log, base)
	draw("", "talos #7 stage: developer ○○○○ 9k · profile: local")
	base += fmt.Sprintf(`{"event":"stage_start","role":"orchestrator","issue":7,"stage":"developer","tokens":40000,"ts":%q}`+"\n", now)
	write(log, base)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	row := func(id string, n int) string {
		return fmt.Sprintf(`{"timestamp":%q,"message":{"id":%q,"usage":{"input_tokens":%d,"cache_read_input_tokens":5000,"cache_creation_input_tokens":100,"output_tokens":100}}}`+"\n", now, id, n)
	}
	write(transcript, row("a", 200)+row("a", 2800))
	write(filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents", "agent-b.jsonl"), row("b", 800))
	draw(transcript, "talos #7 stage: developer ◐○○○ 13k · cache read 10k · profile: local")
	write(log, base+`{"event":"merged","issue":7}`+"\n")
	draw(transcript, "talos idle · profile: local")
	write(config, `{"events":{"path":"../other"},"dashboard":{"autostart":false}}`)
	draw(transcript, "talos idle · profile: local")
}

func TestStatusLinkTerminalSafety(t *testing.T) {
	for _, bad := range []string{"https://example.invalid/\x1b]8;;x", "https://user:password@example.invalid/", "javascript:bad", "https://example.invalid/\u009c"} {
		if statusLink(bad, "board") != "" {
			t.Fatal("unsafe terminal hyperlink")
		}
	}
	if got := statusLink("https://example.invalid/boards/one", "board"); !strings.Contains(got, "\x1b]8;;https://example.invalid/boards/one\x1b\\board\x1b]8;;\x1b\\") {
		t.Fatal("not an OSC 8 link")
	}
}
