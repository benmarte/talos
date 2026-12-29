package mission

import (
	"cmp"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/draftcheck"
)

// How far a change is. A lane card and a public card show the same five steps
// (see steps), in the order the project runs them, and a step is done only when
// the issue's own journal shows that it finished in the current round. The place
// of a step in a list is never evidence: with pr.draft the reviews run before
// QA, and a fix round sends the PR stages back to the start.
//
// The percentage is the finished steps out of five, rounded down, so it is 80
// at most until the merge is recorded: a draft lane in its reviews, with QA and
// the merge still to come, shows 40 (Plan and Build).

// prRoles are the stages that run on the pull request. A developer round, the
// first or a fix round, makes each of them run again.
var prRoles = []string{"qa", "docs", "reviewer", "security", "adversarial"}

// stepOf is the step a role belongs to, or -1 for a role that is none of them.
func stepOf(role string) int {
	return slices.IndexFunc(steps, func(s step) bool { return slices.Contains(s.roles, role) })
}

// draft is the effective pr.draft as the run resolves it (engine draftMode),
// from the project's configuration and its workflow files, read only. The run
// may pin its own answer; the page cannot know it, and says what the settings
// say.
func (p *project) draft() bool {
	key := strings.ToLower(p.value("pr.draft"))
	if key == "false" {
		return false
	}
	switch strings.ToLower(p.value("vcs.provider")) {
	case "github-api", "file":
		return false
	case "github":
		if key != "true" && p.root != "" && draftcheck.Check(p.root, false) == draftcheck.NoReadyTrigger {
			return false
		}
	}
	return true
}

// stepOrder is the five steps in the order the project runs them, as indexes
// into steps. The router moves QA after the reviews on a draft (pr.draft, with
// or without pr.ready_gate qa-local, which only moves ready-pr after QA) and
// for roles.fix_on_first_findings; otherwise pipeline.stages decides. A step
// the project has no stage for keeps its place, and Merge is always last.
func (p *project) stepOrder() [publicSteps]int {
	if p.order != nil {
		return *p.order
	}
	roles := slices.Clone(p.Stages)
	if i := slices.Index(roles, "qa"); i >= 0 && (p.qaLast || p.draft()) {
		roles = append(slices.Delete(roles, i, i+1), "qa")
	}
	first := func(j int) int {
		return slices.IndexFunc(roles, func(r string) bool { return slices.Contains(steps[j].roles, r) })
	}
	var order [publicSteps]int
	var slots []int
	for j := range order {
		order[j] = j
		if j < publicSteps-1 && first(j) >= 0 {
			slots = append(slots, j)
		}
	}
	ran := slices.Clone(slots)
	slices.SortStableFunc(ran, func(a, b int) int { return cmp.Compare(first(a), first(b)) })
	for k, j := range slots {
		order[j] = ran[k]
	}
	p.order = &order
	return order
}

// finished says which steps are done for an issue, indexed like steps. A role
// is finished when its last verdict passed and it has not started again since;
// a PR stage must also have passed after the last developer row, so a fix round
// takes QA, docs and the reviews back. A step is done when at least one of its
// roles finished and every role of it that ran is finished. Merge is done only
// when the merge is recorded. An issue without rows has nothing done.
func (i *issue) finished() (done [publicSteps]bool) {
	if i == nil {
		return done
	}
	round, start, last, pass := -1, map[string]int{}, map[string]int{}, map[string]bool{}
	for j, e := range i.rows {
		role := ""
		switch k := e.Kind(); {
		case k == "stage_start":
			role = text(e, "stage")
			start[role] = j
		case verdict(e) && k == e.Role():
			role = k
			last[role], pass[role] = j, cellState(text(e, "verdict")) == "pass"
		default:
			continue
		}
		if role == "developer" {
			round = j
		}
	}
	ended := func(role string) bool {
		j, ok := last[role]
		s, started := start[role]
		return ok && pass[role] && (!started || j > s) && (!slices.Contains(prRoles, role) || j > round)
	}
	for k, s := range steps {
		some, all := false, true
		for _, role := range s.roles {
			_, started := start[role]
			_, said := last[role]
			if !started && !said {
				continue
			}
			ok := ended(role)
			some, all = some || ok, all && ok
		}
		done[k] = some && all
	}
	done[publicSteps-1] = i.merged
	return done
}

// percentDone is the share of the five steps that are done, rounded down.
func percentDone(done [publicSteps]bool) int {
	n := 0
	for _, d := range done {
		if d {
			n++
		}
	}
	return n * 100 / publicSteps
}
