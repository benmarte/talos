package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type remoteConfig struct {
	port             int
	issuer, audience string
	emails           map[string]bool
	certs            *url.URL
}

var accessTeam = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Both the user file and an optional offline JWKS establish trust. Check the
// open descriptor, not just the pathname, and never block on a substituted FIFO.
func trustedRemoteFile(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Size() > limit {
		return nil, errors.New("untrusted or oversized file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("cannot read stable file")
	}
	return data, nil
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
		return nil, errors.New("dashboard.remote: cannot trust user configuration")
	}
	var user map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&user) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("dashboard.remote: invalid user configuration")
	}
	section, _ := user["dashboard"].(map[string]any)
	if section["remote"] == nil {
		return nil, nil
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
		return nil, errors.New("dashboard.remote.port must differ from dashboard.port")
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
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		!(u.Scheme == "https" && u.Hostname() != "" || strings.HasPrefix(endpoint, "file:///") && u.Host == "" && filepath.IsAbs(u.Path) && u.RawQuery == "" && !u.ForceQuery) {
		return nil, errors.New("dashboard.remote.certs_url must be an https:// or file:// URL")
	}
	cfg.certs = u
	return cfg, nil
}

func (g *accessGate) protect(readOnly http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privacy(w.Header())
		if !g.authorized(r.Context(), r.Header.Values("Cf-Access-Jwt-Assertion")) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/", "/api/events", "/api/fleet", "/api/maps":
		default:
			name, saved := strings.CutPrefix(r.URL.Path, "/map/")
			slug, registered := strings.CutPrefix(r.URL.Path, "/maps/")
			if !(saved && mapFile(name) || registered && projectName(slug)) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		// Neither the assertion nor any browser or local credentials travel
		// beyond the gate. Keep the original writer for stream deadlines.
		req := r.WithContext(r.Context())
		req.Header = nil
		readOnly.ServeHTTP(w, req)
	})
}

func startRemote(ctx context.Context, opt Options, localPort int, readOnly http.Handler) (int, func(), error) {
	cfg, err := loadRemote(opt, localPort)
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
