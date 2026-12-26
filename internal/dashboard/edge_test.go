package dashboard

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/edge"
)

// edgeFixture turns the offline Access fixture into another issuer's, with the
// configuration read the way the server reads it.
func edgeFixture(t *testing.T, header string) *accessFixture {
	t.Helper()
	f := offlineAccess(t)
	home := t.TempDir()
	text := `{"dashboard":{"remote":{"port":7411,"issuer":"https://team.invalid","aud":"app","emails":["Owner@Example.Invalid"],"certs_url":"file://` + f.gate.cfg.certs.Path + `","assertion_header":"` + header + `"}}}`
	if err := os.WriteFile(filepath.Join(home, "talos.pipeline.json"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadRemote(Options{Env: []string{"TALOS_HOME=" + home}}, 7410)
	if err != nil {
		t.Fatal(err)
	}
	f.gate.cfg = cfg
	return f
}

func TestEdgeGateRequests(t *testing.T) {
	verified := map[string]any{"email_verified": true}
	with := func(key string, value any) map[string]any { return map[string]any{"email_verified": true, key: value} }
	for _, header := range []string{"Authorization", "X-Edge-Assertion"} {
		f := edgeFixture(t, header)
		now := f.now.Unix()
		prefix := ""
		if header == "Authorization" {
			prefix = "Bearer "
		}
		reached := false
		h := f.gate.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached = true
			if len(r.Header) != 0 {
				t.Error("a credential travelled past the gate")
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		ask := func(name string, want int, method, path string, headers http.Header) {
			t.Helper()
			reached = false
			r := httptest.NewRequest(method, "http://dash.example.invalid"+path, nil)
			r.Header = headers
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want || reached != (want == 204) || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Location") != "" || w.Body.Len() != 0 {
				t.Errorf("%s, %s: HTTP %d, want %d (reached the pages: %t)", header, name, w.Code, want, reached)
			}
		}
		token := func(claims map[string]any) string { return prefix + f.sign(t, accessTestHeader, claims) }
		good := token(verified)
		ask("valid", 204, "GET", "/", http.Header{header: {good}})
		ask("valid, audience as text", 204, "GET", "/", http.Header{header: {token(with("aud", "app"))}})
		// What a visitor can add by hand neither helps nor counts.
		ask("valid beside forged identity", 204, "GET", "/", http.Header{header: {good}, "X-Forwarded-Email": {"intruder@example.invalid"}, "X-Forwarded-For": {"203.0.113.9"}, "Cookie": {cookieName + "=local"}})
		ask("nothing", 403, "GET", "/", http.Header{})
		ask("forged identity alone", 403, "GET", "/", http.Header{"X-Forwarded-Email": {"owner@example.invalid"}, "X-Forwarded-User": {"owner"}, "X-Auth-Request-Email": {"owner@example.invalid"}, "X-Forwarded-For": {"127.0.0.1"}, "X-Real-Ip": {"127.0.0.1"}, "Cf-Connecting-Ip": {"127.0.0.1"}})
		ask("a local session", 403, "GET", "/", http.Header{"Cookie": {cookieName + "=local"}, "X-Talos-Token": {"bootstrap"}})
		ask("twice", 403, "GET", "/", http.Header{header: {good, good}})
		ask("joined", 403, "GET", "/", http.Header{header: {good + ", " + good}})
		ask("Cloudflare's header too", 403, "GET", "/", http.Header{header: {good}, edge.CloudflareHeader: {strings.TrimPrefix(good, prefix)}})
		ask("Cloudflare's header instead", 403, "GET", "/", http.Header{edge.CloudflareHeader: {strings.TrimPrefix(good, prefix)}})
		other := http.Header{"Authorization": {"Bearer " + strings.TrimPrefix(good, prefix)}}
		if header == "Authorization" {
			other = http.Header{"X-Edge-Assertion": {strings.TrimPrefix(good, prefix)}}
			ask("without Bearer", 403, "GET", "/", http.Header{header: {strings.TrimPrefix(good, prefix)}})
			ask("Basic", 403, "GET", "/", http.Header{header: {"Basic " + strings.TrimPrefix(good, prefix)}})
		} else {
			ask("a bearer beside it", 403, "GET", "/", http.Header{header: {good}, "Authorization": {"Bearer x"}})
		}
		ask("another header", 403, "GET", "/", other)
		for name, claims := range map[string]map[string]any{
			"issuer": with("iss", "https://team.invalid/"), "Cloudflare issuer": with("iss", "https://team.cloudflareaccess.com"),
			"no issuer": with("iss", nil), "audience": with("aud", "other"), "audience case": with("aud", "APP"), "no audience": with("aud", nil),
			"email": with("email", "intruder@example.invalid"), "no email": with("email", nil), "email list": with("email", []string{"owner@example.invalid"}),
			"unverified": {"email_verified": false}, "unverified, unsaid": nil, "verified as text": {"email_verified": "true"},
			"expired": with("exp", now-60), "no expiry": with("exp", nil), "expiry as text": with("exp", "4000000000"),
			"not yet": with("nbf", now+61), "issued later": with("iat", now+61),
		} {
			ask("wrong "+name, 403, "GET", "/", http.Header{header: {token(claims)}})
		}
		for _, jose := range []string{`{"alg":"none","kid":"test"}`, `{"alg":"HS256","kid":"test"}`, `{"alg":"PS256","kid":"test"}`, `{"alg":"RS256","kid":"other"}`, `{"alg":"RS256"}`, `{"alg":"RS256","kid":"test","crit":["b64"]}`} {
			ask("header "+jose, 403, "GET", "/", http.Header{header: {prefix + f.sign(t, jose, verified)}})
		}
		parts := strings.Split(good, ".")
		signature, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		signature[len(signature)-1] ^= 1
		ask("wrong signature", 403, "GET", "/", http.Header{header: {parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(signature)}})
		stranger := offlineAccess(t) // the same key ID and claims, another key
		ask("another signer", 403, "GET", "/", http.Header{header: {prefix + stranger.sign(t, accessTestHeader, verified)}})
		// Signed in, and still nothing but the read-only pages.
		for _, path := range []string{"/global", "/project/o/r", "/agent/qa", "/json", "/picker", "/api/session", "/api/runs", "/api/projects", "/api/settings/global", "/api/events/o/r", "/map/../secret.html", "/map/a%2Fb.html", "/map/x.txt", "/ui.json", "/shutdown", "/stop-lane"} {
			ask("signed in, "+path, 404, "GET", path, http.Header{header: {good}})
		}
		for _, path := range []string{"/", "/save", "/link", "/profile", "/json/check", "/json/move", "/add", "/forget", "/choose-folder", "/stop-lane", "/shutdown", "/api/settings/save", "/api/projects/add"} {
			ask("signed in, POST "+path, 404, "POST", path, http.Header{header: {good}})
			ask("POST "+path, 403, "POST", path, http.Header{})
		}
		ask("a bootstrap link", 403, "GET", "/?t=0123456789abcdef", http.Header{header: {good}})
	}
}

func TestEdgeKeySources(t *testing.T) {
	f := edgeFixture(t, "Authorization")
	token := f.sign(t, accessTestHeader, map[string]any{"email_verified": true})
	accept := func() bool { return f.gate.authorized(t.Context(), []string{token}) }
	path := f.gate.cfg.certs.Path
	fresh := func() { f.gate.keys, f.gate.tried = nil, f.gate.tried.AddDate(-1, 0, 0) }
	if !accept() {
		t.Fatal("the private key set was refused")
	}
	fresh()
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if accept() {
		t.Error("trusted a key set that other accounts can open")
	}
	// Cloudflare's optional offline key set keeps its rule: nobody else may write it.
	if cloudflare := (&accessGate{cfg: &remoteConfig{certs: f.gate.cfg.certs}}); len(cloudflare.fetch(t.Context())) != 1 {
		t.Error("an existing Cloudflare key file stopped working")
	}
	fresh()
	f.gate.cfg.certs = &url.URL{Scheme: "https", Host: "keys.invalid", Path: "/jwks"}
	asked := 0
	f.gate.client.Transport = accessTransport(func(r *http.Request) (*http.Response, error) {
		asked++
		if r.URL.String() != "https://keys.invalid/jwks" || r.Header.Get("Authorization") != "" {
			t.Error("asked for the keys somewhere else, or with a credential")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f.jwks))}, nil
	})
	if !accept() || asked != 1 {
		t.Error("the https key set was refused")
	}
}

func TestRemoteSectionIsOneOrTheOther(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "talos.pipeline.json")
	opt := Options{Env: []string{"TALOS_HOME=" + home}}
	load := func(remote string) (*remoteConfig, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"dashboard":{"remote":`+remote+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
		return loadRemote(opt, 7410)
	}
	const team = `"port":7411,"team":"acme","aud":"tag","emails":["owner@example.invalid"]`
	const other = `"port":7411,"issuer":"https://acme.cloudflareaccess.com","aud":"tag","emails":["owner@example.invalid"],"certs_url":"https://keys.invalid/","assertion_header":"Authorization"`
	if cfg, err := load(`{` + team + `}`); err != nil || cfg.edge != nil || cfg.issuer != "https://acme.cloudflareaccess.com" {
		t.Errorf("the Cloudflare section changed its meaning: %+v, %v", cfg, err)
	}
	if cfg, err := load(`{` + other + `}`); err != nil || cfg.edge == nil {
		t.Errorf("the edge section was refused: %v", err)
	}
	for _, mixed := range []string{`{` + other + `,"team":"acme"}`, `{` + team + `,"issuer":"https://id.invalid"}`, `{` + team + `,"assertion_header":"Authorization"}`,
		`{` + team + `,"emails":["other@example.invalid"]}`, `{` + team + `,"team":"other"}`, `{` + other + `,"issuer":"https://id.invalid"}`} {
		if cfg, err := load(mixed); err == nil || cfg != nil {
			t.Errorf("accepted %s", mixed)
		}
		if port, stop, err := startRemote(t.Context(), opt, 7410, nil); err == nil || port != 0 || stop != nil {
			t.Errorf("listened with %s", mixed)
		}
	}
	// A key that ignores case would let "Team" slip past the check for a mix.
	if _, err := load(`{` + other + `,"Team":"acme"}`); err == nil {
		t.Error("accepted a key in another case")
	}
	var probe map[string]any
	if json.Unmarshal([]byte(`{`+other+`}`), &probe) != nil {
		t.Fatal("bad fixture")
	}
}
