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
	"github.com/benmarte/talos/internal/lanes"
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
// watcher and a record, and works on a stage (a sleeping child) or waits for CI.
// It ends the way a real driver does: a stop now ends the stage, saves the
// unfinished work through the same lanes.Save the engine calls (#1687) and exits
// 143; a graceful stop is read at a boundary (the end of the stage, or the next
// poll of a wait) and ends the run as stop-requested; a stage that ends with no
// stop ends the run as merged.
func TestLaneStopDriver(t *testing.T) {
	raw := os.Getenv(laneStopEnv)
	if raw == "" {
		t.Skip("only the lane trial starts it")
	}
	var spec laneSpec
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
	length := 600 * time.Second
	if spec.StageMS > 0 {
		length = time.Duration(spec.StageMS) * time.Millisecond
	}
	var stage *exec.Cmd
	ended, pid := make(chan struct{}), 0
	if spec.Mode == "ci" { // a wait has no child; it ends when its time is up
		d.Stage("ci", spec.Issue)
		time.AfterFunc(length, func() { close(ended) })
	} else {
		stage = exec.Command("sleep", fmt.Sprintf("%.3f", length.Seconds()))
		if err := stage.Start(); err != nil {
			t.Fatal(err)
		}
		pid = stage.Process.Pid
		go func() { stage.Wait(); close(ended) }()
		d.Stage("developer", spec.Issue)
	}
	fmt.Println("ready", d.ID(), pid)
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done(): // a stop now
			end := control.End{ExitStatus: 143}
			if stage != nil {
				stage.Process.Kill()
				<-ended
			}
			if spec.Repo != "" {
				if repo, err := lanes.Open(context.Background(), spec.Repo, lanes.Options{}); err != nil {
					end.Unsaved = true
				} else if saved, err := repo.Save(context.Background(), spec.Issue, lanes.RoleDeveloper); err != nil || saved.State != lanes.SaveDone {
					end.Unsaved = true
				} else {
					end.Saved = true
				}
			}
			d.Finish(end)
			os.Exit(control.ExitCode(context.Cause(ctx), 0))
		case <-ended: // the boundary after a stage
			if d.StopPending() {
				d.Finish(control.End{StopLine: "stop reason=stop-requested"})
			} else {
				d.Finish(control.End{StopLine: "stop merged #" + strconv.Itoa(spec.Issue)})
			}
			os.Exit(0)
		case <-poll.C: // a wait looks at the mark within a poll; a stage only when it ends
			if spec.Mode == "ci" && d.StopPending() {
				d.Finish(control.End{StopLine: "stop reason=stop-requested"})
				os.Exit(0)
			}
		}
	}
}

// laneSpec tells the synthetic driver what to be. Mode "ci" waits for CI; else it
// works on a stage. StageMS is how long the stage or wait lasts (0: until stopped).
// Repo is a git checkout whose unfinished work a stop now saves.
type laneSpec struct {
	Home, Slug, Root, Mode, Repo string
	Issue, StageMS               int
}

type syntheticLane struct {
	id            string
	driver, stage int
	exited        chan struct{}
	code          int // the exit status, once exited is closed
}

func startSyntheticLane(t *testing.T, home, root string, issue int) *syntheticLane {
	return startLane(t, laneSpec{Home: home, Slug: "acme/widget", Root: root, Issue: issue})
}

func startLane(t *testing.T, spec laneSpec) *syntheticLane {
	t.Helper()
	issue := spec.Issue
	raw, _ := json.Marshal(spec)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLaneStopDriver$")
	cmd.Env = append(os.Environ(), laneStopEnv+"="+string(raw))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // its own group, as `run` makes it
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	l := &syntheticLane{driver: cmd.Process.Pid, exited: make(chan struct{})}
	go func() { cmd.Wait(); l.code = cmd.ProcessState.ExitCode(); close(l.exited) }()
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
// works, trigger files for each named lane (a, b, ci, stale, one, two; see browserLanes):
//
//	start-<name>  the checker creates it; a new synthetic run for that lane is registered
//	              and started-<name> is written
//	end-<name>    the checker creates it; the lane's current run gets a Stop now through the
//	              control store, its driver is awaited, and ended-<name> is written
//
// views.json holds "issues" (name -> issue number) and "slugs" (name -> repository). Delete
// views.json to end the test; every lane process of it is killed then.
func TestInspectLanesStop(t *testing.T) {
	dir := os.Getenv("TALOS_LANES_STOP_INSPECT")
	if dir == "" {
		t.Skip("set TALOS_LANES_STOP_INSPECT to look at the pages")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	f := newLiveFixture(t)
	// a, b: the two sibling lanes; ci waits for CI; stale is stopped and reused by the
	// checker; one and two are the same issue number in two projects.
	browserLanes := map[string]laneSpec{
		"a": {Issue: 31}, "b": {Issue: 32}, "ci": {Issue: 33, Mode: "ci"}, "stale": {Issue: 34},
		"one": {Slug: "acme/one", Issue: 41}, "two": {Slug: "acme/two", Issue: 41},
	}
	issues, slugs, current := map[string]int{}, map[string]string{}, map[string]*syntheticLane{}
	store := control.Store{Home: f.home}
	names := make([]string, 0, len(browserLanes))
	for name, spec := range browserLanes {
		spec.Home, spec.Root = f.home, f.root
		if spec.Slug == "" {
			spec.Slug = "acme/widget"
		}
		browserLanes[name], issues[name], slugs[name] = spec, spec.Issue, spec.Slug
		current[name] = startLane(t, spec)
		names = append(names, name)
		for _, prefix := range []string{"start-", "started-", "end-", "ended-"} {
			defer os.Remove(filepath.Join(dir, prefix+name))
		}
	}
	origin, _ := f.serve(true)
	_, key, _ := StatusAddress(f.home)
	raw, err := json.MarshalIndent(map[string]any{
		// away and password only satisfy the runner's checks; the checker uses neither.
		"away": "http://talos.localhost:" + strconv.Itoa(freePort(t)), "local": origin, "link": origin + "/?t=" + key,
		"password": "unused-fixture-value", "control": dir, "slug": "acme/widget", "issues": issues, "slugs": slugs,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "views.json")
	if err := os.WriteFile(list, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(list)
	until, _ := t.Deadline()
	for {
		if _, err := os.Lstat(list); err != nil || !until.IsZero() && time.Until(until) < 15*time.Second {
			return
		}
		for _, name := range names {
			if _, err := os.Lstat(filepath.Join(dir, "start-"+name)); err == nil {
				os.Remove(filepath.Join(dir, "start-"+name))
				current[name] = startLane(t, browserLanes[name])
				os.WriteFile(filepath.Join(dir, "started-"+name), nil, 0600)
			}
			if _, err := os.Lstat(filepath.Join(dir, "end-"+name)); err == nil {
				os.Remove(filepath.Join(dir, "end-"+name))
				lane := current[name]
				if err := store.Stop(lane.id, control.StopOptions{Now: true}); err != nil {
					t.Errorf("end-%s: %v", name, err)
				}
				select {
				case <-lane.exited:
				case <-time.After(20 * time.Second):
					t.Errorf("end-%s: the driver did not end", name)
				}
				os.WriteFile(filepath.Join(dir, "ended-"+name), nil, 0600)
			}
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

// ── #1725 stop trials: graceful, CI wait, retained edits, repeats, reuse, projects ──

func newStopTrial(t *testing.T) (*liveFixture, *stopTrial, control.Store) {
	t.Helper()
	f := newLiveFixture(t)
	origin, client := f.serve(true)
	return f, &stopTrial{t: t, f: f, origin: origin, client: client}, control.Store{Home: f.home}
}

func endsWith(t *testing.T, store control.Store, id, status, result string) {
	t.Helper()
	waitFor(t, "the record of "+id[:8]+" to be "+status+"/"+result, func() bool {
		r, err := store.Status(id)
		return err == nil && r.Status == status && r.Result == result
	})
}

func exited(t *testing.T, l *syntheticLane) {
	t.Helper()
	select {
	case <-l.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("the driver did not end")
	}
}

// A graceful stop during a stage waits for the stage, then ends the run as
// Stopped by request (not aborted); the sibling lane stays up with its controls.
func TestLaneStopGracefulDuringStage(t *testing.T) {
	f, s, store := newStopTrial(t)
	a := startLane(t, laneSpec{Home: f.home, Slug: "acme/widget", Root: f.root, Issue: 31, StageMS: 2500})
	b := startSyntheticLane(t, f.home, f.root, 32)
	card, csrf := s.card(a.id)
	s.press(a.id, seenOf(t, card), "graceful", csrf, 202)
	card, _ = s.card(a.id)
	if !strings.Contains(card, "Stop requested, ends after this stage") || strings.Contains(card, "Stopped") {
		t.Fatalf("pending card\n%s", card)
	}
	select {
	case <-a.exited:
		t.Fatal("a graceful stop ended the run before its stage did")
	default:
	}
	if !alive(a.stage) {
		t.Fatal("a graceful stop interrupted the stage")
	}
	exited(t, a)
	if a.code != 0 {
		t.Fatalf("exit status %d: a graceful stop is not an abort", a.code)
	}
	endsWith(t, store, a.id, control.StatusStopped, "stop-requested")
	if text, _ := s.card(a.id); text != "" {
		t.Fatalf("the card of the stopped lane stayed\n%s", text)
	}
	s.press(a.id, "31:developer", "graceful", csrf, 409) // a late press on the ended run
	if text, _ := s.card(b.id); !bothButtons(text) || !alive(b.driver) || !alive(b.stage) {
		t.Fatalf("the sibling was touched\n%s", text)
	}
}

// A graceful stop during a CI wait ends the waiting driver within a poll.
func TestLaneStopGracefulDuringCIWait(t *testing.T) {
	f, s, store := newStopTrial(t)
	a := startLane(t, laneSpec{Home: f.home, Slug: "acme/widget", Root: f.root, Issue: 31, Mode: "ci"})
	b := startSyntheticLane(t, f.home, f.root, 32)
	card, csrf := s.card(a.id)
	if !strings.Contains(card, "Waiting for CI") || !bothButtons(card) {
		t.Fatalf("the waiting card\n%s", card)
	}
	asked := time.Now()
	s.press(a.id, seenOf(t, card), "graceful", csrf, 202)
	exited(t, a)
	if took := time.Since(asked); took > 5*time.Second || a.code != 0 {
		t.Fatalf("the wait took %v to end, exit %d", took, a.code)
	}
	endsWith(t, store, a.id, control.StatusStopped, "stop-requested")
	if text, _ := s.card(b.id); !bothButtons(text) || !alive(b.stage) {
		t.Fatalf("the sibling was touched\n%s", text)
	}
}

// editedCheckout is a clone on the issue's branch with one tracked edit and one
// new file; its origin is local.
func editedCheckout(t *testing.T, issue int) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, who := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(who+"_NAME", "t")
		t.Setenv(who+"_EMAIL", "t@example.invalid")
	}
	work := filepath.Join(root, "w")
	gitOut(t, root, "init", "-q", "--bare", "-b", "main", "o.git")
	gitOut(t, root, "clone", "-q", "o.git", "w")
	os.WriteFile(filepath.Join(work, "f.txt"), []byte("base\n"), 0o600)
	gitOut(t, work, "add", "-A")
	gitOut(t, work, "commit", "-q", "-m", "base")
	gitOut(t, work, "push", "-q", "origin", "HEAD:main")
	gitOut(t, work, "remote", "set-head", "origin", "main")
	gitOut(t, work, "checkout", "-q", "-b", fmt.Sprintf("fix/issue-%d-x", issue))
	os.WriteFile(filepath.Join(work, "f.txt"), []byte("base\nedit\n"), 0o600)
	os.WriteFile(filepath.Join(work, "new.txt"), []byte("new\n"), 0o600)
	return work
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// Stop now with edits in the checkout keeps them: the driver saves them under
// refs/talos/wip/<issue>/developer (the #1687 path) before it ends as aborted.
func TestLaneStopNowKeepsEdits(t *testing.T) {
	work := editedCheckout(t, 31)
	f, s, store := newStopTrial(t)
	a := startLane(t, laneSpec{Home: f.home, Slug: "acme/widget", Root: f.root, Issue: 31, Repo: work})
	b := startSyntheticLane(t, f.home, f.root, 32)
	card, csrf := s.card(a.id)
	s.press(a.id, seenOf(t, card), "now", csrf, 202)
	exited(t, a)
	if a.code != 143 {
		t.Fatalf("exit status %d, want 143", a.code)
	}
	endsWith(t, store, a.id, control.StatusStopped, "aborted")
	log, err := store.Log(a.id)
	if err != nil || !strings.Contains(log, "unfinished work saved for recovery") || strings.Contains(log, "work-unsaved") {
		t.Fatalf("log %q %v", log, err)
	}
	ref := "refs/talos/wip/31/developer"
	if got := gitOut(t, work, "show", ref+":f.txt"); got != "base\nedit\n" {
		t.Fatalf("the saved edit: %q", got)
	}
	if got := gitOut(t, work, "show", ref+":new.txt"); got != "new\n" {
		t.Fatalf("the saved new file: %q", got)
	}
	if text, _ := s.card(b.id); !bothButtons(text) || !alive(b.stage) {
		t.Fatalf("the sibling was touched\n%s", text)
	}
}

// A graceful stop leaves the checkout's edits where they are: nothing is saved,
// moved or deleted by it.
func TestLaneStopGracefulLeavesEdits(t *testing.T) {
	work := editedCheckout(t, 31)
	f, s, store := newStopTrial(t)
	a := startLane(t, laneSpec{Home: f.home, Slug: "acme/widget", Root: f.root, Issue: 31, Repo: work, StageMS: 1000})
	card, csrf := s.card(a.id)
	s.press(a.id, seenOf(t, card), "graceful", csrf, 202)
	exited(t, a)
	endsWith(t, store, a.id, control.StatusStopped, "stop-requested")
	if got, _ := os.ReadFile(filepath.Join(work, "f.txt")); string(got) != "base\nedit\n" {
		t.Fatalf("the edit moved: %q", got)
	}
	if refs := gitOut(t, work, "for-each-ref", "refs/talos"); refs != "" {
		t.Fatalf("a graceful stop saved work: %q", refs)
	}
}

// Repeated clicks: the second request is no second stop. The marks keep their
// first write, and the card names the request once.
func TestLaneStopRepeatedRequests(t *testing.T) {
	f, s, _ := newStopTrial(t)
	a := startSyntheticLane(t, f.home, f.root, 31)
	dir := filepath.Join(f.home, "run-control", a.id)
	card, csrf := s.card(a.id)
	seen := seenOf(t, card)
	mark := func(name string) (time.Time, bool) {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return time.Time{}, false
		}
		return info.ModTime(), true
	}
	s.press(a.id, seen, "graceful", csrf, 202)
	if _, ok := mark("stop"); !ok {
		t.Fatal("no stop mark")
	}
	s.press(a.id, seen, "graceful", csrf, 202) // the server takes a repeat as the same request
	s.press(a.id, seen, "graceful", csrf, 202)
	if _, now := mark("now"); now {
		t.Fatal("a graceful repeat became a stop now")
	}
	card, _ = s.card(a.id)
	if n := strings.Count(card, `role="status">Stop requested`); n != 1 || strings.Count(card, `data-stop="graceful"`) != 0 {
		t.Fatalf("the card names the request %d times\n%s", n, card)
	}
	s.press(a.id, seen, "now", csrf, 202) // hurrying is allowed once
	if _, ok := mark("now"); !ok {
		t.Fatal("no stop now mark")
	}
	exited(t, a)
	s.press(a.id, seen, "now", csrf, 409) // a click that comes late is refused, not a second stop
}

// A press that carries the run ID of a lane's earlier run, after a new run took
// the lane (same issue, same stage), is refused and the new run keeps going.
func TestLaneStopStaleCardAfterReuse(t *testing.T) {
	f, s, store := newStopTrial(t)
	first := startSyntheticLane(t, f.home, f.root, 31)
	card, csrf := s.card(first.id)
	staleSeen := seenOf(t, card)
	s.press(first.id, staleSeen, "now", csrf, 202)
	exited(t, first)
	endsWith(t, store, first.id, control.StatusStopped, "aborted")
	second := startSyntheticLane(t, f.home, f.root, 31)
	card, _ = s.card(second.id)
	if seenOf(t, card) != staleSeen {
		t.Fatal("the fixture's two runs must show the same stage, or this proves less")
	}
	// The page the person still has open shows the old card: its run ID and seen.
	s.press(first.id, staleSeen, "now", csrf, 409)
	s.press(first.id, staleSeen, "graceful", csrf, 409)
	if _, err := os.Lstat(filepath.Join(f.home, "run-control", second.id, "stop")); err == nil || !alive(second.driver) || !alive(second.stage) {
		t.Fatal("the stale press reached the new run")
	}
	if card, _ = s.card(second.id); !bothButtons(card) || strings.Contains(card, "Stop requested") {
		t.Fatalf("the new run's card changed\n%s", card)
	}
	if r, _ := store.Status(first.id); r.Result != "aborted" {
		t.Fatalf("the old result changed: %+v", r)
	}
}

// The same issue number in two projects: a stop of acme/one #31 leaves acme/two #31 alone.
func TestLaneStopSameIssueInTwoProjects(t *testing.T) {
	f, s, store := newStopTrial(t)
	one := startLane(t, laneSpec{Home: f.home, Slug: "acme/one", Root: f.root, Issue: 31})
	two := startLane(t, laneSpec{Home: f.home, Slug: "acme/two", Root: f.root, Issue: 31})
	cardOne, csrf := s.card(one.id)
	cardTwo, _ := s.card(two.id)
	if !strings.Contains(cardOne, "acme/one") || !strings.Contains(cardTwo, "acme/two") || !bothButtons(cardOne) || !bothButtons(cardTwo) {
		t.Fatalf("the two cards\n%s\n%s", cardOne, cardTwo)
	}
	s.press(one.id, seenOf(t, cardOne), "graceful", csrf, 202)
	if cardTwo, _ = s.card(two.id); !bothButtons(cardTwo) || strings.Contains(cardTwo, "Stop requested") {
		t.Fatalf("the other project's card changed\n%s", cardTwo)
	}
	s.press(one.id, seenOf(t, cardOne), "now", csrf, 202)
	exited(t, one)
	endsWith(t, store, one.id, control.StatusStopped, "aborted")
	if text, _ := s.card(one.id); text != "" {
		t.Fatal("acme/one's card stayed")
	}
	cardTwo, _ = s.card(two.id)
	if !bothButtons(cardTwo) || !strings.Contains(cardTwo, "acme/two") || !alive(two.driver) || !alive(two.stage) {
		t.Fatalf("acme/two was stopped by acme/one's request\n%s", cardTwo)
	}
	if r, _ := store.Status(two.id); r.Status != control.StatusRunning || r.Result != "" {
		t.Fatalf("acme/two's record: %+v", r)
	}
	// The list the browser phase reads: the live run of the other project stays, the stopped one is gone.
	runs, _ := s.f.ask(s.client, "GET", s.origin+"/api/runs", 200, "", nil)
	if !strings.Contains(runs, two.id) || strings.Contains(runs, one.id) {
		t.Fatalf("/api/runs: %s", runs)
	}
}

// The words of each end differ: a natural completion, a rejected request, a stale
// press and a stop that was not confirmed are different things on the page.
func TestLaneStopOutcomesAreDistinct(t *testing.T) {
	f, s, store := newStopTrial(t)
	done := startLane(t, laneSpec{Home: f.home, Slug: "acme/widget", Root: f.root, Issue: 31, StageMS: 1200})
	held := startSyntheticLane(t, f.home, f.root, 32)
	card, csrf := s.card(done.id)
	seen := seenOf(t, card)
	s.press(held.id, "32:developer", "now", "wrong", 403) // rejected: no stop, nothing marked
	if _, err := os.Lstat(filepath.Join(f.home, "run-control", held.id, "stop")); err == nil {
		t.Fatal("a rejected request left a mark")
	}
	// Natural completion: merged, with no request. It is Completed, not Stopped, and says nothing is wrong.
	exited(t, done)
	endsWith(t, store, done.id, control.StatusCompleted, "ok:merged")
	page, _ := s.page("/")
	if strings.Contains(page, "Stop not confirmed") || strings.Contains(page, "Ended without a result") {
		t.Fatal("a natural completion is shown as a problem")
	}
	s.press(done.id, seen, "graceful", csrf, 409) // stale: it is over
	// A stop that was not confirmed: the watcher could not end the group (its own mark).
	if err := os.WriteFile(filepath.Join(f.home, "run-control", held.id, "stop-failed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the page to say that the stop was not confirmed", func() bool {
		page, _ = s.page("/")
		return strings.Contains(page, "Stop not confirmed")
	})
	if r, _ := store.Status(held.id); r.Status != control.StatusStopFailed {
		t.Fatalf("a failed stop is reported as %q", r.Status)
	}
	s.press(held.id, "32:developer", "now", csrf, 409)
	// The client's words for each: 409 stale or finished, 403 rejected, else failed, no answer unconfirmed.
	live, err := os.ReadFile("../webui/live.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{`409 ? "Stale or finished run"`, `403 ? "Stop rejected" : "Stop failed"`, `"Stop not confirmed — refresh to check"`, `"Stop requested"`} {
		if !strings.Contains(string(live), words) {
			t.Errorf("live.js lost %s", words)
		}
	}
}

// Cancel has no side effect: the page asks first, and nothing changes or is sent before the answer.
func TestLaneStopAsksBeforeRequesting(t *testing.T) {
	live, err := os.ReadFile("../webui/live.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(live)
	ask, request := strings.Index(text, `if (!window.confirm(question`), strings.Index(text, `fetch("/stop-lane"`)
	disable, requesting := strings.Index(text, `item.disabled = true`), strings.Index(text, `"Requesting stop…"`)
	if ask < 0 || request < 0 || ask > request || ask > disable || ask > requesting {
		t.Fatalf("confirm %d, disable %d, requesting %d, fetch %d: a cancel must come before every change", ask, disable, requesting, request)
	}
	if !strings.Contains(text[ask:ask+120], ") return;") {
		t.Fatal("a cancelled confirm does not return")
	}
}
