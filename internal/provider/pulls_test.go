package provider

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/review"
)

type pullTransport func(*http.Request) *http.Response

func (f pullTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func pullAnswer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

const (
	pullURL  = "https://api.github.com/repos/acme/widget/pulls/7"
	filesURL = pullURL + "/files?per_page=100"
)

// Exercise the real GitHub adapter without opening any sockets.
func pullClient(t *testing.T, name string, respond pullTransport) *Client {
	t.Helper()
	cfg := `{"base_branch":"main","vcs":{"provider":"github","review":"` + name + `","repo":"acme/widget","token_env":"BOT"}}`
	c := client(t, cfg, "BOT=review-bot", "GH_TOKEN=operator", "TALOS_RESULT_READONLY=1")
	c.connect = func(selected string, o options) (adapter, error) {
		if selected != name {
			t.Fatalf("review read routed to %s, want %s", selected, name)
		}
		o.Client.Transport = pullTransport(func(req *http.Request) *http.Response {
			if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer review-bot" || req.URL.Host != "api.github.com" {
				t.Fatal("unexpected review request method, identity or host")
			}
			return respond(req)
		})
		return connect(selected, o)
	}
	return c
}

func TestReviewPullSource(t *testing.T) {
	for _, name := range []string{"github", "github-api"} {
		t.Run(name, func(t *testing.T) {
			next := "https://api.github.com/repositories/42/pulls/7/files?per_page=100&page=2"
			before, after := strings.Repeat("a", 40), strings.Repeat("b", 40)
			head := before
			c := pullClient(t, name, func(req *http.Request) *http.Response {
				switch req.URL.String() {
				case filesURL:
					resp := pullAnswer(200, `[{"filename":"docs/a","status":"added"}]`)
					resp.Header.Set("Link", "<"+next+`>; rel="next"`)
					return resp
				case next:
					head = after
					return pullAnswer(200, `[{"filename":"docs/b","status":"renamed","previous_filename":"auth/b"}]`)
				case pullURL:
					return pullAnswer(200, `{"head":{"sha":"`+head+`"},"changed_files":2,"title":"Move docs","labels":[{"name":"security"}]}`)
				default:
					t.Fatalf("unexpected GET %s", req.URL)
					return nil
				}
			})
			ctx := t.Context()
			if d, err := c.PullDetail(ctx, 7); err != nil || d.Head != before {
				t.Fatalf("first snapshot: %+v, %v", d, err)
			}
			files, err := c.PullFiles(ctx, 7)
			want := []review.ChangedFile{{Filename: "docs/a", Status: "added"}, {Filename: "docs/b", Status: "renamed", Previous: "auth/b", HasPrevious: true}}
			if err != nil || !slices.Equal(files, want) {
				t.Fatalf("file records: %+v, %v", files, err)
			}
			d, err := c.PullDetail(ctx, 7)
			if err != nil || d.Head != after || d.ChangedFiles != 2 || d.Title != "Move docs" || !d.LabelsRead || !slices.Equal(d.Labels, []string{"security"}) {
				t.Fatalf("post-pagination snapshot: %+v, %v", d, err)
			}
		})
	}
}

func TestReviewPullFilesNeverReturnsAPrefix(t *testing.T) {
	const one = `[{"filename":"docs/a","status":"modified"}]`
	const next = filesURL + "&page=2"
	for _, tc := range []struct {
		name, link string
		status     int
		body       string
	}{
		{"other origin", "https://example.invalid/repos/acme/widget/pulls/7/files?page=2", 0, ""},
		{"other pull", strings.Replace(next, "/7/", "/8/", 1), 0, ""},
		{"skipped page", filesURL + "&page=3", 0, ""},
		{"auth refused", next, 401, "review-bot"},
		{"redirect", next, 302, ""},
		{"partial response", next, 206, `[{"filename":"docs/b","status":"added"}]`},
		{"bad shape", next, 200, `{}`},
		{"missing entry", next, 200, `[null]`},
		{"repeated file", next, 200, one},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := pullClient(t, "github-api", func(req *http.Request) *http.Response {
				calls++
				if calls == 1 && req.URL.String() == filesURL {
					resp := pullAnswer(200, one)
					resp.Header.Set("Link", "<"+tc.link+`>; rel="next"`)
					return resp
				}
				if calls != 2 || tc.status == 0 || req.URL.String() != next {
					t.Fatal("followed an invalid link, retried or changed transport")
				}
				resp := pullAnswer(tc.status, tc.body)
				resp.Header.Set("Location", "https://example.invalid/")
				return resp
			})
			files, err := c.PullFiles(t.Context(), 7)
			if err == nil || files != nil || strings.Contains(err.Error(), "review-bot") {
				t.Fatal("failed read exposed partial evidence or credential")
			}
		})
	}
}

func TestReviewWaiverNeedsFreshCompleteDetail(t *testing.T) {
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, finalHead, count string
		waive                  bool
	}{
		{"complete", head, "1", true},
		{"head moved", strings.Repeat("b", 40), "1", false},
		{"short list", head, "2", false},
		{"invalid count", head, `"1"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := false
			c := pullClient(t, "github", func(req *http.Request) *http.Response {
				switch req.URL.String() {
				case filesURL:
					listed = true
					return pullAnswer(200, `[{"filename":"docs/a","status":"modified"}]`)
				case pullURL:
					if !listed {
						return pullAnswer(200, `{"head":{"sha":"`+head+`"},"changed_files":1}`)
					}
					return pullAnswer(200, `{"head":{"sha":"`+tc.finalHead+`"},"changed_files":`+tc.count+`}`)
				default:
					t.Fatalf("unexpected GET %s", req.URL)
					return nil
				}
			})
			settings := map[string]any{
				"roles.required_when":        map[string]any{"security": []any{"auth/**"}},
				"roles.independent_risk":     true,
				"pipeline.consolidate_roles": false,
			}
			g, err := review.NewGate(review.Options{
				Client: c, Pulls: c, ConsolidationOff: true,
				Config: func(key string) (any, bool) { v, ok := settings[key]; return v, ok },
			})
			if err != nil {
				t.Fatal(err)
			}
			d, err := g.RequiredRoles(t.Context(), 7, []string{"reviewer", "security"})
			if err != nil || slices.Contains(d.Skipped, "security") != tc.waive {
				t.Fatalf("decision: %+v, %v", d, err)
			}
		})
	}
}

func TestReviewPullSourceRefusesBeforeDispatch(t *testing.T) {
	for _, vcs := range []string{
		`"provider":"gitlab"`, `"provider":"azure"`, `"provider":"file"`,
		`"provider":"gitlab","review":"github"`,
		`"provider":"github-api","token_command":"exit 1"`,
	} {
		c := client(t, fmt.Sprintf(`{"base_branch":"main","vcs":{"repo":"acme/widget",%s}}`, vcs), "GH_TOKEN=operator")
		if _, err := c.PullFiles(t.Context(), 7); err == nil {
			t.Fatalf("%s enabled file evidence", vcs)
		}
		if _, err := c.PullDetail(t.Context(), 7); err == nil {
			t.Fatalf("%s enabled detail evidence", vcs)
		}
	}
}
