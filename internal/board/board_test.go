package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(data string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
}

func load(t *testing.T, text string, extra ...string) (*Board, error) {
	t.Helper()
	dir := t.TempDir()
	env := append([]string{
		"PATH=" + dir, "HOME=" + dir, "TALOS_HOME=" + dir + "/home",
		"PIPELINE_CONFIG=" + filepath.Join(dir, "talos.pipeline.json"),
		"GITHUB_TOKEN=fixture", "AZURE_DEVOPS_EXT_PAT=pat",
	}, extra...)
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(t.Context(), dir, env)
	if err != nil {
		return nil, err
	}
	return New(dir, env, cfg, nil)
}

func fixture(t *testing.T, text string, extra ...string) *Board {
	t.Helper()
	b, err := load(t, text, extra...)
	if err != nil {
		t.Fatal(err)
	}
	b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected HTTP request")
		return nil, nil
	})
	return b
}

type recorder struct {
	calls [][]string
	repo  string // resolve-repo's answer; empty: none
}

func (p *recorder) Do(_ context.Context, op string, args []string, _ []byte) ([]byte, error) {
	p.calls = append(p.calls, append([]string{op}, args...))
	if op == "resolve-repo" && p.repo != "" {
		return []byte(p.repo + "\n"), nil
	}
	return nil, nil
}

func (p *recorder) BoardToken(context.Context) (string, error) {
	p.calls = append(p.calls, []string{"token"})
	return "", errors.New("unexpected token lookup")
}

func TestDisabledAndUnknownBoard(t *testing.T) {
	for _, text := range []string{
		`{}`, `{"board":{"project_number":17,"enabled":false}}`,
		`{"vcs":{"provider":"file"},"board":{"project_number":17}}`,
		`{"vcs":{"provider":"gitlab"},"board":{"project_number":17}}`,
		`{"vcs":{"provider":"azure"},"board":{"enabled":false}}`,
	} {
		b := fixture(t, text)
		p := &recorder{}
		b.client = p
		if err := b.Move(t.Context(), 3, "Done"); err != nil || len(p.calls) != 0 {
			t.Fatalf("%s: %v, %v", text, err, p.calls)
		}
	}
	for _, text := range []string{`{`, `{"board":false}`, `{"board":{"enabled":0}}`, `{"board":{"project_number":"bad"}}`} {
		if _, err := load(t, text); err == nil {
			t.Errorf("accepted invalid config: %s", text)
		}
	}
	if _, err := load(t, `{"board":{"project_number":1}}`, "PIPELINE_PROJECT_NUMBER=bad"); err == nil {
		t.Error("invalid override silently disabled the board")
	}
}

func TestClaimAndStageAreIssueOperations(t *testing.T) {
	b := fixture(t, `{"board":{"enabled":false,"stage_label":true}}`)
	p := &recorder{}
	b.client = p
	if err := b.Move(t.Context(), 3, "In progress"); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"threat", "planner", "qa", "-"} {
		if err := b.StageLabel(t.Context(), 3, role); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.calls) != 3 || !slices.Equal(p.calls[0], []string{"assign-issue", "3"}) {
		t.Fatal(p.calls)
	}
	for index, args := range p.calls[1:] {
		if len(args) != 20 || args[0] != "label-issue" || args[1] != "3" {
			t.Fatal(args)
		}
		for i := 2; i < len(args); i += 2 {
			want := "--remove"
			if index == 0 && args[i+1] == "talos:stage:qa" {
				want = "--add"
			}
			if args[i] != want {
				t.Fatal(args)
			}
		}
	}
	if StageStatus("qa", "FAIL", true) != "" || StageStatus("qa", "FAIL", false) != "Blocked" ||
		StageStatus("developer", "PR_OPENED", false) != "In review" || StageStatus("validator", "CONFIRMED", false) != "In progress" {
		t.Fatal("incorrect stage transition")
	}
}

const githubConfig = `{"vcs":{"provider":"github-api","repo":"org/repo","token_env":"BOT"},"board":{"project_number":4,"status_map":{"Blocked":"On hold"}}}`

func page(nodes, info string) string {
	return fmt.Sprintf(`{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":4,"field":{"id":"F","name":"Status","options":[{"name":"On hold","id":"O"}]}}},"repository":{"nameWithOwner":"org/repo","issue":{"id":"I","number":3,"projectItems":{"nodes":%s,"pageInfo":%s}}}}}`, nodes, info)
}

const (
	lastPage = `{"hasNextPage":false}`
	matching = `[{"id":"M","project":{"id":"P"}}]`
	added    = `{"data":{"addProjectV2ItemById":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`
	moved    = `{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"M","project":{"id":"P"},"content":{"id":"I"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O"}}}}}`
)

func TestGitHubMove(t *testing.T) {
	b := fixture(t, githubConfig, "BOT=chosen", "PIPELINE_BOARD_OWNER=team", "TALOS_BOARD_TOKEN=injected")
	calls := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "POST" || req.URL.String() != "https://api.github.com/graphql" || req.Header.Get("Authorization") != "Bearer chosen" {
			t.Fatal("wrong endpoint or credential")
		}
		var q struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
			t.Fatal(err)
		}
		v := q.Variables
		switch calls {
		case 1:
			if v["owner"] != "team" || v["org"] != "org" || v["repo"] != "repo" || v["number"] != float64(3) {
				t.Fatal(v)
			}
			return response(page(`[{"id":"other","project":{"id":"Z"}}]`, `{"hasNextPage":true,"endCursor":"next"}`))
		case 2:
			if v["after"] != "next" {
				t.Fatal(v)
			}
			return response(page("[]", lastPage))
		case 3:
			if !strings.Contains(q.Query, "addProjectV2ItemById") || v["project"] != "P" || v["issue"] != "I" {
				t.Fatal(v)
			}
			return response(added)
		case 4:
			if !strings.Contains(q.Query, "updateProjectV2ItemFieldValue") || v["project"] != "P" || v["field"] != "F" || v["item"] != "M" || v["option"] != "O" {
				t.Fatal(v)
			}
			return response(moved)
		}
		t.Fatal("repeated write")
		return nil, nil
	})
	if err := b.AddIssue(t.Context(), 3, []string{"pipeline:ready", "pipeline:confirmed", "pipeline:blocked", "pipeline:dev"}); err != nil || calls != 4 {
		t.Fatalf("calls=%d: %v", calls, err)
	}
}

func TestGitHubUnverified(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		answers      []string
	}{
		{"partial read", "Blocked", []string{`{"errors":[{"message":"fixture"}],` + page(matching, lastPage)[1:]}},
		{"missing page info", "Blocked", []string{page("[]", `{}`)}},
		{"capped", "Blocked", []string{page("[]", `{"hasNextPage":true,"endCursor":"more"}`)}},
		{"wrong repository", "Blocked", []string{strings.Replace(page(matching, lastPage), "org/repo", "other/repo", 1)}},
		{"missing option still adds", "Done", []string{page("[]", lastPage), added}},
		{"missing add receipt", "Blocked", []string{page("[]", lastPage), `{}`, page("[]", lastPage)}},
		{"ambiguous add", "Blocked", []string{page("[]", lastPage), "", page("[]", lastPage)}},
		{"ambiguous edit", "Blocked", []string{page(matching, lastPage), "", page(matching, lastPage)}},
		{"wrong result", "Blocked", []string{page(matching, lastPage), strings.Replace(moved, `"O"`, `"wrong"`, 1), page(matching, lastPage)}},
		{"partial write", "Blocked", []string{page(matching, lastPage), `{"errors":[{}],` + moved[1:], page(matching, lastPage)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, githubConfig, "TALOS_BOARD_MAX_PAGES=1")
			calls := 0
			b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				calls++
				if calls > len(tc.answers) {
					t.Fatal("unexpected dispatch")
				}
				if answer := tc.answers[calls-1]; answer != "" {
					return response(answer)
				}
				return nil, errors.New("fixture")
			})
			err := b.Move(t.Context(), 3, tc.status)
			if err == nil || calls != len(tc.answers) || strings.Contains(err.Error(), "fixture") {
				t.Fatalf("calls=%d: %v", calls, err)
			}
		})
	}
}

// GitHub gives up on a query now and then with HTTP 200 and an untyped error.
// The read is repeated a bounded number of times; a write never is.
func TestGitHubTransientAnswers(t *testing.T) {
	const (
		message = `{"message":"Something went wrong while executing your query on 2026-12-27T00:00:00Z. Please include fixture when reporting this issue."}`
		gone    = `{"data":null,"errors":[` + message + `]}`
		limited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"fixture"}]}`
		inPlace = `[{"id":"M","project":{"id":"P"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O"}}]`
	)
	found, shown := page(matching, lastPage), page(inPlace, lastPage)
	for _, tc := range []struct {
		name    string
		answers string // one letter for the kind of each request: read, add, set
		replies []string
		want    string // empty for a verified move
	}{
		{"read recovers", "rrs", []string{gone, found, moved}, ""},
		{"read recovers on its last try", "rrr", []string{gone, gone, shown}, ""},
		{"read never recovers", "rrr", []string{gone, gone, gone}, "did not finish"},
		{"partial data is not used", "rrs", []string{`{"errors":[` + message + `],` + shown[1:], found, moved}, ""},
		{"rate limit is not repeated", "r", []string{limited}, "rate limited"},
		{"mixed errors are not repeated", "r", []string{`{"data":null,"errors":[` + message + `,{"message":"fixture"}]}`}, "unverified"},
		{"typed error is not repeated", "r", []string{strings.Replace(gone, `{"message"`, `{"type":"INTERNAL","message"`, 1)}, "unverified"},
		{"empty answer is not repeated", "r", []string{`{"data":null}`}, "unverified"},
		{"write landed", "rsr", []string{found, gone, shown}, ""},
		{"write did not land", "rsr", []string{found, gone, found}, "did not finish"},
		{"another card in the column", "rsr", []string{found, gone, strings.Replace(shown, `"id":"M"`, `"id":"N"`, 1)}, "did not finish"},
		{"write unknown and unread", "rsrrr", []string{found, gone, gone, gone, gone}, "did not finish"},
		{"addition is not followed by an edit", "rar", []string{page("[]", lastPage), gone, page("[]", lastPage)}, "did not finish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, githubConfig)
			if len(b.pauses) == 0 {
				t.Fatal("a read GitHub gave up on is never repeated")
			}
			b.pauses = make([]time.Duration, 2)
			asked := ""
			b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				var q struct{ Query string }
				if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
					t.Fatal(err)
				}
				switch {
				case strings.Contains(q.Query, "addProjectV2ItemById"):
					asked += "a"
				case strings.Contains(q.Query, "updateProjectV2ItemFieldValue"):
					asked += "s"
				default:
					asked += "r"
				}
				if !strings.HasPrefix(tc.answers, asked) {
					t.Fatalf("requests %s, want %s", asked, tc.answers)
				}
				return response(tc.replies[len(asked)-1])
			})
			err := b.Move(t.Context(), 3, "Blocked")
			if asked != tc.answers {
				t.Fatalf("requests %s, want %s: %v", asked, tc.answers, err)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture")) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// whenClosed runs a function once the answer has been read.
type whenClosed struct {
	io.Reader
	done func()
}

func (b whenClosed) Close() error {
	b.done()
	return nil
}

func TestGitHubTransientWaitEndsWithTheContext(t *testing.T) {
	b := fixture(t, githubConfig)
	b.pauses = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		body := strings.NewReader(`{"data":null,"errors":[{"message":"` + gaveUp + `."}]}`)
		return &http.Response{StatusCode: 200, Body: whenClosed{body, cancel}}, nil
	})
	if err := b.Move(ctx, 3, "Blocked"); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d: %v", calls, err)
	}
}

const azureConfig = `{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/example/","project":"Space Team","area_path":"team/App","work_item_type":"Story"}},"board":%s}`

func TestAzureColumns(t *testing.T) {
	b := fixture(t, fmt.Sprintf(azureConfig, `{"azure_columns":{"in_review":"Inspect"}}`))
	calls := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "dev.azure.com" || req.URL.RawQuery != "api-version=7.1" || req.Header.Get("Authorization") != "Basic OnBhdA==" {
			t.Fatal("wrong Azure endpoint or credential")
		}
		switch req.Method + " " + req.URL.EscapedPath() {
		case "GET /example/_apis/projects/Space%20Team/teams":
			return response(`{"value":[{"id":"selected"}]}`)
		case "GET /example/Space%20Team/selected/_apis/work/teamsettings/teamfieldvalues":
			return response(`{"defaultValue":"Team\\App"}`)
		case "GET /example/Space%20Team/selected/_apis/work/backlogs":
			return response(`{"value":[{"type":"requirement","name":"Team Stories"}]}`)
		case "GET /example/Space%20Team/selected/_apis/work/boards/Team%20Stories/columns":
			return response(`{"value":[{"name":"In Review","stateMappings":{"Story":"wrong"}},{"name":"inspect","stateMappings":{"Story":"Testing"}}]}`)
		case "GET /example/Space%20Team/_apis/wit/workitems/3":
			return response(`{"id":3,"rev":7,"fields":{"System.State":"New"}}`)
		case "PATCH /example/Space%20Team/_apis/wit/workitems/3":
			var patch []struct {
				Op, Path string
				Value    any
			}
			if req.Header.Get("Content-Type") != "application/json-patch+json" || json.NewDecoder(req.Body).Decode(&patch) != nil || len(patch) != 2 ||
				patch[0].Op != "test" || patch[0].Path != "/rev" || patch[0].Value != float64(7) || patch[1].Path != "/fields/System.State" || patch[1].Value != "Testing" {
				t.Fatal(patch)
			}
			return response(`{"id":3,"rev":8,"fields":{"System.State":"Testing"}}`)
		}
		t.Fatalf("unexpected request: %s", req.URL)
		return nil, nil
	})
	if err := b.Move(t.Context(), 3, "In review"); err != nil || calls != 6 {
		t.Fatalf("calls=%d: %v", calls, err)
	}
}

func TestAzureFallbackOnlyWhenUnreadable(t *testing.T) {
	for _, available := range []bool{false, true} {
		b := fixture(t, fmt.Sprintf(azureConfig, `{"azure_team":"Team","azure_board":"Stories"}`))
		reads := 0
		b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" {
				t.Fatal("unresolved or already in desired state; must not write")
			}
			if strings.HasSuffix(req.URL.Path, "/columns") {
				if available {
					return response(`{"value":[{"name":"Review","stateMappings":{"Bug":"Testing"}}]}`)
				}
				return nil, errors.New("board unavailable")
			}
			reads++
			return response(`{"id":3,"rev":7,"fields":{"System.State":"Committed"}}`)
		})
		err := b.Move(t.Context(), 3, "In review")
		if available && (err == nil || reads != 0) || !available && (err != nil || reads != 1) {
			t.Fatalf("available=%v reads=%d err=%v", available, reads, err)
		}
	}
}

func TestGitHubDoesNotFollowRedirects(t *testing.T) {
	b := fixture(t, githubConfig)
	calls := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls != 1 {
			t.Fatal("followed redirect or repeated request")
		}
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://example.test/"}},
			Body:       http.NoBody,
		}, nil
	})
	if err := b.Move(t.Context(), 3, "Done"); err == nil || calls != 1 {
		t.Fatalf("calls=%d: %v", calls, err)
	}
}

func TestAzureUnverifiedAndDisabled(t *testing.T) {
	b := fixture(t, fmt.Sprintf(azureConfig, `{}`))
	if err := b.Move(t.Context(), 3, "Blocked"); err != nil {
		t.Fatal(err)
	}
	b = fixture(t, fmt.Sprintf(azureConfig, `{"azure_states":{"done":"Closed"}}`))
	writes := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(req.URL.Path, "/workitems/3") {
			t.Fatal("explicit state should bypass discovery")
		}
		if req.Method == "PATCH" {
			writes++
			return response(`{"id":3,"rev":2,"fields":{"System.State":"New"}}`)
		}
		return response(`{"id":3,"rev":1,"fields":{"System.State":"New"}}`)
	})
	if err := b.Move(t.Context(), 3, "Done"); err == nil || writes != 1 {
		t.Fatalf("writes=%d: %v", writes, err)
	}
	for _, org := range []string{"https://dev.azure.com.evil.test/example", "https://user@dev.azure.com/example", "http://dev.azure.com/example"} {
		b := fixture(t, strings.Replace(fmt.Sprintf(azureConfig, `{}`), "https://dev.azure.com/example/", org, 1))
		if err := b.Move(t.Context(), 3, "Done"); err == nil {
			t.Fatal("unsafe organization accepted")
		}
	}
}

// #1755: a board failure names the operation and GitHub's error codes, never
// its messages; an uncertain write is confirmed by one read and never resent.
func TestGitHubBoardDiagnosis(t *testing.T) {
	const inPlace = `[{"id":"M","project":{"id":"P"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O"}}]`
	found, shown := page(matching, lastPage), page(inPlace, lastPage)
	secret := `"message":"private-repo-name token ghp_fixture"`
	for _, tc := range []struct {
		name, status string
		replies      []string
		want         string // empty for a verified move
	}{
		{"already applied", "Blocked", []string{shown}, ""},
		{"write error but landed", "Blocked", []string{found, `{"data":null,"errors":[{"type":"INTERNAL",` + secret + `,"path":["updateProjectV2ItemFieldValue"]}]}`, shown}, ""},
		{"write error not landed", "Blocked", []string{found, `{"data":null,"errors":[{"type":"INTERNAL",` + secret + `,"path":["updateProjectV2ItemFieldValue"]}]}`, found},
			"errors=INTERNAL path=updateProjectV2ItemFieldValue (operation=set-status)"},
		{"partial read", "Blocked", []string{`{"errors":[{"type":"SERVICE_UNAVAILABLE",` + secret + `,"path":["repository","issue","projectItems"]}],` + found[1:]},
			"errors=SERVICE_UNAVAILABLE path=repository.issue.projectItems partial-data (operation=read-item)"},
		{"odd code is not echoed", "Blocked", []string{`{"data":null,"errors":[{"type":"ghp_fixture secret!",` + secret + `}]}`}, "errors=untyped (operation=read-item)"},
		{"missing permission is not read again", "Blocked", []string{found, `{"data":null,"errors":[{"type":"FORBIDDEN",` + secret + `}]}`}, "refused access (operation=set-status)"},
		{"rate limit is not read again", "Blocked", []string{found, `{"data":null,"errors":[{"type":"RATE_LIMITED",` + secret + `}]}`}, "rate limited (operation=set-status)"},
		{"unmapped status", "Nowhere", []string{found}, "(operation=map-status)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, githubConfig)
			b.pauses = nil
			calls, writes := 0, 0
			b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				var q struct{ Query string }
				if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(q.Query, "updateProjectV2ItemFieldValue") {
					writes++
				}
				calls++
				if calls > len(tc.replies) {
					t.Fatalf("unexpected request %d", calls)
				}
				return response(tc.replies[calls-1])
			})
			err := b.Move(t.Context(), 3, tc.status)
			if calls != len(tc.replies) || writes > 1 {
				t.Fatalf("calls=%d writes=%d: %v", calls, writes, err)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if err != nil && (strings.Contains(err.Error(), "ghp_") || strings.Contains(err.Error(), "private")) {
				t.Fatalf("private text in %v", err)
			}
		})
	}
}

// #1755: a recognized GitHub error is named by a fixed category and hint; an
// unknown one stays untyped with a fixed hint. GitHub's text is never printed.
func TestGitHubErrorCategories(t *testing.T) {
	const secret = ` private-repo-name ghp_fixture https://example.test/x PVTI_fixture`
	for _, tc := range []struct {
		name, errs string
		data       bool
		want, hint string // hint empty when none is printed
	}{
		{"project full", `[{"message":"The project has reached the maximum number of items.` + secret + `","path":["addProjectV2ItemById"]}]`, true,
			"errors=project-full path=addProjectV2ItemById partial-data (operation=add-item)", "at its item limit"},
		{"project full typed", `[{"type":"UNPROCESSABLE","message":"Item limit reached.` + secret + `"}]`, false,
			"errors=project-full (operation=add-item)", "archive or delete items"},
		{"token cannot see project", `[{"message":"Resource not accessible by personal access token` + secret + `","path":["addProjectV2ItemById"]}]`, false,
			"errors=project-access path=addProjectV2ItemById (operation=add-item)", "project scope"},
		{"read:project scope", `[{"message":"needs read:project` + secret + `"}]`, true,
			"errors=project-access partial-data (operation=add-item)", "project scope"},
		{"issue gone", `[{"type":"NOT_FOUND","message":"Could not resolve to a node.` + secret + `","path":["addProjectV2ItemById"]}]`, false,
			"errors=content-gone path=addProjectV2ItemById (operation=add-item)", "transferred or deleted"},
		{"read not found is unchanged", `[{"type":"NOT_FOUND","message":"x` + secret + `","path":["repositoryOwner","projectV2"]}]`, false,
			"owner, project, repository or issue not found (operation=add-item)", ""},
		{"unknown untyped", `[{"message":"Something else.` + secret + `","path":["addProjectV2ItemById"]}]`, true,
			"errors=untyped path=addProjectV2ItemById partial-data (operation=add-item)", "board.project_number"},
		{"unknown typed has no hint", `[{"type":"INTERNAL","message":"x` + secret + `"}]`, false, "errors=INTERNAL (operation=add-item)", ""},
		{"one unknown error keeps the readback", `[{"message":"maximum number of items` + secret + `"},{"message":"other` + secret + `"}]`, false,
			"errors=project-full,untyped (operation=add-item)", "at its item limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errs []graphqlError
			if err := json.Unmarshal([]byte(tc.errs), &errs); err != nil {
				t.Fatal(err)
			}
			err := during("add-item", unverified(errs, tc.data))
			text := err.Error()
			if !strings.HasPrefix(text, "board: GraphQL response unverified: ") || !strings.Contains(text, tc.want) {
				t.Fatalf("%q, want %q", text, tc.want)
			}
			if _, hint, ok := strings.Cut(text, "; hint: "); ok != (tc.hint != "") || !strings.Contains(hint, tc.hint) {
				t.Fatalf("%q, want hint %q", text, tc.hint)
			}
			for _, private := range []string{"private", "ghp_", "https:", "PVTI_", "maximum", "Resource", "Could not", "Something"} {
				if strings.Contains(text, private) {
					t.Fatalf("GitHub's text %q in %q", private, text)
				}
			}
			if final(t.Context(), err) {
				t.Fatal("a category must never skip the readback of an uncertain add")
			}
		})
	}
}

// #1755: an add that may have landed is never sent again. One read decides: a
// card for the issue on the very project lets the status write go on.
func TestGitHubAmbiguousAddIsReadBack(t *testing.T) {
	const (
		secret  = `"message":"private-repo-name ghp_fixture"`
		empty   = `{"hasNextPage":false}`
		partial = `{"errors":[{` + secret + `,"path":["addProjectV2ItemById"]}],"data":{"addProjectV2ItemById":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`
		noData  = `{"data":null,"errors":[{` + secret + `,"path":["addProjectV2ItemById"]}]}`
		gone    = `{"data":null,"errors":[{"message":"` + gaveUp + ` ghp_fixture"}]}`
		full    = `{"data":null,"errors":[{"message":"maximum number of items ghp_fixture","path":["addProjectV2ItemById"]}]}`
		limited = `{"data":null,"errors":[{"type":"RATE_LIMITED",` + secret + `}]}`
		denied  = `{"data":null,"errors":[{"type":"FORBIDDEN",` + secret + `}]}`
	)
	missing, found := page("[]", empty), page(matching, empty)
	for _, tc := range []struct {
		name    string
		answers string // read, add, set; "x" cancels the context during the add
		replies []string
		want    string // empty for a verified move
	}{
		{"errors and partial data, card found", "rars", []string{missing, partial, found, moved}, ""},
		{"errors without data, card found", "rars", []string{missing, noData, found, moved}, ""},
		{"GitHub gave up, card found", "rars", []string{missing, gone, found, moved}, ""},
		{"lost response, card found", "rars", []string{missing, "", found, moved}, ""},
		{"card found already in its column", "rar", []string{missing, partial, page(`[{"id":"M","project":{"id":"P"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O"}}]`, empty)}, ""},
		{"card not found", "rar", []string{missing, partial, missing}, "errors=untyped path=addProjectV2ItemById partial-data (operation=add-item); hint: check board.project_number"},
		{"readback incomplete", "rar", []string{missing, partial, page("[]", `{}`)}, "partial-data (operation=add-item)"},
		{"readback refused", "rar", []string{missing, noData, `{"data":null,"errors":[{"type":"INTERNAL",` + secret + `}]}`}, "errors=untyped path=addProjectV2ItemById (operation=add-item)"},
		{"card on another project", "rar", []string{missing, noData, page(`[{"id":"M","project":{"id":"Z"}}]`, empty)}, "(operation=add-item)"},
		{"another card than the receipt", "rar", []string{missing, partial, page(`[{"id":"N","project":{"id":"P"}}]`, empty)}, "(operation=add-item)"},
		{"project full is still read back", "rar", []string{missing, full, missing}, "errors=project-full path=addProjectV2ItemById (operation=add-item); hint: the project is at its item limit"},
		{"project full, card found after all", "rars", []string{missing, full, found, moved}, ""},
		{"rate limit is not read back", "ra", []string{missing, limited}, "rate limited (operation=add-item)"},
		{"refusal is not read back", "ra", []string{missing, denied}, "refused access (operation=add-item)"},
		{"cancelled add is not read back", "rx", []string{missing, ""}, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, githubConfig)
			b.pauses = make([]time.Duration, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			asked, adds, sets := "", 0, 0
			b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				var q struct{ Query string }
				if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
					t.Fatal(err)
				}
				switch {
				case strings.Contains(q.Query, "addProjectV2ItemById"):
					adds++
					asked += "a"
					if strings.HasPrefix(tc.answers[len(asked)-1:], "x") {
						asked = asked[:len(asked)-1] + "x"
						cancel()
					}
				case strings.Contains(q.Query, "updateProjectV2ItemFieldValue"):
					sets++
					asked += "s"
				default:
					asked += "r"
				}
				if !strings.HasPrefix(tc.answers, asked) {
					t.Fatalf("requests %s, want %s", asked, tc.answers)
				}
				if reply := tc.replies[len(asked)-1]; reply != "" {
					return response(reply)
				}
				return nil, errors.New("fixture")
			})
			err := b.Move(ctx, 3, "Blocked")
			if asked != tc.answers || adds != 1 || sets != strings.Count(tc.answers, "s") {
				t.Fatalf("requests %s adds=%d sets=%d, want %s: %v", asked, adds, sets, tc.answers, err)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if err != nil && (strings.Contains(err.Error(), "ghp_") || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "fixture")) {
				t.Fatalf("private text in %v", err)
			}
		})
	}
}
