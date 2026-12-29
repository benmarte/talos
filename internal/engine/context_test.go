package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/review"
)

func TestEnvironmentEscapesListsAndUsesResolvedRoles(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, ".claude/agents/qa.md", "---\r\neffort: 'low' # note\r\n---\r\n")
	engineFile(t, dir, ".claude/agents/developer.md", "---\neffort: high\n---\n")
	const policy = `{
		"issues":{"skip_labels":["a\\x0a","b\\n","c"]},
		"verify":{"commands":["go test","make lint"]},
		"qa":{"browser":"invalid"},
		"pipeline":{"stage_when":{"docs":["labels:publish","diff_touches:docs/**"]}},
		"comments":{"header":"x\nFORGED=1\u202e[truncated]"},
		"agents":{"fallback":["codex"],"roles":{"qa":{"effort":"high"},"developer":{"effort":"high"},"docs":{"runner":"codex"}}}
	}`
	e := openEngine(t, dir, policy, nil, "CLAUDE_PLUGIN_ROOT=/fake")
	var b strings.Builder
	if code := e.Environment(t.Context(), &b); code != 0 {
		t.Fatal(b.String())
	}
	got := b.String()
	for _, want := range []string{
		`AGENT_SOURCE=repo override (.claude/agents/)`,
		`SKIP_LABELS=a\\x0a\nb\\n\nc`,
		`VERIFY_COMMANDS=go test\nmake lint`,
		`STAGE_WHEN=docs=labels:publish+diff_touches:docs/**`,
		`COMMENTS_HEADER_TPL=x\x0aFORGED=1\u202e\x5btruncated]`,
		"warn reason=invalid-value key=qa.browser\nQA_BROWSER=off",
		`agent.qa.fallback=codex`, `agent.qa.effort_notice=talos: notice: role 'qa' has effort=high in config but its frontmatter has effort=low`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, forbidden := range []string{"\nFORGED=", "agent.developer.effort_notice=", "agent.docs.fallback=", "\nref="} {
		if strings.Contains(got, forbidden) {
			t.Errorf("unexpected %q in %q", forbidden, got)
		}
	}
}

func TestEnvironmentProfileBorrowAndSkippedHarness(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	engineFile(t, home, "talos.pipeline.json", `{"agents":{"runner":"custom","runner_cmd":"base","profiles":{
		"native":{"mode":"native","fallback":["active"]},
		"active":{"mode":"adapter","roles":{"reviewer":{"profile":"remote"}}},
		"remote":{"mode":"adapter","runner_cmd":"other","model":"review-model"}
	}}}`)
	e := openEngine(t, dir, `{"execution":{"orchestrator":"llm"}}`, nil, "TALOS_HOME="+home, "TALOS_HARNESS=codex", "TALOS_PROFILE=native")
	var b strings.Builder
	if code := e.Environment(t.Context(), &b); code != 0 {
		t.Fatal(b.String())
	}
	for _, want := range []string{"PROFILE=active\nPROFILE_ORIGIN=fallback\nAGENTS_MODE=adapter\n", "PROFILE_INFO=remote mode=adapter runner=custom cli=present usable=yes\n", "PROFILE_SKIPPED=native reason=mode-native-unsupported-by-codex\n", "agent.reviewer.runner_cmd=other\nagent.reviewer.model=review-model\nagent.reviewer.profile=remote\n", "ref=harness\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in %q", want, b.String())
		}
	}
}

func TestEnvironmentStopsWithoutPartialOutput(t *testing.T) {
	for _, tc := range []struct{ policy, reason string }{
		{`{"execution":{"isolation":"branch"},"issues":{"max_parallel":2}}`, "isolation-invalid"},
		{`{"pipeline":{"stage_when":{"docs":["bad:value"]}}}`, "config-invalid detail=bad-condition:docs"},
	} {
		e := openEngine(t, t.TempDir(), tc.policy, nil)
		var b strings.Builder
		if code := e.Environment(t.Context(), &b); code != 1 || b.String() != "stop reason="+tc.reason+"\n" {
			t.Errorf("code=%d stdout=%q", code, b.String())
		}
	}
}

func docsAnswer(t *testing.T, e *Engine, wantCode int) string {
	t.Helper()
	var b strings.Builder
	if code := e.DocsGate(t.Context(), 11, 7, &b); code != wantCode {
		t.Fatalf("docs-gate: code=%d want=%d stdout=%q", code, wantCode, b.String())
	}
	return b.String()
}

func TestDocsGateConservativeDispatch(t *testing.T) {
	for _, tc := range []struct {
		policy string
		reads  routeReplies
		want   string
	}{
		{`{"roles":{"docs_mode":"always"},"pipeline":{"stage_when":{"docs":["labels:publish"]}}}`, routeReplies{"view-pr 11": `{"labels":[{"name":"private"}]}`}, "skip reason=role-off"},
		{`{"roles":{"docs_mode":"always"}}`, nil, "dispatch reason=always"},
		{`{}`, routeReplies{"read-comments 11": `{"comments":[{"body":"**Docs re-stamp refused**"}]}`}, "dispatch reason=docs-refusal"},
		{`{}`, routeReplies{"read-comments 11": `{"comments":[]}`}, "dispatch reason=fetch-failed"},
		{`{}`, routeReplies{"read-comments 11": `{"comments":[]}`, "pr-files 11": "source.go\n"}, "dispatch reason=fetch-failed"},
	} {
		e := sweepEngine(t, tc.policy, tc.reads)
		if got := docsAnswer(t, e, 0); got != "docs="+tc.want+"\n" {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}

func TestDocsGatePublishesOnlyOwnedEvidence(t *testing.T) {
	dir, _, git := processCheckout(t)
	const name = "manual/nested/chapter 1.md"
	engineFile(t, dir, name, "before\n")
	git("add", "manual")
	git("commit", "-qm", "before")
	approved := git("rev-parse", "HEAD")
	engineFile(t, dir, name, "after\n")
	engineFile(t, dir, "src/file", "not docs evidence\n")
	git("add", "manual", "src")
	git("commit", "-qm", "after")
	head := git("rev-parse", "HEAD")
	tmp := t.TempDir()
	e := openEngine(t, dir, `{"docs":{"paths":["manual/*.md"]},"markers":{"verify_authors":false}}`, nil, "TMPDIR="+tmp)
	reads := routeReplies{"pr-head 11": head, "read-comments 11": `{"comments":[]}`, "pr-files 11": "src/file\n" + name + "\n"}
	nextGate(t, e, reads)
	evidence := func(prefix string) string {
		t.Helper()
		line := docsAnswer(t, e, 0)
		path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix)
		if !ok || filepath.Dir(path) != tmp {
			t.Fatalf("bad evidence handoff: %q", line)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("evidence permissions: %v %v", info, err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := evidence("docs=dispatch reason=docs-paths paths-file="); got != name+"\n" {
		t.Fatalf("paths: %q", got)
	}
	reads["view-pr 11"] = `{"labels":[{"name":"docs:done"}],"headRefOid":"` + head + `"}`
	reads["read-comments 11"] = `{"comments":[{"body":"<!-- talos:approval sha=` + approved + ` role=docs -->"}]}`
	got := evidence("docs=dispatch reason=docs-delta shape=restamp restamp-file=")
	if !strings.HasPrefix(got, "approved_sha="+approved+"\nhead_sha="+head+"\n"+name+"\n") || !strings.Contains(got, "+after") || strings.Contains(got, "not docs evidence") {
		t.Fatalf("delta: %q", got)
	}
}

func TestDocsSkipPinsHeadAndRefusesRedCI(t *testing.T) {
	for _, moved := range []bool{true, false} {
		e, store := leaseEngine(t, `{"merge":{"required_checks":["lint"]}}`)
		seenFiles := false
		nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
			switch verb {
			case "pr-head":
				if moved && seenFiles {
					return []byte(strings.Repeat("b", 40)), nil
				}
				return []byte(strings.Repeat("a", 40)), nil
			case "read-comments":
				return []byte(`{"comments":[]}`), nil
			case "pr-files":
				seenFiles = true
				return []byte("src/code.go\n"), nil
			case "pr-checks-required":
				return nil, &review.ExitError{Code: 1, Message: "pr-checks-required: failed: lint"}
			default:
				t.Fatalf("unexpected provider call %s", verb)
				return nil, os.ErrInvalid
			}
		}))
		code, want := 0, "docs=redispatch reason=ci-failed checks=lint\n"
		if moved {
			code, want = 1, "stop reason=stamp-failed\n"
		}
		if got := docsAnswer(t, e, code); got != want {
			t.Fatalf("moved=%v: %q", moved, got)
		}
		wantLease(t, store, leases.StateFree)
	}
}

func TestDocsSkipGuardAndBookkeeping(t *testing.T) {
	dir, _, git := processCheckout(t)
	git("switch", "-c", "topic")
	engineFile(t, dir, "docs/index.md", "existing\n")
	engineFile(t, dir, "src/file", "existing\n")
	git("add", "docs", "src")
	git("commit", "-qm", "docs")
	head := git("rev-parse", "HEAD")
	e := openEngine(t, dir, `{"board":{"enabled":false},"comments":{"enabled":false},"spend":{"comment":false},"markers":{"verify_authors":false}}`, nil)
	var comments []map[string]string
	labels := []string{}
	client := nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb {
		case "pr-head":
			return []byte(head), nil
		case "pr-head-ref":
			return []byte("topic"), nil
		case "pr-files":
			return []byte("src/file\n"), nil
		case "read-comments":
			return json.Marshal(map[string]any{"comments": append([]map[string]string{}, comments...)})
		case "comment-pr":
			comments = append(comments, map[string]string{"body": string(body)})
			return nil, nil
		case "label-pr":
			labels = append(labels, args[2])
			return nil, nil
		case "view-pr":
			return json.Marshal(map[string]any{"headRefOid": head, "labels": labels})
		default:
			return nil, os.ErrInvalid
		}
	})
	ordinary := errors.New("ordinary guard")
	gate, err := review.NewGate(review.Options{Client: client, Config: e.Config.Get, DocsPushed: func(context.Context, string, string) error { return ordinary }})
	if err != nil {
		t.Fatal(err)
	}
	e.Gate = gate
	engineFile(t, dir, "docs/index.md", "uncommitted docs\n")
	if got := docsAnswer(t, e, 1); got != "stop reason=stamp-failed\n" || len(comments) != 0 || len(labels) != 0 {
		t.Fatalf("stamped uncommitted docs: %q %v %v", got, comments, labels)
	}
	engineFile(t, dir, "docs/index.md", "existing\n")
	engineFile(t, dir, "src/file", "unrelated local work\n")
	if got := docsAnswer(t, e, 0); got != "docs=skip reason=no-docs-paths\n" || len(labels) != 1 || labels[0] != "docs:done" || len(comments) != 1 || !strings.Contains(comments[0]["body"], "talos:approval sha="+head+" role=docs") {
		t.Fatalf("skip: %q labels=%v comments=%v", got, labels, comments)
	}
	if rows := keeperRows(t, e); len(rows) != 1 || rows[0]["event"] != "docs" || rows[0]["tokens"] != nil {
		t.Fatalf("expected a docs event with no agent usage: %v", rows)
	} else if rows[0]["automatic"] != true || rows[0]["model"] != nil || rows[0]["runner"] != nil || !rows[0].AutomaticSkip() {
		// No runner ran: the row says so instead of naming the configured one.
		t.Fatalf("the docs skip is not marked automatic: %v", rows[0])
	}
	_, err = gate.PostApproval(t.Context(), review.ApprovalRequest{Role: "docs", PR: 11})
	if !errors.Is(err, ordinary) {
		t.Fatalf("skip guard leaked into ordinary approval: %v", err)
	}
}
