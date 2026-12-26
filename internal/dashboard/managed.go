package dashboard

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (o Options) variable(key string) string {
	for i := len(o.Env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(o.Env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

func (o Options) acquire(ctx context.Context, requested int) (*uiOwner, error) {
	if !o.Managed {
		return nil, nil
	}
	// A stage must not recover an operator's live bootstrap token, even if
	// it asks for the default read-only UI.
	if o.variable("TALOS_RESULT_READONLY") == "1" {
		return nil, errors.New("reason=result-readonly")
	}
	for _, k := range []string{"TALOS_RUN_PID", "TALOS_RUN_POLICY", "TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT"} {
		if o.variable(k) != "" {
			return nil, errors.New("ui: operator context required")
		}
	}
	home := o.variable("TALOS_HOME")
	if home == "" && o.variable("HOME") != "" {
		home = filepath.Join(o.variable("HOME"), ".talos")
	}
	if !filepath.IsAbs(home) {
		return nil, errors.New("ui: no absolute home directory")
	}
	return acquireUI(ctx, home, requested, o.Service)
}

func (o Options) announce(out io.Writer, host, bootstrap string) error {
	// Service stdout may be forwarded to a shared journal. Bookmarks are
	// recovered by a local operator through the owner's private record.
	if o.Service {
		return nil
	}
	verb, path := "ui", "/"
	if o.SettingsPage {
		verb, path = "settings", "/settings"
	}
	link := "http://" + host + path + "?t=" + bootstrap
	if _, err := fmt.Fprintf(out, "%s=%s\n", verb, link); err != nil {
		return err
	}
	if o.OpenURL != nil {
		o.OpenURL(link)
	}
	return nil
}

func (d *dashboard) shutdown(w http.ResponseWriter, r *http.Request) {
	if d.owner == nil || d.cancel == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != "POST" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" || r.URL.ForceQuery {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tokens := r.Header.Values("X-Talos-Token")
	csrf := r.Header.Values("X-CSRF-Token")
	cli := len(tokens) == 1 && len(r.Header.Values("Origin")) == 0 && d.bootstrap != "" && subtle.ConstantTimeCompare([]byte(d.bootstrap), []byte(tokens[0])) == 1
	page := len(tokens) == 0 && d.authorized(r) && r.Header.Get("Origin") == "http://"+r.Host && len(csrf) == 1 && d.info.CSRF != "" && subtle.ConstantTimeCompare([]byte(d.info.CSRF), []byte(csrf[0])) == 1
	if !cli && !page {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if err := d.owner.markStopped(); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	d.cancel()
}

var remoteHTML = sync.OnceValue(func() []byte {
	return bytes.Replace(indexHTML, []byte(`<html lang="en">`), []byte(`<html lang="en" data-remote>`), 1)
})

// Called only by the separate, authenticated Access listener. Never route a
// remote request through the operator handler or issue a local credential.
func (d *dashboard) readOnly(w http.ResponseWriter, r *http.Request) {
	privacy(w.Header())
	if r.Method != "GET" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(remoteHTML())
	case "/api/events", "/api/fleet":
		d.stream(w, r)
	case "/api/maps":
		d.listProjects(w)
	default:
		if file, ok := strings.CutPrefix(r.URL.Path, "/map/"); ok && mapFile(file) {
			d.savedProject(w, file)
			return
		}
		slug, ok := strings.CutPrefix(r.URL.Path, "/maps/")
		if !ok || !projectName(slug) {
			w.WriteHeader(404)
			return
		}
		d.projectPage(w, r, slug, true)
	}
}

// Timer reset and expiry take the same lock. A live SSE connection counts
// as activity until it disconnects, not just until it receives its headers.
func (d *dashboard) withIdle(seconds string) (http.Handler, func()) {
	n, err := strconv.Atoi(seconds)
	if err != nil || n <= 0 || len(seconds) > 9 || strconv.Itoa(n) != seconds {
		return d, nil
	}
	interval := time.Duration(n) * time.Second
	var mu sync.Mutex
	var active int
	deadline := time.Now().Add(interval)
	timer := time.AfterFunc(interval, func() {
		mu.Lock()
		defer mu.Unlock()
		if active == 0 && !time.Now().Before(deadline) {
			d.cancel()
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		timer.Stop()
		active++
		mu.Unlock()
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			active--
			if active == 0 {
				deadline = time.Now().Add(interval)
				timer.Reset(interval)
			}
		}()
		d.ServeHTTP(w, r)
	}), func() { mu.Lock(); defer mu.Unlock(); timer.Stop() }
}
