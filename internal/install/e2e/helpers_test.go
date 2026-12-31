package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/release029"
)

const priorTag = release029.Tag

var (
	repoDir   string // the checkout under test
	sharedDir string // per-test-binary scratch for built binaries

	realTalos     string // the real user's ~/.talos, which no test may touch
	realTalosSeen string
)

func TestMain(m *testing.M) {
	os.Exit(testMain(m))
}

func testMain(m *testing.M) int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	for repoDir = dir; ; repoDir = filepath.Dir(repoDir) {
		if _, err := os.Stat(filepath.Join(repoDir, "go.mod")); err == nil {
			break
		}
		if repoDir == filepath.Dir(repoDir) {
			fmt.Fprintln(os.Stderr, "e2e: no go.mod above", dir)
			return 1
		}
	}
	if sharedDir, err = os.MkdirTemp("", "talos-e2e-"); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer os.RemoveAll(sharedDir)

	// The guard that no test reached the real home: record ~/.talos now and
	// compare when the last test is done.
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		realTalos = filepath.Join(u.HomeDir, ".talos")
		realTalosSeen = stamp(realTalos)
	}
	code := m.Run()
	if realTalos != "" && stamp(realTalos) != realTalosSeen {
		fmt.Fprintf(os.Stderr, "e2e: ISOLATION BREACH: %s changed during the run (%s -> %s)\n", realTalos, realTalosSeen, stamp(realTalos))
		return 1
	}
	return code
}

// stamp names the state of a path by its existence and mtime.
func stamp(path string) string {
	st, err := os.Lstat(path)
	if err != nil {
		return "absent"
	}
	return st.ModTime().UTC().Format(time.RFC3339Nano)
}

// --- the binaries ---------------------------------------------------------

var (
	buildMu sync.Mutex
	builds  = map[string]string{}
)

// nativeBinary builds cmd/talos once per variant and returns its path. A
// variant other than "" changes the build id, so the bytes differ from the
// plain build the way an updated release differs from the one it replaces.
func nativeBinary(t *testing.T, variant string) string {
	t.Helper()
	buildMu.Lock()
	defer buildMu.Unlock()
	if path, ok := builds[variant]; ok {
		return path
	}
	dir := filepath.Join(sharedDir, "bin-"+variant)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "talos")
	args := []string{"build", "-trimpath"}
	// testHooks=on lets TALOS_UPGRADE_FAIL_AT and TALOS_UPGRADE_GOOS act; a
	// release build ignores them (internal/install/upgrade_testhooks.go).
	ldflags := "-X github.com/benmarte/talos/internal/install.testHooks=on"
	if variant != "" {
		ldflags += " -buildid=e2e-" + variant
	}
	args = append(args, "-ldflags="+ldflags)
	args = append(args, "-o", path, "./cmd/talos")
	cmd := exec.Command("go", args...)
	cmd.Dir = repoDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/talos: %v\n%s", err, out)
	}
	builds[variant] = path
	return path
}

// Keep the fixture private to the test. An unreadable release must fail
// qualification rather than silently skipping every migration case.
func v029Tree(t *testing.T) string {
	t.Helper()
	return release029.Tree(t)
}

// --- the sandbox ----------------------------------------------------------

// sandbox is one private world: a home, a Talos home, a Claude directory, XDG
// directories, fake service managers and the log they write.
type sandbox struct {
	t      *testing.T
	Root   string // t.TempDir(), symlinks resolved
	Home   string // HOME; also the root every snapshot is taken from
	Talos  string // TALOS_HOME
	Claude string // CLAUDE_CONFIG_DIR
	Bin    string // fake launchctl, systemctl, crontab, first on PATH
	Log    string // one line per fake service-manager call
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{t: t, Root: root}
	s.Home = filepath.Join(root, "home")
	s.Talos = filepath.Join(s.Home, ".talos")
	s.Claude = filepath.Join(s.Home, ".claude")
	s.Bin = filepath.Join(root, "fakebin")
	s.Log = filepath.Join(root, "service-calls.log")
	for _, dir := range []string{s.Home, s.Bin, filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"launchctl", "systemctl", "crontab"} {
		script := "#!/bin/sh\nprintf '%s\\n' \"" + name + " $*\" >> \"$E2E_SERVICE_LOG\"\n"
		if name == "launchctl" {
			// Like launchd: print finds a job only while it is loaded, which
			// bootstrap starts and bootout ends. The upgrade waits for a
			// booted-out job to be gone before it loads the new plist.
			script += `jobs="$E2E_SERVICE_LOG.jobs"; mkdir -p "$jobs"
case "$1" in
print) if [ -e "$jobs/${2##*/}" ]; then printf 'job = {\n\tpath = %s\n}\n' "$(cat "$jobs/${2##*/}")"; exit 0; fi
       echo "Could not find service \"${2##*/}\" in domain" >&2; exit 113 ;;
bootstrap) label=$(basename "$3" .plist); printf '%s\n' "$3" > "$jobs/$label" ;;
bootout) rm -f "$jobs/${2##*/}" ;;
esac
`
		} else if name == "systemctl" {
			script += `if [ "$1 $2" = "--user show" ]; then
    unit="$XDG_CONFIG_HOME/systemd/user/$5"
    [ -f "$unit" ] || { echo 'LoadState=not-found'; exit 4; }
    printf 'LoadState=loaded\nFragmentPath=%s\nDropInPaths=\n' "$unit"
fi
`
		}
		script += "exit 0\n"
		if err := os.WriteFile(filepath.Join(s.Bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Offline: both installers fetch third-party content (npm pack, git
	// clone). Those tools fail at once, as on a machine with no network, and
	// the installers report and skip them. git itself still works locally.
	for _, name := range []string{"npm", "npx", "curl", "wget"} {
		script := "#!/bin/sh\necho \"" + name + ": offline (e2e sandbox)\" >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(s.Bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if realGit, err := exec.LookPath("git"); err == nil {
		script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in clone|fetch|pull|push|ls-remote) echo \"git $a: offline (e2e sandbox)\" >&2; exit 1;; esac; done\nexec " + shQuote(realGit) + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(s.Bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(s.Log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.guard()
	before := stamp(realTalos)
	t.Cleanup(func() {
		if realTalos != "" && stamp(realTalos) != before {
			t.Errorf("ISOLATION BREACH: real %s changed during %s", realTalos, t.Name())
		}
	})
	return s
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// sandboxVars are the variables that name directories, and so must all stay
// inside the sandbox.
func (s *sandbox) sandboxVars() []string {
	return []string{
		"HOME=" + s.Home,
		"TALOS_HOME=" + s.Talos,
		"CLAUDE_CONFIG_DIR=" + s.Claude,
		"XDG_CONFIG_HOME=" + filepath.Join(s.Home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(s.Home, ".local/share"),
		"XDG_STATE_HOME=" + filepath.Join(s.Home, ".local/state"),
		"XDG_CACHE_HOME=" + filepath.Join(s.Home, ".cache"),
		"XDG_RUNTIME_DIR=" + filepath.Join(s.Root, "run"),
		"TMPDIR=" + filepath.Join(s.Root, "tmp"),
	}
}

// guard fails the test if a directory variable resolves outside the sandbox.
func (s *sandbox) guard() {
	s.t.Helper()
	for _, kv := range s.sandboxVars() {
		name, value, _ := strings.Cut(kv, "=")
		if err := within(s.Root, value); err != nil {
			s.t.Fatalf("ISOLATION: %s=%s: %v", name, value, err)
		}
	}
}

// within reports whether path, with the symlinks of its existing part
// resolved, is root or below it.
func within(root, path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not absolute")
	}
	resolved := filepath.Clean(path)
	for probe := resolved; ; probe = filepath.Dir(probe) {
		if real, err := filepath.EvalSymlinks(probe); err == nil {
			rel, _ := filepath.Rel(probe, resolved)
			resolved = filepath.Join(real, rel)
			break
		}
		if probe == filepath.Dir(probe) {
			break
		}
	}
	if resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return fmt.Errorf("resolves to %s, outside %s", resolved, root)
	}
	return nil
}

// Env is the whole environment of a child: nothing is inherited except PATH
// (with the fakes first), so no real home, token or TALOS_* variable leaks in.
func (s *sandbox) Env(extra ...string) []string {
	s.guard()
	env := []string{
		"PATH=" + s.Bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"E2E_SERVICE_LOG=" + s.Log,
		"LANG=C", "LC_ALL=C", "TERM=dumb",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GOPROXY=off",
	}
	env = append(env, s.sandboxVars()...)
	return append(env, extra...)
}

type result struct {
	Code           int
	Stdout, Stderr string
}

func (r result) Out() string { return r.Stdout + r.Stderr }

// Run runs a child in dir with the sandbox environment and never fails on a
// non-zero exit: the caller states what it expects.
func (s *sandbox) Run(dir string, extra []string, name string, args ...string) result {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = s.Env(extra...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.Code = exit.ExitCode()
	default:
		s.t.Fatalf("running %s: %v", name, err)
	}
	return res
}

// Native runs `talos <args>` with the given program.
func (s *sandbox) Native(bin string, extra []string, args ...string) result {
	s.t.Helper()
	return s.Run(s.Home, extra, bin, args...)
}

// OldInstall runs the v0.29.0 tree's own install.sh --global, which is how a
// real v0.29.0 install came to be.
func (s *sandbox) OldInstall(tree string) {
	s.t.Helper()
	res := s.Run(tree, nil, "bash", filepath.Join(tree, "install.sh"), "--global")
	if res.Code != 0 {
		s.t.Fatalf("the %s installer failed (%d):\n%s", priorTag, res.Code, res.Out())
	}
}

// Calls returns the service-manager calls the fakes recorded.
func (s *sandbox) Calls() []string {
	data, err := os.ReadFile(s.Log)
	if err != nil {
		s.t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

// Write creates a file (and its parents) under the home, relative to it.
func (s *sandbox) Write(rel, text string, mode fs.FileMode) string {
	s.t.Helper()
	path := filepath.Join(s.Home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		s.t.Fatal(err)
	}
	return path
}

// Read returns a file under the home, relative to it.
func (s *sandbox) Read(rel string) string {
	s.t.Helper()
	data, err := os.ReadFile(filepath.Join(s.Home, rel))
	if err != nil {
		s.t.Fatal(err)
	}
	return string(data)
}

// Snap snapshots the sandbox home. Backups are Talos's own output, so they are
// left out unless the test asks for them.
func (s *sandbox) Snap(keepBackups ...bool) snapshot {
	s.t.Helper()
	skip := []string{filepath.Join(".talos", "backups")}
	if len(keepBackups) > 0 && keepBackups[0] {
		skip = nil
	}
	return takeSnapshot(s.t, s.Home, skip...)
}

// --- the snapshot ---------------------------------------------------------

// entry is what "unchanged" means for one path: its kind, permission bits,
// content hash, and link target. Times are deliberately not part of it.
type entry struct {
	Kind string // "file", "dir", "link", "other"
	Mode fs.FileMode
	SHA  string // files only
	Link string // links only
}

func (e entry) String() string {
	switch e.Kind {
	case "file":
		return fmt.Sprintf("file %v sha256=%.12s", e.Mode, e.SHA)
	case "link":
		return "link -> " + e.Link
	}
	return fmt.Sprintf("%s %v", e.Kind, e.Mode)
}

type snapshot map[string]entry

// takeSnapshot records every path under root (without following symlinks),
// keyed by its slash-separated path relative to root. Subtrees named in skip
// (relative to root) are left out.
func takeSnapshot(t *testing.T, root string, skip ...string) snapshot {
	t.Helper()
	snap := snapshot{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		for _, s := range skip {
			if rel == s || strings.HasPrefix(rel, s+string(filepath.Separator)) {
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
		e := entry{Mode: st.Mode().Perm() | st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)}
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			e.Kind, e.Mode = "link", 0
			e.Link, err = os.Readlink(path)
		case st.IsDir():
			e.Kind = "dir"
		case st.Mode().IsRegular():
			e.Kind = "file"
			var data []byte
			if data, err = os.ReadFile(path); err == nil {
				sum := sha256.Sum256(data)
				e.SHA = hex.EncodeToString(sum[:])
			}
		default:
			e.Kind = "other"
		}
		if err != nil {
			return err
		}
		snap[filepath.ToSlash(rel)] = e
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot of %s: %v", root, err)
	}
	return snap
}

// Diff lists every difference from other, one line per path, sorted.
func (a snapshot) Diff(b snapshot) []string {
	var out []string
	for path, x := range a {
		switch y, ok := b[path]; {
		case !ok:
			out = append(out, "removed: "+path+" ("+x.String()+")")
		case x != y:
			out = append(out, "changed: "+path+": "+x.String()+" => "+y.String())
		}
	}
	for path, y := range b {
		if _, ok := a[path]; !ok {
			out = append(out, "added: "+path+" ("+y.String()+")")
		}
	}
	sort.Strings(out)
	return out
}

// FilesOnly drops directories, for comparisons where an emptied directory the
// installer made is not a difference in anyone's content.
func (a snapshot) FilesOnly() snapshot {
	out := snapshot{}
	for path, e := range a {
		if e.Kind != "dir" {
			out[path] = e
		}
	}
	return out
}

// requireSame fails with the full list of differences.
func requireSame(t *testing.T, what string, before, after snapshot) {
	t.Helper()
	if diff := before.Diff(after); len(diff) > 0 {
		t.Fatalf("%s: %d paths differ:\n  %s", what, len(diff), strings.Join(limit(diff, 40), "\n  "))
	}
}

// requirePreserved checks that each path (relative to the home) is present in
// both snapshots with the same kind, mode, bytes and link target.
func requirePreserved(t *testing.T, before, after snapshot, paths []string) {
	t.Helper()
	var bad []string
	for _, p := range paths {
		b, ok := before[p]
		if !ok {
			t.Fatalf("test bug: %s is not in the before snapshot", p)
		}
		if a, ok := after[p]; !ok {
			bad = append(bad, "removed: "+p)
		} else if a != b {
			bad = append(bad, "changed: "+p+": "+b.String()+" => "+a.String())
		}
	}
	if len(bad) > 0 {
		t.Fatalf("%d of %d preserved paths were not preserved byte for byte:\n  %s", len(bad), len(paths), strings.Join(bad, "\n  "))
	}
}

func limit(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return append(lines[:n:n], fmt.Sprintf("... and %d more", len(lines)-n))
}

// --- the live run ---------------------------------------------------------

// holdLiveRun writes a run record the way the run driver does (see
// internal/control) and holds the lock its watcher holds for its whole life, so
// the run is provably live for as long as the test keeps it. Released at
// cleanup.
func (s *sandbox) holdLiveRun(id string) {
	s.t.Helper()
	dir := filepath.Join(s.Talos, "run-control", id)
	for _, d := range []string{filepath.Join(s.Talos, "run-control"), filepath.Join(s.Talos, "run-control", "active"), dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			s.t.Fatal(err)
		}
	}
	info := fmt.Sprintf(`{"id":%q,"slug":"e2e","worktree":%q,"owner":"e2e","pid":%d,"issue":1,"started":%d,"visible":false,"detached":false}`+"\n",
		id, filepath.Join(s.Home, "work"), os.Getpid(), time.Now().Unix())
	for name, text := range map[string]string{"info": info, "stage": "developer 1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.Talos, "run-control", "active", id), nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
	live, err := os.OpenFile(filepath.Join(dir, "live"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := syscall.Flock(int(live.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { live.Close() })
}

// leaveInterruptedRun writes a run record whose watcher is gone and which never
// wrote its end: unfinished work that someone has to resolve.
func (s *sandbox) leaveInterruptedRun(id string) {
	s.t.Helper()
	dir := filepath.Join(s.Talos, "run-control", id)
	for _, d := range []string{filepath.Join(s.Talos, "run-control"), filepath.Join(s.Talos, "run-control", "active"), dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			s.t.Fatal(err)
		}
	}
	info := fmt.Sprintf(`{"id":%q,"slug":"e2e","worktree":%q,"owner":"e2e","pid":2147483000,"issue":2,"started":%d,"visible":false,"detached":false}`+"\n",
		id, filepath.Join(s.Home, "work"), time.Now().Add(-time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(dir, "info"), []byte(info), 0o600); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "live"), nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Talos, "run-control", "active", id), nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// hostOS is the layout this machine really has.
var hostOS = runtime.GOOS
