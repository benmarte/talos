package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testFleet(t *testing.T) (string, FleetLane) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fleet")
	return dir, FleetLane{
		Repo: "acme/team/project", Worktree: filepath.Join(t.TempDir(), "private <worktree>"),
		Issue: 47, PR: 112, Stage: "qa", Runner: "codex", Profile: "borrowed",
		StartedAt: time.Now().UTC().Truncate(time.Second).Add(-time.Minute),
	}
}

func writeFleetFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFleetWriterScopeAndOptIn(t *testing.T) {
	dir, lane := testFleet(t)
	for _, off := range []string{"", "relative", dir + "/../other", dir + "/.", dir + "\n"} {
		if err := NewFleetWriter("", off).PublishFleet(lane); err != nil {
			t.Fatal(err)
		}
	}
	if names, err := os.ReadDir(filepath.Dir(dir)); err != nil || len(names) != 0 {
		t.Fatal("invalid opt-in created a directory")
	}
	writer := NewFleetWriter("", dir+"/")
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, laneFilename(os.Getpid()))
	for path, mode := range map[string]os.FileMode{dir: 0700, file: 0600} {
		if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("expected private path %s, mode %o: %v", path, mode, err)
		}
	}
	other := lane
	other.Worktree += "-different"
	if err := writer.PublishFleet(other); err == nil {
		t.Fatal("overwrote a different worktree")
	}
	if err := writer.ClearFleet(other.Worktree); err != nil {
		t.Fatal(err)
	}
	if rows := (fleetSource{shared: dir}).snapshot(t.Context(), time.Now()); len(rows) != 1 || rows[0].Profile != "borrowed" {
		t.Fatalf("wrong worktree cleared current lane: %+v", rows)
	}
	lane.Runner, lane.Profile = "claude", ""
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	ts := lane.StartedAt.Format(time.RFC3339)
	if json.Unmarshal(data, &record) != nil || len(record) != 9 || record["pid"] != float64(os.Getpid()) ||
		record["slug"] != lane.Repo || record["role"] != lane.Stage || record["ts"] != ts || record["stage_start"] != ts ||
		record["worktree"] != lane.Worktree || record["runner"] != "claude" || record["profile"] != nil {
		t.Fatalf("unexpected replacement: %s", data)
	}
	if err := writer.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
		t.Fatalf("own record or temp file left behind: %v", names)
	}
}

func TestFleetUntrustedRecords(t *testing.T) {
	dir, lane := testFleet(t)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, laneFilename(os.Getpid()))
	now := lane.StartedAt
	ts := now.Format(time.RFC3339)
	good := fmt.Sprintf(`{"slug":"a/b","worktree":%q,"pid":%d,"issue":4,"role":"qa","stage_start":%q,"ts":%q}`, lane.Worktree, os.Getpid(), ts, ts)
	read := func(want int) {
		t.Helper()
		if got := (fleetSource{shared: dir}).snapshot(t.Context(), now); len(got) != want {
			t.Fatalf("want %d lanes, got %+v", want, got)
		}
	}
	for _, raw := range []string{
		strings.Replace(good, `"issue":4`, `"issue":true`, 1), strings.Replace(good, `"issue"`, `"Issue"`, 1),
		strings.Replace(good, `"issue":4`, `"issue":0`, 1), strings.Replace(good, lane.Worktree, "../other", 1),
		strings.Replace(good, "a/b", "../b", 1), strings.Replace(good, "a/b", "a/b/../c", 1),
		strings.Replace(good, ts, now.Add(-time.Second).Format(time.RFC3339), 1),
		strings.ReplaceAll(good, ts, now.Add(time.Second).Format(time.RFC3339)),
		strings.ReplaceAll(good, ts, "2026-02-31T00:00:00Z"), strings.ReplaceAll(good, ts, ts[:19]+".0Z"),
		strings.Replace(good, lane.Worktree, "/bad\xff", 1), good + " {}", strings.Repeat(" ", 16384) + good,
		good[:len(good)-1] + `,"issue":9}`, good[:len(good)-1] + `,"pr":null}`, good[:len(good)-1] + `,"pr":0}`,
		good[:len(good)-1] + `,"profile":""}`, good[:len(good)-1] + `,"runner":"unknown"}`,
		good[:len(good)-1] + `,"profile":"ghp_private"}`, good[:len(good)-1] + `,"token":"private"}`,
	} {
		writeFleetFile(t, path, raw)
		read(0)
	}
	writeFleetFile(t, path, good)
	read(1)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	read(0)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Link(path, outside); err != nil {
		t.Fatal(err)
	}
	read(0)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	read(0)
	if err := NewFleetWriter("", dir).PublishFleet(lane); err == nil {
		t.Fatal("replaced a symlink")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	read(0)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeFleetFile(t, path, good)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	read(0)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if len((fleetSource{shared: alias}).snapshot(t.Context(), now)) != 0 || NewFleetWriter("", alias).PublishFleet(lane) == nil {
		t.Fatal("followed a directory symlink")
	}
	read(1)
}

func TestFleetLiveOnlyNewestPerCheckout(t *testing.T) {
	dir, lane := testFleet(t)
	source := fleetSource{shared: dir}
	if err := NewFleetWriter("", dir).PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	publish := func(pid int, repo, worktree string, issue int, ts time.Time) {
		stamp := ts.Format(time.RFC3339)
		writeFleetFile(t, filepath.Join(dir, laneFilename(pid)), fmt.Sprintf(`{"pid":%d,"worktree":%q,"slug":%q,"role":"qa","issue":%d,"ts":%q,"stage_start":%q}`, pid, worktree, repo, issue, stamp, stamp))
	}
	now := lane.StartedAt.Add(time.Minute)
	publish(2147483647, lane.Repo, lane.Worktree, 11, now)
	publish(os.Getppid(), lane.Repo, lane.Worktree, 12, now)
	if got := source.snapshot(t.Context(), now); len(got) != 1 || got[0].Issue != 12 {
		t.Fatalf("expected newest live owner, got %+v", got)
	}
	publish(os.Getppid(), lane.Repo, lane.Worktree, 13, lane.StartedAt)
	winner := lane.Issue
	if os.Getppid() > os.Getpid() {
		winner = 13
	}
	if got := source.snapshot(t.Context(), now); len(got) != 1 || got[0].Issue != winner {
		t.Fatalf("equal timestamps did not choose higher pid: %+v", got)
	}
	publish(os.Getppid(), "a/other", lane.Worktree, 14, now)
	if got := source.snapshot(t.Context(), now); len(got) != 2 || got[0].Issue != 14 || got[1].Issue != lane.Issue {
		t.Fatalf("different slugs conflated: %+v", got)
	}
	publish(os.Getppid(), lane.Repo, lane.Worktree+"-clone", 15, now)
	if got := source.snapshot(t.Context(), now); len(got) != 2 || got[0].Issue != lane.Issue || got[1].Issue != 15 {
		t.Fatalf("different clones conflated: %+v", got)
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 3 {
		t.Fatal("reading reaped another process's record")
	}
}

func TestFleetStaleNeedsMatchingLockedDriver(t *testing.T) {
	dir, lane := testFleet(t)
	source := fleetSource{shared: dir}
	if err := NewFleetWriter("", dir).PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	check := func(age time.Duration, want int) {
		t.Helper()
		if rows := source.snapshot(t.Context(), lane.StartedAt.Add(age)); len(rows) != want {
			t.Fatalf("age %v: want %d lanes, got %+v", age, want, rows)
		}
	}
	late := 7 * time.Hour
	check(6*time.Hour, 1)
	check(late, 0)
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	source.home = home
	base := filepath.Join(home, "run-control")
	id := strings.Repeat("a", 32)
	folder := filepath.Join(base, id)
	for _, path := range []string{base, folder, filepath.Join(base, "active")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFleetFile(t, filepath.Join(base, "active", id), "")
	admit := func(start time.Time, visible bool) {
		writeFleetFile(t, filepath.Join(folder, "info"), fmt.Sprintf(`{"id":%q,"slug":%q,"pid":%d,"issue":47,"owner":"me","worktree":%q,"visible":%t,"detached":false,"started":%d}`, id, lane.Repo, os.Getpid(), lane.Worktree, visible, start.UnixNano()))
	}
	admit(lane.StartedAt, true)
	lock, err := os.OpenFile(filepath.Join(folder, "live"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	check(late, 0)
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	check(late, 1)
	lane.Worktree += "-replacement"
	admit(lane.StartedAt, true)
	check(late, 0)
	lane.Worktree = strings.TrimSuffix(lane.Worktree, "-replacement")
	admit(lane.StartedAt.Add(time.Second), true)
	check(late, 0)
	admit(lane.StartedAt, false)
	check(late, 0)
	admit(lane.StartedAt, true)
	writeFleetFile(t, filepath.Join(folder, "stage"), "qa 9")
	check(late, 0)
	writeFleetFile(t, filepath.Join(folder, "stage"), "qa 47")
	writeFleetFile(t, filepath.Join(folder, "stop"), "")
	check(late, 1)
	writeFleetFile(t, filepath.Join(folder, "result"), "stop-requested")
	check(late, 0)
}

func TestFleetProjectScopeAndSuccessor(t *testing.T) {
	shared, lane := testFleet(t)
	repo := t.TempDir()
	common := filepath.Join(repo, ".git")
	if err := os.Mkdir(common, 0700); err != nil {
		t.Fatal(err)
	}
	var feed fleetFeed
	feed.configure(repo, map[string]string{"TALOS_FLEET_DIR": shared}, lane.Repo)
	state := filepath.Join(common, "talos")
	writer := NewFleetWriter(state, shared)
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	local := fleetSource{state: state, project: lane.Repo}
	for _, s := range []fleetSource{local, feed.source} {
		got := s.snapshot(t.Context(), time.Now())
		if len(got) != 1 || got[0].Issue != lane.Issue || got[0].Profile != lane.Profile {
			t.Fatalf("missing or duplicated local lane: %+v", got)
		}
	}
	local.project = "other/project"
	if got := local.snapshot(t.Context(), time.Now()); len(got) != 0 {
		t.Fatalf("leaked into another project: %+v", got)
	}

	// Simulate a new checkout owner and a PID slot now bound to another
	// checkout. Neither a retry nor a deferred clear may replace them.
	project := filepath.Join(state, "lanes", projectFilename(lane.Worktree))
	pidSlot := filepath.Join(shared, laneFilename(os.Getpid()))
	var successor laneRecord
	ts := lane.StartedAt.Format(time.RFC3339)
	successor = laneRecord{FleetLane: lane, PID: os.Getppid(), Timestamp: ts, StageStart: ts}
	replace := func(path string) string {
		t.Helper()
		data, err := json.Marshal(successor)
		if err != nil {
			t.Fatal(err)
		}
		writeFleetFile(t, path+".next", string(data))
		if err := os.Rename(path+".next", path); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	localData := replace(project)
	successor.PID, successor.Worktree = os.Getpid(), lane.Worktree+"-next"
	sharedData := replace(pidSlot)
	lane.Profile = "retry"
	if err := writer.PublishFleet(lane); err == nil {
		t.Fatal("fallback took over a successor's lane")
	}
	if err := writer.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{project: localData, pidSlot: sharedData} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("successor changed: %v", err)
		}
	}
}

func TestFleetLegacyLocalLaneBoundToCheckout(t *testing.T) {
	_, lane := testFleet(t)
	repo := t.TempDir()
	dir := filepath.Join(repo, ".git", "talos", "lanes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, projectFilename(lane.Worktree))
	ts := lane.StartedAt.Format(time.RFC3339)
	writeFleetFile(t, path, fmt.Sprintf(`{"worktree":%q,"pid":%d,"role":"qa","issue":23,"ts":%q,"stage_start":%q}`, lane.Worktree, os.Getpid(), ts, ts))
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	var feed fleetFeed
	feed.configure(repo, nil, lane.Repo)
	if got := feed.source.snapshot(t.Context(), time.Now()); len(got) != 1 || got[0].Repo != lane.Repo || got[0].Issue != 23 {
		t.Fatalf("legacy checkout lane missing: %+v", got)
	}
	if err := os.Chmod(path, 0664); err != nil {
		t.Fatal(err)
	}
	if got := feed.source.snapshot(t.Context(), time.Now()); len(got) != 0 {
		t.Fatal("accepted legacy record writable by another user")
	}
}

func TestFleetFailedShareLeavesProjectVisible(t *testing.T) {
	dir, lane := testFleet(t)
	target := t.TempDir()
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "talos")
	writer := NewFleetWriter(state, dir)
	if err := writer.PublishFleet(lane); err == nil {
		t.Fatal("accepted linked share")
	}
	src := fleetSource{state: state, project: lane.Repo, shared: dir}
	if rows := src.snapshot(t.Context(), time.Now()); len(rows) != 1 || rows[0].PR != lane.PR {
		t.Fatalf("unsafe share suppressed the local lane: %+v", rows)
	}
	if err := writer.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	if rows := src.snapshot(t.Context(), time.Now()); len(rows) != 0 {
		t.Fatal("partially published lane survived cleanup")
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatal("wrote through linked share")
	}
}

func TestFleetDisabledStream(t *testing.T) {
	dir, lane := testFleet(t)
	if err := NewFleetWriter("", dir).PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	var feed fleetFeed
	feed.configure(t.TempDir(), map[string]string{"TALOS_HOME": dir}, "")
	ch, stop := feed.subscribe()
	defer stop()
	select {
	case frame := <-ch:
		if string(frame) != "event: fleet\ndata: []\n\n" {
			t.Fatalf("disabled mode leaked a lane: %q", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("no initial empty snapshot")
	}
}

func TestFleetStreamBoundaryAndChanges(t *testing.T) {
	dir, lane := testFleet(t)
	d := &dashboard{session: token(), bootstrap: token()}
	d.fleet.configure(t.TempDir(), map[string]string{"TALOS_FLEET_DIR": dir}, "")
	s := httptest.NewUnstartedServer(d)
	d.host = s.Listener.Addr().String()
	s.Start()
	defer s.Close()
	client := s.Client()
	client.Timeout = 4 * time.Second
	for _, tc := range []struct {
		method, suffix, origin, session string
		status                          int
	}{
		{"GET", "", "", "", 403}, {"GET", "?t=" + d.bootstrap, "", d.session, 403},
		{"GET", "", "https://other.invalid", d.session, 403}, {"POST", "", "", d.session, 405},
	} {
		r, err := http.NewRequest(tc.method, s.URL+"/api/fleet"+tc.suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		r.AddCookie(&http.Cookie{Name: cookieName, Value: tc.session})
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("got status %d, want %d", res.StatusCode, tc.status)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", s.URL+"/api/fleet", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected SSE response: %s", res.Status)
	}
	reader := bufio.NewReader(res.Body)
	read := func(want string) {
		t.Helper()
		event, err := reader.ReadString('\n')
		if err != nil || event != "event: fleet\n" {
			t.Fatalf("unexpected event: %q: %v", event, err)
		}
		line, err := reader.ReadString('\n')
		var expected, got []map[string]any
		if err != nil || !strings.HasPrefix(line, "data: ") || json.Unmarshal([]byte(want), &expected) != nil ||
			json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &got) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("expected public snapshot %s, got %s: %v", want, line, err)
		}
		if end, err := reader.ReadString('\n'); err != nil || end != "\n" {
			t.Fatalf("unexpected SSE field: %q: %v", end, err)
		}
	}
	read("[]")
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reader created missing share")
	}
	writer := NewFleetWriter("", dir)
	if err := writer.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	ts := lane.StartedAt.Format(time.RFC3339)
	read(fmt.Sprintf(`[{"repo":"acme/team/project","issue":47,"pr":112,"stage":"qa","runner":"codex","profile":"borrowed","started_at":%q,"updated_at":%q}]`, ts, ts))
	if err := writer.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	read("[]")
	cancel()
	if _, err := reader.ReadString('\n'); err == nil {
		t.Fatal("stream continued after cancellation")
	}
}
