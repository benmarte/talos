// Package webui holds the shared v0.29.0 document pieces and browser assets.
// The binary does not need a checkout, Python interpreter or asset server.
package webui

import (
	_ "embed"
	"html"
	"strings"
)

//go:embed brand.html
var Brand string

//go:embed gear.svg
var Gear string

//go:embed favicon.svg
var Favicon string

//go:embed themes.html
var ThemeLinks string

//go:embed toggle.html
var ThemeToggle string

//go:embed map.css
var MapCSS string

//go:embed live.css
var LiveCSS string

//go:embed mission.css
var missionCSS string

//go:embed lanes.css
var lanesCSS string

//go:embed below.css
var belowCSS string

// MissionCSS is v0.29.0's sheet, unchanged, with native's Lanes panel after it and
// what keeps the tables of the earlier layout inside a phone's width.
var MissionCSS = missionCSS + strings.TrimSuffix(lanesCSS, "\n") + strings.TrimSuffix(belowCSS, "\n")

//go:embed served.css
var ServedCSS string

//go:embed settings.css
var SettingsCSS string

//go:embed app.js
var AppJS string

//go:embed ui.js
var SharedJS string

//go:embed menus.js
var MenuJS string

//go:embed live.js
var LiveJS string

// The pages that v0.29.0 does not have: sign-in, the own account and Access.
//
//go:embed access.css
var AccessCSS string

//go:embed access.js
var AccessJS string

//go:embed people.js
var PeopleJS string

// SessionJS takes a page away when the sign-in that it was made for is over.
//
//go:embed session.js
var SessionJS string

//go:embed history.js
var HistoryJS string

//go:embed history.css
var HistoryCSS string

//go:embed history.html
var HistoryBody string

// LiveReadOnlyJS is LiveJS for a page that offers no lane controls: without the
// handler of the stop buttons, its request and its token. The page itself never
// has the buttons, so this is one thing less to reason about, not the guard.
var LiveReadOnlyJS = func() string {
	before, rest, _ := strings.Cut(LiveJS, "  document.addEventListener(\"click\", async (event) => {\n    const button = event.target.closest(\"button[data-stop]\");\n")
	_, after, ok := strings.Cut(rest, "\n  });\n")
	if !ok {
		panic("webui: live.js has no stop handler to leave out")
	}
	return before + after
}()

// Mark identifies a replaceable piece without inserting a wrapper between
// adjacent controls. Only callers that construct the markup supply this text.
func Mark(markup, name string) string {
	i := strings.IndexByte(markup, '>')
	if i < 0 {
		return markup
	}
	return markup[:i] + ` data-piece="` + html.EscapeString(name) + `"` + markup[i:]
}

type Tab struct {
	Label, Href string
	Active      bool
}

func Tabs(items ...Tab) string {
	var out strings.Builder
	out.WriteString(`<nav class="tabs" aria-label="Pages">`)
	for _, item := range items {
		key, _, _ := strings.Cut(strings.ToLower(item.Label), " ")
		tag := "span"
		if strings.HasPrefix(item.Href, "/") && !strings.HasPrefix(item.Href, "//") {
			tag = "a"
		}
		out.WriteString(`<` + tag + ` class="tab" data-tab="` + html.EscapeString(key) + `"`)
		if tag == "a" {
			out.WriteString(` href="` + html.EscapeString(item.Href) + `"`)
		}
		if item.Active {
			out.WriteString(` aria-current="page"`)
		}
		out.WriteByte('>')
		if key == "global" || key == "settings" {
			out.WriteString(Gear)
		}
		out.WriteString(html.EscapeString(item.Label) + `</` + tag + `>`)
	}
	out.WriteString(`</nav>`)
	return out.String()
}
