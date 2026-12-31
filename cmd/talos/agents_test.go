package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentsResolutionBatch(t *testing.T) {
	dir := offlineProject(t, `{"agents":{"model":"m","effort":"high","fallback":["claude","codex"],"roles":{"developer":{"runner":"codex"},"broken":{"runner":"invalid-private"}}}}`)
	promptFile(t, dir, ".claude/agents/qa.md", "---\r\neffort: 'high' # matched\r\n---\r\n")
	promptFile(t, dir, ".claude/agents/pm.md", "---\neffort: bad\x1b[31m\n---\n")
	got := invoke(t, 0, "agents", "--resolve-roles", "developer", "broken", "qa", "pm")
	want := strings.Join([]string{
		"developer", "0", "runner=codex runner_cmd= model=m effort=high fallback=claude", "0", "",
		"broken", "1", "", "", "",
		"qa", "0", "runner=claude runner_cmd= model=m effort=high fallback=codex", "0", "",
		"pm", "0", "runner=claude runner_cmd= model=m effort=high fallback=codex", "0",
		"talos: notice: role 'pm' has effort=high in config but its frontmatter has effort=<invalid> -- native path uses the committed frontmatter; config effort is advisory here", "",
	}, "\x00")
	if got != want {
		t.Fatalf("batch framing or role isolation lost: %q", got)
	}
}

func TestAgentsResolveAllColumnBoundaries(t *testing.T) {
	dir := offlineProject(t, `{"agents":{"model":"a% b","runner_cmd":"private\tcommand","roles":{"qa":{"runner":"pi","restamp_model":"fix"}}}}`)
	promptFile(t, dir, ".claude/agents/qa.md", "---\nmodel: orphan\n---\n")
	var out, diag bytes.Buffer
	code := agentsCLI(t.Context(), []string{"--resolve-all"}, nil, &out, &diag)
	if code != 0 || !strings.Contains(out.String(), "\nrole=qa model=a%25%20b restamp_model=fix origin=project runner=pi runner_origin=project runner_cmd_origin=project\trunner_cmd=<masked>\n") || strings.Contains(out.String(), "private") || !strings.Contains(diag.String(), "qa.md still sets model:") {
		t.Fatalf("exit=%d output=%q diagnostics=%q", code, out.String(), diag.String())
	}
}

func TestAgentsProfileAndSkillPrecedence(t *testing.T) {
	dir := offlineProject(t, `{"agents":`)
	home := os.Getenv("TALOS_HOME")
	t.Setenv("TALOS_ROLE_PROFILE", "does-not-exist")
	security := promptFile(t, home, "agents/security.md", "shipped")
	if err := os.Symlink(home, filepath.Join(dir, ".agents")); err != nil {
		t.Fatal(err)
	}
	promptFile(t, home, "talos/agents/threat.md", "ignored")
	if got := invoke(t, 0, "agents", "--resolve-profile", "threat"); got != security+"\n" {
		t.Fatalf("followed a neutral symlink or used stage pin: %q", got)
	}
	winner := promptFile(t, home, "agents/qa/skills/check/SKILL.md", "role")
	promptFile(t, dir, "skills/check/SKILL.md", "repo")
	global := promptFile(t, home, "skills/other/SKILL.md", "global")
	if err := os.Symlink(filepath.Dir(global), filepath.Join(dir, "skills/other")); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, 0, "agents", "--resolve-skills", "qa"); got != "skill=check scope=role path="+winner+"\nskill=other scope=global path="+global+"\n" {
		t.Fatalf("incorrect winners: %q", got)
	}
}

func TestAgentsClassifyStdinWindow(t *testing.T) {
	input := "API Error: 429 old\n" + strings.Repeat("a long line\n", 20000) + `{"type":"result","errors":["API Error: 401 invalid"]}`
	var out bytes.Buffer
	if code := agentsCLI(t.Context(), []string{"--classify", "claude", "1", "-"}, strings.NewReader(input), &out, io.Discard); code != 0 || out.String() != "provider\n" {
		t.Fatalf("exit=%d class=%q", code, out.String())
	}
}

func TestAgentsHealthViews(t *testing.T) {
	dir := offlineProject(t, `{}`)
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	promptFile(t, dir, ".talos/providers.json", `{
		"claude":{"down_until":"2999-01-01T00:00:00Z","reason":"quota","scope":"bare"},
		"profile:demo:codex":{"down_until":"2999-01-01T00:00:00Z","reason":"out\nof\tquota"},
		"profile:stale:pi":{"down_until":"2000-01-01T00:00:00Z"}}`)
	if got := invoke(t, 0, "agents", "--down-rows", "--profiles"); got != "profile:demo:codex\t2999-01-01T00:00:00Z\tout_of_quota\n" {
		t.Fatalf("wrong scope or unsafe reason: %q", got)
	}
	if got := invoke(t, 0, "agents", "--down-rows"); got != "claude\t2999-01-01T00:00:00Z\tquota\n" {
		t.Fatalf("wrong bare view: %q", got)
	}
	if got := invoke(t, 0, "agents", "--availability", "qa"); got != "down\n" {
		t.Fatalf("unexpected account admission: %q", got)
	}
}

func TestAgentsRefuseBeforeReadingTask(t *testing.T) {
	dir := offlineProject(t, `{"vcs":{"provider":"file"}}`)
	link := filepath.Join(dir, "profile-link")
	if err := os.Symlink(promptFile(t, dir, ".claude/agents/qa.md", "local profile"), link); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		key, value string
		code       int
	}{
		{"TALOS_ROLE_PROFILE", link, 1},
		{"TALOS_ISSUE", "+7", 2},
		{"TALOS_PR", "7;false", 2},
		{"TALOS_RESULT_READONLY", "1", 4},
		{"TALOS_DISPATCH_ID", "1-2-3", 4},
	} {
		t.Run(tt.key, func(t *testing.T) {
			t.Setenv(tt.key, tt.value)
			input := strings.NewReader("do not consume")
			var diag bytes.Buffer
			if code := agentsCLI(t.Context(), []string{"qa", "-"}, input, io.Discard, &diag); code != tt.code || input.Len() != len("do not consume") {
				t.Fatalf("exit=%d unread=%d diagnostics=%q", code, input.Len(), diag.String())
			}
		})
	}
}

// Use the test binary itself as the only executable on the adapter boundary.
// No shell, external agent, provider, checkout or credential is required.
func TestAgentsHandDispatch(t *testing.T) {
	const child = "-test.run=^TestAgentsHandDispatch$"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if len(os.Args) == 4 && os.Args[1] == child && os.Args[2] == "--" && os.Args[3] == "read-task" {
		if os.Getenv("TALOS_BIN") != exe || os.Getenv("TALOS_ROLE") != "qa" || os.Getenv("TALOS_ISSUE_NUMBER") != "7" || os.Getenv("TALOS_MODEL") != "recheck" || os.Getenv("TALOS_EFFORT") != "low" || os.Getenv("TALOS_SHAPE") != "" || os.Getenv("TALOS_ROLE_PROFILE") != "" {
			os.Exit(44)
		}
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			os.Exit(45)
		}
		os.Exit(17)
	}
	dir := offlineProject(t, `{}`)
	for _, key := range []string{"TALOS_RESULT_READONLY", "TALOS_RESULT_CONTEXT", "TALOS_WRITE_LOG", "TALOS_PARALLEL_CHILD", "TALOS_DISPATCH_ID", "TALOS_DISPATCH_SHA", "TALOS_RUN_STAGE", "TALOS_RUN_STARTED", "TALOS_RUN_PID", "TALOS_RUN_SAVES", "TALOS_BUDGET_STRICT"} {
		t.Setenv(key, "")
	}
	t.Setenv("TALOS_BIN", "do-not-trust")
	t.Setenv("TALOS_SHAPE", "restamp")
	t.Setenv("TALOS_ISSUE", "7")
	t.Setenv("TALOS_PR", "8")
	t.Setenv("TALOS_ROLE_PROFILE", promptFile(t, dir, "pinned.md", "---\neffort: max\n---\nPinned instructions\n"))
	promptFile(t, dir, ".claude/agents/qa.md", "wrong profile")
	logPath := filepath.Join(dir, "events.jsonl")
	command, _ := json.Marshal(fmt.Sprintf(`%q '%s' -- read-task`, exe, child))
	promptFile(t, dir, "talos.pipeline.json", fmt.Sprintf(`{"vcs":{"provider":"file"},"agents":{"runner":"custom","runner_cmd":%s,"effort":"low","model":"first","restamp_model":"recheck"},"events":{"enabled":true,"path":%q}}`, command, logPath))
	const task = "line one\n\n$opaque\n"
	var out, diag bytes.Buffer
	code := agentsCLI(t.Context(), []string{"qa", "-"}, strings.NewReader(task), &out, &diag)
	if code != 17 || out.String() != "Pinned instructions\n\n---\n\n"+task {
		t.Fatalf("exit=%d output=%q diagnostic=%q", code, out.String(), diag.String())
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var start, final struct {
		Event    string `json:"event"`
		Dispatch string `json:"dispatch_id"`
		Verdict  string `json:"verdict"`
		Issue    int    `json:"issue"`
		PR       int    `json:"pr"`
	}
	rows := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(rows) != 2 || json.Unmarshal(rows[0], &start) != nil || json.Unmarshal(rows[1], &final) != nil || start.Event != "stage_start" || final.Event != "stage_complete" || start.Dispatch == "" || final.Dispatch != start.Dispatch || final.Verdict != "FAIL" || final.Issue != 7 || final.PR != 8 {
		t.Fatalf("unpaired stage events: %s", data)
	}
}
