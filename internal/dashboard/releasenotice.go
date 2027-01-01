package dashboard

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/buildinfo"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/releasecheck"
)

const (
	releaseRepoURL   = "https://github.com/benmarte/talos"
	dismissedFile    = "release-dismissed.json"
	enabledRecheck   = 30 * time.Second
	backgroundBudget = 15 * time.Second
)

// buildIdentity is the build this dashboard runs: ID is what `talos version`
// prints, Release the release it can be compared as ("" when it cannot be).
type buildIdentity struct{ ID, Release string }

// releaseState is what the notice needs to know between page loads: the
// checker, whether one background check runs now, and the setting.
type releaseState struct {
	mu      sync.Mutex
	busy    bool
	wg      sync.WaitGroup // the background check, for releaseWait
	enabled bool
	readAt  time.Time
}

func (d *dashboard) running() buildIdentity {
	if d.build != nil {
		return *d.build
	}
	return buildIdentity{ID: buildinfo.Version(), Release: buildinfo.Release()}
}

func (d *dashboard) checker() *releasecheck.Checker {
	d.relMu.Lock()
	defer d.relMu.Unlock()
	if d.releases == nil {
		d.releases = &releasecheck.Checker{Home: d.runs.Home}
		if testing.Testing() { // no test of any package asks GitHub unless it gives a fixture
			d.releases.Enabled = func() bool { return false }
		}
	}
	return d.releases
}

// releaseEnabled reads dashboard.release_check from the user's settings, at
// most every half minute. A file that cannot be read turns the check off: the
// outbound request is never made on a guess.
func (d *dashboard) releaseEnabled(ctx context.Context) bool {
	s := &d.rel
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.readAt) < enabledRecheck && !s.readAt.IsZero() {
		return s.enabled
	}
	s.readAt, s.enabled = time.Now(), false
	if cfg, err := config.LoadGlobal(ctx, d.projects.dir, d.projects.other); err == nil && len(cfg.LoadErrors()) == 0 {
		v, _ := cfg.Get("dashboard.release_check")
		s.enabled = v != false && v != "false"
	}
	return s.enabled
}

// releaseKick starts one background check and returns at once. It never
// touches a run, a lane or the page being drawn.
func (d *dashboard) releaseKick() {
	s := &d.rel
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return
	}
	s.busy = true
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() { s.mu.Lock(); s.busy = false; s.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), backgroundBudget)
		defer cancel()
		if d.releaseEnabled(ctx) {
			d.checker().Refresh(ctx)
		}
	}()
}

// releaseWait returns once the background check has finished. Only tests call
// it: a page never waits.
func (d *dashboard) releaseWait() { d.rel.wg.Wait() }

func (d *dashboard) dismissedRelease() string {
	var v struct {
		Release string `json:"release"`
	}
	if raw, err := os.ReadFile(filepath.Join(d.runs.Home, dismissedFile)); err == nil {
		json.Unmarshal(raw, &v)
	}
	return v.Release
}

// newerRelease is the latest stable release when it is later than the running
// build, which must carry a release identity; otherwise "".
func (d *dashboard) newerRelease(ctx context.Context) string {
	latest, ok := d.checker().Latest()
	if !ok || !d.releaseEnabled(ctx) || !releasecheck.Newer(d.running().Release, latest) {
		return ""
	}
	return latest
}

// releaseNotice is the notice of the shared header, or "".
func (d *dashboard) releaseNotice(ctx context.Context) string {
	latest := d.newerRelease(ctx)
	if latest == "" || latest == d.dismissedRelease() {
		return ""
	}
	tag, ver := html.EscapeString(latest), html.EscapeString(d.running().Release)
	return `<span class="release-notice" data-release="` + tag + `"><span>Talos ` + tag + ` available · Running ` + ver + `</span>` +
		`<a href="` + releaseRepoURL + `/releases/tag/` + tag + `" rel="noopener noreferrer" target="_blank">Release notes</a>` +
		`<a href="` + releaseRepoURL + `/blob/` + tag + `/docs/upgrade.md" rel="noopener noreferrer" target="_blank">Upgrade steps (docs/upgrade.md)</a>` +
		`<button type="button" class="release-dismiss" aria-label="Dismiss Talos ` + tag + ` notice">Dismiss</button></span>`
}

// releaseInfo is the block of the settings page: the running build and the
// latest stable release, as two values, whatever the build and the notice.
func (d *dashboard) releaseInfo(ctx context.Context) string {
	latest := "unknown"
	switch tag, ok := d.checker().Latest(); {
	case !d.releaseEnabled(ctx):
		latest = "checks disabled"
	case ok:
		latest = tag
	}
	return `<section class="release-info" aria-label="Talos release"><dl><dt>Running build</dt><dd>` + html.EscapeString(d.running().ID) +
		`</dd><dt>Latest stable release</dt><dd>` + html.EscapeString(latest) + `</dd></dl></section>`
}

// withRelease adds the notice to the header and the block to the settings page
// of an authorized, writable dashboard, and asks for a check in the background.
func (d *dashboard) withRelease(r *http.Request, body string) string {
	d.releaseKick()
	if notice := d.releaseNotice(r.Context()); notice != "" {
		body = strings.Replace(body, "</header>", notice+"</header>", 1)
	}
	if r.URL.Path == "/global" && strings.Contains(body, "<main") {
		at := strings.Index(body, "<main")
		at += strings.IndexByte(body[at:], '>') + 1
		body = body[:at] + d.releaseInfo(r.Context()) + body[at:]
	}
	return body
}

// dismissRelease records that this release was seen. Only the release that is
// the latest one can be dismissed; a later release shows the notice again.
func (d *dashboard) dismissRelease(w http.ResponseWriter, r *http.Request) {
	if !d.allowControl(w, r) {
		return
	}
	var in struct {
		Release string `json:"release"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	latest, ok := d.checker().Latest()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !ok || in.Release != latest {
		w.WriteHeader(400)
		return
	}
	raw, _ := json.Marshal(map[string]string{"release": latest})
	tmp, err := os.CreateTemp(d.runs.Home, dismissedFile+".*")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(raw)
	if cerr := tmp.Close(); werr != nil || cerr != nil || os.Chmod(tmp.Name(), 0o600) != nil || os.Rename(tmp.Name(), filepath.Join(d.runs.Home, dismissedFile)) != nil {
		w.WriteHeader(503)
		return
	}
	w.WriteHeader(204)
}
