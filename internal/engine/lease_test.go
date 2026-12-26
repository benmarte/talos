package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

type nextClient func(verb string, args []string, body []byte) ([]byte, error)

func (f nextClient) Do(_ context.Context, verb string, args []string, body []byte) ([]byte, error) {
	return f(verb, args, body)
}

func nextGate(t *testing.T, e *Engine, client review.Client) {
	t.Helper()
	gate, err := review.NewGate(review.Options{Client: client, Config: e.Config.Get})
	if err != nil {
		t.Fatal(err)
	}
	e.Gate = gate
}

func leaseEngine(t *testing.T, policy string, env ...string) (*Engine, *leases.Store) {
	t.Helper()
	dir := t.TempDir()
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/topic\n")
	for _, name := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(dir, ".git", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	e := openEngine(t, dir, policy, nil, append([]string{"TALOS_NOW=1060", "TALOS_LEASE_TTL_S=90"}, env...)...)
	store, err := e.LeaseStore()
	if err != nil {
		t.Fatal(err)
	}
	return e, store
}

func wantLease(t *testing.T, store *leases.Store, want leases.State) {
	t.Helper()
	status, err := store.Check(7)
	if err != nil || status.State != want {
		t.Fatalf("lease=%+v err=%v; want %s", status, err, want)
	}
}

func TestTakeNextAcquiresBeforeReturningAndDoesNotClaim(t *testing.T) {
	const policy = `{"base_branch":"stable","identity":{"name":"Alice"},"pipeline":{"stages":["validator","developer"],"stage_when":{"validator":["labels:triage"]}}}`
	e, store := leaseEngine(t, policy)
	replies := routeReplies{
		"list-prs":              `[]`,
		"list-issues --issue 7": `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}]`,
		"view-issue 7":          `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`,
		"view-issue 7 --spec":   `{"number":7,"labels":[],"body":"triage","comments":[]}`,
	}
	nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		if strings.Contains(verb, "assign") {
			t.Fatalf("next tried to claim: %s %v", verb, args)
		}
		return replies.Do(t.Context(), verb, args, body)
	}))
	r, err := e.TakeNext(t.Context(), store, 7)
	if err != nil || r.Action.Kind != router.Dispatch || r.Action.Issue != 7 || r.Action.Stage != router.StageDeveloper {
		t.Fatalf("first selection: %s %v", r.String(), err)
	}
	wantLease(t, store, leases.StateOwn)
	r, err = e.TakeNext(t.Context(), store, 7)
	if err != nil || r.Action.Kind != router.Wait || r.Action.Reason != router.WaitLease || r.Action.RetryAfter != 90 {
		t.Fatalf("double dispatch: %s %v", r.String(), err)
	}
	wantLease(t, store, leases.StateOwn)
}

func TestTakeRouteNeverTransfersAnExpiredGrant(t *testing.T) {
	e, store := leaseEngine(t, `{}`, "TALOS_LEASE_TTL_S=0")
	r, err := e.takeRoute(t.Context(), store, &router.State{}, router.Result{Action: router.Action{Kind: router.Dispatch, Stage: router.StageValidator, Issue: 7}}, "")
	if err != nil || r.Action.Reason != router.WaitLease {
		t.Fatalf("expired lease announced as work: %s %v", r.String(), err)
	}
	wantLease(t, store, leases.StateFree)
}

func TestTakeRouteConfirmsDueWaitUnderLease(t *testing.T) {
	for _, change := range []string{"unchanged", "moved", "reparked", "canceled", "new-holder"} {
		t.Run(change, func(t *testing.T) {
			e, store := leaseEngine(t, `{"base_branch":"stable"}`)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ci, err := e.ciRun(ctx, "pr")
			if err != nil || ci == nil {
				t.Fatalf("CI state: %v", err)
			}
			head := strings.Repeat("a", 40)
			ci.Now = 1000
			if err := ci.Park(20, 7, head, "merge"); err != nil {
				t.Fatal(err)
			}
			selected, err := ci.Wait(20, 7, head)
			if err != nil || selected == nil {
				t.Fatalf("CI selection: %v", err)
			}
			ci.Now = 1060
			var successor *leases.Store
			nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
				if verb != "pr-head" || strings.Join(args, " ") != "20" {
					t.Fatalf("unexpected read %s %v", verb, args)
				}
				wantLease(t, store, leases.StateOwn)
				switch change {
				case "moved":
					return []byte(strings.Repeat("b", 40)), nil
				case "reparked":
					if err := ci.Park(20, 7, head, "merge"); err != nil {
						t.Fatal(err)
					}
				case "canceled":
					cancel()
				case "new-holder":
					// A distinct grant even if the pid was re-used. Cleanup of
					// the old decision must not release it.
					successor, err = leases.Open(leases.Options{Path: store.Path(), Now: func() time.Time { return time.Unix(1200, 0) }})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := successor.Acquire(ctx, 7, nil); err != nil {
						t.Fatal(err)
					}
				}
				return []byte(head + "\n"), nil
			}))
			r := router.Result{Action: router.Action{Kind: router.Merge, PR: 20, Issue: 7}, Due: selected}
			got, err := e.takeRoute(ctx, store, &router.State{}, r, "")
			switch change {
			case "unchanged":
				if err != nil || got.Action.Kind != router.Merge {
					t.Fatalf("lost due selection: %s %v", got.String(), err)
				}
				wantLease(t, store, leases.StateOwn)
			case "new-holder":
				if err != nil || got.Action.Reason != router.WaitLease || successor == nil {
					t.Fatalf("replacement not fenced: %s %v", got.String(), err)
				}
				wantLease(t, successor, leases.StateOwn)
			case "canceled":
				if !errors.Is(err, context.Canceled) || got.Action.Kind != "" {
					t.Fatalf("canceled decision: %+v %v", got, err)
				}
				wantLease(t, store, leases.StateFree)
			default:
				if err != nil || got.Action.Reason != router.WaitCIPending || got.Action.RetryAfter != 1 {
					t.Fatalf("stale wait replayed: %s %v", got.String(), err)
				}
				wantLease(t, store, leases.StateFree)
			}
		})
	}
}

func TestTakeNextSessionBudgetKeepsInflightWork(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	engineFile(t, dir, "session.jsonl", `{"message":{"id":"1","usage":{"input_tokens":999}}}
{"message":{"id":"2","usage":{"input_tokens":3}}}
{"message":{"id":"2","usage":{"input_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"output_tokens":400}}}
{"message":{"id":"1","usage":{"input_tokens":6}}}
{"incomplete":`)
	e := openEngine(t, dir, `{"execution":{"orchestrator":"llm","context_budget_tokens":10}}`, nil, "TALOS_TRANSCRIPT_PATH="+path)
	s := &router.State{Queued: []int{7}, Inflight: []int{8}}
	a := router.Action{Kind: router.Dispatch, Stage: router.StageValidator, Issue: 7}
	if stop := e.contextStop(t.Context(), s, a); stop == nil || stop.String() != "stop reason=context-budget size=10 budget=10" {
		t.Fatalf("did not stop on latest call: %v", stop)
	}
	a.Issue = 8
	if stop := e.contextStop(t.Context(), s, a); stop != nil {
		t.Fatalf("budget stranded in-flight issue: %s", stop)
	}
	link := filepath.Join(dir, "elsewhere.jsonl")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := sessionContext(t.Context(), link); ok {
		t.Fatal("followed transcript symlink")
	}
}

func TestTakeRouteRechecksOwnerAndEntireBatch(t *testing.T) {
	const doc = `{"labels":[],"body":"no proposal","comments":[],"design_comments":[],"design_owner":{"agent":"bot","trust":true,"refused":false,"approvers":["owner"]}}`
	e, store := leaseEngine(t, `{"design":{"approval":"owner","approvers":["owner"]}}`)
	g, err := router.OwnerDesignGate([]byte(doc))
	if err != nil || g.State != router.DesignMissing {
		t.Fatalf("projection: %v %v", g, err)
	}
	r := router.Result{Action: router.Action{Kind: router.Dispatch, Stage: router.StageDeveloper, Issue: 7}, Evidence: router.Evidence{
		DesignGates: map[int]string{7: g.Key()}, DesignMembers: map[int]string{7: "8 " + g.Key() + "\n"},
	}}
	for _, member := range []string{"8\n9\n", "", "8\n"} {
		projection := doc
		if member == "8\n" {
			projection = strings.Replace(doc, `"trust":true`, `"trust":false`, 1)
		}
		nextGate(t, e, routeReplies{
			"view-issue 7 --spec": doc, "batch-members 7": member,
			"view-issue 8 --spec": projection, "view-issue 9 --spec": doc,
		})
		got, err := e.takeRoute(t.Context(), store, &router.State{}, r, "")
		if err != nil || got.Action.Reason != router.WaitOwner || got.Action.Hint != "design-changed" {
			t.Fatalf("accepted changed batch %q: %s %v", member, got.String(), err)
		}
		wantLease(t, store, leases.StateFree)
	}
}

func TestTakeNextRefusesMissingIdentityAndUncertainUnpark(t *testing.T) {
	e, store := leaseEngine(t, `{}`)
	for _, code := range []int{3, 4} {
		nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
			if verb != "current-user" {
				t.Fatalf("operator filter widened to %s %v", verb, args)
			}
			return nil, &review.ExitError{Code: code}
		}))
		got, err := e.TakeNext(t.Context(), store, 7)
		want := "stop reason=identity-refused fix=issues.assignee"
		if code == 4 {
			want = "action=wait reason=identity-unavailable retry_after_s=60"
		}
		if err != nil || got.String() != want {
			t.Fatalf("identity status %d: %s %v; want %s", code, got.String(), err, want)
		}
		wantLease(t, store, leases.StateFree)
	}
	writes := 0
	nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		wantLease(t, store, leases.StateOwn)
		if verb != "label-issue" || strings.Join(args, " ") != "7 --remove pipeline:spec-unusable" {
			t.Fatalf("unexpected mutation %s %v", verb, args)
		}
		writes++
		return nil, &review.ExitError{Code: 7, Message: "rate-limited reset=1900"}
	}))
	state := &router.State{SpecUnblocked: []int{7}}
	r := router.Result{Action: router.Action{Kind: router.Dispatch, Stage: router.StagePM, Issue: 7}}
	got, err := e.takeRoute(t.Context(), store, state, r, "")
	if err != nil || writes != 1 || got.Stop == nil || got.Stop.Reason != router.StopLabelFailed || got.Action.Kind != "" {
		t.Fatalf("retried or ignored uncertain unpark: calls=%d %s %v", writes, got.String(), err)
	}
	wantLease(t, store, leases.StateFree)
}

func TestDesignRequestRequiresTrustedReadbackBeforeLabels(t *testing.T) {
	const spec = `{"author":{"login":"talos"},"createdAt":"2026-10-03T00:01:00Z","body":"**PM spec:** login\n\n**Acceptance criteria:**\n\n- [ ] AC1 a valid login starts a session (test)\n\n**Tests:** ` + "`tests/test-login.sh`" + `\n\n## Design\nkind: flow\n` + "```mermaid" + `\nflowchart TD\n    login --> session\n` + "```" + `\nThe login ends in session."}`
	// Owner projections include both the latest trusted spec and its full history.
	const history = `"spec_comments":[` + spec + `],`
	const projection = `{"title":"Login","labels":[{"name":"pipeline:dev"}],"body":"Login flow.","author":{"login":"reporter"},` +
		`"comments":[` + spec + `],` + history + `"design_version":0,"design_comments":[],"design_decision":false,"design_feedback":[],` +
		`"design_owner":{"agent":"talos","trust":true,"refused":false,"approvers":["owner"]}}`
	e, store := leaseEngine(t, `{"design":{"approval":"owner","approvers":["owner"]}}`)
	for _, readback := range []string{"untrusted", "missing history", "trusted"} {
		posted, labeled := 0, 0
		current := projection
		trusted := readback == "trusted"
		nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
			wantLease(t, store, leases.StateOwn)
			switch verb {
			case "view-issue":
				return []byte(current), nil
			case "comment-issue":
				posted++
				request := string(body)
				if !strings.Contains(request, "<!-- talos:owner-design request=") || !strings.HasSuffix(strings.TrimRight(request, "\r\n"), "<!-- talos:owner-design -->") {
					t.Fatalf("not an owner request: %q", body)
				}
				if readback == "untrusted" {
					break
				}
				note, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				current = strings.Replace(current, `"design_comments":[]`, `"design_comments":[{"author":{"login":"talos"},"createdAt":"2026-10-03T00:02:00Z","body":`+string(note)+`}]`, 1)
				if readback == "missing history" {
					current = strings.Replace(current, history, "", 1)
				}
			case "label-issue":
				if !trusted || posted != 1 || strings.Join(args, " ") != "7 --add design:review" {
					t.Fatalf("unjustified labels: %v", args)
				}
				labeled++
			default:
				t.Fatalf("unexpected provider call %s %v", verb, args)
			}
			return nil, nil
		}))
		err := e.routeDesignSync(t.Context(), store, 7)
		if posted != 1 || trusted != (err == nil) || trusted != (labeled == 1) {
			t.Fatalf("readback=%s posted=%d labels=%d err=%v", readback, posted, labeled, err)
		}
		wantLease(t, store, leases.StateFree)
	}
}

func TestSpecRewriteTrustRepairAndMarkerOnlyQA(t *testing.T) {
	e, store := leaseEngine(t, `{}`)
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		t.Fatal(err)
	}
	const old = `{"comments":[{"body":"**PM spec:** login\n- [ ] AC1 (test) log in\n\n**Tests:** ` + "`login.go`" + `"}]}`
	oldKey, err := router.SpecKey([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	markers, tests, err := router.SpecMarkers([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	stamp := "spec: key=" + oldKey + "\nspec: markers=" + markers + "\nspec: tests=" + strings.Join(tests, ",") + "\n<!-- talos:spec -->"
	approved := "<!-- talos:approval sha=" + strings.Repeat("b", 40) + " role=qa -->"
	thread := `{"comments":[{"author":{"login":"bot"},"body":` + strconv.Quote(stamp) + `},{"author":{"login":"bot"},"body":` + strconv.Quote(approved) + `}]}`
	state := &router.State{PRs: []router.PR{{N: 20, Issue: 7, Stage: router.PRMerge}}}
	for _, test := range []struct{ name, who, doc, want string }{
		{"new content", "bot", strings.Replace(old, "log in", "log out", 1), "action=dispatch stage=developer reason=spec-changed pr=20 issue=7"},
		{"impersonator", "outsider", strings.Replace(old, "log in", "log out", 1), "action=merge pr=20 issue=7"},
		{"missing checklist", "bot", `{"comments":[{"body":"**PM spec:** no checklist"}]}`, "action=dispatch stage=pm reason=spec-repair resume=20 issue=7"},
		{"marker only", "bot", strings.Replace(old, "(test)", "(same: existing)", 1), "action=dispatch stage=qa pr=20 issue=7"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nextGate(t, e, routeReplies{"current-user": "bot", "read-comments 20": strings.ReplaceAll(thread, `"bot"`, strconv.Quote(test.who)), "view-issue 7 --spec": test.doc, "check-attempt 7": ""})
			r := router.Result{Action: router.Action{Kind: router.Merge, PR: 20, Issue: 7}}
			asked, err := e.rewriteSpec(t.Context(), state, policy, &r)
			if err != nil || r.Action.String() != test.want {
				t.Fatalf("rewrite: %s %v; want %s", r.String(), err, test.want)
			}
			if r.Action.Stage != router.StageQA {
				return
			}
			got, err := e.takeRoute(t.Context(), store, state, r, asked)
			if err != nil || got.Action.Stage != router.StageQA {
				t.Fatalf("QA: %s %v", got.String(), err)
			}
			key, err := router.SpecKey([]byte(test.doc))
			if err != nil {
				t.Fatal(err)
			}
			recorded, err := os.ReadFile(filepath.Join(filepath.Dir(store.Path()), "talos-spec-qa.20"))
			if err != nil || string(recorded) != key+"\n" {
				t.Fatalf("QA restamp bound to wrong spec: %q %v", recorded, err)
			}
		})
	}
}
