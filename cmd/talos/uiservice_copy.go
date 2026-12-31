package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// macOS privacy approvals (Documents, Desktop, network volumes) belong to the
// program that asks. A dashboard started from each new versioned build is a new
// program to the system, so it asks again. The service therefore runs one copy
// with one path, TALOS_HOME/bin/talos-ui, that only `ui --install-service`
// changes. A copy that would not change the program is not written at all.
//
// Unsigned and ad hoc builds (Go signs ad hoc as "a.out") get the ad hoc
// identifier dev.talos.ui. An ad hoc program is still identified by its code
// hash, so a different build can ask again: nothing here grants, keeps or
// bypasses an approval. A build signed with a certificate (Developer ID, Apple)
// is copied byte for byte and never re-signed.

func (s uiService) copyPath() string { return filepath.Join(s.home, "bin", uiCopy) }

// uiSigned is what codesign reports for a file: kind is "unsigned", "adhoc" or
// "certificate".
type uiSigned struct {
	kind, identifier, cdhash string
	universal                bool
}

func (s uiService) sign(parent context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, uiCodesign, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + s.userHome, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("codesign not found")
	}
	return output.String(), err
}

func (s uiService) signature(ctx context.Context, path string) (uiSigned, error) {
	text, err := s.codesign(ctx, "--display", "--verbose=4", path)
	if err != nil {
		if strings.Contains(text, "code object is not signed at all") {
			return uiSigned{kind: "unsigned"}, nil
		}
		return uiSigned{}, errors.New("codesign could not read the dashboard program")
	}
	var got uiSigned
	for line := range strings.SplitSeq(text, "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch {
		case key == "Identifier":
			got.identifier = value
		case key == "CDHash":
			got.cdhash = value
		case key == "Signature" && value == "adhoc":
			got.kind = "adhoc"
		case key == "Authority":
			got.kind = "certificate"
		case key == "Format" && strings.Contains(value, "universal"):
			got.universal = true
		}
	}
	if got.kind == "" || got.cdhash == "" {
		return uiSigned{}, errors.New("unrecognized signature on the dashboard program")
	}
	return got, nil
}

func (s uiService) verified(ctx context.Context, path string) (uiSigned, error) {
	if _, err := s.codesign(ctx, "--verify", "--strict", path); err != nil {
		return uiSigned{}, errors.New("the dashboard program's signature does not verify")
	}
	return s.signature(ctx, path)
}

// runsCopy: the unit is ours and runs the stable copy.
func (s uiService) runsCopy(unit []byte) bool {
	bare := s
	bare.fleet = ""
	return unit != nil && (bytes.Equal(unit, s.contents(s.copyPath())) || bytes.Equal(unit, bare.contents(s.copyPath())))
}

// uiStaged is a verified copy waiting beside the program it replaces.
type uiStaged struct {
	dir                  string
	dirInfo, old         os.FileInfo // old is nil when there is no copy yet
	target, temp, backup string
	same                 bool        // the installed copy is already this program
	placed               os.FileInfo // the file commit put at target
	keep                 bool        // a failed rollback: keep the backup
}

func uiOwnFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) &&
		info.Mode()&0100 != 0 && info.Mode()&(0022|os.ModeSetuid|os.ModeSetgid) == 0
}

// ours: a file already at the stable path is replaced only when the installed
// unit runs it, or it carries the identity this installer gives. Anything
// else there is somebody's own file.
func (s uiService) ours(ctx context.Context, unit []byte) bool {
	if s.runsCopy(unit) {
		return true
	}
	got, err := s.verified(ctx, s.copyPath())
	return err == nil && got.kind == "adhoc" && got.identifier == uiLabel
}

// stage copies exe into a private temporary file in TALOS_HOME/bin, gives it
// the dashboard identity when that is ours to give, and verifies it. It changes
// nothing else: commit swaps it in.
func (s uiService) stage(ctx context.Context, exe string, unit []byte) (_ *uiStaged, err error) {
	st := &uiStaged{dir: filepath.Join(s.home, "bin")}
	st.target = filepath.Join(st.dir, uiCopy)
	if err := uiDirectory(st.dir, true, true); err != nil {
		return nil, err
	}
	if st.dirInfo, err = os.Lstat(st.dir); err != nil {
		return nil, err
	}
	sweepStaged(st.dir)
	if old, err := os.Lstat(st.target); err == nil {
		if !uiOwnFile(old) {
			return nil, fmt.Errorf("refusing to replace an unsafe file: %s", st.target)
		}
		st.old = old
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	src, err := os.OpenFile(exe, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	if info, err := src.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("unsafe dashboard executable")
	}
	f, err := os.CreateTemp(st.dir, ".talos-ui-*")
	if err != nil {
		return nil, err
	}
	st.temp = f.Name()
	defer func() {
		if err != nil {
			st.discard()
		}
	}()
	_, err = io.Copy(f, src)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = f.Chmod(0700)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	was, err := s.signature(ctx, st.temp)
	if err != nil {
		return nil, err
	}
	if was.universal && was.kind != "certificate" {
		// codesign shows one slice; another may carry a certificate, which
		// re-signing would strip. The installer builds for this machine only.
		return nil, errors.New("refusing to re-sign a universal dashboard program; install a build for this machine or one signed with a certificate")
	}
	if was.kind != "certificate" {
		if _, err := s.codesign(ctx, "--force", "--sign", "-", "--identifier", uiLabel, st.temp); err != nil {
			return nil, errors.New("codesign could not sign the dashboard program ad hoc")
		}
	}
	// codesign may write a new file: check what is at the path now.
	if info, err := os.Lstat(st.temp); err != nil || !uiOwnFile(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errors.New("unsafe staged dashboard program")
	}
	if err := os.Chmod(st.temp, 0700); err != nil {
		return nil, err
	}
	got, err := s.verified(ctx, st.temp)
	if err != nil {
		return nil, err
	}
	switch {
	case was.kind == "certificate" && got != was:
		return nil, errors.New("the signed dashboard program changed while it was copied")
	case was.kind != "certificate" && (got.kind != "adhoc" || got.identifier != uiLabel):
		return nil, errors.New("the dashboard program did not take the ad hoc identity " + uiLabel)
	}
	if st.old != nil {
		// Same code hash, same program: a rebuild or re-sign of the same
		// source leaves the installed copy, and its approvals, alone.
		// A certificate-signed copy is byte for byte: every slice must match.
		if now, err := s.verified(ctx, st.target); err == nil && now == got && (got.kind != "certificate" || sameBytes(st.temp, st.target)) {
			st.same = true
		} else if !s.ours(ctx, unit) {
			return nil, fmt.Errorf("refusing to replace %s: not a dashboard program this installer put there; move it away and install again", st.target)
		}
	}
	if now, err := os.Lstat(st.dir); err != nil || !os.SameFile(now, st.dirInfo) {
		return nil, errors.New("dashboard program directory changed during install")
	}
	return st, nil
}

// sweepStaged removes staged files an interrupted install left (the caller
// holds the service lock): only the exact names CreateTemp gives them,
// ".talos-ui-" and decimal digits. Any other file is left alone, a
// ".previous" backup included.
func sweepStaged(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		digits, ok := strings.CutPrefix(e.Name(), ".talos-ui-")
		if !ok || digits == "" || strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) {
			_ = os.Remove(path)
		}
	}
}

// sameBytes compares two files by size, then in bounded chunks.
func sameBytes(a, b string) bool {
	x, err := os.Open(a)
	if err != nil {
		return false
	}
	defer x.Close()
	y, err := os.Open(b)
	if err != nil {
		return false
	}
	defer y.Close()
	xi, err1 := x.Stat()
	yi, err2 := y.Stat()
	if err1 != nil || err2 != nil || xi.Size() != yi.Size() {
		return false
	}
	bx, by := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, errx := io.ReadFull(x, bx)
		m, erry := io.ReadFull(y, by)
		if n != m || !bytes.Equal(bx[:n], by[:m]) {
			return false
		}
		if errx == io.EOF || errx == io.ErrUnexpectedEOF {
			return erry == errx
		}
		if errx != nil || erry != nil {
			return false
		}
	}
}

// commit puts the staged copy at the stable path. It either places it (nil)
// or leaves the stable path as it found it (an error). The program it
// replaces is kept under a private name until the install finishes, for
// rollback.
func (st *uiStaged) commit() error {
	if now, err := os.Lstat(st.dir); err != nil || !os.SameFile(now, st.dirInfo) {
		return errors.New("dashboard program directory changed during install")
	}
	placed, err := os.Lstat(st.temp)
	if err != nil {
		return err
	}
	if st.old == nil {
		// Link fails rather than replace a file that appeared meanwhile.
		if err := os.Link(st.temp, st.target); err != nil {
			return err
		}
		st.placed = placed
		_ = os.Remove(st.temp) // discard retries; the copy is placed either way
		return nil
	}
	current, err := os.Lstat(st.target)
	if err != nil || !os.SameFile(current, st.old) {
		return errors.New("dashboard program changed during install")
	}
	backup := st.temp + ".previous"
	if err := os.Link(st.target, backup); err != nil {
		return err
	}
	st.backup = backup
	if err := os.Rename(st.temp, st.target); err != nil {
		return err
	}
	st.placed = placed
	return nil
}

// rollback undoes commit, only while the stable path still holds the very
// file this install placed: a file put there since is never removed or
// replaced. When it cannot restore, the previous program stays at its
// backup path, which the error names.
func (st *uiStaged) rollback() error {
	if st.placed == nil {
		return nil
	}
	current, err := os.Lstat(st.target)
	if err != nil || !os.SameFile(current, st.placed) {
		return st.stranded(errors.New("dashboard program changed during rollback"))
	}
	if st.old == nil {
		if err := os.Remove(st.target); err != nil {
			return err
		}
		st.placed = nil
		return nil
	}
	if err := os.Rename(st.backup, st.target); err != nil {
		return st.stranded(err)
	}
	st.placed, st.backup = nil, ""
	return nil
}

// stranded keeps the backup of the previous program for the operator.
func (st *uiStaged) stranded(err error) error {
	if st.backup == "" {
		return err
	}
	st.keep = true
	return fmt.Errorf("%w; the previous dashboard program is kept at %s. The service starts whatever is at %s at the next login: put the backup back there, or run talos ui --uninstall-service", err, st.backup, st.target)
}

// discard removes the temporary file and the rollback link, unless a failed
// rollback left the previous program only there.
func (st *uiStaged) discard() {
	if st == nil {
		return
	}
	_ = os.Remove(st.temp)
	if st.backup != "" && !st.keep {
		_ = os.Remove(st.backup)
	}
}
