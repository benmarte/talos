package mission

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const eye = `<svg class="mc-ico" width="12" height="12" viewBox="0 0 10 10" aria-hidden="true"><circle cx="5" cy="5" r="4" fill="none" stroke="currentColor" stroke-width="1.4"/><circle cx="5" cy="5" r="1.5" fill="currentColor"/></svg>`

// badge sums the observer findings of issue n, or of every placed issue when
// n is 0. On a pipeline node (n 0 and a role) a project that does not run the
// role adds nothing.
func badge(projects []*project, n int, role string) string {
	total := 0
	names := map[string]bool{}
	label := ""
	for _, p := range projects {
		if n == 0 && role != "" && !slices.Contains(p.shown, role) {
			continue
		}
		for k, f := range p.observers {
			_, placed := p.Places[k.issue]
			if f.count == 0 || n > 0 && k.issue != n || n == 0 && !placed || role != "" && k.role != role {
				continue
			}
			total += f.count
			label = cmp.Or(k.name, "observer")
			names[label] = true
		}
	}
	if total == 0 {
		return ""
	}
	if len(names) > 1 {
		label = plural(len(names), "observer")
	}
	return fmt.Sprintf(`<span class="mc-obs-badge" data-observer="%d" title="observer findings">%s%s · %d</span>`, total, eye, esc(label), total)
}
func (r issueRef) stuck() bool {
	i := r.p.issues[r.n]
	return i != nil && i.stuck && !i.live
}
func (r issueRef) waiting() bool {
	i := r.p.issues[r.n]
	return i != nil && i.wait
}
func (d *Deck) chips(issues []issueRef, color string) string {
	if len(issues) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("<ul>")
	for _, r := range issues[:min(4, len(issues))] {
		p, n := r.p, r.n
		title := p.title(n)
		if title == "" && (p.visitor || d.opt.Only == "") {
			title = p.slug
		}
		inner := fmt.Sprintf("<b>#%d</b>", n)
		if title != "" {
			inner += "<span>" + esc(title) + "</span>"
		}
		tone := color
		if r.stuck() {
			tone = "amber"
		}
		fmt.Fprintf(&out, `<li class="mc-issue-chip c-%s" data-issue="%d" data-repo="%s">%s</li>`, tone, n, esc(p.slug), p.link(n, inner, "span"))
	}
	if len(issues) > 4 {
		fmt.Fprintf(&out, `<li class="mc-more">+%d more</li>`, len(issues)-4)
	}
	out.WriteString("</ul>")
	return out.String()
}
func (d *Deck) pipeline() string {
	// Each issue by its own project's policy: at a stage it turned off, the issue is drawn nowhere.
	placed := map[string][]issueRef{}
	for _, p := range d.visible {
		for _, n := range slices.Sorted(maps.Keys(p.Places)) {
			s := p.Places[n]
			r := issueRef{p, n}
			on, off := p.shows(s)
			if off {
				continue
			}
			if !on {
				if r.stuck() {
					continue
				}
				s = ""
			}
			placed[s] = append(placed[s], r)
		}
	}
	var nodes strings.Builder
	fed := false
	for _, s := range d.live {
		issues := placed[s]
		count := len(issues)
		live := slices.ContainsFunc(issues, func(r issueRef) bool { return !r.stuck() && !r.waiting() })
		color := "cyan"
		if !live && count > 0 {
			color = "amber"
		}
		conds := d.when[s]
		when := ""
		if len(conds) > 0 {
			when = `<span class="mc-when" title="pipeline.stage_when">when ` + esc(strings.Join(conds, "+")) + `</span>`
		}
		avg, label := 0, "no runs yet"
		if a := d.durations[s]; a.count > 0 {
			avg = int(math.RoundToEven(float64(a.total) / float64(a.count)))
			label = "avg " + duration(avg, true)
		}
		fmt.Fprintf(&nodes, `<div class="mc-node c-%s%s%s%s%s" data-stage="%s"><div class="mc-orb"><b data-count="%d">%d</b></div><span class="mc-node-name">%s</span><span class="mc-avg" data-avg="%d">%s</span>%s%s%s</div>`, color, show(count > 0, " lit"), show(live, " live"), show(fed, " fed"), show(len(conds) > 0, " conditional"), esc(s), count, count, esc(stageName(s)), avg, label, when, badge(d.projects, 0, s), d.chips(issues, tone(s)))
		fed = live
	}
	merged := sum(d.merges[23:])
	merge := placed["merge"]
	parked := 0
	for _, r := range merge {
		if r.waiting() {
			parked++
		}
	}
	ready := len(merge) - parked
	fmt.Fprintf(&nodes, `<div class="mc-node c-mint lit merge%s" data-stage="merge"><div class="mc-orb"><b data-count="%d">%d</b></div><span class="mc-node-name">Merge</span><span class="mc-avg">this week</span>`, show(fed, " fed"), merged, merged)
	if ready > 0 {
		fmt.Fprintf(&nodes, `<span class="mc-avg" data-ready="%d">%d to merge</span>`, ready, ready)
	}
	if parked > 0 {
		fmt.Fprintf(&nodes, `<span class="mc-avg" data-waiting-ci="%d">%d waiting CI</span>`, parked, parked)
	}
	nodes.WriteString(d.chips(merge, "mint") + "</div>")
	if lost := placed[""]; len(lost) > 0 {
		fmt.Fprintf(&nodes, `<div class="mc-node c-dim" data-stage=""><div class="mc-orb"><b data-count="%d">%d</b></div><span class="mc-node-name">Elsewhere</span><span class="mc-avg">stage not recorded</span>%s</div>`, len(lost), len(lost), d.chips(lost, "cyan"))
	}
	note := "Every stage the projects run, in the default order."
	if d.opt.Only != "" {
		note = `The flow <code>pipeline.stages</code> declares, in its order.`
	}
	note += " A dashed ring runs only when its condition matches."
	if len(d.unread) > 0 {
		note += ` <strong data-unread>The config of ` + esc(strings.Join(d.unread, ", ")) + ` could not be read: ` + their(len(d.unread)) + ` agents are not drawn and ` + their(len(d.unread)) + ` issues in flight are under Elsewhere.</strong>`
	}
	if len(d.invalid) > 0 {
		note += ` <strong data-flow-invalid>The flow of ` + esc(strings.Join(d.invalid, ", ")) + ` is invalid: ` + their(len(d.invalid)) + ` agents are not drawn and ` + their(len(d.invalid)) + ` issues in flight are under Elsewhere.</strong>`
	}
	return part("pipeline", "mc-panel deep", `<div class="mc-head"><div><h2>Live pipeline</h2><p class="mc-sub">`+note+`</p></div><p class="mc-key"><span><i class="mc-dot c-cyan"></i>working</span><span><i class="mc-dot c-amber"></i>needs you</span><span><i class="mc-dot hollow"></i>empty</span></p></div><div class="mc-flow">`+nodes.String()+`</div>`+d.facts())
}
func their(n int) string {
	if n > 1 {
		return "their"
	}
	return "its"
}
func (d *Deck) facts() string {
	var oldest time.Time
	number, stage := "none", ""
	for _, l := range d.lanes {
		if _, off := l.p.shows(l.Stage); off {
			continue
		}
		at := l.Stage
		if !l.p.named(at) {
			at = ""
		}
		if t := parse(l.StartedAt); !t.IsZero() && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
			number = "#" + strconv.Itoa(l.Issue)
			stage = d.since(t, "short") + " in " + esc(stageName(cmp.Or(at, "?")))
		}
	}
	var worst issue
	n := 0
	locks := map[string]bool{}
	for _, p := range d.projects {
		locks[cmp.Or(p.value("merge.queue_lock"), "off")] = true
		for id, s := range p.Places {
			i := p.issues[id]
			if _, off := p.shows(s); off || !p.named(i.last) {
				continue
			}
			if cmp.Or(cmp.Compare(i.total, worst.total), cmp.Compare(i.last, worst.last), cmp.Compare(i.count, worst.count), cmp.Compare(id, n)) > 0 {
				worst = *i
				n = id
			}
		}
	}
	attempts := "on the issues in flight"
	if worst.total > 0 {
		attempts = fmt.Sprintf("#%d: at %s / in all", n, esc(stageName(worst.last)))
	}
	avg, share := "—", "—"
	if d.rounds.total > 0 {
		avg = fmt.Sprintf("%.1f", float64(d.rounds.fixes)/float64(d.rounds.total))
		share = fmt.Sprintf("%d%%", d.rounds.share())
	}
	var out strings.Builder
	out.WriteString(`<dl class="mc-strip-facts">`)
	fact := func(key, label, value, note, attrs string) {
		fmt.Fprintf(&out, `<div data-fact="%s"%s><dt>%s</dt><dd><b>%s</b><span>%s</span></dd></div>`, key, attrs, label, esc(value), note)
	}
	fact("oldest", "Oldest in flight", number, stage, "")
	fact("attempts", "Fix attempts", fmt.Sprintf("%d / %d", worst.count, worst.total), attempts, "")
	fact("fix-rounds", "Fix rounds · 7d", avg, "per merged PR", "")
	fact("no-fix", "No fix round · 7d", share, "of merged PRs", fmt.Sprintf(` data-value="%d"`, d.rounds.share()))
	fact("lanes", "Lanes held", fmt.Sprintf("%d / %d", len(d.lanes), d.maxLanes), "run.max_lanes", "")
	fact("queue-lock", "Merge lock", cmp.Or(strings.Join(slices.Sorted(maps.Keys(locks)), " / "), "off"), "merge.queue_lock", "")
	out.WriteString("</dl>")
	return out.String()
}
func (d *Deck) needs() string {
	var rows, rest strings.Builder
	for idx, r := range d.blocked {
		i := r.p.issues[r.n]
		title := r.p.title(r.n)
		if title != "" {
			title = "<strong>" + esc(title) + "</strong>"
		}
		inner := fmt.Sprintf(`<span class="mc-needs-top"><b>#%d · %s</b><time>%s</time></span>%s<span class="mc-why">%s</span>`, r.n, esc(r.p.slug), d.since(i.since, "short"), title, esc(cmp.Or(i.why, "blocked")))
		dst := &rows
		if idx >= 5 {
			dst = &rest
		}
		fmt.Fprintf(dst, `<li data-issue="%d">%s%s</li>`, r.n, r.p.link(r.n, inner, "div"), d.action(r))
	}
	n := len(d.blocked)
	total := "All " + plural(n, "blocked issue")
	note, tail := "Nothing is blocked.", ""
	if n > 0 {
		note = "Blocked issues, oldest first."
		tail = `<p class="mc-needs-all">` + total + `</p>`
	}
	if n > 5 {
		tail = `<details class="mc-needs-all"><summary>` + total + `</summary><ul>` + rest.String() + `</ul></details>`
	}
	return part("needs", "mc-panel warm", fmt.Sprintf(`<div class="mc-head"><h2>Needs you</h2><b class="mc-count">%d</b></div><p class="mc-sub">%s</p><ul>%s</ul>%s%s`, n, note, rows.String(), tail, d.finishedToday()))
}
