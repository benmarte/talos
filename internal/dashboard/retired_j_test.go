package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// test-settings-projects.sh AC3/AC4 and #1413 AC1-AC5: on the Fleet page the
// picker is marked data-fleet and its rows open each project's dashboard,
// while a folder that is gone keeps no link; the search answers the same with
// fleet=1 and links Settings without it, as every other page's picker does.
// The old /projects page is gone and a missing project has no settings page.
func TestRetiredJ_FleetPickerOpensDashboards(t *testing.T) {
	// The server reads the fixture's env, but keep this process off the real
	// home too.
	box := t.TempDir()
	for _, name := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, box)
	}
	f := newLiveFixture(t)
	origin, local := f.serve(true)
	fleet, _ := f.ask(local, "GET", origin+"/", 200, "", nil)
	row := func(page, slug string) string {
		t.Helper()
		_, li, ok := strings.Cut(page, `<li data-slug="`+slug+`"`)
		if !ok {
			t.Fatalf("the picker has no row for %s", slug)
		}
		li, _, _ = strings.Cut(li, `</li>`)
		return li
	}
	if !strings.Contains(fleet, `<details class="picker" data-fleet="1"`) {
		t.Error("the Fleet page's picker is not marked data-fleet")
	}
	if li := row(fleet, "acme/widget"); !strings.Contains(li, `<a href="/map/acme-widget.html">`) {
		t.Errorf("the Fleet row of acme/widget is %s, want its dashboard link", li)
	}
	if li := row(fleet, "acme/gone"); strings.Contains(li, "<a ") || !strings.Contains(li, `class="missing"`) || !strings.Contains(li, "folder missing") {
		t.Errorf("the Fleet row of a missing folder is %s, want no link and folder missing", li)
	}
	urls := func(query string) map[string]string {
		t.Helper()
		text, _ := f.ask(local, "GET", origin+"/picker?"+query, 200, "", nil)
		var list struct{ Projects []struct{ Slug, URL string } }
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			t.Fatalf("/picker?%s: %v: %s", query, err, text)
		}
		out := map[string]string{}
		for _, p := range list.Projects {
			out[p.Slug] = p.URL
		}
		return out
	}
	if got := urls("q=&fleet=1"); got["acme/widget"] != "/map/acme-widget.html" || got["acme/gone"] != "" {
		t.Errorf("the Fleet search answers %v, want the dashboard and no link for the missing folder", got)
	}
	if got := urls("q="); got["acme/widget"] != "/project/acme/widget" || got["acme/gone"] != "" {
		t.Errorf("a search without fleet answers %v, want the Settings link", got)
	}
	settings, _ := f.ask(local, "GET", origin+"/project/acme/widget", 200, "", nil)
	if li := row(settings, "acme/widget"); !strings.Contains(li, `<a href="/project/acme/widget">`) {
		t.Errorf("the settings page's picker row is %s, want the Settings link", li)
	}
	f.ask(local, "GET", origin+"/projects", 404, "", nil)
	f.ask(local, "GET", origin+"/project/acme/gone", 404, "", nil)
}
