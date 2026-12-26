package talos

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMaterializePrivateCopy(t *testing.T) {
	dir, cleanup, err := Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	for _, pattern := range []string{"agents/*.md", "templates/prompts/_*.md", "templates/comments/*.md", "templates/notifications/*.md", "templates/mcp/playwright.json"} {
		names, err := fs.Glob(Assets(), pattern)
		if err != nil || len(names) == 0 {
			t.Fatalf("missing shipped assets matching %s: %v", pattern, err)
		}
	}
	err = fs.WalkDir(Assets(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if entry.IsDir() {
			want = fs.ModeDir | 0o700
		}
		if runtime.GOOS != "windows" && info.Mode() != want {
			t.Errorf("%s mode %v, want %v", name, info.Mode(), want)
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(Assets(), name)
		if err != nil {
			return err
		}
		got, err := os.ReadFile(path)
		if err == nil && !bytes.Equal(got, data) {
			t.Errorf("%s differs from embedded asset", name)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMaterializeIndependentRuns(t *testing.T) {
	parent := t.TempDir()
	first, cleanup, err := Materialize(parent)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(first, "agents", "developer.md")
	if err := os.WriteFile(profile, []byte("local edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, removeSecond, err := Materialize(parent)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(first, filepath.Join(second, "other-run")); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeSecond(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(second); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("second run not removed: %v", err)
	}
	if got, err := os.ReadFile(profile); err != nil || string(got) != "local edit" {
		t.Fatalf("first profile overwritten or removed: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
}

func TestMaterializeCleanupRejectsReplacement(t *testing.T) {
	dir, cleanup, err := Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if cleanup() == nil {
		t.Fatal("cleanup accepted a different directory")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("replacement removed: %v", err)
	}
}
