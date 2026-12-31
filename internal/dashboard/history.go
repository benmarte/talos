package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/history"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/webui"
)

// historyAccess is the one gate of the run history: its page, its script and
// style, its list, its details and its logs. ok is false for a reader who gets
// none of it. allow narrows the projects, and nil admits every listed one.
//
// It is the signed-in editor on this machine, and everybody with an account at
// the dashboard's own address: a viewer with the projects that an admin opened to
// them. A visitor never gets here. The older listener behind the tunnel has an
// allowlist of its own, which has no history address.
func (d *dashboard) historyAccess(r *http.Request) (allow func(slug string) bool, ok bool) {
	v := visitOf(r)
	switch {
	case v == nil:
		return nil, d.info.Writable && d.authorized(r)
	case v.who == nil:
		return nil, false
	case !v.limited():
		return nil, true
	}
	entries, err := d.entries(r)
	if err != nil {
		entries = nil
	}
	return func(slug string) bool { _, there := entries[slug]; return there }, true
}

// historyLinks says whether a page of this reader links to the run history.
func (d *dashboard) historyLinks(r *http.Request, remote bool) bool {
	if v := visitOf(r); v != nil {
		return v.who != nil
	}
	return d.info.Writable && !remote
}

// historyRoutes are the addresses behind historyAccess, with the parameters
// that each one takes.
var historyRoutes = map[string][]string{
	"/history":         {"project", "q", "result", "page"},
	"/history.js":      nil,
	"/history.css":     nil,
	"/api/history":     {"project", "q", "result", "page", "as_of"},
	"/api/history/run": {"run"},
	"/api/history/log": {"run"},
}

func historyRoute(path string) bool { _, ok := historyRoutes[path]; return ok }

type pastRuns struct {
	index history.Index
	once  sync.Once
	mu    sync.Mutex
	names map[string]pastNames
	reads history.Late[pastNames]
}

type pastNames struct {
	entry mission.Entry
	link  string
	read  time.Time
	log   string
	names *mission.Names
}

// A project's settings only decide where its log is and how its issues are
// linked. Loading them costs more than the rest of an answer.
const pastNamesAge = 30 * time.Second

func (d *dashboard) historyProjects(ctx context.Context) ([]history.Project, error) {
	entries, err := projectmap.MissionEntries(d.runs.Home)
	if err != nil {
		return nil, err
	}
	d.past.mu.Lock()
	defer d.past.mu.Unlock()
	kept := make(map[string]pastNames, len(entries))
	projects := make([]history.Project, 0, len(entries))
	asked := make(map[string]string)
	for slug, entry := range entries {
		if !projectName(slug) {
			continue
		}
		link := d.projects.store.LinkedFile(slug)
		known, ok := d.past.names[slug]
		same := ok && known.link == link && known.entry.Root == entry.Root && known.entry.Config == entry.Config
		if !same {
			known = pastNames{entry: entry, link: link}
		}
		kept[slug] = known
		if !same || time.Since(known.read) > pastNamesAge {
			// The checkout may be in a folder that does not answer.
			key, later := strings.Join([]string{slug, entry.Root, entry.Config, link}, "\x00"), context.WithoutCancel(ctx)
			asked[slug] = key
			d.past.reads.Start(key, func() pastNames { return d.historyNames(later, slug, entry, link) })
		}
	}
	for slug, key := range asked {
		if known, ok := d.past.reads.Take(key, history.Patience); ok {
			kept[slug] = known
		}
	}
	for slug, known := range kept {
		entry := entries[slug]
		p := history.Project{Slug: slug, Log: known.log, Root: entry.Root, Slow: known.read.IsZero()}
		if mapFile(entry.File) {
			p.URL = "/map/" + url.PathEscape(entry.File)
		}
		if known.names != nil {
			p.Title, p.Issue, p.Pull = known.names.Title, known.names.Issue, known.names.Pull
		}
		projects = append(projects, p)
	}
	d.past.names = kept
	return projects, ctx.Err()
}

// historyNames follows the rules of projectLog. A project without a readable
// checkout keeps its runs, with less to say about them.
func (d *dashboard) historyNames(ctx context.Context, slug string, entry mission.Entry, link string) pastNames {
	out := pastNames{entry: entry, link: link, read: time.Now()}
	if !filepath.IsAbs(entry.Root) {
		return out
	}
	if _, err := os.Lstat(filepath.Join(entry.Root, ".git")); err != nil {
		return out
	}
	common, err := events.CommonDir(entry.Root)
	if err != nil {
		return out
	}
	env := slices.Clip(d.pageEnv(slug))
	pointer := entry.Config
	if link != "" {
		pointer = link
	}
	if pointer != "" {
		if !filepath.IsAbs(pointer) {
			return out
		}
		env = append(env, "PIPELINE_CONFIG="+pointer)
	}
	cfg, err := config.Load(ctx, entry.Root, env)
	if err != nil || len(cfg.LoadErrors()) != 0 {
		cfg = nil
	}
	var saved struct{ Provider string }
	json.Unmarshal(entry.Raw, &saved)
	out.names = mission.NamesOf(slug, common, saved.Provider, cfg, env)
	if cfg != nil {
		if path, _ := cfg.Text("events.path"); !filepath.IsAbs(path) {
			out.log, _ = events.ResolvePath(common, path)
		}
	}
	return out
}

// historyQuery takes exactly the parameters of a route, each at most once.
func historyQuery(r *http.Request) (map[string]string, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || r.URL.ForceQuery {
		return nil, false
	}
	out := make(map[string]string, len(q))
	for name, values := range q {
		if len(values) != 1 || !slices.Contains(historyRoutes[r.URL.Path], name) || !utf8.ValidString(values[0]) || len(values[0]) > 600 {
			return nil, false
		}
		out[name] = values[0]
	}
	return out, true
}

func (d *dashboard) serveHistory(w http.ResponseWriter, r *http.Request) {
	allow, ok := d.historyAccess(r)
	if !ok {
		refuse(w, http.StatusNotFound)
		return
	}
	q, ok := historyQuery(r)
	if !ok {
		refuse(w, http.StatusBadRequest)
		return
	}
	switch r.URL.Path {
	case "/history":
		d.historyPage(w, r)
		return
	case "/history.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, webui.HistoryJS)
		return
	case "/history.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		io.WriteString(w, webui.HistoryCSS)
		return
	}
	d.past.once.Do(func() { d.past.index.Store, d.past.index.Projects = d.runs, d.historyProjects })
	// The first answer reads every record once, which may take longer than a page.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	var answer any
	var err error
	switch r.URL.Path {
	case "/api/history":
		number := func(name string) int64 {
			if q[name] == "" {
				return 0
			}
			n, bad := strconv.ParseUint(q[name], 10, 31)
			if bad != nil {
				ok = false
			}
			return int64(n)
		}
		ask := history.Query{Allow: allow, Project: q["project"], Search: q["q"], Result: history.Result(q["result"]),
			Page: int(number("page")), AsOf: number("as_of")}
		if !ok || ask.Result != "" && !slices.Contains(history.Results, ask.Result) || utf8.RuneCountInString(ask.Search) > history.SearchRunes {
			refuse(w, http.StatusBadRequest)
			return
		}
		answer, err = d.past.index.List(r.Context(), ask)
	case "/api/history/run":
		answer, err = d.past.index.Detail(r.Context(), q["run"], allow)
	case "/api/history/log":
		answer, err = d.past.index.Log(r.Context(), q["run"], allow)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		status, words := http.StatusServiceUnavailable, "The run records cannot be read now. Check the permissions of the Talos home folder."
		if errors.Is(err, history.ErrUnknown) {
			status, words = http.StatusNotFound, "That run or project is not available."
		}
		w.WriteHeader(status)
		answer = map[string]string{"error": words}
	}
	json.NewEncoder(w).Encode(answer)
}

// historyPage holds no run: the script asks for one page of the list, and for a
// run's details and log only when they are opened.
func (d *dashboard) historyPage(w http.ResponseWriter, r *http.Request) {
	nonce, v := token(), visitOf(r)
	list := []webui.Tab{{Label: "Fleet", Href: "/"}, {Label: "Run history", Href: "/history", Active: true}}
	if d.info.Writable && (v == nil || v.admin()) {
		list = append(list, webui.Tab{Label: "Global settings", Href: "/global"})
	}
	tabs, forms := webui.Tabs(list...), "'none'"
	script := func(path string) string { return `<script nonce="` + nonce + `" src="` + path + `" defer></script>` }
	page := `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Run history · Talos</title><link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/history.css">` +
		script("/ui.js") + script("/history.js") + `</head><body><header class="top" data-part="header">` +
		webui.Mark(webui.Brand, "brand") + webui.Mark(tabs, "tabs") + `<span class="h-gap"></span>` + webui.Mark(webui.ThemeToggle, "theme") + `</header>` + webui.HistoryBody + `</body></html>`
	if v != nil || d.exposed() {
		page = peopleTab(page)
	}
	if v.limited() {
		page = strings.Replace(page, "Nothing here changes a run.", "Nothing here changes a run. Very old runs can be missing.", 1)
	}
	if v != nil {
		page = strings.Replace(awayPage(page, v), "</head>", script("/menus.js")+"</head>", 1)
		page = strings.Replace(page, `<script src="/session.js" defer></script>`, script("/session.js"), 1)
		forms = "'self'" // the button Sign out
		w.Header().Set("Referrer-Policy", "same-origin")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action "+forms)
	io.WriteString(w, page)
}
