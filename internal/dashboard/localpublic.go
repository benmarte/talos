package dashboard

import (
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/webui"
)

// localPublic answers a browser on this machine that typed the bare address
// without the key: the Fleet that the owner made public and nothing else, or an
// empty page when nothing is, with the way in for the operator (talos ui) and for
// an account (the dashboard's own address). It never opens anything private: the
// key, the cookie and every other address stay as they were, and a request that
// is not exactly GET or HEAD / from a page gets the refusal it always got.
func (d *dashboard) localPublic(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.URL.Path != "/" || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		!strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	site := ""
	var fleet *mission.PublicFleet
	if state, err := d.door.store.State(); err == nil {
		site = signInSite(state.Config.URL)
		fleet = d.publicPart(r.Context(), state, "/")
	}
	ways := `<section class="px-ask"><div><h2>Operate Talos</h2><p>On the computer where Talos runs, open a terminal and run <code>talos ui</code>. It opens the full dashboard with a private link; keep that link to yourself.</p></div></section>`
	if site != "" {
		ways += `<section class="px-ask"><div><h2>Have an account?</h2><p>Sign in at the dashboard's own address to see the projects you were given access to.</p></div><a class="btn" rel="noopener noreferrer" href="` +
			html.EscapeString(site+"/signin") + `">Sign in</a></section>`
	}
	body := `<main class="px-empty"><h1>Nothing is public here</h1><p>The owner has not made any project's status public.</p>` + ways + `</main>`
	stamp := ""
	if fleet != nil {
		// The cached projection is shared: change a copy. A project's own page
		// lives at the dashboard's address, not at this one.
		shown := *fleet
		shown.Projects = slices.Clone(fleet.Projects)
		for i := range shown.Projects {
			if site != "" {
				shown.Projects[i].Address = site + shown.Projects[i].Address
			} else {
				shown.Projects[i].Address = "/"
			}
		}
		body = shown.HTML(false, ways)
		stamp = publicStamp(fleet)
	}
	page := `<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Public status · Talos</title><style>` +
		assets["/style.css"].body + `</style></head><body data-stamp="` + stamp + `"><header class="top" data-part="header">` + webui.Mark(webui.Brand, "brand") +
		webui.Mark(webui.Tabs(webui.Tab{Label: "Public status", Href: "/", Active: true}), "tabs") + `</header>` + body + `</body></html>`
	d.document(w, r, page, true, "")
	return true
}

// signInSite is the configured origin of the dashboard, if it is a plain http
// or https origin; anything else gets no link.
func signInSite(raw string) string {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\"'<>` \t\r\n") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
