package dashboard

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/webui"
)

var (
	servedCard  = regexp.MustCompile(`(?s)<article class="mc-lane .*?</article>`)
	servedStop  = regexp.MustCompile(` data-run="([0-9a-f]{32})" data-seen="([^"]*)" data-label="([^"]*)"`)
	servedCSRF  = regexp.MustCompile(` data-csrf="([^"]+)"`)
	panelClass  = regexp.MustCompile(` class="([^"]*)"`)
	servedStamp = regexp.MustCompile(` data-stamp="([^"]+)"`)
)

func lanesPanel(t *testing.T, page string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="part-lanes">`)
	if !ok {
		t.Fatal("no Lanes panel")
	}
	panel, _, _ := strings.Cut(rest, "</section>")
	return panel
}

// driver is a live run without a lane, and the channel on which a stop now
// reaches its watcher.
func (f *liveFixture) driver(id string, issue int) (heard func() bool) {
	f.t.Helper()
	dir := filepath.Join(f.home, "run-control", id)
	if _, err := os.Stat(dir); err != nil {
		f.write(filepath.Join(f.home, "run-control", "active", id), "")
		f.write(filepath.Join(dir, "info"), control.Record{ID: id, Visible: true, Slug: "acme/widget", Issue: issue, PID: 2147480001, Worktree: f.root, Owner: "operator", Started: time.Now().Add(-40 * time.Second).UnixNano()}.JSON())
		f.write(filepath.Join(dir, "log"), "private log line\n")
		life, err := os.OpenFile(filepath.Join(dir, "live"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			f.t.Fatal(err)
		}
		f.t.Cleanup(func() { life.Close() })
		if err := syscall.Flock(int(life.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.t.Fatal(err)
		}
	}
	channel := filepath.Join(dir, "interrupt")
	if err := syscall.Mkfifo(channel, 0600); err != nil {
		f.t.Fatal(err)
	}
	fd, err := syscall.Open(channel, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { syscall.Close(fd) })
	return func() bool { n, _ := syscall.Read(fd, make([]byte, 8)); return n > 0 }
}

// What live.js sends for a pressed button, taken from the served page: a gentle
// stop, then a hurried one, for the run of a held lane and for one without.
func TestStopFromTheServedCards(t *testing.T) {
	f := newLiveFixture(t)
	held, loose := strings.Repeat("a", 32), strings.Repeat("b", 32)
	heard := map[string]func() bool{held: f.driver(held, 19), loose: f.driver(loose, 23)}
	origin, client := f.serve(true)
	for _, path := range []string{"/", "/map/acme-widget.html"} {
		page, _ := f.ask(client, "GET", origin+path, 200, "", nil)
		if panel := lanesPanel(t, page); !strings.Contains(panel, "2 live · 1 of 4 lanes held") || len(servedCard.FindAllString(panel, -1)) != 2 || strings.Count(panel, "Starting, no lane held yet") != 1 || strings.Count(panel, " free") != 1 {
			t.Errorf("%s: %s", path, panel)
		}
	}
	card := func(id string) (text, csrf, seen string) {
		t.Helper()
		page, _ := f.ask(client, "GET", origin+"/", 200, "", nil)
		for _, text := range servedCard.FindAllString(lanesPanel(t, page), -1) {
			if m := servedStop.FindStringSubmatch(text); m != nil && m[1] == id {
				if !strings.Contains(text, `role="status"`) && strings.Contains(text, "data-stop=") {
					t.Error("live.js has no place for the answer")
				}
				return text, servedCSRF.FindStringSubmatch(page)[1], html.UnescapeString(m[2])
			}
		}
		t.Fatalf("no card for the run in\n%s", lanesPanel(t, page))
		return
	}
	press := func(id, csrf, seen, mode string, want int) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"id": id, "seen": seen, "mode": mode})
		f.ask(client, "POST", origin+"/stop-lane", want, string(body), http.Header{"Origin": {origin}, "Content-Type": {"application/json"}, "X-Csrf-Token": {csrf}})
	}
	for _, id := range []string{held, loose} {
		text, csrf, seen := card(id)
		if strings.Count(text, `data-stop="graceful" data-menu-close>Stop after this stage<`) != 1 || strings.Count(text, `data-stop="now" data-menu-close>Stop now…<`) != 1 {
			t.Fatalf("the menu\n%s", text)
		}
		press(id, "wrong", seen, "graceful", 403)
		press(id, csrf, "1:qa", "graceful", 409)
		press(id, csrf, seen, "graceful", 202)
		text, csrf, seen = card(id)
		if !strings.Contains(text, "Stop requested, ends after this stage") || strings.Contains(text, `data-stop="graceful"`) || !strings.Contains(text, `data-stop="now"`) {
			t.Errorf("after a gentle stop\n%s", text)
		}
		if heard[id]() {
			t.Error("a gentle stop interrupted the run")
		}
		press(id, csrf, seen, "now", 202)
		if !heard[id]() {
			t.Error("a hurried stop did not reach the watcher")
		}
		if text, _, _ = card(id); !strings.Contains(text, "Stopping now") || strings.Contains(text, "data-stop=") {
			t.Errorf("after a hurried stop\n%s", text)
		}
	}
}

// The signed-in read-only pages show the same rows, hear of a new run and offer nothing.
func TestReadOnlyPagesShowARunThatStarts(t *testing.T) {
	f := newLiveFixture(t)
	f.remote("Authorization")
	origin, local := f.serve(false)
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	signed := http.Header{"Authorization": {"Bearer " + f.jwt(nil)}}
	remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	get := func(path string) [2]string {
		a, _ := f.ask(local, "GET", origin+path, 200, "", nil)
		b, _ := f.ask(away, "GET", remote+path, 200, "", signed)
		return [2]string{a, b}
	}
	for _, path := range []string{"/", "/map/acme-widget.html"} {
		before := get(path)
		id := map[string]string{"/": strings.Repeat("c", 32), "/map/acme-widget.html": strings.Repeat("d", 32)}[path]
		f.driver(id, len(path)+30)
		for i, page := range get(path) {
			panel := lanesPanel(t, page)
			if !strings.Contains(panel, "Starting, no lane held yet") || !strings.Contains(panel, fmt.Sprintf(`data-issue="%d"`, len(path)+30)) || strings.Contains(panel, "<button") || strings.Contains(panel, "<details") {
				t.Errorf("%s, view %d: %s", path, i, panel)
			}
			hasNoControls(t, path, page)
			if strings.Contains(page, strings.Repeat(id[:1], 32)) || strings.Contains(page, ">operator<") {
				t.Errorf("%s, view %d names a run or its owner", path, i)
			}
			if servedStamp.FindStringSubmatch(before[i])[1] == servedStamp.FindStringSubmatch(page)[1] {
				t.Errorf("%s, view %d: an open page would not hear of it", path, i)
			}
		}
	}
}

// Each class in the panel has a rule in the sheet its page carries.
func TestLanesPanelIsStyled(t *testing.T) {
	f := newLiveFixture(t)
	f.driver(strings.Repeat("b", 32), 23)
	origin, client := f.serve(true)
	fleet, _ := f.ask(client, "GET", origin+"/", 200, "", nil)
	sheet, _ := f.ask(client, "GET", origin+"/style.css", 200, "", nil)
	project, _ := f.ask(client, "GET", origin+"/map/acme-widget.html", 200, "", nil)
	saved, err := os.ReadFile(filepath.Join(f.home, "maps", "acme-widget.html"))
	if err != nil {
		t.Fatal(err)
	}
	savedFleet, err := os.ReadFile(filepath.Join(f.home, "maps", "fleet.html"))
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range map[string][2]string{"Fleet": {fleet, sheet}, "project": {project, project}, "saved project": {string(saved), string(saved)}, "saved Fleet": {string(savedFleet), string(savedFleet)}} {
		if !strings.Contains(page[1], "@container lanes") {
			t.Errorf("%s: no sheet for the panel", name)
		}
		for _, m := range panelClass.FindAllStringSubmatch(lanesPanel(t, page[0]), -1) {
			for _, class := range strings.Fields(m[1]) {
				if !strings.Contains(page[1], "."+class) {
					t.Errorf("%s: .%s has no style", name, class)
				}
			}
		}
	}
	if strings.Count(webui.MissionCSS, "{") != strings.Count(webui.MissionCSS, "}") {
		t.Error("unbalanced sheet")
	}
}
