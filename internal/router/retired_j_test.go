package router

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// test-reference-reasons-documented.sh: every stop reason of `talos run` (the
// driver's `# run-reasons:` line) and of the docs gate (`# docs-gate-reasons:`)
// that the native program still emits has a row in docs/reference.md whose
// first code span is the reason (or starts with it, or carries reason=<it>)
// and whose action column is not empty; the docs-gate rows are those of the
// "Stale approvals" section. The queue still reports scripts-missing, but
// the native docs gate requires neither shell scripts nor Python.
func TestRetiredJ_StopReasonsAreDocumented(t *testing.T) {
	const run = "qa-comment-missing usage unknown-role unknown-pr dispatch-failed ready-pr-failed draft-unverified qa-fail-unchanged-head " +
		"spec-unusable fix-round-unchanged-head head-unresolved stop-requested checkout-return-failed iterations-exhausted stage-blocked " +
		"provider-failed merge-failed state-unavailable scripts-missing python-missing scratch-unavailable config-unreadable config-invalid " +
		"map-failed worktree-unavailable same-verdict-same-head verify-timeout qa-flaky config-mutated environment issue-closed duplicate-pr " +
		"ci-still-red config-base-unfetchable config-base-mismatch test-budget identity-refused identity-unavailable budget-unknown " +
		"budget-exceeded non-converging work-unsaved quota-resume-unread docs-work-unpushed label-failed required-check-missing aborted " +
		"control-unavailable issue-already-running admission-failed blocked lease-unavailable"
	const docsGate = "usage scratch-unavailable config-unreadable config-invalid state-unavailable stamp-failed done-failed"
	var native strings.Builder
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join("..", "..", dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path)
			native.Write(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	emitted := func(reason string) bool {
		src := native.String()
		return strings.Contains(src, `"`+reason+`"`) || strings.Contains(src, "reason="+reason)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	var all, stale []string
	section := ""
	for _, line := range strings.Split(string(doc), "\n") {
		if strings.HasPrefix(line, "### ") {
			section = line
		}
		if strings.HasPrefix(line, "| `") {
			all = append(all, line)
			if strings.HasPrefix(section, "### Stale approvals") {
				stale = append(stale, line)
			}
		}
	}
	documented := func(reason string, rows []string) bool {
		for _, line := range rows {
			cells := strings.Split(line, "|")
			if len(cells) < 4 || strings.TrimSpace(cells[2]) == "" {
				continue
			}
			span := strings.TrimPrefix(strings.TrimSpace(cells[1]), "`")
			span, _, _ = strings.Cut(span, "`")
			if span == reason || strings.HasPrefix(span, reason+" ") || slices.Contains(strings.Fields(span), "reason="+reason) {
				return true
			}
		}
		return false
	}
	checked := 0
	for _, list := range []struct {
		name, reasons string
		rows          []string
	}{{"run", run, all}, {"docs-gate", docsGate, stale}} {
		for _, reason := range strings.Fields(list.reasons) {
			if !emitted(reason) {
				continue
			}
			checked++
			if !documented(reason, list.rows) {
				t.Errorf("%s stop reason %q has no row with an action in docs/reference.md", list.name, reason)
			}
		}
	}
	if checked < 30 {
		t.Fatalf("only %d reasons are still emitted: the native source walk is broken", checked)
	}
}

// jCriteria answers spec-usable with one exit code and counts the calls.
type jCriteria struct {
	code  int
	calls *int
}

func (c jCriteria) SpecUsable(context.Context, int, []byte, bool) (int, string, error) {
	*c.calls++
	return c.code, "spec-usable: BLOCKED spec: no Tests: line\n", nil
}
func (c jCriteria) SpecCheck(context.Context, string) (int, string, error) { return 0, "", nil }

// test-pm-skip-spec-usable-1130.sh: with roles.pm_skip_when_spec_present the
// PM is skipped only when has-spec exits 0 AND spec-usable exits 0. Any other
// spec-usable answer dispatches the PM and is no stop; has-spec 1 and the
// toggle off dispatch the PM without consulting spec-usable.
func TestRetiredJ_PMSkipNeedsAUsableSpec(t *testing.T) {
	route := func(hasSpec string, pmSkip bool, code int) (string, int, *fakeProvider) {
		t.Helper()
		f := provider(nil, map[string]string{
			"view-issue.json": asJSON(row{"labels": []string{ConfirmedLabel}}), "has-spec.rc": hasSpec, "read-attempt.json": "stage= count=0 total=0\n",
			"view-issue.3.spec.json": asJSON(row{"comments": []row{{"body": "auth"}}}),
		})
		calls := 0
		r := &Router{Policy: policyOf(t, `{"pipeline": {"stages": ["pm", "developer"]}}`), Reads: f.reads(), Options: RouteOptions{
			Issue: 3, MaxParallel: 1, PMSkip: pmSkip, Criteria: jCriteria{code, &calls}, RiskAreas: []string{"auth"},
			Roles: []string{StageValidator, StagePlanner, StagePM, StageDesigner},
		}}
		got, err := r.IssueSide(context.Background(), &State{Queued: []int{3}})
		return answer(t, got, err), calls, f
	}
	if got, calls, _ := route("0", true, 0); got != "action=dispatch stage=developer issue=3" || calls != 1 {
		t.Errorf("a usable spec: %s, %d spec-usable calls", got, calls)
	}
	for _, code := range []int{1, 2, 4} {
		if got, calls, _ := route("0", true, code); got != "action=dispatch stage=pm issue=3" || calls != 1 {
			t.Errorf("spec-usable %s: %s, %d calls", strconv.Itoa(code), got, calls)
		}
	}
	if got, calls, _ := route("1", true, 0); got != "action=dispatch stage=pm issue=3" || calls != 0 {
		t.Errorf("no spec: %s, %d spec-usable calls", got, calls)
	}
	if got, calls, f := route("0", false, 0); got != "action=dispatch stage=pm issue=3" || calls != 0 || f.count("has-spec") != 0 {
		t.Errorf("the toggle off: %s, %d spec-usable calls, %q", got, calls, f.calls)
	}
}

// test-qa-draft-ready.sh AC2 (#1002): a draft PR that misses only QA is
// marked ready (stage ready) when its approvals are current, but one stale
// approval sends it to that stage instead, so it is neither marked ready nor
// handed to QA.
func TestRetiredJ_DraftWithAStaleApprovalGoesToThatStage(t *testing.T) {
	const every = "qa,docs,reviewer,security,adversarial"
	const noQA = "docs:done,review:approved,security:approved,adversarial:approved"
	stageCase{name: "current approvals", labels: noQA, roles: every, draft: true, want: PRReady}.check(t)
	stageCase{name: "a stale reviewer approval", labels: noQA, roles: every, draft: true, want: StageReviewer, files: map[string]string{
		"check-approval-sha.7.stale-list.rc":   "1",
		"check-approval-sha.7.stale-list.json": "stale role=reviewer label=review:approved\n",
	}}.check(t)
}

// test-pm-design-review.sh: a PM decision approves only the revision it was
// shown, on one line. A verdict with a second line is refused, and editing
// only the criteria between prompt and done changes the revision, so the old
// verdict is stale and the design awaits a new review.
func TestRetiredJ_PMDecisionIsOneLineForTheLiveRevision(t *testing.T) {
	d := newDesignIssue("session")
	gate := func() DesignGate {
		t.Helper()
		g, err := PMDesignGate([]byte(d.json()), nil)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	g := gate()
	if g.State != DesignAwaitsReview {
		t.Fatalf("a new design: %s", g.State)
	}
	if _, err := g.PMDecision(22, []byte("APPROVED "+g.SHA+": looks good\nextra verdict")); err == nil {
		t.Error("a multiline verdict approved the design")
	}
	if note, err := g.PMDecision(22, []byte("APPROVED "+g.SHA+": looks good")); err != nil || !strings.Contains(string(note), "revision="+g.SHA) {
		t.Fatalf("the control: one line for the live revision: %q %v", note, err)
	}

	d.specs[0]["body"] = strings.Replace(designSpec, "a valid login", "a verified login", 1) + flowDesign("session")
	edited := gate()
	if edited.State != DesignAwaitsReview || edited.SHA == g.SHA {
		t.Fatalf("a criteria edit kept the revision: %s %s", edited.State, edited.SHA)
	}
	if _, err := edited.PMDecision(22, []byte("APPROVED "+g.SHA+": matches the flow")); err == nil {
		t.Error("a stale verdict approved changed criteria")
	}
}
