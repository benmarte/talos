package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func mapEngine(t *testing.T, policy string, extra ...string) (*Engine, string) {
	t.Helper()
	dir, env, git := processCheckout(t)
	engineFile(t, dir, "talos.pipeline.json", policy)
	git("commit", "-qam", "policy")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	env = append(env, extra...)
	c, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	e, err := Open(t.Context(), dir, env, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e, filepath.Join(filepath.Dir(dir), "private", "maps")
}

const mapPolicy = `{"vcs":{"provider":"github-api","repo":"example/project"},"base_branch":"main","pr":{"draft":false}`

func mapPages(t *testing.T, maps string) []string {
	t.Helper()
	pages, err := filepath.Glob(filepath.Join(maps, "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	for i, page := range pages {
		pages[i] = filepath.Base(page)
	}
	return pages
}

func TestRedrawPublishesThePageOfThisCheckoutOnly(t *testing.T) {
	e, maps := mapEngine(t, mapPolicy+`}`)
	if err := e.redraw(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := mapPages(t, maps); !slices.Contains(got, "example-project.html") {
		t.Fatalf("pages after a stage: %q", got)
	}

	// A second clone of a registered project must not take the page over, and
	// that is no failure of its own stage.
	other, _ := mapEngine(t, mapPolicy+`}`)
	other.Env = slices.DeleteFunc(slices.Clone(other.Env), func(s string) bool { return strings.HasPrefix(s, "TALOS_HOME=") })
	other.Env = append(other.Env, "TALOS_HOME="+filepath.Dir(maps))
	before, err := os.ReadFile(filepath.Join(maps, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.redraw(t.Context()); err != nil {
		t.Errorf("a stage in a second clone failed: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(maps, "index.json")); string(after) != string(before) {
		t.Error("a second clone took the registration over")
	}
}

func TestRedrawLeavesTheMapAlone(t *testing.T) {
	for _, tc := range []struct{ name, policy, env string }{
		{"off", mapPolicy + `,"map":{"enabled":false}}`, ""},
		{"inside a run, which draws itself", mapPolicy + `}`, "TALOS_RUN_PID=" + strconv.Itoa(os.Getpid())},
		{"read only", mapPolicy + `}`, "TALOS_RESULT_READONLY=1"},
	} {
		var extra []string
		if tc.env != "" {
			extra = []string{tc.env}
		}
		e, maps := mapEngine(t, tc.policy, extra...)
		if err := e.redraw(t.Context()); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if got := mapPages(t, maps); len(got) != 0 {
			t.Errorf("%s: drew %q", tc.name, got)
		}
	}
	e, maps := mapEngine(t, mapPolicy+`}`)
	engineFile(t, filepath.Dir(maps), "maps", "not a directory")
	if err := e.redraw(t.Context()); err == nil {
		t.Error("a page that could not be written was not reported")
	}
}

func TestSnapshotFeedsTheNextDraw(t *testing.T) {
	e, _ := mapEngine(t, mapPolicy+`}`)
	state := &router.State{PRs: []router.PR{{N: 19, Issue: 7, Head: strings.Repeat("a", 40), Stage: router.PRMerge}}}
	e.Snapshot(t.Context(), state)
	dir, err := e.Lanes.StateDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var kept bool
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if data, readErr := os.ReadFile(path); err == nil && readErr == nil && strings.Contains(string(data), strings.Repeat("a", 40)) {
			kept = true
		}
		return nil
	})
	if !kept {
		t.Error("the state of an operator's own command was not kept for the page")
	}
	e.Snapshot(t.Context(), nil)
	new(Engine).Snapshot(t.Context(), state)
}

func TestNotesNameTheirCommand(t *testing.T) {
	var got []string
	tell := func(line string) { got = append(got, line) }
	ctx := t.Context()
	note(ctx, "pr-head", "a\n\nb", tell)
	note(withNoteKey(ctx, "sweep"), "board", "c", tell)
	note(withNestedNotes(ctx, "gate"), "board", "d", tell)
	note(withoutNotes(ctx), "board", "never", tell)
	quiet := withoutNotes(withNoteKey(ctx, "post-merge"), "pr-checks-required")
	note(quiet, "pr-checks-required", "never", tell)
	note(quiet, "comment-pr", "e", tell)
	note(ctx, "board", "x", nil)
	want := []string{
		"note gate=pr-head msg=a", "note gate=pr-head msg=b", "note sweep=board msg=c",
		"note gate=post-merge msg=note post-merge=board msg=d", "note post-merge=comment-pr msg=e",
	}
	if !slices.Equal(got, want) {
		t.Errorf("notes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	got = nil
	var trouble landingTrouble
	note(trouble.keep(ctx), "merge-pr", "refused", tell)
	if len(got) != 0 {
		t.Errorf("a landing in progress spoke: %q", got)
	}
	trouble.tell(nil)
	trouble.tell(tell)
	if !slices.Equal(got, []string{"note post-merge=merge-pr msg=refused"}) {
		t.Errorf("the failed landing said %q", got)
	}
}

func TestLandingRelaysBoardWarningsEvenOnSuccess(t *testing.T) {
	var got []string
	tell := func(line string) { got = append(got, line) }
	var trouble landingTrouble
	ctx := trouble.keep(t.Context())
	const collision = "warn reason=board-states-collide statuses=in_progress,in_review"
	note(ctx, "board", collision, tell)
	note(ctx, "merge-pr", "diagnostic", tell)
	want := []string{"note post-merge=board msg=" + collision}
	if !slices.Equal(got, want) {
		t.Fatalf("successful landing: got %q, want %q", got, want)
	}
	trouble.tell(tell)
	if !slices.Equal(got, append(want, "note post-merge=merge-pr msg=diagnostic")) {
		t.Fatalf("landing failure lost a diagnostic or repeated a warning: %q", got)
	}
}

type failingClient struct{ err error }

func (f failingClient) Do(context.Context, string, []string, []byte) ([]byte, error) {
	return nil, f.err
}

func TestLandingNotesSkipBareStatuses(t *testing.T) {
	for text, want := range map[string]int{"github: HTTP 409 on merge-pr": 1, "pipeline-vcs: pr-is-draft: exit status 1": 0} {
		var got []string
		cause := errors.New(text)
		_, err := landingNotes{failingClient{cause}, func(s string) { got = append(got, s) }}.Do(t.Context(), "merge-pr", nil, nil)
		if !errors.Is(err, cause) || len(got) != want {
			t.Errorf("%q: %v, told %q", text, err, got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	landingNotes{failingClient{context.Canceled}, func(s string) { t.Errorf("a cancelled call said %q", s) }}.Do(ctx, "merge-pr", nil, nil)
}

var _ landing.Client = landingNotes{}

func TestFailedStageSaysHow(t *testing.T) {
	x := Execution{Request: prompt.Request{Role: "developer"}, Result: runner.Result{ExitCode: 3, Class: runner.ClassTask, FailedOutput: "/tmp/x\n.out"}}
	if s := executionStop(x, nil); s.Failure != "agent-failed rc=3 /tmp/x?.out" || s.Exit != 1 {
		t.Errorf("%+v", s)
	}
	if s := executionStop(Execution{}, errors.New("no program")); s.Failure != "runner-failed" {
		t.Errorf("%+v", s)
	}
	var out strings.Builder
	f := foreground{role: "developer", opt: RunOptions{Stdout: &out, Stderr: &out}}
	r := f.finish(dispatchFailed("agent-failed rc=3 /tmp/x"))
	if r.Failure != "agent-failed" || r.Exit != 1 || r.Line != "reason=dispatch-failed role=developer" ||
		!strings.Contains(out.String(), "dispatch-failed role=developer reason=agent-failed rc=3 /tmp/x\n") {
		t.Errorf("%+v %q", r, &out)
	}
	if got := (control.End{Failure: r.Failure, ExitStatus: 1}).Result(false); got != "failed:agent-failed" {
		t.Errorf("run --list would say %q", got)
	}
}

func TestTurnLimitStopLine(t *testing.T) {
	turns, limit := int64(91), int64(90)
	stop := func(a runner.Attempt, saved string) bookkeeping.Step {
		a.Detail, a.Class, a.Index, a.Elapsed = "turn-limit", runner.ClassTask, 2, 12*time.Second
		x := Execution{Request: prompt.Request{Role: "developer"}, Result: runner.Result{ExitCode: 1, Class: runner.ClassTask,
			FailedOutput: "/tmp/x.out", Attempts: []runner.Attempt{a}}}
		if saved != "" {
			x.saved = lanes.SaveResult{State: lanes.SaveDone, Ref: saved}
		}
		return executionStop(x, nil)
	}
	t.Run("AC3 names the turn limit with what is known", func(t *testing.T) {
		full := stop(runner.Attempt{Runner: runner.Claude, Model: "m-1", Turns: &turns, TurnLimit: &limit}, "")
		want := "turn-limit rc=1 runner=claude model=m-1 attempt=2 elapsed_s=12 turns=91 limit=90 /tmp/x.out"
		if full.Failure != want || full.Exit != 1 {
			t.Errorf("%+v, want %q", full, want)
		}
		bare := stop(runner.Attempt{Runner: runner.Claude, Turns: &turns}, "refs/talos/wip/1")
		if want := "turn-limit rc=1 runner=claude attempt=2 elapsed_s=12 turns=91 /tmp/x.out ref=refs/talos/wip/1"; bare.Failure != want {
			t.Errorf("%q, want %q", bare.Failure, want)
		}
		var out strings.Builder
		f := foreground{role: "developer", opt: RunOptions{Stdout: &out, Stderr: &out}}
		r := f.finish(full)
		if !strings.Contains(out.String(), "dispatch-failed role=developer reason="+want+"\n") || r.Failure != "turn-limit" ||
			r.Detail != "rc=1 runner=claude model=m-1 attempt=2 elapsed_s=12 turns=91 limit=90" {
			t.Errorf("%+v %q", r, &out)
		}
		if got := (control.End{Failure: r.Failure, ExitStatus: 1}).Result(false); got != "failed:turn-limit" {
			t.Errorf("run --list would say %q", got)
		}
		for _, other := range []string{"timeout", "canceled", ""} {
			x := Execution{Result: runner.Result{ExitCode: 3, Class: runner.ClassTask, Attempts: []runner.Attempt{{Detail: other}}}}
			if s := executionStop(x, nil); s.Failure != "agent-failed rc=3" {
				t.Errorf("%q: %q", other, s.Failure)
			}
		}
	})
}

// Events name the runner and model the checkout is configured with only when
// the caller knows no better.
func TestStageEventsNameTheConfiguredRunner(t *testing.T) {
	e, _ := mapEngine(t, mapPolicy+`,"agents":{"runner":"codex","model":"base","roles":{"qa":{"model":"small"}}}}`)
	for _, s := range []events.Stage{
		{Event: "qa", Role: "qa"}, {Event: "merged", Role: "orchestrator"}, {Event: "docs", Role: "docs", Runner: "claude", Model: "own"},
	} {
		s.Issue = events.Count(7)
		if err := e.postStage(t.Context(), s, events.Identity{}, false); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := e.Lanes.StateDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(string(data)) {
		var row struct{ Event, Runner, Model string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row.Event+" "+row.Runner+" "+row.Model)
	}
	if want := []string{"qa codex small", "merged codex base", "docs claude own"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}
