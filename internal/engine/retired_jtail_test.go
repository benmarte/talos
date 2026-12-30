package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

func TestRetiredJTailSweepOperatorScope(t *testing.T) {
	const issues = `[
		{"number":10,"labels":["pipeline:ready"]}, {"number":11,"labels":["pipeline:ready"]},
		{"number":20,"author":"bot","body":"Depends on: #99"},
		{"number":21,"author":"bot","body":"Depends on: #99"},
		{"number":22,"author":"bot","body":"Depends on: #30"},
		{"number":30,"labels":["pipeline:blocked"]}, {"number":31,"labels":["pipeline:blocked"]},
		{"number":40,"labels":["pipeline:epic-decomposed"]}, {"number":41,"labels":["pipeline:epic-decomposed"]}]`
	for _, tc := range []struct {
		name        string
		claim       bool
		failure     int
		wantReads   int
		wantFind    []string
		wantClosed  []string
		wantReady   []string
		wantBlocked int
	}{
		{"mine", true, 0, 1, []string{"11", "31", "41"}, []string{"41"}, []string{"21"}, 1},
		{"off", false, 0, 0, []string{"10", "11", "30", "31", "40", "41"}, []string{"40", "41"}, []string{"20", "21"}, 2},
		{"unsupported", true, 2, 1, []string{"10", "11", "30", "31", "40", "41"}, []string{"40", "41"}, []string{"20", "21"}, 2},
		{"failed", true, 1, 1, nil, nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			var find, checked, closed, ready []string
			policy := fmt.Sprintf(`{"base_branch":"main","roles":{"planner":true},"issues":{"claim":%t}}`, tc.claim)
			e := sweepEngine(t, policy, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
				switch verb {
				case "current-user":
					return []byte("bot"), nil
				case "list-issues":
					return []byte(issues), nil
				case "list-prs":
					return []byte(`[]`), nil
				case "list-assignees":
					reads++
					if tc.failure != 0 {
						return nil, &review.ExitError{Code: tc.failure}
					}
					return []byte(`{"10":["other"],"11":["bot"],"21":["bot"],"22":["bot"],"30":["other"],"31":["bot"],"40":["other"],"41":["bot"]}`), nil
				case "find-pr":
					find = append(find, args[0])
				case "check-epic-acceptance":
					checked = append(checked, args[0])
				case "close-issue":
					closed = append(closed, args[0])
				case "label-issue":
					if !slices.Equal(args[1:], []string{"--add", "pipeline:ready"}) {
						t.Fatalf("unexpected label: %v", args)
					}
					ready = append(ready, args[0])
				default:
					t.Fatalf("unexpected call: %s %v", verb, args)
				}
				return nil, nil
			}))
			out := runSweep(t, e)
			if reads != tc.wantReads || !slices.Equal(find, tc.wantFind) || !slices.Equal(checked, tc.wantClosed) || !slices.Equal(closed, tc.wantClosed) || !slices.Equal(ready, tc.wantReady) ||
				!strings.Contains(out, fmt.Sprintf("blocked_issues=%d\n", tc.wantBlocked)) || strings.Contains(out, "assignees-unlisted") != (tc.failure == 1) {
				t.Fatalf("reads=%d find=%v checked=%v closed=%v ready=%v\n%s", reads, find, checked, closed, ready, out)
			}
		})
	}
}

func TestRetiredJTailUnblockWithoutPlanner(t *testing.T) {
	const issues = `[
		{"number":1,"author":"bot","body":"Depends on: #99"},
		{"number":2,"author":"helper","body":"Depends on: #99"},
		{"number":3,"author":"bot","body":"Depends on: #99","labels":["pipeline:blocked"]},
		{"number":4,"author":"bot","body":"Depends on: #99","labels":["pipeline:dev"]},
		{"number":5,"author":"bot","body":"Depends on: #99","labels":["pipeline:needs-owner"]},
		{"number":6,"author":"bot","body":"Depends on: #99"},
		{"number":7,"labels":["pipeline:epic-decomposed"]},
		{"number":8,"author":"stranger","body":"Depends on: #99"}]`
	var writes []string
	e := sweepEngine(t, `{"base_branch":"main","issues":{"claim":false},"markers":{"trusted_authors":["helper"]}}`, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		switch verb {
		case "current-user":
			return []byte("bot"), nil
		case "list-issues":
			return []byte(issues), nil
		case "list-prs":
			return []byte(`[{"number":12,"headRefName":"fix/issue-6-login","baseRefName":"main","isCrossRepository":false}]`), nil
		case "find-pr":
			return nil, nil
		}
		writes = append(writes, verb+" "+strings.Join(args, " "))
		return nil, nil
	}))
	out := runSweep(t, e)
	if !slices.Equal(writes, []string{"label-issue 1 --add pipeline:ready", "label-issue 2 --add pipeline:ready"}) || !strings.Contains(out, "unblocked=1\nunblocked=2\n") || !strings.Contains(out, "branches_deleted=0\n") {
		t.Fatalf("writes=%v\n%s", writes, out)
	}
}

func TestRetiredJTailEnvironmentLayeredSnapshot(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	engineFile(t, home, "talos.pipeline.json", `{"agents":{"roles":{"security":{"model":"opus"}}}}`)
	const policy = `{
		"board":{"enabled":true,"project_number":7,"owner":"acme"},
		"issues":{"max_parallel":2,"skip_labels":["pipeline:blocked","hold"]},
		"limits":{"max_fix_attempts":5},
		"merge":{"auto":false,"auto_sync":false,"required_checks":["ci / test","ci / lint"]},
		"verify":{"commands":["make test","make lint"],"targeted":false,"ci_wait_s":600,"timeout_ms":300000},
		"roles":{"docs_mode":"always","adversarial":true,"planner":true,"pm_skip_when_spec_present":false},
		"spend":{"comment":false},"comments":{"templates_dir":"tpl/comments"},
		"execution":{"orchestrator":"llm","isolation":"worktree","worktree_warn_threshold":4},
		"agents":{"runner":"claude","model":"sonnet","effort":"medium","fallback":["codex"],"roles":{
			"qa":{"effort":"high"},"developer":{"runner":"custom","runner_cmd":"my-runner --flag \"a b\" model=x effort=max"},
			"docs":{"model":"haiku"}}}
	}`
	e := openEngine(t, dir, policy, nil, "TALOS_HOME="+home, "CLAUDE_PLUGIN_ROOT=/plugin")
	var out strings.Builder
	if code := e.Environment(t.Context(), &out); code != 0 {
		t.Fatalf("env: %d %s", code, &out)
	}
	text := out.String()
	for _, want := range []string{
		"AGENT_SOURCE=plugin (talos:<role>, $CLAUDE_PLUGIN_ROOT set)",
		"BOARD_ENABLED=true", "PROJECT_NUMBER=7", "BOARD_OWNER=acme", "MAX_PARALLEL=2", "MAX_FIX_ATTEMPTS=5",
		`SKIP_LABELS=pipeline:blocked\nhold`, `MERGE_REQUIRED_CHECKS=ci / test\nci / lint`, "MERGE_AUTO=false", "MERGE_AUTO_SYNC=false",
		`VERIFY_COMMANDS=make test\nmake lint`, "VERIFY_TARGETED=false", "VERIFY_CI_WAIT_S=600", "VERIFY_TIMEOUT_MS=300000",
		"ROLE_DOCS_MODE=always", "ROLE_ADVERSARIAL=true", "ROLE_PLANNER=true", "ROLE_PM_SKIP_WHEN_SPEC_PRESENT=false",
		"SPEND_COMMENT=false", "COMMENTS_TMPL_DIR=tpl/comments", "ISOLATION=worktree", "WORKTREE_WARN_THRESHOLD=4",
		"agent.security.model=opus", "agent.qa.effort=high", "agent.qa.fallback=codex", "agent.docs.model=haiku",
		"agent.developer.runner=custom", `agent.developer.runner_cmd=my-runner --flag "a b" model=x effort=max`,
	} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("missing %q in layered environment", want)
		}
	}
	for _, role := range prompt.Roles() {
		if strings.Count(text, "\nagent."+role+".runner=") != 1 {
			t.Errorf("missing or ambiguous runner for %s", role)
		}
	}
	out.Reset()
	e.Env = append(e.Env, "TALOS_RUN_POLICY=pinned", "TALOS_RUN_DRAFT=maybe")
	if code := e.Environment(t.Context(), &out); code != 1 || out.String() != "stop reason=draft-resolve-failed\n" {
		t.Fatalf("invalid draft decision leaked a partial snapshot: %d %q", code, out.String())
	}
}

func TestRetiredJTailEnvironmentDraftAndRunner(t *testing.T) {
	for _, draft := range []bool{false, true} {
		policy := fmt.Sprintf(`{"vcs":{"provider":"github"},"pr":{"draft":%t,"ready_gate":"qa-local"},"execution":{"orchestrator":"llm"},"agents":{"runner":"bogus"}}`, draft)
		var out, diag strings.Builder
		e := openEngine(t, t.TempDir(), policy, func(s string) { diag.WriteString(s) })
		if code := e.Environment(t.Context(), &out); code != 0 {
			t.Fatalf("env: %d %s", code, &out)
		}
		text := out.String()
		gate, refs := "off", 0
		if draft {
			gate, refs = "qa-local", 1
		}
		if !strings.Contains(text, fmt.Sprintf("PR_DRAFT=%t\nREADY_GATE=%s\n", draft, gate)) || strings.Count(text, "ref=draft-order\n") != refs {
			t.Errorf("draft=%t: wrong effective gate or reference: %s", draft, text)
		}
		if strings.Contains(text, "\nagent.") || !strings.Contains(diag.String(), "unknown agents.runner 'bogus'") {
			t.Errorf("unusable runner: %s\n%s", text, &diag)
		}
		for _, role := range prompt.Roles() {
			if strings.Count(text, "warn reason=resolve-failed role="+role+"\n") != 1 {
				t.Errorf("expected one resolution warning for %s", role)
			}
		}
	}
}

func TestRetiredJTailEnvironmentSanitisesRoleModels(t *testing.T) {
	policy := `{"agents":{"roles":{"pm":{"model":"` + strings.Repeat("x", 8193) + `"},"qa":{"model":"a\u001b\u009b\u2028\u2029\u200e\u200f\u061c\u2060\u00ad\udb40\udc41\u202e\u2066\u2069\u200b\u200d\ufeff[truncated]"}}}}`
	e := openEngine(t, t.TempDir(), policy, nil)
	var out strings.Builder
	if code := e.Environment(t.Context(), &out); code != 0 {
		t.Fatalf("env: %d %s", code, &out)
	}
	text := out.String()
	for _, line := range []string{
		"warn reason=value-truncated key=agent.pm.model",
		"agent.pm.model=" + strings.Repeat("x", 8192) + "[truncated]",
		`agent.qa.model=a\x1b\x9b\u2028\u2029\u200e\u200f\u061c\u2060\u00ad\U000e0041\u202e\u2066\u2069\u200b\u200d\ufeff\x5btruncated]`,
	} {
		if !strings.Contains(text, "\n"+line+"\n") {
			t.Errorf("missing env line %.160q", line)
		}
	}
	if strings.Count(text, "warn reason=value-truncated") != 1 {
		t.Error("literal truncation marker was treated as a cut")
	}
}

func TestRetiredJTailDocsDeltaSkipOrFullDispatch(t *testing.T) {
	dir, _, git := processCheckout(t)
	git("switch", "-c", "topic")
	engineFile(t, dir, "docs/guide.md", "already approved\n")
	git("add", "docs")
	git("commit", "-qm", "docs")
	approved := git("rev-parse", "HEAD")
	engineFile(t, dir, "src/code.go", "only code changed\n")
	git("add", "src")
	git("commit", "-qm", "code")
	head := git("rev-parse", "HEAD")
	e := openEngine(t, dir, `{"board":{"enabled":false},"merge":{"required_checks":["lint"]},"comments":{"enabled":false},"spend":{"comment":false},"markers":{"verify_authors":false}}`, nil, "TMPDIR="+t.TempDir())
	var posted string
	var labels []string
	stamp := strings.Repeat("a", 40)
	nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb {
		case "pr-head":
			return []byte(head), nil
		case "pr-head-ref":
			return []byte("topic"), nil
		case "pr-files":
			return []byte("README.md\ndocs/guide.md\nsrc/code.go\ninternal/config/defaults.tsv\nCHANGELOG.md\ndocs-extra/a.md\nREADME.md.bak\nsub/README.md\n"), nil
		case "pr-checks-required":
			return nil, &review.ExitError{Code: 2, Message: "pr-checks-required: pending or missing: lint"}
		case "read-comments":
			comments := []map[string]string{{"body": "<!-- talos:approval sha=" + stamp + " role=docs -->"}}
			if posted != "" {
				comments = append(comments, map[string]string{"body": posted})
			}
			return json.Marshal(map[string]any{"comments": comments})
		case "view-pr":
			return json.Marshal(map[string]any{"headRefOid": head, "labels": []string{"docs:done"}})
		case "comment-pr":
			posted = string(body)
		case "label-pr":
			labels = append(labels, args[2])
		default:
			t.Fatalf("unexpected %s %v", verb, args)
		}
		return nil, nil
	}))
	line := docsAnswer(t, e, 0)
	path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "docs=dispatch reason=docs-paths paths-file=")
	if !ok || posted != "" || len(labels) != 0 {
		t.Fatalf("unreadable revision must dispatch without stamping: %q %s %v", line, posted, labels)
	}
	paths, err := os.ReadFile(path)
	if err != nil || string(paths) != "README.md\ndocs/guide.md\ninternal/config/defaults.tsv\n" {
		t.Fatalf("full docs paths %q, %v", paths, err)
	}
	stamp = approved
	if got := docsAnswer(t, e, 0); got != "docs=skip reason=no-docs-delta\n" || !strings.Contains(posted, "Nothing changed since the last docs check affects the documentation.") || !strings.Contains(posted, "talos:approval sha="+head+" role=docs") || strings.Contains(posted, approved) || !slices.Equal(labels, []string{"docs:done"}) {
		t.Fatalf("code-only delta: %q posted=%q labels=%v", got, posted, labels)
	}
	if rows := keeperRows(t, e); len(rows) != 1 || rows[0]["event"] != "docs" || !rows[0].AutomaticSkip() {
		t.Fatalf("expected one automatic docs event: %v", rows)
	}
}
