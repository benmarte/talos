package settings

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/mission"
)

func panelStart(b *strings.Builder, name, class string) {
	fmt.Fprintf(b, `<section class="mc-part mc-sec-%s %s" data-part="%s" id="part-%s">`, name, class, name, name)
}

func panelHead(b *strings.Builder, title, note string) {
	fmt.Fprintf(b, `<div class="mc-head"><h2>%s</h2><span class="mc-note">%s</span></div>`, esc(title), esc(note))
}

func layerName(layer string) string {
	name, _, _ := strings.Cut(layer, ":")
	switch name {
	case "project", "project-profile":
		return "repo"
	case "profile":
		return "global"
	case "user-project-profile":
		return "user-project"
	case "derived", "unavailable", "":
		return "default"
	}
	return name
}

func layerBadge(layer string) string {
	return `<i class="mc-badge o-` + esc(layer) + `">` + esc(layer) + `</i>`
}

func meter(n float64) string { return "v-" + strconv.Itoa(int(max(0, min(100, n)))) }

func (p *page) panels(b *strings.Builder) {
	root := ""
	if p.project != nil {
		root = p.project.Root
	}
	now := time.Now()
	if ts, err := strconv.ParseInt(p.env["TALOS_NOW"], 10, 64); err == nil {
		now = time.Unix(ts, 0)
	}
	facts := mission.Records(root, p.cfg, now)
	panelStart(b, "settings-hero", "mc-hero")
	title, runs, note := "Global settings", "by default", "global definitions"
	if p.project != nil {
		title, runs, note = "Settings", "in this project", "global definitions + this project's layer, as the loader merges them"
	}
	fmt.Fprintf(b, `<div><p class="mc-eyebrow">%s · CONTROL DECK</p><h1 class="mc-title">%s</h1><p class="mc-lead">What runs where. Changes stay staged in the save bar until you save.</p></div></section>`, esc(strings.ToUpper(cmp.Or(p.Slug, "Global"))), title)
	panelStart(b, "facts", "mc-plain")
	fmt.Fprintf(b, `<h2>What runs %s</h2><div class="mc-facts">`, runs)
	for _, row := range [][3]string{{"agents.profile", "Active profile", "none"}, {"agents.model", "Model", "session default"}, {"issues.max_parallel", "Max parallel", "-"}, {"execution.isolation", "Isolation", "-"}} {
		h := p.show[row[0]]
		layer := layerName(h.layer)
		fmt.Fprintf(b, `<div class="mc-fact o-%s" data-fact="%s" data-layer="%s"><span>%s</span><b>%s</b>%s</div>`, esc(layer), row[0], esc(layer), row[1], esc(cmp.Or(h.text, row[2])), layerBadge(layer))
	}
	b.WriteString(`</div></section>`)
	panelStart(b, "profiles", "mc-plain")
	panelHead(b, "Profiles", note)
	b.WriteString(`<div class="mc-profile-cards">`)
	type scores struct {
		sum   float64
		count int
	}
	byProfile := make(map[string]scores)
	for _, e := range facts.Events {
		if e.Kind() != "scorer" {
			continue
		}
		name, _ := e.Text("stage_profile")
		if score, ok := e.Amount("score"); ok && score <= 1 && name != "" {
			s := byProfile[name]
			s.sum += score
			s.count++
			byProfile[name] = s
		}
	}
	tones := []string{"cyan", "violet", "mint", "blue", "amber", "rose"}
	for i, card := range p.cards {
		s := byProfile[card.name]
		avg := -1.0
		if s.count > 0 {
			avg = s.sum / float64(s.count)
		}
		p.panelProfile(b, card, tones[i%len(tones)], avg)
	}
	b.WriteString(`<a class="mc-profile new c-cyan" data-profile="__new" href="#new-profile"><svg width="64" height="64" viewBox="0 0 64 64" aria-hidden="true"><circle class="mc-spin" cx="32" cy="32" r="28"/><path d="M32 22v20M22 32h20"/></svg><b>New profile</b><span>name, runner, mode, model, endpoint</span></a></div></section>`)
	p.cascade(b)
	p.panelStages(b, facts)
	p.panelObservers(b, facts.ObserverLast)
	p.panelLimits(b, facts)
	p.panelNotifications(b)
	p.panelResolved(b)
	p.panelSkills(b, root, facts.Stages)
}

func (p *page) panelProfile(b *strings.Builder, c profileCard, tone string, avg float64) {
	name := esc(c.name)
	fmt.Fprintf(b, `<article class="mc-profile c-%s%s" data-profile="%s"><header><svg class="mc-core" width="84" height="84" viewBox="0 0 92 92" aria-hidden="true"><circle class="mc-spin a" cx="46" cy="46" r="42"/><circle class="mc-spin b" cx="46" cy="46" r="33"/><circle class="c" cx="46" cy="46" r="20"/><circle class="d" cx="46" cy="46" r="7"/></svg><div class="mc-pills">`, tone, flag(c.active, " chosen"), name)
	if c.active {
		b.WriteString(`<span class="mc-live"><i></i>active here</span>`)
	}
	if c.defaulted {
		b.WriteString(`<span>global default</span>`)
	}
	if c.refused {
		b.WriteString(`<span>refused by the loader</span>`)
	}
	if cap := c.body.get("max_parallel"); !empty(cap) {
		fmt.Fprintf(b, `<span>max_parallel %s</span>`, esc(display(cap)))
	}
	model := display(c.model.value)
	if model == "(empty)" || model == "(unset)" {
		model = "session default"
	}
	fmt.Fprintf(b, `</div></header><h3>%s</h3><div class="mc-model" data-field="model"><p><span>Model</span>%s</p><b>%s</b></div><div class="mc-rows">`, name, layerBadge(layerName(c.model.layer)), esc(model))
	for _, item := range []struct {
		key, label string
		f          foundValue
	}{{"runner", "Runner", c.runner}, {"mode", "Mode", c.mode}, {"endpoint", "Endpoint", c.address}} {
		text := display(item.f.value)
		if text == "(empty)" || text == "(unset)" || text == "-" && !c.refused {
			text = "none"
		}
		fmt.Fprintf(b, `<p data-field="%s"><span>%s</span><b>%s</b>%s</p>`, item.key, item.label, esc(text), layerBadge(layerName(item.f.layer)))
	}
	score := "—"
	if avg >= 0 {
		score = fmt.Sprintf("%.2f", avg)
	}
	fmt.Fprintf(b, `</div><div class="mc-judge" data-field="score"><span>judge avg</span><i class="%s"></i><b>%s</b></div><p class="mc-pills">`, meter(avg*100), score)
	start := b.Len()
	slices.Sort(c.panelRoles.keys)
	for _, role := range c.panelRoles.keys {
		if v := dig(c.panelRoles, []string{role, "model"}); !empty(v) {
			fmt.Fprintf(b, `<span>%s · %s</span>`, esc(role), esc(display(v)))
		}
	}
	if b.Len() == start {
		b.WriteString(`<span>base stages</span>`)
	}
	label := "Use here"
	if c.active {
		label = "✓ In use here"
	}
	fmt.Fprintf(b, `</p><button type="button" class="btn" data-choose-profile="%s"%s%s>%s</button></article>`, name, flag(p.live || !p.Writable, " disabled"), flag(p.live, ` title="A run is in flight; switch when it ends"`), label)
}

func (p *page) cascade(b *strings.Builder) {
	panelStart(b, "cascade", "mc-panel")
	panelHead(b, "Cascade", "agents.profile · which layer wins")
	b.WriteString(`<ol class="mc-cascade">`)
	path := p.store.globalPath
	if home := strings.TrimRight(p.env["HOME"], "/"); home != "" && strings.HasPrefix(path, home+"/") {
		path = "~" + path[len(home):]
	}
	value := p.show["agents.profile"]
	winner := cmp.Or(value.layer, "default")
	profile := func(data *object) string { text, _ := dig(data, []string{"agents", "profile"}).(string); return text }
	says := func(held, where, name string) string {
		if held == "" {
			return "no " + name + " · " + where
		}
		return name + ` = "` + held + `" · ` + where
	}
	global, repo, mine := profile(p.global), profile(p.repo), profile(p.mine)
	env := p.store.schema.mask([]string{"agents", "profile"}, p.env["TALOS_PROFILE"]).(string)
	repoLine, projectLine, envLine := "each project's own file", "your own choice per project", "TALOS_PROFILE unset"
	if p.project != nil {
		repoLine = says(repo, configName, "agents.profile")
		projectLine = says(mine, path, `projects["`+p.Slug+`"].agents.profile`)
	}
	if env != "" {
		envLine = "TALOS_PROFILE = " + env
	}
	resolved := "profile=" + cmp.Or(value.text, "none") + " · runner=" + cmp.Or(p.show["agents.runner"].text, "-") + " · model=" + cmp.Or(p.show["agents.model"].text, "session default")
	for _, row := range [][4]string{{"DEFAULT", "default", "", "agents.profile unset: the base agents keys"}, {"GLOBAL", "global", global, says(global, path, "agents.profile")}, {"REPO", "repo", repo, repoLine}, {"PROJECT", "user-project", mine, projectLine}, {"ENV", "env", env, envLine}, {"RESOLVED", winner, value.text, resolved}} {
		name, layer, held, line := row[0], row[1], row[2], row[3]
		state, tag, origin := "dim", "not set", layer
		switch {
		case name == "RESOLVED":
			state, tag, origin = "win", "in effect", "resolved"
		case layer == winner || name == "PROJECT" && winner == "project":
			state, tag = "win", "wins"
		case held != "":
			state, tag = "set", "overridden"
		}
		fmt.Fprintf(b, `<li class="mc-cascade-row %s o-%s" data-layer="%s" data-origin="%s" data-value="%s"><b>%s</b><span>%s</span><em>%s</em></li>`, state, esc(origin), name, esc(layer), esc(held), name, esc(line), tag)
	}
	b.WriteString(`</ol></section>`)
}

func stageOff(switched string) bool {
	switch strings.ToLower(switched) {
	case "false", "0", "no":
		return true
	}
	return false
}

func (p *page) panelStages(b *strings.Builder, facts mission.Facts) {
	panelStart(b, "stages", "mc-panel")
	lead := "What each stage runs on."
	if p.active != "" {
		lead = "Resolved from " + esc(p.active) + "."
	}
	reorder := p.Writable && p.files.has("project")
	status := "✓"
	if facts.Problem != "" {
		status = "✗"
	}
	fmt.Fprintf(b, `<div class="mc-head"><div><h2>Stages</h2><p class="mc-sub">%s A stage that sets nothing takes the value above it.</p></div><button type="button" class="btn" data-show-sources aria-pressed="false">Show sources</button></div><div class="mc-flow-strip%s"><b>FLOW %s</b><ol>`, lead, flag(facts.Problem != "", " invalid"), status)
	for _, stage := range facts.Stages {
		fmt.Fprintf(b, `<li data-flow="%s" class="%s%s">%s</li>`, esc(stage), flag(len(facts.When[stage]) > 0, "conditional"), flag(stageOff(p.show["roles."+stage].text), " off"), esc(stage))
	}
	fmt.Fprintf(b, `</ol><p class="mc-flow-problem" role="status">%s</p><p class="mc-repo-keys" data-repo-keys="pipeline.stages pipeline.stage_when">pipeline.stages and pipeline.stage_when are repo keys: a change to them always saves to this project, committed.%s</p></div><table class="mc-stages-table"><thead><tr><th><span class="mc-sr">Order</span></th><th>Stage</th><th>On</th><th>Model</th><th>Runner</th><th>Effort</th><th>Runs when</th><th>Timeout</th></tr></thead><tbody>`, esc(facts.Problem), flag(reorder, " Drag a row to reorder it."))
	for _, stage := range facts.Stages {
		p.panelStage(b, stage, facts.When[stage], reorder)
	}
	b.WriteString(`</tbody></table></section>`)
}

func (p *page) panelStage(b *strings.Builder, stage string, when []string, reorder bool) {
	name := esc(stage)
	switched := p.show["roles."+stage].text
	off := stageOff(switched)
	fmt.Fprintf(b, `<tr data-stage="%s" data-saves-to="repo"%s%s><td class="mc-move">`, name, flag(off, ` class="off"`), flag(reorder, ` draggable="true"`))
	if reorder {
		fmt.Fprintf(b, `<button type="button" class="mc-drag" data-move-stage="%s" title="Drag, or use the arrow keys" aria-label="Move %s in the flow"><svg width="12" height="16" viewBox="0 0 12 16" aria-hidden="true">`, name, name)
		for _, y := range []int{3, 8, 13} {
			for _, x := range []int{3, 9} {
				fmt.Fprintf(b, `<circle cx="%d" cy="%d" r="1.4" fill="currentColor"/>`, x, y)
			}
		}
		b.WriteString(`</svg></button>`)
	}
	fmt.Fprintf(b, `</td><th scope="row"><b>%s</b><span>%s</span></th><td data-col="on">`, name, esc(roleText[stage]))
	switch {
	case stage == "threat":
		label := "risk areas"
		if strings.TrimSpace(p.show["pipeline.risk_areas"].text) == "" {
			label = "off: no risk areas"
		} else if len(when) > 0 {
			label = "when " + strings.Join(when, "+")
		}
		fmt.Fprintf(b, `<span class="mc-always">%s</span>`, esc(label))
	case switched == "":
		b.WriteString(`<span class="mc-always">always on</span>`)
	default:
		label := "on"
		if off {
			label = "off"
		}
		fmt.Fprintf(b, `<button type="button" class="mc-switch" aria-pressed="%t" aria-label="Run the %s stage" data-stage-switch="%s"%s><i></i><span>%s</span></button>`, !off, name, name, flag(!p.Writable, " disabled"), label)
	}
	answer := p.resolved[stage]
	setting := func(key string) string {
		return cmp.Or(p.show["agents.roles."+stage+"."+key].text, p.show["agents."+key].text)
	}
	source := func(key string) string {
		if !slices.Contains(pageRoles, stage) {
			return "default"
		}
		return esc(layerName(p.find(roleChain(stage, key)...).layer))
	}
	model := cmp.Or(answer.model, setting("model"))
	tone := "mint"
	switch model {
	case "opus":
		tone = "violet"
	case "sonnet":
		tone = "cyan"
	case "haiku":
		tone = "blue"
	case "":
		tone = "dim"
	}
	effort := cmp.Or(answer.effort, setting("effort"))
	lit := slices.Index(effortValues, effort) + 1
	fmt.Fprintf(b, `</td><td data-col="model" data-src="%s"><span class="mc-model-pill c-%s">%s</span></td><td data-col="runner" data-src="%s">%s</td><td data-col="effort" data-src="%s"><span class="mc-effort" data-effort="%d">`, source("model"), tone, esc(cmp.Or(model, "session default")), source("runner"), esc(cmp.Or(answer.runner, setting("runner"), "default")), source("effort"), lit)
	for i := range 4 {
		b.WriteString(`<i` + flag(i < lit, ` class="on"`) + `></i>`)
	}
	fmt.Fprintf(b, `</span><span>%s</span></td><td data-col="when">`, esc(cmp.Or(effort, "default")))
	for _, cond := range when {
		fmt.Fprintf(b, `<span class="mc-when">%s</span>`, esc(cond))
	}
	if len(when) == 0 {
		b.WriteString(`<span class="mc-always">always</span>`)
	}
	seconds, _ := strconv.Atoi(cmp.Or(setting("stage_timeout_s"), defaultTimeout(stage)))
	duration := "off"
	switch {
	case seconds >= 3600:
		duration = fmt.Sprintf("%dh %02dm", seconds/3600, seconds%3600/60)
	case seconds >= 60:
		duration = fmt.Sprintf("%dm", seconds/60)
	case seconds != 0:
		duration = fmt.Sprintf("%ds", max(0, seconds))
	}
	fmt.Fprintf(b, `</td><td data-col="timeout" data-src="default">%s</td></tr>`, duration)
}

func (p *page) panelResolved(b *strings.Builder) {
	panelStart(b, "resolved", "mc-panel half deep")
	panelHead(b, "Resolved values", "talos config show")
	b.WriteString(`<input type="search" aria-label="Filter keys" data-filter="resolved" aria-controls="resolved-values" placeholder="filter keys"><div class="mc-scroll" tabindex="0" role="region" aria-label="Resolved values"><table id="resolved-values">`)
	for _, key := range slices.Sorted(maps.Keys(p.show)) {
		h := p.show[key]
		layer := esc(layerName(h.layer))
		text := h.text
		switch {
		case text != "" && strings.HasSuffix(key, ".runner_args"):
			n := strings.Count(text, `\n`) + 1
			text = strconv.Itoa(n) + " argument" + flag(n != 1, "s")
		case text != "" && key == "notifications.cmd":
			text = "set"
		}
		k := esc(scrub(key))
		fmt.Fprintf(b, `<tr data-resolved-key="%s" data-resolved-layer="%s"><th scope="row">%s</th><td>%s</td><td class="o-%s">%s</td></tr>`, k, layer, k, esc(text), layer, layer)
	}
	b.WriteString(`</table></div></section>`)
}
