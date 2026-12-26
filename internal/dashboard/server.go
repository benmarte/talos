// Package dashboard serves authenticated local Talos events and settings.
package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
)

//go:embed index.html
var indexHTML []byte

const (
	cookieName   = "talos_settings"
	writeTimeout = 5 * time.Second
)

type dashboard struct {
	host, localhost string
	bootstrap       string
	session         string
	logPath         string
	fleet           fleetFeed
	settings        http.Handler
	projects        projectAccess
	info            sessionInfo
	runs            control.Store
	owner           *uiOwner
	cancel          context.CancelFunc
}

func token() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Serve prints the local bootstrap URL once and serves until ctx is canceled.
// A managed server publishes only its bootstrap token. Sessions are transient.
func Serve(ctx context.Context, addr string, logPath string, out io.Writer, opt Options) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || ap.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
		return errors.New("dashboard requires 127.0.0.1:port")
	}
	if ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	owner, err := opt.acquire(ctx, int(ap.Port()))
	if err != nil {
		return err
	}
	address := net.TCPAddrFromAddrPort(ap)
	if owner != nil {
		defer owner.close()
		if owner.stopped {
			return nil
		}
		if owner.reuse {
			if opt.Service {
				return nil
			}
			if owner.writable != opt.AllowWrites {
				return errors.New("dashboard already running with different edit permissions; use talos ui --stop before changing mode")
			}
			return opt.announce(out, "127.0.0.1:"+strconv.Itoa(owner.port), owner.bootstrap)
		}
		address.Port = owner.port
	}
	ln, err := net.ListenTCP("tcp4", address)
	if err != nil && ap.Port() == 0 && address.Port != 0 {
		address.Port = 0
		ln, err = net.ListenTCP("tcp4", address)
	}
	if err != nil {
		return err
	}
	defer ln.Close()
	host := ln.Addr().String()
	_, port, _ := net.SplitHostPort(host)
	d := &dashboard{
		host: host, localhost: "localhost:" + port, logPath: logPath,
		session: token(), owner: owner, cancel: cancel,
	}
	if err := d.initSettings(ctx, opt); err != nil {
		ln.Close()
		return err
	}
	if owner != nil {
		owner.port, owner.writable = ln.Addr().(*net.TCPAddr).Port, opt.AllowWrites
		remotePort, closeRemote, err := startRemote(ctx, opt, owner.port, http.HandlerFunc(d.readOnly))
		if err != nil {
			return err
		}
		if closeRemote != nil {
			defer closeRemote()
		}
		if err := owner.publish(remotePort); err != nil {
			return err
		}
		d.bootstrap = owner.bootstrap
	} else {
		d.bootstrap = token()
	}
	if err := opt.announce(out, host, d.bootstrap); err != nil {
		return err
	}
	handler, stopIdle := d.withIdle(opt.variable("TALOS_SETTINGS_IDLE_S"))
	if stopIdle != nil {
		defer stopIdle()
	}
	srv := &http.Server{
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// BaseContext also cancels idle streams. Force-close slow peers if
		// they cannot drain before the shutdown deadline.
		drain, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := srv.Shutdown(drain); err != nil {
			return srv.Close()
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func privacy(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")

}

func (d *dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	privacy(h)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	origins := r.Header.Values("Origin")
	if err != nil || !peer.Addr().IsLoopback() || (r.Host != d.host && r.Host != d.localhost) ||
		len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+r.Host) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.URL.Path == "/shutdown" {
		d.shutdown(w, r)
		return
	}
	if r.URL.Path == "/api/projects/add" || r.URL.Path == "/api/projects/forget" || r.URL.Path == "/api/projects/choose" {
		d.changeProjects(w, r)
		return
	}
	if r.URL.Path == "/stop-lane" {
		d.stopLane(w, r)
		return
	}
	if d.settings != nil && strings.HasPrefix(r.URL.Path, "/api/settings/") {
		d.settings.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodGet {
		h.Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		// Accept exactly the printed query, never a token on the stream or
		// mixed with other parameters. Do not reflect the request URL.
		value, ok := strings.CutPrefix(r.URL.RawQuery, "t=")
		slug, isMap := strings.CutPrefix(r.URL.Path, "/maps/")
		file, saved := strings.CutPrefix(r.URL.Path, "/map/")
		if (r.URL.Path != "/" && r.URL.Path != "/settings" && !(isMap && projectName(slug)) && !(saved && mapFile(file))) || !ok || d.bootstrap == "" || subtle.ConstantTimeCompare([]byte(value), []byte(d.bootstrap)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: d.session, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		h.Set("Location", r.URL.EscapedPath())
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if !d.authorized(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	case "/settings":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(settingsHTML)
	case "/api/projects":
		d.listProjects(w)
	case "/api/runs":
		d.visibleRuns(w)
	case "/api/session":
		h.Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(d.info)
	case "/api/events", "/api/fleet":
		d.stream(w, r)
	default:
		if slug, ok := strings.CutPrefix(r.URL.Path, "/api/events/"); ok {
			path, err := d.projectLog(r.Context(), slug)
			if err != nil {
				w.WriteHeader(404)
				return
			}
			d.streamFrom(w, r, path)
			return
		}
		// Previously printed project bookmarks name a saved file, not a
		// slug. Resolve through the private registry, never a path join.
		if file, ok := strings.CutPrefix(r.URL.Path, "/map/"); ok && mapFile(file) {
			d.savedProject(w, file)
			return
		}
		if slug, ok := strings.CutPrefix(r.URL.Path, "/maps/"); ok {
			d.projectPage(w, r, slug, false)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

// The watcher owns cursor semantics. The transport only accepts bounded,
// visible ASCII; in particular, an ID cannot introduce another SSE field.
func validCursor(id string) bool {
	if len(id) > 256 {
		return false
	}
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

func (d *dashboard) stream(w http.ResponseWriter, r *http.Request) {
	d.streamFrom(w, r, d.logPath)
}

func (d *dashboard) streamFrom(w http.ResponseWriter, r *http.Request, path string) {
	after := r.Header.Get("Last-Event-ID")
	if len(r.Header.Values("Last-Event-ID")) > 1 || !validCursor(after) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var updates <-chan events.Update
	var fleet <-chan []byte
	if r.URL.Path == "/api/fleet" {
		snapshots, unsubscribe := d.fleet.subscribe()
		if snapshots == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer unsubscribe()
		fleet = snapshots
	} else if path != "" {
		watch, err := events.Watch(ctx, path, after)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		updates = watch
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	rc := http.NewResponseController(w)
	if rc.Flush() != nil || rc.SetWriteDeadline(time.Time{}) != nil {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	var err error
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			_, err = io.WriteString(w, ": keepalive\n\n")
		case snapshot := <-fleet:
			if rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			_, err = w.Write(snapshot)
		case update, ok := <-updates:
			if !ok || rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			err = writeUpdate(w, update)
		}
		if err != nil || rc.Flush() != nil || rc.SetWriteDeadline(time.Time{}) != nil {
			return
		}
	}
}

func writeUpdate(w io.Writer, update events.Update) error {
	if !validCursor(update.ID) || (!update.Reset && update.ID == "") {
		return errors.New("invalid event cursor")
	}
	kind := "stage"
	if update.Reset {
		// An empty id field clears EventSource's previous resume cursor.
		kind = "reset"
	}
	data, err := json.Marshal(publicEvent(update.Event))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", update.ID, kind, data)
	return err
}

var (
	label      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,47}$`)
	identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	slug       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)+$`)
	model      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*(/[A-Za-z0-9][A-Za-z0-9._+-]*)*(:[A-Za-z0-9._+-]+)?$`)
	credential = regexp.MustCompile(`(?i)(^|[./_:+-])(gh[pousr]_|github_pat_|glpat-|sk-|xox[baprs]-|AKIA|ASIA[A-Z0-9]{16}|AIza|nsec1|eyJ[a-z0-9_-]+\.|env:)|[A-Za-z0-9]{40}`)
)

// Treat even allowed fields as untrusted: never forward nested values, free
// text, file paths, URLs or credential-shaped identifiers from the journal.
func publicEvent(event events.Event) events.Event {
	out := make(events.Event)
	for key, value := range event {
		s, _ := value.(string)
		if len(s) > 128 {
			continue
		}
		switch key {
		case "issue", "pr", "duration_s", "tokens", "attempt":
			switch n := value.(type) {
			case nil, int, int64, float64:
				out[key] = n
			case json.Number:
				if _, err := n.Float64(); err == nil {
					out[key] = n
				}
			}
			continue
		case "ts":
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				continue
			}
		case "event", "stage", "role", "verdict", "runner":
			if !label.MatchString(s) {
				continue
			}
		case "run_id", "dispatch_id":
			if !identifier.MatchString(s) {
				continue
			}
		case "repo":
			if !slug.MatchString(s) {
				continue
			}
		case "model":
			if !model.MatchString(s) {
				continue
			}
		default:
			continue
		}
		if !credential.MatchString(s) {
			out[key] = s
		}
	}
	return out
}
