package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// codesign stands in for /usr/bin/codesign. A file's signature is its last
// line, "#sig <adhoc|cert> <identifier>"; its code hash covers the rest and
// the identifier, so re-signing the same body gives the same program while
// the padding (like codesign's) depends on the signature it replaced.
func (m *uiTestManager) codesign(ctx context.Context, args ...string) (string, error) {
	m.t.Helper()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := args[len(args)-1]
	data, err := os.ReadFile(path)
	if err != nil {
		return path + ": No such file or directory", errors.New("exit status 1")
	}
	body, sig := data, ""
	if i := bytes.LastIndex(data, []byte("\n#sig ")); i >= 0 {
		body, sig = data[:i], string(data[i+6:])
	}
	fields := strings.Fields(sig)
	m.calls = append(m.calls, "codesign "+args[0])
	switch args[0] {
	case "--display":
		if len(fields) < 2 {
			return path + ": code object is not signed at all", errors.New("exit status 1")
		}
		sum := sha256.Sum256(append(append([]byte{}, body...), fields[1]...))
		text := "Identifier=" + fields[1] + "\nCDHash=" + hex.EncodeToString(sum[:20]) + "\n"
		if bytes.Contains(body, []byte("UNIVERSAL")) {
			text += "Format=Mach-O universal (x86_64 arm64)\n"
		}
		if fields[0] == "adhoc" {
			return text + "Signature=adhoc\nTeamIdentifier=not set\n", nil
		}
		return text + "Authority=Developer ID Application: Example (TEAM)\nTeamIdentifier=TEAM\n", nil
	case "--verify":
		if len(fields) < 2 || bytes.Contains(body, []byte("BROKEN")) {
			return "invalid signature", errors.New("exit status 1")
		}
		return "", nil
	case "--force":
		if !slices.Equal(args[:5], []string{"--force", "--sign", "-", "--identifier", "dev.talos.ui"}) {
			m.t.Fatalf("unexpected signing: %q", args)
		}
		pad := ""
		if len(fields) > 1 {
			pad = strings.Repeat(" ", len(fields[1]))
		}
		// Like codesign, write a new file in place of the old one.
		next := path + ".cstemp"
		if err := os.WriteFile(next, append(body, "\n#sig adhoc dev.talos.ui"+pad...), 0755); err != nil {
			return "", err
		}
		return "", os.Rename(next, path)
	}
	m.t.Fatalf("unexpected codesign: %q", args)
	return "", nil
}

func (m *uiTestManager) build(name, content string) string {
	m.t.Helper()
	path := filepath.Join(filepath.Dir(m.exe), name)
	if err := os.WriteFile(path, []byte(content), 0700); err != nil {
		m.t.Fatal(err)
	}
	return path
}

func uiInode(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// The private bin directory holds the CLI and the dashboard copy, and nothing
// left over from an install.
func uiBinNames(t *testing.T, s uiService) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.home, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestUIServiceRunsOneStableCopy(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	cli := filepath.Join(s.home, "bin", "talos")
	if err := os.MkdirAll(filepath.Dir(cli), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("the CLI"), 0700); err != nil {
		t.Fatal(err)
	}
	copyPath := s.copyPath()
	install := func(exe string) string {
		t.Helper()
		var out bytes.Buffer
		m.actions = nil
		if err := s.change(t.Context(), exe, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	// First install: an unsigned build gets the ad hoc dashboard identity.
	install(m.build("talos-go-a1", "build A"))
	if data, _ := os.ReadFile(copyPath); string(data) != "build A\n#sig adhoc dev.talos.ui" {
		t.Fatalf("copy: %q", data)
	}
	if info := uiInode(t, copyPath); info.Mode().Perm() != 0700 || info.Mode()&0111 == 0 {
		t.Fatal(info.Mode())
	}
	unit, _ := os.ReadFile(s.unit)
	if !bytes.Equal(unit, s.contents(copyPath)) || !slices.Equal(m.actions, []string{"bootstrap gui/" + strconv.Itoa(os.Getuid()) + " " + s.unit}) {
		t.Fatal(string(unit), m.actions)
	}
	first := uiInode(t, copyPath)
	// The only call an unchanged install makes: start the job if no process
	// runs it, a no-op otherwise. Nothing is written, reloaded or restarted.
	kick := []string{"kickstart gui/" + strconv.Itoa(os.Getuid()) + "/dev.talos.ui"}

	// The same build, a rebuild at another versioned path, Go's own ad hoc
	// signature and a re-sign under another name: one program, so nothing
	// is written, signed in place or restarted.
	for name, content := range map[string]string{
		"talos-go-a1":   "build A",
		"talos-ui530c5": "build A",
		"a.out-signed":  "build A\n#sig adhoc a.out",
		"resigned":      "build A\n#sig adhoc some.other.identifier",
	} {
		out := install(m.build(name, content))
		if !strings.Contains(out, "unchanged") || !slices.Equal(m.actions, kick) || !os.SameFile(uiInode(t, copyPath), first) {
			t.Fatalf("%s: %q %q", name, out, m.actions)
		}
	}
	// The installed copy itself (same file as the target) is also inert.
	if out := install(copyPath); !strings.Contains(out, "unchanged") || !slices.Equal(m.actions, kick) || !os.SameFile(uiInode(t, copyPath), first) {
		t.Fatal(out)
	}

	// A genuinely different build replaces it, at the same path, while the
	// job is out, and the unit does not change.
	install(m.build("talos-go-b2", "build B"))
	if data, _ := os.ReadFile(copyPath); string(data) != "build B\n#sig adhoc dev.talos.ui" {
		t.Fatalf("copy: %q", data)
	}
	if after, _ := os.ReadFile(s.unit); !bytes.Equal(after, unit) || len(m.actions) != 2 || !strings.HasPrefix(m.actions[0], "bootout ") || !strings.HasPrefix(m.actions[1], "bootstrap ") {
		t.Fatal(m.actions)
	}
	if info := uiInode(t, copyPath); info.Mode().Perm() != 0700 {
		t.Fatal(info.Mode())
	}

	// A certificate-signed build is copied byte for byte, never re-signed.
	signed := "build C\n#sig cert dev.talos.example"
	m.calls = nil
	install(m.build("talos-signed", signed))
	if data, _ := os.ReadFile(copyPath); string(data) != signed || slices.Contains(m.calls, "codesign --force") {
		t.Fatalf("%q %q", data, m.calls)
	}
	// ... and the same signed build again is inert.
	if out := install(m.build("talos-signed-2", signed)); !strings.Contains(out, "unchanged") {
		t.Fatal(out)
	}

	if data, _ := os.ReadFile(cli); string(data) != "the CLI" {
		t.Fatal("the CLI was replaced")
	}
	if names := uiBinNames(t, s); !slices.Equal(names, []string{"talos", "talos-ui"}) {
		t.Fatal(names)
	}

	// The CLI's update (install --global) never moves the unit back to the
	// CLI or touches the copy, and it is not a failure.
	m.calls = nil
	before := uiInode(t, copyPath)
	if err := s.refresh(t.Context(), cli); err != nil || len(m.calls) != 0 || !os.SameFile(before, uiInode(t, copyPath)) {
		t.Fatal(err, m.calls)
	}
	if after, _ := os.ReadFile(s.unit); !bytes.Equal(after, unit) {
		t.Fatal("refresh rewrote the unit")
	}
	// Uninstall removes the unit and leaves the copy, so a later install of
	// the same build keeps its approvals.
	if err := s.change(t.Context(), "", io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(copyPath); err != nil {
		t.Fatal(err)
	}
	if out := install(m.build("talos-signed-3", signed)); strings.Contains(out, "unchanged") || !os.SameFile(before, uiInode(t, copyPath)) {
		t.Fatal(out, "reinstall after uninstall must load the job but keep the copy")
	}
}

func TestUIServiceRefusesUnsafeCopies(t *testing.T) {
	for _, what := range []string{"unrelated file", "symlink", "group writable", "not executable", "someone's signed program", "broken certificate", "directory"} {
		t.Run(what, func(t *testing.T) {
			m := newUITestManager(t, "darwin")
			s := m.s
			bin := filepath.Join(s.home, "bin")
			if err := os.MkdirAll(bin, 0700); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(s.userHome, "victim")
			if err := os.WriteFile(victim, []byte("must not change"), 0700); err != nil {
				t.Fatal(err)
			}
			exe := m.build("talos-go-x", "build X")
			var err error
			switch what {
			case "unrelated file":
				err = os.WriteFile(s.copyPath(), []byte("my own script"), 0700)
			case "symlink":
				err = os.Symlink(victim, s.copyPath())
			case "group writable":
				if err = os.WriteFile(s.copyPath(), []byte("old\n#sig adhoc dev.talos.ui"), 0700); err == nil {
					err = os.Chmod(s.copyPath(), 0770)
				}
			case "not executable":
				err = os.WriteFile(s.copyPath(), []byte("old\n#sig adhoc dev.talos.ui"), 0600)
			case "someone's signed program":
				err = os.WriteFile(s.copyPath(), []byte("other\n#sig cert com.example.tool"), 0700)
			case "broken certificate":
				exe = m.build("talos-broken", "BROKEN\n#sig cert dev.talos.example")
			case "directory":
				err = os.Mkdir(s.copyPath(), 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			var before []byte
			if info, err := os.Lstat(s.copyPath()); err == nil && info.Mode().IsRegular() {
				before, _ = os.ReadFile(s.copyPath())
			}
			if err := s.change(t.Context(), exe, io.Discard); err == nil {
				t.Fatal("unsafe install succeeded")
			}
			if data, _ := os.ReadFile(victim); string(data) != "must not change" {
				t.Fatal("wrote through the link")
			}
			if before != nil {
				if after, _ := os.ReadFile(s.copyPath()); !bytes.Equal(after, before) {
					t.Fatal("replaced a file this installer does not own")
				}
			}
			if _, err := os.Lstat(s.unit); !os.IsNotExist(err) || len(m.actions) != 0 {
				t.Fatal(err, m.actions)
			}
			for _, name := range uiBinNames(t, s) {
				if strings.HasPrefix(name, ".talos-ui-") {
					t.Fatal("left a staged file:", name)
				}
			}
		})
	}
}

// A copy the installed unit runs is ours even when it carries a certificate.
func TestUIServiceOwnsTheCopyItsUnitRuns(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	if err := s.change(t.Context(), m.build("signed", "build C\n#sig cert dev.talos.example"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := s.change(t.Context(), m.build("next", "build D"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(s.copyPath()); string(data) != "build D\n#sig adhoc dev.talos.ui" {
		t.Fatalf("%q", data)
	}
}

func TestUIServiceRollsBackTheCopyAndTheUnit(t *testing.T) {
	for _, tc := range []struct{ name, fail string }{
		{"first install", "bootstrap"}, {"new build", "bootstrap"}, {"new build", "bootout"},
	} {
		t.Run(tc.name+"/"+tc.fail, func(t *testing.T) {
			m := newUITestManager(t, "darwin")
			s := m.s
			var old os.FileInfo
			var oldData, unit []byte
			if tc.name != "first install" {
				if err := s.change(t.Context(), m.build("talos-go-a", "build A"), io.Discard); err != nil {
					t.Fatal(err)
				}
				old = uiInode(t, s.copyPath())
				oldData, _ = os.ReadFile(s.copyPath())
				unit, _ = os.ReadFile(s.unit)
			}
			job := m.job
			m.actions = nil
			m.fail = tc.fail
			if err := s.change(t.Context(), m.build("talos-go-b", "build B"), io.Discard); err == nil {
				t.Fatal("expected failure")
			}
			after, _ := os.ReadFile(s.unit)
			if !bytes.Equal(after, unit) || m.job != job {
				t.Fatalf("unit or job not restored: %v vs %v %q", m.job, job, m.actions)
			}
			if old == nil {
				if _, err := os.Lstat(s.copyPath()); !os.IsNotExist(err) {
					t.Fatal("first copy left behind", err)
				}
			} else {
				data, _ := os.ReadFile(s.copyPath())
				if !os.SameFile(old, uiInode(t, s.copyPath())) || !bytes.Equal(data, oldData) {
					t.Fatalf("previous program not restored: %q", data)
				}
				// The previous unit was started again only after its program
				// was back; a job that came up from the new build is taken down.
				if tc.fail == "bootstrap" {
					var verbs []string
					for _, a := range m.actions {
						verbs = append(verbs, strings.Fields(a)[0])
					}
					if !slices.Equal(verbs, []string{"bootout", "bootstrap", "bootout", "bootstrap"}) {
						t.Fatal(m.actions)
					}
				}
			}
			for _, name := range uiBinNames(t, s) {
				if name != "talos-ui" {
					t.Fatal("left behind:", name)
				}
			}
		})
	}
}

func TestUIServiceCopyIsMacOSOnly(t *testing.T) {
	m := newUITestManager(t, "linux")
	if m.s.codesign != nil {
		t.Fatal("codesign configured on Linux")
	}
	if err := m.s.change(t.Context(), m.exe, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(m.s.home, "bin")); !os.IsNotExist(err) {
		t.Fatal("Linux install made a copy", err)
	}
	if unit, _ := os.ReadFile(m.s.unit); !m.s.managed(unit) || !bytes.Contains(unit, []byte("talos & %%i")) {
		t.Fatalf("Linux unit changed: %s", unit)
	}
}

// A real Mach-O, the real codesign and a stand-in launchd in a throwaway
// HOME: the path stays put, the same build is inert, a different build
// replaces it and a failed start rolls it back. Nothing is loaded or granted.
func TestUIServiceSignedMachOIntegration(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := os.Stat(uiCodesign); err != nil {
		t.Skip("no codesign")
	}
	goTool := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(goTool); err != nil {
		t.Skip("no go tool")
	}
	m := newUITestManager(t, "darwin")
	s := m.s
	s.codesign = s.sign // the real one
	src := filepath.Join(filepath.Dir(m.exe), "src")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod":  "module uiprobe\n\ngo 1.22\n",
		"main.go": "package main\n\nimport \"fmt\"\n\nvar build = \"a\"\n\nfunc main() { fmt.Println(\"probe\", build) }\n",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	gobuild := func(name, value string) string {
		t.Helper()
		out := filepath.Join(filepath.Dir(m.exe), name)
		cmd := exec.Command(goTool, "build", "-trimpath", "-buildvcs=false", "-ldflags", "-X main.build="+value, "-o", out, ".")
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		return out
	}
	display := func(path string) uiSigned {
		t.Helper()
		got, err := s.verified(t.Context(), path)
		if err != nil {
			t.Fatal(path, err)
		}
		return got
	}
	a := gobuild("talos-go-a3d0aaf", "a")
	if got := display(a); got.kind != "adhoc" || got.identifier != "a.out" {
		t.Fatalf("expected Go's own ad hoc signature, got %+v", got)
	}
	if err := s.change(t.Context(), a, io.Discard); err != nil {
		t.Fatal(err)
	}
	copyPath := s.copyPath()
	installed := display(copyPath)
	if installed.kind != "adhoc" || installed.identifier != "dev.talos.ui" {
		t.Fatalf("%+v", installed)
	}
	if out, err := exec.Command(copyPath).Output(); err != nil || string(out) != "probe a\n" {
		t.Fatalf("the copy does not run: %q %v", out, err)
	}
	unit, _ := os.ReadFile(s.unit)
	if !bytes.Equal(unit, s.contents(copyPath)) {
		t.Fatalf("unit does not run the stable copy: %s", unit)
	}
	first := uiInode(t, copyPath)
	firstData, _ := os.ReadFile(copyPath)

	// The same source rebuilt at another versioned path, and re-signed
	// under another identifier first: the same program, nothing changes.
	again := gobuild("talos-ui530c5f6", "a")
	resigned := gobuild("resigned", "a")
	if _, err := s.sign(t.Context(), "--force", "--sign", "-", "--identifier", "some.other.id", resigned); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{again, resigned, copyPath} {
		var out bytes.Buffer
		m.actions = nil
		if err := s.change(t.Context(), exe, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "unchanged") || len(m.actions) != 1 || !strings.HasPrefix(m.actions[0], "kickstart gui/") || !os.SameFile(first, uiInode(t, copyPath)) {
			t.Fatalf("%s: %q %q", exe, out.String(), m.actions)
		}
	}

	// A different build whose start fails: the previous program comes back.
	b := gobuild("talos-go-b", "b")
	m.fail = "bootstrap"
	if err := s.change(t.Context(), b, io.Discard); err == nil {
		t.Fatal("expected failure")
	}
	if data, _ := os.ReadFile(copyPath); !bytes.Equal(data, firstData) || !os.SameFile(first, uiInode(t, copyPath)) {
		t.Fatal("previous program not restored")
	}
	// Then it is permitted, at the same path, with the same identity.
	if err := s.change(t.Context(), b, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := display(copyPath); got.identifier != "dev.talos.ui" || got.cdhash == installed.cdhash {
		t.Fatalf("%+v", got)
	}
	if out, err := exec.Command(copyPath).Output(); err != nil || string(out) != "probe b\n" {
		t.Fatalf("%q %v", out, err)
	}
	if after, _ := os.ReadFile(s.unit); !bytes.Equal(after, unit) {
		t.Fatal("the unit changed for a new build")
	}
	if info := uiInode(t, copyPath); info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal(info.Mode())
	}

	// An Apple-signed program is copied with its signature untouched.
	apple := filepath.Join(filepath.Dir(m.exe), "apple-signed")
	if data, err := os.ReadFile("/bin/ls"); err != nil {
		t.Skip("no /bin/ls")
	} else if err := os.WriteFile(apple, data, 0700); err != nil {
		t.Fatal(err)
	}
	want := display(apple)
	if want.kind != "certificate" {
		t.Skipf("/bin/ls is not certificate-signed here: %+v", want)
	}
	if err := s.change(t.Context(), apple, io.Discard); err != nil {
		t.Fatal(err)
	}
	copied, _ := os.ReadFile(copyPath)
	original, _ := os.ReadFile(apple)
	if !bytes.Equal(copied, original) || display(copyPath) != want {
		t.Fatal("the Apple signature was not preserved")
	}
}

// A file that appears at the stable path during a first install is never
// replaced or removed: Link fails, nothing counts as placed.
func TestUIServiceCommitNeverTakesANewFile(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	if err := s.prepare(m.exe); err != nil {
		t.Fatal(err)
	}
	st, err := s.stage(t.Context(), m.build("talos-go-a", "build A"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.copyPath(), []byte("appeared meanwhile"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := st.commit(); err == nil {
		t.Fatal("commit replaced a file that appeared")
	}
	if err := st.rollback(); err != nil {
		t.Fatal(err)
	}
	st.discard()
	if data, _ := os.ReadFile(s.copyPath()); string(data) != "appeared meanwhile" {
		t.Fatalf("%q", data)
	}
	if names := uiBinNames(t, s); !slices.Equal(names, []string{"talos-ui"}) {
		t.Fatal(names)
	}
}

// After a swap, an edit at the stable path is never overwritten by rollback;
// the previous program stays at the backup the error names, and the previous
// job is not started from a file this install did not put there.
func TestUIServiceRollbackKeepsTheBackupOverAConcurrentEdit(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	if err := s.change(t.Context(), m.build("talos-go-a", "build A"), io.Discard); err != nil {
		t.Fatal(err)
	}
	oldData, _ := os.ReadFile(s.copyPath())
	unit, _ := os.ReadFile(s.unit)
	m.actions = nil
	m.fail = "bootstrap"
	m.onFailure = func() {
		edit := filepath.Join(s.home, "bin", "edit")
		if err := os.WriteFile(edit, []byte("operator edit"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(edit, s.copyPath()); err != nil {
			t.Fatal(err)
		}
	}
	err := s.change(t.Context(), m.build("talos-go-b", "build B"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "previous dashboard program is kept at ") {
		t.Fatal(err)
	}
	backup := err.Error()[strings.Index(err.Error(), "kept at ")+8:]
	backup, _, _ = strings.Cut(backup, ". The service starts")
	if !strings.Contains(err.Error(), "at the next login") || !strings.Contains(err.Error(), "--uninstall-service") {
		t.Fatal("the error does not say what runs at the next login:", err)
	}
	if data, _ := os.ReadFile(backup); !bytes.Equal(data, oldData) {
		t.Fatalf("backup %s: %q", backup, data)
	}
	if data, _ := os.ReadFile(s.copyPath()); string(data) != "operator edit" {
		t.Fatalf("rollback overwrote the edit: %q", data)
	}
	if after, _ := os.ReadFile(s.unit); !bytes.Equal(after, unit) {
		t.Fatal("unit not restored")
	}
	if m.job.loaded || m.actions[len(m.actions)-1] != "bootout gui/"+strconv.Itoa(os.Getuid())+"/dev.talos.ui" {
		t.Fatal("started a job from a file this install did not place", m.actions)
	}
}

// An unchanged reinstall starts a loaded job whose process is gone (after a
// stop and a plain `talos ui` that ended), unless the stop marker stands.
func TestUIServiceUnchangedReinstallStartsAnIdleJob(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	exe := m.build("talos-go-a", "build A")
	if err := s.change(t.Context(), exe, io.Discard); err != nil {
		t.Fatal(err)
	}
	stopped := filepath.Join(s.home, "ui.stopped")
	if err := os.WriteFile(stopped, nil, 0600); err != nil {
		t.Fatal(err)
	}
	m.job.active = false
	m.actions = nil
	var out bytes.Buffer
	if err := s.change(t.Context(), exe, &out); err != nil || len(m.actions) != 0 || m.job.active || !strings.Contains(out.String(), "stays off") {
		t.Fatal(err, m.actions, out.String())
	}
	if err := os.Remove(stopped); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := s.change(t.Context(), exe, &out); err != nil || !m.job.active || len(m.actions) != 1 || strings.Contains(m.actions[0], "-k") {
		t.Fatal(err, m.actions, out.String())
	}
}

// codesign shows one slice of a universal program; re-signing could strip a
// certificate from another, so a universal build without one is refused.
func TestUIServiceRefusesToResignUniversal(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	if err := s.change(t.Context(), m.build("fat", "UNIVERSAL build\n#sig adhoc a.out"), io.Discard); err == nil || !strings.Contains(err.Error(), "universal") {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.copyPath()); !os.IsNotExist(err) {
		t.Fatal("copied a universal build", err)
	}
	signed := "UNIVERSAL build\n#sig cert dev.talos.example"
	if err := s.change(t.Context(), m.build("fat-signed", signed), io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(s.copyPath()); string(data) != signed {
		t.Fatalf("%q", data)
	}
}

// Only the staged names an interrupted install leaves (".talos-ui-<digits>")
// are swept; a kept backup and anything else of the user's are not.
func TestUIServiceSweepsStaleStagedFiles(t *testing.T) {
	m := newUITestManager(t, "darwin")
	s := m.s
	bin := filepath.Join(s.home, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".talos-ui-123", ".talos-ui-4567890", ".talos-ui-notes", ".talos-ui-", ".talos-ui-12a", ".talos-ui-123.cstemp", ".talos-ui-9.previous"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("left"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.change(t.Context(), m.build("talos-go-a", "build A"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if names := uiBinNames(t, s); !slices.Equal(names, []string{".talos-ui-", ".talos-ui-123.cstemp", ".talos-ui-12a", ".talos-ui-9.previous", ".talos-ui-notes", "talos-ui"}) {
		t.Fatal(names)
	}
}

func TestUIServiceSameBytesStreams(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	big := bytes.Repeat([]byte("talos-ui "), 40000) // several chunks
	a, b := write("a", big), write("b", big)
	late := append(append([]byte{}, big[:len(big)-1]...), '!')
	if !sameBytes(a, b) || sameBytes(a, write("late", late)) || sameBytes(a, write("short", big[:len(big)-1])) || sameBytes(a, filepath.Join(dir, "none")) {
		t.Fatal("sameBytes")
	}
	if !sameBytes(write("e1", nil), write("e2", nil)) {
		t.Fatal("empty files differ")
	}
}
