package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
)

// Budget implements router.BudgetCheck for a fix round. A policy refusal is
// exit 1 and a budget line, not an error. It never grants another allowance.
func (e *Engine) Budget(ctx context.Context, issue int) (int, string, error) {
	return e.budget(ctx, issue, false)
}

// DispatchBudget checks strict coverage before a new dispatch, before its
// stage_start is logged. Only a first dispatch may have no usage history.
func (e *Engine) DispatchBudget(ctx context.Context, issue int) error {
	if envValue(e.Env, "TALOS_BUDGET_STRICT") != "1" {
		return ctx.Err()
	}
	code, line, err := e.budget(ctx, issue, true)
	if err != nil || code == 0 {
		return err
	}
	if e.Warn != nil {
		e.Warn(line)
	}
	reason := "budget-unknown"
	if strings.HasPrefix(line, "talos:budget exceeded ") {
		reason = "budget-exceeded"
	}
	return &prompt.Stop{Reason: reason, Code: 1}
}

type budgetLog struct {
	path    string
	rows    []events.Event
	skipped int
}

type budgetVerdict struct {
	code           int
	status, reason string
	used           *big.Int
	limit          int64
	effective, pct *big.Int
	unrecorded     int
}

func (e *Engine) budget(ctx context.Context, issue int, before bool) (int, string, error) {
	v, err := e.checkBudget(ctx, issue, before, nil)
	if err != nil || v.status == "" {
		return v.code, "", err
	}
	line := fmt.Sprintf("talos:budget %s issue=%d", v.status, issue)
	if v.reason != "" {
		line += " reason=" + v.reason
	}
	if v.used != nil {
		line += fmt.Sprintf(" used=%s limit=%d effective=%s pct=%s unrecorded=%d", v.used, v.limit, v.effective, v.pct, v.unrecorded)
	}
	return v.code, line, nil
}

// Guards read the live ledger. Spend reports pass the same snapshot they
// render, so a concurrent append cannot put the budget ahead of the totals.
func (e *Engine) checkBudget(ctx context.Context, issue int, before bool, snapshot *budgetLog) (budgetVerdict, error) {
	if err := ctx.Err(); err != nil {
		return budgetVerdict{}, err
	}
	if issue <= 0 {
		return budgetVerdict{code: 2}, nil
	}
	text, _ := e.Config.Text("limits.tokens_per_issue")
	if text == "" {
		return budgetVerdict{}, nil
	}
	limit, err := strconv.ParseInt(text, 10, 64)
	if err != nil || limit > 1_000_000_000_000_000 {
		if e.Warn != nil {
			e.Warn("pipeline-budget: limits.tokens_per_issue is out of range (above 10^15 tokens) -- treating the guard as off")
		}
		return budgetVerdict{}, nil
	}
	if limit <= 0 {
		return budgetVerdict{}, nil
	}
	strict := envValue(e.Env, "TALOS_BUDGET_STRICT") == "1"
	unknown := func(detail string, first bool) (budgetVerdict, error) {
		v := budgetVerdict{status: "unknown", reason: detail}
		if strict && !first {
			v.code = 1
		}
		return v, nil
	}
	var log budgetLog
	if snapshot != nil {
		log = *snapshot
	} else {
		log.path, err = e.eventLogPath()
	}
	if err != nil || strict && (decisionKey(e.Config, "events.enabled") == "false" || !budgetWritable(log.path)) {
		return unknown("events-unavailable", false)
	}
	if snapshot == nil {
		log.rows, log.skipped, err = events.Read(log.path)
	}
	if err != nil || strict && log.skipped != 0 {
		return unknown("events-unavailable", false)
	}
	if err := ctx.Err(); err != nil {
		return budgetVerdict{}, err
	}
	b := issueUsage(log.rows, issue, strict)
	if !b.known {
		if b.unrecorded > 0 {
			return unknown(fmt.Sprintf("usage-unrecorded unrecorded=%d", b.unrecorded), false)
		}
		return unknown("no-events", before && b.grants == 0)
	}
	// Each budget-blocked grant buys one full limit. The product and the
	// percentage can exceed int64; never let either wrap and reopen a gate.
	effective := new(big.Int).Mul(big.NewInt(limit), big.NewInt(1+b.grants))
	pct := new(big.Int).Mul(&b.used, big.NewInt(100))
	pct.Quo(pct, effective)
	v := budgetVerdict{status: "ok", used: &b.used, limit: limit, effective: effective, pct: pct, unrecorded: b.unrecorded}
	if b.used.Cmp(effective) >= 0 {
		v.code, v.status = 1, "exceeded"
		return v, nil
	}
	if strict && b.unrecorded != 0 {
		v.code, v.status, v.reason = 1, "unknown", "usage-unrecorded"
		return v, nil
	}
	// Use the configured decimal, not a rounded binary product at the boundary.
	warn, _ := e.Config.Text("limits.warn_at")
	threshold, ok := new(big.Rat).SetString(warn)
	if !ok {
		threshold = big.NewRat(4, 5)
	}
	threshold.Mul(threshold, new(big.Rat).SetInt(effective))
	if new(big.Rat).SetInt(&b.used).Cmp(threshold) >= 0 {
		v.status = "warn"
	}
	return v, nil
}

// Strict mode requires a target the writer can use, without creating a log
// or a directory as a side effect of checking it.
func budgetWritable(path string) bool {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || syscall.Access(path, 0o6) != nil {
			return false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		parent, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) && filepath.Dir(dir) != dir {
			continue
		}
		if err != nil || !parent.IsDir() || parent.Mode().Perm()&0o002 != 0 && parent.Mode()&os.ModeSticky == 0 {
			return false
		}
		uid := parent.Sys().(*syscall.Stat_t).Uid
		return (uid == 0 || uid == uint32(os.Geteuid())) && (info != nil || syscall.Access(dir, 0o3) == nil)
	}
}

type budgetUsage struct {
	used       big.Int
	known      bool
	grants     int64
	unrecorded int
}

func issueUsage(rows []events.Event, issue int, strict bool) budgetUsage {
	want := events.Filter{Issue: strconv.Itoa(issue)}
	var b budgetUsage
	var fold events.DoneFold
	var count big.Int
	type start struct{ role, id string }
	pending := make(map[start]int)
	for _, row := range rows {
		if !want.Match(row) {
			continue
		}
		kind, role := row.Kind(), row.Role()
		switch kind {
		case "budget-blocked":
			b.grants++
			continue
		case "stage_start":
			if strict {
				stage, _ := row.Text("stage")
				id, _ := row.Text("dispatch_id")
				pending[start{stage, id}]++
			}
			continue
		case "stage_effect", "run_end", "hand_note", "finding_outcome", "scorer", "engineering_handoff", "stage_interrupted":
			continue
		}
		if role == "orchestrator" || row.AutomaticSkip() {
			continue
		}
		// A retry has its own usage but cannot complete a pending dispatch.
		// For legacy events without an ID, one completion covers one start.
		if strict && kind != "stage_attempt" {
			id, _ := row.Text("dispatch_id")
			key := start{role, id}
			if pending[key] > 0 {
				pending[key]--
			}
		}
		if fold.Folds(row) {
			continue
		}
		if n, ok := row.Int("tokens"); ok && n >= 0 {
			count.SetInt64(n)
		} else if raw, ok := row["tokens"].(json.Number); ok && len(raw) >= 19 && strings.Trim(string(raw), "0123456789") == "" {
			count.SetString(string(raw), 10)
		} else {
			b.unrecorded++
			continue
		}
		b.known = true
		b.used.Add(&b.used, &count)
	}
	for _, n := range pending {
		b.unrecorded += n
	}
	return b
}
