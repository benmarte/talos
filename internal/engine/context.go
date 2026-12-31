package engine

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func contextStop(out io.Writer, reason string) int {
	fmt.Fprintln(out, "stop reason="+reason)
	if reason == "interrupted" {
		return 130
	}
	return 1
}

func flowStop(out io.Writer, err error) int {
	var flow *router.FlowError
	if errors.As(err, &flow) {
		return contextStop(out, "config-invalid detail="+flow.Reason+":"+flow.Stage)
	}
	return contextStop(out, "config-invalid detail=unknown-stage:-")
}

// The order is part of the Step 0 protocol. Defaults belong to config.
var environmentKeys = [][2]string{
	{"VCS_PROVIDER", "vcs.provider"},
	{"BOARD_ENABLED", "board.enabled"},
	{"PROJECT_NUMBER", "board.project_number"},
	{"BOARD_OWNER", "board.owner"},
	{"MAX_PARALLEL", "issues.max_parallel"},
	{"MAX_FIX_ATTEMPTS", "limits.max_fix_attempts"},
	{"LABEL_FILTER", "issues.label_filter"},
	{"SKIP_LABELS", "issues.skip_labels"},
	{"MERGE_AUTO", "merge.auto"},
	{"MERGE_AUTO_SYNC", "merge.auto_sync"},
	{"MERGE_REQUIRED_CHECKS", "merge.required_checks"},
	{"VERIFY_COMMANDS", "verify"},
	{"VERIFY_QA_MODE", "verify.qa_mode"},
	{"VERIFY_TARGETED", "verify.targeted"},
	{"VERIFY_CI_WAIT_S", "verify.ci_wait_s"},
	{"VERIFY_TIMEOUT_MS", "verify.timeout_ms"},
	{"ROLE_VALIDATOR", "roles.validator"},
	{"ROLE_PM", "roles.pm"},
	{"ROLE_QA", "roles.qa"},
	{"ROLE_REVIEWER", "roles.reviewer"},
	{"ROLE_SECURITY", "roles.security"},
	{"ROLE_DOCS", "roles.docs"},
	{"ROLE_PLANNER", "roles.planner"},
	{"ROLE_DESIGNER", "roles.designer"},
	{"ROLE_ADVERSARIAL", "roles.adversarial"},
	{"ROLE_PM_SKIP_WHEN_SPEC_PRESENT", "roles.pm_skip_when_spec_present"},
	{"ROLE_DOCS_MODE", "roles.docs_mode"},
	{"COMMENTS_ENABLED", "comments.enabled"},
	{"COMMENTS_HEADER_TPL", "comments.header"},
	{"COMMENTS_TMPL_DIR", "comments.templates_dir"},
	{"SPEND_COMMENT", "spend.comment"},
	{"AGENTS_RUNNER", "agents.runner"},
	{"AGENTS_SUBAGENTS", "agents.subagents"},
	{"FILE_SOURCE_PATH", "vcs.file.source.path"},
	{"ISOLATION", "execution.isolation"},
	{"WORKTREE_WARN_THRESHOLD", "execution.worktree_warn_threshold"},
}

func isolationError(c *config.Config) string {
	raw, _ := c.Text("issues.max_parallel")
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Sprintf("ERROR: issues.max_parallel must be an integer — got: %q. Fix the config and retry.", raw)
	}
	mode, _ := c.Text("execution.isolation")
	switch mode {
	case "worktree":
	case "branch":
		if n > 1 {
			return "ERROR: isolation: branch requires issues.max_parallel: 1 — two agents cannot safely share one checkout. Set max_parallel: 1 or switch to isolation: worktree."
		}
	case "checkout":
		return "ERROR: isolation: checkout is not yet implemented. Use isolation: worktree (default) or isolation: branch."
	default:
		return fmt.Sprintf("ERROR: Unknown isolation mode %q. Valid values: worktree, branch, checkout (checkout not yet implemented).", mode)
	}
	return ""
}

// Render applies the scalar cap and escapes controls before any list handling.
// Match pairs of literal backslashes too: an item containing the text \x0a
// must never become a separator.
var envListLine = regexp.MustCompile(`(?m)^(SKIP_LABELS|MERGE_REQUIRED_CHECKS|VERIFY_COMMANDS)=.*$`)
var envListEscape = regexp.MustCompile(`\\(\\|x0a)`)

func renderEnvironment(lines []bookkeeping.Line) string {
	return envListLine.ReplaceAllStringFunc(bookkeeping.Render(lines), func(line string) string {
		return envListEscape.ReplaceAllStringFunc(line, func(token string) string {
			if token == `\x0a` {
				return `\n`
			}
			return token
		})
	})
}

// Environment writes one complete snapshot or a single stop, never a partially
// resolved configuration. The native executable's directory replaces scripts/.
func (e *Engine) Environment(ctx context.Context, out io.Writer) int {
	c := e.Config
	if diagnostic := isolationError(c); diagnostic != "" {
		decisionWarning(e.Warn, diagnostic)
		return contextStop(out, "isolation-invalid")
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return flowStop(out, err)
	}
	exe, err := os.Executable()
	if err != nil {
		return contextStop(out, "state-unavailable")
	}
	lines := make([]bookkeeping.Line, 0, 80)
	emit := func(key, value string) { lines = append(lines, bookkeeping.Line{Key: key, Value: value}) }
	emit("SCRIPTS_DIR", filepath.Dir(exe))
	source := "global/bare (~/.claude/agents/ or none)"
	if info, err := os.Stat(filepath.Join(e.Dir, ".claude/agents/developer.md")); err == nil && info.Mode().IsRegular() {
		source = "repo override (.claude/agents/)"
	} else if envValue(e.Env, "CLAUDE_PLUGIN_ROOT") != "" {
		source = "plugin (talos:<role>, $CLAUDE_PLUGIN_ROOT set)"
	}
	emit("AGENT_SOURCE", source)
	emit("BASE_BRANCH", e.Base)
	var conditions []string
	for _, line := range policy.FlowLines(nil) {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "stages":
			emit("STAGES", value)
		case "when":
			conditions = append(conditions, value)
		}
	}
	emit("STAGE_WHEN", cmp.Or(strings.Join(conditions, ","), "-"))
	text := func(key string) string {
		value, _ := c.Text(key)
		return strings.TrimRight(value, "\n")
	}
	for _, kv := range environmentKeys {
		emit(kv[0], text(kv[1]))
	}
	for _, enum := range [][4]string{{"QA_BROWSER", "qa.browser", "off", "playwright"}, {"QA_UNVERIFIABLE", "qa.unverifiable", "note", "fail"}} {
		value := text(enum[1])
		if value != enum[2] && value != enum[3] {
			emit("warn", "reason=invalid-value key="+enum[1])
			value = enum[2]
		}
		emit(enum[0], value)
	}
	if text("merge.required_checks") != "" && text("verify.ci_scope") == "full" && text("verify.ci_covers") == "false" {
		emit("warn", "reason=required-checks-skip-verify")
	}
	profile := c.Profile()
	if profile.Aware {
		emit("HARNESS", profile.Harness)
		emit("HARNESS_ORIGIN", profile.HarnessOrigin)
		emit("PROFILE", profile.Active)
		emit("PROFILE_ORIGIN", profile.Origin)
		emit("AGENTS_MODE", profile.Mode)
		for _, name := range profile.Names {
			mode, id, present, reason := c.ProfileStatus(name)
			cli, usable := "missing", "yes"
			if present {
				cli = "present"
			}
			if reason != "" {
				usable = "no reason=" + reason
			}
			emit("PROFILE_INFO", name+" mode="+mode+" runner="+id+" cli="+cli+" usable="+usable)
		}
		for _, skipped := range profile.Skipped {
			emit("PROFILE_SKIPPED", skipped.Name+" reason="+skipped.Reason)
		}
	}
	d, err := e.Decisions(ctx, 0)
	if ctx.Err() != nil {
		return contextStop(out, "interrupted")
	}
	if err != nil {
		return contextStop(out, "draft-resolve-failed")
	}
	emit("PR_DRAFT", strconv.FormatBool(d.Draft))
	emit("READY_GATE", d.ReadyGate)
	emit("CI_PARALLEL", strconv.FormatBool(d.ParallelCI))
	emit("QUEUE_CI", d.QueueCI)
	orchestrator := decisionKey(c, "execution.orchestrator")
	if orchestrator != "llm" {
		if orchestrator != "" && orchestrator != "code" {
			decisionWarning(e.Warn, "pipeline: execution.orchestrator: unknown value, reading it as code (use code or llm)")
		}
		orchestrator = "code"
		if decisionKey(c, "vcs.provider") == "file" {
			orchestrator = "llm"
			decisionWarning(e.Warn, "pipeline: execution.orchestrator is llm for this run: the code driver cannot run vcs.provider file")
		}
	}
	emit("ORCHESTRATOR", orchestrator)
	harness := e.environmentRoles(ctx, emit)
	if ctx.Err() != nil {
		return contextStop(out, "interrupted")
	}
	if orchestrator == "llm" {
		emit("ref", "llm-loop")
		if d.Draft {
			emit("ref", "draft-order")
		}
		for _, ref := range [][3]string{{"roles.planner", "true", "planner"}, {"roles.adversarial", "true", "adversarial"}, {"merge.auto", "false", "human-merge"}, {"verify.qa_mode", "ci", "ci-gate"}, {"vcs.provider", "file", "file-mode"}} {
			if decisionKey(c, ref[0]) == ref[1] {
				emit("ref", ref[2])
			}
		}
		if text("hooks.pre_dispatch") != "" {
			emit("ref", "hooks")
		}
		if harness || profile.Aware && (profile.Mode == "adapter" || profile.Mode == "inline") || text("agents.fallback") != "" || decisionKey(c, "agents.subagents") == "false" || decisionKey(c, "agents.runner") != "claude" {
			emit("ref", "harness")
		}
	}
	if _, err := io.WriteString(out, renderEnvironment(lines)); err != nil {
		return 1
	}
	return 0
}

func (e *Engine) environmentRoles(ctx context.Context, emit func(string, string)) bool {
	cfg, resolveErr := runner.ResolveConfig(e.Config)
	harness := false
	var answers map[[2]string]string
	var token string
	var pinned map[string]string
	sealed := envValue(e.Env, "TALOS_RUN_POLICY") != ""
	if sealed {
		pinned, _ = e.runModels()
	}
	for _, role := range prompt.Roles() {
		conn, err := cfg.Primary(role, false)
		if resolveErr != nil || err != nil {
			emit("warn", "reason=resolve-failed role="+role)
			var failure *runner.Error
			if errors.As(err, &failure) && failure.Reason == "unknown-runner" {
				own := cfg.Agents.Roles[role]
				view := cfg.Agents
				if own.Profile != "" {
					view = cfg.Profiles[own.Profile]
				}
				id := strconv.QuoteToASCII(string(cmp.Or(own.Runner, view.Roles[role].Runner, view.Runner)))
				decisionWarning(e.Warn, fmt.Sprintf("pipeline-agent: unknown agents.runner '%s' (role=%s). Valid: claude | pi | codex | gemini | antigravity | custom", id[1:len(id)-1], role))
			}
			continue
		}
		borrowed := cfg.Agents.Roles[role].Profile
		view := cfg.Agents
		if borrowed != "" {
			view = cfg.Profiles[borrowed]
		}
		if view.ModelFrom != "" && wantsModel(conn) {
			key := [2]string{view.ModelFrom, view.ModelMatch}
			id, ok := answers[key]
			if sealed {
				id = pinned[cmp.Or(borrowed, "-")]
			} else if !ok {
				if answers == nil {
					answers = make(map[[2]string]string)
					token = userSecret(e.Config.Sources().SecretsPath, "MODEL_FROM_TOKEN")
				}
				id, err = runner.GatewayModel(ctx, key[0], key[1], token)
				if err != nil || !modelName.MatchString(id) || strings.HasPrefix(id, "env:") {
					id = ""
				}
				answers[key] = id
			}
			conn.Model = "auto"
			if id != "" {
				conn.Model = "auto(" + id + ")"
			}
		}
		chain, _ := cfg.Fallbacks(role, conn)
		fallback := make([]string, len(chain))
		for i, entry := range chain {
			fallback[i] = entry.Entry
		}
		harness = harness || conn.Runner != runner.Claude || len(chain) != 0
		field := func(name, value string) {
			if value != "" {
				emit("agent."+role+"."+name, value)
			}
		}
		field("runner", string(conn.Runner))
		field("runner_cmd", conn.Command)
		field("model", conn.Model)
		field("effort", conn.Effort)
		field("fallback", strings.Join(fallback, ","))
		field("profile", borrowed)
		if conn.Runner == runner.Claude && conn.Effort != "" {
			field("effort_notice", effortNotice(e.Dir, role, conn.Effort))
		}
	}
	return harness
}

func effortNotice(dir, role, wanted string) string {
	var file fs.File
	if name, err := runner.FindRoleProfile(dir, "", role); err == nil {
		root, err := os.OpenRoot(dir)
		if err == nil {
			defer root.Close()
			rel, _ := filepath.Rel(dir, name)
			if f, err := root.Open(rel); err == nil {
				file = f
			}
		}
	} else {
		file, err = talos.Assets().Open("agents/" + role + ".md")
		if err != nil && role == "threat" {
			file, _ = talos.Assets().Open("agents/security.md")
		}
	}
	if file != nil {
		defer file.Close()
	}
	return EffortNotice(role, wanted, file)
}

// EffortNotice compares the native Claude setting with the frontmatter of
// the selected role definition. A nil reader means no profile was found.
func EffortNotice(role, wanted string, file io.Reader) string {
	why := "role file not found"
	if file != nil {
		value := frontmatterEffort(file)
		if value == wanted {
			return ""
		}
		why = "its frontmatter has no effort:"
		if value != "" {
			why = "its frontmatter has effort=" + value
		}
	}
	return fmt.Sprintf("talos: notice: role '%s' has effort=%s in config but %s -- native path uses the committed frontmatter; config effort is advisory here", role, wanted, why)
}

func frontmatterEffort(r io.Reader) string {
	s := bufio.NewScanner(io.LimitReader(r, 64<<10))
	if !s.Scan() || strings.TrimRight(s.Text(), " \t") != "---" {
		return ""
	}
	for s.Scan() {
		line := strings.TrimRight(s.Text(), " \t")
		if line == "---" {
			break
		}
		v, found := strings.CutPrefix(line, "effort:")
		if !found {
			continue
		}
		v = strings.TrimLeft(v, " \t")
		if i := strings.IndexByte(v, '#'); i >= 0 && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
			v = strings.TrimRight(v[:i], " \t")
		}
		if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[0] == v[len(v)-1] {
			v = v[1 : len(v)-1]
		}
		switch v {
		case "", "low", "medium", "high", "max":
			return v
		default:
			return "<invalid>"
		}
	}
	return ""
}

// DocsGate resolves a manual docs stage. A dispatch transfers ownership of
// its evidence file to the caller. Only an automatic stamp takes a lease.
func (e *Engine) DocsGate(ctx context.Context, pr, issue int, out io.Writer) int {
	if envValue(e.Env, "TALOS_RESULT_READONLY") == "1" {
		return contextStop(out, "result-readonly")
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return flowStop(out, err)
	}
	active := policy.Enabled[router.StageDocs] && slices.Contains(policy.Stages, router.StageDocs)
	if len(policy.When[router.StageDocs]) != 0 {
		doc, err := e.Gate.Do(ctx, "view-pr", []string{strconv.Itoa(pr)}, nil)
		var view struct{ Labels []sweepLabel }
		if err != nil || json.Unmarshal(doc, &view) != nil || view.Labels == nil {
			return contextStop(out, "state-unavailable")
		}
		labels := make([]string, len(view.Labels))
		for i, label := range view.Labels {
			if label == "" || strings.ContainsAny(string(label), "\r\n") {
				return contextStop(out, "state-unavailable")
			}
			labels[i] = string(label)
		}
		roles, err := e.routeReads().ActiveRoles(ctx, policy, pr, labels)
		if err != nil {
			return contextStop(out, "state-unavailable")
		}
		active = slices.Contains(roles, router.StageDocs)
	}
	if !active {
		return docsLine(out, "skip reason=role-off")
	}
	if decisionKey(e.Config, "roles.docs_mode") == "always" {
		return docsLine(out, "dispatch reason=always")
	}
	// Pin before reading the file list. A read failure can still yield a full
	// dispatch but cannot justify a stamp, even if a subsequent head is valid.
	raw, err := e.Gate.Do(ctx, "pr-head", []string{strconv.Itoa(pr)}, nil)
	head := strings.TrimRight(string(raw), "\n")
	if err != nil || !landing.ValidHead(head) {
		head = ""
	}
	req := prompt.Request{Role: router.StageDocs, PR: pr, Issue: issue}
	d := e.docsDecision(ctx, &req, head)
	if ctx.Err() != nil {
		return contextStop(out, "interrupted")
	}
	if d.stop != "" {
		return contextStop(out, d.stop)
	}
	if d.summary != "" {
		return e.skipDocs(ctx, pr, issue, head, d, out)
	}
	line := "dispatch reason=" + d.reason
	switch d.reason {
	case "docs-paths":
		return e.docsFile(out, line+" paths-file=", "paths", req.DocsPaths)
	case "docs-delta":
		return e.docsFile(out, line+" shape=restamp restamp-file=", "restamp", req.RestampInputs)
	default:
		return docsLine(out, line)
	}
}

func docsLine(out io.Writer, value string) int {
	if _, err := io.WriteString(out, bookkeeping.Render([]bookkeeping.Line{{Key: "docs", Value: value}})); err != nil {
		return 1
	}
	return 0
}

func (e *Engine) docsFile(out io.Writer, prefix, kind string, data []byte) int {
	f, err := os.CreateTemp(envValue(e.Env, "TMPDIR"), "talos-docs-"+kind+".*")
	if err != nil {
		return contextStop(out, "scratch-unavailable")
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(f.Name())
		return contextStop(out, "scratch-unavailable")
	}
	code := docsLine(out, prefix+f.Name())
	if code != 0 {
		os.Remove(f.Name())
	}
	return code
}

func (e *Engine) skipDocs(ctx context.Context, pr, issue int, head string, d docsDecision, out io.Writer) int {
	store, err := e.LeaseStore()
	if err != nil || e.Lanes == nil {
		return contextStop(out, "state-unavailable")
	}
	keeper, err := e.Bookkeeper(ctx, store)
	if err != nil {
		return contextStop(out, "state-unavailable")
	}
	grant, err := store.Keep(ctx, int64(issue))
	if err != nil {
		if wait := leases.WaitLine(err); wait != "" {
			fmt.Fprintln(out, "stop "+wait)
			return 1
		}
		return contextStop(out, "lease-unavailable")
	}
	lease := routeLease{store, grant.Lease}
	release := grant.Acquired
	defer func() {
		if release {
			e.releaseRoute(lease)
		}
	}()
	if err := lease.check(ctx); err != nil {
		return contextStop(out, "lease-lost")
	}
	body := []byte(d.summary)
	stamp, err := e.Gate.PostDocsSkip(ctx, pr, issue, head, body, func(ctx context.Context, branch, sha string) error {
		if err := e.Lanes.DocsPushed(ctx, branch, sha, true); err != nil {
			return err
		}
		return lease.check(ctx)
	})
	if err != nil {
		if checks, ok := strings.CutPrefix(err.Error(), "post-approval: docs refused: required CI failed: "); ok && checks != "" && !stamp.Posted {
			return docsLine(out, "redispatch reason=ci-failed checks="+checks)
		}
		line, _, _ := strings.Cut(err.Error(), "\n")
		line = strings.Map(func(r rune) rune {
			if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Cs, unicode.Zl, unicode.Zp) {
				return -1
			}
			return r
		}, line)
		decisionWarning(e.Warn, "docs-gate: stamp refused: "+line)
		return contextStop(out, "stamp-failed")
	}
	if !stamp.Stamped || stamp.Head != head {
		return contextStop(out, "stamp-failed")
	}
	if err := lease.check(ctx); err != nil {
		return contextStop(out, "lease-lost")
	}
	r := keeper.Done(ctx, bookkeeping.Done{Role: router.StageDocs, Issue: issue, PR: pr, Summary: body, DocsSkip: true})
	if len(r.Held) != 0 || len(keeper.Held()) != 0 {
		release = false
		return contextStop(out, "write-unverified")
	}
	if r.OK {
		release = false // done has already handled the lease
	} else if _, err := fmt.Fprintf(out, "warn reason=done-failed issue=%d\n", issue); err != nil {
		return 1
	}
	return docsLine(out, "skip reason="+d.reason)
}
