package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/provider"
)

// SubagentStop must never fail or hold up a session. Bound even stdin (the
// caller need not close the pipe), configuration lookup and lock contention.
func runUsageHook(ctx context.Context, in io.Reader, stderr io.Writer) int {
	if in == nil || os.Getenv("TALOS_USAGE_HOOK") == "0" || ctx.Err() != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if path := events.HookTranscript(ctx, in); path != "" && ctx.Err() == nil {
			// Same registry, destination checks and atomic dedup as a manual import.
			runEventLog(ctx, []string{"import-usage", "--transcript", path}, nil, io.Discard, io.Discard)
		}
	}()
	select {
	case <-done:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && stderr != nil {
			fmt.Fprintln(stderr, "talos-usage-hook: gave up after 1.5 s")
		}
	}
	return 0
}

const hooksUsage = `Usage: talos hooks pre_dispatch ROLE ISSUE [PR] [WORKTREE] [FILES...]
       talos hooks post_stage EVENT ROLE ISSUE [--pr N] [--sha S] [--verdict V] [--summary TEXT|- | --summary-file F] [--details-file F] [--attempt stage:count:total] [--attempt-index N] [--duration-s N] [--tokens N] [--tool-uses N] [--ci-runs N] [--model M] [--runner R] [--effort E] [--input-tokens N] [--output-tokens N] [--cache-write-tokens N] [--cache-read-tokens N] [--pool api|plan] [--batch-size N] [--ci pr|candidate]
       talos hooks stage_start ROLE ISSUE [--pr N] [--no-title]
       talos hooks stage_effect ROLE ISSUE PR EFFECT STATE
       talos hooks stage_interrupted ROLE ISSUE --attempt-index N [--pr N] [--runner R] [--duration-s N] [--writes F] [--qa-results F]
       talos hooks run_end LINE [--issue N]
       talos hooks handoffs STATE_FILE [--leased CSV] [--qa-after-ci] [--list | --only CSV]
       talos hooks hand_note KIND [--issue N] [--pr N] [--role R] < body
       talos hooks hand_event EVENT ROLE ISSUE [--pr N] [--sha S] [--verdict V] [--once]
       talos hooks finding_outcome ROLE ISSUE --pr N --prev-file F --now-file F [--reply-file F]
       talos hooks score_event ISSUE --pr N --scorer S --label L --score X [--pass-score P] [--model M] [--runner R] [--stage-profile P] [--rationale R] [--sha S] [--stage R --quality-batch ID [--judge-usage]]`

type hookArgs struct {
	verb string
	pos  []string
	opt  map[string]string
}

func parseHooks(args []string) (hookArgs, error) {
	var a hookArgs
	if len(args) == 0 {
		return a, events.ErrInvalid
	}
	a.verb, args = args[0], args[1:]
	var n int
	var values, switches string
	switch a.verb {
	case "pre_dispatch":
		if len(args) < 2 {
			return a, events.ErrInvalid
		}
		n = len(args)
	case "post_stage":
		n, values = 3, "pr sha verdict summary summary-file details-file attempt attempt-index duration-s tokens tool-uses ci-runs model runner input-tokens output-tokens cache-write-tokens cache-read-tokens pool batch-size ci effort"
	case "stage_start":
		n, values, switches = 2, "pr", "no-title"
	case "stage_effect":
		n = 5
	case "stage_interrupted":
		n, values = 2, "pr attempt-index runner duration-s writes qa-results"
	case "run_end":
		n, values = 1, "issue"
	case "handoffs":
		n, values, switches = 1, "leased only", "qa-after-ci list"
	case "hand_note":
		n, values = 1, "issue pr role"
	case "hand_event":
		n, values, switches = 3, "pr sha verdict", "once"
	case "finding_outcome":
		n, values = 2, "pr prev-file now-file reply-file"
	case "score_event":
		n, values, switches = 1, "pr scorer label score pass-score model runner stage-profile rationale sha stage quality-batch", "judge-usage"
	default:
		return a, events.ErrInvalid
	}
	if len(args) < n || args[0] == "" {
		return a, events.ErrInvalid
	}
	a.pos, args = args[:n], args[n:]
	a.opt = make(map[string]string)
	for len(args) > 0 {
		key, ok := strings.CutPrefix(args[0], "--")
		args = args[1:]
		if !ok || key == "" || strings.ContainsAny(key, " \t\n") {
			return a, events.ErrInvalid
		}
		if strings.Contains(" "+switches+" ", " "+key+" ") {
			a.opt[key] = "1"
			continue
		}
		if !strings.Contains(" "+values+" ", " "+key+" ") {
			return a, events.ErrInvalid
		}
		if len(args) == 0 {
			return a, fmt.Errorf("--%s needs a value", key)
		}
		if key == "summary" {
			delete(a.opt, "summary-file")
		}
		if key == "summary-file" {
			delete(a.opt, "summary")
		}
		a.opt[key], args = args[0], args[1:]
	}
	return a, nil
}

func hookCount(value string) *int64 {
	n, err := strconv.ParseUint(value, 10, 63)
	if err != nil {
		return nil
	}
	return events.Count(int64(n))
}

func hookIndex(s string) int64 {
	if s == "" || s[0] == '0' || len(s) > 15 {
		return 0
	}
	if n := hookCount(s); n != nil {
		return *n
	}
	return 0
}

type hookRun struct {
	hookArgs
	cfg        *config.Config
	env        []string
	repo, path string
	in         io.Reader
	out, diag  io.Writer
}

// eventRepo is the repository events are recorded under: repo or vcs.repo
// (PIPELINE_REPO overrides vcs.repo), else the provider's slug of origin. Readers
// of the log use it too, so they look for the rows writers made. "" when the
// origin names no usable repository: never a directory name.
func eventRepo(ctx context.Context, cfg *config.Config, env []string) string {
	for _, key := range []string{"repo", "vcs.repo"} {
		if value, _ := cfg.Text(key); value != "" {
			return value
		}
	}
	if project, err := projectmap.Resolve(ctx, ".", env, cfg); err == nil {
		return project.Slug()
	}
	return ""
}

func (h *hookRun) setting(keys ...string) string {
	for _, key := range keys {
		if value, _ := h.cfg.Text(key); value != "" {
			return value
		}
	}
	return ""
}

func (h *hookRun) append(ctx context.Context, row events.Event) {
	if h.path == "" || ctx.Err() != nil {
		return
	}
	var err error
	if h.opt["once"] != "" {
		_, err = events.AppendOnce(ctx, h.path, row)
	} else {
		err = events.Append(ctx, h.path, row)
	}
	if err != nil {
		fmt.Fprintln(h.diag, "pipeline-hooks: could not write to events log -- skipping")
	}
}

func runHooks(ctx context.Context, args []string, in io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, hooksUsage)
		return 0
	}
	// In particular a scheduled scorer may neither run project commands nor
	// add stage accounting. Its caller writes the trusted score separately.
	if ctx.Err() != nil || os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return 0
	}
	bad := func(err error) int {
		fmt.Fprintln(stderr, "pipeline-hooks:", err)
		fmt.Fprintln(stderr, hooksUsage)
		return 2
	}
	a, err := parseHooks(args)
	if err != nil {
		return bad(err)
	}
	env := lanes.GitEnv(os.Environ())
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return 0
	}
	h := newHookRun(ctx, a, cfg, env, in, stdout, stderr)
	if err = h.run(ctx); err != nil {
		if a.verb == "stage_interrupted" && errors.Is(err, events.ErrNoIdentity) {
			fmt.Fprintln(stderr, "pipeline-hooks: interrupted attempt has no complete identity -- skipping")
			return 0
		}
		return bad(err)
	}
	return 0
}

func newHookRun(ctx context.Context, a hookArgs, cfg *config.Config, env []string, in io.Reader, stdout, stderr io.Writer) *hookRun {
	h := &hookRun{hookArgs: a, cfg: cfg, env: env, in: in, out: stdout, diag: stderr}
	switch a.verb {
	case "stage_start", "stage_interrupted", "stage_effect":
		// Stage markers don't carry a derived repository.
		h.repo = h.setting("repo", "vcs.repo")
	default:
		h.repo = eventRepo(ctx, cfg, env)
	}
	if a.verb != "pre_dispatch" && h.setting("events.enabled") == "true" {
		var err error
		h.path, err = checkoutLog(ctx, ".", env, h.setting("events.path"))
		if err != nil {
			fmt.Fprintln(stderr, "pipeline-hooks: events log path could not be resolved -- skipping")
		}
	}
	return h
}

var hookStageName = regexp.MustCompile(`^[a-z-]+$`)

func (h *hookRun) run(ctx context.Context) error {
	p, o := h.pos, h.opt
	if h.verb == "pre_dispatch" {
		return h.pre(ctx)
	}
	if h.verb == "post_stage" {
		return h.post(ctx)
	}
	if h.verb == "handoffs" {
		return h.handoffs(ctx)
	}
	var issue, pr *int64
	raw, supplied := o["issue"]
	switch h.verb {
	case "stage_start", "stage_interrupted", "stage_effect", "finding_outcome":
		raw, supplied = p[1], true
	case "hand_event":
		raw, supplied = p[2], true
	case "score_event":
		raw, supplied = p[0], true
	}
	if supplied {
		issue = hookCount(raw)
		if issue == nil {
			return events.ErrInvalid
		}
	}
	prText, supplied := o["pr"]
	if h.verb == "stage_effect" {
		prText, supplied = p[2], true
	}
	if supplied {
		pr = hookCount(prText)
		if pr == nil {
			return events.ErrInvalid
		}
	}
	if h.verb == "stage_effect" || h.verb == "stage_interrupted" || h.verb == "score_event" && o["stage"] != "" {
		if strings.HasPrefix(raw, "0") || strings.HasPrefix(prText, "0") {
			return events.ErrInvalid
		}
	}
	id, now := events.EnvIdentity(), time.Now()
	var row events.Event
	var err error
	switch h.verb {
	case "stage_start":
		row, err = events.StageStart(p[0], *issue, pr, id, now)
	case "stage_effect":
		id.Effect = p[3]
		row, err = events.StageEffect(p[0], *issue, *pr, p[4], id, now)
	case "stage_interrupted":
		if runner, set := o["runner"]; set && runner == "" || !hookStageName.MatchString(p[0]) {
			return events.ErrInvalid
		}
		row, err = events.StageInterrupted(events.Interrupted{Role: p[0], Issue: *issue, PR: pr, AttemptIndex: hookIndex(o["attempt-index"]), Runner: o["runner"], DurationS: h.count("duration-s"), WritesFile: o["writes"], QAResultsFile: o["qa-results"]}, id, now)
	case "run_end":
		row, err = events.RunEnd(p[0], issue, h.repo, id, now)
	case "hand_note":
		if role, set := o["role"]; set && role == "" {
			return events.ErrInvalid
		}
		row, err = events.HandNote(p[0], issue, pr, o["role"], h.repo, "", now)
		if err == nil && h.in != nil {
			body, readErr := events.NoteBody("-", h.in)
			if readErr != nil {
				return nil
			}
			row, err = events.HandNote(p[0], issue, pr, o["role"], h.repo, body, now)
		}
	case "hand_event":
		for _, k := range []string{"sha", "verdict"} {
			if v, ok := o[k]; ok && v == "" {
				return events.ErrInvalid
			}
		}
		row, err = events.HandEvent(events.HandStage{Event: p[0], Issue: *issue, PR: pr, Repo: h.repo, SHA: o["sha"], Verdict: o["verdict"]}, now)
		if err == nil && row.Role() != p[1] {
			return events.ErrInvalid
		}
	case "finding_outcome":
		if pr == nil {
			return events.ErrInvalid
		}
		return h.findings(ctx, *issue, *pr, id.InputSHA, now)
	case "score_event":
		if pr == nil {
			return events.ErrInvalid
		}
		row, err = h.score(*issue, *pr, now)
	}
	if err != nil {
		return err
	}
	h.append(ctx, row)
	if h.verb == "stage_start" && o["no-title"] == "" {
		h.cacheTitle(ctx, int(*issue))
	}
	return nil
}

func (h *hookRun) cacheTitle(ctx context.Context, issue int) {
	host := h.setting("vcs.provider")
	if issue <= 0 || host != "github" && host != "github-api" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	project, err := projectmap.Resolve(ctx, ".", h.env, h.cfg)
	if err != nil {
		return
	}
	project.RefreshTitle(ctx, issue, func(ctx context.Context, n int) (string, error) {
		client, err := provider.Open(ctx, ".", h.env, h.cfg)
		if err != nil {
			return "", err
		}
		data, err := client.Do(ctx, "view-issue", []string{strconv.Itoa(n)}, nil)
		if err != nil {
			return "", err
		}
		var doc struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return "", err
		}
		return doc.Title, nil
	})
}
