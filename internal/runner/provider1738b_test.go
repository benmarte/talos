package runner

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestPendingAdmissionWaitsForProvider1778(t *testing.T) {
	h := newHarness(t)
	h.runner.Providers = Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 1}}
	req := drive1738(h)
	commits := 0
	commit := func(context.Context) error {
		if extra, err := h.runner.Providers.Acquire("bare:claude"); !errors.Is(err, ErrProviderFull) {
			if extra != nil {
				extra.Release()
			}
			t.Fatalf("admission ran without owning the provider slot: %v", err)
		}
		commits++
		return nil
	}
	req.BeforeLaunch = commit
	slot, err := h.runner.Providers.Acquire("bare:claude")
	if err != nil {
		t.Fatal(err)
	}
	wait := h.run(req)
	slot.Release()
	if wait.Wait == nil || wait.Wait.Reason != "provider-slot" || commits != 0 || len(h.calls("claude")) != 0 {
		t.Fatalf("charged while waiting: %+v commits=%d", wait, commits)
	}
	req.BeforeLaunch = func(context.Context) error { return errors.New("head changed") }
	if refused := h.run(req); refused.ExitCode == 0 || len(h.calls("claude")) != 0 {
		t.Fatalf("runner launched despite refused admission: %+v", refused)
	}
	req.BeforeLaunch = commit
	if resumed := h.run(req); resumed.ExitCode != 0 || commits != 1 || len(h.calls("claude")) != 1 {
		t.Fatalf("resume: %+v commits=%d", resumed, commits)
	}
}

func downMarks1738(h *harness) DownMarks {
	return DownMarks{Path: filepath.Join(h.dir, ".talos", "providers.json")}
}

func drive1738(h *harness) Request {
	req := h.request()
	req.Driven = true
	return req
}

// AC1 (rows written by the agent's own DownMarks.Mark, in every key form it
// writes) and AC2 (the primary is down, the fallback is up: it is dispatched).
func TestMarkedPrimaryGoesToFallback1738(t *testing.T) {
	for _, tc := range []struct {
		name, mark, profile string
		wantFallback        bool
	}{
		{"bare account", "bare:claude", "", true},
		{"bare runner key", "claude", "", true},
		{"profile account", "profile:work:claude", "work", true},
		{"profile held by its runner key", "claude", "work", true},
		{"a bare-scoped mark is not the profile's", "bare:claude", "work", false},
		{"another profile's mark", "profile:other:claude", "work", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
			if tc.profile != "" {
				h.runner.Config.Profile = tc.profile
				h.runner.Config.Profiles = map[string]Agents{tc.profile: {}}
			}
			if err := downMarks1738(h).Mark(tc.mark, quotaReason, 600); err != nil {
				t.Fatal(err)
			}
			result := h.run(drive1738(h))
			equal(t, "exit", result.ExitCode, 0)
			if tc.wantFallback {
				equal(t, "claude calls", len(h.calls("claude")), 0)
				equal(t, "codex calls", len(h.calls("codex")), 1)
			} else {
				equal(t, "claude calls", len(h.calls("claude")), 1)
				equal(t, "codex calls", len(h.calls("codex")), 0)
			}
		})
	}
}

// With every runner of the chain down, the one answer is a wait that ends with
// the first mark.
func TestChainWaitsOnlyWhenEveryRunnerIsDown1738(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	marks := downMarks1738(h)
	common := filepath.Join(h.dir, ".git")
	ask := Request{Role: "developer", Dir: h.dir, Env: h.env, Driven: true}
	if err := marks.Mark("bare:claude", quotaReason, 600); err != nil {
		t.Fatal(err)
	}
	if wait, err := h.runner.Availability(ask, common); err != nil || wait != nil {
		t.Fatalf("fallback is up: %+v %v", wait, err)
	}
	if err := marks.Mark("codex", quotaReason, 300); err != nil {
		t.Fatal(err)
	}
	wait, err := h.runner.Availability(ask, common)
	if err != nil || wait == nil || wait.Reason != quotaReason || wait.RetryAfter > 300 || wait.Account != "codex" {
		t.Fatalf("both down must wait for the first end: %+v %v", wait, err)
	}
}

// AC4: a mark has an end, and a second limit sets the role aside again.
func TestMarkHasAnEndAndIsSetAgain1738(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	marks := downMarks1738(h)
	common := filepath.Join(h.dir, ".git")
	ask := Request{Role: "developer", Dir: h.dir, Env: h.env, Driven: true}
	if err := marks.Mark("bare:claude", quotaReason, -5); err != nil { // already over
		t.Fatal(err)
	}
	if marks.Watch("bare:claude") != 0 {
		t.Fatal("an ended mark still counts")
	}
	if s, name := marks.QuotaHold("bare:claude"); s != 0 || name != "" {
		t.Fatalf("an ended mark holds: %d %q", s, name)
	}
	if ready, wait, err := (Providers{}).Availability(marks, []Candidate{{Account: "bare:claude"}}); err != nil || wait != nil || len(ready) != 1 {
		t.Fatalf("an ended mark set the account aside: %v %+v %v", ready, wait, err)
	}
	// The role runs on its primary again; a second limit sets it aside again.
	h.fake("claude", fake{Exit: 1, Stderr: "You've hit your limit\n"})
	equal(t, "exit", h.run(drive1738(h)).ExitCode, 0)
	equal(t, "claude ran after the end", len(h.calls("claude")), 1)
	equal(t, "codex took over", len(h.calls("codex")), 1)
	if marks.Watch("bare:claude") <= 0 {
		t.Fatal("the second limit left no mark")
	}
	if wait, err := h.runner.Availability(ask, common); err != nil || wait != nil {
		t.Fatalf("fallback still up: %+v %v", wait, err)
	}
	equal(t, "exit", h.run(drive1738(h)).ExitCode, 0)
	equal(t, "claude is set aside again", len(h.calls("claude")), 1)
	equal(t, "codex calls", len(h.calls("codex")), 2)
}

// With no fallback, the one answer matches each key form that the agent writes.
func TestAvailabilityMatchesEveryKeyForm1738(t *testing.T) {
	for _, tc := range []struct {
		name, mark, profile string
		wantAccount         string // "" is ready
	}{
		{"bare account", "bare:claude", "", "claude"},
		{"bare runner key", "claude", "", "claude"},
		{"profile account", "profile:work:claude", "work", "profile:work:claude"},
		{"profile runner key", "claude", "work", "claude"},
		{"bare scope spares the profile", "bare:claude", "work", ""},
		{"another profile", "profile:other:claude", "work", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.profile != "" {
				h.runner.Config.Profile = tc.profile
				h.runner.Config.Profiles = map[string]Agents{tc.profile: {}}
			}
			if err := downMarks1738(h).Mark(tc.mark, quotaReason, 600); err != nil {
				t.Fatal(err)
			}
			wait, err := h.runner.Availability(Request{Role: "developer", Dir: h.dir, Env: h.env, Driven: true}, filepath.Join(h.dir, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantAccount == "" {
				if wait != nil {
					t.Fatalf("held: %+v", wait)
				}
				return
			}
			if wait == nil || wait.Account != tc.wantAccount || wait.Reason != quotaReason {
				t.Fatalf("not held by %s: %+v", tc.wantAccount, wait)
			}
		})
	}
}

// AC8: a limit on one model lowers no pool and holds up only that model.
func TestModelLimitLowersNoPoolAndHoldsOnlyThatModel1738(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Model: "opus", Roles: map[string]Role{"qa": {Model: "sonnet"}}}
	h.runner.Providers.Slots = map[string]int{"claude": 2}
	h.runner.Providers.Adaptive = true
	h.fake("claude", fake{Exit: 1, Stdout: "You've hit your Opus limit · resets 3pm\n"})
	result := h.run(h.request()) // the real marking path, not a hand-written row
	if result.Quota == nil || result.Quota.Model != "opus" {
		t.Fatalf("not a model quota: %+v", result.Quota)
	}
	equal(t, "a model row", strings.Contains(h.marks(), "model:bare:claude:opus"), true)
	equal(t, "no account row", strings.Contains(h.marks(), `"claude"`), false)

	common := filepath.Join(h.dir, ".git")
	ask := func(role string) *ProviderWait {
		t.Helper()
		w, err := h.runner.Availability(Request{Role: role, Dir: h.dir, Env: h.env, Driven: true}, common)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if w := ask("developer"); w == nil || w.Model != "opus" || w.Reason != quotaReason {
		t.Fatalf("the opus role is not held: %+v", w)
	}
	if w := ask("qa"); w != nil {
		t.Fatalf("the sonnet role was held: %+v", w)
	}
	pool := func() int {
		var held []*Slot
		for {
			s, err := h.runner.Providers.Acquire("bare:claude")
			if err != nil {
				break
			}
			held = append(held, s)
		}
		for _, s := range held {
			s.Release()
		}
		return len(held)
	}
	equal(t, "pool size after a model limit", pool(), 2)
	// An account-wide limit does lower the adaptive pool: the contrast.
	if err := h.runner.Providers.Quota("bare:claude"); err != nil {
		t.Fatal(err)
	}
	equal(t, "pool size after an account limit", pool(), 1)
}
