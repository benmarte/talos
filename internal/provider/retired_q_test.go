package provider

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// retiredQNotFound answers every request with 404, so a verb can run without a
// fixture of its own and no host is reached.
type retiredQNotFound struct{}

func (retiredQNotFound) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 404, Status: "404", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"Not Found"}`)), Request: req}, nil
}

// retiredQCalledVerbs are the provider verbs v0.29.0's prompts, skills and
// scripts called (test-vcs-provider-parity.sh's caller scan over agents/*.md,
// scripts/*.sh, scripts/*.py and skills/, kept to the verbs a provider
// handled).
const retiredQCalledVerbs = "approve-pr assign-issue assign-pr attach-design attach-files base-protection batch-members " +
	"cancel-pr-runs cancel-ref-runs check-approval-sha check-attempt check-closing-keyword check-epic-acceptance " +
	"check-pr-body check-pr-files ci-failure-excerpt close-issue comment-issue comment-pr conflict-files create-issue " +
	"create-pr current-user diff-pr draft-pr edit-pr-body enqueue-pr evidence-prune find-pr issue-assignees label-issue " +
	"label-pr list-assignees list-default-commits list-issues list-merged-prs list-needs-owner list-prs list-sprint " +
	"mark-needs-owner merge-pr post-approval post-design post-verdict pr-behind pr-checks pr-checks-required pr-ci-runs " +
	"pr-closes-issue pr-files pr-head pr-head-ref pr-is-draft pr-merge-commit pr-mergeable pr-state rate-limit " +
	"read-attempt read-comments ready-pr record-attempt ref-checks-required rerun-ci unassign-issue update-branch " +
	"upsert-pr-comment user-id view-issue view-pr"

// Keep only gaps from the old PARITY_EXCEPTIONS table that still report
// "unknown verb". Explicit refusals (such as no attachments on file) have
// handlers now, so losing one must also fail the parity check.
var retiredQParityExceptions = map[string]string{
	"azure":  "base-protection pr-behind user-id",
	"gitlab": "base-protection pr-behind user-id",
	"file": "assign-issue base-protection check-approval-sha check-attempt comment-pr pr-behind " +
		"pr-head pr-head-ref pr-merge-commit pr-state read-attempt read-comments record-attempt user-id",
}

// test-vcs-provider-parity.sh AC5: every verb the stage prompts and scripts
// call exists in every provider (github, gitlab, azure, file), unless the
// exceptions table records why not. A verb a provider refuses with a reason
// exists; only "unknown verb" is a gap. AC1-AC4 test the shell checker itself.
func TestRetiredQ_EveryCalledVerbExistsInEveryProvider(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, filepath.Join(home, name))
	}
	for _, name := range []string{"github", "gitlab", "azure", "file"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			o := options{Dir: dir, Repo: "acme/widget", Base: "main", Token: "glpat-retired-q-not-a-secret",
				Client: &http.Client{Transport: retiredQNotFound{}},
				Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
					"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir), "TALOS_RETRY_SLEEP_SCALE=0", "TALOS_CFG_ISSUES_ASSIGNEE=none"}}
			switch name {
			case "gitlab":
				o.Endpoint = "https://gitlab.example.invalid"
			case "azure":
				o.Repo, o.Org, o.Project = "widget", "https://dev.azure.com/acme", "Web Shop"
			}
			a, err := connect(name, o)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			if name != "file" {
				t.Run("missing flag values", func(t *testing.T) {
					for _, command := range []string{"label-issue 1 --add", "label-issue 1 --remove", "label-pr 1 --add", "label-pr 1 --remove", "create-issue t /dev/null --label"} {
						args := strings.Fields(command)
						_, err := a.Do(t.Context(), args[0], append([]string{"--dry-run"}, args[1:]...), nil)
						if ExitCode(err) != 2 || !strings.Contains(err.Error(), "needs a value") {
							t.Errorf("%s: %v", command, err)
						}
					}
				})
			}
			excepted := map[string]bool{}
			for _, v := range strings.Fields(retiredQParityExceptions[name]) {
				excepted[v] = true
			}
			for _, verb := range strings.Fields(retiredQCalledVerbs) {
				args := []string{"--dry-run"}
				if verb == "comment-pr" {
					args = append(args, "7", "body")
				}
				_, err := a.Do(t.Context(), verb, args, nil)
				unknown := err != nil && strings.Contains(err.Error(), "unknown verb")
				if unknown && !excepted[verb] {
					t.Errorf("MISSING %s %s: no handler and no exception: %v", name, verb, err)
				}
				if unknown {
					delete(excepted, verb)
				}
			}
			for verb := range excepted {
				t.Errorf("STALE %s %s: handled or no longer called", name, verb)
			}
			if _, err := a.Do(t.Context(), "no-such-verb", []string{"--dry-run"}, nil); err == nil || !strings.Contains(err.Error(), "unknown verb") {
				t.Errorf("an unknown verb is not called one: %v", err)
			}
		})
	}
}
