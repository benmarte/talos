package mission

import (
	"cmp"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/config"
)

// Names are a project's words for its issues and the addresses that this
// package's pages already link to. An empty answer means there is none.
type Names struct{ p project }

// NamesOf reads them from a checkout's Git directory and its settings, which may
// be nil. It asks no provider.
func NamesOf(slug, common, provider string, cfg *config.Config, env []string) *Names {
	n := &Names{project{slug: slug, state: filepath.Join(common, "talos"), cfg: cfg}}
	n.p.meta.Provider = provider
	n.p.links(env, envValue(env, "HOME"))
	return n
}

// Title is the cached title of an issue.
func (n *Names) Title(issue int) string { return n.p.title(issue) }

// Issue is the address of an issue.
func (n *Names) Issue(issue int) string {
	if n.p.issueBase == "" {
		return ""
	}
	return n.p.issueBase + strconv.Itoa(issue)
}

// Pull is the address of a pull request, where it follows from the issue's.
func (n *Names) Pull(pr int) string {
	for _, form := range [][2]string{{"/-/issues/", "/-/merge_requests/"}, {"/issues/", "/pull/"}} {
		base, ok := strings.CutSuffix(n.p.issueBase, form[0])
		if ok && (form[1] != "/pull/" || strings.HasPrefix(cmp.Or(n.p.value("vcs.provider"), n.p.meta.Provider, "github"), "github")) {
			return base + form[1] + strconv.Itoa(pr)
		}
	}
	return ""
}

// StageName is what the pages call a stage.
func StageName(role string) string { return stageName(role) }

// HistoryLink is the address of the finished runs, of one project or of all.
func HistoryLink(slug string) string {
	if slug == "" {
		return "/history"
	}
	return "/history?project=" + strings.ReplaceAll(url.QueryEscape(slug), "%2F", "/")
}

// side is the Needs you panel and, under it on the operator's own live pages,
// the way to the finished runs. It holds a link and nothing about any run.
func (d *Deck) side() string {
	if !d.opt.History || d.opt.Overview != "" {
		return d.needs()
	}
	return `<div class="mc-side" style="flex:1 1 340px;min-width:0;display:flex;flex-direction:column;gap:16px">` + d.needs() +
		`<section class="mc-part mc-panel" style="flex:0 0 auto" data-part="finished" id="part-finished"><h2>Finished runs</h2><p class="mc-sub">Results and logs have their own page.</p><a href="` + esc(HistoryLink(d.opt.Only)) + `" style="display:inline-flex;align-items:center">Open Run history ›</a></section></div>`
}
