package dashboard

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every refusal of a project change is JSON in one shape. The page's script
// shows errors[].message, and calls anything else "no answer".
func TestAddProjectSaysWhatIsWrong(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "TALOS_HOME=" + filepath.Join(home, "talos"), "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_CEILING_DIRECTORIES=" + home}
	d := &dashboard{host: "127.0.0.1:48124", localhost: "localhost:48124", session: token(), bootstrap: token()}
	if err := d.initSettings(t.Context(), Options{Dir: t.TempDir(), Env: env, AllowWrites: true}); err != nil {
		t.Fatal(err)
	}
	folder := func(name string) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put := func(path, text string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(target, name string) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	checkout := func(name string) string {
		t.Helper()
		path := folder(name)
		for _, args := range [][]string{{"init", "-q", "--template=", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/" + name + ".git"}} {
			cmd := exec.CommandContext(t.Context(), "git", args...)
			cmd.Dir, cmd.Env = path, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(string(out), err)
			}
		}
		return path
	}
	plain, fake, good := folder("plain"), folder("fake"), checkout("good")
	folder("fake/.git")
	inside := folder("good/inside")
	worse := checkout("worse")
	put(filepath.Join(worse, "talos.pipeline.json"), "{oops")
	index := filepath.Join(home, "talos", "maps", "index.json")

	send := func(route, body, csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://"+d.host+route, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:45678"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+d.host)
		r.Header.Set("X-CSRF-Token", csrf)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		return w
	}
	path := func(p string) string { b, _ := json.Marshal(map[string]string{"path": p}); return string(b) }
	add := []string{"/add", "/api/projects/add"}
	for _, tc := range []struct {
		name            string
		routes          []string
		body            string
		status          int
		reason, message string
	}{
		{"empty", add, path(""), 422, "invalid", "give a folder path"},
		{"relative", add, path("plain"), 422, "invalid", "not an absolute path"},
		{"dotted", add, path("../good"), 422, "invalid", "not an absolute path"},
		{"home", add, path("~/good"), 422, "invalid", "not an absolute path"},
		{"missing", add, path(filepath.Join(home, "nowhere")), 422, "invalid", "no such folder"},
		{"broken link", add, path(link(filepath.Join(home, "nowhere"), "broken")), 422, "invalid", "no such folder"},
		{"a file", add, path(put(filepath.Join(home, "file"), "x")), 422, "invalid", "not a directory"},
		{"control character", add, path(good + "\n"), 422, "invalid", "the path holds a control character"},
		{"no .git", add, path(plain), 422, "invalid", "the folder holds no .git"},
		{"link to no .git", add, path(link(plain, "to-plain")), 422, "invalid", "the folder holds no .git"},
		{"below a checkout", add, path(inside), 422, "invalid", "the folder holds no .git"},
		{"an empty .git", add, path(fake), 422, "invalid", "git does not read the folder as a checkout"},
		{"bad settings", add, path(worse), 422, "invalid", "the settings of this checkout are not valid, fix them first"},
		{"no path", add, `{}`, 400, "bad-request", "the request needs path"},
		{"null path", add, `{"path":null}`, 400, "bad-request", "the request needs path"},
		{"path and slug", add, `{"path":"/x","slug":"a/b"}`, 400, "bad-request", "the request needs path"},
		{"not JSON", add, `{oops`, 400, "bad-request", "the request is not one JSON object with the fields expected here"},
		{"two values", add, `{"path":"/x"}{}`, 400, "bad-request", "the request is not one JSON object with the fields expected here"},
		{"a number", add, `{"path":7}`, 400, "bad-request", "the request is not one JSON object with the fields expected here"},
		{"another field", add, `{"path":"/x","force":true}`, 400, "bad-request", "the request is not one JSON object with the fields expected here"},
		{"too long", add, path("/" + strings.Repeat("x", 9000)), 400, "bad-request", "the request is not one JSON object with the fields expected here"},
		{"no slug", []string{"/forget", "/api/projects/forget"}, `{}`, 400, "bad-request", "the request needs slug"},
		{"unknown slug", []string{"/forget", "/api/projects/forget"}, `{"slug":"acme/none"}`, 422, "invalid", "that project is not in the list, reload"},
		{"a path to choose", []string{"/choose-folder", "/api/projects/choose"}, `{"path":"/x"}`, 400, "bad-request", "expected an empty JSON object"},
	} {
		want, _ := json.Marshal(map[string]any{"ok": false, "reason": tc.reason, "errors": []any{map[string]any{"key": nil, "message": tc.message}}, "warnings": []any{}})
		for _, route := range tc.routes {
			w := send(route, tc.body, d.info.CSRF)
			if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != string(want) || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
				t.Errorf("%s, %s: HTTP %d %s, want %d %s", route, tc.name, w.Code, w.Body, tc.status, want)
			}
			if _, err := os.Stat(index); !os.IsNotExist(err) {
				t.Fatalf("%s, %s: a refusal wrote the project list", route, tc.name)
			}
			// The same words without the page's token: no answer to learn from.
			if w := send(route, tc.body, "wrong"); w.Code != 403 || w.Body.Len() != 0 {
				t.Errorf("%s, %s: HTTP %d %q without the token", route, tc.name, w.Code, w.Body)
			}
		}
	}
	d.projects.changing.Lock()
	if w := send("/add", path(good), d.info.CSRF); w.Code != 409 || !strings.Contains(w.Body.String(), `"reason":"busy"`) {
		t.Errorf("a second change: HTTP %d %s", w.Code, w.Body)
	}
	d.projects.changing.Unlock()
	if w := send("/add", path(link(good, "to-good")), d.info.CSRF); w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) || !strings.Contains(w.Body.String(), `"url":"/project/acme/good"`) {
		t.Errorf("a link to a checkout: HTTP %d %s", w.Code, w.Body)
	}
}

// fakeClock is the gate's time and its timers. Nothing in these tests waits for
// a real expiry.
type fakeClock struct {
	ms    atomic.Int64
	fire  chan time.Time
	asked chan time.Duration
}

func (c *fakeClock) now() time.Time      { return time.UnixMilli(c.ms.Load()) }
func (c *fakeClock) add(d time.Duration) { c.ms.Add(d.Milliseconds()) }

func newFakeClock(g *accessGate, start time.Time) *fakeClock {
	c := &fakeClock{fire: make(chan time.Time), asked: make(chan time.Duration, 16)}
	c.ms.Store(start.UnixMilli())
	g.now = c.now
	g.after = func(d time.Duration) <-chan time.Time { c.asked <- d; return c.fire }
	return c
}

func (c *fakeClock) timer(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.asked:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("no timer for the end of the sign-in")
		return 0
	}
}

func (c *fakeClock) wake(t *testing.T) {
	t.Helper()
	select {
	case c.fire <- time.Time{}:
	case <-time.After(5 * time.Second):
		t.Fatal("no stream waits for the end of its sign-in")
	}
}

// remoteStream is one signed request, as the edge would pass it on.
func remoteStream(t *testing.T, base, path, header, value string, want int) (*bufio.Reader, io.Closer) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "GET", base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set(header, value)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != want {
		t.Fatalf("%s: HTTP %d, want %d", path, res.StatusCode, want)
	}
	return bufio.NewReader(res.Body), res.Body
}

func frame(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	var out strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream ended early: %v after %q", err, out.String())
		}
		out.WriteString(line)
		if line == "\n" {
			return out.String()
		}
	}
}

func ended(t *testing.T, name string, r *bufio.Reader) {
	t.Helper()
	if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 {
		t.Errorf("%s: wanted a clean end and nothing more, got %q, %v", name, rest, err)
	}
}

func TestRemoteStreamsEndWithTheSignIn(t *testing.T) {
	for _, mode := range []string{"Cf-Access-Jwt-Assertion", "Authorization", "X-Edge-Assertion"} {
		t.Run(mode, func(t *testing.T) {
			f := offlineAccess(t)
			prefix, claims := "", map[string]any{"email_verified": true}
			if mode != "Cf-Access-Jwt-Assertion" {
				f = edgeFixture(t, mode)
			}
			if mode == "Authorization" {
				prefix = "Bearer "
			}
			start := f.now
			clock := newFakeClock(f.gate, start)
			sign := func(exp any) string {
				claims["exp"] = exp
				return prefix + f.sign(t, accessTestHeader, claims)
			}
			journal := filepath.Join(t.TempDir(), "events.jsonl")
			note := func(issue int) {
				t.Helper()
				log, err := os.OpenFile(journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer log.Close()
				fmt.Fprintf(log, `{"event":"merged","issue":%d}`+"\n", issue)
			}
			note(1)
			dir, lane := testFleet(t)
			d := &dashboard{logPath: journal, session: token()}
			d.fleet.configure(t.TempDir(), map[string]string{"TALOS_FLEET_DIR": dir}, "")
			var open atomic.Int32
			gate := f.gate.protect(http.HandlerFunc(d.readOnly))
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				open.Add(1)
				defer open.Add(-1)
				gate.ServeHTTP(w, r)
			}))
			defer s.Close()

			events, _ := remoteStream(t, s.URL, "/api/events", mode, sign(start.Unix()+90), 200)
			if first := frame(t, events); !strings.Contains(first, `"issue":1`) {
				t.Fatalf("wrong first event %q", first)
			}
			if d := clock.timer(t); d != 90*time.Second {
				t.Errorf("a timer of %s for 90 s", d)
			}
			// An early timer ends nothing.
			clock.add(89 * time.Second)
			clock.wake(t)
			if d := clock.timer(t); d != time.Second {
				t.Errorf("a timer of %s for the last second", d)
			}
			note(2)
			if next := frame(t, events); !strings.Contains(next, `"issue":2`) {
				t.Fatalf("lost an event before the end: %q", next)
			}
			clock.add(time.Second)
			clock.wake(t)
			ended(t, "events, by the timer", events)

			// A machine that slept: the timer has not fired, and the first thing
			// that wakes the stream is an event. It must not be sent.
			token := sign(clock.now().Unix() + 30)
			events, _ = remoteStream(t, s.URL, "/api/events", mode, token, 200)
			frame(t, events)
			frame(t, events)
			clock.timer(t)
			clock.add(30 * time.Second)
			note(3)
			ended(t, "events, by an event", events)

			fleet, _ := remoteStream(t, s.URL, "/api/fleet", mode, sign(clock.now().Unix()+30), 200)
			if first := frame(t, fleet); first != "event: fleet\ndata: []\n\n" {
				t.Fatalf("wrong first lanes %q", first)
			}
			clock.timer(t)
			clock.add(30 * time.Second)
			if err := NewFleetWriter("", dir).PublishFleet(lane); err != nil {
				t.Fatal(err)
			}
			ended(t, "Fleet, by a new lane", fleet)
			fleet, _ = remoteStream(t, s.URL, "/api/fleet", mode, sign(clock.now().Unix()+30), 200)
			frame(t, fleet)
			clock.timer(t)
			clock.add(30 * time.Second)
			clock.wake(t)
			ended(t, "Fleet, by the timer", fleet)

			// The minute for clocks that differ opens pages, never a stream, and
			// so the same assertion cannot be used to go on.
			late := sign(clock.now().Unix())
			for _, path := range []string{"/api/events", "/api/fleet"} {
				remoteStream(t, s.URL, path, mode, late, 403)
			}
			remoteStream(t, s.URL, "/alive", mode, late, 204)
			clock.add(time.Minute)
			remoteStream(t, s.URL, "/alive", mode, late, 403)
			// A far expiry is asked for in steps. A new sign-in just goes on.
			events, body := remoteStream(t, s.URL, "/api/events", mode, sign(1e300), 200)
			frame(t, events)
			if d := clock.timer(t); d != time.Hour {
				t.Errorf("a timer of %s for a far expiry", d)
			}
			body.Close()
			for until := time.Now().Add(5 * time.Second); open.Load() != 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(until) {
					t.Fatalf("%d streams still open", open.Load())
				}
			}
		})
	}
}

// Only the gate says how long: a stream without its word does not open.
func TestRemoteStreamNeedsTheGate(t *testing.T) {
	d := &dashboard{}
	for _, path := range []string{"/api/events", "/api/fleet"} {
		w := httptest.NewRecorder()
		d.readOnly(w, httptest.NewRequest("GET", "http://access.invalid"+path, nil))
		if w.Code != 403 || w.Body.Len() != 0 {
			t.Errorf("%s: HTTP %d %q", path, w.Code, w.Body)
		}
	}
}

// What a stage runs with stays on this machine: the remote feeds leave it out as
// the remote pages do. The local feeds keep it.
func TestRemoteFeedsNameNoModel(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("Authorization")
	shared := filepath.Join(t.TempDir(), "shared")
	f.env = append(f.env, "TALOS_FLEET_DIR="+shared)
	f.write(f.journal, `{"event":"stage_complete","role":"qa","stage":"qa","issue":19,"pr":20,"repo":"acme/widget","runner":"codex","model":"vendor/veiled-model","profile":"veiled-profile","tokens":5,"duration_s":9,"attempt":1,"verdict":"PASS","run_id":"run-1","dispatch_id":"2-1","ts":"2026-12-26T12:00:00Z"}`+"\n")
	lane := FleetLane{Repo: "acme/widget", Worktree: f.root + "-lane", Issue: 21, PR: 22, Stage: "qa", Runner: "codex", Profile: "veiled-profile", StartedAt: time.Now().UTC().Truncate(time.Second).Add(-time.Minute)}
	writer := NewFleetWriter("", shared)
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	origin, local := f.serve(true)
	base, signed := fmt.Sprintf("http://127.0.0.1:%d", f.port), "Bearer "+f.jwt(nil)
	near := func(path string) *bufio.Reader {
		t.Helper()
		res, err := local.Get(origin + path)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("%s: %v", path, err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return bufio.NewReader(res.Body)
	}
	data := func(text string, into any) {
		t.Helper()
		_, text, _ = strings.Cut(text, "data: ")
		if err := json.Unmarshal([]byte(text), into); err != nil {
			t.Fatalf("%v in %q", err, text)
		}
	}
	hidden := func(name, text string) {
		t.Helper()
		for _, word := range []string{"codex", "vendor", "veiled", `"runner"`, `"model"`, `"profile"`} {
			if strings.Contains(text, word) {
				t.Errorf("%s names %s: %s", name, word, text)
			}
		}
	}

	events, _ := remoteStream(t, base, "/api/events", "Authorization", signed, 200)
	away, here := frame(t, events), frame(t, near("/api/events"))
	hidden("the remote event feed", away)
	var remote, all map[string]any
	data(away, &remote)
	data(here, &all)
	if all["runner"] != "codex" || all["model"] != "vendor/veiled-model" {
		t.Errorf("the local event feed changed: %s", here)
	}
	delete(all, "runner")
	delete(all, "model")
	if fmt.Sprint(remote) != fmt.Sprint(all) || remote["dispatch_id"] != "2-1" || remote["tokens"] != 5.0 {
		t.Errorf("remote event %v, want %v", remote, all)
	}

	fleet, _ := remoteStream(t, base, "/api/fleet", "Authorization", signed, 200)
	nearby := near("/api/fleet")
	away, here = frame(t, fleet), frame(t, nearby)
	hidden("the remote Fleet feed", away)
	var rows, full []map[string]any
	data(away, &rows)
	data(here, &full)
	if len(rows) == 0 || len(rows) != len(full) || !strings.Contains(here, `"runner":"codex","profile":"veiled-profile"`) {
		t.Fatalf("remote %s, local %s", away, here)
	}
	for i := range full {
		delete(full[i], "runner")
		delete(full[i], "profile")
	}
	if fmt.Sprint(rows) != fmt.Sprint(full) {
		t.Errorf("remote rows %v, want %v", rows, full)
	}
	// Another profile is news here and not there: a frame would tell of it.
	lane.Runner, lane.Profile = "gemini", "veiled-other"
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	if next := frame(t, nearby); !strings.Contains(next, "veiled-other") {
		t.Fatalf("the local feed missed a new profile: %s", next)
	}
	if err := writer.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	if next := frame(t, fleet); strings.Contains(next, `"issue":21`) {
		t.Errorf("a remote frame for a profile that is not shown: %s", next)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	for _, path := range []string{"/", "/map/acme-widget.html", "/api/maps"} {
		text, _ := f.ask(client, "GET", base+path, 200, "", http.Header{"Authorization": {signed}})
		hidden("remote "+path, styles.ReplaceAllString(text, ""))
	}
}

// A page that stays open fetches itself again with whatever sign-in the edge has
// by then. Controls must not come back with it, on either read-only view.
func TestReadOnlyViewsStayThatWayAfterEveryRefresh(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("X-Edge-Assertion")
	origin, local := f.serve(false)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	base := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	for i, change := range []func(){
		func() {},
		func() {
			f.write(f.journal, `{"event":"blocked","issue":77,"summary":"needs an answer","ts":"`+time.Now().UTC().Format(time.RFC3339)+`"}`+"\n")
		},
		func() {
			f.write(filepath.Join(f.root, "talos.pipeline.json"), `{"vcs":{"provider":"github","repo":"acme/widget"},"agents":{"profile":"slow","profiles":{"quick":{"model":"m-one"},"slow":{"model":"m-two"}}}}`)
		},
		func() { f.write(filepath.Join(f.home, "maps", "index.json"), `{}`) },
		func() { f.write(filepath.Join(f.home, "maps", "index.json"), `{oops`) },
	} {
		change()
		signed := http.Header{"X-Edge-Assertion": {f.jwt(map[string]any{"exp": time.Now().Unix() + int64(60+i)})}}
		for _, page := range []string{"/", "/map/acme-widget.html"} {
			want := 200
			if page != "/" && i > 2 {
				want = 404 // no longer in the list
			}
			text, _ := f.ask(local, "GET", origin+page, want, "", nil)
			hasNoControls(t, fmt.Sprintf("local %s, refresh %d", page, i), text)
			text, _ = f.ask(client, "GET", base+page, want, "", signed)
			hasNoControls(t, fmt.Sprintf("remote %s, refresh %d", page, i), text)
		}
	}
}
