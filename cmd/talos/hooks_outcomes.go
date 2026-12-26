package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

func (h *hookRun) score(issue, pr int64, now time.Time) (events.Event, error) {
	o := h.opt
	value, err := strconv.ParseFloat(strings.TrimSpace(o["score"]), 64)
	if err != nil {
		return nil, events.ErrInvalid
	}
	s := events.Score{Issue: issue, PR: pr, Repo: h.repo, SHA: o["sha"], Scorer: o["scorer"], Label: o["label"], Value: value,
		Model: o["model"], Runner: o["runner"], StageProfile: o["stage-profile"], Rationale: o["rationale"], Stage: o["stage"], QualityBatch: o["quality-batch"]}
	if raw := strings.TrimSpace(o["pass-score"]); raw != "" {
		threshold, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, events.ErrInvalid
		}
		s.PassScore = &threshold
	}
	_, stage := o["stage"]
	_, batch := o["quality-batch"]
	if (stage || batch || o["judge-usage"] != "") && (s.Stage == "" || s.QualityBatch == "") {
		return nil, events.ErrInvalid
	}
	if o["judge-usage"] != "" && h.in != nil {
		// Don't retain diagnostics, or report a partial total from a truncated input.
		if _, err := events.ScoreEvent(s, now); err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(h.in, events.MaxRowBytes+1))
		if err == nil && len(data) <= events.MaxRowBytes {
			s.JudgeOutput = string(data)
		}
	}
	return events.ScoreEvent(s, now)
}

var hookHead = regexp.MustCompile(`^[a-f0-9]{40}$`)

func (h *hookRun) findings(ctx context.Context, issue, pr int64, head string, now time.Time) error {
	role, o := h.pos[0], h.opt
	if role != "reviewer" && role != "security" && role != "adversarial" || o["prev-file"] == "" || o["now-file"] == "" {
		return events.ErrInvalid
	}
	if f, ok := o["reply-file"]; ok && f == "" {
		return events.ErrInvalid
	}
	if h.path == "" {
		return nil
	}
	current, _, err := hookRead(o["now-file"])
	if err != nil {
		return nil
	} // missing evidence must not mark a finding fixed
	var reply string
	var replied time.Time
	if path := o["reply-file"]; path != "" {
		reply, replied, _ = hookRead(path)
	}
	if !hookHead.MatchString(head) {
		previous, _, err := hookRead(o["prev-file"])
		if err != nil {
			return nil
		}
		rows, err := events.FindingOutcomes(events.FindingReview{Role: role, Issue: issue, PR: pr, Repo: h.repo, Previous: previous, Now: current, Reply: reply}, now)
		if err != nil {
			return err
		}
		for _, row := range rows {
			h.append(ctx, row)
		}
		return nil
	}
	in := review.OutcomeInput{Repo: h.repo, Issue: int(issue), PR: int(pr), Role: role, Head: head, Now: now,
		Lines: strings.Split(strings.ReplaceAll(current, "\r\n", "\n"), "\n"), Replies: strings.Split(strings.ReplaceAll(reply, "\r\n", "\n"), "\n"), Replied: replied}
	f, _, err := hookOpen(h.path)
	if err == nil {
		in.History = review.ReadHistory(f, h.repo, in.Issue, in.PR)
		f.Close()
	} else if errors.Is(err, os.ErrNotExist) {
		in.History.Complete = true
	} else {
		return nil
	}
	for i, outcome := range review.Outcomes(in) {
		if i == 20 {
			break
		}
		if row, ok := events.ParseRow([]byte(outcome.Line())); ok {
			h.append(ctx, row)
		}
	}
	return nil
}

var hookCandidateHead = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (h *hookRun) handoffs(ctx context.Context) error {
	if h.path == "" {
		return nil
	}
	f, info, err := hookOpen(h.pos[0])
	if err != nil {
		return nil
	}
	defer f.Close()
	var state struct {
		PRs []router.PR `json:"prs"`
	}
	if info.Size() > events.MaxRowBytes {
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(f, events.MaxRowBytes+1))
	if dec.Decode(&state) != nil || dec.Decode(new(any)) != io.EOF || len(state.PRs) == 0 {
		return nil
	}
	rows, _, err := events.Read(h.path)
	if err != nil {
		return nil
	}
	history := events.HandoffHistory(rows, h.repo)
	leased := strings.Split(h.opt["leased"], ",")
	filter, limited := h.opt["only"]
	only := strings.Split(filter, ",")
	for _, pr := range state.PRs {
		if ctx.Err() != nil {
			break
		}
		switch pr.Stage {
		case router.PRReady, router.PRCI, router.PRHumanMerge, router.PRMerge, router.StageQA:
		default:
			continue
		}
		if pr.N <= 0 || pr.Issue <= 0 || pr.Owner || !hookCandidateHead.MatchString(pr.Head) || history.Excludes(pr.Issue, pr.N, pr.Head) {
			continue
		}
		if slices.Contains(leased, strconv.Itoa(pr.Issue)) || limited && !slices.Contains(only, strconv.Itoa(pr.N)) {
			continue
		}
		if len(pr.Open) > 0 || pr.Stage == router.StageQA {
			if h.opt["qa-after-ci"] == "" || len(pr.Open) > 1 || len(pr.Open) == 1 && pr.Open[0] != router.StageQA {
				continue
			}
		}
		if h.opt["list"] != "" {
			fmt.Fprintln(h.out, pr.N, pr.Issue, pr.Head)
		} else {
			h.append(ctx, events.Event{"event": "engineering_handoff", "role": "orchestrator", "repo": h.repo, "issue": pr.Issue, "pr": pr.N, "sha": pr.Head, "stage": pr.Stage})
		}
	}
	return nil
}
