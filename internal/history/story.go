package history

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/mission"
)

const stepsShown = 40

type merged struct {
	issue, pr int
	at        time.Time
}

type story struct {
	result            Result
	reason            string
	issue, pr, others int
	ended             time.Time
	merges            []merged
}

// story decides what one run's records prove. A merge counts only when this
// run's own rows record it with an issue and a pull request.
func (v *view) story(r *run) (s story) {
	s = story{issue: max(0, r.rec.Issue), ended: r.ended}
	var rows []row
	if r.work != nil {
		rows = r.work.rows
	}
	pulls := map[int]int{} // the last pull request of an issue
	issues := map[int]bool{}
	var last row
	for _, e := range rows {
		if e.issue > 0 {
			last = e
			issues[e.issue] = true
			if e.pr > 0 {
				pulls[e.issue] = e.pr
			}
		}
		if e.kind == "merged" && e.issue > 0 && e.pr > 0 &&
			!slices.ContainsFunc(s.merges, func(m merged) bool { return m.issue == e.issue && m.pr == e.pr }) {
			s.merges = append(s.merges, merged{e.issue, e.pr, e.at})
		}
		if e.kind == "run_end" && s.ended.IsZero() && !e.at.Before(time.Unix(0, r.rec.Started).Truncate(time.Second)) {
			s.ended = e.at
		}
	}
	if s.issue == 0 { // a run over the queue: its record names no issue at the end
		if n := len(s.merges); n > 0 {
			s.issue = s.merges[n-1].issue
		} else {
			s.issue = last.issue
		}
	}
	s.pr = pulls[s.issue]
	defer func() {
		delete(issues, s.issue)
		s.others = len(issues)
	}()

	word, code, coded := strings.Cut(r.rec.Result, ":")
	if !coded {
		word, code = "", r.rec.Result
	}
	why, known := reasons[code]
	switch {
	case code == "stop-requested":
		s.result, s.reason = Stopped, "Stopped on request after its current step"
	case code == "aborted":
		s.result, s.reason = Stopped, "Stopped at once on request"
	case code == "interrupted":
		s.result, s.reason = Interrupted, "Interrupted before it could finish"
	case r.rec.Status == control.StatusStopFailed:
		s.result, s.reason = Interrupted, "A stop was requested, and its end was never confirmed"
	case code == "":
		s.result, s.reason = Interrupted, "Cut off: the run left no result"
	case known && why.result != "":
		s.result, s.reason = why.result, why.text
	case word == "ok":
		s.result, s.reason = Completed, cmp.Or(why.text, "Ended without an error")
	default:
		s.result, s.reason = Failed, cmp.Or(why.text, "Ended with an error")
	}

	own := slices.IndexFunc(s.merges, func(m merged) bool { return m.issue == s.issue })
	switch {
	case own >= 0 || len(s.merges) > 0 && s.result == Completed:
		m := s.merges[max(0, own)]
		if own < 0 {
			m = s.merges[len(s.merges)-1]
			s.issue = m.issue
		}
		s.pr = m.pr
		text := fmt.Sprintf("Merge of pull request #%d is recorded", m.pr)
		if n := len(s.merges) - 1; n == 1 {
			text += ", and one more merge"
		} else if n > 1 {
			text += fmt.Sprintf(", and %d more merges", n)
		}
		if s.result != Completed && s.reason != "" {
			text += ". Then: " + lower(s.reason)
		}
		s.result, s.reason = Merged, text
		return s
	case s.result == Completed:
		if code == "merged" {
			s.reason = "The run reported a merge, but no merge record can be tied to it"
		} else {
			s.reason += ", no merge recorded"
		}
	case s.result == Blocked:
		if ask := v.asked(r, rows, s.issue); ask != "" {
			s.reason += ": " + ask
		}
	case s.result == Failed:
		if left := unsolved(rows, s.issue); left != "" {
			s.reason = left + ". " + s.reason
		}
	}
	if n := len(s.merges); n == 1 {
		s.reason += fmt.Sprintf(". Pull request #%d was merged earlier in this run", s.merges[0].pr)
	} else if n > 1 {
		s.reason += fmt.Sprintf(". %d merges are recorded earlier in this run", n)
	}
	if at := v.laterMerge(r, s.issue, s.pr); !at.IsZero() {
		s.reason += fmt.Sprintf(". Pull request #%d was merged by another run or by hand", s.pr)
	}
	return s
}

func lower(s string) string { return strings.ToLower(s[:1]) + s[1:] }

// asked is what the last request for help in this run says.
func (v *view) asked(r *run, rows []row, issue int) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if e := rows[i]; e.issue == issue && e.summary != "" {
			text := strings.TrimLeft(strings.TrimSpace(e.summary), "*")
			text = strings.TrimLeft(strings.TrimPrefix(text, "BLOCKED:"), "* ")
			return Plain(text, 200, v.local(r)...)
		}
	}
	return ""
}

func bad(verdict string) bool {
	switch verdict {
	case "FAIL", "CHANGES", "FINDINGS", "BLOCKED", "RESTAMP_FAIL":
		return true
	}
	return false
}

func good(verdict string) bool {
	switch verdict {
	case "PASS", "APPROVED", "CLEAR", "CONFIRMED", "RESTAMP_PASS", "PR_OPENED":
		return true
	}
	return false
}

func gate(role string) bool {
	switch role {
	case "qa", "reviewer", "security", "adversarial":
		return true
	}
	return false
}

// fixes counts the times a developer answered a gate that had said no.
func fixes(rows []row, issue int) int {
	n, owed := 0, false
	for _, e := range rows {
		if e.issue != issue || e.kind != e.role {
			continue
		}
		if gate(e.role) && bad(e.verdict) {
			owed = true
		} else if e.role == "developer" && owed {
			n, owed = n+1, false
		}
	}
	return n
}

func after(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return " after one fix round"
	}
	return fmt.Sprintf(" after %d fix rounds", n)
}

// unsolved names the gate whose last word was no.
func unsolved(rows []row, issue int) string {
	for i := len(rows) - 1; i >= 0; i-- {
		e := rows[i]
		if e.issue != issue || e.kind != e.role || e.verdict == "" {
			continue
		}
		if gate(e.role) && bad(e.verdict) {
			return mission.StageName(e.role) + " still found problems" + after(fixes(rows, issue))
		}
		return ""
	}
	return ""
}

// Fact is one thing that the records show. Mark is yes, no or info.
type Fact struct {
	Mark string `json:"mark"`
	Text string `json:"text"`
	At   string `json:"at,omitempty"`
}

// Step is one dispatch of a stage. Seconds is null when the log has no time.
type Step struct {
	Name    string `json:"name"`
	Tone    string `json:"tone"` // done, fix, bad or plain
	Seconds *int64 `json:"seconds"`
}

// Detail is one run, opened.
type Detail struct {
	Row
	Facts     []Fact `json:"facts"`
	Steps     []Step `json:"steps"`
	MoreSteps int    `json:"more_steps,omitempty"`
	StepsNote string `json:"steps_note,omitempty"`
	// Activity is one row for every launch of an agent in the run.
	Activity *Activity `json:"activity"`
}

func (v *view) detail(r *run) *Detail {
	s := v.story(r)
	d := &Detail{Row: v.row(r), Facts: []Fact{}, Steps: []Step{}, Activity: v.activity(r)}
	add := func(mark, text string, at time.Time) { d.Facts = append(d.Facts, Fact{mark, text, stamp(at)}) }
	on := func(issue int) string {
		if issue == s.issue {
			return ""
		}
		return " for issue #" + strconv.Itoa(issue)
	}
	for _, m := range s.merges {
		add("yes", fmt.Sprintf("Pull request #%d merged%s", m.pr, on(m.issue)), m.at)
	}
	var rows []row
	if r.work != nil {
		rows = r.work.rows
		d.facts(rows, s, add)
	}
	if at := v.laterMerge(r, s.issue, s.pr); !at.IsZero() {
		add("info", fmt.Sprintf("Pull request #%d was merged by another run or by hand", s.pr), at)
	}
	others := map[int]bool{}
	var names []string
	for _, e := range rows {
		if e.issue > 0 && e.issue != s.issue && !others[e.issue] {
			others[e.issue] = true
			names = append(names, "#"+strconv.Itoa(e.issue))
		}
	}
	if len(names) > 20 {
		names = append(names[:20], fmt.Sprintf("and %d more", len(names)-20))
	}
	if len(names) > 0 {
		add("info", "This run also worked on "+strings.Join(names, ", "), time.Time{})
	}
	if r.rec.Status == control.StatusStale {
		add("info", "The record was never closed, so the end may be unknown", time.Time{})
	}
	if s.result != Merged && len(s.merges) == 0 {
		if s.pr > 0 {
			add("info", fmt.Sprintf("No merge of pull request #%d is recorded in this run", s.pr), time.Time{})
		} else {
			add("info", "No merge is recorded in this run", time.Time{})
		}
	}
	switch {
	case r.work == nil:
		add("info", "No entry of the project log can be tied to this run with certainty, so its pull request and verdicts are unknown", time.Time{})
		d.Steps = v.logSteps(r)
		if len(d.Steps) > 0 {
			d.StepsNote = "From the run's own log, which has the order and no times."
		} else {
			d.StepsNote = "No steps are recorded for this run."
		}
	default:
		d.Steps = steps(rows, s.issue, len(names) > 0)
		if len(d.Steps) == 0 {
			d.StepsNote = "No steps are recorded for this run."
		} else if r.work.over {
			d.StepsNote = "This run has more entries than are read here."
		}
	}
	if n := len(d.Steps) - stepsShown; n > 0 {
		d.Steps, d.MoreSteps = d.Steps[:stepsShown], n
	}
	return d
}

var verdictWords = map[string]string{
	"qa PASS": "QA passed", "qa FAIL": "QA found problems", "qa BLOCKED": "QA asked for help",
	"reviewer APPROVED": "Review approved", "reviewer PASS": "Review approved", "reviewer CHANGES": "Review asked for changes", "reviewer FINDINGS": "Review asked for changes", "reviewer BLOCKED": "Review asked for help",
	"security CLEAR": "Security approved", "security APPROVED": "Security approved", "security PASS": "Security approved", "security CHANGES": "Security asked for changes", "security FINDINGS": "Security asked for changes", "security BLOCKED": "Security asked for help",
	"adversarial CLEAR": "Adversarial check passed", "adversarial APPROVED": "Adversarial check passed", "adversarial PASS": "Adversarial check passed", "adversarial FINDINGS": "Adversarial check found problems", "adversarial CHANGES": "Adversarial check found problems", "adversarial BLOCKED": "Adversarial check asked for help",
	"validator CONFIRMED": "Issue confirmed", "validator ALREADY_FIXED": "Found to be fixed already", "validator DUPLICATE": "Found to be a duplicate", "validator NEEDS_MORE_INFO": "Needs more information", "validator SECURITY_THREAT": "Held as a possible security threat", "validator BLOCKED": "Validation asked for help",
	"developer PR_OPENED": "Changes delivered to the pull request", "developer BLOCKED": "Build asked for help",
}

// facts keeps the last word of each stage on the run's issue.
func (d *Detail) facts(rows []row, s story, add func(string, string, time.Time)) {
	last := map[string]row{}
	var order []string
	for _, e := range rows {
		if e.issue != s.issue || s.issue == 0 {
			continue
		}
		if e.kind == "pr-opened" && e.pr > 0 {
			add("yes", fmt.Sprintf("Pull request #%d opened", e.pr), e.at)
		}
		if e.kind != e.role || verdictWords[e.role+" "+e.verdict] == "" {
			continue
		}
		if _, ok := last[e.role]; !ok {
			order = append(order, e.role)
		}
		last[e.role] = e
	}
	rounds := after(fixes(rows, s.issue))
	for _, name := range order {
		e := last[name]
		text, mark := verdictWords[name+" "+e.verdict], "yes"
		if bad(e.verdict) {
			mark = "no"
		} else if !good(e.verdict) {
			mark = "info"
		}
		if name == "qa" {
			text += rounds
		}
		add(mark, text, e.at)
	}
}

func steps(rows []row, issue int, several bool) []Step {
	type open struct {
		step     int
		row      row
		finished bool
	}
	var out []Step
	var all []*open
	owed := map[int]bool{} // the issue's gates have said no, so a build is a fix
	find := func(role string, issue int, dispatch string, finished bool) *open {
		for i := len(all) - 1; i >= 0; i-- {
			o := all[i]
			if stageOf(o.row) == role && o.row.issue == issue && (finished || !o.finished) &&
				(dispatch == "" || o.row.dispatch == "" || dispatch == o.row.dispatch) {
				return o
			}
		}
		return nil
	}
	start := func(e row, name string) *open {
		step := Step{Name: mission.StageName(name), Tone: "plain"}
		if name == "developer" && owed[e.issue] {
			step.Name, step.Tone = "Fix", "fix"
		}
		if several && e.issue > 0 {
			step.Name += " #" + strconv.Itoa(e.issue)
		}
		out = append(out, step)
		e.stage = name
		all = append(all, &open{step: len(out) - 1, row: e})
		return all[len(all)-1]
	}
	for _, e := range rows {
		switch {
		case e.kind == "stage_start" && e.stage != "":
			start(e, e.stage)
		case (e.kind == "stage_complete" && e.role != "") || (e.kind == "stage_interrupted" && e.stage != ""):
			name := e.role
			if e.kind == "stage_interrupted" {
				name = e.stage
			}
			o := find(name, e.issue, e.dispatch, false)
			begun := o != nil
			if o == nil {
				o = start(e, name)
			}
			o.finished = true
			if e.seconds >= 0 {
				n := e.seconds
				out[o.step].Seconds = &n
			} else if n := int64(e.at.Sub(o.row.at).Seconds()); begun && n >= 0 {
				out[o.step].Seconds = &n
			}
			if e.kind == "stage_interrupted" {
				out[o.step].Tone = "bad"
			}
		case e.kind == e.role && e.verdict != "":
			if o := find(e.role, e.issue, e.dispatch, true); o != nil {
				switch {
				case e.verdict == "BLOCKED":
					out[o.step].Tone = "bad"
				case bad(e.verdict):
					out[o.step].Tone = "fix"
				case good(e.verdict) && out[o.step].Tone == "plain":
					out[o.step].Tone = "done"
				}
			}
			if gate(e.role) && bad(e.verdict) {
				owed[e.issue] = true
			} else if e.role == "developer" {
				owed[e.issue] = false
			}
		}
	}
	return out
}

func stageOf(e row) string { return cmp.Or(e.stage, e.role) }

// logSteps takes the names of the steps from the run's own log.
func (v *view) logSteps(r *run) []Step {
	out := []Step{}
	text, err := v.ix.Store.Log(r.rec.ID)
	if err != nil {
		return out
	}
	for line := range strings.Lines(text) {
		name, _, ok := logStage(strings.TrimSpace(line))
		if ok && !strings.HasPrefix(name, "wait-") && name != "ci" && name != "merge" {
			out = append(out, Step{Name: mission.StageName(name), Tone: "plain"})
		}
	}
	return out
}
