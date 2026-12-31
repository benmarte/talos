package glvcs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// test-vcs-edit-pr-body-parity.sh (#762) on gitlab: edit-pr-body sends one PUT
// whose description is the body; an empty or over-long body, a failing PUT, a
// dry run and a usage error each leave the merge request as it was. GitLab has
// no 4000-character limit.
func TestRetiredN_EditPRBodyOnGitLab(t *testing.T) {
	l := newLab(t)
	l.json("PUT "+proj+"/merge_requests/9", `{"iid":9}`)
	edit := func(body string, args ...string) (string, int, string) {
		t.Helper()
		out, err := l.adapter().Do(context.Background(), "edit-pr-body", append([]string{"9", "--body-file", "-"}, args...), []byte(body))
		message := ""
		if err != nil {
			message = err.Error()
		}
		return string(out), codeOf(t, err), message
	}
	description := func() string {
		t.Helper()
		puts := l.sent(http.MethodPut)
		var sent struct{ Description string }
		if err := json.Unmarshal([]byte(puts[len(puts)-1].body), &sent); err != nil {
			t.Fatal(err)
		}
		return sent.Description
	}
	const body = "Fixes #7\n\n$(touch pwned) `id`"
	if out, code, message := edit(body); code != 0 || out != "edited pr=9 body\n" {
		t.Fatalf("edit-pr-body = %q, %d: %s", out, code, message)
	}
	if puts := l.sent(http.MethodPut); len(puts) != 1 || puts[0].path != proj+"/merge_requests/9" {
		t.Errorf("PUTs %+v", puts)
	}
	if got := description(); got != body {
		t.Errorf("the description is %q", got)
	}
	long := strings.Repeat("a", 4001)
	if _, code, message := edit(long); code != 0 || description() != long {
		t.Errorf("4001 characters = %d: %s", code, message)
	}

	before := len(l.sent(""))
	for _, c := range []struct{ name, body, part string }{
		{"empty", "", "the body is empty; nothing changed"},
		{"whitespace", " \n\t\n", "the body is empty; nothing changed"},
		{"over 65536", strings.Repeat("a", 65537), "body is longer than 65536 characters"},
	} {
		if _, code, message := edit(c.body); code != 1 || !strings.Contains(message, c.part) {
			t.Errorf("%s = %d: %s", c.name, code, message)
		}
	}
	for _, args := range [][]string{{"x", "--body-file", "nope"}, {"9", "--body-file"}, {"9", "positional body"}} {
		if _, err := l.adapter().Do(context.Background(), "edit-pr-body", args, nil); codeOf(t, err) != 2 {
			t.Errorf("%q = %v", args, err)
		}
	}
	if out, code, _ := edit("short", "--dry-run"); code != 0 || !strings.Contains(out, "[dry-run]") || strings.Contains(out, "edited pr=") {
		t.Errorf("--dry-run = %q, %d", out, code)
	}
	if n := len(l.sent("")) - before; n != 0 {
		t.Errorf("refusals and the dry run made %d requests", n)
	}

	// The route's answer list keeps its last entry, so replace it outright.
	l.mu.Lock()
	l.routes["PUT "+proj+"/merge_requests/9"] = []http.HandlerFunc{answer(http.StatusInternalServerError, `{"message":"down"}`)}
	l.mu.Unlock()
	if out, code, _ := edit("short"); code != 1 || strings.Contains(out, "edited pr=") {
		t.Errorf("a failing PUT = %q, %d", out, code)
	}
}
