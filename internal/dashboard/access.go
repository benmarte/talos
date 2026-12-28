package dashboard

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/edge"
)

const (
	accessTimeout   = 10 * time.Second
	accessCertLimit = edge.KeysLimit
	accessSkew      = 60
)

type accessGate struct {
	cfg            *remoteConfig
	client         *http.Client
	now            func() time.Time
	after          func(time.Duration) <-chan time.Time
	mu             sync.Mutex
	keys           map[string]*rsa.PublicKey
	tried, fetched time.Time
}

func newAccessGate(cfg *remoteConfig) *accessGate {
	return &accessGate{cfg: cfg, now: time.Now, after: time.After, client: &http.Client{
		Timeout:       accessTimeout,
		Transport:     &http.Transport{MaxResponseHeaderBytes: 32 << 10, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (g *accessGate) fetch(ctx context.Context) map[string]*rsa.PublicKey {
	var data []byte
	var err error
	if g.cfg.certs.Scheme == "file" {
		if g.cfg.edge != nil {
			data, err = edge.ReadKeys(g.cfg.certs.Path)
		} else {
			data, err = trustedRemoteFile(g.cfg.certs.Path, accessCertLimit)
		}
	} else {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.certs.String(), nil)
		if e != nil {
			return nil
		}
		resp, e := g.client.Do(req)
		if e != nil {
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ContentLength > accessCertLimit {
			return nil
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, accessCertLimit+1))
	}
	if err != nil || len(data) > accessCertLimit {
		return nil
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(data, &set) != nil || set.Keys == nil || len(set.Keys) > 128 {
		return nil
	}
	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, raw := range set.Keys {
		var key struct{ Kid, Kty, Alg, Use, N, E string }
		if json.Unmarshal(raw, &key) != nil || key.Kid == "" || key.Kty != "RSA" ||
			key.Alg != "" && key.Alg != "RS256" || key.Use != "" && key.Use != "sig" {
			continue
		}
		n, e := accessDecode(key.N), accessDecode(key.E)
		if len(n) < 256 || len(n) > 1024 || n[0] == 0 || n[len(n)-1]&1 == 0 || len(e) == 0 || len(e) > 4 || e[0] == 0 {
			continue
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if pub.N.BitLen() < 2048 || pub.E < 3 || pub.E > 1<<31-1 || pub.E%2 == 0 {
			continue
		}
		if _, duplicate := keys[key.Kid]; duplicate {
			return nil
		}
		keys[key.Kid] = pub
	}
	return keys
}

// Serialize refreshes, including unsuccessful attempts, so untrusted key IDs
// cannot trigger an unbounded fetch storm. Never serve a key past its TTL.
func (g *accessGate) key(ctx context.Context, kid string) *rsa.PublicKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if now.Sub(g.fetched) >= time.Hour {
		g.keys = nil
	}
	if g.keys[kid] == nil && (g.tried.IsZero() || now.Sub(g.tried) >= time.Minute) && ctx.Err() == nil {
		g.tried = now
		if keys := g.fetch(ctx); keys != nil {
			g.keys, g.fetched = keys, g.now()
		}
	}
	return g.keys[kid]
}

var accessEncoding = base64.RawURLEncoding.Strict()

func accessDecode(text string) []byte {
	if strings.ContainsAny(text, "\r\n") {
		return nil
	}
	b, err := accessEncoding.DecodeString(text)
	if err != nil {
		return nil
	}
	return b
}

// Exact, unique claim names: encoding/json's struct matching is case-insensitive
// and its ordinary map decoding silently overwrites duplicate members.
func accessObject(encoded string) map[string]any {
	data := accessDecode(encoded)
	if !utf8.Valid(data) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	obj := make(map[string]any)
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil
		}
		if _, duplicate := obj[name]; duplicate {
			return nil
		}
		var v any
		if dec.Decode(&v) != nil {
			return nil
		}
		obj[name] = v
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return nil
	}
	return obj
}

func (g *accessGate) claimsOK(claims map[string]any) bool {
	email, _ := claims["email"].(string)
	// Without a list, the accounts of the dashboard decide about the address.
	if claims["iss"] != g.cfg.issuer || email == "" || g.cfg.emails != nil && !g.cfg.emails[strings.ToLower(strings.TrimSpace(email))] {
		return false
	}
	// Cloudflare Access only writes addresses that it verified. Another issuer
	// has to say so itself: some let people type any address into a profile.
	if g.cfg.edge != nil && claims["email_verified"] != true {
		return false
	}
	audience := claims["aud"] == g.cfg.audience
	if list, ok := claims["aud"].([]any); ok {
		for _, entry := range list {
			aud, ok := entry.(string)
			if !ok {
				return false
			}
			audience = audience || aud == g.cfg.audience
		}
	}
	now := float64(g.now().UnixMilli()) / 1000
	exp, ok := claims["exp"].(float64)
	if !audience || !ok || exp+accessSkew <= now {
		return false
	}
	for _, name := range []string{"nbf", "iat"} {
		if raw, exists := claims[name]; exists {
			value, ok := raw.(float64)
			if !ok || value-accessSkew > now {
				return false
			}
		}
	}
	return true
}

func (g *accessGate) authorized(ctx context.Context, values []string) bool {
	return g.signIn(ctx, values) != nil
}

// signIn checks one assertion and returns what is left of it for an answer that
// outlives the request, or nil when it does not open the pages.
func (g *accessGate) signIn(ctx context.Context, values []string) *signIn {
	if len(values) != 1 || len(values[0]) > 16384 {
		return nil
	}
	head, rest, ok := strings.Cut(values[0], ".")
	if !ok {
		return nil
	}
	body, signature, ok := strings.Cut(rest, ".")
	if !ok {
		return nil
	}
	sig := accessDecode(signature)
	if len(sig) < 256 || len(sig) > 1024 {
		return nil
	}
	header := accessObject(head)
	kid, _ := header["kid"].(string)
	_, critical := header["crit"]
	_, customEncoding := header["b64"]
	if kid == "" || header["alg"] != "RS256" || critical || customEncoding {
		return nil
	}
	claims := accessObject(body)
	if !g.claimsOK(claims) {
		return nil
	}
	pub := g.key(ctx, kid)
	if pub == nil || ctx.Err() != nil {
		return nil
	}
	digest := sha256.Sum256([]byte(values[0][:len(head)+1+len(body)]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig) != nil || !g.claimsOK(claims) {
		return nil
	}
	expires, _ := claims["exp"].(float64)
	email, _ := claims["email"].(string)
	return &signIn{email: email, expires: expires, now: g.now, after: g.after}
}

// signIn is the lifetime of one checked assertion. A stream ends at the time
// that the assertion names. accessSkew is for clocks that differ when a request
// arrives, and does not prolong an answer that is already going out.
type signIn struct {
	email   string
	expires float64 // seconds, as the claim has it
	now     func() time.Time
	after   func(time.Duration) <-chan time.Time
}

func (s *signIn) over() bool { return float64(s.now().UnixMilli())/1000 >= s.expires }

// end fires when the assertion may be over. Ask over again: an expiry can be
// further away than a timer reaches, and a timer stands still while the machine
// sleeps, when the clock on the wall does not.
func (s *signIn) end() <-chan time.Time {
	left := min(s.expires-float64(s.now().UnixMilli())/1000, time.Hour.Seconds())
	return s.after(max(time.Millisecond, time.Duration(left*float64(time.Second))))
}

type signInKey struct{}
