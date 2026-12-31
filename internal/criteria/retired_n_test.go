package criteria

import (
	"context"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the criteria verbs (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-verify-teardown-1229.sh AC4/AC5/AC6: qa-run runs every verify.teardown
// command once, in order, before the first verify.ready and the head run; a
// failing one is one line and the run goes on; with none set nothing of it
// is said.
func TestRetiredN_QARunTearsDownOnceFirst(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	for _, c := range []struct {
		name     string
		teardown []any
		fail     bool
	}{
		{"two commands", []any{"down one", "down two"}, false},
		{"a failing command", []any{"down one", "down two"}, true},
		{"unset", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, impl)
			cfg := map[string]any{"verify.ready": []any{"up --wait"}}
			if c.teardown != nil {
				cfg["verify.teardown"] = c.teardown
			}
			e := r.engine(greetSpec, cfg)
			var order []string
			e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
				order = append(order, string(cmd.Kind))
				if cmd.Kind == CommandTeardown && c.fail && len(order) == 1 {
					return CommandResult{Output: []byte("no such stack\n"), ExitCode: 3}, nil
				}
				if cmd.Kind == CommandTeardown {
					return CommandResult{}, nil
				}
				return r.run(ctx, cmd)
			}
			got := qa(e, "")
			first := strings.Index(strings.Join(order, " "), string(CommandReady))
			downs := strings.Count(strings.Join(order, " "), string(CommandTeardown))
			if downs != len(c.teardown) {
				t.Errorf("%d teardown commands ran, want %d: %v", downs, len(c.teardown), order)
			}
			if downs > 0 && (first < 0 || strings.Index(strings.Join(order, " "), string(CommandTeardown)) > first ||
				strings.LastIndex(strings.Join(order, " "), string(CommandTeardown)) > first) {
				t.Errorf("teardown did not run before the first verify.ready: %v", order)
			}
			lines := strings.Count(got.Stdout, "verify.teardown")
			if c.fail && (lines != 1 || !strings.Contains(got.Stdout, "exited 3")) || !c.fail && lines != 0 {
				t.Errorf("%d teardown lines:\n%s", lines, got.Stdout)
			}
			if !strings.Contains(got.Stdout, "qa-run: verdict PASS") {
				t.Errorf("the run did not go on unchanged:\n%s", got.Stdout)
			}
		})
	}
}

// test-targeted-commands-716.sh AC4: of two verify.targeted_commands entries
// that both match a Tests-line file, the first one runs and the second never
// does.
func TestRetiredN_FirstTargetedCommandWins(t *testing.T) {
	r := newRepo(t, nil, map[string]string{"svc/tests/GreetTests.cs": "check"})
	delete(r.commits[headSHA], "tests/run-tests.sh")
	r.put(r.dir, headSHA)
	e := r.engine(specHead+"- [ ] AC1 a (test)\n\n**Tests:** `svc/tests/GreetTests.cs`\n", map[string]any{
		"verify.targeted_commands": []any{
			map[string]any{"match": "**/*.cs", "run": "first {file}", "pass": "^done {n}$"},
			map[string]any{"match": "svc/**", "run": "second {file}", "pass": "^done {n}$"},
		},
	})
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "--literal-pathspecs diff --quiet") {
			return &GitResult{}
		}
		return nil
	}
	var ran [][]string
	e.Run = func(_ context.Context, cmd Command) (CommandResult, error) {
		ran = append(ran, cmd.Argv)
		return CommandResult{Output: []byte("done 1")}, nil
	}
	got := e.LabelCheck(context.Background(), "7")
	if got.Stdout != "label-check: ok\n" {
		t.Errorf("output %q", got.Stdout)
	}
	if len(ran) != 1 || strings.Join(ran[0], " ") != "bash -c first svc/tests/GreetTests.cs" {
		t.Errorf("commands %q, want only the first entry", ran)
	}
}

// test-talos-test-audit.sh AC10: an empty or unparsable list-issues answer is
// a broken read, not an empty board: --file-issues fails closed instead of
// filing every target again.
func TestRetiredN_AuditOpenIssuesFailClosed(t *testing.T) {
	for _, raw := range []string{"", "\n", "not json", `{"issues": []}`} {
		if open, err := openCleanups([]byte(raw)); err == nil {
			t.Errorf("list-issues %q read as %v", raw, open)
		}
	}
	if open, err := openCleanups([]byte("[]")); err != nil || len(open) != 0 {
		t.Errorf("an empty board: %v, %v", open, err)
	}
}

// test-talos-test-audit.sh AC31/AC32: the body of a filed cleanup issue passes
// spec-check: its **Tests:** line names the target without `new:`, and the
// issue for an uncategorized target has no **Tests:** line at all.
func TestRetiredN_AuditIssueTestsLine(t *testing.T) {
	_, body := CleanupIssue(FoldGroup{"new:tests/test-zeta.sh", []string{"tests/test-zeta-222.sh"}})
	if !strings.Contains(body, "\n**Tests:** tests/test-zeta.sh\n") || strings.Contains(body, "**Tests:** new:") {
		t.Errorf("a proposed sibling's body:\n%s", body)
	}
	_, body = CleanupIssue(FoldGroup{"new:tests/test-uncategorized.py", []string{"tests/test_747.py"}})
	if strings.Contains(body, "**Tests:**") {
		t.Errorf("an uncategorized target names a test path:\n%s", body)
	}
	if !strings.Contains(body, "<!-- talos:test-audit target=new:tests/test-uncategorized.py -->") {
		t.Errorf("the body lacks its target marker:\n%s", body)
	}
}
