package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/edge"
)

type remoteConfig struct {
	port             int
	issuer, audience string
	emails           map[string]bool
	certs            *url.URL
	edge             *edge.Config // nil for Cloudflare Access
}

// errUserFile is a user file that names no remote listener because it cannot be
// read at all, not one that names a bad listener.
var errUserFile = errors.New("user configuration")

var accessTeam = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Both the user file and an optional offline JWKS establish trust.
func trustedRemoteFile(path string, limit int64) ([]byte, error) {
	return edge.ReadOwned(path, limit, 0022)
}

// Do not consult merged settings: checkout, profile and projects.* values
// cannot select a listener, issuer, allowlist or key source.
func loadRemote(opt Options, localPort int) (*remoteConfig, error) {
	home := opt.variable("TALOS_HOME")
	if home == "" {
		home = filepath.Join(opt.variable("HOME"), ".talos")
	}
	if !filepath.IsAbs(home) {
		return nil, errors.New("dashboard.remote requires an absolute user home")
	}
	data, err := trustedRemoteFile(filepath.Join(home, "talos.pipeline.json"), 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("dashboard.remote: cannot trust %w", errUserFile)
	}
	var user map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&user) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("dashboard.remote: invalid %w", errUserFile)
	}
	section, _ := user["dashboard"].(map[string]any)
	if section["remote"] == nil {
		return nil, nil
	}
	// Who may read these pages cannot depend on which of two equal keys wins.
	exact, err := edge.Dashboard(data)
	var trusted edge.Object
	if err == nil {
		err = json.Unmarshal(exact["remote"], &trusted)
	}
	if _, mapping := section["remote"].(map[string]any); mapping && err != nil {
		return nil, errors.New("dashboard.remote is ambiguous: a key is there twice")
	}
	if edge.IsEdge(trusted) {
		c, err := edge.Parse(trusted, localPort)
		if err != nil {
			return nil, err
		}
		cfg := &remoteConfig{port: c.Port, issuer: c.Issuer, audience: c.Audience, certs: c.Keys, emails: make(map[string]bool, len(c.Emails)), edge: c}
		for _, email := range c.Emails {
			cfg.emails[strings.ToLower(email)] = true
		}
		return cfg, nil
	}
	remote, ok := section["remote"].(map[string]any)
	if !ok {
		return nil, errors.New("dashboard.remote must be a mapping")
	}
	n, _ := remote["port"].(json.Number)
	port, err := n.Int64()
	if err != nil || port < 1024 || port > 65535 {
		return nil, errors.New("dashboard.remote.port must be an integer 1024-65535")
	}
	if int(port) == localPort {
		return nil, edge.SamePort(localPort)
	}
	team, _ := remote["team"].(string)
	if !accessTeam.MatchString(team) {
		return nil, errors.New("dashboard.remote.team must be the Access team name")
	}
	aud, _ := remote["aud"].(string)
	if strings.TrimSpace(aud) == "" {
		return nil, errors.New("dashboard.remote.aud must be the Access application's AUD tag")
	}
	emails, _ := remote["emails"].([]any)
	badEmails := errors.New("dashboard.remote.emails must be a non-empty list of addresses")
	if len(emails) == 0 {
		return nil, badEmails
	}
	cfg := &remoteConfig{port: int(port), issuer: "https://" + team + ".cloudflareaccess.com", audience: strings.TrimSpace(aud), emails: make(map[string]bool, len(emails))}
	for _, raw := range emails {
		email, _ := raw.(string)
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			return nil, badEmails
		}
		cfg.emails[email] = true
	}
	endpoint := cfg.issuer + "/cdn-cgi/access/certs"
	if raw, exists := remote["certs_url"]; exists {
		endpoint, _ = raw.(string)
	}
	if cfg.certs, err = edge.KeySource(endpoint); err != nil {
		return nil, err
	}
	return cfg, nil
}

// credentials names the one place a request may carry its assertion. A forwarded
// address, host or email is never consulted, and local cookies mean nothing here.
func (g *accessGate) credentials(h http.Header) []string {
	if g.cfg.edge == nil {
		return h.Values(edge.CloudflareHeader)
	}
	return []string{g.cfg.edge.Assertion(h)}
}

func (g *accessGate) protect(readOnly http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privacy(w.Header())
		who := g.signIn(r.Context(), g.credentials(r.Header))
		if who == nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/" && r.URL.RawQuery == staleMark && !r.URL.ForceQuery && r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
			// Signed in, whatever Cloudflare's mark says: the clean address.
			w.Header().Set("Location", "/")
			w.WriteHeader(http.StatusSeeOther)
			return
		}
		if !remoteQuery(r) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/", "/api/events", "/api/fleet", "/api/maps", "/changed", "/alive", "/style.css", "/favicon.svg", "/ui.js", "/app.js", "/menus.js", "/live.js":
		default:
			name, saved := strings.CutPrefix(r.URL.Path, "/map/")
			slug, registered := strings.CutPrefix(r.URL.Path, "/maps/")
			if !(saved && mapFile(name) || registered && projectName(slug)) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		// Neither the assertion nor any browser or local credentials travel
		// beyond the gate, only the time at which the assertion ends. Keep the
		// original writer for stream deadlines.
		req := r.WithContext(context.WithValue(r.Context(), signInKey{}, who))
		req.Header = nil
		readOnly.ServeHTTP(w, req)
	})
}

func startRemote(ctx context.Context, opt Options, localPort int, readOnly http.Handler) (int, func(), error) {
	cfg, err := loadRemote(opt, localPort)
	// The local pages are where the operator repairs that file, and they say
	// what is wrong with it. Nothing is served beyond this machine meanwhile.
	if errors.Is(err, errUserFile) {
		return 0, nil, nil
	}
	if err != nil || cfg == nil {
		return 0, nil, err
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.port})
	if err != nil {
		return 0, nil, errors.New("dashboard.remote.port: cannot bind loopback listener")
	}
	gate := newAccessGate(cfg)
	srv := &http.Server{
		Handler: gate.protect(readOnly), BaseContext: func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: accessTimeout + writeTimeout, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 32 << 10, DisableGeneralOptionsHandler: true,
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	done := make(chan struct{})
	go func() { defer close(done); srv.Serve(ln) }()
	return cfg.port, func() { stop(); srv.Close(); <-done; gate.client.CloseIdleConnections() }, nil
}
