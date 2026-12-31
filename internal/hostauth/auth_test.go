package hostauth

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

func sandbox(t *testing.T, text string) checkout {
	t.Helper()
	dir := t.TempDir()
	env := []string{"HOME=" + dir, "XDG_RUNTIME_DIR=" + dir, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "TALOS_NOW=1900000000"}
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	return checkout{dir, env, cfg}
}

func TestCacheIsolationExpiryRevocationAndForget(t *testing.T) {
	c := sandbox(t, `{"vcs":{"token_command":"echo $FIXTURE"},"board":{"token_command":"echo $BOARD"}}`)
	other := t.TempDir()
	fetch := func(dir, command, want string, env ...string) {
		t.Helper()
		token, err := CommandToken(t.Context(), dir, append(c.env, env...), c.cfg, command)
		if err != nil || token != want {
			t.Fatalf("wrong cached identity or lifetime: %v", err)
		}
	}
	const command = "echo $FIXTURE"
	fetch(c.dir, command, "first", "FIXTURE=first")
	fetch(c.dir, command, "first", "FIXTURE=second", "TALOS_NOW=1900002999")
	fetch(other, command, "second", "FIXTURE=second")
	fetch(c.dir, command, "pinned", "FIXTURE=pinned", "TALOS_RUN_POLICY=sealed")
	fetch(c.dir, command, "first", "FIXTURE=third")
	fetch(c.dir, command, "third", "FIXTURE=third", "TALOS_NOW=1900003000")
	fetch(c.dir, "echo $BOARD", "board", "BOARD=board")
	dir, err := c.cacheDir(false)
	if err != nil {
		t.Fatal(err)
	}
	file := c.cacheFile(t.Context(), dir, command)
	for path, mode := range map[string]os.FileMode{dir: 0700, file: 0600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Fatal("cache was not private")
		}
	}
	if err := Forget(t.Context(), c.dir, c.env, c.cfg); err != nil {
		t.Fatal(err)
	}
	fetch(other, command, "second", "FIXTURE=fourth")
	fetch(c.dir, command, "new", "FIXTURE=new")
	fetch(c.dir, "echo $BOARD", "new-board", "BOARD=new-board")
	const expiring = "echo $FIXTURE; echo 1900000400"
	fetch(c.dir, expiring, "one", "FIXTURE=one")
	fetch(c.dir, expiring, "one", "FIXTURE=two", "TALOS_NOW=1900000099")
	fetch(c.dir, expiring, "two", "FIXTURE=two", "TALOS_NOW=1900000100")
}

func TestCacheDoesNotFollowSymlinksOrAcceptPublicFiles(t *testing.T) {
	c := sandbox(t, `{}`)
	dir, err := c.cacheDir(true)
	if err != nil {
		t.Fatal(err)
	}
	const command = "echo real"
	file := c.cacheFile(t.Context(), dir, command)
	outside := filepath.Join(c.dir, "outside")
	bad := []byte("2000000000\nwrong\n")
	if err := os.WriteFile(outside, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		token, err := CommandToken(t.Context(), c.dir, c.env, c.cfg, command)
		if err != nil || token != "real" {
			t.Fatal("accepted unsafe cached data")
		}
		if data, err := os.ReadFile(outside); err != nil || !bytes.Equal(data, bad) {
			t.Fatal("wrote through a symlink")
		}
		if i == 0 {
			if err := os.WriteFile(file, bad, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestNativeCommandNeverInvokesLegacyScripts(t *testing.T) {
	c := sandbox(t, `{"vcs":{"repo":"acme/widget"}}`)
	path := filepath.Join(c.dir, "talos.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho invoked > marker; echo private\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"bash '" + path + "' github-app token", path + " github-app token --repo acme/widget", path + " github-app token | cat", "echo private; exit 1", `printf 'private\rusername=x\n'`, `printf 'private\n1800000000\n'`} {
		token, err := CommandToken(t.Context(), c.dir, c.env, c.cfg, command)
		if token != "" || err != errToken {
			t.Fatal("invalid credential program succeeded or leaked output")
		}
	}
	if _, err := os.Stat(filepath.Join(c.dir, "marker")); !os.IsNotExist(err) {
		t.Fatal("legacy script ran")
	}
}

func TestHostSanitizesOriginAndAppTargets(t *testing.T) {
	c := sandbox(t, `{"vcs":{"provider":"gitlab"}}`)
	if err := os.WriteFile(filepath.Join(c.dir, "git"), []byte("#!/bin/sh\necho \"$ORIGIN\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c.env = append(c.env, "PATH="+c.dir)
	for remote, want := range map[string]string{
		"https://user:pass@Git.Example:8443/acme/widget.git": "git.example:8443",
		"git@git.example:acme/widget.git":                    "gitlab.com", "https://*.example/acme/widget": "", "https://example:99999/repo": "", "https://example/foo?x=y": "",
	} {
		host, err := Host(t.Context(), c.dir, append(c.env, "ORIGIN="+remote), c.cfg)
		if host != want || (err != nil) != (want == "") {
			t.Fatal("unsafe origin handling")
		}
	}
	app := sandbox(t, `{"vcs":{"token_command":"talos.sh github-app token"}}`)
	if _, err := Host(t.Context(), c.dir, append(c.env, "ORIGIN=https://notgithub.example/repo"), app.cfg); err == nil {
		t.Fatal("installation token could be sent off GitHub")
	}
}

type transport func(*http.Request) (int, string)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("unexpected destination")
	}
	status, data := f(req)
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data)), Request: req}, nil
}

func TestInstallationTokenSigningScopeAndProbe(t *testing.T) {
	c := sandbox(t, `{"vcs":{"repo":"acme/widget","token_command":"talos github-app token"},"markers":{"trusted_authors":["robot[bot]"]},"issues":{"assignee":"octo"}}`)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := c.appDir(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.save(t.Context(), dir, appState{12, "robot", "robot", "file"}, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		t.Fatal(err)
	}
	g := c.github()
	probe := 403
	g.client.Transport = transport(func(req *http.Request) (int, string) {
		bearer := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		switch req.URL.Path {
		case "/installation/repositories":
			if bearer != "all-fixture" {
				t.Fatal("wrong identity for installation list")
			}
			return 200, `{"total_count":9}`
		case "/repos/acme/widget/rulesets":
			body, _ := io.ReadAll(req.Body)
			if bearer != "repo-fixture" || string(body) != `{"name":"","enforcement":"talos-doctor-probe","rules":[]}` {
				t.Fatal("unsafe probe")
			}
			return probe, `{"message":"private"}`
		}
		parts := strings.Split(bearer, ".")
		if len(parts) != 3 {
			t.Fatal("missing app JWT")
		}
		decode := base64.RawURLEncoding.DecodeString
		claims, _ := decode(parts[1])
		sig, _ := decode(parts[2])
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if string(claims) != `{"iat":1899999940,"exp":1900000480,"iss":"12"}` || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
			t.Fatal("invalid GitHub App JWT")
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /app":
			return 200, `{"slug":"robot"}`
		case "GET /repos/acme/widget/installation":
			return 200, `{"id":37}`
		case "POST /app/installations/37/access_tokens":
			body, _ := io.ReadAll(req.Body)
			if len(body) == 0 {
				return 201, `{"token":"all-fixture","expires_at":"2033-05-18T03:33:20Z"}`
			}
			if string(body) != `{"repositories":["widget"]}` {
				t.Fatal("wrong repository scope")
			}
			return 201, `{"token":"repo-fixture","expires_at":"2033-05-18T03:33:20Z"}`
		}
		t.Fatal("unexpected request")
		return 0, ""
	})
	token, expiry, err := g.repositoryToken(t.Context(), "")
	if err != nil || token != "repo-fixture" || expiry != 2000000000 {
		t.Fatal("invalid repository credential")
	}
	for status, want := range map[int]string{403: "ok", 422: "fail", 500: "warn"} {
		probe = status
		var out bytes.Buffer
		err = g.doctor(t.Context(), &out)
		if (err != nil) != (want == "fail") || !strings.HasSuffix(out.String(), "doctor="+want+"\n") || strings.Contains(out.String(), "fixture") || strings.Contains(out.String(), "private") {
			t.Fatalf("unsafe doctor report for HTTP %d", status)
		}
	}
	path := filepath.Join(dir, "12.pem")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.jwt(t.Context()); err == nil {
		t.Fatal("used a key with public permissions")
	}
}

func TestManifestIsOneShotAndChecksCallback(t *testing.T) {
	m := manifest("octo-agents", "https://github.com/octo")
	perms := m["default_permissions"].(map[string]string)
	if len(perms) != 9 || perms["administration"] != "read" || perms["workflows"] != "write" || m["public"] != false || m["hook_attributes"] != nil {
		t.Fatal("overprivileged app manifest")
	}
	result := make(chan string, 1)
	data, _ := json.Marshal(m)
	h := manifestPage("127.0.0.1:9910", "/once/", "nonce", data, result)
	for _, tc := range []struct {
		path, host string
		status     int
	}{
		{"/once/", "evil.example", 400}, {"/once/", "", 200}, {"/once/", "", 410}, {"/callback?state=other&code=abc", "", 400},
		{"/callback?state=nonce&code=abc", "evil.example", 400}, {"/callback?state=nonce&code=abc", "", 200}, {"/callback?state=nonce&code=def", "", 410},
	} {
		r := httptest.NewRequest("GET", "http://127.0.0.1:9910"+tc.path, nil)
		if tc.host != "" {
			r.Host = tc.host
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("callback HTTP %d, want %d", w.Code, tc.status)
		}
	}
	select {
	case code := <-result:
		if code != "abc" {
			t.Fatal("wrong code")
		}
	default:
		t.Fatal("no code")
	}
}

func TestProtectFailsClosedAndUpdatesOnlyAfterConsent(t *testing.T) {
	g := sandbox(t, `{"vcs":{"repo":"acme/widget"},"merge":{"required_checks":["build","test (linux)"]}}`).github()
	var writes int
	g.client.Transport = transport(func(req *http.Request) (int, string) {
		if req.Header.Get("Authorization") != "Bearer operator" {
			t.Fatal("wrong identity")
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /repos/acme/broken/contents/talos.pipeline.json":
			return 200, `{"merge":{"required_checks":"bad"}}`
		case "GET /repos/acme/missing/contents/talos.pipeline.json":
			return 502, "private"
		case "GET /repos/acme/widget/rulesets":
			return 200, `[{"name":"talos-default-branch","id":9}]`
		case "PUT /repos/acme/widget/rulesets/9":
			data, _ := io.ReadAll(req.Body)
			var rule struct {
				Rules []struct {
					Type       string
					Parameters struct {
						Checks []struct{ Context string } `json:"required_status_checks"`
					}
				}
				Bypass []any `json:"bypass_actors"`
			}
			if json.Unmarshal(data, &rule) != nil || rule.Bypass == nil || len(rule.Bypass) != 0 || len(rule.Rules) != 4 || len(rule.Rules[3].Parameters.Checks) != 2 || rule.Rules[3].Parameters.Checks[1].Context != "test (linux)" {
				t.Fatal("required checks or bypass policy lost")
			}
			writes++
			return 200, `{"id":9}`
		}
		t.Fatal("unexpected operator request")
		return 0, ""
	})
	for _, tc := range []struct {
		repo, answer string
		fail         bool
		count        int
	}{{"acme/widget", "n", false, 0}, {"acme/broken", "y", true, 0}, {"acme/missing", "y", true, 0}, {"acme/widget", "yes", false, 1}} {
		err := g.protectOne(t.Context(), tc.repo, "acme/widget", "operator", false, bufio.NewScanner(strings.NewReader(tc.answer+"\n")), io.Discard, io.Discard)
		if (err != nil) != tc.fail || writes != tc.count || err != nil && strings.Contains(err.Error(), "private") {
			t.Fatalf("protect %s: %v", tc.repo, err)
		}
	}
}
