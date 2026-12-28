package dashboard

// #1725: an offline two-lane stop and recovery trial. Each lane is a real
// child process under a real control watcher (this test binary run as the
// driver and the watcher, never a Talos run or a real agent); the requests are
// the ones the Fleet page sends.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
)

const laneStopEnv = "LANESTOP_DRIVER"

// TestLaneStopWatcher is the watcher program of a synthetic driver.
func TestLaneStopWatcher(t *testing.T) {
	if os.Getenv("TALOS_RUN_WATCH") == "" {
		t.Skip("only a synthetic driver starts it")
	}
	os.Exit(control.Watch())
}

// TestLaneStopDriver is the synthetic driver: it leads its own group, takes a
// watcher and a record, and works on a stage (a sleeping child) until a stop now.
func TestLaneStopDriver(t *testing.T) {
	raw := os.Getenv(laneStopEnv)
	if raw == "" {
		t.Skip("only the lane trial starts it")
	}
	var spec struct {
		Home, Slug, Root string
		Issue            int
	}
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatal(err)
	}
	store := control.Store{Home: spec.Home}
	d, err := store.Start(context.Background(), control.StartOptions{Issue: spec.Issue, Visible: true, Slug: spec.Slug, Worktree: spec.Root,
		Since: time.Now().UnixNano(), Watcher: []string{os.Args[0], "-test.run=^TestLaneStopWatcher$"}, Program: []string{"talos", "run"}})
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	ctx, done := d.Signals(context.Background())
	defer done()
	stage := exec.Command("sleep", "600")
	if err := stage.Start(); err != nil {
		t.Fatal(err)
	}
	d.Stage("developer", spec.Issue)
	fmt.Println("ready", d.ID(), stage.Process.Pid)
	<-ctx.Done()
	stage.Process.Kill()
	stage.Wait()
	d.Finish(control.End{ExitStatus: 143})
	os.Exit(control.ExitCode(context.Cause(ctx), 0))
}

type syntheticLane struct {
	id            string
	driver, stage int
	exited        chan struct{}
}

func startSyntheticLane(t *testing.T, home, root string, issue int) *syntheticLane {
	t.Helper()
	spec, _ := json.Marshal(map[string]any{"Home": home, "Slug": "acme/widget", "Root": root, "Issue": issue})
	cmd := exec.Command(os.Args[0], "-test.run=^TestLaneStopDriver$")
	cmd.Env = append(os.Environ(), laneStopEnv+"="+string(spec))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // its own group, as `run` makes it
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	l := &syntheticLane{driver: cmd.Process.Pid, exited: make(chan struct{})}
	go func() { cmd.Wait(); close(l.exited) }()
	t.Cleanup(func() { syscall.Kill(-l.driver, syscall.SIGKILL) })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "ready ") {
		t.Fatalf("synthetic lane %d: %q %v", issue, line, err)
	}
	fields := strings.Fields(line)
	l.id = fields[1]
	l.stage, _ = strconv.Atoi(fields[2])
	return l
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// stopTrial presses the buttons of the served page as live.js does.
type stopTrial struct {
	t      *testing.T
	f      *liveFixture
	origin string
	client *http.Client
}

func (s *stopTrial) page(path string) (page, csrf string) {
	s.t.Helper()
	page, _ = s.f.ask(s.client, "GET", s.origin+path, 200, "", nil)
	if m := servedCSRF.FindStringSubmatch(page); m != nil {
		csrf = m[1]
	}
	return
}

// card is the served card of one run, "" when there is none.
func (s *stopTrial) card(id string) (text, csrf string) {
	s.t.Helper()
	page, csrf := s.page("/")
	for _, text := range servedCard.FindAllString(lanesPanel(s.t, page), -1) {
		if strings.Contains(text, ` data-run="`+id+`"`) {
			return text, csrf
		}
	}
	return "", csrf
}

func (s *stopTrial) press(id, seen, mode, csrf string, want int) {
	s.t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "seen": seen, "mode": mode})
	s.f.ask(s.client, "POST", s.origin+"/stop-lane", want, string(body), http.Header{"Origin": {s.origin}, "Content-Type": {"application/json"}, "X-Csrf-Token": {csrf}})
}

func seenOf(t *testing.T, card string) string {
	t.Helper()
	m := servedStop.FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("no stop attributes on\n%s", card)
	}
	return html.UnescapeString(m[2])
}

func bothButtons(card string) bool {
	return strings.Contains(card, `data-stop="graceful"`) && strings.Contains(card, `data-stop="now"`)
}

func TestLaneStopTwoLaneTrial(t *testing.T) {
	f := newLiveFixture(t)
	shared := filepath.Join(t.TempDir(), "fleet")
	f.env = append(f.env, "TALOS_FLEET_DIR="+shared)
	f.remote("Authorization")
	a, b := startSyntheticLane(t, f.home, f.root, 31), startSyntheticLane(t, f.home, f.root, 32)
	origin, client := f.serve(true)
	s := &stopTrial{t: t, f: f, origin: origin, client: client}
	store := control.Store{Home: f.home}

	// (0) both lanes show live cards with both buttons.
	cardA, csrf := s.card(a.id)
	cardB, _ := s.card(b.id)
	if !bothButtons(cardA) || !bothButtons(cardB) || !strings.Contains(cardA, `data-issue="31"`) {
		t.Fatalf("live cards\n%s\n%s", cardA, cardB)
	}
	seenA := seenOf(t, cardA)

	// (1) Stop lane on A: requested and pending, Stop now still offered, nothing interrupted.
	s.press(a.id, seenA, "graceful", csrf, 202)
	cardA, _ = s.card(a.id)
	if !strings.Contains(cardA, "Stop requested, ends after this stage") || strings.Contains(cardA, `data-stop="graceful"`) || !strings.Contains(cardA, `data-stop="now"`) {
		t.Fatalf("after Stop lane\n%s", cardA)
	}
	time.Sleep(300 * time.Millisecond)
	if !alive(a.driver) || !alive(a.stage) {
		t.Fatal("a graceful stop interrupted the stage")
	}
	if cardB, _ = s.card(b.id); !bothButtons(cardB) {
		t.Fatalf("B changed\n%s", cardB)
	}

	// (2) Stop now on A while graceful is pending.
	s.press(a.id, seenA, "now", csrf, 202)
	select {
	case <-a.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("A's driver did not end")
	}
	waitFor(t, "A's stage to end", func() bool { return !alive(a.stage) })
	waitFor(t, "A's record to be stopped/aborted", func() bool {
		r, err := store.Status(a.id)
		return err == nil && r.Status == control.StatusStopped && r.Result == "aborted"
	})
	if text, _ := s.card(a.id); text != "" {
		t.Fatalf("the live card of A stayed\n%s", text)
	}
	recent := false
	for _, r := range store.List("acme/widget", true) {
		recent = recent || r.ID == a.id && r.Result == "aborted" && r.Status == control.StatusStopped
	}
	if !recent {
		t.Fatal("A's recent result was not kept")
	}
	s.press(a.id, seenA, "now", csrf, 409) // a late press on the ended run

	// (3) Stop now on B ends B alone and leaves A's result as it was.
	cardB, csrf = s.card(b.id)
	if !alive(b.driver) || !alive(b.stage) {
		t.Fatal("B was touched by A's stop")
	}
	s.press(b.id, seenOf(t, cardB), "now", csrf, 202)
	select {
	case <-b.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("B's driver did not end")
	}
	waitFor(t, "B aborted", func() bool {
		r, err := store.Status(b.id)
		return err == nil && r.Result == "aborted" && r.Status == control.StatusStopped
	})
	if r, err := store.Status(a.id); err != nil || r.Result != "aborted" || r.Status != control.StatusStopped {
		t.Fatalf("A's result changed: %+v %v", r, err)
	}
	if text, _ := s.card(b.id); text != "" {
		t.Fatalf("B's live card stayed\n%s", text)
	}

	// (4) Recovery: a new run for A's issue shows a live card with controls again.
	a2 := startSyntheticLane(t, f.home, f.root, 31)
	card, csrf := s.card(a2.id)
	if !bothButtons(card) || !strings.Contains(card, `data-issue="31"`) {
		t.Fatalf("recovered card\n%s", card)
	}
	if r, _ := store.Status(a.id); r.Result != "aborted" {
		t.Fatal("the new run rewrote the old result")
	}

	// (5) Refusals. Nothing below may stop a2.
	seen2 := seenOf(t, card)
	touched := func() bool { _, err := os.Stat(filepath.Join(f.home, "run-control", a2.id, "stop")); return err == nil }
	s.press(a2.id, "32:developer", "now", csrf, 409)          // wrong issue
	s.press(a2.id, "31:qa", "now", csrf, 409)                 // wrong stage
	s.press(a2.id, "acme/other:31", "now", csrf, 409)         // wrong repository form
	s.press(a2.id, "", "now", csrf, 400)                      // no confirmation
	s.press(strings.Repeat("0", 32), seen2, "now", csrf, 409) // wrong ID
	s.press(b.id, seen2, "now", csrf, 409)                    // an ended run's ID
	s.press(a2.id, seen2, "now", "wrong", 403)
	s.press(a2.id, seen2, "later", csrf, 400)
	if touched() || !alive(a2.driver) || !alive(a2.stage) {
		t.Fatal("a refused request stopped the run")
	}

	// A read-only local page and the signed-in remote page show the lane and offer nothing.
	readOnly, readOnlyID := readOnlyPage(t)
	remoteShown := remotePage(t, f)
	for name, c := range map[string]struct{ page, id string }{"read-only local": {readOnly, readOnlyID}, "remote": {remoteShown, a2.id}} {
		page := c.page
		panel := lanesPanel(t, page)
		if strings.Contains(page, c.id) || strings.Contains(page, "data-stop") || strings.Contains(page, "Stop now") || !strings.Contains(panel, `data-issue="31"`) {
			t.Errorf("%s page: %s", name, panel)
		}
		hasNoControls(t, name, page)
	}
	remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	body, _ := json.Marshal(map[string]string{"id": a2.id, "seen": seen2, "mode": "now"})
	remoteCSRF := csrf // with no token of its own the remote page could not even ask
	if m := servedCSRF.FindStringSubmatch(remoteShown); m != nil {
		remoteCSRF = m[1]
	}
	res, err := away.Do(mustRequest(t, "POST", remote+"/stop-lane", string(body), http.Header{"Authorization": {"Bearer " + f.jwt(nil)}, "Origin": {remote}, "Content-Type": {"application/json"}, "X-Csrf-Token": {remoteCSRF}}))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode < 400 || touched() || !alive(a2.stage) {
		t.Fatalf("the remote listener took a stop: HTTP %d", res.StatusCode)
	}

	// TALOS_FLEET_DIR alone gives no control over another home: its lane is
	// listed, but its run ID is unknown here and its card has no buttons.
	otherLane := filepath.Join(t.TempDir(), "elsewhere")
	os.MkdirAll(otherLane, 0700)
	if err := NewFleetWriter("", shared).PublishFleet(FleetLane{Repo: "acme/elsewhere", Worktree: otherLane, Issue: 77, Stage: "qa", StartedAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	foreign := strings.Repeat("e", 32) // a run ID this home does not know
	s.press(foreign, "77:qa", "now", csrf, 409)
	s.press(foreign, "77:qa", "graceful", csrf, 409)
	var shown string
	waitFor(t, "the other home's lane to be listed", func() bool {
		shown, _ = s.page("/")
		return strings.Contains(shown, "acme/elsewhere")
	})
	if strings.Contains(shown, foreign) {
		t.Fatal("the page names the other home's run")
	}
	seenForeign := false
	for _, art := range laneArticle.FindAllString(shown, -1) {
		if !strings.Contains(art, "acme/elsewhere") {
			continue
		}
		seenForeign = true
		if strings.Contains(art, "data-stop") || strings.Contains(art, "data-run") || strings.Contains(art, "Stop now") {
			t.Fatalf("the other home's lane card offers controls: %s", art)
		}
	}
	if !seenForeign {
		t.Fatal("no lane card for the other home's lane: the control check above looked at nothing")
	}

	// A lane published more than six hours ago with no matching live run is hidden.
	// (one publisher per process holds one record: clear the fresh one first)
	os.RemoveAll(shared)
	old := FleetLane{Repo: "acme/ancient", Worktree: otherLane + "-old", Issue: 5, Stage: "qa", StartedAt: time.Now().Add(-7 * time.Hour)}
	if err := NewFleetWriter("", shared).PublishFleet(old); err != nil {
		t.Fatal(err)
	}
	if page, _ := s.page("/"); strings.Contains(page, "acme/ancient") {
		t.Fatal("a stale published lane is shown")
	}
	source := fleetSource{shared: shared, home: f.home}
	if rows := source.snapshot(t.Context(), old.StartedAt.Add(time.Hour)); len(rows) != 1 || rows[0].Repo != "acme/ancient" {
		t.Fatalf("the lane was never published, so hiding it proves nothing: %+v", rows)
	}
	for _, row := range source.snapshot(t.Context(), time.Now()) {
		if row.Repo == "acme/ancient" {
			t.Fatalf("a stale lane without a live run is shown: %+v", row)
		}
	}
	if !alive(a2.stage) {
		t.Fatal("a2 ended during the refusals")
	}
}

func mustRequest(t *testing.T, method, url, body string, header http.Header) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		r.Header[k] = v
	}
	return r
}

// readOnlyPage serves the same home without writes: a page that may only show.
var laneArticle = regexp.MustCompile(`(?s)<article[^>]*class="[^"]*mc-lane[^"]*".*?</article>`)

func readOnlyPage(t *testing.T) (page, id string) {
	g := newLiveFixture(t) // a home of its own: one home has one dashboard mode
	lane := startSyntheticLane(t, g.home, g.root, 31)
	origin, client := g.serve(false)
	page, _ = g.ask(client, "GET", origin+"/", 200, "", nil)
	return page, lane.id
}

// TestInspectLanesStop keeps the two synthetic lanes up for tests/go_lanes_stop_browser.js. It is
// skipped unless TALOS_LANES_STOP_INSPECT names a directory that does not exist yet:
//
//	TALOS_LANES_STOP_INSPECT=/tmp/talos-lanes go test -count=1 -run '^TestInspectLanesStop$' -timeout 30m ./internal/dashboard
//
// The directory gets views.json (the private link, loopback only) and, while the browser
// works, the trigger files start-a and started-a: when the checker creates start-a, a new
// synthetic run for lane A's issue is registered and started-a is written. Delete views.json
// to end the test; every lane process of it is killed then.
func TestInspectLanesStop(t *testing.T) {
	dir := os.Getenv("TALOS_LANES_STOP_INSPECT")
	if dir == "" {
		t.Skip("set TALOS_LANES_STOP_INSPECT to look at the pages")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dir)
	f := newLiveFixture(t)
	startSyntheticLane(t, f.home, f.root, 31)
	startSyntheticLane(t, f.home, f.root, 32)
	origin, _ := f.serve(true)
	_, key, _ := StatusAddress(f.home)
	raw, err := json.MarshalIndent(map[string]any{
		// away and password only satisfy the runner's checks; the checker uses neither.
		"away": "http://talos.localhost:" + strconv.Itoa(freePort(t)), "local": origin, "link": origin + "/?t=" + key,
		"password": "unused-fixture-value", "control": dir, "slug": "acme/widget", "issues": map[string]int{"a": 31, "b": 32},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "views.json")
	if err := os.WriteFile(list, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(list)
	defer os.Remove(filepath.Join(dir, "start-a"))
	defer os.Remove(filepath.Join(dir, "started-a"))
	until, _ := t.Deadline()
	for {
		if _, err := os.Lstat(list); err != nil || !until.IsZero() && time.Until(until) < 15*time.Second {
			return
		}
		if _, err := os.Lstat(filepath.Join(dir, "start-a")); err == nil {
			os.Remove(filepath.Join(dir, "start-a"))
			startSyntheticLane(t, f.home, f.root, 31)
			os.WriteFile(filepath.Join(dir, "started-a"), nil, 0600)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func remotePage(t *testing.T, f *liveFixture) string {
	away := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer away.CloseIdleConnections()
	page, _ := f.ask(away, "GET", fmt.Sprintf("http://127.0.0.1:%d/", f.port), 200, "", http.Header{"Authorization": {"Bearer " + f.jwt(nil)}})
	return page
}
