package ghvcs

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// namedError is a board error that names its cause, as board's errors do.
type namedError struct{ cause string }

func (e namedError) Error() string { return "board: private-repo https://example.test/x" }
func (e namedError) Cause() string { return e.cause }

// #1770: create-issue hands a new pipeline issue to the board code it was
// given, and a board that could not take it is one warn line with a fixed
// cause. The issue is created and printed either way.
func TestCreateIssueBoardAdd(t *testing.T) {
	type call struct {
		issue  int
		labels []string
	}
	for _, tc := range []struct {
		name   string
		env    []string
		labels []string
		err    error
		calls  int
		said   string
	}{
		{"added", nil, []string{"pipeline:ready"}, nil, 1, ""},
		{"named cause", nil, []string{"pipeline:dev"}, namedError{"project-not-found"}, 1, "warn reason=board-add-failed issue=7 cause=project-not-found\n"},
		{"unnamed error", nil, []string{"pipeline:blocked"}, errors.New("board: private-repo https://example.test/x"), 1, "warn reason=board-add-failed issue=7 cause=unverified\n"},
		{"cause that is not a word", nil, []string{"pipeline:ready"}, namedError{"https://example.test/x private"}, 1, "warn reason=board-add-failed issue=7 cause=unverified\n"},
		{"no pipeline label", nil, []string{"bug"}, nil, 0, ""},
		{"board disabled", []string{"TALOS_CFG_BOARD_ENABLED=false"}, []string{"pipeline:ready"}, nil, 0, ""},
		{"no project", []string{"TALOS_CFG_BOARD_PROJECT_NUMBER="}, []string{"pipeline:ready"}, nil, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t).on("POST "+repoPath+"/issues", answer{status: 201, body: `{"number":7,"html_url":"https://github.com/acme/widget/issues/7"}`})
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "body.md"), []byte("body\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var calls []call
			a, err := New(Options{
				Dir: dir, Repo: "acme/widget", Base: "main", Token: fakeToken,
				Env:    append([]string{"TALOS_RETRY_SLEEP_SCALE=0", "TALOS_CFG_ISSUES_ASSIGNEE=none", "TALOS_CFG_BOARD_PROJECT_NUMBER=3"}, tc.env...),
				Client: &http.Client{Transport: f},
				BoardAdd: func(_ context.Context, issue int, labels []string) error {
					calls = append(calls, call{issue, labels})
					return tc.err
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"a title", "body.md"}
			for _, label := range tc.labels {
				args = append(args, "--label", label)
			}
			var said bytes.Buffer
			out, err := a.Do(WithDiagnostics(context.Background(), &said), "create-issue", args, nil)
			if err != nil || string(out) != "https://github.com/acme/widget/issues/7\n" {
				t.Fatalf("create-issue: %q, %v", out, err)
			}
			if said.String() != tc.said {
				t.Fatalf("diagnostics %q, want %q", said.String(), tc.said)
			}
			if len(calls) != tc.calls || tc.calls == 1 && (calls[0].issue != 7 || !slices.Equal(calls[0].labels, tc.labels)) {
				t.Fatalf("board calls %v", calls)
			}
		})
	}
}
