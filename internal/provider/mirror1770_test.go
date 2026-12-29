package provider

import (
	"context"
	"testing"
)

// #1770: the board's add reaches GitHub's create-issue adapter.
func TestMirrorIssuesReachesTheAdapter(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github","repo":"acme/widget"},"board":{"project_number":4}}`, "GITHUB_TOKEN=chosen")
	added := 0
	c.MirrorIssues(func(context.Context, int, []string) error { added++; return nil })
	c.connect = func(name string, o options) (adapter, error) {
		if name != "github" || o.BoardAdd == nil || o.Repo != "acme/widget" {
			t.Fatal("the board add did not reach the adapter")
		}
		return transport(func(verb string, _ []string, _ []byte) ([]byte, error) {
			if verb == "create-issue" {
				_ = o.BoardAdd(context.Background(), 7, []string{"pipeline:ready"})
			}
			return []byte("https://github.com/acme/widget/issues/7\n"), nil
		}), nil
	}
	if _, err := c.Do(t.Context(), "create-issue", []string{"t", "/dev/null", "--label", "pipeline:ready"}, nil); err != nil || added != 1 {
		t.Fatalf("added %d: %v", added, err)
	}
}
