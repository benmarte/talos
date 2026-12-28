package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

const (
	intakeSpec      = "- [ ] AC1 (test) log in\n\n**Tests:** `login.go`"
	intakeValidator = "action=dispatch stage=validator issue=7"
	intakePM        = "action=dispatch stage=pm reason=spec-repair resume=20 issue=7"
	intakeReview    = "action=dispatch stage=reviewer pr=20 issue=7"
)

// intakeDoc is a `view-issue 7 --spec` answer.
func intakeDoc(t *testing.T, label, body string, comments ...string) string {
	t.Helper()
	labels, rows := []map[string]string{}, []map[string]string{}
	if label != "" {
		labels = append(labels, map[string]string{"name": label})
	}
	for _, text := range comments {
		rows = append(rows, map[string]string{"body": text})
	}
	doc, err := json.Marshal(map[string]any{"number": 7, "state": "open", "labels": labels, "body": body, "comments": rows})
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

// intakeRoute decides for issue 7, whose PR 20 stands at stage.
func intakeRoute(t *testing.T, policy, stage, label string, client review.Client) (router.Result, string, error) {
	t.Helper()
	e, _ := leaseEngine(t, policy)
	p, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		t.Fatal(err)
	}
	pr := router.PR{N: 20, Issue: 7, Stage: stage, Intake: label}
	state := &router.State{PRs: []router.PR{pr}}
	a, err := router.StageAction(pr, state, p)
	if err != nil {
		t.Fatal(err)
	}
	nextGate(t, e, client)
	r := router.Result{Action: a}
	_, err = e.rewriteSpec(t.Context(), state, p, &r)
	return r, a.String(), err
}

func TestOpenPRDoesNotReplaceTheSpecStages(t *testing.T) {
	const ready, confirmed = router.ReadyLabel, router.ConfirmedLabel
	posted := "**PM spec:** login\n" + intakeSpec
	for _, tc := range []struct {
		name, stage, label, body, posted, policy string
		want                                     string // empty when the PR keeps its own answer
	}{
		{name: "no spec", stage: router.StageReviewer, label: ready, want: intakeValidator},
		{name: "no spec before QA", stage: router.StageQA, label: ready, want: intakeValidator},
		{name: "no spec before docs", stage: router.StageDocs, label: ready, want: intakeValidator},
		{name: "no spec before the merge", stage: router.PRMerge, label: ready, want: intakeValidator},
		{name: "no spec before a human merge", stage: router.PRHumanMerge, label: ready, want: intakeValidator},
		{name: "no spec on a finished draft", stage: router.PRReady, label: ready, want: intakeValidator},
		{name: "unusable spec", stage: router.StageReviewer, label: ready, posted: "**PM spec:** no checklist", want: intakeValidator},

		{name: "validated, no spec", stage: router.StageReviewer, label: confirmed, want: intakePM},
		{name: "validated, no spec before QA", stage: router.StageQA, label: confirmed, want: intakePM},
		{name: "validated, no spec before the merge", stage: router.PRMerge, label: confirmed, want: intakePM},
		{name: "validated, no spec before a human merge", stage: router.PRHumanMerge, label: confirmed, want: intakePM},
		{name: "validated, no spec on a finished draft", stage: router.PRReady, label: confirmed, want: intakePM},
		{name: "validated, no checklist", stage: router.StageReviewer, label: confirmed, posted: "**PM spec:** no checklist", want: intakePM},
		{name: "validated, no Tests line", stage: router.StageReviewer, label: confirmed, posted: "**PM spec:**\n- [ ] AC1 (test) log in", want: intakePM},
		{name: "validated, criteria about the suite", stage: router.StageReviewer, label: confirmed,
			posted: strings.Replace(posted, "log in", "no tests are skipped", 1), want: intakePM},

		{name: "valid spec", stage: router.StageReviewer, label: ready, posted: posted},
		{name: "valid spec before QA", stage: router.StageQA, label: ready, posted: posted},
		{name: "valid spec before the merge", stage: router.PRMerge, label: ready, posted: posted},
		{name: "valid spec in the body", stage: router.StageReviewer, label: ready, body: intakeSpec},
		{name: "validated, valid spec", stage: router.StageReviewer, label: confirmed, posted: posted},
		{name: "validated, valid spec before the merge", stage: router.PRMerge, label: confirmed, posted: posted},
		{name: "past the spec stages", stage: router.StageReviewer},

		{name: "a block stays", stage: router.PRBlocked, label: ready},
		{name: "an unread draft state stays", stage: router.PRUnverified, label: confirmed},
		{name: "a CI wait stays", stage: router.PRCI, label: ready},

		{name: "no validator", stage: router.StageReviewer, label: ready, policy: `{"roles":{"validator":false}}`, want: intakePM},
		{name: "no PM", stage: router.StageReviewer, label: ready, policy: `{"roles":{"pm":false}}`, want: intakeValidator},
		{name: "validated, no PM", stage: router.StageReviewer, label: confirmed, policy: `{"roles":{"pm":false}}`},
		{name: "validated, no spec and no QA", stage: router.StageReviewer, label: confirmed, policy: `{"roles":{"qa":false}}`, want: intakePM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var comments []string
			if tc.posted != "" {
				comments = []string{tc.posted}
			}
			body := tc.body
			if body == "" {
				body = "Login fails."
			}
			policy := tc.policy
			if policy == "" {
				policy = `{}`
			}
			doc := intakeDoc(t, tc.label, body, comments...)
			r, own, err := intakeRoute(t, policy, tc.stage, tc.label, routeReplies{
				"view-issue 7 --spec": doc, "read-comments 20": `{"comments":[]}`,
				"current-user": "bot", "check-attempt 7": "", "batch-members 7": "",
			})
			want := tc.want
			if want == "" {
				want = own
			}
			if err != nil || r.Action.String() != want {
				t.Fatalf("got %s %v; want %s", r.Action.String(), err, want)
			}
			// The PM round is refused later unless it judged this very text.
			if want == intakePM && string(r.Evidence.Specs[7]) != doc {
				t.Fatalf("lost the judged spec: %s", r.Evidence.Specs[7])
			}
		})
	}
}

func TestOpenPRIntakeFailsClosed(t *testing.T) {
	const confirmed = router.ConfirmedLabel
	missing := intakeDoc(t, confirmed, "Login fails.")
	valid := intakeDoc(t, confirmed, "Login fails.", "**PM spec:** login\n"+intakeSpec)
	for _, tc := range []struct {
		name, doc, fails string
		failure          review.ExitError
		reason, stop     string
		limited          bool
	}{
		{name: "spec unread", fails: "view-issue", failure: review.ExitError{Code: 4}, reason: router.WaitSpecUnread},
		{name: "spec unreadable", doc: `[]`, stop: string(router.StopStateUnavailable)},
		{name: "batch unread", doc: valid, fails: "batch-members", failure: review.ExitError{Code: 3}, stop: string(router.StopStateUnavailable)},
		{name: "attempts unread", doc: missing, fails: "check-attempt", failure: review.ExitError{Code: 4}, stop: string(router.StopStateUnavailable)},
		{name: "attempts used up", doc: missing, fails: "check-attempt", failure: review.ExitError{Code: 1, Message: "max_total_dispatches"}, reason: router.WaitSpecFault},
		{name: "rate limit", fails: "view-issue", failure: review.ExitError{Code: 7, Message: "rate-limited reset=1900"}, limited: true},
	} {
		for _, stage := range []string{router.StageReviewer, router.StageQA, router.PRMerge} {
			t.Run(tc.name+" "+stage, func(t *testing.T) {
				replies := routeReplies{"view-issue 7 --spec": tc.doc, "read-comments 20": `{"comments":[]}`,
					"current-user": "bot", "check-attempt 7": "", "batch-members 7": ""}
				r, _, err := intakeRoute(t, `{}`, stage, confirmed, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
					if verb == tc.fails {
						failure := tc.failure
						return nil, &failure
					}
					return replies.Do(t.Context(), verb, args, body)
				}))
				switch {
				case tc.limited:
					if provider.ExitCode(err) != 7 {
						t.Fatalf("lost the rate limit: %s %v", r.Action.String(), err)
					}
				case tc.stop != "":
					if stop := router.StopFor(err); stop == nil || string(stop.Reason) != tc.stop {
						t.Fatalf("got %s %v; want stop %s", r.Action.String(), err, tc.stop)
					}
				case err != nil || r.Action.Kind != router.Wait || r.Action.Reason != tc.reason || r.Action.Issue != 7:
					t.Fatalf("got %s %v; want wait %s", r.Action.String(), err, tc.reason)
				}
				if tc.reason == router.WaitSpecFault && r.Action.Fault != "criteria-missing" {
					t.Fatalf("the park lost its fault: %s", r.Action.String())
				}
			})
		}
	}
}

// The whole way of one issue, with and without --issue: each step has the same
// open PR, and none of them starts a developer.
func TestTakeNextWalksAnOpenPRThroughItsSpecStages(t *testing.T) {
	const policy = `{"base_branch":"stable","identity":{"name":"Alice"},"roles":{"qa":false,"docs":false,"security":false}}`
	head := strings.Repeat("a", 40)
	const spec = "**PM spec:** login\n" + intakeSpec
	for _, issue := range []int{7, 0} {
		for _, step := range []struct{ name, label, posted, intake, want string }{
			{"ready", router.ReadyLabel, "", router.ReadyLabel, intakeValidator},
			{"validated", router.ConfirmedLabel, "", router.ConfirmedLabel, intakePM},
			{"spec posted", "", spec, "", intakeReview},
			{"ready with a valid spec", router.ReadyLabel, spec, router.ReadyLabel, intakeReview},
		} {
			t.Run(step.name+" "+strconv.Itoa(issue), func(t *testing.T) {
				var comments []string
				if step.posted != "" {
					comments = []string{step.posted}
				}
				doc := intakeDoc(t, step.label, "Login fails.", comments...)
				labels := `[]`
				if step.label != "" {
					labels = `[{"name":"` + step.label + `"}]`
				}
				issues := `[{"number":7,"title":"Login","labels":` + labels + `,"assignees":[{"login":"alice"}]}]`
				prs := `[{"number":20,"headRefName":"feat/issue-7-login","headRefOid":"` + head + `","baseRefName":"stable","isCrossRepository":false,"isDraft":false,"labels":[]}]`
				replies := routeReplies{
					"list-prs":                          prs,
					"list-issues":                       issues,
					"list-issues --issue 7":             issues,
					"list-assignees":                    `{"7":["alice"]}`,
					"list-needs-owner --json":           `[]`,
					"list-needs-owner --issue 7 --json": `[]`,
					"view-issue 7":                      doc,
					"view-issue 7 --spec":               doc,
					"view-pr 20":                        `{"headRefOid":"` + head + `","baseRefName":"stable","labels":[]}`,
					"read-comments 20":                  `{"comments":[]}`,
					"pr-head 20":                        head,
					"current-user":                      "bot",
					"check-attempt 7":                   "",
					"batch-members 7":                   "",
				}
				e, store := leaseEngine(t, policy)
				nextGate(t, e, replies)
				s, err := e.Collect(t.Context(), issue)
				if err != nil || len(s.PRs) != 1 || s.PRs[0].Intake != step.intake || strings.Contains(strings.ToLower(string(s.JSON())), "intake") {
					t.Fatalf("collect: %+v %v", s, err)
				}
				r, err := e.TakeNext(t.Context(), store, issue)
				if err != nil || r.Action.String() != step.want {
					t.Fatalf("got %s %v; want %s", r.String(), err, step.want)
				}
				wantLease(t, store, leases.StateOwn)
			})
		}
	}
}

func TestIntakeRefusalNeedsTheJudgedSpecAndItsLabel(t *testing.T) {
	const ready, confirmed = router.ReadyLabel, router.ConfirmedLabel
	judged := intakeDoc(t, confirmed, "Login fails.")
	for _, tc := range []struct{ name, now, want string }{
		{"still missing", judged, "spec-check: refused criteria-missing: "},
		{"still missing, ready again", intakeDoc(t, ready, "Login fails."), "spec-check: refused criteria-missing: "},
		{"past its intake", intakeDoc(t, router.DevLabel, "Login fails."), ""},
		{"no label", intakeDoc(t, "", "Login fails."), ""},
		{"another text", intakeDoc(t, confirmed, "Login works."), ""},
		{"a spec was posted", intakeDoc(t, confirmed, "Login fails.", "**PM spec:** login\n"+intakeSpec), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := leaseEngine(t, `{}`)
			nextGate(t, e, routeReplies{"view-issue 7 --spec": tc.now, "batch-members 7": ""})
			s := routeSpec{e: e, issue: 7}
			if _, err := s.document(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := s.intakeRefusal(t.Context(), []byte(judged))
			if err != nil || (got == "") != (tc.want == "") || !strings.HasPrefix(got, tc.want) {
				t.Fatalf("got %q %v; want %q", got, err, tc.want)
			}
		})
	}
}
