package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #1770: with an SSH origin, board.owner and board.project_number and no
// vcs.repo, `talos board --dry-run` names the origin's repository without a
// request, and `talos vcs create-issue` puts the new pipeline issue on the
// board of that repository; a board that refuses it leaves the issue, exit 0
// and one warn line with a fixed cause. Offline: a stand-in git answers the
// origin and a fake host answers GitHub.
func TestBoardResolvesTheOriginRepository1770(t *testing.T) {
	dir := auxiliaryDir(t)
	git := "#!/bin/sh\nif [ \"$1 $2 $3\" = 'remote get-url origin' ]; then echo git@github.com:acme/widget.git; exit 0; fi\nexit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(git), 0o700); err != nil {
		t.Fatal(err)
	}
	auxiliaryFile(t, "talos.pipeline.json", `{"vcs":{"provider":"github"},"issues":{"assignee":"none"},"board":{"enabled":true,"owner":"personal-user","project_number":4}}`)
	auxiliaryFile(t, "body.md", "body\n")

	serveBootstrap(t, func(r *http.Request, _ map[string]any) (int, string) {
		t.Errorf("a dry run sent %s %s", r.Method, r.URL)
		return 500, ""
	})
	var out, diag strings.Builder
	code := runBoard(t.Context(), []string{"--dry-run", "393", "Ready"}, &out, &diag)
	if code != 0 || diag.String() != "" || !strings.HasPrefix(out.String(), "[dry-run] gh project item-add 4 --owner personal-user --url https://github.com/acme/widget/issues/393\n[dry-run] gh project item-edit ") {
		t.Fatalf("dry run: exit %d out %q diag %q", code, out.String(), diag.String())
	}

	t.Setenv("GITHUB_TOKEN", "fixture")
	const (
		lookup  = `{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":4,"field":{"id":"F","name":"Status","options":[{"name":"Ready","id":"O"}]}}},"repository":{"nameWithOwner":"acme/widget","issue":{"id":"I","number":7,"projectItems":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}}}`
		added   = `{"data":{"addProjectV2ItemById":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`
		moved   = `{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"M","project":{"id":"P"},"content":{"id":"I"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O"}}}}}`
		missing = `{"data":{"repositoryOwner":{"projectV2":null},"repository":null},"errors":[{"type":"NOT_FOUND","path":["repositoryOwner","projectV2"],"message":"private ghp_fixture"}]}`
	)
	for _, tc := range []struct {
		name    string
		replies []string
		said    string
	}{
		{"added", []string{lookup, added, moved}, ""},
		{"project missing", []string{missing}, "warn reason=board-add-failed issue=7 cause=project-not-found\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var graphql []map[string]any
			serveBootstrap(t, func(r *http.Request, body map[string]any) (int, string) {
				switch r.Method + " " + r.URL.String() {
				case "POST https://api.github.com/repos/acme/widget/issues":
					return 201, `{"number":7,"html_url":"https://github.com/acme/widget/issues/7"}`
				case "POST https://api.github.com/graphql":
					vars, _ := body["variables"].(map[string]any)
					graphql = append(graphql, vars)
					if len(graphql) > len(tc.replies) {
						t.Errorf("unexpected board request %v", vars)
						return 500, ""
					}
					return 200, tc.replies[len(graphql)-1]
				}
				t.Errorf("unexpected %s %s", r.Method, r.URL)
				return 500, ""
			})
			var out, diag strings.Builder
			code := runVCS(t.Context(), []string{"create-issue", "a title", "body.md", "--label", "pipeline:ready"}, os.Stdin, &out, &diag)
			if code != 0 || out.String() != "https://github.com/acme/widget/issues/7\n" {
				t.Fatalf("create-issue: exit %d out %q diag %q", code, out.String(), diag.String())
			}
			if strings.Contains(diag.String(), "board-add-failed") != (tc.said != "") || !strings.Contains(diag.String(), tc.said) || strings.Contains(diag.String(), "ghp_") {
				t.Fatalf("diag %q, want %q", diag.String(), tc.said)
			}
			if len(graphql) != len(tc.replies) {
				t.Fatalf("%d board requests", len(graphql))
			}
			if v := graphql[0]; v["owner"] != "personal-user" || v["org"] != "acme" || v["repo"] != "widget" || v["number"] != json.Number("7") && v["number"] != float64(7) {
				t.Fatalf("lookup %v", v)
			}
		})
	}

	// A live move that fails names the same fixed cause, never GitHub's text.
	serveBootstrap(t, func(r *http.Request, _ map[string]any) (int, string) {
		if r.URL.String() != "https://api.github.com/graphql" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		return 200, missing
	})
	out.Reset()
	diag.Reset()
	code = runBoard(t.Context(), []string{"393", "Ready"}, &out, &diag)
	if code != 1 || out.String() != "" || !strings.HasSuffix(diag.String(), "(cause=project-not-found)\n") || strings.Contains(diag.String(), "ghp_") {
		t.Fatalf("live: exit %d out %q diag %q", code, out.String(), diag.String())
	}
}
