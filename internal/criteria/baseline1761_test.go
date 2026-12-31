package criteria

import (
	"strings"
	"testing"
)

// correctedRepo has a baseline correction commit after the red commit: its
// greet test is fix, and its message names whom it corrects.
func correctedRepo(t *testing.T, red, fix string, names string, changed string) *fakeRepo {
	t.Helper()
	r := newRepo(t, map[string]string{greet: red}, map[string]string{greet: "check", "feature.txt": "hello"})
	r.commits[fixSHA] = map[string]string{"README.md": "base\n", "tests/run-tests.sh": "runner\n", greet: fix}
	r.fixLog = fixSHA + " " + names + "\n" + headSHA + " \n"
	r.fixed = changed
	r.line = fixSHA + "\n" + headSHA + "\n"
	r.parents = fixSHA + " " + redSHA + "\n"
	return r
}

// #1761: a red commit whose own test files cannot run is an unusable baseline,
// told apart from a real failure; a later tests-only commit corrects it, with no
// history rewrite, only once the run proves the baseline broken, and the
// corrected baseline must then prove red and green itself.
func TestUnusableBaseline1761(t *testing.T) {
	const unusable = "qa-run: verdict FAIL red commit 11111111 unusable (its test files error at the red commit and at the head)\n"

	t.Run("a broken fixture is an unusable baseline, also with an acknowledgement", func(t *testing.T) {
		for _, ack := range []string{"", "fixed the fixture"} {
			r := newRepo(t, map[string]string{greet: "broken"}, map[string]string{greet: "check", "feature.txt": "hello"})
			got := qa(r.engine(greetSpec, nil), ack)
			has(t, "reason", got.Stdout, unusable)
			has(t, "how to correct", got.Stdout, "with the trailer Talos-Red-Correction: "+redSHA+"\n")
			lacks(t, "not a generic frozen failure", got.Stdout, "frozen run exited")
			has(t, "its own result line", got.Results, "red-unusable red@11111111\n")
			equal(t, "verdict", got.Verdict, "FAIL")
			equal(t, "exit", got.ExitCode, ExitFail)
		}
	})
	t.Run("a valid failing test is proven", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "proof", got.Stdout, "AC1 red@11111111 green@head\n")
		lacks(t, "no fault", got.Results, "red-unusable")
		equal(t, "verdict", got.Verdict, "PASS")
	})
	t.Run("a red test that ran but errors at the head is the developer's", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "renamed"}, map[string]string{greet: "check", "feature.txt": "hello renamed"})
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "reason", got.Stdout, "qa-run: verdict FAIL frozen run exited 2\n")
		lacks(t, "not unusable", got.Stdout, "unusable")
		lacks(t, "no fault line", got.Results, "red-unusable")
		equal(t, "verdict", got.Verdict, "FAIL")
	})
	t.Run("a correction of a broken baseline recovers it", func(t *testing.T) {
		r := correctedRepo(t, "broken", "check", redSHA, greet+"\n")
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "audited", got.Stdout, "note: red commit 11111111 unusable (its test files error at the red commit and at the head); baseline corrected by cccccccc\n")
		has(t, "proved on the corrected files", got.Stdout, "AC1 red@11111111 green@head\n")
		equal(t, "verdict", got.Verdict, "PASS")
		for _, line := range r.log {
			if strings.HasPrefix(line, "--literal-pathspecs checkout -q "+fixSHA+" -- "+greet) {
				return
			}
		}
		t.Errorf("the red tree never took the corrected file: %q", r.log)
	})
	t.Run("a corrected baseline must still prove red", func(t *testing.T) {
		r := correctedRepo(t, "broken", "weak", redSHA, greet+"\n")
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "vacuous", got.Stdout, "AC1 FAIL vacuous (green at red@11111111)\n")
		equal(t, "verdict", got.Verdict, "FAIL")
	})
	t.Run("a correction that is broken too stays unusable", func(t *testing.T) {
		r := correctedRepo(t, "broken", "still broken", redSHA, greet+"\n")
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "reason", got.Stdout, unusable)
		has(t, "a new fault line", got.Results, "red-unusable red@11111111 corrected@cccccccc\n")
		equal(t, "verdict", got.Verdict, "FAIL")
	})
	for _, tc := range []struct{ name, red, names, changed, why string }{
		{"a correction never replaces a red test that ran", "check", redSHA, greet + "\n",
			"baseline correction cccccccc refused: this run did not prove the red commit 11111111 unusable"},
		{"a correction changes only the red commit's test files", "broken", redSHA, greet + "\nfeature.txt\n",
			"baseline correction cccccccc refused: it changes feature.txt, not a test file of the red commit 11111111"},
		{"a correction of another test file", "broken", redSHA, "tests/test-other.sh\n",
			"baseline correction cccccccc refused: it changes tests/test-other.sh, not a test file of the red commit 11111111"},
		{"a correction never drops a red test file", "broken", redSHA, "D\t" + greet + "\n",
			"baseline correction cccccccc refused: it drops tests/test-greet.sh, a test file of the red commit 11111111"},
		{"a correction never retypes a red test file", "broken", redSHA, "T\t" + greet + "\n",
			"baseline correction cccccccc refused: it does not edit tests/test-greet.sh in place"},
		// Another fixture errors beside a real failed assertion: real evidence,
		// so the baseline works and nothing may replace it.
		{"a correction never replaces a real failure beside an erroring fixture", "mixed", redSHA, greet + "\n",
			"baseline correction cccccccc refused: this run did not prove the red commit 11111111 unusable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := correctedRepo(t, tc.red, "weak", tc.names, tc.changed)
			got := qa(r.engine(greetSpec, nil), "")
			has(t, "refused", got.Stdout, "qa-run: verdict FAIL "+tc.why+"\n")
			equal(t, "verdict", got.Verdict, "FAIL")
		})
	}
	t.Run("a correction off the branch's own line after red is refused", func(t *testing.T) {
		for name, fix := range map[string]func(*fakeRepo){
			"side branch": func(r *fakeRepo) { r.line = headSHA + "\n" },
			"merge":       func(r *fakeRepo) { r.parents = fixSHA + " " + redSHA + " " + baseSHA + "\n" },
		} {
			r := correctedRepo(t, "broken", "check", redSHA, greet+"\n")
			fix(r)
			got := qa(r.engine(greetSpec, nil), "")
			want := map[string]string{
				"side branch": "it is not on the branch's own history after the red commit 11111111",
				"merge":       "it is a merge commit",
			}[name]
			has(t, name, got.Stdout, "qa-run: verdict FAIL baseline correction cccccccc refused: "+want+"\n")
			equal(t, name+" verdict", got.Verdict, "FAIL")
		}
	})
	t.Run("an erroring fixture beside a real failure is the developer's, not unusable", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "mixed"}, map[string]string{greet: "check", "feature.txt": "hello"})
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "reason", got.Stdout, "qa-run: verdict FAIL frozen run exited 2\n")
		lacks(t, "not unusable", got.Stdout, "unusable")
		lacks(t, "no fault line", got.Results, "red-unusable")
	})
	t.Run("a trailer that names another commit corrects nothing", func(t *testing.T) {
		r := correctedRepo(t, "broken", "check", baseSHA, greet+"\n")
		got := qa(r.engine(greetSpec, nil), "")
		has(t, "reason", got.Stdout, unusable)
		lacks(t, "no correction", got.Stdout, "corrected by")
	})
}

// #1761: only a red run with no assertion evidence at all is broken; an error
// line never outweighs a failed case or a criterion's result beside it.
func TestBaselineBrokenNeedsNoEvidence1761(t *testing.T) {
	table := ParseCriteria([]byte(greetSpec))
	for _, tc := range []struct {
		name, red string
		want      bool
	}{
		{"errors only", "ERROR collecting tests/test_greet.py: no such column\n", true},
		{"no result at all", "collected 0 items\n", true},
		{"empty output proves nothing", "\n", false},
		{"pytest error beside a failed assertion", "ERROR tests/test_db.py::test_setup - fixture 'db' not found\nFAILED tests/test_greet.py::test_hello - assert 'hi' == 'hello'\n", false},
		{"go error beside a failed case", "ERROR fixture loader\n--- FAIL: TestGreet (0.00s)\n", false},
		{"error beside a criterion failure", "ERROR collecting tests/fixture-other.sh\nFAIL  AC1 greet prints hello\n", false},
		{"error beside a criterion pass", "ERROR collecting tests/fixture-other.sh\n  ok  AC1 greet prints hello\n", false},
	} {
		equal(t, tc.name, baselineBroken(table, []byte(tc.red)), tc.want)
	}
}
