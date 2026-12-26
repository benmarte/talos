package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListIssuesUsesConfiguredPlan(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file","file":{"source":{"path":"sub/tasks.md"}}}}`)
	c.connect = connect
	if err := os.Mkdir(filepath.Join(c.opts.Dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, line := range map[string]string{
		"plan.md":      "- [ ] Decoy <!-- id: 1 -->\n",
		"sub/tasks.md": "- [ ] Ship release <!-- id: 42 -->\n",
	} {
		if err := os.WriteFile(filepath.Join(c.opts.Dir, path), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := c.Do(t.Context(), "list-issues", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var issues []struct{ ID, Title string }
	if err := json.Unmarshal(out, &issues); err != nil || len(issues) != 1 || issues[0].ID != "42" || issues[0].Title != "Ship release" {
		t.Fatalf("expected only the configured plan's issue, got %s (%v)", out, err)
	}
}

func TestResolvedAdapterPolicyOverridesEnvironment(t *testing.T) {
	c := client(t, `{
		"base_branch":"main",
		"vcs":{"provider":"github-api","repo":"acme/widget"},
		"merge":{"required_checks":["build","integration tests"],"method":"rebase"},
		"markers":{"trusted_authors":["owner","release-bot"]}
	}`, "GH_TOKEN=chosen", "TALOS_CFG_MERGE_REQUIRED_CHECKS=optional", "TALOS_CFG_MERGE_METHOD=squash", "TALOS_CFG_MARKERS_TRUSTED_AUTHORS=intruder")
	var env []string
	c.connect = func(_ string, o options) (adapter, error) {
		env = o.Env
		return transport(func(string, []string, []byte) ([]byte, error) { return []byte("[]"), nil }), nil
	}
	if _, err := c.Do(t.Context(), "list-issues", nil, nil); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"TALOS_CFG_MERGE_REQUIRED_CHECKS":   "build\nintegration tests",
		"TALOS_CFG_MERGE_METHOD":            "rebase",
		"TALOS_CFG_MARKERS_TRUSTED_AUTHORS": "owner\nrelease-bot",
	} {
		found := false
		for _, entry := range env {
			if value, ok := strings.CutPrefix(entry, key+"="); ok {
				if value != want {
					t.Errorf("%s = %q, want %q", key, value, want)
				}
				found = true
			}
		}
		if !found {
			t.Errorf("adapter missing %s", key)
		}
	}
}

func TestAzureSSHURLDecodesRepositoryOnce(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '%s\\n' \"$ORIGIN\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := client(t, `{"base_branch":"main","vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/org","project":"Team Project"}}}`,
		"PATH="+bin, "ORIGIN=ssh://git@ssh.dev.azure.com/v3/org/Team%20Project/Source%20Repo%2520Archive.git", "AZURE_DEVOPS_EXT_PAT=chosen")
	var repo string
	c.connect = func(_ string, o options) (adapter, error) {
		repo = o.Repo
		return transport(func(string, []string, []byte) ([]byte, error) { return []byte("[]"), nil }), nil
	}
	if _, err := c.OpenPRHeads(t.Context()); err != nil {
		t.Fatal(err)
	}
	if repo != "Source Repo%20Archive" {
		t.Fatalf("Azure repository = %q, want a space and a literal %%20", repo)
	}
}

// A plan has no pull requests. That is an answer to a sweep, which may then go
// on by each worktree's own state, but never evidence that one was merged.
func TestPlanHasNoPullRequests(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file"}}`)
	c.connect = connect
	if heads, err := c.OpenPRHeads(t.Context()); err != nil || len(heads) != 0 {
		t.Errorf("open heads %q, %v", heads, err)
	}
	if merged, err := c.MergedPRs(t.Context(), 7); len(merged) != 0 {
		t.Errorf("merged %v, %v", merged, err)
	}
	for verb, args := range map[string][]string{"pr-closes-issue": {"9", "7"}, "pr-is-draft": {"9"}, "pr-ci-runs": {"9"}} {
		out, err := c.Do(t.Context(), verb, args, nil)
		if ExitCode(err) != 2 || len(out) != 0 || !strings.Contains(err.Error(), verb+": not supported for provider file") {
			t.Errorf("%s: %q, %v", verb, out, err)
		}
	}
}
