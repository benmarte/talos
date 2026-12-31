package analytics

import (
	"strconv"
	"strings"
	"testing"
)

// replayArm builds one synthetic arm of a consolidation replay for PR 12 of
// issue 10. Each record is a gate dispatch on the same input.
func replayArm(run string, records ...Event) Log {
	var log Log
	for i, rec := range records {
		base := Event{"issue": 10, "pr": 12, "repo": "acme/widget", "run_id": run, "input_sha": rep("a", 40),
			"result_version": 1, "base_sha": rep("b", 40), "spec_key": "spec-" + rep("c", 16), "environment_digest": rep("d", 64),
			"policy_digest": rep("e", 64), "dispatch_id": strconv.Itoa(i + 1)}
		log.Events = append(log.Events, with(base, rec))
	}
	return log
}

func replayReport(t *testing.T, log Log, baseline *Log) string {
	t.Helper()
	r, err := Effectiveness(EffectivenessInput{Log: log, Baseline: baseline})
	if err != nil {
		t.Fatal(err)
	}
	return r.JSON()
}

func TestReplayArms1722(t *testing.T) {
	baseline := replayArm("base",
		Event{"role": "reviewer", "event": "reviewer", "verdict": "CHANGES", "tokens": 11},
		Event{"role": "security", "event": "security", "verdict": "FINDINGS", "tokens": 13},
		Event{"role": "adversarial", "event": "adversarial", "verdict": "FAIL", "tokens": 17},
	)
	candidate := replayArm("cand",
		Event{"role": "reviewer", "event": "reviewer", "verdict": "APPROVED", "tokens": 20},
		Event{"role": "security", "event": "security", "verdict": "CLEAR", "tokens": 5, "pr": 13, "input_sha": rep("1", 40)},
		Event{"role": "orchestrator", "event": "merged", "dispatch_id": nil},
		Event{"role": "developer", "event": "developer", "verdict": "PR_OPENED", "dispatch_id": nil},
		Event{"role": "developer", "event": "developer", "verdict": "PR_OPENED", "dispatch_id": nil},
	)

	// Baseline: reviewer and security block the same input, so they pair and
	// both block. The adversarial FAIL is not a valid gate verdict, so it is
	// counted invalid and never reaches the totals.
	base := replayReport(t, baseline, nil)
	for path, want := range map[string]string{
		"matched_inputs reviewer/security tasks":                 "1",
		"matched_inputs reviewer/security both_block":            "1",
		"matched_inputs reviewer/security roles reviewer tokens": "11",
		"matched_inputs reviewer/security roles security tokens": "13",
		"dispatches adversarial":                                 "<absent>",
		"coverage invalid_dispatches":                            "1",
		"merged prs":                                             "0",
	} {
		equal(t, "baseline "+path, at(t, base, strings.Fields(path)...), want)
	}

	// Candidate: the security approval belongs to PR 13 and another head, so
	// it is never paired with PR 12 (no matched inputs). One merged PR has one
	// fix round (two developer events); the unjoined developer events carry
	// no tokens.
	cand := replayReport(t, candidate, nil)
	for path, want := range map[string]string{
		"matched_inputs":                  "{}",
		"dispatches reviewer full_passes": "1",
		"dispatches reviewer tokens":      "20",
		"dispatches security full_passes": "1",
		"dispatches security tokens":      "5",
		"merged prs":                      "1",
		"merged fix_rounds":               "1",
		"coverage invalid_dispatches":     "0",
		"coverage unjoined events":        "2",
		"coverage unjoined unrecorded":    "2",
	} {
		equal(t, "candidate "+path, at(t, cand, strings.Fields(path)...), want)
	}

	// Across arms only complete start/execution/decision gates are compared.
	// These single-event records are not complete, so nothing is credited and
	// every dispatch is reported unmatched instead of invented savings.
	both := replayReport(t, candidate, &baseline)
	for path, want := range map[string]string{
		"comparison gates baseline completions":       "0",
		"comparison gates candidate completions":      "0",
		"comparison gates baseline tokens":            "null",
		"comparison gates baseline_unmatched_inputs":  "2",
		"comparison gates candidate_unmatched_inputs": "2",
	} {
		equal(t, "compare "+path, at(t, both, strings.Fields(path)...), want)
	}
}
