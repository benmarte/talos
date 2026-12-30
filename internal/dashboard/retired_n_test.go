package dashboard

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// retiredHome points every home variable at a private directory, so nothing
// here can read or write the user's own.
func retiredHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(key, home)
	}
	return home
}

// #1585 AC1: the dashboard stays up. Only a positive whole number of seconds
// in TALOS_SETTINGS_IDLE_S gives it an idle exit, and that exit says idle.
func TestRetiredN_NoIdleExitUnlessAsked(t *testing.T) {
	retiredHome(t)
	for _, seconds := range []string{"", "0", "-1", "abc", "01", "1.5"} {
		ctx, cancel := context.WithCancelCause(t.Context())
		d := &dashboard{cancel: cancel}
		handler, stop := d.withIdle(seconds)
		if stop != nil || handler != http.Handler(d) {
			t.Errorf("TALOS_SETTINGS_IDLE_S=%q set an idle timer", seconds)
		}
		if stop != nil {
			stop()
		}
		if ctx.Err() != nil {
			t.Errorf("TALOS_SETTINGS_IDLE_S=%q stopped the server", seconds)
		}
		cancel(nil)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	d := &dashboard{cancel: cancel}
	_, stop := d.withIdle("1")
	if stop == nil {
		t.Fatal("TALOS_SETTINGS_IDLE_S=1 set no idle timer")
	}
	defer stop()
	select {
	case <-ctx.Done():
		if context.Cause(ctx) != errIdle {
			t.Errorf("the idle exit gave cause %v, not idle", context.Cause(ctx))
		}
	case <-time.After(5 * time.Second):
		t.Error("TALOS_SETTINGS_IDLE_S=1 never ended a quiet server")
	}
}

// #1264 and the keep-alive file: with a one-second idle window, requests that
// keep coming hold the server up, a refused request leaves nothing in flight,
// and a request still open past the window is never cut off. Once nothing is
// in flight for the window, the server closes as idle with exit 0.
func TestRetiredN_IdleWaitsForRequestsInFlight(t *testing.T) {
	home := retiredHome(t)
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"event":"qa","issue":7,"verdict":"PASS","tokens":0}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opt := Options{Dir: t.TempDir(), Env: []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TALOS_SETTINGS_IDLE_S=1"}}
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := Serve(t.Context(), "127.0.0.1:0", logPath, writer, opt)
		writer.CloseWithError(err)
		done <- err
	}()
	buffered := bufio.NewReader(reader)
	line, err := buffered.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	rest := make(chan string, 1)
	go func() { data, _ := io.ReadAll(buffered); rest <- string(data) }()
	boot := strings.TrimSpace(strings.TrimPrefix(line, "ui="))
	origin := strings.TrimSuffix(boot[:strings.Index(boot, "/?t=")], "/")
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	res, err := client.Get(boot)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(res.Cookies()) != 1 {
		t.Fatalf("the bootstrap gave %d cookies", len(res.Cookies()))
	}
	cookie := res.Cookies()[0]
	running := func() bool {
		select {
		case err := <-done:
			done <- err
			return false
		default:
			return true
		}
	}

	// Keep-alives every 400 ms for two seconds, twice the window.
	for i := range 5 {
		alive, err := http.NewRequest(http.MethodGet, origin+"/alive", nil)
		if err != nil {
			t.Fatal(err)
		}
		alive.AddCookie(cookie)
		res, err := client.Do(alive)
		if err != nil || res.StatusCode != http.StatusNoContent {
			t.Fatalf("keep-alive %d: %v %v", i, err, res)
		}
		res.Body.Close()
		time.Sleep(400 * time.Millisecond)
	}
	// A request turned away early.
	if res, err := client.Get(origin + "/"); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("GET / without a cookie: %v %v", err, res)
	} else {
		res.Body.Close()
	}
	// A request that stays open for well over the window.
	r, err := http.NewRequest(http.MethodGet, origin+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(cookie)
	r.Header.Set("Origin", origin)
	stream, err := (&http.Client{}).Do(r)
	if err != nil || stream.StatusCode != http.StatusOK {
		t.Fatalf("the stream: %v %v", err, stream)
	}
	time.Sleep(2500 * time.Millisecond)
	if !running() {
		t.Fatal("the server closed as idle while a request was in flight")
	}
	stream.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("the idle close is an error:", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not close as idle once nothing was in flight")
	}
	if out := <-rest; !strings.Contains(out, "settings: closed reason=idle") {
		t.Errorf("the idle close said %q", out)
	}
}

// #1585 AC3: while ui.stopped exists, the service start says the user stopped
// the dashboard, opens no port and leaves the marker in place.
func TestRetiredN_ServiceStartRespectsTheStopMarker(t *testing.T) {
	home := retiredHome(t)
	var out strings.Builder
	if err := StopUI(t.Context(), home, &out); err != nil || out.String() != "ui: not running\n" {
		t.Fatalf("offline stop: %v %q", err, out.String())
	}
	out.Reset()
	opt := Options{Dir: t.TempDir(), Managed: true, Service: true, Env: []string{"HOME=" + home, "TALOS_HOME=" + home}}
	if err := Serve(t.Context(), "127.0.0.1:0", "", &out, opt); err != nil {
		t.Fatal("the service start failed:", err)
	}
	if out.String() != "ui: stopped by the user; run talos ui to start it\n" {
		t.Errorf("the service start said %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "ui.stopped")); err != nil {
		t.Error("the service start removed ui.stopped:", err)
	}
	if origin, _, stopped := StatusAddress(home); !stopped || origin != "" {
		t.Errorf("the service start published %q (stopped=%v)", origin, stopped)
	}
}

// #1287 AC6: when the port a dashboard saved is held by another program, the
// next start binds a different port, prints it and saves it privately.
func TestRetiredN_SavedPortHeldGivesANewPort(t *testing.T) {
	home := retiredHome(t)
	env := []string{"HOME=" + home, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}
	opt := Options{Dir: t.TempDir(), Env: env, Managed: true}
	start := func() (string, func()) {
		t.Helper()
		ctx, stop := context.WithCancel(t.Context())
		reader, writer := io.Pipe()
		done := make(chan error, 1)
		go func() { err := Serve(ctx, "127.0.0.1:0", "", writer, opt); writer.CloseWithError(err); done <- err }()
		line, err := bufio.NewReader(reader).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(line), func() { stop(); <-done; reader.Close() }
	}
	port := func(line string) int {
		t.Helper()
		rest, ok := strings.CutPrefix(line, "ui=http://127.0.0.1:")
		n, err := strconv.Atoi(strings.SplitN(rest, "/", 2)[0])
		if !ok || err != nil {
			t.Fatalf("no port in %q", line)
		}
		return n
	}
	first, stop := start()
	saved := port(first)
	stop()
	squat, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: saved})
	if err != nil {
		t.Fatal(err)
	}
	defer squat.Close()
	second, stop := start()
	defer stop()
	moved := port(second)
	if moved == saved {
		t.Fatalf("the start printed the held port %d", saved)
	}
	if origin, _, _ := StatusAddress(home); origin != fmt.Sprintf("http://127.0.0.1:%d", moved) {
		t.Errorf("the status line says %q, not port %d", origin, moved)
	}
	info, err := os.Lstat(filepath.Join(home, uiBind))
	if err != nil || info.Mode() != 0600 {
		t.Fatalf("the saved file: %v %v", info, err)
	}
	data, err := os.ReadFile(filepath.Join(home, uiBind))
	if err != nil || !strings.Contains(string(data), fmt.Sprintf(`"port":%d`, moved)) {
		t.Errorf("the saved file does not hold port %d: %s", moved, data)
	}
}
