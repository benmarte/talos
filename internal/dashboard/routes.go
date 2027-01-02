package dashboard

import (
	"net/http"
	"net/url"
	"strings"
)

// audience is who may use an address of the dashboard's one listener, beyond the
// local operator. The zero value is nobody, so an address that somebody adds
// without a word here opens for nobody (and routes_test.go fails).
type audience uint8

const (
	nobody   audience = iota
	everyone          // the sign-in pages and what draws a page
	visitors          // everybody, but only while the owner has made something public
	viewers           // any account
	admins            // accounts with the role admin
	operator          // only a browser on this machine with the local key
)

type route struct {
	path  string // exact, or everything below it when it ends in "/*"
	post  bool   // POST and nothing else; otherwise GET
	who   audience
	form  bool // a form of a page, not a JSON request
	quiet bool // the page asks by itself: it does not keep somebody signed in
	away  bool // not an address of the local dashboard
	local bool // an address of the local dashboard
	query func(path string, q url.Values) bool
}

func oneOf(names ...string) func(string, url.Values) bool {
	return func(_ string, q url.Values) bool {
		for name, values := range q {
			known := false
			for _, one := range names {
				known = known || one == name
			}
			if !known || len(values) != 1 {
				return false
			}
		}
		return true
	}
}

// routes is every address of the listener. ServeHTTP and serveAway both refuse
// what is not in it.
var routes = []route{
	{path: "/style.css", who: everyone, quiet: true, local: true},
	{path: "/access.css", who: everyone, quiet: true, local: true},
	{path: "/favicon.svg", who: everyone, quiet: true, local: true},
	{path: "/ui.js", who: everyone, quiet: true, local: true},
	{path: "/menus.js", who: everyone, quiet: true, local: true},
	{path: "/live.js", who: everyone, quiet: true, local: true},
	{path: "/access.js", who: everyone, quiet: true, local: true},
	{path: "/session.js", who: everyone, quiet: true, away: true},
	{path: "/alive", who: everyone, quiet: true, local: true},

	{path: "/signin", who: everyone, quiet: true, away: true, query: oneOf("next")},
	{path: "/enroll", who: everyone, quiet: true, away: true},
	{path: "/signin/password", post: true, who: everyone, away: true},
	{path: "/signin/code", post: true, who: everyone, away: true},
	{path: "/signin/passkey/ask", post: true, who: everyone, away: true},
	{path: "/signin/passkey", post: true, who: everyone, away: true},
	{path: "/signin/enroll", post: true, who: everyone, away: true},

	{path: "/", who: visitors, local: true},
	{path: "/changed", who: visitors, quiet: true, local: true, query: oneOf("page")},
	{path: "/p/*", who: visitors, away: true},

	{path: "/map/*", who: viewers, local: true},
	{path: "/maps/*", who: viewers, local: true},
	{path: "/api/maps", who: viewers, quiet: true, away: true},
	{path: "/api/fleet", who: viewers, quiet: true, local: true},
	{path: "/api/events", who: viewers, quiet: true, local: true},
	{path: "/api/events/*", who: viewers, quiet: true, local: true},
	{path: "/history", who: viewers, local: true, query: anyQuery}, // historyQuery knows them
	{path: "/history.js", who: viewers, quiet: true, local: true},
	{path: "/history.css", who: viewers, quiet: true, local: true},
	{path: "/api/history", who: viewers, quiet: true, local: true, query: anyQuery},
	{path: "/api/history/run", who: viewers, quiet: true, local: true, query: anyQuery},
	{path: "/api/history/log", who: viewers, quiet: true, local: true, query: anyQuery},
	{path: "/session", who: viewers, quiet: true, away: true},
	{path: "/account", who: viewers, away: true},
	{path: "/signout", post: true, who: viewers, form: true, away: true},
	{path: "/account/confirm", post: true, who: viewers, away: true},
	{path: "/account/confirm/passkey", post: true, who: viewers, away: true},
	{path: "/account/password", post: true, who: viewers, away: true},
	{path: "/account/totp/new", post: true, who: viewers, away: true},
	{path: "/account/totp/on", post: true, who: viewers, away: true},
	{path: "/account/totp/off", post: true, who: viewers, away: true},
	{path: "/account/passkey/new", post: true, who: viewers, away: true},
	{path: "/account/passkey/add", post: true, who: viewers, away: true},
	{path: "/account/passkey/drop", post: true, who: viewers, away: true},
	{path: "/account/signout-others", post: true, who: viewers, away: true},

	{path: "/app.js", who: admins, quiet: true, local: true},
	{path: "/people.js", who: admins, quiet: true, local: true},
	{path: "/access", who: admins, local: true},
	{path: "/access/preview", who: admins, local: true},
	{path: "/access/preview/*", who: admins, local: true},
	{path: "/access/user/add", post: true, who: admins, local: true},
	{path: "/access/user/code", post: true, who: admins, local: true},
	{path: "/access/user/role", post: true, who: admins, local: true},
	{path: "/access/user/projects", post: true, who: admins, local: true},
	{path: "/access/user/email", post: true, who: admins, local: true},
	{path: "/access/user/disable", post: true, who: admins, local: true},
	{path: "/access/user/signout", post: true, who: admins, local: true},
	{path: "/access/user/remove", post: true, who: admins, local: true},
	{path: "/access/public", post: true, who: admins, local: true},
	{path: "/access/project", post: true, who: admins, local: true},
	{path: "/global", who: admins, local: true},
	{path: "/project/*", who: admins, local: true},
	{path: "/agent/*", who: admins, local: true, query: anyQuery},
	{path: "/json", who: admins, local: true, query: anyQuery},
	{path: "/picker", who: admins, quiet: true, local: true, query: anyQuery},
	{path: "/json/check", post: true, who: admins, local: true},
	{path: "/json/move", post: true, who: admins, local: true},
	{path: "/save", post: true, who: admins, local: true},
	{path: "/link", post: true, who: admins, local: true},
	{path: "/profile", post: true, who: admins, form: true, local: true},
	{path: "/add", post: true, who: admins, local: true},
	{path: "/forget", post: true, who: admins, local: true},
	{path: "/stop-lane", post: true, who: admins, local: true},
	{path: "/release/dismiss", post: true, who: admins, local: true},
	{path: "/shutdown", post: true, who: admins, form: true, local: true},
	{path: "/api/session", who: admins, quiet: true, local: true},
	{path: "/api/runs", who: admins, quiet: true, local: true},
	{path: "/api/projects", who: admins, quiet: true, local: true},
	{path: "/api/projects/add", post: true, who: admins, local: true},
	{path: "/api/projects/forget", post: true, who: admins, local: true},

	// The settings as JSON, and the folder chooser that opens on this screen.
	{path: "/api/settings/*", who: operator, local: true},
	{path: "/choose-folder", post: true, who: operator, local: true},
	{path: "/api/projects/choose", post: true, who: operator, local: true},
	{path: "/local", post: true, who: operator, local: true},
}

func anyQuery(string, url.Values) bool { return true }

func findRoute(path string) *route {
	var found *route
	for i := range routes {
		if routes[i].path == path {
			return &routes[i]
		}
		if above, ok := strings.CutSuffix(routes[i].path, "*"); ok && strings.HasPrefix(path, above) && len(path) > len(above) {
			found = &routes[i]
		}
	}
	return found
}

// fits says whether the request is one that the address takes at all.
func (rt *route) fits(r *http.Request) bool {
	if rt.post != (r.Method == http.MethodPost) {
		return false
	}
	if r.URL.ForceQuery {
		return false
	}
	if r.URL.RawQuery == "" {
		return true
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	return err == nil && !rt.post && rt.query != nil && !q.Has("t") && rt.query(r.URL.Path, q)
}
