package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type bootstrapHost func(*http.Request, map[string]any) (int, string)

func (f bootstrapHost) RoundTrip(r *http.Request) (*http.Response, error) {
	var body map[string]any
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
	}
	status, answer := f(r, body)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

func serveBootstrap(t *testing.T, f bootstrapHost) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = f
	t.Cleanup(func() { http.DefaultTransport = previous })
}

func bootstrap(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, diag strings.Builder
	code := runBootstrap(t.Context(), args, &out, &diag)
	return code, out.String(), diag.String()
}

func TestBootstrapLabelsCommand(t *testing.T) {
	auxiliaryDir(t)
	t.Setenv("GITHUB_TOKEN", "fixture")
	posts := 0
	serveBootstrap(t, func(r *http.Request, body map[string]any) (int, string) {
		posts++
		if r.Method != "POST" || r.URL.String() != "https://api.github.com/repos/acme/widget/labels" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		data, _ := json.Marshal(body)
		return 201, string(data)
	})
	// The override works before there is a configuration.
	code, out, diag := bootstrap(t, "bootstrap-labels", "acme/widget")
	if code != 0 || diag != "" || strings.Count(out, "\n  + ") != posts || posts < 30 || !strings.Contains(out, "\n  + pipeline:ready\n") {
		t.Fatalf("exit %d after %d requests, out=%q diag=%q", code, posts, out, diag)
	}
	serveBootstrap(t, func(*http.Request, map[string]any) (int, string) { return 403, "sensitive" })
	code, out, diag = bootstrap(t, "bootstrap-labels", "acme/widget")
	if code != 1 || strings.Contains(out, "+") || diag != "bootstrap-labels: failed to create or edit label 'pipeline:ready' in acme/widget: HTTP 403\n" {
		t.Fatalf("refused: exit %d, out=%q diag=%q", code, out, diag)
	}
}

func TestBootstrapBoardCommand(t *testing.T) {
	auxiliaryDir(t)
	t.Setenv("GITHUB_TOKEN", "fixture")
	auxiliaryFile(t, "talos.pipeline.json", `{"vcs":{"repo":"acme/widget"},"board":{"project_number":7}}`)
	const complete = `{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":%,"field":{"id":"F","name":"Status","options":[{"id":"1","name":"Ready","color":"GRAY"},{"id":"2","name":"In progress","color":"GRAY"},{"id":"3","name":"In review","color":"GRAY"},{"id":"4","name":"Done","color":"GRAY"},{"id":"5","name":"Blocked","color":"GRAY"}]}}}}}`
	for _, tc := range []struct {
		args          []string
		owner, number string
	}{
		{nil, "acme", "7"}, {[]string{"other"}, "other", "7"}, {[]string{"other", "9"}, "other", "9"},
		{[]string{"other/9"}, "other", "9"}, {[]string{"/9"}, "acme", "9"}, {[]string{"other/"}, "other", "7"},
	} {
		serveBootstrap(t, func(r *http.Request, body map[string]any) (int, string) {
			vars, _ := body["variables"].(map[string]any)
			project, _ := json.Marshal(vars["project"])
			if r.URL.String() != "https://api.github.com/graphql" || vars["owner"] != tc.owner || string(project) != tc.number {
				t.Errorf("%q asked %s for %v", tc.args, r.URL, vars)
			}
			return 200, strings.Replace(complete, "%", tc.number, 1)
		})
		code, out, diag := bootstrap(t, append([]string{"bootstrap-board"}, tc.args...)...)
		if code != 0 || diag != "" || !strings.Contains(out, "for "+tc.owner+" project #"+tc.number+"\n") {
			t.Errorf("%q: exit %d, out=%q diag=%q", tc.args, code, out, diag)
		}
	}
}

func TestBootstrapRefusesBeforeAnyRequest(t *testing.T) {
	auxiliaryDir(t)
	t.Setenv("GITHUB_TOKEN", "fixture")
	serveBootstrap(t, func(r *http.Request, _ map[string]any) (int, string) {
		t.Errorf("request to %s", r.URL)
		return 500, ""
	})
	for _, args := range [][]string{
		nil, {"bootstrap"}, {"bootstrap-labels", "widget"}, {"bootstrap-labels", "a/b/c"}, {"bootstrap-labels", "a/b", "c"},
		{"bootstrap-board", "7"}, {"bootstrap-board", ""}, {"bootstrap-board", "/"}, {"bootstrap-board", "acme", ""}, {"bootstrap-board", "acme", "0"},
		{"bootstrap-board", "acme", "07"}, {"bootstrap-board", "acme", "99999999999"}, {"bootstrap-board", "acme/x"}, {"bootstrap-board", "a/7/8"},
		{"bootstrap-board", "-acme", "7"}, {"bootstrap-board", "acme", "7", "8"},
	} {
		if code, out, diag := bootstrap(t, args...); code != 2 || out != "" || !strings.Contains(diag, "usage: ") {
			t.Errorf("%q: exit %d, out=%q diag=%q", args, code, out, diag)
		}
	}
	for _, name := range []string{"TALOS_RESULT_READONLY", "TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RUN_PID", "TALOS_DETACHED"} {
		t.Setenv(name, "1")
		for _, verb := range []string{"bootstrap-labels", "bootstrap-board"} {
			if code, out, diag := bootstrap(t, verb); code != 1 || out != "" || diag != verb+": operator context required\n" {
				t.Errorf("%s %s: exit %d, out=%q diag=%q", name, verb, code, out, diag)
			}
		}
		t.Setenv(name, "")
	}
	for _, tc := range []struct {
		config, verb string
		code         int
		out          string
	}{
		{`{"vcs":`, "bootstrap-labels", 3, ""},
		{`{"vcs":`, "bootstrap-board", 3, ""},
		{`{"vcs":{"provider":"file"}}`, "bootstrap-labels", 2, ""},
		{`{"vcs":{"provider":"file"}}`, "bootstrap-board", 0, "board disabled\n"},
		{`{"board":{"enabled":false,"project_number":7}}`, "bootstrap-board", 0, "board disabled\n"},
	} {
		auxiliaryFile(t, "talos.pipeline.json", tc.config)
		if code, out, diag := bootstrap(t, tc.verb); code != tc.code || out != tc.out || (diag == "") != (tc.code == 0) {
			t.Errorf("%s with %s: exit %d, out=%q diag=%q", tc.verb, tc.config, code, out, diag)
		}
	}
}
