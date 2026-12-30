// Package release029 gives tests the files of the v0.29.0 release: the Bash
// and Python driver, its installer and the role files it read. The repository
// no longer carries them, so they are read from its Git history. Tests use
// them as the oracle of native behaviour and to build the homes that an
// existing v0.29.0 install leaves. Nothing outside tests imports this package.
package release029

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Tag names the release in the repository's Git history.
const Tag = "v0.29.0"

var trees sync.Map // testing.TB -> extracted directory

// startDir is the test binary's starting directory, its package's own, taken
// before any test can change directory.
var startDir, _ = os.Getwd()

// gitPath is found at the same time, before a test puts stand-ins on PATH.
var gitPath, _ = exec.LookPath("git")

// Tree returns a private directory holding the v0.29.0 release tree, without
// its tests and docs, extracted once for t from the repository that holds the
// calling package. It fails t when the history does not hold the tag, as in a
// shallow clone; the message says how to fetch it.
func Tree(t testing.TB) string {
	t.Helper()
	if dir, ok := trees.Load(t); ok {
		return dir.(string)
	}
	dir := t.TempDir()
	if err := extract(dir); err != nil {
		t.Fatalf("the %s release is this test's oracle and is read from Git history: %v (fetch it with `git fetch origin tag %s --no-tags`)", Tag, err, Tag)
	}
	trees.Store(t, dir)
	t.Cleanup(func() { trees.Delete(t) })
	return dir
}

// Scripts returns the scripts directory of Tree.
func Scripts(t testing.TB) string {
	t.Helper()
	return filepath.Join(Tree(t), "scripts")
}

func git(args ...string) ([]byte, error) {
	if gitPath == "" {
		return nil, errors.New("no git on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	// Only this repository's own objects are read: no GIT_* variable a test
	// set, and no user or system config, may point git elsewhere or add
	// filters to the archive.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func extract(dir string) error {
	top, err := git("-C", startDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	root := strings.TrimSpace(string(top))
	if _, err := git("-C", root, "rev-parse", "--verify", "--quiet", Tag+"^{commit}"); err != nil {
		return fmt.Errorf("no %s in %s", Tag, root)
	}
	archive, err := git("-C", root, "archive", "--format=tar", Tag, "--", ".", ":(exclude)tests", ":(exclude)docs")
	if err != nil {
		return err
	}
	r := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("unsafe archive entry %q", h.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			mode := os.FileMode(0o600)
			if h.Mode&0o111 != 0 {
				mode = 0o700
			}
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, r)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// The release links within itself (.claude/agents); never out of it.
			if strings.HasPrefix(h.Linkname, "/") || !filepath.IsLocal(path.Join(path.Dir(name), h.Linkname)) {
				return fmt.Errorf("archive link %q leaves the tree", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
			// The commit id git archive records; no file.
		default:
			return fmt.Errorf("unexpected archive entry %q (type %c)", h.Name, h.Typeflag)
		}
	}
}
