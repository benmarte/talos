package dashboard

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/history"
)

const noRun = `{"error":"That run or project is not available."}` + "\n"

// past keeps a finished run of any project, <ago> before now. Its log names the
// project it belongs to, so that a log which reaches the wrong person shows.
func (f *onePort) past(n int, slug, root string, issue int, result string, ago time.Duration) {
	f.t.Helper()
	id := fmt.Sprintf("%032x", 0xf0000+n)
	folder := filepath.Join(f.home, "run-control", id)
	start := time.Now().Add(-ago).Truncate(time.Second)
	f.write(filepath.Join(folder, "info"), control.Record{ID: id, Visible: true, Slug: slug, Issue: issue, PID: 50000 + n, Worktree: root,
		Owner: "past-owner", Started: start.UnixNano()}.JSON())
	f.write(filepath.Join(folder, "log"), fmt.Sprintf("admitted %d\nlog of %s\n%s\n", issue, slug, result))
	f.write(filepath.Join(folder, "result"), result+"\n")
	for name, at := range map[string]time.Time{"live": start, "ended": start.Add(time.Minute)} {
		f.write(filepath.Join(folder, name), "")
		if err := os.Chtimes(filepath.Join(folder, name), at, at); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *onePort) list(query string, cookie []string) history.List {
	f.t.Helper()
	got := f.send("GET", "/api/history"+query, "", append([]string{"Accept", ""}, cookie...)...)
	var list history.List
	if err := json.Unmarshal([]byte(got.body), &list); err != nil || got.status != 200 {
		f.t.Fatalf("/api/history%s: %d %v", query, got.status, err)
	}
	if got.header.Get("Cache-Control") != "no-store" {
		f.t.Error("a list of runs could be kept")
	}
	return list
}

func TestHistoryByRole(t *testing.T) {
	f := newOnePort(t, nil)
	vault := "hidden/vault-" + marker
	f.share("acme/widget", Stages) // the widest that a visitor can be given
	f.past(1, "acme/widget", f.root, 31, "ok:merged", 5*time.Hour)
	f.past(2, vault, f.vault, 4242, "failed:state-unavailable", 4*time.Hour)
	f.past(3, "acme/widget", f.root, 32, "ok:finished", 3*time.Hour)
	f.past(4, vault, f.vault, 4243, "ok:merged", 2*time.Hour)
	f.past(5, "acme/unlisted-"+marker, f.vault, 4244, "ok:merged", time.Hour) // of nobody's project
	admin, _ := f.signIn("ann")
	viewer, _ := f.signIn("vic")
	limited, _ := f.signIn("lim")

	// Admins and viewers of everything: all listed projects.
	var hidden, own history.Row
	for name, cookie := range map[string][]string{"admin": admin, "viewer": viewer} {
		list := f.list("", cookie)
		if list.Total != 4 || len(list.Projects) != 3 || list.Rows[0].Issue != 4243 || list.Counts["all"] != 4 {
			t.Errorf("%s: %+v", name, list)
			continue
		}
		hidden, own = list.Rows[0], list.Rows[1]
		if got := f.send("GET", "/api/history/log?run="+hidden.Run, "", cookie...); got.status != 200 || !strings.Contains(got.body, "log of "+vault) {
			t.Errorf("%s opens a log: %d", name, got.status)
		}
	}
	// A limited viewer: their project, and no trace of another one.
	list := f.list("", limited)
	if list.Total != 2 || list.Rows[0].Issue != 32 || list.Rows[1].Issue != 31 || len(list.Projects) != 1 || list.Projects[0].Slug != "acme/widget" || list.Counts["all"] != 2 {
		t.Errorf("%+v", list)
	}
	for _, path := range []string{"/api/history/run?run=", "/api/history/log?run="} {
		if got := f.send("GET", path+own.Run, "", limited...); got.status != 200 || strings.Contains(got.body, marker) {
			t.Errorf("their own run, %s: %d", path, got.status)
		}
		if got := f.send("GET", path+hidden.Run, "", limited...); got.status != 404 || got.body != noRun {
			t.Errorf("a run that is kept from them, %s: %d %s", path, got.status, got.body)
		}
	}
	kept, unknown := f.send("GET", "/api/history?project="+url.QueryEscape(vault), "", limited...), f.send("GET", "/api/history?project=no%2Fsuch", "", limited...)
	if kept.status != 404 || kept.plain() != unknown.plain() {
		t.Error("a limited viewer can tell a project that is kept from them from one that is not there")
	}
	for _, query := range []string{"", "?q=4243", "?q=vault", "?q=" + marker, "?result=failed", "?page=2", "?as_of=1", "?project=acme%2Fwidget"} {
		got := f.send("GET", "/api/history"+query, "", limited...)
		for _, no := range []string{marker, "vault", "424", "past-owner", f.home, "older run", "not in the project list", "unlisted"} {
			if strings.Contains(got.body, no) {
				t.Errorf("%s says %q to a limited viewer", query, no)
			}
		}
	}
	// What ends elsewhere changes not one byte of their answers, the count of
	// rounds included, and what ends in their own project does.
	paths := []string{"/api/history", "/api/history?as_of=1", "/api/history/run?run=" + own.Run, "/history"}
	before := map[string]string{}
	for _, path := range paths {
		before[path] = f.send("GET", path, "", limited...).plain()
	}
	for i := range 3 {
		f.past(10+i, vault, f.vault, 4250+i, "ok:merged", time.Minute)
		if list := f.list("", admin); list.Total != 5+i {
			t.Errorf("the admin sees %d", list.Total)
		}
		for _, path := range paths {
			if f.send("GET", path, "", limited...).plain() != before[path] {
				t.Errorf("another project's run shows in %s", path)
			}
		}
	}
	as := list.AsOf
	f.past(20, "acme/widget", f.root, 33, "ok:merged", time.Second)
	if list = f.list(fmt.Sprintf("?as_of=%d", as), limited); list.Newer != 1 || list.Total != 2 {
		t.Errorf("their own later run is not counted: %+v", list)
	}

	// Visitors: nothing, whatever is public, and the same as for an unknown address.
	for _, path := range []string{"/history", "/history.js", "/history.css", "/api/history", "/api/history/run?run=" + own.Run, "/api/history/log?run=" + own.Run} {
		if got := f.send("GET", path, "", "Accept", "", "Accept", "*/*"); got.status != 401 || got.body != "sign in first\n" {
			t.Errorf("a visitor gets %s: %d", path, got.status)
		}
	}
	for _, path := range []string{"/", "/p/acme/widget"} {
		if got := f.send("GET", path, ""); got.status != 200 || strings.Contains(got.body, "istory") || strings.Contains(got.body, "log of") {
			t.Errorf("the public page %s speaks of the run history: %d", path, got.status)
		}
	}

	// Taken away, it is gone at once, for a page that is open too.
	f.change(func(s *access.State) error {
		return s.SetProjects(s.Find("lim"), false, []access.Project{{Slug: vault, Root: "/somewhere/else"}})
	})
	limited, _ = f.signIn("lim")
	if list := f.list("", limited); list.Total != 0 || len(list.Projects) != 0 {
		t.Errorf("a project of another checkout is shown: %+v", list)
	}
	if got := f.send("GET", "/api/history/log?run="+own.Run, "", limited...); got.status != 404 {
		t.Errorf("a log after the project was taken away: %d", got.status)
	}
	f.change(func(s *access.State) error { return s.SetDisabled(s.Find("vic"), true) })
	if got := f.send("GET", "/api/history", "", append(viewer, "Accept", "")...); got.status == 200 {
		t.Error("a disabled account still reads the run history")
	}
}

func TestHistoryPageByRole(t *testing.T) {
	f := newOnePort(t, nil)
	for name, want := range map[string]bool{"ann": true, "vic": false, "lim": false} {
		cookie, csrf := f.signIn(name)
		got := f.send("GET", "/history", "", cookie...)
		policy := got.header.Get("Content-Security-Policy")
		if got.status != 200 || !strings.Contains(got.body, `href="/history" aria-current="page"`) || !strings.Contains(got.body, `action="/signout"`) || !strings.Contains(got.body, ">"+name+"<") {
			t.Errorf("%s: %d", name, got.status)
		}
		if !strings.Contains(policy, "form-action 'self'") || strings.Contains(policy, "unsafe") {
			t.Error(policy)
		}
		if strings.Contains(got.body, `href="/global"`) != want || strings.Contains(got.body, `href="/access"`) != want {
			t.Errorf("%s has the wrong tabs", name)
		}
		rest := regexp.MustCompile(`(?s)<form method="post" action="/signout">.*?</form>`).ReplaceAllString(got.body, "")
		if strings.Contains(rest, csrf) || strings.Contains(rest, "<form") || strings.Contains(rest, "/app.js") || strings.Contains(rest, "acme/") {
			t.Errorf("the page of %s holds a token, a form, the editor or a project", name)
		}
		if strings.Contains(got.body, "Very old runs can be missing") != (name == "lim") {
			t.Errorf("%s is told the wrong thing about old runs", name)
		}
		// The way there, from the Fleet page, a project and the account.
		for path, link := range map[string]string{"/": `href="/history"`, "/map/acme-widget.html": `href="/history?project=acme/widget"`, "/account": `href="/history"`} {
			if got := f.send("GET", path, "", cookie...); !strings.Contains(got.body, link) {
				t.Errorf("%s: no way from %s to the run history", name, path)
			}
		}
	}
	// On this machine the operator has it as before, with the way to the accounts.
	here := []string{"Host", strings.TrimPrefix(f.origin, "http://"), "Cf-Connecting-Ip", "", "X-Forwarded-Proto", ""}
	_, key, _ := StatusAddress(f.home)
	in := f.send("POST", "/local", "", append(here, "X-Talos-Token", key, "Origin", f.origin)...)
	cookie, _, _ := strings.Cut(in.header.Get("Set-Cookie"), ";")
	page := f.send("GET", "/history", "", append(here, "Cookie", cookie)...)
	if page.status != 200 || !strings.Contains(page.body, `href="/access"`) || !strings.Contains(page.body, `href="/global"`) || strings.Contains(page.body, "/signout") {
		t.Errorf("the operator's page lost its tabs or has a sign-out: %d", page.status)
	}
	if got := f.send("GET", "/api/history", "", here...); got.status != 403 {
		t.Errorf("the run history on this machine without the key: %d", got.status)
	}
}
