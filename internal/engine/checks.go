package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
)

// Routing must never acquire a slot, check out a PR or execute a project command.
type routeCriteria struct{ checks *criteria.Engine }

func (e *Engine) RouteCriteria() router.Criteria {
	return routeCriteria{&criteria.Engine{Client: e.Gate}}
}

func (r routeCriteria) SpecUsable(ctx context.Context, issue int, doc []byte, noMapping bool) (int, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	answer := r.checks.SpecUsable(ctx, strconv.Itoa(issue), doc, noMapping)
	return answer.ExitCode(), answer.Text(), ctx.Err()
}

func (r routeCriteria) SpecCheck(ctx context.Context, body string) (int, string, error) {
	check := criteria.SpecCheck([]byte(body))
	return check.ExitCode(), check.Line() + "\n", ctx.Err()
}

func checked(ctx context.Context, t criteria.Transcript) (bookkeeping.Check, error) {
	return bookkeeping.Check{Code: t.ExitCode, Out: t.Stdout, Err: t.Stderr}, ctx.Err()
}

func specMarkers(ctx context.Context, text string) ([]bookkeeping.MarkerRow, error) {
	// MarkerRows converts the parser's byte offsets to the character spans
	// used by the stamp. In particular a non-ASCII prefix shifts both ends.
	t := criteria.ParseCriteria([]byte(text))
	rows := make([]bookkeeping.MarkerRow, 0, len(t.Criteria))
	for line := range strings.SplitSeq(strings.TrimSuffix(t.MarkerRows(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var row bookkeeping.MarkerRow
		if _, err := fmt.Sscan(line, &row.Line, &row.ID, &row.Kind, &row.Start, &row.End); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, ctx.Err()
}

// BindCriteria shares the declared policy, not an individual check's scratch,
// admission claim or read of the spec, across the lifetime of the keeper.
func (e *Engine) BindCriteria(ctx context.Context, env *bookkeeping.Env, store *leases.Store) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return err
	}
	slots, _ := strconv.Atoi(decisionKey(e.Config, "admission.verify_slots"))
	if slots > 0 && store == nil {
		return errors.New("engine: verify admission needs the issue lease store")
	}
	checks := &criteria.Engine{Client: e.Gate, Config: e.Config.Get}
	env.SpecCheck = func(ctx context.Context, text []byte, document bool) (bookkeeping.Check, error) {
		arg := "-"
		if document {
			arg = "--document"
		}
		return checked(ctx, checks.Verb(ctx, []string{"spec-check", arg}, text))
	}
	env.MarkerRows = specMarkers
	env.StageApplies = func(ctx context.Context, stage string, doc []byte) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return policy.StageApplies(stage, doc)
	}
	enabled := policy.Order([]string{router.StageQA, router.StageDocs, router.StageReviewer, router.StageSecurity, router.StageAdversarial}, nil)
	var conditional []string
	for _, role := range enabled {
		if len(policy.When[role]) > 0 {
			conditional = append(conditional, role)
		}
	}
	env.Flow = func(ctx context.Context, pr int, labels []string, known bool) (bookkeeping.Flow, error) {
		f := bookkeeping.Flow{Enabled: enabled, Conditional: conditional}
		if pr == 0 || ctx.Err() != nil {
			return f, ctx.Err()
		}
		if !known {
			labels = nil
		} else if labels == nil {
			labels = []string{}
		}
		active, err := e.routeReads().ActiveRoles(ctx, policy, pr, labels)
		f.Active = active
		return f, err
	}
	env.SpecUsable = func(ctx context.Context, issue int) (bookkeeping.Check, error) {
		code, out, err := (routeCriteria{checks}).SpecUsable(ctx, issue, nil, false)
		return bookkeeping.Check{Code: code, Out: out}, err
	}
	env.RedCheck = func(ctx context.Context, issue int, head string) (bookkeeping.Check, error) {
		return e.redCheck(ctx, store, slots, issue, head)
	}
	env.ReviseSpec = func(ctx context.Context, issue int, findings []byte) (bookkeeping.Check, error) {
		mismatches := criteria.ParseMismatches(string(findings))
		return checked(ctx, checks.ReviseIssueSpec(ctx, strconv.Itoa(issue), mismatches))
	}
	env.TestBudget = func(ctx context.Context, pr int) (bookkeeping.Check, error) {
		return checked(ctx, e.Criteria().TestBudget(ctx, strconv.Itoa(pr)).Transcript)
	}
	env.Mapping = func(ctx context.Context, pr, issue int) (bool, error) {
		s := routeSpec{e: e, pr: pr, issue: issue}
		check, err := s.mapping(ctx, &router.State{}, policy)
		if err != nil || check.OK {
			return check.OK, err
		}
		// OpenRound holds the keeper lock. Hand the exact refusal to the
		// driver instead of re-entering Record or parking while locked.
		if repair, ok := ctx.Value(mappingKey{}).(*mappingRepair); ok {
			a, err := s.repair(ctx, policy, check)
			if err != nil {
				return false, err
			}
			repair.result = router.Result{Action: a, Evidence: router.Evidence{Specs: map[int][]byte{issue: s.doc}}}
			repair.fault = check.Slug
		}
		return false, ctx.Err()
	}
	return nil
}

func redWait(err error) bookkeeping.Check {
	if line := leases.WaitLine(err); line != "" {
		return bookkeeping.Check{End: line}
	}
	return bookkeeping.Check{Code: criteria.ExitFail, End: "reason=state-unavailable", Exit: 1}
}

func (e *Engine) redCheck(ctx context.Context, store *leases.Store, slots, issue int, head string) (bookkeeping.Check, error) {
	// The driver checks a provider head, never an arbitrary revision or a
	// default HEAD. The manual criteria verb may also take a local ref.
	if !objectID.MatchString(head) {
		return bookkeeping.Check{Code: criteria.ExitFail, End: "reason=head-unresolved", Exit: 1, Err: "invalid PR head"}, nil
	}
	if err := e.checkRoute(ctx); err != nil {
		return redWait(err), nil
	}
	if slots <= 0 {
		return checked(ctx, e.Criteria().RedCheck(ctx, strconv.Itoa(issue), head).Transcript)
	}
	grant, err := store.Ensure(ctx, int64(issue), nil)
	if err != nil {
		return redWait(err), nil
	}
	lease := routeLease{store: store, lease: grant.Lease}
	if grant.Acquired {
		defer e.releaseRoute(lease)
	}
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	renew := store.StartRenewing(work, int64(issue), leases.RenewOptions{OnResult: func(err error) {
		if err != nil {
			cancel(err)
		}
	}})
	var waited bool
	c := e.criteriaForRun(&waited)
	r := c.RedCheck(work, strconv.Itoa(issue), head)
	if err := renew.Stop(); err != nil {
		return redWait(err), nil
	}
	if err := context.Cause(work); err != nil {
		return redWait(err), nil
	}
	if err := lease.check(ctx); err != nil {
		return redWait(err), nil
	}
	if err := e.checkRoute(ctx); err != nil {
		return redWait(err), nil
	}
	check, err := checked(ctx, r.Transcript)
	check.Waited = waited
	return check, err
}
