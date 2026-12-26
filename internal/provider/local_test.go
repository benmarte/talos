package provider

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAzureBoardsTagPreviewPreservesUnrelatedTagsWithoutRepository(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/org","project":"Team"}}}`, "AZURE_DEVOPS_EXT_PAT=fixture")
	c.connect = func(name string, o options) (adapter, error) {
		o.Client.Transport = previewTransport{read: pullTransport(func(req *http.Request) *http.Response {
			if req.Method != "GET" || !strings.HasSuffix(strings.ToLower(req.URL.Path), "/_apis/wit/workitems/7") {
				t.Fatalf("unexpected preview request: %s %s", req.Method, req.URL.Path)
			}
			return pullAnswer(200, `{"id":7,"fields":{"System.Tags":"keep; pipeline:ready"}}`)
		})}
		return connect(name, o)
	}
	out, err := c.Do(t.Context(), "label-issue", []string{"7", "--remove", "pipeline:ready", "--add", "pipeline:dev", "--dry-run"}, nil)
	if err != nil || !strings.Contains(string(out), `"value": "keep; pipeline:dev"`) || !strings.Contains(string(out), `"op": "replace"`) {
		t.Fatalf("tag preview: %s, %v", out, err)
	}
}

func TestScopedFallbackAndMalformedQueuePinBeforeAuthentication(t *testing.T) {
	for _, host := range []string{"gitlab", "azure", "file"} {
		c := client(t, `{"vcs":{"provider":"`+host+`"}}`, "PATH=")
		for _, verb := range []string{"list-issues", "list-needs-owner"} {
			_, err := c.Do(t.Context(), verb, []string{"--issue", "7"}, nil)
			if ExitCode(err) != 2 || !strings.Contains(err.Error(), "--issue is not implemented for provider "+host) {
				t.Errorf("%s %s: %v", host, verb, err)
			}
		}
		_, err := c.Do(t.Context(), "enqueue-pr", []string{"7", "--sha", "abc"}, nil)
		if ExitCode(err) != 1 || !strings.Contains(err.Error(), "nothing queued") {
			t.Errorf("%s queue: %v", host, err)
		}
	}
}

func TestMissingCredentialsDoNotTurnUnreadableBatchIntoEmptyBatch(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"org/example","token_env":"UNSET"},"merge":{"required_checks":["test"]}}`, "PATH=")
	out, err := c.Do(t.Context(), "batch-members", []string{"7"}, nil)
	if ExitCode(err) != 3 || len(out) != 0 {
		t.Fatalf("batch: %q, %v", out, err)
	}
	out, err = c.Do(t.Context(), "ci-failure-excerpt", []string{"7"}, nil)
	if err != nil || !strings.HasPrefix(string(out), "ci-failure-excerpt: unavailable (") || strings.Count(string(out), "\n") != 1 {
		t.Fatalf("excerpt: %q, %v", out, err)
	}
}

func TestCommonVerbsWithoutRepositoryOrCredentials(t *testing.T) {
	for _, host := range []string{"file", "github", "github-api", "gitlab", "azure"} {
		c := client(t, `{"vcs":{"provider":"`+host+`"},"merge":{"forbidden_files":["*.local"],"forbidden_files_allow":[".env.example"]}}`)
		title := strings.Repeat("A", 39) + " + more"
		out, err := c.Do(t.Context(), "slug-for", []string{title}, nil)
		if err != nil || string(out) != strings.Repeat("a", 39)+"\n" {
			t.Errorf("%s slug: %q %v", host, out, err)
		}
		_, err = c.Do(t.Context(), "renders-mermaid", nil, nil)
		if (err == nil) != (host != "file" && host != "azure") {
			t.Errorf("%s diagram: %v", host, err)
		}
		paths := "ok\x00\x00src/.env.example\x00src/.ENV\x00ok\r\nx.LoCaL \x00bad\xff.pem\x00"
		out, err = c.Do(t.Context(), "forbidden-files-judge", nil, []byte(paths))
		if err != nil || string(out) != "judged=5\x00src/.ENV\x00ok\r\nx.LoCaL \x00bad\xff.pem\x00" {
			t.Errorf("%s judge: %q %v", host, out, err)
		}
	}
}

func TestForbiddenReplaceAndRejectedAllowList(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file"},"merge":{"forbidden_files_replace":true,"forbidden_files":["vault/*"],"forbidden_files_allow":["vault/example","*"]}}`)
	out, err := c.Do(t.Context(), "forbidden-files-patterns", nil, nil)
	if err != nil || string(out) != "vault/*\n" {
		t.Fatalf("patterns: %q %v", out, err)
	}
	var warnings []string
	ctx := WithNotices(t.Context(), func(line string) { warnings = append(warnings, line) })
	out, err = c.Do(ctx, "forbidden-files-judge", nil, []byte(".env\x00vault/example\x00vault/sub/entry\x00"))
	if err != nil || string(out) != "judged=3\x00vault/example\x00vault/sub/entry\x00" || len(warnings) != 1 || !strings.Contains(warnings[0], "would exempt 'vault/x'") {
		t.Fatalf("judge: %q %v %v", out, err, warnings)
	}
}

func TestPreviewNeverPublishesOrJournals(t *testing.T) {
	for _, host := range []string{"file", "github-api", "gitlab", "azure"} {
		c := client(t, `{"base_branch":"main","vcs":{"provider":"`+host+`","repo":"org/project","token_command":"exit 1","azure":{"org_url":"https://dev.azure.com/org","project":"A B"}}}`, "TALOS_WRITE_LOG=writes")
		c.connect = connect
		plan := filepath.Join(c.opts.Dir, "plan.md")
		if err := os.WriteFile(plan, []byte("- [ ] first <!-- id: 3 -->\n"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := c.Do(t.Context(), "comment-issue", []string{"3", "--dry-run", "--body-file", "-"}, []byte("a note"))
		if err != nil || !strings.Contains(string(out), "[dry-run]") || !strings.Contains(string(out), "a note") {
			t.Errorf("%s preview: %q %v", host, out, err)
		}
		if _, err := os.Stat(filepath.Join(c.opts.Dir, "writes")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s journal: %v", host, err)
		}
		if b, err := os.ReadFile(plan); err != nil || strings.Contains(string(b), "a note") {
			t.Fatalf("preview modified plan: %q %v", b, err)
		}
	}
}

func TestLocalChecksPreviewValidatesWaitBeforeHeadLookup(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github-api","ci":"file"},"merge":{"required_checks":["test"]}}`)
	out, err := c.Do(t.Context(), "pr-checks-required", []string{"--wait", "08", "17", "--dry-run"}, nil)
	if err != nil || string(out) != "[dry-run] pr-head 17; read talos-checks/<head>.tsv; recheck pr-head\n" {
		t.Fatalf("preview: %q %v", out, err)
	}
	_, err = c.Do(t.Context(), "pr-checks-required", []string{"17", "--wait", "3601"}, nil)
	if ExitCode(err) != 2 || !strings.Contains(err.Error(), "at most 3600") {
		t.Fatalf("invalid wait: %v", err)
	}
}
