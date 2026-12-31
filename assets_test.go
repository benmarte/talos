package talos

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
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

// The released schema file stays as it is; only what the command serves and
// installs gains the native dashboard keys.
func TestSettingsSchemaAddsOnlyTheDashboardKeys(t *testing.T) {
	var native, release map[string]any
	if err := json.Unmarshal(SettingsSchema(), &native); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(releaseSchema, &release); err != nil {
		t.Fatal(err)
	}
	at := func(doc map[string]any, path ...string) map[string]any {
		for _, key := range path {
			doc, _ = doc["properties"].(map[string]any)[key].(map[string]any)
		}
		return doc
	}
	describes := func(want string, path ...string) {
		t.Helper()
		if text, _ := at(native, path...)["description"].(string); !strings.HasPrefix(text, machineKey+" ") || !strings.Contains(text, want) {
			t.Errorf("%q is described as %q", path, text)
		}
	}
	describes("7410 when unset", "dashboard", "port")
	describes("usually 7411", "dashboard", "remote", "port")
	describes("email_verified", "dashboard", "remote", "emails")
	describes("off when unset", "dashboard", "remote")
	describes("Bearer", "dashboard", "remote", "assertion_header")
	describes("exact https:// issuer", "dashboard", "remote", "issuer")
	// Taking the additions out again leaves the release.
	remote := at(native, "dashboard", "remote")["properties"].(map[string]any)
	delete(remote, "issuer")
	delete(remote, "assertion_header")
	var plain func(map[string]any)
	plain = func(node map[string]any) {
		if text, ok := node["description"].(string); ok && strings.HasPrefix(text, machineKey) {
			node["description"] = machineKey
		}
		for _, child := range node {
			if next, ok := child.(map[string]any); ok {
				plain(next)
			}
		}
	}
	plain(at(native, "dashboard"))
	if !reflect.DeepEqual(native, release) {
		t.Error("the settings schema differs from the release beyond the dashboard keys")
	}
}
