package dashboard

import (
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

func (o Options) operator() error {
	// A stage must not recover an operator's live bootstrap token, even if
	// it asks for a read-only UI.
	if o.variable("TALOS_RESULT_READONLY") == "1" {
		return errors.New("reason=result-readonly")
	}
	for _, entry:=range o.Env {
		key,value,_:=strings.Cut(entry,"=")
		switch key{
		case "TALOS_RUN_PID","TALOS_RUN_STARTED","TALOS_RUN_POLICY","TALOS_RUN_SEAL","TALOS_RUN_PROJECT","TALOS_RUN_BASE_BLOB","TALOS_RUN_DRAFT","TALOS_DISPATCH_ID","TALOS_ROLE","TALOS_RESULT_CONTEXT","TALOS_LANE_STOP","TALOS_DETACHED":
			if o.AllowWrites || value!="" {return errors.New("ui: operator context required")}
		}
	}
	return nil
}

func (o Options) acquire(ctx context.Context, requested int) (*uiOwner, error) {
	if !o.Managed {
		return nil, nil
	}
	if err:=o.operator();err!=nil{return nil,err}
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
	verb,path:=o.startPage()
	link := "http://" + host + path + "?t=" + bootstrap
	if _, err := fmt.Fprintf(out, "%s=%s\n", verb, link); err != nil {
		return err
	}
	if o.OpenURL != nil {
		o.OpenURL(link)
	}
	return nil
}

var (
	errStopped=errors.New("stopped")
	errIdle=errors.New("idle")
)

func (d *dashboard) shutdown(w http.ResponseWriter, r *http.Request) {
	if d.owner == nil || d.cancel == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != "POST" || r.ContentLength < 0 || r.ContentLength>256 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" || r.URL.ForceQuery {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tokens := r.Header.Values("X-Talos-Token")
	csrf := r.Header.Values("X-CSRF-Token")
	if r.ContentLength!=0 {
		if len(csrf)!=0||len(tokens)!=0||r.Header.Get("Content-Type")!="application/x-www-form-urlencoded"||r.ParseForm()!=nil||len(r.PostForm)!=1 {refuse(w,403);return}
		csrf=r.PostForm["csrf_token"]
	}
	cli := d.local(r) && len(tokens) == 1 && len(r.Header.Values("Origin")) == 0 && d.bootstrap != "" && subtle.ConstantTimeCompare([]byte(d.bootstrap), []byte(tokens[0])) == 1
	page := d.info.Writable && len(tokens) == 0 && d.authorized(r) && r.Header.Get("Origin") == d.origin(r) && sameToken(csrf, d.csrf(r))
	if !cli && !page {
		refuse(w, http.StatusForbidden)
		return
	}
	if err := d.owner.markStopped(); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if page {
		w.Header().Set("Content-Type","text/html; charset=utf-8")
		io.WriteString(w,`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Talos dashboard</title></head><body><p>Dashboard turned off. Start it again with talos ui.</p></body></html>`)
	} else {io.WriteString(w,"stopped\n")}
	d.cancel(errStopped)
}

// Called only by the separate, authenticated Access listener. Never route a
// remote request through the operator handler or issue a local credential.
func (d *dashboard) readOnly(w http.ResponseWriter, r *http.Request) {
	if draws(r) {
		d.inTime("older port", w, r, d.serveReadOnly)
		return
	}
	d.serveReadOnly(w, r)
}

func (d *dashboard) serveReadOnly(w http.ResponseWriter, r *http.Request) {
	privacy(w.Header())
	if r.Method != "GET" || !remoteQuery(r) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if d.publicPage(w,r,true){return}
	switch r.URL.Path {
	case "/api/events", "/api/fleet":
		// Without the gate's word on how long, there is no stream.
		who, _ := r.Context().Value(signInKey{}).(*signIn)
		if who == nil || who.over() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		d.streamFrom(w, r, d.logPath, who, true)
	case "/api/maps":
		d.listProjects(w, r)
	default:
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
			d.cancel(errIdle)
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
