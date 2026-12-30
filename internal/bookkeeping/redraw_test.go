package bookkeeping

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestDoneRedrawsTheMapLast(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		stop bool // the caller gave up during the draw
		want string
	}{
		{"drawn", nil, false, ""},
		{"failed", errors.New("private path"), false, "map-failed"},
		{"given up", errors.New("canceled"), true, ""},
	} {
		w := newWorld(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w.env.Redraw = func(context.Context) error {
			w.log("redraw")
			if tc.stop {
				cancel()
			}
			return tc.err
		}
		r := w.keeper(t).Done(ctx, Done{Role: "validator", Issue: 42, Verdict: "CONFIRMED", Summary: []byte("ok")})
		same(t, tc.name+": warned", strings.Contains(r.Output, "warn reason=map-failed\n"), tc.want != "")
		same(t, tc.name+": drawn", w.calls("redraw"), 1)
		if at := slices.Index(w.journal, "redraw"); slices.ContainsFunc(w.journal[at:], func(s string) bool { return strings.HasPrefix(s, "event ") }) {
			t.Errorf("%s: the page was drawn before the log was complete: %q", tc.name, w.journal)
		}
		if strings.Contains(r.Output, "private") {
			t.Errorf("%s: the cause is in the answer: %q", tc.name, r.Output)
		}
		if !tc.stop && !strings.HasSuffix(r.Output, "next=continue\n") {
			t.Errorf("%s: next is not the last line: %q", tc.name, r.Output)
		}
	}
	w := newWorld(t)
	w.env.Redraw = func(context.Context) error { w.log("redraw"); return nil }
	w.keeper(t).Done(t.Context(), Done{Role: "robot", Issue: 42, Summary: []byte("x")})
	same(t, "a refused call draws", w.calls("redraw"), 0)
}

// What a provider says beside a successful answer reaches the operator as a
// note under the verb that it came with.
func TestDoneRelaysProviderNotices(t *testing.T) {
	type key struct{}
	w := newWorld(t)
	var notes []string
	w.env.Note = func(line string) { notes = append(notes, line) }
	w.env.Notices = func(ctx context.Context, tell func(string)) context.Context {
		return context.WithValue(ctx, key{}, tell)
	}
	w.env.Board = func(ctx context.Context, issue int, column string) (BoardAnswer, error) {
		return BoardAnswer{Note: "first\nsecond"}, nil
	}
	w.say("view-issue", `{"body":"b","labels":[],"comments":[]}`)
	k, err := New(clientFunc(func(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
		if tell, ok := ctx.Value(key{}).(func(string)); ok && verb == "view-issue" {
			tell("view-issue --spec: using an unmarked comment\nnext=forged")
		}
		return w.Do(ctx, verb, args, body)
	}), func(key string) (any, bool) { v, ok := w.cfg[key]; return v, ok }, w.env)
	if err != nil {
		t.Fatal(err)
	}
	k.Done(t.Context(), Done{Role: "pm", Issue: 42, Summary: []byte("ok")})
	k.Done(t.Context(), Done{Role: "validator", Issue: 42, Verdict: "CONFIRMED", Summary: []byte("ok")})
	for _, want := range []string{"note done=view-issue msg=view-issue --spec: using an unmarked comment", "note done=board msg=first", "note done=board msg=second"} {
		if !slices.Contains(notes, want) {
			t.Errorf("no %q in %q", want, notes)
		}
	}
	for _, line := range notes {
		if !strings.HasPrefix(line, "note ") || strings.Contains(line, "\n") {
			t.Errorf("a notice made a line of its own: %q", line)
		}
	}
}

func TestFixRoundRelaysBoardNoticesBeforeRedispatch(t *testing.T) {
	const collision = "warn reason=board-states-collide statuses=in_progress,in_review"
	const claimWarning = "pipeline-vcs: assign-issue: WARNING -- could not read #42's current assignee; leaving it untouched"
	type key struct{}
	for _, writeErr := range []error{nil, errors.New("board write refused")} {
		w := newWorld(t)
		var notes []string
		w.env.Note = func(line string) { notes = append(notes, line) }
		w.env.Notices = func(ctx context.Context, tell func(string)) context.Context {
			return context.WithValue(ctx, key{}, tell)
		}
		w.env.Board = func(ctx context.Context, issue int, column string) (BoardAnswer, error) {
			if tell, ok := ctx.Value(key{}).(func(string)); ok {
				tell("pipeline-vcs: assign-issue: #42 already assigned to operator; preserving")
				tell(claimWarning)
				tell(collision)
			}
			if writeErr != nil {
				return BoardAnswer{}, writeErr
			}
			return BoardAnswer{Note: "board disabled; skipping status update for #42\nalready in progress"}, nil
		}
		w.say("record-attempt", "stage=qa count=1 total=3")
		a := w.keeper(t).Gate(t.Context(), GateAsk{Issue: 42, Stage: "qa", PR: 57})
		want := []string{"note gate=board msg=" + claimWarning, "note gate=board msg=" + collision}
		if writeErr == nil {
			want = append(want, "note gate=board msg=already in progress")
		}
		if !slices.Equal(notes, want) || a.Verdict != "redispatch" || strings.Contains(a.Output, collision) {
			t.Errorf("write err=%v: notes=%q want=%q, gate=%q", writeErr, notes, want, a.Output)
		}
	}
}

type clientFunc func(context.Context, string, []string, []byte) ([]byte, error)

func (f clientFunc) Do(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
	return f(ctx, verb, args, body)
}
