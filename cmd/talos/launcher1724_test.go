package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/dashboard"
)

// #1724 and #1725 through the real command. Every run below is `talos run
// --detach` started as its own process (this test binary as talos, against the
// made-up host of oracle_test.go). The launcher exits once its run is admitted,
// and the run goes on in a session of its own with a validator stage that waits
// for the test to let it finish. Nothing reaches a network or the real home.

// launcherStage is the validator of every lane: it records that it ran and its
// own process ID, then waits for go-<issue>. It gives up by itself after a few
// minutes, so a test that dies leaves nothing running for long.
const launcherStage = `cat >/dev/null
n=${TALOS_ISSUE:?}
echo "$TALOS_ROLE $$" >>"$KEEP/ran-$n"
i=0
while [ ! -e "$KEEP/go-$n" ]; do
  i=$((i + 1))
  [ "$i" -le 1800 ] || exit 3
  sleep 0.1
done
echo "CONFIRMED: issue $n is reproduced"`

const launcherWait = 3 * time.Minute

var launcherRunID = regexp.MustCompile(`(?m)^run_id=([0-9a-f]{32}) admission_ms=[0-9]+$`)

type launcherLanes struct {
	t      *testing.T
	s      *oracleSide
	store  control.Store
	ids    map[int]string
	stages map[int]int
}

func newLauncherLanes(t *testing.T, issues ...int) *launcherLanes {
	t.Helper()
	// Concurrent lanes need room on both limits: run.max_lanes bounds the lane
	// worktrees, and issues.max_parallel (1 by default) bounds the issues leased
	// at once, so a second lane would otherwise end with action=wait reason=cap.
	policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "stage"}},
		object{"run": object{"max_lanes": len(issues)}, "issues": object{"max_parallel": len(issues)}},
		object{"execution": object{"isolation": "worktree"}})
	s := newOracleSide(t, true, policy, func(s *oracleSide, t *testing.T) {
		for _, n := range issues {
			s.host.issue(n, fmt.Sprint("Fresh ", n), "New.\n", "pipeline:ready")
		}
		s.program(t, "stage", "KEEP="+s.root+"\n"+launcherStage)
	})
	l := &launcherLanes{t: t, s: s, store: control.Store{Home: filepath.Join(s.root, "home", ".talos")}, ids: map[int]string{}, stages: map[int]int{}}
	// Only what this test started, and only through the runs' own controls:
	// every stage is let go first, then a run still live by its own record is
	// asked to stop now, which wakes that run's watcher to end its own group.
	// The test signals nothing itself, so nothing outside it can be hit.
	t.Cleanup(func() {
		for _, n := range issues {
			os.WriteFile(filepath.Join(s.root, fmt.Sprint("go-", n)), nil, 0o600)
		}
		live := func() []string {
			var ids []string
			for _, id := range l.ids {
				if rec, err := l.store.Status(id); err == nil && rec.Live() {
					ids = append(ids, id)
				}
			}
			return ids
		}
		for _, id := range live() {
			l.store.Stop(id, control.StopOptions{Now: true})
		}
		for deadline := time.Now().Add(30 * time.Second); len(live()) > 0 && time.Now().Before(deadline); {
			time.Sleep(200 * time.Millisecond)
		}
		if ids := live(); len(ids) > 0 {
			t.Errorf("runs still live 30 s after their own stop: %v", ids)
		}
	})
	return l
}

// launch starts one detached run, and returns once its launcher has exited.
func (l *launcherLanes) launch(issue int) string {
	l.t.Helper()
	got := l.s.run(l.t, "run", "--detach", "--issue", strconv.Itoa(issue), "--lane", "auto", "--max-iterations", "1")
	m := launcherRunID.FindStringSubmatch(got.stdout)
	if got.exit != "0" || m == nil {
		l.t.Fatalf("detach #%d: exit %s\n%s%s", issue, got.exit, got.stdout, got.stderr)
	}
	l.ids[issue] = m[1]
	return m[1]
}

func (l *launcherLanes) record(issue int) control.Record {
	l.t.Helper()
	rec, err := l.store.Status(l.ids[issue])
	if err != nil {
		l.t.Fatalf("#%d: run record: %v", issue, err)
	}
	return rec
}

func (l *launcherLanes) logs(issue int) string {
	text, _ := l.store.Log(l.ids[issue])
	return text
}

// ran is what the stage of <issue> wrote, one "<role> <pid>" line a dispatch.
func (l *launcherLanes) ran(issue int) []string {
	data, _ := os.ReadFile(filepath.Join(l.s.root, fmt.Sprint("ran-", issue)))
	text := string(data)
	if !strings.HasSuffix(text, "\n") {
		return nil // nothing yet, or a line still being written
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// started waits for the validator of <issue> to be at work and returns its PID.
func (l *launcherLanes) started(issue int) int {
	l.t.Helper()
	for deadline := time.Now().Add(launcherWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if lines := l.ran(issue); len(lines) > 0 {
			role, raw, _ := strings.Cut(lines[0], " ")
			pid, err := strconv.Atoi(raw)
			if role != "validator" || err != nil || pid < 2 {
				l.t.Fatalf("#%d: the first dispatch was %q", issue, lines[0])
			}
			l.stages[issue] = pid
			return pid
		}
		if rec := l.record(issue); !rec.Live() {
			l.t.Fatalf("#%d ended before its stage: %s %s\n%s", issue, rec.Status, rec.Result, l.logs(issue))
		}
	}
	l.t.Fatalf("#%d: the stage did not start\n%s", issue, l.logs(issue))
	return 0
}

// ended waits for the run of <issue> to have left and its record to say how.
func (l *launcherLanes) ended(issue int) control.Record {
	l.t.Helper()
	for deadline := time.Now().Add(launcherWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		rec := l.record(issue)
		switch rec.Status {
		case control.StatusRunning, control.StatusStopRequested:
			continue
		}
		return rec
	}
	l.t.Fatalf("#%d did not end\n%s", issue, l.logs(issue))
	return control.Record{}
}

func (l *launcherLanes) release(issue int) {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join(l.s.root, fmt.Sprint("go-", issue)), nil, 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func launcherAlive(pid int) bool { return pid > 1 && syscall.Kill(pid, 0) == nil }

// running asserts that the lane of <issue> is untouched: its record is live and
// says Running, its driver and its stage are alive, and its stage ran once.
func (l *launcherLanes) running(issue int, why string) {
	l.t.Helper()
	rec := l.record(issue)
	if !rec.Live() || rec.Status != control.StatusRunning || !rec.Detached || !launcherAlive(rec.PID) || !launcherAlive(l.stages[issue]) {
		l.t.Fatalf("%s: #%d is not running as it was: %s %q driver alive %t stage alive %t\n%s", why, issue, rec.Status, rec.Result,
			launcherAlive(rec.PID), launcherAlive(l.stages[issue]), l.logs(issue))
	}
	if n := len(l.ran(issue)); n != 1 {
		l.t.Fatalf("%s: #%d was dispatched %d times", why, issue, n)
	}
}

// completions counts the stage_complete rows of the validator of <issue> with
// <verdict> in the checkout's event log.
func (l *launcherLanes) completions(issue int, verdict string) int {
	data, _ := os.ReadFile(l.s.state("events.jsonl"))
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if row["event"] == "stage_complete" && row["role"] == "validator" && fmt.Sprint(row["issue"]) == strconv.Itoa(issue) && row["verdict"] == verdict {
			n++
		}
	}
	return n
}

// completed asserts that <issue> finished on its own, exactly once: one
// dispatch, one passing completion, and a record that says Completed.
func (l *launcherLanes) completed(issue int) {
	l.t.Helper()
	rec := l.ended(issue)
	if rec.Status != control.StatusCompleted || !strings.HasPrefix(rec.Result, "ok:") {
		l.t.Errorf("#%d ended as %s %q, want Completed ok:\n%s", issue, rec.Status, rec.Result, l.logs(issue))
	}
	if lines := l.ran(issue); len(lines) != 1 {
		l.t.Errorf("#%d: %d dispatches, want 1: %q", issue, len(lines), lines)
	}
	if n := l.completions(issue, "PASS"); n != 1 {
		l.t.Errorf("#%d: %d passing completions in the event log, want 1", issue, n)
	}
	if launcherAlive(l.stages[issue]) {
		l.t.Errorf("#%d: the stage is still alive after its run ended", issue)
	}
}

// stopped asserts that a stop now ended <issue> alone: aborted, its stage gone,
// never dispatched again and never completed.
func (l *launcherLanes) stopped(issue int) {
	l.t.Helper()
	rec := l.ended(issue)
	if rec.Status != control.StatusStopped || rec.Result != "aborted" {
		l.t.Errorf("#%d ended as %s %q, want Stopped aborted\n%s", issue, rec.Status, rec.Result, l.logs(issue))
	}
	for deadline := time.Now().Add(20 * time.Second); launcherAlive(l.stages[issue]) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	if launcherAlive(l.stages[issue]) {
		l.t.Errorf("#%d: the stage outlived its stop", issue)
	}
	if lines := l.ran(issue); len(lines) != 1 {
		l.t.Errorf("#%d: %d dispatches after the stop, want 1: %q", issue, len(lines), lines)
	}
	if n := l.completions(issue, "PASS"); n != 0 {
		l.t.Errorf("#%d: a stopped stage was recorded as passing %d times", issue, n)
	}
}

// admitted launches <issue>, waits for its stage, and checks that the stage
// outlives the launcher: the launcher has exited by now, and the driver leads a
// session of its own that is not the test's.
func (l *launcherLanes) admitted(issue int) {
	l.t.Helper()
	l.launch(issue)
	l.started(issue)
	rec := l.record(issue)
	if group, err := syscall.Getpgid(rec.PID); err != nil || group != rec.PID || rec.PID == os.Getpid() {
		l.t.Fatalf("#%d: the driver %d does not lead a group of its own: %d %v", issue, rec.PID, group, err)
	}
	if own, _ := syscall.Getpgid(0); own == rec.PID {
		l.t.Fatalf("#%d: the driver shares the test's group", issue)
	}
	time.Sleep(500 * time.Millisecond) // the stage keeps waiting with no launcher behind it
	l.running(issue, "after its launcher exited")
}

// TestDetachedLanesOutliveTheirLaunchers1724: three detached runs, each started
// by a launcher process that exits at admission. Each stage keeps working after
// its launcher has gone. `run --stop <id> --now` ends one lane alone (#1725);
// the other two are let go one at a time and each completes exactly once while
// the one still running is unaffected.
func TestDetachedLanesOutliveTheirLaunchers1724(t *testing.T) {
	t.Parallel()
	l := newLauncherLanes(t, 8, 9, 10)
	for _, n := range []int{8, 9, 10} {
		l.admitted(n)
	}
	for _, n := range []int{8, 9, 10} {
		l.running(n, "with three lanes")
	}

	if got := l.s.run(t, "run", "--stop", l.ids[10], "--now"); got.exit != "0" || strings.TrimSpace(got.stdout) != control.StatusStopRequested {
		t.Fatalf("stop #10: exit %s\n%s%s", got.exit, got.stdout, got.stderr)
	}
	l.stopped(10)
	l.running(8, "after #10 was stopped")
	l.running(9, "after #10 was stopped")

	l.release(8)
	l.completed(8)
	l.running(9, "after #8 completed")

	l.release(9)
	l.completed(9)
	if rec := l.record(10); rec.Status != control.StatusStopped || rec.Result != "aborted" {
		t.Errorf("#10's result changed: %s %q", rec.Status, rec.Result)
	}
}

// TestDashboardStopsOneDetachedLane1725: the real local dashboard, on loopback,
// with its own bootstrap key, session cookie and CSRF token, stops one of two
// detached runs the way the Fleet page's Stop now does. A request without the
// token or without the session is refused and stops nothing. The other lane
// keeps working and completes exactly once.
func TestDashboardStopsOneDetachedLane1725(t *testing.T) {
	l := newLauncherLanes(t, 8, 9)
	// The server runs in this process: it gets the fixture's home and no network.
	for _, pair := range l.s.env {
		key, value, _ := strings.Cut(pair, "=")
		switch key {
		case "HOME", "TALOS_HOME", "TALOS_FLEET_DIR", "XDG_RUNTIME_DIR":
			t.Setenv(key, value)
		}
	}
	previous := http.DefaultTransport
	http.DefaultTransport = oracleOffline{}
	t.Cleanup(func() { http.DefaultTransport = previous })

	l.admitted(8)
	l.admitted(9)

	ctx, stop := context.WithCancel(context.Background())
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := dashboard.Serve(ctx, "127.0.0.1:0", l.s.state("events.jsonl"), writer,
			dashboard.Options{Dir: l.s.dir, Env: l.s.env, AllowWrites: true, Managed: true})
		writer.CloseWithError(err)
		done <- err
	}()
	t.Cleanup(func() {
		stop()
		reader.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the dashboard did not stop")
		}
	})
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		t.Fatalf("no bootstrap line: %q %v", line, err)
	}
	_, link, _ := strings.Cut(strings.TrimSpace(line), "=")
	u, err := url.Parse(link)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.HasPrefix(u.RawQuery, "t=") {
		t.Fatalf("bootstrap link %q: %v", link, err)
	}
	origin := "http://" + u.Host
	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
		t.Cleanup(client.CloseIdleConnections)
		return client
	}
	send := func(client *http.Client, method, path, body string, header http.Header) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for key, values := range header {
			r.Header[http.CanonicalHeaderKey(key)] = values
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(text)
	}

	operator := newClient()
	if code, _ := send(operator, "GET", u.Path+"?"+u.RawQuery, "", nil); code != 200 {
		t.Fatalf("local bootstrap: HTTP %d", code)
	}
	code, page := send(operator, "GET", "/", "", nil)
	csrf := regexp.MustCompile(` data-csrf="([^"]+)"`).FindStringSubmatch(page)
	if code != 200 || csrf == nil {
		t.Fatalf("no CSRF token on the operator's page: HTTP %d", code)
	}
	press := func(client *http.Client, issue int, token string) int {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"id": l.ids[issue], "seen": l.record(issue).Seen(), "mode": "now"})
		code, _ := send(client, "POST", "/stop-lane", string(body), http.Header{"Origin": {origin}, "Content-Type": {"application/json"}, "X-CSRF-Token": {token}})
		return code
	}

	if code := press(operator, 9, "not-the-token"); code != 403 {
		t.Errorf("a stop with the wrong token: HTTP %d, want 403", code)
	}
	if code := press(newClient(), 9, csrf[1]); code != 403 {
		t.Errorf("a stop without the session: HTTP %d, want 403", code)
	}
	l.running(9, "after refused stops")

	if code := press(operator, 9, csrf[1]); code != 202 {
		t.Fatalf("Stop now on #9: HTTP %d, want 202\n%s", code, l.logs(9))
	}
	l.stopped(9)
	l.running(8, "after #9 was stopped from the dashboard")
	if code := press(operator, 9, csrf[1]); code != 409 {
		t.Errorf("a late Stop now on the ended run: HTTP %d, want 409", code)
	}

	l.release(8)
	l.completed(8)
	if rec := l.record(9); rec.Status != control.StatusStopped || rec.Result != "aborted" {
		t.Errorf("#9's result changed: %s %q", rec.Status, rec.Result)
	}
}
