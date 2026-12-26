package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/config"
)

// Decisions are effective modes, not just the switches requested by a project.
type Decisions struct {
	Draft      bool
	ReadyGate  string
	QueueCI    string
	ParallelCI bool
}

// Decisions resolves the draft window once for all three consumers. These
// policies apply to the whole run; they do not depend on an issue's labels.
func (e *Engine) Decisions(ctx context.Context, _ int) (Decisions, error) {
	return resolveDecisions(ctx, e, false, e.Warn)
}

func decisionKey(c *config.Config, key string) string {
	v, _ := c.Text(key)
	return strings.ToLower(v)
}

func decisionWarning(warn func(string), line string) {
	if warn != nil {
		warn(line)
	}
}

// The approval gate sometimes needs just the parallel-CI answer. When a local
// prerequisite already rules that out it must not query base protection.
func resolveDecisions(ctx context.Context, e *Engine, parallelOnly bool, warn func(string)) (Decisions, error) {
	if err := ctx.Err(); err != nil {
		return Decisions{}, err
	}
	c := e.Config
	host := decisionKey(c, "vcs.provider")
	d := Decisions{ReadyGate: "off", QueueCI: "pr"}
	pinned := envValue(e.Env, "TALOS_RUN_DRAFT")
	if pinned != "" && envValue(e.Env, "TALOS_RUN_POLICY") != "" {
		if pinned != "true" && pinned != "false" {
			return Decisions{}, errors.New("draft-resolve-failed")
		}
		d.Draft = pinned == "true"
	} else {
		d.Draft = draftMode(e.Dir, host, decisionKey(c, "pr.draft"), warn)
	}
	const noDraft = "pr.draft is off, so there is no draft window"
	const noQA = "roles.qa is off, so there is no QA stage"
	var blocked string
	switch {
	case !d.Draft:
		blocked = noDraft
	case decisionKey(c, "roles.qa") == "false":
		blocked = noQA
	}
	switch decisionKey(c, "pr.ready_gate") {
	case "", "off":
	case "qa-local":
		switch {
		case blocked == "":
			d.ReadyGate = "qa-local"
		case host == "file" || host == "github-api":
			decisionWarning(warn, "pipeline: pr.ready_gate ignored: provider "+host+" cannot open draft PRs")
		case blocked == noQA:
			decisionWarning(warn, "pipeline: pr.ready_gate ignored: "+noQA+" to gate on")
		default:
			decisionWarning(warn, "pipeline: pr.ready_gate ignored: "+blocked)
		}
	default:
		decisionWarning(warn, "pipeline: pr.ready_gate: unknown value, reading it as off (use qa-local or off)")
	}
	parallel := decisionKey(c, "ci.parallel_with_qa")
	asked := parallel == "" || parallel == "true"
	reason := blocked
	if asked && reason == "" {
		checks, _ := c.Text("merge.required_checks")
		switch {
		case strings.TrimSpace(checks) == "":
			reason = "merge.required_checks is empty, so CI cannot be the oracle"
		case d.ReadyGate == "qa-local":
			reason = "pr.ready_gate is qa-local, which runs QA before CI"
		}
	}
	if !parallelOnly || asked && reason == "" {
		d.QueueCI = queueMode(ctx, e, host, blocked, warn)
	}
	if err := ctx.Err(); err != nil {
		return Decisions{}, err
	}
	if reason == "" && d.QueueCI == "candidate" {
		reason = "merge.queue_ci is candidate, the merge-queue candidate is the CI gate"
	}
	d.ParallelCI = asked && reason == ""
	if warn != nil && asked && reason != "" {
		if explicit, _ := c.Has("ci.parallel_with_qa"); explicit {
			warn("pipeline: ci.parallel_with_qa ignored: " + reason)
		}
	}
	return d, nil
}

var queueNoteBase = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

func queueMode(ctx context.Context, e *Engine, host, blocked string, warn func(string)) string {
	const protected = "note reason=queue-ci-protected base="
	c, env := e.Config, e.Env
	switch envValue(env, "TALOS_RUN_QUEUE_CI") {
	case "candidate":
		return "candidate"
	case "pr":
		if note := envValue(env, "TALOS_RUN_QUEUE_CI_NOTE"); queueNoteBase.MatchString(note) {
			decisionWarning(warn, protected+note)
		}
		return "pr"
	}
	switch decisionKey(c, "merge.queue_ci") {
	case "", "pr":
		return "pr"
	case "candidate":
	default:
		decisionWarning(warn, "pipeline: merge.queue_ci: unknown value, reading it as pr (use pr or candidate)")
		return "pr"
	}
	queue := decisionKey(c, "merge.queue")
	if queue == "native" && host != "github" && host != "github-api" && host != "gitlab" {
		queue = "talos"
	}
	if queue != "talos" {
		blocked = "merge.queue is not talos, so there is no Talos merge queue"
	}
	if blocked != "" {
		decisionWarning(warn, "pipeline: merge.queue_ci ignored: "+blocked)
		return "pr"
	}
	// Only GitHub has a base-protection reader. A supported bypass is a
	// nonzero verdict with stdout, not a failed or unavailable protection read.
	if host == "github" || host == "github-api" {
		out, err := e.Provider.Do(ctx, "base-protection", []string{e.Base}, nil)
		if candidateAllowed(out, err) {
			return "candidate"
		}
	}
	decisionWarning(warn, protected+e.Base)
	return "pr"
}

func candidateAllowed(out []byte, err error) bool {
	switch strings.TrimRight(string(out), "\n") {
	case "open":
		return err == nil
	case "checks-bypass":
		var verdict interface{ ExitCode() int }
		return err == nil || errors.As(err, &verdict) && verdict.ExitCode() == 1
	}
	return false
}

func draftMode(dir, host, key string, warn func(string)) bool {
	if key == "false" {
		return false
	}
	switch host {
	case "github-api", "file":
		if host == "github-api" || key == "true" {
			decisionWarning(warn, "pipeline: pr.draft ignored: provider "+host+" cannot open draft PRs")
		}
		return false
	case "github":
		if key == "true" && warn == nil {
			return true
		}
		switch workflowCheck(dir) {
		case noReady:
			if key != "true" {
				decisionWarning(warn, "pipeline: CI skips draft PRs but has no ready_for_review trigger, so QA would wait for a run that never starts; using the ready PR flow for this run. Add ready_for_review to on.pull_request.types (templates/ci/github-tests.yml) or set pr.draft: false")
				return false
			}
			decisionWarning(warn, "pipeline: pr.draft is true but CI skips draft PRs without a ready_for_review trigger; QA will wait for a run that never starts. Add ready_for_review to on.pull_request.types (templates/ci/github-tests.yml)")
		case noSkip:
			decisionWarning(warn, "pipeline: CI does not skip draft PRs; CI will still run on every push. See templates/ci/github-tests.yml")
		case workflowUnknown:
			decisionWarning(warn, "pipeline: could not verify that CI skips draft PRs; see templates/ci/github-tests.yml")
		}
	}
	return true
}

// Worst answer wins across workflows; an unrelated or unreadable workflow
// must not hide a draft skip that would leave QA waiting forever.
type draftCheck int

const (
	workflowNone draftCheck = iota
	workflowUnknown
	workflowOK
	noSkip
	noReady
)

func workflowCheck(dir string) draftCheck {
	const folder = ".github/workflows"
	root, err := os.OpenRoot(dir)
	if err != nil {
		return workflowUnknown
	}
	defer root.Close()
	for _, path := range []string{".github", folder} {
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return workflowNone
		}
		if err != nil || !info.IsDir() {
			return workflowUnknown
		}
	}
	f, err := root.Open(folder)
	if err != nil {
		return workflowUnknown
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	result := workflowNone
	if err != nil {
		result = workflowUnknown
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		result = max(result, checkWorkflow(root, filepath.Join(folder, name)))
		if result == noReady {
			break
		}
	}
	return result
}

func checkWorkflow(root *os.Root, path string) draftCheck {
	const limit = 1 << 20
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return workflowUnknown
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return workflowUnknown
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return workflowUnknown
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) {
		return workflowUnknown
	}
	return workflowSignals(string(data))
}

var (
	prTrigger = regexp.MustCompile(`(^|[\s\[,{])['"]?pull_request['"]?($|[\s\],}:])`)
	readyType = regexp.MustCompile(`\bready_for_review\b`)
)

// Read the signals used by pipeline-draft-check's no-YAML path. Track the
// mapping depth so neither a step's if: nor shell text is a job condition.
func workflowSignals(text string) draftCheck {
	var trigger, ready, skip, uncertain, reusable, otherEvent bool
	var section string
	job, field, pr, types, condition := -1, -1, -1, -1, -1
	for raw := range strings.Lines(text) {
		raw, _, _ = strings.Cut(raw, "#")
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		if condition >= 0 && indent > condition {
			uncertain = true
		}
		condition = -1
		key, value, _ := strings.Cut(line, ":")
		key, value = strings.Trim(strings.TrimSpace(key), `"'`), strings.TrimSpace(value)
		if indent == 0 && !strings.HasPrefix(line, "- ") {
			section = key
		}
		switch section {
		case "on", "true":
			if strings.Contains(line, "pull_request_target") || strings.Contains(line, "workflow_call") {
				otherEvent = true
			}
			if strings.HasPrefix(value, "{") && !strings.HasSuffix(value, "}") {
				return workflowUnknown
			}
			if pr >= 0 && indent <= pr {
				pr, types = -1, -1
			}
			if prTrigger.MatchString(line) {
				trigger, pr = true, indent
				ready = ready || strings.Contains(value, "types:") && readyType.MatchString(value)
			} else if pr >= 0 && key == "types" {
				types = indent
				ready = ready || readyType.MatchString(value)
			} else if types >= 0 && indent >= types && strings.HasPrefix(line, "-") {
				ready = ready || readyType.MatchString(line)
			}
			continue
		case "jobs":
			if indent == 0 {
				continue
			}
			if job < 0 || indent <= job {
				job, field = indent, -1
				continue
			}
			if field < 0 {
				field = indent
			}
			if indent != field {
				continue
			}
			if key == "uses" {
				reusable = true
			}
		}
		if key == "if" && (indent == 0 || section == "jobs") {
			condition = indent
			if value == "" || value[0] == '>' || value[0] == '|' {
				uncertain = true
			} else {
				skip = skip || skipsDraft(value)
			}
		}
	}
	switch {
	case !trigger && !otherEvent:
		return workflowNone
	case !trigger || uncertain || !skip && reusable:
		return workflowUnknown
	case !skip:
		return noSkip
	case !ready:
		return noReady
	default:
		return workflowOK
	}
}

func skipsDraft(value string) bool {
	const draft = "github.event.pull_request.draft"
	if !strings.Contains(value, draft) {
		return false
	}
	expr := strings.Join(strings.Fields(strings.Trim(value, `"'`)), "")
	if strings.HasPrefix(expr, "${{") && strings.HasSuffix(expr, "}}") {
		expr = expr[3 : len(expr)-2]
	}
	return draftCondition(expr, 0)
}

// A skip must be a necessary condition: one conjunct suffices, but never
// accept a disjunction. Bound nesting on untrusted workflow text.
func draftCondition(expr string, level int) bool {
	if level > 64 {
		return false
	}
	const draft = "github.event.pull_request.draft"
	depth, start := 0, 0
	found := false
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		case '|':
			if depth == 0 && strings.HasPrefix(expr[i:], "||") {
				return false
			}
		case '&':
			if depth == 0 && strings.HasPrefix(expr[i:], "&&") {
				found = found || draftCondition(expr[start:i], level+1)
				i++
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return false
	}
	if start != 0 {
		return found || draftCondition(expr[start:], level+1)
	}
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return draftCondition(expr[1:len(expr)-1], level+1)
	}
	return expr == draft+"!=true" || expr == draft+"==false" || expr == "!"+draft || expr == "!("+draft+")"
}
