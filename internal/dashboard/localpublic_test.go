package dashboard

import (
	"regexp"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/access"
)

// TestBareLocalAddressShowsThePublicFleet: a browser on this machine that types
// the bare address, without the key, gets the Fleet the owner made public and
// nothing else: no private project, path, control, script or key, with the way
// in for the operator (talos ui) and an account (the dashboard's own address).
// With nothing public it is an empty page. Wrong hosts (DNS rebinding), relayed
// requests, foreign origins, bad keys and bad cookies get what they always got,
// programs keep the plain refusal, and the operator's key still opens the
// operator's Fleet.
func TestBareLocalAddressShowsThePublicFleet(t *testing.T) {
	f := newOnePort(t, nil)
	f.share("acme/widget", Summary)
	host := strings.TrimPrefix(f.origin, "http://")
	here := func(method, path string, headers ...string) answer {
		return f.send(method, path, "", append([]string{"Host", host, "Cf-Connecting-Ip", "", "X-Forwarded-Proto", ""}, headers...)...)
	}
	private := []string{f.home, f.root, f.vault, "vault-", "csrf", "data-csrf", "app.js", "people.js", "<script", "?t=", `href="/access"`, `href="/global"`, `data-stop="now"`, `action="/`, "needs its private link"}
	clean := func(name string, a answer) {
		t.Helper()
		for _, no := range private {
			if strings.Contains(a.body, no) {
				t.Errorf("%s says %q", name, no)
			}
		}
	}

	page := here("GET", "/")
	if page.status != 200 || !strings.Contains(page.body, "Public status") || !strings.Contains(page.body, "talos ui") ||
		!strings.Contains(page.body, `href="`+awayURL+`/signin"`) || !strings.Contains(page.body, `href="`+awayURL+`/p/acme/widget"`) {
		t.Fatalf("the public Fleet: %d\n%s", page.status, page.body)
	}
	clean("the public Fleet", page)
	if csp := page.header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'none'") || page.header.Get("Set-Cookie") != "" {
		t.Errorf("headers: csp %q, cookie %q", csp, page.header.Get("Set-Cookie"))
	}
	if head := here("HEAD", "/"); head.status != 200 || head.body != "" {
		t.Errorf("HEAD: %d %q", head.status, head.body)
	}
	if got := here("GET", "/", "Cookie", cookieName+"="+strings.Repeat("0", 64)); got.status != 200 || strings.Contains(got.body, `data-stop="now"`) {
		t.Errorf("a bad cookie: %d", got.status)
	}

	refused := here("GET", "/nothing").plain()
	for name, headers := range map[string][]string{
		"a bad key":        nil,
		"another origin":   {"Origin", awayURL},
		"a relayed host":   {"X-Forwarded-Host", host},
		"a relayed client": {"X-Forwarded-For", "203.0.113.9"},
		"a rebound name":   {"Host", "rebind.example.test:" + strings.Split(host, ":")[1]},
	} {
		path := "/"
		if name == "a bad key" {
			path = "/?t=" + strings.Repeat("0", 64)
		}
		got := here("GET", path, headers...)
		if got.status != 403 || strings.Contains(got.body, "Public status") {
			t.Errorf("%s: %d", name, got.status)
		}
		if name == "a bad key" && got.plain() != refused {
			t.Errorf("a bad key is answered differently")
		}
	}
	// Checked after the loopback, Host, relay and Origin checks (lane 2 #2):
	// every relayed header still ends it.
	for _, name := range []string{"Cf-Connecting-Ip", "Cf-Ray", "X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "Via", "X-Real-Ip", "Cdn-Loop", "X-Original-Host", "Tailscale-User-Login", "True-Client-Ip"} {
		if got := here("GET", "/", name, "x"); got.status != 403 || strings.Contains(got.body, "Public status") {
			t.Errorf("relayed by %s: %d", name, got.status)
		}
	}
	// Nothing but the page opens without the key (lane 2 #1, #3): no asset,
	// script, stream, stamp or operator answer.
	for _, path := range []string{"/style.css", "/ui.js", "/live.js", "/app.js", "/people.js", "/api/fleet", "/api/events", "/api/runs",
		"/api/session", "/api/history", "/history", "/changed?page=%2F", "/changed?page=%2Fmaps%2Facme%2Fwidget", "/maps/acme/widget", "/global", "/access"} {
		if got := here("GET", path); got.status != 403 || strings.Contains(got.body, "widget") {
			t.Errorf("%s without the key: %d", path, got.status)
		}
	}
	if got := here("GET", "/", "Accept", "", "Accept", "*/*"); got.status != 403 || got.body != "forbidden\n" {
		t.Errorf("a program gets %d %q", got.status, got.body)
	}
	if got := here("POST", "/"); got.status == 200 || strings.Contains(got.body, "Public status") {
		t.Errorf("POST: %d", got.status)
	}

	// Public pages on with nothing approved: an empty page here and at the
	// dashboard's address, with no project and no detail.
	f.change(func(s *access.State) error {
		s.Config.Public.Projects = nil
		return nil
	})
	for name, got := range map[string]answer{"here": here("GET", "/"), "away": f.send("GET", "/", "")} {
		if got.status != 200 || !strings.Contains(got.body, "There is nothing to show at the moment.") || strings.Contains(got.body, "widget") ||
			strings.Contains(got.body, "acme/") || strings.Contains(got.body, f.vault) || strings.Contains(got.body, f.home) {
			t.Errorf("%s, nothing approved: %d\n%s", name, got.status, got.body)
		}
		if name == "here" {
			clean(name+", nothing approved", got)
		}
	}

	// Nothing public, and no address of its own: an empty page, no link.
	f.change(func(s *access.State) error {
		s.Config.Public.Enabled = false
		s.Config.URL = ""
		return nil
	})
	empty := here("GET", "/")
	if empty.status != 200 || !strings.Contains(empty.body, "Nothing is public here") || strings.Contains(empty.body, "widget") ||
		signInLink.MatchString(empty.body) || !strings.Contains(empty.body, "talos ui") {
		t.Errorf("the empty page: %d\n%s", empty.status, empty.body)
	}
	clean("the empty page", empty)
	if away := f.send("GET", "/", ""); away.status == 200 {
		t.Errorf("public pages off: the dashboard's address shows a page to a visitor")
	}
}

// signInLink is a link to a sign-in page, not a style rule that names one.
var signInLink = regexp.MustCompile(`<a\b[^>]*\bhref="[^"]*/signin"`)

func TestSignInSite(t *testing.T) {
	for raw, want := range map[string]string{
		"https://talos.example.test":      "https://talos.example.test",
		"http://127.0.0.1:7411":           "http://127.0.0.1:7411",
		"":                                "",
		"javascript:alert(1)":             "",
		"https://u:p@talos.example.test":  "",
		"https://talos.example.test/x":    "",
		"https://talos.example.test?a=1":  "",
		`https://talos.example.test"><b>`: "",
		"ftp://talos.example.test":        "",
		"//talos.example.test":            "",
	} {
		if got := signInSite(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}
