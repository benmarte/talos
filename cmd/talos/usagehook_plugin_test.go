package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos"
)

// pluginUsageHook is the SubagentStop hook of the repository's hooks.json:
// what Claude Code runs for a plugin loaded straight from a checkout.
func pluginUsageHook(t *testing.T) (command string, timeout int) {
	t.Helper()
	data, err := fs.ReadFile(talos.Distribution(), "hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type    string
				Command string
				Timeout int
			}
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	stop := manifest.Hooks["SubagentStop"]
	if len(manifest.Hooks) != 1 || len(stop) != 1 || len(stop[0].Hooks) != 1 || stop[0].Hooks[0].Type != "command" {
		t.Fatalf("hooks.json registers more or less than one SubagentStop command: %s", data)
	}
	return stop[0].Hooks[0].Command, stop[0].Hooks[0].Timeout
}

type pluginHookRun struct {
	code           int
	stdout, stderr string
	took           time.Duration
}

// runPluginHook runs command as Claude Code does, through a shell, in a
// private home, with only the variables given here and in extra.
func runPluginHook(t *testing.T, command, home string, stdin *os.File, extra ...string) pluginHookRun {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
	cmd.Dir = home
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local/state"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"CLAUDE_PLUGIN_ROOT=" + filepath.Join(home, "plugin")}, extra...)
	if stdin != nil {
		cmd.Stdin = stdin
	} else {
		cmd.Stdin = strings.NewReader(`{"agent_type":"talos:qa"}`)
	}
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	start := time.Now()
	err := cmd.Run()
	run := pluginHookRun{stdout: out.String(), stderr: diag.String(), took: time.Since(start)}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.code = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return run
}

// TestPluginUsageHookRunsTheInstalledProgram: loaded from the repository, the
// hook needs no script. It runs ${TALOS_HOME:-$HOME/.talos}/bin/talos
// usage-hook with the payload on stdin, within the 5 s Claude Code allows,
// and never fails the session: exit 0 and nothing on stdout, whatever the
// program does. TALOS_USAGE_HOOK=0 turns it off, and with no executable
// program it does nothing, quietly.
func TestPluginUsageHookRunsTheInstalledProgram(t *testing.T) {
	command, timeout := pluginUsageHook(t)
	if timeout != 5 || strings.Contains(command, "scripts/") || strings.Contains(command, "CLAUDE_PLUGIN_ROOT") {
		t.Fatalf("hook %q with timeout %d still needs a script, or lost the 5 s timeout", command, timeout)
	}
	fake := func(t *testing.T, program, record string) {
		t.Helper()
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellWord(record) + "\ncat >> " + shellWord(record) + "\necho noise\necho warning >&2\nexit 3\n"
		if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		inHome bool // the program is in $HOME/.talos, and TALOS_HOME is unset
		off    string
		mode   os.FileMode
		ran    bool
	}{
		{name: "TALOS_HOME", mode: 0o700, ran: true},
		{name: "default home", inHome: true, mode: 0o700, ran: true},
		{name: "turned off", off: "0", mode: 0o700},
		{name: "on", off: "1", mode: 0o700, ran: true},
		{name: "not executable", mode: 0o600},
		{name: "missing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			talosHome := filepath.Join(home, "talos home")
			var extra []string
			if tt.inHome {
				talosHome = filepath.Join(home, ".talos")
			} else {
				extra = append(extra, "TALOS_HOME="+talosHome)
			}
			if tt.off != "" {
				extra = append(extra, "TALOS_USAGE_HOOK="+tt.off)
			}
			record := filepath.Join(home, "record")
			if tt.mode != 0 {
				program := filepath.Join(talosHome, "bin", "talos")
				fake(t, program, record)
				if err := os.Chmod(program, tt.mode); err != nil {
					t.Fatal(err)
				}
			}
			run := runPluginHook(t, command, home, nil, extra...)
			if run.code != 0 || run.stdout != "" {
				t.Fatalf("hook failed the session: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
			}
			got, err := os.ReadFile(record)
			switch {
			case tt.ran && (err != nil || string(got) != "usage-hook\n"+`{"agent_type":"talos:qa"}`):
				t.Fatalf("program not run with the payload: %q, %v", got, err)
			case !tt.ran && !os.IsNotExist(err):
				t.Fatalf("program ran: %q, %v", got, err)
			case !tt.ran && run.stderr != "":
				t.Fatalf("not quiet: %q", run.stderr)
			}
		})
	}
}

// TestPluginUsageHookGivesUpInTime runs the real program through the hook with
// a payload pipe that never closes: it gives up after 1.5 s, well inside the
// 5 s timeout, with its one stderr line, and the session goes on.
func TestPluginUsageHookGivesUpInTime(t *testing.T) {
	command, _ := pluginUsageHook(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	talosHome := filepath.Join(home, ".talos")
	if err := os.MkdirAll(filepath.Join(talosHome, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	// TestMain runs main for a test binary started with oracleSocket set.
	if err := os.Symlink(self, filepath.Join(talosHome, "bin", "talos")); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	run := runPluginHook(t, command, home, r, "TALOS_HOME="+talosHome, oracleSocket+"="+filepath.Join(home, "no-socket"))
	if run.code != 0 || run.stdout != "" || run.stderr != "talos-usage-hook: gave up after 1.5 s\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
	}
	if run.took < 1400*time.Millisecond || run.took > 4*time.Second {
		t.Fatalf("gave up after %s, want about 1.5 s", run.took)
	}
}

func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
