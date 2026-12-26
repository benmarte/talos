package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mergeHost answers only the reads of one pull request and of the open list.
// Every head and base comes from the bare repository beside the test checkout.
type mergeHost struct {
	t                     *testing.T
	origin, branch        string
	pr                    int
	fork, closed, retired bool
	reads                 int
}

func (h *mergeHost) sha(branch string) string {
	out, err := exec.Command("git", "--git-dir", h.origin, "rev-parse", "refs/heads/"+branch).Output()
	if err != nil {
		h.t.Errorf("origin has no %s: %v", branch, err)
	}
	return strings.TrimSpace(string(out))
}

func (h *mergeHost) RoundTrip(r *http.Request) (*http.Response, error) {
	const pulls = "/repos/example/widget/pulls"
	path, found := strings.CutPrefix(r.URL.Path, pulls)
	if r.Method != "GET" || r.URL.Host != "api.github.com" || !found {
		h.t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		return nil, fmt.Errorf("refused")
	}
	h.reads++
	type object = map[string]any
	home := object{"full_name": "example/widget"}
	from := home
	if h.fork {
		from = object{"full_name": "someone/widget"}
	}
	status, answer := 404, any(object{"message": "not found"})
	if h.branch != "" {
		head := h.sha(h.branch)
		if h.retired {
			head = h.sha("main")
		}
		pr := object{"number": h.pr, "state": "open", "title": "change", "draft": false, "labels": []object{}, "user": object{"login": "author"},
			"head": object{"ref": h.branch, "sha": head, "repo": from}, "base": object{"ref": "main", "sha": h.sha("main"), "repo": home}}
		if path == "/"+strconv.Itoa(h.pr) {
			status, answer = 200, pr
		} else if path == "" {
			list := []object{pr}
			if h.closed {
				list = []object{}
			}
			status, answer = 200, list
		}
	}
	data, err := json.Marshal(answer)
	return &http.Response{StatusCode: status, Header: make(http.Header), Request: r, Body: io.NopCloser(bytes.NewReader(data))}, err
}

type mergeFixture struct {
	*testing.T
	*mergeHost
}

const mergeConfig = `{"base_branch":"main","vcs":{"provider":"github-api","repo":"example/widget"}%s}`

func newMergeFixture(t *testing.T, merge string) *mergeFixture {
	t.Helper()
	h := &mergeHost{t: t, origin: worktreeFixture(t)}
	http.DefaultTransport = h // worktreeFixture restores the previous one
	f := &mergeFixture{t, h}
	f.config(merge)
	f.base(map[string]string{"CHANGELOG.md": "# Changelog\n\n- existing\n", "README.md": "readme\n", "gen/src/a": "a\n", "gen/out": "a\n"})
	return f
}

// config belongs to the operator's checkout; it is never committed.
func (f *mergeFixture) config(merge string) {
	f.Helper()
	if merge != "" {
		merge = `,"merge":` + merge
	}
	wtWrite(f.T, "talos.pipeline.json", fmt.Sprintf(mergeConfig, merge))
	wtGit(f.T, "update-index", "--assume-unchanged", "talos.pipeline.json")
}

func (f *mergeFixture) commit(files map[string]string) string {
	f.Helper()
	for name, text := range files {
		if text == "" {
			wtGit(f.T, "--literal-pathspecs", "rm", "-q", "--", name)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			f.Fatal(err)
		}
		wtWrite(f.T, name, text)
		wtGit(f.T, "--literal-pathspecs", "add", "--", name)
	}
	wtGit(f.T, "commit", "-qm", "change")
	return wtGit(f.T, "rev-parse", "HEAD")
}

func (f *mergeFixture) base(files map[string]string) string {
	f.Helper()
	sha := f.commit(files)
	wtGit(f.T, "push", "-q", "origin", "main")
	return sha
}

// pull opens a request from main as it stands now.
func (f *mergeFixture) pull(pr int, branch string, files map[string]string) string {
	f.Helper()
	f.pr, f.branch = pr, branch
	wtGit(f.T, "checkout", "-qb", branch)
	sha := f.commit(files)
	wtGit(f.T, "push", "-q", "origin", branch)
	wtGit(f.T, "checkout", "-q", "main")
	wtGit(f.T, "branch", "-qD", branch)
	return sha
}

func (f *mergeFixture) show(name string) string {
	f.Helper()
	return wtGit(f.T, "--git-dir", f.origin, "show", f.branch+":"+name)
}

func (f *mergeFixture) worktrees() string {
	f.Helper()
	var paths []string
	for line := range strings.Lines(wtGit(f.T, "worktree", "list", "--porcelain")) {
		if strings.HasPrefix(line, "worktree ") {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "")
}

func (f *mergeFixture) merge(want int, args ...string) (string, string) {
	f.Helper()
	trees, status := f.worktrees(), wtGit(f.T, "status", "--porcelain")
	var out, diag bytes.Buffer
	if code := run(f.Context(), append([]string{"mergebase"}, args...), &out, &diag); code != want {
		f.Fatalf("mergebase %q: exit %d, want %d, stdout %q, stderr %q", args, code, want, out.String(), diag.String())
	}
	if got := f.worktrees(); got != trees {
		f.Fatalf("left a worktree behind:\n%s", got)
	}
	if got := wtGit(f.T, "status", "--porcelain"); got != status {
		f.Fatalf("changed the operator's checkout:\n%s", got)
	}
	return out.String(), diag.String()
}

// refused runs a merge that must leave the branch exactly as it was.
func (f *mergeFixture) refused(want int, reason string, args ...string) {
	f.Helper()
	before := f.sha(f.branch)
	out, diag := f.merge(want, args...)
	if out != "" || !strings.Contains(diag, reason) {
		f.Fatalf("mergebase %q: stdout %q, stderr %q, want %q", args, out, diag, reason)
	}
	if got := f.sha(f.branch); got != before {
		f.Fatalf("refused merge moved %s to %s", f.branch, got)
	}
}

func TestMergebaseLists(t *testing.T) {
	f := newMergeFixture(t, "")
	for _, tc := range []struct{ merge, union, generated string }{
		{"", `["CHANGELOG.md"]`, `[]`},
		{`{"union_paths":["CHANGELOG.md","docs/*.md"]}`, `["CHANGELOG.md", "docs/*.md"]`, `[]`},
		{`{"union_paths":"a.md, b.md","generated_paths":["gen/*"]}`, `["a.md", "b.md"]`, `[]`},
		{`{"generate_command":"make gen"}`, `["CHANGELOG.md"]`, `[]`},
		{`{"generated_paths":["gen/*","../up","*.pem"],"generate_command":"make gen"}`, `["CHANGELOG.md"]`, `["gen/*"]`},
		// What pipeline-mergebase.sh printed for these names.
		{`{"union_paths":["docs/é.md","a&b<c>.md","sp ace: more.md","漢😀.md"]}`, `["docs/\u00e9.md", "a&b<c>.md", "sp ace: more.md", "\u6f22\ud83d\ude00.md"]`, `[]`},
		{`{"union_paths":[]}`, `["CHANGELOG.md"]`, `[]`},
	} {
		f.config(tc.merge)
		union, _ := f.merge(0, "--union-list")
		generated, notes := f.merge(0, "--generated-list")
		if union != tc.union+"\n" || generated != tc.generated+"\n" {
			t.Errorf("%s: union %q, generated %q", tc.merge, union, generated)
		}
		if ignored := strings.Count(notes, "ignored"); strings.Contains(tc.merge, "../up") != (ignored == 2) {
			t.Errorf("%s: ignored entries not named: %q", tc.merge, notes)
		}
	}
	if f.reads != 0 {
		t.Fatal("a list asked the host")
	}
	// A list only reads the configuration, so a restricted stage may ask too.
	t.Setenv("TALOS_RESULT_READONLY", "1")
	f.merge(0, "--union-list")
	f.config(`{"union_paths":["scripts/*"]}`)
	f.merge(1, "--union-list")
	f.config(`{"union_paths":["*.pem"]}`)
	f.merge(3, "--union-list")
}

func TestMergebaseUsage(t *testing.T) {
	f := newMergeFixture(t, "")
	for _, args := range [][]string{
		nil, {"0"}, {"-1"}, {"x"}, {"7", "8"}, {"7", "--union-paths"}, {"--union-paths", "a", "7"}, {"--union-list", "7"},
		{"--regenerate"}, {"--regenerate", "dir"}, {"--regenerate", "", "7"}, {"--regenerate", "dir", "x"}, {"--regenerate", "dir", "7", "x"},
	} {
		if out, diag := f.merge(1, args...); out != "" || !strings.Contains(diag, "usage: talos mergebase") {
			t.Errorf("%q: stdout %q, stderr %q", args, out, diag)
		}
	}
	if f.reads != 0 {
		t.Fatal("bad arguments reached the host")
	}
}

func TestMergebaseUnion(t *testing.T) {
	f := newMergeFixture(t, "")
	const seed = "# Changelog\n\n- existing\n"
	head := f.pull(50, "topic-50", map[string]string{"CHANGELOG.md": seed + "- from the PR\n", "own.txt": "mine\n"})
	tip := f.base(map[string]string{"CHANGELOG.md": seed + "- from the base\n", "other.txt": "theirs\n"})
	for key, value := range map[string]string{"TALOS_SYNC_HEAD": tip, "TALOS_SYNC_BASE": head, "TALOS_SYNC_TREE": wtGit(t, "rev-parse", tip+"^{tree}")} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			(&mergeFixture{t, f.mergeHost}).refused(1, "sync: ", "50")
		})
	}
	out, _ := f.merge(0, "50")
	pushed := f.sha("topic-50")
	if want := "pipeline-mergebase: merged main into topic-50 (mechanical union: CHANGELOG.md) and pushed\nhead=" + pushed + "\n"; out != want {
		t.Fatalf("receipt %q, want %q", out, want)
	}
	if got := f.show("CHANGELOG.md") + "\n"; got != seed+"- from the PR\n- from the base\n" {
		t.Fatalf("union lost an entry or its order: %q", got)
	}
	if f.show("own.txt") != "mine" || f.show("other.txt") != "theirs" {
		t.Fatal("merge lost an unconflicted file")
	}
	got := wtGit(t, "--git-dir", f.origin, "log", "-1", "--format=%P|%an|%ae|%s", pushed)
	if want := head + " " + tip + "|talos-mergebase|talos@local|chore: merge main into topic-50 (mechanical union: CHANGELOG.md)"; got != want {
		t.Fatalf("commit %q, want %q", got, want)
	}
	// The branch now holds the base, so there is nothing to merge.
	f.refused(1, "already up to date", "50")
}

func TestMergebaseRefusesWhatItCannotResolve(t *testing.T) {
	f := newMergeFixture(t, "")
	f.pull(51, "topic-51", map[string]string{"scripts/x.sh": "pr\n", "notes.txt": "pr\n", "README.md": "readme\npr\n", ".env": "KEY=pr\n"})
	f.base(map[string]string{"scripts/x.sh": "base\n"})
	f.refused(3, "not covered by merge.union_paths", "51")
	f.refused(3, `"scripts/x.sh"`, "51", "--union-paths", "notes.txt")
	for _, glob := range []string{"scripts/**", "tests/*", "*", "talos.pipeline.json", "**/x.sh"} {
		f.refused(1, "non-unionable", "51", "--union-paths", glob)
	}
	reads := f.reads
	for _, glob := range []string{"*.env", ".env", ".ENV", "credentials.json", "Credentials.JSON", "keys/*.pem"} {
		f.refused(3, "forbidden", "51", "--union-paths", glob)
	}
	if f.reads != reads {
		t.Fatal("asked the host before checking the paths")
	}
}

func TestMergebaseUnionPathsComeFromTheOperator(t *testing.T) {
	const weird = "notes [one]\tline\nmore.txt"
	f := newMergeFixture(t, "")
	f.base(map[string]string{"notes.txt": "old\n"})
	// The PR's own policy asks for more; only the caller's checkout decides.
	f.pull(56, "topic-56", map[string]string{"README.md": "readme\n- pr\n", weird: "pr add\n", "notes.txt": "",
		"talos.pipeline.json": fmt.Sprintf(mergeConfig, `,"merge":{"union_paths":["README.md","notes*.txt"]}`)})
	f.config("")
	f.base(map[string]string{"README.md": "readme\n- base\n", weird: "base add\n", "notes.txt": "kept\n"})
	f.refused(3, "not covered", "56")
	f.refused(3, "not covered", "56", "--union-paths", "README.md")
	f.config(`{"union_paths":["README.md","notes*.txt"]}`)
	out, _ := f.merge(0, "56")
	if !strings.Contains(out, "(mechanical union: README.md, notes*.txt)") {
		t.Fatalf("receipt does not name the paths: %q", out)
	}
	for name, want := range map[string]string{"README.md": "readme\n- pr\n- base", weird: "pr add\nbase add", "notes.txt": "kept"} {
		if got := f.show(name); got != want {
			t.Errorf("%q = %q, want %q", name, got, want)
		}
	}

	f.pull(58, "topic-58", map[string]string{"README.md": "readme\n<<<<<<< left\n", "notes.txt": "pr\n"})
	f.base(map[string]string{"README.md": "readme\nbase\n", "notes.txt": "base\n"})
	f.refused(1, "still has conflict markers", "58")
}

func TestMergebaseChecksThePullRequest(t *testing.T) {
	f := newMergeFixture(t, "")
	f.pull(60, "fix/issue-60-topic", map[string]string{"CHANGELOG.md": "pr\n"})
	f.base(map[string]string{"CHANGELOG.md": "base\n"})
	for name, change := range map[string]*bool{"fork": &f.fork, "closed": &f.closed, "moved head": &f.retired} {
		*change = true
		t.Logf("%s", name)
		f.refused(1, "sync: ", "60")
		*change = false
	}
	branch := f.branch
	f.branch = ""
	f.merge(1, "60")
	f.branch = branch

	for key, value := range map[string]string{"TALOS_RESULT_READONLY": "1", "TALOS_RESULT_CONTEXT": "x", "TALOS_ROLE": "developer", "TALOS_DISPATCH_ID": "x"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			reads := f.reads
			f := &mergeFixture{t, f.mergeHost}
			f.refused(1, "result-readonly", "60")
			f.refused(1, "result-readonly", "--regenerate", ".", "60")
			if f.reads != reads {
				t.Fatal("a stage reached the host")
			}
		})
	}

	now := time.Now().Unix()
	lease := fmt.Sprintf("issue=60 held=%d expires=%d pid=%d\n", now, now+600, os.Getppid())
	wtWrite(t, ".git/talos-lease.ledger", lease)
	f.refused(1, "leased by another run", "60")
	if got, err := os.ReadFile(".git/talos-lease.ledger"); err != nil || string(got) != lease {
		t.Fatalf("changed another run's lease: %q %v", got, err)
	}
	if err := os.Remove(".git/talos-lease.ledger"); err != nil {
		t.Fatal(err)
	}
	f.merge(0, "60")
}

const mergeGenerate = "cat gen/src/* | sort > gen/out"

func generatePolicy(command string) string {
	data, _ := json.Marshal(map[string]any{"generated_paths": []string{"gen/out"}, "generate_command": command, "union_paths": []string{"CHANGELOG.md"}})
	return string(data)
}

func TestMergebaseRegeneratesConflicts(t *testing.T) {
	f := newMergeFixture(t, "")
	f.pull(12, "topic-12", map[string]string{"gen/src/c": "c\n", "gen/out": "a\nc\n", "CHANGELOG.md": "pr\n"})
	f.base(map[string]string{"gen/src/b": "b\n", "gen/out": "a\nb\n", "CHANGELOG.md": "base\n"})
	f.refused(3, `"gen/out"`, "12")
	for command, reason := range map[string]string{
		mergeGenerate + "; exit 3":                      "generator exited 3",
		mergeGenerate + "; echo stray > stray.txt":      "outside merge.generated_paths",
		mergeGenerate + "; echo more >> README.md":      "outside merge.generated_paths",
		mergeGenerate + "; echo '<<<<<<< x' >> gen/out": "conflict marker",
	} {
		f.config(generatePolicy(command))
		f.refused(3, reason, "12")
	}
	// The command sees neither a login nor the operator's home.
	f.config(generatePolicy(`test -z "$GH_TOKEN" && test "$TALOS_RESULT_READONLY" = 1 && test "$HOME" != '` + os.Getenv("HOME") + `' && ` + mergeGenerate))
	out, _ := f.merge(0, "12")
	if !strings.Contains(out, "CHANGELOG.md; generated files regenerated)") {
		t.Fatalf("receipt hides the generator: %q", out)
	}
	if f.show("gen/out") != "a\nb\nc" || f.show("CHANGELOG.md") != "pr\nbase" {
		t.Fatalf("wrong merge: %q %q", f.show("gen/out"), f.show("CHANGELOG.md"))
	}
}

func TestMergebaseRegeneratesAQueueCandidate(t *testing.T) {
	f := newMergeFixture(t, "")
	f.config(generatePolicy(mergeGenerate))
	head := f.base(map[string]string{"gen/src/b": "b\n"})
	dir := filepath.Join(t.TempDir(), "candidate")
	wtGit(t, "worktree", "add", "-q", "--detach", dir, head)
	at := func(args ...string) string { return wtGit(t, append([]string{"-C", dir}, args...)...) }
	state := func() string { return at("rev-parse", "HEAD") + at("status", "--porcelain") + at("write-tree") }

	before := state()
	for command, reason := range map[string]string{
		mergeGenerate + "; exit 3":                    "generator exited 3",
		mergeGenerate + "; echo > stray":              "outside merge.generated_paths",
		mergeGenerate + "; echo '>>>>>>>' >> gen/out": "conflict marker",
	} {
		f.config(generatePolicy(command))
		if out, diag := f.merge(3, "--regenerate", dir, "12"); out != "" || !strings.Contains(diag, reason) || state() != before {
			t.Fatalf("%s: stdout %q, stderr %q, state %q", command, out, diag, state())
		}
	}
	f.config("")
	f.merge(1, "--regenerate", dir, "12")
	f.config(generatePolicy(mergeGenerate))

	// Nobody's work may be overwritten or committed.
	wtWrite(t, filepath.Join(dir, "README.md"), "edited\n")
	if _, diag := f.merge(3, "--regenerate", dir, "12"); !strings.Contains(diag, "uncommitted") {
		t.Fatalf("dirty candidate: %q", diag)
	}
	at("checkout", "-q", "--", ".")
	named := filepath.Join(t.TempDir(), "named")
	wtGit(t, "worktree", "add", "-qb", "somebody", named, head)
	other := t.TempDir()
	wtGit(t, "-C", other, "init", "-q", "--template=")
	for _, bad := range []string{".", named, other, filepath.Join(dir, "gen"), filepath.Join(dir, "missing")} {
		f.merge(1, "--regenerate", bad, "12")
	}
	if state() != before {
		t.Fatal("a refused call changed the candidate")
	}

	// A resolved path that only the index holds is part of the candidate.
	wtWrite(t, filepath.Join(dir, "resolved"), "by the queue\n")
	at("add", "resolved")
	f.merge(0, "--regenerate", dir, "12")
	if got := at("show", "HEAD:gen/out") + "|" + at("show", "HEAD:resolved") + "|" + at("status", "--porcelain"); got != "a\nb|by the queue|" {
		t.Fatalf("candidate %q", got)
	}
	if got := at("log", "-1", "--format=%P|%an|%ae|%s"); got != head+"|talos-queue|talos@local|queue: #12 regenerated" {
		t.Fatalf("commit %q", got)
	}
	done := state()
	f.merge(0, "--regenerate", dir, "12")
	if state() != done {
		t.Fatal("an unchanged candidate got another commit")
	}
	if f.reads != 0 || slices.Contains(strings.Fields(wtGit(t, "--git-dir", f.origin, "for-each-ref", "--format=%(objectname)")), at("rev-parse", "HEAD")) {
		t.Fatal("regeneration reached the host or the remote")
	}
}
