package criteria

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Tests fake the provider and project commands. The held-branch fixture also
// uses local git. Expected lines follow Talos v0.29.0's own shell tests.

const (
	specHead = "**PM spec:** greeting\n\n**Acceptance criteria**\n"
	testLine = "\n**Tests:** `tests/test-greet.sh`\n"
	okGreet  = "  ok  AC1 greet prints hello\n"
	badGreet = "FAIL  AC1 greet prints hello\n"
)

func equal(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", name, got, want)
	}
}

func has(t *testing.T, name, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("%s: no %q in\n%s", name, want, text)
	}
}

func lacks(t *testing.T, name, text, bad string) {
	t.Helper()
	if strings.Contains(text, bad) {
		t.Errorf("%s: %q must not be in\n%s", name, bad, text)
	}
}

// ── The checklist ────────────────────────────────────────────────────────────

func TestKindMarkers(t *testing.T) {
	for name, c := range map[string]struct{ spec, want string }{
		"covered leads, trails or is quoted": {
			"- [ ] AC1 keeps parsing (covered: parses a header)\n- [ ] AC2 (covered: rejects (an) empty body) keeps rejecting\n" +
				"- [ ] AC3 adds a flag (test)\n- [ ] AC4 quotes `(covered: some test)` as text (test)\n" +
				"- [ ] AC5 quotes `(covered: some test)` and has no other marker\n",
			"AC1 covered\nAC2 covered\nAC3 test\nAC4 test\nAC5 test\n"},
		"marker text inside a marker is its text": {
			"- [ ] AC1 keeps the report (covered: report prints (prose) lines)\n- [ ] AC2 (covered: rejects (test: a) rows) keeps rejecting\n" +
				"- [ ] AC3 the README (prose: how (covered: x) reads)\n",
			"AC1 covered\nAC2 covered\nAC3 prose\n"},
		"the marker after the id wins": {
			"- [ ] AC1 (test) quoting `(same: refactor)`\n- [ ] AC2 (same: refactor) see `(test)`\n- [ ] AC3 (test) Prints (same: x) verbatim\n- [ ] AC4 trailing (test)\n",
			"AC1 test\nAC2 same\nAC3 test\nAC4 test\n"},
		"no ids: numbered by position": {
			"- [ ] (test) first, quoting `(same: x)`\n* [x] (same: x) second\n- plain\n- [ ] third\n",
			"AC1 test\nAC2 same\nAC3 test\n"},
		"one id hides the unnumbered items": {
			"- [ ] unnumbered\n- [X] **AC7** bold\r\n",
			"AC7 test\n"},
		"no checklist": {"text\n- bullet\n", ""},
	} {
		equal(t, name, ParseCriteria([]byte(c.spec)).IDs(), c.want)
	}
	table := ParseCriteria([]byte("é\n- [ ] AC1 é (covered: `a (b)`) x\n- [ ] AC2 open (test\n- [ ] AC3 (same: never closed\n"))
	equal(t, "marker rows count characters", table.MarkerRows(), "1\tAC1\tcovered\t12\t30\n2\tAC2\ttest\t-1\t-1\n3\tAC3\tsame\t10\t-1\n")
	equal(t, "covered name", table.CoveredName("AC1"), "a (b)")
}

// ── The Tests: line and spec-check ───────────────────────────────────────────

func TestTestsLineIsData(t *testing.T) {
	for line, want := range map[string]string{
		"`tests/test-greet.sh; touch pwned`":   "test path has a character outside letters, digits, _ . / - ( ) [ ]: tests/test-greet.sh; touch pwned",
		"`tests/test-greet.sh` $(touch pwned)": "shell syntax beside the test list (move the note to its own line): $(touch pwned)",
		"`tests/../x.sh`":                      "path or filter contains ..: tests/../x.sh",
		"`/etc/passwd`":                        "test path is absolute or starts with -: /etc/passwd",
		"`tests/`":                             "test path is a directory: tests/",
		"`-rf`":                                "name filter outside [A-Za-z0-9_|. -] or starting with -: -rf",
		"`tests/a.sh` `AC1 -x`":                "name filter holds a flag: AC1 -x",
		"`npm test`":                           "a runner command, not a test path: npm test",
		"`tests/test-greet.sh":                 "test path has a character outside letters, digits, _ . / - ( ) [ ]: `tests/test-greet.sh",
		"`tests/" + strings.Repeat("a", 80) + ";`": "test path has a character outside letters, digits, _ . / - ( ) [ ]: tests/" +
			strings.Repeat("a", 54) + "...",
	} {
		got := ParseTestsLine([]byte("**Tests:** " + line + "\n"))
		equal(t, line, got.Refused, want)
		if got.Found() {
			t.Errorf("%s: a refused line still names %v %v", line, got.Paths, got.Filters)
		}
	}
	got := ParseTestsLine([]byte("**Tests:**\n- `./a/x_test.go`\n- `app/(shop)/[id]/p.test.ts` `AC1|AC2`\n- [ ] AC1 not a path\n- `b.sh`\n"))
	equal(t, "bare label paths", got.Paths, []string{"a/x_test.go", "app/(shop)/[id]/p.test.ts"})
	equal(t, "bare label filters", got.Filters, []string{"AC1|AC2"})
	equal(t, "bare label block", got.Block, []int{0, 1, 2})
	got = ParseTestsLine([]byte("**Tests:** a.sh AC1\n- `b.sh`\n"))
	equal(t, "a label with paths takes no unindented bullet", got.Paths, []string{"a.sh"})
	if ParseTestsLine([]byte("**Tests:** `a.sh` \xff\n")).Found() {
		t.Error("text that is not UTF-8 names no test")
	}
	equal(t, "Regression", ParseRegressionLine([]byte("**Regression:** `r.sh`\n**Tests:** `a.sh`\n")).Paths, []string{"r.sh"})
}

func TestSpecCheck(t *testing.T) {
	const files = "spec-check: refused criterion-multi-file: AC5 names 2 Tests: files (a.sh, t/b.sh): give each (test)/(same) criterion exactly one test file"
	const ab = "\n**Tests:** `a.sh` `t/b.sh`\n"
	for _, c := range []struct{ name, spec, want string }{
		{"usable", "- [ ] AC1 greets (test)\n" + testLine, "spec-check: ok"},
		{"prose needs no line", "- [ ] AC1 clear (prose: wording)\n", "spec-check: ok"},
		{"nothing to check is refused", "text\n", "spec-check: refused criteria-missing: no criteria checklist (write each criterion as `- [ ] AC1 (test) <criterion>`)"},
		{"covered counts as a test", "- [ ] AC1 keeps (covered: x)\n", "spec-check: refused tests-line-missing: 1 test criteria and no usable Tests: line (put the test paths on the Tests: line or in a bullet list right under it)"},
		{"left open", "- [ ] AC1 greets (test)\n\n**Tests:** a new or existing file\n", "spec-check: refused tests-line-open: name the file, QA runs no file left open: **Tests:** a new or existing file"},
		{"two files, full stop after a name", "- [ ] AC5 extends a.sh. and t/b.sh; too (test)\n" + ab, files},
		{"two files, continuation line", "- [ ] AC5 extends a.sh (test)\n  and then\n  t/b.sh too\n" + ab, files},
		{"two files, a note of its own", "- [ ] AC5 resolves (test)\n" + ab + "AC5 extends a.sh and b.sh\n", files},
		{"the continuation ends", "- [ ] AC5 extends a.sh (test)\nunindented\n  t/b.sh too\n" + ab, "spec-check: ok"},
		{"a range is not one id's", "- [ ] AC5 resolves (test)\n" + ab + "AC4–6 in a.sh and b.sh\n", "spec-check: ok"},
		{"part of a longer path", "- [ ] AC5 a.shx, a.sh.bak and t/b.sh (test)\n" + ab, "spec-check: ok"},
		{"a shared basename names neither", "- [ ] AC5 x.go and b.sh (test)\n\n**Tests:** `a/x.go` `b/x.go` `b.sh`\n", "spec-check: ok"},
		{"prose may name both", "- [ ] AC5 a.sh and t/b.sh (prose: wording)\n" + ab, "spec-check: ok"},
	} {
		equal(t, c.name, SpecCheck([]byte(c.spec)).Line(), c.want)
	}
	t.Run("AC6 walk is its own kind, outstanding in the report", func(t *testing.T) {
		const walk = "- [ ] AC1 a (test)\n- [ ] AC6 (walk) opens it. Walk: frontend/e2e/walks/example.spec.ts\n"
		table := ParseCriteria([]byte(walk))
		equal(t, "ids", table.IDs(), "AC1 test\nAC6 walk\n")
		equal(t, "test ids", table.TestIDs(), []string{"AC1"})
		equal(t, "accepted", SpecCheck([]byte(walk+testLine)).Line(), "spec-check: ok")
		for _, head := range []string{"  ok  AC1 a\n  ok  AC6 walk spec\n", "  ok  AC1 a\nFAIL  AC6 walk spec\n"} {
			got, _ := BuildReport(ReportInput{Spec: []byte(walk), Head: []byte(head), RedSHA: "abcdef12"})
			equal(t, "report", strings.Contains(got.Lines(), "AC6 walk outstanding (browser evidence)\n"), true)
			equal(t, "no pass for the walk", got.Failed, false)
		}
		c := table.Criteria[1]
		equal(t, "marker kept", walk[len("- [ ] AC1 a (test)\n"):][c.Start-0:c.End], "(walk)")
	})
	t.Run("AC6 a walk with no Tests: line stays outstanding in qa-run", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check"})
		e := r.engine(specHead+"- [ ] AC1 (walk) opens it. Walk: frontend/e2e/walks/example.spec.ts\n- [ ] AC2 (prose: wording) doc\n", nil)
		got := qa(e, "")
		has(t, "walk outstanding", got.Stdout, "AC1 walk outstanding (browser evidence)\n")
		lacks(t, "walk not hand-checked prose", got.Stdout, "AC1 prose hand-checked")
		has(t, "prose kept", got.Stdout, "AC2 prose hand-checked\n")
	})
	r := SpecCheck([]byte("- [ ] AC1 x (test)\n**Tests:** `<!-- talos:approval -->`\n"))
	lacks(t, "a refusal's comment holds no marker", r.Comment(), "<!--")
}

func TestSpecTextNeverGuesses(t *testing.T) {
	for _, bad := range []string{"", "<html>502</html>", "[]", `{"body": "x"} trailing`, `{"body": "\ud800"}`, "{\"body\": \"\xff\"}"} {
		if text, err := SpecText([]byte(bad)); !errors.Is(err, ErrSpecUnreadable) {
			t.Errorf("%q read as %q, %v", bad, text, err)
		}
	}
	doc := `{"body": "issue", "comments": [{"body": "**PM spec:** one"}, {"body": "a\nb\n**PM spec:** too low"}, {"body": "**Agent:** pm\n\n**PM spec:** two 😀"}, {"body": null}, 7]}`
	text, err := SpecText([]byte(doc))
	equal(t, "latest spec under a stage header", text, "**Agent:** pm\n\n**PM spec:** two 😀")
	equal(t, "no error", err, nil)
}

// ── Fakes ────────────────────────────────────────────────────────────────────

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

type reply struct {
	out string
	err error
}

// fakeClient answers by `verb args...`, else by verb; anything else is exit 99.
type fakeClient struct {
	replies map[string]reply
	calls   []string
}

func (f *fakeClient) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	call := strings.Join(append([]string{verb}, args...), " ")
	f.calls = append(f.calls, call)
	r, ok := f.replies[call]
	if !ok {
		if r, ok = f.replies[verb]; !ok {
			r = reply{err: exitError(99)}
		}
	}
	return []byte(r.out), r.err
}

func specDocument(spec string) string {
	raw, _ := json.Marshal(map[string]any{"body": "issue body", "comments": []any{map[string]any{"body": spec}}})
	return string(raw)
}

func config(values map[string]any) Lookup {
	return func(key string) (any, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestSpecUsable(t *testing.T) {
	ask := func(spec string, extra map[string]reply) SpecUsable {
		c := &fakeClient{replies: map[string]reply{"view-issue 7 --spec": {out: specDocument(spec)}, "batch-members": {}}}
		for k, v := range extra {
			c.replies[k] = v
		}
		return (&Engine{Client: c}).SpecUsable(context.Background(), "7", nil, false)
	}
	four := "- [ ] AC1 a (test)\n- [ ] AC2 b (test)\n- [ ] AC3 c (test)\n- [ ] AC4 d (test)\n"
	greet := specHead + "- [ ] AC1 greet prints hello for #12 (test)\n"
	for _, c := range []struct {
		name, spec string
		extra      map[string]reply
		want       string
	}{
		{"usable", greet + testLine, nil, "spec-usable: ok\n"},
		{"failed read", greet, map[string]reply{"view-issue 7 --spec": {err: exitError(1)}}, "spec-usable: BLOCKED spec: unreadable for issue #7\n"},
		{"empty issue", greet, map[string]reply{"view-issue 7 --spec": {out: `{"body": "", "comments": []}`}}, "spec-usable: BLOCKED spec: unreadable for issue #7\n"},
		{"no checklist", specHead + testLine, nil, "spec-usable: BLOCKED spec: no criteria checklist\n"},
		{"refused line", greet + "**Tests:** `/etc/passwd`\n", nil, "spec-usable: BLOCKED spec: Tests: line refused (test path is absolute or starts with -: /etc/passwd)\n"},
		{"no line", greet, nil, "spec-usable: BLOCKED spec: 1 test criteria and no Tests: line\n"},
		{"ticket name", greet + "**Tests:** `tests/test-greet-7.sh`, `tests/test-greet-70.sh`, `tests/v7/test-greet.sh`\n", nil,
			"spec-usable: warning ticket-named-test-file tests/test-greet-7.sh (name it by behaviour, or give a New file: reason line)\nspec-usable: ok\n"},
		{"ticket name with a reason", greet + "**Tests:** `tests/test-greet-7.sh`\n**New file:** a new package\n", nil, "spec-usable: ok\n"},
		{"checklist in a non-PM comment", four + testLine, nil, "spec-usable: BLOCKED spec: no criteria checklist\n"},
		{"test cap", specHead + four + testLine, nil, "spec-usable: warning test-cap 4 (test) criteria, more than 3 and no Test cap: reason line\nspec-usable: ok\n"},
		{"about the suite", specHead + "- [ ] AC1 no tests are skipped (test)\n- [ ] AC2 says \"no tests are skipped\" (test)\n- [ ] AC3 `git diff` shows it (same: x)\n- [ ] AC4 lint is clean (prose: x)\n" + testLine, nil,
			"AC1 describes the test suite or the diff, not behaviour: mark it (prose: ...)\nAC3 describes the test suite or the diff, not behaviour: mark it (prose: ...)\nspec-usable: BLOCKED spec: 2 criteria describe the test suite or the diff, not behaviour\n"},
		{"batch member covered", greet + testLine, map[string]reply{"batch-members": {out: "12\n"}}, "spec-usable: ok\n"},
		{"batch member left out", greet + testLine, map[string]reply{"batch-members": {out: "1\n12\n"}}, "spec-usable: BLOCKED spec: batch member #1 has no criterion\n"},
		{"batch read failed", greet + testLine, map[string]reply{"batch-members": {err: exitError(3)}}, "spec-usable: BLOCKED spec: batch members unreadable for issue #7\n"},
		{"batch call never answered", greet + testLine, map[string]reply{"batch-members": {err: errors.New("timeout")}}, "spec-usable: BLOCKED spec: batch members unreadable for issue #7\n"},
		{"provider without batches", greet + testLine, map[string]reply{"batch-members": {err: exitError(2)}}, "spec-usable: ok\n"},
	} {
		got := ask(c.spec, c.extra)
		equal(t, c.name, got.Text(), c.want)
		wantCode := ExitSpec
		if strings.HasSuffix(c.want, "spec-usable: ok\n") {
			wantCode = ExitOK
		}
		equal(t, c.name+" exit", got.ExitCode(), wantCode)
	}
	e := &Engine{Client: &fakeClient{replies: map[string]reply{"batch-members": {}}}}
	equal(t, "no mapping", e.SpecUsable(context.Background(), "7", []byte(specDocument(greet)), true).Why, "")
}

func TestReviseSpec(t *testing.T) {
	const lead = "**PM spec:** revised by the driver after red-check: AC1 is (same) (green at the red commit)\n\n"
	same := ParseMismatches("noise\nkind-mismatch AC1 want=same\nkind-mismatch AC1 want=test\nred-check: MISMATCH 1\n")
	equal(t, "findings", same, []KindMismatch{{"AC1", KindSame}})
	got, err := ReviseSpec("**PM spec:** greeting\n\n- [ ] AC1 (test) keeps `(same: x)`\r\n", same)
	equal(t, "flip", got, lead+"greeting\n\n- [ ] AC1 "+sameMarker+" keeps `(same: x)`\r\n")
	equal(t, "flip error", err, nil)
	got, _ = ReviseSpec("Intro: the `**PM spec:**` header.\n\n- [ ] first works\n", same)
	equal(t, "a body spec", got, lead+"Intro: the `**PM spec:**` header.\n\n- [ ] "+sameMarker+" first works\n")
	if got, err := ReviseSpec("- [ ] AC1 x (prose: y)\n", same); err == nil || got != "" {
		t.Errorf("a prose criterion was flipped: %q, %v", got, err)
	}
	if _, err := ReviseSpec("- [ ] AC1 x (test)\n", nil); err == nil {
		t.Error("no finding must be an error")
	}

	walk := "**PM spec:** s\n\n- [ ] AC1 (test) a\n- [ ] AC2 (test) b\n- [ ] AC6 (walk) c. Walk: frontend/e2e/walks/example.spec.ts\n- [ ] AC7 (prose: w) d\n"
	stale := ParseMismatches("kind-mismatch AC1 want=same\nkind-mismatch AC2 want=same\nkind-mismatch AC6 want=same\n")
	t.Run("AC8 a walk finding is skipped, the rest flip", func(t *testing.T) {
		got, err := ReviseSpec(walk, stale)
		want := "**PM spec:** revised by the driver after red-check: AC1 is (same) (green at the red commit), AC2 is (same) (green at the red commit)\n\n" +
			"s\n\n- [ ] AC1 " + sameMarker + " a\n- [ ] AC2 " + sameMarker + " b\n- [ ] AC6 (walk) c. Walk: frontend/e2e/walks/example.spec.ts\n- [ ] AC7 (prose: w) d\n"
		equal(t, "revised", got, want)
		equal(t, "error", err, nil)
	})
	t.Run("AC9 replay revises nothing and unknown or prose still fail", func(t *testing.T) {
		revised, _ := ReviseSpec(walk, stale)
		for name, in := range map[string][]KindMismatch{"replayed": stale, "walk only": {{"AC6", KindSame}}} {
			spec := walk
			if name == "replayed" {
				spec = revised
			}
			got, err := ReviseSpec(spec, in)
			equal(t, name, []any{got, err}, []any{"", error(nil)})
		}
		if _, err := ReviseSpec(revised, []KindMismatch{{"AC9", KindSame}}); err == nil {
			t.Error("an id the spec lacks must be an error")
		}
		if _, err := ReviseSpec(revised, []KindMismatch{{"AC7", KindSame}}); err == nil {
			t.Error("a prose finding must be refused")
		}
	})
}

// ── Mapping and the report ───────────────────────────────────────────────────

func TestMapOutput(t *testing.T) {
	out := []byte("      FAIL  AC9 quoted in a diagnostic\n    ok  AC9 four spaces\n  ok  AC2 a\nFAIL  AC2 b\n  ok  AC2 c\nok AC10\n  ok  AC1x: y\n")
	equal(t, "seen", MapOutput(out, nil), []IDState{{"AC2", StateFail}, {"AC10", StatePass}, {"AC1", StatePass}})
	equal(t, "wanted", MapOutput(out, []string{"AC9", "AC2"}), []IDState{{"AC9", StateMissing}, {"AC2", StateFail}})

	got, err := MapPatterns([]byte("test_ac10 PASSED\ntest_ac2 FAILED\n"), []string{"AC1", "AC2", "AC10"}, true, `test_ac{n}( |:)+PASSED`, `test_ac{n}[[:space:]]FAILED$`)
	equal(t, "patterns", got, []IDState{{"AC1", StateMissing}, {"AC2", StateFail}, {"AC10", StatePass}})
	equal(t, "patterns error", err, nil)
	if _, err := MapPatterns(nil, nil, true, "(", ""); !errors.Is(err, ErrBadPattern) {
		t.Errorf("a broken pattern gave %v", err)
	}
}

func TestExtendedRegex(t *testing.T) {
	for _, c := range []struct {
		pattern, line string
		want          bool
	}{
		{`a+?b`, "b", true}, // (a+)?, not a lazy a+
		{`^[]x\]+$`, `x\]`, true},
		// In grep -E the initial ] and the backslash are literal class members.
		{`^[]x\]$`, `x`, true},
		{`^[]x\]$`, `]`, true},
		{`^[]x\]$`, `\`, true},
		{`^[]x\]$`, `x]`, false},
		{`^[]x]+$`, `x]x`, true},
		{`^[^[:digit:]-]+$`, "a-b", false},
		{`\.go\>`, "x.go", true},
		{`a{2}`, "caab", true},
		{`{x}`, "{x}", true},
		{`*a`, "a", true},
		{`(ok|pass)[0-9]{1,2}$`, "pass12", true},
		{"one\ntwo", "a two", true},
	} {
		re, err := compileERE(c.pattern)
		if err != nil {
			t.Errorf("%q: %v", c.pattern, err)
			continue
		}
		equal(t, c.pattern, re.MatchString(c.line), c.want)
	}
	for _, bad := range []string{`(a`, `a)`, `[a`, `(a)\1`, `a\`} {
		if _, err := compileERE(bad); err == nil {
			t.Errorf("%q compiled", bad)
		}
	}
}

func TestReport(t *testing.T) {
	spec := "- [ ] AC1 greet prints hello (test)\n- [ ] AC2 greet keeps its flag (same: refactor)\n- [ ] AC3 the README names it (prose: wording)\n"
	ok2 := "  ok  AC1 a\n  ok  AC2 b\n"
	fail2 := "FAIL  AC1 a\nFAIL  AC2 b\n"
	mixed := "FAIL  AC1 a\n  ok  AC2 b\n"
	const prose = "AC3 prose hand-checked\n"
	const weak = "FAIL weakened (red-commit test fails at head)"
	for _, c := range []struct {
		name string
		in   ReportInput
		want string
		fail bool
	}{
		{"red then green", ReportInput{Red: []byte(mixed), Head: []byte(ok2)},
			"AC1 red@abcdef12 green@head\nAC2 PASS same red@abcdef12 green@head\n" + prose, false},
		{"no red output", ReportInput{Head: []byte(ok2)},
			"AC1 green@head (red: missing)\nAC2 PASS same green@head (red: missing)\n" + prose, false},
		{"vacuous", ReportInput{Red: []byte(ok2), Head: []byte(ok2)},
			"AC1 FAIL vacuous (green at red@abcdef12)\nAC2 PASS same red@abcdef12 green@head\n" + prose, true},
		{"red at head", ReportInput{Red: []byte(ok2), Head: []byte(fail2)},
			"AC1 FAIL head=fail red=pass\nAC2 FAIL same red=pass head=fail\n" + prose, true},
		{"no head output", ReportInput{Red: []byte(ok2)},
			"AC1 FAIL head=missing red=pass\nAC2 FAIL same red=pass head=missing\n" + prose, true},
		{"flaky", ReportInput{Red: []byte(mixed), Head: []byte(fail2), Rerun: []byte(ok2), HasRerun: true},
			"AC1 FAIL flaky (failed at head, passed on re-run)\nAC2 FAIL flaky (failed at head, passed on re-run)\n" + prose, true},
		{"frozen passes", ReportInput{Red: []byte(mixed), Head: []byte(ok2), Frozen: []byte(ok2), HasFrozen: true},
			"AC1 red@abcdef12 green@head frozen@head\nAC2 PASS same red@abcdef12 green@head frozen@head\n" + prose, false},
		{"frozen fails", ReportInput{Red: []byte(mixed), Head: []byte(ok2), Frozen: []byte(fail2), HasFrozen: true},
			"AC1 " + weak + "\nAC2 " + weak + " same-guard-changed\n" + prose, true},
		{"acknowledged", ReportInput{Red: []byte(mixed), Head: []byte(ok2), Frozen: []byte(fail2), HasFrozen: true, AckChanged: "fixed"},
			"AC1 weakened-ack (red-commit test fails at head; changed on purpose: fixed)\nAC2 weakened-ack (red-commit test fails at head; changed on purpose: fixed)\n" + prose, false},
	} {
		c.in.Spec, c.in.RedSHA = []byte(spec), "abcdef12"
		got, err := BuildReport(c.in)
		equal(t, c.name, got.Lines(), c.want)
		equal(t, c.name+" failed", got.Failed, c.fail)
		equal(t, c.name+" error", err, nil)
	}

	// A vacuous criterion beside a proven one is a guard, unless anything failed.
	guard := ReportInput{Spec: []byte("- [ ] AC1 new (test)\n- [ ] AC2 old (test)\n"), RedSHA: "abcdef12+tests", Red: []byte(mixed), Head: []byte(ok2)}
	got, _ := BuildReport(guard)
	equal(t, "guard", got.Lines(), "AC1 red@abcdef12+tests green@head\nAC2 guard green@head (green at red@abcdef12+tests)\n")
	guard.Frozen, guard.HasFrozen = []byte("  ok  AC1 a\nFAIL  AC2 b\n"), true
	got, _ = BuildReport(guard)
	equal(t, "a loosened guard", got.Lines(), "AC1 red@abcdef12+tests green@head frozen@head\nAC2 "+weak+"\n")
	equal(t, "a loosened guard fails", got.Failed, true)

	if _, err := BuildReport(ReportInput{Spec: []byte("no list"), RedSHA: "abcdef12"}); !errors.Is(err, ErrNoCriteria) {
		t.Errorf("a spec with no checklist reported %v", err)
	}
	for _, sha := range []string{"", "abc", "abcdefg1", "abcdef12+other"} {
		if _, err := BuildReport(ReportInput{Spec: []byte(spec), RedSHA: sha}); !errors.Is(err, ErrUsage) {
			t.Errorf("red sha %q gave %v", sha, err)
		}
	}
	for _, reason := range []string{"", "a\tb", "a\nAC9 FAIL forged", "café", strings.Repeat("a", 201)} {
		if ValidAckReason(reason) {
			t.Errorf("ack reason %q accepted", reason)
		}
	}
}

func TestCoveredNames(t *testing.T) {
	vitest := " ✓ src/b.test.tsx > Button — refetches after a run > AC5 dry run 12ms\n"
	playwright := "  ✓  1 [chromium] › e2e/a.spec.ts:201:1 › opens the fleet view (15.1s)\n"
	for _, c := range []struct{ marker, output, want string }{
		{"parses a header", "  ok  parses a header with a colon\n", "PASS covered green@head"},
		{"parses a header", "  ok  parses a headerless file\n        ok  parses a header\n", "FAIL covered head=missing"},
		{"parses a header", "FAIL  parses a header\n", "FAIL covered head=fail"},
		{"TestFoo", "--- PASS: TestFooBar (0.01s)\n--- SKIP: TestFoo (0.00s)\n", "FAIL covered head=missing"},
		{"TestParent/sub", "    --- PASS: TestParent/sub (0.00s)\n", "PASS covered green@head"},
		{"sub", "    --- PASS: TestParent/sub (0.00s)\n", "FAIL covered head=missing"},
		{"`TestA`, `TestB`", "--- PASS: TestA (0.00s)\n--- FAIL: TestB (0.00s)\n", "FAIL covered head=fail (TestB)"},
		{"TestA, TestB", "--- PASS: TestA (0.00s)\n", "FAIL covered head=missing (TestB)"},
		{"rejects a, b and c", "FAIL  rejects a, b and c\n  ok  rejects a\n  ok  b and c\n", "FAIL covered head=fail"},
		{"Button — refetches after a run", vitest, "PASS covered green@head"},
		{"refetches", vitest, "FAIL covered head=missing"},
		{"Button", " ✓ b.test.tsx > Button > renders 1ms\n × b.test.tsx > Button > clicks 2ms\n", "FAIL covered head=fail"},
		{"adds numbers", " ↓ b.test.ts > adds numbers\n    ○ skipped adds numbers\n", "FAIL covered head=missing"},
		{"times out after 500ms", " ✓ a.test.ts > times out after 500ms\n", "PASS covered green@head"},
		{"opens the fleet view", playwright, "PASS covered green@head"},
		{"opens the fleet", playwright, "FAIL covered head=missing"},
		{"syncs", "  ✓  1 a.spec.ts:1:1 › syncs (retry #1) (4.1s)\n", "PASS covered green@head"},
		{"saves", "  ✘  3 a.spec.ts:40:1 › saves (2.0s)\n  ✓  4 a.spec.ts:40:1 › saves (retry #1) (1.0s)\n", "FAIL covered head=fail"},
	} {
		got, _ := BuildReport(ReportInput{Spec: []byte("- [ ] AC1 keeps it (covered: " + c.marker + ")\n"), Head: []byte(c.output), RedSHA: "abcdef12"})
		equal(t, c.marker+" in "+c.output, got.Lines(), "AC1 "+c.want+"\n")
	}
	const title = `a refused toggle shows the op_not_tested reason, not "Failed to update connection"`
	report := func(marker, output string) string {
		got, _ := BuildReport(ReportInput{Spec: []byte("- [ ] AC1 keeps it (covered: " + marker + ")\n"), Head: []byte(output), RedSHA: "abcdef12"})
		return got.Lines()
	}
	t.Run("AC1 a backticked title is one name, resolved from the marker alone", func(t *testing.T) {
		equal(t, "full title passes", report("`"+title+"`", "  ok  "+title+"\n"), "AC1 PASS covered green@head\n")
		equal(t, "fragments are no proof", report("`"+title+"`", "  ok  a refused toggle shows the op_not_tested reason\n  ok  not \"Failed to update connection\"\n"), "AC1 FAIL covered head=missing\n")
	})
	t.Run("AC2 a mixed list resolves to three names", func(t *testing.T) {
		marker := "`title, with comma`, TestB, `TestC`"
		names, bad := coveredNames(marker, nil)
		equal(t, "names", []any{names, bad}, []any{[]string{"title, with comma", "TestB", "TestC"}, ""})
		all := "  ok  title, with comma\n  ok  TestB\n  ok  TestC\n"
		equal(t, "all pass", report(marker, all), "AC1 PASS covered green@head\n")
		equal(t, "one fails", report(marker, strings.Replace(all, "  ok  title, with comma", "FAIL  title, with comma", 1)), "AC1 FAIL covered head=fail (title, with comma)\n")
		equal(t, "one missing", report(marker, "  ok  title, with comma\n  ok  TestC\n"), "AC1 FAIL covered head=missing (TestB)\n")
	})
	t.Run("AC3 ambiguous quoting is never proof", func(t *testing.T) {
		for _, marker := range []string{"`TestA, TestB", "`TestA` then, TestB", "``", "TestB, `title, with comma", "TestB, `t` extra", "`a, b`, TestB, `c` x"} {
			equal(t, marker, strings.HasPrefix(report(marker, "  ok  TestA\n  ok  TestB\n"), "AC1 FAIL covered"), true)
			equal(t, marker+" spec-check", strings.HasPrefix(SpecCheck([]byte("- [ ] AC1 x (covered: "+marker+")\n"+testLine)).Line(), "spec-check: refused covered-ambiguous: AC1:"), true)
		}
		// A plain title that merely holds inline backticks keeps its legacy reading.
		plain := "renders `null` as empty"
		equal(t, "plain title with inline backticks", report(plain, "  ok  "+plain+"\n"), "AC1 PASS covered green@head\n")
		equal(t, "plain title spec-check", SpecCheck([]byte("- [ ] AC1 x (covered: "+plain+")\n"+testLine)).Line(), "spec-check: ok")
		mixedNames, mixedBad := ParseCoveredList("`a, b`, renders `null` as empty")
		equal(t, "plain inline backticks after a quoted entry", []any{mixedNames, mixedBad}, []any{[]string{"a, b", "renders `null` as empty"}, ""})
		equal(t, "a quoted list is fine", SpecCheck([]byte("- [ ] AC1 x (covered: `a, b`, TestC)\n"+testLine)).Line(), "spec-check: ok")
	})
	t.Run("AC5 the frozen run looks up the same names", func(t *testing.T) {
		table := ParseCriteria([]byte("- [ ] AC1 x (covered: `" + title + "`)\n"))
		head := []byte("  ok  " + title + "\n")
		frozen := frozenRun{table: table, head: head, red: head, frozen: []byte("  ok  a refused toggle shows the op_not_tested reason\nFAIL  older\n")}
		names, _ := coveredNames(table.coveredMarker("AC1"), head)
		equal(t, "one name", names, []string{title})
		equal(t, "a title held at head but missing from the frozen run", frozen.unfinished(), true)
	})
	equal(t, "a retry is no further result", scanLabel("saves", []byte("  ✘  3 a › saves (2.0s)\n  ✓  4 a › saves (retry #1) (1.0s)\n"), nil).n, 1)
}

func TestFrozenRunUnfinished(t *testing.T) {
	table := ParseCriteria([]byte("- [ ] AC1 a (test)\n- [ ] AC2 b (covered: keeps_flag)\n"))
	red := "  ok  AC1 a\nFAIL  AC1 b\n  ok  keeps_flag\n"
	for _, c := range []struct {
		name, frozen, source string
		want                 bool
	}{
		{"only an older case failed", "  ok  AC1 a\n  ok  AC1 b\n  ok  keeps_flag\nFAIL  older case\n", "", false},
		{"no failed case named", "  ok  AC1 a\n  ok  AC1 b\n  ok  keeps_flag\n", "", true},
		{"stopped between two results", "  ok  AC1 a\n  ok  keeps_flag\nFAIL  older case\n", "", true},
		{"a criterion with no result", "  ok  AC1 a\n  ok  AC1 b\nFAIL  older case\n", "", true},
		{"a collection error", "  ok  AC1 a\n  ok  AC1 b\n  ok  keeps_flag\nFAIL  older case\nERROR at setup\n", "", true},
	} {
		run := frozenRun{table: table, head: []byte(red), frozen: []byte(c.frozen), red: []byte(red), source: codeLines([]byte(c.source))}
		equal(t, c.name, run.unfinished(), c.want)
	}
	silent := frozenRun{table: ParseCriteria([]byte("- [ ] AC1 a (test)\n- [ ] AC2 b (test)\n")), frozen: []byte("  ok  AC1 a\nFAIL  older\n"), red: []byte("  ok  AC1 a\n")}
	silent.source = codeLines([]byte("# AC2 in a comment\n"))
	equal(t, "a comment holds no case", silent.unfinished(), false)
	silent.source = codeLines([]byte("func TestAC2_x() {}\n"))
	equal(t, "the source holds a case with no result", silent.unfinished(), true)
	equal(t, "failed cases", failedCases([]byte("    --- FAIL: TestX/y (0.01s)\nFAILED a.py::test_b - boom\nFAILED (failures=1)\nFAIL  old\nFAIL  old\n")), "  TestX/y\n  a.py::test_b\n  old")
}

func TestQAFailureClasses(t *testing.T) {
	const vac = "AC1 FAIL vacuous (green at red@abcdef12)\n"
	const miss = "AC2 FAIL head=missing red=missing\n"
	for _, c := range []struct {
		name, results string
		want          QAFault
	}{
		{"environment", "BLOCKED environment: up exited 7\n  AC1 FAIL vacuous\n", QAEnvironment},
		{"flaky", "AC1 FAIL flaky (failed at head, passed on re-run)\nAC2 red@a green@head\n", QAFlaky},
		{"flaky beside a finding", "AC1 FAIL flaky (x)\nAC2 FAIL head=fail red=fail\n", QAFixRound},
		{"guard changed", "AC2 FAIL weakened (red-commit test fails at head) same-guard-changed\n", QASameGuardChanged},
		{"weakened", "AC2 FAIL weakened (red-commit test fails at head)\n", QAFixRound},
		{"all vacuous", vac, QASpecUnusable},
		{"misplaced", vac + miss, QAMisplaced},
		{"no FAIL line", "AC1 red@a green@head\n", QAFixRound},
		{"nothing", "", QAFixRound},
	} {
		equal(t, c.name, ClassifyQAFailure(c.results).Fault, c.want)
	}
	f := ClassifyQAFailure(vac + miss)
	equal(t, "first time", f.AtSpec("", "d1").Fault, QAFixRound)
	equal(t, "same spec again", f.AtSpec("d1", "d1").Fault, QASpecUnusable)
	equal(t, "unreadable spec", f.AtSpec("", "").Fault, QAFixRound)
	equal(t, "ids", f.IDs, []string{"AC1", "AC2"})
}

func TestReadUnverified(t *testing.T) {
	body := "AC1 PASS covered green@head\n- AC2 prose unverified (no browser)\nqa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)"
	got := ReadUnverified(body, "")
	equal(t, "body", got.Body, "AC1 PASS covered green@head\nqa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)\n\n### Needs a human\n\n- AC2 prose unverified (no browser)\n")
	equal(t, "nothing else failed", got.OnlyUnverified, true)
	equal(t, "an unknown line could be a failure", ReadUnverified(body+"\nthe button is broken", "").OnlyUnverified, false)
	equal(t, "the summary counts", ReadUnverified(body, "FAIL: broken").OnlyUnverified, false)
	equal(t, "none", ReadUnverified("AC1 prose hand-checked", "").Found, false)
}

// ── qa-run and red-check on a fake repository ────────────────────────────────

const (
	baseSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	redSHA  = "1111111111111111111111111111111111111111"
	headSHA = "2222222222222222222222222222222222222222"
	fixSHA  = "cccccccccccccccccccccccccccccccccccccccc"
	greet   = "tests/test-greet.sh"
)

// fakeRepo is three commits (base, red, head) and a checkout on disk. A test
// file's text decides its result: see run.
type fakeRepo struct {
	t       *testing.T
	dir     string
	commits map[string]map[string]string
	touched string // the red commit's changed files
	fixLog  string // `git log` of the commits after red: "<sha> <correction trailers>" lines
	fixed   string // the baseline correction commit's changed files, "<status>\t<path>" or "<path>" (M)
	line    string // `git rev-list --first-parent --ancestry-path red..head`
	parents string // `git rev-list --parents -n 1` of the correction
	at      map[string]string
	branch  bool
	dirty   bool
	log     []string
	hook    func(args string) *GitResult
}

func newRepo(t *testing.T, red, head map[string]string) *fakeRepo {
	t.Helper()
	base := map[string]string{"README.md": "base\n", "tests/run-tests.sh": "runner\n"}
	with := func(over map[string]string) map[string]string {
		all := map[string]string{}
		for _, m := range []map[string]string{base, over} {
			for k, v := range m {
				all[k] = v
			}
		}
		return all
	}
	r := &fakeRepo{t: t, dir: t.TempDir(), touched: greet + "\n", at: map[string]string{}, branch: true,
		commits: map[string]map[string]string{baseSHA: base, redSHA: with(red), headSHA: with(head)}}
	r.put(r.dir, headSHA)
	return r
}

func (r *fakeRepo) write(dir, name, text string) {
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// put makes dir hold exactly the commit.
func (r *fakeRepo) put(dir, sha string) {
	for _, files := range r.commits {
		for name := range files {
			os.Remove(filepath.Join(dir, name))
		}
	}
	for name, text := range r.commits[sha] {
		r.write(dir, name, text)
	}
	r.at[dir] = sha
}

func (r *fakeRepo) sha(dir, rev string) string {
	if rev == "HEAD" {
		return r.at[dir]
	}
	return rev
}

func (r *fakeRepo) git(_ context.Context, dir string, args []string) (GitResult, error) {
	call := strings.Join(args, " ")
	r.log = append(r.log, call)
	if r.hook != nil {
		if res := r.hook(call); res != nil {
			return *res, nil
		}
	}
	ok := func(s string) (GitResult, error) { return GitResult{Stdout: []byte(s)}, nil }
	no := func() (GitResult, error) { return GitResult{ExitCode: 1}, nil }
	last := args[len(args)-1]
	is := func(prefix string) bool { return strings.HasPrefix(call, prefix) }
	switch {
	case is("rev-parse --show-toplevel"):
		return ok(dir + "\n")
	case is("rev-parse --path-format=absolute --git-common-dir"):
		return ok(filepath.Join(r.dir, ".git") + "\n")
	case is("rev-parse --verify -q HEAD"):
		return ok(headSHA + "\n")
	case is("rev-parse HEAD"):
		return ok(r.at[dir] + "\n")
	case is("symbolic-ref -q --short HEAD"):
		if r.branch {
			return ok("feat/greet\n")
		}
		return no()
	case is("symbolic-ref"):
		return no()
	case is("cat-file -e "):
		rev, name, _ := strings.Cut(last, ":")
		if _, found := r.commits[r.sha(dir, rev)][name]; found {
			return ok("")
		}
		return no()
	case is("merge-base "):
		return ok(baseSHA + "\n")
	case is("rev-list --reverse"):
		return ok(redSHA + "\n" + headSHA + "\n")
	case is("rev-list --count"):
		return ok("2\n")
	case is("log --reverse"):
		return ok(r.fixLog)
	case is("rev-list --first-parent --ancestry-path"):
		return ok(r.line)
	case is("rev-list --parents"):
		return ok(r.parents)
	case is("diff-tree ") && last == fixSHA:
		var z strings.Builder
		for _, l := range strings.Split(r.fixed, "\n") {
			if l == "" {
				continue
			}
			status, path, found := strings.Cut(l, "\t")
			if !found {
				status, path = "M", l
			}
			z.WriteString(status + "\x00" + path + "\x00")
		}
		return ok(z.String())
	case is("diff-tree ") && slices.Contains(args, "-z"):
		return ok(strings.ReplaceAll(r.touched, "\n", "\x00"))
	case is("diff-tree "):
		return ok(r.touched)
	case is("status "):
		if r.dirty {
			return ok(" M README.md\n")
		}
		return ok("")
	case is("diff --quiet "):
		if r.commits[r.sha(dir, args[2])][last] == r.commits[headSHA][last] {
			return ok("")
		}
		return no()
	case is("diff --name-only --no-renames"):
		return ok(greet + "\x00feature.txt\x00")
	case is("show "):
		rev, name, _ := strings.Cut(last, ":")
		return ok(r.commits[r.sha(dir, rev)][name])
	case is("checkout -q --detach "):
		r.put(dir, last)
		r.branch = false
		return ok("")
	case is("checkout -q feat/greet"):
		r.put(dir, headSHA)
		r.branch = true
		return ok("")
	case is("checkout -q "), is("--literal-pathspecs checkout -q "):
		at := slices.Index(args, "--")
		for _, name := range args[at+1:] {
			r.write(dir, name, r.commits[r.sha(dir, args[at-1])][name])
		}
		return ok("")
	case is("merge-file "):
		var out bytes.Buffer
		cmd := exec.Command("git", args...)
		cmd.Stdout = &out
		code := 0
		if cmd.Run() != nil {
			code = 1
		}
		return GitResult{Stdout: out.Bytes(), ExitCode: code}, nil
	case is("reset "):
		r.put(dir, r.at[dir])
		return ok("")
	case is("worktree add "):
		r.put(args[len(args)-2], last)
		return ok("")
	case is("worktree "):
		return ok("")
	}
	r.t.Errorf("unexpected git %s", call)
	return no()
}

// run plays a test file: "check" passes once feature.txt says hello, "weak"
// always passes, "old" also has an older case that needs feature.txt to say
// legacy.
func (r *fakeRepo) run(_ context.Context, cmd Command) (CommandResult, error) {
	if cmd.Kind != CommandTests {
		return CommandResult{}, nil
	}
	feature, _ := os.ReadFile(filepath.Join(cmd.Dir, "feature.txt"))
	var out strings.Builder
	code := 0
	for i, a := range cmd.Argv {
		if a != "--for" {
			continue
		}
		text, _ := os.ReadFile(filepath.Join(cmd.Dir, cmd.Argv[i+1]))
		// "mixed" has another fixture that errors beside a real greet assertion.
		if strings.Contains(string(text), "mixed") {
			out.WriteString("ERROR collecting tests/fixture-other.sh: no such column: legacy_id\n")
			if strings.Contains(string(feature), "hello") {
				out.WriteString(okGreet)
			} else {
				out.WriteString(badGreet)
			}
			code = 2
			continue
		}
		// "broken" cannot even be collected (a fixture names a column that never
		// existed); "renamed" runs until feature.txt says renamed (#1761).
		if strings.Contains(string(text), "broken") || strings.Contains(string(text), "renamed") && strings.Contains(string(feature), "renamed") {
			out.WriteString("ERROR collecting " + cmd.Argv[i+1] + ": no such column: legacy_id\n")
			code = 2
			continue
		}
		// "stalesetup" is a shared setup the base branch has since replaced.
		if strings.Contains(string(text), "stalesetup") {
			out.WriteString(badGreet)
			code = 1
			continue
		}
		// "trio" passes AC1, AC2 and AC6 at every commit.
		if strings.Contains(string(text), "trio") {
			out.WriteString("  ok  AC1 a\n  ok  AC2 b\n  ok  AC6 walk spec\n")
			continue
		}
		if strings.Contains(string(text), "weak") || strings.Contains(string(feature), "hello") {
			out.WriteString(okGreet)
		} else {
			out.WriteString(badGreet)
			code = 1
		}
		if strings.Contains(string(text), "old") && !strings.Contains(string(feature), "legacy") {
			out.WriteString("FAIL  greet reads the old config\n")
			code = 1
		}
	}
	return CommandResult{Output: []byte(out.String()), ExitCode: code}, nil
}

func (r *fakeRepo) engine(spec string, values map[string]any) *Engine {
	client := &fakeClient{replies: map[string]reply{
		"view-issue 7 --spec": {out: specDocument(spec)}, "batch-members": {}, "checkout-pr 9": {},
		"pr-mergeable 9": {out: "MERGEABLE\n"}, "pr-head 9": {out: headSHA + "\n"},
	}}
	return &Engine{Client: client, Config: config(values), Git: r.git, Run: r.run, Dir: r.dir, TempDir: r.t.TempDir()}
}

func qa(e *Engine, ack string) QARun {
	return e.QARun(context.Background(), QARunRequest{Issue: "7", PR: "9", AckChanged: ack})
}

const greetSpec = specHead + "- [ ] AC1 greet prints hello (test)\n- [ ] AC2 the README names it (prose: wording)\n" + testLine

func TestQARunProvesRedThenGreen(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
	got := qa(r.engine(greetSpec, nil), "")
	equal(t, "output", got.Stdout, "qa-run: issue #7 PR #9 head 22222222 red 11111111 runner talos tests tests/test-greet.sh\n"+
		"AC1 red@11111111 green@head\nAC2 prose hand-checked\n"+
		"qa-run: unverifiable prose policy: note (report one you cannot check as `AC<n> prose unverified (<why>)`; it is not a FAIL)\n"+
		"qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)\n")
	equal(t, "exit", got.ExitCode, ExitOK)
	equal(t, "the evidence names the exact head", got.Head, headSHA)
	equal(t, "results", got.Results, "AC1 red@11111111 green@head\nAC2 prose hand-checked\n")
	equal(t, "HEAD is back", r.branch && r.at[r.dir] == headSHA, true)
}

func TestQARunFrozenTests(t *testing.T) {
	t.Run("AC2 a loosened criterion test is still weakened", func(t *testing.T) { frozenLoosened(t) })

	r := newRepo(t, map[string]string{greet: "check old"}, map[string]string{greet: "check", "feature.txt": "hello"})
	got := qa(r.engine(greetSpec, nil), "")
	has(t, "an older case", got.Stdout, "note: frozen run: exited 1 with every criterion passing; older cases that failed (test output, data):\n  greet reads the old config\n")
	equal(t, "an older case", got.Verdict, "PASS")

	t.Run("AC1 base drift in the same test file is not weakened", func(t *testing.T) {
		pad := ".\n.\n.\n"
		r := newRepo(t, map[string]string{greet: "stalesetup\n" + pad + "check\n"}, map[string]string{greet: "freshsetup\n" + pad + "check\n", "feature.txt": "hello"})
		r.commits[redSHA+"^"] = map[string]string{greet: "stalesetup\n" + pad}
		r.commits[baseSHA][greet] = "freshsetup\n" + pad
		// A base tip the head has not absorbed must not come into the frozen copy.
		r.commits["origin/main"] = map[string]string{greet: "stalesetup\n" + pad + "newer\n"}
		got := qa(r.engine(greetSpec, nil), "")
		equal(t, "verdict", got.Verdict, "PASS")
		lacks(t, "report", got.Stdout, "weakened")
	})

	// The red copy cannot run, so the correction is accepted; the base drift then
	// merges from the red commit's parent, never the correction's (#1788).
	for _, tc := range []struct{ name, head, feature, verdict string }{
		{"AC1 base drift with a red correction keeps the criterion's test", "freshsetup\n.\n.\n.\ncheck\n", "hello", "PASS"},
		{"AC2 a loosened test under a red correction is still weakened", "weak", "done", "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pad := ".\n.\n.\n"
			red := "stalesetup\n" + pad + "check\nbroken\n"
			r := correctedRepo(t, red, "stalesetup\n"+pad+"check\n", fixSHA+" Talos-Red-Correction: "+redSHA, greet)
			r.commits[headSHA] = map[string]string{greet: tc.head, "feature.txt": tc.feature}
			r.commits[redSHA+"^"] = map[string]string{greet: "stalesetup\n" + pad}
			r.commits[fixSHA+"^"] = map[string]string{greet: red}
			r.commits[baseSHA][greet] = "freshsetup\n" + pad
			got := qa(r.engine(greetSpec, nil), "")
			has(t, "correction accepted", got.Stdout, "baseline corrected by cccccccc")
			equal(t, "verdict", got.Verdict, tc.verdict)
			if tc.verdict == "FAIL" {
				has(t, "report", got.Stdout, "weakened")
			} else {
				lacks(t, "report", got.Stdout, "weakened")
			}
		})
	}
}

func frozenLoosened(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "weak", "feature.txt": "done"})
	got := qa(r.engine(greetSpec, nil), "")
	has(t, "a loosened test", got.Stdout, "note: frozen run: tests/test-greet.sh differs from red commit 11111111\nAC1 FAIL weakened (red-commit test fails at head)\n")
	has(t, "a loosened test", got.Stdout, "frozen run failures (test output, data):\n  FAIL  AC1 greet prints hello\n")
	has(t, "a loosened test", got.Stdout, "qa-run: verdict FAIL 1 test criteria FAIL\n")
	equal(t, "a loosened test", got.ExitCode, ExitFail)
	text, _ := os.ReadFile(filepath.Join(r.dir, greet))
	equal(t, "the head's test file is back", string(text), "weak")
	raw, _ := os.ReadFile(filepath.Join(r.dir, ".talos/qa-run-9/frozen.out"))
	equal(t, "the raw output is kept", string(raw), badGreet)

	got = qa(r.engine(greetSpec, nil), "fixed a wrong assertion")
	has(t, "QA's reason", got.Stdout, "AC1 weakened-ack (red-commit test fails at head; changed on purpose: fixed a wrong assertion)\n")
	equal(t, "QA's reason", got.Verdict, "PASS")
	if _, err := os.Stat(filepath.Join(r.dir, ".talos/qa-run-9")); !os.IsNotExist(err) {
		t.Error("a passing run left the earlier raw output")
	}
}

func TestQARunFallbackRedTree(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
	r.touched = greet + "\nREADME.md\n"
	got := qa(r.engine(greetSpec, nil), "")
	has(t, "fallback", got.Stdout, "note: red commit 11111111 is not tests-only (README.md); red proof from bbbbbbbb+tests\nAC1 red@bbbbbbbb+tests green@head\n")
	equal(t, "fallback", got.Verdict, "PASS")

	// A fresh run: the kept evidence of the first would be judged instead (#1743).
	if err := os.RemoveAll(filepath.Join(r.dir, ".git", "talos")); err != nil {
		t.Fatal(err)
	}
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "--literal-pathspecs checkout") {
			return &GitResult{ExitCode: 128, Stderr: []byte("fatal: no space\n")}
		}
		return nil
	}
	got = qa(r.engine(greetSpec, nil), "")
	equal(t, "a tree that cannot be built is no skipped proof", got.ExitCode, ExitEnvironment)
	has(t, "a tree that cannot be built", got.Stdout, "qa-run: verdict BLOCKED environment: build the fallback red tree bbbbbbbb+tests exited 128\nenvironment failure output (data):\n  fatal: no space\n")
	lacks(t, "a tree that cannot be built", got.Stdout, "AC1 ")
	equal(t, "HEAD is back", r.branch, true)
}

func TestQARunStopsBeforeJudging(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	never := func(t *testing.T, e *Engine) {
		e.Run = func(context.Context, Command) (CommandResult, error) {
			t.Error("a command ran")
			return CommandResult{}, nil
		}
	}
	t.Run("conflict", func(t *testing.T) {
		e := newRepo(t, impl, impl).engine(greetSpec, nil)
		never(t, e)
		e.Client.(*fakeClient).replies["pr-mergeable 9"] = reply{"CONFLICTING\n", exitError(1)}
		equal(t, "output", qa(e, "").Stdout, "qa-run: PR #9 is CONFLICTING with its base; nothing ran\nqa-run: verdict FAIL PR conflicts with base; no CI run will be scheduled\n")
	})
	t.Run("unusable spec", func(t *testing.T) {
		e := newRepo(t, impl, impl).engine(specHead+"- [ ] AC1 x (test)\n\n**Tests:** `tests/x.sh; id`\n", nil)
		never(t, e)
		got := qa(e, "")
		equal(t, "exit", got.ExitCode, ExitSpec)
		has(t, "output", got.Stdout, "qa-run: verdict BLOCKED spec: Tests: line refused (")
	})
	t.Run("no runner", func(t *testing.T) {
		r := newRepo(t, impl, impl)
		delete(r.commits[headSHA], "tests/run-tests.sh")
		r.put(r.dir, headSHA)
		e := r.engine(greetSpec, map[string]any{"verify": []any{"make lint"}})
		never(t, e)
		equal(t, "exit", qa(e, "").ExitCode, ExitNoRunner)
	})
	t.Run("no slot", func(t *testing.T) {
		e := newRepo(t, impl, impl).engine(greetSpec, map[string]any{"admission.verify_slots": 2})
		never(t, e)
		equal(t, "exit", qa(e, "").ExitCode, ExitNoSlot)
	})
	t.Run("bad arguments", func(t *testing.T) {
		e := newRepo(t, impl, impl).engine(greetSpec, nil)
		never(t, e)
		for _, args := range [][]string{{"qa-run", "x", "9"}, {"qa-run", "7"}, {"qa-run", "7", "9;id"}, {"qa-run", "7", "9", "--ack-changed", ""}, {"qa-run", "7", "9", "--base", "a b"}} {
			equal(t, strings.Join(args, " "), e.Verb(context.Background(), args, nil).ExitCode, ExitUsage)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		e := newRepo(t, impl, impl).engine(strings.Replace(greetSpec, greet, "tests/test-nope.sh", 1), nil)
		never(t, e)
		got := qa(e, "")
		has(t, "output", got.Stdout, "qa-run: missing test file: tests/test-nope.sh\n")
		has(t, "output", got.Stdout, "AC1 FAIL head=missing red=missing\n")
		has(t, "output", got.Stdout, "qa-run: verdict FAIL 1 test criteria FAIL; 1 test file(s) missing\n")
	})
}

func TestQARunEnvironmentAndFlake(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	r := newRepo(t, map[string]string{greet: "check"}, impl)
	e := r.engine(greetSpec, map[string]any{"verify.ready": []any{"up --wait"}})
	runs := 0
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandReady {
			if runs++; runs == 2 { // the red run's
				return CommandResult{Output: []byte("port \x1bbusy\n"), ExitCode: 7}, nil
			}
		}
		return r.run(ctx, cmd)
	}
	got := qa(e, "")
	equal(t, "exit", got.ExitCode, ExitEnvironment)
	has(t, "output", got.Stdout, "qa-run: verdict BLOCKED environment: up --wait exited 7\nenvironment failure output (data):\n  port busy\n")
	equal(t, "class", ClassifyQAFailure(got.Results).Fault, QAEnvironment)
	equal(t, "HEAD is back", r.branch, true)

	r = newRepo(t, map[string]string{greet: "check"}, impl)
	e = r.engine(greetSpec, nil)
	runs = 0
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if runs++; runs == 1 {
			return CommandResult{Output: []byte(badGreet), ExitCode: 1}, nil
		}
		return r.run(ctx, cmd)
	}
	got = qa(e, "")
	has(t, "flaky", got.Stdout, "AC1 FAIL flaky (failed at head, passed on re-run)\n")
	has(t, "flaky", got.Stdout, "qa-run: verdict FAIL 1 test criteria FAIL (1 flaky)\n")
	equal(t, "flaky class", ClassifyQAFailure(got.Results).Fault, QAFlaky)

	r = newRepo(t, map[string]string{greet: "check"}, impl)
	e = r.engine(greetSpec, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.Run = func(context.Context, Command) (CommandResult, error) {
		if r.at[r.dir] == redSHA {
			cancel()
		}
		return CommandResult{Output: []byte(okGreet)}, nil
	}
	got = e.QARun(ctx, QARunRequest{Issue: "7", PR: "9"})
	equal(t, "a cancelled run judges nothing", got.Verdict+got.Stdout+got.Results, "")
	equal(t, "a cancelled run puts HEAD back", r.branch && r.at[r.dir] == headSHA, true)
}

func TestQARunE2ETeardown(t *testing.T) {
	const lane = "run-browser-suite --cleanup"
	const network = " Network lane_default  Resource is still in use\n"
	const volume = " Volume lane_data Resource is still in use\n"
	const green = "  8 passed (12.4s)\nno runtime errors\n"
	busy := CommandResult{Output: []byte(green + network), ExitCode: 1}
	for _, tc := range []struct {
		name string
		runs []CommandResult
		exit int
	}{
		{"network clears", []CommandResult{busy, {Output: []byte(green)}}, ExitOK},
		{"compose progress", []CommandResult{{Output: []byte(green + " Container app-1  Stopping\n Container app-1  Removed\n" + network + volume), ExitCode: 1}, {}}, ExitOK},
		{"unrelated step", []CommandResult{{Output: []byte(green + "upload: permission denied\n" + network), ExitCode: 1}}, ExitFail},
		{"unrelated exit after cleanup", []CommandResult{{Output: []byte(green + network + "coverage below threshold\n"), ExitCode: 1}}, ExitFail},
		{"volume persists", []CommandResult{busy, {Output: []byte("8 passed, no runtime errors\n" + volume), ExitCode: 1}}, ExitEnvironment},
		{"retry fails spec", []CommandResult{busy, {Output: []byte("1 failed\n" + green + network), ExitCode: 1}}, ExitFail},
		{"retry unrelated exit", []CommandResult{busy, {Output: []byte(green), ExitCode: 2}}, ExitFail},
		{"failed shard", []CommandResult{{Output: []byte("1 failed\n" + green + network), ExitCode: 1}}, ExitFail},
		{"runtime error", []CommandResult{{Output: []byte("8 passed\n1 runtime error\n" + volume), ExitCode: 1}}, ExitFail},
		{"startup", []CommandResult{{Output: []byte(network + green), ExitCode: 1}}, ExitFail},
		{"earlier lane only", []CommandResult{{Output: []byte(green + network + green), ExitCode: 1}}, ExitFail},
		{"no tests", []CommandResult{{Output: []byte("0 passed\n" + network), ExitCode: 1}}, ExitFail},
		{"other resource", []CommandResult{{Output: []byte(green + "Container lane Resource is still in use\n"), ExitCode: 1}}, ExitFail},
		{"untrusted text", []CommandResult{{Output: []byte(green + "Network $(cmd) Resource is still in use\n"), ExitCode: 1}}, ExitFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
			e := r.engine(greetSpec, map[string]any{"verify.e2e": lane})
			n := 0
			e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
				if cmd.Kind != CommandE2E {
					return r.run(ctx, cmd)
				}
				equal(t, "configured verification", cmd.Argv, []string{"bash", "-c", lane})
				if n >= len(tc.runs) {
					t.Fatal("unexpected e2e retry")
				}
				n++
				return tc.runs[n-1], nil
			}
			got := qa(e, "")
			equal(t, "attempts", n, len(tc.runs))
			equal(t, "exit", got.ExitCode, tc.exit)
			switch tc.exit {
			case ExitEnvironment:
				equal(t, "fault", ClassifyQAFailure(got.Results).Fault, QAEnvironment)
				has(t, "reason", got.Results, "BLOCKED environment: e2e Docker teardown: Resource is still in use after one retry\n")
			case ExitFail:
				equal(t, "verdict", got.Verdict, "FAIL")
				has(t, "reason", got.Stdout, "qa-run: verdict FAIL e2e exited ")
			case ExitOK:
				has(t, "retry", got.Stdout, "retrying verify.e2e once\n")
				has(t, "fresh success", got.Stdout, "qa-run: e2e ok\n")
			}
		})
	}
}

func TestQARunEvidenceIsBoundToTheHead(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	run := func(live string, stage Stage) (QARun, []string) {
		r := newRepo(t, map[string]string{greet: "check"}, impl)
		e := r.engine(greetSpec, map[string]any{
			"verify.e2e": "e2e", "verify.e2e_artifacts.dir": "shots", "verify.e2e_artifacts.include": []any{"*.png"}})
		c := e.Client.(*fakeClient)
		c.replies["pr-head 9"], c.replies["attach-files"] = reply{out: live + "\n"}, reply{}
		e.Stage = stage
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind == CommandE2E {
				r.write(r.dir, "shots/a/b 1.png", "png")
				r.write(r.dir, "shots/notes.txt", "x")
			}
			return r.run(ctx, cmd)
		}
		got := qa(e, "")
		return got, slices.DeleteFunc(c.calls, func(s string) bool { return !strings.HasPrefix(s, "attach-files") })
	}
	got, posts := run(headSHA, Stage{Role: "qa", PR: "9", HeadSHA: headSHA})
	has(t, "e2e", got.Stdout, "qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check) e2e ok\n")
	if len(posts) != 1 || !strings.HasPrefix(posts[0], "attach-files 9 ") || !strings.HasSuffix(posts[0], "/a-b-1.png") {
		t.Errorf("posted %q", posts)
	}
	for name, c := range map[string]struct {
		live  string
		stage Stage
	}{
		"the head moved":   {redSHA, Stage{}},
		"another role":     {headSHA, Stage{Role: "reviewer"}},
		"another PR":       {headSHA, Stage{PR: "8"}},
		"another dispatch": {headSHA, Stage{HeadSHA: redSHA}},
	} {
		got, posts := run(c.live, c.stage)
		equal(t, name+" posts", len(posts), 0)
		has(t, name, got.Stdout, "qa-run: e2e artifacts upload failed (exit 1)\n")
		equal(t, name+" keeps the verdict", got.Verdict, "PASS")
	}
}

func TestRedCheck(t *testing.T) {
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	check := func(red, spec string) RedCheck {
		r := newRepo(t, map[string]string{greet: red}, impl)
		got := r.engine(spec, nil).RedCheck(context.Background(), "7", "")
		equal(t, "the checkout is untouched", r.branch && r.at[r.dir] == headSHA, true)
		if !slices.ContainsFunc(r.log, func(s string) bool { return strings.HasPrefix(s, "worktree remove --force ") }) {
			t.Error("the throwaway worktree was left")
		}
		return got
	}
	got := check("check", greetSpec)
	equal(t, "ok", got.Stdout, "red-check: ok\n")
	equal(t, "ok action", got.Action(), RedContinue)
	got = check("weak", greetSpec)
	equal(t, "green at red", got.Stdout, "kind-mismatch AC1 want=same\nred-check: MISMATCH 1\n")
	equal(t, "green at red action", got.Action(), RedRevise)
	got = check("check", strings.Replace(greetSpec, "(test)", "(same: kept)", 1))
	equal(t, "red at red", got.Mismatches, []KindMismatch{{"AC1", KindTest}})

	// The same id on lines the branch adds to two files collides.
	two := map[string]string{greet: "check 'AC1 a'", "tests/test-two.sh": "check 'AC1 b'"}
	r := newRepo(t, two, impl)
	got = r.engine(strings.Replace(greetSpec, "`tests/test-greet.sh`", "`tests/test-greet.sh` `tests/test-two.sh`", 1), nil).
		RedCheck(context.Background(), "7", "")
	equal(t, "collision", got.Stdout, "id-collision AC1 file=tests/test-greet.sh\nid-collision AC1 file=tests/test-two.sh\nred-check: COLLISION 2\n")
	equal(t, "collision action", got.Action(), RedCollision)
	equal(t, "blocked spec", r.engine("no list", nil).RedCheck(context.Background(), "7", "").Action(), RedSpecFault)
	equal(t, "a ref that is a flag", r.engine(greetSpec, nil).RedCheck(context.Background(), "7", "-x").ExitCode, ExitUsage)

	twoSpec := strings.Replace(greetSpec, "`tests/test-greet.sh`", "`tests/test-greet.sh` `tests/test-two.sh`", 1)
	t.Run("AC1 a data string is no label to collide with", func(t *testing.T) {
		data := "check\nx := T{Evidence: \"AC1: go test ./p rc=0\"}\nwant := \"AC1: go test ./p rc=0\"\n"
		r := newRepo(t, map[string]string{greet: "check\nt.Run(\"AC1 x\", f)\n", "tests/test-two.sh": data}, impl)
		got := r.engine(twoSpec, nil).RedCheck(context.Background(), "7", "")
		if strings.Contains(got.Stdout, "id-collision") {
			t.Errorf("AC1 collided on fixture text: %q", got.Stdout)
		}
		equal(t, "AC1 not a collision", got.Action() == RedCollision, false)
	})
	t.Run("AC2 real duplicate labels still collide, AC10 is not AC1", func(t *testing.T) {
		spec5 := strings.ReplaceAll(twoSpec, "AC1", "AC5")
		r := newRepo(t, map[string]string{greet: "check\n{\"AC5 a row\", in, want},\n", "tests/test-two.sh": "check\nt.Run(\"AC5 b\", f)\n"}, impl)
		got := r.engine(spec5, nil).RedCheck(context.Background(), "7", "")
		has(t, "AC2 first file", got.Stdout, "id-collision AC5 file=tests/test-greet.sh\n")
		has(t, "AC2 second file", got.Stdout, "id-collision AC5 file=tests/test-two.sh\n")
		has(t, "AC2 count", got.Stdout, "red-check: COLLISION 2\n")
		r = newRepo(t, map[string]string{greet: "check\nt.Run(\"AC10 a\", f)\n", "tests/test-two.sh": "check\nt.Run(\"AC1 b\", f)\n"}, impl)
		got = r.engine(twoSpec, nil).RedCheck(context.Background(), "7", "")
		equal(t, "AC2 AC10 vs AC1", strings.Contains(got.Stdout, "id-collision"), false)
	})

	t.Run("AC7 a walk is no kind mismatch", func(t *testing.T) {
		trio := specHead + "- [ ] AC1 a (test)\n- [ ] AC2 b (test)\n- [ ] AC6 (walk) opens it. Walk: frontend/e2e/walks/example.spec.ts\n" + testLine
		r := newRepo(t, map[string]string{greet: "trio"}, map[string]string{greet: "trio", "feature.txt": "hello"})
		got := r.engine(trio, nil).RedCheck(context.Background(), "7", "")
		equal(t, "walk skipped", got.Mismatches, []KindMismatch{{"AC1", KindSame}, {"AC2", KindSame}})
		// The control: the same id as a (test) is a mismatch, so the walk kind is what spares it.
		got = r.engine(strings.Replace(trio, "(walk)", "(test)", 1), nil).RedCheck(context.Background(), "7", "")
		equal(t, "a test AC6", got.Mismatches, []KindMismatch{{"AC1", KindSame}, {"AC2", KindSame}, {"AC6", KindSame}})
	})
}

func TestLabelCheckAndPlacement(t *testing.T) {
	r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check 'AC1 x'", "feature.txt": "hello"})
	r.hook = func(call string) *GitResult {
		if strings.HasPrefix(call, "--literal-pathspecs diff --quiet") {
			return &GitResult{}
		}
		return nil
	}
	e := r.engine(greetSpec, nil)
	equal(t, "label ok", e.LabelCheck(context.Background(), "7").Stdout, "label-check: ok\n")
	equal(t, "placement ok", e.Placement(context.Background(), "7").Stdout, "placement: ok\n")
	both := strings.Replace(greetSpec, "- [ ] AC2", "- [ ] AC5 b (test)\n- [ ] AC2", 1)
	e = r.engine(both, nil)
	equal(t, "label gap", e.LabelCheck(context.Background(), "7").Stdout,
		"missing-label AC5\nlabel-check: tests/test-greet.sh: a passing line must start with: ok  AC<n>\nlabel-check: GAP 1\n")
	equal(t, "placement gap", e.Placement(context.Background(), "7").Stdout, "AC5 not-in-tests-files\nplacement: GAP 1\n")

	// A data string earns no placement credit; a name-keyed field does.
	for _, c := range []struct{ name, body, want string }{
		{"AC3 fixture text earns no credit", "check\nwant := \"AC1 greets\"\n", "AC1 not-in-tests-files\nplacement: GAP 1\n"},
		{"AC5 a name-keyed field is a label", "check\n{name: \"AC1 x\", in: 1}\n", "placement: ok\n"},
	} {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: c.body, "feature.txt": "hello"})
		r.hook = func(call string) *GitResult {
			if strings.HasPrefix(call, "--literal-pathspecs diff --quiet") {
				return &GitResult{}
			}
			return nil
		}
		equal(t, c.name, r.engine(greetSpec, nil).Placement(context.Background(), "7").Stdout, c.want)
	}
}

func TestVerifyRunnerArguments(t *testing.T) {
	source := []byte("func TestA(t *testing.T) {\n\tt.Run(\"AC1 x\", f)\n\tt.Run(\"AC12 old\", f)\n}\nfunc TestB(t *testing.T) {\n\tt.Run(\"AC2 y\", f)\n\tt.Run(\"AC3 z\", f)\n}\n")
	equal(t, "go", caseSelectors("go", []string{"AC1", "AC2", "AC3"}, nil, source),
		[]caseSelector{{"-run", "^TestA$/^AC1([^0-9]|$)"}, {"-run", "^TestB$/^(AC2|AC3)([^0-9]|$)"}})
	equal(t, "AC4 a data string selects no test", caseSelectors("go", []string{"AC1"}, nil,
		[]byte("func TestA(t *testing.T) {\n\t_ = T{Evidence: \"AC1: go test ./p rc=0\"}\n}\nfunc TestB(t *testing.T) {\n\tt.Run(\"AC1 x\", f)\n}\n")),
		[]caseSelector{{"-run", "^TestB$/^AC1([^0-9]|$)"}})
	equal(t, "out of scope runs whole", caseSelectors("go", []string{"AC1"}, map[int]bool{6: true}, source), []caseSelector(nil))
	equal(t, "js", caseSelectors("t", []string{"AC1", "AC2"}, nil, []byte("it('AC1 a')\nit('AC2 b')\n")), []caseSelector{{"-t", `\bAC1\b|\bAC2\b`}})

	r := newRepo(t, nil, map[string]string{"app/[id]/p.sh": "check", "b.sh": "x"})
	delete(r.commits[headSHA], "tests/run-tests.sh")
	r.put(r.dir, headSHA)
	e := r.engine(specHead+"- [ ] AC1 a (test)\n\n**Tests:** `app/[id]/p.sh` `b.sh` `AC1|AC2`\n", map[string]any{
		"verify": map[string]any{"commands": []any{"make lint", "npm test --"}},
		"verify.targeted_commands": []any{
			map[string]any{"match": "app/**/*.sh"},
			map[string]any{"match": "app/**/*.sh", "run": "run {file} {class} {dir}", "pass": "^done {n}$"},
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
		if cmd.Kind == CommandTargeted {
			return CommandResult{Output: []byte("done 1")}, nil
		}
		return CommandResult{}, nil
	}
	got := e.LabelCheck(context.Background(), "7")
	equal(t, "output", got.Stdout, "label-check: ok\n")
	has(t, "a malformed entry", got.Stderr, "label-check: verify.targeted_commands entry 0 skipped: needs a match and a run string\n")
	equal(t, "commands", ran, [][]string{
		{"bash", "-c", `run app/\[id\]/p.sh p app/\[id\]`},
		{"bash", "-c", `npm test -- "$@"`, "talos-qa", "b.sh", "AC1|AC2"},
	})
}

// ── Footprint, budget, audit and guards ──────────────────────────────────────

const budgetDiff = `diff --git a/tests/test-greet-1234.sh b/tests/test-greet-1234.sh
new file mode 100644
--- /dev/null
+++ b/tests/test-greet-1234.sh
@@ -0,0 +1,3 @@
+function test_a() {
+++ a line that looks like a header
+}
diff --git a/pkg/x_test.go b/pkg/x_test.go
--- a/pkg/x_test.go
+++ b/pkg/x_test.go
@@ -1,2 +1,3 @@
-func TestMoved_1801(t *testing.T) {
+func TestMoved_1801(t *testing.T) {
+func TestNew_AC2(t *testing.T) {
+	func TestIndented(t *testing.T) {
diff --git a/tests/fixtures/big.json b/tests/fixtures/big.json
new file mode 100644
--- /dev/null
+++ b/tests/fixtures/big.json
@@ -0,0 +1,2 @@
+{
+}
diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -1 +1 @@
-old
+new
`

func TestFootprintAndBudget(t *testing.T) {
	fp := ParseFootprint([]byte(budgetDiff))
	equal(t, "footprint", fp.String(), "test-lines 6\nprod-lines 1\nnew-test-file tests/test-greet-1234.sh\nnew-test-func test_a\nnew-test-func TestMoved_1801\nnew-test-func TestNew_AC2\n")
	known := func() ([]string, error) { return []string{"tests/test-greet.sh", "other/test-greet.sh"}, nil }
	over, err := BudgetRules{MaxRatio: "3", FreeLines: 5, TicketFiles: true, TicketFuncs: true}.Judge(fp, known)
	equal(t, "over", over, []string{
		"over ratio test-lines=6 prod-lines=1 max=3",
		"over ticket-file tests/test-greet-1234.sh target=tests/test-greet.sh",
		"over ticket-func TestNew_AC2 file=pkg/x_test.go",
	})
	equal(t, "over error", err, nil)
	over, _ = BudgetRules{MaxRatio: "3", FreeLines: 6}.Judge(fp, nil)
	equal(t, "within the free lines", over, []string(nil))
	over, _ = BudgetRules{MaxRatio: "0"}.Judge(fp, nil)
	equal(t, "0 is off", over, []string(nil))
	if _, err := (BudgetRules{MaxRatio: "lots"}).Judge(fp, nil); err == nil {
		t.Error("a ratio that is no number judged a diff")
	}
	specs := Footprint{NewFiles: []string{"web/e2e/new.spec.ts", "web/unit/a.spec.ts", "web/journeys/b.test.ts", "web/journeys/login.spec.ts"}}
	over, _ = BudgetRules{JourneysOnly: true, Journeys: []string{"web/journeys/login.spec.ts"}}.Judge(specs, nil)
	equal(t, "browser specs", over, []string{"over browser-spec web/e2e/new.spec.ts", "over browser-spec web/journeys/b.test.ts"})
}

func TestBudgetGate(t *testing.T) {
	comments := func(author, body string) string {
		raw, _ := json.Marshal(map[string]any{"comments": []any{map[string]any{"author": map[string]any{"login": author}, "body": body}}})
		return string(raw)
	}
	gate := func(over map[string]reply) BudgetDecision {
		c := &fakeClient{replies: map[string]reply{
			"pr-head 9": {out: headSHA}, "diff-pr 9 --git": {out: budgetDiff}, "current-user": {out: "bot\n"},
			"view-pr 9": {out: `{"labels": [{"name": "big-tests"}]}`}, "view-issue 7": {out: `{"labels": ["x"]}`},
			"read-comments 9": {out: `{"comments": []}`}, "read-comments 7": {out: `{"comments": []}`}}}
		for k, v := range over {
			c.replies[k] = v
		}
		e := &Engine{Client: c, Config: config(map[string]any{
			"tests.budget.free_test_lines": 0, "tests.budget.forbid_ticket_named_files": false,
			"tests.budget.override_label": "big-tests", "markers.trusted_authors": []any{"owner"}})}
		return e.BudgetGate(context.Background(), "9", "7")
	}
	first := gate(nil)
	equal(t, "first time", first.Outcome, BudgetFixRound)
	equal(t, "the label alone is not enough", len(first.Over), 2)
	has(t, "the comment counts the round", first.Comment, budgetMark)
	justified := "tests-justified: a whole new parser \n\n---\n_Generated by [Claude Code](https://claude.ai/code)_"
	got := gate(map[string]reply{"read-comments 7": {out: comments("owner", justified)}})
	equal(t, "justified", []string{string(got.Outcome), got.Reason, got.Head}, []string{"justified", "a whole new parser", headSHA})
	equal(t, "a stranger's reason", gate(map[string]reply{"read-comments 9": {out: comments("stranger", justified)}}).Outcome, BudgetFixRound)
	equal(t, "a stranger's marker", gate(map[string]reply{"read-comments 9": {out: comments("stranger", budgetMark)}}).Outcome, BudgetFixRound)
	equal(t, "second time", gate(map[string]reply{"read-comments 9": {out: comments("bot", "x\n"+budgetMark)}}).Outcome, BudgetBlock)
	equal(t, "unreadable comments", gate(map[string]reply{"read-comments 9": {out: "<html>"}}).Outcome, BudgetUnavailable)
	equal(t, "unreadable diff", gate(map[string]reply{"diff-pr 9 --git": {err: exitError(7)}}).Outcome, BudgetUnavailable)
	equal(t, "no head", gate(map[string]reply{"pr-head 9": {}}).Reason, "head-unresolved")
	equal(t, "within", gate(map[string]reply{"diff-pr 9 --git": {}}).Outcome, BudgetWithin)
}

func TestAuditAndCleanup(t *testing.T) {
	files := []TreeFile{
		{"tests/test-lease-expiry.sh", []byte("a\nb")},
		{"tests/test-lease-1801.sh", []byte("function test_x() {\n}\n")},
		{"tests/test-1900.sh", nil},
		{"web/login-2210.spec.ts", []byte("x\n")},
		{"pkg/dial_386_test.go", []byte("func TestIssue_1234(t *testing.T) {\n")},
		{"pkg/dial_1234_linux_test.go", []byte("\n")},
		{"tests/fixtures/test-9999.sh", []byte("p\n")},
		{"tests/bin.sh", []byte("\x00")},
		{"main.go", []byte("1\n2\n3")},
	}
	a := AuditTree(slices.Values(files))
	equal(t, "audit", a.String(), "test-files 6\ntest-lines 7\nprod-lines 3\nratio 2.33\n"+
		"ticket-file tests/test-1900.sh target=new:tests/test-uncategorized.sh\n"+
		"ticket-file web/login-2210.spec.ts target=new:web/login.spec.ts\n"+
		"ticket-file pkg/dial_1234_linux_test.go target=pkg/dial_386_test.go\n"+
		"ticket-file tests/test-lease-1801.sh target=tests/test-lease-expiry.sh\n"+
		"ticket-func pkg/dial_386_test.go TestIssue_1234\n")
	equal(t, "a name that would gain a constraint", FoldTarget("pkg/x_linux_1234_test.go", nil), "new:pkg/x_linux_cases_test.go")

	title, body := CleanupIssue(FoldGroup{"new:web/login.spec.ts", []string{"web/login-1.spec.ts", "web/login-2.spec.ts"}})
	equal(t, "title", title, "test suite cleanup: fold 2 ticket-named test files into new:web/login.spec.ts")
	has(t, "body", body, "\n- web/login-1.spec.ts\n- web/login-2.spec.ts\n\n**Tests:** web/login.spec.ts\n\n- [ ] AC1 (prose: ")
	open, err := openCleanups([]byte(`[{"number": 12, "body": "x\n<!-- talos:test-audit target=new:web/login.spec.ts -->"}]`))
	equal(t, "open", open, map[string]string{"new:web/login.spec.ts": "12"})
	equal(t, "open error", err, nil)
	if _, err := openCleanups([]byte(`{}`)); err == nil {
		t.Error("an unreadable issue list read as no open issue")
	}
}

func TestGuardTests(t *testing.T) {
	files := []TreeFile{
		{"b/walk_test.go", []byte("filepath.WalkDir(root, f)\n")},
		{"a/test-glob.sh", []byte("for f in scripts/*.sh; do\n")},
		{"a/test-find.sh", []byte("find . -name x | while read -r f; do\n")},
		{"a/test-plain.sh", []byte("for x in a b c; do\n")},
		{"a/walk.go", []byte("filepath.Walk(root, f)\n")},
	}
	equal(t, "guards", GuardTests(slices.Values(files)), []string{"a/test-find.sh", "a/test-glob.sh", "b/walk_test.go"})
	if VerifyRefusal("qa", false, false) == "" || VerifyRefusal("developer", true, true) == "" {
		t.Error("a call the verify command refuses was let through")
	}
	equal(t, "allowed", VerifyRefusal("qa", true, false)+VerifyRefusal("qa", false, true)+VerifyRefusal("", false, false), "")
}

func TestVerbs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("spec.md", "- [ ] AC1 greets (test)\n- [ ] AC2 keeps (same)\n")
	write("run.out", okGreet)
	e := &Engine{Dir: dir}
	for _, c := range []struct {
		args, stdin, want string
		code              int
	}{
		{"ids spec.md", "", "AC1 test\nAC2 same\n", 0},
		{"ids run.out", "", "", 1},
		{"ids none.md", "", "", 1},
		{"marker-rows -", "text", "", 0},
		{"map run.out --spec spec.md", "", "AC1 pass\nAC2 missing\n", 0},
		{"map run.out --pass-re (", "", "", 2},
		{"map run.out --spec", "", "", 2},
		{"report --spec spec.md --red run.out --head run.out --red-sha abcdef12", "", "AC1 FAIL vacuous (green at red@abcdef12)\nAC2 FAIL same red=missing head=missing\n", 1},
		{"report --spec spec.md --red run.out --head run.out --red-sha xyz", "", "", 2},
		{"spec-check -", "", "", 2},
		{"spec-check --document", `{"body": ""}`, "spec-check: refused criteria-missing: no criteria checklist (write each criterion as `- [ ] AC1 (test) <criterion>`)\n", 1},
		{"spec-check --document", "not json", "", 2},
		{"spec-check none.md", "", "", 2},
		{"spec-usable 7 none.json", "", "spec-usable: BLOCKED spec: unreadable for issue #7\n", 4},
		{"test-audit --max 3", "", "", 2},
		{"nope", "", "", 2},
	} {
		got := e.Verb(context.Background(), strings.Fields(c.args), []byte(c.stdin))
		equal(t, c.args, got.Stdout, c.want)
		equal(t, c.args+" exit", got.ExitCode, c.code)
	}
}

// ── targeted evidence is credited per Tests: file ────────────────────────────

const (
	dashTest  = "internal/dashboard/page_test.go"
	sideTest  = "internal/dashboard/side_test.go"
	orderTest = "internal/releasecheck/order_test.go"
)

// goPass and goFail are `go test -count=1 -v` result lines of a subtest.
func goPass(top, sub string) string {
	return "=== RUN   " + top + "\n--- PASS: " + top + " (0.00s)\n    --- PASS: " + top + "/" + sub + " (0.00s)\n"
}

func goFail(top, sub string) string {
	return "--- FAIL: " + top + " (0.00s)\n    --- FAIL: " + top + "/" + sub + " (0.00s)\nFAIL\nFAIL\tmod/internal/dashboard\t0.01s\n"
}

const goBuildFailed = "# mod/internal/dashboard\nundefined: releaseWait\nFAIL\tmod/internal/dashboard [build failed]\n"

// repoTargetedCommands is the verify.targeted_commands list of the repo's own
// talos.pipeline.json, so the fixture runs the entry QA really selects.
func repoTargetedCommands(t *testing.T) []any {
	t.Helper()
	raw, err := os.ReadFile("../../talos.pipeline.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Verify struct {
			Targeted []any `json:"targeted_commands"`
		} `json:"verify"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || len(cfg.Verify.Targeted) == 0 {
		t.Fatalf("talos.pipeline.json verify.targeted_commands: %v (%d entries)", err, len(cfg.Verify.Targeted))
	}
	return cfg.Verify.Targeted
}

// targetedQA runs qa-run on a two-package Go fixture whose Tests: files are run
// by the documented go entry; play answers each package's `go test -v`.
func targetedQA(t *testing.T, criteria string, play func(dir, pkg string) string) QARun {
	t.Helper()
	files := map[string]string{
		dashTest:  "func TestReleaseCheckIsJoinable(t *testing.T) {}\n",
		sideTest:  "func TestSibling(t *testing.T) {}\n",
		orderTest: "func TestVersionOrder(t *testing.T) {}\nfunc TestRequestIsPublicAndPlain(t *testing.T) {}\n",
	}
	r := newRepo(t, files, map[string]string{dashTest: files[dashTest], sideTest: files[sideTest], orderTest: files[orderTest], "feature.txt": "hello"})
	r.touched = dashTest + "\n" + sideTest + "\n" + orderTest + "\n"
	e := r.engine(specHead+criteria+"\n**Tests:** `"+dashTest+"` `"+orderTest+"`\n", map[string]any{
		"verify.targeted_commands": repoTargetedCommands(t),
	})
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind != CommandTargeted {
			return r.run(ctx, cmd)
		}
		pkg := "releasecheck"
		if strings.Contains(cmd.Argv[2], "dashboard") {
			pkg = "dashboard"
		}
		return CommandResult{Output: []byte(play(r.at[cmd.Dir], pkg))}, nil
	}
	return qa(e, "")
}

func TestQARunTargetedEvidencePerFile(t *testing.T) {
	const one = "- [ ] AC1 the wait covers the page load (test) in `" + dashTest + "`\n- [ ] AC2 requests stay plain (covered: TestRequestIsPublicAndPlain)\n"
	order := goPass("TestVersionOrder", "AC1_old_order") + goPass("TestRequestIsPublicAndPlain", "plain")
	dash := func(red, head string) func(dir, pkg string) string {
		return func(dir, pkg string) string {
			switch {
			case pkg == "releasecheck":
				return order
			case dir == headSHA:
				return head
			}
			return red
		}
	}
	own := goPass("TestReleaseCheckIsJoinable", "AC1_the_wait")
	ownRed := goFail("TestReleaseCheckIsJoinable", "AC1_the_wait")

	t.Run("AC1 an unrelated package's passing AC1 is no credit", func(t *testing.T) {
		got := targetedQA(t, one, dash(goBuildFailed, own))
		lacks(t, "vacuous", got.Stdout, "vacuous")
		lacks(t, "red proof", got.Stdout, "AC1 red@")
	})
	t.Run("AC1 a real red then green is proof", func(t *testing.T) {
		got := targetedQA(t, one, dash(ownRed, own))
		has(t, "proof", got.Stdout, "AC1 red@11111111 green@head\n")
	})
	t.Run("AC1 the named file green at red is vacuous", func(t *testing.T) {
		got := targetedQA(t, one, dash(own, own))
		has(t, "vacuous", got.Stdout, "AC1 FAIL vacuous (green at red@11111111)\n")
	})
	t.Run("AC2 a build failure at red reads compile-only", func(t *testing.T) {
		got := targetedQA(t, one, dash(goBuildFailed, own))
		has(t, "compile-only", got.Stdout, "AC1 green@head (red: compile-only)\n")
		lacks(t, "missing", got.Stdout, "(red: missing)")
	})
	t.Run("AC2 no result and no build failure stays missing", func(t *testing.T) {
		got := targetedQA(t, one, dash("ok\tmod\t0.01s\n", own))
		has(t, "missing", got.Stdout, "AC1 green@head (red: missing)\n")
	})
	t.Run("AC3 a sibling file's top-level test is not credited", func(t *testing.T) {
		sibling := goPass("TestSibling", "AC1_other")
		got := targetedQA(t, one, dash(sibling, sibling+own))
		lacks(t, "vacuous", got.Stdout, "vacuous")
		has(t, "missing", got.Stdout, "AC1 green@head (red: missing)\n")
	})
	t.Run("AC4 an unnamed id reported by two files is not credited", func(t *testing.T) {
		got := targetedQA(t, "- [ ] AC1 the wait (test)\n", dash(ownRed, own))
		has(t, "head", got.Stdout, "AC1 FAIL head=missing red=missing\n")
		has(t, "diagnostic", got.Stdout, "qa-run: AC1 is reported by 2 Tests: files ("+dashTest+", "+orderTest+"); name its file in the criterion\n")
	})
	t.Run("AC4 an unnamed id reported by one file is credited", func(t *testing.T) {
		only := func(dir, pkg string) string {
			if pkg == "releasecheck" {
				return goPass("TestRequestIsPublicAndPlain", "plain")
			}
			return dash(ownRed, own)(dir, pkg)
		}
		got := targetedQA(t, "- [ ] AC1 the wait (test)\n", only)
		has(t, "proof", got.Stdout, "AC1 red@11111111 green@head\n")
		lacks(t, "diagnostic", got.Stdout, "is reported by")
	})
	t.Run("AC5 a covered criterion stays mandatory", func(t *testing.T) {
		for _, c := range []struct{ name, order, want string }{
			{"passing", order, "AC2 PASS covered green@head\n"},
			{"failing", goFail("TestRequestIsPublicAndPlain", "plain"), "AC2 FAIL covered head=fail"},
			{"absent", goPass("TestVersionOrder", "AC1_old_order"), "AC2 FAIL covered head=missing"},
		} {
			got := targetedQA(t, one, func(dir, pkg string) string {
				if pkg == "releasecheck" {
					return c.order
				}
				return dash(ownRed, own)(dir, pkg)
			})
			has(t, c.name, got.Stdout, c.want)
		}
	})
}

// AC7 runs the checked-in go entry through a real `go test` in a disposable
// module whose two packages both hold an AC1 subtest.
func TestQARunTargetedEvidenceRealGo(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain")
	}
	const aTest, bTest = "a/a_test.go", "b/b_test.go"
	// The test files are the same at red and head; only a/a.go differs.
	aSrc := "package a\n\nimport \"testing\"\n\nfunc TestCase(t *testing.T) {\n\tt.Run(\"AC1_case\", func(t *testing.T) {\n\t\tif !Right() {\n\t\t\tt.Fatal(\"wrong\")\n\t\t}\n\t})\n}\n"
	bOK := "package b\n\nimport \"testing\"\n\nfunc TestCase(t *testing.T) {\n\tt.Run(\"AC1_case\", func(t *testing.T) {})\n}\n"
	mod := "module scratch\n\ngo 1.21\n"
	impl := func(ok string) string { return "package a\n\nfunc Right() bool { return " + ok + " }\n" }
	run := func(t *testing.T, red, head map[string]string) QARun {
		t.Helper()
		with := func(over map[string]string) map[string]string {
			all := map[string]string{"go.mod": mod, aTest: aSrc, bTest: bOK}
			for k, v := range over {
				all[k] = v
			}
			return all
		}
		r := newRepo(t, with(red), with(head))
		r.touched = aTest + "\n"
		e := r.engine(specHead+"- [ ] AC1 a is right (test) in `"+aTest+"`\n\n**Tests:** `"+aTest+"` `"+bTest+"`\n",
			map[string]any{"verify.targeted_commands": repoTargetedCommands(t)})
		e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
			if cmd.Kind != CommandTargeted {
				return r.run(ctx, cmd)
			}
			c := exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...)
			c.Dir = cmd.Dir
			c.Env = append(os.Environ(), "GOWORK=off")
			out, _ := c.CombinedOutput()
			return CommandResult{Output: out}, nil
		}
		return qa(e, "")
	}
	fixed := map[string]string{"a/a.go": impl("true"), "feature.txt": "x"}
	t.Run("AC1 a failing case in the named package is red, the other package's pass is not credited", func(t *testing.T) {
		has(t, "proof", run(t, map[string]string{"a/a.go": impl("false")}, fixed).Stdout, "AC1 red@11111111 green@head\n")
	})
	t.Run("AC1 the named package green at red is vacuous", func(t *testing.T) {
		green := map[string]string{"a/a.go": impl("true")}
		has(t, "vacuous", run(t, green, fixed).Stdout, "AC1 FAIL vacuous (green at red@11111111)\n")
	})
	t.Run("AC2 a package that does not build at red is compile-only", func(t *testing.T) {
		got := run(t, map[string]string{}, fixed).Stdout
		has(t, "compile-only", got, "AC1 green@head (red: compile-only)\n")
		lacks(t, "red proof", got, "AC1 red@")
	})
}

// #1787 AC2: a Talos worktree of an earlier stage still holds the PR branch, so
// `checkout-pr` cannot fetch into it. The provider's failure carries no git text
// (only an exit status), so the held branch is read from the worktree list and
// qa-run detaches at the PR head instead of ending "could not check out the PR".
func TestQARunChecksOutWhenAWorktreeHoldsThePRBranch1787(t *testing.T) {
	t.Run("AC2 local worktree with bare provider exit", func(t *testing.T) {
		repo := t.TempDir()
		owner := filepath.Join(t.TempDir(), "owner")
		for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY"} {
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
		t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		git := func(dir string, args ...string) string {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("git %v in %s: %v", args, dir, err)
			}
			return strings.TrimSpace(string(out))
		}
		git(repo, "init", "-q", "-b", "main")
		git(repo, "config", "user.name", "QA")
		git(repo, "config", "user.email", "qa@example.invalid")
		git(repo, "commit", "-q", "--allow-empty", "-m", "base")
		git(repo, "worktree", "add", "-q", "-b", "feat/greet", owner)
		git(owner, "commit", "-q", "--allow-empty", "-m", "feature")
		head := git(owner, "rev-parse", "HEAD")

		e := &Engine{
			Dir: repo,
			Client: &fakeClient{replies: map[string]reply{
				"checkout-pr 9": {err: exitError(1)},
				"pr-head-ref 9": {out: "feat/greet\n"},
				"pr-head 9":     {out: head + "\n"},
			}},
			Git: func(ctx context.Context, dir string, args []string) (GitResult, error) {
				cmd := exec.CommandContext(ctx, "git", args...)
				cmd.Dir = dir
				out, err := cmd.Output()
				if exit, ok := err.(*exec.ExitError); ok {
					return GitResult{Stdout: out, Stderr: exit.Stderr, ExitCode: exit.ExitCode()}, nil
				}
				return GitResult{Stdout: out}, err
			},
		}
		// Inspect the checkout before qa-run restores its starting branch.
		q := &qaRun{
			job: &job{Engine: e, ctx: context.Background(), verb: "qa-run"},
			req: QARunRequest{PR: "9"},
		}
		if !q.enter() {
			t.Fatal("could not enter local repository")
		}
		if code, ok := q.checkout(); !ok || code != ExitOK {
			t.Fatalf("qa-run checkout failed: %s", q.transcript(code).Stdout)
		}
		equal(t, "QA branch", git(repo, "branch", "--show-current"), "")
		equal(t, "QA head", git(repo, "rev-parse", "HEAD"), head)
		equal(t, "owner branch", git(owner, "branch", "--show-current"), "feat/greet")
	})

	const held = "worktree /elsewhere\nHEAD " + headSHA + "\nbranch refs/heads/feat/greet\n"
	for _, tc := range []struct {
		name   string
		err    error
		list   string
		detach bool
	}{
		{"AC2 a bare exit status", exitError(1), held, true},
		{"AC2 git's own message", errors.New("fatal: refusing to fetch into branch 'refs/heads/feat/greet' checked out at '/elsewhere'"), held, true},
		{"AC2 no worktree holds it", exitError(1), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
			e := r.engine(greetSpec, nil)
			e.Client.(*fakeClient).replies["checkout-pr 9"] = reply{err: tc.err}
			e.Client.(*fakeClient).replies["pr-head-ref 9"] = reply{out: "feat/greet\n"}
			r.hook = func(call string) *GitResult {
				if call == "worktree list --porcelain" {
					return &GitResult{Stdout: []byte(tc.list)}
				}
				// Back to the detached head after the red run, as git checkout <sha> does.
				if call == "checkout -q "+headSHA {
					r.put(r.dir, headSHA)
					return &GitResult{}
				}
				if call == "fetch -q origin feat/greet" {
					return &GitResult{}
				}
				return nil
			}
			got := qa(e, "")
			if !tc.detach {
				has(t, "blocked", got.Stdout, "qa-run: verdict FAIL could not check out the PR\n")
				equal(t, "exit", got.ExitCode, ExitFail)
				return
			}
			has(t, "detached", got.Stdout, "qa-run: PR #9's branch is held by another worktree; running detached at 22222222\n")
			has(t, "red then green", got.Stdout, strings.Fields(okGreet)[1]+" red@11111111 green@head\n")
			equal(t, "exit", got.ExitCode, ExitOK)
		})
	}
}
