package engine

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
)

// startedWriter closes started at the driver's own "wait-retry sleep=" line: the
// wait has read its mark and watches it from then on.
type startedWriter struct {
	once    sync.Once
	started chan struct{}
}

func (w *startedWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "wait-retry sleep=") {
		w.once.Do(func() { close(w.started) })
	}
	return len(p), nil
}

// #1736: a providers.json that a writer is replacing in place (empty or cut off
// for a moment) proves no mark gone. A wait on the run's own row that reads such
// a file keeps sleeping; it wakes only on a file that it reads without the row.
func TestGaps1736UnreadableMarksDoNotWakeTheRun(t *testing.T) {
	for _, tc := range []struct{ name, account string }{
		{"bare account", "claude"},
		{"profile account", "profile:work:claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := queue1738(t, `{"runner":"claude"}`, ``, true, 0)
			f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0.01")
			w := &startedWriter{started: make(chan struct{})}
			f.opt.Stderr = w
			marks := f.providerMarks()
			if err := marks.Mark(tc.account, "provider-quota", 600); err != nil {
				t.Fatal(err)
			}
			whole, err := os.ReadFile(marks.Path)
			if err != nil {
				t.Fatal(err)
			}
			a := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: 300, Account: tc.account}
			torn := make(chan struct{})
			go func() {
				defer close(torn)
				<-w.started
				// As an editor or a script writes it: truncated, then partly written,
				// and left that way for the whole wait.
				if err := os.WriteFile(marks.Path, whole[:len(whole)/2], 0o644); err != nil {
					t.Error(err)
				}
			}()
			start := time.Now()
			step := f.wait(t.Context(), a)
			<-torn
			if took := time.Since(start); took < 2500*time.Millisecond {
				t.Fatalf("an unreadable providers.json woke the run after %v", took)
			}
			if step.Kind != bookkeeping.StepNext {
				t.Fatalf("the full wait did not go back to routing: %+v", step)
			}
		})
	}
}
