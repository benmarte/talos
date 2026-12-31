package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/history"
	"github.com/benmarte/talos/internal/webui"
)

const pastMarker = "Needle of a finished run"

// ended adds a finished run of a project, <ago> before now, and gives its ID.
func (f *liveFixture) ended(n int, slug string, issue int, result string, ago time.Duration, visible bool) string {
	f.t.Helper()
	id := fmt.Sprintf("%032x", 0xe0000+n)
	run := filepath.Join(f.home, "run-control", id)
	start := time.Now().Add(-ago).Truncate(time.Second)
	f.write(filepath.Join(run, "info"), control.Record{ID: id, Visible: visible, Slug: slug, Issue: issue, PID: 40000 + n, Worktree: f.root,
		Owner: "marker-owner", Started: start.UnixNano()}.JSON())
	f.write(filepath.Join(run, "log"), fmt.Sprintf("admitted %d\nqa %d\n<b>%s</b>\n%s\n", issue, issue, pastMarker, result))
	f.write(filepath.Join(run, "result"), result+"\n")
	for name, at := range map[string]time.Time{"live": start, "ended": start.Add(90 * time.Second)} {
		f.write(filepath.Join(run, name), "")
		if err := os.Chtimes(filepath.Join(run, name), at, at); err != nil {
			f.t.Fatal(err)
		}
	}
	if issue > 0 && slug == "acme/widget" {
		old, _ := os.ReadFile(f.journal)
		stamp := start.Add(time.Minute).UTC().Format(time.RFC3339)
		f.write(f.journal, string(old)+fmt.Sprintf(`{"event":"merged","role":"orchestrator","issue":%d,"pr":%d,"ts":%q,"run_id":"%d-%s","sha":"%040d"}`+"\n",
			issue, issue+100, stamp, 40000+n, start.UTC().Format("20060102T150405Z"), 7))
	}
	return id
}

func (f *liveFixture) runs(client *http.Client, address string) history.List {
	f.t.Helper()
	text, headers := f.ask(client, "GET", address, 200, "", nil)
	var list history.List
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		f.t.Fatal(err)
	}
	if headers.Get("Cache-Control") != "no-store" || headers.Get("Content-Type") != "application/json; charset=utf-8" || headers.Get("X-Content-Type-Options") != "nosniff" {
		f.t.Error("a list could be kept or read as something else")
	}
	return list
}

func TestHistoryIsServedToTheEditor(t *testing.T) {
	f := newLiveFixture(t)
	merged := f.ended(1, "acme/widget", 31, "ok:merged", 3*time.Hour, true)
	f.ended(2, "acme/gone", 32, "failed:marker-code", 2*time.Hour, true)
	hidden := f.ended(3, "acme/widget", 0, "ok:finished", time.Hour, false)
	f.ended(4, "acme/elsewhere", 34, "ok:finished", time.Hour, true)
	origin, local := f.serve(true)
	control := filepath.Join(f.home, "run-control")
	before := snapshot(t, control, filepath.Join(f.root, ".git"))

	page, headers := f.ask(local, "GET", origin+"/history?project=acme/widget&q="+"x", 200, "", nil)
	policy := headers.Get("Content-Security-Policy")
	for _, want := range []string{`data-tab="run" href="/history" aria-current="page"`, `href="/history.css"`, `src="/history.js"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lost %q", want)
		}
	}
	if strings.Contains(page, pastMarker) || strings.Contains(page, "acme/") || strings.Contains(page, "csrf") || strings.Contains(page, "<form") || strings.Contains(page, "#31") {
		t.Error("the page holds a run, the request, a form or its token")
	}
	if !strings.Contains(policy, "form-action 'none'") || !strings.Contains(policy, "style-src 'self';") || strings.Contains(policy, "unsafe") {
		t.Error(policy)
	}
	for path, want := range map[string]string{"/history.js": webui.HistoryJS, "/history.css": webui.HistoryCSS} {
		if got, _ := f.ask(local, "GET", origin+path, 200, "", nil); got != want {
			t.Errorf("%s is not the embedded file", path)
		}
	}
	if strings.Contains(webui.HistoryJS, "innerHTML") || strings.Contains(webui.HistoryJS, "insertAdjacentHTML") || strings.Contains(webui.HistoryJS, `method:`) || strings.Contains(webui.HistoryJS, "document.write") {
		t.Error("the page's script writes markup or sends something")
	}

	list := f.runs(local, origin+"/api/history")
	if list.Total != 2 || list.Rows[0].Result != history.Failed || list.Rows[1].Result != history.Merged || list.Rows[1].PR != 131 ||
		list.Rows[1].PRURL != "https://github.com/acme/widget/pull/131" || list.Rows[1].Seconds == nil || *list.Rows[1].Seconds != 90 {
		t.Fatalf("%+v", list)
	}
	if only := f.runs(local, origin+"/api/history?project=acme%2Fwidget&result=merged&q=31&page=1&as_of=1"); only.Total != 1 || only.Rows[0].Issue != 31 {
		t.Errorf("%+v", only)
	}
	all, _ := f.ask(local, "GET", origin+"/api/history", 200, "", nil)
	detail, _ := f.ask(local, "GET", origin+"/api/history/run?run="+list.Rows[1].Run, 200, "", nil)
	log, _ := f.ask(local, "GET", origin+"/api/history/log?run="+list.Rows[1].Run, 200, "", nil)
	if !strings.Contains(detail, "Pull request #131 merged") || strings.Contains(detail, pastMarker) || !strings.Contains(log, `\u003cb\u003e`+pastMarker) {
		t.Errorf("%s\n%s", detail, log)
	}
	for name, text := range map[string]string{"list": all, "detail": detail, "log": log} {
		for _, secret := range []string{merged, hidden, "marker-", f.home, f.root, "run-control", "ok:merged", "failed:", strings.Repeat("0", 39) + "7", `"pid"`, "40001", "acme/elsewhere", "never-print"} {
			if strings.Contains(text, secret) {
				t.Errorf("the %s shows %q", name, secret)
			}
		}
	}

	// One refusal, whatever is wrong with a run or a project.
	words := `{"error":"That run or project is not available."}` + "\n"
	for _, path := range []string{"/api/history/run?run=" + merged, "/api/history/run?run=" + hidden, "/api/history/log?run=" + hidden, "/api/history/log", "/api/history/run?run=",
		"/api/history/log?run=..%2F..%2F..%2Ftalos.pipeline.json", "/api/history/log?run=" + strings.Repeat("A", 24), "/api/history?project=acme%2Felsewhere", "/api/history?project=..%2Fx", "/api/history?project=nobody"} {
		if got, _ := f.ask(local, "GET", origin+path, 404, "", nil); got != words {
			t.Errorf("%s: %q", path, got)
		}
	}
	for _, path := range []string{"/history?x=1", "/history?page=1&page=2", "/api/history?result=ok", "/api/history?page=-1", "/api/history?page=99999999999", "/api/history?q=" + strings.Repeat("x", 101),
		"/api/history?q=%ff", "/api/history/run?run=a&project=b", "/history.js?v=1"} {
		f.ask(local, "GET", origin+path, 400, "", nil)
	}
	f.ask(local, "GET", origin+"/api/history/other", 404, "", nil)
	for path := range historyRoutes {
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			f.ask(local, method, origin+path, 405, "", http.Header{"Origin": {origin}})
		}
	}
	if text, _ := f.ask(local, "HEAD", origin+"/history", 200, "", nil); text != "" {
		t.Error("HEAD has a body")
	}
	if snapshot(t, control, filepath.Join(f.root, ".git")) != before {
		t.Error("looking at the history changed a file")
	}
}

var sheets = regexp.MustCompile(`(?s)<style>.*?</style>`)

func TestLivePagesOnlyLinkToTheHistory(t *testing.T) {
	f := newLiveFixture(t)
	id := f.ended(1, "acme/widget", 31, "ok:finished", 3*time.Hour, true)
	origin, local := f.serve(true)
	for path, link := range map[string]string{"/": "/history", "/map/acme-widget.html": "/history?project=acme/widget"} {
		page, _ := f.ask(local, "GET", origin+path, 200, "", nil)
		page = sheets.ReplaceAllString(page, "")
		if strings.Count(page, `href="`+link+`"`) != 3 || !strings.Contains(page, `data-tab="run" href="`+link+`">Run history</a>`) || strings.Count(page, `data-part="finished"`) != 1 {
			t.Errorf("%s has no tab or no box for the finished runs", path)
		}
		if strings.Contains(page, pastMarker) || strings.Contains(page, id) || strings.Contains(page, "marker-owner") {
			t.Errorf("%s holds a finished run's log, ID or owner", path)
		}
	}
	saved, err := os.ReadFile(filepath.Join(f.home, "maps", "acme-widget.html"))
	if err != nil || strings.Contains(string(saved), "history") || strings.Contains(string(saved), "Finished runs") {
		t.Errorf("a saved page speaks of the history: %v", err)
	}
	if fleet, err := os.ReadFile(filepath.Join(f.home, "maps", "fleet.html")); err == nil && strings.Contains(string(fleet), "/history") {
		t.Error("the saved fleet page speaks of the history")
	}
}

func TestHistoryIsRefusedToEverybodyElse(t *testing.T) {
	paths := []string{"/history", "/history?project=acme/widget", "/history.js", "/history.css", "/api/history", "/api/history?page=1", "/api/history/run?run=x", "/api/history/log?run=x"}
	stranger := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer stranger.CloseIdleConnections()
	quiet := func(where, text string) {
		t.Helper()
		if strings.Contains(text, pastMarker) || strings.Contains(text, "acme") || strings.Contains(text, "not available") {
			t.Errorf("%s: %q", where, text)
		}
	}
	for _, edit := range []bool{true, false} {
		f := newLiveFixture(t)
		f.ended(1, "acme/widget", 31, "ok:merged", 3*time.Hour, true)
		f.remote("Authorization")
		origin, local := f.serve(edit)
		remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
		signed := http.Header{"Authorization": {"Bearer " + f.jwt(nil)}}
		for _, path := range paths {
			for _, method := range []string{"GET", "HEAD"} {
				status := 403
				if method == "HEAD" && strings.HasPrefix(path, "/api/") {
					status = 405
				}
				text, _ := f.ask(stranger, method, origin+path, status, "", nil)
				quiet("unsigned "+path, text)
				text, _ = f.ask(stranger, method, remote+path, 403, "", nil)
				quiet("remote, unsigned "+path, text)
				status = 404
				if strings.Contains(path, "?") && method == "GET" {
					status = 403
				}
				if strings.Contains(path, "?") || method == "HEAD" {
					r, _ := http.NewRequest(method, remote+path, nil)
					r.Header = signed.Clone()
					res, err := stranger.Do(r)
					if err != nil {
						t.Fatal(err)
					}
					body, _ := io.ReadAll(res.Body)
					res.Body.Close()
					if res.StatusCode != 403 && res.StatusCode != 404 {
						t.Errorf("remote, signed %s %s: HTTP %d", method, path, res.StatusCode)
					}
					quiet("remote, signed "+path, string(body))
				} else {
					text, _ = f.ask(stranger, method, remote+path, status, "", signed)
					quiet("remote, signed "+path, text)
				}
			}
			if !edit {
				text, _ := f.ask(local, "GET", origin+path, 404, "", nil)
				quiet("read-only "+path, text)
			}
		}
		// The bookmark's token opens a session on the pages it is printed for, not here.
		f.ask(local, "GET", origin+"/history?t="+strings.Repeat("a", 64), 403, "", nil)
		f.ask(local, "GET", origin+"/api/history?t="+strings.Repeat("a", 64), 403, "", nil)
		for _, path := range []string{"/", "/map/acme-widget.html"} {
			text, _ := f.ask(stranger, "GET", remote+path, 200, "", signed)
			if strings.Contains(text, "/history") || strings.Contains(text, "Run history") || strings.Contains(text, "Finished runs") {
				t.Errorf("remote %s speaks of the history", path)
			}
			if !edit {
				text, _ = f.ask(local, "GET", origin+path, 200, "", nil)
				if strings.Contains(text, "/history") || strings.Contains(text, "Run history") || strings.Contains(text, "Finished runs") {
					t.Errorf("read-only %s speaks of the history", path)
				}
			}
		}
		// Another site's request and another host's name fail before the gate.
		if edit {
			f.ask(local, "GET", origin+"/api/history", 403, "", http.Header{"Origin": {"http://attacker.example"}})
		}
	}
}

// On a Mac an open waits while the system asks its user whether the program may
// use a folder. Finished runs are kept elsewhere, so the page answers all the same.
func TestHistoryAnswersWhileACheckoutDoesNot(t *testing.T) {
	f := newLiveFixture(t)
	f.ended(1, "acme/widget", 31, "ok:merged", time.Hour, true)
	// The Fleet shows the latest finished runs, so it reads them too: the session
	// starts at /global, and the first read is the one below.
	origin, local := f.serveFrom(true, "/global")
	if err := os.Remove(filepath.Join(f.root, "talos.pipeline.json")); err != nil { // so that Git is asked for its copy
		t.Fatal(err)
	}
	head := filepath.Join(f.root, ".git/HEAD")
	if err := errors.Join(os.Rename(head, head+".old"), syscall.Mkfifo(head, 0600)); err != nil {
		t.Fatal(err)
	}
	// Whoever still waits for it is let go when the test ends.
	t.Cleanup(func() {
		if w, err := os.OpenFile(head, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	for i, limit := range []time.Duration{history.Patience + 3*time.Second, 2 * time.Second} {
		began := time.Now()
		list := f.runs(local, origin+"/api/history")
		if took := time.Since(began); took > limit || list.Total != 1 || list.Rows[0].Known || !strings.Contains(strings.Join(list.Notes, " "), "could not be read now") {
			t.Errorf("answer %d after %v: %+v", i, took, list)
		}
	}
}
