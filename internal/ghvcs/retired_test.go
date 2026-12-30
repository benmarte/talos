package ghvcs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the GitHub adapter (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-assignee-trim.sh (#321): issues.assignee is trimmed before any
// comparison: whitespace only is "none" with one note, " self " is the signed-in
// user, " NONE " is a silent no-op and " alice " is alice. The assignment is
// what reaches GitHub, never the untrimmed value.
func TestRetiredAssigneeIsTrimmed(t *testing.T) {
	const assignees = "POST " + repoPath + "/issues/42/assignees"
	for _, c := range []struct {
		name, value, sent, out, note string
	}{
		{"whitespace only", "   ", "", "", "issues.assignee is empty -- treating it as 'none'"},
		{"self", " self ", `{"assignees": ["operator1"]}`, "assigned to operator1", ""},
		{"none", " NONE ", "", "", ""},
		{"a login", " alice ", `{"assignees": ["alice"]}`, "assigned to alice", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t).on("GET /user", ok(`{"login":"operator1"}`))
			login := strings.TrimSpace(c.value)
			if login == "self" {
				login = "operator1"
			}
			f.on(assignees, answer{status: 201, body: `{"assignees":[{"login":"` + login + `"}]}`})
			// Unassigned when read first, assigned when read back.
			f.on("GET "+repoPath+"/issues/42", ok(`{"number":42,"state":"open","assignees":[]}`),
				ok(`{"number":42,"state":"open","assignees":[{"login":"`+login+`"}]}`))
			var said bytes.Buffer
			ctx := WithDiagnostics(context.Background(), &said)
			out, err := f.adapter(t.TempDir(), "TALOS_CFG_ISSUES_ASSIGNEE="+c.value).Do(ctx, "assign-issue", []string{"42"}, nil)
			if err != nil {
				t.Fatalf("assign-issue: %v", err)
			}
			writes := f.sent(assignees)
			switch {
			case c.sent == "" && len(writes) != 0:
				t.Errorf("assigned with %q: %v", c.value, writes)
			case c.sent != "" && (len(writes) != 1 || writes[0].body != c.sent):
				t.Errorf("writes = %v, want %s", writes, c.sent)
			}
			if c.out == "" && string(out) != "" || !strings.Contains(string(out), c.out) {
				t.Errorf("stdout = %q, want %q", out, c.out)
			}
			if joined := said.String(); c.note != "" && !strings.Contains(joined, c.note) || c.note == "" && c.sent == "" && joined != "" {
				t.Errorf("notes = %q, want %q", joined, c.note)
			}
		})
	}
}

// test-attach-nonfatal-811.sh AC1/AC2: a file that cannot be uploaded becomes a
// `<name>: not attached (<reason>)` line, and the talos:qa-evidence comment is
// still posted with exit 0.
func TestRetiredAttachFilesFailedUploadIsALine(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.png", "b.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("pixels"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("GET "+repoPath, ok(`{"default_branch":"main","html_url":"https://github.com/acme/widget"}`))
	f.on("GET "+repoPath+"/git/ref/heads/talos-evidence", ok(`{"object":{"sha":"`+shaB+`"}}`))
	for _, name := range []string{"a.png", "b.png"} {
		stored := "pr-9/aaaaaaaa/" + name
		f.on("GET "+repoPath+"/contents/"+stored+"?ref=talos-evidence", refused(404, `{}`))
		f.on("PUT "+repoPath+"/contents/"+stored, refused(400, `{"message":"file too large"}`))
	}
	f.on("GET "+repoPath+"/issues/9/comments?per_page=100", ok(`[]`))
	f.on("POST "+repoPath+"/issues/9/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/pull/9#c1"}`})
	got := do(t, f.adapter(dir), "", "attach-files", "9", "a.png", "b.png")
	wantOut(t, got, 0, "https://github.com/acme/widget/pull/9#c1\nupserted pr=9 comment=created\n")
	writes := f.sent("POST ")
	if len(writes) != 1 || !strings.Contains(writes[0].body, "a.png: not attached (") || !strings.Contains(writes[0].body, "b.png: not attached (") ||
		!strings.Contains(writes[0].body, "<!-- talos:qa-evidence -->") {
		t.Errorf("writes = %v", writes)
	}
}

// test-assign-pr-775.sh AC1: assign-pr adds the signed-in user to the PR's
// assignees, keeps the others, and reports it only after reading it back.
func TestRetiredAssignPRAddsTheUser(t *testing.T) {
	f := newFixture(t).on("GET /user", ok(`{"login":"operator1"}`))
	f.on("GET "+repoPath+"/issues/9", ok(`{"number":9,"assignees":[{"login":"alice"}]}`),
		ok(`{"number":9,"assignees":[{"login":"alice"},{"login":"operator1"}]}`))
	f.on("POST "+repoPath+"/issues/9/assignees", answer{status: 201, body: `{}`})
	got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_ISSUES_ASSIGNEE=self"), "", "assign-pr", "9")
	if got.code != 0 || !strings.Contains(got.out, "operator1") {
		t.Errorf("assign-pr = %+v", got)
	}
	if writes := f.sent("POST "); len(writes) != 1 || writes[0].body != `{"assignees": ["operator1"]}` {
		t.Errorf("writes = %v", writes)
	}
	// Already an assignee: nothing is sent.
	f = newFixture(t).on("GET /user", ok(`{"login":"operator1"}`))
	f.on("GET "+repoPath+"/issues/9", ok(`{"number":9,"assignees":[{"login":"Operator1"}]}`))
	if got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_ISSUES_ASSIGNEE=self"), "", "assign-pr", "9"); got.code != 0 || len(f.sent("POST ")) != 0 {
		t.Errorf("a second assign-pr = %+v, %d writes", got, len(f.sent("POST ")))
	}
}

// test-attempt-counting.sh (#56): the per-stage count resets on a stage change
// but the total does not, so the total ceiling blocks even a fresh stage.
func TestRetiredAttemptTotalCeilingSurvivesAStageChange(t *testing.T) {
	const list = "GET " + repoPath + "/issues/7/comments?per_page=100"
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on(list, ok(`[`+commentJSON(1, "talos-bot", "x\n<!-- talos:attempt stage=qa count=1 total=4 -->")+`]`))
	a := f.adapter(t.TempDir(), "TALOS_CFG_LIMITS_MAX_TOTAL_DISPATCHES=4", "TALOS_CFG_LIMITS_MAX_FIX_ATTEMPTS=3")
	got := do(t, a, "", "check-attempt", "7", "reviewer")
	if got.code != 1 {
		t.Errorf("a fresh stage at the total ceiling: status %d", got.code)
	}
	wantMessage(t, got, "max_total_dispatches (4)")
	f.on(list, ok(`[`+commentJSON(1, "talos-bot", "x\n<!-- talos:attempt stage=qa count=3 total=3 -->")+`]`))
	if got := do(t, a, "", "check-attempt", "7", "reviewer"); got.code != 0 {
		t.Errorf("a fresh stage under the total ceiling: status %d: %s", got.code, got.message)
	}
}

// test-assignee-verbs.sh (#560): issue-assignees prints one login per line and
// unassign-issue removes exactly the login it was given.
func TestRetiredAssigneeVerbs(t *testing.T) {
	f := newFixture(t)
	both, left := ok(`{"number":7,"assignees":[{"login":"alice"},{"login":"bob"}]}`), ok(`{"number":7,"assignees":[{"login":"alice"}]}`)
	f.on("GET "+repoPath+"/issues/7", both, both, left)
	f.on("DELETE "+repoPath+"/issues/7/assignees", left)
	a := f.adapter(t.TempDir())
	wantOut(t, do(t, a, "", "issue-assignees", "7"), 0, "alice\nbob\n")
	if got := do(t, a, "", "unassign-issue", "7", "bob"); got.code != 0 {
		t.Errorf("unassign-issue: %+v", got)
	}
	if writes := f.sent("DELETE "); len(writes) != 1 || writes[0].body != `{"assignees": ["bob"]}` {
		t.Errorf("writes = %v", writes)
	}
}

// test-attach-design.sh AC1 (#1659): attach-design commits the designer's files
// to the talos-evidence branch under issue-<n>/design/ and shows them in ONE
// talos:design comment on the issue, the image inline and the HTML as a link.
func TestRetiredAttachDesignIsOneIssueComment(t *testing.T) {
	dir := t.TempDir()
	// The designer writes into .talos/design; nothing else may be uploaded.
	if err := os.MkdirAll(filepath.Join(dir, ".talos", "design"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"comp.png": "pixels", "comp.html": "<p>comp</p>"} {
		if err := os.WriteFile(filepath.Join(dir, ".talos", "design", name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath, ok(`{"default_branch":"main","html_url":"https://github.com/acme/widget"}`))
	f.on("GET "+repoPath+"/git/ref/heads/talos-evidence", ok(`{"object":{"sha":"`+shaB+`"}}`))
	for name, data := range map[string]string{"comp.png": "pixels", "comp.html": "<p>comp</p>"} {
		// A stored name leads with the sha256 of the file, so a new version
		// never overwrites an old one.
		sum := sha256.Sum256([]byte(data))
		stored := "issue-7/design/" + hex.EncodeToString(sum[:]) + "-" + name
		f.on("GET "+repoPath+"/contents/"+stored+"?ref=talos-evidence", refused(404, `{}`))
		f.on("PUT "+repoPath+"/contents/"+stored, answer{status: 201, body: `{}`})
	}
	f.on("GET "+repoPath+"/issues/7/comments?per_page=100", ok(`[]`))
	f.on("POST "+repoPath+"/issues/7/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/issues/7#c1"}`})
	got := do(t, f.adapter(dir), "", "attach-design", "7", ".talos/design/comp.png", ".talos/design/comp.html")
	if got.code != 0 {
		t.Fatalf("attach-design: %+v", got)
	}
	if puts := f.sent("PUT "); len(puts) != 2 {
		t.Errorf("%d files committed, want 2", len(puts))
	}
	writes := f.sent("POST ")
	image := regexp.MustCompile(`!\[[0-9a-f]{64}-comp\.png\]\(https://github\.com/acme/widget/blob/talos-evidence/issue-7/design/`)
	link := regexp.MustCompile(`- \[[0-9a-f]{64}-comp\.html\]\(https://github\.com/acme/widget/blob/talos-evidence/issue-7/design/`)
	if len(writes) != 1 || !strings.Contains(writes[0].body, "<!-- talos:design -->") ||
		!image.MatchString(writes[0].body) || !link.MatchString(writes[0].body) || strings.Contains(writes[0].body, "not attached") {
		t.Errorf("comments = %v", writes)
	}
}

// test-approval-markers.sh cases 1-5 (#94): comment-pr posts a text body or the
// contents of --body-file; a missing body file and a bare readable path as the
// body are refused before any request, the latter with a --body-file hint.
func TestRetiredCommentBodyGuards(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "body.md")
	special := "QA: PASS — `$HOME` & \"quotes\" <tags>\n"
	if err := os.WriteFile(file, []byte(special), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("GET "+repoPath+"/issues/9", ok(`{"number":9,"state":"open","pull_request":{}}`))
	f.on("POST "+repoPath+"/issues/9/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/pull/9#c1"}`})
	a := f.adapter(dir)
	wantOut(t, do(t, a, "", "comment-pr", "9", "plain words"), 0, "https://github.com/acme/widget/pull/9#c1\n")
	wantOut(t, do(t, a, "", "comment-pr", "9", "--body-file", file), 0, "https://github.com/acme/widget/pull/9#c1\n")
	writes := f.sent("POST ")
	if len(writes) != 2 || !strings.Contains(writes[0].body, "plain words") ||
		writes[1].body != dumps(newObject("body", strings.TrimSuffix(special, "\n"))) {
		t.Fatalf("writes = %v", writes)
	}
	got := do(t, a, "", "comment-pr", "9", "--body-file", filepath.Join(dir, "absent.md"))
	wantOut(t, got, 1, "")
	got = do(t, a, "", "comment-pr", "9", file)
	wantOut(t, got, 1, "")
	wantMessage(t, got, "--body-file")
	if len(f.sent("POST ")) != 2 {
		t.Errorf("a refused body was posted: %v", f.sent("POST "))
	}
}
