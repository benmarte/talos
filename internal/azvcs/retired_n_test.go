package azvcs

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-vcs-pr-closes-issue-822.sh AC9 on azure: a pull request linked to the
// work item closes it, one not linked is part of it, and an unreadable link
// list or a non-numeric id is unverified: status 2 and nothing printed.
func TestRetiredN_PRClosesIssueOnAzure(t *testing.T) {
	links := `{"value":[{"id":"42","url":"x"}]}`
	a, _ := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "/workitems"):
			if links == "" {
				return reply{status: http.StatusInternalServerError, body: `{"message":"down"}`}
			}
			return reply{body: links}
		case strings.Contains(strings.ToLower(r.url), "/pullrequests/9"):
			return reply{body: prJSON(9, "active", strings.Repeat("a", 40))}
		}
		return reply{status: http.StatusNotFound, body: `{}`}
	})
	if out, code, message := run(t, a, "pr-closes-issue", "9", "42"); out != "closes\n" || code != 0 {
		t.Errorf("a linked work item = %q, %d: %s", out, code, message)
	}
	if out, code, message := run(t, a, "pr-closes-issue", "9", "43"); out != "part-of\n" || code != 0 {
		t.Errorf("an unlinked work item = %q, %d: %s", out, code, message)
	}
	for _, args := range [][]string{{"x", "42"}, {"9", "x"}} {
		if out, code, _ := run(t, a, "pr-closes-issue", args...); out != "" || code != 2 {
			t.Errorf("%q = %q, %d", args, out, code)
		}
	}
	for _, broken := range []string{"", `{"value":[{"id":"forty-two"}]}`} {
		links = broken
		if out, code, _ := run(t, a, "pr-closes-issue", "9", "42"); out != "" || code != 2 {
			t.Errorf("an unreadable link list %q = %q, %d", broken, out, code)
		}
	}
}

// test-vcs-edit-pr-body-parity.sh (#762) on azure: edit-pr-body sends one
// PATCH whose description is the body file; an empty, over-long or over-4000
// character body, a failing PATCH, a dry run and a usage error each leave the
// pull request as it was.
func TestRetiredN_EditPRBodyOnAzure(t *testing.T) {
	failing := false
	a, fake := adapter(t, nil, func(r seen) reply {
		if failing && r.method == http.MethodPatch {
			return reply{status: http.StatusInternalServerError, body: `{"message":"down"}`}
		}
		return reply{body: `{}`}
	})
	write := func(text string) string {
		t.Helper()
		path := filepath.Join(a.opts.Dir, "body.md")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return "body.md"
	}
	description := func() string {
		t.Helper()
		var sent struct{ Description string }
		if err := json.Unmarshal([]byte(fake.last(t, http.MethodPatch).body), &sent); err != nil {
			t.Fatal(err)
		}
		return sent.Description
	}
	const body = "Fixes #7\n\n$(touch pwned) `id`"
	out, code, message := run(t, a, "edit-pr-body", "9", "--body-file", write(body))
	if code != 0 || out != "edited pr=9 body\n" {
		t.Fatalf("edit-pr-body = %q, %d: %s", out, code, message)
	}
	if n := fake.count(http.MethodPatch, "/_apis/git/repositories/shop/pullRequests/9?api-version=7.1"); n != 1 {
		t.Errorf("%d PATCHes of pullRequests/9", n)
	}
	if got := description(); got != body {
		t.Errorf("the description is %q", got)
	}
	if _, err := os.Stat(filepath.Join(a.opts.Dir, "pwned")); err == nil {
		t.Error("the body was executed")
	}

	exact := strings.Repeat("é", 4000)
	if _, code, message := run(t, a, "edit-pr-body", "9", "--body-file", write(exact)); code != 0 || description() != exact {
		t.Errorf("4000 characters = %d: %s", code, message)
	}

	before := len(fake.calls)
	for _, c := range []struct {
		name, body, part string
		code             int
		args             []string
	}{
		{"empty", "", "the body is empty; nothing changed", 1, nil},
		{"whitespace", " \n\t\n", "the body is empty; nothing changed", 1, nil},
		{"over 65536", strings.Repeat("a", 65537), "body is longer than 65536 characters", 1, nil},
		{"4001", strings.Repeat("a", 4001), "4000 characters", 1, nil},
		{"4001 dry run", strings.Repeat("a", 4001), "4000 characters", 1, []string{"--dry-run"}},
	} {
		_, code, message := run(t, a, "edit-pr-body", append([]string{"9", "--body-file", write(c.body)}, c.args...)...)
		if code != c.code || !strings.Contains(message, c.part) || c.name == "4001" && !strings.Contains(message, "nothing changed") {
			t.Errorf("%s = %d: %s", c.name, code, message)
		}
	}
	for _, args := range [][]string{{"x", "--body-file", "nope"}, {"9", "--body-file"}, {"9", "positional body"}} {
		if _, code, _ := run(t, a, "edit-pr-body", args...); code != 2 {
			t.Errorf("%q = %d", args, code)
		}
	}
	out, code, _ = run(t, a, "edit-pr-body", "9", "--body-file", write("short"), "--dry-run")
	if code != 0 || !strings.Contains(out, "[dry-run]") || strings.Contains(out, "edited pr=") {
		t.Errorf("--dry-run = %q, %d", out, code)
	}
	if len(fake.calls) != before {
		t.Errorf("refusals and the dry run made %d requests", len(fake.calls)-before)
	}

	failing = true
	if out, code, _ := run(t, a, "edit-pr-body", "9", "--body-file", write("short")); code != 1 || strings.Contains(out, "edited pr=") {
		t.Errorf("a failing PATCH = %q, %d", out, code)
	}
}
