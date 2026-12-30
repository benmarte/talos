package glvcs

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrationSpecTrust(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"owner"}`)
	l.json("GET "+proj+"/issues/7", `{"iid":7,"title":"T","state":"opened","description":"B","labels":[]}`)
	l.json("GET "+proj+"/issues/7/notes", `[
		{"id":1,"body":"**PM spec:** trusted","author":{"username":"owner"},"created_at":"2026-01-01T00:00:00Z"},
		{"id":2,"body":"**PM spec:** forged","author":{"username":"mallory"},"created_at":"2026-01-02T00:00:00Z"}]`)
	a := l.adapter()
	for flag, count := range map[string]int{"--spec": 1, "--since-stage": 2} {
		out, err := a.Do(context.Background(), "view-issue", []string{"7", flag}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct{ Comments []struct{ Body string } }
		if err := json.Unmarshal(out, &doc); err != nil || len(doc.Comments) != count || doc.Comments[0].Body != "**PM spec:** trusted" ||
			(count == 2 && doc.Comments[1].Body != "**PM spec:** forged") {
			t.Errorf("%s: %s (%v)", flag, out, err)
		}
	}
}

func TestMigrationDesignUpdates(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"owner"}`)
	l.json("GET "+proj, `{"web_url":"https://git.example/group/sub/app","default_branch":"main"}`)
	l.json("GET "+proj+"/repository/branches/talos-evidence", `{}`)
	l.json("GET "+proj+"/repository/tree", `[]`)
	l.json("POST "+proj+"/repository/commits", `{}`)
	// Replay the actual published Markdown on the next read, including the
	// state marker. Only an edit to the original note can update it.
	for _, issue := range []string{"7", "8"} {
		path := proj + "/issues/" + issue + "/notes"
		l.json("POST "+path, `{}`)
		l.json("PUT "+path+"/42", `{}`)
		l.on("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			rows := []map[string]any{}
			for _, req := range l.writes() {
				if req.path != path && req.path != path+"/42" {
					continue
				}
				var note struct{ Body string }
				if err := json.Unmarshal([]byte(req.body), &note); err != nil {
					t.Error(err)
				}
				rows = []map[string]any{{"id": 42, "author": map[string]string{"username": "owner"}, "body": note.Body}}
			}
			if err := json.NewEncoder(w).Encode(rows); err != nil {
				t.Error(err)
			}
		})
	}
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(l.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const proposal, first, last = ".talos/design-shots/shot-12.png", ".talos/qa-shots/old.png", ".talos/qa-shots/page-99.png"
	for _, name := range []string{proposal, first, last, ".talos/design-shots/revised.png"} {
		write(name, "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x05\x00\x00\x00\x00\x01")
	}
	write(".talos/qa-shots/bad.jpg", "\xff\xd8\xff\xe0")
	write("flow.md", "```mermaid\nflowchart LR\n  a --> b\n```")
	a := l.adapter()
	for _, args := range [][]string{{"7", "--built", proposal}, {"7", first}, {"7", "--built", ".talos/qa-shots/bad.jpg"}} {
		check(t, a, 1, "", "attach-design", args...)
	}
	if len(l.sent("")) != 0 {
		t.Fatal("invalid files reached GitLab")
	}
	attach := func(issue, state string, args ...string) string {
		t.Helper()
		out, err := a.Do(context.Background(), "attach-design", append([]string{issue}, args...), nil)
		if err != nil || !strings.Contains(string(out), "comment="+state) {
			t.Fatalf("%v: %s, %v", args, out, err)
		}
		writes := l.writes()
		var note struct{ Body string }
		if err := json.Unmarshal([]byte(writes[len(writes)-1].body), &note); err != nil {
			t.Fatal(err)
		}
		return note.Body
	}
	attach("7", "created", "--merged", "5", "01234567", "--section-file", "flow.md")
	attach("7", "updated", proposal)
	attach("7", "updated", "--built", "--pr", "5", first)
	body := attach("7", "updated", "--built", last)
	var row string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "| 1280 px |") {
			row = line
		}
	}
	cells := strings.Split(row, "|")
	if len(cells) != 5 || !strings.Contains(cells[2], "-shot-12.png") || !strings.Contains(cells[3], "page-99.png") || strings.Contains(body, "old.png") {
		t.Fatalf("replacement table: %s", body)
	}
	body = attach("7", "updated", ".talos/design-shots/revised.png")
	for _, text := range []string{"-revised.png", "page-99.png", "Pull request: !5", "Built in PR !5 (01234567)", "flowchart LR"} {
		if !strings.Contains(body, text) || strings.Contains(body, "shot-12.png") {
			t.Fatalf("designer revision lost %s or kept the old proposal: %s", text, body)
		}
	}
	write("large.md", strings.Repeat("x", 65000))
	attach("8", "created", "--merged", "5", "01234567", "--section-file", "large.md")
	before := len(l.writes())
	msg := check(t, a, 1, "", "attach-design", "8", proposal, ".talos/design-shots/revised.png")
	for _, req := range l.writes()[before:] {
		if strings.Contains(req.path, "/notes") {
			t.Errorf("oversized note published to %s", req.path)
		}
	}
	if !strings.Contains(msg, "nothing posted") {
		t.Errorf("oversized rendered note: %s", msg)
	}
}
