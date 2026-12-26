package filevcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const testSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// testEnv keeps Git away from the settings of the machine.
func testEnv(dir string, extra ...string) []string {
	return append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
	}, extra...)
}

func newIn(t *testing.T, dir string, env ...string) *Adapter {
	t.Helper()
	a, err := New(Options{Dir: dir, Env: testEnv(dir, env...)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func withPlan(t *testing.T, plan string, env ...string) (*Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "plan.md")
	write(t, path, plan)
	return newIn(t, dir, env...), path
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// status splits an error into the exit status and the message.
func status(t *testing.T, err error) (int, string) {
	t.Helper()
	if err == nil {
		return 0, ""
	}
	var e interface{ ExitCode() int }
	if !errors.As(err, &e) {
		t.Fatalf("error without an exit status: %v", err)
	}
	return e.ExitCode(), err.Error()
}

func do(t *testing.T, a *Adapter, stdin []byte, verb string, args ...string) (string, int, string) {
	t.Helper()
	out, err := a.Do(context.Background(), verb, args, stdin)
	code, msg := status(t, err)
	return string(out), code, msg
}

func ok(t *testing.T, a *Adapter, verb string, args ...string) string {
	t.Helper()
	out, code, msg := do(t, a, nil, verb, args...)
	if code != 0 {
		t.Fatalf("%s %q: exit %d: %s", verb, args, code, msg)
	}
	return out
}

func equal(t *testing.T, what, want, got string) {
	t.Helper()
	if want != got {
		t.Errorf("%s:\nwant %q\ngot  %q", what, want, got)
	}
}

func onlyFile(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("want only %s in its folder, got %v", filepath.Base(path), entries)
	}
}

func TestListIssues(t *testing.T) {
	a, path := withPlan(t, "# Plan\n\n- [ ] Add login page\n- [ ] Fix \"é\" 😀\n- [x] Old item <!-- id: 1 -->\n")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	want := `[
  {
    "id": "2",
    "title": "Add login page"
  },
  {
    "id": "3",
    "title": "Fix \"\u00e9\" \ud83d\ude00"
  }
]
`
	equal(t, "list", want, ok(t, a, "list-issues"))
	stored := "# Plan\n\n- [ ] Add login page <!-- id: 2 -->\n- [ ] Fix \"é\" 😀 <!-- id: 3 -->\n- [x] Old item <!-- id: 1 -->\n"
	equal(t, "plan", stored, read(t, path))
	equal(t, "second list", want, ok(t, a, "list-issues", "--no-body"))
	equal(t, "plan after it", stored, read(t, path))
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("mode is %v", st.Mode())
	}
	onlyFile(t, path)

	empty, _ := withPlan(t, "no items\n")
	equal(t, "empty list", "[]\n", ok(t, empty, "list-issues"))
	if _, code, _ := do(t, a, nil, "list-issues", "--issue", "2"); code != 2 {
		t.Errorf("list-issues --issue: exit %d", code)
	}
}

func TestItemsThatAreNotItems(t *testing.T) {
	a, path := withPlan(t, "- [X] upper\n* [ ] star\n- [ ] with <b>tag</b>\n-  [ ] wide\n  - [ ] nested\n")
	out := ok(t, a, "list-issues")
	if strings.Count(out, `"id"`) != 1 || !strings.Contains(out, `"nested"`) {
		t.Errorf("got %s", out)
	}
	equal(t, "plan", "- [X] upper\n* [ ] star\n- [ ] with <b>tag</b>\n-  [ ] wide\n  - [ ] nested <!-- id: 1 -->\n", read(t, path))
}

func TestViewIssue(t *testing.T) {
	a, path := withPlan(t, "- [ ] A <!-- id: 1 -->\n  note\n\n- [x] B <!-- id: 2 -->\n")
	equal(t, "open", "id: 1\ntitle: A\nstatus: open\ndetail:\n    note\n  \n", ok(t, a, "view-issue", "1"))
	equal(t, "closed", "id: 2\ntitle: B\nstatus: closed\ndetail:\n  \n", ok(t, a, "view-issue", "2", "--since-stage"))
	notes := a.Notices()
	if len(notes) != 1 || notes[0] != "pipeline-vcs: view-issue --since-stage: not implemented for provider 'file' -- falling back to full view-issue" {
		t.Errorf("notices: %q", notes)
	}
	if len(a.Notices()) != 0 {
		t.Error("notices are kept after they were read")
	}

	write(t, path, "- [ ] New")
	equal(t, "no detail", "id: 1\ntitle: New\nstatus: open\n", ok(t, a, "view-issue", "1"))
	write(t, path, "- [ ] New\n")
	_, code, msg := do(t, a, nil, "view-issue", "9")
	if code != 1 || msg != "pipeline-vcs: no item with id 9 in "+path {
		t.Errorf("unknown id: exit %d: %s", code, msg)
	}
	equal(t, "ids are stored even so", "- [ ] New <!-- id: 1 -->\n", read(t, path))
}

func TestCommentIssue(t *testing.T) {
	a, path := withPlan(t, "- [ ] A <!-- id: 1 -->\n- [ ] B <!-- id: 2 -->\n")
	equal(t, "stdout", "Commented on item #1\n", ok(t, a, "comment-issue", "1", "hi\n- [ ] x\r- [x] y\r\n  * [X] z"))
	equal(t, "boxes are escaped", "- [ ] A <!-- id: 1 -->\n  hi\n  - \\[ ] x\n  - \\[x] y\n    * \\[X] z\n- [ ] B <!-- id: 2 -->\n", read(t, path))
	ok(t, a, "comment-issue", "1", "later")
	if !strings.Contains(read(t, path), "z\n  later\n- [ ] B") {
		t.Errorf("a second comment follows the first: %q", read(t, path))
	}

	write(t, path, "- [ ] A <!-- id: 1 -->\n")
	ok(t, a, "comment-issue", "1", "end")
	equal(t, "the last item keeps its blank detail line", "- [ ] A <!-- id: 1 -->\n\n  end", read(t, path))

	write(t, path, "# P\r\n  - [ ] A\r\nkeep \t\r\n\x0cend")
	ok(t, a, "comment-issue", "1", "x\ny")
	equal(t, "line ends", "# P\r\n  - [ ] A <!-- id: 1 -->\r\n    x\r\n    y\r\nkeep \t\r\n\x0cend", read(t, path))
	onlyFile(t, path)
}

func TestBodySources(t *testing.T) {
	a, path := withPlan(t, "- [ ] A <!-- id: 1 -->")
	body := filepath.Join(filepath.Dir(path), "body.txt")
	write(t, body, "from file\n\n")
	ok(t, a, "comment-issue", "1", "--body-file", "body.txt")
	equal(t, "file", "- [ ] A <!-- id: 1 -->\n  from file", read(t, path))

	write(t, path, "- [ ] A <!-- id: 1 -->")
	if _, code, msg := do(t, a, []byte("-\n"), "comment-issue", "1", "--body-file", "-"); code != 0 {
		t.Fatalf("stdin: exit %d: %s", code, msg)
	}
	equal(t, "stdin", "- [ ] A <!-- id: 1 -->\n  -", read(t, path))

	before := read(t, path)
	write(t, body, strings.Repeat("x", bodyMaxFile+1))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"1", "-"}, "--body-file -"},
		{[]string{"1", "--body", "-"}, "--body-file -"},
		{[]string{"1", "--body-file", "-"}, "stdin is closed"},
		{[]string{"1", "--body-file", "none"}, "cannot read 'none'"},
		{[]string{"1", "--body-file", "."}, "cannot read '.'"},
		{[]string{"1", "--body-file", "body.txt"}, "longer than 65536 characters"},
		{[]string{"1", "--body-file"}, "looks like a flag"},
		{[]string{"1", "body.txt"}, "looks like a file path"},
		{[]string{"1", strings.Repeat("x", bodyMaxRunes+1)}, "longer than 65536 characters"},
		{[]string{"1", strings.Repeat("é", 60001)}, "longer than 120000 bytes"},
		{[]string{"1", "${HEADER} says $VERDICT"}, "placeholder(s): HEADER VERDICT --"},
		{[]string{"1", "```\n$PR"}, "placeholder(s): PR --"},
		{[]string{"1", "bad \xff byte"}, "not valid UTF-8"},
	} {
		_, code, msg := do(t, a, nil, "comment-issue", tc.args...)
		if code != 1 || !strings.Contains(msg, tc.want) {
			t.Errorf("%.60q: exit %d: %s", tc.args, code, msg)
		}
	}
	equal(t, "plan after the refusals", before, read(t, path))
	ok(t, a, "comment-issue", "1", "costs $5, `$HEADER`, $$PR, ${foo}\n```\n$PR\n```")
}

func TestProjectTemplates(t *testing.T) {
	a, path := withPlan(t, "- [ ] A <!-- id: 1 -->", EnvTemplatesDir+"=tpl")
	dir := filepath.Join(filepath.Dir(path), "tpl")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "a.md"), "$OWN_NAME")
	write(t, filepath.Join(dir, "b.md"), "\xff")
	_, code, msg := do(t, a, nil, "comment-issue", "1", "still $OWN_NAME")
	if code != 1 || !strings.Contains(msg, "OWN_NAME") {
		t.Errorf("exit %d: %s", code, msg)
	}
	if n := a.Notices(); len(n) != 1 || !strings.Contains(n[0], "b.md") {
		t.Errorf("notices: %q", n)
	}
}

func TestCloseIssue(t *testing.T) {
	const plan = "- [ ] A <!-- id: 1 -->\ntail\n"
	for _, tc := range []struct {
		name  string
		stdin []byte
		args  []string
		want  string
	}{
		{"text", nil, []string{"1", "done\n- [ ] more"}, "- [x] A <!-- id: 1 -->\n  resolved: done\n  - \\[ ] more\ntail\n"},
		{"default", nil, []string{"1"}, "- [x] A <!-- id: 1 -->\n  resolved: resolved\ntail\n"},
		{"none", nil, []string{"1", "--no-comment"}, "- [x] A <!-- id: 1 -->\ntail\n"},
		{"stdin", []byte("ok\n"), []string{"1", "--body-file", "-"}, "- [x] A <!-- id: 1 -->\n  resolved: ok\ntail\n"},
	} {
		a, path := withPlan(t, plan)
		out, code, msg := do(t, a, tc.stdin, "close-issue", tc.args...)
		if code != 0 {
			t.Errorf("%s: exit %d: %s", tc.name, code, msg)
		}
		equal(t, tc.name+" stdout", "Closed item #1\n", out)
		equal(t, tc.name, tc.want, read(t, path))
	}
	a, path := withPlan(t, plan)
	if _, code, _ := do(t, a, nil, "close-issue", "1", "bad \xff"); code != 1 {
		t.Errorf("not UTF-8: exit %d", code)
	}
	equal(t, "plan", plan, read(t, path))
}

func TestCreateIssue(t *testing.T) {
	dir := t.TempDir()
	a := newIn(t, dir)
	path := filepath.Join(dir, "plan.md")
	out := ok(t, a, "create-issue", "T", "/dev/null", "--dry-run")
	equal(t, "dry run", "[dry-run] file: would append '- [ ] T' to "+path+"\n", out)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a dry run made the plan: %v", err)
	}
	equal(t, "first id", "1\n", ok(t, a, "create-issue", "T", "body.md", "--label", "x"))
	equal(t, "new plan", "\n- [ ] T <!-- id: 1 -->\n", read(t, path))

	write(t, path, "- [ ] Old <!-- id: 3 -->\n  quoted <!-- id: 99999999999999999999 -->")
	equal(t, "next id", "100000000000000000000\n", ok(t, a, "create-issue", "New"))
	equal(t, "plan", "- [ ] Old <!-- id: 3 -->\n  quoted <!-- id: 99999999999999999999 -->\n- [ ] New <!-- id: 100000000000000000000 -->\n", read(t, path))

	before := read(t, path)
	for _, title := range []string{"a\n- [x] b", "a\r- [x] b", "bad \xff"} {
		if _, code, _ := do(t, a, nil, "create-issue", title); code != 1 {
			t.Errorf("%q: exit %d", title, code)
		}
	}
	equal(t, "plan after the refusals", before, read(t, path))
	ok(t, a, "create-issue", "Use <b>")
	if len(a.Notices()) != 1 {
		t.Error("no notice about a title that is not listed")
	}
}

func TestDryRun(t *testing.T) {
	const plan = "- [ ] A\n- [ ] B <!-- id: 4 -->\n"
	a, path := withPlan(t, plan)
	equal(t, "list", "[dry-run] would write "+path+":\n  1: - [ ] A <!-- id: 5 -->\n  2: - [ ] B <!-- id: 4 -->\n"+
		"[\n  {\n    \"id\": \"5\",\n    \"title\": \"A\"\n  },\n  {\n    \"id\": \"4\",\n    \"title\": \"B\"\n  }\n]\n",
		ok(t, a, "list-issues", "--dry-run"))
	equal(t, "comment", "[dry-run] would append to item #4 in "+path+":\n    x\n", ok(t, a, "comment-issue", "--dry-run", "4", "x"))
	equal(t, "close", "[dry-run] would close item #4 in "+path+" and append:   resolved: x\n", ok(t, a, "close-issue", "4", "x", "--dry-run"))
	equal(t, "close, no comment", "[dry-run] would close item #4 in "+path+" (--no-comment)\n", ok(t, a, "close-issue", "4", "--no-comment", "--dry-run"))
	equal(t, "plan", plan, read(t, path))
}

func TestPlanFileProblems(t *testing.T) {
	dir := t.TempDir()
	a := newIn(t, dir)
	path := filepath.Join(dir, "plan.md")
	_, code, msg := do(t, a, nil, "list-issues")
	if code != 1 || msg != "pipeline-vcs: file not found: "+path {
		t.Errorf("missing: exit %d: %s", code, msg)
	}
	if _, code, _ := do(t, a, nil, "batch-members", "3"); code != 3 {
		t.Errorf("batch-members without a list: exit %d", code)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, code, msg := do(t, a, nil, "list-issues"); code != 1 || !strings.Contains(msg, "not a regular file") {
		t.Errorf("directory: exit %d: %s", code, msg)
	}

	b, path := withPlan(t, "- [ ] A \xff\n")
	if _, code, msg := do(t, b, nil, "list-issues"); code != 1 || !strings.Contains(msg, "not valid UTF-8") {
		t.Errorf("not UTF-8: exit %d: %s", code, msg)
	}
	equal(t, "plan", "- [ ] A \xff\n", read(t, path))
}

func TestPlanElsewhere(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	target := filepath.Join(other, "real.md")
	write(t, target, "- [ ] A\n")
	link := filepath.Join(dir, "todo.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"todo.md", target} {
		a, err := New(Options{Dir: dir, Endpoint: endpoint, Env: testEnv(dir)})
		if err != nil {
			t.Fatal(err)
		}
		ok(t, a, "comment-issue", "1", "x")
	}
	equal(t, "target", "- [ ] A <!-- id: 1 -->\n\n  x\n  x", read(t, target))
	onlyFile(t, target)
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v %v", st, err)
	}
}

func TestConcurrentWriters(t *testing.T) {
	const writers = 12
	dir := t.TempDir()
	path := filepath.Join(dir, "plan.md")
	write(t, path, "- [ ] First <!-- id: 1 -->\n")
	errs := make(chan error, 2*writers)
	var wg sync.WaitGroup
	for i := range writers {
		a := newIn(t, dir)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := a.Do(context.Background(), "create-issue", []string{fmt.Sprintf("item %d", i)}, nil)
			errs <- err
			_, err = a.Do(context.Background(), "comment-issue", []string{"1", fmt.Sprintf("note %d.", i)}, nil)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	plan := read(t, path)
	for i := range writers {
		for _, want := range []string{fmt.Sprintf("- [ ] item %d <", i), fmt.Sprintf("  note %d.", i), fmt.Sprintf("<!-- id: %d -->", i+2)} {
			if strings.Count(plan, want) != 1 {
				t.Errorf("%q is not there once:\n%s", want, plan)
			}
		}
	}
	onlyFile(t, path)
}

func TestWriterWithoutLock(t *testing.T) {
	a, path := withPlan(t, "one\n")
	calls := 0
	_, err := a.edit(context.Background(), &call{verb: "comment-issue"}, func(text string) change {
		if calls++; calls == 1 {
			write(t, path, text+"from an editor\n")
		}
		return change{next: text + "two\n"}
	})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "plan", "one\nfrom an editor\ntwo\n", read(t, path))
}

func TestLockedPlan(t *testing.T) {
	a, path := withPlan(t, "- [ ] A\n")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.Do(ctx, "list-issues", nil, nil)
	if code, _ := status(t, err); code != 1 {
		t.Errorf("exit %d", code)
	}
	equal(t, "plan", "- [ ] A\n", read(t, path))
}

func TestOtherVerbs(t *testing.T) {
	const naFmt = "file mode: %s not applicable in file mode"
	const label = "file mode: label tracking not applicable (pipeline state = checkbox)"
	digest := strings.Repeat("0", 64)
	for _, tc := range []struct {
		line   string
		code   int
		stdout string
		text   string // the message, or the notice of a no-op
	}{
		{"create-pr b t body.md --draft", 0, "", "file mode: no PR created — developer should commit to branch and record it via comment-issue"},
		{"create-pr b - body.md", 1, "", "pipeline-vcs: create-pr: no title on stdin"},
		{"merge-pr 7 --sha " + testSHA, 0, "", "file mode: no PR to merge — orchestrator should close-issue directly after verifying the branch"},
		{"merge-pr 7 --sha abc", 1, "", "pipeline-vcs: merge-pr: --sha needs a 40-character lowercase hex commit sha (got 'abc'); nothing merged"},
		{"assign-pr 7", 0, "", "file mode: assign-pr not applicable — no PRs in file mode"},
		{"checkout-pr 7", 0, "", "file mode: checkout-pr not applicable — use 'git checkout <branch>'"},
		{"approve-pr 7 fine", 0, "", "file mode: approve-pr not applicable — no PR review in file mode"},
		{"label-issue 7 --add x", 0, "", label},
		{"label-pr 7 --add x --remove y", 0, "", label},
		{"label-pr 7 --add", 2, "", "pipeline-vcs: label-pr: --add needs a value; Usage: label-pr <n> [--add <label>]... [--remove <label>]... [--require-marker]"},
		{"diff-pr 7", 0, "", fmt.Sprintf(naFmt, "diff-pr")},
		{"pr-checks 7", 0, "", fmt.Sprintf(naFmt, "pr-checks")},
		{"list-prs", 0, "", fmt.Sprintf(naFmt, "list-prs")},
		{"view-pr 7", 0, "", fmt.Sprintf(naFmt, "view-pr")},
		{"find-pr 7", 0, "", fmt.Sprintf(naFmt, "find-pr")},
		{"check-pr-files 7", 0, "", fmt.Sprintf(naFmt, "check-pr-files")},
		{"check-pr-body 7", 0, "", fmt.Sprintf(naFmt, "check-pr-body")},
		{"check-pr-body x", 2, "", "pipeline-vcs: check-pr-body: <pr> must be a number (got 'x')"},
		{"pr-files 7", 0, "", fmt.Sprintf(naFmt, "pr-files")},
		{"check-closing-keyword 7 1", 0, "", fmt.Sprintf(naFmt, "check-closing-keyword")},
		{"check-epic-acceptance 7", 0, "", fmt.Sprintf(naFmt, "check-epic-acceptance")},
		{"rerun-ci 7", 0, "", fmt.Sprintf(naFmt, "rerun-ci")},
		{"rerun-ci --sha " + testSHA, 1, "", "pipeline-vcs: rerun-ci --sha: not supported for provider file"},
		{"ready-pr 7", 2, "", "pipeline-vcs: ready-pr: not supported for provider file (exit 2, unverified)"},
		{"draft-pr 7", 2, "", "pipeline-vcs: draft-pr: not supported for provider file (exit 2, unverified)"},
		{"pr-is-draft 7", 2, "", "pipeline-vcs: pr-is-draft: not supported for provider file (exit 2, unverified)"},
		{"pr-ci-runs 7", 2, "", "pipeline-vcs: pr-ci-runs: not supported for provider file (exit 2, unverified)"},
		{"pr-closes-issue 7 1", 2, "", "pipeline-vcs: pr-closes-issue: not supported for provider file (exit 2, unverified)"},
		{"update-branch 7", 2, "", fmt.Sprintf(naFmt, "update-branch")},
		{"issue-assignees 7", 2, "", fmt.Sprintf(naFmt, "issue-assignees")},
		{"unassign-issue 7 x", 2, "", fmt.Sprintf(naFmt, "unassign-issue")},
		{"list-assignees", 2, "", fmt.Sprintf(naFmt, "list-assignees")},
		{"current-user", 1, "", ""},
		{"renders-mermaid", 1, "", ""},
		{"resolve-repo", 1, "", ""},
		{"list-default-commits", 1, "", "pipeline-vcs: list-default-commits: not available for provider file (no commits or PR bodies to read)"},
		{"list-regresses", 1, "", "pipeline-vcs: list-regresses: not available for provider file (no commits or PR bodies to read)"},
		{"pr-mergeable 7", 2, "UNKNOWN\n", fmt.Sprintf(naFmt, "pr-mergeable")},
		{"pr-checks-required 7", 1, "", "pipeline-vcs: pr-checks-required: not supported for provider file (fail closed)"},
		{"pr-checks-required 7 --wait 0010", 1, "", "pipeline-vcs: pr-checks-required: not supported for provider file (fail closed)"},
		{"pr-checks-required 7 --wait 3601", 2, "", ""},
		{"ci-failure-excerpt 7", 0, "ci-failure-excerpt: unavailable (the file provider has no CI log reader)\n", ""},
		{"has-spec 1", 1, "", "pipeline-vcs: has-spec: not implemented for provider 'file'"},
		{"post-approval 7 qa", 1, "", "pipeline-vcs: post-approval: not implemented for provider 'file'"},
		{"post-verdict 7 qa", 1, "", "pipeline-vcs: post-verdict: not implemented for provider 'file'"},
		{"conflict-files 7", 1, "", "pipeline-vcs: conflict-files: not implemented for provider 'file'"},
		{"edit-pr-body 7", 2, "", "pipeline-vcs: edit-pr-body: not implemented for provider 'file'"},
		{"mark-needs-owner 7 x", 2, "", "pipeline-vcs: mark-needs-owner: not implemented for provider 'file'"},
		{"list-needs-owner --json", 2, "", "pipeline-vcs: list-needs-owner: not implemented for provider 'file'"},
		{"upsert-pr-comment 7", 2, "", "pipeline-vcs: upsert-pr-comment: not implemented for provider 'file'"},
		{"attach-files 7 f", 2, "", "pipeline-vcs: attach-files: not implemented for provider 'file'"},
		{"attach-design 7 f", 2, "", "pipeline-vcs: attach-design: not implemented for provider 'file'"},
		{"evidence-prune", 2, "", "pipeline-vcs: evidence-prune: not implemented for provider 'file'"},
		{"list-merged-prs", 2, "", "pipeline-vcs: list-merged-prs: not implemented for provider 'file'"},
		{"enqueue-pr 7", 2, "", "pipeline-vcs: enqueue-pr: not implemented for provider 'file'"},
		{"enqueue-pr 7 --sha x", 1, "", ""},
		{"rate-limit", 2, "", "pipeline-vcs: rate-limit: not implemented for provider 'file'"},
		{"cancel-pr-runs 7", 2, "", "pipeline-vcs: cancel-pr-runs: not implemented for provider 'file'"},
		{"cancel-ref-runs x", 2, "", "pipeline-vcs: cancel-ref-runs: not implemented for provider 'file'"},
		{"list-sprint", 2, "", "pipeline-vcs: list-sprint: not implemented for provider 'file'"},
		{"post-threat-model 1", 2, "", "pipeline-vcs: post-threat-model: Usage: post-threat-model <n> --body-file <path|->"},
		{"post-design 1 --body-file -", 2, "", "pipeline-vcs: post-design: not implemented for provider 'file'"},
		{"previous-comment 7 x", 2, "", "pipeline-vcs: usage: previous-comment <pr> <sha256>"},
		{"previous-comment 7 " + digest, 1, "", "pipeline-vcs: unknown verb in file mode: read-comments"},
		{"batch-members x", 2, "", "pipeline-vcs: batch-members: usage: batch-members <lead>"},
		{"batch-members 1", 0, "", ""},
		{"check-approval-sha 7 --require-ci", 1, "", "check-approval-sha: ci: missing"},
		{"check-approval-sha 7", 1, "", "pipeline-vcs: unknown verb in file mode: check-approval-sha"},
		{"required-roles 7", 1, "", ""},
		{"comment-pr 7 text", 1, "", "pipeline-vcs: unknown verb in file mode: comment-pr"},
		{"comment-pr 7 -", 1, "", ""},
		{"slug-for x", 2, "", ""},
	} {
		words := strings.Fields(tc.line)
		a, path := withPlan(t, "- [ ] A <!-- id: 1 -->\n")
		out, code, msg := do(t, a, nil, words[0], words[1:]...)
		if code == 0 {
			msg = strings.Join(a.Notices(), "\n")
		} else if msg == "" {
			t.Errorf("%s: an error without a message", tc.line)
		}
		if code != tc.code || out != tc.stdout || (tc.text != "" && msg != tc.text) {
			t.Errorf("%s: exit %d, stdout %q, message %q", tc.line, code, out, msg)
		}
		equal(t, tc.line+": plan", "- [ ] A <!-- id: 1 -->\n", read(t, path))
	}
	for _, verb := range strings.Fields(`assign-issue base-protection check-attempt pr-behind pr-head
		pr-head-ref pr-merge-commit pr-state read-attempt read-comments record-attempt user-id no-such-verb`) {
		a, _ := withPlan(t, "")
		out, code, msg := do(t, a, nil, verb, "1")
		if code != 1 || out != "" || msg != "pipeline-vcs: unknown verb in file mode: "+verb {
			t.Errorf("%s: exit %d, stdout %q, message %q", verb, code, out, msg)
		}
	}
}

func TestCreatePRTitleFromStdin(t *testing.T) {
	a, _ := withPlan(t, "")
	if _, code, msg := do(t, a, []byte("\n  A title\n"), "create-pr", "b", "-", "body.md"); code != 0 {
		t.Errorf("exit %d: %s", code, msg)
	}
}

func TestMergeSnapshotIsRefused(t *testing.T) {
	a, _ := withPlan(t, "", "TALOS_MERGE_PR_LABELS=")
	if _, code, _ := do(t, a, nil, "merge-pr", "7"); code != 5 {
		t.Errorf("exit %d", code)
	}
}

func TestReadOnlyRun(t *testing.T) {
	a, path := withPlan(t, "- [ ] task\n", "TALOS_RESULT_READONLY=1")
	for _, verb := range []string{"list-issues", "view-issue", "comment-issue", "close-issue", "create-issue", "merge-pr", "no-such-verb"} {
		_, code, msg := do(t, a, nil, verb, "1")
		if code != 2 || msg != "pipeline-vcs: reason=result-readonly" {
			t.Errorf("%s: exit %d: %s", verb, code, msg)
		}
	}
	if _, code, _ := do(t, a, nil, "pr-mergeable", "1"); code != 2 {
		t.Errorf("pr-mergeable: exit %d", code)
	}
	equal(t, "plan", "- [ ] task\n", read(t, path))
}

func TestNew(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	write(t, file, "")
	for _, opts := range []Options{
		{Dir: filepath.Join(dir, "none")},
		{Dir: file},
		{Dir: dir, Endpoint: "https://example.invalid/plan.md"},
	} {
		_, err := New(opts)
		if code, _ := status(t, err); code != 1 {
			t.Errorf("%+v: %v", opts, err)
		}
	}
	a, err := New(Options{Dir: dir, Repo: "o/r", Token: "s3cret", Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "resolve-repo", "o/r\n", ok(t, a, "resolve-repo"))
	if _, code, msg := do(t, a, nil, "s3cret-verb"); code != 1 || strings.Contains(msg, "s3cret") {
		t.Errorf("exit %d: %s", code, msg)
	}
	if _, code, _ := do(t, a, nil, ""); code != 1 {
		t.Errorf("no verb: exit %d", code)
	}
}

// gitRepo makes a repository with one commit in a temporary folder and returns
// it, the commit and a function that runs Git there.
func gitRepo(t *testing.T) (string, string, func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = testEnv(dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("commit", "-q", "--allow-empty", "-m", "one")
	run("branch", "feature/x")
	return dir, run("rev-parse", "HEAD"), run
}

func TestRefChecksRequired(t *testing.T) {
	dir, sha, run := gitRepo(t)
	store := filepath.Join(dir, ".git", evidenceDir)
	table := filepath.Join(store, sha+".tsv")
	const required = EnvRequiredChecks + "=build\ntest"
	a := newIn(t, dir, required)
	check := func(a *Adapter, what, ref string, code int, stdout, text string) {
		t.Helper()
		out, got, msg := do(t, a, nil, "ref-checks-required", ref)
		if got == 0 {
			msg = strings.Join(a.Notices(), "\n")
		}
		if got != code || out != stdout || msg != text {
			t.Errorf("%s: exit %d, stdout %q, message %q", what, got, out, msg)
		}
	}
	const prefix = "pipeline-vcs: ref-checks-required: "
	const missing = "pr-checks-required: pending or missing: build, test"
	check(a, "no folder", sha, 2, "", missing)
	if err := os.Mkdir(store, 0o755); err != nil {
		t.Fatal(err)
	}
	check(a, "no table", sha, 2, "", missing)

	green := "build\tpass\t1m\thttps://ci/b\ntest\tpass\t2m\t\n"
	write(t, table, "lint\tfail\t0\t\n"+green)
	const passed = "pr-checks-required: all required checks passed: build, test"
	check(a, "sha", sha, 0, green, passed)
	check(a, "branch", "feature/x", 0, green, passed)

	write(t, table, "build\tpass\t1m\t\ntest\tcancel\t2m\t")
	check(a, "cancelled", sha, 1, "build\tpass\t1m\t\ntest\tcancel\t2m\t\n", "pr-checks-required: failed: test")
	write(t, table, "build\tpass\t1m\t\ntest\tskipping\t0\t\n")
	check(a, "skipped", sha, 2, "build\tpass\t1m\t\ntest\tskipping\t0\t\n", "pr-checks-required: pending or missing: test")

	for name, text := range map[string]string{
		"short line":     "build\tpass\n",
		"unknown state":  "build\tgreen\t1\t\n",
		"repeated check": "build\tfail\t1\t\nbuild\tpass\t1\t\n",
		"not UTF-8":      "build\tpass\t1\t\xff\n",
		"NUL":            "build\tpass\t1\t\x00\n",
	} {
		write(t, table, text)
		check(a, name, sha, 3, "", prefix+"could not parse check evidence")
	}

	if err := os.Remove(table); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "t.tsv")
	write(t, outside, green)
	if err := os.Symlink(outside, table); err != nil {
		t.Fatal(err)
	}
	check(a, "linked table", sha, 3, "", prefix+"could not read check evidence")
	if err := os.Remove(table); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(table, 0o755); err != nil {
		t.Fatal(err)
	}
	check(a, "folder as table", sha, 3, "", prefix+"could not read check evidence")
	if err := os.Remove(table); err != nil {
		t.Fatal(err)
	}
	write(t, table, green)

	tree := filepath.Join(t.TempDir(), "linked")
	run("worktree", "add", "-q", "-b", "other", tree)
	check(newIn(t, tree, required), "linked worktree", "other", 0, green, passed)

	if err := os.Rename(store, store+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store+"-moved", store); err != nil {
		t.Fatal(err)
	}
	check(a, "linked folder", sha, 3, "", prefix+"could not read check evidence")

	for _, ref := range []string{"-x", "a..b", "a b", "x;y", ""} {
		check(a, "ref "+ref, ref, 3, "", prefix+"not a sha or a valid branch name")
	}
	check(a, "unknown branch", "nope", 3, "", prefix+"could not resolve nope")
	check(newIn(t, dir), "nothing required", sha, 3, "", prefix+"merge.required_checks is empty: nothing to judge")
	if _, code, _ := do(t, a, nil, "ref-checks-required"); code != 3 {
		t.Errorf("no ref: exit %d", code)
	}
}

func TestHostedPRChecks(t *testing.T) {
	dir, _, _ := gitRepo(t)
	store := filepath.Join(dir, ".git", evidenceDir)
	if err := os.Mkdir(store, 0o755); err != nil {
		t.Fatal(err)
	}
	table := filepath.Join(store, testSHA+".tsv")
	a := newIn(t, dir, EnvRequiredChecks+"=build")
	moved := strings.Repeat("b", 40)
	const green = "build\tpass\t1s\t\n"
	for _, tc := range []struct {
		name, verb, table string
		heads             []string
		code              int
		stdout            string
	}{
		{"no evidence, required", "pr-checks-required", "", []string{testSHA, testSHA}, 2, ""},
		{"no evidence", "pr-checks", "", []string{testSHA, testSHA}, 8, ""},
		{"moved head", "pr-checks-required", green, []string{testSHA, moved}, 2, ""},
		{"unreadable head", "pr-checks", green, []string{""}, 2, ""},
		{"green, required", "pr-checks-required", green, []string{testSHA, testSHA}, 0, ""},
		{"green", "pr-checks", green, []string{testSHA, testSHA}, 0, green},
		{"cancelled, required", "pr-checks-required", "build\tcancel\t1s\t\n", []string{testSHA, testSHA}, 1, ""},
		{"failed", "pr-checks", "x\tpending\t0\t\nbuild\tfail\t1s\t\n", []string{testSHA, testSHA}, 1, "x\tpending\t0\t\nbuild\tfail\t1s\t\n"},
		{"pending", "pr-checks", "x\tskipping\t0\t\n" + green, []string{testSHA, testSHA}, 8, "x\tskipping\t0\t\n" + green},
		{"repeated check", "pr-checks-required", green + green, []string{testSHA}, 2, ""},
	} {
		os.Remove(table)
		if tc.table != "" {
			write(t, table, tc.table)
		}
		asked := 0
		out, err := a.HostedPRChecks(context.Background(), tc.verb, []string{"9"}, func(_ context.Context, pr string) (string, error) {
			if pr != "9" || asked >= len(tc.heads) {
				return "", errors.New("unexpected head read")
			}
			asked++
			return tc.heads[asked-1], nil
		})
		if code, msg := status(t, err); code != tc.code || string(out) != tc.stdout {
			t.Errorf("%s: exit %d, stdout %q: %s", tc.name, code, out, msg)
		}
		if asked != len(tc.heads) {
			t.Errorf("%s: %d head reads", tc.name, asked)
		}
	}
	_, err := a.HostedPRChecks(context.Background(), "pr-checks", []string{"x"}, nil)
	if code, _ := status(t, err); code != 2 {
		t.Errorf("bad id: exit %d", code)
	}
}
