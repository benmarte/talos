package engine

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/draftcheck"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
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
	scope := allDecisions
	if parallelOnly {
		scope = parallelDecision
	}
	return decide(ctx, e, scope, decisionNotes{warn, warn, warn, warn})
}

// collectDecisions are Decisions for a collect. A run, a gate and talos env say
// which settings do not apply; state and next stay silent about them, and name
// only a base whose protection moved the CI wait.
func collectDecisions(ctx context.Context, e *Engine) (Decisions, error) {
	return decide(ctx, e, allDecisions, decisionNotes{queue: func(line string) {
		if strings.HasPrefix(line, "note ") {
			decisionWarning(e.Warn, line)
		}
	}})
}

// Only the queue and parallel answers may read base protection.
type decisionScope int

const (
	allDecisions decisionScope = iota
	parallelDecision
	draftDecisions
)

// Where each decision explains itself. A nil note is silent.
type decisionNotes struct{ draft, gate, queue, parallel func(string) }

// DraftDecision answers one mode of talos draft-check, with only that mode's
// notes. It needs neither a complete engine nor a checkout, and an unreadable
// base protection keeps the PR's own CI, as it does for a run.
func DraftDecision(ctx context.Context, dir string, env []string, c *config.Config, mode string, warn func(string)) (string, error) {
	e := &Engine{Dir: dir, Env: env, Config: c}
	scope := draftDecisions
	var notes decisionNotes
	switch mode {
	case "resolve":
		notes.draft = warn
	case "ready-gate":
		notes.gate = warn
	case "queue-ci":
		scope, notes.queue = allDecisions, warn
	case "ci-parallel":
		scope, notes.parallel = parallelDecision, warn
	default:
		return "", errors.New("unknown draft decision")
	}
	if scope != draftDecisions {
		var err error
		if e.Base, _ = c.Text("base_branch"); e.Base == "" {
			e.Base, err = landing.GitCLI{Dir: dir, Env: lanes.GitEnv(env)}.OriginHead(ctx)
		}
		if e.Base == "" {
			e.Base = "main"
		}
		if err == nil { // never ask about main in place of a base git failed to name
			e.Provider, _ = provider.Open(ctx, dir, env, c)
		}
	}
	d, err := decide(ctx, e, scope, notes)
	if err != nil {
		return "", err
	}
	switch mode {
	case "ready-gate":
		return d.ReadyGate, nil
	case "queue-ci":
		return d.QueueCI, nil
	case "ci-parallel":
		return strconv.FormatBool(d.ParallelCI), nil
	}
	return strconv.FormatBool(d.Draft), nil
}

func decide(ctx context.Context, e *Engine, scope decisionScope, notes decisionNotes) (Decisions, error) {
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
		d.Draft = draftMode(e.Dir, host, decisionKey(c, "pr.draft"), envValue(e.Env, "TALOS_DRAFT_CHECK_NO_YAML") == "1", notes.draft)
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
			decisionWarning(notes.gate, "pipeline: pr.ready_gate ignored: provider "+host+" cannot open draft PRs")
		case blocked == noQA:
			decisionWarning(notes.gate, "pipeline: pr.ready_gate ignored: "+noQA+" to gate on")
		default:
			decisionWarning(notes.gate, "pipeline: pr.ready_gate ignored: "+blocked)
		}
	default:
		decisionWarning(notes.gate, "pipeline: pr.ready_gate: unknown value, reading it as off (use qa-local or off)")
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
	if scope == allDecisions || scope == parallelDecision && asked && reason == "" {
		d.QueueCI = queueMode(ctx, e, host, blocked, notes.queue)
	}
	if err := ctx.Err(); err != nil {
		return Decisions{}, err
	}
	if reason == "" && d.QueueCI == "candidate" {
		reason = "merge.queue_ci is candidate, the merge-queue candidate is the CI gate"
	}
	d.ParallelCI = asked && reason == ""
	if notes.parallel != nil && asked && reason != "" {
		if explicit, _ := c.Has("ci.parallel_with_qa"); explicit {
			notes.parallel("pipeline: ci.parallel_with_qa ignored: " + reason)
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
	if e.Provider != nil && (host == "github" || host == "github-api") {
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

func draftMode(dir, host, key string, lineOnly bool, warn func(string)) bool {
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
		switch draftcheck.Check(dir, lineOnly) {
		case draftcheck.NoReadyTrigger:
			if key != "true" {
				decisionWarning(warn, "pipeline: CI skips draft PRs but has no ready_for_review trigger, so QA would wait for a run that never starts; using the ready PR flow for this run. Add ready_for_review to on.pull_request.types (templates/ci/github-tests.yml) or set pr.draft: false")
				return false
			}
			decisionWarning(warn, "pipeline: pr.draft is true but CI skips draft PRs without a ready_for_review trigger; QA will wait for a run that never starts. Add ready_for_review to on.pull_request.types (templates/ci/github-tests.yml)")
		case draftcheck.NoSkip:
			decisionWarning(warn, "pipeline: CI does not skip draft PRs; CI will still run on every push. See templates/ci/github-tests.yml")
		case draftcheck.Unknown:
			decisionWarning(warn, "pipeline: could not verify that CI skips draft PRs; see templates/ci/github-tests.yml")
		}
	}
	return true
}
