package dashboard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/mission"
)

// Keep the saved snapshot separate from the deck's live event totals.
type legacyCard struct {
	slug              string
	Updated, Provider string
	Read              string `json:"state_read"`
	Run               struct {
		Going        bool
		Lanes, Issue int64
		Role         string
	}
	Tiles struct {
		Merged int64 `json:"merged_7d"`
		Flight int64 `json:"in_flight"`
		Needs  int64
		Tokens json.RawMessage `json:"tokens_7d"`
	}
	Needs  []legacyNeed
	tokens string
}

type legacyNeed struct {
	slug              string
	Issue             int64
	Since, Title, URL string
}

func legacyDate(value string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

func legacyPlural(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func legacyLanes(n int64) string { return fmt.Sprintf("%d lane%s", n, legacyPlural(n)) }

func legacyShort(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	unit, suffix := 1000, "K"
	if n >= 1e9 {
		unit, suffix = 1e9, "B"
	} else if n >= 1e6 {
		unit, suffix = 1e6, "M"
	}
	v := float64(n) / float64(unit)
	if v < 10 {
		return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + suffix
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + suffix
}

func (c *legacyCard) state(now time.Time, remote bool) (state, label, tone, doing string) {
	if r := c.Run; r.Going {
		doing = "Run going"
		if remote {
			switch r.Role {
			case "validator", "planner", "pm", "threat", "designer", "developer", "reviewer", "security", "adversarial", "qa", "docs", "merge":
			default:
				r.Role = ""
			}
		}
		if r.Role != "" && r.Issue > 0 {
			doing = fmt.Sprintf("%s on #%d", r.Role, r.Issue)
		}
		if r.Lanes > 0 {
			doing += " · " + legacyLanes(r.Lanes)
		}
		return "running", "Running", "green", doing
	}
	if read := legacyDate(c.Read); !read.IsZero() && now.Sub(read) > 7*24*time.Hour {
		return "stale", "Stale", "amber", "No state read since " + read.Format("2 Jan")
	}
	doing = "Never mapped"
	if last := legacyDate(c.Updated); !last.IsZero() {
		doing = "Last run " + last.Format("2 Jan")
	}
	return "idle", "Idle", "grey", doing
}

func (d *dashboard) legacyProfile(slug string, e mission.Entry) string {
	path := e.Config
	if d.projects.store != nil {
		path = cmp.Or(d.projects.store.LinkedFile(slug), path)
	}
	if path == "" {
		path = filepath.Join(e.Root, "talos.pipeline.json")
	}
	if !filepath.IsAbs(path) {
		return ""
	}
	data, err := trustedRemoteFile(path, 4<<20)
	if err != nil {
		return ""
	}
	var layer struct{ Agents struct{ Profile string } }
	if json.Unmarshal(data, &layer) != nil {
		return ""
	}
	return strings.TrimSpace(layer.Agents.Profile)
}

func legacyQuote(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(url.QueryEscape(s), "+", "%20"), "%7E", "~")
}

func legacyPresent(root string) bool {
	if !filepath.IsAbs(root) {
		return false
	}
	_, err := os.Stat(filepath.Join(root, ".git"))
	return err == nil
}

var legacyEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;")

func legacyAmber(needs int64) string {
	if needs > 0 {
		return " amber"
	}
	return ""
}

func legacyAdd(writable bool) string {
	if writable {
		return ", or add one below"
	}
	return ""
}

func (d *dashboard) legacyProject(b *strings.Builder, c *legacyCard, e mission.Entry, now time.Time, remote, writable bool) {
	esc := legacyEscape.Replace
	slug := esc(c.slug)
	i := strings.LastIndexByte(c.slug, '/')
	owner, name := esc(c.slug[:max(0, i)]), esc(cmp.Or(c.slug[i+1:], c.slug))
	missing := " missing"
	var pills, links, menu string
	if p := c.Provider; p != "" && (!remote || p == "github" || p == "gitlab" || p == "azure" || p == "ado") {
		pills = `<span class="pill soft provider">` + esc(p) + `</span>`
	}
	if legacyPresent(e.Root) {
		missing = ""
		if mapFile(e.File) {
			href := `/map/` + legacyQuote(e.File)
			name = `<a href="` + href + `">` + name + `</a>`
			links = `<a class="btn mini" href="` + href + `">Dashboard</a>`
		}
		if !remote {
			if writable {
				if links != "" {
					links += " "
				}
				links += `<a class="btn mini" href="/project/` + strings.ReplaceAll(legacyQuote(c.slug), "%2F", "/") + `">Settings</a>`
			}
			if profile := d.legacyProfile(c.slug, e); profile != "" {
				pills += `<span class="pill soft profile" title="agents.profile in the project file">` + esc(profile) + `</span>`
			}
		}
	} else {
		pills += `<span class="badge">folder missing</span>`
	}
	if writable && !remote {
		menu = `<details class="menu"><summary title="more">⋯</summary><small>Removes this project from Talos's list only: no file and no config is deleted.</small><button type="button" data-forget="` + slug + `">Remove from list</button></details>`
	}
	state, label, tone, doing := c.state(now, remote)
	fmt.Fprintf(b, `<div class="card fcard%s" data-project="%s" data-state="%s"><div class="fhead"><div><small class="owner">%s</small><h3 class="name">%s</h3></div><span class="pill state %s"><i></i>%s</span></div><p class="now">%s</p>`, missing, slug, state, owner, name, tone, label, esc(doing))
	t := c.Tiles
	tokens, amber := c.tokens, ""
	if t.Needs > 0 {
		amber = ` class="amber"`
	}
	fmt.Fprintf(b, `<div class="nums"><div data-num="merged"><span>Merged 7d</span><b class="v">%d</b></div><div data-num="flight"><span>In flight</span><b class="v">%d</b></div><div data-num="needs"%s><span>Needs you</span><b class="v">%d</b></div><div data-num="tokens"><span>Tokens 7d</span><b class="v">%s</b></div></div>`, max(0, t.Merged), max(0, t.Flight), amber, max(0, t.Needs), tokens)
	fmt.Fprintf(b, `<p class="pills">%s</p><div class="foot"><span class="links">%s</span>%s</div></div>`, pills, links, menu)
}

func legacyNeeds(b *strings.Builder, rows []legacyNeed, total int64, remote bool) {
	slices.SortStableFunc(rows, func(a, b legacyNeed) int {
		if (a.Since == "") != (b.Since == "") {
			return cmp.Compare(b.Since, a.Since)
		}
		return cmp.Or(strings.Compare(a.Since, b.Since), strings.Compare(a.slug, b.slug))
	})
	b.WriteString(`<aside class="needs-col"><h2>Needs you</h2><ul id="needs-list">`)
	if len(rows) == 0 {
		b.WriteString(`<li>Nothing is blocked.</li>`)
	}
	for _, row := range rows {
		date := ""
		if since := legacyDate(row.Since); !since.IsZero() {
			date = since.Format("2 Jan")
		}
		// Issue prose and arbitrary URLs can contain paths or credentials.
		if remote {
			row.Title, row.URL = "", ""
		}
		b.WriteString("<li>")
		u, ok := strings.CutPrefix(row.URL, "https://")
		if !ok {
			u, ok = strings.CutPrefix(row.URL, "http://")
		}
		link := ok && u != "" && strings.IndexFunc(u, func(r rune) bool { return r < 32 || unicode.IsSpace(r) }) < 0
		if link {
			fmt.Fprintf(b, `<a href="%s" target="_blank" rel="noopener noreferrer">`, legacyEscape.Replace(row.URL))
		}
		fmt.Fprintf(b, `<span class="head">%s · #%d</span><span class="date">%s</span><span class="title">%s</span>`, legacyEscape.Replace(row.slug), row.Issue, date, legacyEscape.Replace(row.Title))
		if link {
			b.WriteString("</a>")
		}
		b.WriteString("</li>")
	}
	fmt.Fprintf(b, `</ul><p id="needs-all">All %d blocked issue%s</p></aside>`, total, legacyPlural(total))
}

func (d *dashboard) legacyFleet(entries map[string]mission.Entry, now time.Time, remote, writable bool) string {
	cards := make([]legacyCard, 0, len(entries))
	var rows []legacyNeed
	var running, lanes, needs, merged, tokens int64
	for slug, e := range entries {
		if remote && !projectName(slug) {
			continue
		}
		var c legacyCard
		// A mistyped optional field should not discard its siblings.
		_ = json.Unmarshal(e.Raw, &c)
		c.slug = slug
		c.tokens = "–"
		if n, err := strconv.ParseInt(string(c.Tiles.Tokens), 10, 64); err == nil && n >= 0 {
			c.tokens = legacyShort(n)
			tokens += n
		}
		if c.Run.Going {
			running++
			lanes += max(0, c.Run.Lanes)
		}
		needs += max(0, c.Tiles.Needs)
		merged += max(0, c.Tiles.Merged)
		for _, row := range c.Needs {
			if row.Issue > 0 {
				row.slug = slug
				rows = append(rows, row)
			}
		}
		c.Needs = nil
		cards = append(cards, c)
	}
	slices.SortFunc(cards, func(a, b legacyCard) int {
		return cmp.Or(strings.Compare(b.Updated, a.Updated), strings.Compare(a.slug, b.slug))
	})
	var b strings.Builder
	fmt.Fprintf(&b, `<details class="mc-legacy" data-piece="legacy"><summary>Earlier fleet layout</summary><div class="layout"><div><h2>Fleet</h2><p class="meta">%d project%s registered, newest first.</p>`, len(cards), legacyPlural(int64(len(cards))))
	fmt.Fprintf(&b, `<div class="tiles"><div class="tile" data-tile="running"><span>Running now</span><b>%d</b><small>%s</small></div><div class="tile%s" data-tile="needs"><span>Needs you</span><b>%d</b><small>blocked issues</small></div>`, running, legacyLanes(lanes), legacyAmber(needs), needs)
	fmt.Fprintf(&b, `<div class="tile" data-tile="merged"><span>Merged, last 7 days</span><b>%d</b></div><div class="tile" data-tile="tokens"><span>Tokens, last 7 days</span><b>%s</b></div></div><div class="fleet-wrap"><div><div class="fleet">`, merged, legacyShort(tokens))
	for i := range cards {
		d.legacyProject(&b, &cards[i], entries[cards[i].slug], now, remote, writable)
	}
	b.WriteString(`</div>`)
	if len(cards) == 0 {
		b.WriteString(`<p>No project is registered yet. Run <code>talos map</code> in a checkout` + legacyAdd(writable && !remote) + `.</p>`)
	}
	b.WriteString(`</div>`)
	legacyNeeds(&b, rows, needs, remote)
	b.WriteString(`</div></div></div></details>`)
	return b.String()
}
