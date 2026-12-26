package settings

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/webui"
)

// PageOptions names one local settings page. Picker is the dashboard's trusted
// switcher markup (without a data-piece marker), never a request parameter.
type PageOptions struct {
	Slug, Role, Picker, MapFile string
	Raw, Writable               bool
	Env                         []string
}

// A page keeps one read of each form layer. Only the masked copies are ever
// handed to the editors; endpoint facts are host/port only.
type page struct {
	PageOptions
	store                  *Store
	project                *Project
	home, file, prefix     string
	global, repo, mine     *object
	files                  *object
	problems               []string
	live, unknown, refused bool
	env                    map[string]string
	cfg                    *config.Config
	values
	profiles []string
	cards    []profileCard
	resolved map[string]roleAnswer
}

var mapPage = regexp.MustCompile(`^[A-Za-z0-9._-]+\.html$`)
var htmlQuotes = strings.NewReplacer("&#34;", "&quot;", "&#39;", "&#x27;")

func esc(s string) string {
	if !strings.ContainsAny(s, `"'`) {
		return html.EscapeString(s)
	}
	return htmlQuotes.Replace(html.EscapeString(s))
}

func flag(ok bool, text string) string {
	if ok {
		return text
	}
	return ""
}

func slugQuery(slug string) string { return strings.ReplaceAll(escapePath(slug), "/", "%2F") }

// Page renders a full settings document. The server still enforces write
// permission and CSRF: disabled controls are only a viewing affordance.
func (s *Store) Page(ctx context.Context, opt PageOptions) (string, error) {
	if opt.Role != "" && (!slices.Contains(pageRoles, opt.Role) || opt.Raw) {
		return "", refuse(404, "unknown-role", "unknown agent role")
	}
	p := &page{PageOptions: opt, store: s, home: filepath.Dir(s.globalPath), file: "global", files: newObject(), repo: newObject(), env: make(map[string]string)}
	if p.Slug != "" {
		p.project = s.resolve(p.Slug)
		if p.project == nil {
			return "", refuse(404, "unknown-project", "that project is not in the list, reload")
		}
		p.file, p.prefix = "project", joinKey([]string{"projects", p.Slug})
		live, err := s.liveRun(p.Slug, p.project.Root)
		p.live, p.unknown = live != nil || err != nil, err != nil
	}
	p.prepareEnv()
	global := p.readLayer("global", s.globalPath, nil)
	if why := s.trust(); why != "" {
		p.problems = append(p.problems, s.globalPath+": "+why)
	}
	repo := p.repo
	if p.project != nil {
		repo = p.readLayer("project", p.project.Path, p.project)
	}
	p.global = s.schema.mask(nil, global).(*object)
	if p.project != nil {
		p.repo = s.schema.mask(nil, repo).(*object)
		p.mine = digObject(p.global, "projects", p.Slug)
	}
	p.values = values{page: p}
	// Do not let a second reader bypass a refused path (for example a
	// symlink out of a checkout). A file that only fails to parse hides the
	// values of its own layer, not those of the others.
	if !p.refused {
		p.snapshot(ctx)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch {
	case p.Raw:
		raw, err := s.Raw(p.Slug)
		if err != nil {
			return "", err
		}
		if raw.SHA256 != nil {
			p.fileRef(raw.File, raw.Path, *raw.SHA256)
		} else {
			p.files.del(raw.File)
		}
		if raw.Problem != "" {
			p.problems = append(p.problems, raw.Problem)
		}
		return p.document("Talos settings: raw JSON", p.rawEditor(raw)), nil
	case p.Role != "":
		return p.document("Talos settings: "+p.Role, p.agentEditor()), nil
	default:
		p.resolveRoles()
		for _, name := range p.profiles {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			p.cards = append(p.cards, p.profileCard(ctx, name, global, repo))
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return p.document("Talos settings", p.scopePage()), nil
	}
}

// FleetFiles is what the Fleet page takes from the user file: the reference its
// drafts are checked against, as the data-files attribute holds it, and what is
// wrong with the file, as text that may be shown.
func (s *Store) FleetFiles(ctx context.Context, env []string) (files string, problems []string) {
	p := &page{PageOptions: PageOptions{Env: env}, store: s, home: filepath.Dir(s.globalPath), file: "global", files: newObject(), repo: newObject(), env: make(map[string]string)}
	p.values = values{page: p}
	p.prepareEnv()
	p.readLayer("global", s.globalPath, nil)
	if why := s.trust(); why != "" {
		p.problems = append(p.problems, s.globalPath+": "+why)
	}
	if !p.refused {
		p.snapshot(ctx)
	}
	for _, problem := range p.problems {
		problems = append(problems, scrub(problem))
	}
	return dumps(p.files), problems
}

func (p *page) readLayer(name, path string, project *Project) *object {
	data, base, problem, ok := p.store.layer(path, project)
	if problem != "" {
		p.problems = append(p.problems, problem)
	}
	if ok {
		p.fileRef(name, path, base)
	} else if _, err := p.store.read(path, project); err != nil {
		p.refused = true
	}
	return data
}

func (p *page) fileRef(name, path, base string) {
	ref := newObject()
	ref.set("path", path)
	ref.set("sha256", base)
	p.files.set(name, ref)
}

func (p *page) prepareEnv() {
	env := p.Env
	if env == nil {
		env = os.Environ()
	}
	p.Env = make([]string, 0, len(env)+2)
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "PIPELINE_CONFIG" || name == "TALOS_HOME" {
			continue
		}
		p.env[name] = value
		p.Env = append(p.Env, kv)
	}
	p.Env = append(p.Env, "TALOS_HOME="+p.home)
	if p.project != nil && p.project.Pointed {
		p.Env = append(p.Env, "PIPELINE_CONFIG="+p.project.Path)
	}
}

func (p *page) load(ctx context.Context, profile string) (*config.Config, error) {
	env := p.Env
	if profile != "" {
		env = append(env, "TALOS_PROFILE="+profile, "TALOS_PROFILE_RUNNER_OPTIONAL=1")
	}
	if p.project == nil {
		return config.LoadGlobal(ctx, "/", env)
	}
	return config.Load(ctx, p.project.Root, env)
}

func (p *page) snapshot(ctx context.Context) {
	cfg, err := p.load(ctx, "")
	if err != nil {
		why := "could not run"
		if e, ok := err.(*config.Error); ok {
			why = fmt.Sprintf("exit %d", e.ExitCode)
		}
		line, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
		p.problems = append(p.problems, "talos config show failed ("+why+"): "+line)
		return
	}
	p.cfg, p.profiles = cfg, cfg.Profile().Names
	p.readShow(cfg, "")
	requested := strings.TrimSpace(cmp.Or(strings.TrimSpace(p.env["TALOS_PROFILE"]), p.show["agents.profile"].text))
	if slices.Contains(p.profiles, requested) {
		p.active = requested
	} else if requested != "" {
		p.problems = append(p.problems, "profile "+requested+" is not defined under agents.profiles")
	}
}

func (p *page) tabs() string {
	if p.project == nil {
		return webui.Tabs(webui.Tab{Label: "Fleet", Href: "/"}, webui.Tab{Label: "Global settings", Href: "/global", Active: true})
	}
	href := ""
	if mapPage.MatchString(p.MapFile) {
		href = "/map/" + p.MapFile
	}
	return webui.Tabs(webui.Tab{Label: "Dashboard", Href: href}, webui.Tab{Label: "Settings", Href: "/project/" + escapePath(p.Slug), Active: true})
}

func (p *page) profileControl() string {
	if p.project == nil {
		return ""
	}
	off := p.live || !p.Writable
	var b strings.Builder
	fmt.Fprintf(&b, `<details class="dd profile-dd%s"><summary class="dd-btn"%s>Profile: %s<span class="caret"></span></summary><div class="ddp">`, flag(off, " disabled"), flag(off, ` aria-disabled="true"`), esc(cmp.Or(p.active, "none")))
	if off {
		reason := "A run is in flight; switch when it ends"
		if p.unknown {
			reason = "Cannot tell whether a run is going; reload the page"
		} else if !p.live {
			reason = "Read-only"
		}
		fmt.Fprintf(&b, `<div class="hint">%s</div>`, reason)
	}
	for _, name := range p.profiles {
		active := name == p.active
		fmt.Fprintf(&b, `<form method="post" action="/profile"><input type="hidden" name="project" value="%s"><input type="hidden" name="profile" value="%s"><button type="submit" class="item" data-switch-profile="%s" aria-current="%t"%s><span class="nm">%s</span>%s</button></form>`, esc(p.Slug), esc(name), esc(name), active, flag(off, " disabled"), esc(name), flag(active, ` <span class="meta">in use</span>`))
	}
	b.WriteString(`</div></details>`)
	return b.String()
}

func (p *page) savesTo() string {
	if p.project == nil {
		return `<label class="saves-to">Saves to <select id="saves-to" disabled aria-label="Where an edit is saved"><option value="all">me, everywhere</option></select></label>`
	}
	chosen := "repo"
	if p.mine != nil && p.files.has("global") {
		chosen = "me"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<label class="saves-to">Saves to <select id="saves-to" data-prefix="%s" aria-label="Where an edit is saved"%s>`, esc(p.prefix), flag(!p.Writable, " disabled"))
	for _, item := range [][2]string{{"repo", "this project, committed"}, {"me", "me, in this project"}, {"all", "me, everywhere"}} {
		fmt.Fprintf(&b, `<option value="%s"%s%s>%s</option>`, item[0], flag(item[0] == chosen, " selected"), flag(!p.files.has("global") && item[0] != "repo", " disabled"), item[1])
	}
	b.WriteString(`</select></label>`)
	return b.String()
}

func (p *page) document(title, body string) string {
	var b strings.Builder
	b.Grow(len(body) + len(p.Picker) + 2400)
	fmt.Fprintf(&b, `<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="stylesheet" href="/style.css"><script src="/ui.js" defer></script><script src="/menus.js" defer></script><script src="/app.js" defer></script></head><body data-files="%s" data-gates="merge.forbidden_files merge.required_checks merge.auto" data-project="%s"%s><header class="top" data-part="header">`, esc(title), esc(dumps(p.files)), esc(p.Slug), flag(!p.Writable, ` data-readonly="true"`))
	b.WriteString(webui.Mark(webui.Brand, "brand"))
	b.WriteString(webui.Mark(p.Picker, "switcher"))
	b.WriteString(webui.Mark(p.tabs(), "tabs"))
	b.WriteString(webui.Mark(p.profileControl(), "profile"))
	b.WriteString(`<span id="status" role="status"></span>`)
	if p.Raw {
		href := "/global"
		if p.project != nil {
			href = "/project/" + escapePath(p.Slug)
		}
		fmt.Fprintf(&b, `<a class="btn mini" href="%s">Form</a>`, esc(href))
	}
	b.WriteString(webui.Mark(p.savesTo(), "saves-to"))
	b.WriteString(webui.Mark(webui.ThemeToggle, "theme"))
	b.WriteString(`</header>`)
	for _, problem := range p.problems {
		fmt.Fprintf(&b, `<p class="banner">%s</p>`, esc(scrub(problem)))
	}
	b.WriteString(`<ul id="messages"></ul>`)
	b.WriteString(body)
	if p.Writable {
		fmt.Fprintf(&b, `<div id="savebar" data-part="save-bar" data-live="%t" hidden><span id="savebar-text"></span><span id="savebar-live">%s</span><button type="button" id="show-pending" class="btn" aria-expanded="false" aria-controls="pending">Pending changes</button><button type="button" id="discard" class="btn" disabled>Discard</button><button type="button" id="save" class="btn primary" disabled>Save</button><section id="pending" hidden><h2>Pending changes</h2><ul></ul></section></div>`, p.live, flag(p.live, "A run is in flight; save when it ends"))
	}
	b.WriteString(`<div id="toast" role="status"></div></body></html>`)
	return b.String()
}
