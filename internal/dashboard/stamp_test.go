package dashboard

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/projectmap"
)

func stampWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeFleetFile(t, path, body)
}

func stampDashboard(t *testing.T, entries map[string]projectmap.Entry) *dashboard {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	stampWrite(t, filepath.Join(home, "maps", "index.json"), string(data))
	d := &dashboard{}
	d.runs.Home = home
	d.info.Writable = true
	d.projects.env = []string{"HOME=" + home, "TALOS_HOME=" + home, "TALOS_NOW=1704112500"}
	return d
}

func TestLiveStampCustomLogsAndScope(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	const slug = "example/first"
	pointer := filepath.Join(root, "local.json")
	d := stampDashboard(t, map[string]projectmap.Entry{
		slug: {Root: root, Config: pointer, File: "first.html"}, "example/other": {Root: other},
	})
	stampWrite(t, filepath.Join(root, ".git"), "gitdir: admin/worktrees/linked\n")
	stampWrite(t, filepath.Join(root, "admin/worktrees/linked/commondir"), "../..\n")
	stampWrite(t, pointer, `{"events":{"path":"custom.jsonl"}}`)
	stampWrite(t, filepath.Join(other, ".git/HEAD"), "ref: refs/heads/main")
	poll := func(slug string) string { return d.liveStamp(t.Context(), slug, false) }
	fleet, one := poll(""), poll(slug)
	if data, err := hex.DecodeString(one); err != nil || len(data) != 32 || poll(slug) != one || poll("") != fleet {
		t.Fatal("unchanged pages must have stable opaque stamps")
	}
	stampWrite(t, filepath.Join(other, ".git/talos/events.jsonl"), "{}\n")
	if poll("") == fleet || poll(slug) != one {
		t.Fatal("unrelated checkout should change only Fleet")
	}
	changed := func(path, body string) {
		t.Helper()
		before, project := poll(""), poll(slug)
		stampWrite(t, path, body)
		if poll("") == before || poll(slug) == project {
			t.Fatalf("missed %s on Fleet or the project", path)
		}
	}
	log := filepath.Join(root, "admin/custom.jsonl")
	changed(log, "{}\n")
	changed(log, "")
	changed(filepath.Join(d.runs.Home, "talos.pipeline.json"), `{"projects":{"example/first":{"events":{"path":"selected.jsonl"}}}}`)
	before := poll(slug)
	stampWrite(t, log, "inactive\n")
	if poll(slug) != before {
		t.Fatal("shadowed project file won over the user's project section")
	}
	changed(filepath.Join(root, "admin/selected.jsonl"), "{}\n")
	changed(filepath.Join(root, "admin/talos/observers/42/qa/results/check.json"), `{"findings":[]}`)
	changed(filepath.Join(root, "admin/talos/quality/latest.json"), `{"merged":1}`)
	changed(filepath.Join(root, "scorers/review/scorer.json"), `{"roles":["qa"]}`)
	changed(filepath.Join(d.runs.Home, "maps/index.json"), `{}`)
}

func TestLiveStampClocksWithoutWrites(t *testing.T) {
	root := t.TempDir()
	d := stampDashboard(t, map[string]projectmap.Entry{"example/p": {Root: root}})
	state := filepath.Join(root, ".git/talos")
	start := time.Date(2025, 1, 1, 23, 20, 0, 0, time.UTC)
	stampWrite(t, filepath.Join(state, "state.json"), fmt.Sprintf(`{"ts":"2025-01-01T17:20:00Z","run":{"active":true,"pid":%d}}`, os.Getpid()))
	stampWrite(t, filepath.Join(state, "lanes/one.json"), fmt.Sprintf(`{"ts":"2025-01-01T17:20:10Z","pid":%d,"issue":7,"worktree":"/local"}`, os.Getpid()))
	stampWrite(t, filepath.Join(root, ".talos/providers.json"), `{"claude":{"down_until":"2025-01-01T23:20:20Z"}}`)
	poll := func(offset time.Duration) string {
		d.projects.env[2] = "TALOS_NOW=" + strconv.FormatInt(start.Add(offset).Unix(), 10)
		return d.liveStamp(t.Context(), "example/p", true)
	}
	for _, edge := range []time.Duration{time.Second, 11 * time.Second, 20 * time.Second, 40 * time.Minute} {
		if poll(edge-time.Second) == poll(edge) || poll(edge) != poll(edge+time.Second) {
			t.Fatalf("missed expiry or unstable after %s", edge)
		}
	}
}

func TestLiveStampPrivateOverlays(t *testing.T) {
	const slug = "example/p"
	root := t.TempDir()
	d := stampDashboard(t, map[string]projectmap.Entry{slug: {Root: root}})
	share := filepath.Join(d.runs.Home, "shared")
	d.fleet.source = fleetSource{shared: share, home: d.runs.Home}
	poll := func(remote bool) string { return d.liveStamp(t.Context(), slug, remote) }
	remote, local := poll(true), poll(false)
	check := func(what string) {
		t.Helper()
		next := poll(false)
		if next == local || next != poll(false) || poll(true) != remote {
			t.Fatalf("%s must invalidate only the local view, once", what)
		}
		local = next
	}
	writer := NewFleetWriter("", share)
	if err := writer.PublishFleet(FleetLane{Repo: slug, Worktree: root, Issue: 3, Stage: "qa", StartedAt: d.pageTime()}); err != nil {
		t.Fatal(err)
	}
	check("participating lane")
	id := strings.Repeat("a", 32)
	base := filepath.Join(d.runs.Home, "run-control")
	dir := filepath.Join(base, id)
	run := control.Record{ID: id, Slug: slug, Worktree: root, PID: os.Getpid(), Issue: 3, Visible: true}
	stampWrite(t, filepath.Join(base, "active", id), "")
	stampWrite(t, filepath.Join(dir, "info"), run.JSON())
	lock, err := os.OpenFile(filepath.Join(dir, "live"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	// Every page draws the live runs. None draws a log.
	both := func(what string) {
		t.Helper()
		next, away := poll(false), poll(true)
		if next == local || away == remote || next != poll(false) || away != poll(true) {
			t.Fatalf("%s must invalidate each view, once", what)
		}
		local, remote = next, away
	}
	both("admission")
	for _, file := range []string{"stage", "stop", "now"} {
		stampWrite(t, filepath.Join(dir, file), "qa 3\n")
		both(file)
	}
	stampWrite(t, filepath.Join(dir, "log"), "qa 3\n")
	if poll(false) != local || poll(true) != remote {
		t.Fatal("a line in a log fetched the pages again")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	both("watcher exit without a write")
}
