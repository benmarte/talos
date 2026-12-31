package tunnel

import (
	"bufio"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/dashboard"
)

const edgeSection = `{"port":7411,"issuer":"https://id.example.invalid","aud":"talos","emails":["me@example.com"],"certs_url":"file://%s","assertion_header":"Authorization"}`

var setupCommand = []string{"tunnel", "setup", "dash.example.com", "--team", "acme", "--aud", "tag", "--email", "me@example.com"}

// The fixture fails on any call to cloudflared and on any request.
func TestSetupAndRemoveLeaveAnotherEdgeAlone(t *testing.T) {
	op, buf := fixture(t)
	for name, section := range map[string]string{
		"whole":       fmt.Sprintf(edgeSection, "/keys.json"),
		"half":        `{"issuer":"https://id.example.invalid"}`,
		"header only": `{"port":7411,"assertion_header":"Authorization"}`,
		"mixed":       `{"port":7411,"team":"acme","aud":"tag","emails":["me@example.com"],"issuer":"https://id.example.invalid"}`,
	} {
		text := `{"dashboard":{"port":8300,"remote":` + section + `}}`
		put(t, op.userPath(), text)
		buf.Reset()
		if got := op.run(t.Context(), setupCommand); got != 1 || !strings.Contains(buf.String(), "does not replace it") {
			t.Errorf("%s: setup: %d %s", name, got, buf)
		}
		buf.Reset()
		if got := op.run(t.Context(), []string{"tunnel", "remove"}); got != 0 || !strings.Contains(buf.String(), "left dashboard.remote") {
			t.Errorf("%s: remove: %d %s", name, got, buf)
		}
		if get(t, op.userPath()) != text {
			t.Errorf("%s: the section was changed", name)
		}
		if _, err := os.Stat(op.configPath()); !os.IsNotExist(err) {
			t.Errorf("%s: wrote a cloudflared configuration", name)
		}
		want := 1
		if name == "whole" {
			want = 0
		}
		if got := op.run(t.Context(), []string{"tunnel", "configured"}); got != want {
			t.Errorf("%s: configured: %d", name, got)
		}
	}
}

func TestVerifyAnotherEdge(t *testing.T) {
	op, buf := fixture(t)
	keys := filepath.Join(op.home, "keys.json")
	put(t, keys, `{"keys":[]}`)
	put(t, op.userPath(), `{"dashboard":{"remote":`+fmt.Sprintf(edgeSection, keys)+`}}`)
	put(t, filepath.Join(op.root, "ui.json"), liveUI)
	get, post := 403, 403
	op.http = transport(func(r *http.Request) (*http.Response, error) {
		resp := &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("page"))}
		switch r.Method + " " + r.URL.String() {
		case "GET http://127.0.0.1:7411/":
			resp.StatusCode = get
		case "POST http://127.0.0.1:7411/save":
			resp.StatusCode = post
		case "GET http://127.0.0.1:7410/?t=" + bootstrap:
			resp.StatusCode = 303
			resp.Header.Set("Location", "/")
			resp.Header.Set("Set-Cookie", "talos_settings="+session+"; HttpOnly; Path=/")
		case "GET http://127.0.0.1:7410/":
			resp.StatusCode = 200
		default:
			t.Fatalf("asked %s", r.URL.Host)
		}
		return resp, nil
	})
	check := func(status int, want string) {
		t.Helper()
		buf.Reset()
		if got := op.run(t.Context(), []string{"doctor"}); got != status || !strings.Contains(buf.String(), want) || strings.Contains(buf.String(), bootstrap) {
			t.Errorf("doctor %d, want %d and %q: %s", got, status, want, buf)
		}
	}
	check(0, "verify keys ok\nverify remote-jwt ok\nverify remote-write ok\nverify page ok\nverify proxy skipped")
	get = 200
	check(1, "verify remote-jwt FAIL served-without-jwt")
	get, post = 403, 204
	check(1, "verify remote-write FAIL write-accepted")
	post = 403
	if err := os.Chmod(keys, 0644); err != nil {
		t.Fatal(err)
	}
	check(1, "verify keys FAIL unreadable")
	if err := os.Chmod(keys, 0600); err != nil {
		t.Fatal(err)
	}
	put(t, op.configPath(), "ingress:\n  - hostname: old.example.com\n    service: http://localhost:7410\n  - service: http_status:404\n")
	check(1, "verify ingress FAIL editor-exposed")
	put(t, op.configPath(), "ingress:\n  - hostname: old.example.com\n    service: http://localhost:7411\n  - service: http_status:404\n")
	check(0, "doctor: ok")
	put(t, op.userPath(), `{"dashboard":{"remote":{"port":7410,`+strings.TrimPrefix(fmt.Sprintf(edgeSection, keys), `{"port":7411,`)+`}}`)
	check(1, "must differ from dashboard.port (7410 here")
}

func TestNoRuleMayReachTheEditor(t *testing.T) {
	r := remote{Port: 7411, Team: "acme", Aud: "AUD1"}
	cfg := string(renderConfig("talos-dash", "dash.example.com", id, "/private/creds.json", r))
	for service, exposed := range map[string]bool{
		"http://127.0.0.1:7410": true, "http://localhost:7410": true, "HTTP://LOCALHOST:7410": true, "http://[::1]:7410": true, "http://0.0.0.0:7410": true,
		"tcp://127.1.2.3:7410": true, "https://localhost.:7410/": true, "http://2130706433:7410": true, "http://0x7f.1:7410": true, "http://127.0.0.1:9000": true,
		"http://127.0.0.1:7411": false, "http://127.0.0.1:74100": false, "http://192.0.2.4:7410": false, "http://other.example.com:7410": false, "http_status:404": false,
	} {
		// Beside the right rule, under another name.
		text := strings.Replace(cfg, "  - service: http_status:404\n", "  - hostname: other.example.com\n    service: "+service+"\n  - service: http_status:404\n", 1)
		c, err := parseConfig([]byte(text))
		if err != nil {
			t.Fatalf("%s: %v", service, err)
		}
		if got := c.editorRule(7410, 9000); got != exposed {
			t.Errorf("%s: exposed %t", service, got)
		}
	}
}

func TestSetupUsesTheOnePortOnly(t *testing.T) {
	op, buf := fixture(t)
	// A dashboard that runs on a port from its command line, not from the file.
	put(t, filepath.Join(op.root, "ui.json"), strings.Replace(liveUI, `"port":7410,"remote_port":7411`, `"port":9000`, 1))
	for want, extra := range map[string][]string{"--port is gone": {"--port", "7411"}, "the dashboard is running on port 9000": nil} {
		buf.Reset()
		if got := op.run(t.Context(), append(setupCommand[:len(setupCommand):len(setupCommand)], extra...)); got != 1 || !strings.Contains(buf.String(), want) {
			t.Errorf("%v: %d %s", extra, got, buf)
		}
	}
	put(t, op.userPath(), `{"dashboard":{"remote":{"port":7411,"team":"acme","aud":"tag","emails":["me@example.com"]}}}`)
	buf.Reset()
	if got := op.run(t.Context(), setupCommand); got != 1 || !strings.Contains(buf.String(), "talos access migrate") {
		t.Errorf("over the older section: %d %s", got, buf)
	}
	if _, err := os.Stat(op.access().Dir()); !os.IsNotExist(err) {
		t.Error("a refused setup wrote access files")
	}
	// A running dashboard that has not opened the configured older port.
	if got := op.page(t.Context(), 7411); got != "remote-port-not-open" {
		t.Error(got)
	}
}

// A fake cloudflared program. The public name is answered in the test, so nothing
// leaves this machine.
func withCloudflared(t *testing.T, op *operator) {
	t.Helper()
	bin := filepath.Join(op.home, "cloudflared")
	script := `#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$1 $2" in
  "tunnel login") umask 077; : > "$HOME/.cloudflared/cert.pem" ;;
  "tunnel create") umask 077; echo '{}' > "$HOME/.cloudflared/` + id + `.json"; : > "$HOME/created" ;;
  "tunnel list") if [ -e "$HOME/created" ]; then echo '[{"id":"` + id + `","name":"talos-dash"}]'; else echo '[]'; fi ;;
  "tunnel route") ;;
  "tunnel info") echo '{"conns":[{"id":"edge"}]}' ;;
  *) exit 9 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	op.lookup = func(string) (string, error) { return bin, nil }
	op.cloud = op.cloudflared
	op.alive = func(pid int) bool { return pid == os.Getpid() }
	direct := &http.Transport{DisableKeepAlives: true}
	op.http = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return direct.RoundTrip(r)
		}
		if r.URL.String() != "https://dash.example.com/" {
			t.Errorf("asked %s", r.URL.Host)
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://acme.cloudflareaccess.com/login"}}, Body: http.NoBody}, nil
	})
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// signer is an offline key of the trusted service.
func signer(t *testing.T, op *operator) (source string, sign func(email string, life time.Duration) string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	keys := filepath.Join(op.home, "keys.json")
	put(t, keys, `{"keys":[{"kid":"k","kty":"RSA","e":"AQAB","n":"`+b64(key.N.Bytes())+`"}]}`)
	return "file://" + keys, func(email string, life time.Duration) string {
		claims, _ := json.Marshal(map[string]any{"iss": "https://acme.cloudflareaccess.com", "aud": []string{"tag"}, "email": email, "exp": time.Now().Add(life).Unix()})
		signed := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(claims)
		sum := sha256.Sum256([]byte(signed))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		return signed + "." + b64(signature)
	}
}

func serve(t *testing.T, op *operator, port int) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := dashboard.Serve(ctx, fmt.Sprintf("127.0.0.1:%d", port), "", writer, dashboard.Options{Dir: op.home, Managed: true, AllowWrites: true,
			Env: []string{"HOME=" + op.home, "TALOS_HOME=" + op.root, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}})
		writer.CloseWithError(err)
		done <- err
	}()
	if _, err := bufio.NewReader(reader).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, reader)
	return func() { cancel(); <-done }
}

func visit(t *testing.T, method string, port int, host, path, assertion string) (int, string) {
	t.Helper()
	r, _ := http.NewRequestWithContext(t.Context(), method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	r.Host = host
	if assertion != "" {
		r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	}
	res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		return 0, ""
	}
	defer res.Body.Close()
	page, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(page)
}

const oneOK = "verify one-port-read ok\nverify one-port-write ok\nverify one-port-front ok\nverify one-port-other-name ok\nverify page ok\nverify ingress ok\nverify public ok\nverify connected ok\n"

// Setup and verify against a real dashboard and a fake cloudflared program.
func TestTunnelSetupAndVerifyWithARunningDashboard(t *testing.T) {
	op, buf := fixture(t)
	withCloudflared(t, op)
	port := freePort(t)
	put(t, op.userPath(), fmt.Sprintf(`{"agents":{"model":"kept"},"dashboard":{"port":%d}}`, port))
	before := get(t, op.userPath())
	if got := op.run(t.Context(), setupCommand); got != 0 {
		t.Fatalf("setup: %d %s", got, buf)
	}
	if get(t, op.userPath()) != before {
		t.Fatalf("the user file changed: %s", get(t, op.userPath()))
	}
	if text := get(t, op.configPath()); strings.Count(text, "service: http://") != 1 || !strings.Contains(text, fmt.Sprintf("service: http://127.0.0.1:%d\n", port)) {
		t.Fatalf("the tunnel goes elsewhere:\n%s", text)
	}
	source, sign := signer(t, op)
	if err := op.access().Update(func(s *access.State) error { s.Config.Trusted.CertsURL = source; return nil }); err != nil {
		t.Fatal(err)
	}
	defer serve(t, op, port)()
	buf.Reset()
	if got := op.run(t.Context(), []string{"tunnel", "verify"}); got != 0 || buf.String() != oneOK {
		t.Fatalf("verify: %d\n%s", got, buf)
	}
	code, page := visit(t, "GET", port, "dash.example.com", "/", sign("me@example.com", time.Minute))
	if code != 200 || !strings.Contains(page, "MISSION CONTROL") || strings.Contains(page, "/global") || strings.Contains(page, `action="/shutdown"`) {
		t.Errorf("the signed view: HTTP %d", code)
	}
	for _, assertion := range []string{"", sign("me@example.com", -5*time.Minute), sign("other@example.com", time.Minute)} {
		if code, _ := visit(t, "GET", port, "dash.example.com", "/", assertion); code != 403 {
			t.Errorf("not signed in: HTTP %d", code)
		}
	}
	// The same check notices a rule that hides the name, and one to elsewhere.
	good := get(t, op.configPath())
	for _, tc := range [][3]string{
		{"    originRequest:\n", "    originRequest:\n      httpHostHeader: 127.0.0.1:" + fmt.Sprint(port) + "\n", "verify ingress FAIL host-rewritten"},
		{fmt.Sprintf(":%d", port), ":7", "verify ingress FAIL service-not-dashboard-port"},
		{"required: true", "required: false", "verify ingress FAIL access-not-required"},
	} {
		put(t, op.configPath(), strings.Replace(good, tc[0], tc[1], 1))
		buf.Reset()
		if got := op.run(t.Context(), []string{"doctor"}); got != 1 || !strings.Contains(buf.String(), tc[2]) {
			t.Errorf("doctor: %d\n%s", got, buf)
		}
	}
}

// From the older second port to the one port and back, with a dashboard that is
// asked at every step. Nobody without the signed word ever gets a page.
func TestMigrationStepByStep(t *testing.T) {
	op, buf := fixture(t)
	withCloudflared(t, op)
	port, old := freePort(t), freePort(t)
	source, sign := signer(t, op)
	section := fmt.Sprintf(`{"port":%d,"team":"acme","aud":"tag","emails":["me@example.com"],"certs_url":%q}`, old, source)
	put(t, op.userPath(), fmt.Sprintf(`{"agents":{"model":"kept"},"dashboard":{"port":%d,"remote":%s}}`, port, section))
	put(t, op.configPath(), string(renderConfig("talos-dash", "dash.example.com", id, filepath.Join(op.cfDir(), id+".json"), remote{Port: old, Team: "acme", Aud: "tag"})))
	put(t, filepath.Join(op.cfDir(), "cert.pem"), "")
	put(t, filepath.Join(op.cfDir(), id+".json"), "{}")
	originalTunnel := get(t, op.configPath())

	step := func(want int, args ...string) string {
		t.Helper()
		buf.Reset()
		name, address := "prepare", ""
		if len(args) > 0 {
			name = args[0]
		}
		got := 0
		if err := op.migrate(t.Context(), name, address); err != nil {
			fmt.Fprintln(buf, err)
			got = 1
		}
		if got != want {
			t.Fatalf("%v: %d %s", args, got, buf)
		}
		return buf.String()
	}
	good := sign("me@example.com", time.Hour)
	look := func(where string, at int, host string, signedIn, bare int) {
		t.Helper()
		if code, _ := visit(t, "GET", at, host, "/", good); code != signedIn {
			t.Errorf("%s: signed in: HTTP %d, want %d", where, code, signedIn)
		}
		for _, path := range []string{"/", "/api/maps", "/global", "/p/acme/x", "/signin"} {
			if code, _ := visit(t, "GET", at, host, path, ""); code != bare {
				t.Errorf("%s: %s without a word: HTTP %d, want %d", where, path, code, bare)
			}
		}
		for _, assertion := range []string{"", good} {
			if code, _ := visit(t, "POST", at, host, "/save", assertion); code/100 == 2 || code/100 == 3 {
				t.Errorf("%s: a change was taken: HTTP %d", where, code)
			}
		}
	}

	stop := serve(t, op, port)
	look("before, old port", old, "dash.example.com", 200, 403)
	look("before, one port by mistake", port, "dash.example.com", 403, 403)
	step(1, "switch")
	step(1, "finish")
	step(0, "back") // changes nothing yet
	if text := step(0); !strings.Contains(text, "me (me@example.com, viewer)") || !strings.Contains(text, "Nothing has changed for visitors") {
		t.Error(text)
	}
	look("prepared, old port", old, "dash.example.com", 200, 403)
	look("prepared, one port", port, "dash.example.com", 200, 403) // no restart was needed
	step(1, "finish")                                              // the tunnel still uses the old port
	step(0, "switch")
	step(0, "switch")
	if text := get(t, op.configPath()); text != strings.Replace(originalTunnel, fmt.Sprintf(":%d", old), fmt.Sprintf(":%d", port), 1) {
		t.Errorf("the tunnel's file:\n%s", text)
	}
	buf.Reset()
	if got := op.run(t.Context(), []string{"tunnel", "verify"}); got != 0 || buf.String() != oneOK+"verify old-port still open (talos access migrate --finish closes it)\nverify remote-jwt ok\nverify remote-write ok\n" {
		t.Errorf("verify: %d %s", got, buf)
	}
	step(0, "finish")
	if strings.Contains(get(t, op.userPath()), "remote") || !strings.Contains(get(t, op.userPath()), "kept") {
		t.Error(get(t, op.userPath()))
	}
	stop()
	stop = serve(t, op, port)
	look("finished, one port", port, "dash.example.com", 200, 403)
	if code, _ := visit(t, "GET", old, "dash.example.com", "/", good); code != 0 {
		t.Errorf("finished: the old port still answers: HTTP %d", code)
	}
	step(0, "back")
	if get(t, op.configPath()) != originalTunnel {
		t.Errorf("back: the tunnel's file:\n%s", get(t, op.configPath()))
	}
	look("back, one port", port, "dash.example.com", 403, 403)
	stop()
	defer serve(t, op, port)()
	look("back, old port", old, "dash.example.com", 200, 403)
	if state, err := op.access().State(); err != nil || state.Config.URL != "" || state.Config.Trusted != nil || len(state.Users) != 1 {
		t.Errorf("back: %+v %v", state, err)
	}
	step(0)
	step(0, "back") // also from the middle
}

func TestMigrateAnotherEdge(t *testing.T) {
	op, buf := fixture(t)
	put(t, op.userPath(), `{"dashboard":{"remote":`+fmt.Sprintf(edgeSection, "/keys.json")+`}}`)
	if err := op.migrate(t.Context(), "prepare", ""); err == nil || !strings.Contains(err.Error(), "--url") {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://dash.example.com", "http://x.localhost:9", "https://dash.example.com/x"} {
		if op.migrate(t.Context(), "prepare", bad) == nil {
			t.Error("accepted", bad)
		}
	}
	if err := op.migrate(t.Context(), "prepare", "https://dash.example.com"); err != nil {
		t.Fatal(err)
	}
	state, err := op.access().State()
	want := access.Trusted{Only: true, Issuer: "https://id.example.invalid", Audience: "talos", CertsURL: "file:///keys.json", AssertionHeader: "Authorization"}
	if err != nil || state.Config.Trusted == nil || *state.Config.Trusted != want || dashboard.CheckTrusted(state.Config.Trusted) != nil || state.ByEmail("me@example.com") == nil {
		t.Fatalf("%+v %v", state, err)
	}
	if err := op.migrate(t.Context(), "switch", ""); err == nil || !strings.Contains(err.Error(), "point it at http://127.0.0.1:7410 yourself") {
		t.Error(err)
	}
	if err := op.migrate(t.Context(), "finish", ""); err != nil {
		t.Fatal(err)
	}
	if err := op.migrate(t.Context(), "back", ""); err != nil {
		t.Fatal(err)
	}
	var file struct {
		Dashboard struct{ Remote struct{ Issuer string } }
	}
	if json.Unmarshal([]byte(get(t, op.userPath())), &file) != nil || file.Dashboard.Remote.Issuer != want.Issuer || !strings.Contains(buf.String(), "Point your proxy at http://127.0.0.1:7411 again") {
		t.Error(get(t, op.userPath()), buf)
	}
}
