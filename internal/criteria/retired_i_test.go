package criteria

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the criteria package (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes.

// test-criteria-collision-scope.sh AC1 (#1303): an AC id is resolved among the
// cases the branch adds or changes. A label in another Tests: file that the
// merge base already had and the branch leaves alone is no collision.
func TestRetiredIUntouchedBaseLabelIsNoCollision(t *testing.T) {
	const two = "tests/test-two.sh"
	r := newRepo(t, map[string]string{greet: "check 'AC1 a'", two: "check 'AC1 b'"}, map[string]string{greet: "check 'AC1 a'", two: "check 'AC1 b'", "feature.txt": "hello"})
	r.commits[baseSHA][two] = "check 'AC1 b'"
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "diff ") && strings.HasSuffix(call, "-- "+two) {
			return &GitResult{} // the branch leaves the file as the base had it
		}
		return nil
	}
	spec := strings.Replace(greetSpec, "`tests/test-greet.sh`", "`tests/test-greet.sh` `"+two+"`", 1)
	got := r.engine(spec, nil).RedCheck(context.Background(), "7", "")
	if got.Action() != RedContinue || got.Stdout != "red-check: ok\n" {
		t.Errorf("an untouched merge-base label collided: %q", got.Stdout)
	}
}

// test-e2e-journey-specs.sh AC4: with tests.e2e_journeys declared, a
// user-facing criterion that touches no journey is `(prose: browser
// walkthrough)` and needs no browser spec for placement to pass; the same run
// still reports a test criterion that has no test.
func TestRetiredIWalkthroughOutsideTheJourneysNeedsNoSpec(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check 'AC1 x'", "feature.txt": "hello"})
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "--literal-pathspecs diff --quiet") {
			return &GitResult{}
		}
		return nil
	}
	journeys := map[string]any{"tests.e2e_journeys": []any{"e2e/sign-in.spec.ts"}}
	spec := specHead + "- [ ] AC1 greet prints hello (test)\n- [ ] AC2 the settings page shows an Export button (prose: browser walkthrough)\n" + testLine
	if got := r.engine(spec, journeys).Placement(context.Background(), "7"); got.Stdout != "placement: ok\n" || got.ExitCode != ExitOK {
		t.Errorf("a walkthrough criterion outside the journeys: %d %q", got.ExitCode, got.Stdout)
	}
	spec = strings.Replace(spec, testLine, "- [ ] AC3 export quotes commas (test)\n"+testLine, 1)
	if got := r.engine(spec, journeys).Placement(context.Background(), "7"); got.Stdout != "AC3 not-in-tests-files\nplacement: GAP 1\n" {
		t.Errorf("the control: %q", got.Stdout)
	}
}

// test-frozen-run-714.sh AC2 (#714): a FAIL the head already has (head=fail,
// or vacuous) wins over weakened; with only AC1 failing in the frozen run AC1
// alone is weakened, and a criterion the frozen output does not name gets no
// frozen column.
func TestRetiredIFrozenRunPrecedence(t *testing.T) {
	spec := []byte("- [ ] AC1 greet prints hello (test)\n- [ ] AC2 greet keeps its flag (same: refactor)\n")
	const (
		ok2   = "  ok  AC1 greet prints hello\n  ok  AC2 greet keeps its flag\n"
		fail2 = "FAIL  AC1 greet prints hello\nFAIL  AC2 greet keeps its flag\n"
		mixed = "FAIL  AC1 greet prints hello\n  ok  AC2 greet keeps its flag\n"
	)
	for _, c := range []struct {
		name              string
		red, head, frozen string
		want, notWant     string
	}{
		{"head=fail wins", mixed, "FAIL  AC1 greet prints hello\n  ok  AC2 greet keeps its flag\n", fail2, "AC1 FAIL head=fail red=fail", "AC1 FAIL weakened"},
		{"vacuous wins", ok2, ok2, fail2, "AC1 FAIL vacuous (green at red@abcdef12)", "AC1 FAIL weakened"},
		{"only the failing id", mixed, ok2, "FAIL  AC1 greet prints hello\n", "AC1 FAIL weakened (red-commit test fails at head)\nAC2 PASS same red@abcdef12 green@head\n", "AC2 FAIL weakened"},
	} {
		got, err := BuildReport(ReportInput{Spec: spec, RedSHA: "abcdef12", Red: []byte(c.red), Head: []byte(c.head), Frozen: []byte(c.frozen), HasFrozen: true})
		if err != nil || !strings.Contains(got.Lines(), c.want) || strings.Contains(got.Lines(), c.notWant) || !got.Failed {
			t.Errorf("%s: %q %v", c.name, got.Lines(), err)
		}
	}
}

// test-guards-shell-glob.sh (#959) AC1-AC3: guard discovery lists a shell test
// that walks the tree with a glob over a path or with find, in a pipe or in a
// process substitution, and not one that loops over literal words or globs no
// path.
func TestRetiredIGuardsFindShellWalkers(t *testing.T) {
	files := []TreeFile{
		{"tests/test-glob-loop.sh", []byte("#!/usr/bin/env bash\nROOT=.\nfor f in \"$ROOT\"/tests/test-*.sh; do echo \"$f\"; done\n")},
		{"tests/test-glob-bare.sh", []byte("#!/usr/bin/env bash\nfor f in tests/*.json; do echo \"$f\"; done\n")},
		{"tests/test-find-pipe.sh", []byte("#!/usr/bin/env bash\nfind \"$1\" -name \"*.sh\" | while read -r f; do echo \"$f\"; done\n")},
		{"tests/test-find-sub.sh", []byte("#!/usr/bin/env bash\nwhile read -r f; do echo \"$f\"; done < <(find tests -type f)\n")},
		{"tests/test-literal.sh", []byte("#!/usr/bin/env bash\nfor x in a b c; do echo \"$x\"; done\n")},
		{"tests/test-no-path-glob.sh", []byte("#!/usr/bin/env bash\nfor x in a/b c/d; do echo \"$x\"; done\nfor y in *.sh; do echo \"$y\"; done\n")},
	}
	got := strings.Join(GuardTests(func(yield func(TreeFile) bool) {
		for _, f := range files {
			if !yield(f) {
				return
			}
		}
	}), " ")
	if want := "tests/test-find-pipe.sh tests/test-find-sub.sh tests/test-glob-bare.sh tests/test-glob-loop.sh"; got != want {
		t.Errorf("guards = %q, want %q", got, want)
	}

	// AC4: the list is the first 50 in byte order.
	many := func(yield func(TreeFile) bool) {
		for i := 99; i >= 10; i-- {
			if !yield(TreeFile{"tests/test-" + strconv.Itoa(i) + ".sh", []byte("for f in tests/*.sh; do :; done\n")}) {
				return
			}
		}
	}
	if list := GuardTests(many); len(list) != 50 || list[0] != "tests/test-10.sh" || list[49] != "tests/test-59.sh" {
		t.Errorf("capped list = %d entries, %q", len(list), list)
	}
}

// test-e2e-artifacts-776.sh (#776): QA attaches the files its runs wrote under
// verify.e2e_artifacts.dir. AC1 unset: no attach-files call, no note. AC2 a
// .png and a .webm are attached in one call and the verdict line is the one a
// run without artifacts prints. AC3 a file older than the run is not attached.
// AC4 files the failing head run wrote survive the re-run that empties the
// folder. AC5 over max_files or max_mb the permitted subset is attached with
// one note. AC6 no matching file, or attach-files failing, gives one note and
// leaves the verdict, also a FAIL.
func TestRetiredIE2EArtifacts(t *testing.T) {
	type outcome struct {
		got      QARun
		attached []string // base names of the one attach-files call
		calls    int
	}
	// run builds a repo whose feature says feature, lets write add files to
	// the checkout's test-results/ on each test run (n counts them), and
	// answers attach-files with attach.
	run := func(feature string, cfg map[string]any, before func(r *fakeRepo), write func(r *fakeRepo, dir string, n int), attach reply) outcome {
		t.Helper()
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": feature})
		if before != nil {
			before(r)
		}
		values := map[string]any{"verify.e2e_artifacts.dir": "test-results", "verify.e2e_artifacts.include": []any{"*.png", "*.webm"}}
		for k, v := range cfg {
			values[k] = v
		}
		if cfg == nil {
			values = nil
		}
		e := r.engine(greetSpec, values)
		c := e.Client.(*fakeClient)
		c.replies["pr-head 9"], c.replies["attach-files"] = reply{out: headSHA + "\n"}, attach
		e.Stage = Stage{Role: "qa", PR: "9", HeadSHA: headSHA}
		n := 0
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandTests && write != nil {
				n++
				write(r, cmd.Dir, n)
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		var o outcome
		o.got = got
		for _, call := range c.calls {
			if strings.HasPrefix(call, "attach-files") {
				o.calls++
				for _, p := range strings.Fields(call)[2:] {
					o.attached = append(o.attached, filepath.Base(p))
				}
			}
		}
		return o
	}
	put := func(r *fakeRepo, dir, name, text string) {
		r.write(dir, "test-results/"+name, text)
	}
	atHead := func(dir string) bool {
		data, _ := os.ReadFile(filepath.Join(dir, "feature.txt"))
		return len(data) > 0
	}
	const passLine = "qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)\n"

	// AC1
	o := run("hello", nil, nil, func(r *fakeRepo, dir string, _ int) { put(r, dir, "a.png", "png") }, reply{})
	if o.calls != 0 || strings.Contains(o.got.Stdout, "e2e artifacts") || o.got.Verdict != "PASS" {
		t.Errorf("AC1: %d calls, output %q", o.calls, o.got.Stdout)
	}

	// AC2
	o = run("hello", map[string]any{}, nil, func(r *fakeRepo, dir string, _ int) {
		if atHead(dir) {
			put(r, dir, "login-chromium-test-finished-1.png", "png-123")
			put(r, dir, "login-chromium-video.webm", "webm")
			put(r, dir, "trace.zip", "zip")
		}
	}, reply{})
	if o.calls != 1 || strings.Join(o.attached, " ") != "login-chromium-test-finished-1.png login-chromium-video.webm" ||
		strings.Contains(o.got.Stdout, "e2e artifacts") || !strings.Contains(o.got.Stdout, passLine) {
		t.Errorf("AC2: %d calls %q, output %q", o.calls, o.attached, o.got.Stdout)
	}

	// AC3
	o = run("hello", map[string]any{}, func(r *fakeRepo) {
		put(r, r.dir, "old-stale.png", "old")
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(r.dir, "test-results", "old-stale.png"), past, past); err != nil {
			t.Fatal(err)
		}
	}, func(r *fakeRepo, dir string, _ int) {
		if atHead(dir) {
			put(r, dir, "new-fresh.png", "fresh")
		}
	}, reply{})
	if strings.Join(o.attached, " ") != "new-fresh.png" {
		t.Errorf("AC3: attached %q, want only new-fresh.png", o.attached)
	}

	// AC4: the failing head run writes a shot, its re-run empties the folder.
	wrote := false
	o = run("bye", map[string]any{}, nil, func(r *fakeRepo, dir string, _ int) {
		if !atHead(dir) {
			return
		}
		if !wrote {
			wrote = true
			put(r, dir, "fail-shot.png", "fail")
			return
		}
		os.RemoveAll(filepath.Join(dir, "test-results"))
		os.MkdirAll(filepath.Join(dir, "test-results"), 0o755)
	}, reply{})
	if o.got.Verdict != "FAIL" || o.calls != 1 || strings.Join(o.attached, " ") != "fail-shot.png" {
		t.Errorf("AC4: verdict %s, %d calls %q", o.got.Verdict, o.calls, o.attached)
	}

	// AC5
	o = run("hello", map[string]any{"verify.e2e_artifacts.max_files": 3}, nil, func(r *fakeRepo, dir string, _ int) {
		if atHead(dir) {
			for _, n := range []string{"t-e", "t-c", "t-a", "t-d", "t-b"} {
				put(r, dir, n+".png", "shot!")
			}
		}
	}, reply{})
	if strings.Join(o.attached, " ") != "t-a.png t-b.png t-c.png" || strings.Count(o.got.Stdout, "e2e artifacts") != 1 || o.got.Verdict != "PASS" {
		t.Errorf("AC5 max_files: attached %q, output %q", o.attached, o.got.Stdout)
	}
	o = run("hello", map[string]any{"verify.e2e_artifacts.max_mb": 1}, nil, func(r *fakeRepo, dir string, _ int) {
		if atHead(dir) {
			put(r, dir, "a.png", strings.Repeat("a", 600000))
			put(r, dir, "b.png", strings.Repeat("b", 600000))
			put(r, dir, "c.png", strings.Repeat("c", 100))
		}
	}, reply{})
	if strings.Join(o.attached, " ") != "a.png c.png" || strings.Count(o.got.Stdout, "e2e artifacts") != 1 || o.got.Verdict != "PASS" {
		t.Errorf("AC5 max_mb: attached %q, output %q", o.attached, o.got.Stdout)
	}

	// AC6
	o = run("hello", map[string]any{}, nil, func(r *fakeRepo, dir string, _ int) {
		if atHead(dir) {
			put(r, dir, "notes.txt", "x")
		}
	}, reply{})
	if o.calls != 0 || strings.Count(o.got.Stdout, "e2e artifacts") != 1 || !strings.Contains(o.got.Stdout, "qa-run: e2e artifacts none found in test-results\n") || o.got.Verdict != "PASS" {
		t.Errorf("AC6 none: %d calls, output %q", o.calls, o.got.Stdout)
	}
	for _, feature := range []string{"hello", "bye"} {
		o = run(feature, map[string]any{}, nil, func(r *fakeRepo, dir string, _ int) {
			if atHead(dir) {
				put(r, dir, "s.png", "png")
			}
		}, reply{err: exitError(3)})
		want := map[string]string{"hello": "PASS", "bye": "FAIL"}[feature]
		if o.got.Verdict != want || strings.Count(o.got.Stdout, "e2e artifacts") != 1 || !strings.Contains(o.got.Stdout, "qa-run: e2e artifacts upload failed (exit 3)\n") {
			t.Errorf("AC6 upload failing, %s: verdict %s, output %q", want, o.got.Verdict, o.got.Stdout)
		}
	}
}
