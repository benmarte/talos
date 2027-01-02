package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/leases"
)

// decisionHost is a fake provider: it keeps the comments it is given, so a
// repeated post is looked for, and it records every write.
type decisionHost struct {
	comments map[string][]string // "issue 7" or "pr 19"
	writes   []string
	views    map[string]string // "view-pr 19" -> the JSON the provider returns
	// kept is the record's path; keptFirst says it existed when a blocked label went on.
	kept      string
	keptFirst bool
}

func (h *decisionHost) count(prefix string) int {
	n := 0
	for _, w := range h.writes {
		if strings.HasPrefix(w, prefix) {
			n++
		}
	}
	return n
}

func (h *decisionHost) serve(verb string, args []string, body []byte) ([]byte, error) {
	switch verb {
	case "current-user":
		return []byte("bot\n"), nil
	case "read-comments":
		list := []map[string]any{}
		for _, b := range h.comments["issue "+args[0]] {
			list = append(list, map[string]any{"author": map[string]string{"login": "bot"}, "body": b})
		}
		for _, b := range h.comments["pr "+args[0]] {
			list = append(list, map[string]any{"author": map[string]string{"login": "bot"}, "body": b})
		}
		return json.Marshal(map[string]any{"comments": list})
	case "comment-issue", "comment-pr":
		key := map[string]string{"comment-issue": "issue ", "comment-pr": "pr "}[verb] + args[0]
		h.comments[key] = append(h.comments[key], string(body))
		h.writes = append(h.writes, verb+" "+args[0])
	case "label-issue", "label-pr", "close-issue", "move-card":
		if h.kept != "" && strings.Contains(strings.Join(args, " "), "pipeline:blocked") {
			if _, err := os.Stat(h.kept); err == nil {
				h.keptFirst = true
			}
		}
		h.writes = append(h.writes, verb+" "+strings.Join(args, " "))
	case "view-issue", "view-pr":
		if doc, ok := h.views[verb+" "+args[0]]; ok {
			return []byte(doc), nil
		}
		if verb == "view-pr" {
			return nil, nil
		}
		return []byte(`{"number":7,"state":"open","labels":[]}`), nil
	}
	return nil, nil
}

func decisionWorld(t *testing.T) (*decisionHost, *bookkeeping.Keeper, *leases.Store, *Engine) {
	t.Helper()
	e, store := leaseEngine(t, `{}`)
	h := &decisionHost{comments: map[string][]string{}}
	nextGate(t, e, nextClient(h.serve))
	k, err := e.Bookkeeper(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	return h, k, store, e
}

func blocked(role, verdict, msg string, issue, pr int, head, id string) (bookkeeping.StageRun, bookkeeping.Outcome) {
	return bookkeeping.StageRun{Role: role, Issue: issue, PR: pr, Head: head, ID: id},
		bookkeeping.Outcome{Verdict: verdict, Message: []byte(msg), PR: pr}
}

const headA = "0123456789abcdef0123456789abcdef01234567"

func TestBlockerDecisionRecorded(t *testing.T) {
	t.Run("AC4 a blocked outcome is kept before the label and read back after a restart", func(t *testing.T) {
		h, k, store, e := decisionWorld(t)
		h.kept = filepath.Join(filepath.Dir(store.Path()), "talos-decision.7")
		run, o := blocked("reviewer", "BLOCKED", "BLOCKED: cannot judge", 7, 19, headA, "d1")
		if r := k.Record(t.Context(), run, o); !r.OK {
			t.Fatalf("record: %+v", r)
		}
		rec, ok := k.DecisionOf(7)
		if !ok || rec.Kind != bookkeeping.KindEscalate || rec.Reason == "" || len(rec.Evidence) == 0 || rec.Next == "" ||
			rec.Head != headA || rec.Dispatch != "d1" || rec.At == 0 {
			t.Fatalf("record = %+v ok=%v", rec, ok)
		}
		if raw, err := os.ReadFile(h.kept); err != nil || !bytes.Contains(raw, []byte(`"kind":"escalate"`)) {
			t.Fatalf("not kept in the common dir: %v %s", err, raw)
		}
		if !h.keptFirst {
			t.Fatalf("the blocked label went on before the record was kept: %v", h.writes)
		}
		again, err := e.Bookkeeper(t.Context(), store)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := again.DecisionOf(7); !ok || got.Kind != rec.Kind || got.Head != rec.Head || got.Reason != rec.Reason {
			t.Fatalf("after restart = %+v ok=%v", got, ok)
		}
	})

	t.Run("AC5 a validator block has no PR head and no PR number", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		run, o := blocked("validator", "DUPLICATE", "DUPLICATE: of #3", 7, 0, "", "d9")
		k.Record(t.Context(), run, o)
		rec, ok := k.DecisionOf(7)
		if !ok || rec.Kind != bookkeeping.KindEscalate || rec.Head != "" || rec.Dispatch != "d9" {
			t.Fatalf("record = %+v ok=%v", rec, ok)
		}
		if h.count("comment-pr") != 0 || h.count("label-pr") != 0 {
			t.Fatalf("a PR was invented: %v", h.writes)
		}
		for _, c := range h.comments["issue 7"] {
			if strings.Contains(c, "pr=") || strings.Contains(c, "head") {
				t.Fatalf("comment carries a PR identity: %s", c)
			}
		}
	})

	t.Run("AC11 a validator hold carries the blocked label a restart cannot lift", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		h.views = map[string]string{"view-issue 7": `{"number":7,"state":"open","labels":[{"name":"pipeline:blocked"}]}`}
		run, o := blocked("validator", "SECURITY_THREAT", "SECURITY_THREAT: x", 7, 0, "", "d2")
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindHold {
			t.Fatalf("record = %+v ok=%v", rec, ok)
		}
		if h.count("label-issue 7 --add pipeline:blocked") == 0 {
			t.Fatalf("a held issue has no blocked label: %v", h.writes)
		}
		k.LiftDecision(t.Context(), 7, 0)
		if _, ok := k.DecisionOf(7); !ok {
			t.Fatal("a restart with the label still on lifted the hold")
		}
	})

	t.Run("AC5 a PR-stage block with no head escalates", func(t *testing.T) {
		_, k, _, _ := decisionWorld(t)
		run, o := blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, "", "d1")
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindEscalate {
			t.Fatalf("record = %+v ok=%v", rec, ok)
		}
	})

	t.Run("AC6 comments and the run line name the decision", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		run, o := blocked("reviewer", "CHANGES", "CHANGES: ghp_secret0123456789", 7, 19, headA, "d1")
		r := k.Record(t.Context(), run, o)
		want := "issue=7 kind=fix reason=changes next=developer-fix"
		if r.Decision != want {
			t.Fatalf("Decision = %q, want %q", r.Decision, want)
		}
		for _, target := range []string{"issue 7", "pr 19"} {
			got := h.comments[target]
			if len(got) != 1 || !strings.HasPrefix(got[0], "**Blocker decision:** fix") ||
				!strings.Contains(got[0], "talos:decision dispatch=d1") || strings.Contains(got[0], "ghp_") {
				t.Fatalf("%s comments = %q", target, got)
			}
		}
	})

	t.Run("AC7 delivering the same outcome twice keeps one record and one comment", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		run, o := blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, headA, "d1")
		k.Record(t.Context(), run, o)
		first, _ := k.DecisionOf(7)
		run.Resume = true
		k.Record(t.Context(), run, o)
		if got, _ := k.DecisionOf(7); !reflect.DeepEqual(got, first) {
			t.Fatalf("record changed: %+v vs %+v", got, first)
		}
		if n, m := len(h.comments["issue 7"]), len(h.comments["pr 19"]); n != 1 || m != 1 {
			t.Fatalf("comments issue=%d pr=%d: %q", n, m, h.comments)
		}
	})

	t.Run("AC8 an unwritable record escalates and warns", func(t *testing.T) {
		_, k, store, _ := decisionWorld(t)
		dir := filepath.Dir(store.Path())
		if err := os.Mkdir(filepath.Join(dir, "talos-decision.7"), 0o700); err != nil {
			t.Fatal(err)
		}
		run, o := blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, headA, "d1")
		r := k.Record(t.Context(), run, o)
		if !strings.Contains(r.Output, "decision-unkept") && !containsAny(r.Warnings, "decision-unkept") {
			t.Fatalf("no decision-unkept warning: %+v", r)
		}
		if !strings.Contains(r.Decision, "kind=escalate") {
			t.Fatalf("Decision = %q", r.Decision)
		}
	})

	t.Run("AC8 an unreadable existing hold is not overwritten", func(t *testing.T) {
		_, k, store, _ := decisionWorld(t)
		path := filepath.Join(filepath.Dir(store.Path()), "talos-decision.7")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		run, o := blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, headA, "d1")
		r := k.Record(t.Context(), run, o)
		if raw, _ := os.ReadFile(path); string(raw) != "{not json" || !strings.Contains(r.Decision, "kind=escalate") {
			t.Fatalf("file=%q decision=%q", raw, r.Decision)
		}
	})

	t.Run("AC9 two lanes share one store and a hold stays", func(t *testing.T) {
		h, k, store, e := decisionWorld(t)
		other, err := e.Bookkeeper(t.Context(), store)
		if err != nil {
			t.Fatal(err)
		}
		run, o := blocked("qa", "BLOCKED", "BLOCKED: permission: denied", 7, 19, headA, "d1")
		k.Record(t.Context(), run, o)
		run, o = blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, headA, "d2")
		r := other.Record(t.Context(), run, o)
		if rec, ok := other.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindHold || !strings.Contains(r.Decision, "kind=hold") {
			t.Fatalf("hold replaced: %+v ok=%v decision=%q", rec, ok, r.Decision)
		}
		run, o = blocked("reviewer", "CHANGES", "CHANGES: x", 8, 20, headA, "d3")
		other.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(8); !ok || rec.Kind != bookkeeping.KindFix {
			t.Fatalf("issue 8 = %+v ok=%v", rec, ok)
		}
		if rec, _ := k.DecisionOf(7); rec.Kind != bookkeeping.KindHold {
			t.Fatalf("issue 7 = %+v", rec)
		}
		_ = h
	})

	t.Run("AC12 no decision closes, completes or moves to Done", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		for i, tc := range [][2]string{{"validator", "ALREADY_FIXED"}, {"validator", "DUPLICATE"}, {"planner", "BLOCKED"}} {
			run, o := blocked(tc[0], tc[1], tc[1]+": x", 7+i, 0, "", "d"+strconv.Itoa(i))
			k.Record(t.Context(), run, o)
		}
		for _, w := range h.writes {
			if strings.HasPrefix(w, "close-issue") || strings.Contains(w, "pipeline:done") || strings.Contains(w, "Done") {
				t.Fatalf("a decision wrote %q", w)
			}
		}
	})
}

func containsAny(list []string, want string) bool {
	for _, s := range list {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

func TestBlockerDecisionLifecycle(t *testing.T) {
	t.Run("AC11 only the owner's unblock lifts the record", func(t *testing.T) {
		_, k, _, _ := decisionWorld(t)
		run, o := blocked("qa", "BLOCKED", "BLOCKED: permission: denied", 7, 19, headA, "d1")
		k.Record(t.Context(), run, o)
		run, o = blocked("reviewer", "CHANGES", "CHANGES: x", 7, 19, headA, "d2")
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindHold {
			t.Fatalf("hold did not survive a later outcome: %+v", rec)
		}
		// The owner's unblock (the gate clearing the label) lifts the record.
		k.Gate(t.Context(), bookkeeping.GateAsk{Issue: 7, Stage: "validator"})
		if _, ok := k.DecisionOf(7); ok {
			t.Fatal("the gate's unblock kept the record")
		}
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindFix {
			t.Fatalf("fresh blocker = %+v", rec)
		}
	})

	t.Run("AC11 a verified owner unblock at a PR stage lifts the record", func(t *testing.T) {
		h, k, _, _ := decisionWorld(t)
		run, o := blocked("qa", "BLOCKED", "BLOCKED: permission: denied", 7, 19, headA, "d1")
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindHold {
			t.Fatalf("no hold kept: %+v", rec)
		}
		still := func(why string) {
			t.Helper()
			if _, ok := k.DecisionOf(7); !ok {
				t.Fatalf("the hold was lifted: %s", why)
			}
		}
		k.LiftDecision(t.Context(), 8, 0) // another issue's dispatch lifts nothing
		still("another issue's dispatch")
		// The PR is unreadable (no document) or still blocked: keep the hold.
		k.LiftDecision(t.Context(), 7, 19)
		still("unreadable PR")
		h.views = map[string]string{"view-pr 19": `{"labels":["pipeline:blocked"]}`}
		k.LiftDecision(t.Context(), 7, 19)
		still("PR still blocked")
		h.views = map[string]string{"view-pr 19": `{"labels":[]}`, "view-issue 7": `{"labels":["pipeline:blocked"]}`}
		k.LiftDecision(t.Context(), 7, 19)
		still("issue still blocked")
		// The owner removed the labels by hand: a later blocker is its own.
		h.views = map[string]string{"view-pr 19": `{"labels":[]}`}
		k.LiftDecision(t.Context(), 7, 19)
		run, o = blocked("qa", "BLOCKED", "BLOCKED: environment: docker down", 7, 19, headA, "d2")
		k.Record(t.Context(), run, o)
		if rec, ok := k.DecisionOf(7); !ok || rec.Kind != bookkeeping.KindRetry || rec.Reason != "environment" || rec.Dispatch != "d2" {
			t.Fatalf("later PR-stage blocker = %+v", rec)
		}
	})

	t.Run("AC10 a retry decision keeps the stop in an untargeted run", func(t *testing.T) {
		stop := loopStop("reason=environment")
		r := bookkeeping.Result{OK: true, Decision: "issue=7 kind=retry reason=environment next=retry", DecisionKind: bookkeeping.KindRetry}
		f, _ := holdFixture(0)
		if s := f.parkedWithDecision(7, r, stop); s.Kind != bookkeeping.StepStop || len(f.held) != 0 {
			t.Fatalf("a clone-wide stop was held: %+v %v", s, f.held)
		}
	})

	t.Run("AC10 an untargeted run goes on past a parked issue", func(t *testing.T) {
		stop := loopStop("reason=stage-blocked role=validator")
		r := bookkeeping.Result{OK: true, Decision: "issue=7 kind=escalate reason=duplicate next=ask-owner"}
		for _, tc := range []struct {
			target int
			want   bookkeeping.Kind
		}{{0, bookkeeping.StepNext}, {7, bookkeeping.StepStop}} {
			f, out := holdFixture(tc.target)
			f.showDecision(r)
			s := f.parkedWithDecision(7, r, stop)
			if s.Kind != tc.want || !strings.HasPrefix(out.String(), "decision issue=7 kind=escalate") {
				t.Fatalf("target %d: %+v %q", tc.target, s, out)
			}
			if tc.target == 0 && (len(f.held) != 1 || f.held[0] != 7) {
				t.Fatalf("issue 7 not held: %v", f.held)
			}
			if tc.target == 7 && s.Line != stop.Line {
				t.Fatalf("stop line changed: %q", s.Line)
			}
		}
		if s := (&foreground{}).parkedWithDecision(7, bookkeeping.Result{}, stop); s.Kind != bookkeeping.StepStop {
			t.Fatalf("an outcome with no decision was held: %+v", s)
		}
	})
}
