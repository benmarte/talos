package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func keeperRows(t *testing.T, e *Engine) []events.Event {
	t.Helper()
	path, err := e.eventLogPath()
	if err != nil {
		t.Fatal(err)
	}
	rows, skipped, err := events.Read(path)
	if err != nil || skipped != 0 {
		t.Fatalf("bad event stream: %d skipped: %v", skipped, err)
	}
	return rows
}

func TestKeeperAccountsForLaunchesOnceAndKeepsManualUsage(t *testing.T) {
	e, store := leaseEngine(t, `{"limits":{"tokens_per_issue":100,"warn_at":0.8},"spend":{"comment":false},"comments":{"enabled":false}}`, "PIPELINE_RUN_ID=run-9", "TALOS_BUDGET_STRICT=1")
	ctx := t.Context()
	k, err := e.Bookkeeper(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acquire(ctx, 7, nil); err != nil {
		t.Fatal(err)
	}
	pin := prompt.Dispatch{ID: "7-12-1", SHA: strings.Repeat("c", 40)}
	req := prompt.Request{Role: "reviewer", Issue: 7, PR: 11, Dispatch: pin}
	launches := stageLog{e: e, ctx: ctx, env: e.Env, req: req}
	first := runner.Attempt{Index: 1, Model: "primary", Launched: true, Usage: runner.Usage{Tokens: events.Count(21), ToolUses: events.Count(2)}}
	last := runner.Attempt{Index: 2, Model: "alternate", Launched: true, Usage: runner.Usage{Tokens: events.Count(62), ToolUses: events.Count(4)}}
	x := Execution{Request: req, Dispatch: pin, Result: runner.Result{Attempts: []runner.Attempt{first, last}, Elapsed: 7 * time.Second}}
	launches.attempt(first, nil)
	launches.attempt(last, &x.Result)
	run := bookkeeping.StageRun{Role: req.Role, Issue: req.Issue, PR: req.PR}
	bindExecution(&run, x)
	r := k.Record(WithExecution(ctx, x), run, bookkeeping.Outcome{Verdict: "APPROVED", PR: req.PR, Message: []byte("APPROVED: good")})
	if !r.OK || r.Next != "continue" {
		t.Fatalf("stage refused: %+v", r)
	}
	wantLease(t, store, leases.StateFree)
	rows := keeperRows(t, e)
	runs := events.StageRuns(rows)
	if len(runs) != 2 || runs[1].Verdict["dispatch_id"] != pin.ID || runs[1].Verdict["verdict"] != "APPROVED" || runs[1].Verdict["model"] != "alternate" {
		t.Fatalf("lost launch lineage: %+v", rows)
	}
	cost := events.Cost(rows, "7", "11").Total
	if cost.Events != 2 || cost.Tokens != 83 || cost.ToolUses != 6 || cost.DurationS != 7 || cost.Unrecorded != 0 {
		t.Fatalf("stage charged twice: %+v", cost)
	}
	if b, err := e.roundBudget(ctx, 7); err != nil || b.State != "warn" || !strings.Contains(b.Line, "used=83 ") || !b.Strict {
		t.Fatalf("wrong allowance: %+v %v", b, err)
	}
	manual := 18
	r = k.Done(ctx, bookkeeping.Done{Role: "reviewer", Issue: 7, PR: 11, Verdict: "APPROVED", Summary: []byte("APPROVED: hand review"), Tokens: &manual})
	if !r.OK {
		t.Fatal(r.Output)
	}
	rows = keeperRows(t, e)
	if cost = events.Cost(rows, "7", "11").Total; cost.Tokens != 101 || cost.Events != 3 || rows[len(rows)-1]["dispatch_id"] != nil {
		t.Fatalf("manual accounting inherited a dispatch: %+v", rows)
	}
}

func TestKeeperRejectsReplacedReceiptAndBindsEffectToVerdict(t *testing.T) {
	e, _ := leaseEngine(t, `{}`, "PIPELINE_RUN_ID=run-1")
	pin := prompt.Dispatch{ID: "8-1-2", SHA: strings.Repeat("a", 40), Epoch: strings.Repeat("e", 32)}
	identity := strings.Repeat("b", 40) + ":spec-0123456789abcdef:" + strings.Repeat("c", 64) + ":" + strings.Repeat("d", 64)
	x := Execution{Request: prompt.Request{Role: "qa", PR: 10, Issue: 8, ResultContext: identity}, Dispatch: pin}
	ctx := WithExecution(t.Context(), x)
	if _, err := e.startStamp(ctx, "qa", 10); err == nil {
		t.Fatal("missing receipt was a manual judgment")
	}
	if err := e.recordJudgment(ctx, "qa-pr10", pin, time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	if stamp, err := e.startStamp(ctx, "qa", 10); err != nil || stamp.Dispatch != pin.ID || stamp.Head != pin.SHA || stamp.Epoch != pin.Epoch {
		t.Fatalf("wrong receipt: %+v %v", stamp, err)
	}
	log := keeperLog{e: e}
	effect := bookkeeping.Effect{Role: "qa", Issue: 8, PR: 10, Effect: "approval", State: "applied", Digest: strings.Repeat("f", 64)}
	if err := log.effect(ctx, effect); err != nil {
		t.Fatal(err)
	}
	if err := log.event(ctx, bookkeeping.Event{Name: "qa", Role: "qa", Issue: 8, PR: 10, Verdict: "PASS"}); err != nil {
		t.Fatal(err)
	}
	rows := keeperRows(t, e)
	if len(rows) != 2 || rows[0].Kind() != "stage_effect" || rows[0]["state"] != "applied" || rows[1]["result_digest"] != effect.Digest || rows[1]["effect"] != effect.Effect || rows[1]["input_sha"] != pin.SHA {
		t.Fatalf("lost structured receipt: %+v", rows)
	}
	pin.Epoch = strings.Repeat("0", 32)
	if err := e.recordJudgment(ctx, "qa-pr10", pin, time.Unix(1001, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.startStamp(ctx, "qa", 10); err == nil {
		t.Fatal("accepted a replacement at the same head in a different generation")
	}
}

func TestKeeperOnlyReleasesItsLease(t *testing.T) {
	e, store := leaseEngine(t, `{}`)
	other, err := leases.Open(leases.Options{Path: store.Path(), RunPID: os.Getppid(), Now: func() time.Time { return time.Unix(1060, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Acquire(t.Context(), 7, nil); err != nil {
		t.Fatal(err)
	}
	_ = (keeperClient{e: e, store: store}).release(t.Context(), 7)
	wantLease(t, store, leases.StateHeld)
	wantLease(t, other, leases.StateOwn)
}

func TestKeeperDesignReceiptIsRevisionBound(t *testing.T) {
	e, _ := leaseEngine(t, `{"design":{"approval":"pm"},"roles":{"designer":true}}`)
	spec := "**PM spec:** cart\n\n## Design\nkind: flow\n```mermaid\nflowchart TD\n a --> b\n```"
	document := func(text, decision string) []byte {
		data, err := json.Marshal(map[string]any{"number": 7, "labels": []string{}, "body": "cart", "comments": []map[string]string{{"body": text, "html_url": "https://example.test/issues/7#note"}}, "design_comments": []map[string]string{{"body": decision}}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	doc := document(spec, "")
	g, err := router.PMDesignGate(doc, nil)
	if err != nil || g.State != router.DesignAwaitsReview {
		t.Fatalf("bad proposal: %+v %v", g, err)
	}
	if _, _, err := e.designStamp(t.Context(), 7, doc); err == nil {
		t.Fatal("an unapproved design was stamped")
	}
	if _, err := g.PMDecision(7, []byte("APPROVED "+strings.Repeat("0", 64)+": stale")); err == nil {
		t.Fatal("stale summary approved a different revision")
	}
	decision, err := g.PMDecision(7, []byte("APPROVED "+g.SHA+": complete"))
	if err != nil {
		t.Fatal(err)
	}
	approved := document(spec, string(decision))
	stamp, read, err := e.designStamp(t.Context(), 7, approved)
	if err != nil || string(read) != string(approved) || !strings.Contains(stamp, "PM-approved design `"+g.SHA[:12]+"` on [#7](https://example.test/issues/7#note)") || strings.Contains(stamp, "flowchart") {
		t.Fatalf("wrong approved provenance: %q %v", stamp, err)
	}
	if _, _, err := e.designStamp(t.Context(), 7, document(spec+"\nchanged", string(decision))); err == nil {
		t.Fatal("stale approval survived a proposal edit")
	}
}

func TestKeeperDeliveryPreservesCIAndSkipsCanceledOrHandledActions(t *testing.T) {
	e, _ := leaseEngine(t, `{}`)
	d := landing.Due{Kind: landing.DueMergedEvent, Event: "merged", Role: "orchestrator", Issue: 7, PR: 12, CIRuns: "3", Message: "PR #12 merged"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := e.Deliver(ctx, d); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled delivery: %v", err)
	}
	if err := e.Deliver(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	d.Handled = true
	if err := e.Deliver(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	rows := keeperRows(t, e)
	if len(rows) != 1 || rows[0].Kind() != "merged" || rows[0]["ci_runs"] != json.Number("3") || rows[0]["pr"] != json.Number("12") {
		t.Fatalf("wrong merged milestone: %+v", rows)
	}
}

// The comment that a merge posts is the same report that events cost prints.
func TestSpendCommentHasOnlyAConfiguredHeader(t *testing.T) {
	for policy, want := range map[string]string{
		`{}`:                                    "### Token spend — #7\n",
		`{"comments":{"header":"By {role}\n"}}`: "By orchestrator\n\n### Token spend — #7\n",
	} {
		e, _ := leaseEngine(t, policy)
		if err := e.appendEvent(t.Context(), events.Event{"event": "developer", "role": "developer", "issue": 7, "pr": 12, "tokens": 500}); err != nil {
			t.Fatal(err)
		}
		var body string
		nextGate(t, e, nextClient(func(verb string, args []string, data []byte) ([]byte, error) {
			if verb != "upsert-pr-comment" {
				t.Fatalf("unexpected %s %q", verb, args)
			}
			body = string(data)
			return nil, nil
		}))
		if err := e.Deliver(t.Context(), landing.Due{Kind: landing.DueSpend, Issue: 7, PR: 12}); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body, want) {
			t.Errorf("%s: comment %q", policy, body)
		}
	}
}

func TestKeeperNotificationTemplateCannotReadPrivateValues(t *testing.T) {
	e, _ := leaseEngine(t, `{"notifications":{"events":["merged"]}}`, "PIPELINE_REPO=demo/project", "PRIVATE_SETTING=private-value", "PIPELINE_ISSUE_TITLE=Title")
	v := bookkeeping.Notice{Name: "qa", Issue: 7, Ref: "#7", Body: []byte("PASS: ${PRIVATE_SETTING} and ```data```")}
	v.Text, v.Body = e.noticeText(v), nil
	n := e.noticeData(t.Context(), v, "7", false)
	n.prepare("", "", "${VERDICT} ${TITLE} ${SUMMARY} ${PRIVATE_SETTING}")
	text := n.Message
	if !strings.HasPrefix(text, "PASS Title ") || strings.Contains(text, "private-value") || strings.Contains(text, "```") || strings.Count(text, "${PRIVATE_SETTING}") != 2 {
		t.Fatalf("unsafe template substitution: %q", text)
	}
	engineFile(t, e.Dir, "private", "not a template")
	if err := os.MkdirAll(filepath.Join(e.Dir, "templates/notifications"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.Dir, "private"), filepath.Join(e.Dir, "templates/notifications/qa.md")); err != nil {
		t.Fatal(err)
	}
	if _, got := e.noticeTemplate("qa", "slack"); strings.Contains(got, "not a template") {
		t.Fatalf("read a linked override: %q", got)
	}
}

func TestNoticeSecretPrecedenceAndUnresolvedReferences(t *testing.T) {
	const key = "notifications.slack.webhook"
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"notifications":{"slack":{"webhook":"env:PROJECT_HOOK"},"discord":{"webhook":"env:GIT_ASKPASS"}}`)
	engineFile(t, filepath.Dir(e.Config.Sources().SecretsPath), ".env", "SLACK_WEBHOOK_URL=https://other.invalid\nDISCORD_WEBHOOK_URL=https://user.invalid\n")
	e.Env = append(e.Env, "GIT_ASKPASS=https://denied.invalid")
	resolve := e.noticeSecrets(t.Context())
	if resolve(key, "SLACK_WEBHOOK_URL") != "" || resolve("notifications.discord.webhook", "DISCORD_WEBHOOK_URL") != "" {
		t.Fatal("unresolved reference fell through to a different credential")
	}
	engineFile(t, e.Dir, ".env", "export PROJECT_HOOK='https://project.invalid/$(ignored)'\nPROJECT_HOOK=https://second.invalid\n")
	if resolve(key, "SLACK_WEBHOOK_URL") != "https://project.invalid/$(ignored)" {
		t.Fatal("checkout reference did not use the literal first assignment")
	}
	engineFile(t, e.Dir, ".env", "SLACK_WEBHOOK_URL=https://local.invalid\n")
	e.Env = append(e.Env, "PROJECT_HOOK=https://alias.invalid")
	if resolve(key, "SLACK_WEBHOOK_URL") != "https://local.invalid" {
		t.Fatal("reference overrode a direct checkout setting")
	}
	e.Env = append(e.Env, "SLACK_WEBHOOK_URL=https://env.invalid")
	if resolve(key, "SLACK_WEBHOOK_URL") != "https://env.invalid" {
		t.Fatal("checkout overrode the environment")
	}
}

func TestKeeperObserverNeverAcceptsCheckoutOnlyReceipt(t *testing.T) {
	e, _ := leaseEngine(t, `{"observers":[{"name":"alerts","stages":["qa"],"collect":"false","on_error":"fail"}]}`)
	dir := ".git/talos/observers/7/qa/alerts"
	state, err := json.Marshal(map[string]any{
		"id": "7-qa-alerts-1060", "role": "qa", "issue": "7", "pr": "11", "name": "alerts",
		"open": true, "worktree": e.Dir, "warnings": []string{}, "baseline": []string{}, "baseline_rc": "0",
	})
	if err != nil {
		t.Fatal(err)
	}
	engineFile(t, e.Dir, dir+".json", string(state))
	engineFile(t, e.Dir, dir+".state/baseline.json", "[]")
	r := e.manualObservers(t.Context(), "qa", 7, 11, "PASS")
	if len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], "alerts") {
		t.Fatalf("checkout data authorized clean collection: %+v", r)
	}
}
