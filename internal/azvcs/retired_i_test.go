package azvcs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the Azure DevOps adapter (tests/retired-audit.tsv names each one), with
// the same inputs and expected outcomes.

// retiredIActive answers check-closing-keyword's reads: PR 9 links work item
// 42, which links nothing else, and the active pull requests come in pages of
// 1000 from page(skip, top).
func retiredIActive(page func(skip, top int) []string) func(seen) reply {
	return func(r seen) reply {
		switch {
		case strings.Contains(strings.ToLower(r.url), "/pullrequests/9/workitems"):
			return reply{body: `{"count":1,"value":[{"id":42}]}`}
		case strings.Contains(r.url, "/pullrequests/9"):
			return reply{body: prJSON(9, "active", headA)}
		case strings.Contains(r.url, "/workItems/42"):
			return reply{body: `{"id":42,"fields":{},"relations":[]}`}
		case strings.Contains(r.url, "searchCriteria.status=active"):
			var skip, top int
			for _, part := range strings.Split(r.url, "&") {
				fmt.Sscanf(part, "$skip=%d", &skip)
				fmt.Sscanf(part, "$top=%d", &top)
			}
			rows := page(skip, top)
			return reply{body: fmt.Sprintf(`{"count":%d,"value":[%s]}`, len(rows), strings.Join(rows, ","))}
		}
		return reply{status: 404, body: `{"message":"unexpected"}`}
	}
}

// retiredIGit runs git in dir with a throwaway identity and no user config.
func retiredIGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// test-conflict-files-gitlab-azure-766.sh (#766): conflict-files on Azure
// resolves the pull request's source branch, fetches refs/heads/<it> and
// prints the paths that conflict with origin/<base>, one per line: nothing
// for a clean merge, exit 2 when the head cannot be resolved, exit 1 for a
// bad argument, and the caller's checkout is left as it was.
func TestRetiredIAzureConflictFiles(t *testing.T) {
	for _, name := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	work := t.TempDir()
	retiredIGit(t, work, "init", "-q", "-b", "main")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		retiredIGit(t, work, "add", name)
		retiredIGit(t, work, "commit", "-qm", name)
	}
	write("f.txt", "base\n")
	retiredIGit(t, work, "checkout", "-qb", "fix/issue-7-cart")
	write("f.txt", "branch\n")
	retiredIGit(t, work, "checkout", "-qb", "fix/issue-8-clean", "main")
	write("g.txt", "new\n")
	retiredIGit(t, work, "checkout", "-q", "main")
	write("f.txt", "main\n")
	origin := t.TempDir()
	retiredIGit(t, origin, "clone", "-q", "--bare", work, origin)
	caller := filepath.Join(t.TempDir(), "caller")
	retiredIGit(t, work, "clone", "-q", origin, caller)
	before := retiredIGit(t, caller, "status", "--porcelain", "--branch") + retiredIGit(t, caller, "branch", "--list")

	conflict := func(source string) (string, int, string) {
		t.Helper()
		a, _ := adapter(t, func(o *Options) { o.Dir = caller }, func(r seen) reply {
			if source == "" {
				return reply{status: 404, body: `{"message":"no such pull request"}`}
			}
			return reply{body: strings.Replace(prJSON(9, "active", headA), "fix/issue-7-cart", source, 1)}
		})
		return run(t, a, "conflict-files", "9")
	}
	if out, code, message := conflict("fix/issue-7-cart"); code != 0 || out != "f.txt\n" {
		t.Errorf("a conflicting branch: exit %d, %q, %s", code, out, message)
	}
	if out, code, message := conflict("fix/issue-8-clean"); code != 0 || out != "" {
		t.Errorf("a clean branch: exit %d, %q, %s", code, out, message)
	}
	if out, code, _ := conflict(""); code != 2 || out != "" {
		t.Errorf("an unresolved head: exit %d, %q", code, out)
	}
	a, _ := adapter(t, func(o *Options) { o.Dir = caller }, fixed(prJSON(9, "active", headA)))
	if _, code, _ := run(t, a, "conflict-files", "nine"); code != 1 {
		t.Errorf("a bad argument: exit %d", code)
	}
	if after := retiredIGit(t, caller, "status", "--porcelain", "--branch") + retiredIGit(t, caller, "branch", "--list"); after != before {
		t.Errorf("the caller's checkout changed:\n%s\nwant\n%s", after, before)
	}
}

// test-current-user-transient-gitlab-azure.sh (#1497): an Azure current-user
// lookup that got no reliable answer (a 5xx) exits 4 with nothing on stdout,
// and a 401 stays a refused lookup, exit 3.
func TestRetiredIAzureCurrentUserTellsTransientFromRefused(t *testing.T) {
	for status, want := range map[int]int{502: 4, 503: 4, 401: 3} {
		a, _ := adapter(t, nil, func(seen) reply { return reply{status: status, body: `{"message":"no"}`} })
		if out, code, message := run(t, a, "current-user"); code != want || out != "" {
			t.Errorf("HTTP %d: exit %d, %q, %s", status, code, out, message)
		}
	}
}

// retiredIOther is an active pull request on an unrelated branch.
func retiredIOther(id int, ref string) string {
	return fmt.Sprintf(`{"pullRequestId":%d,"status":"active","sourceRefName":"refs/heads/%s"}`, id, ref)
}

// test-closing-keyword-siblings-cap.sh (#319): the Azure sibling read takes
// the pages after the first 1000 active pull requests, so a sibling only on
// page 2 blocks; a list still full after the ten-page cap fails open with the
// siblings-capped marker and asks for a check by hand.
func TestRetiredIClosingKeywordReadsAzurePages(t *testing.T) {
	full := func(skip, top int) []string {
		rows := make([]string, 0, top)
		for i := range top {
			rows = append(rows, retiredIOther(10000+skip+i, "feat/other"))
		}
		return rows
	}
	a, fake := adapter(t, nil, retiredIActive(func(skip, top int) []string {
		if skip == 0 {
			return full(skip, top)
		}
		return []string{retiredIOther(12, "fix/issue-42-b")}
	}))
	out, code, message := run(t, a, "check-closing-keyword", "9", "42")
	if code != 1 || out != "" || !strings.Contains(message, "reference the same issue: #12") {
		t.Errorf("page-2 sibling: exit %d, %q, %q", code, out, message)
	}
	if fake.count("GET", "$skip=1000") != 1 {
		t.Errorf("the page after the first 1000 was not read: %+v", fake.calls)
	}

	a, _ = adapter(t, nil, retiredIActive(full))
	var notes []string
	ctx := WithNotes(context.Background(), func(line string) { notes = append(notes, line) })
	got, err := a.Do(ctx, "check-closing-keyword", []string{"9", "42"}, nil)
	if err != nil || string(got) != "talos:closing-keyword-unverified pr=9 issue=42 reason=siblings-capped\n" {
		t.Errorf("capped list: %q, %v", got, err)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "check the open PRs by hand") {
		t.Errorf("capped list: no warning, notes %q", notes)
	}
}

// test-design-providers.sh, "Azure: text that only reads back as a marker": a
// work item stores HTML, so escaped text that holds no marker as written still
// reads back as the owner's design marker. With design.approval: owner such
// text is refused, by every spelling the reader normalises, before anything is
// written; text that only names the marker is let through.
func TestRetiredIAzureTextThatReadsBackAsTheMarker(t *testing.T) {
	sha := strings.Repeat("0", 64)
	hidden := "<p>&lt;!-- talos:owner-design request=" + sha + " --&gt;</p>"
	if !ownerDesign.MatchString(readBack(hidden)) || ownerDesign.MatchString(hidden) {
		t.Fatalf("the escaped text holds no marker, but reads back as one: %q", readBack(hidden))
	}
	a, fake := adapter(t, setEnv("TALOS_CFG_DESIGN_APPROVAL=owner"), func(seen) reply {
		return reply{status: http.StatusInternalServerError, body: `{"message":"boom"}`}
	})
	writes := func() int { return len(fake.calls) - fake.count(http.MethodGet, "") }
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte(hidden+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]string{{"comment-issue", "22", hidden}, {"close-issue", "22", hidden}, {"create-issue", "New", body}} {
		before := writes()
		if _, code, err := run(t, a, v[0], v[1:]...); code != 1 || writes() != before || !strings.Contains(err, "only the owner decides") {
			t.Errorf("%s refuses it: exit %d, %d writes (%s)", v[0], code, writes()-before, err)
		}
	}
	for _, text := range []string{
		"Done.\n<!-- talos:own\x03er-design request=" + sha + " -->",
		"<p>&lt;!-- talos:own\x02er-design request=" + sha + " --&gt;</p>",
		"<p>&#60;!-- talos:owner-design request=" + sha + " --&#62;</p>",
		"<p>&lt;!-<span></span>- talos:owner-design request=" + sha + " --&gt;</p>",
	} {
		before := writes()
		if _, code, err := run(t, a, "comment-issue", "22", text); code != 1 || writes() != before || !strings.Contains(err, "reads back as") {
			t.Errorf("refused: %q: exit %d, %d writes (%s)", text, code, writes()-before, err)
		}
	}
	named := "<p>The talos:owner-design&#32;marker &amp;lt;!-- is only named.</p>"
	if _, _, err := run(t, a, "comment-issue", "22", named); strings.Contains(err, "only the owner decides") {
		t.Errorf("text that reads back as no marker was refused: %s", err)
	}
}

// test-design-providers.sh, "the history": the tag history of a work item is
// read to its last page of updates and keeps only design:* tags; half a
// history, one that cannot be read, a garbled update or a rate limit that
// outlasts the retries is no history at all, so no decision counts.
func TestRetiredIAzureDesignHistoryIsReadWholeOrNotAtAll(t *testing.T) {
	update := func(before, after string) string {
		return `{"fields":{"System.Tags":{"oldValue":"` + before + `","newValue":"` + after + `"},` +
			`"System.ChangedDate":{"newValue":"2026-10-03T00:03:00Z"}},"revisedBy":{"uniqueName":"owner@example.test"}}`
	}
	// The first page is full: 199 updates that touch no tag, then the owner's.
	first := strings.Repeat(`{"fields":{}},`, 199) + update("bug", "bug; design:review")
	events := func(second reply) ([]any, bool) {
		a, _ := adapter(t, nil, func(s seen) reply {
			if !strings.Contains(s.url, "/updates?") {
				return reply{status: http.StatusNotFound, body: `{"message":"no"}`}
			}
			if strings.Contains(s.url, "$skip=0&") {
				return reply{body: `{"value":[` + first + `]}`}
			}
			return second
		})
		c := &call{a: a, ctx: context.Background(), verb: "view-issue", shared: &shared{}}
		return c.designEvents("22")
	}
	got, ok := events(reply{body: `{"value":[` + update("bug; design:review", "bug; design:approved") + `]}`})
	text := pyJSON(got)
	if !ok || len(got) != 3 || !strings.Contains(text, `"design:approved"`) || strings.Contains(text, "bug") {
		t.Fatalf("a history of two pages: %s, %v", text, ok)
	}
	for name, second := range map[string]reply{
		"page 2 fails": {status: http.StatusBadGateway, body: `{"message":"down"}`},
		"denied":       {status: http.StatusForbidden, body: `{"message":"no"}`},
		"garbage":      {body: `{"count":1}`},
		"undated":      {body: `{"value":[{"fields":{"System.Tags":{"oldValue":"","newValue":"design:approved"}}}]}`},
		"rate limited": {status: http.StatusTooManyRequests, body: `{"message":"slow down"}`},
	} {
		if got, ok := events(second); ok {
			t.Errorf("%s: read as %v", name, got)
		}
	}
}

// test-designer-stage.sh AC9/AC10: on Azure a design is posted as a draft that
// is no spec, read back as every reader will see it, and only then edited into
// the spec. A read-back that differs in any way, or that fails, and an edit
// that fails delete the draft, so the previous spec stays the latest; a delete
// that fails too says to delete it by hand. The refusal is one line naming the
// first line that differs.
func TestRetiredIAzureDesignIsADraftUntilChecked(t *testing.T) {
	design := "**PM spec:** s\n\n- [ ] AC1 x (test)\n\n**Tests:** `tests/a.sh`\n\n## Design\nkind: flow\n```mermaid\nflowchart TD\n    a --> b\n```\nDrawn."
	type outcome struct {
		code             int
		message          string
		posted, readOnce bool
		patched, deleted int
		draftWasNotASpec bool
	}
	post := func(body, from, to string, getFails, patchFails, deleteFails bool) outcome {
		t.Helper()
		var o outcome
		stored := ""
		a, _ := adapter(t, nil, func(s seen) reply {
			switch {
			case s.method == http.MethodPost && strings.Contains(s.url, "/workItems/22/comments?"):
				var sent struct{ Text string }
				_ = json.Unmarshal([]byte(s.body), &sent)
				o.posted, stored = true, strings.ReplaceAll(sent.Text, from, to)
				o.draftWasNotASpec = strings.HasPrefix(sent.Text, "<p>Design draft")
				return reply{body: `{"id":5}`}
			case s.method == http.MethodGet && strings.Contains(s.url, "/workItems/22/comments/5?"):
				o.readOnce = true
				if getFails {
					return reply{status: http.StatusInternalServerError, body: `{"message":"down"}`}
				}
				return reply{body: `{"id":5,"text":` + strconv.Quote(stored) + `}`}
			case s.method == http.MethodPatch && strings.Contains(s.url, "/workItems/22/comments/5?"):
				o.patched++
				if patchFails {
					return reply{status: http.StatusInternalServerError, body: `{"message":"down"}`}
				}
				return reply{body: `{"id":5}`}
			case s.method == http.MethodDelete && strings.Contains(s.url, "/workItems/22/comments/5?"):
				o.deleted++
				if deleteFails {
					return reply{status: http.StatusInternalServerError, body: `{"message":"down"}`}
				}
				return reply{status: http.StatusNoContent}
			}
			t.Errorf("unexpected request %s %s", s.method, s.url)
			return reply{status: http.StatusNotFound}
		})
		c := &call{a: a, ctx: context.Background(), verb: "post-design", shared: &shared{}}
		o.code = c.postChecked("22", body)
		o.message = strings.Join(c.notes, "\n")
		return o
	}
	if o := post(design, "", "", false, false, false); o.code != 0 || !o.draftWasNotASpec || o.patched != 1 || o.deleted != 0 {
		t.Errorf("AC9 a read-back identical to what was posted keeps the comment: %+v", o)
	}
	o := post(strings.Replace(design, "**PM spec:** s", "**PM spec:** s <!-- open", 1), "", "", false, false, false)
	if o.code != 1 || o.patched != 0 || o.deleted != 1 || strings.Count(o.message, "\n") != 0 || !regexp.MustCompile(`line [0-9]+`).MatchString(o.message) {
		t.Errorf("AC9 an unclosed <!-- changes the read-back: %+v", o)
	}
	o = post(design, "Drawn.", "Drawn!", false, false, false)
	if o.code != 1 || o.patched != 0 || o.deleted != 1 || !strings.Contains(o.message, `posted "Drawn.", read back "Drawn!"`) ||
		!strings.Contains(o.message, "design: refused, this provider's comment round-trip changed the spec") {
		t.Errorf("AC9 any read-back that differs is refused: %+v", o)
	}
	o = post(design, "Drawn.", "Drawn!", false, false, true)
	if o.code != 1 || o.patched != 0 || !strings.Contains(o.message, "delete it by hand") {
		t.Errorf("AC10 a read-back that differs and a delete that fails: %+v", o)
	}
	o = post(design, "", "", false, true, false)
	if o.code != 1 || o.patched != 1 || o.deleted != 1 || strings.Contains(o.message, "by hand") {
		t.Errorf("AC10 an edit that fails deletes the draft: %+v", o)
	}
	o = post(design, "", "", false, true, true)
	if o.code != 1 || !strings.Contains(o.message, "delete it by hand") {
		t.Errorf("AC10 an edit and a delete that both fail: %+v", o)
	}
	o = post(design, "", "", true, false, false)
	if o.code != 1 || o.patched != 0 || o.deleted != 1 || !strings.Contains(o.message, "could not be read back") {
		t.Errorf("AC10 a read-back that fails deletes the draft: %+v", o)
	}
}

// test-dev-checklist-831.sh AC5 (#831), Azure: check-pr-body passes a
// description with both the positive-control list and the AC to test map,
// names each missing section on a line of its own, refuses a non-numeric PR
// with exit 2 and fails closed when the description cannot be fetched.
func TestRetiredICheckPRBody(t *testing.T) {
	pull := func(description string, status int) func(seen) reply {
		return func(s seen) reply {
			if s.method != http.MethodGet || !strings.Contains(strings.ToLower(s.url), "/pullrequests/9") {
				t.Errorf("unexpected request %s %s", s.method, s.url)
				return reply{status: http.StatusNotFound, body: `{"message":"no"}`}
			}
			if status != 0 {
				return reply{status: status, body: `{"message":"down"}`}
			}
			return reply{body: `{"pullRequestId":9,"status":"active","description":` + strconv.Quote(description) + `}`}
		}
	}
	for _, c := range []struct {
		name, body string
		code       int
		missing    []string
	}{
		{"both sections filled in", "Summary\n\nPositive controls:\n- t.sh: guard lets valid input through\n\nAC to test map:\n- AC1: t.sh - AC1 works\n", 0, nil},
		{"no Positive controls section", "Summary\n\nAC to test map:\n- AC1: t.sh - AC1 works\n", 1, []string{"positive-control list"}},
		{"no AC to test map section", "Summary\n\nPositive controls:\n- t.sh: guard lets valid input through\n", 1, []string{"AC to test map"}},
		{"both labels with nothing under them", "Summary\n\nPositive controls:\n\nAC to test map:\n", 1, []string{"positive-control list", "AC to test map"}},
		{"heading, bold and quote marks, any case", "## **Positive controls**:\n> - one\n### ac-to-test map\n- AC1: x\n", 0, nil},
		{"a label whose next line is the other label", "Positive controls:\nAC to test map: AC1 is t.sh\n", 1, []string{"positive-control list"}},
		{"a longer word or a mid-line mention", "Positive controlsX: no\nNo AC to test map here\n", 1, []string{"positive-control list", "AC to test map"}},
	} {
		a, _ := adapter(t, nil, pull(c.body, 0))
		_, code, err := run(t, a, "check-pr-body", "9")
		want := []string{}
		for _, m := range c.missing {
			want = append(want, "check-pr-body: missing "+m)
		}
		if code != c.code || err != strings.Join(want, "\n") {
			t.Errorf("%s: exit %d, %q", c.name, code, err)
		}
	}
	a, _ := adapter(t, nil, pull("", 0))
	if _, code, _ := run(t, a, "check-pr-body", "abc"); code != 2 {
		t.Errorf("a non-numeric PR: exit %d", code)
	}
	a, _ = adapter(t, nil, pull("", http.StatusInternalServerError))
	if _, code, _ := run(t, a, "check-pr-body", "9"); code != 1 {
		t.Errorf("a failed fetch: exit %d", code)
	}
}

// test-diff-pr-stat-gitlab-azure-766.sh AC5-AC12 (#766), Azure: diff-pr diffs
// origin/<target>...origin/<source> after fetching both; --stat prints what
// GitHub prints (a rename under its new path, a binary file as +0 -0, then the
// totals), and without it the full diff. An unresolved source or target, or a
// failed fetch, prints nothing and exits 1, never an earlier fetch's diff nor
// a diff against the default base. A branch named like a git option is a
// branch, and a PR into another branch diffs against that one.
func TestRetiredIAzureDiffPR(t *testing.T) {
	for _, name := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	work := t.TempDir()
	retiredIGit(t, work, "init", "-q", "-b", "main")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "l1\nl2\nl3\n")
	write("old.txt", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n")
	write("gone.txt", "g1\ng2\n")
	retiredIGit(t, work, "add", ".")
	retiredIGit(t, work, "commit", "-qm", "seed")
	retiredIGit(t, work, "checkout", "-qb", "feature/stat")
	write("a.txt", "l1\nl2x\nl3\nl4\n")
	retiredIGit(t, work, "mv", "old.txt", "new.txt")
	write("new.txt", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n10\n")
	retiredIGit(t, work, "rm", "-q", "gone.txt")
	write("bin.dat", "bin\x00ary\x00")
	retiredIGit(t, work, "add", ".")
	retiredIGit(t, work, "commit", "-qm", "feature: modify, rename, delete, add binary")
	retiredIGit(t, work, "update-ref", "refs/heads/--upload-pack=x", "HEAD")
	retiredIGit(t, work, "checkout", "-q", "main")
	write("main-only.txt", "main only\n")
	retiredIGit(t, work, "add", ".")
	retiredIGit(t, work, "commit", "-qm", "main: moves on")
	retiredIGit(t, work, "checkout", "-qb", "release")
	write("rel.txt", "rel\n")
	retiredIGit(t, work, "add", ".")
	retiredIGit(t, work, "commit", "-qm", "release: own file")
	retiredIGit(t, work, "checkout", "-qb", "topic")
	write("topic.txt", "topic\n")
	retiredIGit(t, work, "add", ".")
	retiredIGit(t, work, "commit", "-qm", "topic: own file")
	retiredIGit(t, work, "checkout", "-q", "main")
	origin := filepath.Join(t.TempDir(), "origin.git")
	retiredIGit(t, work, "clone", "-q", "--bare", work, origin)
	caller := filepath.Join(t.TempDir(), "caller")
	retiredIGit(t, work, "clone", "-q", origin, caller)

	diff := func(source, target string, args ...string) (string, int, string) {
		t.Helper()
		pr := strings.Replace(prJSON(9, "active", headA), `"refs/heads/fix/issue-7-cart"`, strconv.Quote("refs/heads/"+source), 1)
		pr = strings.Replace(pr, `"refs/heads/main"`, strconv.Quote("refs/heads/"+target), 1)
		if source == "" {
			pr = strings.Replace(pr, `"sourceRefName":"refs/heads/",`, "", 1)
		}
		if target == "" {
			pr = strings.Replace(pr, `"targetRefName":"refs/heads/",`, "", 1)
		}
		a, _ := adapter(t, func(o *Options) { o.Dir = caller }, fixed(pr))
		return run(t, a, "diff-pr", append([]string{"9"}, args...)...)
	}
	want := " a.txt | +2 -1\n bin.dat | +0 -0\n gone.txt | +0 -2\n new.txt | +1 -1\n 4 files changed, 3 insertions(+), 4 deletions(-)\n"
	if out, code, err := diff("feature/stat", "main", "--stat"); code != 0 || out != want {
		t.Errorf("AC5 --stat: exit %d, %q (%s)", code, out, err)
	}
	if out, code, _ := diff("", "main", "--stat"); code != 1 || out != "" {
		t.Errorf("AC5 an unresolved source: exit %d, %q", code, out)
	}
	out, code, err := diff("feature/stat", "main")
	if code != 0 || !strings.Contains(out, "diff --git a/a.txt b/a.txt") || strings.Contains(out, "files changed") || strings.Contains(out, "main-only") {
		t.Errorf("AC6 the full diff: exit %d, %q (%s)", code, out, err)
	}
	for _, flag := range [][]string{nil, {"--stat"}} {
		out, code, err := diff("feature/stat", "", flag...)
		if code != 1 || out != "" || !strings.Contains(err, "could not resolve PR #9 target branch") {
			t.Errorf("AC10 %q an unresolved target: exit %d, %q (%s)", flag, code, out, err)
		}
	}
	if out, code, err := diff("--upload-pack=x", "main"); code != 0 || !strings.Contains(out, "diff --git a/a.txt b/a.txt") {
		t.Errorf("AC11 a source branch named like an option: exit %d, %q (%s)", code, out, err)
	}
	if out, code, err := diff("topic", "release"); code != 0 || out != retiredIGit(t, work, "diff", "release...topic")+"\n" {
		t.Errorf("AC12 a PR into another branch: exit %d, %q (%s)", code, out, err)
	}
	checkout := func(source string) (int, string) {
		t.Helper()
		pr := strings.Replace(prJSON(9, "active", headA), `"refs/heads/fix/issue-7-cart"`, strconv.Quote("refs/heads/"+source), 1)
		a, _ := adapter(t, func(o *Options) { o.Dir = caller }, fixed(pr))
		_, code, err := run(t, a, "checkout-pr", "9")
		return code, err
	}
	feature := retiredIGit(t, work, "rev-parse", "feature/stat")
	if code, err := checkout("feature/stat"); code != 0 || retiredIGit(t, caller, "rev-parse", "HEAD") != feature ||
		retiredIGit(t, caller, "rev-parse", "--abbrev-ref", "HEAD") != "HEAD" {
		t.Errorf("AC15 checkout-pr checks out the head, detached: exit %d (%s)", code, err)
	}
	retiredIGit(t, caller, "checkout", "-q", "main")
	if code, err := checkout("--upload-pack=x"); code != 0 || retiredIGit(t, caller, "rev-parse", "HEAD") != feature {
		t.Errorf("AC11 checkout-pr of a branch named like an option: exit %d (%s)", code, err)
	}
	retiredIGit(t, caller, "checkout", "-q", "main")
	// A git whose fetch dies before it writes FETCH_HEAD: an unreachable remote
	// empties FETCH_HEAD instead, which would hide a checkout of the stale one.
	retiredIGit(t, caller, "fetch", "-q", "origin", "refs/heads/feature/stat")
	real, missing := exec.LookPath("git")
	if missing != nil {
		t.Fatal(missing)
	}
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte("#!/bin/sh\n[ \"$1\" = fetch ] && exit 128\nexec \""+real+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := retiredIGit(t, caller, "rev-parse", "HEAD")
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if code, err := checkout("feature/stat"); code != 1 || !strings.Contains(err, "pipeline-vcs: checkout-pr: git fetch origin feature/stat failed") ||
		retiredIGit(t, caller, "rev-parse", "HEAD") != before {
		t.Errorf("AC14 checkout-pr with a failed fetch: exit %d (%s)", code, err)
	}
	t.Setenv("PATH", strings.TrimPrefix(os.Getenv("PATH"), shim+string(os.PathListSeparator)))

	retiredIGit(t, caller, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	for _, flag := range [][]string{nil, {"--stat"}} {
		out, code, err := diff("feature/stat", "main", flag...)
		if code != 1 || out != "" || !strings.Contains(err, "pipeline-vcs: diff-pr: git fetch origin main feature/stat failed") {
			t.Errorf("AC7/AC8 %q a failed fetch: exit %d, %q (%s)", flag, code, out, err)
		}
	}
}

// test-events-reverts-fixforwards-800.sh AC2, AC4 and AC5 (#800), Azure:
// list-default-commits prints the same [{sha, subject, date}] shape from the
// git commits API with --since as searchCriteria.fromDate, and a full last
// page is the page cap (exit 1, no partial list); list-regresses reads work
// items and PRs, takes a `Regresses:` line at the start of a (HTML) line of a
// work item description, never mid-line, and prints the same shape.
func TestRetiredIAzureRevertAndFixForwardReads(t *testing.T) {
	commits := `{"value":[{"commitId":"aaa111","comment":"Revert \"feat: x (#799) (#804)\"\n\nbody","committer":{"date":"2026-10-14T10:00:00Z"}},{"commitId":"bbb222","comment":"feat: y (#805)","committer":{"date":"2026-10-13T10:00:00Z"}}]}`
	a, fake := adapter(t, nil, func(s seen) reply {
		if s.method == http.MethodGet && strings.Contains(s.url, "/commits?") {
			return reply{body: commits}
		}
		t.Errorf("unexpected request %s %s", s.method, s.url)
		return reply{status: http.StatusNotFound, body: `{"message":"no"}`}
	})
	out, code, errs := run(t, a, "list-default-commits", "--since", "2026-10-01")
	if want := `[{"sha": "aaa111", "subject": "Revert \"feat: x (#799) (#804)\"", "date": "2026-10-14T10:00:00Z"}, {"sha": "bbb222", "subject": "feat: y (#805)", "date": "2026-10-13T10:00:00Z"}]` + "\n"; code != 0 || out != want {
		t.Errorf("AC2 commits: exit %d %q (%s)", code, out, errs)
	}
	if len(fake.calls) != 1 || !strings.Contains(fake.calls[0].url, "searchCriteria.fromDate=2026-10-01") {
		t.Errorf("AC2 the commit read: %+v", fake.calls)
	}

	full := make([]string, 100)
	for i := range full {
		full[i] = `{"commitId":"c` + strconv.Itoa(i) + `","comment":"feat: c","committer":{"date":"2026-10-13T10:00:00Z"}}`
	}
	a, _ = adapter(t, nil, func(seen) reply { return reply{body: `{"value":[` + strings.Join(full, ",") + `]}`} })
	if out, code, _ := run(t, a, "list-default-commits"); code != 1 || out != "" {
		t.Errorf("AC5 commits at the page cap: exit %d %q", code, out)
	}

	a, _ = adapter(t, nil, func(s seen) reply {
		url := strings.ToLower(s.url)
		switch {
		case strings.Contains(url, "/wiql"):
			return reply{body: `{"workItems":[{"id":820},{"id":830}]}`}
		case strings.Contains(url, "workitems"):
			return reply{body: `{"value":[{"id":820,"fields":{"System.Id":820,"System.CreatedDate":"2026-10-17T08:00:00Z","System.Description":"<p>intro<br>\n<strong>Regresses:</strong> #804</p>"}},` +
				`{"id":830,"fields":{"System.Id":830,"System.CreatedDate":"2026-10-17T09:00:00Z","System.Description":"<p>see <strong>Regresses:</strong> #5 mid-line</p>"}}]}`}
		case strings.Contains(url, "/pullrequests"):
			return reply{body: `{"value":[{"pullRequestId":821,"creationDate":"2026-10-19T08:00:00Z","description":"**Regresses:** #804"}]}`}
		}
		t.Errorf("unexpected request %s %s", s.method, s.url)
		return reply{status: http.StatusNotFound, body: `{"message":"no"}`}
	})
	out, code, errs = run(t, a, "list-regresses")
	if want := `[{"number": 820, "kind": "issue", "date": "2026-10-17T08:00:00Z", "regresses": 804}, {"number": 821, "kind": "pr", "date": "2026-10-19T08:00:00Z", "regresses": 804}]` + "\n"; code != 0 || out != want {
		t.Errorf("AC4 regresses: exit %d %q (%s)", code, out, errs)
	}
}

// test-evidence-branch-810.sh AC1, AC3, AC4 and AC5 (#810), Azure: with no
// talos-evidence branch it is created (from all zeros) at the default branch's
// head before ONE push; on a branch already holding this head's folder the
// push edits the paths that are there and adds the new one at the branch head;
// the comment shows a screenshot inline and a video as a link; a refused push
// still posts the comment, listing every file as not attached with the status
// and the message, and exits 0.
func TestRetiredIAzureEvidenceBranch(t *testing.T) {
	const mainHead = "cccccccccccccccccccccccccccccccccccccccc"
	type world struct {
		branch    string
		there     []string
		push, ref reply
	}
	serve := func(w world) func(seen) reply {
		return func(r seen) reply {
			u := strings.ToLower(r.url)
			switch {
			case strings.Contains(u, "connectiondata"):
				return reply{body: account}
			case strings.Contains(u, "/refs?filter=heads/talos-evidence"):
				if w.branch == "" {
					return reply{body: `{"value":[]}`}
				}
				return reply{body: `{"value":[{"name":"refs/heads/talos-evidence","objectId":"` + w.branch + `"}]}`}
			case strings.Contains(u, "/refs?filter=heads/main"):
				return reply{body: `{"value":[{"name":"refs/heads/main","objectId":"` + mainHead + `"}]}`}
			case r.method == http.MethodPost && strings.Contains(u, "/refs?"):
				if w.ref.status != 0 {
					return w.ref
				}
				return reply{body: `{"value":[{"name":"refs/heads/talos-evidence","success":true}]}`}
			case strings.Contains(u, "/repositories/shop?"):
				return reply{body: `{"defaultBranch":"refs/heads/main"}`}
			case strings.Contains(u, "/items?"):
				var rows []string
				for _, p := range w.there {
					rows = append(rows, `{"path":"`+p+`"}`)
				}
				return reply{body: `{"value":[` + strings.Join(rows, ",") + `]}`}
			case strings.Contains(u, "/pushes?"):
				return w.push
			case strings.Contains(u, "/threads"):
				if r.method == http.MethodGet {
					return reply{body: `{"value":[]}`}
				}
				return reply{body: `{}`}
			}
			return reply{body: prJSON(5, "active", headA)}
		}
	}
	attach := func(w world, names ...string) (*service, string, int, string) {
		a, fake := adapter(t, nil, serve(w))
		for name, data := range map[string]string{"a.png": "\x89PNG-a", "b.webm": "WEBM\x00", "c.png": "\x89PNG-c"} {
			if err := os.WriteFile(filepath.Join(a.opts.Dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, code, msg := run(t, a, "attach-files", append([]string{"5"}, names...)...)
		return fake, out, code, msg
	}
	pushOf := func(fake *service) (old string, changes []string) {
		for _, c := range fake.calls {
			if c.method != http.MethodPost || !strings.Contains(c.url, "/pushes?") {
				continue
			}
			var push struct {
				RefUpdates []struct{ OldObjectID string } `json:"refUpdates"`
				Commits    []struct {
					Changes []struct {
						ChangeType string `json:"changeType"`
						Item       struct{ Path string }
					}
				}
			}
			if err := json.Unmarshal([]byte(c.body), &push); err != nil || len(push.RefUpdates) != 1 || len(push.Commits) != 1 {
				t.Fatalf("push body %s: %v", c.body, err)
			}
			for _, ch := range push.Commits[0].Changes {
				changes = append(changes, ch.ChangeType+":"+ch.Item.Path)
			}
			return push.RefUpdates[0].OldObjectID, changes
		}
		return "", nil
	}
	comment := func(fake *service) string {
		for _, c := range fake.calls {
			if c.method == http.MethodPost && strings.Contains(c.url, "/threads") {
				return c.body
			}
		}
		return ""
	}

	fake, out, code, msg := attach(world{push: reply{body: `{}`}}, "a.png", "b.webm")
	if code != 0 || out != "upserted pr=5 comment=created\n" {
		t.Fatalf("AC1 attach-files: %q %d %s", out, code, msg)
	}
	var created []map[string]string
	if fake.count(http.MethodPost, "/refs?") != 1 {
		t.Errorf("AC1 the branch is not created once")
	}
	for _, c := range fake.calls {
		if c.method == http.MethodPost && strings.Contains(c.url, "/refs?") {
			if err := json.Unmarshal([]byte(c.body), &created); err != nil || len(created) != 1 || created[0]["name"] != "refs/heads/talos-evidence" ||
				created[0]["newObjectId"] != mainHead || created[0]["oldObjectId"] != strings.Repeat("0", 40) {
				t.Errorf("AC1 the branch creation: %s", c.body)
			}
		}
	}
	if old, changes := pushOf(fake); fake.count(http.MethodPost, "/pushes?") != 1 || old != mainHead ||
		strings.Join(changes, " ") != "add:/pr-5/aaaaaaaa/a.png add:/pr-5/aaaaaaaa/b.webm" {
		t.Errorf("AC1 the push: %s %q", old, changes)
	}
	if body := comment(fake); !strings.Contains(body, `![a.png](`) || !strings.Contains(body, `[b.webm](`) || strings.Contains(body, `![b.webm]`) ||
		!strings.Contains(body, "/items?path=/pr-5/aaaaaaaa/a.png&") {
		t.Errorf("AC4 the comment: %s", body)
	}

	fake, _, code, _ = attach(world{branch: headB, there: []string{"/pr-5/aaaaaaaa/a.png", "/pr-5/aaaaaaaa/b.webm"}, push: reply{body: `{}`}}, "a.png", "b.webm", "c.png")
	if old, changes := pushOf(fake); code != 0 || fake.count(http.MethodPost, "/refs?") != 0 || old != headB ||
		strings.Join(changes, " ") != "edit:/pr-5/aaaaaaaa/a.png edit:/pr-5/aaaaaaaa/b.webm add:/pr-5/aaaaaaaa/c.png" {
		t.Errorf("AC2/AC3 a present branch: exit %d, old %s, %q", code, old, changes)
	}

	fake, _, code, msg = attach(world{branch: headB, push: reply{status: http.StatusForbidden, body: `{"message":"TF401027: you need the GenericContribute permission"}`}}, "a.png", "b.webm")
	body := comment(fake)
	if code != 0 || body == "" {
		t.Fatalf("AC5 a refused push: exit %d, comment %q (%s)", code, body, msg)
	}
	for _, name := range []string{"a.png", "b.webm"} {
		if !strings.Contains(body, name+": not attached (403: TF401027: you need the GenericContribute permission)") {
			t.Errorf("AC5 %s is not listed with the status and the message: %s", name, body)
		}
	}
	if strings.Contains(body, "![a.png](") {
		t.Errorf("AC5 a refused file has an image: %s", body)
	}

	fake, _, code, _ = attach(world{ref: reply{status: http.StatusBadRequest, body: `{"message":"the ref name is refused"}`}, push: reply{body: `{}`}}, "a.png", "b.webm")
	body = comment(fake)
	if code != 0 || fake.count(http.MethodPost, "/pushes?") != 0 || !strings.Contains(body, "a.png: not attached (400: the ref name is refused)") ||
		!strings.Contains(body, "b.webm: not attached (400: the ref name is refused)") {
		t.Errorf("AC5 a refused branch creation: exit %d, %d pushes, comment %s", code, fake.count(http.MethodPost, "/pushes?"), body)
	}
}

// test-evidence-prune-817.sh AC2, AC4 and AC6-AC9 (#817), Azure:
// evidence-prune --merged is one push based on the head it read, with a delete
// change for every file of the completed and abandoned PR folders only;
// --older-than goes by the newest evidence commit and never touches an active
// PR; a missing branch or an empty selection says so with no write; a refused
// push exits 1 naming azure, the status and the message; a PR whose state
// cannot be read keeps its folder.
func TestRetiredIAzureEvidencePrune(t *testing.T) {
	const head = "cccccccccccccccccccccccccccccccccccccccc"
	old := time.Now().UTC().Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	young := time.Now().UTC().Add(-5 * 24 * time.Hour).Format(time.RFC3339)
	files := []string{"pr-1/01234567/a.png", "pr-1/01234567/b.webm", "pr-2/89abcdef/c.png", "pr-2/89abcdef/d.png",
		"pr-3/01234567/e.png", "pr-4/01234567/f.png", "pr-9/01234567/g.png", "README.md", "notes/x.txt"}
	missing := reply{status: http.StatusNotFound, body: `{"message":"TF401180: not found"}`}
	pr := func(status string) reply { return reply{body: `{"pullRequestId":1,"status":"` + status + `"}`} }
	three := map[string]reply{"1": pr("completed"), "2": pr("abandoned"), "3": pr("active"), "4": missing, "9": missing}
	dates := map[string]string{"1": old, "2": young, "3": old}
	world := func(branch bool, prs map[string]reply, push reply) (*Adapter, *service) {
		return adapter(t, nil, func(r seen) reply {
			u := strings.ToLower(r.url)
			switch {
			case strings.Contains(u, "/refs?filter=heads/talos-evidence"):
				if !branch {
					return reply{body: `{"value":[]}`}
				}
				return reply{body: `{"value":[{"name":"refs/heads/talos-evidence","objectId":"` + head + `"}]}`}
			case strings.Contains(u, "/items?"):
				rows := []string{`{"path":"/pr-1","isFolder":true,"gitObjectType":"tree"}`}
				for _, p := range files {
					rows = append(rows, `{"path":"/`+p+`","gitObjectType":"blob"}`)
				}
				return reply{body: `{"value":[` + strings.Join(rows, ",") + `]}`}
			case strings.Contains(u, "/pullrequests/"):
				n := regexp.MustCompile(`/pullrequests/([0-9]+)`).FindStringSubmatch(u)[1]
				if a, ok := prs[n]; ok {
					return a
				}
			case strings.Contains(u, "/commits?"):
				n := regexp.MustCompile(`itempath=/pr-([0-9]+)`).FindStringSubmatch(u)[1]
				if date, ok := dates[n]; ok {
					return reply{body: `{"value":[{"committer":{"date":"` + date + `"}}]}`}
				}
				return reply{body: `{"value":[]}`}
			case strings.Contains(u, "/pushes?"):
				return push
			}
			t.Errorf("unexpected request %s %s", r.method, r.url)
			return missing
		})
	}
	deleted := func(fake *service) string {
		var out []string
		for _, c := range fake.calls {
			if c.method != http.MethodPost {
				continue
			}
			var push struct {
				RefUpdates []struct {
					OldObjectID string `json:"oldObjectId"`
				} `json:"refUpdates"`
				Commits []struct {
					Changes []struct {
						ChangeType string `json:"changeType"`
						Item       struct{ Path string }
					}
				}
			}
			if err := json.Unmarshal([]byte(c.body), &push); err != nil || len(push.RefUpdates) != 1 || push.RefUpdates[0].OldObjectID != head || len(push.Commits) != 1 {
				t.Fatalf("the push %s: %v", c.body, err)
			}
			for _, ch := range push.Commits[0].Changes {
				if ch.ChangeType != "delete" {
					t.Errorf("a %s change in the prune", ch.ChangeType)
				}
				out = append(out, strings.TrimPrefix(ch.Item.Path, "/"))
			}
		}
		return strings.Join(out, " ")
	}
	const both = "pr-1/01234567/a.png pr-1/01234567/b.webm pr-2/89abcdef/c.png pr-2/89abcdef/d.png"
	done := reply{body: `{"pushId":1}`}

	a, fake := world(true, three, done)
	out, code, msg := run(t, a, "evidence-prune", "--merged")
	if code != 0 || out != "pruned pr=1 reason=merged\npruned pr=2 reason=closed\npruned folders=2 files=4\n" || fake.count(http.MethodPost, "") != 1 || deleted(fake) != both {
		t.Errorf("AC2: exit %d %q (%s), deleted %q", code, out, msg, deleted(fake))
	}
	a, fake = world(true, three, done)
	out, code, _ = run(t, a, "evidence-prune", "--older-than", "30")
	if code != 0 || deleted(fake) != "pr-1/01234567/a.png pr-1/01234567/b.webm" || !strings.Contains(out, "pruned pr=1 reason=older") || strings.Contains(out, "pr=3") {
		t.Errorf("AC4: exit %d %q", code, out)
	}
	a, fake = world(false, nil, done)
	if out, code, _ := run(t, a, "evidence-prune", "--merged"); code != 0 || out != "evidence-prune: no talos-evidence branch\n" || fake.count(http.MethodPost, "") != 0 {
		t.Errorf("AC6: exit %d %q", code, out)
	}
	a, fake = world(true, map[string]reply{"1": pr("active"), "2": pr("active"), "3": pr("active"), "4": missing, "9": missing}, done)
	if out, code, _ := run(t, a, "evidence-prune", "--merged"); code != 0 || out != "evidence-prune: nothing to prune\n" || fake.count(http.MethodPost, "") != 0 {
		t.Errorf("AC7 only active PRs: exit %d %q", code, out)
	}
	a, fake = world(true, three, done)
	if out, code, _ := run(t, a, "evidence-prune", "--older-than", "90"); code != 0 || out != "evidence-prune: nothing to prune\n" || fake.count(http.MethodPost, "") != 0 {
		t.Errorf("AC7 nothing old enough: exit %d %q", code, out)
	}
	a, _ = world(true, three, reply{status: http.StatusBadRequest, body: `{"message":"TF401019: the push was refused"}`})
	if _, code, msg := run(t, a, "evidence-prune", "--merged"); code != 1 || !strings.Contains(msg, "evidence-prune: azure refused (400): TF401019: the push was refused") {
		t.Errorf("AC8: exit %d %q", code, msg)
	}
	a, fake = world(true, map[string]reply{"1": pr("completed"), "2": pr("abandoned"), "3": pr("active"), "4": {status: http.StatusInternalServerError, body: `{"message":"down"}`}, "9": missing}, done)
	if _, code, msg := run(t, a, "evidence-prune", "--merged"); code != 0 || deleted(fake) != both {
		t.Errorf("AC9: exit %d (%s), deleted %q", code, msg, deleted(fake))
	}
}

// test-design-built-providers.sh AC14 (#1661): pr-merge-commit of a completed
// squash merge names lastMergeCommit, the target branch's commit, never the PR
// head (lastMergeSourceCommit).
func TestRetiredIAzurePRMergeCommitOfASquashMerge(t *testing.T) {
	const head, merge = "0123456789abcdef0123456789abcdef01234567", "fedcba9876543210fedcba9876543210fedcba98"
	a, _ := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "/pullrequests/5") {
			return reply{body: `{"pullRequestId":5,"status":"completed","lastMergeSourceCommit":{"commitId":"` + head + `"},"lastMergeCommit":{"commitId":"` + merge + `"}}`}
		}
		return reply{status: 404, body: `{}`}
	})
	if out, code, msg := run(t, a, "pr-merge-commit", "5"); code != 0 || out != merge+"\n" {
		t.Errorf("pr-merge-commit: %q exit %d (%s), want %s", out, code, msg, merge)
	}
}

// test-map-refresh-889.sh AC1/AC2 on Azure (#889): list-merged-prs prints
// number, issue (null when unknown), title and merge time, newest first,
// completed only and since the date; an abandoned PR and one merged before the
// date are left out; a PR with no branch or keyword takes its linked work item.
// A failed read and a list that never ends (the page cap) exit 1 and print
// nothing.
func TestRetiredIAzureListMergedPRs(t *testing.T) {
	pr := func(n int, status, closed, branch, title, body string) string {
		return fmt.Sprintf(`{"pullRequestId":%d,"status":%q,"closureDate":%q,"creationDate":"2026-11-01T00:00:00Z","sourceRefName":"refs/heads/%s","title":%q,"description":%q,`+
			`"repository":{"id":"r1","project":{"id":"p1"}}}`, n, status, closed, branch, title, body)
	}
	rows := []string{
		pr(14, "completed", "2026-11-12T10:00:00Z", "chore/x", "chore", ""),
		pr(12, "abandoned", "2026-11-11T12:00:00Z", "fix/issue-3-y", "dropped", ""),
		pr(11, "completed", "2026-11-11T10:00:00Z", "topic", "fix it", "Closes #7"),
		pr(10, "completed", "2026-11-10T10:00:00Z", "feat/issue-5-z", "feature", ""),
		pr(15, "completed", "2026-11-09T10:00:00Z", "plain", "linked", ""),
		pr(13, "completed", "2026-10-01T10:00:00Z", "feat/issue-8-o", "old", ""),
	}
	a, _ := adapter(t, nil, func(r seen) reply {
		url := strings.ToLower(r.url)
		switch {
		case strings.Contains(url, "searchcriteria.status=completed"):
			return reply{body: fmt.Sprintf(`{"count":%d,"value":[%s]}`, len(rows), strings.Join(rows, ","))}
		case strings.Contains(url, "/pullrequests/15/workitems"):
			return reply{body: `{"count":2,"value":[{"id":21},{"id":9}]}`}
		case strings.Contains(url, "/workitems"):
			return reply{body: `{"count":0,"value":[]}`}
		case strings.Contains(url, "/pullrequests/14"):
			return reply{body: rows[0]}
		case strings.Contains(url, "/pullrequests/15"):
			return reply{body: rows[4]}
		}
		return reply{status: 404, body: `{"message":"unexpected"}`}
	})
	want := `[{"number": 14, "issue": null, "title": "chore", "mergedAt": "2026-11-12T10:00:00Z"}, ` +
		`{"number": 11, "issue": 7, "title": "fix it", "mergedAt": "2026-11-11T10:00:00Z"}, ` +
		`{"number": 10, "issue": 5, "title": "feature", "mergedAt": "2026-11-10T10:00:00Z"}, ` +
		`{"number": 15, "issue": 9, "title": "linked", "mergedAt": "2026-11-09T10:00:00Z"}]` + "\n"
	if out, code, msg := run(t, a, "list-merged-prs", "--since", "2026-11-01"); code != 0 || out != want {
		t.Errorf("AC1: exit %d (%s)\n got %s\nwant %s", code, msg, out, want)
	}

	a, _ = adapter(t, nil, func(seen) reply { return reply{status: 500, body: `{"message":"boom"}`} })
	if out, code, _ := run(t, a, "list-merged-prs", "--since", "2026-11-01"); code != 1 || out != "" {
		t.Errorf("AC2 a failed read: exit %d, stdout %q", code, out)
	}
	full := make([]string, 100)
	for i := range full {
		full[i] = pr(1000+i, "completed", "2026-11-12T10:00:00Z", "x", "t", "")
	}
	a, _ = adapter(t, nil, func(seen) reply {
		return reply{body: fmt.Sprintf(`{"count":100,"value":[%s]}`, strings.Join(full, ","))}
	})
	if out, code, msg := run(t, a, "list-merged-prs", "--since", "2026-11-01"); code != 1 || out != "" || !strings.Contains(msg, "page") {
		t.Errorf("AC2 a list that never ends: exit %d, stdout %q (%s)", code, out, msg)
	}
}
