// Package edge holds what the dashboard, the tunnel commands and the status line
// must agree on: the two loopback ports, and the settings of a secure edge that
// is not Cloudflare Access. It reads settings only. It opens and serves nothing.
package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	// EditorPort is the local dashboard's port when neither --port nor the
	// user file names one. Only this machine reaches it.
	EditorPort = 7410
	// RemotePort is the usual port of the separate, read-only listener. It
	// opens only while the user file has dashboard.remote.
	RemotePort = 7411

	// CloudflareHeader carries the assertion of Cloudflare Access.
	CloudflareHeader = "Cf-Access-Jwt-Assertion"
	authorization    = "Authorization"

	// KeysLimit bounds a set of signing keys.
	KeysLimit = 1 << 20
	userLimit = 16 << 20
)

// Object decodes a mapping with its exact key names. encoding/json folds case
// and lets a repeated key win silently: neither may decide who gets in.
type Object map[string]json.RawMessage

func (m *Object) UnmarshalJSON(data []byte) (err error) {
	*m, err = decode(data, func(string) bool { return true })
	return err
}

func decode(data []byte, once func(string) bool) (Object, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	m := Object{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := key.(string)
		if _, exists := m[name]; exists && once(name) {
			return nil, errors.New("duplicate JSON key")
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		m[name] = raw
	}
	_, err := d.Token()
	return m, err
}

// Has is false for a key that is absent or null.
func (m Object) Has(key string) bool { return m[key] != nil && string(m[key]) != "null" }

// Dashboard returns the top-level dashboard section of a user file. A key that
// is repeated in that section, or the section itself, is refused.
func Dashboard(data []byte) (Object, error) {
	var section Object
	if data == nil {
		return nil, nil
	}
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errors.New("invalid talos.pipeline.json")
	}
	root, err := decode(data, func(name string) bool { return name == "dashboard" })
	if err != nil {
		return nil, errors.New("invalid talos.pipeline.json")
	}
	if root.Has("dashboard") && json.Unmarshal(root["dashboard"], &section) != nil {
		return nil, errors.New("dashboard must be a mapping")
	}
	return section, nil
}

var digits = regexp.MustCompile(`^[0-9]{1,18}$`)

// Port returns dashboard.port, or 0 when the section does not set it.
func Port(section Object) (int, error) {
	if !section.Has("port") {
		return 0, nil
	}
	var port int
	var text string
	var number float64
	if json.Unmarshal(section["port"], &text) == nil && digits.MatchString(strings.TrimSpace(text)) {
		port, _ = strconv.Atoi(strings.TrimSpace(text))
	} else if json.Unmarshal(section["port"], &number) == nil && float64(int(number)) == number {
		port = int(number)
	}
	if port < 1024 || port > 65535 {
		return 0, errors.New("dashboard.port must be an integer 1024-65535")
	}
	return port, nil
}

// Local resolves the editor's port from the user file alone, so that no
// checkout, profile or projects entry can move it. The dashboard, its service
// and the status line all ask here. A file that is unreadable or that other
// accounts can change does not choose a port: note says so and the default
// stands, because the dashboard is also where that file is repaired. A readable
// file with a bad port is refused instead of being served somewhere else.
func Local(path string) (port int, note string, err error) {
	if !filepath.IsAbs(path) {
		return EditorPort, "dashboard.port is not read without an absolute home", nil
	}
	data, err := userFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return EditorPort, "", nil
	}
	if err != nil {
		return EditorPort, fmt.Sprintf("dashboard.port is not read from %s (%v)", path, err), nil
	}
	section, err := Dashboard(data)
	if err != nil {
		return EditorPort, fmt.Sprintf("dashboard.port is not read from %s (%v)", path, err), nil
	}
	port, err = Port(section)
	if err != nil {
		return 0, "", err
	}
	if port == 0 {
		port = EditorPort
	}
	return port, "", nil
}

// The settings may be a link into the owner's dotfiles, so follow it and check
// the file that was opened.
func userFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, errors.New("cannot open it")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > userLimit {
		return nil, errors.New("not a readable file")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("other accounts can change it")
	}
	data, err := io.ReadAll(io.LimitReader(f, userLimit+1))
	if err != nil || len(data) > userLimit {
		return nil, errors.New("cannot read it")
	}
	return data, nil
}

// ReadOwned reads a file that decides who is trusted. Check the open descriptor,
// not just the pathname, and never block on a substituted FIFO. forbidden are
// the permission bits that the file may not have.
func ReadOwned(path string, limit int64, forbidden os.FileMode) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&forbidden != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Size() > limit {
		return nil, errors.New("untrusted or oversized file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("cannot read stable file")
	}
	return data, nil
}

// ReadKeys reads the local key set of a secure edge, which only its owner may open.
func ReadKeys(path string) ([]byte, error) { return ReadOwned(path, KeysLimit, 0077) }

// Config is a provider-neutral edge: a proxy that signs people in and passes
// on the RS256 token of one pinned issuer. Nothing is discovered or derived.
type Config struct {
	Port             int
	Issuer, Audience string
	Emails           []string
	Keys             *url.URL
	Header           string // canonical
}

// IsEdge tells such a section from a Cloudflare one. Either marker is enough:
// a half-written section must be refused as an edge, never taken for the other.
func IsEdge(remote Object) bool {
	_, issuer := remote["issuer"]
	_, header := remote["assertion_header"]
	return issuer || header
}

var (
	email     = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9.-]*[a-zA-Z0-9])?$")
	fieldName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
)

func invalid(key, want string) error {
	return fmt.Errorf("dashboard.remote.%s must be %s", key, want)
}

// Parse checks every key of an edge section. editor is the local port.
func Parse(remote Object, editor int) (*Config, error) {
	if _, mixed := remote["team"]; mixed {
		return nil, errors.New("dashboard.remote has both team (Cloudflare Access) and issuer or assertion_header (another secure edge): keep one of the two")
	}
	for key := range remote {
		if !slices.Contains([]string{"port", "issuer", "aud", "emails", "certs_url", "assertion_header"}, key) && key != "_note" && !strings.HasPrefix(key, "_note_") {
			return nil, errors.New("dashboard.remote has a key that a secure edge does not use")
		}
	}
	text := func(key string) string {
		var value string
		json.Unmarshal(remote[key], &value)
		return value
	}
	c := &Config{Issuer: text("issuer"), Audience: text("aud"), Header: http.CanonicalHeaderKey(text("assertion_header"))}
	if json.Unmarshal(remote["port"], &c.Port) != nil || c.Port < 1024 || c.Port > 65535 {
		return nil, invalid("port", "an integer 1024-65535")
	}
	if c.Port == editor {
		return nil, SamePort(editor)
	}
	issuer, err := url.Parse(c.Issuer)
	if err != nil || !exact(c.Issuer) || issuer.Scheme != "https" || !strings.HasPrefix(c.Issuer, "https://") || issuer.Hostname() == "" ||
		issuer.User != nil || strings.ContainsAny(c.Issuer, "?#") {
		return nil, invalid("issuer", "the exact https:// issuer of the tokens, without a query or a fragment")
	}
	if !exact(c.Audience) {
		return nil, invalid("aud", "the exact audience that the issuer writes for this dashboard")
	}
	if json.Unmarshal(remote["emails"], &c.Emails) != nil || len(c.Emails) == 0 || slices.ContainsFunc(c.Emails, func(s string) bool { return !email.MatchString(s) }) {
		return nil, invalid("emails", "a non-empty list of email addresses")
	}
	if c.Keys, err = KeySource(text("certs_url")); err != nil {
		return nil, err
	}
	if !headerAllowed(c.Header) {
		return nil, invalid("assertion_header", "Authorization, or the one header in which your proxy passes the token")
	}
	return c, nil
}

// SamePort is the refusal that the dashboard and the tunnel commands share.
func SamePort(editor int) error {
	return fmt.Errorf("dashboard.remote.port must differ from dashboard.port (%d here, %d when unset)", editor, EditorPort)
}

// exact values are compared byte for byte: a stray space is a mistake to fix.
func exact(s string) bool {
	return s != "" && len(s) <= 2048 && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
}

// KeySource checks where the signing keys are read.
func KeySource(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err == nil && u.User == nil && u.Fragment == "" && u.Opaque == "" {
		if u.Scheme == "https" && u.Hostname() != "" {
			return u, nil
		}
		if strings.HasPrefix(text, "file:///") && u.Host == "" && filepath.IsAbs(u.Path) && u.RawQuery == "" && !u.ForceQuery {
			return u, nil
		}
	}
	return nil, invalid("certs_url", "an https:// or file:// URL")
}

// A header that browsers, proxies or this server give another meaning cannot
// carry the assertion. Identity claims such as X-Forwarded-Email are never read.
func headerAllowed(name string) bool {
	if name == authorization {
		return true
	}
	if !fieldName.MatchString(name) {
		return false
	}
	switch name {
	case "Accept", "Cache-Control", "Connection", "Cookie", "Date", "Expect", "Forwarded", "From", "Host", "Keep-Alive", "Last-Event-Id",
		"Origin", "Pragma", "Range", "Referer", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "User-Agent", "Via", "X-Csrf-Token", "X-Real-Ip":
		return false
	}
	for _, prefix := range []string{"Accept-", "Access-Control-", "Cf-", "Content-", "If-", "Proxy-", "Sec-", "X-Forwarded-", "X-Talos-"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// Assertion returns the one token of a request, or "" when there is none, more
// than one, or another credential beside it. Nothing else about the request,
// such as a forwarded address or email, says who is asking.
func (c *Config) Assertion(h http.Header) string {
	for _, other := range []string{authorization, CloudflareHeader} {
		if other != c.Header && len(h.Values(other)) != 0 {
			return ""
		}
	}
	values := h.Values(c.Header)
	if len(values) != 1 {
		return ""
	}
	if c.Header != authorization {
		return values[0]
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.ContainsAny(token, " \t,") {
		return ""
	}
	return token
}
