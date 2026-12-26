// Package dashboard serves the local, read-only Talos event stream.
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
	"strings"
	"time"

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
}

func token() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Serve prints the local bootstrap URL once and serves until ctx is canceled.
// Port zero selects an available port. Neither credential is persisted.
func Serve(ctx context.Context, addr string, logPath string, out io.Writer) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || ap.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
		return errors.New("dashboard requires 127.0.0.1:port")
	}
	if ctx.Err() != nil {
		return nil
	}
	ln, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(ap))
	if err != nil {
		return err
	}
	host := ln.Addr().String()
	_, port, _ := net.SplitHostPort(host)
	d := &dashboard{
		host: host, localhost: "localhost:" + port, logPath: logPath,
		bootstrap: token(), session: token(),
	}
	if _, err := fmt.Fprintf(out, "ui=http://%s/?t=%s\n", host, d.bootstrap); err != nil {
		ln.Close()
		return err
	}

	srv := &http.Server{
		Handler:           d,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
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

func (d *dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")

	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	origins := r.Header.Values("Origin")
	if err != nil || !peer.Addr().IsLoopback() || (r.Host != d.host && r.Host != d.localhost) ||
		len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+r.Host) {
		w.WriteHeader(http.StatusForbidden)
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
		if r.URL.Path != "/" || !ok || subtle.ConstantTimeCompare([]byte(value), []byte(d.bootstrap)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: d.session, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		h.Set("Location", "/")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	cookie, err := r.Cookie(cookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(d.session)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	case "/api/events", "/api/fleet":
		d.stream(w, r)
	default:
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
	} else {
		watch, err := events.Watch(ctx, d.logPath, after)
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
