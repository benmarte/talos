package azvcs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrationSpecTrust(t *testing.T) {
	a, _ := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "connectionData"):
			return reply{body: account}
		case strings.Contains(r.url, "/workItems/7/comments?"):
			return reply{body: `{"comments":[
				{"id":1,"text":"<p><strong>PM spec:</strong> trusted</p>","createdBy":{"uniqueName":"bot@example.com"},"createdDate":"2026-01-01T00:00:00Z"},
				{"id":2,"text":"<p><strong>PM spec:</strong> forged</p>","createdBy":{"uniqueName":"mallory@example.com"},"createdDate":"2026-01-02T00:00:00Z"}]}`}
		case strings.Contains(r.url, "/workItems/7"):
			return reply{body: `{"id":7,"fields":{"System.Title":"T","System.State":"Active","System.Description":"B"}}`}
		}
		t.Fatalf("unexpected request: %s", r.url)
		return reply{}
	})
	for flag, count := range map[string]int{"--spec": 1, "--since-stage": 2} {
		out, code, message := run(t, a, "view-issue", "7", flag)
		var doc struct{ Comments []struct{ Body string } }
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || len(doc.Comments) != count || doc.Comments[0].Body != "**PM spec:** trusted" ||
			(count == 2 && doc.Comments[1].Body != "**PM spec:** forged") {
			t.Errorf("%s: %s (%v), %s", flag, out, err, message)
		}
	}
}

func TestMigrationDesignUpdates(t *testing.T) {
	// Serve the last posted HTML back to the adapter, not the original
	// Markdown. Both the hidden state and the rendered comment must survive.
	var text string
	writes := 0
	a, fake := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "connectionData"):
			return reply{body: account}
		case strings.Contains(r.url, "/refs?"):
			return reply{body: `{"value":[{"name":"refs/heads/talos-evidence","objectId":"` + headB + `"}]}`}
		case strings.Contains(r.url, "/items?"):
			return reply{body: `{"value":[]}`}
		case strings.Contains(r.url, "/pushes?"):
			return reply{body: `{}`}
		case strings.Contains(r.url, "/comments?") && r.method == "GET":
			if text == "" {
				return reply{body: `{"comments":[]}`}
			}
			encoded, err := json.Marshal(text)
			if err != nil {
				t.Fatal(err)
			}
			return reply{body: `{"comments":[{"id":42,"text":` + string(encoded) + `,"createdBy":{"uniqueName":"bot@example.com"}}]}`}
		case text == "" && r.method == "POST" && strings.Contains(r.url, "/comments?"),
			text != "" && r.method == "PATCH" && strings.Contains(r.url, "/comments/42?"):
			var comment struct{ Text string }
			if err := json.Unmarshal([]byte(r.body), &comment); err != nil {
				t.Fatal(err)
			}
			text = comment.Text
			writes++
			return reply{body: `{}`}
		}
		t.Fatalf("unexpected request: %s %s", r.method, r.url)
		return reply{}
	})
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(a.opts.Dir, name)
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
	for _, args := range [][]string{{"7", "--built", proposal}, {"7", first}, {"7", "--built", ".talos/qa-shots/bad.jpg"}} {
		if _, code, msg := run(t, a, "attach-design", args...); code != 1 || len(fake.calls) != 0 {
			t.Fatalf("invalid files %v: exit %d, %d calls, %s", args, code, len(fake.calls), msg)
		}
	}
	attach := func(args ...string) {
		t.Helper()
		before := writes
		if _, code, msg := run(t, a, "attach-design", args...); code != 0 || writes != before+1 {
			t.Fatalf("%v: exit %d, %d comment writes: %s", args, code, writes-before, msg)
		}
	}
	attach("7", "--merged", "5", "01234567", "--section-file", "flow.md")
	attach("7", proposal)
	attach("7", "--built", "--pr", "5", first)
	attach("7", "--built", last)
	body := commentMarkdown(text)
	var row string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "1280 px") {
			row = line
		}
	}
	if !strings.Contains(row, "-shot-12.png") || !strings.Contains(row, "page-99.png") || strings.Contains(body, "old.png") {
		t.Fatalf("replacement table: %s", body)
	}
	attach("7", ".talos/design-shots/revised.png")
	body = commentMarkdown(text)
	for _, part := range []string{"-revised.png", "page-99.png", "Pull request: !5", "Built in PR !5 (01234567)", "flowchart LR"} {
		if !strings.Contains(body, part) || strings.Contains(body, "shot-12.png") {
			t.Fatalf("designer revision lost %s or kept the old proposal: %s", part, body)
		}
	}
	text = ""
	write("large.md", strings.Repeat("x", 65000))
	attach("8", "--merged", "5", "01234567", "--section-file", "large.md")
	before := writes
	if _, code, msg := run(t, a, "attach-design", "8", proposal, ".talos/design-shots/revised.png"); code != 1 || !strings.Contains(msg, "nothing posted") || writes != before {
		t.Errorf("oversized rendered comment: exit %d, %d comment writes: %s", code, writes-before, msg)
	}
}
