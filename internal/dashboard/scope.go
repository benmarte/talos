package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
)

// An admin can limit a viewer to some projects. For such a viewer the others do
// not exist: no page, count, stream or stamp is made from them, and an address
// that names one is answered as one that names nothing.

// limited is true for a viewer who may see some projects only.
func (v *visit) limited() bool { return v != nil && v.who != nil && !v.who.All() }

func (v *visit) sees(slug, root string) bool {
	return v == nil || v.who != nil && v.who.Sees(slug, root)
}

// entries is the registry as the person behind the request may see it.
func (d *dashboard) entries(r *http.Request) (map[string]mission.Entry, error) {
	entries, err := projectmap.MissionEntries(d.runs.Home)
	return visitOf(r).only(entries), err
}

func (v *visit) only(entries map[string]mission.Entry) map[string]mission.Entry {
	if !v.limited() {
		return entries
	}
	out := make(map[string]mission.Entry, len(entries))
	for slug, entry := range entries {
		if v.sees(slug, entry.Root) {
			out[slug] = entry
		}
	}
	return out
}

// seesProject checks one name. It is true for a name that nobody registered when
// the person sees everything, so that the page itself answers.
func (d *dashboard) seesProject(r *http.Request, slug string) bool {
	if !visitOf(r).limited() {
		return true
	}
	entries, _ := d.entries(r)
	_, there := entries[slug]
	return there
}

// fleetFrame leaves only the person's own projects in a frame of the fleet
// stream. The caller drops a frame that is the same as the one before: that
// something changed elsewhere is not theirs to know either.
func (d *dashboard) fleetFrame(r *http.Request, frame []byte) []byte {
	const start = "event: fleet\ndata: "
	var rows []fleetRow
	data, ok := bytes.CutPrefix(frame, []byte(start))
	if !ok || json.Unmarshal(data, &rows) != nil {
		return []byte(start + "[]\n\n")
	}
	entries, _ := d.entries(r)
	rows = slices.DeleteFunc(rows, func(row fleetRow) bool { _, there := entries[row.Repo]; return !there })
	raw, _ := json.Marshal(append([]fleetRow{}, rows...))
	return []byte(start + string(raw) + "\n\n")
}

// stampFor is liveStamp for the person behind the request.
func (d *dashboard) stampFor(ctx context.Context, r *http.Request, slug string, remote bool) string {
	return d.liveStampOf(ctx, visitOf(r), slug, remote)
}

// Projects turns the names of registered projects into what an account may see.
func Projects(entries map[string]mission.Entry, names []string) ([]access.Project, error) {
	var out []access.Project
	for _, name := range names {
		name = strings.TrimSpace(name)
		entry, there := entries[name]
		if !there || !projectName(name) || !filepath.IsAbs(entry.Root) {
			return nil, access.Problem("a project of that name is not in the project list")
		}
		out = append(out, access.Project{Slug: name, Root: filepath.Clean(entry.Root)})
	}
	if len(out) == 0 {
		return nil, access.Problem("choose at least one project, or all of them")
	}
	return out, nil
}
