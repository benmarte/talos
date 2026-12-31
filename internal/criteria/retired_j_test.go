package criteria

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// test-pm-spec-checklist-refusal.sh: a spec whose criteria are plain bullets,
// not checklist lines, is refused as criteria-missing with a comment that
// names the missing checklist; the same criterion as a checklist line passes;
// and the shipped PM profile shows the literal line form the parser reads.
func TestRetiredJ_PlainBulletCriteriaAreNoChecklist(t *testing.T) {
	plain := SpecCheck([]byte("**PM spec:** greet\n\n- AC1: `greet` prints hello (test)\n" + testLine))
	if plain.Line() != "spec-check: refused criteria-missing: no criteria checklist (write each criterion as `- [ ] AC1 (test) <criterion>`)" {
		t.Errorf("plain bullets: %s", plain.Line())
	}
	if !strings.Contains(plain.Comment(), "no criteria checklist") {
		t.Errorf("the refusal comment: %q", plain.Comment())
	}
	if got := SpecCheck([]byte("**PM spec:** greet\n\n- [ ] AC1 (test) `greet` prints hello\n" + testLine)).Line(); got != "spec-check: ok" {
		t.Errorf("a checklist line: %s", got)
	}
	pm, err := os.ReadFile(filepath.Join("..", "..", "agents", "pm.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pm), "- [ ] AC1 (test) ") {
		t.Error("agents/pm.md does not show a literal criterion line")
	}
}

// jRun is one command qa-run started: its kind, its directory and the commit
// the checkout held then.
type jRun struct {
	kind CommandKind
	dir  string
	at   string
}

// jRecord wraps the repository's runner to log every ready and tests command.
func jRecord(r *fakeRepo, e *Engine, ran *[]jRun, play func(context.Context, Command) (CommandResult, error)) {
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandReady || cmd.Kind == CommandTests {
			*ran = append(*ran, jRun{cmd.Kind, cmd.Dir, r.at[r.dir]})
		}
		return play(ctx, cmd)
	}
}

// test-qa-environment-751.sh AC2/AC3/AC10 (#751): verify.ready runs from the
// repo root before every test run: the head run and the flaky re-run at the PR
// head, the red run with the red commit checked out, and the frozen run at the
// head. With no verify.ready only the test runs happen.
func TestRetiredJ_QAReadyRunsBeforeEveryTestRun(t *testing.T) {
	ready := map[string]any{"verify.ready": []any{"up --wait"}}
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	for _, tc := range []struct {
		name   string
		head   map[string]string
		values map[string]any
		flaky  bool
		want   []jRun // dir is the repo root for every ready command
	}{
		{"stable", impl, ready, false, []jRun{{CommandReady, "", headSHA}, {CommandTests, "", headSHA}, {CommandReady, "", redSHA}, {CommandTests, "", redSHA}}},
		{"flaky re-run", impl, ready, true, []jRun{{CommandReady, "", headSHA}, {CommandTests, "", headSHA}, {CommandReady, "", headSHA}, {CommandTests, "", headSHA},
			{CommandReady, "", redSHA}, {CommandTests, "", redSHA}}},
		{"frozen run", map[string]string{greet: "weak", "feature.txt": "done"}, ready, false, []jRun{{CommandReady, "", headSHA}, {CommandTests, "", headSHA},
			{CommandReady, "", redSHA}, {CommandTests, "", redSHA}, {CommandReady, "", headSHA}, {CommandTests, "", headSHA}}},
		{"no verify.ready", impl, nil, false, []jRun{{CommandTests, "", headSHA}, {CommandTests, "", redSHA}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, tc.head)
			e := r.engine(greetSpec, tc.values)
			var ran []jRun
			tests := 0
			jRecord(r, e, &ran, func(ctx context.Context, cmd Command) (CommandResult, error) {
				if cmd.Kind == CommandTests {
					if tests++; tc.flaky && tests == 1 {
						return CommandResult{Output: []byte(badGreet), ExitCode: 1}, nil
					}
				}
				return r.run(ctx, cmd)
			})
			got := qa(e, "")
			if strings.Contains(got.Stdout, "environment") {
				t.Errorf("an environment line: %s", got.Stdout)
			}
			if len(ran) != len(tc.want) {
				t.Fatalf("ran %+v, want %+v\n%s", ran, tc.want, got.Stdout)
			}
			for i, want := range tc.want {
				if ran[i].kind != want.kind || ran[i].at != want.at || ran[i].kind == CommandReady && ran[i].dir != r.dir {
					t.Errorf("command %d = %+v, want %s at %s from %s", i, ran[i], want.kind, want.at, r.dir)
				}
			}
		})
	}
}

// test-qa-environment-751.sh AC4/AC5: a failing verify.ready command is
// BLOCKED environment with exit 5: the verdict names the command and its exit
// code, the last 30 lines of its output follow as data, each cut to 200
// characters; no AC line is printed, no Tests file runs, the results begin
// with the verdict and hold no AC FAIL line, and the checkout is back on the
// PR head.
func TestRetiredJ_QAReadyFailureIsTheEnvironment(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
	e := r.engine(greetSpec, map[string]any{"verify.ready": []any{"bash tools/ready.sh"}})
	var output strings.Builder
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&output, "app line %d %s\n", i, strings.Repeat("x", 300))
	}
	var ran []jRun
	jRecord(r, e, &ran, func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandReady {
			return CommandResult{Output: []byte(output.String()), ExitCode: 3}, nil
		}
		return r.run(ctx, cmd)
	})
	got := qa(e, "")
	equal(t, "exit", got.ExitCode, ExitEnvironment)
	has(t, "verdict", got.Stdout, "qa-run: verdict BLOCKED environment: bash tools/ready.sh exited 3\nenvironment failure output (data):\n")
	has(t, "the last line", got.Stdout, "  app line 35 ")
	has(t, "the 30th line from the end", got.Stdout, "  app line 6 ")
	lacks(t, "the 31st line from the end", got.Stdout, "  app line 5 ")
	lacks(t, "no criterion line", got.Stdout, "AC1")
	for _, line := range strings.Split(got.Stdout, "\n") {
		if strings.HasPrefix(line, "  app line") && len(line) > 202 {
			t.Errorf("a tail line of %d bytes", len(line))
		}
	}
	if len(ran) != 1 || ran[0].kind != CommandReady {
		t.Errorf("ran %+v, want only the ready command", ran)
	}
	if !strings.HasPrefix(got.Results, "BLOCKED environment: bash tools/ready.sh exited 3\n") || !strings.Contains(got.Results, "  app line 35 ") ||
		strings.Contains(got.Results, "AC1 FAIL") {
		t.Errorf("results = %q", got.Results)
	}
	equal(t, "HEAD is back", r.branch && r.at[r.dir] == headSHA, true)
}

// test-qa-environment-751.sh AC8: a FAIL keeps head.out and red.out (and the
// re-run's) in .talos/qa-run-<pr>/, replacing what an earlier run left, and
// names the directory on the line before the verdict; a BLOCKED environment
// keeps the output too.
func TestRetiredJ_QAKeepsRawOutputOnAFailure(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "nope"})
	kept := filepath.Join(r.dir, ".talos", "qa-run-9")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "stale.out"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := qa(r.engine(greetSpec, nil), "")
	equal(t, "verdict", got.Verdict, "FAIL")
	lines := strings.Split(got.Stdout, "\n")
	at := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "qa-run: verdict") {
			at = i
		}
	}
	if at < 1 || lines[at-1] != "qa-run: raw output kept in "+kept {
		t.Errorf("the kept directory is not named just before the verdict:\n%s", got.Stdout)
	}
	for _, name := range []string{"head.out", "red.out", "rerun.out"} {
		data, err := os.ReadFile(filepath.Join(kept, name))
		if err != nil || !strings.Contains(string(data), "FAIL  AC1 greet prints hello") {
			t.Errorf("%s = %q (%v)", name, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(kept, "stale.out")); !os.IsNotExist(err) {
		t.Errorf("an earlier run's file is kept: %v", err)
	}

	r = newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
	e := r.engine(greetSpec, map[string]any{"verify.ready": []any{"up"}})
	readies := 0
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandReady {
			if readies++; readies == 2 {
				return CommandResult{Output: []byte("down\n"), ExitCode: 1}, nil
			}
		}
		return r.run(ctx, cmd)
	}
	got = qa(e, "")
	kept = filepath.Join(r.dir, ".talos", "qa-run-9")
	has(t, "BLOCKED keeps the output", got.Stdout, "qa-run: raw output kept in "+kept+"\n")
	if _, err := os.Stat(filepath.Join(kept, "head.out")); err != nil {
		t.Errorf("BLOCKED environment kept no head.out: %v", err)
	}
}

// test-qa-environment-751.sh AC9: qa-run names the config file that supplied
// verify.targeted_commands when an entry loaded, and says nothing when there
// is none or only a skipped one.
func TestRetiredJ_QANamesWhereTargetedCommandsCameFrom(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries any
		named   bool
	}{
		{"no entries", nil, false},
		{"an entry", []any{map[string]any{"match": "tests/*.sh", "run": "bash {file}"}}, true},
		{"only a skipped entry", []any{map[string]any{"match": "tests/*.sh"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
			values := map[string]any{}
			if tc.entries != nil {
				values["verify.targeted_commands"] = tc.entries
			}
			e := r.engine(greetSpec, values)
			e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
				if cmd.Kind == CommandTargeted {
					return CommandResult{Output: []byte(okGreet)}, nil
				}
				return r.run(ctx, cmd)
			}
			got := qa(e, "")
			line := "qa-run: targeted_commands from " + filepath.Join(r.dir, "talos.pipeline.json") + "\n"
			if strings.Contains(got.Stdout, line) != tc.named || !tc.named && strings.Contains(got.Stdout, "targeted_commands from") {
				t.Errorf("named=%v:\n%s", tc.named, got.Stdout)
			}
		})
	}
}

// test-qa-flaky-e2e-717.sh AC2: a head run that fails in both runs is re-run
// once and keeps today's line, not called flaky: head, head again, then red.
func TestRetiredJ_QARealFailureIsReRunOnceAndNotFlaky(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check"})
	e := r.engine(greetSpec, nil)
	var ran []jRun
	jRecord(r, e, &ran, r.run)
	got := qa(e, "")
	equal(t, "exit", got.ExitCode, ExitFail)
	has(t, "line", got.Stdout, "AC1 FAIL head=fail red=fail\n")
	lacks(t, "flaky", got.Stdout, "flaky")
	want := []string{headSHA, headSHA, redSHA}
	if len(ran) != len(want) {
		t.Fatalf("ran %+v, want test runs at %v", ran, want)
	}
	for i, at := range want {
		if ran[i].kind != CommandTests || ran[i].at != at {
			t.Errorf("run %d = %+v, want tests at %s", i, ran[i], at)
		}
	}
}

// test-qa-flaky-e2e-717.sh AC7/AC8: verify.e2e unset or empty runs nothing and
// prints no e2e line. Set, it runs once from the repo root at the PR head after
// a green report and appends " e2e ok" to the PASS line; a non-zero exit is a
// QA FAIL naming the code, with the last 24 lines as data, each cut to 200
// characters. It never runs on a failing or flaky verdict, with no Tests file
// in the spec, or with a Tests file missing.
func TestRetiredJ_QAEndToEndStepRunsOnlyOnAGreenHead(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	var tail strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&tail, "step %d %s\n", i, strings.Repeat("y", 300))
	}
	type e2eRun struct{ dir, at string }
	try := func(t *testing.T, head map[string]string, spec string, values map[string]any, flaky bool, e2eOut string, e2eCode int) (QARun, []e2eRun, *fakeRepo) {
		t.Helper()
		r := newRepo(t, map[string]string{greet: "check"}, head)
		e := r.engine(spec, values)
		var runs []e2eRun
		tests := 0
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			switch cmd.Kind {
			case CommandE2E:
				runs = append(runs, e2eRun{cmd.Dir, r.at[r.dir]})
				return CommandResult{Output: []byte(e2eOut), ExitCode: e2eCode}, nil
			case CommandTests:
				if tests++; flaky && tests == 1 {
					return CommandResult{Output: []byte(badGreet), ExitCode: 1}, nil
				}
			}
			return r.run(ctx, cmd)
		}
		return qa(e, ""), runs, r
	}
	pass := "qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)"
	e2e := map[string]any{"verify.e2e": "bash tools/e2e.sh"}

	t.Run("unset", func(t *testing.T) {
		got, runs, _ := try(t, impl, greetSpec, nil, false, "", 0)
		has(t, "PASS", got.Stdout, pass+"\n")
		lacks(t, "e2e", got.Stdout, "e2e")
		equal(t, "e2e runs", len(runs), 0)
	})
	t.Run("empty", func(t *testing.T) {
		got, runs, _ := try(t, impl, greetSpec, map[string]any{"verify.e2e": ""}, false, "", 0)
		lacks(t, "e2e", got.Stdout, "e2e")
		equal(t, "e2e runs", len(runs), 0)
	})
	t.Run("ok", func(t *testing.T) {
		got, runs, r := try(t, impl, greetSpec, e2e, false, "all good\n", 0)
		equal(t, "exit", got.ExitCode, ExitOK)
		has(t, "ok line", got.Stdout, "qa-run: e2e ok\n")
		has(t, "PASS", got.Stdout, pass+" e2e ok\n")
		if len(runs) != 1 || runs[0].dir != r.dir || runs[0].at != headSHA {
			t.Errorf("e2e ran %+v, want once from %s at the head", runs, r.dir)
		}
	})
	t.Run("fails", func(t *testing.T) {
		got, runs, _ := try(t, impl, greetSpec, e2e, false, tail.String(), 3)
		equal(t, "exit", got.ExitCode, ExitFail)
		equal(t, "e2e runs", len(runs), 1)
		has(t, "verdict", got.Stdout, "qa-run: verdict FAIL e2e exited 3\n")
		has(t, "data", got.Stdout, "e2e failure output (data):\n")
		has(t, "the last line", got.Stdout, "  step 30 ")
		has(t, "the 24th line from the end", got.Stdout, "  step 7 ")
		lacks(t, "the 25th line from the end", got.Stdout, "  step 6 ")
		lacks(t, "not ok", got.Stdout, "e2e ok")
		for _, line := range strings.Split(got.Stdout, "\n") {
			if strings.HasPrefix(line, "  step") && len(line) > 202 {
				t.Errorf("a tail line of %d bytes", len(line))
			}
		}
	})
	for _, c := range []struct {
		name  string
		head  map[string]string
		spec  string
		flaky bool
	}{
		{"a failing verdict", map[string]string{greet: "check"}, greetSpec, false},
		{"a flaky verdict", impl, greetSpec, true},
		{"no tests in the spec", impl, specHead + "- [ ] AC1 the README names it (prose: doc wording)\n", false},
		{"a missing test file", impl, strings.Replace(greetSpec, greet, "tests/test-nope.sh", 1), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, runs, _ := try(t, c.head, c.spec, e2e, c.flaky, "", 0)
			equal(t, "e2e runs", len(runs), 0)
			lacks(t, "e2e", got.Stdout, "e2e ok")
			if c.name == "no tests in the spec" {
				lacks(t, "e2e line", got.Stdout, "e2e")
			}
		})
	}
}

// test-qa-red-fallback.sh AC2-AC6 (#1153): the fallback red tree, the
// merge-base plus the head's test-path files labelled <mb8>+tests, proves a
// test green there vacuous; is taken for a single commit after the merge-base,
// with its own note; checks kinds in red-check, which names a tree git cannot
// build; carries a helper the PR adds under a test path; and reports a test
// that prints nothing on the base code as red: missing, not a failure.
func TestRetiredJ_FallbackRedTreeCases(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	mixed := func(r *fakeRepo) { r.touched = greet + "\nREADME.md\n" }
	t.Run("AC2 green on the fallback tree is vacuous", func(t *testing.T) {
		weak := map[string]string{greet: "weak", "feature.txt": "hello"}
		r := newRepo(t, weak, weak)
		mixed(r)
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "vacuous", got.Stdout, "AC1 FAIL vacuous (green at red@bbbbbbbb+tests)\n")
		equal(t, "exit", got.ExitCode, ExitFail)
	})
	t.Run("AC3 a single commit after the merge-base", func(t *testing.T) {
		r := newRepo(t, impl, impl)
		mixed(r) // the one commit holds code and test
		r.hook = func(call string) *GitResult {
			switch {
			case strings.HasPrefix(call, "rev-list --reverse"):
				return &GitResult{Stdout: []byte(headSHA + "\n")}
			case strings.HasPrefix(call, "rev-list --count"):
				return &GitResult{Stdout: []byte("1\n")}
			}
			return nil
		}
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "note", got.Stdout, "note: no red commit found after the merge-base with main; red proof from bbbbbbbb+tests\n")
		has(t, "red then green", got.Stdout, "AC1 red@bbbbbbbb+tests green@head\n")
		equal(t, "exit", got.ExitCode, ExitOK)
	})
	t.Run("AC4 red-check on the fallback tree", func(t *testing.T) {
		// The head's test passes on the base code: the tree proves no red.
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "weak", "feature.txt": "hello"})
		mixed(r)
		got := r.engine(greetSpec, nil).RedCheck(context.Background(), "7", "")
		equal(t, "kind mismatch", got.Stdout, "kind-mismatch AC1 want=same\nred-check: MISMATCH 1\n")
		equal(t, "exit", got.ExitCode, ExitFail)
		equal(t, "the checkout is untouched", r.branch && r.at[r.dir] == headSHA, true)

		r = newRepo(t, map[string]string{greet: "weak"}, impl)
		mixed(r)
		r.hook = func(call string) *GitResult {
			if strings.HasPrefix(call, "--literal-pathspecs checkout") {
				return &GitResult{ExitCode: 128, Stderr: []byte("fatal: refused\n")}
			}
			return nil
		}
		got = r.engine(greetSpec, nil).RedCheck(context.Background(), "7", "")
		has(t, "a tree git refuses", got.Stdout, "red-check: FAIL could not build the fallback red tree bbbbbbbb+tests")
		equal(t, "a tree git refuses exit", got.ExitCode, ExitFail)
	})
	t.Run("AC5 a helper under a test path is in the tree", func(t *testing.T) {
		const helper = "tests/helpers/fx.sh"
		withHelper := map[string]string{greet: "check", helper: "greet() { :; }", "feature.txt": "hello"}
		r := newRepo(t, withHelper, withHelper)
		mixed(r)
		r.hook = func(call string) *GitResult {
			if strings.HasPrefix(call, "diff --name-only --no-renames") {
				return &GitResult{Stdout: []byte(greet + "\x00" + helper + "\x00feature.txt\x00")}
			}
			return nil
		}
		e := r.engine(greetSpec, nil)
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandTests && r.at[cmd.Dir] == baseSHA {
				if _, err := os.Stat(filepath.Join(cmd.Dir, helper)); err != nil {
					return CommandResult{Output: []byte("tests/test-greet.sh: line 1: " + helper + ": No such file\n"), ExitCode: 2}, nil
				}
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		has(t, "red there, not missing", got.Stdout, "AC1 red@bbbbbbbb+tests green@head\n")
		equal(t, "exit", got.ExitCode, ExitOK)
	})
	t.Run("AC6 no output on the base code is red: missing", func(t *testing.T) {
		r := newRepo(t, impl, impl)
		mixed(r)
		e := r.engine(greetSpec, nil)
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandTests && r.at[cmd.Dir] == baseSHA {
				return CommandResult{Output: []byte("lib/added.sh: No such file\n"), ExitCode: 2}, nil
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		has(t, "fallback", got.Stdout, "red proof from bbbbbbbb+tests\n")
		has(t, "missing", got.Stdout, "AC1 green@head (red: missing)\n")
		equal(t, "exit", got.ExitCode, ExitOK)
	})
}

// test-qa-restore-stub-mode-821.sh AC1 (#821): a red run that dirties a
// tracked file (the old runner chmod'ed stubs in place) does not stop qa-run
// from returning to the PR branch with a clean tree and its verdict.
func TestRetiredJ_QARunReturnsCleanAfterARunDirtiesATrackedFile(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
	// Like git, a checkout refuses to switch over a modified tracked file.
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "checkout -q ") {
			text, _ := os.ReadFile(filepath.Join(r.dir, "tests/run-tests.sh"))
			if string(text) != r.commits[r.at[r.dir]]["tests/run-tests.sh"] {
				return &GitResult{ExitCode: 1, Stderr: []byte("error: Your local changes to the following files would be overwritten by checkout\n")}
			}
		}
		return nil
	}
	e := r.engine(greetSpec, nil)
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandTests && r.at[cmd.Dir] == redSHA {
			r.write(cmd.Dir, "tests/run-tests.sh", "changed by the run\n")
		}
		return r.run(ctx, cmd)
	}
	got := qa(e, "")
	has(t, "red then green", got.Stdout, "AC1 red@11111111 green@head\n")
	lacks(t, "no return failure", got.Stdout+got.Stderr, "could not return")
	equal(t, "exit", got.ExitCode, ExitOK)
	equal(t, "back on the PR branch at the head", r.branch && r.at[r.dir] == headSHA, true)
	text, err := os.ReadFile(filepath.Join(r.dir, "tests/run-tests.sh"))
	if err != nil || string(text) != "runner\n" {
		t.Errorf("the tracked file is left %q (%v)", text, err)
	}
}

// test-qa-run-merged-base-658.sh AC1/AC4 (#658) against the real git: merging
// a moved base into the PR branch leaves a tests-only red commit the red proof,
// with no not-tests-only note; a red commit that adds a source file is still
// not tests-only, merged or not, and the proof is the fallback tree.
func TestRetiredJ_RedCommitSurvivesAMergedBase(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		source bool
		merge  bool
	}{
		{"tests-only red, base merged", false, true},
		{"source in red, base merged", true, true},
		{"source in red, no merge", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			g := func(args ...string) string {
				t.Helper()
				res, err := realGit(ctx, dir, args)
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("git %v: %v %s", args, err, res.Stderr)
				}
				return strings.TrimSpace(string(res.Stdout))
			}
			write := func(path, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g("init", "-q", "-b", "main")
			write("README.md", "base\n")
			g("add", ".")
			g("commit", "-qm", "base")
			mb := g("rev-parse", "HEAD")
			g("checkout", "-qb", "feat")
			write(greet, "check\n")
			if tc.source {
				write("src/greet.sh", "greet() { :; }\n")
			}
			g("add", ".")
			g("commit", "-qm", "test(#7): AC1 greet (red first)")
			red := g("rev-parse", "HEAD")
			write("feature.txt", "hello\n")
			g("add", ".")
			g("commit", "-qm", "feat(#7): greet")
			if tc.merge {
				g("checkout", "-q", "main")
				write("docs.md", "moved\n")
				g("add", ".")
				g("commit", "-qm", "main moves")
				mb = g("rev-parse", "HEAD")
				g("checkout", "-q", "feat")
				g("merge", "-q", "--no-ff", "-m", "merge main", "main")
			}
			head := g("rev-parse", "HEAD")
			j := &job{Engine: &Engine{Git: realGit}, ctx: ctx, top: dir}
			j.setRed(head, "main")
			if !tc.source {
				if j.red != red || j.redLabel != short(red) || j.redWhy != "" {
					t.Errorf("red %q label %q why %q, want the red commit %s with no note", j.red, j.redLabel, j.redWhy, short(red))
				}
				return
			}
			equal(t, "note", j.redWhy, "red commit "+short(red)+" is not tests-only (src/greet.sh)")
			if j.red != mb || j.redLabel != short(mb)+"+tests" {
				t.Errorf("red %q label %q, want the fallback tree %s+tests", j.red, j.redLabel, short(mb))
			}
		})
	}
}

// test-qa-run.sh (#549, #589, #610, #644): every injection shape of the
// Tests: value is refused as data; a refused or missing Tests: line is
// BLOCKED spec, exit 4, with nothing run and the same reason spec-usable
// gives; an all-prose spec passes with nothing run; a head run that dirties
// the tree skips the red proof with a note; a branch another worktree holds
// runs detached at the PR head and returns to the start; and a return that
// fails warns and exits non-zero.
func TestRetiredJ_QARunSpecRefusalsAndCheckoutPaths(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	for _, value := range []string{
		"tests/test-greet.sh ; touch pwned", "`tests/$(touch pwned).sh`", "`tests/test-greet.sh` && touch pwned",
		"`tests/test-greet.sh | sh`", "`tests/my test.sh`", "`../outside.sh`", "`--for tests/test-greet.sh`",
		"`bash tests/test-greet.sh`", "`tests/test-greet.sh > pwned`", "`tests/*.sh`", "`tests/test-greet.sh` `AC1$HOME`",
	} {
		if got := ParseTestsLine([]byte("**Tests:** " + value + "\n")); got.Refused == "" || got.Found() {
			t.Errorf("%s: not refused (%q, paths %v)", value, got.Refused, got.Paths)
		}
	}

	for _, c := range []struct {
		name, spec, why string
	}{
		{"a refused line", specHead + "- [ ] AC1 greet prints hello (test)\n\n**Tests:** `tests/test-greet.sh; touch pwned`\n",
			"Tests: line refused (test path has a character outside letters, digits, _ . / - ( ) [ ]: tests/test-greet.sh; touch pwned)"},
		{"no Tests: line", specHead + "- [ ] AC1 greet prints hello (test)\n", "1 test criteria and no Tests: line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, impl)
			e := r.engine(c.spec, nil)
			e.Run = func(context.Context, Command) (CommandResult, error) {
				t.Error("a command ran")
				return CommandResult{}, nil
			}
			got := qa(e, "")
			equal(t, "exit", got.ExitCode, ExitSpec)
			lines := strings.Split(strings.TrimRight(got.Stdout, "\n"), "\n")
			equal(t, "last line", lines[len(lines)-1], "qa-run: verdict BLOCKED spec: "+c.why)
			lacks(t, "no FAIL", got.Stdout, "qa-run: verdict FAIL")
			lacks(t, "no result claimed", got.Stdout, "red@")
			usable := r.engine(c.spec, nil).Verb(context.Background(), []string{"spec-usable", "7"}, nil)
			equal(t, "spec-usable agrees", usable.Stdout, "spec-usable: BLOCKED spec: "+c.why+"\n")
			equal(t, "spec-usable exit", usable.ExitCode, ExitSpec)
		})
	}

	t.Run("all prose", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, impl)
		e := r.engine(specHead+"- [ ] AC1 the README names it (prose: doc wording)\n", nil)
		e.Run = func(context.Context, Command) (CommandResult, error) {
			t.Error("a command ran")
			return CommandResult{}, nil
		}
		got := qa(e, "")
		equal(t, "exit", got.ExitCode, ExitOK)
		has(t, "hand-checked", got.Stdout, "AC1 prose hand-checked\n")
		has(t, "PASS", got.Stdout, "qa-run: verdict PASS")
	})

	t.Run("a head run that dirties the tree", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, impl)
		e := r.engine(greetSpec, nil)
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandTests && r.at[cmd.Dir] == headSHA {
				r.dirty = true
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		has(t, "skipped", got.Stdout, "the head run left tracked files modified; red proof skipped")
		equal(t, "exit", got.ExitCode, ExitOK)
		equal(t, "HEAD untouched", r.branch && r.at[r.dir] == headSHA, true)
	})

	t.Run("a branch another worktree holds", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, impl)
		e := r.engine(greetSpec, nil)
		e.Client.(*fakeClient).replies["checkout-pr 9"] = reply{err: errors.New("fatal: 'feat/greet' is already used by worktree at '/elsewhere'")}
		// Back to the detached head after the red run, as git checkout <sha> does.
		r.hook = func(call string) *GitResult {
			if call == "checkout -q "+headSHA {
				r.put(r.dir, headSHA)
				return &GitResult{}
			}
			return nil
		}
		got := qa(e, "")
		has(t, "detached", got.Stdout, "qa-run: PR #9's branch is held by another worktree; running detached at 22222222\n")
		has(t, "red then green", got.Stdout, "AC1 red@11111111 green@head\n")
		equal(t, "exit", got.ExitCode, ExitOK)
		equal(t, "back where it started", r.branch && r.at[r.dir] == headSHA, true)
	})

	t.Run("a return that fails", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, impl)
		r.hook = func(call string) *GitResult {
			if strings.HasPrefix(call, "checkout -q feat/greet") {
				return &GitResult{ExitCode: 1, Stderr: []byte("error: refused\n")}
			}
			return nil
		}
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "warning", got.Stdout+got.Stderr, "qa-run: WARNING: could not return to feat/greet")
		if got.ExitCode == ExitOK {
			t.Error("a failed return exited 0")
		}
	})
}

// test-qa-unverifiable.sh AC1/AC2 (#1095): the reader of `AC<n> prose
// unverified (<why>)` is broad in what it lists and strict in "nothing else
// failed": a defect written like a harmless line, a long header with trailing
// text (read in linear time) and a failure named only in the summary all
// count; the report lines QA must write do not. Small variants are listed
// under one "Needs a human" heading; trailing text is listed and counts; a
// heading QA wrote is not doubled. qa-run prints the policy, note or fail.
func TestRetiredJ_UnverifiedProseIsReadStrictly(t *testing.T) {
	const unver = "AC2 prose unverified (no browser: Playwright is not configured)"
	for _, defect := range []string{
		"AC3 prose hand-checked: FAIL, the submit button does nothing", "### AC3 FAIL: button is dead", "## Defect: app crashes on load",
		"AC1 green@head, but the page now crashes", "note: data is lost on save", "note: data is lost on save; red proof skipped, and the app crashes",
		"qa-run: verdict FAIL e2e exited 1", "qa-run: missing test file: tests/test-x.sh", "qa-run: e2e ok but the page is blank",
		"targeted run skipped: CI is the full run (merge.required_checks), yet login fails", "| viewer-tests | fail |",
		"| viewer-tests | pass | login is broken |", "```the app crashes on load", "AC2 prose unverified (no browser) but the app crashes (see the log)",
	} {
		got := ReadUnverified("AC1 red@abc12345 green@head\n"+defect+"\n"+unver, "")
		if !got.Found || got.OnlyUnverified {
			t.Errorf("a defect counted as no failure: %q (%+v)", defect, got)
		}
	}
	long := "qa-run: issue #5 PR #9 head aabb1122 red abc12345 runner talos tests" + strings.Repeat(" tests/a.b.c.d.sh", 40) + " !"
	start := time.Now()
	if got := ReadUnverified(long+"\n"+unver, ""); got.OnlyUnverified {
		t.Error("a header line with trailing text counted as no failure")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("a long header line took %s", took)
	}

	report, err := BuildReport(ReportInput{Spec: []byte("- [ ] AC1 greet prints (test)\n- [ ] AC2 the page looks right (prose: visual)\n"),
		RedSHA: "abc12345", Red: []byte("FAIL  AC1 greet prints\n"), Head: []byte("  ok  AC1 greet prints\n")})
	if err != nil {
		t.Fatal(err)
	}
	for _, skip := range []string{"targeted run skipped: CI is the full run (merge.required_checks)",
		"targeted run skipped: CI ran the tests this change selects (merge.required_checks)",
		"targeted run skipped: estimated 700 s over budget; CI is the full run",
		"CI: the merge-queue candidate is the gate (merge.queue_ci: candidate)"} {
		body := "qa-run: issue #5 PR #9 head aabb1122 red abc12345 runner talos tests tests/test-greet.sh\n" +
			"note: frozen run: tests/test-greet.sh differs from red commit abc12345\n" + report.Lines() +
			"AC3 guard green@head (green at red@abc12345)\nAC4 PASS same green@head frozen@head (red: missing)\nAC5 green@head (red: missing)\n" +
			"qa-run: e2e Docker teardown busy after green tests; retrying verify.e2e once\n" +
			"qa-run: e2e ok\nqa-run: e2e artifacts none found in shots\n" +
			"qa-run: unverifiable prose policy: note (report one you cannot check as `AC<n> prose unverified (<why>)`; it is not a FAIL)\n" +
			"qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check) e2e ok\n\n`" + skip + "`.\n\n### CI per-job results\n\n" +
			"| job | result | known flake |\n|---|---|---|\n| test (ubuntu-latest) | pass | - |\n| lint | skipping |  |\n\n```\n" + unver + "\n```"
		if got := ReadUnverified(body, ""); !got.OnlyUnverified {
			t.Errorf("a realistic body naming only unverified prose counted a failure: %s", skip)
		}
	}
	only := "AC1 red@abc12345 green@head\n" + unver
	equal(t, "a summary failure counts", ReadUnverified(only, "login crashes").OnlyUnverified, false)
	equal(t, "a summary that is the unverified line", ReadUnverified(only, unver).OnlyUnverified, true)

	for _, variant := range []string{"AC2: prose unverified (x)", "**AC2** prose unverified (x)", "**AC2:** prose unverified (x)",
		"- [ ] AC2 prose unverified (x)", "AC2 prose unverified (no simctl (refused))"} {
		got := ReadUnverified("AC1 red@abc12345 green@head\n"+variant, "")
		if !got.Found || !got.OnlyUnverified || !strings.Contains(got.Body, "### Needs a human\n\n- AC2 prose unverified (") {
			t.Errorf("variant %q: %+v", variant, got)
		}
	}
	trail := ReadUnverified("AC2 prose unverified (x) - see notes", "")
	if !trail.Found || trail.OnlyUnverified || !strings.Contains(trail.Body, "- AC2 prose unverified (x) - see notes") {
		t.Errorf("trailing text: %+v", trail)
	}
	for _, variant := range []string{"AC2 prose unverified (x) - see notes", "| AC2 | **prose unverified** | no browser |", "ac2 Prose Unverified"} {
		if !ReadUnverified("AC1 red@abc12345 green@head\n"+variant, "").Found {
			t.Errorf("qa.unverifiable fail would miss %q", variant)
		}
	}
	own := ReadUnverified("AC1 red@abc12345 green@head\n\n### Needs a human\n- "+unver, "")
	equal(t, "one heading", strings.Count(own.Body, "### Needs a human"), 1)
	equal(t, "nothing unverified", ReadUnverified("AC1 red@abc12345 green@head", "").Found, false)

	for _, mode := range []string{"note", "fail"} {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
		got := qa(r.engine(greetSpec, map[string]any{"qa.unverifiable": mode}), "")
		has(t, mode, got.Stdout, "qa-run: unverifiable prose policy: "+mode)
	}
}

// jLines is runner output: ok lines then FAIL lines for the named criteria.
func jLines(ok, fail []string) string {
	var b strings.Builder
	for _, id := range ok {
		b.WriteString("  ok  " + id + " case\n")
	}
	for _, id := range fail {
		b.WriteString("FAIL  " + id + " case\n")
	}
	return b.String()
}

// test-qa-guard-693.sh AC1-AC4 (#693): a vacuous (test) criterion beside one
// that went red then green is a guard and fails nothing; with nothing red then
// green every vacuous criterion fails; a criterion green at red and failing at
// head is head=fail red=pass, never a guard; and a vacuous criterion keeps its
// FAIL beside any other FAIL.
func TestRetiredJ_VacuousBesideAProvenCriterionIsAGuard(t *testing.T) {
	spec := []byte("- [ ] AC1 first (test)\n- [ ] AC2 second (test)\n- [ ] AC3 third (same: unchanged)\n")
	const sha = "abcdef12"
	all := []string{"AC1", "AC2", "AC3"}
	for _, c := range []struct {
		name      string
		red, head string
		has, lack []string
		fail      bool
	}{
		{"AC1 guard", jLines([]string{"AC2", "AC3"}, []string{"AC1"}), jLines(all, nil),
			[]string{"AC1 red@" + sha + " green@head", "AC2 guard green@head (green at red@" + sha + ")"}, []string{"FAIL"}, false},
		{"AC2 every criterion vacuous", jLines(all, nil), jLines(all, nil),
			[]string{"AC1 FAIL vacuous (green at red@" + sha + ")", "AC2 FAIL vacuous (green at red@" + sha + ")"}, []string{"guard"}, true},
		{"AC3 failing at head", jLines([]string{"AC2", "AC3"}, []string{"AC1"}), jLines([]string{"AC1", "AC3"}, []string{"AC2"}),
			[]string{"AC2 FAIL head=fail red=pass"}, []string{"guard"}, true},
		{"AC4 beside a FAIL", jLines([]string{"AC2"}, []string{"AC1", "AC3"}), jLines([]string{"AC1", "AC2"}, []string{"AC3"}),
			[]string{"AC2 FAIL vacuous (green at red@" + sha + ")", "AC3 FAIL same"}, []string{"guard"}, true},
	} {
		got, err := BuildReport(ReportInput{Spec: spec, RedSHA: sha, Red: []byte(c.red), Head: []byte(c.head)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		lines := got.Lines()
		for _, want := range c.has {
			has(t, c.name, lines, want)
		}
		for _, not := range c.lack {
			lacks(t, c.name, lines, not)
		}
		equal(t, c.name+" failed", got.Failed, c.fail)
	}
}

// test-qa-guard-693.sh AC5/AC6: in qa-run a guard beside a red-then-green
// criterion ends PASS with the guard line in the output and in the results
// the driver reads, which are no spec fault; with only vacuous criteria the
// verdict is FAIL and the results are a spec QA cannot use.
func TestRetiredJ_QARunPassesWithAGuardAndFailsAllVacuous(t *testing.T) {
	spec := specHead + "- [ ] AC1 `greet` prints hello (test)\n- [ ] AC2 `greet` still works (test)\n" + testLine
	for _, c := range []struct {
		name    string
		atRed   string
		verdict string
		line    string
		fault   QAFault
	}{
		{"a guard", jLines([]string{"AC2"}, []string{"AC1"}), "qa-run: verdict PASS", "AC2 guard green@head (green at red@" + redSHA[:8] + ")", ""},
		{"only vacuous", jLines([]string{"AC1", "AC2"}, nil), "qa-run: verdict FAIL", "AC1 FAIL vacuous (green at red@" + redSHA[:8] + ")", QASpecUnusable},
	} {
		t.Run(c.name, func(t *testing.T) {
			impl := map[string]string{greet: "check", "feature.txt": "hello"}
			r := newRepo(t, map[string]string{greet: "check"}, impl)
			e := r.engine(spec, nil)
			e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
				if cmd.Kind != CommandTests {
					return r.run(ctx, cmd)
				}
				if r.at[r.dir] == redSHA {
					return CommandResult{Output: []byte(c.atRed), ExitCode: strings.Count(c.atRed, "FAIL")}, nil
				}
				return CommandResult{Output: []byte(jLines([]string{"AC1", "AC2"}, nil))}, nil
			}
			got := qa(e, "")
			has(t, "verdict", got.Stdout, c.verdict)
			has(t, "line", got.Stdout, c.line+"\n")
			has(t, "results", got.Results, c.line+"\n")
			if c.fault == "" {
				equal(t, "exit", got.ExitCode, ExitOK)
				lacks(t, "no FAIL", got.Stdout, "FAIL")
				return
			}
			equal(t, "exit", got.ExitCode, ExitFail)
			equal(t, "class", ClassifyQAFailure(got.Results).Fault, c.fault)
		})
	}
}

// test-red-check-drop-773.sh AC1 (#1303) and test-red-check-747.sh AC4: a
// Tests: file on the base branch that already labels AC1 is out of scope for
// the id, since the branch never touches that line; the id is in scope in the
// branch's own file only, so nothing collides and red-check is ok. The same id
// added on the branch in both files still collides.
func TestRetiredJ_RedCheckBaseLabelIsOutOfScope(t *testing.T) {
	const old = "tests/test-old.sh"
	spec := strings.Replace(greetSpec, "`tests/test-greet.sh`", "`tests/test-greet.sh` `"+old+"`", 1)
	for _, c := range []struct {
		name   string
		onBase bool
		want   string
	}{
		{"the old file labels AC1 on the base", true, "red-check: ok\n"},
		{"both files add AC1 on the branch", false, "id-collision AC1 file=tests/test-greet.sh\nid-collision AC1 file=tests/test-old.sh\nred-check: COLLISION 2\n"},
	} {
		r := newRepo(t, map[string]string{greet: "check 'AC1 new'", old: "check 'AC1 old'"},
			map[string]string{greet: "check 'AC1 new'", old: "check 'AC1 old'", "feature.txt": "hello"})
		if c.onBase {
			// The branch leaves the base's file as it was: its diff is empty.
			r.commits[baseSHA][old] = "check 'AC1 old'"
			r.hook = func(call string) *GitResult {
				if strings.HasPrefix(call, "diff ") && strings.HasSuffix(call, " -- "+old) {
					return &GitResult{}
				}
				return nil
			}
		}
		got := r.engine(spec, nil).RedCheck(context.Background(), "7", "")
		equal(t, c.name, got.Stdout, c.want)
	}
}

// test-red-check-drop-773.sh AC7 and AC9: drop-file and to-prose lines are no
// findings for revise-spec; a failing **Regression:** file fails qa-run with
// "regression run exited <n>", shows its FAIL lines, and runs once, whole, at
// the head.
func TestRetiredJ_RegressionFileAndRetiredFindings(t *testing.T) {
	if got := ParseMismatches("drop-file AC1 file=tests/test-old.sh\nto-prose AC3 file=tests/test-old.sh\n"); len(got) != 0 {
		t.Errorf("retired findings parsed as %v", got)
	}
	if got, err := ReviseSpec(greetSpec, ParseMismatches("drop-file AC1 file=tests/test-old.sh\n")); err == nil || got != "" {
		t.Errorf("revise-spec of a drop-file line: %q, %v", got, err)
	}

	const old = "tests/test-old.sh"
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello", old: "check old"})
	e := r.engine(greetSpec+"**Regression:** `"+old+"`\n", nil)
	runs := 0
	run := e.Run
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandTests && strings.Contains(strings.Join(cmd.Argv, " "), old) {
			runs++
			if r.at[cmd.Dir] != "" && r.at[cmd.Dir] != headSHA {
				t.Errorf("the regression file ran at %s, not the head", r.at[cmd.Dir])
			}
		}
		return run(ctx, cmd)
	}
	got := qa(e, "")
	has(t, "regression verdict", got.Stdout, "qa-run: verdict FAIL regression run exited 1")
	has(t, "regression output", got.Stdout, "FAIL  greet reads the old config")
	equal(t, "exit", got.ExitCode, ExitFail)
	equal(t, "regression runs", runs, 1)

	// AC10: a passing Regression file leaves the verdict PASS.
	r = newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello", old: "weak"})
	got = qa(r.engine(greetSpec+"**Regression:** `"+old+"`\n", nil), "")
	has(t, "a passing regression file", got.Stdout, "qa-run: verdict PASS")
	lacks(t, "a passing regression file", got.Stdout, "regression run exited")
	equal(t, "a passing regression file exits", got.ExitCode, ExitOK)
}

// test-red-check-747.sh AC5-AC7: a collision exits 4; a spec with test
// criteria and no Tests: line is BLOCKED spec, exit 4; a prose-only spec with
// no Tests: line is skipped and runs no test; an issue that is not a number,
// or none, is usage, exit 2.
func TestRetiredJ_RedCheckExitsAndSkips(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	two := map[string]string{greet: "check 'AC1 a'", "tests/test-two.sh": "check 'AC1 b'"}
	r := newRepo(t, two, impl)
	got := r.engine(strings.Replace(greetSpec, "`tests/test-greet.sh`", "`tests/test-greet.sh` `tests/test-two.sh`", 1), nil).RedCheck(context.Background(), "7", "")
	equal(t, "a collision exits 4", got.ExitCode, ExitSpec)

	r = newRepo(t, map[string]string{greet: "check"}, impl)
	got = r.engine(specHead+"- [ ] AC1 greet prints hello (test)\n", nil).RedCheck(context.Background(), "7", "")
	equal(t, "no Tests: line", []any{got.Stdout, got.ExitCode}, []any{"red-check: BLOCKED spec: 1 test criteria and no Tests: line\n", ExitSpec})

	r = newRepo(t, map[string]string{greet: "check"}, impl)
	ran := 0
	e := r.engine(specHead+"- [ ] AC1 the README names it (prose: wording)\n", nil)
	run := e.Run
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandTests {
			ran++
		}
		return run(ctx, cmd)
	}
	got = e.RedCheck(context.Background(), "7", "")
	if !strings.Contains(got.Stdout, "red-check: skipped") || got.ExitCode != ExitOK || ran != 0 {
		t.Errorf("a prose-only spec: %q exit %d, %d test runs", got.Stdout, got.ExitCode, ran)
	}

	for _, issue := range []string{"x7", ""} {
		got = newRepo(t, map[string]string{greet: "check"}, impl).engine(greetSpec, nil).RedCheck(context.Background(), issue, "")
		equal(t, fmt.Sprintf("issue %q", issue), got.ExitCode, ExitUsage)
	}
}

// test-revise-body-spec.sh AC1-AC3 (#954): on a spec with no AC ids, ACn is
// the n-th checklist line: an unmarked line gains the marker, an explicit
// (test) is replaced, a (same: ...) flips back to (test), and a line past the
// end is refused by its id; a spec with AC ids is revised as before and its
// unmarked line is not flippable.
func TestRetiredJ_ReviseSpecPositionalAndByID(t *testing.T) {
	const lead = "**PM spec:** revised by the driver after red-check: AC2 is (same) (green at the red commit)\n\n"
	same := []KindMismatch{{"AC2", KindSame}}
	for _, c := range []struct {
		name, spec string
		found      []KindMismatch
		want       string
	}{
		{"an unmarked body line", "Intro text\n\n- [ ] first thing works\n- [ ] second thing works\n- [ ] third thing works\n\n**Tests:** tests/test-x.sh\n", same,
			lead + "Intro text\n\n- [ ] first thing works\n- [ ] " + sameMarker + " second thing works\n- [ ] third thing works\n\n**Tests:** tests/test-x.sh\n"},
		{"an explicit (test)", "- [ ] first thing works\n- [ ] second thing works (test)\n- [ ] third thing works\n", same,
			lead + "- [ ] first thing works\n- [ ] second thing works " + sameMarker + "\n- [ ] third thing works\n"},
		{"AC ids", "**PM spec:** greeting\n\n**Acceptance criteria**\n- [ ] AC1 greet prints hello (test)\n- [ ] AC2 greet keeps its flag (same: refactor)\n- [ ] AC3 greet is documented (test)\n",
			[]KindMismatch{{"AC1", KindSame}, {"AC2", KindTest}},
			"**PM spec:** revised by the driver after red-check: AC1 is (same) (green at the red commit), AC2 is (test) (red at the red commit)\n\ngreeting\n\n**Acceptance criteria**\n- [ ] AC1 greet prints hello " +
				sameMarker + "\n- [ ] AC2 greet keeps its flag (test)\n- [ ] AC3 greet is documented (test)\n"},
	} {
		got, err := ReviseSpec(c.spec, c.found)
		if err != nil || got != c.want {
			t.Errorf("%s: %v\n%q\nwant\n%q", c.name, err, got, c.want)
		}
	}
	got, err := ReviseSpec("- [ ] first thing works\n- [ ] second thing works (same: refactor)\n", []KindMismatch{{"AC2", KindTest}})
	if err != nil || !strings.Contains(got, "- [ ] second thing works (test)\n") {
		t.Errorf("a positional (same: ...) did not flip to (test): %v\n%s", err, got)
	}
	for _, spec := range []string{"- [ ] first thing works\n", "- [ ] AC1 first (test)\n- [ ] AC2 second\n"} {
		if got, err := ReviseSpec(spec, same); err == nil || got != "" || !strings.Contains(err.Error(), "not a flippable criterion line: AC2") {
			t.Errorf("%q: %q, %v; want the refusal naming AC2", spec, got, err)
		}
	}
}

// test-review-test-footprint.sh AC1, AC61-AC63: the ratio rule allows exactly N
// test lines per production line, never judges a PR that adds no production
// line, starts past the free allowance (default 100), and is off at ratio 0.
func TestRetiredJ_TestBudgetRatioBoundaries(t *testing.T) {
	for _, c := range []struct {
		name        string
		tests, prod int
		ratio       string
		free        float64
		want        string
	}{
		{"exactly N per production line", 3, 1, "3", 0, ""},
		{"more than N per production line", 4, 1, "3", 0, "over ratio test-lines=4 prod-lines=1 max=3"},
		{"no production line, net positive", 40, 0, "3", 0, ""},
		{"100 for 1 within the default allowance", 100, 1, "3", 100, ""},
		{"101 for 1 past the default allowance", 101, 1, "3", 100, "over ratio test-lines=101 prod-lines=1 max=3"},
		{"300 for 100 within 3x", 300, 100, "3", 100, ""},
		{"ratio 0 is off", 50, 1, "0", 0, ""},
		{"ratio 3 and no allowance", 50, 1, "3", 0, "over ratio test-lines=50 prod-lines=1 max=3"},
	} {
		over, err := BudgetRules{MaxRatio: c.ratio, FreeLines: c.free}.Judge(Footprint{TestLines: c.tests, ProdLines: c.prod}, nil)
		if err != nil || strings.Join(over, "\n") != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, over, err, c.want)
		}
	}
}

// test-spec-check-752.sh AC1-AC5 (#752): spec-check takes Next.js route-group
// and dynamic-segment paths but no other new character; an unindented bullet
// list under a bare Tests label is the list (backticked or not, ending at the
// first non-bullet line, empty when a blank line follows the label); the
// Azure round-trip shape passes; and the open-file scan reads only the Tests
// line and its list, not the Files section.
func TestRetiredJ_SpecCheckRouteGroupsBareListsAndOpenFiles(t *testing.T) {
	const head = "**PM spec:** x\n\n**Acceptance criteria**\n- [ ] AC1 greet prints hello (test)\n- [ ] AC2 the README names it (prose: doc wording)\n\n"
	const open = "- a new or existing file of the developer's choosing"
	for _, c := range []struct {
		name string
		tail []string
		want string // "ok" or the refusal slug
	}{
		{"AC1 a route-group path", []string{"**Tests:** `app/(routes)/farms/[id]/__tests__/a.test.tsx`"}, "ok"},
		{"AC2 a semicolon", []string{"**Tests:** `tests/a;b.sh`"}, "tests-line-refused"},
		{"AC2 a dollar sign", []string{"**Tests:** `tests/a$b.sh`"}, "tests-line-refused"},
		{"AC2 a pipe", []string{"**Tests:** `tests/a|b.sh`"}, "tests-line-refused"},
		{"AC2 an ampersand", []string{"**Tests:** `tests/a&b.sh`"}, "tests-line-refused"},
		{"AC2 angle brackets", []string{"**Tests:** `tests/a<b>.sh`"}, "tests-line-refused"},
		{"AC2 a backslash", []string{"**Tests:** `tests/a\\b.sh`"}, "tests-line-refused"},
		{"AC2 braces", []string{"**Tests:** `tests/a{b}.sh`"}, "tests-line-refused"},
		{"AC2 a quote", []string{"**Tests:** `tests/a'b.sh`"}, "tests-line-refused"},
		{"AC2 a space", []string{"**Tests:** `tests/a b.sh`"}, "tests-line-refused"},
		{"AC2 shell syntax beside the spans", []string{"**Tests:** `tests/a.sh` (new; AC1)"}, "tests-line-refused"},
		{"AC3 backticked bullets", []string{"**Tests:**", "- `tests/test-a.sh`", "- `tests/test-b.sh`"}, "ok"},
		{"AC3 bare bullets", []string{"**Tests:**", "- tests/test-a.sh", "- tests/test-b.sh"}, "ok"},
		{"AC3 a bad path in a bullet", []string{"**Tests:**", "- `tests/test-a.sh`", "- `../escape.sh`"}, "tests-line-refused"},
		{"AC3 a later checklist line is no path", []string{"**Tests:**", "- `tests/test-a.sh`", "", "- [ ] AC9 a later checklist item; with | shell $syntax (prose: x)"}, "ok"},
		{"AC3 the list ends at a non-bullet line", []string{"**Tests:**", "- `tests/test-a.sh`", "Notes on these; tests | and more."}, "ok"},
		{"AC3 a blank line after the label", []string{"**Tests:**", "", "- `tests/test-a.sh`"}, "tests-line-missing"},
		{"AC3 indented continuation", []string{"**Tests:**", "  - `tests/test-a.sh`", "  - `tests/test-b.sh`"}, "ok"},
		{"AC3 an inline line with a bullet below", []string{"**Tests:** `tests/test-a.sh`", "- `tests/test-b.sh`"}, "ok"},
		{"AC5 an open phrase in the Files section", []string{"**Tests:** `tests/test-a.sh`", "", "**Files likely to change:**", open}, "ok"},
		{"AC5 new or existing on the Tests line", []string{"**Tests:** `tests/test-a.sh` plus a new or existing file"}, "tests-line-open"},
		{"AC5 developer's choice on the Tests line", []string{"**Tests:** `tests/test-a.sh` AC2 in a file of the developer's choice"}, "tests-line-open"},
		{"AC5 an open phrase in the Tests list", []string{"**Tests:**", "- `tests/test-a.sh`", open}, "tests-line-open"},
	} {
		got := SpecCheck([]byte(head + strings.Join(c.tail, "\n") + "\n")).Line()
		want := "spec-check: ok"
		if c.want != "ok" {
			want = "spec-check: refused " + c.want + ": "
		}
		if got != want && (c.want == "ok" || !strings.HasPrefix(got, want)) || strings.Contains(got, "\n") {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
	}
	azure := "**PM spec:** x\n\n**Acceptance criteria**\n- [ ] AC1 greet prints hello (test)\n- [ ] AC2 bye (test)\n\n**Tests:**\n" +
		"- `tests/test-a.sh`\n- `app/(routes)/farms/[id]/__tests__/a.test.tsx`\n\n**Files likely to change:**\n- `src/a.sh`\n"
	if got := SpecCheck([]byte(azure)).Line(); got != "spec-check: ok" {
		t.Errorf("AC4 the Azure round-trip shape: %q", got)
	}
}

// test-spec-usable-suite-813.sh AC3-AC5, AC7 (#813): spec-usable refuses a
// (test) or (same) criterion about the test suite or the diff, naming it,
// whichever of the four wordings and whether the diff command is in a code
// span; behavioural wording that mentions tests still passes; and a missing
// Tests: line is reported before the suite fault.
func TestRetiredJ_SpecUsableRefusesSuiteAndDiffCriteria(t *testing.T) {
	const tests = "**Tests:** `tests/test-greet.sh`"
	ask := func(lines ...string) SpecUsable {
		spec := "**PM spec:** greeting\n\n**Acceptance criteria**\n" + strings.Join(lines, "\n") + "\n"
		c := &fakeClient{replies: map[string]reply{"view-issue 7 --spec": {out: specDocument(spec)}, "batch-members": {}}}
		return (&Engine{Client: c}).SpecUsable(context.Background(), "7", nil, false)
	}
	const block = "describes the test suite or the diff, not behaviour: mark it (prose: ...)"
	refused := func(name string, got SpecUsable, id string) {
		t.Helper()
		if got.ExitCode() != ExitSpec || !strings.Contains(got.Text(), id+" "+block) {
			t.Errorf("%s: exit %d %q, want exit %d naming %s", name, got.ExitCode(), got.Text(), ExitSpec, id)
		}
	}
	if got := ask("- [ ] AC1 with no farm the form opens empty, as today (same: pins existing behaviour)",
		"- [ ] AC2 a failing test is reported with exit 1 (test)",
		"- [ ] AC3 qa-run runs no test and prints the number of tests it ran (test)", "", tests); got.Text() != "spec-usable: ok\n" || got.ExitCode() != ExitOK {
		t.Errorf("AC3 behavioural criteria: exit %d %q", got.ExitCode(), got.Text())
	}
	refused("AC4 the diff", ask("- [ ] AC1 greet prints hello (test)", "- [ ] AC2 git diff --name-only lists only scripts/talos.sh (test)", "", tests), "AC2")
	refused("AC4 the diff in a code span", ask("- [ ] AC1 `git diff --name-only` lists only scripts/talos.sh (test)", "", tests), "AC1")
	for _, w := range []string{"no assertion is weakened", "no test is deleted", "the number of tests is unchanged", "lint and type-check are clean"} {
		for _, k := range []string{"test", "same"} {
			refused("AC5 "+w+" ("+k+")", ask("- [ ] AC1 "+w+" ("+k+")", "", tests), "AC1")
		}
	}
	if got := ask("- [ ] AC1 no test is deleted (test)"); got.Text() != "spec-usable: BLOCKED spec: 1 test criteria and no Tests: line\n" {
		t.Errorf("AC7 a missing Tests: line before the suite fault: %q", got.Text())
	}
	// AC8: the PM profile carries the rule's example, so the PM writes it as
	// prose in the first place.
	pm, err := os.ReadFile(filepath.Join("..", "..", "agents", "pm.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pm), "the e2e tests keep the same test names and count") {
		t.Error("agents/pm.md lost the suite-wording example")
	}
}

// test-shared-helpers-dedupe.sh AC3 (#1014): the one path-glob function
// matches as the merged glob_re did: `*` and `?` stay within a segment, `**/`
// spans directories (or none), regex metacharacters are literal, and a bare
// `**` is one segment.
func TestRetiredJ_PathGlobMatchesAsTheMergedGlobDid(t *testing.T) {
	for _, c := range []struct {
		glob, path string
		want       bool
	}{
		{"tests/*.sh", "tests/a.sh", true}, {"tests/*.sh", "tests/sub/a.sh", false}, {"tests/*.sh", "tests/a.txt", false},
		{"**/*.md", "README.md", true}, {"**/*.md", "docs/a/b.md", true}, {"**/*.md", "a.mdx", false},
		{"src/**/x?.py", "src/x1.py", true}, {"src/**/x?.py", "src/a/b/x1.py", true}, {"src/**/x?.py", "src/x12.py", false},
		{"a.b+c(d)", "a.b+c(d)", true}, {"a.b+c(d)", "aXb+c(d)", false}, {"a.b+c(d)", "a.b+c(d", false},
		{"[x]|y$", "[x]|y$", true}, {"[x]|y$", "x", false}, {"**", "a/b", false}, {"*", "ab", true},
	} {
		re := globRegexp(c.glob)
		if re == nil || re.MatchString(c.path) != c.want {
			t.Errorf("glob %q on %q: match=%v, want %v", c.glob, c.path, re != nil && re.MatchString(c.path), c.want)
		}
	}
}
