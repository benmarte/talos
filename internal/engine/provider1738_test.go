package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func TestStageRunnerProviderSlots1738(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		slots       map[string]int
		adaptive    bool
		bad         bool
	}{
		{"absent", ``, nil, false, false},
		{"empty", `,"admission":{"provider_slots":[]}`, nil, false, false},
		{"sized", `,"admission":{"provider_slots":["claude=2"]}`, map[string]int{"claude": 2}, false, false},
		{"adaptive", `,"admission":{"provider_slots":["claude=2"],"mode":"adaptive"}`, map[string]int{"claude": 2}, true, false},
		{"static", `,"admission":{"provider_slots":["claude=2"],"mode":"static"}`, map[string]int{"claude": 2}, false, false},
		{"zero", `,"admission":{"provider_slots":["claude=0"]}`, nil, false, true},
		{"over", `,"admission":{"provider_slots":["claude=65"]}`, nil, false, true},
		{"duplicate", `,"admission":{"provider_slots":["claude=1","claude=2"]}`, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := executionFixture(t, `{"runner":"claude"}`, tc.extra)
			r, err := e.stageRunner()
			if tc.bad {
				if err == nil {
					t.Fatalf("invalid slots accepted: %+v", r.Providers)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Providers.Slots) != len(tc.slots) || r.Providers.Adaptive != tc.adaptive {
				t.Fatalf("slots=%v adaptive=%v, want %v %v", r.Providers.Slots, r.Providers.Adaptive, tc.slots, tc.adaptive)
			}
			for k, v := range tc.slots {
				if r.Providers.Slots[k] != v {
					t.Fatalf("slots=%v, want %v", r.Providers.Slots, tc.slots)
				}
			}
		})
	}
}

func TestProviderSlotWaitHonorsStopAndDetached1738(t *testing.T) {
	slot := router.Action{Kind: router.Wait, Reason: "provider-slot"}
	run := func(mut func(f *foreground)) (*foreground, bookkeeping.Step, string) {
		f, log := retryFixture(0)
		f.opt.WaitRetry = false
		mut(f)
		step := f.awaitProvider(t.Context(), slot)
		return f, step, log.String()
	}
	// The queue is the default: no --wait-retry still sleeps.
	f, step, log := run(func(*foreground) {})
	if !strings.Contains(log, "wait-retry sleep=") || f.opt.WaitRetry {
		t.Fatalf("default slot wait did not queue or leaked WaitRetry: %+v %q", step, log)
	}
	// A stop request wins over the queue and never sleeps.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f2, log2 := retryFixture(0)
	f2.opt.WaitRetry = false
	step = f2.awaitProvider(ctx, slot)
	if step.Kind != bookkeeping.StepStop || !strings.Contains(step.Line, "stop-requested") || f2.opt.WaitRetry || strings.Contains(log2.String(), "wait-retry") {
		t.Fatalf("stop not honored: %+v", step)
	}
	for name, mut := range map[string]func(*foreground){
		"detached": func(f *foreground) { f.detached = true },
		"refill":   func(f *foreground) { f.opt.Refill = "x" },
	} {
		f, step, log := run(mut)
		if strings.Contains(log, "wait-retry") || step.Kind != bookkeeping.StepStop || f.opt.WaitRetry {
			t.Errorf("%s queued: %+v %q", name, step, log)
		}
	}
}

func TestDeferProviderPassesOverExhaustedAccount1738(t *testing.T) {
	wait := &runner.ProviderWait{Reason: "provider-quota", Account: "bare:claude"}
	d := deferredStage{role: "developer"}
	for _, tc := range []struct {
		name, extra string
		issue       int
		retry       bool
		deferred    bool
	}{
		{"pooled", `,"admission":{"provider_slots":["claude=1"]}`, 0, false, true},
		{"pooled-wait-retry", `,"admission":{"provider_slots":["claude=1"]}`, 0, true, true},
		{"unpooled", ``, 0, false, false},
		{"unpooled-wait-retry", ``, 0, true, false},
		{"named-issue", `,"admission":{"provider_slots":["claude=1"]}`, 7, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, log := retryFixture(tc.issue)
			f.e = executionFixture(t, `{"runner":"claude"}`, tc.extra)
			f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0", "TALOS_NOW=1000")
			f.opt.WaitRetry = tc.retry
			step := f.deferProvider(t.Context(), d, wait)
			if tc.deferred {
				if step.Kind != bookkeeping.StepNext || len(f.deferred) != 1 || strings.Contains(log.String(), "wait-retry") {
					t.Fatalf("not deferred: %+v %q", step, log)
				}
				return
			}
			if len(f.deferred) != 0 {
				t.Fatalf("deferred: %+v", f.deferred)
			}
			slept := strings.Contains(log.String(), "wait-retry sleep=")
			if slept != tc.retry || (!tc.retry && step.Kind != bookkeeping.StepStop) {
				t.Fatalf("retry=%v slept=%v step=%+v log=%q", tc.retry, slept, step, log)
			}
		})
	}
}

func TestProviderAnswerObservesQuotaWithoutPool1738(t *testing.T) {
	e := executionFixture(t, `{"runner":"claude"}`, ``)
	root := t.TempDir()
	common := filepath.Join(root, "git", "talos")
	if err := os.MkdirAll(filepath.Join(root, "git", ".talos"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := router.Action{Kind: router.Dispatch, Stage: router.StageDeveloper, Issue: 5}
	w, err := e.providerAnswer(t.Context(), common, a)
	if err != nil || w != nil {
		t.Fatalf("no mark must not wait: %+v %v", w, err)
	}
	marks := runner.DownMarks{Path: filepath.Join(root, "git", ".talos", "providers.json")}
	if err := marks.Mark("bare:claude", "provider-quota", 600); err != nil {
		t.Fatal(err)
	}
	w, err = e.providerAnswer(t.Context(), common, a)
	if err != nil || w == nil || w.Reason != "provider-quota" {
		t.Fatalf("mark not observed without a pool: %+v %v", w, err)
	}
	f, log := retryFixture(5)
	f.opt.WaitRetry = false
	step := f.wait(t.Context(), providerWait(w).Action)
	if step.Kind != bookkeeping.StepStop || step.Exit != 0 || strings.Contains(log.String(), "wait-retry") {
		t.Fatalf("quota wait without --wait-retry: %+v %q", step, log)
	}
}
