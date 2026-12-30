package mission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-add-project-folder-browser.sh AC5: the home scan suggests a checkout up
// to three levels down, never one deeper and never one under a hidden folder.
func TestRetiredSuggestionsSkipDeepAndHiddenCheckouts(t *testing.T) {
	home, found, known := suggestHome(t)
	deep := filepath.Join(home, "a", "b", "c", "d", "deep")
	hidden := filepath.Join(home, "code", ".hidden", "repo")
	for _, dir := range []string{filepath.Join(deep, ".git"), filepath.Join(hidden, ".git")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fs, _ := counting(t, false)
	d := &Deck{home: home, opt: Options{Entries: map[string]Entry{"acme/listed": {Root: known}}}}
	got := d.suggestionsOn("linux", fs)
	if !strings.Contains(got, `data-add="`+found+`"`) {
		t.Fatalf("the checkout three levels down is not suggested: %q", got)
	}
	for _, never := range []string{deep, hidden} {
		if strings.Contains(got, never) {
			t.Errorf("suggested %s: %q", never, got)
		}
	}
}
