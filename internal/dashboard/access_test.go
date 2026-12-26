package dashboard

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type accessFixture struct {
	gate *accessGate
	key  *rsa.PrivateKey
	jwks string
	now  time.Time
}

func offlineAccess(t *testing.T) *accessFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "keys.json")
	jwks := `{"keys":[{"kid":"test","kty":"RSA","use":"sig","alg":"RS256","e":"AQAB","n":"` + base64.RawURLEncoding.EncodeToString(key.N.Bytes()) + `"}]}`
	if err := os.WriteFile(path, []byte(jwks), 0600); err != nil {
		t.Fatal(err)
	}
	gate := newAccessGate(&remoteConfig{issuer: "https://team.invalid", audience: "app", emails: map[string]bool{"owner@example.invalid": true}, certs: &url.URL{Scheme: "file", Path: path}})
	f := &accessFixture{gate: gate, key: key, jwks: jwks, now: time.Unix(1800000000, 0)}
	gate.now = func() time.Time { return f.now }
	return f
}

func (f *accessFixture) sign(t *testing.T, header string, overrides map[string]any) string {
	t.Helper()
	claims := map[string]any{"iss": "https://team.invalid", "aud": []string{"other", "app"}, "email": "Owner@Example.Invalid", "exp": f.now.Unix() + 7200}
	for key, value := range overrides {
		claims[key] = value
	}
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	data := encode([]byte(header)) + "." + encode(body)
	hash := sha256.Sum256([]byte(data))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	return data + "." + encode(sig)
}

const accessTestHeader = `{"alg":"RS256","kid":"test"}`

func TestAccessSignatureAndClaims(t *testing.T) {
	f := offlineAccess(t)
	accept := func(token string) bool { return f.gate.authorized(t.Context(), []string{token}) }
	now := f.now.Unix()
	valid := f.sign(t, accessTestHeader, map[string]any{"aud": "app", "nbf": now + 60, "exp": now - 59})
	if !accept(valid) {
		t.Fatal("valid boundary claims rejected")
	}
	for key, bad := range map[string][]any{
		"aud": {"other", []any{"app", false}, nil}, "iss": {"https://other.invalid", nil}, "email": {"other@example.invalid", nil},
		"exp": {now - 60, true, "2000000000", nil}, "nbf": {now + 61, false, nil}, "iat": {now + 61},
	} {
		for _, value := range bad {
			if accept(f.sign(t, accessTestHeader, map[string]any{key: value})) {
				t.Errorf("accepted invalid %s: %v", key, value)
			}
		}
	}
	for _, header := range []string{`{"alg":"none","kid":"test"}`, `{"alg":"RS256","kid":"other"}`, `{"alg":"HS256","alg":"RS256","kid":"test"}`, `{"alg":"RS256","kid":"test","crit":["extra"]}`} {
		if accept(f.sign(t, header, nil)) {
			t.Errorf("accepted %s", header)
		}
	}
	parts := strings.Split(valid, ".")
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sig[0] ^= 1
	parts[2] = base64.RawURLEncoding.EncodeToString(sig)
	for _, bad := range []string{strings.Join(parts, "."), valid + "=", valid + ".", valid + "," + valid, strings.Repeat("x", 16385)} {
		if accept(bad) {
			t.Error("accepted malformed or tampered assertion")
		}
	}
}

type accessTransport func(*http.Request) (*http.Response, error)

func (fn accessTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestAccessRefreshLimits(t *testing.T) {
	f := offlineAccess(t)
	g := f.gate
	calls, status, body := 0, http.StatusFound, f.jwks
	g.client.Transport = accessTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "keys.invalid" {
			t.Fatal("followed redirect")
		}
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("missing fetch deadline")
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://redirect.invalid/"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	g.cfg.certs = &url.URL{Scheme: "https", Host: "keys.invalid"}
	key := func(id string) *rsa.PublicKey { return g.key(t.Context(), id) }
	if key("test") != nil || key("missing") != nil || calls != 1 {
		t.Fatal("redirect or repeated fetch accepted")
	}
	f.now = f.now.Add(time.Minute)
	status, body = http.StatusOK, f.jwks+strings.Repeat(" ", accessCertLimit)
	if key("test") != nil {
		t.Fatal("accepted oversized cert response")
	}
	f.now = f.now.Add(time.Minute)
	body = f.jwks
	if key("test") == nil || key("unknown") != nil || calls != 3 {
		t.Fatal("unexpected refresh behavior")
	}
	status = http.StatusServiceUnavailable
	f.now = f.now.Add(time.Minute)
	if key("unknown") != nil || key("test") == nil || calls != 4 {
		t.Fatal("failed refresh discarded valid cache")
	}
	f.now = f.now.Add(59 * time.Minute)
	if key("test") != nil || calls != 5 {
		t.Fatal("used stale keys")
	}
}
