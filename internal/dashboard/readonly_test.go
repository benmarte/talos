package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/webui"
)

// liveFixture is a private home with two checkouts, one of them gone, a lane
// that a live, visible run holds, and settings worth protecting.
type liveFixture struct {
	t                   *testing.T
	home, root, journal string
	env                 []string
	jwt                 func(map[string]any) string
	port                int // of the remote listener
}

const fixtureEmail = "owner@example.invalid"

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func newLiveFixture(t *testing.T) *liveFixture {
	t.Helper()
	f := &liveFixture{t: t, home: t.TempDir(), port: freePort(t)}
	f.env = []string{"HOME=" + f.home, "TALOS_HOME=" + f.home, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "TALOS_PROFILE_RUNNER_OPTIONAL=1", "TALOS_SETTINGS_NO_OPEN=1"}
	f.write(filepath.Join(f.home, "spare.pipeline.json"), `{}`)
	for _, name := range []string{"gone", "widget"} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q", "--template=", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/" + name + ".git"}} {
			cmd := exec.CommandContext(t.Context(), "git", args...)
			cmd.Dir, cmd.Env = root, f.env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, out)
			}
		}
		f.write(filepath.Join(root, "talos.pipeline.json"), `{"vcs":{"provider":"github","repo":"acme/`+name+`"},"agents":{"profile":"quick","profiles":{"quick":{"model":"m-one"},"slow":{"model":"m-two"}}}}`)
		cfg, err := config.Load(t.Context(), root, f.env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := projectmap.Publish(t.Context(), root, f.env, cfg, false); err != nil {
			t.Fatal(err)
		}
		if name == "gone" {
			if err := os.Rename(root, root+"-moved"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(root + "-moved") })
		}
		f.root = root
	}
	state := filepath.Join(f.root, ".git", "talos")
	f.journal = filepath.Join(state, "events.jsonl")
	stamp := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	f.write(f.journal, `{"event":"stage_start","role":"orchestrator","stage":"qa","issue":19,"ts":"`+stamp+`"}`+"\n")
	f.write(filepath.Join(state, "lanes", "1.json"), fmt.Sprintf(`{"worktree":%q,"issue":19,"role":"qa","pid":%d,"ts":%q,"stage_start":%q}`, f.root, os.Getpid(), stamp, stamp))
	id := strings.Repeat("a", 32)
	run := filepath.Join(f.home, "run-control", id)
	f.write(filepath.Join(f.home, "run-control", "active", id), "")
	f.write(filepath.Join(run, "info"), control.Record{ID: id, Visible: true, Slug: "acme/widget", Issue: 19, PID: os.Getpid(), Worktree: f.root, Owner: "operator"}.JSON())
	f.write(filepath.Join(run, "stage"), "qa 19\n")
	f.write(filepath.Join(run, "log"), "private log line\n")
	life, err := os.OpenFile(filepath.Join(run, "live"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { life.Close() })
	if err := syscall.Flock(int(life.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *liveFixture) write(path, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		f.t.Fatal(err)
	}
}

// remote opens the second listener: "" for Cloudflare Access, else the header
// in which another edge passes its assertion.
func (f *liveFixture) remote(header string) {
	f.t.Helper()
	keys := offlineAccess(f.t)
	keys.now = time.Now()
	issuer := "https://team.invalid"
	section := map[string]any{"port": f.port, "aud": "app", "emails": []string{fixtureEmail}, "certs_url": "file://" + keys.gate.cfg.certs.Path}
	if header == "" {
		issuer, section["team"] = "https://acme.cloudflareaccess.com", "acme"
	} else {
		section["issuer"], section["assertion_header"] = issuer, header
	}
	f.jwt = func(claims map[string]any) string {
		all := map[string]any{"iss": issuer}
		if header != "" {
			all["email_verified"] = true
		}
		for key, value := range claims {
			all[key] = value
		}
		return keys.sign(f.t, accessTestHeader, all)
	}
	data, err := json.Marshal(map[string]any{"dashboard": map[string]any{"remote": section}, "notifications": map[string]any{"slack": map[string]any{"webhook": "never-print-this-literal"}}})
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(filepath.Join(f.home, "talos.pipeline.json"), string(data))
}

// serve runs the real server on a loopback port of its own choice.
func (f *liveFixture) serve(edit bool) (origin string, client *http.Client) {
	f.t.Helper()
	return f.serveFrom(edit, "/")
}

// serveFrom opens the session with the printed key at another page that takes
// it (/global), for a test whose first read must not be the Fleet's.
func (f *liveFixture) serveFrom(edit bool, path string) (origin string, client *http.Client) {
	f.t.Helper()
	ctx, stop := context.WithCancel(f.t.Context())
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	opt := Options{Dir: f.root, Env: f.env, AllowWrites: edit, Managed: true}
	go func() {
		err := Serve(ctx, "127.0.0.1:0", f.journal, writer, opt)
		writer.CloseWithError(err)
		done <- err
	}()
	f.t.Cleanup(func() {
		stop()
		reader.Close()
		if err := <-done; err != nil {
			f.t.Error(err)
		}
	})
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		f.t.Fatal(err)
	}
	u, err := url.Parse(strings.TrimSpace(strings.TrimPrefix(line, "ui=")))
	if err != nil {
		f.t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	client = &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	f.t.Cleanup(client.CloseIdleConnections)
	origin = "http://" + u.Host
	res, err := client.Get(origin + path + "?" + u.RawQuery)
	if err != nil {
		f.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		f.t.Fatalf("local bootstrap: HTTP %d", res.StatusCode)
	}
	return origin, client
}

func (f *liveFixture) ask(client *http.Client, method, address string, want int, body string, headers http.Header) (string, http.Header) {
	f.t.Helper()
	r, err := http.NewRequestWithContext(f.t.Context(), method, address, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	for key, values := range headers {
		r.Header[key] = values
	}
	res, err := client.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	if res.StatusCode != want {
		f.t.Errorf("%s %s: HTTP %d, want %d", method, address, res.StatusCode, want)
	}
	return string(text), res.Header
}

// controls finds whatever changes something, or leads to a page that does.
var (
	controls   = regexp.MustCompile(`(?i)<(?:form|input|select|textarea)\b|\bdata-(?:csrf|stop|forget|add|link|files|gates|run|seen|project-file|switch-profile|choose-profile|stage-switch|action|op)\b(?:=|>)|href="/(?:global|project/|agent/|json|picker|#add)|(?:action|src|href)="/(?:app\.js|profile|shutdown|save|link|forget|add|stop-lane)|csrf|id="(?:add|unlinked|savebar|save|suggest)"|Global settings|Turn off|Stop lane|Stop now|Stop after|mc-stop|Add a project|Remove from list|Private log|>Settings<|Run the queue|Runs start in a terminal|Run this project|profile-dd|/stop-lane`)
	otherForms = regexp.MustCompile(`<button\b[^>]*>`)
)

var styles = regexp.MustCompile(`(?s)<style>.*?</style>`)

func hasNoControls(t *testing.T, name, page string) {
	t.Helper()
	page = styles.ReplaceAllString(page, "") // rules for controls that are not there
	if found := controls.FindAllString(page, 8); found != nil {
		t.Errorf("%s offers controls: %q", name, found)
	}
	for _, button := range otherForms.FindAllString(page, -1) {
		if !strings.HasPrefix(button, `<button data-t=`) {
			t.Errorf("%s has a button other than the theme's: %s", name, button)
		}
	}
	if strings.Contains(page, webui.Gear) || strings.Contains(page, "never-print-this-literal") || strings.Contains(page, fixtureEmail) || strings.Contains(page, "private log line") {
		t.Errorf("%s shows the settings icon, a secret, an address or a private log", name)
	}
}

func hasStatus(t *testing.T, name, page string, parts ...string) {
	t.Helper()
	if !strings.Contains(page, `data-t="dark"`) && !strings.Contains(page, `href="#ui-dark"`) {
		t.Errorf("%s lost the theme switch", name)
	}
	for _, want := range append(parts, "acme/widget", "#19", `src="/live.js"`) {
		if !strings.Contains(page, want) {
			t.Errorf("%s lost %q", name, want)
		}
	}
}

func snapshot(t *testing.T, roots ...string) string {
	t.Helper()
	var out strings.Builder
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			fmt.Fprintf(&out, "%s %x\n", path, data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

var editorPosts = []string{"/save", "/link", "/profile", "/json/check", "/json/move", "/add", "/forget", "/choose-folder", "/stop-lane", "/api/settings/save", "/api/settings/json/check", "/api/settings/json/move", "/api/projects/add", "/api/projects/forget", "/api/projects/choose", "/shutdown"}
var editorPages = []string{"/global", "/project/acme/widget", "/agent/qa?project=acme%2Fwidget", "/json", "/json?file=global", "/picker?q=a", "/api/settings/global", "/api/runs"}

// Every view of the read-only dashboard, on real loopback listeners: this
// machine's with --edit=false and the signed-in remote one, as first drawn and
// as fetched again after an event.
func TestReadOnlyViewsHaveNoControls(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("Authorization")
	origin, local := f.serve(false)
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	signed := http.Header{"Authorization": {"Bearer " + f.jwt(nil)}}
	remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	views := []struct {
		name, base string
		client     *http.Client
		headers    http.Header
	}{{"local", origin, local, nil}, {"remote", remote, away, signed}}
	check := func(when string, extra ...string) {
		t.Helper()
		for _, v := range views {
			fleet, _ := f.ask(v.client, "GET", v.base+"/", 200, "", v.headers)
			hasStatus(t, v.name+" Fleet "+when, fleet, append(extra, "Earlier fleet layout", `data-part="lanes"`, `href="/map/acme-widget.html"`, "acme/gone")...)
			hasNoControls(t, v.name+" Fleet "+when, fleet)
			for _, path := range []string{"/map/acme-widget.html", "/maps/acme/widget"} {
				page, _ := f.ask(v.client, "GET", v.base+path, 200, "", v.headers)
				hasStatus(t, v.name+" "+path+" "+when, page, append(extra, "Switch project", `data-part="map-flight"`)...)
				hasNoControls(t, v.name+" "+path+" "+when, page)
			}
		}
	}
	check("at first")
	stamps := map[string]string{}
	for _, v := range views {
		stamps[v.name], _ = f.ask(v.client, "GET", v.base+"/changed?page=%2Fmap%2Facme-widget.html", 200, "", v.headers)
		script, _ := f.ask(v.client, "GET", v.base+"/live.js", 200, "", v.headers)
		if strings.Contains(script, "data-stop") || strings.Contains(script, "stop-lane") || strings.Contains(script, "csrf") || !strings.Contains(script, "DOMParser") || !strings.Contains(script, "pointerdown") {
			t.Errorf("%s: wrong page script", v.name)
		}
		f.ask(v.client, "GET", v.base+"/app.js", 404, "", v.headers)
		// The checkout is gone. Its saved page was written with settings links.
		f.ask(v.client, "GET", v.base+"/map/acme-gone.html", 404, "", v.headers)
		f.ask(v.client, "GET", v.base+"/map/fleet.html", 404, "", v.headers)
	}
	// The browser hears an event, asks for the stamp and fetches the page again.
	r, err := http.NewRequestWithContext(t.Context(), "GET", origin+"/api/events/acme/widget", nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := local.Do(r)
	if err != nil || stream.StatusCode != 200 {
		t.Fatalf("no event stream: %v", err)
	}
	defer stream.Body.Close()
	journal, err := os.OpenFile(f.journal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(journal, `{"event":"blocked","issue":77,"summary":"needs an answer","ts":%q}`+"\n", time.Now().UTC().Format(time.RFC3339))
	journal.Close()
	lines := bufio.NewScanner(stream.Body)
	for lines.Scan() && !strings.Contains(lines.Text(), `"issue":77`) {
	}
	if lines.Err() != nil {
		t.Fatal(lines.Err())
	}
	for _, v := range views {
		if now, _ := f.ask(v.client, "GET", v.base+"/changed?page=%2Fmap%2Facme-widget.html", 200, "", v.headers); now == stamps[v.name] {
			t.Errorf("%s: the page would not be fetched again", v.name)
		}
	}
	check("after an event", "#77")
}

func TestReadOnlyServersRefuseEveryChange(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("X-Edge-Assertion")
	origin, local := f.serve(false)
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	signed := http.Header{"X-Edge-Assertion": {f.jwt(nil)}}
	before := snapshot(t, f.home, f.root)

	session, _ := f.ask(local, "GET", origin+"/api/session", 200, "", nil)
	var info sessionInfo
	if err := json.Unmarshal([]byte(session), &info); err != nil || info.Writable || info.CSRF != "" {
		t.Errorf("a read-only session hands out an editor token: %s", session)
	}
	f.ask(away, "GET", origin+"/global", 403, "", nil)
	for _, path := range editorPages {
		f.ask(local, "GET", origin+path, 404, "", nil)
	}
	u, _ := url.Parse(origin)
	cookie := local.Jar.Cookies(u)
	if len(cookie) != 1 {
		t.Fatal("no local session")
	}
	for _, path := range editorPosts {
		for _, kind := range []string{"application/json", "application/x-www-form-urlencoded"} {
			body := `{"id":"` + strings.Repeat("a", 32) + `","seen":"19:qa","mode":"now"}`
			if kind != "application/json" {
				body = "project=acme%2Fwidget&profile=slow"
			}
			f.ask(local, "POST", origin+path, 403, body, http.Header{"Origin": {origin}, "Content-Type": {kind}, "X-Csrf-Token": {"0123"}})
		}
		// The local session and the editor's own headers mean nothing remotely.
		forged := http.Header{"Cookie": {cookie[0].String()}, "Origin": {origin}, "X-Csrf-Token": {"0123"}, "Content-Type": {"application/json"}}
		f.ask(away, "POST", remote+path, 403, `{}`, forged)
		forged["X-Edge-Assertion"] = signed["X-Edge-Assertion"]
		f.ask(away, "POST", remote+path, 404, `{}`, forged)
	}
	for _, path := range append([]string{"/api/session", "/api/projects", "/api/events/acme/widget"}, editorPages...) {
		want := 404
		if strings.Contains(path, "?") {
			want = 403 // the query is refused before the address is looked at
		}
		_, headers := f.ask(away, "GET", remote+path, want, "", signed)
		if headers.Get("Set-Cookie") != "" {
			t.Errorf("%s: a cookie for a remote visitor", path)
		}
	}
	f.ask(away, "GET", remote+"/", 403, "", http.Header{"Cookie": {cookie[0].String()}})
	// Neither does the assertion open the local dashboard.
	f.ask(away, "GET", origin+"/", 403, "", signed)
	if after := snapshot(t, f.home, f.root); after != before {
		t.Error("a refused request changed a file")
	}
}

// The writable dashboard on this machine keeps all of it, and its presence does
// not loosen the remote listener beside it.
func TestWritableEditorKeepsItsControlsBesideTheRemoteView(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("Authorization")
	origin, local := f.serve(true)
	fleet, _ := f.ask(local, "GET", origin+"/", 200, "", nil)
	for _, want := range []string{`href="/global"`, webui.Gear, `src="/app.js"`, `data-csrf="`, `data-files="{`, `data-stop="now"`, `data-stop="graceful"`, `data-forget="acme/widget"`, `data-forget="acme/gone"`,
		`id="add"`, `id="unlinked"`, `action="/shutdown"`, `href="/project/acme/widget">Settings</a>`, "Stop after this stage", "Stop now…", `data-label="acme/widget #19 · QA · run ` + strings.Repeat("a", 32)[:8] + `"`, "1 live · 1 of 4 lanes held · 3 free", "Run the queue", "Runs start in a terminal"} {
		if !strings.Contains(fleet, want) {
			t.Errorf("the editor's Fleet lost %q", want)
		}
	}
	page, _ := f.ask(local, "GET", origin+"/map/acme-widget.html", 200, "", nil)
	for name, text := range map[string]string{"Fleet": fleet, "map": page} {
		if strings.Contains(text, "Private log") || strings.Contains(text, "private log line") || strings.Contains(text, "run-control") || strings.Contains(text, ">operator<") || strings.Count(text, strings.Repeat("a", 32)) != 1 {
			t.Errorf("the editor's %s shows a log, its place, an owner or a run ID outside the stop control", name)
		}
	}
	for _, want := range []string{`href="/project/acme/widget"`, `data-switch-profile="slow"`, `action="/profile"`, `href="/global"`, `data-stop="now"`, `data-csrf="`, "Run the queue", "cd " + f.root} {
		if !strings.Contains(page, want) {
			t.Errorf("the editor's map lost %q", want)
		}
	}
	for _, path := range editorPages {
		f.ask(local, "GET", origin+path, 200, "", nil)
	}
	if script, _ := f.ask(local, "GET", origin+"/live.js", 200, "", nil); script != webui.LiveJS {
		t.Error("the editor's page script changed")
	}
	if saved, headers := f.ask(local, "GET", origin+"/map/acme-gone.html", 200, "", nil); !strings.Contains(headers.Get("Content-Security-Policy"), "sandbox") || saved == "" {
		t.Error("the editor lost the saved page of a checkout that is gone")
	}
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	signed := http.Header{"Authorization": {"Bearer " + f.jwt(nil)}}
	for _, path := range []string{"/", "/map/acme-widget.html"} {
		text, headers := f.ask(away, "GET", remote+path, 200, "", signed)
		hasNoControls(t, "remote "+path, text)
		if strings.Contains(text, f.root) || strings.Contains(text, f.home) || strings.Contains(text, "m-one") || strings.Contains(text, "quick") || headers.Get("Set-Cookie") != "" {
			t.Errorf("remote %s shows a path, a profile or a model, or sets a cookie", path)
		}
	}
	// A real save goes through here, with the session's token and only with it.
	u, _ := url.Parse(origin)
	var info sessionInfo
	session, _ := f.ask(local, "GET", origin+"/api/session", 200, "", nil)
	if json.Unmarshal([]byte(session), &info) != nil || !info.Writable || info.CSRF == "" {
		t.Fatal("no writable session")
	}
	forget := http.Header{"Origin": {origin}, "Content-Type": {"application/json"}, "X-Csrf-Token": {info.CSRF}}
	f.ask(away, "POST", remote+"/forget", 404, `{"slug":"acme/gone"}`, http.Header{"Authorization": signed["Authorization"], "Cookie": {local.Jar.Cookies(u)[0].String()}, "Origin": {origin}, "Content-Type": {"application/json"}, "X-Csrf-Token": {info.CSRF}})
	f.ask(local, "POST", origin+"/forget", 403, `{"slug":"acme/gone"}`, http.Header{"Origin": {origin}, "Content-Type": {"application/json"}})
	if index, err := os.ReadFile(filepath.Join(f.home, "maps", "index.json")); err != nil || !bytes.Contains(index, []byte("acme/gone")) {
		t.Fatal("a refused request changed the list")
	}
	f.ask(local, "POST", origin+"/forget", 200, `{"slug":"acme/gone"}`, forget)
}

// A visitor reaches the listener only through a proxy that signs people in,
// drops what they send in the assertion header and writes its own.
func TestRemoteListenerBehindAForwardingEdge(t *testing.T) {
	for _, header := range []string{"", "Authorization", "X-Edge-Assertion"} {
		t.Run("header="+header, func(t *testing.T) {
			f := newLiveFixture(t)
			f.remote(header)
			origin, _ := f.serve(true)
			name, prefix := header, ""
			switch header {
			case "":
				name = "Cf-Access-Jwt-Assertion"
			case "Authorization":
				prefix = "Bearer "
			}
			target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", f.port))
			var claims map[string]any
			signIn := true
			front := http.Server{Handler: &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(target)
				p.Out.Host = p.In.Host // as a tunnel does: the public name
				p.SetXForwarded()
				if signIn {
					p.Out.Header.Set(name, prefix+f.jwt(claims))
				}
			}}}
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			go front.Serve(listener)
			defer front.Close()
			away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
			defer away.CloseIdleConnections()
			public := "http://" + listener.Addr().String()
			page, _ := f.ask(away, "GET", public+"/", 200, "", http.Header{"X-Forwarded-Email": {"intruder@example.invalid"}, name: {"forged"}})
			hasNoControls(t, "Fleet through the edge", page)
			f.ask(away, "GET", public+"/changed?page=%2F", 200, "", nil)
			f.ask(away, "GET", public+"/global", 404, "", nil)
			f.ask(away, "POST", public+"/save", 404, "{}", nil)
			claims = map[string]any{"email": "intruder@example.invalid"}
			f.ask(away, "GET", public+"/", 403, "", http.Header{"X-Forwarded-Email": {fixtureEmail}})
			claims = map[string]any{"exp": time.Now().Unix() - 3600}
			f.ask(away, "GET", public+"/", 403, "", nil)
			signIn = false // an edge that lets a visitor's own headers through
			f.ask(away, "GET", public+"/", 403, "", http.Header{"X-Forwarded-Email": {fixtureEmail}, "X-Forwarded-For": {"127.0.0.1"}})
			f.ask(away, "GET", public+"/", 403, "", http.Header{name: {prefix + "a.b.c"}})
			// The same edge, pointed at the editor by mistake: the name in the
			// request is not the editor's, so nothing answers.
			target, _ = url.Parse(origin)
			signIn, claims = true, nil
			f.ask(away, "GET", public+"/", 403, "", nil)
			f.ask(away, "POST", public+"/save", 403, "{}", nil)
		})
	}
}

func TestFixedPortFailsClosed(t *testing.T) {
	home := t.TempDir()
	env := []string{"HOME=" + home, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}
	opt := Options{Dir: t.TempDir(), Env: env, Managed: true, AllowWrites: true}
	busy, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, service := range []bool{false, true} {
		opt.Service = service
		err = Serve(t.Context(), busy.Addr().String(), "", &out, opt)
		if err == nil || !strings.Contains(err.Error(), "already in use, and no other port was opened") || out.Len() != 0 {
			t.Fatalf("service=%t: a busy port: %v, %q", service, err, out.String())
		}
		for _, name := range []string{uiLive, uiBind} {
			if _, err := os.Lstat(filepath.Join(home, name)); !os.IsNotExist(err) {
				t.Fatalf("a failed start left %s", name)
			}
		}
	}
	opt.Service = false
	fixed := busy.Addr().(*net.TCPAddr).Port
	busy.Close()

	start := func(address string) (string, context.CancelFunc) {
		t.Helper()
		ctx, stop := context.WithCancel(t.Context())
		reader, writer := io.Pipe()
		done := make(chan error, 1)
		go func() { err := Serve(ctx, address, "", writer, opt); writer.CloseWithError(err); done <- err }()
		line, err := bufio.NewReader(reader).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(line), func() { stop(); <-done; reader.Close() }
	}
	line, stop := start(fmt.Sprintf("127.0.0.1:%d", fixed))
	if !strings.HasPrefix(line, fmt.Sprintf("ui=http://127.0.0.1:%d/?t=", fixed)) {
		t.Fatalf("opened %q", line)
	}
	if address, _, _ := StatusAddress(home); address != fmt.Sprintf("http://127.0.0.1:%d", fixed) {
		t.Errorf("the status line says %q", address)
	}
	out.Reset()
	if err := Serve(t.Context(), fmt.Sprintf("127.0.0.1:%d", fixed), "", &out, opt); err != nil || strings.TrimSpace(out.String()) != line {
		t.Errorf("the same port did not reuse the running dashboard: %v", err)
	}
	other := freePort(t)
	out.Reset()
	if err := Serve(t.Context(), fmt.Sprintf("127.0.0.1:%d", other), "", &out, opt); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("already runs on 127.0.0.1:%d, not on 127.0.0.1:%d", fixed, other)) || out.Len() != 0 {
		t.Errorf("another port answered with the wrong instance: %v, %q", err, out.String())
	}
	opt.Service = true
	if err := Serve(t.Context(), fmt.Sprintf("127.0.0.1:%d", other), "", &out, opt); err != nil || strings.Contains(out.String(), "t=") || !strings.Contains(out.String(), "was not opened") {
		t.Errorf("the service: %v, %q", err, out.String())
	}
	opt.Service = false
	if conn, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", other)); err == nil {
		conn.Close()
		t.Error("the refused start listens")
	}
	stop()
	// The bookmark belongs to its port. Port 0 never takes a port somebody chose.
	again, stop := start(fmt.Sprintf("127.0.0.1:%d", fixed))
	if again != line {
		t.Error("the bookmark did not survive a restart on the same port")
	}
	stop()
	loose, stop := start("127.0.0.1:0")
	if strings.Contains(loose, fmt.Sprintf(":%d/", fixed)) {
		t.Error("--port 0 took over the fixed port and its bookmark")
	}
	stop()
}

// The remote listener must not open, and the editor must not start half-way,
// when the two ports collide or the remote one is taken.
func TestRemotePortCollisions(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("")
	opt := Options{Dir: f.root, Env: f.env, Managed: true, AllowWrites: true}
	var out bytes.Buffer
	if err := Serve(t.Context(), fmt.Sprintf("127.0.0.1:%d", f.port), "", &out, opt); err == nil || !strings.Contains(err.Error(), "must differ") || out.Len() != 0 {
		t.Errorf("the editor took the remote port: %v", err)
	}
	busy, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: f.port})
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if err := Serve(t.Context(), "127.0.0.1:0", "", &out, opt); err == nil || !strings.Contains(err.Error(), "dashboard.remote.port") || out.Len() != 0 {
		t.Errorf("started without the remote listener: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.home, uiLive)); !os.IsNotExist(err) {
		t.Error("a failed start is published")
	}
}
