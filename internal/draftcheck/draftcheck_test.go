package draftcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workflow = ".github/workflows/w.yml"

func put(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func get(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const (
	pullReady = "on:\n  pull_request:\n    types: [opened, ready_for_review]\n"
	jobSkips  = "jobs:\n  t:\n    if: github.event.pull_request.draft != true\n    runs-on: x\n"
	jobPlain  = "jobs:\n  t:\n    runs-on: x\n"
)

func TestSignals(t *testing.T) {
	cond := func(value string) string { return pullReady + "jobs:\n  t:\n    if: " + value + "\n    runs-on: x\n" }
	for _, tc := range []struct {
		name, text string
		want       Status
		lines      Status // without multi-line conditions, when it differs
	}{
		{"ok", pullReady + jobSkips, OK, 0},
		{"quoted on, second job", "\"on\":\n  pull_request:\n    types: [ready_for_review]\njobs:\n  a:\n    runs-on: x\n  b:\n    if: ${{ github.event.pull_request.draft == false }}\n", OK, 0},
		{"no skip", pullReady + jobPlain, NoSkip, 0},
		{"list trigger", "on: [push, pull_request]\n" + jobPlain, NoSkip, 0},
		{"no types", "on:\n  pull_request:\n" + jobSkips, NoReadyTrigger, 0},
		{"other types", "on:\n  pull_request:\n    types: [opened, synchronize]\n" + jobSkips, NoReadyTrigger, 0},
		{"types over two lines", "on:\n  pull_request:\n    types: [opened,\n      ready_for_review]\n" + jobSkips, OK, 0},
		{"types block at its own indent", "on:\n  pull_request:\n    types:\n    - ready_for_review\n" + jobSkips, OK, 0},
		{"a branch is not a type", "on:\n  pull_request:\n    types: [opened]\n    branches:\n      - ready_for_review\n" + jobSkips, NoReadyTrigger, 0},
		{"jobs first", jobSkips + pullReady, OK, 0},
		{"push only", "on:\n  push:\n" + jobPlain, None, 0},
		{"target", "on:\n  pull_request_target:\n    types: [opened]\n" + jobPlain, Unknown, 0},
		{"callable", "on:\n  workflow_call:\n" + jobPlain, Unknown, 0},
		{"calls another", pullReady + "jobs:\n  call:\n    uses: ./shared.yml\n", Unknown, 0},
		{"broken", "name: [unterminated\non: {pull_request\njobs: : :\n", Unknown, 0},
		{"no trigger", "name: x\n", Unknown, None},
		{"flow job", pullReady + "jobs:\n  t: {if: github.event.pull_request.draft != true}\n", Unknown, 0},
		{"aliased job", pullReady + "jobs:\n  t: *shared\n", Unknown, 0},
		{"merged job", pullReady + "jobs:\n  t:\n    <<: *shared\n    runs-on: x\n", Unknown, 0},
		{"aliased condition", cond("*skip"), Unknown, NoSkip},
		{"step condition", pullReady + "jobs:\n  t:\n    steps:\n      - if: github.event.pull_request.draft != true\n", NoSkip, 0},
		{"shell text", pullReady + "jobs:\n  t:\n    steps:\n      - run: |\n          if: github.event.pull_request.draft != true\n", NoSkip, 0},
		{"wrapped", cond("${{ !github.event.pull_request.draft }}"), OK, 0},
		{"and", cond("github.event.pull_request.draft != true && github.actor != 'bot'"), OK, 0},
		{"parentheses", cond("(a || b) && !(github.event.pull_request.draft)"), OK, 0},
		{"hash in a string", cond("contains(github.x, '#skip') && github.event.pull_request.draft != true"), OK, 0},
		{"quoted with a comment", cond(`"github.event.pull_request.draft != true" # skip`), OK, 0},
		{"commented out", cond("success() # && github.event.pull_request.draft != true"), NoSkip, 0},
		{"equals true", cond("github.event.pull_request.draft == true"), NoSkip, 0},
		{"or", cond("always() || github.event.pull_request.draft != true"), NoSkip, 0},
		{"or after parentheses", cond("(github.event.pull_request.draft != true) || github.actor == 'bot'"), NoSkip, 0},
		{"mention", cond("github.event.pull_request.draft"), NoSkip, 0},
		{"folded", cond(">-\n      github.event.pull_request.draft != true"), OK, Unknown},
		{"continued", cond("github.actor != bot &&\n      github.event.pull_request.draft != true"), OK, Unknown},
		{"next line", cond("\n      github.event.pull_request.draft != true"), OK, Unknown},
		{"folded or", cond(">-\n      github.event.pull_request.draft != true\n      || always()"), NoSkip, Unknown},
		{"folded, no types", "on: pull_request\njobs:\n  t:\n    if: |\n      github.event.pull_request.draft != true", NoReadyTrigger, Unknown},
	} {
		if tc.lines == 0 && tc.name != "no trigger" {
			tc.lines = tc.want
		}
		for _, text := range []string{tc.text, strings.ReplaceAll(tc.text, "\n", "\r\n")} {
			if got := signals(text, false); got != tc.want {
				t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
			}
			if got := signals(text, true); got != tc.lines {
				t.Errorf("%s, by line: %s, want %s", tc.name, got, tc.lines)
			}
		}
	}
	deep := cond(strings.Repeat("(", 5000) + "github.event.pull_request.draft != true" + strings.Repeat(")", 5000))
	if got := signals(deep, false); got != NoSkip {
		t.Errorf("deep nesting: %s", got)
	}
}

func TestWorstWorkflowWins(t *testing.T) {
	good, lint, stuck := pullReady+jobSkips, "on: pull_request\n"+jobPlain, "on: pull_request\n"+jobSkips
	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{nil, "none"},
		{map[string]string{"README.txt": "x\n", ".hidden.yml": lint}, "none"},
		{map[string]string{"ok.yml": good, "lint.yaml": lint}, "no-skip"},
		{map[string]string{"ok.yml": good, "lint.yaml": lint, "e2e.yml": stuck}, "no-ready-trigger"},
		{map[string]string{"ok.yml": good, "broken.yml": "name: [x\n"}, "ok"},
		{map[string]string{"huge.yml": good + strings.Repeat(" ", maxSize)}, "unknown"},
		{map[string]string{"bytes.yml": good + "\xff"}, "unknown"},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, folder), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, text := range tc.files {
			put(t, dir, filepath.Join(folder, name), text)
		}
		if a, b := Check(dir, false).String(), CheckDir(filepath.Join(dir, folder), false).String(); a != tc.want || b != tc.want {
			t.Errorf("%v: %s, %s, want %s", tc.files, a, b, tc.want)
		}
	}
	if got := Check(t.TempDir(), false); got != None {
		t.Errorf("no .github: %s", got)
	}
	if got := CheckDir(filepath.Join(t.TempDir(), "absent"), false); got != None {
		t.Errorf("no directory: %s", got)
	}
	if got := CheckDir("../../templates/ci", false); got != OK {
		t.Errorf("shipped workflow: %s", got)
	}
}

func TestSymlinksAreNotRead(t *testing.T) {
	outside := t.TempDir()
	target := put(t, outside, "w.yml", "on:\n  pull_request:\n"+jobPlain)
	before := get(t, target)
	link := func(dir, old, name string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(old, path); err != nil {
			t.Fatal(err)
		}
	}
	file, folderLink, top := t.TempDir(), t.TempDir(), t.TempDir()
	link(file, target, workflow)
	link(folderLink, outside, folder)
	put(t, outside, "workflows/w.yml", before)
	link(top, outside, ".github")
	for _, dir := range []string{file, folderLink, top} {
		if got := Check(dir, false); got != Unknown {
			t.Errorf("read through a symlink: %s", got)
		}
		var out strings.Builder
		if err := Edit(dir, workflow, true, &out); err == nil || !strings.Contains(err.Error(), "symlink") || out.Len() != 0 {
			t.Errorf("edit: %v %q", err, out.String())
		}
	}
	if get(t, target) != before || get(t, filepath.Join(outside, "workflows/w.yml")) != before {
		t.Error("wrote through a symlink")
	}
}

const mixed = `name: ci
on:
  push:
    branches: [main]
  pull_request:
    types: [opened]
permissions:
  contents: read
jobs:
  test:
    if: github.actor != 'dependabot[bot]'
    runs-on: ubuntu-latest
  lint: # quick
    runs-on: ubuntu-latest
    permissions:
      pull-requests: write
  multi:
    if: github.ref == 'refs/heads/main' &&
      !(github.actor == 'bot'
      || github.run_attempt > 3)
    runs-on: ubuntu-latest
  folded:
    if: >-
      github.actor != 'bot' &&
      github.run_attempt < 3
    runs-on: ubuntu-latest
  combo:
    if: ${{ github.run_attempt > 1 }} && ${{ github.actor != 'bot' }}
    runs-on: ubuntu-latest
  wrapped:
    if: ${{ github.ref == 'x' }} # main only
    runs-on: ubuntu-latest
  skips:
    if: |
      github.event.pull_request.draft != true
    runs-on: ubuntu-latest
  anchored: &base
    runs-on: ubuntu-latest
`

func TestEditPreviewThenWrite(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, workflow, mixed)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	const manual = ": existing condition left unchanged; combine manually: if: "
	const generic = "(<your existing condition>) && github.event.pull_request.draft != true\n"
	want := `--- .github/workflows/w.yml
+++ .github/workflows/w.yml (proposed)
@@ -4,5 +4,5 @@
     branches: [main]
   pull_request:
-    types: [opened]
+    types: [opened, ready_for_review]
 permissions:
   contents: read
@@ -12,4 +12,5 @@
     runs-on: ubuntu-latest
   lint: # quick
+    if: github.event.pull_request.draft != true
     runs-on: ubuntu-latest
     permissions:
`
	notes := "manual: job test" + manual + "(github.actor != 'dependabot[bot]') && github.event.pull_request.draft != true\n" +
		"manual: job multi" + manual + generic + "manual: job folded" + manual + generic + "manual: job combo" + manual + generic +
		"manual: job wrapped" + manual + "${{ (github.ref == 'x') && github.event.pull_request.draft != true }}\n" +
		"manual: job anchored" + manual + generic
	var out strings.Builder
	if err := Edit(dir, workflow, false, &out); err != nil || out.String() != want+notes || get(t, path) != mixed {
		t.Fatalf("preview: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := Edit(dir, path, true, &out); err != nil || out.String() != want+"written: .github/workflows/w.yml\n"+notes {
		t.Fatalf("write: %v\n%s", err, out.String())
	}
	edited := strings.Replace(mixed, "[opened]", "[opened, ready_for_review]", 1)
	edited = strings.Replace(edited, "# quick\n", "# quick\n    if: github.event.pull_request.draft != true\n", 1)
	if got := get(t, path); got != edited {
		t.Fatalf("wrote:\n%s", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v %v", info.Mode(), err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Errorf("left behind: %v %v", entries, err)
	}
	if got := Check(dir, false); got != OK {
		t.Errorf("after the edit: %s", got)
	}
	out.Reset()
	if err := Edit(dir, workflow, true, &out); err != nil || out.String() != "no change needed\n"+notes || get(t, path) != edited {
		t.Fatalf("repeat: %v\n%s", err, out.String())
	}
}

func TestEditTypes(t *testing.T) {
	const all = "    types: [opened, synchronize, reopened, ready_for_review]\n"
	for _, tc := range []struct{ before, after string }{
		{"", all},
		{"    branches: [main]\n", all + "    branches: [main]\n"},
		{"    # note\n", all + "    # note\n"},
		{"    types: [ opened, synchronize ] # why\n", "    types: [ opened, synchronize, ready_for_review ] # why\n"},
		{"    types: [opened,]\n", "    types: [opened, ready_for_review]\n"},
		{"    types:\n      - opened\n      - 'synchronize' # note\n\n", "    types:\n      - opened\n      - 'synchronize' # note\n      - ready_for_review\n\n"},
		{"    types: ['ready_for_review']\n", "    types: ['ready_for_review']\n"},
		{"    types:\n      - \"ready_for_review\"\n", "    types:\n      - \"ready_for_review\"\n"},
	} {
		for _, eol := range []string{"\n", "\r\n"} {
			dir := t.TempDir()
			text := func(types string) string {
				return strings.ReplaceAll("on:\n  pull_request: # x\n"+types+jobSkips, "\n", eol)
			}
			path := put(t, dir, workflow, text(tc.before))
			var out strings.Builder
			if err := Edit(dir, workflow, true, &out); err != nil || get(t, path) != text(tc.after) || Check(dir, false) != OK {
				t.Errorf("%q: %v\n%s", tc.before, err, get(t, path))
			}
		}
	}
	// A last line with no newline gets one only together with a real change.
	dir := t.TempDir()
	path := put(t, dir, workflow, strings.TrimSuffix(pullReady+"jobs:\n  t:\n    runs-on: x\n", "\n"))
	if err := Edit(dir, workflow, true, &strings.Builder{}); err != nil || get(t, path) != pullReady+"jobs:\n  t:\n    if: github.event.pull_request.draft != true\n    runs-on: x\n" {
		t.Errorf("%v %q", err, get(t, path))
	}
}

// A key in any other spelling may already say if or types, and a second one
// would break the file.
func TestEditLeavesOddKeysAlone(t *testing.T) {
	job := func(field string) string { return pullReady + "jobs:\n  guarded:\n" + field + "\n    runs-on: x\n" }
	trigger := func(field string) string { return "on:\n  pull_request:\n" + field + "\n" + jobSkips }
	const jobNote = "manual: job guarded: existing condition left unchanged; combine manually: if: (<your existing condition>) && github.event.pull_request.draft != true\n"
	const typesNote = "manual: trigger pull_request: existing types left unchanged; add ready_for_review manually: types: [opened, synchronize, reopened, ready_for_review]\n"
	for _, tc := range []struct{ text, note string }{
		{job(`    "if": a`), jobNote},
		{job(`    'if': a`), jobNote},
		{job("    if : a"), jobNote},
		{job("    ? if\n    : a"), jobNote},
		{job("    \"\\x69f\": a"), jobNote},
		{job("    <<: *defaults"), jobNote},
		{job("    !!str if: a"), jobNote},
		{job("    &a if: a"), jobNote},
		{job("    ? |\n      if\n    : a"), jobNote},
		{job("    if: github.event.pull_request.draft != true\n    <<: *defaults"), jobNote},
		{pullReady + "jobs:\n  guarded: {runs-on: x}\n", jobNote},
		{trigger(`    "types": [opened]`), typesNote},
		{trigger("    types : [opened]"), typesNote},
		{trigger("    !!str types: [opened]"), typesNote},
		{trigger("    ? types\n    : [opened]"), typesNote},
		{trigger("    <<: *trigger"), typesNote},
		{trigger("    types: []"), typesNote},
		{trigger("    types: [ ]  # none"), typesNote},
	} {
		dir := t.TempDir()
		path := put(t, dir, workflow, tc.text)
		var out strings.Builder
		if err := Edit(dir, workflow, true, &out); err != nil || out.String() != "no change needed\n"+tc.note || get(t, path) != tc.text {
			t.Errorf("%s\n%v\n%s", tc.text, err, out.String())
		}
	}
	dir := t.TempDir()
	put(t, dir, workflow, pullReady+"jobs:\n  quoted:\n    \"if\": a\n  bare:\n    runs-on: x\n")
	var out strings.Builder
	if err := Edit(dir, workflow, false, &out); err != nil || strings.Count(out.String(), "\n+    if:") != 1 || !strings.Contains(out.String(), "manual: job quoted: ") {
		t.Errorf("sibling: %v\n%s", err, out.String())
	}
}

func TestEditRefuses(t *testing.T) {
	const good = "on:\n  pull_request:\n" + jobPlain
	for _, tc := range []struct{ file, text, want string }{
		{"other.yml", good, "not a workflow file"},
		{".github/workflows/../../other.yml", good, "not a workflow file"},
		{".github/workflows/sub/w.yml", good, "not a workflow file"},
		{".github/workflows/w.txt", good, "not a workflow file"},
		{"../w.yml", good, "not a workflow file"},
		{".github/workflows/absent.yml", "", "cannot inspect"},
		{workflow, good + strings.Repeat("#", maxSize), "over 1 MB"},
		{workflow, good + "# \xff", "as UTF-8"},
		{workflow, good + "\t# tab\n", "tab indentation"},
		{workflow, strings.ReplaceAll(good, "\n", "\r"), "line endings"},
		{workflow, "on: [push, pull_request]\n" + jobPlain, "not a block mapping"},
		{workflow, "on:\n" + jobPlain, "empty `on:`"},
		{workflow, "on:\n  push:\n" + jobPlain, "no block-style `pull_request:`"},
		{workflow, "on:\n  pull_request: {types: [opened]}\n" + jobPlain, "no block-style `pull_request:`"},
		{workflow, "on:\n  pull_request:\n    types: opened\n" + jobPlain, "unsupported shape"},
		{workflow, "on:\n  pull_request:\n    types: [opened,\n      closed]\n" + jobPlain, "unsupported shape"},
		{workflow, "on:\n  pull_request:\n    types:\n      - opened\n        closed\n" + jobPlain, "unsupported shape"},
		{workflow, pullReady, "no block-style `jobs:`"},
		{workflow, pullReady + "jobs:\n", "empty `jobs:`"},
	} {
		dir := filepath.Join(t.TempDir(), "project")
		put(t, dir, workflow, good)
		path := filepath.Join(dir, tc.file)
		if tc.text != "" {
			put(t, dir, tc.file, tc.text)
		}
		var out strings.Builder
		if err := Edit(dir, tc.file, true, &out); err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("%s: %v, want %q; out=%q", tc.file, err, tc.want, out.String())
		}
		if tc.text != "" && get(t, path) != tc.text {
			t.Errorf("%s: written", tc.want)
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, workflow), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Edit(dir, workflow, true, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory: %v", err)
	}
}

// changer edits the workflow while the preview is being read.
type changer struct{ path, text string }

func (c changer) Write(p []byte) (int, error) {
	return len(p), os.WriteFile(c.path, []byte(c.text), 0o600)
}

func TestEditKeepsConcurrentChange(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, workflow, "on:\n  pull_request:\n"+jobPlain)
	const other = "on: push\n"
	if err := Edit(dir, workflow, true, changer{path, other}); err == nil || !strings.Contains(err.Error(), "changed during the edit") || get(t, path) != other {
		t.Fatalf("%v %q", err, get(t, path))
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Errorf("left behind: %v %v", entries, err)
	}
}

func TestVerifyAllowsOnlyTheEdit(t *testing.T) {
	split := func(text string) []string { return strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n") }
	const before = "on:\n  pull_request:\n    types: [opened]\njobs:\n  t:\n    if: a && b\n    runs-on: x"
	const types, ready = "types: [opened]", "types: [opened, ready_for_review]"
	for _, tc := range []struct {
		name, after string
		ok          bool
	}{
		{"same", before, true},
		{"edit", strings.Replace(before, types, ready, 1), true},
		{"added skip", before + "\n  u:\n    runs-on: y", false},
		{"modified condition", strings.Replace(before, "a && b", "(a && b) && github.event.pull_request.draft != true", 1), false},
		{"deleted line", strings.Replace(before, "    if: a && b\n", "", 1), false},
		{"extra line", before + "\npermissions: write-all", false},
		{"lost items", strings.Replace(before, types, "types: [ready_for_review]", 1), false},
		{"moved line", "jobs:\n" + strings.Replace(before, "jobs:\n", "", 1), false},
		{"empty", "", false},
	} {
		if err := verify(split(before), split(tc.after)); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func FuzzEdit(f *testing.F) {
	f.Add(mixed)
	f.Add(pullReady + jobPlain)
	f.Add("on:\r\n  pull_request:\r\njobs:\r\n  t:\r\n    x: 1")
	f.Fuzz(func(t *testing.T, text string) {
		signals(text, false)
		p, err := propose(text)
		if err != nil || len(p.changes) == 0 {
			return
		}
		lines := p.apply()
		if err := verify(p.lines, lines); err != nil {
			t.Fatal(err)
		}
		again, err := propose(strings.Join(lines, ""))
		if err != nil || len(again.changes) != 0 {
			t.Fatal(fmt.Sprintln("a second edit is not a no-op:", err))
		}
	})
}
