package mission

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const turnOff = `<div class="mc-off" data-piece="turn-off"><details class="mc-menu"><summary class="btn">Turn off dashboard</summary><div class="mc-pop" role="group" aria-label="Turn off the dashboard"><p>Stops this dashboard server. It stays off until you run talos ui.</p><form method="post" action="/shutdown"><button class="btn primary">Turn off</button> <button type="button" class="btn" data-menu-close>Cancel</button></form></div></details></div>`
const play = `<svg class="mc-ico" width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="M3 1.5l7 4.5-7 4.5z" fill="currentColor"/></svg>`

var shellSafe = regexp.MustCompile(`^[\w@%+=:,./-]+$`)
var scriptSafe = regexp.MustCompile(`^~?[\w./-]+$`)

func quote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return `'` + strings.ReplaceAll(s, `'`, `'"'"'`) + `'`
}
func (d *Deck) homePath(s string) string {
	home := strings.TrimRight(d.home, "/")
	if home != "" && strings.HasPrefix(s, home+"/") {
		return "~" + s[len(home):]
	}
	return s
}
func (d *Deck) runMenu(label, root, cls string) string {
	// A page that only shows, on this machine or beyond it, does not say how to
	// start a run either.
	if d.opt.Remote || d.opt.Live && !d.opt.Writable {
		return ""
	}
	// A saved page is a file that other programs may show: it does not say where
	// a checkout is. The served page still gives the full command.
	if !d.opt.Live {
		root = ""
	}
	program := "talos"
	path := filepath.Join(d.opt.Home, "bin", "talos")
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0100 != 0 {
		program = d.homePath(path)
		if !scriptSafe.MatchString(program) {
			program = quote(path)
		}
	}
	command := program + " run"
	where := ", in the project's folder:"
	if root != "" {
		command = "cd " + quote(root) + " && " + command
		where = ":"
	}
	label = esc(label)
	return fmt.Sprintf(`<details class="mc-menu %s"><summary aria-label="%s">%s%s</summary><div class="mc-pop"><p>Runs start in a terminal%s</p><code>%s</code></div></details>`, cls, label, play, show(cls != "icon", "<span>"+label+"</span>"), where, esc(command))
}
func (d *Deck) forget(slug string) string {
	if !d.opt.Writable {
		return ""
	}
	return `<details class="mc-menu icon"><summary aria-label="More: remove from list">⋯</summary><div class="mc-pop"><p>Removes this project from this list only: no file and no config is deleted.</p><button type="button" class="btn" data-forget="` + esc(slug) + `">Remove from list</button></div></details>`
}
func (d *Deck) card(slug string, p *project) string {
	split := strings.LastIndexByte(slug, '/')
	owner, name := esc(slug[:max(0, split)]), esc(slug[split+1:])
	id := esc(slug)
	if p == nil {
		footer := ""
		if d.opt.Writable {
			footer = "<footer>" + d.forget(slug) + "</footer>"
		}
		return fmt.Sprintf(`<article class="mc-project c-pink" data-project="%s" data-state="missing"><header><div><small>%s</small><h3>%s</h3><small>its folder is gone</small></div><span class="mc-state"><i></i>Missing</span></header>%s</article>`, id, owner, name, footer)
	}
	if p.visitor {
		return fmt.Sprintf(`<article class="mc-project c-cyan" data-project="%s" data-state="running"><header><div><small>%s</small><h3>%s</h3></div><span class="mc-state"><i></i>Running</span></header><p class="mc-note">%s · live only</p></article>`, id, owner, name, plural(len(p.lanes), "lane"))
	}
	state, color := "Idle", "dim"
	read := parse(p.meta.Read)
	switch {
	case p.Running && (len(p.lanes) > 0 || p.waits == 0):
		state, color = "Running", "cyan"
	case p.failure != "":
		state, color = "Failed", "pink"
	case !read.IsZero() && d.opt.Now.Sub(read) > 7*24*time.Hour:
		state, color = "Stale", "amber"
	case p.waits > 0 && (p.Running || p.needs == 0):
		state, color = "Waiting CI", "blue"
	case p.needs > 0:
		state, color = "Blocked", "amber"
	}
	last := "never"
	if !p.last.IsZero() {
		last = d.since(p.last, "short") + " ago"
	}
	share := p.rounds.share()
	shown := "—"
	if p.weekMerged > 0 {
		shown = fmt.Sprintf("%d%%", share)
	}
	links, pills := "", ""
	if file := d.opt.Entries[slug].File; file != "" {
		links = `<a class="btn" href="/map/` + esc(url.PathEscape(file)) + `">Dashboard</a>`
	}
	// The saved page is not served by a read-only dashboard; it keeps its link.
	if !d.opt.Remote && (d.opt.Writable || !d.opt.Live) {
		links += `<a class="btn" href="/project/` + esc(strings.ReplaceAll(url.PathEscape(slug), "%2F", "/")) + `">Settings</a>`
	}
	if provider := cmp.Or(p.value("vcs.provider"), p.meta.Provider); provider != "" {
		pills = "<span>" + esc(provider) + "</span>"
	}
	if profile := p.value("agents.profile"); profile != "" && !d.opt.Remote {
		pills += "<span>" + esc(profile) + "</span>"
	}
	return fmt.Sprintf(`<article class="mc-project c-%s" data-project="%s" data-state="%s"><header><div><small>%s</small><h3>%s</h3><small>last event %s</small></div><span class="mc-state"><i></i>%s</span></header><dl><div><dt>Merged</dt><dd>%d</dd></div><div><dt>Flight</dt><dd>%d</dd></div><div><dt>Needs</dt><dd%s>%d</dd></div><div><dt>Tokens</dt><dd>%s</dd></div></dl><div class="mc-clean"><div><i class="%s"></i></div><p><span>merged with no fix round</span><b>%s</b></p></div><p class="mc-pills">%s</p><footer>%s%s%s</footer></article>`, color, id, strings.ReplaceAll(strings.ToLower(state), " ", "-"), owner, name, last, state, p.weekMerged, p.flight, show(p.needs > 0, ` class="c-amber"`), p.needs, short(p.weekTokens), vc(float64(share)), shown, pills, links, d.runMenu("Run this project's queue", p.root, "icon"), d.forget(slug))
}
func (d *Deck) projectsHTML() string {
	bySlug := map[string]*project{}
	for _, p := range d.visible {
		bySlug[p.slug] = p
	}
	var cards strings.Builder
	for _, s := range d.slugs {
		cards.WriteString(d.card(s, bySlug[s]))
	}
	for _, p := range d.visible {
		if _, known := d.opt.Entries[p.slug]; p.visitor && !known {
			cards.WriteString(d.card(p.slug, p))
		}
	}
	if cards.Len() == 0 {
		how := " Add one below."
		if d.opt.Live && !d.opt.Writable {
			how = ""
		}
		cards.WriteString(`<p class="mc-empty">No project is registered yet.` + how + `</p>`)
	}
	return part("projects", "mc-plain", head("Projects", "newest first · figures are the last 7 days")+`<div class="mc-projects">`+cards.String()+`</div>`)
}
func (d *Deck) addProject() string {
	return part("add-project", "mc-panel wide", `<h2>Add a project</h2><p class="mc-sub">Choose a Git checkout or enter its absolute path. Add runs <code>talos map</code> offline.</p><form id="add" class="mc-add"><div class="addrow"><input name="path" placeholder="/absolute/path/to/a/checkout" aria-label="Checkout path" required><button type="button" class="btn" id="browse-btn">Choose folder…</button><button class="btn primary">Add</button></div><p class="error" role="alert"></p>`+d.suggestions()+`</form>`)
}
func (d *Deck) configFiles() string {
	var items, options strings.Builder
	var targets []string
	for _, p := range d.projects {
		targets = append(targets, p.slug)
	}
	slices.Sort(targets)
	for _, slug := range targets {
		fmt.Fprintf(&options, `<option value="%s">%s</option>`, esc(slug), esc(slug))
	}
	for _, path := range d.opt.Unlinked {
		var linked []string
		for _, slug := range slices.Sorted(maps.Keys(d.opt.Links)) {
			if d.opt.Links[slug] == path {
				linked = append(linked, slug)
			}
		}
		note := ""
		if len(linked) > 0 {
			note = "<small>linked to " + esc(strings.Join(linked, ", ")) + " for this session</small>"
		}
		file := esc(path)
		fmt.Fprintf(&items, `<li data-file="%s"><code>%s</code>%s<details class="menu"><summary>Link to…</summary><select>%s</select><button type="button" class="btn mini" data-link="%s">Link</button></details></li>`, file, file, note, options.String(), file)
	}
	return part("config-files", "mc-panel narrow", `<section class="card" id="unlinked"><h2>Config files not linked to a project</h2><small>Linking opens the file as that project's for this session; the list is not changed.</small><ul>`+cmp.Or(items.String(), "<li>None.</li>")+`</ul></section>`)
}
func skipFolder(name string) bool {
	switch name {
	case "node_modules", "bower_components", "vendor", "dist", "build", "out", "target", "venv", "env", "envs", "virtualenvs", "site-packages", "__pycache__", "Library", "AppData", "Downloads", "Pictures", "Music", "Movies", "Videos":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// homeScan is the filesystem the suggestions read: the host's, or a test's.
type homeScan struct {
	open  func(string) *os.File
	lstat func(string) (os.FileInfo, error)
}

func (d *Deck) suggestions() string {
	return d.suggestionsOn(runtime.GOOS, homeScan{open: openDir, lstat: os.Lstat})
}

func (d *Deck) suggestionsOn(platform string, fs homeScan) string {
	// On macOS listing home's folders reads Desktop, Documents and mounted
	// network volumes, each behind a privacy prompt, just to draw the page. The
	// chooser and a typed path add a checkout there instead.
	if platform == "darwin" || !filepath.IsAbs(d.home) || filepath.Clean(d.home) == "/" {
		return ""
	}
	known := map[string]bool{}
	for _, e := range d.opt.Entries {
		known[filepath.Clean(e.Root)] = true
	}
	var rows strings.Builder
	count := 0
	deadline := time.Now().Add(2 * time.Second)
	level := []string{d.home}
scan:
	for depth := range 3 {
		var next []string
		for _, dir := range level {
			if time.Now().After(deadline) {
				break scan
			}
			f := fs.open(dir)
			if f == nil {
				continue
			}
			children, _ := f.ReadDir(-1)
			f.Close()
			slices.SortFunc(children, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			for _, child := range children {
				if time.Now().After(deadline) {
					break scan
				}
				if !child.IsDir() || skipFolder(child.Name()) {
					continue
				}
				path := filepath.Join(dir, child.Name())
				if depth < 2 {
					next = append(next, path)
				}
				if known[path] {
					continue
				}
				if st, err := fs.lstat(filepath.Join(path, ".git")); err != nil || (!st.IsDir() && !st.Mode().IsRegular()) {
					continue
				}
				tags := "git"
				if st, err := fs.lstat(filepath.Join(path, "talos.pipeline.json")); err == nil && st.Mode().IsRegular() {
					tags += " talos"
				}
				v := esc(path)
				fmt.Fprintf(&rows, `<li data-path="%s"><code>%s</code><span class="tags">%s</span><button type="button" class="btn mini" data-add="%s">Add</button></li>`, v, v, tags, v)
				count++
				if count == 12 {
					break scan
				}
			}
		}
		level = next
	}
	if count == 0 {
		return ""
	}
	return `<div id="suggest"><h3>Checkouts under your home not yet added</h3><ul id="suggestions">` + rows.String() + `</ul></div>`
}
