package engine

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

// The adapters normalize both string and object forms. Don't mistake a
// malformed label for the absence of a pipeline label.
type sweepLabel string

func (l *sweepLabel) UnmarshalJSON(data []byte) error {
	if data[0] == '"' {
		return json.Unmarshal(data, (*string)(l))
	}
	var label struct{ Name string }
	err := json.Unmarshal(data, &label)
	*l = sweepLabel(label.Name)
	return err
}

type sweepAuthor string

func (a *sweepAuthor) UnmarshalJSON(data []byte) error {
	if data[0] == '"' {
		return json.Unmarshal(data, (*string)(a))
	}
	var user struct{ Login string }
	err := json.Unmarshal(data, &user)
	*a = sweepAuthor(user.Login)
	return err
}

type sweepIssue struct {
	Number int
	Labels []sweepLabel
	Author sweepAuthor
	Body   string

	mine, pipeline, attempted bool
	lead                      int
}

type sweepPlan struct {
	issues  []sweepIssue
	open    map[int]bool
	members map[int][]*sweepIssue
}

var (
	sweepBatch  = regexp.MustCompile(`(?m)^[ \t]*Batched into:[ \t]*#([0-9]+)`)
	sweepParent = regexp.MustCompile(`Part of #([1-9][0-9]*)`)
	sweepRef    = regexp.MustCompile(`#([0-9]+)`)
	sweepBranch = regexp.MustCompile(`^(?:` + strings.Join(router.DefaultBranchPrefixes(), "|") + `)/issue-([0-9]{1,9})(?:-|$)`)
)

func readSweepIssues(data []byte) *sweepPlan {
	var issues []sweepIssue
	if json.Unmarshal(data, &issues) != nil || issues == nil {
		return nil
	}
	p := &sweepPlan{issues: issues, open: make(map[int]bool, len(issues))}
	for i := range issues {
		issue := &issues[i]
		if issue.Number <= 0 || p.open[issue.Number] || slices.Contains(issue.Labels, "") {
			return nil
		}
		p.open[issue.Number] = true
	}
	slices.SortFunc(issues, func(a, b sweepIssue) int { return a.Number - b.Number })
	return p
}

// readPlanItems is readSweepIssues for a checklist file. Its items have an id
// but no label, author, body or pull request, so a sweep has nothing to heal,
// close or unblock among them. A readable list only says that the read worked.
func readPlanItems(data []byte) *sweepPlan {
	var items []struct{ ID json.RawMessage }
	if json.Unmarshal(data, &items) != nil || items == nil {
		return nil
	}
	return &sweepPlan{open: map[int]bool{}}
}

// Scope changes who can be acted on, never who is open. Even an unassigned
// child holds its epic open, and another operator's lead is not a closed lead.
func (p *sweepPlan) scope(scope string) {
	var owned map[int]bool
	if scope != "-" {
		owned = make(map[int]bool)
		for field := range strings.SplitSeq(scope, ",") {
			if n, err := strconv.Atoi(field); err == nil {
				owned[n] = true
			}
		}
	}
	for i := range p.issues {
		issue := &p.issues[i]
		issue.mine = owned == nil || owned[issue.Number]
		if !issue.mine {
			continue
		}
		var batch bool
		for _, label := range issue.Labels {
			issue.pipeline = issue.pipeline || strings.HasPrefix(string(label), "pipeline:")
			batch = batch || strings.HasPrefix(string(label), "epic:")
		}
		if !batch {
			continue
		}
		match := sweepBatch.FindStringSubmatch(issue.Body)
		if match == nil {
			continue
		}
		lead, err := strconv.Atoi(match[1])
		if err != nil || lead <= 0 || lead == issue.Number {
			continue
		}
		if !p.open[lead] {
			issue.lead = lead
			continue
		}
		if p.members == nil {
			p.members = make(map[int][]*sweepIssue)
		}
		p.members[lead] = append(p.members[lead], issue)
	}
}

// find-pr returns one JSON object per line, most relevant first. Never look
// past a corrupt first answer to select another PR for a close.
func sweepMergedPR(data []byte) (int, bool) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return 0, true
	}
	first, _, _ := bytes.Cut(data, []byte{'\n'})
	var pr struct {
		Number int
		State  string
	}
	if json.Unmarshal(first, &pr) != nil || pr.Number <= 0 || pr.State != "" && pr.State != "MERGED" {
		return 0, false
	}
	return pr.Number, true
}

type sweepPulls struct {
	inFlight map[int]bool // nil means unknown: no dependency may be unblocked
	blocked  []int
}

func readSweepPulls(data []byte, base string) sweepPulls {
	var rows []struct {
		Number                   int
		HeadRefName, BaseRefName string
		Labels                   []sweepLabel
		IsCrossRepository        *bool
	}
	if json.Unmarshal(data, &rows) != nil || rows == nil {
		return sweepPulls{}
	}
	prs := sweepPulls{inFlight: make(map[int]bool)}
	labels := router.DefaultTalosLabels()
	for _, pr := range rows {
		if pr.Number <= 0 || pr.HeadRefName == "" || pr.BaseRefName == "" || slices.Contains(pr.Labels, "") {
			return sweepPulls{}
		}
		if pr.BaseRefName != base {
			continue
		}
		match := sweepBranch.FindStringSubmatch(pr.HeadRefName)
		if match == nil {
			continue
		}
		if (pr.IsCrossRepository == nil || *pr.IsCrossRepository) && !slices.ContainsFunc(pr.Labels, func(l sweepLabel) bool {
			return slices.Contains(labels, string(l))
		}) {
			continue
		}
		n, _ := strconv.Atoi(match[1])
		prs.inFlight[n] = true
		if slices.Contains(pr.Labels, router.BlockedLabel) {
			prs.blocked = append(prs.blocked, pr.Number)
		}
	}
	slices.Sort(prs.blocked)
	return prs
}

func (p *sweepPlan) dependenciesClosed(body string) bool {
	found := false
	for line := range strings.Lines(body) {
		if !strings.HasPrefix(strings.TrimSpace(line), "Depends on:") {
			continue
		}
		for _, m := range sweepRef.FindAllStringSubmatch(line, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil || n <= 0 || p.open[n] {
				return false
			}
			found = true
		}
	}
	return found
}

// Compute the rest from the same snapshot as healing. A failed or part-of
// heal remains a blocker, not evidence that its dependencies can advance.
func (p *sweepPlan) rest(prs sweepPulls, trust review.Trust, planner bool) (blocked []int, epics []*sweepIssue, ready []int) {
	var parents map[int]bool
	if planner {
		parents = make(map[int]bool)
		for i := range p.issues {
			issue := &p.issues[i]
			if !p.open[issue.Number] {
				continue
			}
			for _, m := range sweepParent.FindAllStringSubmatch(issue.Body, -1) {
				if n, err := strconv.Atoi(m[1]); err == nil && n != issue.Number {
					parents[n] = true
				}
			}
		}
	}
	for i := range p.issues {
		issue := &p.issues[i]
		n := issue.Number
		if !issue.mine || !p.open[n] {
			continue
		}
		if slices.Contains(issue.Labels, router.BlockedLabel) {
			blocked = append(blocked, n)
		}
		if issue.attempted {
			continue
		}
		if planner && !parents[n] && slices.Contains(issue.Labels, "pipeline:epic-decomposed") {
			epics = append(epics, issue)
		}
		if issue.pipeline || prs.inFlight == nil || prs.inFlight[n] {
			continue
		}
		// Unlike a marker read, soft trust with no identity trusts nobody.
		author := string(issue.Author)
		if trust.Verify && (author == "" || author != trust.Login && !slices.Contains(trust.Authors, author)) {
			continue
		}
		if p.dependenciesClosed(issue.Body) {
			ready = append(ready, n)
		}
	}
	return blocked, epics, ready
}
