package dashboard

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/history"
	"github.com/benmarte/talos/internal/mission"
)

// overviewRuns is how many finished runs the Fleet shows; the rest are a link away.
const overviewRuns = 3

// overview is what the Fleet shows under Lanes and Needs you for this reader:
// the latest finished runs that they may open, and for an admin who can sign in
// and which projects anybody may see. Both are summaries of pages the reader can
// already open, with a link to them; nothing here changes anything.
func (d *dashboard) overview(r *http.Request, remote bool, entries map[string]mission.Entry) string {
	out := ""
	v := visitOf(r)
	// The operator's own Fleet has it only with a configured address, as the
	// Users & access tab does: without one nothing about accounts is shown.
	if v != nil && v.admin() || v == nil && !remote && d.info.Writable && d.door.store != nil && d.exposed() {
		if state, err := d.door.store.State(); err == nil {
			out += accessSummary(state, entries)
		}
	}
	if d.historyLinks(r, remote) {
		if allow, ok := d.historyAccess(r); ok {
			out += d.recentRuns(r.Context(), allow)
		}
	}
	return out
}

// recentRuns is the newest finished runs, from the same index and with the same
// allowance as the Run history page. A slow first read of the records shows the
// link alone rather than holding the Fleet up.
func (d *dashboard) recentRuns(ctx context.Context, allow func(string) bool) string {
	esc := html.EscapeString
	d.past.once.Do(func() { d.past.index.Store, d.past.index.Projects = d.runs, d.historyProjects })
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	var rows strings.Builder
	list, err := d.past.index.List(ctx, history.Query{Allow: allow, Page: 1})
	switch {
	case err != nil:
		rows.WriteString(`<p class="mc-sub">The runs are still being read. They are on the Run history page.</p>`)
	case len(list.Rows) == 0:
		rows.WriteString(`<p class="mc-sub">No run has finished yet.</p>`)
	default:
		rows.WriteString(`<ul class="mc-runs">`)
		for _, row := range list.Rows[:min(overviewRuns, len(list.Rows))] {
			title := ""
			if row.Issue > 0 {
				title = `<span class="mc-runs-n">#` + strconv.Itoa(row.Issue) + `</span> `
			}
			if row.Title != "" { // a title is shown only when the run's issue has one on record
				title += `<b>` + esc(row.Title) + `</b>`
			}
			pr := "Unknown"
			switch {
			case row.PR > 0 && row.PRURL != "":
				pr = `<a href="` + esc(row.PRURL) + `" target="_blank" rel="noopener noreferrer">#` + strconv.Itoa(row.PR) + `</a>`
			case row.PR > 0:
				pr = "#" + strconv.Itoa(row.PR)
			case row.Known:
				pr = "None"
			}
			took := "Unknown"
			if row.Seconds != nil {
				took = duration(*row.Seconds)
			}
			when := ""
			if t, err := time.Parse(time.RFC3339, row.Ended); err == nil {
				when = t.UTC().Format("2 Jan, 15:04") + " UTC"
			}
			fmt.Fprintf(&rows, `<li data-result="%s"><span class="mc-runs-tag r-%s">%s</span><p class="mc-runs-what">%s<small>%s</small></p><span class="mc-runs-where">%s</span><span class="mc-runs-pr">%s</span><span class="mc-runs-when">%s</span><span class="mc-runs-took">%s</span></li>`,
				esc(string(row.Result)), esc(string(row.Result)), esc(row.Label), title, esc(row.Reason), esc(row.Project), pr, esc(when), esc(took))
		}
		rows.WriteString(`</ul>`)
	}
	return `<section class="mc-part mc-panel mc-recent" data-part="finished" id="part-finished"><div class="mc-head"><h2>Run history <span class="mc-note">Newest first</span></h2><a href="/history">All runs ›</a></div>` +
		rows.String() + `</section>`
}

// accessSummary tells an admin, without a control, who can sign in and what
// anybody may see. Users & access is where either changes.
func accessSummary(state *access.State, entries map[string]mission.Entry) string {
	esc := html.EscapeString
	// Counts only: the Fleet and its saved copies never name who has an account
	// (TestSignInStateIsInNoPageOrSavedCopy). The names are on Users & access.
	admins, viewers, disabled, ready := 0, 0, 0, 0
	for i := range state.Users {
		u := &state.Users[i]
		switch {
		case u.Disabled:
			disabled++
			continue
		case u.Role == access.Admin:
			admins++
		default:
			viewers++
		}
		if _, class := signInWays(u, state); class == "on" {
			ready++
		}
	}
	active := admins + viewers
	people := fmt.Sprintf(`<ul class="mc-seen-list mc-counts"><li><span>People who can sign in</span><b>%d</b></li><li><span>Admins</span><b>%d</b></li><li><span>Viewers</span><b>%d</b></li><li><span>With a passkey or code app</span><b class="mc-way %s">%d of %d</b></li>%s</ul>`,
		active, admins, viewers, map[bool]string{true: "on", false: "warn"}[ready == active], ready, active,
		map[bool]string{true: fmt.Sprintf(`<li><span>Disabled</span><b>%d</b></li>`, disabled)}[disabled > 0])
	var seen strings.Builder
	slugs := make([]string, 0, len(entries))
	for slug := range entries {
		slugs = append(slugs, slug)
	}
	slices.Sort(slugs)
	for _, slug := range slugs {
		level, on := "Private", false
		for _, a := range state.Config.Public.Projects {
			if a.Slug == slug && a.Root == entries[slug].Root {
				level, on = "Public summary", true
				if a.Stages {
					level = "Public with stages"
				}
			}
		}
		fmt.Fprintf(&seen, `<li><span class="mc-sdot%s" aria-hidden="true"></span><span>%s</span><b>%s</b></li>`, map[bool]string{true: " on"}[on], esc(slug), level)
	}
	note := "Public shows name, progress and merges. New projects start private."
	if !state.Config.Public.Enabled {
		note = "Public pages are off, so nobody sees these without signing in."
	}
	return `<section class="mc-part mc-panel half mc-people" data-part="people-summary"><div class="mc-head"><h2>Users &amp; access</h2><a href="/access">Manage ›</a></div>` +
		people +
		`<p class="mc-sub">No self sign-up. Only admins add people.</p></section>` +
		`<section class="mc-part mc-panel half mc-seen" data-part="visibility-summary"><div class="mc-head"><h2>Project visibility</h2><a href="/access">Change ›</a></div><p class="mc-sub">Who can see it without signing in</p><ul class="mc-seen-list">` + seen.String() + `</ul><p class="mc-sub">` + note + `</p></section>`
}

// duration is a run's length the way the history page says it.
func duration(seconds int64) string {
	switch {
	case seconds < 60:
		return strconv.FormatInt(seconds, 10) + " sec"
	case seconds < 3600:
		return strconv.FormatInt(seconds/60, 10) + " min"
	}
	return fmt.Sprintf("%d hr %d min", seconds/3600, seconds%3600/60)
}
