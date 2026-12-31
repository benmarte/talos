package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/prompt"
)

// hangFixture is a foreground on issue 7 whose runner is a native helper
// script that records each launch and then outlives the stage timeout.
func hangFixture(t *testing.T, script string) (*foreground, *[]string) {
	t.Helper()
	f, _ := retryFixture(7)
	f.e = executionFixture(t, `{"runner":"custom","runner_cmd":"`+script+`","stage_timeout_s":60}`, "")
	var err error
	if f.leases, err = f.e.LeaseStore(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.leases.Acquire(t.Context(), 7, nil); err != nil {
		t.Fatal(err)
	}
	f.leased = 7
	s := &waitState{state: "open", head: strings.Repeat("a", 40)}
	base := s.client(t)
	var seen []string
	nextGate(t, f.e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		seen = append(seen, verb+" "+strings.Join(args, " "))
		if verb == "read-comments" {
			return []byte(`{"comments":[]}`), nil
		}
		return base.Do(t.Context(), verb, args, body)
	}))
	return f, &seen
}

// #1691: a stage that really hangs (a native helper script that outlives the
// 60s stage timeout, the config minimum) is launched again only once. The
// second hang is not retried: exactly two launches, then the run stops.
func TestGaps1738SecondHangIsNotRetried(t *testing.T) {
	if testing.Short() {
		t.Skip("two real 60s stage timeouts")
	}
	dir := t.TempDir()
	count := filepath.Join(dir, "launches")
	script := filepath.Join(dir, "hang.sh")
	body := "#!/bin/sh\necho x >> '" + count + "'\nexec sleep 300\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	f, seen := hangFixture(t, script)
	run := bookkeeping.StageRun{Role: "validator", Issue: 7, PR: 12, Head: strings.Repeat("a", 40)}
	st := f.executeStage(t.Context(), prompt.Request{Role: "validator", Issue: 7, PR: 12}, run, nil)
	data, _ := os.ReadFile(count)
	if string(data) != "x\nx\n" {
		t.Fatalf("a stage that hangs twice must launch exactly twice, got %q", data)
	}
	if st.Kind != bookkeeping.StepFail || st.Failure != "agent-failed rc=124" {
		t.Fatalf("the second hang must end the stage as a failure, got %+v", st)
	}
	// The retry between the two launches re-read the issue, the labels and the head.
	if got := strings.Join(*seen, "|"); !strings.Contains(got, "view-issue 7") || !strings.Contains(got, "pr-head 12") {
		t.Fatalf("the retry did not re-read the world: %q", got)
	}
}
