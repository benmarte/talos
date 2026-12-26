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
}

func (p *recorder) Do(_ context.Context, op string, args []string, _ []byte) ([]byte, error) {
	p.calls = append(p.calls, append([]string{op}, args...))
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
	added    = `{"data":{"addProjectV2ItemByContentId":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`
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
			if !strings.Contains(q.Query, "addProjectV2ItemByContentId") || v["project"] != "P" || v["issue"] != "I" {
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
		{"missing add receipt", "Blocked", []string{page("[]", lastPage), `{}`}},
		{"ambiguous add", "Blocked", []string{page("[]", lastPage), ""}},
		{"ambiguous edit", "Blocked", []string{page(matching, lastPage), ""}},
		{"wrong result", "Blocked", []string{page(matching, lastPage), strings.Replace(moved, `"O"`, `"wrong"`, 1)}},
		{"partial write", "Blocked", []string{page(matching, lastPage), `{"errors":[{}],` + moved[1:]}},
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
