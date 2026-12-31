package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/access"
)

const (
	id        = "0f1e2d3c-aaaa-bbbb-cccc-111122223333"
	bootstrap = "0123456789abcdef0123456789abcdef"
	session   = "abcdef0123456789abcdef0123456789"
	liveUI    = `{"pid":42,"port":7410,"remote_port":7411,"token":"` + bootstrap + `"}`
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func get(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fixture(t *testing.T) (*operator, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	buf := new(bytes.Buffer)
	op := &operator{home: home, root: filepath.Join(home, ".talos"), out: buf, errOut: buf,
		lookup: func(string) (string, error) { return "/bin/cloudflared", nil },
		alive:  func(pid int) bool { return pid == 42 },
		cloud: func(context.Context, string, ...string) ([]byte, error) {
			t.Fatal("unexpected cloudflared call")
			return nil, nil
		},
		http: transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected HTTP request"); return nil, nil }),
	}
	for _, dir := range []string{op.root, op.cfDir()} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return op, buf
}

func TestSetupAndRetryRemove(t *testing.T) {
	op, buf := fixture(t)
	put(t, op.userPath(), `{"dashboard":{"port":8300,"autostart":false}}`)
	put(t, op.configPath(), "old: true\n")
	var calls []string
	created, busy := false, true
	op.cloud = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		calls = append(calls, call)
		switch call {
		case "login":
			put(t, filepath.Join(op.cfDir(), "cert.pem"), "")
		case "list --output json":
			if !created {
				return []byte("[]"), nil
			}
			return []byte(`[{"id":"` + id + `","name":"talos-dash"}]`), nil
		case "create talos-dash":
			created = true
			put(t, filepath.Join(op.cfDir(), id+".json"), "{}")
		case "route dns talos-dash dash.example.com":
		case "delete " + id:
			if busy {
				return nil, errors.New("busy")
			}
		default:
			t.Fatalf("unexpected effect: %q", call)
		}
		return nil, nil
	}
	run := func(want int, args ...string) {
		t.Helper()
		buf.Reset()
		if got := op.run(t.Context(), append([]string{"tunnel"}, args...)); got != want {
			t.Fatalf("%q: status %d: %s", args, got, buf)
		}
	}
	run(0, "setup", "dash.example.com", "--team", "acme", "--aud", "tag", "--email", "me@example.com", "--email", "two@example.com")
	if !slices.Equal(calls, []string{"login", "list --output json", "create talos-dash", "list --output json", "route dns talos-dash dash.example.com"}) || !strings.Contains(buf.String(), "cloudflared service install") {
		t.Fatalf("%v: %s", calls, buf)
	}
	backups, err := filepath.Glob(op.configPath() + ".bak-*")
	if err != nil || len(backups) != 1 || get(t, backups[0]) != "old: true\n" {
		t.Fatalf("backup: %v %v", backups, err)
	}
	cfg := get(t, op.configPath())
	if !strings.Contains(cfg, "service: http://127.0.0.1:8300") || !strings.HasSuffix(cfg, "  - service: http_status:404\n") {
		t.Fatal(cfg)
	}
	dash, port, err := dashboardConfig([]byte(get(t, op.userPath())))
	if err != nil || port != 8300 || string(dash["autostart"]) != "false" {
		t.Fatalf("dashboard: %v %d %v", dash, port, err)
	}
	// One port: no second listener, and people who may look and change nothing.
	state, err := op.access().State()
	if err != nil || dash.Has("remote") || state.Config.URL != "https://dash.example.com" || state.Config.Public.Enabled ||
		state.Config.Trusted == nil || *state.Config.Trusted != (access.Trusted{Only: true, Team: "acme", Audience: "tag"}) {
		t.Fatalf("access: %+v %v", state, err)
	}
	for _, email := range []string{"me@example.com", "two@example.com"} {
		if u := state.ByEmail(email); u == nil || u.Role != access.Viewer || u.Password != "" || u.Invite != nil {
			t.Fatalf("%s: %+v", email, u)
		}
	}
	run(0, "configured")
	run(1, "remove")
	if cfg := get(t, op.configPath()); !strings.Contains(cfg, header) || strings.Contains(cfg, "hostname:") || !strings.Contains(cfg, "http_status:404") {
		t.Fatal(cfg)
	}
	run(3, "configured")
	busy = false
	if state, err := op.access().State(); err != nil || state.Config.URL != "" || state.Config.Trusted != nil || len(state.Users) != 2 {
		t.Fatalf("after remove: %+v %v", state, err)
	}
	run(0, "remove")
	if strings.Contains(get(t, op.configPath()), "dash.example.com") || !strings.Contains(buf.String(), "DNS record dash.example.com") || calls[len(calls)-1] != "delete "+id {
		t.Fatalf("retry: %s %v", buf, calls)
	}
}

func TestSetupPreflightNoEffects(t *testing.T) {
	op, buf := fixture(t)
	base := []string{"tunnel", "setup", "dash.example.com", "--team", "acme", "--email", "me@example.com"}
	if got := op.run(t.Context(), base); got != 2 || !strings.Contains(buf.String(), "Zero Trust") {
		t.Fatal(buf.String())
	}
	for _, extra := range [][]string{{"--aud", "tag", "--port", "7410"}, {"--aud", "a\n- b"}, {"--aud", "tag", "--team", "acme.evil"}, {"--aud", "tag", "--email", "bad email"}} {
		if got := op.run(t.Context(), append(base, extra...)); got != 1 {
			t.Fatalf("%v: status %d", extra, got)
		}
	}
	if err := os.Symlink(op.userPath(), op.configPath()); err != nil {
		t.Fatal(err)
	}
	if got := op.run(t.Context(), append(base, "--aud", "tag")); got != 1 {
		t.Fatal("followed a symlink")
	}
	if _, err := os.Stat(op.userPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user settings: %v", err)
	}
	if _, err := os.Stat(op.access().Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("access files: %v", err)
	}
}

func TestDoctorChecksActualSessionAndExactAccessTeam(t *testing.T) {
	op, buf := fixture(t)
	put(t, op.userPath(), `{"dashboard":{"remote":{"port":7411,"team":"acme","aud":"AUD1","emails":["me@example.com"]}}}`)
	put(t, filepath.Join(op.root, "ui.json"), liveUI)
	put(t, op.configPath(), string(renderConfig("talos-dash", "dash.example.com", id, "/private/creds.json", remote{Port: 7411, Team: "acme", Aud: "AUD1"})))
	info := `{"conns":[{"id":"edge"}]}`
	op.cloud = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "info --output json "+id {
			t.Fatal(args)
		}
		return []byte(info), nil
	}
	location := "https://acme.cloudflareaccess.com/cdn-cgi/access/login/dash.example.com"
	write := 403
	op.http = transport(func(req *http.Request) (*http.Response, error) {
		resp := &http.Response{StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("page"))}
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("request has no deadline")
		}
		if req.URL.Host != "127.0.0.1:7410" && (len(req.Cookies()) != 0 || req.URL.RawQuery != "") {
			t.Fatal("credential left the local socket")
		}
		switch req.Method + " " + req.URL.String() {
		case "GET https://dash.example.com/":
			resp.StatusCode = 302
			resp.Header.Set("Location", location)
		case "GET http://127.0.0.1:7411/":
		case "POST http://127.0.0.1:7411/save":
			resp.StatusCode = write
		case "GET http://127.0.0.1:7410/?t=" + bootstrap:
			resp.StatusCode = 303
			resp.Header.Set("Location", "/")
			resp.Header.Set("Set-Cookie", "talos_settings="+session+"; HttpOnly; Path=/")
		case "GET http://127.0.0.1:7410/":
			if req.Header.Get("Cookie") != "talos_settings="+session {
				t.Fatal("wrong session")
			}
			resp.StatusCode = 200
		default:
			t.Fatal("followed an unexpected URL")
		}
		return resp, nil
	})
	check := func(status int, want string) {
		t.Helper()
		buf.Reset()
		if got := op.run(t.Context(), []string{"doctor"}); got != status || !strings.Contains(buf.String(), want) || strings.Contains(buf.String(), session) || strings.Contains(buf.String(), bootstrap) {
			t.Fatalf("doctor status %d: %s", got, buf)
		}
	}
	check(0, "verify public ok\nverify remote-jwt ok\nverify remote-write ok\nverify page ok\nverify ingress ok\nverify connected ok\ndoctor: ok\n")
	for _, location = range []string{"https://wrong.cloudflareaccess.com/", "https://acme.cloudflareaccess.com.evil.org/", "https://evil@acme.cloudflareaccess.com/", "http://acme.cloudflareaccess.com/"} {
		check(1, "verify public FAIL redirect-not-access")
	}
	write = 204
	check(1, "verify remote-write FAIL write-accepted")
	info = `{"conns":null}`
	check(1, "verify connected FAIL not-connected\ndoctor: FAIL")
	info = `{"conns":"connected"}`
	check(1, "verify connected FAIL unreadable")
}

func TestPageNeverForwardsCredentials(t *testing.T) {
	op, _ := fixture(t)
	path := filepath.Join(op.root, "ui.json")
	put(t, path, liveUI)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if got := op.page(t.Context(), 7411); got != "not-running" {
		t.Fatal(got)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if got := op.page(t.Context(), 7410); got != "not-running" {
		t.Fatal(got)
	}
	put(t, path, strings.Replace(liveUI, `"pid":42`, `"pid":43`, 1))
	if got := op.page(t.Context(), 7411); got != "not-running" {
		t.Fatal(got)
	}
	put(t, path, liveUI)
	op.http = transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "127.0.0.1:7410" || req.URL.Query().Get("t") != bootstrap {
			t.Fatal("followed redirect")
		}
		return &http.Response{StatusCode: 303, Body: http.NoBody, Header: http.Header{"Location": {"https://example.com/"}, "Set-Cookie": {"talos_settings=" + session}}}, nil
	})
	if got := op.page(t.Context(), 7411); got != "unexpected-303" {
		t.Fatal(got)
	}
}

func TestIngressBindsAccessToExactRule(t *testing.T) {
	r := remote{Port: 7411, Team: "acme", Aud: "AUD1"}
	cfg := string(renderConfig("talos-dash", "dash.example.com", id, "/private/creds.json", r))
	for _, tc := range []struct{ from, to, want string }{
		{"hostname: dash.example.com", "hostname: dash.example.com.evil", "no-rule"},
		{"required: true", "required: false", "access-not-required"},
		{"originRequest:", "somethingElse:", "access-not-required"},
		{"teamName: acme", "teamName: other", "team-mismatch"},
		{"- AUD1", "- AUD10 # AUD1", "aud-mismatch"},
		{"127.0.0.1:7411", "127.0.0.1:7410", "service-not-remote-port"},
		{"http_status:404", "http_status:200", "no-catch-all"},
	} {
		c, err := parseConfig([]byte(strings.Replace(cfg, tc.from, tc.to, 1)))
		if err != nil || c.ingress(c.publicHost(r), r) != tc.want {
			t.Fatalf("%s: %v %s", tc.to, err, c.ingress(c.publicHost(r), r))
		}
	}
	if _, err := parseConfig([]byte(strings.Replace(cfg, "required: true", "required: true\n        required: false", 1))); err == nil {
		t.Fatal("ambiguous access policy accepted")
	}
}

func TestConcurrentEditRestoresIngress(t *testing.T) {
	op, buf := fixture(t)
	put(t, op.configPath(), "old: true\n")
	put(t, filepath.Join(op.cfDir(), "cert.pem"), "")
	put(t, filepath.Join(op.cfDir(), id+".json"), "{}")
	const edited = `{"dashboard":{"port":8200}}`
	op.cloud = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		switch args[0] {
		case "list":
			return fmt.Appendf(nil, `[{"name":"talos-dash","id":"%s"}]`, id), nil
		case "route":
			put(t, op.userPath(), edited)
			return nil, nil
		}
		t.Fatal(args)
		return nil, nil
	}
	got := op.run(t.Context(), []string{"tunnel", "setup", "dash.example.com", "--team", "acme", "--email", "me@example.com", "--aud", "tag"})
	if got != 1 || !strings.Contains(buf.String(), "changed-on-disk") || get(t, op.userPath()) != edited || get(t, op.configPath()) != "old: true\n" {
		t.Fatalf("status=%d: %s", got, buf)
	}
	if state, err := op.access().State(); err != nil || state.Config.URL != "" {
		t.Fatalf("a failed setup gave the dashboard an address: %+v %v", state, err)
	}
}
