package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

type handHost struct{ ref, head string }

func (h handHost) Do(_ context.Context, verb string, _ []string, _ []byte) ([]byte, error) {
	switch verb {
	case "pr-head-ref":
		return []byte(h.ref + "\n"), nil
	case "pr-head":
		return []byte(h.head + "\n"), nil
	}
	return nil, errors.New("unexpected " + verb)
}

// Only what a person did with a provider verb is logged, once it succeeded.
func TestStepsByHandAreLogged(t *testing.T) {
	head := strings.Repeat("c", 40)
	stamp := "post-approval: PR #19 qa marker posted and qa:pass label applied; stamp ok\n"
	for _, tc := range []struct {
		name, call, out, env string
		want                 []string
	}{
		{"issue unblocked", "label-issue 7 --add x --remove pipeline:blocked", "", "", []string{"hand_note unblocked 7 -"}},
		{"pull request unblocked", "label-pr 19 --remove pipeline:blocked", "", "", []string{"hand_note unblocked - 19"}},
		{"another label", "label-pr 19 --remove qa:pass", "", "", nil},
		{"added", "label-pr 19 --add pipeline:blocked", "", "", nil},
		{"by a stage", "label-pr 19 --remove pipeline:blocked", "", "TALOS_ROLE=qa", nil},
		{"by a run", "label-pr 19 --remove pipeline:blocked", "", "TALOS_RUN_STARTED=2026-01-01T00:00:00Z", nil},
		{"opened", "ready-pr 19 --issue 8", "", "", []string{"pr-opened  8 19"}},
		{"opened, issue from the branch", "draft-pr 19", "", "", []string{"pr-opened  7 19"}},
		{"approved", "post-approval 19 qa --body-file x", stamp, "", []string{"hand_note approval-posted - 19", "qa PASS 7 19"}},
		{"approved, issue named", "post-approval 19 qa --issue 8", stamp, "", []string{"hand_note approval-posted 8 19", "qa PASS 8 19"}},
		{"not stamped", "post-approval 19 qa", "post-approval: PR #19 qa marker posted; stamp stale\n", "", nil},
		{"not a number", "label-issue x --remove pipeline:blocked", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wtGit(t, "-C", dir, "init", "-q", "--template=", "-b", "main")
			wtWrite(t, dir+"/talos.pipeline.json", `{"vcs":{"provider":"github-api","repo":"offline/widget"}}`)
			t.Chdir(dir)
			for _, key := range []string{"TALOS_ROLE", "TALOS_RUN_STARTED", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RESULT_READONLY"} {
				t.Setenv(key, "")
			}
			if key, value, ok := strings.Cut(tc.env, "="); ok {
				t.Setenv(key, value)
			}
			env := []string{"HOME=" + dir, "TALOS_HOME=" + dir + "/private", "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
			cfg, err := config.Load(t.Context(), dir, env)
			if err != nil {
				t.Fatal(err)
			}
			words := strings.Fields(tc.call)
			args, issue := splitIssue(words[0], words[1:])
			if slices.Contains(args, "--issue") && words[0] != "post-approval" {
				t.Errorf("the provider would be asked about --issue: %q", args)
			}
			var diag strings.Builder
			for range 2 { // a second pr-opened of the same pull request is not logged
				handStep{cfg, env, handHost{"feat/issue-7-part", head}, &diag}.record(t.Context(), words[0], args, issue, []byte(tc.out))
			}
			data, _ := os.ReadFile(dir + "/.git/talos/events.jsonl")
			var got []string
			for line := range strings.Lines(string(data)) {
				var row struct {
					Event, Kind, Verdict, Sha, Source string
					Issue, PR                         *json.Number
				}
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatal(err)
				}
				word := func(n *json.Number) string {
					if n == nil {
						return "-"
					}
					return n.String()
				}
				if row.Event == "qa" && (row.Sha != head || row.Source != "hand") {
					t.Errorf("the approval is not bound to its head: %s", line)
				}
				got = append(got, strings.Join([]string{row.Event, row.Kind + row.Verdict, word(row.Issue), word(row.PR)}, " "))
			}
			want := tc.want
			if !strings.HasPrefix(tc.name, "opened") {
				want = append(slices.Clone(want), want...)
			}
			if !slices.Equal(got, want) {
				t.Errorf("logged %q, want %q (%s)", got, want, &diag)
			}
		})
	}
}
