package board

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the project board (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// retiredIToken is a provider that hands the board a credential and names the
// repository, its value.
type retiredIToken string

func (r retiredIToken) Do(_ context.Context, op string, _ []string, _ []byte) ([]byte, error) {
	if op == "resolve-repo" {
		return []byte(string(r) + "\n"), nil
	}
	return nil, nil
}
func (retiredIToken) BoardToken(context.Context) (string, error) { return "fixture", nil }

// test-board-token.sh AC2 (#1593): GitHub refusing a board call made with the
// credential of vcs.token_command, when board.token_command is not set, says
// board-token-needed so the operator can set it. With board.token_command set,
// a refusal is only a refusal.
func TestRetiredIRefusedBoardCallAsksForTheBoardToken(t *testing.T) {
	const vcs = `"vcs":{"provider":"github-api","repo":"org/repo","token_command":"vcs-token"}`
	for _, c := range []struct {
		name, config, cause string
	}{
		{"only vcs.token_command", `{` + vcs + `,"board":{"project_number":4}}`, CauseTokenNeeded},
		{"board.token_command set", `{` + vcs + `,"board":{"project_number":4,"token_command":"board-token"}}`, CauseDenied},
	} {
		for name, refusal := range map[string]func() (*http.Response, error){
			"HTTP 403": func() (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			},
			"FORBIDDEN": func() (*http.Response, error) {
				return response(`{"data":null,"errors":[{"type":"FORBIDDEN","message":"no"}]}`)
			},
		} {
			b := fixture(t, c.config)
			b.client = retiredIToken("org/repo")
			b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return refusal() })
			err := b.Move(t.Context(), 3, "Ready")
			if got := Cause(err); got != c.cause {
				t.Errorf("%s, %s: cause %q (%v), want %q", c.name, name, got, err, c.cause)
			}
			if c.cause == CauseTokenNeeded && !strings.Contains(fmt.Sprint(err), "reason=board-token-needed") {
				t.Errorf("%s, %s: %v does not say reason=board-token-needed", c.name, name, err)
			}
		}
	}
}

// test-bootstrap-board.sh 8 (#266): a move to a status the board has no option
// for leaves the item on the project, says talos:board-unverified, and its
// warning names the board and the command that adds the missing options.
func TestRetiredIMissingOptionNamesBootstrapBoard(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"github-api","repo":"acme/widget"},"board":{"enabled":true,"project_number":7,"owner":"acme","status_field":"Status"}}`)
	b.client = retiredIToken("acme/widget")
	lookup := `{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":7,"field":{"id":"F","name":"Status","options":[{"name":"In progress","id":"OPT_INPROG"}]}}},` +
		`"repository":{"nameWithOwner":"acme/widget","issue":{"id":"I","number":42,"projectItems":{"nodes":[{"id":"M","project":{"id":"P"}}],"pageInfo":{"hasNextPage":false}}}}}}`
	b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return response(lookup) })
	var out, diag strings.Builder
	if err := b.Status(t.Context(), 42, "Done", false, false, &out, &diag); err != nil {
		t.Fatal(err)
	}
	if out.String() != "talos:board-unverified project=7\n" || !strings.Contains(diag.String(), "status option missing") {
		t.Fatalf("out %q, diag %q", out.String(), diag.String())
	}
	if !strings.Contains(diag.String(), "project #7: Done") || !strings.Contains(diag.String(), "talos bootstrap-board") {
		t.Errorf("missing-option warning should name the project, option and repair command: %s", diag.String())
	}
}

// test-board-sync.sh AC1 (#523): create-issue puts a new pipeline issue on the
// board with a status from its labels: pipeline:ready is Ready, pipeline:dev is
// In progress, and pipeline:blocked wins over any other pipeline label. An issue
// with no pipeline label is not put on the board.
func TestRetiredINewIssueStatusComesFromItsLabels(t *testing.T) {
	const options = `[{"name":"Ready","id":"R"},{"name":"In progress","id":"IP"},{"name":"Blocked","id":"B"}]`
	lookup := fmt.Sprintf(`{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":4,"field":{"id":"F","name":"Status","options":%s}}},`+
		`"repository":{"nameWithOwner":"org/repo","issue":{"id":"I","number":3,"projectItems":{"nodes":[{"id":"M","project":{"id":"P"}}],"pageInfo":{"hasNextPage":false}}}}}}`, options)
	for _, c := range []struct {
		labels []string
		option string // empty: no request at all
	}{
		{[]string{"pipeline:ready"}, "R"},
		{[]string{"pipeline:dev"}, "IP"},
		{[]string{"pipeline:ready", "pipeline:dev"}, "IP"},
		{[]string{"pipeline:dev", "pipeline:blocked"}, "B"},
		{[]string{"pipeline:blocked", "pipeline:ready"}, "B"},
		{[]string{"bug"}, ""},
	} {
		b := fixture(t, `{"vcs":{"provider":"github-api","repo":"org/repo","token_env":"BOT"},"board":{"project_number":4}}`, "BOT=fixture")
		var set []string
		b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			var q struct {
				Query     string
				Variables map[string]any
			}
			if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(q.Query, "updateProjectV2ItemFieldValue") {
				return response(lookup)
			}
			option, _ := q.Variables["option"].(string)
			set = append(set, option)
			return response(strings.Replace(moved, `"O"`, `"`+option+`"`, 1))
		})
		if err := b.AddIssue(t.Context(), 3, c.labels); err != nil {
			t.Errorf("%v: %v", c.labels, err)
		}
		if want := []string{c.option}; c.option == "" && len(set) != 0 || c.option != "" && (len(set) != 1 || set[0] != want[0]) {
			t.Errorf("%v: status options set %q, want %q", c.labels, set, c.option)
		}
	}
}
