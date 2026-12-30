package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/install"
	"github.com/benmarte/talos/internal/release029"
)

// A home without a user file is complete: neither installer writes one. The
// status line starts the dashboard there and links it, unless the user stopped
// it or a project says not to.
func TestStatusLineWithoutAUserFile(t *testing.T) {
	oldBusy, oldStart := statusPortBusy, startStatusUI
	t.Cleanup(func() { statusPortBusy, startStatusUI = oldBusy, oldStart })
	asked, started := 0, ""
	statusPortBusy = func(port int) bool { asked = port; return false }
	startStatusUI = func(_, home string) bool { started = home; return true }
	for _, implied := range []bool{false, true} {
		dir := configDir(t)
		t.Setenv("TALOS_STATUSLINE_LINKS", "")
		home := os.Getenv("TALOS_HOME")
		t.Setenv("TALOS_HOME", home+"/")
		if implied {
			t.Setenv("TALOS_HOME", "")
			home = filepath.Join(dir, ".talos")
		}
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := exec.CommandContext(t.Context(), "git", "init", "--template=", "-q", dir).Run(); err != nil {
			t.Fatal(err)
		}
		draw := func() string {
			t.Helper()
			asked, started = 0, ""
			in, _ := json.Marshal(map[string]string{"cwd": dir})
			var out bytes.Buffer
			runStatus(t.Context(), bytes.NewReader(in), &out)
			return strings.TrimSpace(out.String())
		}
		project := func(text string) { promptFile(t, dir, "talos.pipeline.json", text) }

		if line := draw(); line != "" || started != "" {
			t.Errorf("a repository without a project file: %q, started %q", line, started)
		}
		project(`{"dashboard":{"autostart":false}}`)
		if line := draw(); line != "talos idle · dashboard: talos ui" || started != "" {
			t.Errorf("autostart off: %q, started %q", line, started)
		}
		project(`{}`)
		if line := draw(); line != "talos idle · dashboard: starting" || started != home || asked != 7410 {
			t.Errorf("default: %q, started %q, asked %d", line, started, asked)
		}
		promptFile(t, home, "ui.stopped", "")
		if line := draw(); line != "talos idle · dashboard: stopped (talos ui)" || started != "" {
			t.Errorf("stopped by the user: %q, started %q", line, started)
		}
		if err := os.Remove(filepath.Join(home, "ui.stopped")); err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{"TALOS_ROLE", "TALOS_RUN_PID"} {
			t.Setenv(marker, "1")
			if line := draw(); line != "talos idle" || started != "" {
				t.Errorf("inside a stage (%s): %q, started %q", marker, line, started)
			}
			t.Setenv(marker, "")
		}
		// A user file that cannot be read may hold autostart: false.
		promptFile(t, home, "talos.pipeline.json", `{"dashboard":`)
		if line := draw(); started != "" || strings.Contains(line, "starting") {
			t.Errorf("broken user file: %q, started %q", line, started)
		}
		if err := os.Remove(filepath.Join(home, "talos.pipeline.json")); err != nil {
			t.Fatal(err)
		}
	}
}

// The same home while its dashboard runs, on a port that the system chose.
func TestStatusLineLinksARunningDashboardWithoutAUserFile(t *testing.T) {
	dir := configDir(t)
	t.Setenv("TALOS_STATUSLINE_LINKS", "")
	home := os.Getenv("TALOS_HOME")
	oldStart := startStatusUI
	t.Cleanup(func() { startStatusUI = oldStart })
	startStatusUI = func(string, string) bool { t.Error("started a second dashboard"); return false }
	if err := exec.CommandContext(t.Context(), "git", "init", "--template=", "-q", dir).Run(); err != nil {
		t.Fatal(err)
	}
	promptFile(t, dir, "talos.pipeline.json", `{}`)
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan int, 1)
	go func() { served <- runUI(ctx, []string{"ui", "--port", "0", "--no-open"}, io.Discard, io.Discard) }()
	defer func() {
		stop()
		if code := <-served; code != 0 {
			t.Errorf("the dashboard ended with %d", code)
		}
	}()
	for wait := time.Now(); time.Since(wait) < 20*time.Second; time.Sleep(20 * time.Millisecond) {
		if origin, _, _ := dashboard.StatusAddress(home); origin != "" {
			break
		}
	}
	in, _ := json.Marshal(map[string]string{"cwd": dir})
	var out bytes.Buffer
	runStatus(t.Context(), bytes.NewReader(in), &out)
	origin, token, stopped := dashboard.StatusAddress(home)
	if origin == "" || stopped || !strings.Contains(out.String(), "\x1b]8;;"+origin+"/") || !strings.Contains(out.String(), "?t="+token) || !strings.Contains(out.String(), "dashboard ↗") {
		t.Errorf("%q does not link %q", &out, origin)
	}
}

// Beside the shell scripts, home/agents is theirs. Native reads its own copy,
// and still the user's own roles.
func TestAgentsProfileBesideTheShellScripts(t *testing.T) {
	offlineProject(t, `{}`)
	home := os.Getenv("TALOS_HOME")
	theirs := promptFile(t, home, "agents/reviewer.md", "bash scripts/pipeline-vcs.sh")
	security := promptFile(t, home, "agents/security.md", "bash scripts/pipeline-vcs.sh")
	own := promptFile(t, home, "agents/mine.md", "own role")
	native := promptFile(t, home, "share/plugin/agents/reviewer.md", "native")
	nativeSecurity := promptFile(t, home, "share/plugin/agents/security.md", "native")
	resolve := func(role, want string) {
		t.Helper()
		if got := invoke(t, 0, "agents", "--resolve-profile", role); got != want+"\n" {
			t.Errorf("%s: %q, want %q", role, got, want)
		}
	}
	resolve("reviewer", theirs)
	resolve("threat", security)
	promptFile(t, home, "scripts/pipeline-agent.sh", "exit 0\n")
	resolve("reviewer", native)
	resolve("threat", nativeSecurity)
	resolve("mine", own)
	if err := os.RemoveAll(filepath.Join(home, "share")); err != nil {
		t.Fatal(err)
	}
	resolve("reviewer", theirs)
}

// The scripts of v0.29.0 that stay in the home after a native install give an
// agent the same words and the same permissions as before it: nothing asks for
// a program that their rules do not allow. The native install over v0.29.0 is
// the upgrade, which keeps the scripts whole only while something still calls
// them, here an alias in the user's .bashrc.
func TestShellScriptsAfterANativeInstall(t *testing.T) {
	root := t.TempDir()
	home, project, bin := filepath.Join(root, "home"), filepath.Join(root, "project"), filepath.Join(root, "bin")
	for _, dir := range []string{home, project, bin, filepath.Join(root, "tmp")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	talosHome := filepath.Join(home, ".talos")
	for _, name := range []string{"scripts", "agents", "templates"} {
		// The scripts and role files as the release installed them (the
		// repository no longer has the scripts); the templates as this
		// checkout ships them, since every install publishes its own.
		src := filepath.Join(release029.Tree(t), name)
		if name == "templates" {
			src = filepath.Join("../..", name)
		}
		if err := os.CopyFS(filepath.Join(talosHome, name), os.DirFS(src)); err != nil {
			t.Fatal(err)
		}
	}
	started := filepath.Join(root, "started")
	for _, name := range []string{"claude", "gh", "curl", "systemctl", "launchctl", "open"} {
		text := "#!/bin/sh\necho " + name + " >> '" + started + "'\nexit 97\n"
		if name == "claude" {
			text = "#!/bin/sh\n{ for a; do printf '%s\\n' \"$a\"; done; cat; } > '" + filepath.Join(root, "claude.txt") + "'\n"
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("alias tp='bash ~/.talos/scripts/talos.sh'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + filepath.Join(root, "tmp"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file"}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir, cmd.Env = project, env
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %q: %v\n%s", name, args, err, raw)
		}
	}
	run("git", "init", "-q", "--template=", "-b", "main")
	promptFile(t, project, "talos.pipeline.json", `{"vcs":{"provider":"github","repo":"acme/widget"},"agents":{"runner":"claude"}}`)
	roles := []string{"validator", "pm", "developer", "reviewer", "security", "qa", "docs"}
	stages := func() map[string]string {
		got := map[string]string{}
		for _, role := range roles {
			run("/bin/bash", filepath.Join(talosHome, "scripts/pipeline-agent.sh"), role, "Do your part.")
			raw, err := os.ReadFile(filepath.Join(root, "claude.txt"))
			if err != nil {
				t.Fatal(err)
			}
			got[role] = string(raw)
		}
		return got
	}
	tree := func(name string) map[string]string {
		files := map[string]string{}
		if err := fs.WalkDir(os.DirFS(filepath.Join(talosHome, name)), ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.Contains(path, "__pycache__") {
				return err
			}
			raw, err := os.ReadFile(filepath.Join(talosHome, name, path))
			files[path] = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := stages()
	files := []map[string]string{tree("scripts"), tree("agents"), tree("templates")}

	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	for _, key := range []string{"TALOS_HOME", "CLAUDE_CONFIG_DIR", "TALOS_AGENTS_HOME"} {
		t.Setenv(key, "")
	}
	native := func() string {
		t.Helper()
		var out, diag bytes.Buffer
		refresh := func(context.Context, string) error { return nil }
		if code := install.Run(t.Context(), []string{"--global", "--harness", "codex", "--no-oracles", "--no-agent-skills"}, &out, &diag, refresh); code != 0 {
			t.Fatalf("exit %d: %s%s", code, &out, &diag)
		}
		return out.String()
	}
	check := func(when string) {
		t.Helper()
		after := stages()
		for _, role := range roles {
			if after[role] != before[role] {
				t.Errorf("%s: the %s stage of the shell scripts changed", when, role)
			}
			if !strings.Contains(before[role], "pipeline-vcs.sh") || strings.Contains(after[role], "bin/talos") {
				t.Errorf("%s: the %s stage names the wrong program", when, role)
			}
		}
		for i, name := range []string{"scripts", "agents", "templates"} {
			now := tree(name)
			for path, text := range files[i] {
				if now[path] != text {
					t.Errorf("%s: %s/%s changed", when, name, path)
				}
			}
			if len(now) != len(files[i]) {
				t.Errorf("%s: %d files in %s, not %d", when, len(now), name, len(files[i]))
			}
		}
	}
	if said := native(); !strings.Contains(said, "the shell scripts in "+filepath.Join(talosHome, "scripts")+" are still there") {
		t.Errorf("the installer does not mention the shell scripts:\n%s", said)
	}
	check("over v0.29.0")
	// What a native build before this one left: its own text in home/agents.
	names, err := fs.Glob(talos.Assets(), "agents/*.md")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	// The reinstall puts v0.29.0's own role text back where an earlier build
	// left its native text, so the baseline stays the one taken before any
	// native install: the same words, the same permissions, the same files.
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(talosHome, "share/plugin", name))
		if err != nil {
			t.Fatal(err)
		}
		if name != "agents/scorer.md" && (!strings.Contains(string(raw), "bin/talos") || strings.Contains(string(raw), "pipeline-vcs.sh")) {
			t.Fatalf("the native %s does not name the program", name)
		}
		promptFile(t, talosHome, name, string(raw))
	}
	native()
	check("over an earlier native build")
	if raw, err := os.ReadFile(started); err == nil {
		t.Errorf("started: %s", raw)
	}
}
