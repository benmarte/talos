package install

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/release029"
)

// TestRenderUsageHookFromRepositoryAndRelease: the installed plugin's hook
// runs this install's program, whether the manifest is the repository's
// (native) one or v0.29.0's, which named the retired script. A manifest with
// neither command, or with one twice or both, is refused, not half rewritten.
func TestRenderUsageHookFromRepositoryAndRelease(t *testing.T) {
	o := bundleOptions(t)
	current, err := fs.ReadFile(talos.Distribution(), "hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	release, err := os.ReadFile(filepath.Join(release029.Tree(t), "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(release, []byte("scripts/talos-usage-hook.sh")) || bytes.Contains(current, []byte("scripts/")) {
		t.Fatalf("the fixtures are not the release's script manifest and the repository's native one:\n%s\n%s", release, current)
	}
	want := shellQuote(o.Executable) + " usage-hook"
	for name, manifest := range map[string][]byte{"repository": current, "v0.29.0": release} {
		_, got, err := o.render("hooks/hooks.json", manifest)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var hook struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Command string
					Timeout int
				}
			}
		}
		if err := json.Unmarshal(got, &hook); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		h := hook.Hooks["SubagentStop"][0].Hooks[0]
		if h.Command != want || h.Timeout != 5 {
			t.Errorf("%s renders %q with timeout %d, want %q and 5", name, h.Command, h.Timeout, want)
		}
	}
	both := bytes.Replace(current, []byte(`"timeout": 5`), []byte(`"timeout": 5, "also": `+string(jsonText(usageHookCommands[1]))), 1)
	twice := bytes.Replace(current, []byte(`"timeout": 5`), []byte(`"timeout": 5, "also": `+string(jsonText(usageHookCommands[0]))), 1)
	for name, manifest := range map[string][]byte{
		"neither": bytes.Replace(current, jsonText(usageHookCommands[0]), []byte(`"true"`), 1),
		"both":    both,
		"twice":   twice,
	} {
		if _, got, err := o.render("hooks/hooks.json", manifest); err == nil {
			t.Errorf("rendered a manifest with %s of the commands:\n%s", name, got)
		}
	}
	if strings.Count(string(both), "usage-hook") != 2 || strings.Count(string(twice), "usage-hook") != 2 {
		t.Fatal("the refused manifests do not hold two commands")
	}
}
