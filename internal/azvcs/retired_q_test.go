package azvcs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-vcs.sh #299: creation succeeds even when assignment cannot be verified.
func TestRetiredQ_AzureIssueAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, setting, before, write, after, note string
	}{
		{"self", "self", "", "bot@example.com", "bot@example.com", "assigned to bot@example.com"},
		{"explicit", "alice", "", "alice", "alice", "assigned to alice"},
		{"none", "none", "", "", "", ""},
		{"preserved", "self", "human", "", "human", "preserving"},
		{"rejected", "self", "", "bot@example.com", "", "WARNING"},
		{"unverified", "self", "", "bot@example.com", "", "WARNING"},
		{"unresolved", "self", "", "", "", "WARNING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assigned := tc.before
			a, fake := adapter(t, setEnv("TALOS_CFG_ISSUES_ASSIGNEE="+tc.setting), func(r seen) reply {
				switch {
				case r.method == "POST":
					return reply{body: `{"id":1}`}
				case strings.Contains(r.url, "connectionData"):
					if tc.name == "unresolved" {
						return reply{status: 403, body: `{}`}
					}
					return reply{body: account}
				case r.method == "PATCH":
					if tc.name == "rejected" {
						return reply{status: 403, body: `{}`}
					}
					assigned = tc.after
					return reply{body: `{"id":1}`}
				default:
					return reply{body: `{"id":1,"fields":{"System.AssignedTo":"` + assigned + `"}}`}
				}
			})
			if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.md"), []byte("Details"), 0600); err != nil {
				t.Fatal(err)
			}
			var notes []string
			ctx := WithNotes(t.Context(), func(line string) { notes = append(notes, line) })
			out, err := a.Do(ctx, "create-issue", []string{"t299", "body.md"}, nil)
			var created map[string]int
			if err != nil || json.Unmarshal(out, &created) != nil || len(created) != 1 || created["id"] != 1 {
				t.Fatalf("create-issue: %s %v", out, err)
			}
			if tc.write == "" {
				if fake.count("PATCH", "") != 0 || tc.name == "none" && (len(fake.calls) != 1 || len(notes) != 0) {
					t.Errorf("unexpected assignment: %v, %v", fake.calls, notes)
				}
			} else {
				var ops []struct{ Path, Value string }
				patch := fake.last(t, "PATCH")
				if json.Unmarshal([]byte(patch.body), &ops) != nil || len(ops) != 1 || ops[0].Path != "/fields/System.AssignedTo" || ops[0].Value != tc.write {
					t.Errorf("assignment: %s", patch.body)
				}
			}
			said := strings.Join(notes, "\n")
			if !strings.Contains(said, tc.note) || tc.note == "WARNING" && strings.Contains(said, "assigned to bot@example.com") {
				t.Errorf("assignment notices: %q", said)
			}
		})
	}
}
