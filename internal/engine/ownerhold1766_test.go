package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
)

// #1766: a developer question on a pull request holds that PR from the merge
// and every other stage, in a queue run and in a targeted one, with nothing
// but the state the stop left behind: the labels may all be gone and the head
// may carry every approval.

type ownerProvider struct {
	journal []string
	thread  string
}

func (p *ownerProvider) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	line := strings.Join(append([]string{verb}, args...), " ")
	p.journal = append(p.journal, line)
	switch verb {
	case "current-user":
		return []byte("bot\n"), nil
	case "read-comments":
		return []byte(p.thread), nil
	}
	return nil, nil
}

func (p *ownerProvider) count(prefix string) int {
	n := 0
	for _, l := range p.journal {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func ownerThread(t *testing.T, bodies ...string) string {
	t.Helper()
	type entry struct {
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Body string `json:"body"`
	}
	doc := struct {
		Comments []entry `json:"comments"`
	}{Comments: []entry{}}
	for _, b := range bodies {
		var e entry
		e.Author.Login, e.Body = "bot", b
		doc.Comments = append(doc.Comments, e)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const ownerQuestion1766 = "Design decision needed: developer blocked PR #12. The developer stopped on this PR without finishing it; its reason is in its blocked comment on issue #9.\n\n<!-- talos:needs-owner -->"

func ownerFixture(t *testing.T, issue int, state string, comments bool) (*foreground, *ownerProvider, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	if state != "" {
		if err := os.WriteFile(filepath.Join(dir, "talos-owner-question.9"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := map[string]any{"vcs.provider": "github", "comments.enabled": comments, "comments.header": "**Agent:** {role} (talos)"}
	p := &ownerProvider{thread: ownerThread(t, ownerQuestion1766)}
	k, err := bookkeeping.New(p, func(key string) (any, bool) { v, ok := cfg[key]; return v, ok }, bookkeeping.Env{
		StateDir: dir,
		Event:    func(context.Context, bookkeeping.Event) error { return nil },
		Notify:   func(context.Context, bookkeeping.Notice) error { return nil },
		Board: func(context.Context, int, string) (bookkeeping.BoardAnswer, error) {
			return bookkeeping.BoardAnswer{}, nil
		},
		Spend:        func(context.Context, int, int, bool) (string, error) { return "", nil },
		LeaseRelease: func(context.Context, int) error { return nil },
		SpecCheck:    func(context.Context, []byte, bool) (bookkeeping.Check, error) { return bookkeeping.Check{}, nil },
		MarkerRows:   func(context.Context, string) ([]bookkeeping.MarkerRow, error) { return nil, nil },
		StageApplies: func(context.Context, string, []byte) (bool, error) { return true, nil },
		Flow:         func(context.Context, int, []string, bool) (bookkeeping.Flow, error) { return bookkeeping.Flow{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	out, errOut := new(bytes.Buffer), new(bytes.Buffer)
	f := &foreground{e: &Engine{Env: []string{"TALOS_RETRY_SLEEP_SCALE=0"}}, keeper: k, opt: RunOptions{Issue: issue, Stdout: out, Stderr: errOut}}
	return f, p, out, errOut
}

func TestOwnerQuestionHoldsTheMergeInATargetedRun(t *testing.T) {
	f, p, _, errOut := ownerFixture(t, 9, "asked\n12\n", true)
	s := f.merge(context.Background(), mergeAction(12, 9))
	if s.Kind != bookkeeping.StepStop || s.Exit != 0 || !strings.HasPrefix(s.Line, "action=wait reason=owner") || !strings.Contains(s.Line, "hint=developer-question") {
		t.Fatalf("the merge went on: %+v", s)
	}
	if !strings.Contains(errOut.String(), "Reply to its question there; removing labels does not move it on, then: talos run --issue 9") {
		t.Errorf("hint: %q", errOut)
	}
	for _, verb := range []string{"merge-pr", "pr-mergeable", "sync-base", "post-approval"} {
		if p.count(verb) != 0 {
			t.Errorf("%s ran under the hold: %v", verb, p.journal)
		}
	}
	if p.count("mark-needs-owner 12") != 1 {
		t.Errorf("the label was not put back: %v", p.journal)
	}
}

func TestOwnerQuestionHoldsOnlyItsIssueInAQueueRun(t *testing.T) {
	f, _, out, _ := ownerFixture(t, 0, "asked\n12\n", true)
	s := f.merge(context.Background(), mergeAction(12, 9))
	if s.Kind != bookkeeping.StepNext || !strings.Contains(out.String(), "warn reason=issue-held issue=9 hold=durable detail=developer-question") {
		t.Fatalf("queue: %+v %q", s, out)
	}
	if len(f.held) != 1 || f.held[0] != 9 {
		t.Errorf("held %v", f.held)
	}
}

func TestOwnerQuestionWithCommentsOffStillHolds(t *testing.T) {
	f, p, _, errOut := ownerFixture(t, 9, "owed\n12\n", false)
	s := f.merge(context.Background(), mergeAction(12, 9))
	if s.Kind != bookkeeping.StepStop || !strings.Contains(s.Line, "hint=developer-question-comments-off") || len(p.journal) != 0 {
		t.Fatalf("%+v %v", s, p.journal)
	}
	if !strings.Contains(errOut.String(), "Turn comments on; the next run asks the question there") {
		t.Errorf("hint: %q", errOut)
	}
}

func TestOwnerReplyTurnsTheMergeIntoTheDeveloperRound(t *testing.T) {
	f, p, _, _ := ownerFixture(t, 9, "asked\n12\n", true)
	p.thread = ownerThread(t, ownerQuestion1766, "Do both fixes and add tests.")
	s := f.merge(context.Background(), mergeAction(12, 9))
	if s.Kind != bookkeeping.StepRound || s.Round == nil || s.Round.Stage != "developer" || !s.Round.Answered {
		t.Fatalf("no developer round: %+v", s)
	}
}

func TestNoOwnerQuestionLeavesTheMergeAlone(t *testing.T) {
	f, p, _, _ := ownerFixture(t, 9, "", true)
	s := f.ownerHeld(context.Background(), 12, 9)
	if s.Kind != "" || len(p.journal) != 0 {
		t.Fatalf("held without a question: %+v %v", s, p.journal)
	}
}

func mergeAction(pr, issue int) router.Action {
	return router.Action{Kind: router.Merge, PR: pr, Issue: issue}
}
