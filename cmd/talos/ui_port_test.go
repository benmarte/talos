package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/dashboard"
)

// captureUI records what would be served. No test here opens a port: the
// defaults are those of a dashboard that may be running on this machine.
func captureUI(t *testing.T) func(want int, args ...string) (address, diagnostic string, opt dashboard.Options) {
	t.Helper()
	var address string
	var opt dashboard.Options
	old := serveUI
	t.Cleanup(func() { serveUI = old })
	serveUI = func(_ context.Context, addr, _ string, _ io.Writer, o dashboard.Options) error {
		address, opt = addr, o
		return nil
	}
	return func(want int, args ...string) (string, string, dashboard.Options) {
		t.Helper()
		address, opt = "", dashboard.Options{}
		var out, diag bytes.Buffer
		if code := run(t.Context(), args, &out, &diag); code != want || out.Len() != 0 || (want != 0) != (address == "") {
			t.Fatalf("%q: exit %d, want %d; served %q; stdout=%q stderr=%q", args, code, want, address, out.String(), diag.String())
		}
		return address, diag.String(), opt
	}
}

func TestUIPortPrecedence(t *testing.T) {
	dir := configDir(t)
	ui := captureUI(t)
	user := filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string, args ...string) {
		t.Helper()
		if got, _, _ := ui(0, args...); got != want {
			t.Errorf("%q: %s, want %s", args, got, want)
		}
	}
	check("127.0.0.1:7410", "ui", "--no-open")
	check("127.0.0.1:7410", "settings", "--no-open")
	check("127.0.0.1:7410", "ui", "--no-open", "--service")
	check("127.0.0.1:0", "ui", "--no-open", "--port", "0")
	check("127.0.0.1:9000", "ui", "--no-open", "--port", "9000")
	// Neither a checkout nor a projects entry has a say.
	write(filepath.Join(dir, "talos.pipeline.json"), `{"dashboard":{"port":9100,"remote":{"port":9101}}}`)
	check("127.0.0.1:7410", "ui", "--no-open")
	write(user, `{"projects":{"o/r":{"dashboard":{"port":9200}}}}`)
	check("127.0.0.1:7410", "ui", "--no-open")
	write(user, `{"dashboard":{"port":8300}}`)
	check("127.0.0.1:8300", "ui", "--no-open")
	check("127.0.0.1:8300", "settings", "--no-open")
	check("127.0.0.1:8300", "ui", "--no-open", "--service")
	check("127.0.0.1:0", "ui", "--no-open", "--port", "0")
	check("127.0.0.1:9000", "ui", "--no-open", "--port", "9000")
	write(user, `{"dashboard":{"port":80}}`)
	if _, diag, _ := ui(3, "ui", "--no-open"); !strings.Contains(diag, "dashboard.port must be an integer 1024-65535") || !strings.Contains(diag, "--port 7410") {
		t.Errorf("no way out of a bad port: %q", diag)
	}
	check("127.0.0.1:7410", "ui", "--no-open", "--port", "7410")
	write(user, `{"dashboard":`)
	if address, diag, _ := ui(0, "ui", "--no-open"); address != "127.0.0.1:7410" || !strings.Contains(diag, "using 7410") {
		t.Errorf("a broken user file: %s %q", address, diag)
	}
}

// The settings pages are where a missing profile is repaired, so say what is
// wrong and open them.
func TestUIStartsWithAMissingProfile(t *testing.T) {
	configDir(t)
	ui := captureUI(t)
	if err := os.WriteFile(filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json"), []byte(`{"agents":{"profile":"absent"},"dashboard":{"port":8300}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ui", "--no-open"}, {"settings", "--no-open"}, {"ui", "--no-open", "--port", "8300"}} {
		if address, diag, opt := ui(0, args...); address != "127.0.0.1:8300" || !opt.AllowWrites || !strings.Contains(diag, "config: profile-unknown") || !strings.Contains(diag, "Global settings") {
			t.Errorf("%q: %s, %q", args, address, diag)
		}
	}
	if _, diag, opt := ui(0, "ui", "--no-open", "--edit=false"); opt.AllowWrites || !strings.Contains(diag, "config: profile-unknown") || strings.Contains(diag, "Global settings") {
		t.Errorf("the read-only view points to an editor it does not have: %q", diag)
	}
}

func TestReadOnlyUIHasNoSettingsCommand(t *testing.T) {
	configDir(t)
	ui := captureUI(t)
	if _, diag, _ := ui(2, "settings", "--edit=false"); !strings.Contains(diag, "talos ui --edit=false") {
		t.Errorf("no hint: %q", diag)
	}
	if help := invoke(t, 0, "--help"); !strings.Contains(help, "else 7410") || !strings.Contains(help, "127.0.0.1:7411") || !strings.Contains(help, "assertion_header") {
		t.Error("the help does not name the ports")
	}
	if help := invoke(t, 0, "ui", "--help"); !strings.Contains(help, "--port 0 takes any free port") || !strings.Contains(help, "--edit=false") {
		t.Errorf("ui --help: %q", help)
	}
}

// The status line asks about the port that the service would open.
func TestStatusLineUsesTheSamePort(t *testing.T) {
	dir := configDir(t)
	t.Setenv("TALOS_STATUSLINE_LINKS", "")
	if err := exec.CommandContext(t.Context(), "git", "init", "--template=", "-q", dir).Run(); err != nil {
		t.Fatal(err)
	}
	oldBusy, oldStart := statusPortBusy, startStatusUI
	t.Cleanup(func() { statusPortBusy, startStatusUI = oldBusy, oldStart })
	asked, started, busy := 0, false, false
	statusPortBusy = func(port int) bool { asked = port; return busy }
	startStatusUI = func(string, string) bool { started = true; return true }
	user := filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json")
	draw := func(project, global string) string {
		t.Helper()
		asked, started = 0, false
		for path, text := range map[string]string{filepath.Join(dir, "talos.pipeline.json"): project, user: global} {
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		in, _ := json.Marshal(map[string]string{"cwd": dir, "transcript_path": ""})
		var out bytes.Buffer
		runStatus(t.Context(), bytes.NewReader(in), &out)
		return out.String()
	}
	if line := draw(`{"dashboard":{"port":9100}}`, `{}`); asked != 7410 || !started || !strings.Contains(line, "dashboard: starting") {
		t.Errorf("default: asked %d, %q", asked, line)
	}
	if line := draw(`{}`, `{"dashboard":{"port":8300}}`); asked != 8300 || !started {
		t.Errorf("custom: asked %d, %q", asked, line)
	}
	busy = true
	if line := draw(`{}`, `{}`); asked != 7410 || started || !strings.Contains(line, "dashboard: port 7410 busy") {
		t.Errorf("busy: asked %d, started %t, %q", asked, started, line)
	}
	if line := draw(`{}`, `{"dashboard":{"port":80}}`); asked != 0 || started || !strings.Contains(line, "correct dashboard.port") {
		t.Errorf("bad port: asked %d, started %t, %q", asked, started, line)
	}
}
