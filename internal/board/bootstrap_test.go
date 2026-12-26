package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const fourOptions = `[{"id":"O_IP","name":"In progress","color":"YELLOW","description":"now"},{"id":"O_IR","name":"In review","color":"PURPLE","description":null},{"id":"O_D","name":"Done","color":"BLUE","description":""},{"id":"O_B","name":"Blocked","color":"RED","description":"say \"why\"\nand who"}]`

func fieldPage(options string) string {
	return `{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":7,"field":{"id":"F","name":"Status","options":` + options + `}}}}}`
}

func withOption(options, more string) string {
	return strings.TrimSuffix(options, "]") + "," + more + "]"
}

const (
	readyOption  = `{"id":"O_R","name":"Ready","color":"GRAY","description":""}`
	fieldUpdated = `{"data":{"updateProjectV2Field":{"projectV2Field":{"id":"F"}}}}`
	bootConfig   = `{"vcs":{"provider":"github-api","repo":"acme/widget"},"board":{"project_number":7}}`
)

type graphRequest struct {
	Query     string
	Variables map[string]any
}

// answerBoard replies in order and records each request.
func answerBoard(t *testing.T, b *Board, answers ...string) *[]graphRequest {
	t.Helper()
	var sent []graphRequest
	b.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://api.github.com/graphql" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("wrong endpoint or credential: %s %s", r.Method, r.URL)
		}
		var q graphRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, q)
		if len(sent) > len(answers) {
			t.Fatal("unexpected or repeated request")
		}
		if answers[len(sent)-1] == "" {
			return nil, errors.New("sensitive transport detail")
		}
		return response(answers[len(sent)-1])
	})
	return &sent
}

func boot(t *testing.T, b *Board, owner string, project int64) (string, string, error) {
	t.Helper()
	var out, diag strings.Builder
	err := b.Bootstrap(t.Context(), owner, project, &out, &diag)
	return out.String(), diag.String(), err
}

func TestBootstrapAddsMissingOption(t *testing.T) {
	b := fixture(t, bootConfig)
	sent := answerBoard(t, b, fieldPage(fourOptions), fieldUpdated, fieldPage(withOption(fourOptions, readyOption)))
	out, diag, err := boot(t, b, "", 0)
	if err != nil || diag != "" || len(*sent) != 3 {
		t.Fatalf("requests=%d diag=%q err=%v", len(*sent), diag, err)
	}
	if want := "Bootstrapping board Status options for acme project #7\n  + Ready\n  = In progress\n  = In review\n  = Done\n  = Blocked\nDone. Status field verified: every pre-existing option kept its id.\n"; out != want {
		t.Errorf("out:\n%s", out)
	}
	// Everything already there goes back as it was read, IDs first.
	mutation := (*sent)[1]
	want := map[string]any{"field": "F", "options": []any{
		map[string]any{"id": "O_IP", "name": "In progress", "color": "YELLOW", "description": "now"},
		map[string]any{"id": "O_IR", "name": "In review", "color": "PURPLE", "description": ""},
		map[string]any{"id": "O_D", "name": "Done", "color": "BLUE", "description": ""},
		map[string]any{"id": "O_B", "name": "Blocked", "color": "RED", "description": "say \"why\"\nand who"},
		map[string]any{"name": "Ready", "color": "GRAY", "description": ""},
	}}
	if !strings.Contains(mutation.Query, "updateProjectV2Field") || !reflect.DeepEqual(mutation.Variables, want) {
		t.Errorf("mutation variables: %#v", mutation.Variables)
	}
	// Running it again only reads.
	sent = answerBoard(t, b, fieldPage(withOption(fourOptions, readyOption)))
	out, _, err = boot(t, b, "", 0)
	if err != nil || len(*sent) != 1 || strings.Contains(out, "+ ") || !strings.HasSuffix(out, "Done. Status field already has every required option.\n") {
		t.Errorf("repeat: requests=%d err=%v\n%s", len(*sent), err, out)
	}
}

func TestBootstrapTargetAndStatusMap(t *testing.T) {
	const config = `{"vcs":{"provider":"github-api","repo":"acme/widget"},"board":{"owner":"team","status_field":"Stage"%s,"status_map":{"Ready":"Queue","In progress":"Doing","In review":"Doing"}}}`
	page := strings.Replace(fieldPage(`[]`), "Status", "Stage", 1)
	stored := strings.Replace(page, "[]", `[{"id":"1","name":"Queue","color":"GRAY"},{"id":"2","name":"Doing","color":"YELLOW"},{"id":"3","name":"Done","color":"GREEN"},{"id":"4","name":"Blocked","color":"RED"}]`, 1)
	for _, tc := range []struct {
		configured, owner, wantOwner string
		project                      int64
	}{
		{`,"project_number":7`, "", "team", 0},
		{`,"project_number":7`, "other", "other", 0},
		{`,"project_number":3`, "other", "other", 7},
		{``, "", "team", 7},
	} {
		b := fixture(t, fmt.Sprintf(config, tc.configured))
		sent := answerBoard(t, b, page, fieldUpdated, stored)
		out, _, err := boot(t, b, tc.owner, tc.project)
		if err != nil || !strings.Contains(out, "\n  + Queue\n  + Doing\n  + Done\n  + Blocked\n") {
			t.Fatalf("%+v: %v\n%s", tc, err, out)
		}
		if v := (*sent)[0].Variables; v["owner"] != tc.wantOwner || v["project"] != float64(7) || v["field"] != "Stage" {
			t.Errorf("%+v: asked for %v", tc, v)
		}
		if n := len((*sent)[1].Variables["options"].([]any)); n != 4 {
			t.Errorf("two statuses in one column sent %d options", n)
		}
	}
}

func TestBootstrapNeverClaimsUnverifiedOptions(t *testing.T) {
	after := withOption(fourOptions, readyOption)
	for _, tc := range []struct {
		name, want string
		answers    []string
	}{
		{"no project", "no such project", []string{`{"data":{"repositoryOwner":{"projectV2":null}}}`}},
		{"other project", "no such project", []string{strings.Replace(fieldPage(fourOptions), `"number":7`, `"number":8`, 1)}},
		{"no field", "status field 'Status' not found", []string{`{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":7,"field":null}}}}`}},
		{"text field", "status field 'Status' not found", []string{`{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":7,"field":{}}}}}`}},
		{"read error is not an empty list", "unverified", []string{`{"errors":[{"message":"fixture"}],` + fieldPage("[]")[1:]}},
		{"no list", "unreadable", []string{fieldPage("null")}},
		{"option without ID", "unreadable", []string{fieldPage(`[{"name":"Done","color":"RED"}]`)}},
		{"option without color", "unreadable", []string{fieldPage(`[{"id":"1","name":"Done"}]`)}},
		{"repeated name", "ambiguous", []string{fieldPage(`[{"id":"1","name":"Done","color":"RED"},{"id":"2","name":"Done","color":"RED"}]`)}},
		{"repeated ID", "ambiguous", []string{fieldPage(`[{"id":"1","name":"Done","color":"RED"},{"id":"1","name":"Old","color":"RED"}]`)}},
		{"update refused", "GraphQL error updating field options", []string{fieldPage(fourOptions), `{"errors":[{"message":"fixture"}]}`}},
		{"update lost", "GraphQL error updating field options", []string{fieldPage(fourOptions), ""}},
		{"no receipt", "unverified", []string{fieldPage(fourOptions), `{"data":{}}`}},
		{"unverified read", "verifying the status field", []string{fieldPage(fourOptions), fieldUpdated, ""}},
		{"new ID", "In progress (O_IP -> O_NEW)", []string{fieldPage(fourOptions), fieldUpdated, fieldPage(strings.Replace(after, "O_IP", "O_NEW", 1))}},
		{"lost option", "In progress (O_IP -> missing)", []string{fieldPage(fourOptions), fieldUpdated, fieldPage(strings.Replace(after, `"In progress"`, `"Other"`, 1))}},
		{"not added", "'Ready' is still missing", []string{fieldPage(fourOptions), fieldUpdated, fieldPage(fourOptions)}},
		{"other field", "changed during the update", []string{fieldPage(fourOptions), fieldUpdated, strings.Replace(fieldPage(after), `"F"`, `"G"`, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, bootConfig)
			sent := answerBoard(t, b, tc.answers...)
			out, _, err := boot(t, b, "", 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(*sent) != len(tc.answers) || strings.Contains(out, "  ") || strings.Contains(out, "Done.") ||
				strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("requests=%d err=%v out=%q", len(*sent), err, out)
			}
			if strings.Contains(tc.name, "ID") && len(tc.answers) == 3 && !strings.HasPrefix(err.Error(), "FATAL") {
				t.Errorf("drift is not loud: %v", err)
			}
		})
	}
}

func TestBootstrapWithoutBoard(t *testing.T) {
	for _, text := range []string{
		`{"vcs":{"repo":"o/r"},"board":{"enabled":false,"project_number":7}}`,
		`{"vcs":{"provider":"file"},"board":{"enabled":true}}`,
		`{"vcs":{"provider":"azure"},"board":{"enabled":false}}`,
	} {
		b := fixture(t, text)
		b.client = &recorder{}
		if out, diag, err := boot(t, b, "", 0); err != nil || out != "board disabled\n" || diag != "" {
			t.Errorf("%s: %q %q %v", text, out, diag, err)
		}
	}
	b := fixture(t, `{"vcs":{"repo":"o/r"}}`)
	b.client = &recorder{}
	if out, diag, err := boot(t, b, "", 0); err != nil || out != "" || diag != "bootstrap-board: board.project_number not configured; nothing to do\n" {
		t.Errorf("no project: %q %q %v", out, diag, err)
	}
	b = fixture(t, `{"board":{"project_number":7}}`)
	if out, diag, err := boot(t, b, "", 0); err != nil || out != "" || diag != "bootstrap-board: board.owner not set; skipping\n" {
		t.Errorf("no owner: %q %q %v", out, diag, err)
	}
	for _, text := range []string{
		`{"vcs":{"provider":"github-api","repo":"o/r"},"board":{"project_number":7,"owner":"a b"}}`,
		`{"vcs":{"provider":"github-api","repo":"o/r"},"board":{"project_number":7,"status_map":{"Ready":3}}}`,
	} {
		if _, _, err := boot(t, fixture(t, text), "", 0); err == nil {
			t.Errorf("accepted %s", text)
		}
	}
	// A GitHub target must not be dropped in silence elsewhere.
	for _, host := range []string{"azure", "gitlab"} {
		b := fixture(t, `{"vcs":{"provider":"`+host+`"}}`)
		b.client = &recorder{}
		if _, _, err := boot(t, b, "acme", 7); err == nil {
			t.Errorf("%s ignored the override", host)
		}
	}
}

func TestBootstrapKeepsBoardCredentialSeparate(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"github-api","repo":"o/r"},"board":{"project_number":7,"token_command":"echo sensitive; exit 1"}}`)
	if _, _, err := boot(t, b, "", 0); err == nil || !strings.Contains(err.Error(), "board-token-command-failed") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("fell back to the repository login: %v", err)
	}
	if _, _, err := boot(t, fixture(t, bootConfig, "TALOS_RESULT_READONLY=1"), "", 0); err == nil {
		t.Error("a read-only stage obtained the board credential")
	}
	b = fixture(t, bootConfig)
	calls := 0
	b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		if calls++; calls > 1 {
			t.Error("followed a redirect")
		}
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"https://elsewhere.test/"}}, Body: http.NoBody}, nil
	})
	if _, _, err := boot(t, b, "", 0); err == nil || calls != 1 {
		t.Fatalf("redirect: calls=%d err=%v", calls, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := b.Bootstrap(ctx, "", 0, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBootstrapAzureStates(t *testing.T) {
	const states = `{"states":[{"name":"New"},{"name":"Committed"},{"name":"Done"}]}`
	for _, tc := range []struct{ board, answer, out, diag string }{
		{`{}`, states, "  = ready (New)\n  = in_progress (Committed)\n  = in_review (Committed)\n  = done (Done)\n", ""},
		{`{"azure_states":{"blocked":"Needs attention"}}`, states, "  = done (Done)\n", "board.azure_states.blocked"},
		{`{}`, `{"states":[]}`, "", ""},
		{`{}`, `{}`, "", ""},
	} {
		b := fixture(t, fmt.Sprintf(azureConfig, tc.board))
		b.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.String() != "https://dev.azure.com/example/Space%20Team/_apis/wit/workitemtypes/Story?api-version=7.1" || r.Header.Get("Authorization") != "Basic OnBhdA==" {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
			}
			return response(tc.answer)
		})
		out, diag, err := boot(t, b, "", 0)
		if ok := tc.out != "" && tc.diag == ""; (err == nil) != ok || !strings.HasSuffix(out, tc.out) || !strings.Contains(diag, tc.diag) || tc.diag == "" && diag != "" {
			t.Errorf("%s %s: out=%q diag=%q err=%v", tc.board, tc.answer, out, diag, err)
		}
	}
	for _, text := range []string{
		`{"vcs":{"provider":"azure","token_command":"touch /nonexistent/invoked"}}`,
		strings.Replace(fmt.Sprintf(azureConfig, `{}`), "dev.azure.com", "dev.azure.com.evil.test", 1),
		strings.Replace(fmt.Sprintf(azureConfig, `{}`), "Space Team", "..", 1),
	} {
		b := fixture(t, text)
		b.client = &recorder{}
		if _, _, err := boot(t, b, "", 0); err == nil || strings.Contains(err.Error(), "token lookup") {
			t.Errorf("%s: %v", text, err)
		}
	}
}

type labelReader struct {
	recorder
	found bool
	err   error
}

func (l *labelReader) HasLabel(_ context.Context, name string) (bool, error) {
	return l.found && name == "pipeline:blocked", l.err
}

func TestBootstrapGitLabLabels(t *testing.T) {
	const note = "note: GitLab boards are label-driven -- no Status field to provision\n"
	for _, tc := range []struct {
		reader labelReader
		want   string
	}{
		{labelReader{found: true}, note + "  = pipeline:blocked\n"},
		{labelReader{}, note + "  ! pipeline:blocked missing -- run: talos bootstrap-labels\n"},
		{labelReader{err: errors.New("unreadable")}, ""},
	} {
		b := fixture(t, `{"vcs":{"provider":"gitlab","repo":"g/p"}}`)
		b.client = &tc.reader
		if out, _, err := boot(t, b, "", 0); out != tc.want || (err != nil) != (tc.want == "") || len(tc.reader.calls) != 0 {
			t.Errorf("out=%q err=%v calls=%v", out, err, tc.reader.calls)
		}
	}
}
