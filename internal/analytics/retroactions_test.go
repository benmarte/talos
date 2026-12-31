package analytics

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRetroActionsRequireAuthorizedInput(t *testing.T) {
	b := RetroBackend{Generate: func(string) (string, error) {
		t.Fatal("invalid request reached the model")
		return "", nil
	}}
	for _, tc := range []struct {
		args []string
		on   bool
		code int
	}{
		{[]string{"--propose", "--dry-run"}, false, 1},
		{[]string{"--propose", "--json"}, true, 2},
		{[]string{"--propose", "--since", "2026-02-31"}, true, 2},
		{[]string{"--propose", "--since", "2026-12-31"}, true, 0},
		{[]string{"--merges"}, true, 0},
		{[]string{"--json"}, true, 0},
	} {
		base := Env{Log: Log{Events: landedLog()}, HasLedger: true, ProposeEnabled: tc.on}
		if code := b.Run(base, tc.args, io.Discard, io.Discard); code != tc.code {
			t.Errorf("%v exited %d, want %d", tc.args, code, tc.code)
		}
	}
}

func TestRetroActionsRefreshLedgerAndRecordBeforeNextFiling(t *testing.T) {
	const ts = "2026-12-01T10:00:00Z"
	base := Env{Repo: "acme/widget", ProposeEnabled: true, Log: Log{Events: []Event{
		{"ts": ts, "repo": "acme/widget", "event": "merged", "role": "orchestrator", "issue": 1, "pr": 5},
		{"ts": ts, "repo": "other/widget", "event": "finding_outcome", "issue": 1, "stage": "qa", "text": "foreign finding"},
	}}}
	var records []string
	var calls int
	b := RetroBackend{
		Generate: func(task string) (string, error) {
			if !strings.Contains(task, "merged\t1\t1") || strings.Contains(task, "foreign finding") {
				t.Fatalf("wrong task: %s", task)
			}
			return `PROPOSALS: [{"cause":"test-gap","issues":[1],"figure":"merged","change":"Other lane filed this"},{"cause":"spec-gap","issues":[1],"figure":"merged","change":"Require an example"},{"cause":"missed-case","issues":[1],"figure":"merged","change":"Add tests"},{"cause":"environment","issues":[1],"figure":"merged","change":"Pin CI"}]`, nil
		},
		Lock: func() ([]Event, error) {
			return []Event{{"cause": "test-gap", "figure": "merged", "issue": 70}}, nil
		},
		File: func(title, body string) (*int64, error) {
			calls++
			if calls == 1 {
				if title != "retro proposal: spec-gap on merged" || !strings.HasPrefix(body, gateWarning) || !strings.Contains(body, "`merged` is 1 now") {
					t.Fatalf("unexpected filing: %q %q", title, body)
				}
				return nil, nil // no number is still a successful filing
			}
			if len(records) != 1 || !strings.Contains(records[0], `"issue": null, "cause": "spec-gap"`) {
				t.Fatalf("first receipt not durable before next attempt: %v", records)
			}
			return nil, errors.New("PRIVATE")
		},
		Append: func(line string) error { records = append(records, line); return nil },
		Now:    func() time.Time { return time.Unix(0, 0) },
	}
	var out, diag strings.Builder
	if code := b.Run(base, []string{"--propose"}, &out, &diag); code != 1 || calls != 2 || !strings.Contains(out.String(), "filed=1 dropped=1") || !strings.Contains(diag.String(), "already-filed") || strings.Contains(diag.String(), "PRIVATE") {
		t.Fatalf("partial filing: %d %d %q %q", code, calls, out.String(), diag.String())
	}
}

func TestRetroActionsCompareOnlyCompletedOutcomes(t *testing.T) {
	ledger := []Event{
		{"issue": 100, "cause": "test-gap", "figure": "gates.reviewer.blocks"},
		{"issue": 101, "cause": "environment", "figure": "stages.developer.m1.tokens"},
		{"issue": 102, "cause": "test-gap", "figure": "gates.reviewer.first_pass_rate"},
	}
	var attempts int
	base := Env{Log: Log{Events: landedLog()}, Repo: "acme/widget"}
	b := RetroBackend{
		Lock: func() ([]Event, error) { return ledger, nil },
		File: func(title, body string) (*int64, error) {
			attempts++
			if title != "retro revert: #102 test-gap on gates.reviewer.first_pass_rate" || !strings.Contains(body, "revert what #102 changed") {
				t.Fatalf("wrong revert: %s %s", title, body)
			}
			if attempts == 1 {
				return nil, errors.New("refused")
			}
			n := int64(303)
			return &n, nil
		},
		Append: func(line string) error { ledger = append(ledger, parseLog(line).Events...); return nil },
		Now:    func() time.Time { return time.Unix(0, 0) },
	}
	var out strings.Builder
	if code := b.Compare(base, &out, io.Discard); code != 1 || len(ledger) != 4 || ledger[3]["result"] != "no difference" || !strings.Contains(out.String(), "unknown") {
		t.Fatalf("failed and unknown comparisons must stay open: %d %v %q", code, ledger, out.String())
	}
	for range 2 {
		if code := b.Compare(base, &out, io.Discard); code != 0 {
			t.Fatalf("comparison retry failed: %d", code)
		}
	}
	if attempts != 2 || len(ledger) != 5 || ledger[4]["result"] != "worse" || text(ledger[4]["revert_issue"]) != "303" {
		t.Fatalf("revert not recorded exactly once: %d %v", attempts, ledger)
	}
	ledger = []Event{{"issue": 102, "cause": "` @hostile", "figure": "gates.reviewer.first_pass_rate"}}
	if code := b.Compare(base, io.Discard, io.Discard); code != 1 || attempts != 2 || len(ledger) != 1 {
		t.Fatal("untrusted ledger text could trigger a public issue")
	}
}
