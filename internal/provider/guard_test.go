package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/landing"
)

// Exercise the real snapshot-bearing call from Land. The queue candidate's
// reads are fixed; only the guarded merge reaches the provider under test.
type queuedLanding struct {
	landing.Git
	landing.Workspace
	landing.Approvals
	client *Client
	grant  landing.Grant
}

func (q queuedLanding) CommonDir(context.Context) (string, error) { return q.client.opts.Dir, nil }
func (q queuedLanding) OriginURL(context.Context) (string, error) {
	return "https://github.com/o/r", nil
}
func (q queuedLanding) RemoteTip(context.Context, string) (string, error) {
	return q.grant.BaseSHA, nil
}

func (q queuedLanding) Do(ctx context.Context, verb string, args []string, input []byte) ([]byte, error) {
	switch verb {
	case "auto-merge-allowed":
		return []byte("allowed"), nil
	case "batch-members":
		return nil, nil
	case "view-issue":
		return []byte(`{"number":9,"state":"open","labels":[{"name":"skip-qa"},{"name":"queued"}]}`), nil
	case "view-pr":
		return []byte(`{"number":12,"baseRefName":"main"}`), nil
	case "pr-is-draft":
		return []byte("ready\n"), failure{1, "ready"}
	case "pr-state":
		return []byte("open\n"), nil
	case "pr-head":
		return []byte(q.grant.Head), nil
	case "merge-pr":
		return q.client.Do(ctx, verb, args, input)
	}
	return nil, fmt.Errorf("unexpected landing verb %s", verb)
}

func TestLandingRefusalDropsOnlyTheUnsentIntent(t *testing.T) {
	g := landing.Grant{
		Verdict: landing.VerdictMerge, PR: 12, Issue: 9, Head: strings.Repeat("a", 40), Base: "main",
		PRLabels: []string{}, IssueLabels: []string{"skip-qa", "queued"},
		BaseSHA: strings.Repeat("b", 40), Tree: strings.Repeat("c", 40),
	}
	auth, err := landing.Authorize(g)
	if err != nil {
		t.Fatal(err)
	}
	for _, setupFailure := range []bool{false, true} {
		env := []string{"GH_TOKEN=fixture", "TALOS_MERGE_ISSUE=1", "TALOS_MERGE_ISSUE=2", "TALOS_MERGE_PR_LABELS=old",
			"TALOS_MERGE_ISSUE_LABELS=old", "TALOS_MERGE_TREE=stale", "TALOS_MERGE_BASE_SHA=stale"}
		if setupFailure {
			env = nil // No credential and no inherited snapshot to classify the setup failure.
		}
		c := client(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r"}}`, env...)
		var calls [][]string
		c.connect = func(_ string, o options) (adapter, error) {
			var guard []string
			for _, entry := range o.Env {
				if strings.HasPrefix(entry, "TALOS_MERGE_") {
					guard = append(guard, entry)
				}
			}
			calls = append(calls, guard)
			return transport(func(string, []string, []byte) ([]byte, error) {
				return []byte("stale\n"), failure{5, "stale"}
			}), nil
		}
		q := queuedLanding{client: c, grant: g}
		svc, err := landing.New(landing.Options{
			Client: q, Git: q, Workspace: q, Approvals: q, ProviderLocks: c.ProviderLocks(),
			Config: func(key string) (any, bool) { return "main", key == "base_branch" },
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.Land(t.Context(), auth, 0, false)
		if err != nil || !res.Sent || res.Pending || res.ExitCode != 5 || res.Outcome != landing.OutcomeRefused {
			t.Fatalf("setup failure %t: result %+v, %v", setupFailure, res, err)
		}
		out, err := c.Do(t.Context(), "merge-pr", []string{"12", "--sha", g.Head}, nil)
		if setupFailure {
			if len(calls) != 0 || ExitCode(err) != 1 {
				t.Fatal("credential failure dispatched or standalone request inherited a guard")
			}
			continue
		}
		want := []string{"TALOS_MERGE_ISSUE=9", "TALOS_MERGE_PR_LABELS=", "TALOS_MERGE_ISSUE_LABELS=skip-qa\nqueued",
			"TALOS_MERGE_BASE_SHA=" + g.BaseSHA, "TALOS_MERGE_TREE=" + g.Tree}
		if len(calls) != 2 || !slices.Equal(calls[0], want) || !slices.Equal(calls[1], env[1:]) || ExitCode(err) != 5 || string(out) != "stale\n" {
			t.Fatalf("scoped merge and direct command: %q, %q, %v", calls, out, err)
		}
	}
}

func TestProviderJournalRecordsOnlyAcceptedWrites(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"repo":"o/r"}}`, "GH_TOKEN=private", "TALOS_WRITE_LOG=writes")
	var result error
	var reply string
	c.connect = func(_ string, _ options) (adapter, error) {
		return transport(func(string, []string, []byte) ([]byte, error) {
			return []byte(reply), result
		}), nil
	}
	for _, tc := range []struct {
		verb string
		code int
	}{
		{"comment-issue", 0}, {"label-issue", 0}, {"view-issue", 0}, {"create-pr", 0}, {"edit-pr-body", 0},
		{"post-threat-model", 0}, {"post-design", 0}, {"comment-pr", 1}, {"create-issue", 7},
		{"merge-pr", 5}, {"merge-pr", 1}, {"merge-pr", 6}, {"close-issue", 0}, {"record-attempt", 0},
	} {
		result, reply = nil, "private output\n"
		if tc.code != 0 {
			result = fmt.Errorf("wrapped: %w", failure{tc.code, "private diagnostic"})
		}
		if tc.verb == "post-design" {
			reply = "post-design: unchanged proposal for #9\n"
		}
		out, err := c.Do(t.Context(), tc.verb, []string{"9", "private argument"}, []byte("private input"))
		if ExitCode(err) != tc.code || string(out) != reply {
			t.Fatalf("%s changed the provider outcome", tc.verb)
		}
	}
	data, err := os.ReadFile(filepath.Join(c.opts.Dir, "writes"))
	if err != nil || string(data) != "comment-issue\ncreate-pr\nedit-pr-body\ncomment-issue\nmerge-pr\nclose-issue\nrecord-attempt\n" {
		t.Fatal("journal lost accepted writes, recorded a failure or exposed private data")
	}
}

type gitlabNotes struct{}

func (gitlabNotes) RoundTrip(req *http.Request) (*http.Response, error) {
	var body string
	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/issues/7"):
		body = `{"iid":7,"web_url":"https://git.example.test/i/7"}`
	case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/issues/7/notes"):
		body = `{"id":31}`
	default:
		return nil, fmt.Errorf("unexpected GitLab request: %s %s", req.Method, req.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestGitLabJournalAppendsOnceAndRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "writes")
	if err := os.Symlink(journal, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{journal, filepath.Join(dir, "link"), filepath.Join(dir, "alias", "writes")} {
		c := client(t, `{"base_branch":"main","vcs":{"provider":"gitlab","repo":"o/r"}}`,
			"GITLAB_HOST=git.example.test", "GITLAB_TOKEN=fixture", "TALOS_WRITE_LOG="+path)
		c.connect = func(name string, o options) (adapter, error) {
			o.Client.Transport = gitlabNotes{}
			return connect(name, o)
		}
		out, err := c.Do(t.Context(), "comment-issue", []string{"7", "private text"}, nil)
		if err != nil || string(out) != "https://git.example.test/i/7#note_31\n" {
			t.Fatalf("GitLab comment: %q, %v", out, err)
		}
		if data, err := os.ReadFile(journal); err != nil || string(data) != "comment-issue\n" {
			t.Fatal("GitLab journal missing, duplicated, or appended through a symlink")
		}
	}
}

func TestBoardUsesOnlyTheSelectedIdentity(t *testing.T) {
	for _, tc := range []struct {
		host, command, want string
		readonly            bool
	}{
		{"github-api", "echo board", "board", false},
		{"github", "echo private >&2; exit 1", "", false},
		{"azure", "echo board", "azure-pat", false},
		{"github", "echo board", "", true},
	} {
		env := []string{"GH_TOKEN=repo", "AZURE_DEVOPS_EXT_PAT=azure-pat"}
		if tc.readonly {
			env = append(env, "TALOS_RESULT_READONLY=1")
		}
		c := client(t, `{"vcs":{"provider":"`+tc.host+`"},"board":{"token_command":"`+tc.command+`"}}`, env...)
		token, err := c.BoardToken(t.Context())
		if token != tc.want || (err == nil) != (tc.want != "") || err != nil && strings.Contains(err.Error(), "private") {
			t.Fatalf("%s: board selected an unauthorized credential or disclosed command output", tc.host)
		}
	}
}
