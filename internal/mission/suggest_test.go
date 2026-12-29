package mission

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// suggestHome is a home with a git checkout three levels down, a registered
// one beside it, and a Documents folder nobody may read.
func suggestHome(t *testing.T) (home, found, known string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	found = filepath.Join(home, "code", "acme", "app")
	known = filepath.Join(home, "code", "acme", "listed")
	for _, dir := range []string{filepath.Join(found, ".git"), filepath.Join(known, ".git"), filepath.Join(home, "Documents", "inner")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	locked := filepath.Join(home, "Documents")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0700) })
	return home, found, known
}

// counting is a home scan that counts its filesystem calls; with deny set,
// each call is also a test failure.
func counting(t *testing.T, deny bool) (homeScan, *int) {
	t.Helper()
	calls := new(int)
	return homeScan{
		open: func(path string) *os.File {
			*calls++
			if deny {
				t.Errorf("suggestions opened %s", path)
			}
			return openDir(path)
		},
		lstat: func(path string) (os.FileInfo, error) {
			*calls++
			if deny {
				t.Errorf("suggestions stat'd %s", path)
			}
			return os.Lstat(path)
		},
	}, calls
}

// On macOS the panel lists no checkout under home: listing home's folders
// would read Desktop, Documents and network volumes behind privacy prompts.
func TestSuggestionsReadNothingOnMacOS(t *testing.T) {
	home, _, known := suggestHome(t)
	fs, calls := counting(t, true)
	d := &Deck{home: home, opt: Options{Entries: map[string]Entry{"acme/listed": {Root: known}}}}
	if got := d.suggestionsOn("darwin", fs); got != "" {
		t.Errorf("suggestions on macOS = %q, want none", got)
	}
	if *calls != 0 {
		t.Errorf("suggestions on macOS made %d filesystem calls, want 0", *calls)
	}
	// The panel still offers the chooser and a typed path; on a macOS host it
	// has no empty heading.
	panel := d.addProject()
	for _, want := range []string{`id="browse-btn"`, `name="path"`, `<button class="btn primary">Add</button>`} {
		if !strings.Contains(panel, want) {
			t.Errorf("the panel lacks %s: %s", want, panel)
		}
	}
	if runtime.GOOS == "darwin" && (strings.Contains(panel, `id="suggest"`) || strings.Contains(panel, "<h3>")) {
		t.Errorf("the panel on macOS shows a suggestions heading: %s", panel)
	}
}

// Elsewhere the scan is unchanged: it finds the unregistered checkout.
func TestSuggestionsStillScanHomeOnLinux(t *testing.T) {
	home, found, known := suggestHome(t)
	fs, calls := counting(t, false)
	d := &Deck{home: home, opt: Options{Entries: map[string]Entry{"acme/listed": {Root: known}}}}
	got := d.suggestionsOn("linux", fs)
	if !strings.Contains(got, `data-add="`+found+`"`) || !strings.Contains(got, "Checkouts under your home not yet added") {
		t.Errorf("suggestions on Linux = %q, want %s", got, found)
	}
	if strings.Contains(got, known) {
		t.Errorf("suggestions on Linux list the registered %s: %q", known, got)
	}
	if *calls == 0 {
		t.Error("suggestions on Linux made no filesystem call")
	}
}
