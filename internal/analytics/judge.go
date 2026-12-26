package analytics

import (
	"errors"
	"io"
	"math/rand/v2"
	"strconv"
	"time"
)

// ErrJudgeProfile means the scorer names no usable, prompt-only connection.
var ErrJudgeProfile = errors.New("unusable judge profile")

// JudgeBackend is granted only to an explicit score or quality action. Reads
// of PR evidence and the model call happen after role selection and sampling.
type JudgeBackend struct {
	Repo       string
	CheckBatch bool
	Load       func(issue int, only string, scheduled bool) (map[string]ScorerFiles, string, error)
	Evidence   func(task JudgeTask, mergedOnly bool) ScoreInput
	Diff       func(pr string, scheduled bool) []byte
	Run        func(profile, prompt, batch string) (string, ScoreRecord, error)
	Append     func(Event) error
	failed     bool
}

// Score also validates direct calls from a quality batch. Re-enter the offline
// selector without the Judge callback so a selected rubric runs exactly once.
func (b JudgeBackend) Score(args []string, stdout, stderr io.Writer) int {
	return Run(Env{Judge: func(args []string, out, diag io.Writer) int {
		issue, err := strconv.Atoi(args[0])
		if err != nil || issue <= 0 {
			return 2
		}
		var only string
		var scheduled bool
		for i := 1; i < len(args); i += 2 {
			switch args[i] {
			case "--scorer":
				only = args[i+1]
			case "--batch-id":
				scheduled = true
			case "--pr":
				if _, err := strconv.Atoi(args[i+1]); err != nil {
					return 2
				}
			}
		}
		in := &ScoreInput{Live: &b, Draw: func() int { return rand.IntN(100) }}
		if only == "" || scorerSlug.MatchString(only) {
			in.Scorers, in.Handoff, err = b.Load(issue, only, scheduled)
			if err != nil {
				io.WriteString(diag, "score: unable to read scorer inputs\n")
				return 1
			}
		}
		code := Run(Env{Score: in}, "score", args, out, diag)
		if code == 0 && b.failed {
			return 1
		}
		return code
	}}, "score", args, stdout, stderr)
}

func (b *JudgeBackend) grade(c *cli, scorer *Scorer, issue, role, pr, batch, handoff string, skip, invalid func(string)) {
	task := JudgeTask{Issue: issue, Role: role, PR: pr, Scheduled: batch != ""}
	if task.Scheduled && b.CheckBatch {
		// Authorize the exact snapshot parsed by the selector, never a
		// second read of files that could have changed since scheduling.
		files := c.Score.Scorers[scorer.Slug]
		rubric, err := rubricKey(func(string) ([]byte, []byte, error) {
			return files.Config, files.Rubric, nil
		}, scorer.Slug, role)
		pair := MergedPR{}
		pair.Issue, _ = strconv.ParseInt(issue, 10, 64)
		pair.PR, _ = strconv.ParseInt(pr, 10, 64)
		plan := QualityPlan{Repo: b.Repo, Scorer: scorer.Slug, Role: role, Rubric: rubric}
		if err != nil || QualityBatch(plan, pair) != batch {
			invalid("scheduled scorer changed")
			return
		}
	}
	if !task.Scheduled {
		task.Handoff = handoff
	}
	in := b.Evidence(task, scorer.MergedOnly)
	if !task.Scheduled {
		task.PR = in.PR
	}
	if reason := in.missing(scorer, task.Scheduled); reason != "" && reason != "no-diff" {
		skip(reason)
		return
	}
	in.Diff = b.Diff(task.PR, task.Scheduled)
	if task.Scheduled && !gradable(in.Diff) {
		skip("no-diff")
		return
	}
	task.Spec, task.Diff = in.Spec, BoundDiff(in.Diff)
	fail := func(reason string) {
		b.failed = true
		skip(reason)
	}
	prompt, err := scorer.Prompt(task, "")
	if err != nil {
		fail("judge-failed")
		return
	}
	message, record, err := b.Run(scorer.JudgeProfile, prompt, batch)
	if errors.Is(err, ErrJudgeProfile) {
		invalid("judge profile '" + scorer.JudgeProfile + "'")
		return
	}
	if err != nil {
		fail("judge-failed")
		return
	}
	grade, ok := scorer.ReadAnswer(message, task.Scheduled)
	if !ok {
		fail("judge-answer-malformed")
		return
	}
	record.Repo = b.Repo
	record.Issue, _ = strconv.ParseInt(task.Issue, 10, 64)
	record.PR, _ = strconv.ParseInt(task.PR, 10, 64)
	if task.Scheduled {
		record.Stage, record.Batch, record.StageProfile = role, batch, ""
	}
	if err := b.Append(scorer.ScorerEvent(grade, record, time.Now())); err != nil {
		fail("judge-failed")
		return
	}
	c.printf("score: %s label=%s score=%s pass=%t\n", scorer.Slug, grade.Label, grade.Score, grade.Pass)
}
