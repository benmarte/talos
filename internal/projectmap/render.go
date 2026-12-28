package projectmap

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/webui"
)

// The stable map is a single script-free file. The served document uses
// the same sections, with named replacement points even for empty sections.
type mapView struct {
	bytes.Buffer
	*page
	project        *Project
	live, writable bool
}

var isoText = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`)
var mapLocalPath = regexp.MustCompile(`(^|[\s(=:])(?:~/|/(?:Users|home|private|var|tmp|opt|etc|Volumes|root|mnt|srv|usr)/)[^\s<>"]*`)
var mapStop = regexp.MustCompile(`^stop (?:action=wait )?reason=([a-z][a-z0-9-]*)(?: |$)`)

// plainTimes shows an ISO time left in a record's own words as the page does.
func plainTimes(text string) string {
	return isoText.ReplaceAllStringFunc(text, func(s string) string {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return display(t)
		}
		return s
	})
}

func esc(s string) string {
	out := html.EscapeString(s)
	if strings.ContainsAny(s, `"'`) {
		out = strings.ReplaceAll(strings.ReplaceAll(out, "&#39;", "&#x27;"), "&#34;", "&quot;")
	}
	return out
}

func (p *Project) render(ctx context.Context, pg *page, env []string, writable bool, stamp string, shared []mission.SharedLane) ([]byte, error) {
	v := mapView{page: pg, project: p, live: stamp != "", writable: writable && !pg.Remote}
	entry := pg.Projects[p.slug]
	entry.Root, entry.Config, entry.File = pg.Root, pg.Config, pg.File
	deck := mission.Build(ctx, mission.Options{Home: p.home, Only: p.slug, Root: p.root, State: p.StateDir(), Log: pg.Log, DisableLog: pg.Log == "", Env: env, Now: p.now, Remote: pg.Remote, Writable: v.writable, Live: v.live, History: v.live && pg.History, Shared: shared, Entries: map[string]mission.Entry{p.slug: entry}})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.Grow(len(webui.MapCSS) + len(webui.MissionCSS) + 16384)
	v.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`)
	if v.live {
		v.WriteString(`<noscript><meta http-equiv="refresh" content="30"></noscript>`)
	} else {
		v.WriteString(`<meta http-equiv="refresh" content="30"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">`)
	}
	v.WriteString(`<title>Talos map: ` + esc(pg.Slug) + `</title><style>`)
	v.WriteString(webui.MapCSS)
	v.WriteString(webui.MissionCSS)
	if v.live {
		v.WriteString(webui.LiveCSS)
		v.WriteString(`</style><link rel="icon" type="image/svg+xml" href="/favicon.svg"><script src="/live.js" defer></script><script src="/menus.js" defer></script></head><body data-stamp="` + esc(stamp) + `">`)
	} else {
		v.WriteString(`</style></head><body>`)
	}
	v.WriteString(`<div class="wrap">`)
	start := v.Len()
	v.header(pg.Projects, deck.LanesChip())
	v.WriteString(deck.Dashboard())
	v.below()
	body := v.Bytes()[start:]
	if isoText.Match(body) || v.Remote {
		text := plainTimes(string(body))
		if v.Remote {
			for _, path := range []string{pg.Log, pg.Config, p.StateDir(), p.root, p.home, variable(env, "HOME")} {
				if len(path) > 1 && path[0] == '/' {
					text = strings.ReplaceAll(text, esc(path), "[withheld]")
				}
			}
			text = mapLocalPath.ReplaceAllString(text, `${1}[withheld]`)
		}
		v.Truncate(start)
		v.WriteString(text)
	}
	v.WriteString("</div></body></html>\n")
	return v.Bytes(), ctx.Err()
}

func (v *mapView) since(text string, at time.Time, form string) string {
	if !v.live || at.IsZero() {
		return esc(text)
	}
	return `<talos-since data-since="` + strconv.FormatInt(at.Unix(), 10) + `" data-form="` + form + `">` + esc(text) + `</talos-since>`
}

// editor is true where the settings pages answer: on the page of a writable
// local dashboard. The saved page has the links too, as v0.29.0 writes them.
func (v *mapView) editor() bool { return !v.live || v.writable }

func (v *mapView) header(entries map[string]mission.Entry, lanes string) {
	v.WriteString(`<header><div class="mc-contents" data-part="header">`)
	v.WriteString(webui.Mark(webui.Brand, "brand"))
	v.WriteString(webui.Mark(v.switcher(entries), "switcher"))
	v.WriteString(`<h1>` + esc(v.Slug) + `</h1>`)
	pill := v.runPill()
	if v.live {
		pill = webui.Mark(pill, "run-pill")
	}
	v.WriteString(pill)
	tabs := []webui.Tab{{Label: "Dashboard", Href: "/map/" + v.File, Active: true}}
	if v.live && v.History {
		tabs = append(tabs, webui.Tab{Label: "Run history", Href: mission.HistoryLink(v.Slug)})
	}
	if v.editor() {
		tabs = append(tabs, webui.Tab{Label: "Settings", Href: "/project/" + v.Slug})
	}
	v.WriteString(webui.Mark(webui.Tabs(tabs...), "tabs"))
	if v.editor() {
		v.WriteString(webui.Mark(v.profileMenu(), "profile"))
	}
	v.WriteString(`<span data-piece="meta"><span class="meta">updated ` + esc(v.When) + ` (just now)`)
	if !v.live {
		v.WriteString(` · reloads every 30 s`)
	}
	v.WriteString(`</span></span>`)
	v.WriteString(lanes)
	v.WriteString(webui.Mark(webui.ThemeLinks, "theme"))
	v.WriteString(`</div></header>`)
}

func (v *mapView) runPill() string {
	began := stamp(v.run.Started)
	if v.Run.Going {
		text := "Run going"
		if v.Run.Lanes >= 2 {
			text += fmt.Sprintf(" · %d lanes", v.Run.Lanes)
		}
		if !began.IsZero() {
			text += " · started " + v.since(duration(v.project.now.Sub(began)), began, "words") + " ago"
		}
		return `<span class="pill live"><span class="dot"></span>` + text + `</span>`
	}
	status, why := "Idle", "no run recorded"
	if v.run.End != "" {
		end := clip(v.run.End, 300)
		stale := !began.IsZero() && !v.runEnd.Before(began) && v.StateRead != nil && stamp(*v.StateRead).After(v.runEnd)
		if m := mapStop.FindStringSubmatch(v.run.End); m != nil {
			// Failure details can contain a provider response or local filename.
			switch m[1] {
			case "state-unavailable", "config-unreadable", "config-invalid", "scratch-unavailable", "scripts-missing", "python-missing", "control-unavailable", "identity-unavailable":
				if !v.run.Active && !stale {
					status = "Failed"
					end = "stop reason=" + m[1]
				}
			}
			if v.Remote {
				end = "stop reason=" + m[1]
			}
		}
		why = `last run ended: <code>` + esc(end) + `</code>`
	} else if v.run.Active {
		why = "last run ended (no end line: it stopped without one)"
	}
	return `<span class="pill idle"><span class="dot"></span>` + status + ` · ` + why + `</span>`
}

func (v *mapView) switcher(entries map[string]mission.Entry) string {
	var out strings.Builder
	slug := esc(v.Slug)
	out.WriteString(`<details class="dd"><summary class="dd-btn"><span class="nm">` + slug + `</span><span class="caret"></span></summary><div class="ddp"><div class="hint">Switch project</div><a class="item" href="/" title="All projects"><span class="nm" style="font-family:var(--sans)">All projects</span><span class="meta">Fleet view →</span></a><div class="sep"></div>`)
	if entries[v.Slug].File == "" {
		out.WriteString(`<a class="item cur" href="#" title="` + slug + `"><span class="nm">` + slug + `</span><span class="meta">this page</span></a>`)
	}
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		e := entries[key]
		if !pagePattern.MatchString(e.File) {
			continue
		}
		var saved struct {
			Line  string
			Needs []json.RawMessage
		}
		_ = json.Unmarshal(e.Raw, &saved)
		state, class := "", ""
		if len(saved.Needs) > 0 {
			state = strconv.Itoa(len(saved.Needs)) + " need you"
		}
		if key == v.Slug {
			class = " cur"
		}
		href := e.File
		if v.live {
			href = "/map/" + href
		}
		k := esc(key)
		out.WriteString(`<a class="item` + class + `" href="` + esc(href) + `" title="` + k + `"><span class="nm">` + k + `</span><span class="meta">` + state + ` ` + esc(saved.Line) + `</span></a>`)
	}
	if v.editor() {
		out.WriteString(`<div class="sep"></div><div class="foot"><a href="/global">Global</a></div>`)
	}
	out.WriteString(`</div></details>`)
	return out.String()
}

func (v *mapView) profileMenu() string {
	var out strings.Builder
	class, aria, disabled := "", "", ""
	if v.Run.Going {
		class, aria, disabled = " disabled", ` aria-disabled="true"`, " disabled"
	}
	out.WriteString(`<details class="dd profile-dd` + class + `"><summary class="dd-btn"` + aria + `>Profile: ` + esc(cmp.Or(v.Profile, "none")) + `<span class="caret"></span></summary><div class="ddp">`)
	if v.Run.Going {
		out.WriteString(`<div class="hint">A run is in flight; switch when it ends</div>`)
	}
	var names []string
	if v.project.cfg != nil {
		names = v.project.cfg.Profile().Names
	}
	for _, name := range names {
		active := name == v.Profile
		n := esc(name)
		out.WriteString(`<form method="post" action="/profile"><input type="hidden" name="project" value="` + esc(v.Slug) + `"><input type="hidden" name="profile" value="` + n + `"><button type="submit" class="item" data-switch-profile="` + n + `" aria-current="` + strconv.FormatBool(active) + `"` + disabled + `>`)
		out.WriteString(`<span class="nm">` + n + `</span>`)
		if active {
			out.WriteString(` <span class="meta">in use</span>`)
		}
		out.WriteString(`</button></form>`)
	}
	out.WriteString(`</div></details>`)
	return out.String()
}
