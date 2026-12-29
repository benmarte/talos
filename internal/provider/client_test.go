package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
)

type transport func(string, []string, []byte) ([]byte, error)

func (f transport) Do(_ context.Context, verb string, args []string, input []byte) ([]byte, error) {
	return f(verb, args, input)
}

func load(t *testing.T, text string, extra ...string) (*Client, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	env := append([]string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, extra...)
	cfg, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Open(t.Context(), dir, env, cfg)
	if c != nil {
		c.connect = func(name string, _ options) (adapter, error) {
			t.Fatalf("unexpected adapter: %s", name)
			return nil, nil
		}
	}
	return c, err
}

func client(t *testing.T, text string, extra ...string) *Client {
	t.Helper()
	c, err := load(t, text, extra...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMixedTransports(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github","tracker":"github-api","ci":"github-api","repo":"other/repo","token_env":"BOT"}}`,
		"PIPELINE_REPO=acme/widget", "PIPELINE_BASE_BRANCH=release/v2", "BOT=chosen", "GITHUB_TOKEN=wrong")
	var names []string
	c.connect = func(name string, o options) (adapter, error) {
		names = append(names, name)
		if o.Repo != "acme/widget" || o.Base != "release/v2" || o.Token != "chosen" {
			t.Fatal("resolved repository, base or credential did not reach the adapter")
		}
		return transport(func(verb string, args []string, input []byte) ([]byte, error) {
			if verb == "comment-issue" {
				if string(input) != "hello\n" || !slices.Equal(args, []string{"3", "--body-file", "-"}) {
					t.Fatal("body handoff changed")
				}
				return []byte("partial"), fmt.Errorf("uncertain: %w", failure{7, "rate limited"})
			}
			return []byte("ok"), nil
		}), nil
	}
	for _, tc := range []struct {
		verb string
		args []string
		want string
	}{
		{"list-issues", nil, "github-api"},
		{"read-comments", []string{"3", "--work-item"}, "github-api"},
		{"read-comments", []string{"3"}, "github"},
		{"assign-pr", []string{"3"}, "github"},
		{"cancel-ref-runs", []string{strings.Repeat("a", 40)}, "github-api"},
		{"comment-issue", []string{"3", "--body-file", "-"}, "github-api"},
	} {
		names = nil
		out, err := c.Do(t.Context(), tc.verb, tc.args, []byte("hello\n"))
		if !slices.Equal(names, []string{tc.want}) {
			t.Fatalf("%s dispatched to %v", tc.verb, names)
		}
		if tc.verb == "comment-issue" {
			if ExitCode(err) != 7 || string(out) != "partial" {
				t.Fatalf("lost provider result: %q, %v", out, err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

func TestIncompatiblePlansRemainOffline(t *testing.T) {
	for _, tc := range []struct{ entry, reason string }{
		{`"source":["git"]`, "unsupported-source"},
		{`"tracker":"gitlab"`, "incompatible-tracker"},
		{`"review":"azure"`, "incompatible-review"},
		{`"ci":"sensitive-value"`, "incompatible-ci"},
		{`"ci":"file"`, "file-ci-requires-checks"},
	} {
		c := client(t, `{"vcs":{`+tc.entry+`,"token_command":"touch invoked; echo sensitive-value"}}`)
		out, err := c.Do(t.Context(), "capabilities", nil, nil)
		var report plan
		if ExitCode(err) != 2 || json.Unmarshal(out, &report) != nil || report.Compatible || report.Reason != tc.reason {
			t.Fatalf("%s: unexpected report %s: %v", tc.reason, out, err)
		}
		_, err = c.Do(t.Context(), "comment-pr", []string{"3", "message"}, nil)
		if ExitCode(err) != 2 || strings.Contains(fmt.Sprintf("%s %v %#v", out, err, c), "sensitive-value") {
			t.Fatal("write not refused safely")
		}
		if _, err := os.Stat(filepath.Join(c.opts.Dir, "invoked")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("credential command ran before refusal")
		}
	}
	for _, bad := range []string{`{broken`, `{"vcs":false}`, `{"vcs":{"token_command":["echo"]}}`} {
		if c, err := load(t, bad); c != nil || ExitCode(err) != 2 {
			t.Fatal("unreadable configuration enabled a provider")
		}
	}
}

func TestCredentialFailureNeverFallsBack(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r","token_command":"touch invoked; echo sensitive-value; echo sensitive-value >&2; exit 1"}}`,
		"GH_TOKEN=operator", "TALOS_MERGE_PR_LABELS=")
	out, err := c.Do(t.Context(), "capabilities", nil, nil)
	if err != nil || strings.Contains(string(out), "sensitive-value") {
		t.Fatal("capabilities disclosed a credential command")
	}
	path := filepath.Join(c.opts.Dir, "invoked")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("open or capabilities executed a command")
	}
	_, err = c.Do(t.Context(), "merge-pr", []string{"1", "--sha", strings.Repeat("a", 40)}, nil)
	if ExitCode(err) != 5 || !strings.Contains(err.Error(), "token-command-failed") || strings.Contains(err.Error(), "sensitive-value") {
		t.Fatal("pre-dispatch failure was not safely classified")
	}
	for _, env := range []string{"GH_TOKEN=", "GH_TOKEN=sensitive-value\n"} {
		c = client(t, `{"base_branch":"main","vcs":{"tracker":"github-api","repo":"o/r"}}`, env)
		if _, err = c.Do(t.Context(), "list-issues", nil, nil); ExitCode(err) != 1 || strings.Contains(err.Error(), "sensitive-value") {
			t.Fatal("missing or malformed API credential allowed CLI fallback")
		}
	}
}

func TestOfflineFileAndDraftStatus(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file","repo":"owner/project","file":{"source":{"path":"sub/tasks.md"}},"token_command":"exit 1"},
		"merge":{"required_checks":["build","unit tests"]},"comments":{"templates_dir":"custom/comments"}}`,
		"TALOS_REQUIRED_CHECKS=spoof", "TALOS_COMMENT_TEMPLATES_DIR=wrong", "TALOS_BOARD_TOKEN=wrong")
	c.connect = func(name string, o options) (adapter, error) {
		if name != "file" || o.Endpoint != "sub/tasks.md" || o.Repo != "owner/project" || o.Token != "" ||
			!slices.Contains(o.Env, "TALOS_REQUIRED_CHECKS=build\nunit tests") || !slices.Contains(o.Env, "TALOS_COMMENT_TEMPLATES_DIR=custom/comments") ||
			slices.Contains(o.Env, "TALOS_REQUIRED_CHECKS=spoof") || slices.Contains(o.Env, "TALOS_COMMENT_TEMPLATES_DIR=wrong") || slices.Contains(o.Env, "TALOS_BOARD_TOKEN=wrong") {
			t.Fatal("file tracker did not receive the offline source")
		}
		return transport(func(string, []string, []byte) ([]byte, error) {
			return []byte(`[{"number":5}]`), nil
		}), nil
	}
	if out, err := c.Do(t.Context(), "list-issues", nil, nil); err != nil || !strings.Contains(string(out), `"number":5`) {
		t.Fatalf("offline listing: %v", err)
	}

	c = client(t, `{"base_branch":"main","vcs":{"repo":"o/r"}}`, "GH_TOKEN=fixture")
	var reply string
	c.connect = func(string, options) (adapter, error) {
		return transport(func(string, []string, []byte) ([]byte, error) {
			return []byte(reply), errors.New("not a draft")
		}), nil
	}
	for _, reply = range []string{"", "ready\nextra\n", "draft\n", "ready\n"} {
		out, err := c.Do(t.Context(), "pr-is-draft", []string{"5"}, nil)
		if reply == "ready\n" {
			if ExitCode(err) != 1 || string(out) != reply {
				t.Fatal("ready verdict discarded")
			}
		} else if ExitCode(err) != 2 || len(out) != 0 {
			t.Fatal("unverified draft treated as ready")
		}
	}
}

func TestFileBoundary(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file","file":{"source":{"path":"sub/tasks.md"}}}}`, "TALOS_RESULT_READONLY=1")
	for _, verb := range []string{"list-issues", "view-issue", "label-pr", "list-needs-owner", "future-verb"} {
		if _, err := c.Do(t.Context(), verb, nil, nil); ExitCode(err) != 2 {
			t.Fatalf("read-only allowed %s", verb)
		}
	}
	c = client(t, `{"vcs":{"provider":"gitlab","ci":"file"},"merge":{"required_checks":["build"]}}`)
	for verb, code := range map[string]int{"cancel-pr-runs": 2, "rerun-ci": 1, "pr-ci-runs": 2, "ref-checks-required": 3} {
		if _, err := c.Do(t.Context(), verb, []string{"--bad"}, nil); ExitCode(err) != code {
			t.Fatalf("%s: %v", verb, err)
		}
	}
}

func TestLocalEvidenceIsBoundToTheHead(t *testing.T) {
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\nprintf '%s\\n' \"$COMMON\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := client(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r","ci":"file"},"merge":{"required_checks":["build"]}}`,
		"GITHUB_TOKEN=chosen", "PATH="+dir, "COMMON="+dir)
	checks := filepath.Join(dir, "talos-checks")
	if err := os.Mkdir(checks, 0700); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	path := filepath.Join(checks, head+".tsv")
	var after string
	var reads int
	c.connect = func(name string, _ options) (adapter, error) {
		return transport(func(verb string, args []string, _ []byte) ([]byte, error) {
			if name != "github-api" || verb != "pr-head" || !slices.Equal(args, []string{"3"}) {
				t.Fatal("local checks leaked to hosted CI")
			}
			reads++
			if reads == 1 {
				return []byte(head + "\n"), nil
			}
			return []byte(after + "\n"), nil
		}), nil
	}
	check := func(want int) {
		t.Helper()
		reads = 0
		if out, err := c.Do(t.Context(), "pr-checks-required", []string{"3"}, nil); ExitCode(err) != want || len(out) != 0 {
			t.Fatalf("want %d, got %q, %v", want, out, err)
		}
	}
	for _, tc := range []struct {
		data string
		code int
	}{
		{"build\tpass\t1s\t\noptional\tfail\t1s\t\n", 0},
		{"build\tcancel\t1s\t\n", 1},
		{"build\tfail\t1s\t\nbuild\tpass\t1s\t\n", 2},
		{"build\tskipping\t1s\t\n", 2},
		{"other\tpass\t1s\t\n", 2},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		after = head
		check(tc.code)
	}
	if err := os.WriteFile(path, []byte("build\tpass\t1s\t\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after = strings.Repeat("b", 40)
	check(2)
	after = head
	if err := os.Rename(path, path+".green"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".green", path); err != nil {
		t.Fatal(err)
	}
	check(2)
}

func TestAzureRepositoryNames(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nprintf '%s\\n' \"$ORIGIN\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ repo, remote, want string }{
		{"Team Project/Source%20Repo", "", "Source%20Repo"},
		{"", "https://dev.azure.com/org/Team%20Project/_git/Source%20Repo.git", "Source Repo"},
		{"", "git@ssh.dev.azure.com:v3/org/Team%20Project/Source%2520Repo", "Source%20Repo"},
		{"", "git@ssh.dev.azure.com:v3/org/Team%20Project/Source%2FRepo", ""},
	} {
		c := client(t, `{"base_branch":"main","vcs":{"provider":"azure","repo":"`+tc.repo+`","azure":{"org_url":"https://dev.azure.com/org","project":"Team Project"}}}`,
			"PATH="+bin, "ORIGIN="+tc.remote, "AZURE_DEVOPS_EXT_PAT=chosen")
		c.connect = func(name string, o options) (adapter, error) {
			if tc.want == "" || name != "azure" || o.Repo != tc.want || o.Project != "Team Project" || o.Token != "chosen" {
				t.Fatal("wrong Azure scope or credential")
			}
			return transport(func(string, []string, []byte) ([]byte, error) { return []byte("[]"), nil }), nil
		}
		_, err := c.OpenPRHeads(t.Context())
		if (err == nil) != (tc.want != "") {
			t.Fatalf("unexpected Azure outcome: %v", err)
		}
	}
}

func TestLaneReadsRequireCompleteLists(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"provider":"gitlab","repo":"org/sub/project"}}`, "GITLAB_TOKEN=chosen")
	head := strings.Repeat("b", 40)
	var reply string
	c.connect = func(name string, o options) (adapter, error) {
		if name != "gitlab" || o.Repo != "org/sub/project" || o.Token != "chosen" {
			t.Fatal("wrong GitLab target")
		}
		return transport(func(verb string, args []string, _ []byte) ([]byte, error) {
			if verb == "find-pr" && !slices.Equal(args, []string{"5", "merged"}) {
				t.Fatalf("wrong merged filter: %v", args)
			}
			return []byte(reply), nil
		}), nil
	}
	for _, reply = range []string{"null", `[{"headRefName":"other"},{}]`, `[{"headRefName":"other"}`} {
		if got, err := c.OpenPRHeads(t.Context()); err == nil || got != nil {
			t.Fatal("bad list authorized branch deletion")
		}
	}
	reply = `{"state":"MERGED","headRefName":"fix/issue-5-bug","headRefOid":"` + head + `"}` + "\n"
	got, err := c.MergedPRs(t.Context(), 5)
	if err != nil || !slices.Equal(got, []lanes.PullRequest{{Branch: "fix/issue-5-bug", Head: head}}) {
		t.Fatalf("merged proof: %v %v", got, err)
	}
	reply += "{broken"
	if got, err := c.MergedPRs(t.Context(), 5); err == nil || got != nil {
		t.Fatal("partial merged history authorized branch deletion")
	}
}

// fakeGlab installs a synthetic glab that records its argv and stdin in dir
// and answers with reply and exit code. It never runs a real glab.
func fakeGlab(t *testing.T, dir, body string) {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + dir + "/argv'\n/bin/cat > '" + dir + "/stdin'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "glab"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func cannedGlab(t *testing.T, dir, reply string, code int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "reply"), []byte(reply), 0600); err != nil {
		t.Fatal(err)
	}
	fakeGlab(t, dir, "/bin/cat '"+dir+"/reply'\nexit "+fmt.Sprint(code))
}

func glabRan(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, "argv"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

const glabSecret = "glpat-synthetic-value"

func TestGitLabLoginUsesTheCredentialHelper(t *testing.T) {
	bin := t.TempDir()
	cannedGlab(t, bin, "protocol=https\nhost=gitlab.example.com\nusername=oauth2\npassword="+glabSecret+"\n", 0)
	c := client(t, `{"vcs":{"provider":"gitlab"}}`, "PATH="+bin)
	token, err := c.credential(t.Context(), "gitlab", "https://gitlab.example.com/api/v4")
	if err != nil || token != glabSecret {
		t.Fatalf("token not read from the helper: %v", err)
	}
	argv, _ := os.ReadFile(filepath.Join(bin, "argv"))
	stdin, _ := os.ReadFile(filepath.Join(bin, "stdin"))
	if string(argv) != "auth\ngit-credential\nget\n" {
		t.Fatalf("argv = %q", argv)
	}
	if string(stdin) != "protocol=https\nhost=gitlab.example.com\n\n" {
		t.Fatalf("stdin = %q", stdin)
	}
}

func TestGitLabLoginIsBoundToTheEndpointHost(t *testing.T) {
	bin := t.TempDir()
	cannedGlab(t, bin, "password="+glabSecret+"\n", 0)
	c := client(t, `{"base_branch":"main","vcs":{"provider":"gitlab","repo":"group/app"}}`,
		"PATH="+bin, "GITLAB_HOST=self.example.org")
	var got options
	c.connect = func(name string, o options) (adapter, error) {
		got = o
		return transport(func(string, []string, []byte) ([]byte, error) { return []byte("[]"), nil }), nil
	}
	if _, err := c.Do(t.Context(), "list-issues", nil, nil); err != nil {
		t.Fatal(err)
	}
	stdin, _ := os.ReadFile(filepath.Join(bin, "stdin"))
	if got.Token != glabSecret || got.Endpoint != "https://self.example.org" || string(stdin) != "protocol=https\nhost=self.example.org\n\n" {
		t.Fatalf("helper not bound to the API host: endpoint %q, stdin %q", got.Endpoint, stdin)
	}
	for _, endpoint := range []string{
		"", "gitlab.com", "http://gitlab.com", "ssh://gitlab.com", "https:gitlab.com", "https://",
		"https://user@gitlab.com", "https://user:pw@gitlab.com", "https://gitlab.com:8443", "https://gitlab.com:",
		"https://[::1]", "https://[::1]:443", "https://bad_host.example", "https://gitlab.com.", "https://-gitlab.com",
		"https://gitlab.com%0a", "https://git lab.com", "https://gitlab.com\nhost=evil.example", "https://gitlab.com\r",
		"https://gitlab.com%00", "https://xn--\t.com",
	} {
		_ = os.Remove(filepath.Join(bin, "argv"))
		c := client(t, `{"vcs":{"provider":"gitlab"}}`, "PATH="+bin)
		if token, err := c.credential(t.Context(), "gitlab", endpoint); token != "" || err != nil || glabRan(t, bin) {
			t.Fatalf("%q: unsafe endpoint reached the helper (token %t, %v)", endpoint, token != "", err)
		}
	}
}

func TestGitLabTokenVariablesWinOverTheHelper(t *testing.T) {
	bin := t.TempDir()
	cannedGlab(t, bin, "password="+glabSecret+"\n", 0)
	for _, tc := range []struct {
		config, want string
		env          []string
	}{
		{`{"vcs":{"provider":"gitlab"}}`, "chosen", []string{"GITLAB_TOKEN=chosen"}},
		{`{"vcs":{"provider":"gitlab"}}`, "chosen", []string{"GITLAB_ACCESS_TOKEN=chosen"}},
		{`{"vcs":{"provider":"gitlab"}}`, "chosen", []string{"OAUTH_TOKEN=chosen"}},
		{`{"vcs":{"provider":"gitlab","token_env":"BOT"}}`, "chosen", []string{"BOT=chosen", "GITLAB_TOKEN=wrong"}},
		{`{"vcs":{"provider":"gitlab","token_env":"BOT"}}`, "chosen", []string{"GITLAB_TOKEN=chosen"}},
		// A named but unset variable is an identity request: no stored login.
		{`{"vcs":{"provider":"gitlab","token_env":"BOT"}}`, "", nil},
		{`{"vcs":{"provider":"gitlab","token_command":"echo chosen"}}`, "chosen", nil},
	} {
		_ = os.Remove(filepath.Join(bin, "argv"))
		c := client(t, tc.config, append([]string{"PATH=" + bin}, tc.env...)...)
		token, err := c.credential(t.Context(), "gitlab", "https://gitlab.com")
		if err != nil || token != tc.want || glabRan(t, bin) {
			t.Fatalf("%s %v: precedence broken (ran %t, %v)", tc.config, tc.env, glabRan(t, bin), err)
		}
	}
}

func TestGitLabHelperRepliesAreParsedStrictly(t *testing.T) {
	pad := strings.Repeat("a", maxCredentialReply)
	for name, tc := range map[string]struct {
		reply string
		code  int
	}{
		"no password":       {"protocol=https\nhost=gitlab.com\nusername=oauth2\n", 0},
		"two passwords":     {"password=" + glabSecret + "\npassword=" + glabSecret + "\n", 0},
		"empty password":    {"password=\n", 0},
		"blank password":    {"password=  \n", 0},
		"malformed line":    {"password=" + glabSecret + "\n" + glabSecret + "\n", 0},
		"carriage return":   {"password=" + glabSecret + "\r\n", 0},
		"nul":               {"password=" + glabSecret + "\x00\n", 0},
		"control in value":  {"password=" + glabSecret + "\x01\n", 0},
		"control elsewhere": {"username=a\tb\npassword=" + glabSecret + "\n", 0},
		"other host":        {"protocol=https\nhost=evil.example\npassword=" + glabSecret + "\n", 0},
		"other protocol":    {"protocol=http\nhost=gitlab.com\npassword=" + glabSecret + "\n", 0},
		"line after blank":  {"username=oauth2\n\npassword=" + glabSecret + "\n", 0},
		"invalid utf-8":     {"password=" + glabSecret + "\xff\n", 0},
		"oversize":          {"username=" + pad + "\npassword=" + glabSecret + "\n", 0},
		"non-zero exit":     {"password=" + glabSecret + "\n", 1},
		"empty reply":       {"", 0},
	} {
		bin := t.TempDir()
		cannedGlab(t, bin, tc.reply, tc.code)
		c := client(t, `{"base_branch":"main","vcs":{"provider":"gitlab","repo":"group/app"}}`, "PATH="+bin)
		token, err := c.credential(t.Context(), "gitlab", "https://gitlab.com")
		if token != "" || err != nil || !glabRan(t, bin) {
			t.Fatalf("%s: reply accepted or helper not run (token %t, %v)", name, token != "", err)
		}
		// The refusal reaches the adapter as no token, and nothing that
		// fails afterwards can quote the helper's reply.
		c.connect = func(_ string, o options) (adapter, error) {
			if o.Token != "" {
				t.Fatalf("%s: refused reply became a token", name)
			}
			return nil, failure{1, "no credential"}
		}
		out, err := c.Do(t.Context(), "list-issues", nil, nil)
		if err == nil || strings.Contains(string(out)+err.Error()+fmt.Sprintf("%#v", c), glabSecret) {
			t.Fatalf("%s: refusal leaked the reply or succeeded: %v", name, err)
		}
	}
}

func TestGitLabHelperTimeoutMeansNoToken(t *testing.T) {
	bin := t.TempDir()
	fakeGlab(t, bin, "exec /bin/sleep 30")
	c := client(t, `{"vcs":{"provider":"gitlab"}}`, "PATH="+bin)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	token, err := c.credential(ctx, "gitlab", "https://gitlab.com")
	if token != "" || err != nil || !glabRan(t, bin) || time.Since(start) > 10*time.Second {
		t.Fatalf("timed-out helper gave a token or hung: %v", err)
	}
}

func TestGitLabHelperIgnoresRelativePathEntries(t *testing.T) {
	bin := t.TempDir()
	cannedGlab(t, bin, "password="+glabSecret+"\n", 0)
	c := client(t, `{"vcs":{"provider":"gitlab"}}`, "PATH=.:rel")
	for _, dir := range []string{c.opts.Dir, filepath.Join(c.opts.Dir, "rel")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		cannedGlab(t, dir, "password=relative-value\n", 0)
	}
	if token, err := c.credential(t.Context(), "gitlab", "https://gitlab.com"); token != "" || err != nil || glabRan(t, c.opts.Dir) {
		t.Fatal("a relative PATH entry supplied the helper")
	}
	c = client(t, `{"vcs":{"provider":"gitlab"}}`, "PATH=.:"+bin)
	cannedGlab(t, c.opts.Dir, "password=relative-value\n", 0)
	if token, err := c.credential(t.Context(), "gitlab", "https://gitlab.com"); token != glabSecret || err != nil || glabRan(t, c.opts.Dir) {
		t.Fatal("the absolute PATH entry's helper was not the one run")
	}
}
