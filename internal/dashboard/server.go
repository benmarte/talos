// Package dashboard serves authenticated local Talos events and settings.
package dashboard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/releasecheck"
	"github.com/benmarte/talos/internal/settings"
)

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
	editor          http.Handler
	projects        projectAccess
	unlisted        *settings.Project // this checkout, when only its remote names it
	info            sessionInfo
	door            *door
	public          publicCache
	runs            control.Store
	stamps          stampCache
	past            pastRuns
	waiting         patience
	owner           *uiOwner
	cancel          context.CancelCauseFunc
	releases        *releasecheck.Checker
	relMu           sync.Mutex
	rel             releaseState
	build           *buildIdentity // nil: the binary's own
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
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	owner, err := opt.acquire(ctx, int(ap.Port()))
	if err != nil {
		return err
	}
	// The running dashboard belongs to this home, but it is not the one asked
	// for: neither its address nor its bookmark answers for another port.
	if owner != nil && owner.reuse && ap.Port() != 0 && owner.port != int(ap.Port()) {
		defer owner.close()
		if opt.Service {
			fmt.Fprintf(out, "ui: already running on 127.0.0.1:%d, so 127.0.0.1:%d was not opened\n", owner.port, ap.Port())
			return nil
		}
		return fmt.Errorf("this dashboard already runs on 127.0.0.1:%d, not on 127.0.0.1:%d; open it with --port %d, or run talos ui --stop first", owner.port, ap.Port(), owner.port)
	}
	// A local operator launch refreshes this checkout before choosing the
	// bookmark, even for a reused listener. Broken config must remain editable.
	if owner != nil && !owner.stopped && !opt.Service && opt.AllowWrites && (!owner.reuse || owner.writable) {
		opt.refreshCheckout(ctx)
	}
	address := net.TCPAddrFromAddrPort(ap)
	if owner != nil {
		defer owner.close()
		if owner.stopped {
			fmt.Fprintln(out, "ui: stopped by the user; run talos ui to start it")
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
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("127.0.0.1:%d is already in use, and no other port was opened; stop the program that has it, or choose a port with --port or dashboard.port", address.Port)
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
			opt.Env = append(opt.Env, "TALOS_SETTINGS_IDLE_S=")
		}
		if err := owner.publish(remotePort); err != nil {
			return err
		}
		d.bootstrap = owner.bootstrap
	} else {
		d.bootstrap = token()
	}
	if state, err := d.door.store.State(); err != nil {
		if opt.Warn != nil && !opt.Service {
			fmt.Fprintln(out, "ui: the dashboard answers on this machine only:", err)
		}
	} else if state.Config.URL != "" {
		opt.Env = append(opt.Env, "TALOS_SETTINGS_IDLE_S=")
	}
	if d.unlisted != nil {
		opt.repair = "/project/" + d.unlisted.Slug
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
		// A signed assertion of a trusted proxy can take half of this.
		MaxHeaderBytes: 32 << 10,
	}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if cause := context.Cause(ctx); cause == errStopped || cause == errIdle {
			defer fmt.Fprintf(out, "settings: closed reason=%s\n", cause)
		}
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
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
}

// refuse answers an address that a person may have opened, or a form they sent,
// with the plain words v0.29.0 has. Without a body the browser shows an error
// page of its own, which says nothing about this server.
func refuse(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	io.WriteString(w, strings.ToLower(http.StatusText(status))+"\n")
}

func (d *dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if draws(r) {
		d.inTime(d.reader(r), w, r, d.serve)
		return
	}
	d.serve(w, r)
}

func (d *dashboard) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	privacy(h)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().IsLoopback() {
		refuse(w, http.StatusForbidden)
		return
	}
	if r.Host != d.host && r.Host != d.localhost {
		if at, state := d.door.away(r); at != nil {
			d.serveAway(w, r, at, state)
			return
		}
		refuse(w, http.StatusForbidden)
		return
	}
	// From here on it is the address of this machine's own browser. The key and
	// the cookie decide, and a request that a proxy passed on is none of its.
	origins := r.Header.Values("Origin")
	if relayed(r.Header) || len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+r.Host) {
		refuse(w, http.StatusForbidden)
		return
	}
	if rt := findRoute(r.URL.Path); rt == nil || !rt.local {
		d.unknown(w, r)
		return
	}
	if r.URL.Path == "/local" {
		d.localKey(w, r)
		return
	}
	if r.URL.Path == "/shutdown" {
		d.shutdown(w, r)
		return
	}
	if !d.info.Writable && editorRoute(r.URL.Path) {
		// A read-only dashboard has no editor: not a disabled one, none.
		if r.Method == http.MethodGet && d.authorized(r) {
			refuse(w, http.StatusNotFound)
		} else {
			d.refuseLocal(w, r)
		}
		return
	}
	switch r.URL.Path {
	case "/add", "/forget", "/choose-folder", "/api/projects/add", "/api/projects/forget", "/api/projects/choose":
		d.changeProjects(w, r)
		return
	case "/save", "/link", "/profile", "/json/check", "/json/move":
		d.editor.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/stop-lane" {
		d.stopLane(w, r)
		return
	}
	if r.URL.Path == "/release/dismiss" {
		d.dismissRelease(w, r)
		return
	}
	if rt := findRoute(r.URL.Path); rt.post { // the changes of the page Access
		d.peopleRoute(w, r)
		return
	}
	if d.settings != nil && strings.HasPrefix(r.URL.Path, "/api/settings/") {
		d.settings.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodGet && (r.Method != http.MethodHead || strings.HasPrefix(r.URL.Path, "/api/")) {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.ForceQuery || r.URL.RawQuery != "" && (r.URL.Query().Has("t") || !pageQuery(r.URL.Path)) {
		// Accept exactly the printed query, never a token on the stream or
		// mixed with other parameters. Do not reflect the request URL.
		value, ok := strings.CutPrefix(r.URL.RawQuery, "t=")
		slug, isMap := strings.CutPrefix(r.URL.Path, "/maps/")
		file, saved := strings.CutPrefix(r.URL.Path, "/map/")
		project, isProject := strings.CutPrefix(r.URL.Path, "/project/")
		if (r.URL.Path != "/" && r.URL.Path != "/global" && !(isProject && projectName(project)) && !(isMap && projectName(slug)) && !(saved && mapFile(file))) || !ok || d.bootstrap == "" || subtle.ConstantTimeCompare([]byte(value), []byte(d.bootstrap)) != 1 {
			d.refuseLocal(w, r)
			return
		}
		if d.exposed() {
			d.keyPage(w)
			return
		}
		d.setLocalCookie(w)
		h.Set("Location", r.URL.EscapedPath())
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if !d.authorized(r) {
		if !d.localPublic(w, r) {
			d.refuseLocal(w, r)
		}
		return
	}
	if historyRoute(r.URL.Path) {
		d.serveHistory(w, r)
		return
	}
	if d.publicPage(w, r, false) || d.peopleRoute(w, r) {
		return
	}
	switch r.URL.Path {
	case "/global", "/json":
		d.editorPage(w, r)
	case "/picker":
		d.searchPicker(w, r)
	case "/api/projects":
		d.listProjects(w, r)
	case "/api/runs":
		d.visibleRuns(w)
	case "/api/session":
		d.aboutSession(w, r)
	case "/api/events", "/api/fleet":
		d.stream(w, r)
	default:
		if slug, ok := strings.CutPrefix(r.URL.Path, "/api/events/"); ok {
			path, err := d.projectLog(r.Context(), slug)
			if err != nil {
				w.WriteHeader(404)
				return
			}
			d.streamFrom(w, r, path, nil, false)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/project/") || strings.HasPrefix(r.URL.Path, "/agent/") {
			d.editorPage(w, r)
			return
		}
		if slug, ok := strings.CutPrefix(r.URL.Path, "/maps/"); ok {
			d.projectPage(w, r, slug, false)
			return
		}
		refuse(w, http.StatusNotFound)
	}
}

// editorRoute lists every address that shows or changes settings, the project
// list or a run. /shutdown is not one: talos ui --stop has its own credential.
func editorRoute(path string) bool {
	switch path {
	case "/global", "/json", "/json/check", "/json/move", "/save", "/link", "/profile", "/picker",
		"/add", "/forget", "/choose-folder", "/api/projects/add", "/api/projects/forget", "/api/projects/choose",
		"/stop-lane", "/release/dismiss", "/api/runs", "/access":
		return true
	}
	for _, prefix := range []string{"/project/", "/agent/", "/api/settings/", "/access/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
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
	d.streamFrom(w, r, d.logPath, nil, false)
}

func (d *dashboard) aboutSession(w http.ResponseWriter, r *http.Request) {
	info := d.info
	info.CSRF = d.csrf(r)
	if !info.Writable {
		info.CSRF = ""
	}
	answerJSON(w, info)
}

// streamFrom sends until the reader leaves or the server stops. With remote, the
// sign-in of somebody who is not at this machine, it also ends when that is over.
// plain leaves out the names that the read-only pages leave out.
func (d *dashboard) streamFrom(w http.ResponseWriter, r *http.Request, path string, remote lease, plain bool) {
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
		snapshots, unsubscribe := d.fleet.join(plain)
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
	var end <-chan time.Time
	if remote != nil {
		end = remote.end()
	}
	// Whatever woke the loop, nothing is written once the sign-in is over.
	over := func() bool { return remote != nil && remote.over() }
	var err error
	var last []byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-end:
			if over() {
				return
			}
			end = remote.end()
			continue
		case <-heartbeat.C:
			if over() || rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			_, err = io.WriteString(w, ": keepalive\n\n")
		case snapshot := <-fleet:
			if over() || rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			if visitOf(r).limited() {
				if snapshot = d.fleetFrame(r, snapshot); bytes.Equal(snapshot, last) {
					rc.SetWriteDeadline(time.Time{})
					continue
				}
				last = snapshot
			}
			_, err = w.Write(snapshot)
		case update, ok := <-updates:
			if !ok || over() || rc.SetWriteDeadline(time.Now().Add(writeTimeout)) != nil {
				return
			}
			if plain {
				update.Event = remoteEvent(update.Event)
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

// remoteEvent leaves out what the remote pages do not show either: which program,
// model and profile a stage runs with. The issue and the stage stay.
func remoteEvent(event events.Event) events.Event {
	out := maps.Clone(event)
	for _, name := range []string{"runner", "model", "profile"} {
		delete(out, name)
	}
	return out
}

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
