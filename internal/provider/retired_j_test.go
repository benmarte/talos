package provider

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// test-repo-derive-no-api.sh AC1, AC2 and AC4 (#1037): with vcs.repo unset the
// repository comes from the origin remote, with no API lookup: a github.com
// remote over https or ssh gives owner/repo. A remote that does not parse (an
// SSH alias) is refused with "set vcs.repo" rather than looked up, and nothing
// reaches the adapter; vcs.repo in config beats the remote.
func TestRetiredJ_RepositoryFromTheOriginRemote(t *testing.T) {
	for _, c := range []struct {
		name, config, remote, want string
	}{
		{"https", `{"vcs":{"provider":"github"}}`, "https://github.com/acme/widget.git", "acme/widget"},
		{"scp ssh", `{"vcs":{"provider":"github"}}`, "git@github.com:acme/widget.git", "acme/widget"},
		{"ssh url", `{"vcs":{"provider":"github"}}`, "ssh://git@github.com/acme/widget", "acme/widget"},
		{"an SSH alias", `{"vcs":{"provider":"github"}}`, "git@gh-work:widget", ""},
		{"vcs.repo beats the remote", `{"vcs":{"provider":"github","repo":"other/name"}}`, "git@github.com:acme/widget.git", "other/name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := client(t, c.config, "GITHUB_TOKEN=chosen")
			for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", c.remote}} {
				cmd := exec.Command("git", args...)
				cmd.Dir, cmd.Env = cl.opts.Dir, slices.Clone(cl.env)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			var repos []string
			cl.connect = func(name string, o options) (adapter, error) {
				repos = append(repos, o.Repo)
				return transport(func(string, []string, []byte) ([]byte, error) { return []byte("ok"), nil }), nil
			}
			_, err := cl.Do(t.Context(), "read-comments", []string{"3"}, nil)
			if c.want == "" {
				if err == nil || len(repos) != 0 || !strings.Contains(err.Error(), "set vcs.repo") {
					t.Errorf("an unparseable remote: repos %v, err %v", repos, err)
				}
				return
			}
			if err != nil || !slices.Equal(repos, []string{c.want}) {
				t.Errorf("repos %v, err %v, want %s", repos, err, c.want)
			}
		})
	}
}
