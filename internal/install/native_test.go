package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An update keeps the program it replaces beside the new one; a rebuild of the
// same source is no update, so it cannot overwrite that copy.
func TestReplacedProgramStaysForRollback(t *testing.T) {
	home := t.TempDir()
	o := Options{Home: home, Executable: filepath.Join(home, "bin", "talos")}
	prev := o.Executable + ".previous"
	statusPut(t, o.Executable, "#!/bin/sh\necho old\n")
	if err := o.binary(); err != nil {
		t.Fatal(err)
	}
	self := digestOf(t, mustExecutable(t))
	if got := digestOf(t, o.Executable); got != self {
		t.Fatalf("the update did not publish the running program")
	}
	if got := statusRead(t, prev); got != "#!/bin/sh\necho old\n" {
		t.Fatalf("talos.previous = %q, want the replaced program", got)
	}
	// The same build again: nothing moves.
	if err := o.binary(); err != nil {
		t.Fatal(err)
	}
	if got := statusRead(t, prev); got != "#!/bin/sh\necho old\n" {
		t.Fatalf("a rebuild of the same source replaced talos.previous with %q", got)
	}
	// Another version is replaced in turn, and becomes the previous one.
	statusPut(t, o.Executable, "#!/bin/sh\necho newer\n")
	if err := o.binary(); err != nil {
		t.Fatal(err)
	}
	if got := statusRead(t, prev); got != "#!/bin/sh\necho newer\n" {
		t.Fatalf("talos.previous = %q, want the program this update replaced", got)
	}
	if got := digestOf(t, o.Executable); got != self {
		t.Fatalf("the second update did not publish the running program")
	}
}

func TestReplacedProgramRefusesForeignPrevious(t *testing.T) {
	home := t.TempDir()
	o := Options{Home: home, Executable: filepath.Join(home, "bin", "talos")}
	statusPut(t, o.Executable, "old")
	elsewhere := filepath.Join(home, "elsewhere")
	statusPut(t, elsewhere, "keep")
	if err := os.Symlink(elsewhere, o.Executable+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := o.binary(); err == nil || !strings.Contains(err.Error(), "refusing to replace") {
		t.Fatalf("binary() = %v, want a refusal", err)
	}
	if statusRead(t, o.Executable) != "old" || statusRead(t, elsewhere) != "keep" {
		t.Fatal("a refused update changed a file")
	}
	// --no-overwrite leaves an existing program, so there is nothing to keep.
	home = t.TempDir()
	o = Options{Home: home, Executable: filepath.Join(home, "bin", "talos"), NoOverwrite: true}
	statusPut(t, o.Executable, "old")
	if err := o.binary(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.Executable + ".previous"); !errors.Is(err, os.ErrNotExist) || statusRead(t, o.Executable) != "old" {
		t.Fatalf("--no-overwrite replaced the program or kept a copy: %v", err)
	}
}

type scriptHome struct {
	root, home, tools string
	env               []string
}

// A sandbox for install.sh: its own homes, stand-ins for every program that
// could reach a host, an agent or a service manager, and a PATH that holds
// only what the bootstrap needs, plus Go when the case builds.
func newScriptHome(t *testing.T, withGo bool) scriptHome {
	t.Helper()
	root := t.TempDir()
	s := scriptHome{root: root, home: filepath.Join(root, ".talos"), tools: filepath.Join(root, "tools")}
	stand := filepath.Join(root, "stand-ins")
	for _, name := range []string{"claude", "gh", "glab", "az", "curl", "npx", "npm", "git", "systemctl", "launchctl", "open", "xdg-open"} {
		statusPut(t, filepath.Join(stand, name), "#!/bin/sh\necho \"$0 $*\" >> '"+filepath.Join(root, "started")+"'\nexit 97\n")
		if err := os.Chmod(filepath.Join(stand, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// git answers as outside any work tree, as for an unpacked source archive:
	// install.sh asks only whether $SRC is one, and stamps no revision. Any
	// other git call is still a start the test refuses.
	statusPut(t, filepath.Join(stand, "git"), "#!/bin/sh\ncase \"$*\" in *' rev-parse --show-toplevel') echo 'fatal: not a git repository' >&2; exit 128 ;; esac\n"+
		"echo \"$0 $*\" >> '"+filepath.Join(root, "started")+"'\nexit 97\n")
	if err := os.MkdirAll(s.tools, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sed", "dirname", "mktemp", "rm", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(s.tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	path := stand + ":" + s.tools
	var goEnv []string
	if withGo {
		gobin, err := exec.LookPath("go")
		if err != nil {
			t.Skip("no Go toolchain on PATH")
		}
		cache, err := exec.Command(gobin, "env", "GOCACHE").Output()
		if err != nil {
			t.Fatal(err)
		}
		path += ":" + filepath.Dir(gobin)
		goEnv = []string{"GOCACHE=" + strings.TrimSpace(string(cache)), "GOPATH=" + filepath.Join(root, "go"), "GOENV=off", "GOFLAGS=", "GOTOOLCHAIN=local"}
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	s.env = append([]string{"HOME=" + root, "TALOS_HOME=" + s.home, "CLAUDE_CONFIG_DIR=" + filepath.Join(root, ".claude"),
		"TALOS_AGENTS_HOME=" + filepath.Join(root, ".agents"), "PATH=" + path, "TMPDIR=" + filepath.Join(root, "tmp"), "LC_ALL=C"}, goEnv...)
	return s
}

func (s scriptHome) run(t *testing.T, extra []string, args ...string) (string, int) {
	t.Helper()
	script, err := filepath.Abs("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{script}, args...)...)
	cmd.Dir = s.root
	cmd.Env = append(append([]string{}, s.env...), extra...)
	raw, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(raw), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), 0
}

func (s scriptHome) noneStarted(t *testing.T) {
	t.Helper()
	if raw, err := os.ReadFile(filepath.Join(s.root, "started")); err == nil {
		t.Fatalf("the installer started outside programs:\n%s", raw)
	}
}

var nativeFlags = []string{"--harness", "codex", "--no-oracles", "--no-agent-skills", "--no-statusline"}

// A new install and an update both build the checkout and run its installer:
// settings, the scripts of an earlier install and the replaced program stay;
// a rebuild is no new version; --rollback runs the previous program's own
// installer with the same flags, without a build.
func TestInstallScriptUpdatesToNative(t *testing.T) {
	s := newScriptHome(t, true)
	settings := `{"agents":{"model":"keep-me"},"_note":"the user's own"}`
	statusPut(t, filepath.Join(s.home, "talos.pipeline.json"), settings)
	statusPut(t, filepath.Join(s.home, "scripts", "pipeline-agent.sh"), "#!/bin/bash\necho live job\n")
	old := "#!/bin/sh\necho \"$*\" >> '" + filepath.Join(s.root, "rolled-back") + "'\n"
	program := filepath.Join(s.home, "bin", "talos")
	statusPut(t, program, old)
	if err := os.Chmod(program, 0700); err != nil {
		t.Fatal(err)
	}

	out, rc := s.run(t, nil, append([]string{"--global"}, nativeFlags...)...)
	if rc != 0 || !strings.Contains(out, "Building Talos from") || !strings.Contains(out, "Talos executable: "+program) {
		t.Fatalf("install.sh --global = %d\n%s", rc, out)
	}
	version, err := exec.Command(program, "version").Output()
	if err != nil || string(version) != "Talos Go development build (revision unknown)\n" {
		t.Fatalf("installed program from an unversioned source: %q %v", version, err)
	}
	if got := statusRead(t, program+".previous"); got != old {
		t.Fatalf("talos.previous = %q, want the replaced program", got)
	}
	if got := statusRead(t, filepath.Join(s.home, "talos.pipeline.json")); got != settings {
		t.Fatalf("the update rewrote the user settings: %q", got)
	}
	if got := statusRead(t, filepath.Join(s.home, "scripts", "pipeline-agent.sh")); got != "#!/bin/bash\necho live job\n" {
		t.Fatalf("the update changed the shell scripts: %q", got)
	}
	if !strings.Contains(out, "shell scripts in") {
		t.Fatalf("no notice about the remaining shell scripts:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(s.home, "skills", "setup", "SKILL.md")); err != nil {
		t.Fatalf("no playbooks: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(s.root, "tmp"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("the build left files in TMPDIR: %v %v", entries, err)
	}

	// The same checkout again: the program and its previous copy stay.
	before := digestOf(t, program)
	if out, rc := s.run(t, nil, append([]string{"--global"}, nativeFlags...)...); rc != 0 {
		t.Fatalf("second install.sh --global = %d\n%s", rc, out)
	}
	if digestOf(t, program) != before || statusRead(t, program+".previous") != old {
		t.Fatal("a rebuild of the same source moved the program or its previous copy")
	}

	// --rollback runs talos.previous, adding --global when it is missing.
	out, rc = s.run(t, []string{"PATH=" + filepath.Join(s.root, "stand-ins") + ":" + s.tools}, append([]string{"--rollback"}, nativeFlags...)...)
	if rc != 0 || !strings.Contains(out, "Rolling back to") {
		t.Fatalf("install.sh --rollback = %d\n%s", rc, out)
	}
	if got := statusRead(t, filepath.Join(s.root, "rolled-back")); got != "install --global "+strings.Join(nativeFlags, " ")+"\n" {
		t.Fatalf("talos.previous ran with %q", got)
	}
	s.noneStarted(t)
}

// Installed from a Git checkout, the program names that checkout's commit and
// whether it had changes, as git reads them; the build stays CGO-free.
func TestInstallScriptStampsTheCheckoutRevision(t *testing.T) {
	s := newScriptHome(t, true)
	gitbin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	if err := os.Remove(filepath.Join(s.root, "stand-ins", "git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitbin, filepath.Join(s.tools, "git")); err != nil {
		t.Fatal(err)
	}
	src, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	read := func(args ...string) string {
		out, err := exec.Command(gitbin, append([]string{"--no-optional-locks", "-C", src}, args...)...).Output()
		if err != nil {
			t.Skipf("the source is not a readable Git checkout: %v", err)
		}
		return string(out)
	}
	rev := strings.TrimSpace(read("rev-parse", "HEAD"))
	want := "Talos Go development build " + rev[:12]
	if read("status", "--porcelain", "--untracked-files=normal") != "" {
		want += "+dirty"
	}
	if out, rc := s.run(t, nil, append([]string{"--global"}, nativeFlags...)...); rc != 0 {
		t.Fatalf("install.sh --global = %d\n%s", rc, out)
	}
	program := filepath.Join(s.home, "bin", "talos")
	version, err := exec.Command(program, "version").Output()
	if err != nil || string(version) != want+"\n" {
		t.Fatalf("installed program: %q %v, want %q", version, err, want)
	}
	info, err := exec.Command(filepath.Join(filepath.Dir(mustGo(t)), "go"), "version", "-m", program).Output()
	// -buildvcs=false: the revision comes from the stamp, never from Go's own VCS read.
	if err != nil || !strings.Contains(string(info), "CGO_ENABLED=0") || !strings.Contains(string(info), "-trimpath=true") || strings.Contains(string(info), "vcs.revision") {
		t.Fatalf("not the reproducible no-cgo build: %v\n%s", err, info)
	}
	s.noneStarted(t)
}

func mustGo(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no Go toolchain")
	}
	return gobin
}

// The installer stamps a release only for a clean checkout whose HEAD is
// exactly a vX.Y.Z tag; the stand-in program prints what it was stamped with.
func TestInstallScriptStampsTaggedRelease(t *testing.T) {
	mustGo(t)
	gitbin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	script, err := filepath.Abs("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.ReadFile("../buildinfo/buildinfo.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tag string
		dirty     bool
		want      string
	}{
		{"AC6 clean checkout at a release tag", "v9.8.7", false, "Talos v9.8.7 ("},
		{"AC6 untagged checkout", "", false, "Talos Go development build "},
		{"AC6 dirty checkout at a release tag", "v9.8.7", true, "Talos Go development build "},
		{"AC6 checkout at a prerelease tag", "v9.8.7-rc.1", false, "Talos Go development build "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScriptHome(t, true)
			if err := os.Remove(filepath.Join(s.root, "stand-ins", "git")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(gitbin, filepath.Join(s.root, "stand-ins", "git")); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(s.root, "src")
			statusPut(t, filepath.Join(src, "go.mod"), "module github.com/benmarte/talos\n\ngo 1.24\n")
			statusPut(t, filepath.Join(src, "install.sh"), statusRead(t, script))
			statusPut(t, filepath.Join(src, "internal", "buildinfo", "buildinfo.go"), string(info))
			statusPut(t, filepath.Join(src, "cmd", "talos", "main.go"), "package main\n\nimport (\n\t\"fmt\"\n\n\t\"github.com/benmarte/talos/internal/buildinfo\"\n)\n\nfunc main() { fmt.Println(buildinfo.Version()) }\n")
			for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "x"}} {
				if out, err := exec.Command(gitbin, append([]string{"-C", src}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			if tc.tag != "" {
				if out, err := exec.Command(gitbin, "-C", src, "tag", tc.tag).CombinedOutput(); err != nil {
					t.Fatalf("git tag: %v\n%s", err, out)
				}
			}
			if tc.dirty {
				statusPut(t, filepath.Join(src, "stray"), "x")
			}
			cmd := exec.CommandContext(t.Context(), "/bin/bash", filepath.Join(src, "install.sh"), "--global")
			cmd.Dir, cmd.Env = s.root, s.env
			out, _ := cmd.CombinedOutput()
			if !strings.Contains(string(out), tc.want) || (tc.tag == "v9.8.7" && !tc.dirty && !strings.Contains(string(out), "Talos v9.8.7 (")) {
				t.Errorf("installer output lacks %q:\n%s", tc.want, out)
			}
			if strings.HasPrefix(tc.want, "Talos Go") && strings.Contains(string(out), "Talos v9") {
				t.Errorf("a release was stamped:\n%s", out)
			}
		})
	}
}

// A project install writes the project files and publishes no program.
func TestInstallScriptProjectSetup(t *testing.T) {
	s := newScriptHome(t, true)
	repo := filepath.Join(s.root, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	out, rc := s.run(t, nil, repo, "--no-agents-md", "--no-oracles", "--no-agent-skills")
	if rc != 0 {
		t.Fatalf("install.sh <repo> = %d\n%s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "talos.pipeline.schema.json")); err != nil {
		t.Fatalf("no schema in the project: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.home, "bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a project install published a program: %v", err)
	}
	s.noneStarted(t)
}

// Without a usable toolchain, or with nothing to roll back to, nothing is
// written and the message names the way forward. There is no shell installer
// to fall back to: a TALOS_INSTALLER left in the environment from v0.29.0
// changes nothing, and no message names one.
func TestInstallScriptFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		goSh  string
		extra []string
		args  []string
		want  string
	}{
		{name: "no go", want: "install Go 1.24.0 or newer"},
		{name: "old go", goSh: "#!/bin/sh\n[ \"$1\" = version ] && { echo go version go1.20 test; exit 0; }\necho 'go: go.mod requires go >= 1.24.0 (running go 1.20; GOTOOLCHAIN=local)' >&2\nexit 1\n", want: "the build failed (it needs Go 1.24.0 or newer); nothing was installed"},
		{name: "no previous", args: []string{"--rollback"}, want: "no previous native program"},
		{name: "leftover shell installer switch", extra: []string{"TALOS_INSTALLER=bash"}, want: "install Go 1.24.0 or newer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScriptHome(t, false)
			if c.goSh != "" {
				statusPut(t, filepath.Join(s.tools, "go"), c.goSh)
				if err := os.Chmod(filepath.Join(s.tools, "go"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			args := c.args
			if args == nil {
				args = append([]string{"--global"}, nativeFlags...)
			}
			out, rc := s.run(t, c.extra, args...)
			if rc != 1 || !strings.Contains(out, c.want) {
				t.Fatalf("install.sh = %d, want 1 with %q\n%s", rc, c.want, out)
			}
			if _, err := os.Lstat(s.home); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed install wrote %s: %v", s.home, err)
			}
			if strings.Contains(out, "TALOS_INSTALLER") || strings.Contains(out, "shell installer") {
				t.Fatalf("the message points at the removed shell installer:\n%s", out)
			}
			s.noneStarted(t)
		})
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func digestOf(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
