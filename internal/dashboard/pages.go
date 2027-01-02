package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/settings"
	"github.com/benmarte/talos/internal/webui"
)

// checkoutConfig also refuses a file that is not JSON, which config.Load only
// notes.
func checkoutConfig(ctx context.Context, dir string, env []string) (*config.Config, error) {
	cfg, err := config.Load(ctx, dir, env)
	if err == nil {
		if names := cfg.LoadErrors(); len(names) != 0 {
			err = fmt.Errorf("the %s talos.pipeline.json is not a JSON object", strings.ReplaceAll(names[0], "global", "user-level"))
		}
	}
	return cfg, err
}

// unlistedProject is the checkout that dir lies in under the name that its
// remote suggests, unless the project list gives that name to another one.
func unlistedProject(ctx context.Context, global, dir, pointer string, env []string) *settings.Project {
	slug := projectmap.OriginSlug(ctx, dir, env)
	if !projectName(slug) {
		return nil
	}
	entries, _ := projectmap.Entries(projectmap.Home(env))
	if _, taken := entries[slug]; taken {
		return nil
	}
	project, _ := settings.FindProject(global, dir, slug, pointer)
	if project != nil {
		project.Guessed = project.Slug == slug
	}
	return project
}

// unlistedNotice says on the local Fleet page why this checkout is not there.
func (d *dashboard) unlistedNotice(ctx context.Context) string {
	if d.unlisted == nil {
		return ""
	}
	if listed, _ := settings.FindProject(filepath.Join(d.runs.Home, "talos.pipeline.json"), d.projects.dir, "", ""); listed != nil {
		return ""
	}
	link := `<a href="/project/` + html.EscapeString(d.unlisted.Slug) + `">`
	if _, err := checkoutConfig(ctx, d.projects.dir, d.projects.env); err != nil {
		return `<p class="banner">This checkout was not added to the list, because its settings cannot be read. ` + link + `Repair them</a></p>`
	}
	return `<p class="banner">` + link + `This checkout</a> is not in the list yet. <a href="#add">Add it</a>, or start talos ui --edit again.</p>`
}

func (o Options) refreshCheckout(ctx context.Context) {
	env := lanes.GitEnv(o.Env)
	if _, err := projectmap.Entries(projectmap.Home(env)); err != nil {
		return
	}
	cfg, err := checkoutConfig(ctx, o.Dir, env)
	if err != nil {
		listed, _ := settings.FindProject(filepath.Join(projectmap.Home(env), "talos.pipeline.json"), o.Dir, "", "")
		if o.Warn != nil && listed == nil && projectmap.OriginSlug(ctx, o.Dir, env) != "" {
			o.Warn(err)
		}
		return
	}
	_, _ = projectmap.Publish(ctx, o.Dir, env, cfg, false)
}

func (o Options) startPage() (string, string) {
	home := projectmap.Home(o.Env)
	project, _ := settings.FindProject(filepath.Join(home, "talos.pipeline.json"), o.Dir, "", o.variable("PIPELINE_CONFIG"))
	if project != nil && projectName(project.Slug) {
		if o.SettingsPage && o.AllowWrites {
			return "settings", "/project/" + project.Slug
		}
		entries, _ := projectmap.Entries(home)
		if name := entries[project.Slug].File; name != "" {
			if st, err := os.Lstat(filepath.Join(home, "maps", name)); os.IsNotExist(err) || err == nil && st.Mode().IsRegular() {
				return "ui", "/map/" + name
			}
		}
	}
	if o.SettingsPage && o.AllowWrites {
		if o.repair != "" {
			return "settings", o.repair
		}
		return "settings", "/global"
	}
	return "ui", "/"
}

func pageQuery(path string) bool {
	return historyRoute(path) || path == "/changed" || path == "/picker" || path == "/json" || strings.HasPrefix(path, "/agent/")
}

func remoteQuery(r *http.Request) bool {
	if r.URL.ForceQuery {
		return false
	}
	if r.URL.RawQuery == "" {
		return true
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	return err == nil && r.URL.Path == "/changed" && len(query) == 1 && len(query["page"]) == 1
}

var assets = map[string]struct{ kind, body string }{
	"/style.css":   {"text/css", webui.SettingsCSS + webui.MissionCSS + webui.ServedCSS},
	"/access.css":  {"text/css", webui.AccessCSS},
	"/access.js":   {"text/javascript", webui.AccessJS},
	"/people.js":   {"text/javascript", webui.PeopleJS},
	"/session.js":  {"text/javascript", webui.SessionJS},
	"/favicon.svg": {"image/svg+xml", webui.Favicon},
	"/menus.js":    {"text/javascript", webui.MenuJS},
	"/ui.js":       {"text/javascript", webui.SharedJS},
	"/app.js":      {"text/javascript", webui.AppJS},
	"/live.js":     {"text/javascript", webui.LiveJS},
}

// mapSlug never accepts arbitrary filesystem names from a URL or a stamp query.
func (d *dashboard) mapSlug(page string) string {
	file, saved := strings.CutPrefix(page, "/map/")
	slug, byName := strings.CutPrefix(page, "/maps/")
	if !(saved && mapFile(file) || byName && projectName(slug)) {
		return ""
	}
	entries, _ := projectmap.Entries(d.runs.Home)
	for name, entry := range entries {
		if entry.File != "" && projectName(name) && (saved && entry.File == file || byName && name == slug) {
			return name
		}
	}
	return ""
}

// publicPage is shared by the two authenticated listeners. It is not an
// authorization boundary: the Access listener has its own GET allowlist.
func (d *dashboard) publicPage(w http.ResponseWriter, r *http.Request, remote bool) bool {
	path := r.URL.Path
	if asset, ok := assets[path]; ok {
		d.asset(w, r, asset.kind, asset.body, remote || !d.info.Writable)
		return true
	}
	switch {
	case path == "/alive":
		w.WriteHeader(204)
	case path == "/":
		d.fleetPage(w, r, remote)
	case path == "/changed":
		page := r.URL.Query().Get("page")
		var slug string
		if page != "/" {
			slug = d.mapSlug(page)
			if slug == "" {
				w.WriteHeader(404)
				return true
			}
			if !d.seesProject(r, slug) {
				w.WriteHeader(404)
				return true
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]string{"stamp": d.stampFor(r.Context(), r, slug, remote)})
	case strings.HasPrefix(path, "/map/"):
		d.projectPage(w, r, d.mapSlug(path), remote)
	default:
		return false
	}
	return true
}

func (d *dashboard) asset(w http.ResponseWriter, r *http.Request, kind, body string, plain bool) {
	if plain {
		switch r.URL.Path {
		case "/app.js", "/people.js": // the editor's scripts
			w.WriteHeader(404)
			return
		case "/live.js":
			body = webui.LiveReadOnlyJS
		}
	}
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	io.WriteString(w, body)
}

// Only native renderers reach this path. Saved files never receive a nonce,
// a CSRF token, an event stream or permission to submit a form.
func (d *dashboard) document(w http.ResponseWriter, r *http.Request, body string, remote bool, stream string) {
	nonce := token()
	forms := "'none'"
	attrs := ""
	if !remote {
		if stream != "" {
			attrs += ` data-stream="` + html.EscapeString(stream) + `"`
		}
		if d.info.Writable {
			forms = "'self'"
			// Under no-referrer a browser sends "Origin: null" with a form, and
			// /profile and /shutdown refuse that. This policy names the origin
			// to this server alone; other sites still get no referrer.
			w.Header().Set("Referrer-Policy", "same-origin")
			attrs += ` data-csrf="` + d.csrf(r) + `"`
			for _, path := range []string{"/profile", "/shutdown"} {
				tag := `<form method="post" action="` + path + `">`
				body = strings.ReplaceAll(body, tag, tag+`<input type="hidden" name="csrf_token" value="`+d.csrf(r)+`">`)
			}
		}
	}
	if d.info.Writable && !remote && (!d.local(r) || d.exposed()) {
		body = peopleTab(body)
		if r.URL.Path == "/global" && strings.Contains(body, "<main") {
			at := strings.Index(body, "<main")
			at += strings.IndexByte(body[at:], '>') + 1
			body = body[:at] + peoplePanel + body[at:]
			if d.local(r) {
				body = strings.Replace(body, "</head>", accessStyle+"</head>", 1)
			}
		}
	}
	if d.info.Writable && !remote {
		body = d.withRelease(r, body)
	}
	if v := visitOf(r); v != nil {
		body = awayPage(body, v)
		if v.who != nil {
			forms = "'self'" // the button Sign out
			w.Header().Set("Referrer-Policy", "same-origin")
		}
	}
	body = strings.Replace(body, "<body", "<body"+attrs, 1)
	body = strings.ReplaceAll(body, `<script src="/`, `<script nonce="`+nonce+`" src="/`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action "+forms)
	io.WriteString(w, body)
}

func (d *dashboard) shared(ctx context.Context, now time.Time) []mission.SharedLane {
	rows := d.fleet.source.records(ctx, now)
	lanes := make([]mission.SharedLane, len(rows))
	for i, r := range rows {
		lanes[i] = mission.SharedLane{Repo: r.Repo, Worktree: r.Worktree, Stage: r.Stage, Runner: r.Runner, Profile: r.Profile, Provider: r.Provider, Model: r.Model, StartedAt: r.StageStart, UpdatedAt: r.Timestamp, Issue: r.Issue, PR: r.PR, PID: r.PID}
	}
	return lanes
}

func (d *dashboard) pageTime() time.Time {
	if ts, err := strconv.ParseInt((Options{Env: d.projects.env}).variable("TALOS_NOW"), 10, 64); err == nil && ts >= 0 {
		return time.Unix(ts, 0).UTC()
	}
	return time.Now().UTC()
}

func (d *dashboard) fleetPage(w http.ResponseWriter, r *http.Request, remote bool) {
	ctx := r.Context()
	now := d.pageTime()
	stamp := d.stampFor(ctx, r, "", remote)
	entries, err := d.entries(r)
	opt := mission.Options{Home: d.runs.Home, ServerRoot: d.projects.root, Env: d.projects.env, Now: now, Live: true, Writable: d.info.Writable && !remote, Remote: remote, Entries: entries}
	if !remote {
		opt.Shared = d.shared(ctx, now)
	}
	tabs := []webui.Tab{{Label: "Fleet", Href: "/", Active: true}}
	if opt.History = d.historyLinks(r, remote); opt.History {
		tabs = append(tabs, webui.Tab{Label: "Run history", Href: "/history"})
	}
	var picker, app, banner, editor string
	if !remote && d.projects.store != nil {
		files, problems := d.projects.store.FleetFiles(ctx, d.pageEnv(""))
		// What only the editor uses: its links, its script and the files that a
		// draft is checked against. A read-only page has the same problems to
		// report, and nothing to change them with.
		if opt.Writable {
			tabs = append(tabs, webui.Tab{Label: "Global settings", Href: "/global"})
			picker = d.picker("", true, entries)
			app = `<script src="/app.js" defer></script>`
			editor = ` data-files="` + html.EscapeString(files) + `" data-gates="merge.forbidden_files merge.required_checks merge.auto" data-project=""`
		}
		for _, problem := range problems {
			banner += `<p class="banner">` + html.EscapeString(problem) + `</p>`
		}
		if opt.Writable {
			banner += d.unlistedNotice(ctx)
			opt.Unlinked = d.projects.store.ShownUnlinked()
			opt.Links = d.projects.store.Links()
		}
		if err != nil {
			problem := d.projects.store.RegistryProblem()
			if problem == "" { // it can be read, but an entry in it cannot be used
				problem = "Cannot read the project registry. Check maps/index.json and its permissions."
			}
			banner += `<p class="banner">` + html.EscapeString(problem) + `</p>`
		}
	}
	opt.Overview = d.overview(r, remote, entries)
	deck := mission.Build(ctx, opt)
	header := webui.Mark(webui.Brand, "brand") + webui.Mark(picker, "switcher") + webui.Mark(webui.Tabs(tabs...), "tabs") + `<span id="status" role="status"></span>` + deck.HeaderExtras() + webui.Mark(webui.ThemeToggle, "theme")
	legacy := d.legacyFleet(entries, now, remote, opt.Writable)
	fleet := deck.Fleet(legacy)
	if v := visitOf(r); v != nil {
		fleet = awayFleet(fleet, v)
	}
	page := `<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Talos projects</title><link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="stylesheet" href="/style.css"><script src="/live.js" defer></script><script src="/ui.js" defer></script><script src="/menus.js" defer></script>` + app + `</head><body` + editor + ` data-stamp="` + html.EscapeString(stamp) + `"><header class="top" data-part="header">` + header + `</header>` + banner + `<ul id="messages"></ul>` + fleet + `<div id="toast" role="status"></div></body></html>`
	d.document(w, r, page, remote, "/api/fleet")
}

func (d *dashboard) editorPage(w http.ResponseWriter, r *http.Request) {
	path, q := r.URL.Path, r.URL.Query()
	if !d.info.Writable {
		refuse(w, 404)
		return
	}
	opt := settings.PageOptions{Raw: path == "/json", Writable: true}
	switch {
	case strings.HasPrefix(path, "/project/"):
		opt.Slug = strings.TrimPrefix(path, "/project/")
		if !projectName(opt.Slug) {
			refuse(w, 404)
			return
		}
	case path != "/global":
		if !opt.Raw {
			opt.Role = strings.TrimPrefix(path, "/agent/")
			switch opt.Role {
			case "validator", "pm", "developer", "qa", "reviewer", "security", "adversarial", "docs", "planner", "designer":
			default:
				refuse(w, 404)
				return
			}
		}
		if !opt.Raw && q.Get("scope") == "global" {
			break
		}
		if q.Has("project") {
			opt.Slug = q.Get("project")
			if !projectName(opt.Slug) {
				refuse(w, 404)
				return
			}
		} else if !opt.Raw || q.Get("file") != "global" {
			opt.Slug = d.info.Project
		}
	}
	entries, _ := projectmap.MissionEntries(d.runs.Home)
	opt.Env = d.pageEnv(opt.Slug)
	opt.MapFile = entries[opt.Slug].File
	opt.Picker = d.picker(opt.Slug, false, entries)
	page, err := d.projects.store.Page(r.Context(), opt)
	if err != nil {
		refuse(w, 404)
		return
	}
	d.document(w, r, page, false, "")
}

func (d *dashboard) choices(q string, fleet bool, entries map[string]mission.Entry) *settings.PickerList {
	list := d.projects.store.Picker(q)
	if fleet {
		for i, row := range list.Projects {
			if file := entries[row.Slug].File; file != "" && !row.Missing {
				list.Projects[i].URL = "/map/" + file
			}
		}
	}
	return list
}
func (d *dashboard) searchPicker(w http.ResponseWriter, r *http.Request) {
	entries, _ := projectmap.MissionEntries(d.runs.Home)
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(d.choices(q.Get("q"), q.Get("fleet") == "1", entries))
}

func (d *dashboard) picker(current string, fleet bool, entries map[string]mission.Entry) string {
	esc := html.EscapeString
	list := d.choices("", fleet, entries)
	file, keys := d.projects.store.PickerLocation(current)
	name, flag := current, ""
	if fleet {
		name = "All projects"
		flag = ` data-fleet="1"`
	} else if current == "" {
		name = "Global"
	}
	if keys != "" {
		keys = " · " + esc(keys)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<details class="picker"%s><summary aria-label="Switch project"><b>%s</b><small><code>%s</code>%s</small><span class="caret"></span></summary><div class="drop"><a class="all" href="/">All projects</a><input type="search" id="pick-search" autocomplete="off" aria-label="Search projects" placeholder="Search %d projects by name or path…"><p><a href="/global">Global</a><small><code>%s</code></small></p>`, flag, esc(name), esc(file), keys, list.Total, esc(filepath.Join(d.runs.Home, "talos.pipeline.json")))
	if own := d.info.Project; own != "" && projectName(own) {
		if _, ok := entries[own]; !ok {
			fmt.Fprintf(&b, `<p><a href="/project/%s">%s</a><small>this checkout, not in the list</small></p>`, esc(own), esc(own))
		}
	}
	fmt.Fprintf(&b, `<small id="pick-title">%s</small><ul id="pick-list">`, esc(list.Title))
	for _, row := range list.Projects {
		label := `<b>` + esc(row.Slug) + `</b>`
		class := ""
		if row.Missing {
			class = ` class="missing"`
		} else if row.URL != "" {
			label = `<a href="` + esc(row.URL) + `">` + label + `</a>`
		}
		if row.Badge != "" {
			label += ` <span class="badge">` + esc(row.Badge) + `</span>`
		}
		fmt.Fprintf(&b, `<li data-slug="%s"%s>%s<small>%s</small></li>`, esc(row.Slug), class, label, esc(row.Detail))
	}
	fmt.Fprintf(&b, `</ul><p class="foot"><a href="/">All projects (%d) →</a>`, list.Total)
	if d.info.Writable {
		b.WriteString(` <a href="/#add">+ Add a project…</a>`)
	}
	b.WriteString(`</p></div></details>`)
	return b.String()
}

// projectProblem refuses a change of the project list in the one shape that every
// refusal of the editor has, and that the page's script reads.
func projectProblem(w http.ResponseWriter, status int, reason, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": reason, "errors": []map[string]any{{"key": nil, "message": message}}, "warnings": []any{}})
}
