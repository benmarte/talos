package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hold makes the kernel hold every plain open of a file, as a network drive that
// is gone does: with a write lease, which it waits for up to lease-break-time.
func hold(t *testing.T, path string) (release func()) {
	t.Helper()
	const setLease = 1024
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	fd := f.Fd()
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, setLease, syscall.F_WRLCK); errno != 0 {
		f.Close()
		t.Skip("this file system has no leases:", errno)
	}
	return func() { f.Close() }
}

func TestAHeldProjectLeavesTheRestAlone(t *testing.T) {
	raw, _ := os.ReadFile("/proc/sys/fs/lease-break-time")
	if s := strings.TrimSpace(string(raw)); len(s) < 2 {
		t.Skip("a lease holds for", s, "seconds only")
	}
	f := newOnePort(t, nil)
	f.share("acme/widget", Summary)
	admin, _ := f.signIn("ann")
	lim, _ := f.signIn("lim")
	if got := f.send("GET", "/", "", admin...); got.status != 200 {
		t.Fatalf("the Fleet: %d", got.status)
	}
	time.Sleep(1600 * time.Millisecond) // the public projection is kept for a moment
	shortPatience(t, 700*time.Millisecond)
	f.event(f.root, `"event":"merged","issue":7,"pr":70`, 0)
	release := hold(t, filepath.Join(f.root, "talos.pipeline.json"))
	defer func() { release() }()
	ask := func(who string, headers []string, path string) answer {
		start := time.Now()
		got := f.send("GET", path, "", headers...)
		if since := time.Since(start); since > 4*time.Second {
			t.Errorf("%s, %s took %v", who, path, since)
		}
		return got
	}
	for _, one := range []struct {
		who     string
		headers []string
		path    string
	}{{"visitor", nil, "/"}, {"visitor", nil, "/p/acme/widget"}, {"admin", admin, "/"}, {"admin", admin, "/map/acme-widget.html"}, {"limited viewer", lim, "/"}} {
		if got := ask(one.who, one.headers, one.path); got.status != 503 || !strings.Contains(got.body, "takes too long") || strings.Contains(got.body, "macOS") || strings.Contains(got.body, "widget") {
			t.Errorf("%s, %s while a project is held up: %d", one.who, one.path, got.status)
		}
	}
	// What needs no project goes on: the way in, the people, and the way out.
	if got := ask("visitor", nil, "/signin"); got.status != 200 {
		t.Errorf("the sign-in page: %d", got.status)
	}
	if again, _ := f.signIn("vic"); len(again) == 0 {
		t.Error("nobody can sign in")
	}
	for _, path := range []string{"/access", "/account", "/history", "/api/maps"} {
		if got := ask("admin", admin, path); got.status != 200 {
			t.Errorf("admin, %s while a project is held up: %d", path, got.status)
		}
	}
	release()
	release = func() {}
	pageLimit = 25 * time.Second
	for _, headers := range [][]string{nil, admin, lim} {
		if got := f.send("GET", "/", "", headers...); got.status != 200 {
			t.Errorf("afterwards: %d", got.status)
		}
	}
}
