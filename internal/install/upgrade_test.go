package install

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/release029"
)

// ── fixtures ────────────────────────────────────────────────────────────────

// upgradeHome is a sandbox with its own HOME, TALOS_HOME and Claude config,
// stand-ins for every outside program and a refusing service runner.
func upgradeHome(t *testing.T) (Options, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, ".talos")
	bin := filepath.Join(root, "stand-ins")
	for _, name := range []string{"claude", "gh", "glab", "az", "curl", "npx", "npm", "systemctl", "launchctl", "open", "xdg-open"} {
		statusPut(t, filepath.Join(bin, name), "#!/bin/sh\necho \"$0 $*\" >> '"+filepath.Join(root, "started")+"'\nexit 97\n")
		if err := os.Chmod(filepath.Join(bin, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	path := bin + ":/usr/bin:/bin"
	for key, value := range map[string]string{"HOME": root, "TALOS_HOME": home, "CLAUDE_CONFIG_DIR": filepath.Join(root, ".claude"),
		"TALOS_AGENTS_HOME": filepath.Join(root, ".agents"), "XDG_CONFIG_HOME": filepath.Join(root, ".config"), "XDG_DATA_HOME": filepath.Join(root, ".local/share"),
		"XDG_STATE_HOME": filepath.Join(root, ".local/state"), "XDG_RUNTIME_DIR": filepath.Join(root, "run"), "PATH": path,
		"TALOS_STATUSLINE_SLOT": "", "TALOS_STATUSLINE_CHAIN": "", "TALOS_STATUSLINE_TIMEOUT_S": "1", "TALOS_ADMISSION_DIR": ""} {
		t.Setenv(key, value)
	}
	var out bytes.Buffer
	o := Options{UserHome: root, Home: home, ClaudeDir: filepath.Join(root, ".claude"), AgentsDir: filepath.Join(root, ".agents"),
		Executable: filepath.Join(home, "bin/talos"), Plugin: filepath.Join(home, "share/plugin"), Harness: []string{"claude"},
		Global: true, Claude: true, NoSkills: true, NoOracles: true, Out: &out, Err: &out,
		Env: []string{"HOME=" + root, "PATH=" + path, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"}}
	// Only a read is answered: launchd has no job loaded, which is what a
	// rollback's reload asks before it touches one. Every change is an error.
	o.RunService = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "launchctl" && len(args) == 2 && args[0] == "print" {
			return "", os.ErrNotExist
		}
		t.Errorf("a service manager was called: %s %q", name, args)
		return "", errors.New("no service manager in tests")
	}
	t.Cleanup(func() { upgradeCrash, serviceStep = nil, migrateServices })
	return o, &out
}

// shellLayout is the part of a v0.29.0 install that detection reads: its
// entry point (the tag's, read from history) and its manifest.
func shellLayout(t *testing.T, o Options) {
	t.Helper()
	entry, err := os.ReadFile(filepath.Join(release029.Scripts(t), "talos.sh"))
	if err != nil {
		t.Fatal(err)
	}
	statusPut(t, filepath.Join(o.Home, "scripts/talos.sh"), string(entry))
	statusPut(t, filepath.Join(o.Home, ".install-manifest"), "scripts/talos.sh\n")
	statusPut(t, filepath.Join(o.Home, "talos.pipeline.json"), `{"agents":{"model":"mine"}}`)
}

// v029Install runs the installer of the v0.29.0 tag, extracted from this
// clone, into the sandbox.
func v029Install(t *testing.T, o Options) {
	t.Helper()
	root := o.UserHome
	src := filepath.Join(root, "src")
	script := filepath.Join(src, "install.sh")
	if !extractTag(t, "v0.29.0", src) {
		// The tree no longer carries the shell installer: release029 reads the
		// tag from history and fails with how to fetch it.
		script = filepath.Join(release029.Tree(t), "install.sh")
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", script, "--global", "--harness", "claude", "--no-oracles", "--no-agent-skills")
	cmd.Dir = root
	cmd.Env = []string{"HOME=" + root, "TALOS_HOME=" + o.Home, "CLAUDE_CONFIG_DIR=" + o.ClaudeDir, "TALOS_AGENTS_HOME=" + o.AgentsDir,
		"PATH=" + filepath.Join(root, "stand-ins") + ":/usr/bin:/bin", "TALOS_INSTALLER=bash", "TMPDIR=" + filepath.Join(root, "tmp"), "LC_ALL=C"}
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("v0.29.0 install.sh: %v\n%s", err, raw)
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if state, err := detectHome(o.Home); err != nil || state != homeShell {
		t.Fatalf("the v0.29.0 install was detected as %v, %v", state, err)
	}
}

// savedTree is a sandbox as it was, to put back at the same paths: the
// v0.29.0 installer runs once per test, not once per subtest, and the
// absolute paths it wrote into settings stay true.
type savedTree []savedNode

type savedNode struct {
	path, link string
	mode       fs.FileMode
	data       []byte
}

func saveTree(t *testing.T, root string) savedTree {
	t.Helper()
	var saved savedTree
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		n := savedNode{path: path, mode: st.Mode()}
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			n.link, err = os.Readlink(path)
		case st.Mode().IsRegular():
			n.data, err = os.ReadFile(path)
		}
		saved = append(saved, n)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func (s savedTree) load(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range s {
		switch {
		case n.mode.IsDir():
			err = os.Mkdir(n.path, 0700)
		case n.mode&os.ModeSymlink != 0:
			err = os.Symlink(n.link, n.path)
		default:
			err = os.WriteFile(n.path, n.data, 0600)
		}
		if err == nil && n.mode&os.ModeSymlink == 0 && !n.mode.IsDir() {
			err = os.Chmod(n.path, n.mode.Perm())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := len(s) - 1; i >= 0; i-- { // directories last, so a 0500 one can still be filled
		if s[i].mode.IsDir() {
			if err := os.Chmod(s[i].path, s[i].mode.Perm()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func extractTag(t *testing.T, tag, dst string) bool {
	t.Helper()
	raw, err := exec.Command("git", "-C", "../..", "archive", "--format=tar", tag).Output()
	if err != nil {
		return false
	}
	r := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return true
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(dst, filepath.FromSlash(h.Name))
		if !within(name, dst) {
			t.Fatalf("archive entry outside the tree: %s", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(name, 0700)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(name), 0700); err == nil {
				err = os.WriteFile(name, mustRead(t, r), fs.FileMode(h.Mode).Perm()|0600)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func mustRead(t *testing.T, r io.Reader) []byte {
	t.Helper()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// treeOf is every path under root with its kind, mode and content digest or
// link target. skip leaves out subtrees that are not part of the comparison.
func treeOf(t *testing.T, root string, skip ...string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		for _, s := range skip {
			if within(path, s) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			tree[path] = "link " + target
			return err
		case st.IsDir():
			tree[path] = fmt.Sprintf("dir %o", st.Mode().Perm())
		default:
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			tree[path] = fmt.Sprintf("file %o %s", st.Mode().Perm(), hex.EncodeToString(sum[:]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func (o Options) noise() []string {
	return []string{filepath.Join(o.UserHome, "stand-ins"), filepath.Join(o.UserHome, "started"), filepath.Join(o.UserHome, "tmp"),
		filepath.Join(o.Home, backupsDir)}
}

func treeDiff(a, b map[string]string) []string {
	var diff []string
	for k, v := range a {
		if b[k] != v {
			diff = append(diff, fmt.Sprintf("%s: %q -> %q", k, v, b[k]))
		}
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			diff = append(diff, fmt.Sprintf("%s: added %q", k, v))
		}
	}
	slices.Sort(diff)
	return diff
}

func backups(t *testing.T, o Options, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(o.Home, backupsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			dirs = append(dirs, filepath.Join(o.Home, backupsDir, e.Name()))
		}
	}
	return dirs
}

// fakeServices stands in for lane B: it rewrites a dashboard unit of the
// shell scripts through Backup, as the contract asks.
func fakeServices(unit string, fail error) func(context.Context, UpgradeEnv) (ServiceReport, error) {
	return func(_ context.Context, env UpgradeEnv) (ServiceReport, error) {
		if env.DryRun {
			// As the real step: a unit that already runs the program has
			// nothing left to migrate.
			if data, err := os.ReadFile(unit); err == nil && strings.Contains(string(data), env.Executable) {
				return ServiceReport{}, nil
			}
			return ServiceReport{Migrated: []string{unit}}, nil
		}
		if err := env.Backup(unit); err != nil {
			return ServiceReport{}, err
		}
		if err := os.MkdirAll(filepath.Dir(unit), 0755); err != nil {
			return ServiceReport{}, err
		}
		if err := os.WriteFile(unit, []byte("<plist>"+env.Executable+" ui</plist>\n"), 0644); err != nil {
			return ServiceReport{}, err
		}
		return ServiceReport{Migrated: []string{unit}}, fail
	}
}

// ── detection ───────────────────────────────────────────────────────────────

func TestUpgradeDetectsHomes(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := os.ReadFile(filepath.Join(release029.Scripts(t), "talos.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		files map[string]string
		link  bool
		want  homeState
		fails string
	}{
		{name: "no home", want: homeFresh},
		{name: "empty home", files: map[string]string{"talos.pipeline.json": "{}"}, want: homeFresh},
		{name: "v0.29.0", files: map[string]string{"scripts/talos.sh": string(entry), ".install-manifest": "scripts/talos.sh\n"}, want: homeShell},
		{name: "v0.29.0 without its manifest", files: map[string]string{"scripts/talos.sh": string(entry)}, want: homeShell},
		{name: "native", files: map[string]string{"bin/talos": string(program)}, want: homeNative},
		{name: "native beside the scripts", files: map[string]string{"bin/talos": string(program), "scripts/talos.sh": string(entry)}, want: homeNative},
		{name: "native that lost its program", files: map[string]string{".native-manifest.json": "{}"}, want: homeNative},
		{name: "own program, no shell install", files: map[string]string{"bin/talos": "#!/bin/sh\n"}, want: homeNative},
		{name: "interrupted", files: map[string]string{journalName: "{}", "scripts/talos.sh": string(entry)}, want: homeInterrupted},
		{name: "a script at bin/talos beside v0.29.0", files: map[string]string{"bin/talos": "#!/bin/sh\nexec bash ~/.talos/scripts/talos.sh \"$@\"\n", "scripts/talos.sh": string(entry)}, fails: "not a native Talos program"},
		{name: "manifest without its entry point", files: map[string]string{".install-manifest": "scripts/talos.sh\n"}, fails: "part of a shell install"},
		{name: "entry point of something else", files: map[string]string{"scripts/talos.sh": "#!/bin/sh\necho mine\n"}, fails: "without the v0.29.0 entry point"},
		{name: "a link at bin/talos", link: true, fails: "not a regular file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), ".talos")
			for name, text := range tt.files {
				statusPut(t, filepath.Join(home, name), text)
			}
			if tt.link {
				statusPut(t, filepath.Join(home, "elsewhere"), string(program))
				statusPut(t, filepath.Join(home, "bin/other"), "")
				if err := os.Symlink(filepath.Join(home, "elsewhere"), filepath.Join(home, "bin/talos")); err != nil {
					t.Fatal(err)
				}
			}
			got, err := detectHome(home)
			if tt.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tt.fails) {
					t.Fatalf("got %v, %v; want an error with %q", got, err, tt.fails)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// An unknown home refuses through install itself, and nothing changes.
func TestUpgradeUnknownHomeChangesNothing(t *testing.T) {
	o, _ := upgradeHome(t)
	shellLayout(t, o)
	statusPut(t, o.Executable, "#!/bin/sh\necho wrapper\n")
	before := treeOf(t, o.UserHome, o.noise()[:3]...)
	err := o.apply(t.Context())
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("got %v", err)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
		t.Fatalf("changed:\n%s", strings.Join(diff, "\n"))
	}
}

// ── refusals ────────────────────────────────────────────────────────────────

const runID = "0123456789abcdef0123456789abcdef"

func putPrivate(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

// putRun writes a run record as the run-control code of v0.29.0 and native
// Talos does: private directories, private files.
func putRun(t *testing.T, home string, files map[string]string) string {
	t.Helper()
	base := filepath.Join(home, "run-control")
	dir := filepath.Join(base, runID)
	for _, d := range []string{base, filepath.Join(base, "active"), dir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	putPrivate(t, filepath.Join(base, "active", runID), "")
	putPrivate(t, filepath.Join(dir, "info"), `{"id":"`+runID+`","slug":"acme/widget","worktree":"/work/widget","pid":4242,"watcher":0,"issue":7,"owner":"me","visible":true,"detached":false,"started":1}`)
	putPrivate(t, filepath.Join(dir, "live"), "")
	for name, text := range files {
		putPrivate(t, filepath.Join(dir, name), text)
	}
	return dir
}

func holdLock(t *testing.T, path string) {
	t.Helper()
	putPrivate(t, path, "")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, raw)
	}
}

// laneProject registers a checkout with one issue-branch worktree.
func laneProject(t *testing.T, o Options) (root, lane string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root = filepath.Join(o.UserHome, "widget")
	lane = filepath.Join(o.UserHome, "widget-lane")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q", "--template=", "-b", "main")
	// Background maintenance after either worktree's commit can race treeOf.
	git(t, root, "config", "--local", "maintenance.auto", "false")
	statusPut(t, filepath.Join(root, "README"), "hello\n")
	git(t, root, "add", "README")
	git(t, root, "commit", "-q", "-m", "first")
	git(t, root, "worktree", "add", "-q", "-b", "fix/issue-12-thing", lane)
	maps := filepath.Join(o.Home, "maps")
	if err := os.MkdirAll(maps, 0700); err != nil {
		t.Fatal(err)
	}
	putPrivate(t, filepath.Join(maps, "index.json"), `{"acme/widget":{"root":`+quoteJSON(t, root)+`}}`)
	return root, lane
}

func TestUpgradeRefusesBeforeAnyWrite(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		setup      func(t *testing.T, o Options)
	}{
		{"a live run", "live run " + runID, func(t *testing.T, o Options) {
			dir := putRun(t, o.Home, nil)
			holdLock(t, filepath.Join(dir, "live"))
		}},
		{"a run that never ended", "unfinished run " + runID, func(t *testing.T, o Options) { putRun(t, o.Home, nil) }},
		{"a resumable run", "resumable run " + runID, func(t *testing.T, o Options) {
			putRun(t, o.Home, map[string]string{"ended": "", "result": "failed:tests", "resume": "policy"})
		}},
		{"an unreadable run record", "cannot be read", func(t *testing.T, o Options) {
			dir := putRun(t, o.Home, nil)
			if err := os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}},
		{"an unreadable run index", "cannot be read", func(t *testing.T, o Options) {
			if err := os.MkdirAll(filepath.Join(o.Home, "run-control"), 0700); err != nil {
				t.Fatal(err)
			}
			putPrivate(t, filepath.Join(o.Home, "run-control", "active"), "not a directory")
		}},
		{"a held admission slot", "holds the admission slot", func(t *testing.T, o Options) {
			holdLock(t, filepath.Join(o.Home, "admission", "slot.0"))
		}},
		{"a waiting verification", "waits in the admission queue", func(t *testing.T, o Options) {
			holdLock(t, filepath.Join(o.Home, "admission", "ticket.00000000000000000001-42"))
		}},
		{"a pending queue item", "pending admission queue item", func(t *testing.T, o Options) {
			putPrivate(t, filepath.Join(o.Home, "admission", "ticket.00000000000000000001-42"), "4242 7")
		}},
		{"a lane worktree with changes", "has 1 uncommitted change(s)", func(t *testing.T, o Options) {
			_, lane := laneProject(t, o)
			statusPut(t, filepath.Join(lane, "work.txt"), "unsaved\n")
		}},
		{"an unmerged lane worktree", "has commits that are not on refs/heads/main", func(t *testing.T, o Options) {
			_, lane := laneProject(t, o)
			statusPut(t, filepath.Join(lane, "work.txt"), "saved\n")
			git(t, lane, "add", "work.txt")
			git(t, lane, "commit", "-q", "-m", "work")
		}},
		{"an unreadable project map", "project map", func(t *testing.T, o Options) {
			putPrivate(t, filepath.Join(o.Home, "maps", "index.json"), "{not json")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o, out := upgradeHome(t)
			shellLayout(t, o)
			tt.setup(t, o)
			before := treeOf(t, o.UserHome, o.noise()[:3]...)
			for _, dry := range []bool{true, false} {
				o.DryRun = dry
				err := o.apply(t.Context())
				if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "nothing was changed") {
					t.Fatalf("dry run %v: got %v, want a refusal naming %q\n%s", dry, err, tt.want, out)
				}
			}
			if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
				t.Fatalf("a refusal changed:\n%s", strings.Join(diff, "\n"))
			}
		})
	}
}

// A clean, merged lane and an ended run are not work in progress.
func TestUpgradeIgnoresFinishedWork(t *testing.T) {
	o, out := upgradeHome(t)
	shellLayout(t, o)
	laneProject(t, o)
	putRun(t, o.Home, map[string]string{"ended": "", "result": "ok:merged"})
	o.DryRun = true
	if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "Nothing was written") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// ── the transaction ─────────────────────────────────────────────────────────

func TestUpgradeFromV029(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	statusPut(t, unit, "<plist>bash "+filepath.Join(o.Home, "scripts/talos-ui-service.sh")+"</plist>\n")
	serviceStep = fakeServices(unit, nil)
	for _, name := range []string{filepath.Join(o.Home, "talos.pipeline.json"), filepath.Join(o.Home, "run-control/keep"), filepath.Join(o.ClaudeDir, ".credentials.json")} {
		statusPut(t, name, "mine\n")
	}
	scripts := treeOf(t, filepath.Join(o.Home, "scripts"))
	before := treeOf(t, o.UserHome, o.noise()...)

	// A dry run prints the plan and writes nothing.
	o.DryRun = true
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Dry run", "would migrate: " + unit, "Nothing was written."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
		t.Fatalf("the dry run wrote:\n%s", strings.Join(diff, "\n"))
	}

	o.DryRun = false
	out.Reset()
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if native, err := nativeProgram(o.Executable); err != nil || !native {
		t.Fatalf("bin/talos is not the native program: %v", err)
	}
	// The fake service step keeps the scripts, so the upgrade says they stay.
	for _, want := range []string{"Upgrading the v0.29.0 shell install", "migrated: " + unit, "Upgraded to native Talos", "talos install --rollback", "shell scripts in " + filepath.Join(o.Home, "scripts") + " are still there"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the upgrade does not say %q:\n%s", want, out)
		}
	}
	if _, err := os.Lstat(filepath.Join(o.Home, journalName)); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the journal is still in the home")
	}
	if diff := treeDiff(scripts, treeOf(t, filepath.Join(o.Home, "scripts"))); len(diff) > 0 {
		t.Errorf("the v0.29.0 scripts changed:\n%s", strings.Join(diff, "\n"))
	}
	for _, name := range []string{filepath.Join(o.Home, "talos.pipeline.json"), filepath.Join(o.Home, "run-control/keep"), filepath.Join(o.ClaudeDir, ".credentials.json")} {
		if got := statusRead(t, name); got != "mine\n" {
			t.Errorf("%s became %q", name, got)
		}
	}

	// The backup: one inactive directory, a manifest of every changed path.
	dirs := backups(t, o, "upgrade-")
	if len(dirs) != 1 || !backupNamePattern.MatchString(filepath.Base(dirs[0])) || !strings.HasSuffix(dirs[0], "-from-v0.29.0") {
		t.Fatalf("backups: %v", dirs)
	}
	dir := dirs[0]
	checkInactive(t, dir)
	entries, err := readManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]backupEntry{}
	for _, e := range entries {
		listed[e.Path] = e
		if e.Kind == "file" {
			if err := checkBlob(filepath.Join(dir, blobsDir, e.SHA256), e.SHA256); err != nil {
				t.Errorf("%s: %v", e.Path, err)
			}
		}
	}
	if e := listed[o.Executable]; e.Kind != "absent" {
		t.Errorf("bin/talos is recorded as %+v", e)
	}
	if e := listed[unit]; e.Kind != "file" || e.Mode != 0600 {
		t.Errorf("the unit is recorded as %+v", e)
	}
	after := treeOf(t, o.UserHome, o.noise()...)
	for _, line := range treeDiff(before, after) {
		path, _, _ := strings.Cut(line, ": ")
		if _, ok := listed[path]; !ok {
			t.Errorf("changed without a manifest entry: %s", line)
		}
	}

	// Idempotence: the next install changes nothing and says so.
	out.Reset()
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Already up to date: nothing was changed.") {
		t.Errorf("the second install did not say it changed nothing:\n%s", out)
	}
	if diff := treeDiff(after, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
		t.Errorf("the second install changed:\n%s", strings.Join(diff, "\n"))
	}
	if len(backups(t, o, "")) != 1 {
		t.Error("the second install made a backup")
	}

	// Rollback: byte for byte where the v0.29.0 install was.
	o.Rollback = true
	o.DryRun = true
	out.Reset()
	if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "Nothing was written") {
		t.Fatalf("%v\n%s", err, out)
	}
	if diff := treeDiff(after, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
		t.Fatalf("the rollback dry run wrote:\n%s", strings.Join(diff, "\n"))
	}
	o.DryRun = false
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
		t.Fatalf("the rollback is not byte for byte:\n%s", strings.Join(diff, "\n"))
	}
	snaps := backups(t, o, "rollback-")
	if len(snaps) != 1 {
		t.Fatalf("snapshots: %v", snaps)
	}
	checkInactive(t, snaps[0])
	if state, err := detectHome(o.Home); err != nil || state != homeShell {
		t.Errorf("after the rollback: %v %v", state, err)
	}

	// And forward again: a new upgrade with its own backup.
	o.Rollback = false
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if diff := treeDiff(after, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
		t.Errorf("the second upgrade differs from the first:\n%s", strings.Join(diff, "\n"))
	}
}

// checkInactive: mode 0700 directories, no file that can be run.
func checkInactive(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case st.IsDir() && st.Mode().Perm() != 0700:
			t.Errorf("%s has mode %o", path, st.Mode().Perm())
		case !st.IsDir() && (!st.Mode().IsRegular() || st.Mode().Perm()&0177 != 0):
			t.Errorf("%s is %v", path, st.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Dir(dir)); err != nil || st.Mode().Perm() != 0700 {
		t.Errorf("the backups directory: %v %v", st, err)
	}
}

// The service step removes the v0.29.0 scripts it proves are Talos's. The
// role files were published before that, while the scripts were still there,
// so they were the scripts' text: the upgrade must publish them again for the
// native program, or every stage would be told to run scripts that are gone
// until a second install. A repeat install then changes no role file.
func TestUpgradePublishesNativeRolesOnceTheScriptsAreGone(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	statusPut(t, unit, "<plist>bash "+filepath.Join(o.Home, "scripts/talos-ui-service.sh")+"</plist>\n")
	migrate := fakeServices(unit, nil)
	serviceStep = func(ctx context.Context, env UpgradeEnv) (ServiceReport, error) {
		report, err := migrate(ctx, env)
		if err != nil || env.DryRun {
			return report, err
		}
		scripts := filepath.Join(env.TalosHome, "scripts")
		entries, err := os.ReadDir(scripts)
		if err != nil {
			return report, err
		}
		for _, e := range entries {
			path := filepath.Join(scripts, e.Name())
			if err := env.Backup(path); err != nil {
				return report, err
			}
			if err := os.RemoveAll(path); err != nil {
				return report, err
			}
			report.Removed = append(report.Removed, path)
		}
		return report, os.Remove(scripts)
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if ShellScripts(o.Home) {
		t.Fatal("the fake service step left the scripts")
	}
	if strings.Contains(out.String(), "are still there") {
		t.Errorf("the upgrade says the removed scripts are still there:\n%s", out)
	}
	roles := filepath.Join(o.Home, "agents")
	after := treeOf(t, roles)
	for _, name := range []string{"developer.md", "qa.md", "reviewer.md"} {
		text := statusRead(t, filepath.Join(roles, name))
		if strings.Contains(text, "bash scripts/") || strings.Contains(text, "pipeline-vcs.sh") {
			t.Errorf("after the upgrade %s still tells the stage to run the removed scripts", name)
		}
		if !strings.Contains(text, shellQuote(o.Executable)+" vcs ") {
			t.Errorf("after the upgrade %s does not name the native program", name)
		}
	}
	out.Reset()
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("repeat install: %v\n%s", err, out)
	}
	if diff := treeDiff(after, treeOf(t, roles)); len(diff) > 0 {
		t.Errorf("a repeat install changed role files the upgrade wrote:\n%s", strings.Join(diff, "\n"))
	}
}

func TestUpgradeServiceFailureRestores(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, ".config/systemd/user/talos-ui.service")
	statusPut(t, unit, "v0.29.0 unit\n")
	serviceStep = fakeServices(unit, errors.New("systemctl refused"))
	o.GOOS = "linux"
	// systemd keeps the unit the service step loaded until it reloads, so the
	// restore must reload it and restart the restored unit.
	var calls []string
	o.RunService = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" && args[1] == "show" {
			return systemdUnitInfo(unit), nil
		}
		calls = append(calls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	before := treeOf(t, o.UserHome, o.noise()...)
	err := o.apply(t.Context())
	if err == nil || !strings.Contains(err.Error(), "systemctl refused") || !strings.Contains(err.Error(), "restored") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if want := []string{"systemctl --user daemon-reload", "systemctl --user try-restart talos-ui.service"}; !slices.Equal(calls, want) {
		t.Errorf("the restore ran %q, want %q", calls, want)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
		t.Fatalf("the failed upgrade left:\n%s", strings.Join(diff, "\n"))
	}
	if dir, err := newestBackup(o.Home); err != nil || dir != "" {
		t.Errorf("a restored upgrade is offered for rollback: %q %v", dir, err)
	}
}

// An interruption at every step is found by the next install, which restores
// the v0.29.0 install byte for byte before the switch and completes it after.
func TestUpgradeInterruptedAtEachStep(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	statusPut(t, unit, "old unit\n")
	fixture := saveTree(t, o.UserHome)
	for _, step := range []string{stepBegin, stepBackedUp, stepStaged, stepApplied, stepServices, stepSwitched, stepCommitted} {
		t.Run(step, func(t *testing.T) {
			o := o
			fixture.load(t, o.UserHome)
			serviceStep = fakeServices(unit, nil)
			t.Cleanup(func() { upgradeCrash = nil })
			before := treeOf(t, o.UserHome, o.noise()...)
			upgradeCrash = func(s string) bool { return s == step }
			if err := o.apply(t.Context()); !errors.Is(err, errCrashed) {
				t.Fatalf("got %v", err)
			}
			upgradeCrash = nil
			if state, err := detectHome(o.Home); err != nil || state != homeInterrupted {
				t.Fatalf("not detected: %v %v", state, err)
			}
			crashed := treeOf(t, o.UserHome, o.noise()[:3]...)
			o.DryRun = true
			out.Reset()
			if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "Nothing was written") {
				t.Fatalf("%v\n%s", err, out)
			}
			if diff := treeDiff(crashed, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
				t.Fatalf("the dry run wrote:\n%s", strings.Join(diff, "\n"))
			}
			o.DryRun = false
			// A rollback waits for the interrupted upgrade to be resolved.
			o.Rollback = true
			if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
				t.Fatalf("rollback over an interrupted upgrade: %v", err)
			}
			o.Rollback = false
			out.Reset()
			j, err := readJournal(o.Home)
			if err != nil {
				t.Fatal(err)
			}
			if err := o.resume(t.Context(), j); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if step == stepSwitched || step == stepCommitted {
				if !strings.Contains(out.String(), "Completed the interrupted upgrade") {
					t.Errorf("not completed:\n%s", out)
				}
				if state, err := detectHome(o.Home); err != nil || state != homeNative {
					t.Fatalf("after completing: %v %v", state, err)
				}
				o.Rollback = true
				if err := o.apply(t.Context()); err != nil {
					t.Fatal(err)
				}
				o.Rollback = false
			}
			if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
				t.Fatalf("not restored byte for byte:\n%s", strings.Join(diff, "\n"))
			}
			// The next install upgrades normally.
			if err := o.apply(t.Context()); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if state, err := detectHome(o.Home); err != nil || state != homeNative {
				t.Fatalf("after the next install: %v %v", state, err)
			}
		})
	}
}

// A rollback interrupted before it restored anything is dropped; one stopped
// while restoring is restored to the end.
func TestRollbackInterrupted(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	fixture := saveTree(t, o.UserHome)
	for _, step := range []string{stepBegin, stepRestoring} {
		t.Run(step, func(t *testing.T) {
			o := o
			fixture.load(t, o.UserHome)
			t.Cleanup(func() { upgradeCrash = nil })
			before := treeOf(t, o.UserHome, o.noise()...)
			if err := o.apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			after := treeOf(t, o.UserHome, o.noise()...)
			o.Rollback = true
			upgradeCrash = func(s string) bool { return s == step }
			if err := o.apply(t.Context()); !errors.Is(err, errCrashed) {
				t.Fatalf("got %v", err)
			}
			upgradeCrash = nil
			o.Rollback = false
			out.Reset()
			if err := o.apply(t.Context()); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			want := before
			if step == stepBegin {
				want = after
			}
			if diff := treeDiff(want, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
				t.Fatalf("after resolving:\n%s", strings.Join(diff, "\n"))
			}
		})
	}
}

func TestRollbackRefusesLiveRuns(t *testing.T) {
	o, _ := upgradeHome(t)
	shellLayout(t, o)
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	dir := putRun(t, o.Home, nil)
	holdLock(t, filepath.Join(dir, "live"))
	before := treeOf(t, o.UserHome, o.noise()[:3]...)
	o.Rollback = true
	err := o.apply(t.Context())
	if err == nil || !strings.Contains(err.Error(), "live run") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("got %v", err)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
		t.Fatalf("changed:\n%s", strings.Join(diff, "\n"))
	}
}

// Without an upgrade backup, --rollback is install.sh --rollback: the
// previous program installs itself with the same flags.
func TestRollbackWithoutABackupRunsThePreviousProgram(t *testing.T) {
	o, out := upgradeHome(t)
	o.Rollback = true
	if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "no previous native program") {
		t.Fatalf("got %v", err)
	}
	ran := filepath.Join(o.UserHome, "ran")
	statusPut(t, o.Executable+".previous", "#!/bin/sh\necho \"$*\" > '"+ran+"'\n")
	if err := os.Chmod(o.Executable+".previous", 0700); err != nil {
		t.Fatal(err)
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := statusRead(t, ran); got != "install --global --harness=claude --no-agent-skills --no-oracles\n" {
		t.Errorf("ran with %q", got)
	}
}

// ── the backup's limits ─────────────────────────────────────────────────────

func TestBackupRefusesWhatItMustNotTouch(t *testing.T) {
	o, _ := upgradeHome(t)
	shellLayout(t, o)
	statusPut(t, filepath.Join(o.ClaudeDir, "projects/x/history.jsonl"), "mine")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(o.UserHome, "linked")); err != nil {
		t.Fatal(err)
	}
	b, err := newBackup(o.upgradeEnv(nil, false), "upgrade-20260101T000000Z-from-v0.29.0")
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	for _, path := range []string{
		filepath.Join(outside, "x"), "/etc/hosts", filepath.Join(o.Home, "talos.pipeline.json"),
		filepath.Join(o.Home, "run-control/x"), filepath.Join(o.Home, backupsDir, "x"), o.ClaudeDir, o.Home,
		filepath.Join(o.UserHome, "linked/file"), o.UserHome + "/a/../b", "relative/path",
	} {
		if err := b.save(path); err == nil {
			t.Errorf("saved %s", path)
		}
	}
	if len(b.entries) != 0 {
		t.Errorf("recorded %v", b.entries)
	}
	// A cut-off last line is an append that did not finish.
	if err := b.save(filepath.Join(o.ClaudeDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(b.dir, manifestName), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"path":"/half`)
	f.Close()
	entries, err := readManifest(b.dir)
	if err != nil || len(entries) != 1 || entries[0].Kind != "absent" {
		t.Fatalf("%v %v", entries, err)
	}
}

// The service step saves each v0.29.0 script, removes it, then saves and
// removes the emptied scripts directory: the manifest lists the files before
// their directory, and a restore must still put both back.
func TestRestoreRecreatesADirectorySavedAfterItsFiles(t *testing.T) {
	o, _ := upgradeHome(t)
	shellLayout(t, o)
	dir := filepath.Join(o.Home, "scripts")
	names, err := os.ReadDir(dir)
	if err != nil || len(names) == 0 {
		t.Fatalf("no scripts in the layout: %v", err)
	}
	before := map[string][]byte{}
	b, err := newBackup(o.upgradeEnv(nil, false), "upgrade-20260101T000000Z-from-v0.29.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		path := filepath.Join(dir, n.Name())
		if n.IsDir() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = data
		if err := b.save(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.save(dir); err != nil { // the emptied directory: recorded after its files
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	b.close()
	if _, err := restoreBackup(b.dir); err != nil {
		t.Fatal(err)
	}
	for path, data := range before {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(data) {
			t.Errorf("%s not restored: %v", path, err)
		}
	}
}

// ── the command line ────────────────────────────────────────────────────────

func TestInstallUpgradeFlags(t *testing.T) {
	o, _ := upgradeHome(t)
	shellLayout(t, o)
	before := treeOf(t, o.UserHome, o.noise()[:3]...)
	var out, diag bytes.Buffer
	refresh := func(context.Context, string) error { t.Error("the dashboard was restarted"); return nil }
	if code := Run(t.Context(), []string{"--global", "--dry-run", "--harness", "claude", "--no-oracles", "--no-agent-skills"}, &out, &diag, refresh); code != 0 {
		t.Fatalf("exit %d: %s%s", code, &out, &diag)
	}
	if !strings.Contains(out.String(), "Nothing was written.") {
		t.Errorf("no plan:\n%s", &out)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()[:3]...)); len(diff) > 0 {
		t.Fatalf("--dry-run wrote:\n%s", strings.Join(diff, "\n"))
	}
	for _, args := range [][]string{{"--dry-run"}, {"--rollback", "--statusline-undo"}, {"--global", "--dry-run", "--statusline-undo"}} {
		if _, err := parse(args, io.Discard, io.Discard); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
	if o, err := parse([]string{"--rollback", "--dry-run"}, io.Discard, io.Discard); err != nil || !o.Global || !o.Rollback || !o.DryRun {
		t.Errorf("--rollback --dry-run: %+v %v", o, err)
	}
	if got, _ := json.Marshal(backupEntry{Path: "/x", Kind: "absent"}); string(got) != `{"path":"/x","kind":"absent"}` {
		t.Errorf("manifest entry: %s", got)
	}
}

// The service step points services at bin/talos and restarts them, so the
// native program must already be there when it runs.
func TestUpgradeSwitchesBeforeTheServiceStep(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	migrate := fakeServices(unit, nil)
	serviceStep = func(ctx context.Context, env UpgradeEnv) (ServiceReport, error) {
		if !env.DryRun {
			if native, err := nativeProgram(env.Executable); err != nil || !native {
				t.Errorf("the service step ran before %s was the native program: %v", env.Executable, err)
			}
		}
		return migrate(ctx, env)
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A restore that ends an interrupted upgrade reloads what it put back, as a
// failed upgrade and a rollback do.
func TestInterruptedUpgradeReloadsRestoredServices(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	o.GOOS = "linux"
	unit := filepath.Join(o.UserHome, ".config/systemd/user/talos-ui.service")
	statusPut(t, unit, "v0.29.0 unit\n")
	serviceStep = fakeServices(unit, nil)
	upgradeCrash = func(s string) bool { return s == stepServices }
	if err := o.apply(t.Context()); !errors.Is(err, errCrashed) {
		t.Fatalf("got %v", err)
	}
	upgradeCrash = nil
	var calls []string
	o.RunService = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" && args[1] == "show" {
			return systemdUnitInfo(unit), nil
		}
		calls = append(calls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	out.Reset()
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The install restores the v0.29.0 unit, then upgrades again.
	if !strings.Contains(out.String(), "Restored "+o.Home) {
		t.Errorf("the interrupted upgrade was not restored:\n%s", out)
	}
	if want := []string{"systemctl --user daemon-reload", "systemctl --user try-restart talos-ui.service"}; !slices.Equal(calls[:min(2, len(calls))], want) {
		t.Errorf("the restore ran %q, want %q first", calls, want)
	}
}

// An upgrade that kept a service for later says to run it again; on the now
// native home install --global does that, with its own backup, and a repeat
// after it changes nothing. A rollback then restores both backups, newest
// first, so it reaches the v0.29.0 install, also for a script that only the
// second run removed; a second rollback does the same.
func TestUpgradeAgainMigratesWhatTheLastUpgradeKept(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	statusPut(t, unit, "v0.29.0 unit\n")
	before := treeOf(t, o.UserHome, o.noise()...)
	script := filepath.Join(o.Home, "scripts/talos.sh")
	serviceStep = func(_ context.Context, env UpgradeEnv) (ServiceReport, error) {
		return ServiceReport{Manual: []string{unit + ": kept for now"}}, nil
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := len(backups(t, o, "upgrade-")); got != 1 {
		t.Fatalf("%d upgrade backups after the first upgrade", got)
	}
	migrate := fakeServices(unit, nil)
	serviceStep = func(ctx context.Context, env UpgradeEnv) (ServiceReport, error) {
		report, err := migrate(ctx, env)
		if err == nil && !env.DryRun {
			if err := env.Backup(script); err != nil {
				return report, err
			}
			if err := os.Remove(script); err != nil {
				return report, err
			}
			report.Removed = append(report.Removed, script)
		}
		return report, err
	}
	out.Reset()
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Finishing the upgrade of "+o.Home) || !strings.Contains(statusRead(t, unit), o.Executable) {
		t.Fatalf("the second install did not migrate what the first kept:\n%s", out)
	}
	if got := len(backups(t, o, "upgrade-")); got != 2 {
		t.Errorf("%d upgrade backups after the second upgrade, want 2", got)
	}
	out.Reset()
	if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "Already up to date: nothing was changed.") {
		t.Errorf("a repeat after the second upgrade: %v\n%s", err, out)
	}
	if got := len(backups(t, o, "upgrade-")); got != 2 {
		t.Errorf("%d upgrade backups after a repeat, want 2", got)
	}
	o.Rollback = true
	for i := 1; i <= 2; i++ {
		out.Reset()
		if err := o.apply(t.Context()); err != nil {
			t.Fatalf("rollback %d: %v\n%s", i, err, out)
		}
		if diff := treeDiff(before, treeOf(t, o.UserHome, o.noise()...)); len(diff) > 0 {
			t.Fatalf("rollback %d did not reach the v0.29.0 install:\n%s\n%s", i, strings.Join(diff, "\n"), out)
		}
	}
}

// A kill inside the service step, after the switch and before the journal's
// switched step, is restored byte for byte by the next install, bin/talos
// included, and that install then upgrades.
func TestUpgradeKilledInTheServiceStepRestores(t *testing.T) {
	o, out := upgradeHome(t)
	v029Install(t, o)
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents/com.talos.ui.plist")
	statusPut(t, unit, "v0.29.0 unit\n")
	before := treeOf(t, o.UserHome, o.noise()...)
	migrate := fakeServices(unit, nil)
	serviceStep = func(ctx context.Context, env UpgradeEnv) (ServiceReport, error) {
		report, err := migrate(ctx, env)
		if err == nil && !env.DryRun {
			if native, nerr := nativeProgram(env.Executable); nerr != nil || !native {
				t.Errorf("not yet switched when the service step ran: %v", nerr)
			}
			return report, errCrashed // half done: the unit is rewritten
		}
		return report, err
	}
	if err := o.apply(t.Context()); !errors.Is(err, errCrashed) {
		t.Fatalf("got %v\n%s", err, out)
	}
	if state, err := detectHome(o.Home); err != nil || state != homeInterrupted {
		t.Fatalf("after the kill: %v %v", state, err)
	}
	// Restore only: a crash at the begin step stops the next upgrade at once.
	upgradeCrash = func(s string) bool { return s == stepBegin }
	out.Reset()
	if err := o.apply(t.Context()); !errors.Is(err, errCrashed) || !strings.Contains(out.String(), "Restored "+o.Home) {
		t.Fatalf("the next install did not restore first: %v\n%s", err, out)
	}
	if diff := treeDiff(before, treeOf(t, o.UserHome, append(o.noise(), filepath.Join(o.Home, journalName))...)); len(diff) > 0 {
		t.Fatalf("the restore is not byte for byte:\n%s", strings.Join(diff, "\n"))
	}
}
