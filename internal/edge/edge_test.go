package edge

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPortComesFromTheTrustedUserFileOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "talos.pipeline.json")
	check := func(name string, want int, noted, refused bool) {
		t.Helper()
		port, note, err := Local(path)
		if port != want || (note != "") != noted || (err != nil) != refused {
			t.Errorf("%s: port %d, note %q, error %v", name, port, note, err)
		}
	}
	if EditorPort != 7410 || RemotePort != 7411 {
		t.Fatal("the documented ports moved")
	}
	check("no user file", 7410, false, false)
	for _, tc := range []struct {
		name, text     string
		want           int
		noted, refused bool
	}{
		{"empty", `{}`, 7410, false, false},
		{"null", `{"dashboard":{"port":null}}`, 7410, false, false},
		{"custom", `{"dashboard":{"port":8300}}`, 8300, false, false},
		{"custom as text", `{"dashboard":{"port":" 8300 "}}`, 8300, false, false},
		{"another key twice", `{"agents":{},"agents":{},"dashboard":{"port":8300}}`, 8300, false, false},
		{"only a project entry", `{"projects":{"o/r":{"dashboard":{"port":9000}}}}`, 7410, false, false},
		{"only another case", `{"Dashboard":{"port":9000},"dashboard":{"Port":9000}}`, 7410, false, false},
		{"too low", `{"dashboard":{"port":80}}`, 0, false, true},
		{"zero", `{"dashboard":{"port":0}}`, 0, false, true},
		{"too high", `{"dashboard":{"port":70000}}`, 0, false, true},
		{"fraction", `{"dashboard":{"port":7410.5}}`, 0, false, true},
		{"text", `{"dashboard":{"port":"any"}}`, 0, false, true},
		{"twice", `{"dashboard":{"port":8300,"port":8301}}`, 7410, true, false},
		{"section twice", `{"dashboard":{"port":8300},"dashboard":{}}`, 7410, true, false},
		{"broken", `{"dashboard":`, 7410, true, false},
	} {
		write(t, path, tc.text, 0600)
		check(tc.name, tc.want, tc.noted, tc.refused)
	}
	write(t, path, `{"dashboard":{"port":8300}}`, 0666)
	check("a file others can write", 7410, true, false)
	// A link into the owner's dotfiles is an ordinary way to keep this file.
	target := filepath.Join(t.TempDir(), "mine.json")
	write(t, target, `{"dashboard":{"port":8300}}`, 0644)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	check("a link to the owner's file", 8300, false, false)
	if port, note, err := Local("talos.pipeline.json"); port != 7410 || note == "" || err != nil {
		t.Error("a relative path, which could be a checkout's file, was read")
	}
}

const section = `{"port":7411,"issuer":"https://id.example.invalid/realm/","aud":"talos-dashboard","emails":["Owner@Example.Invalid"],"certs_url":"https://id.example.invalid/keys","assertion_header":"Authorization"}`

func parse(t *testing.T, text string) (*Config, error) {
	t.Helper()
	var m Object
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return nil, err
	}
	if !IsEdge(m) {
		t.Fatalf("not taken for an edge: %s", text)
	}
	return Parse(m, 7410)
}

func TestEdgeSettingsAreExplicit(t *testing.T) {
	c, err := parse(t, section)
	if err != nil || c.Port != 7411 || c.Issuer != "https://id.example.invalid/realm/" || c.Audience != "talos-dashboard" || c.Header != "Authorization" || c.Keys.String() != "https://id.example.invalid/keys" {
		t.Fatalf("%+v: %v", c, err)
	}
	for _, good := range [][2]string{
		{`"https://id.example.invalid/keys"`, `"file:///private/keys.json"`},
		{`"assertion_header":"Authorization"`, `"assertion_header":"x-edge-assertion"`},
		{`"port":7411`, `"port":9000,"_note":"mine","_note_port":"why"`},
	} {
		if _, err := parse(t, strings.Replace(section, good[0], good[1], 1)); err != nil {
			t.Errorf("refused %s: %v", good[1], err)
		}
	}
	for _, tc := range []struct{ from, to, want string }{
		{`"port":7411`, `"port":7411,"team":"acme"`, "team"},
		{`"port":7411`, `"port":7411,"team":null`, "team"},
		{`"port":7411`, `"port":7410`, "must differ"},
		{`"port":7411`, `"port":80`, ".port"},
		{`"port":7411`, `"port":"7411"`, ".port"},
		{`"port":7411`, `"port":7411,"port":7412`, "duplicate"},
		{`"port":7411`, `"port":7411,"trust_forwarded_email":true`, "does not use"},
		{`"https://id.example.invalid/realm/"`, `"http://id.example.invalid"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `"https://user@id.example.invalid"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `"https://id.example.invalid/?a=b"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `"https://id.example.invalid/#x"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `" https://id.example.invalid"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `"https:///realm"`, ".issuer"},
		{`"https://id.example.invalid/realm/"`, `null`, ".issuer"},
		{`"issuer":"https://id.example.invalid/realm/",`, ``, ".issuer"},
		{`"talos-dashboard"`, `""`, ".aud"},
		{`"talos-dashboard"`, `"talos dashboard"`, ".aud"},
		{`"talos-dashboard"`, `["talos-dashboard"]`, ".aud"},
		{`["Owner@Example.Invalid"]`, `[]`, ".emails"},
		{`["Owner@Example.Invalid"]`, `["*@example.invalid x"]`, ".emails"},
		{`["Owner@Example.Invalid"]`, `["@example.invalid"]`, ".emails"},
		{`["Owner@Example.Invalid"]`, `"owner@example.invalid"`, ".emails"},
		{`"https://id.example.invalid/keys"`, `"http://id.example.invalid/keys"`, ".certs_url"},
		{`"https://id.example.invalid/keys"`, `"file://host/keys"`, ".certs_url"},
		{`"https://id.example.invalid/keys"`, `"file:relative.json"`, ".certs_url"},
		{`,"assertion_header":"Authorization"`, ``, ".assertion_header"},
		{`"certs_url":"https://id.example.invalid/keys",`, ``, ".certs_url"},
	} {
		text := strings.Replace(section, tc.from, tc.to, 1)
		if text == section {
			t.Fatalf("nothing to replace: %s", tc.from)
		}
		if _, err := parse(t, text); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.to, err)
		}
	}
	for _, header := range []string{"Cookie", "Host", "X-Forwarded-Email", "x-forwarded-user", "Forwarded", "X-Real-IP", "Cf-Access-Jwt-Assertion", "Cf-Connecting-Ip",
		"Proxy-Authorization", "Sec-Fetch-Site", "Origin", "User-Agent", "X-Talos-Token", "X-CSRF-Token", "Last-Event-ID", "X Edge", "X-Edge:", "", "X_Edge"} {
		if _, err := parse(t, strings.Replace(section, `:"Authorization"`, `:"`+header+`"`, 1)); err == nil {
			t.Errorf("took the assertion from %q", header)
		}
	}
	var cloudflare Object
	if json.Unmarshal([]byte(`{"port":7411,"team":"acme","aud":"tag","emails":["a@example.invalid"]}`), &cloudflare) != nil || IsEdge(cloudflare) {
		t.Error("a Cloudflare section was taken for another edge")
	}
}

func TestAssertionHasOnePlace(t *testing.T) {
	bearer, err := parse(t, section)
	if err != nil {
		t.Fatal(err)
	}
	named, err := parse(t, strings.Replace(section, `:"Authorization"`, `:"X-Edge-Assertion"`, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		c    *Config
		h    http.Header
		want string
	}{
		{"bearer", bearer, http.Header{"Authorization": {"Bearer a.b.c"}}, "a.b.c"},
		{"scheme in lower case", bearer, http.Header{"Authorization": {"bearer a.b.c"}}, "a.b.c"},
		{"identity headers are ignored", bearer, http.Header{"Authorization": {"Bearer a.b.c"}, "X-Forwarded-Email": {"other@example.invalid"}}, "a.b.c"},
		{"none", bearer, http.Header{}, ""},
		{"only identity headers", bearer, http.Header{"X-Forwarded-Email": {"owner@example.invalid"}, "X-Forwarded-For": {"127.0.0.1"}}, ""},
		{"basic", bearer, http.Header{"Authorization": {"Basic a.b.c"}}, ""},
		{"no scheme", bearer, http.Header{"Authorization": {"a.b.c"}}, ""},
		{"two headers", bearer, http.Header{"Authorization": {"Bearer a.b.c", "Bearer a.b.c"}}, ""},
		{"two in one", bearer, http.Header{"Authorization": {"Bearer a.b.c, Bearer a.b.c"}}, ""},
		{"two spaces", bearer, http.Header{"Authorization": {"Bearer  a.b.c"}}, ""},
		{"with Cloudflare's", bearer, http.Header{"Authorization": {"Bearer a.b.c"}, CloudflareHeader: {"a.b.c"}}, ""},
		{"Cloudflare's alone", bearer, http.Header{CloudflareHeader: {"a.b.c"}}, ""},
		{"named", named, http.Header{"X-Edge-Assertion": {"a.b.c"}}, "a.b.c"},
		{"named twice", named, http.Header{"X-Edge-Assertion": {"a.b.c", "a.b.c"}}, ""},
		{"named with a bearer", named, http.Header{"X-Edge-Assertion": {"a.b.c"}, "Authorization": {"Bearer a.b.c"}}, ""},
		{"a bearer instead", named, http.Header{"Authorization": {"Bearer a.b.c"}}, ""},
	} {
		if got := tc.c.Assertion(tc.h); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestKeyFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	write(t, path, `{"keys":[]}`, 0600)
	if _, err := ReadKeys(path); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0644, 0640, 0620} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadKeys(path); err == nil {
			t.Errorf("trusted a key set with mode %o", mode)
		}
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKeys(path + ".link"); err == nil {
		t.Error("followed a link to a key set")
	}
}
