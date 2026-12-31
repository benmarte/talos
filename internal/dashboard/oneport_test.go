package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/projectmap"
)

const (
	awayURL      = "https://talos.example.test"
	awayHost     = "talos.example.test"
	testPassword = "only for this test 42"
)

// A password hash at the lowest cost that the format takes.
var testHash = sync.OnceValue(func() string {
	salt := []byte("0123456789abcdef")
	key, err := pbkdf2.Key(sha256.New, testPassword, salt, 100_000, 32)
	if err != nil {
		panic(err)
	}
	return "pbkdf2-sha256$100000$" + base64.RawURLEncoding.EncodeToString(salt) + "$" + base64.RawURLEncoding.EncodeToString(key)
})

// onePort is a dashboard with an address of its own. acme/widget is what people
// may be given; hidden/vault is private, and everything about it is a marker.
type onePort struct {
	*liveFixture
	origin string
	local  *http.Client
	client *http.Client // keeps no cookies and follows nothing
	store  *access.Store
	vault  string
}

const marker = "CANARY"

func newOnePort(t *testing.T, trusted *access.Trusted) *onePort {
	t.Helper()
	f := &onePort{liveFixture: newLiveFixture(t)}
	now := time.Now().UTC()
	f.env = append(f.env, fmt.Sprintf("TALOS_NOW=%d", now.Unix()))
	f.vault = f.project("hidden/vault-"+marker, marker+"-dir")
	f.store = access.Open(f.home)
	f.change(func(s *access.State) error {
		s.Config.URL, s.Config.Trusted = awayURL, trusted
		for name, role := range map[string]access.Role{"ann": access.Admin, "vic": access.Viewer, "lim": access.Viewer} {
			u, err := s.Add(name, name+"@example.invalid", role, now)
			if err != nil {
				return err
			}
			u.Password = testHash()
			var given []access.Project
			if name == "lim" {
				given = []access.Project{{Slug: "acme/widget", Root: f.root}}
			}
			if err := s.SetProjects(u, name != "lim", given); err != nil {
				return err
			}
		}
		return nil
	})
	f.client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(f.client.CloseIdleConnections)
	f.origin, f.local = f.serve(true)
	return f
}

// project registers a checkout whose every fact carries the marker.
func (f *onePort) project(slug, folder string) string {
	f.t.Helper()
	root := filepath.Join(f.home, "src", folder)
	if err := os.MkdirAll(root, 0700); err != nil {
		f.t.Fatal(err)
	}
	root, _ = filepath.EvalSymlinks(root)
	for _, args := range [][]string{{"init", "-q", "--template=", "-b", "main"}, {"remote", "add", "origin", "https://github.com/" + slug + ".git"}} {
		cmd := exec.CommandContext(f.t.Context(), "git", args...)
		cmd.Dir, cmd.Env = root, f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			f.t.Fatalf("git: %v %s", err, out)
		}
	}
	f.write(filepath.Join(root, "talos.pipeline.json"), `{"vcs":{"provider":"github","repo":"`+slug+`"},"issues":{"label_filter":"`+marker+`-label"}}`)
	cfg, err := config.Load(f.t.Context(), root, f.env)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := projectmap.Publish(f.t.Context(), root, f.env, cfg, false); err != nil {
		f.t.Fatal(err)
	}
	f.event(root, `"event":"blocked","issue":4242,"summary":"`+marker+` /Users/`+marker+`/x ghp_`+marker+`"`, 0)
	f.event(root, `"event":"merged","issue":4243,"pr":4244`, 0)
	return root
}

// run keeps a live run of a project in the private records, as a driver does.
func (f *onePort) run(slug, root, id string, issue int) {
	f.t.Helper()
	folder := filepath.Join(f.home, "run-control", id)
	f.write(filepath.Join(f.home, "run-control", "active", id), "")
	f.write(filepath.Join(folder, "info"), control.Record{ID: id, Visible: true, Slug: slug, Issue: issue, PID: os.Getpid(), Worktree: root + "-tree", Owner: marker + "-owner", Started: time.Now().UnixNano()}.JSON())
	f.write(filepath.Join(folder, "stage"), fmt.Sprintf("developer %d\n", issue))
	f.write(filepath.Join(folder, "log"), marker+" log\n")
	live, err := os.OpenFile(filepath.Join(folder, "live"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { live.Close() })
	if err := syscall.Flock(int(live.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.t.Fatal(err)
	}
}

// event writes a line to a checkout's journal, days ago.
func (f *onePort) event(root, fields string, days int) {
	f.t.Helper()
	path := filepath.Join(root, ".git", "talos", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	fmt.Fprintf(file, `{%s,"ts":%q}`+"\n", fields, time.Now().UTC().AddDate(0, 0, -days).Add(-time.Minute).Format(time.RFC3339))
}

func (f *onePort) change(change func(*access.State) error) {
	f.t.Helper()
	if err := f.store.Update(change); err != nil {
		f.t.Fatal(err)
	}
}

func (f *onePort) share(slug, level string) {
	f.t.Helper()
	root := map[string]string{"acme/widget": f.root, "hidden/vault-" + marker: f.vault}[slug]
	f.change(func(s *access.State) error {
		s.Config.Public.Enabled = true
		return SetPublic(s, slug, "", root, level)
	})
}

type answer struct {
	status int
	header http.Header
	body   string
}

var nonces = regexp.MustCompile(`nonce[-=]["']?[0-9a-f]{64}`)

// plain is an answer without what differs each time.
func (a answer) plain() string {
	h := a.header.Clone()
	h.Del("Date")
	h.Del("Content-Length")
	return nonces.ReplaceAllString(fmt.Sprintf("%d %v %s", a.status, h, a.body), "nonce")
}

// send makes a request to the configured address, as a tunnel would pass it on.
func (f *onePort) send(method, path, body string, headers ...string) answer {
	f.t.Helper()
	r, err := http.NewRequestWithContext(f.t.Context(), method, f.origin+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	r.Host = awayHost
	r.Header.Set("Accept", "text/html")
	r.Header.Set("Cf-Connecting-Ip", "192.0.2.9")
	r.Header.Set("X-Forwarded-Proto", "https")
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			r.Host = headers[i+1]
		} else if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Add(headers[i], headers[i+1])
		}
	}
	res, err := f.client.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return answer{res.StatusCode, res.Header, string(raw)}
}

func (f *onePort) post(path string, body any, headers ...string) answer {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	return f.send("POST", path, string(raw), append([]string{"Origin", awayURL, "Content-Type", "application/json"}, headers...)...)
}

// signIn returns the headers of a signed-in browser and its form token.
func (f *onePort) signIn(name string) (cookie []string, csrf string) {
	f.t.Helper()
	got := f.post("/signin/password", map[string]string{"name": name, "password": testPassword})
	if got.status != 200 {
		f.t.Fatalf("sign-in of %s: %d %s", name, got.status, got.body)
	}
	set := got.header.Get("Set-Cookie")
	value, rest, _ := strings.Cut(set, ";")
	for _, want := range []string{"Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(rest, want) {
			f.t.Errorf("the session cookie has no %s: %s", want, rest)
		}
	}
	if !strings.HasPrefix(value, "__Host-talos_session=") || strings.Contains(rest, "Domain") {
		f.t.Error("the session cookie is not bound to its host")
	}
	cookie = []string{"Cookie", value}
	page := f.send("GET", "/account", "", cookie...)
	found := regexp.MustCompile(`name="csrf_token" value="([0-9a-f]{64})"`).FindStringSubmatch(page.body)
	if page.status != 200 || found == nil {
		f.t.Fatalf("no account page for %s: %d", name, page.status)
	}
	return cookie, found[1]
}

func (rt *route) example() string {
	switch rt.path {
	case "/map/*":
		return "/map/acme-widget.html"
	case "/maps/*", "/p/*", "/project/*", "/api/events/*", "/access/preview/*":
		return strings.TrimSuffix(rt.path, "*") + "acme/widget"
	case "/agent/*":
		return "/agent/qa?project=acme%2Fwidget"
	case "/api/settings/*":
		return "/api/settings/global"
	case "/changed":
		return "/changed?page=%2F"
	case "/api/history/run", "/api/history/log":
		return rt.path + "?run=" + strings.Repeat("x", 24) // no such run: TestHistoryByRole asks for real ones
	}
	return rt.path
}

// ── the table ────────────────────────────────────────────────────────────────

func TestRouteTableIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for i := range routes {
		rt := &routes[i]
		if rt.who == nobody || seen[rt.path] || !rt.away && !rt.local {
			t.Errorf("%s has no audience, is there twice or is nowhere", rt.path)
		}
		seen[rt.path] = true
		if path, _, _ := strings.Cut(rt.example(), "?"); findRoute(path) != rt {
			t.Errorf("%s is hidden by another route", rt.path)
		}
	}
	// Every address that a handler of this package compares with has to be in it.
	files, _ := filepath.Glob("*.go")
	literal := regexp.MustCompile(`(?:case|==|!=|HasPrefix\([^"]*|CutPrefix\([^"]*|,)\s*"(/[a-z][a-z0-9./-]*)"`)
	known := map[string]bool{"/usr/bin/osascript": true, "/usr/bin/zenity": true, "/usr/bin/kdialog": true, "/cdn-cgi/access/logout": true, "/map": true, "/api/": true, "/api/projects/": true, "/access/user/": true, "/access/": true}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(raw), -1) {
			path := m[1]
			if known[path] {
				continue
			}
			if strings.HasSuffix(path, "/") {
				path += "x"
			}
			if findRoute(path) == nil {
				t.Errorf("%s handles %s, which no route opens", file, m[1])
			}
		}
	}
	if findRoute("/access/user/new-thing") != nil || findRoute("/nothing") != nil || findRoute("/maps/") != nil {
		t.Error("an unknown address has a route")
	}
}

// Every route, asked by everybody.
func TestEveryRouteByRole(t *testing.T) {
	f := newOnePort(t, nil)
	f.share("acme/widget", Summary)
	viewer, viewerToken := f.signIn("vic")
	limited, limitedToken := f.signIn("lim")
	admin, adminToken := f.signIn("ann")
	people := []struct {
		name   string
		cookie []string
		csrf   string
		rank   audience
	}{{"visitor", nil, "", visitors}, {"viewer", viewer, viewerToken, viewers}, {"limited viewer", limited, limitedToken, viewers}, {"admin", admin, adminToken, admins}}
	before := snapshot(t, f.home, f.root)
	unknown := f.send("GET", "/nothing-here", "")
	for i := range routes {
		rt := &routes[i]
		path := rt.example()
		for _, p := range people {
			opened := rt.away || !rt.local || rt.who != operator
			allowed := opened && rt.who != operator && (rt.who == everyone || rt.who == visitors || p.rank >= rt.who)
			if !rt.post {
				if strings.HasPrefix(path, "/api/events") || path == "/api/fleet" {
					if allowed {
						continue // streams have tests of their own
					}
				}
				got := f.send("GET", path, "", p.cookie...)
				switch {
				case allowed && path == "/signin" && p.cookie != nil:
					if got.status != 303 {
						t.Errorf("%s %s: %d", p.name, path, got.status)
					}
				case allowed && strings.Contains(path, "?run="):
					if got.status != 404 || got.body != noRun {
						t.Errorf("%s: %s is not reached: %d", p.name, path, got.status)
					}
				case allowed && got.status != 200 && got.status != 204:
					t.Errorf("%s may open %s: %d", p.name, path, got.status)
				case !allowed && p.cookie == nil:
					if got.status != 303 || got.header.Get("Location") == "" || strings.Contains(got.body, "widget") {
						t.Errorf("%s got %d for %s", p.name, got.status, path)
					}
				case !allowed && got.status != 403 && got.status != 404:
					t.Errorf("%s got %d for %s", p.name, got.status, path)
				}
				// The other method opens nothing either.
				if got := f.post(strings.Split(path, "?")[0], struct{}{}, append(p.cookie, "X-Csrf-Token", p.csrf)...); got.status < 400 {
					t.Errorf("%s: POST %s: %d", p.name, path, got.status)
				}
				continue
			}
			with := func(csrf string) []string {
				if csrf == "" {
					return p.cookie
				}
				return append(append([]string{}, p.cookie...), "X-Csrf-Token", csrf)
			}
			body := map[string]any{"wrong": true} // nothing takes this, so nothing happens
			if !allowed {
				if got := f.post(path, body, with(p.csrf)...); got.status != 401 && got.status != 403 && got.status != 404 {
					t.Errorf("%s may send %s: %d", p.name, path, got.status)
				}
			}
			if got := f.send("GET", path, "", p.cookie...); got.status < 300 {
				t.Errorf("%s: GET %s: %d", p.name, path, got.status)
			}
			// Without the page's token, from another site or as a plain form.
			if rt.who != everyone {
				if got := f.post(path, body, with("")...); got.status != 401 && got.status != 403 && got.status != 404 && got.status != 415 {
					t.Errorf("%s without a token, %s: %d", p.name, path, got.status)
				}
				if got := f.post(path, body, with(strings.Repeat("0", 64))...); got.status < 400 {
					t.Errorf("%s with a made-up token, %s: %d", p.name, path, got.status)
				}
			}
			for _, bad := range [][]string{{"Origin", "https://evil.example"}, {"Origin", "null"}, {"Origin", "http://127.0.0.1:7410"}, {"Origin", "", "Sec-Fetch-Site", "cross-site"}, {"Origin", awayURL, "Sec-Fetch-Site", "same-site"}, {"Origin", awayURL, "Origin", awayURL}} {
				headers := append(with(p.csrf), "Content-Type", "application/json")
				if got := f.send("POST", path, `{}`, append(headers, bad...)...); got.status != 403 {
					t.Errorf("%s from %v, %s: %d", p.name, bad, path, got.status)
				}
			}
		}
		if !rt.post && rt.who != everyone && rt.who != visitors {
			// Nobody can tell an address that is there from one that is not.
			got := f.send("GET", path, "")
			path, _, _ = strings.Cut(path, "?")
			if strings.ReplaceAll(got.plain(), strings.NewReplacer("/", "%2F").Replace(path), "X") != strings.ReplaceAll(unknown.plain(), "%2Fnothing-here", "X") {
				t.Errorf("a visitor learns that %s is there:\n%s\n%s", path, got.plain(), unknown.plain())
			}
		}
	}
	if after := snapshot(t, f.root, filepath.Join(f.home, "maps"), filepath.Join(f.home, "run-control")); !strings.Contains(before, after[:min(200, len(after))]) {
		t.Error("a refused request changed a project")
	}
	// The operator's address knows none of the accounts, and the other way round.
	local := []string{"Host", strings.TrimPrefix(f.origin, "http://"), "Cf-Connecting-Ip", "", "X-Forwarded-Proto", ""}
	for _, path := range []string{"/", "/account", "/signin", "/p/acme/widget", "/global"} {
		got := f.send("GET", path, "", append(slices.Clone(admin), local...)...)
		if path == "/" {
			// The bare address is the public Fleet for everybody: the cookie adds nothing.
			if anyone := f.send("GET", path, "", local...); got.plain() != anyone.plain() {
				t.Errorf("an account's cookie changes / on this machine: %d", got.status)
			}
			continue
		}
		if got.status != 403 && got.status != 404 {
			t.Errorf("an account's cookie opens %s on this machine: %d", path, got.status)
		}
	}
}

// ── the public page ──────────────────────────────────────────────────────────

func TestPublicPageShowsOnlyWhatIsShared(t *testing.T) {
	f := newOnePort(t, nil)
	paths := []string{"/", "/p/acme/widget", "/p/hidden/vault-" + marker, "/p/acme/gone", "/changed?page=%2F", "/changed?page=%2Fp%2Facme%2Fwidget", "/changed?page=%2Fp%2Fhidden%2Fvault-" + marker,
		"/map/acme-widget.html", "/maps/hidden/vault-" + marker, "/api/maps", "/api/fleet", "/api/events", "/api/events/acme/widget", "/api/projects", "/api/runs", "/api/session", "/global", "/json", "/access", "/account",
		"/style.css", "/access.css", "/access.js", "/live.js", "/ui.js", "/menus.js", "/app.js", "/people.js", "/favicon.svg", "/alive", "/signin", "/enroll", "/robots.txt", "/%2e%2e/x", "/history", "/history?project=hidden%2Fvault-" + marker, "/history.js", "/history.css", "/api/history", "/api/history?project=acme%2Fwidget", "/api/history/run?run=" + strings.Repeat("d", 32), "/api/history/log?run=" + strings.Repeat("d", 32)}
	crawl := func() map[string]string {
		out := map[string]string{}
		for _, path := range paths {
			for _, accept := range []string{"text/html", "*/*"} {
				out[path+" "+accept] = f.send("GET", path, "", "Accept", "", "Accept", accept).plain()
			}
			out["POST "+path] = f.post(strings.Split(path, "?")[0], struct{}{}).plain()
		}
		return out
	}
	// Off: chosen projects change nothing, and a project's own file has no say.
	f.write(filepath.Join(f.root, "talos.pipeline.json"), `{"vcs":{"provider":"github","repo":"acme/widget"},"dashboard":{"public":true,"access":{"public":{"enabled":true}}}}`)
	closed := crawl()
	f.change(func(s *access.State) error { return SetPublic(s, "acme/widget", "", f.root, Stages) })
	for path, got := range crawl() {
		if got != closed[path] {
			t.Errorf("a project is shared while public is off: %s", path)
		}
	}
	if got := f.send("GET", "/", ""); got.status != 303 || got.header.Get("Location") != "/signin" {
		t.Errorf("closed dashboard: %d", got.status)
	}

	f.event(f.root, `"event":"merged","issue":7,"pr":70`, 0)
	f.event(f.root, `"event":"merged","issue":8,"pr":80`, 2)
	f.event(f.root, `"event":"merged","issue":9,"pr":90`, 20)
	f.event(f.root, `"event":"blocked","issue":55,"summary":"`+marker+` question"`, 0)
	f.event(f.root, `"event":"run_end","reason":"ci-pending","issue":56`, 0)
	f.run("acme/widget", f.root, strings.Repeat("c", 32), 4299) // live, holds no lane
	failed := filepath.Join(f.home, "run-control", strings.Repeat("d", 32))
	f.write(filepath.Join(f.home, "run-control", "recent"), strings.Repeat("d", 32)+"\n")
	f.write(filepath.Join(failed, "info"), control.Record{ID: strings.Repeat("d", 32), Visible: true, Slug: "acme/widget", Issue: 4298, PID: 99999999, Worktree: f.root, Owner: marker, Started: time.Now().UnixNano()}.JSON())
	f.write(filepath.Join(failed, "result"), "failed:state-unavailable\n")
	f.write(filepath.Join(failed, "ended"), "")
	f.share("acme/widget", Summary)
	time.Sleep(1600 * time.Millisecond) // the projection is kept for a moment
	open := crawl()
	page := f.send("GET", "/", "").body
	for _, want := range []string{"What we are building now", "acme/widget", ">Working<", "<b>2</b><span>merged in 7 days</span>", "Shared projects", `href="/signin">Sign in</a>`, "Have an account?"} {
		if !strings.Contains(page, want) {
			t.Errorf("the public page has no %q", want)
		}
	}
	// By default no word of what is in progress, or how far.
	for _, no := range []string{"in progress", "px-track", "mc-ringsvg", "In QA", "percent"} {
		if strings.Contains(page, no) {
			t.Errorf("the summary says %q", no)
		}
	}
	secrets := []string{marker, "hidden/", "vault", f.home, f.root, "#19", "#7", "4242", "quick", "m-one", "private log", "operator", fixtureEmail, "ann", "vic@", "csrf", "Log", "token", "github", "/map/", "/project/", "data-stream", "acme/gone", strings.Repeat("a", 32), "qa 19", "4299", "4298", "#5", "Lanes", "lane", "Waiting for", "Stop", "Tokens", "Needs you", "failed", "Guard stopped", "blocked"}
	for path, got := range open {
		if strings.HasPrefix(path, "/style.css") || strings.HasPrefix(path, "/access") || strings.HasPrefix(path, "/live.js") || strings.HasPrefix(path, "/ui.js") || strings.HasPrefix(path, "/menus.js") {
			continue // the same for every Talos
		}
		for _, secret := range secrets {
			if strings.Contains(got, secret) && !strings.Contains(path, secret) && !(strings.HasPrefix(path, "/enroll") || strings.HasPrefix(path, "/signin")) {
				t.Errorf("%s says %q", path, secret)
			}
		}
	}
	for path, got := range open {
		if strings.Contains(got, marker) && !strings.Contains(path, marker) {
			t.Errorf("%s has a marker of a private project", path)
		}
	}
	if s := f.send("GET", "/live.js", "").body; strings.Contains(s, "stop-lane") || strings.Contains(s, "csrf") {
		t.Error("the public script knows the stop control")
	}

	// Whatever happens in a private project changes not one byte or stamp.
	f.event(f.vault, `"event":"stage_start","stage":"developer","issue":5`, 0)
	for i := range 5 {
		f.event(f.vault, fmt.Sprintf(`"event":"merged","issue":%d,"pr":%d`, 100+i, 200+i), i)
	}
	f.project("hidden/second-"+marker, marker+"-two")
	f.run("hidden/vault-"+marker, f.vault, strings.Repeat("b", 32), 4242)
	f.write(filepath.Join(f.vault, ".git", "talos", "lanes", "1.json"), fmt.Sprintf(`{"worktree":%q,"issue":5,"role":"developer","pid":%d,"ts":%q,"stage_start":%q}`, f.vault, os.Getpid(), time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)))
	f.change(func(s *access.State) error { _, err := s.Add("new.person", "", access.Viewer, time.Now()); return err })
	time.Sleep(1600 * time.Millisecond)
	for path, got := range crawl() {
		if got != open[path] {
			t.Errorf("a private project shows in %s", path)
		}
	}

	// The stages are a choice of their own.
	stamp := f.send("GET", "/changed?page=%2F", "").body
	f.share("acme/widget", Stages)
	page = f.send("GET", "/", "").body
	for _, want := range []string{"2 changes in progress", "The furthest is in QA", `class="px-track"`, ">0%<"} { // #1759: only stage_start rows, so no step is done
		if !strings.Contains(page, want) {
			t.Errorf("the page with stages has no %q", want)
		}
	}
	if strings.Contains(page, "#19") || strings.Contains(page, marker) {
		t.Error("the stages name an issue or a private project")
	}
	if f.send("GET", "/changed?page=%2F", "").body == stamp {
		t.Error("an open page would not follow")
	}

	// A repository that takes an approved name for itself gets nothing.
	// With public pages on, / is then the empty public page: no project at all.
	f.change(func(s *access.State) error { s.Config.Public.Projects[0].Root = f.vault; return nil })
	empty := func(why string) {
		t.Helper()
		got := f.send("GET", "/", "")
		if got.status != 200 || !strings.Contains(got.body, "No project is shared yet") || strings.Contains(got.body, "acme/") || strings.Contains(got.body, marker) {
			t.Errorf("%s: %d", why, got.status)
		}
	}
	empty("a name without its checkout")
	if got := f.send("GET", "/p/acme/widget", ""); got.status != 303 {
		t.Errorf("a name without its checkout has a page: %d", got.status)
	}
	// Taken back: the project's page is told to sign in, with the answer of
	// everything else, and / is empty.
	f.share("acme/widget", Private)
	empty("after it was made private")
	for _, path := range []string{"/p/acme/widget", "/changed?page=%2Fp%2Facme%2Fwidget"} {
		if got := f.send("GET", path, "", "Accept", "", "Accept", "*/*"); got.status != 401 || got.body != "sign in first\n" {
			t.Errorf("%s after it was made private: %d", path, got.status)
		}
	}
}

// ── viewers ──────────────────────────────────────────────────────────────────

func TestViewerReadsAndChangesNothing(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, csrf := f.signIn("vic")
	for _, path := range []string{"/", "/map/acme-widget.html", "/maps/hidden/vault-" + marker} {
		got := f.send("GET", path, "", cookie...)
		if got.status != 200 || !strings.Contains(got.body, "vic") || !strings.Contains(got.body, ">Viewer<") || !strings.Contains(got.body, `action="/signout"`) {
			t.Errorf("%s: %d", path, got.status)
		}
		// Their own way out is the only form.
		page := regexp.MustCompile(`(?s)<form method="post" action="/signout">.*?</form>`).ReplaceAllString(got.body, "")
		hasNoControls(t, path, page)
		for _, no := range []string{f.home, f.root, "Private log", `href="/access"`, `href="/global"`, "/app.js", "/people.js", csrf} {
			if strings.Contains(page, no) {
				t.Errorf("%s shows a viewer %q", path, no)
			}
		}
	}
	if got := f.send("GET", "/", "", cookie...); !strings.Contains(got.body, "hidden/vault-"+marker) || !strings.Contains(got.body, "with no controls or settings") {
		t.Error("a viewer of all projects misses one")
	}
	if got := f.send("GET", "/live.js", "", cookie...); strings.Contains(got.body, "stop-lane") {
		t.Error("a viewer's script has the stop control")
	}
	if got := f.post("/stop-lane", map[string]string{"id": strings.Repeat("a", 32), "seen": "19:qa", "mode": "now"}, append(cookie, "X-Csrf-Token", csrf)...); got.status != 403 {
		t.Errorf("a viewer stops a lane: %d", got.status)
	}
	if _, err := os.Lstat(filepath.Join(f.home, "run-control", strings.Repeat("a", 32), "stop")); err == nil {
		t.Error("a stop was asked for")
	}
}

func TestLimitedViewerSeesOnlyTheirProjects(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, _ := f.signIn("lim")
	paths := []string{"/", "/map/acme-widget.html", "/maps/acme/widget", "/api/maps", "/changed?page=%2F", "/changed?page=%2Fmap%2Facme-widget.html", "/account", "/live.js", "/history", "/api/history"}
	crawl := func() map[string]string {
		out := map[string]string{}
		for _, path := range paths {
			got := f.send("GET", path, "", cookie...)
			if got.status != 200 {
				t.Errorf("%s: %d", path, got.status)
			}
			out[path] = got.plain()
		}
		return out
	}
	before := crawl()
	for path, got := range before {
		for _, no := range []string{marker, "hidden/", "acme/gone", "4242", f.home} {
			if strings.Contains(got, no) {
				t.Errorf("%s says %q", path, no)
			}
		}
	}
	if !strings.Contains(before["/"], "1 project you can see") || !strings.Contains(before["/api/maps"], `[{"slug":"acme/widget"`) {
		t.Error("their own project is not there")
	}
	// A project that is kept from them is answered as one that is not there.
	for _, pair := range [][2]string{{"/maps/hidden/vault-" + marker, "/maps/no/such"}, {"/map/hidden-vault-" + marker + ".html", "/map/no-such.html"}, {"/api/events/hidden/vault-" + marker, "/api/events/no/such"},
		{"/changed?page=%2Fmaps%2Fhidden%2Fvault-" + marker, "/changed?page=%2Fmaps%2Fno%2Fsuch"}} {
		one, other := f.send("GET", pair[0], "", cookie...), f.send("GET", pair[1], "", cookie...)
		if one.status != 404 || one.plain() != other.plain() {
			t.Errorf("%s: %d, and an unknown one: %d", pair[0], one.status, other.status)
		}
	}
	f.event(f.vault, `"event":"merged","issue":77,"pr":78`, 0)
	f.project("hidden/second-"+marker, marker+"-two")
	f.run("hidden/vault-"+marker, f.vault, strings.Repeat("b", 32), 4242)
	f.past(1, "hidden/vault-"+marker, f.vault, 4242, "failed:state-unavailable", time.Hour)
	f.write(filepath.Join(f.home, "talos.pipeline.json"), `{"projects":{"hidden/vault-`+marker+`":{"run":{"max_lanes":2}}}}`)
	for path, got := range crawl() {
		if got != before[path] {
			t.Errorf("another project shows in %s", path)
		}
	}
	f.event(f.root, `"event":"merged","issue":77,"pr":78`, 0)
	if f.send("GET", "/changed?page=%2F", "", cookie...).plain() == before["/changed?page=%2F"] {
		t.Error("their own project does not show")
	}
}

// ── streams ──────────────────────────────────────────────────────────────────

type stream struct {
	lines chan string
	ended chan struct{}
}

func (f *onePort) stream(path string, headers ...string) *stream {
	f.t.Helper()
	ctx, stop := context.WithCancel(f.t.Context())
	r, _ := http.NewRequestWithContext(ctx, "GET", f.origin+path, nil)
	r.Host = awayHost
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	res, err := client.Do(r)
	if err != nil || res.StatusCode != 200 {
		f.t.Fatalf("no stream %s: %v", path, err)
	}
	s := &stream{make(chan string, 100), make(chan struct{})}
	f.t.Cleanup(func() { stop(); res.Body.Close(); client.CloseIdleConnections() })
	go func() {
		defer close(s.ended)
		in := bufio.NewScanner(res.Body)
		for in.Scan() {
			select {
			case s.lines <- in.Text():
			default:
			}
		}
	}()
	return s
}

func TestStreamsEndWithTheSignIn(t *testing.T) {
	f := newOnePort(t, nil)
	account := func(name string, change func(*access.State, *access.User) error) func([]string, string) {
		return func([]string, string) {
			f.change(func(s *access.State) error { return change(s, s.Find(name)) })
		}
	}
	for name, end := range map[string]func(cookie []string, csrf string){
		"sign out": func(cookie []string, csrf string) {
			got := f.send("POST", "/signout", "csrf_token="+csrf, append(cookie, "Origin", awayURL, "Content-Type", "application/x-www-form-urlencoded")...)
			if got.status != 303 || !strings.Contains(got.header.Get("Set-Cookie"), "Max-Age=0") {
				t.Errorf("sign out: %d", got.status)
			}
		},
		"role":       account("vic", func(s *access.State, u *access.User) error { return s.SetRole(u, access.Admin) }),
		"disabled":   account("vic", func(s *access.State, u *access.User) error { return s.SetDisabled(u, true) }),
		"everywhere": account("vic", func(s *access.State, u *access.User) error { s.SignOut(u); return nil }),
		"password":   account("vic", func(s *access.State, u *access.User) error { s.NewInvite(u, time.Now()); return nil }),
		"projects": account("vic", func(s *access.State, u *access.User) error {
			return s.SetProjects(u, false, []access.Project{{Slug: "acme/widget", Root: f.root}})
		}),
		"expired": func([]string, string) {
			f.change(func(s *access.State) error {
				for i := range s.Sessions {
					s.Sessions[i].Seen = s.Sessions[i].Seen.Add(-25 * time.Hour)
					s.Sessions[i].Created = s.Sessions[i].Created.Add(-25 * time.Hour)
				}
				return nil
			})
		},
		"address closed": func([]string, string) { f.change(func(s *access.State) error { s.Close(); return nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			cookie, csrf := f.signIn("vic")
			var open []*stream
			for _, path := range []string{"/api/fleet", "/api/events", "/api/events/acme/widget"} {
				open = append(open, f.stream(path, cookie...))
			}
			mark := f.send("GET", "/session", "", cookie...)
			if mark.status != 200 || !strings.Contains(f.send("GET", "/account", "", cookie...).body, `<body data-as="`+strings.TrimSuffix(strings.TrimPrefix(mark.body, `{"as":"`), "\"}\n")+`"`) {
				t.Error("the page does not name the sign-in that it was made for:", mark.status, mark.body)
			}
			end(cookie, csrf)
			// From here on nothing is sent, whatever happens to the projects.
			f.event(f.root, `"event":"stage","issue":7,"stage":"after-the-end-`+strings.ReplaceAll(name, " ", "-")+`"`, 0)
			for _, path := range []string{"/session", "/changed?page=%2Fmap%2Facme-widget.html", "/api/maps", "/api/fleet", "/api/events", "/api/history"} {
				if got := f.send("GET", path, "", append(cookie, "Accept", "")...); name != "address closed" && got.status != 401 {
					t.Errorf("%s still answers the old cookie: %d", path, got.status)
				}
			}
			for i, s := range open {
				select {
				case <-s.ended:
				case <-time.After(4 * time.Second):
					t.Error("stream", i, "goes on")
				}
				for {
					select {
					case line := <-s.lines:
						if strings.Contains(line, "after-the-end-"+strings.ReplaceAll(name, " ", "-")) {
							t.Error("stream", i, "sent an event after the end")
						}
						continue
					default:
					}
					break
				}
			}
			if name != "address closed" {
				if got := f.send("GET", "/maps/acme/widget", "", cookie...); got.status != 303 {
					t.Errorf("the old cookie still opens a page: %d", got.status)
				}
			}
			f.change(func(s *access.State) error { // as it was
				s.Config.URL = awayURL
				u := s.Find("vic")
				u.Disabled, u.Password, u.Invite, u.Every, u.Projects = false, testHash(), nil, true, nil
				u.Role = access.Viewer
				return nil
			})
		})
	}
}

// A page is told apart by the sign-in that it was made for, and the public page at
// the same address by having none.
func TestPagesNameTheirSignIn(t *testing.T) {
	f := newOnePort(t, nil)
	f.share("acme/widget", Summary)
	named := regexp.MustCompile(`<body[^>]* data-as="([0-9a-f]{16})"`)
	seen := map[string]string{}
	for _, who := range []string{"vic", "vic", "ann"} {
		cookie, csrf := f.signIn(who)
		got := named.FindStringSubmatch(f.send("GET", "/", "", cookie...).body)
		if got == nil || seen[got[1]] != "" || strings.Contains(csrf, got[1]) {
			t.Fatal("no mark of its own for", who)
		}
		seen[got[1]] = who
		paths := []string{"/map/acme-widget.html", "/maps/acme/widget", "/account", "/history"}
		if who == "ann" {
			paths = append(paths, "/access", "/access/preview", "/global", "/project/acme/widget", "/json")
		}
		for _, path := range paths {
			page := f.send("GET", path, "", cookie...)
			if again := named.FindStringSubmatch(page.body); again == nil || again[1] != got[1] || strings.Count(page.body, ` src="/session.js"`) != 1 || strings.Contains(page.body, `<script src=`) {
				t.Errorf("%s does not watch its sign-in", path)
			}
		}
	}
	for _, got := range []answer{f.send("GET", "/", ""), f.send("GET", "/signin", ""), f.send("GET", "/changed?page=%2F", "")} {
		if got.status != 200 || strings.Contains(got.body, "data-as") || strings.Contains(got.body, "session.js") || strings.Contains(got.body, `"as"`) {
			t.Error("a visitor's page has a mark")
		}
	}
	if got := f.send("GET", "/session", "", "Accept", ""); got.status != 401 || got.plain() != f.send("GET", "/api/maps", "", "Accept", "").plain() {
		t.Error("a visitor learns something from /session:", got.status)
	}
}

func TestLimitedFleetStream(t *testing.T) {
	d := &dashboard{}
	d.runs.Home = t.TempDir()
	r, _ := http.NewRequest("GET", "/api/fleet", nil)
	who := &access.Principal{Role: access.Viewer}
	r = r.WithContext(context.WithValue(r.Context(), visitKey{}, &visit{who: who}))
	frame := []byte(`event: fleet` + "\n" + `data: [{"repo":"hidden/` + marker + `","issue":4,"stage":"qa","started_at":"x","updated_at":"y"}]` + "\n\n")
	if got := d.fleetFrame(r, frame); !bytes.Equal(got, []byte("event: fleet\ndata: []\n\n")) {
		t.Errorf("%s", got)
	}
	if got := d.fleetFrame(r, []byte("event: fleet\ndata: "+marker)); bytes.Contains(got, []byte(marker)) {
		t.Errorf("%s", got)
	}
}

// ── Cloudflare's mark ────────────────────────────────────────────────────────

func TestStaleCloudflareMark(t *testing.T) {
	const mark = "/?" + staleMark
	keys := offlineAccess(t)
	keys.now = time.Now()
	issuer := "https://acme.cloudflareaccess.com"
	jwt := func(claims map[string]any) string {
		all := map[string]any{"iss": issuer, "email": "vic@example.invalid"}
		for k, v := range claims {
			all[k] = v
		}
		return keys.sign(t, accessTestHeader, all)
	}
	trusted := &access.Trusted{Only: true, Team: "acme", Audience: "app", CertsURL: "file://" + keys.gate.cfg.certs.Path}
	f := newOnePort(t, trusted)
	f.share("acme/widget", Summary)
	// The older second port has the same trouble, and the same care.
	const header = "Cf-Access-Jwt-Assertion"
	good := jwt(nil)
	bad := map[string]string{
		"nothing": "", "the word alone": "unauthorized", "expired": jwt(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}),
		"another application": jwt(map[string]any{"aud": "other"}), "another team": jwt(map[string]any{"iss": "https://evil.cloudflareaccess.com"}),
		"tampered": good[:len(good)-6] + "AAAAAA", "somebody unknown": jwt(map[string]any{"email": "stranger@example.invalid"}),
	}
	got := f.send("GET", mark, "", header, good)
	if got.status != 303 || got.header.Get("Location") != "/" {
		t.Fatalf("a valid session with the mark: %d", got.status)
	}
	if got := f.send("GET", "/", "", header, good); got.status != 200 || !strings.Contains(got.body, "acme/widget") {
		t.Errorf("the clean address: %d", got.status)
	}
	for name, assertion := range bad {
		for _, path := range []string{mark, "/"} {
			if got := f.send("GET", path, "", header, assertion); got.status != 403 || got.header.Get("Location") != "" || strings.Contains(got.body, "widget") {
				t.Errorf("%s, %s: %d", name, path, got.status)
			}
		}
	}
	variants := []string{mark + "&" + staleMark, "/?__cf_access_message=ok", "/?__cf_access_message=", mark + "&next=%2Fglobal", mark + "&t=" + strings.Repeat("0", 64), "/?x=1&" + staleMark, "/map/acme-widget.html?" + staleMark, "/changed?page=%2F&" + staleMark, "/?__CF_ACCESS_MESSAGE=unauthorized"}
	for _, path := range variants {
		if got := f.send("GET", path, "", header, good); got.status != 403 {
			t.Errorf("%s: %d", path, got.status)
		}
	}
	if got := f.send("POST", mark, `{}`, header, good, "Origin", awayURL, "Content-Type", "application/json"); got.status < 400 {
		t.Errorf("POST with the mark: %d", got.status)
	}

	// Without the service, by the account's own sign-in, and on the public page.
	f.change(func(s *access.State) error { s.Config.Trusted = nil; return nil })
	cookie, _ := f.signIn("vic")
	if got := f.send("GET", mark, "", cookie...); got.status != 303 || got.header.Get("Location") != "/" {
		t.Errorf("a signed-in viewer with the mark: %d", got.status)
	}
	if got := f.send("GET", mark, ""); got.status != 303 || got.header.Get("Location") != "/signin" {
		t.Errorf("a visitor with the mark: %d %s", got.status, got.header.Get("Location"))
	}
	if got := f.send("GET", mark, "", "Host", strings.TrimPrefix(f.origin, "http://"), "Cf-Connecting-Ip", "", "X-Forwarded-Proto", ""); got.status != 403 {
		t.Errorf("the mark on this machine's address: %d", got.status)
	}
}

func TestStaleMarkOnTheOlderPort(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("")
	f.serve(true)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	base := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	with := func(token string) http.Header { return http.Header{"Cf-Access-Jwt-Assertion": {token}} }
	good := f.jwt(nil)
	if _, h := f.ask(client, "GET", base+"/?"+staleMark, 303, "", with(good)); h.Get("Location") != "/" {
		t.Error("not sent to the clean address")
	}
	f.ask(client, "GET", base+"/", 200, "", with(good))
	for _, token := range []string{"", "unauthorized", good[:len(good)-6] + "AAAAAA", f.jwt(map[string]any{"exp": 1}), f.jwt(map[string]any{"aud": "other"}), f.jwt(map[string]any{"email": "x@example.invalid"})} {
		if _, h := f.ask(client, "GET", base+"/?"+staleMark, 403, "", with(token)); h.Get("Location") != "" {
			t.Error("a refused visitor is sent on")
		}
	}
	for _, path := range []string{"/?" + staleMark + "&" + staleMark, "/?__cf_access_message=x", "/?" + staleMark + "&t=1", "/map/acme-widget.html?" + staleMark} {
		f.ask(client, "GET", base+path, 403, "", with(good))
	}
	f.ask(client, "POST", base+"/?"+staleMark, 404, "", with(good))
}

// ── this machine ─────────────────────────────────────────────────────────────

func TestLocalAddressStaysTheOperators(t *testing.T) {
	f := newOnePort(t, nil)
	f.share("acme/widget", Summary)
	host := strings.TrimPrefix(f.origin, "http://")
	here := func(method, path, body string, headers ...string) answer {
		return f.send(method, path, body, append([]string{"Host", host, "Cf-Connecting-Ip", "", "X-Forwarded-Proto", ""}, headers...)...)
	}
	// Somebody who types the address gets the public Fleet (localpublic_test.go);
	// every other address gets a way in, and nothing else.
	first := here("GET", "/nothing", "")
	if first.status != 403 || !strings.Contains(first.body, "talos ui") || !strings.Contains(first.body, "private link") {
		t.Errorf("no guidance: %d", first.status)
	}
	for _, path := range []string{"/global", "/map/acme-widget.html", "/?t=" + strings.Repeat("0", 64), "/access", "/account"} {
		if got := here("GET", path, ""); got.plain() != first.plain() {
			t.Errorf("%s is answered differently: %d", path, got.status)
		}
	}
	for _, no := range []string{"widget", f.home, "ann", "csrf", "<script", "?t="} {
		if strings.Contains(first.body, no) {
			t.Errorf("the guidance says %q", no)
		}
	}
	if got := here("GET", "/", "", "Accept", "", "Accept", "*/*"); got.status != 403 || got.body != "forbidden\n" {
		t.Errorf("a program gets %d %q", got.status, got.body)
	}

	// The key works only from a page of this very address.
	_, key, _ := StatusAddress(f.home)
	if key == "" {
		t.Fatal("no key")
	}
	link := here("GET", "/?t="+key, "")
	if link.status != 200 || link.header.Get("Set-Cookie") != "" || strings.Contains(link.body, key) {
		t.Errorf("the link gives a cookie to whoever asks: %d", link.status)
	}
	for name, headers := range map[string][]string{
		"no origin": {"X-Talos-Token", key}, "another origin": {"X-Talos-Token", key, "Origin", awayURL}, "a wrong key": {"X-Talos-Token", strings.Repeat("0", 64), "Origin", f.origin},
		"cross site": {"X-Talos-Token", key, "Origin", f.origin, "Sec-Fetch-Site", "cross-site"},
	} {
		if got := here("POST", "/local", "", headers...); got.status != 403 || got.header.Get("Set-Cookie") != "" {
			t.Errorf("%s: %d", name, got.status)
		}
	}
	in := here("POST", "/local", "", "X-Talos-Token", key, "Origin", f.origin)
	cookie, _, _ := strings.Cut(in.header.Get("Set-Cookie"), ";")
	if in.status != 204 || !strings.HasPrefix(cookie, cookieName+"=") {
		t.Fatalf("the key does not open this machine's address: %d", in.status)
	}
	fleet := here("GET", "/", "", "Cookie", cookie)
	if fleet.status != 200 || !strings.Contains(fleet.body, `href="/access"`) || !strings.Contains(fleet.body, `href="/global"`) || !strings.Contains(fleet.body, `data-stop="now"`) || strings.Contains(fleet.body, `action="/signout"`) {
		t.Errorf("the operator's Fleet: %d", fleet.status)
	}
	if got := here("GET", "/global", "", "Cookie", cookie); !strings.Contains(got.body, "Open Users &amp; access") {
		t.Error("the global settings do not lead to Users & access")
	}

	// What came through a proxy is not from this machine, whatever its Host says.
	for _, name := range []string{"Cf-Connecting-Ip", "Cf-Ray", "X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "Via", "X-Real-Ip", "Cdn-Loop", "X-Original-Host", "Tailscale-User-Login"} {
		for _, path := range []string{"/", "/?t=" + key} {
			if got := here("GET", path, "", "Cookie", cookie, name, "203.0.113.5"); got.status != 403 {
				t.Errorf("%s: %d", name, got.status)
			}
		}
		if got := here("POST", "/local", "", "X-Talos-Token", key, "Origin", f.origin, name, "x"); got.status != 403 {
			t.Errorf("%s with the key: %d", name, got.status)
		}
	}
	// The local cookie and key mean nothing at the other address.
	for _, headers := range [][]string{{"Cookie", cookie}, {"X-Talos-Token", key}} {
		if got := f.send("GET", "/global", "", headers...); got.status != 303 && got.status != 403 {
			t.Errorf("%s at the address: %d", headers[0], got.status)
		}
	}
	if got := f.send("GET", "/?t="+key, ""); got.status != 303 || strings.Contains(got.header.Get("Location"), key) {
		t.Errorf("the key at the address: %d %s", got.status, got.header.Get("Location"))
	}
	// Any other name is nobody's.
	for _, other := range []string{"evil.example", "talos.example.test.", "talos.example.test:7410", "127.0.0.1", "[::1]", "0.0.0.0:7410", "localhost", ""} {
		if other == "" {
			continue
		}
		if got := f.send("GET", "/", "", "Host", other); got.status != 403 || got.body != "forbidden\n" {
			t.Errorf("Host %s: %d", other, got.status)
		}
	}
	// http outside is refused where the proxy says so.
	if got := f.send("GET", "/signin", "", "X-Forwarded-Proto", "", "X-Forwarded-Proto", "http"); got.status != 403 {
		t.Errorf("plain http outside: %d", got.status)
	}
}

// A dashboard that nobody gave an address is as it was: no account, no sign-in
// page, no other Host.
func TestWithoutAnAddressNothingOpens(t *testing.T) {
	f := newLiveFixture(t)
	origin, local := f.serve(true)
	one := &onePort{liveFixture: f, origin: origin, client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}}
	defer one.client.CloseIdleConnections()
	for _, path := range []string{"/", "/signin", "/p/acme/widget", "/account"} {
		if got := one.send("GET", path, ""); got.status != 403 {
			t.Errorf("%s at another name: %d", path, got.status)
		}
	}
	for _, path := range []string{"/signin", "/account", "/enroll", "/p/acme/widget", "/api/maps"} {
		f.ask(local, "GET", origin+path, 404, "", nil)
	}
	fleet, _ := f.ask(local, "GET", origin+"/", 200, "", nil)
	settings, _ := f.ask(local, "GET", origin+"/global", 200, "", nil)
	if strings.Contains(fleet+settings, `href="/access"`) || strings.Contains(fleet+settings, "/access.css") {
		t.Error("a page changed though the dashboard has no address")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "access")); err == nil {
		t.Error("serving made access files")
	}
}

// ── people ───────────────────────────────────────────────────────────────────

func TestInviteOverHTTP(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, csrf := f.signIn("ann")
	admin := func(path string, body any) answer {
		return f.post(path, body, append(cookie, "X-Csrf-Token", csrf)...)
	}
	for name, body := range map[string]map[string]any{
		"no projects":     {"name": "rosa", "role": "viewer"},
		"unknown project": {"name": "rosa", "role": "viewer", "projects": []string{"no/such"}},
		"bad role":        {"name": "rosa", "role": "owner", "all": true},
		"no role":         {"name": "rosa", "all": true},
	} {
		if got := admin("/access/user/add", body); got.status != 422 {
			t.Errorf("%s: %d", name, got.status)
		}
	}
	got := admin("/access/user/add", map[string]any{"name": "rosa", "role": "viewer", "projects": []string{"acme/widget"}})
	var made struct{ Code, Name, Address string }
	if got.status != 200 || json.Unmarshal([]byte(got.body), &made) != nil || made.Address != awayURL+"/enroll" || len(made.Code) < 20 {
		t.Fatalf("invite: %d %s", got.status, got.body)
	}
	if got.header.Get("Cache-Control") != "no-store" {
		t.Error("a cache may keep the answer with the link")
	}
	page := f.send("GET", "/enroll", "")
	if page.header.Get("Referrer-Policy") != "no-referrer" || page.header.Get("Cache-Control") != "no-store" || strings.Contains(page.header.Get("Content-Security-Policy"), "http") {
		t.Errorf("the link's page: %v", page.header)
	}
	for _, path := range []string{"/access", "/account"} {
		if strings.Contains(f.send("GET", path, "", cookie...).body, made.Code) {
			t.Error("the code is shown again in", path)
		}
	}
	files := func() string {
		out := ""
		names, _ := filepath.Glob(filepath.Join(f.store.Dir(), "*"))
		for _, name := range names {
			raw, _ := os.ReadFile(name)
			out += string(raw)
		}
		return out
	}
	if raw := files(); strings.Contains(raw, made.Code) || strings.Contains(raw, strings.ReplaceAll(made.Code, "-", "")) || !strings.Contains(raw, "account-added") {
		t.Error("the code is in a file")
	}
	enroll := func(code string) answer {
		return f.post("/signin/enroll", map[string]string{"name": "rosa", "code": code, "password": "another long phrase 7"})
	}
	if got := enroll("AAAAA-BBBBB-CCCCC-DDDDD"); got.status != 401 {
		t.Errorf("a made-up code: %d", got.status)
	}
	in := enroll(made.Code)
	if in.status != 200 || in.header.Get("Set-Cookie") == "" {
		t.Fatalf("enroll: %d %s", in.status, in.body)
	}
	if got := enroll(made.Code); got.status != 401 {
		t.Errorf("the link works twice: %d", got.status)
	}
	session, _, _ := strings.Cut(in.header.Get("Set-Cookie"), ";")
	if got := f.send("GET", "/", "", "Cookie", session); got.status != 200 || strings.Contains(got.body, marker) {
		t.Errorf("the new viewer's Fleet: %d", got.status)
	}

	// Two people cannot open one link: exactly one gets in.
	if got := admin("/access/user/add", map[string]any{"name": "kim", "role": "viewer", "all": true}); json.Unmarshal([]byte(got.body), &made) != nil {
		t.Fatal(got.body)
	}
	results := make(chan int, 4)
	for range 4 {
		go func() {
			results <- f.post("/signin/enroll", map[string]string{"name": "kim", "code": made.Code, "password": "another long phrase 7"}).status
		}()
	}
	in200 := 0
	for range 4 {
		if <-results == 200 {
			in200++
		}
	}
	if in200 != 1 {
		t.Errorf("%d browsers used one link", in200)
	}
}

func TestPeopleOverHTTP(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, csrf := f.signIn("ann")
	id := func(name string) string {
		s, err := f.store.State()
		if err != nil || s.Find(name) == nil {
			t.Fatal(name, err)
		}
		return s.Find(name).ID
	}
	admin := func(path string, body any) answer {
		return f.post(path, body, append(cookie, "X-Csrf-Token", csrf)...)
	}
	viewer, _ := f.signIn("vic")
	page := f.send("GET", "/access", "", cookie...)
	for _, want := range []string{"Users &amp; access", "Project visibility", "No self sign-up", "Add user", "acme/widget", "Public summary", "Public with stages", `data-user="lim"`, "Active now", "You"} {
		if !strings.Contains(page.body, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	for _, no := range []string{testHash(), "pbkdf2", f.home, f.root} {
		if strings.Contains(page.body, no) {
			t.Errorf("the page shows %q", no)
		}
	}
	// The last admin stays, whichever way it is tried.
	for path, body := range map[string]map[string]any{
		"/access/user/role": {"id": id("ann"), "role": "viewer"}, "/access/user/disable": {"id": id("ann"), "on": true}, "/access/user/remove": {"id": id("ann")}, "/access/user/code": {"id": id("ann")},
	} {
		if got := admin(path, body); got.status != 422 {
			t.Errorf("%s takes the last admin away: %d %s", path, got.status, got.body)
		}
	}
	if got := admin("/access/user/projects", map[string]any{"id": id("vic"), "projects": []string{"acme/widget"}}); got.status != 200 {
		t.Fatalf("projects: %d %s", got.status, got.body)
	}
	if got := f.send("GET", "/", "", viewer...); got.status != 303 {
		t.Errorf("the viewer's old sign-in still works: %d", got.status)
	}
	viewer, _ = f.signIn("vic")
	if got := f.send("GET", "/", "", viewer...); got.status != 200 || strings.Contains(got.body, marker) {
		t.Error("the new limit does not hold")
	}
	if got := admin("/access/user/disable", map[string]any{"id": id("vic"), "on": true}); got.status != 200 || f.send("GET", "/", "", viewer...).status != 303 {
		t.Error("a disabled account is still in")
	}
	if got := f.post("/signin/password", map[string]string{"name": "vic", "password": testPassword}); got.status != 401 {
		t.Errorf("a disabled account signs in: %d", got.status)
	}
	if got := admin("/access/user/remove", map[string]any{"id": id("vic")}); got.status != 200 {
		t.Errorf("delete: %d", got.status)
	}
	// Two admins at once.
	f.change(func(s *access.State) error { return s.SetRole(s.Find("lim"), access.Admin) })
	other, otherToken := f.signIn("lim")
	results := make(chan int, 2)
	ids := [2]string{id("lim"), id("ann")}
	go func() { results <- admin("/access/user/role", map[string]any{"id": ids[0], "role": "viewer"}).status }()
	go func() {
		results <- f.post("/access/user/remove", map[string]any{"id": ids[1]}, append(other, "X-Csrf-Token", otherToken)...).status
	}()
	<-results
	<-results
	s, err := f.store.State()
	if err != nil {
		t.Fatal(err)
	}
	left := 0
	for _, u := range s.Users {
		if u.Role == access.Admin && !u.Disabled && u.Ready() {
			left++
		}
	}
	if left != 1 {
		t.Errorf("%d admins are left", left)
	}
}

// Changes of people need somebody who proved who they are lately.
func TestSensitiveChangesNeedProof(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, csrf := f.signIn("ann")
	headers := append(cookie, "X-Csrf-Token", csrf)
	f.change(func(s *access.State) error {
		for i := range s.Sessions {
			s.Sessions[i].Proved = s.Sessions[i].Proved.Add(-time.Hour)
		}
		return nil
	})
	public := func() answer { return f.post("/access/public", map[string]any{"on": true}, headers...) }
	if got := public(); got.status != 403 || !strings.Contains(got.body, `"reason":"confirm"`) {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if got := f.post("/account/confirm", map[string]string{"password": "wrong wrong wrong"}, headers...); got.status != 401 {
		t.Errorf("a wrong password confirms: %d", got.status)
	}
	if got := f.post("/account/confirm", map[string]string{"password": testPassword}, headers...); got.status != 200 {
		t.Errorf("confirm: %d %s", got.status, got.body)
	}
	if got := public(); got.status != 200 {
		t.Errorf("after confirming: %d", got.status)
	}
}

func TestSignInLimitsOverHTTP(t *testing.T) {
	f := newOnePort(t, nil)
	try := func(name string) answer {
		return f.post("/signin/password", map[string]string{"name": name, "password": "wrong wrong wrong"})
	}
	var known, unknown []string
	for range 6 {
		a, b := try("vic"), try("nobody-here")
		a.header.Del("Retry-After") // counts down between the two
		b.header.Del("Retry-After")
		known, unknown = append(known, a.plain()), append(unknown, b.plain())
	}
	for i := range known {
		if known[i] != unknown[i] {
			t.Errorf("attempt %d tells that the account is there:\n%s\n%s", i, known[i], unknown[i])
		}
	}
	if got := try("vic"); got.status != 429 || got.header.Get("Retry-After") == "" {
		t.Errorf("no limit: %d", got.status)
	}
	raw, _ := os.ReadFile(filepath.Join(f.store.Dir(), "audit.jsonl"))
	if bytes.Contains(raw, []byte("nobody-here")) || bytes.Contains(raw, []byte("wrong wrong")) || !bytes.Contains(raw, []byte("sign-in-failed")) {
		t.Errorf("the private record holds what somebody typed, or nothing: %s", raw)
	}
}

// What the operator's own pages and saved copies hold is not who has an account.
func TestSignInStateIsInNoPageOrSavedCopy(t *testing.T) {
	f := newOnePort(t, nil)
	cookie, _ := f.signIn("ann")
	f.change(func(s *access.State) error {
		_, err := s.Add("zzcanary", "zzcanary@example.test", access.Viewer, time.Now())
		return err
	})
	state, err := f.store.State()
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"zzcanary", "pbkdf2", testHash(), awayHost, state.Users[0].ID, state.Sessions[0].Hash, cookie[1]}
	clean := func(where, text string) {
		for _, one := range secrets {
			if strings.Contains(text, one) {
				t.Errorf("%s has sign-in state: %q", where, one)
			}
		}
	}
	host := strings.TrimPrefix(f.origin, "http://")
	_, key, _ := StatusAddress(f.home)
	in := f.send("POST", "/local", "", "Host", host, "Cf-Connecting-Ip", "", "X-Forwarded-Proto", "", "X-Talos-Token", key, "Origin", f.origin)
	mine, _, _ := strings.Cut(in.header.Get("Set-Cookie"), ";")
	for _, path := range append([]string{"/", "/map/acme-widget.html", "/api/projects", "/api/session", "/api/settings/global", "/json?project=acme%2Fwidget"}, editorPages...) {
		got := f.send("GET", path, "", "Host", host, "Cf-Connecting-Ip", "", "X-Forwarded-Proto", "", "Cookie", mine)
		if got.status != 200 {
			t.Errorf("%s: %d", path, got.status)
		}
		clean(path, got.body)
	}
	for _, path := range []string{"/", "/map/acme-widget.html", "/global", "/json?file=global", "/json?project=acme%2Fwidget", "/project/acme/widget", "/api/projects", "/api/session"} {
		got := f.send("GET", path, "", cookie...)
		clean("an admin's "+path, got.body)
	}
	cfg, err := config.Load(t.Context(), f.root, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectmap.Publish(t.Context(), f.root, f.env, cfg, false); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{f.home, f.root} {
		filepath.WalkDir(root, func(path string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() && path == f.store.Dir() {
				return filepath.SkipDir
			}
			if err == nil && e.Type().IsRegular() {
				raw, _ := os.ReadFile(path)
				clean(path, string(raw))
			}
			return nil
		})
	}
	names, _ := filepath.Glob(filepath.Join(f.store.Dir(), "*"))
	for _, name := range names {
		if info, err := os.Lstat(name); err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("%s can be read by others", filepath.Base(name))
		}
	}
	if info, err := os.Lstat(f.store.Dir()); err != nil || info.Mode().Perm() != 0700 {
		t.Error("the access folder is open to others")
	}
}
