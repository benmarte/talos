package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProviderSlotsParse1738(t *testing.T) {
	sizes, err := ParseProviderSlots([]string{"claude=1", "work=64", "codex=3"})
	if err != nil || sizes["claude"] != 1 || sizes["work"] != 64 || sizes["codex"] != 3 {
		t.Fatalf("valid entries: %v %v", sizes, err)
	}
	for _, bad := range []string{"claude=0", "claude=65", "claude=100", "claude=-1", "claude=03", "claude=", "=3", "claude=x", "claude=1.5", "a/b=1", "../x=1", " claude=1"} {
		if _, err := ParseProviderSlots([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if sizes, err := ParseProviderSlots([]string{}); err != nil || len(sizes) != 0 {
		t.Errorf("empty list opts out: %v %v", sizes, err)
	}
	if _, err := ParseProviderSlots([]string{"claude=2", "claude=2"}); err == nil {
		t.Error("a duplicate entry was accepted")
	}
}

func TestProviderPools1738(t *testing.T) {
	p := Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 2, "work": 1}}
	// A profile entry overrides its runner's size; other profiles use the runner's.
	work, err := p.Acquire("profile:work:claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire("profile:work:claude"); !errors.Is(err, ErrProviderFull) {
		t.Fatalf("profile size 1: %v", err)
	}
	// Separate pools: another profile and the bare runner are untouched.
	var held []*Slot
	for _, account := range []string{"profile:other:claude", "profile:other:claude", "bare:claude", "bare:claude"} {
		s, err := p.Acquire(account)
		if err != nil || s == nil {
			t.Fatalf("%s: %v %v", account, s, err)
		}
		held = append(held, s)
	}
	for _, account := range []string{"profile:other:claude", "bare:claude"} {
		if _, err := p.Acquire(account); !errors.Is(err, ErrProviderFull) {
			t.Errorf("%s at runner size 2: %v", account, err)
		}
	}
	// A profile entry is that profile's size on any runner, in a pool of its own.
	other, err := p.Acquire("profile:work:codex")
	if err != nil || other == nil {
		t.Fatalf("profile pool on another runner: %v %v", other, err)
	}
	if _, err := p.Acquire("profile:work:codex"); !errors.Is(err, ErrProviderFull) {
		t.Errorf("profile pool on another runner: %v", err)
	}
	other.Release()
	// A runner without an entry has no limit.
	if s, err := p.Acquire("bare:codex"); s != nil || err != nil {
		t.Errorf("unpooled runner: %v %v", s, err)
	}
	work.Release()
	for _, s := range held {
		s.Release()
	}
}

func TestProviderSlotsShareDirNotCount1738(t *testing.T) {
	dir := t.TempDir()
	p := Providers{Dir: dir, Slots: map[string]int{"claude": 1, "codex": 1}}
	slot, err := p.Acquire("bare:claude")
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	// A held provider slot does not use up the verification count.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	v, err := Admission{Dir: dir, Slots: 1}.Acquire(ctx, Claim{})
	if err != nil {
		t.Fatalf("verification admission blocked by a provider slot: %v", err)
	}
	defer v.Release()
	// And a held verification slot does not use up a provider pool.
	s2, err := p.Acquire("bare:codex")
	if err != nil || s2 == nil {
		t.Fatalf("provider slot blocked by verification: %v %v", s2, err)
	}
	s2.Release()
	if st, err := os.Stat(filepath.Join(dir, "bare:claude")); err != nil || !st.IsDir() {
		t.Errorf("the pool is not under the shared admission dir: %v", err)
	}
}

func TestAdaptiveProviderMinimum1738(t *testing.T) {
	const account = "bare:claude"
	p := Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 2}, Adaptive: true}
	count := func() int {
		var held []*Slot
		for {
			s, err := p.Acquire(account)
			if errors.Is(err, ErrProviderFull) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, s)
		}
		for _, s := range held {
			s.Release()
		}
		return len(held)
	}
	if got := count(); got != 2 {
		t.Fatalf("initial: %d", got)
	}
	for range 3 { // never below one
		if err := p.Quota(account); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(); got != 1 {
		t.Fatalf("after quotas: %d", got)
	}
	// The four-minute regain is TestAdaptiveProviderRegainsAfterFourMinutes1738's,
	// with explicit times: work here would start before the limit and earn nothing anyway.
	// A fixed (non-adaptive) pool ignores quota ends.
	fixed := Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 2}}
	_ = fixed.Quota(account)
	n := 0
	for {
		if _, err := fixed.Acquire(account); err != nil {
			break
		}
		n++
	}
	if n != 2 {
		t.Errorf("fixed pool lowered: %d", n)
	}
}

// Provider slots need work that ended well; the documented rule says four
// minutes (2 * sustainSeconds) with a restored slot on the next admission.
func TestAdaptiveProviderRegainsAfterFourMinutes1738(t *testing.T) {
	const account = "bare:claude"
	p := Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 2}, Adaptive: true}
	at := func(second int64) time.Time { return time.Unix(second, 0) }
	do := func(action string, now, started int64, worked time.Duration) {
		t.Helper()
		file, _, err := p.slot(account, action, at(now), at(started), worked)
		if err != nil {
			t.Fatal(err)
		}
		unlock(file)
	}
	limit := func() int {
		var held []*os.File
		defer func() {
			for _, f := range held {
				unlock(f)
			}
		}()
		for {
			f, _, err := p.slot(account, "probe", at(0), time.Time{}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if f == nil {
				return len(held)
			}
			held = append(held, f)
		}
	}
	do("quota", 1000, 0, 0)
	if got := limit(); got != 1 {
		t.Fatalf("after quota: %d", got)
	}
	// Work that began before the limit earns nothing, whatever its length.
	do("worked", 2000, 900, 600*time.Second)
	do("provider", 2001, 0, 0)
	if got := limit(); got != 1 {
		t.Fatalf("work begun before the limit: %d", got)
	}
	// 239 s of successful work is short of four minutes.
	do("worked", 1300, 1001, 239*time.Second)
	do("provider", 1301, 0, 0)
	if got := limit(); got != 1 {
		t.Fatalf("239 s: %d", got)
	}
	// One more second (240 s in all) regains exactly one slot at the next admission.
	do("worked", 1400, 1301, time.Second)
	do("provider", 1401, 0, 0)
	if got := limit(); got != 2 {
		t.Fatalf("240 s: %d", got)
	}
	// The pool is full again: more work lifts nothing past the configured size.
	do("worked", 5000, 1500, 3000*time.Second)
	do("provider", 5001, 0, 0)
	if got := limit(); got != 2 {
		t.Fatalf("above the configured size: %d", got)
	}
}
