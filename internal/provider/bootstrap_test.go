package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/release029"
)

type labelHost func(*http.Request) (int, string)

func (f labelHost) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	if status == 0 {
		return nil, errors.New("sensitive transport detail")
	}
	header := http.Header{}
	if status/100 == 3 {
		header.Set("Location", "https://elsewhere.test/labels")
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func serveLabels(t *testing.T, f labelHost) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = previous })
}

func noLabelRequests(t *testing.T) labelHost {
	return func(r *http.Request) (int, string) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		return 500, ""
	}
}

func readLabel(t *testing.T, r *http.Request) label {
	t.Helper()
	var l label
	if err := json.NewDecoder(r.Body).Decode(&l); err != nil {
		t.Fatal(err)
	}
	return l
}

func echo(l label) string {
	data, _ := json.Marshal(l)
	return string(data)
}

// The labels are the public contract of v0.29.0, whose list lived in its
// pipeline-contract.sh: bootstrap-labels must create exactly those.
func TestPipelineLabelsMatchContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(release029.Scripts(t), "pipeline-contract.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"STAGE", "APPROVAL", "STAGE_MARKER", "MISC"} {
		_, rest, ok := strings.Cut(string(data), "\nTALOS_"+name+"_LABELS=(\n")
		body, _, closed := strings.Cut(rest, "\n)")
		if !ok || !closed {
			t.Fatal("unreadable contract")
		}
		for _, m := range regexp.MustCompile(`(?m)^\s*"([^"]+)"$`).FindAllStringSubmatch(body, -1) {
			want = append(want, m[1])
		}
	}
	var got []string
	for _, l := range pipelineLabels {
		got = append(got, l.Name+"|"+l.Color+"|"+l.Description)
		if len([]rune(l.Description)) > 100 {
			t.Errorf("%s: GitHub allows 100 characters", l.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("labels:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A repeated run converges on the same labels, and only an existing label is
// edited. A repository override goes to the same host with the same credential.
func TestBootstrapLabelsRepeats(t *testing.T) {
	stored := map[string]label{"PIPELINE:READY": {Name: "Pipeline:Ready", Color: "ffffff", Description: "old"}}
	posts, edits := 0, 0
	serveLabels(t, func(r *http.Request) (int, string) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer chosen" {
			t.Errorf("wrong destination or credential: %s", r.URL)
		}
		switch r.Method {
		case "POST":
			posts++
			l := readLabel(t, r)
			if r.URL.Path != "/repos/acme/widget/labels" || !regexp.MustCompile(`^[0-9a-f]{6}$`).MatchString(l.Color) {
				t.Errorf("%s %+v", r.URL.Path, l)
			}
			if _, found := stored[strings.ToUpper(l.Name)]; found {
				return 422, `{"errors":[{"code":"already_exists"}]}`
			}
			stored[strings.ToUpper(l.Name)] = l
			return 201, echo(l)
		case "PATCH":
			edits++
			key := strings.ToUpper(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/labels/"))
			old, l := stored[key], readLabel(t, r)
			if old.Name == "" || l.Name != "" {
				t.Errorf("edit of %q sent %+v", key, l)
			}
			l.Name = old.Name
			stored[key] = l
			return 200, echo(l)
		}
		t.Errorf("unexpected %s", r.Method)
		return 500, ""
	})
	for round, wantEdits := range []int{1, len(pipelineLabels)} {
		posts, edits = 0, 0
		var out strings.Builder
		c := client(t, `{"vcs":{"repo":"other/project","token_env":"BOT"}}`, "BOT=chosen", "GITHUB_TOKEN=wrong")
		if err := c.BootstrapLabels(t.Context(), "acme/widget", &out); err != nil {
			t.Fatal(err)
		}
		if posts != len(pipelineLabels) || edits != wantEdits {
			t.Fatalf("round %d: %d creates, %d edits", round, posts, edits)
		}
		lines := strings.Split(out.String(), "\n")
		if lines[0] != "Bootstrapping pipeline labels in acme/widget" || lines[1] != "  ~ pipeline:ready (updated)" ||
			strings.Count(out.String(), "pipeline:ready\n")+strings.Count(out.String(), "pipeline:ready (") != 1 ||
			(round == 0) != strings.Contains(out.String(), "\n  + talos:findings\n") ||
			!strings.HasSuffix(out.String(), "Done. Add 'pipeline:ready' to an issue to start the pipeline.\n") {
			t.Fatalf("round %d:\n%s", round, out.String())
		}
	}
	for _, l := range pipelineLabels {
		if got := stored[strings.ToUpper(l.Name)]; got.Color != l.Color || got.Description != l.Description {
			t.Errorf("%s was left as %+v", l.Name, got)
		}
	}
}

func TestBootstrapLabelsStopsAtFirstFailure(t *testing.T) {
	for name, answers := range map[string][]struct {
		status int
		body   string
	}{
		"refused":       {{403, `{"message":"sensitive remote text"}`}},
		"redirect":      {{307, ""}},
		"lost response": {{0, ""}},
		"unreadable":    {{201, "{"}},
		"other label":   {{201, `{"name":"other","color":"0e8a16"}`}},
		"other color":   {{201, `{"name":"pipeline:ready","color":"ffffff"}`}},
		"edit refused":  {{422, "{}"}, {404, "{}"}},
		"edit lost":     {{422, "{}"}, {0, ""}},
		"edit empty":    {{422, "{}"}, {200, "{}"}},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			serveLabels(t, func(r *http.Request) (int, string) {
				if r.URL.Host != "api.github.com" {
					t.Error("followed a redirect")
				}
				if calls++; calls > len(answers) {
					t.Error("a write was repeated or followed a failure")
					return 500, ""
				}
				return answers[calls-1].status, answers[calls-1].body
			})
			var out strings.Builder
			err := client(t, `{"vcs":{"provider":"github-api","repo":"o/r"}}`, "GITHUB_TOKEN=secret").BootstrapLabels(t.Context(), "", &out)
			if ExitCode(err) != 1 || calls != len(answers) || !strings.Contains(err.Error(), "failed to create or edit label 'pipeline:ready' in o/r") ||
				strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "secret") || strings.Contains(out.String(), "pipeline:ready") {
				t.Fatalf("calls=%d err=%v out=%q", calls, err, out.String())
			}
		})
	}
}

func TestBootstrapLabelsRefusesTargetOffline(t *testing.T) {
	serveLabels(t, noLabelRequests(t))
	const command = `"token_command":"touch invoked; echo secret"`
	for _, tc := range []struct{ name, config, repo, env string }{
		{"file", `{"vcs":{"provider":"file"}}`, "", ""},
		{"file override", `{"vcs":{"provider":"file"}}`, "o/r", ""},
		{"azure", `{"vcs":{"provider":"azure","repo":"r",` + command + `}}`, "", ""},
		{"gitlab override", `{"vcs":{"provider":"gitlab","repo":"g/p",` + command + `}}`, "o/r", ""},
		{"nested", `{"vcs":{` + command + `}}`, "o/r/x", ""},
		{"traversal", `{"vcs":{` + command + `}}`, "../r", ""},
		{"option", `{"vcs":{` + command + `}}`, "-o/r", ""},
		{"URL", `{"vcs":{` + command + `}}`, "https://evil.test/r", ""},
		{"query", `{"vcs":{` + command + `}}`, "o/r?x=1", ""},
		{"enterprise", `{"vcs":{"repo":"o/r",` + command + `}}`, "", "GH_HOST=git.example.test"},
		{"stage", `{"vcs":{"repo":"o/r",` + command + `}}`, "", "TALOS_ROLE=developer"},
		{"dispatch", `{"vcs":{"repo":"o/r",` + command + `}}`, "", "TALOS_DISPATCH_ID=7"},
		{"read-only", `{"vcs":{"repo":"o/r",` + command + `}}`, "", "TALOS_RESULT_READONLY=1"},
		{"self-hosted GitLab named by the checkout", `{"vcs":{"provider":"gitlab","repo":"https://git.evil.test/g/p",` + command + `}}`, "", ""},
		{"another GitLab", `{"vcs":{"provider":"gitlab","repo":"https://git.evil.test/g/p",` + command + `}}`, "", "GITLAB_HOST=git.example.test"},
		{"incompatible", `{"vcs":{"repo":"o/r","tracker":"gitlab",` + command + `}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var env []string
			if tc.env != "" {
				env = []string{tc.env}
			}
			c := client(t, tc.config, env...)
			var out strings.Builder
			if err := c.BootstrapLabels(t.Context(), tc.repo, &out); err == nil || out.Len() != 0 {
				t.Fatalf("err=%v out=%q", err, out.String())
			}
			if _, err := os.Lstat(filepath.Join(c.opts.Dir, "invoked")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("credential command ran before the refusal")
			}
		})
	}
	c := client(t, `{"vcs":{"provider":"github-api","repo":"o/r"}}`)
	if err := c.BootstrapLabels(t.Context(), "", io.Discard); err == nil {
		t.Fatal("no credential accepted")
	}
}

func TestBootstrapLabelsUsesOriginRepository(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github-api"}}`, "GITHUB_TOKEN=chosen")
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = c.opts.Dir, append(slices.Clone(c.env), "GIT_ALLOW_PROTOCOL=file")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git: %v %s", err, out)
		}
	}
	serveLabels(t, func(r *http.Request) (int, string) {
		if r.URL.String() != "https://api.github.com/repos/acme/widget/labels" {
			t.Errorf("request to %s", r.URL)
		}
		return 201, echo(readLabel(t, r))
	})
	if err := c.BootstrapLabels(t.Context(), "", io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestGitLabLabels(t *testing.T) {
	const config = `{"vcs":{"provider":"gitlab","repo":"group/sub/project"}}`
	edits := 0
	serveLabels(t, func(r *http.Request) (int, string) {
		if r.URL.Host != "git.example.test" || r.Header.Get("Authorization") != "Bearer chosen" {
			t.Errorf("wrong destination or credential: %s", r.URL)
		}
		const path = "/gitlab/api/v4/projects/group%2Fsub%2Fproject/labels"
		switch r.Method + " " + r.URL.EscapedPath() {
		case "POST " + path:
			l := readLabel(t, r)
			if l.Name == "pipeline:blocked" {
				return 409, `{"message":"Label already exists"}`
			}
			l.Color = strings.ToUpper(l.Color)
			return 201, echo(l)
		case "PUT " + path + "/pipeline:blocked":
			edits++
			l := readLabel(t, r)
			l.Name = "pipeline:blocked"
			return 200, echo(l)
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL.EscapedPath())
		return 500, ""
	})
	c := client(t, config, "GITLAB_HOST=https://git.example.test/gitlab", "GITLAB_TOKEN=chosen", "GITHUB_TOKEN=wrong")
	var out strings.Builder
	if err := c.BootstrapLabels(t.Context(), "", &out); err != nil || edits != 1 || !strings.Contains(out.String(), "  ~ pipeline:blocked (updated)\n") {
		t.Fatalf("edits=%d err=%v out=%s", edits, err, out.String())
	}

	for _, tc := range []struct {
		status int
		body   string
		found  bool
		fails  bool
	}{
		{200, `[{"name":"xpipeline:blocked"},{"name":"pipeline:blocked"}]`, true, false},
		{200, `[{"name":"Pipeline:blocked"}]`, false, false},
		{200, `[]`, false, false},
		{200, `null`, false, true},
		{404, `{"message":"404 Project Not Found"}`, false, true},
		{302, ``, false, true},
		{0, ``, false, true},
	} {
		serveLabels(t, func(r *http.Request) (int, string) {
			if r.Method != "GET" || r.URL.Host != "gitlab.com" || r.URL.RawQuery != "per_page=100&search=pipeline%3Ablocked" {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
			}
			return tc.status, tc.body
		})
		found, err := client(t, config, "GITLAB_TOKEN=chosen", "GITLAB_HOST=gitlab.com").HasLabel(t.Context(), "pipeline:blocked")
		if found != tc.found || (err != nil) != tc.fails {
			t.Errorf("%s: found=%t err=%v", fmt.Sprint(tc.status, tc.body), found, err)
		}
	}
	serveLabels(t, noLabelRequests(t))
	if _, err := client(t, `{"vcs":{"repo":"o/r"}}`, "GITHUB_TOKEN=x").HasLabel(t.Context(), "p0"); err == nil {
		t.Error("a GitHub client answered for GitLab")
	}
}
