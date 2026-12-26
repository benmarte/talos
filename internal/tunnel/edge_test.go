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

func TestTunnelPortIsNeverTheEditors(t *testing.T) {
	op, buf := fixture(t)
	// An editor that runs on a port from its command line, not from the file.
	put(t, filepath.Join(op.root, "ui.json"), strings.Replace(liveUI, `"port":7410,"remote_port":7411`, `"port":9000`, 1))
	for port, want := range map[string]string{"7410": "must differ", "9000": "the editor is running on port 9000"} {
		buf.Reset()
		if got := op.run(t.Context(), append(setupCommand[:len(setupCommand):len(setupCommand)], "--port", port)); got != 1 || !strings.Contains(buf.String(), want) {
			t.Errorf("--port %s: %d %s", port, got, buf)
		}
	}
	if _, err := os.Stat(op.userPath()); !os.IsNotExist(err) {
		t.Error("a refused setup wrote settings")
	}
	// A running dashboard that has not opened the configured port.
	if got := op.page(t.Context(), 7411); got != "remote-port-not-open" {
		t.Error(got)
	}
}

// Setup and verify against a real dashboard and a fake cloudflared program. The
// public name is answered here, so nothing leaves this machine.
func TestTunnelSetupAndVerifyWithARunningDashboard(t *testing.T) {
	op, buf := fixture(t)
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
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	put(t, op.userPath(), `{"agents":{"model":"kept"}}`)
	if got := op.run(t.Context(), append(setupCommand[:len(setupCommand):len(setupCommand)], "--port", fmt.Sprint(port))); got != 0 {
		t.Fatalf("setup: %d %s", got, buf)
	}
	var saved struct {
		Agents    map[string]string
		Dashboard struct {
			Port   int
			Remote map[string]any
		}
	}
	if err := json.Unmarshal([]byte(get(t, op.userPath())), &saved); err != nil || saved.Agents["model"] != "kept" || saved.Dashboard.Port != 7410 || saved.Dashboard.Remote["team"] != "acme" || int(saved.Dashboard.Remote["port"].(float64)) != port {
		t.Fatalf("settings: %+v %v", saved, err)
	}
	if text := get(t, op.configPath()); strings.Count(text, "service: http://") != 1 || !strings.Contains(text, fmt.Sprintf("service: http://127.0.0.1:%d\n", port)) {
		t.Fatalf("the tunnel goes elsewhere:\n%s", text)
	}
	// Setup never writes a key source. Point this one at an offline key, so that
	// a signed request can be tried on the listener that setup configured.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	keys := filepath.Join(op.home, "keys.json")
	put(t, keys, `{"keys":[{"kid":"k","kty":"RSA","e":"AQAB","n":"`+b64(key.N.Bytes())+`"}]}`)
	put(t, op.userPath(), strings.Replace(get(t, op.userPath()), `"team"`, `"certs_url": "file://`+keys+`", "team"`, 1))

	ctx, stop := context.WithCancel(t.Context())
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := dashboard.Serve(ctx, "127.0.0.1:0", "", writer, dashboard.Options{Dir: op.home, Managed: true, AllowWrites: true,
			Env: []string{"HOME=" + op.home, "TALOS_HOME=" + op.root, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}})
		writer.CloseWithError(err)
		done <- err
	}()
	if _, err := bufio.NewReader(reader).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); <-done }()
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
	buf.Reset()
	if got := op.run(t.Context(), []string{"tunnel", "verify"}); got != 0 || buf.String() != "verify public ok\nverify remote-jwt ok\nverify remote-write ok\nverify page ok\nverify ingress ok\nverify connected ok\n" {
		t.Fatalf("verify: %d\n%s", got, buf)
	}
	claims, _ := json.Marshal(map[string]any{"iss": "https://acme.cloudflareaccess.com", "aud": []string{"tag"}, "email": "me@example.com", "exp": time.Now().Unix() + 600})
	signed := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	r.Host = "dash.example.com"
	r.Header.Set("Cf-Access-Jwt-Assertion", signed+"."+b64(signature))
	res, err := direct.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(page), "MISSION CONTROL") || strings.Contains(string(page), "/global") || strings.Contains(string(page), "<form") {
		t.Errorf("the signed view: HTTP %d", res.StatusCode)
	}
	// The same check notices a tunnel that was moved to the editor by hand.
	live, _, _ := op.live()
	put(t, op.configPath(), strings.Replace(get(t, op.configPath()), fmt.Sprintf(":%d", port), fmt.Sprintf(":%d", live), 1))
	buf.Reset()
	if got := op.run(t.Context(), []string{"doctor"}); got != 1 || !strings.Contains(buf.String(), "verify ingress FAIL editor-exposed") {
		t.Errorf("doctor: %d\n%s", got, buf)
	}
}
