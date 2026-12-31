package mission

import (
	"cmp"
	"fmt"
	"html"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func esc(s string) string {
	escaped := html.EscapeString(s)
	if strings.ContainsAny(s, `"'`) {
		escaped = strings.ReplaceAll(strings.ReplaceAll(escaped, "&#39;", "&#x27;"), "&#34;", "&quot;")
	}
	return escaped
}
func cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
func show(ok bool, s string) string {
	if ok {
		return s
	}
	return ""
}
func plural(n int, s string) string { return strconv.Itoa(n) + " " + s + show(n != 1, "s") }
func sum(ns []int) int {
	n := 0
	for _, v := range ns {
		n += v
	}
	return n
}
func percent(a, b int) int {
	if b == 0 {
		return 0
	}
	return int(math.RoundToEven(100 * float64(a) / float64(b)))
}
func vc(f float64) string { return "v-" + strconv.Itoa(int(max(0, min(100, f)))) }
func short(n int) string {
	for _, u := range []struct {
		size   int
		suffix string
	}{{1e9, "B"}, {1e6, "M"}, {1000, "K"}} {
		if n >= u.size {
			if n >= 10*u.size || n%u.size == 0 {
				return strconv.Itoa(n/u.size) + u.suffix
			}
			return fmt.Sprintf("%.1f%s", float64(n)/float64(u.size), u.suffix)
		}
	}
	return strconv.Itoa(n)
}
func duration(seconds int, long bool) string {
	seconds = max(0, seconds)
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm", seconds/60)
	case long:
		return fmt.Sprintf("%dh %02dm", seconds/3600, seconds%3600/60)
	case seconds < 86400:
		return fmt.Sprintf("%dh", seconds/3600)
	}
	return fmt.Sprintf("%dd", seconds/86400)
}
func (d *Deck) since(t time.Time, form string) string {
	if t.IsZero() {
		return ""
	}
	s := duration(int(d.opt.Now.Sub(t).Seconds()), form == "long")
	if !d.opt.Live {
		return s
	}
	return fmt.Sprintf(`<talos-since data-since="%d" data-form="%s">%s</talos-since>`, t.Unix(), form, s)
}
func part(name, cls, inner string) string {
	return `<section class="mc-part mc-sec-` + name + ` ` + cls + `" data-part="` + name + `" id="part-` + name + `">` + inner + `</section>`
}
func head(title, note string) string {
	if note != "" {
		note = `<span class="mc-note">` + esc(note) + `</span>`
	}
	return `<div class="mc-head"><h2>` + esc(title) + `</h2>` + note + `</div>`
}
func ring(size, r, w int, pct float64, label, text string) string {
	mid := size / 2
	around := 2 * 3.14159265 * float64(r)
	if text != "" {
		text = fmt.Sprintf(`<text x="%d" y="%d" text-anchor="middle">%s</text>`, mid, mid+5, esc(text))
	}
	// A round cap draws a dot even for an arc of no length: nothing done, no arc.
	arc := ""
	if pct > 0 {
		arc = fmt.Sprintf(`<circle class="arc" cx="%d" cy="%d" r="%d" stroke-width="%d" stroke-dasharray="%.1f %.1f" transform="rotate(-90 %d %d)"/>`, mid, mid, r, w, around*min(100, pct)/100, around+1, mid, mid)
	}
	return fmt.Sprintf(`<svg class="mc-ringsvg " width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s"><circle class="track" cx="%d" cy="%d" r="%d" stroke-width="%d"/>%s%s</svg>`, size, size, size, size, esc(label), mid, mid, r, w, arc, text)
}
func spark(nums []int) string {
	hi, lo := slices.Max(nums), slices.Min(nums)
	var line, values strings.Builder
	step := 240.0 / float64(max(1, len(nums)-1))
	for i, n := range nums {
		if i > 0 {
			values.WriteByte(',')
			line.WriteString(" L")
		} else {
			line.WriteByte('M')
		}
		values.WriteString(strconv.Itoa(n))
		fmt.Fprintf(&line, "%.1f %.1f", float64(i)*step, 46-float64(n-lo)/float64(max(1, hi-lo))*38)
	}
	return fmt.Sprintf(`<svg class="mc-spark" viewBox="0 0 240 52" preserveAspectRatio="none" data-values="%s" aria-hidden="true"><path class="area" d="%s L240 52 L0 52 Z"/><path class="line" d="%s"/></svg>`, values.String(), line.String(), line.String())
}

var stages = map[string][2]string{"validator": {"Validate", "mint"}, "planner": {"Plan", "blue"}, "pm": {"Spec", "violet"}, "designer": {"Design", "cyan"}, "threat": {"Threat", "rose"}, "developer": {"Build", "cyan"}, "qa": {"QA", "blue"}, "docs": {"Docs", "mint"}, "reviewer": {"Review", "violet"}, "security": {"Security", "violet"}, "adversarial": {"Adversarial", "rose"}}

func stageName(s string) string {
	if label := stages[s][0]; label != "" {
		return label
	}
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "_", " "), "-", " ")
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + strings.ToLower(s[n:])
}
func tone(s string) string { return cmp.Or(stages[s][1], "cyan") }
func (d *Deck) LanesChip() string {
	return fmt.Sprintf(`<span class="livepill" data-piece="lanes-live"><i></i><span>%d<span class="lane-slash">/</span>%d<span class="wide-label"> lanes live</span></span></span>`, len(d.lanes), d.maxLanes)
}
func (d *Deck) HeaderExtras() string {
	return `<span data-piece="meta"><span class="meta">updated ` + d.opt.Now.Format("02 Jan 15:04") + `</span></span>` + d.LanesChip()
}
func (d *Deck) sharedParts() string {
	// What the approved layout puts first: the four figures, the live pipeline,
	// the lanes and what needs a person, then the reader's summaries. The
	// analytics stay on the page, below them.
	return d.hero() + d.kpis() + d.pipeline() + d.lanesHTML() + d.side() + d.opt.Overview +
		part("analytics", "mc-plain mc-below", head("Analytics", "throughput, tokens, gate verdicts and quality")) +
		d.throughput() + d.tokensHTML() + d.gates() + d.quality()
}

// Run details can also occur in free text (a block summary, for example).
// Remote pages don't offer local paths, even when an agent quoted one.
var localPath = regexp.MustCompile(`(^|[\s(=:])(?:~/|/(?:Users|home|private|var|tmp|opt|etc|Volumes|root|mnt|srv|usr)/)[^\s<>"]*`)

func (d *Deck) public(markup string) string {
	if !d.opt.Remote {
		return markup
	}
	paths := []string{d.opt.Home, d.home, d.opt.Root, d.opt.State, d.opt.Log}
	for _, p := range d.projects {
		paths = append(paths, p.root, p.state)
	}
	for _, path := range paths {
		if len(path) > 1 && path[0] == '/' {
			markup = strings.ReplaceAll(markup, esc(path), "[withheld]")
		}
	}
	return localPath.ReplaceAllString(markup, `${1}[withheld]`)
}
func (d *Deck) Dashboard() string {
	return d.public(d.ticker() + `<div class="mc-main">` + d.sharedParts() + `</div>`)
}
func (d *Deck) Fleet(below string) string {
	controls := ""
	if d.opt.Writable {
		controls = d.addProject() + d.configFiles()
		below += turnOff
	}
	return d.public(d.ticker() + `<main class="mc-main">` + d.sharedParts() + d.projectsHTML() + controls + below + `</main>`)
}

var tickerKinds = map[string][2]string{"merged": {"MERGED", "mint"}, "pr-opened": {"PR OPENED", "cyan"}, "blocked": {"BLOCKED", "amber"}, "budget-blocked": {"BUDGET", "rose"}, "run_end": {"RUN END", "dim"}, "scorer": {"SCORE", "violet"}}

func (d *Deck) ticker() string {
	var rows strings.Builder
	count := 0
	for j := len(d.all) - 1; j >= 0 && count < 16; j-- {
		row := d.all[j]
		e := row.e
		k, v := e.Kind(), text(e, "verdict")
		tag, tone := tickerKinds[k][0], tickerKinds[k][1]
		if tag == "" {
			if strings.Contains(k, "observer") {
				tag, tone = "OBSERVER", "amber"
			} else {
				state := cellState(v)
				if state == "" || k == "stage_complete" {
					continue
				}
				tone = "pink"
				if state == "pass" {
					tone = "mint"
				} else if state == "fix-round" {
					tone = "amber"
				}
				tag = strings.ToUpper(cmp.Or(e.Role(), text(e, "stage"))) + " " + strings.ReplaceAll(v, "_", " ")
			}
		}
		line := strings.Join(strings.Fields(cmp.Or(text(e, "summary"), text(e, "details"))), " ")
		if v != "" && strings.HasPrefix(line, v) {
			line = line[len(v):]
			if strings.HasPrefix(line, ",") || strings.HasPrefix(line, ":") {
				line = line[1:]
			}
			line = strings.TrimSpace(line)
		}
		if k == "run_end" && line == "" {
			line = v
		}
		if k == "scorer" && line == "" {
			score, ok := e.Key("score")
			if !ok {
				score = "None"
			}
			line = text(e, "scorer") + " " + score
		}
		where := show(d.opt.Only == "", row.p.slug)
		if n, ok := e.Int("issue"); ok {
			where += show(where != "", " ") + fmt.Sprintf("#%d", n)
		}
		line = where + show(where != "" && line != "", " · ") + cut(line, 90)
		stamp := "--:--"
		if t := parse(text(e, "ts")); !t.IsZero() {
			stamp = t.Format("15:04")
		}
		fmt.Fprintf(&rows, `<li data-kind="%s"><time>%s</time><i class="mc-dot c-%s"></i><b class="c-%s">%s</b><span>%s</span></li>`, esc(k), stamp, tone, tone, esc(strings.TrimSpace(tag)), esc(line))
		count++
	}
	items := cmp.Or(rows.String(), `<li><span>No events recorded yet</span></li>`)
	return part("ticker", "mc-strip", `<h2 class="mc-sr">Recent events</h2><div class="mc-marquee"><ul>`+items+`</ul><ul aria-hidden="true">`+items+`</ul></div>`)
}
func (d *Deck) hero() string {
	merge := "Nothing merged yet."
	if !d.latest.IsZero() {
		merge = `Last merge <b class="c-mint">` + d.since(d.latest, "short") + ` ago</b>.`
	}
	root, title, line, add := "", `<h1 class="mc-title">Fleet</h1>`, plural(len(d.slugs), "project")+" registered, newest first. "+merge, ""
	if s := d.opt.Only; s != "" {
		if len(d.projects) > 0 {
			root = d.projects[0].root
		}
		title = `<p class="mc-title">` + esc(s[strings.LastIndexByte(s, '/')+1:]) + `</p>`
		line = "What this project is doing now. " + merge
	} else if d.opt.Writable {
		add = `<a class="btn" href="#add" data-action="add-project">Add a project</a>`
	}
	return part("hero", "mc-hero", `<div><p class="mc-eyebrow">`+esc(strings.ToUpper(cmp.Or(d.opt.Only, "Fleet")))+` · MISSION CONTROL</p>`+title+`<p class="mc-lead">`+line+`</p></div><div class="mc-hero-actions">`+add+d.runMenu("Run the queue", root, "wide")+`</div>`)
}
func delta(n, old int) string {
	if old == 0 {
		return show(n != 0, "new this wk")
	}
	return fmt.Sprintf("%+d%% wk", percent(n-old, old))
}
func slots(on, total int) string {
	total = max(1, min(12, total))
	on = max(0, min(on, total))
	return `<span class="mc-slots">` + strings.Repeat(`<i class="on"></i>`, on) + strings.Repeat(`<i></i>`, total-on) + `</span>`
}
func tile(key, tone, label, value, unit, aside, note, foot string) string {
	return fmt.Sprintf(`<article class="mc-kpi c-%s" data-kpi="%s"><p class="mc-kpi-top"><span>%s</span><em>%s</em></p><p class="mc-kpi-value"><b>%s</b><span>%s</span></p><p class="mc-kpi-note">%s</p>%s</article>`, tone, key, label, aside, esc(value), esc(unit), esc(note), foot)
}
func (d *Deck) kpis() string {
	held, waits := len(d.lanes), len(d.waits)
	roles := map[string]int{}
	var order []string
	for _, l := range d.lanes {
		r := cmp.Or(l.Stage, "?")
		if roles[r] == 0 {
			order = append(order, r)
		}
		roles[r]++
	}
	slices.SortStableFunc(order, func(a, b string) int { return roles[b] - roles[a] })
	for j, r := range order {
		order[j] = fmt.Sprintf("%d in %s", roles[r], stageName(r))
	}
	status, note := "idle", "no lane is held"
	switch {
	case held > 0:
		status, note = "live", strings.Join(order, ", ")
	case waits > 0:
		status, note = "waiting CI", plural(waits, "issue")+" waiting for CI"
	case d.running || len(d.loose) > 0:
		status, note = "live", "a run is going without a lane"
	}
	labels := map[string]bool{}
	queued, projects := 0, 0
	for _, p := range d.projects {
		queued += p.queued
		if p.queued > 0 {
			projects++
		}
		if s := p.value("issues.label_filter"); s != "" {
			labels[s] = true
		}
	}
	week, tw := d.merges[23:], d.tokens[23:]
	merged, tokens := sum(week), sum(tw)
	value, unit := short(tokens), "tokens"
	if idx := len(value) - 1; strings.Contains("KMB", value[idx:]) {
		value, unit = value[:idx], value[idx:]
	}
	per := "nothing merged this week"
	if d.rounds.total > 0 {
		per = short(tokens/d.rounds.total) + " per merged PR"
	}
	// The approved four: live now, lanes held, merged and tokens. What is blocked
	// is the Needs you panel beside the lanes; the queue is told under Lanes held.
	live := held + len(d.loose)
	starting := ""
	if len(d.loose) > 0 {
		starting = ", " + strconv.Itoa(len(d.loose)) + " starting"
	}
	laneNote := note
	if queued > 0 {
		laneNote = plural(queued, "issue") + " waiting in the queue" + show(d.opt.Only == "" && projects > 1, " of "+plural(projects, "project")) +
			" (" + cmp.Or(strings.Join(slices.Sorted(maps.Keys(labels)), ", "), "ready") + ")"
	}
	return part("kpis", "mc-kpis", `<h2 class="mc-sr">Now</h2>`+
		tile("live", "cyan", "Live now", strconv.Itoa(live), "", status, plural(held, "lane")+starting, slots(held, d.maxLanes))+
		tile("lanes", "blue", "Lanes held", fmt.Sprintf("%d of %d", held, d.maxLanes), "", fmt.Sprintf("%d free", max(0, d.maxLanes-held)), laneNote, slots(held, d.maxLanes))+
		tile("merged", "mint", "Merged · 7d", strconv.Itoa(merged), "PRs", delta(merged, sum(d.merges[16:23])), fmt.Sprintf("best day this week: %d", slices.Max(week)), spark(week))+
		tile("tokens", "violet", "Tokens · 7d", value, unit, delta(tokens, sum(d.tokens[16:23])), per, spark(tw)))
}
