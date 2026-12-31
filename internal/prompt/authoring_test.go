package prompt

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/release029"
)

// The consolidated validator takes the PM's authoring rules without what it has
// just read and without the batch line, both from the shipped profile (which
// names the program) and from one copied from v0.29.0 (which names a script).
func TestAuthoringRulesDropWhatTheValidatorRead(t *testing.T) {
	shipped, err := fs.ReadFile(talos.Assets(), "agents/pm.md")
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(release029.Tree(t), "agents/pm.md"))
	if err != nil {
		t.Fatal(err)
	}
	for name, profile := range map[string][]byte{"shipped": shipped, release029.Tag: old} {
		rules, ok := authoringRules(string(profile))
		if !ok {
			t.Fatalf("%s: the PM profile has no authoring rules", name)
		}
		if !strings.HasPrefix(rules, "**Skill:**") || !strings.Contains(rules, "Reuse the issue, comments and code you already read") ||
			!strings.Contains(rules, "If still refused, leave it to PM.") {
			t.Errorf("%s: wrong authoring rules:\n%s", name, rules)
		}
		for _, gone := range []string{"view-issue", "read-comments", "batch-members", "Read the code.", "post anyway"} {
			if strings.Contains(rules, gone) {
				t.Errorf("%s: the authoring rules keep %q", name, gone)
			}
		}
	}
}
