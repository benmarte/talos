package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/runner"
)

type keeperLog struct {
	e       *Engine
	replied map[int]time.Time
}

func (e *Engine) appendEvent(ctx context.Context, row events.Event) error {
	if decisionKey(e.Config, "events.enabled") == "false" {
		return nil
	}
	path, err := e.eventLogPath()
	if err != nil {
		return err
	}
	return events.Append(ctx, path, row)
}

func (e *Engine) postStage(ctx context.Context, stage events.Stage, id events.Identity, hook bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stage.Repo = (&stageLog{e: e}).repo()
	if stage.Runner == "" && !stage.Automatic {
		// The log names what the checkout is configured to run with where the
		// caller doesn't know better, as it does for the orchestrator's events.
		stage.Runner, _ = e.Config.Text("agents.runner")
		if stage.Model == "" {
			if stage.Model, _ = e.Config.Text("agents.roles." + stage.Role + ".model"); stage.Model == "" {
				stage.Model, _ = e.Config.Text("agents.model")
			}
		}
	}
	id.RunID = envValue(e.Env, "PIPELINE_RUN_ID")
	row := events.PostStage(stage, id, time.Now())
	err := e.appendEvent(ctx, row)
	if cmd, _ := e.Config.Text("hooks.post_stage"); hook && cmd != "" {
		payload, encodeErr := row.Row()
		if encodeErr != nil {
			return errors.Join(err, encodeErr)
		}
		env := append(slices.Clip(e.Env), "TALOS_ROLE="+stage.Role, "TALOS_ISSUE_NUMBER="+strconv.FormatInt(*stage.Issue, 10), "TALOS_WORKTREE_PATH="+e.Dir)
		_, hookErr := e.deliveryCommand(ctx, cmd, env, e.deliveryTimeout("hooks.timeout_s", 30), append(payload, '\n'))
		err = errors.Join(err, hookErr)
	}
	return err
}

func manualCount(n *int) *int64 {
	if n == nil {
		return nil
	}
	return events.Count(int64(*n))
}

func (l *keeperLog) event(ctx context.Context, v bookkeeping.Event) error {
	e := l.e
	stage := events.Stage{Event: v.Name, Role: v.Role, Issue: events.Count(int64(v.Issue)), SHA: v.SHA,
		Verdict: v.Verdict, Summary: strings.TrimRight(string(v.Summary), "\n"), Model: v.Model, CIPending: v.CIPending}
	if v.PR > 0 {
		stage.PR = events.Count(int64(v.PR))
	}
	if v.Name == "developer" && v.PR != 0 {
		if l.replied == nil {
			l.replied = make(map[int]time.Time)
		}
		l.replied[v.PR] = time.Now()
	}
	var id events.Identity
	if s := evidence(ctx); s != nil && v.Name == s.role && v.Role == s.role && v.Issue == s.issue && (v.PR == s.pr || s.pr == 0) {
		// Execute already emitted every launch's usage. Leaving all three
		// counters null is what lets DoneFold attach this verdict to it.
		id, stage.Runner = s.identity, s.runner
		if s.model != "" {
			stage.Model = s.model
		}
		if stage.SHA == "" {
			stage.SHA = id.InputSHA
		}
	} else if v.DocsSkip {
		// The docs gate decided alone: no stage ran, so name no runner.
		stage.Automatic = true
	} else if v.Role != "orchestrator" {
		stage.Tokens, stage.ToolUses, stage.DurationS = manualCount(v.Tokens), manualCount(v.ToolUses), manualCount(v.DurationS)
		id = events.Identity{DispatchID: envValue(e.Env, "TALOS_DISPATCH_ID"), InputSHA: envValue(e.Env, "TALOS_DISPATCH_SHA"),
			ResultContext: envValue(e.Env, "TALOS_RESULT_CONTEXT"), Effect: envValue(e.Env, "TALOS_RESULT_EFFECT"), ResultDigest: envValue(e.Env, "TALOS_RESULT_DIGEST")}
		if stage.Model == "" {
			stage.Model, _ = e.Config.Text("agents.roles." + v.Role + ".model")
			if stage.Model == "" {
				stage.Model, _ = e.Config.Text("agents.model")
			}
		}
		stage.Runner, _ = e.Config.Text("agents.runner")
	}
	return e.postStage(ctx, stage, id, true)
}

func (l *keeperLog) effect(ctx context.Context, v bookkeeping.Effect) error {
	s := evidence(ctx)
	if s == nil || s.role != v.Role || s.issue != v.Issue || s.pr != v.PR {
		return errJudgment
	}
	id := s.identity
	id.RunID, id.Effect, id.ResultDigest = envValue(l.e.Env, "PIPELINE_RUN_ID"), v.Effect, v.Digest
	row, err := events.StageEffect(v.Role, int64(v.Issue), int64(v.PR), v.State, id, time.Now())
	if err != nil {
		return err
	}
	s.identity = id
	return l.e.appendEvent(ctx, row)
}

// Finding attribution is advisory. Only the digests, sites and categories in
// review.Outcomes go to disk, never a developer reply or a review body.
func (l *keeperLog) findings(ctx context.Context, v bookkeeping.FindingsReport) {
	if ctx.Err() != nil || decisionKey(l.e.Config, "events.enabled") == "false" {
		return
	}
	repo := (&stageLog{e: l.e}).repo()
	if repo == "" {
		if out, err := l.e.Gate.Do(ctx, "resolve-repo", nil, nil); err == nil {
			repo = strings.TrimSpace(string(out))
		}
	}
	path, err := l.e.eventLogPath()
	if err != nil || repo == "" {
		return
	}
	history := review.History{Complete: true}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0002 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			f.Close()
			return
		}
		history = review.ReadHistory(f, repo, v.Issue, v.PR)
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	rows := review.Outcomes(review.OutcomeInput{Role: v.Role, Issue: v.Issue, PR: v.PR, Head: v.Head, Repo: repo,
		Lines: strings.Split(string(v.Answer), "\n"), Replies: strings.Split(string(v.Reply), "\n"), Replied: l.replied[v.PR], History: history})
	for _, outcome := range rows[:min(20, len(rows))] {
		row, ok := events.ParseRow([]byte(outcome.Line()))
		if !ok || events.Append(ctx, path, row) != nil {
			decisionWarning(l.e.Warn, "warn reason=event-unwritten event=finding_outcome")
			return
		}
	}
}

// spendHeader is the line above a spend report: only a comments.header that
// somebody set. The default belongs to stage comments.
func spendHeader(c *config.Config) string {
	header, _ := c.ResolvedText("comments.header")
	return strings.TrimRight(header, "\n")
}

func (e *Engine) spend(ctx context.Context, issue, pr int, markdown bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := e.eventLogPath()
	if err != nil {
		return "", err
	}
	rows, skipped, err := events.Read(path)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	n, p := strconv.Itoa(issue), ""
	if pr > 0 {
		p = strconv.Itoa(pr)
	}
	var log analytics.Log
	log.Skipped = skipped
	scope := events.Filter{Issue: n}
	for _, row := range rows {
		if scope.Match(row) {
			log.Events = append(log.Events, row)
		}
	}
	var budget string
	if limit := decisionKey(e.Config, "limits.tokens_per_issue"); limit != "" && limit != "0" {
		b, err := e.roundBudget(ctx, issue)
		if err != nil {
			return "", err
		}
		if b.State == "ok" || b.State == "warn" || b.State == "exceeded" {
			answer := map[string]any{"status": b.State}
			for _, part := range strings.Fields(b.Line) {
				if key, value, ok := strings.Cut(part, "="); ok && (key == "effective" || key == "pct") {
					answer[key] = json.Number(value)
				}
			}
			data, err := json.Marshal(answer)
			if err != nil {
				return "", err
			}
			budget = string(data)
		}
	}
	if !markdown {
		return analytics.CostLine(log, n, p, budget), nil
	}
	return analytics.CostMarkdown(log, analytics.MarkdownOptions{Issue: n, PR: p, Header: spendHeader(e.Config),
		Budget: budget, WarnAt: decisionKey(e.Config, "limits.warn_at")}), nil
}

// Deliver is called only after landing durably consumes the step. Never retry
// an ambiguous send or manufacture a notice for an unrecognized obligation.
func (e *Engine) Deliver(ctx context.Context, d landing.Due) error {
	if d.Handled {
		return nil
	}
	if err := e.checkRoute(ctx); err != nil {
		return err
	}
	switch d.Kind {
	case landing.DueNotice, landing.DueMergedNotice, landing.DueClosedNotice, landing.DueSiblingNotice, landing.DueBlockedNotice:
		return e.notice(ctx, bookkeeping.Notice{Name: d.Event, Ref: d.Subject, Text: d.Message, Issue: d.Issue})
	case landing.DueMergedEvent, landing.DueClosedEvent:
		stage := events.Stage{Event: d.Event, Role: d.Role, Summary: d.Message,
			Issue: events.Count(int64(d.Issue)), PR: events.Count(int64(d.PR))}
		if d.Kind == landing.DueMergedEvent {
			if runs, err := strconv.ParseUint(d.CIRuns, 10, 63); err == nil {
				stage.CIRuns = events.Count(int64(runs))
			}
		}
		return e.postStage(ctx, stage, events.Identity{}, d.UserHook)
	case landing.DueSpend:
		line, err := e.spend(ctx, d.Issue, d.PR, false)
		if err != nil {
			return err
		}
		if line != "" {
			decisionWarning(e.Warn, strings.TrimSuffix(bookkeeping.Render([]bookkeeping.Line{{Key: "spend", Value: line}}), "\n"))
		}
		if d.PR <= 0 || decisionKey(e.Config, "comments.enabled") != "true" || decisionKey(e.Config, "spend.comment") == "false" {
			return nil
		}
		body, err := e.spend(ctx, d.Issue, d.PR, true)
		if err != nil || body == "" {
			return err
		}
		_, err = e.Gate.Do(ctx, "upsert-pr-comment", []string{strconv.Itoa(d.PR), "--marker", "spend", "--body-file", "-"}, []byte(strings.TrimRight(body, "\n")))
		if provider.ExitCode(err) == 2 {
			return nil
		}
		return err
	}
	return errors.New("engine: unknown landing action")
}

func (e *Engine) deliveryTimeout(key string, fallback int) time.Duration {
	d, err := time.ParseDuration(decisionKey(e.Config, key) + "s")
	if err != nil || d <= 0 {
		return time.Duration(fallback) * time.Second
	}
	return d
}

// Trusted configured commands receive payloads on an unlinked descriptor,
// never substituted into command text. A manual done has no driver's seal.
func (e *Engine) deliveryCommand(ctx context.Context, command string, env []string, timeout time.Duration, payload []byte) ([]byte, error) {
	if err := e.checkRoute(ctx); err != nil {
		return nil, err
	}
	if envValue(e.Env, "TALOS_RESULT_READONLY") == "1" {
		return nil, errJudgment
	}
	var stdout bytes.Buffer
	cmd := runner.Command{Argv: []string{"/bin/sh", "-c", command}, Env: env, Dir: e.Dir}
	if payload != nil {
		f, err := os.CreateTemp("", "talos-delivery-*")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if err := os.Remove(f.Name()); err != nil {
			return nil, err
		}
		if _, err := f.Write(payload); err != nil {
			return nil, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		cmd.Stdin = f
	} else {
		cmd.Stdout = &stdout
	}
	result, err := runner.Bounded(ctx, timeout, cmd)
	if err != nil || result.ExitCode != 0 || result.TimedOut || result.Canceled || result.GroupAlive {
		return nil, errors.New("configured delivery command failed")
	}
	return stdout.Bytes(), nil
}

var (
	noticeEvent      = regexp.MustCompile(`^[a-z][a-z-]*$`)
	noticePR         = regexp.MustCompile(`(?:pull/|PR #?)([0-9]+)`)
	noticeVerdict    = regexp.MustCompile(`(?is)^[ \t]*(RESTAMP_PASS|RESTAMP_FAIL|CONFIRMED|APPROVED|FINDINGS|CHANGES|BLOCKED|MERGED|CLOSED|CLEAR|PASS|FAIL|DONE)(?:[ \t]*:|[ \t]+[—-])[ \t]*(.*)$`)
	noticeVariable   = regexp.MustCompile(`\$(?:\$|\{([a-zA-Z_][a-zA-Z_0-9]*)\}|([a-zA-Z_][a-zA-Z_0-9]*))`)
	noticeSecretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	noticeDenied     = regexp.MustCompile(`^(?:BASH_|LD_|DYLD_|PYTHON|GIT_|TALOS_|NODE_|PERL|RUBY|CURL_|SSL_|GH_|GITHUB_|GITLAB_|AZURE_|ANTHROPIC_|AWS_|PS[0-9]$|(?:ENV|PATH|IFS|PROMPT_COMMAND|SHELLOPTS|BASHOPTS|HOME|TMPDIR|SHELL|CDPATH|GLOBIGNORE)$)|_(?:PROXY|proxy)$`)
	discordID        = regexp.MustCompile(`^[0-9]{1,25}$`)
	buzzID           = regexp.MustCompile(`^[0-9a-f]{64}$`)
	slackID          = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
)

var errDelivery = errors.New("notification delivery failed")

// Never surface a transport error or API response: either can include the
// webhook URL or credentials. A redirect is not a second authorized target.
func postNotice(ctx context.Context, address, auth string, data []byte) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errDelivery
	}
	if len(data) == 0 {
		return nil, errDelivery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return nil, errDelivery
	}
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errDelivery
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errDelivery
	}
	result, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errDelivery
	}
	return result, nil
}

// Checkout values can supply only the requested notification key. Never
// source or export a repository's .env or pass it on to a command.
func (e *Engine) noticeSecrets(ctx context.Context) func(string, string) string {
	var repo string
	resolved := false
	local := func(name string) string {
		if v := envValue(e.Env, name); v != "" {
			return v
		}
		if !resolved {
			resolved = true
			if raw, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-parse", "--show-toplevel"); err == nil {
				repo = strings.TrimSuffix(string(raw), "\n")
			}
		}
		if !filepath.IsAbs(repo) {
			return ""
		}
		file, err := os.OpenFile(filepath.Join(repo, ".env"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return ""
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || info.Mode().Perm()&0022 != 0 {
			return ""
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Uid != uint32(os.Getuid()) || st.Nlink != 1 {
			return ""
		}
		return dotenvValue(file, info.Size(), name)
	}
	return func(key, name string) string {
		if !noticeSecretName.MatchString(name) || noticeDenied.MatchString(name) {
			return ""
		}
		value := local(name)
		ref, _ := e.Config.Text(key)
		viaRef := value == "" && ref != ""
		if viaRef {
			alias, ok := strings.CutPrefix(ref, "env:")
			if !ok || !noticeSecretName.MatchString(alias) || noticeDenied.MatchString(alias) || alias == "MODEL_FROM_TOKEN" || alias == "CLAUDE_API_CREDITS_KEY" {
				return ""
			}
			name = alias
			value = local(name)
		}
		if value == "" {
			value = userSecret(e.Config.Sources().SecretsPath, name)
		}
		if value == "" {
			legacy := envValue(e.Env, "TALOS_HERMES_ENV")
			if home := envValue(e.Env, "HOME"); legacy == "" && home != "" && !slices.Contains(e.Env, "TALOS_HERMES_ENV=") {
				legacy = filepath.Join(home, ".hermes", ".env")
			}
			value = userSecret(legacy, name)
		}
		if strings.ContainsFunc(value, unicode.IsControl) || viaRef && strings.HasSuffix(key, ".webhook") && !strings.HasPrefix(value, "https://") {
			return ""
		}
		return value
	}
}

// Store only platform-issued IDs. Refuse linked, foreign or shared-writable
// files; lock across the read/merge/replace so concurrent lanes keep each other.
func (e *Engine) threadState(n *noticeData, change map[string]string) map[string]string {
	if decisionKey(e.Config, "notifications.threading") != "true" || n.Thread == "" {
		return nil
	}
	path := envValue(e.Env, "PIPELINE_THREAD_STATE")
	if path == "" {
		path = filepath.Join(envValue(e.Env, "HOME"), ".talos", "threads.json")
	}
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || change != nil && os.MkdirAll(dir, 0700) != nil {
		return nil
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil
	}
	// Reads see an atomic snapshot; debug never creates a lock or directory.
	if change != nil {
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if err != nil {
			return nil
		}
		defer lock.Close()
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				break
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
				return nil
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	key := n.stateKey()
	state := map[string]map[string]string{}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, 4<<20))
		if err != nil {
			return nil
		}
		if json.Unmarshal(data, &state) != nil || state == nil {
			state = map[string]map[string]string{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if change == nil {
		return state[key]
	}
	if state[key] == nil {
		state[key] = map[string]string{}
	}
	for name, id := range change {
		if id == "" {
			delete(state[key], name)
		} else {
			state[key][name] = id
		}
	}
	if len(state[key]) == 0 {
		delete(state, key)
	}
	out, err := os.CreateTemp(dir, ".threads-*")
	if err != nil {
		return nil
	}
	defer os.Remove(out.Name())
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if errors.Join(encoder.Encode(state), out.Close()) != nil || os.Rename(out.Name(), path) != nil {
		return nil
	}
	return state[key]
}

func (e *Engine) sendBot(ctx context.Context, n *noticeData, platform, token, channel string, debug io.Writer) error {
	state := e.threadState(n, nil)
	var answer struct {
		ID, TS, Error string
		OK            bool
	}
	failed := errors.New(platform + " api delivery failed")
	if platform == "slack" {
		anchor := state["slack_ts"]
		if !slackID.MatchString(anchor) {
			anchor = ""
		}
		for {
			payload := noticeJSON(n.slack(&channel, anchor), false)
			if debug != nil {
				noticeDebug(debug, "SLACK (bot) state_key=%s", n.stateKey())
				noticeDebug(debug, "SLACK thread_anchor=%s", noticeAnchor(anchor))
				noticeDebug(debug, "SLACK payload=%s", payload)
				return nil
			}
			data, err := postNotice(ctx, "https://slack.com/api/chat.postMessage", "Bearer "+token, payload)
			if err != nil || json.Unmarshal(data, &answer) != nil {
				return failed
			}
			if !answer.OK && anchor != "" && answer.Error == "thread_not_found" {
				e.threadState(n, map[string]string{"slack_ts": ""})
				answer.Error, answer.TS = "", ""
				anchor = ""
				failed = errors.New("slack retry (stale anchor recovery) failed")
				continue
			}
			if !answer.OK {
				return failed
			}
			if anchor == "" && slackID.MatchString(answer.TS) {
				e.threadState(n, map[string]string{"slack_ts": answer.TS})
			}
			return nil
		}
	}
	thread, anchor := state["discord_thread_id"], state["discord_msg_id"]
	if discordID.MatchString(thread) {
		channel = thread
	} else {
		thread = ""
	}
	if !discordID.MatchString(anchor) {
		anchor = ""
	}
	payload := noticeJSON(n.discord(thread, anchor), false)
	if debug != nil {
		noticeDebug(debug, "DISCORD (bot) state_key=%s", n.stateKey())
		if thread == "" {
			thread = "(none — will create from root)"
		}
		noticeDebug(debug, "DISCORD thread=%s", thread)
		noticeDebug(debug, "DISCORD payload=%s", payload)
		return nil
	}
	if !discordID.MatchString(channel) {
		return errors.New("discord api delivery failed: the channel is not a numeric ID")
	}
	address, auth := "https://discord.com/api/v10/channels/"+channel+"/messages", "Bot "+token
	data, err := postNotice(ctx, address, auth, payload)
	if err != nil || json.Unmarshal(data, &answer) != nil || !discordID.MatchString(answer.ID) {
		return failed
	}
	if thread == "" && anchor == "" && decisionKey(e.Config, "notifications.threading") == "true" {
		change := map[string]string{"discord_msg_id": answer.ID}
		data, err = postNotice(ctx, address+"/"+answer.ID+"/threads", auth, noticeJSON(n.discordThread(), true))
		answer.ID = ""
		if err == nil && json.Unmarshal(data, &answer) == nil && discordID.MatchString(answer.ID) {
			change["discord_thread_id"] = answer.ID
		} else {
			decisionWarning(e.Warn, "pipeline-notify: discord thread creation failed, falling back to inline replies")
		}
		e.threadState(n, change)
	}
	return nil
}

func (e *Engine) buzz(ctx context.Context, n *noticeData, key, relay, channel string, debug io.Writer) error {
	u, err := url.Parse(relay)
	if err != nil || (u.Scheme != "wss" && !(u.Scheme == "ws" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("buzz publish failed: the relay must be a plain wss:// URL, or ws:// on this machine")
	}
	failed := errors.New("buzz publish failed")
	anchor := e.threadState(n, nil)["buzz_event_id"]
	if !buzzID.MatchString(anchor) {
		anchor = ""
	}
	for {
		text := strings.TrimRight(n.buzzText(anchor), "\n")
		if debug != nil {
			noticeDebug(debug, "BUZZ state_key=%s", n.stateKey())
			noticeDebug(debug, "BUZZ thread_anchor=%s", noticeAnchor(anchor))
			noticeDebug(debug, "BUZZ relay=%s channel=%s kind=9 text=%s", relay, channel, text)
			return nil
		}
		args := []string{"nak", "event", "--auth", "-k", "9", "-c", text, "-t", "h=" + channel}
		if anchor != "" {
			args = append(args, "-t", "e="+anchor+";;reply")
		}
		var out, diagnostic bytes.Buffer
		cmd := runner.Command{Argv: append(args, relay), Dir: e.Dir, Env: []string{"PATH=" + envValue(e.Env, "PATH"), "NOSTR_SECRET_KEY=" + key}, Stdout: &out, Stderr: &diagnostic}
		timeout := e.deliveryTimeout("notifications.buzz_timeout_s", 15)
		result, err := runner.Bounded(ctx, timeout, cmd)
		if result.TimedOut {
			return fmt.Errorf("buzz relay timed out after %s: %s", timeout, relay)
		}
		if err != nil && result.ExitCode == 127 {
			return errors.New("buzz configured but 'nak' CLI not found — skipping (brew install nak)")
		}
		if err != nil || result.Canceled || result.GroupAlive {
			return failed
		}
		rejected := bytes.Contains(diagnostic.Bytes(), []byte("failed:")) || bytes.Contains(diagnostic.Bytes(), []byte("auth error")) || bytes.Contains(diagnostic.Bytes(), []byte("CLOSED:"))
		if result.ExitCode != 0 || rejected {
			// The relay's own words can hold anything: repeat only a known reason.
			if bytes.Contains(diagnostic.Bytes(), []byte("not a relay member")) {
				decisionWarning(e.Warn, "pipeline-notify: buzz relay rejected publish: not a relay member")
			} else if rejected {
				decisionWarning(e.Warn, "pipeline-notify: buzz relay rejected publish")
			}
			if anchor != "" {
				e.threadState(n, map[string]string{"buzz_event_id": ""})
				anchor, failed = "", errors.New("buzz retry (stale anchor recovery) failed")
				continue
			}
			return failed
		}
		var event struct{ ID string }
		if json.NewDecoder(&out).Decode(&event) != nil || !buzzID.MatchString(event.ID) {
			return failed
		}
		if anchor == "" {
			e.threadState(n, map[string]string{"buzz_event_id": event.ID})
		}
		return nil
	}
}

func (e *Engine) notice(ctx context.Context, v bookkeeping.Notice) error {
	thread := v.Ref
	if v.Issue > 0 {
		thread = strconv.Itoa(v.Issue)
	}
	return e.notify(ctx, v, thread, "", nil)
}
