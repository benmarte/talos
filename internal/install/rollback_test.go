package install

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/release029"
)

// shell runs one of the files of the v0.29.0 release (its install.sh or a
// script), read from Git history because this tree no longer has them, with
// the fixture's own homes. Nothing that could reach a host, an agent or a
// service manager is found by name.
func shell(t *testing.T, o Options, script string, args ...string) string {
	t.Helper()
	bin := filepath.Join(o.UserHome, "stand-ins")
	for _, name := range []string{"claude", "gh", "glab", "az", "curl", "npx", "systemctl", "launchctl", "open", "xdg-open"} {
		statusPut(t, filepath.Join(bin, name), "#!/bin/sh\necho \"$0 $*\" >> '"+filepath.Join(o.UserHome, "started")+"'\nexit 97\n")
		if err := os.Chmod(filepath.Join(bin, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(o.UserHome, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(release029.Tree(t), script)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{path}, args...)...)
	cmd.Dir = o.UserHome
	cmd.Env = []string{"HOME=" + o.UserHome, "TALOS_HOME=" + o.Home, "CLAUDE_CONFIG_DIR=" + o.ClaudeDir, "TALOS_AGENTS_HOME=" + filepath.Join(o.UserHome, ".agents"),
		"PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + filepath.Join(o.UserHome, "tmp"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"TALOS_STATUSLINE_SLOT=" + strings.TrimPrefix(os.Getenv("TALOS_STATUSLINE_SLOT"), "claude"), "TALOS_STATUSLINE_STACK=" + os.Getenv("TALOS_STATUSLINE_STACK")}
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %q: %v\n%s", script, args, err, raw)
	}
	return string(raw)
}

func statusCommand(t *testing.T, path string) string {
	t.Helper()
	sl, _ := statusObject(t, statusRead(t, path))["statusLine"].(map[string]any)
	cmd, _ := sl["command"].(string)
	return cmd
}

var statusSlots = []string{"claude", "cursor", "antigravity"}

const ownLine = `{"type":"command","command":"printf 'MINE <%s>' \"$USER\" # it's mine","padding":3,"note":9007199254740993}`

// Going back means running the v0.29.0 installer over a native home. In any
// order, and with nothing undone first, the user's own line keeps its place in
// the files and comes back exactly.
func TestStatuslineSurvivesTheShellInstaller(t *testing.T) {
	for _, slot := range statusSlots {
		for _, order := range []string{"NR", "RNR", "RNRNR", "NRN", "RNRN", "NRRN"} {
			t.Run(slot+" "+order, func(t *testing.T) {
				o := statusFixture(t, slot)
				h := o.statusHook(slot)
				if slot != "claude" {
					t.Setenv("TALOS_STATUSLINE_SLOT", slot)
				}
				if slot == "antigravity" {
					t.Setenv("TALOS_STATUSLINE_STACK", "1")
				}
				original := `{"model":"keep","statusLine":` + ownLine + `}`
				statusPut(t, h.settings, original)
				scripts := filepath.Join(o.Home, "scripts")
				native := func(undo bool) {
					t.Helper()
					o.Undo = undo
					var out bytes.Buffer
					o.Out = &out
					if err := o.Statuslines(t.Context()); err != nil || strings.Contains(out.String(), "notice:") {
						t.Fatalf("%v %s", err, &out)
					}
				}
				for _, step := range order {
					if step == 'N' {
						native(false)
					} else {
						shell(t, o, "scripts/talos-statusline.sh", "wire", h.settings, scripts)
					}
					if got := statusObject(t, statusRead(t, h.backup)); !reflect.DeepEqual(got, statusObject(t, ownLine)) {
						t.Fatalf("the saved line became %v", got)
					}
				}
				if strings.HasSuffix(order, "N") {
					native(true)
				} else {
					shell(t, o, "scripts/talos-statusline.sh", "undo", h.settings)
				}
				if got := statusObject(t, statusRead(t, h.settings)); !reflect.DeepEqual(got, statusObject(t, original)) {
					t.Fatalf("after the undo: %v", got)
				}
				for _, name := range []string{h.backup, h.legacy} {
					if _, err := os.Lstat(name); !os.IsNotExist(err) {
						t.Errorf("left behind: %s", name)
					}
				}
			})
		}
	}
}

// Without a line of the user's there is nothing to save, and a native command
// must not be taken for one: v0.29.0's undo removes it, and its next install
// writes its own.
func TestStatuslineWithoutAnOwnLineGoesBackClean(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	scripts := filepath.Join(o.Home, "scripts")
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	wired := statusRead(t, h.settings)
	shell(t, o, "scripts/talos-statusline.sh", "wire", h.settings, scripts)
	if statusRead(t, h.settings) != wired {
		t.Error("the native line was chained as if it were the user's")
	}
	if _, err := os.Lstat(h.backup); !os.IsNotExist(err) {
		t.Error("the native line was saved as the user's")
	}
	shell(t, o, "scripts/talos-statusline.sh", "undo", h.settings)
	if cmd := statusCommand(t, h.settings); cmd != "" {
		t.Errorf("the undo left %q", cmd)
	}
	shell(t, o, "scripts/talos-statusline.sh", "wire", h.settings, scripts)
	if cmd := statusCommand(t, h.settings); !strings.HasPrefix(cmd, "bash ") || !strings.HasSuffix(cmd, " --line") {
		t.Errorf("v0.29.0 did not wire its own line: %q", cmd)
	}
	if err := o.Statuslines(t.Context()); err != nil || statusRead(t, h.settings) != wired {
		t.Error("native did not take its line back", err)
	}
}

// Homes that an earlier native build wired get the longer command on the next
// install. Where v0.29.0 already ran over that build, its saved file holds a
// Talos command: that is dropped, said, and never run as the user's.
func TestStatuslineRepairsEarlierNativeCommands(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	var out bytes.Buffer
	o.Out = &out
	install := func() string {
		t.Helper()
		out.Reset()
		if err := o.Statuslines(t.Context()); err != nil {
			t.Fatal(err)
		}
		return statusCommand(t, h.settings)
	}
	program := shellQuote(o.Executable)
	put := func(cmd string) { statusPut(t, h.settings, `{"statusLine":{"command":`+quoteJSON(t, cmd)+`}}`) }

	put(program + " status --line")
	if got := install(); got != h.direct() {
		t.Errorf("direct: %q", got)
	}
	statusPut(t, h.backup, ownLine)
	put(program + " statusline chain claude " + digest([]byte(ownLine)))
	if got := install(); got != h.chain(digest([]byte(ownLine))) || statusRead(t, h.backup) != ownLine {
		t.Errorf("chain: %q", got)
	}
	put(program + " statusline chain claude " + digest([]byte("other")))
	if got := install(); got != program+" statusline chain claude "+digest([]byte("other")) || !strings.Contains(out.String(), "has changed") {
		t.Errorf("a digest of another line was accepted: %q %s", got, &out)
	}
	if err := os.Remove(h.backup); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		saved string
		lost  bool
	}{{program + " status --line", false}, {program + " statusline chain claude " + digest([]byte("lost")), true}} {
		put(tt.saved)
		// This is what the installer of v0.29.0 leaves.
		statusPut(t, h.backup, `{"command":`+quoteJSON(t, tt.saved)+`}`)
		statusPut(t, h.legacy, legacyWrapper+"\nexit 1\n")
		put("bash " + shellQuote(h.legacy))
		if strings.Contains(h.legacy, "'") {
			put("bash '" + strings.ReplaceAll(h.legacy, "'", `'"'"'`) + "'")
		}
		if got := install(); got != h.direct() || strings.Contains(out.String(), "in place of your own status line") != tt.lost {
			t.Errorf("saved %q: %q\n%s", tt.saved, got, &out)
		}
		for _, name := range []string{h.backup, h.legacy} {
			if _, err := os.Lstat(name); !os.IsNotExist(err) {
				t.Errorf("left behind: %s", name)
			}
		}
	}
}

func quoteJSON(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestStatuslineChainArguments(t *testing.T) {
	statusFixture(t, "claude")
	id := digest([]byte(ownLine))
	for _, args := range [][]string{
		{"chain", "claude", id, "statusline-chain.sh"}, {"chain", "claude", id, "/x/other.sh"}, {"chain", "claude", id, "/x/statusline-chain-cursor.sh"},
		{"chain", "claude", id, "/x/statusline-chain.sh", "more"}, {"chain", "claude", id[1:], "/x/statusline-chain.sh"},
	} {
		if code := Statusline(t.Context(), args, strings.NewReader("{}"), io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

// The whole v0.29.0 installer over a whole native install, with nothing undone
// first: every line is kept, Pi's extension goes back with the scripts, and the
// next native install and undo end where the user began.
func TestShellInstallerOverNative(t *testing.T) {
	o := statusFixture(t, "claude", "cursor", "antigravity", "pi")
	o.NoSkills, o.NoOracles = true, true
	o.AgentsDir, o.Plugin = filepath.Join(o.UserHome, ".agents"), filepath.Join(o.Home, "share/plugin")
	o.Claude = true
	o.Env = []string{"HOME=" + o.UserHome, "PATH=" + filepath.Join(o.UserHome, "stand-ins")}
	t.Setenv("PATH", filepath.Join(o.UserHome, "stand-ins"))
	original := `{"statusLine":` + ownLine + `}`
	for _, slot := range statusSlots {
		statusPut(t, o.statusHook(slot).settings, original)
	}
	pi := filepath.Join(o.UserHome, ".pi/agent/extensions/talos-status.ts")
	flags := []string{"--global", "--harness", "claude,cursor,antigravity,pi", "--no-oracles", "--no-agent-skills"}
	native := func() {
		t.Helper()
		if err := o.apply(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// The role file as the release's installer writes it.
	shipped, err := os.ReadFile(filepath.Join(release029.Tree(t), "agents/reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(o.Home, "agents/reviewer.md")

	shell(t, o, "install.sh", flags...)
	native()
	// Native over a v0.29.0 home is the upgrade: it removes the scripts it can
	// prove are the release's, so its role files must call the program, never
	// the scripts that are gone. TestBundleLeavesRoleFilesToTheShellScripts
	// covers the role files of scripts that stay.
	if ShellScripts(o.Home) {
		t.Error("the upgrade left the release's shell scripts")
	}
	if got := statusRead(t, role); got == string(shipped) || !strings.Contains(got, shellQuote(o.Executable)) {
		t.Error("the upgrade left a role file that calls the removed scripts")
	}
	if !strings.Contains(statusRead(t, filepath.Join(o.Plugin, "agents/reviewer.md")), shellQuote(o.Executable)) || !strings.Contains(statusRead(t, pi), "const TALOS = ") {
		t.Error("the native role file or extension is missing")
	}
	shell(t, o, "install.sh", flags...)
	if ext := statusRead(t, pi); !strings.HasPrefix(ext, legacyPiMarker) || strings.Contains(ext, "const TALOS = ") {
		t.Error("v0.29.0 could not take its Pi extension back")
	}
	for _, slot := range statusSlots {
		h := o.statusHook(slot)
		if !reflect.DeepEqual(statusObject(t, statusRead(t, h.backup)), statusObject(t, ownLine)) || !strings.Contains(statusRead(t, h.legacy), "MINE") {
			t.Errorf("%s: the user's line is lost", slot)
		}
	}
	native()
	shell(t, o, "install.sh", append(flags, "--statusline-undo")...)
	for _, slot := range statusSlots {
		if got := statusObject(t, statusRead(t, o.statusHook(slot).settings)); !reflect.DeepEqual(got, statusObject(t, original)) {
			t.Errorf("%s after v0.29.0's undo: %v", slot, got)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(o.UserHome, "started"))
	for line := range strings.Lines(string(raw)) {
		if !strings.HasPrefix(line, filepath.Join(o.UserHome, "stand-ins", "claude")+" plugin ") {
			t.Errorf("started %q", line)
		}
	}
}

// The role files shellRole gives v0.29.0's scripts are that release's own,
// every one of them, byte for byte.
func TestLegacyRolesAreTheRelease(t *testing.T) {
	release, err := filepath.Glob(filepath.Join(release029.Tree(t), "agents/*.md"))
	if err != nil || len(release) == 0 {
		t.Fatal(release, err)
	}
	embedded, err := fs.Glob(legacyRoles, "legacy029/agents/*")
	if err != nil || len(embedded) != len(release) {
		t.Fatalf("%d embedded role files, %d in %s: %v", len(embedded), len(release), release029.Tag, err)
	}
	for _, path := range release {
		name := "agents/" + filepath.Base(path)
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := legacyRole(name)
		if err != nil || !ok || !bytes.Equal(got, want) {
			t.Errorf("%s is not %s's (%v, %v)", name, release029.Tag, ok, err)
		}
	}
	if _, ok, err := legacyRole("agents/triage.md"); ok || err != nil {
		t.Errorf("a role %s did not have has a text: %v %v", release029.Tag, ok, err)
	}
}

func TestBundleLeavesRoleFilesToTheShellScripts(t *testing.T) {
	const name = "agents/reviewer.md"
	// What the scripts read: v0.29.0's text, which the repository's own
	// (native) profile is not.
	shipped, err := os.ReadFile(filepath.Join(release029.Tree(t), name))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := fs.ReadFile(talos.Assets(), name)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(repo, shipped) || bytes.Contains(repo, []byte("scripts/")) {
		t.Fatal("the repository's reviewer profile still names the shell scripts")
	}
	const edited = "Run bash scripts/pipeline-vcs.sh and be kind.\n"
	for _, script := range []string{"scripts/pipeline-agent.sh", "scripts/pipeline-vcs.sh"} {
		for _, tt := range []struct {
			name, before, want, says string
			listed, keep             bool // in the manifest of an earlier install; --no-overwrite
		}{
			{name: "theirs", before: string(shipped), want: string(shipped)},
			{name: "edited", before: edited, want: edited},
			{name: "missing"},
			{name: "written by an earlier native install", before: "native", want: string(shipped), says: "restored for the shell scripts", listed: true},
			{name: "written by an interrupted native install", before: "@native@", want: string(shipped), says: "restored for the shell scripts"},
			{name: "native, then edited", before: "@native@+", want: "@native@+", says: "has been edited and names the native program"},
			{name: "native, kept", before: "@native@", want: "@native@", says: "without --no-overwrite", listed: true, keep: true},
		} {
			t.Run(filepath.Base(script)+" "+tt.name, func(t *testing.T) {
				o := bundleOptions(t)
				var out bytes.Buffer
				o.Out, o.NoOverwrite = &out, tt.keep
				_, native, err := o.render(name, repo)
				if err != nil {
					t.Fatal(err)
				}
				text := func(s string) string { return strings.Replace(s, "@native@", string(native), 1) }
				statusPut(t, filepath.Join(o.Home, script), "exit 0\n")
				statusPut(t, filepath.Join(o.Home, "agents/mine.md"), "own role")
				file := filepath.Join(o.Home, name)
				if tt.before != "" {
					statusPut(t, file, text(tt.before))
				}
				if tt.listed {
					statusPut(t, filepath.Join(o.Home, ".native-manifest.json"), `{"`+name+`":"`+digest([]byte(text(tt.before)))+`"}`)
				}
				for range 2 {
					if err := o.bundle(t.Context()); err != nil {
						t.Fatal(err)
					}
					got, err := os.ReadFile(file)
					if tt.want == "" && !os.IsNotExist(err) || string(got) != text(tt.want) {
						t.Fatalf("%v, %d bytes: %.60q", err, len(got), got)
					}
				}
				if tt.says == "" && strings.Contains(out.String(), name) || !strings.Contains(out.String(), tt.says) {
					t.Errorf("said %q", &out)
				}
				if plugin := statusRead(t, filepath.Join(o.Plugin, name)); plugin != string(native) {
					t.Error("the native role file is not in the plugin")
				}
				if statusRead(t, filepath.Join(o.Home, "agents/mine.md")) != "own role" || statusRead(t, filepath.Join(o.Home, script)) != "exit 0\n" {
					t.Error("changed a file of the user's")
				}
			})
		}
	}
}
