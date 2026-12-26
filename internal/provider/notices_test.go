package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnerGateMarkerRestrictedToIssueSync(t *testing.T) {
	c := client(t, `{"design":{"approval":"owner"},"vcs":{"provider":"github-api","repo":"o/r"},"base_branch":"main"}`,
		"GH_TOKEN=fixture", "TALOS_DESIGN_SYNC=1")
	writes := 0
	c.connect = func(name string, o options) (adapter, error) {
		o.Client.Transport = pullTransport(func(r *http.Request) *http.Response {
			if r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/7" {
				return pullAnswer(200, `{"number":7,"state":"open"}`)
			}
			if r.Method != "POST" || r.URL.Path != "/repos/o/r/issues/7/comments" {
				t.Fatalf("unexpected dispatch: %s %s", r.Method, r.URL.Path)
			}
			writes++
			return pullAnswer(201, `{"id":123,"html_url":"https://github.com/o/r/issues/7#issuecomment-123"}`)
		})
		return connect(name, o)
	}
	args := []string{"7", "<!-- talos:owner-design -->"}
	trusted := WithDesignSync(t.Context())
	if _, err := c.Do(trusted, "comment-issue", args, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(trusted, "comment-pr", args, nil); err == nil {
		t.Fatal("issue sync authorized a PR marker")
	}
	if _, err := c.Do(t.Context(), "comment-issue", args, nil); err == nil || writes != 1 {
		t.Fatalf("owner gate leaked across requests: %v, writes=%d", err, writes)
	}
}

func TestSpecReviewAndIdentityNoticesAreRequestScoped(t *testing.T) {
	for _, host := range []string{"github-api", "gitlab"} {
		t.Run(host, func(t *testing.T) {
			// The token deliberately occurs in the adapter's trust advice.
			c := client(t, `{"base_branch":"main","vcs":{"provider":"`+host+`","repo":"o/r"}}`,
				"GH_TOKEN=github-actions", "GITLAB_TOKEN=github-actions", "GITLAB_HOST=git.example.test",
				"TALOS_DESIGN_REVIEW=1", "TALOS_DESIGN_REVIEW=owner")
			c.connect = func(name string, o options) (adapter, error) {
				o.Client.Transport = pullTransport(func(r *http.Request) *http.Response {
					switch {
					case strings.HasSuffix(r.URL.Path, "/issues/7"):
						return pullAnswer(200, `{"number":7,"iid":7,"title":"Release","labels":[]}`)
					case strings.HasSuffix(r.URL.Path, "/comments"):
						return pullAnswer(200, `[]`)
					case strings.HasSuffix(r.URL.Path, "/notes"):
						return pullAnswer(200, `[{"id":3,"body":"Discussion","url":"https://git.example.test/note/3"}]`)
					case strings.HasSuffix(r.URL.Path, "/user"):
						return pullAnswer(401, `{"message":"unauthorized"}`)
					default:
						t.Fatalf("unexpected spec request: %s", r.URL.Path)
						return nil
					}
				})
				return connect(name, o)
			}
			var notices []string
			ctx := WithNotices(t.Context(), func(line string) { notices = append(notices, line) })
			for _, mode := range []string{"0", "owner", "1", ""} {
				call := ctx
				if mode != "" {
					call = WithDesignReview(ctx, mode)
				}
				notices = nil
				out, err := c.Do(call, "view-issue", []string{"7", "--spec"}, nil)
				var doc map[string]json.RawMessage
				if err != nil || json.Unmarshal(out, &doc) != nil || string(doc["title"]) != `"Release"` {
					t.Fatalf("mode %q corrupted the spec: %v", mode, err)
				}
				if (doc["design_version"] != nil) != (mode != "0") || (doc["design_owner"] != nil) != (mode == "owner" || mode == "") {
					t.Fatalf("wrong review evidence in mode %q", mode)
				}
				text := strings.Join(notices, "\n")
				if strings.Count(text, "every marker is rejected") != 1 || strings.Contains(text, "github-actions") || !strings.Contains(text, "[redacted]") {
					t.Fatal("missing, duplicated or unredacted trust warning")
				}
			}
			if host == "gitlab" {
				// GitLab includes note URLs in owner mode. A non-spec verb
				// must still use the inherited setting even on a scoped context.
				out, err := c.Do(WithDesignReview(ctx, "0"), "read-comments", []string{"7", "--work-item"}, nil)
				if err != nil || !strings.Contains(string(out), "https://git.example.test/note/3") {
					t.Fatal("review mode leaked into read-comments")
				}
			}
		})
	}
}

func TestCappedGitHubReadReportsPartialAnswer(t *testing.T) {
	page := 1
	c := pullClient(t, "github-api", func(r *http.Request) *http.Response {
		page++
		resp := pullAnswer(200, `[]`)
		resp.Header.Set("Link", fmt.Sprintf(`<https://api.github.com/repos/acme/widget/pulls?page=%d>; rel="next"`, page))
		return resp
	})
	var notices []string
	ctx := WithNotices(t.Context(), func(line string) { notices = append(notices, line) })
	out, err := c.Do(ctx, "find-pr", []string{"7"}, nil)
	if err != nil || len(out) != 0 || len(notices) != 1 || !strings.Contains(notices[0], "WARNING result capped") || strings.Contains(notices[0], "\n") {
		t.Fatalf("empty result lost its page cap warning: %v, %q", err, notices)
	}
}

func TestAzureNoticeRedactsSelectedToken(t *testing.T) {
	c := client(t, `{"base_branch":"main","vcs":{"provider":"azure","repo":"r","azure":{"org_url":"https://dev.azure.com/org","project":"team"}}}`,
		"AZURE_DEVOPS_EXT_PAT=private-fixture")
	c.connect = func(name string, o options) (adapter, error) {
		o.Client.Transport = pullTransport(func(*http.Request) *http.Response {
			t.Fatal("invalid issue must not be assigned")
			return nil
		})
		return connect(name, o)
	}
	var notes []string
	ctx := WithNotices(t.Context(), func(line string) { notes = append(notes, line) })
	out, err := c.Do(ctx, "assign-issue", []string{"private-fixture"}, nil)
	if err != nil || len(out) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "[redacted]") || strings.Contains(notes[0], "private-fixture") {
		t.Fatal("Azure assignment notice was lost or disclosed a credential")
	}
}

func TestFileFallbackNoticeOnlyOnSuccess(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file","file":{"source":{"path":"plan.md"}}}}`)
	c.connect = connect
	if err := os.WriteFile(filepath.Join(c.opts.Dir, "plan.md"), []byte("- [ ] Release <!-- id: 7 -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var notes []string
	ctx := WithNotices(t.Context(), func(line string) { notes = append(notes, line) })
	if _, err := c.Do(ctx, "view-issue", []string{"8", "--spec"}, nil); err == nil || len(notes) != 0 {
		t.Fatal("failed read delivered a success notice")
	}
	out, err := c.Do(ctx, "view-issue", []string{"7", "--spec"}, nil)
	if err != nil || !strings.Contains(string(out), "title: Release") || len(notes) != 1 || !strings.Contains(notes[0], "falling back to full view-issue") {
		t.Fatalf("file fallback: %v, %q", err, notes)
	}
}
