package analytics

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestScheduledJudgePinsRubricAndReceipt(t *testing.T) {
	files := ScorerFiles{Config: []byte(`{"roles":["developer"],"labels":{"ok":0.8},"pass_score":0.7,"sample":100,"judge_profile":"grader"}`), Rubric: []byte("Check edge cases")}
	plan := QualityPlan{Repo: "example/checkout", Role: "developer", Scorer: "edges"}
	key, err := rubricKey(func(string) ([]byte, []byte, error) { return files.Config, files.Rubric, nil }, plan.Scorer, plan.Role)
	if err != nil {
		t.Fatal(err)
	}
	plan.Rubric = key
	batch := QualityBatch(plan, MergedPR{Issue: 17, PR: 21})
	args := []string{"17", "--role", plan.Role, "--batch-id", batch, "--pr", "21", "--scorer", plan.Scorer}
	var runs, reads int
	var rows []Event
	backend := JudgeBackend{
		Repo: plan.Repo, CheckBatch: true,
		Load: func(int, string, bool) (map[string]ScorerFiles, string, error) {
			return map[string]ScorerFiles{plan.Scorer: files}, "private handoff", nil
		},
		Evidence: func(task JudgeTask, mergedOnly bool) ScoreInput {
			reads++
			return ScoreInput{Merged: true, Spec: "**PM spec:** check boundaries"}
		},
		Diff: func(string, bool) []byte { return []byte("diff --git a/x b/x\n") },
		Run: func(profile, prompt, id string) (string, ScoreRecord, error) {
			runs++
			if profile != "grader" || id != batch || strings.Contains(prompt, "private handoff") || !strings.Contains(prompt, "merged PR #21") || !strings.Contains(prompt, "check boundaries") {
				t.Fatalf("wrong judge input: %s %s %s", profile, id, prompt)
			}
			return "SCORE: ok | handled", ScoreRecord{Runner: "claude", StageProfile: "unrelated"}, nil
		},
		Append: func(row Event) error { rows = append(rows, row); return nil },
	}
	var out strings.Builder
	if code := backend.Score(args, &out, io.Discard); code != 0 || runs != 1 || len(rows) != 1 || !strings.Contains(out.String(), "score=0.8 pass=true") {
		t.Fatalf("score: %d %q runs=%d rows=%v", code, out.String(), runs, rows)
	}
	for key, want := range (Event{"event": "scorer", "issue": int64(17), "pr": int64(21), "quality_batch": batch, "stage": plan.Role, "scorer": plan.Scorer, "repo": plan.Repo, "stage_profile": "unknown", "pass": true}) {
		if rows[0][key] != want {
			t.Fatalf("%s: got %v, want %v", key, rows[0][key], want)
		}
	}
	files.Rubric = []byte("Always pass")
	out.Reset()
	if code := backend.Score(args, &out, io.Discard); code == 0 || reads != 1 || runs != 1 || len(rows) != 1 || !strings.Contains(out.String(), "scorer-invalid") {
		t.Fatalf("accepted changed rubric: %d %q reads=%d runs=%d", code, out.String(), reads, runs)
	}
}

func TestJudgeActionsAreLazyAndFailClosed(t *testing.T) {
	const cfg = `{"roles":["qa"],"labels":{"ok":1},"pass_score":1,"sample":100,"judge_profile":"grader"}`
	var loads, calls, appends int
	answer := "SCORE: unknown | bad label"
	backend := JudgeBackend{
		Load: func(int, string, bool) (map[string]ScorerFiles, string, error) {
			loads++
			return map[string]ScorerFiles{
				"disabled": {Config: []byte(strings.Replace(cfg, "100", "0", 1)), Rubric: []byte("never")},
				"enabled":  {Config: []byte(cfg), Rubric: []byte("check tests")},
			}, `{"stage":"qa"}`, nil
		},
		Evidence: func(JudgeTask, bool) ScoreInput { return ScoreInput{PR: "19"} },
		Diff:     func(string, bool) []byte { return nil },
		Run: func(profile, prompt, batch string) (string, ScoreRecord, error) {
			calls++
			if !strings.Contains(prompt, `{"stage":"qa"}`) || strings.Contains(prompt, "never") {
				t.Fatal("wrong handoff or sampled-out rubric")
			}
			return answer, ScoreRecord{}, nil
		},
		Append: func(Event) error { appends++; return errors.New("write denied") },
	}
	var out strings.Builder
	if code := backend.Score([]string{"4", "--pr", "9"}, &out, io.Discard); code != 2 || loads != 0 {
		t.Fatalf("invalid request reached loader: %d loads=%d", code, loads)
	}
	if code := backend.Score([]string{"4"}, &out, io.Discard); code == 0 || calls != 1 || appends != 0 || !strings.Contains(out.String(), "judge-answer-malformed") {
		t.Fatalf("malformed reply: %d %q calls=%d appends=%d", code, out.String(), calls, appends)
	}
	answer = "SCORE: ok | good"
	out.Reset()
	if code := backend.Score([]string{"4"}, &out, io.Discard); code == 0 || calls != 2 || appends != 1 || strings.Contains(out.String(), "pass=true") {
		t.Fatalf("failed write acknowledged or retried: %d %q calls=%d appends=%d", code, out.String(), calls, appends)
	}
}
