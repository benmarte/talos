package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

type protectionHost func(path string) (int, string)

func (f protectionHost) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := 500, ""
	if r.Method == "GET" && r.URL.Host == "api.github.com" {
		status, body = f(r.URL.Path)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// draftDecision resolves one mode in a directory that is no checkout. Without a
// host, any request fails the test.
func draftDecision(t *testing.T, dir, text, mode string, host protectionHost, extra ...string) (string, []string) {
	t.Helper()
	if host == nil {
		host = func(path string) (int, string) {
			t.Errorf("%s asked the host for %s", mode, path)
			return 500, ""
		}
	}
	previous := http.DefaultTransport
	http.DefaultTransport = host
	defer func() { http.DefaultTransport = previous }()
	engineFile(t, dir, "talos.pipeline.json", text)
	env := append([]string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}, extra...)
	c, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	value, err := DraftDecision(t.Context(), dir, env, c, mode, func(line string) { notes = append(notes, line) })
	if err != nil {
		t.Fatal(err)
	}
	return value, notes
}

// Each mode prints its own answer and explains only that answer.
func TestDraftDecision(t *testing.T) {
	const (
		token  = `"token_command":"touch credential; exit 1"`
		checks = `"merge":{"required_checks":["unit"]}`
		on     = `"ci":{"parallel_with_qa":true}`
	)
	for _, tc := range []struct{ keys, mode, want, note string }{
		{`"vcs":{` + token + `}`, "resolve", "true", ""},
		{`"pr":{"draft":false}`, "resolve", "false", ""},
		{`"vcs":{"provider":"github-api"}`, "resolve", "false", "pipeline: pr.draft ignored: provider github-api cannot open draft PRs"},
		{`"vcs":{"provider":"file"}`, "resolve", "false", ""},
		{`"vcs":{"provider":"file"},"pr":{"draft":true}`, "resolve", "false", "pipeline: pr.draft ignored: provider file cannot open draft PRs"},
		{`"vcs":{"provider":"gitlab"}`, "resolve", "true", ""},
		{`"vcs":{"provider":"azure"}`, "resolve", "true", ""},
		// Another key's problem is not this answer's note.
		{`"pr":{"ready_gate":"banana"},` + on, "resolve", "true", ""},

		{``, "ready-gate", "off", ""},
		{`"vcs":{` + token + `},"pr":{"ready_gate":"qa-local"}`, "ready-gate", "qa-local", ""},
		{`"pr":{"ready_gate":"banana"}`, "ready-gate", "off", "pipeline: pr.ready_gate: unknown value, reading it as off (use qa-local or off)"},
		{`"vcs":{"provider":"github-api"},"pr":{"ready_gate":"qa-local"}`, "ready-gate", "off", "pipeline: pr.ready_gate ignored: provider github-api cannot open draft PRs"},
		{`"pr":{"ready_gate":"qa-local","draft":false}`, "ready-gate", "off", "pipeline: pr.ready_gate ignored: pr.draft is off, so there is no draft window"},
		{`"pr":{"ready_gate":"qa-local"},"roles":{"qa":false}`, "ready-gate", "off", "pipeline: pr.ready_gate ignored: roles.qa is off, so there is no QA stage to gate on"},
		{`"pr":{"draft":false},"roles":{"qa":false}`, "ready-gate", "off", ""},

		{checks, "ci-parallel", "true", ""},
		{checks + `,"ci":{"parallel_with_qa":false}`, "ci-parallel", "false", ""},
		{checks + `,"pr":{"draft":false}`, "ci-parallel", "false", ""},
		{``, "ci-parallel", "false", ""},
		{checks + `,"pr":{"draft":false},` + on, "ci-parallel", "false", "pipeline: ci.parallel_with_qa ignored: pr.draft is off, so there is no draft window"},
		{checks + `,"roles":{"qa":false},` + on, "ci-parallel", "false", "pipeline: ci.parallel_with_qa ignored: roles.qa is off, so there is no QA stage"},
		{on, "ci-parallel", "false", "pipeline: ci.parallel_with_qa ignored: merge.required_checks is empty, so CI cannot be the oracle"},
		{checks + `,"pr":{"ready_gate":"qa-local"},` + on, "ci-parallel", "false", "pipeline: ci.parallel_with_qa ignored: pr.ready_gate is qa-local, which runs QA before CI"},

		{``, "queue-ci", "pr", ""},
		{`"merge":{"queue":"talos","queue_ci":"pr"}`, "queue-ci", "pr", ""},
		{`"merge":{"queue_ci":"candidate"}`, "queue-ci", "pr", "pipeline: merge.queue_ci ignored: merge.queue is not talos, so there is no Talos merge queue"},
		{`"merge":{"queue":"talos","queue_ci":"candidate"},"pr":{"draft":false}`, "queue-ci", "pr", "pipeline: merge.queue_ci ignored: pr.draft is off, so there is no draft window"},
		{`"merge":{"queue":"talos","queue_ci":"candidate"},"roles":{"qa":false}`, "queue-ci", "pr", "pipeline: merge.queue_ci ignored: roles.qa is off, so there is no QA stage"},
		{`"vcs":{"provider":"azure"},"merge":{"queue":"native","queue_ci":"candidate"}`, "queue-ci", "pr", "note reason=queue-ci-protected base=main"},
	} {
		dir := t.TempDir()
		value, notes := draftDecision(t, dir, "{"+tc.keys+"}", tc.mode, nil)
		if value != tc.want || strings.Join(notes, "\n") != tc.note {
			t.Errorf("%s {%s}: %q %q, want %q %q", tc.mode, tc.keys, value, notes, tc.want, tc.note)
		}
		if _, err := os.Lstat(filepath.Join(dir, "credential")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s {%s} ran the credential command", tc.mode, tc.keys)
		}
	}
}

func TestDraftDecisionReadsWorkflows(t *testing.T) {
	const skips = "jobs:\n  t:\n    if: >-\n      github.event.pull_request.draft != true\n"
	dir := t.TempDir()
	engineFile(t, dir, ".github/workflows/w.yml", "on: pull_request\n"+skips)
	value, notes := draftDecision(t, dir, `{}`, "resolve", nil)
	if value != "false" || len(notes) != 1 || !strings.Contains(notes[0], "using the ready PR flow for this run") {
		t.Errorf("unset: %q %q", value, notes)
	}
	value, notes = draftDecision(t, dir, `{"pr":{"draft":true}}`, "resolve", nil)
	if value != "true" || len(notes) != 1 || !strings.Contains(notes[0], "QA will wait for a run that never starts") {
		t.Errorf("explicit: %q %q", value, notes)
	}
	value, notes = draftDecision(t, dir, `{}`, "resolve", nil, "TALOS_DRAFT_CHECK_NO_YAML=1")
	if value != "true" || len(notes) != 1 || !strings.Contains(notes[0], "could not verify") {
		t.Errorf("by line: %q %q", value, notes)
	}
	// The other modes inherit the answer without its warning.
	value, notes = draftDecision(t, dir, `{"merge":{"required_checks":["unit"]}}`, "ci-parallel", nil)
	if value != "false" || len(notes) != 0 {
		t.Errorf("ci-parallel: %q %q", value, notes)
	}
}

func TestDraftDecisionQueueProtection(t *testing.T) {
	const text = `{"base_branch":"release/v2","vcs":{"repo":"o/r"},"ci":{"parallel_with_qa":true},"merge":{"queue":"talos","queue_ci":"candidate","required_checks":["unit"]}}`
	const protected = "note reason=queue-ci-protected base=release/v2"
	open := func(path string) (int, string) {
		switch path {
		case "/repos/o/r/branches/release/v2":
			return 200, `{"protected":false}`
		case "/repos/o/r/rules/branches/release/v2":
			return 200, `[]`
		}
		t.Errorf("unexpected read of %s", path)
		return 500, ""
	}
	closed := func(string) (int, string) { return 404, "{}" }
	value, notes := draftDecision(t, t.TempDir(), text, "queue-ci", open, "GITHUB_TOKEN=fixture")
	if value != "candidate" || len(notes) != 0 {
		t.Errorf("open: %q %q", value, notes)
	}
	value, notes = draftDecision(t, t.TempDir(), text, "ci-parallel", open, "GITHUB_TOKEN=fixture")
	if value != "false" || !slices.Equal(notes, []string{"pipeline: ci.parallel_with_qa ignored: merge.queue_ci is candidate, the merge-queue candidate is the CI gate"}) {
		t.Errorf("open, ci-parallel: %q %q", value, notes)
	}
	value, notes = draftDecision(t, t.TempDir(), text, "queue-ci", closed, "GITHUB_TOKEN=fixture")
	if value != "pr" || !slices.Equal(notes, []string{protected}) {
		t.Errorf("unreadable: %q %q", value, notes)
	}
	// The run's own answer needs no read.
	value, notes = draftDecision(t, t.TempDir(), text, "queue-ci", nil, "TALOS_RUN_QUEUE_CI=candidate")
	if value != "candidate" || len(notes) != 0 {
		t.Errorf("run: %q %q", value, notes)
	}
	value, notes = draftDecision(t, t.TempDir(), text, "queue-ci", nil, "TALOS_RUN_QUEUE_CI=pr", "TALOS_RUN_QUEUE_CI_NOTE=release/v2")
	if value != "pr" || !slices.Equal(notes, []string{protected}) {
		t.Errorf("run note: %q %q", value, notes)
	}
}

func TestDraftDecisionStops(t *testing.T) {
	c, err := config.Load(t.Context(), t.TempDir(), []string{"HOME=/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DraftDecision(t.Context(), t.TempDir(), nil, c, "anything", nil); err == nil {
		t.Error("unknown mode answered")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, mode := range []string{"resolve", "ready-gate", "ci-parallel", "queue-ci"} {
		if value, err := DraftDecision(ctx, t.TempDir(), []string{"PATH="}, c, mode, nil); !errors.Is(err, context.Canceled) || value != "" {
			t.Errorf("%s: %q %v", mode, value, err)
		}
	}
	env := []string{"PATH=", "TALOS_RUN_POLICY=x", "TALOS_RUN_DRAFT=maybe"}
	if value, err := DraftDecision(t.Context(), t.TempDir(), env, c, "resolve", nil); err == nil || value != "" {
		t.Errorf("damaged run value answered %q", value)
	}
}
