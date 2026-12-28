package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/webui"
)

// publicCache keeps the latest projection for a moment, so that many visitors
// cost no more than one. It is thrown away when the list changes.
type publicCache struct {
	mu    sync.Mutex
	key   string
	until time.Time
	fleet *mission.PublicFleet
}

func publicAddress(slug string) string {
	parts := strings.Split(slug, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "/p/" + strings.Join(parts, "/")
}

// projection is the only thing that public pages, their live refresh and the
// admin's preview are made from. An approved name whose checkout is not the one
// that was approved is left out: a repository can choose its name, not this.
func (d *dashboard) projection(ctx context.Context, state *access.State) *mission.PublicFleet {
	entries, _ := projectmap.MissionEntries(d.runs.Home)
	var approved []mission.PublicEntry
	for _, a := range state.Config.Public.Projects {
		entry, there := entries[a.Slug]
		if !there || entry.Root != a.Root || !projectName(a.Slug) {
			continue
		}
		approved = append(approved, mission.PublicEntry{Slug: a.Slug, Name: a.Label(), Address: publicAddress(a.Slug), Stages: a.Stages, Entry: entry})
	}
	raw, _ := json.Marshal(approved)
	d.public.mu.Lock()
	defer d.public.mu.Unlock()
	if now := time.Now(); d.public.fleet == nil || d.public.key != string(raw) || !now.Before(d.public.until) {
		fleet := mission.Publish(ctx, d.runs.Home, d.projects.other, d.pageTime(), approved)
		if ctx.Err() != nil {
			return fleet
		}
		d.public.key, d.public.fleet, d.public.until = string(raw), fleet, now.Add(1500*time.Millisecond)
	}
	return d.public.fleet
}

// publicStamp changes with what a public page shows and with nothing else.
func publicStamp(f *mission.PublicFleet) string {
	raw, _ := json.Marshal(f)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// publicPart is the part of the projection that belongs to a public page, or nil.
func (d *dashboard) publicPart(ctx context.Context, state *access.State, page string) *mission.PublicFleet {
	if !state.Config.Public.Enabled {
		return nil
	}
	fleet := d.projection(ctx, state)
	if page == "/" {
		// With public pages on and nothing approved, the page is empty: it shows
		// no project and no detail, and a visitor learns only that it is on.
		return fleet
	}
	return fleet.Only(page)
}

func publicTarget(r *http.Request) string {
	if r.URL.Path == "/changed" {
		return r.URL.Query().Get("page")
	}
	return r.URL.EscapedPath()
}

// publicVisit says whether somebody without an account may have this address.
func (d *dashboard) publicVisit(r *http.Request) bool {
	return d.publicPart(r.Context(), visitOf(r).state, publicTarget(r)) != nil
}

func (d *dashboard) publicRoute(w http.ResponseWriter, r *http.Request) {
	if asset, ok := assets[r.URL.Path]; ok {
		d.asset(w, r, asset.kind, asset.body, true)
		return
	}
	if r.URL.Path == "/alive" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	part := d.publicPart(r.Context(), visitOf(r).state, publicTarget(r))
	switch {
	case part == nil && visitOf(r).who == nil:
		d.signInFirst(w, r)
	case part == nil:
		refuse(w, http.StatusNotFound)
	case r.URL.Path == "/changed":
		answerJSON(w, map[string]string{"stamp": publicStamp(part)})
	default:
		d.publicDocument(w, r, part, r.URL.Path != "/", "")
	}
}

func (d *dashboard) publicDocument(w http.ResponseWriter, r *http.Request, fleet *mission.PublicFleet, single bool, notice string) {
	title := "Public status · Talos"
	if single {
		title = fleet.Projects[0].Name + " · Talos"
	}
	below := ""
	if v := visitOf(r); v != nil && v.who == nil {
		below = `<section class="px-ask"><div><h2>Have an account?</h2><p>Sign in to see the projects you were given access to. Accounts are added by an admin.</p></div><a class="btn" href="/signin">Sign in</a></section>`
	}
	live := `<script src="/live.js" defer></script>`
	if notice != "" {
		live = "" // the preview stands still
	}
	css := ""
	if d.local(r) {
		css = accessStyle // awayPage adds it elsewhere
	}
	page := `<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + html.EscapeString(title) +
		`</title><link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="stylesheet" href="/style.css">` + css + live + `<script src="/ui.js" defer></script><script src="/menus.js" defer></script></head><body data-stamp="` + publicStamp(fleet) +
		`"><header class="top" data-part="header">` + webui.Mark(webui.Brand, "brand") + webui.Mark(webui.Tabs(webui.Tab{Label: "Public status", Href: "/", Active: !single}), "tabs") + `<span id="status" role="status"></span>` + webui.Mark(webui.ThemeToggle, "theme") + `</header>` + notice + fleet.HTML(single, below) + `</body></html>`
	d.document(w, r, page, true, "")
}

// previewPage shows an admin what visitors get, whether or not it is on.
func (d *dashboard) previewPage(w http.ResponseWriter, r *http.Request) {
	state, err := d.door.store.State()
	if err != nil {
		refuse(w, http.StatusServiceUnavailable)
		return
	}
	fleet := d.projection(r.Context(), state)
	rest, single := strings.CutPrefix(r.URL.EscapedPath(), "/access/preview/")
	if single {
		if fleet = fleet.Only("/p/" + rest); fleet == nil {
			refuse(w, http.StatusNotFound)
			return
		}
	}
	shown := *fleet
	shown.Projects = append([]mission.PublicProject(nil), fleet.Projects...)
	for i := range shown.Projects {
		shown.Projects[i].Address = "/access/preview/" + strings.TrimPrefix(shown.Projects[i].Address, "/p/")
	}
	word := "Public pages are off, so nobody sees this yet."
	if state.Config.Public.Enabled {
		word = "Everybody with the address can see this."
	}
	d.publicDocument(w, r, &shown, single, `<p class="banner">Preview of the public page. `+word+` <a href="/access">Back to Access</a></p>`)
}

// setPublic puts a registered project on the list, with the checkout it has now.
func (d *dashboard) setPublic(s *access.State, slug, name, level string) error {
	entries, err := projectmap.MissionEntries(d.runs.Home)
	if err != nil {
		return access.Problem("the project list cannot be read")
	}
	entry := entries[slug]
	return SetPublic(s, slug, name, entry.Root, level)
}

// What visitors see of a project.
const (
	Private = "private"
	Summary = "summary" // the name, Working or Idle, and the merges
	Stages  = "stages"  // also how many changes are in progress, and how far
)

// SetPublic changes the list of public projects. root is the registered checkout.
func SetPublic(s *access.State, slug, name, root, level string) error {
	name = strings.TrimSpace(name)
	on := level == Summary || level == Stages
	if !on && level != Private {
		return access.Problem("a project is private, or shares a summary or its stages")
	}
	kept := s.Config.Public.Projects[:0:0]
	found := false
	for _, one := range s.Config.Public.Projects {
		if one.Slug == slug {
			found = true
			continue
		}
		kept = append(kept, one)
	}
	if !on && !found {
		return access.Problem("that project is not public")
	}
	if on {
		if !projectName(slug) || !filepath.IsAbs(root) {
			return access.Problem("that project is not in the project list")
		}
		for _, one := range kept {
			if name != "" && one.Label() == name {
				return access.Problem("another public project has that name")
			}
		}
		kept = append(kept, access.Approved{Slug: slug, Root: filepath.Clean(root), Name: name, Stages: level == Stages})
	}
	s.Config.Public.Projects = kept
	return nil
}
