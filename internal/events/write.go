package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	lockWait  = 5 * time.Second
	lockRetry = 20 * time.Millisecond

	summaryLimit = 4096
	hookTimeout  = 30 * time.Second
	hookGrace    = 200 * time.Millisecond
	observedMax  = 64 << 10
)

var (
	// ErrBusy reports that the log's lock was not free in time. Nothing was
	// written, so the append can be tried again.
	ErrBusy = errors.New("events: log is locked")

	// ErrPartialWrite reports a row that reached the log only in part. Readers
	// skip the torn row and the next Append starts on a line of its own.
	ErrPartialWrite = errors.New("events: row was written only in part")

	// ErrNoIdentity reports a marker that cannot be tied to one dispatch.
	ErrNoIdentity = errors.New("events: incomplete dispatch identity")

	// ErrHookTimeout reports a hook command that was stopped at its time limit.
	ErrHookTimeout = errors.New("events: hook timed out")

	errLockWait = errors.New("events: gave up waiting for the lock")
)

// rowOrder is the key order of a row: the post_stage payload's, with the keys
// of the other events where they read best. Unknown keys follow, sorted.
var rowOrder = []string{
	"event", "role", "kind", "stage", "issue", "pr", "repo", "head", "sha", "verdict", "reason", "detail", "line",
	"summary", "details", "body", "attempt", "model", "runner", "duration_s", "tokens", "tool_uses", "run_id",
	"attempt_index", "dispatch_id", "input_sha", "result_version", "base_sha", "spec_key", "policy_digest",
	"environment_digest", "result_digest", "effect", "state", "verified", "observed_writes", "observed_criteria",
	"ci_runs", "input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens", "prompt_bytes", "pool", "batch_size",
	"ci", "effort", "finding", "text", "outcome", "note", "cause", "scorer", "score", "pass", "stage_profile",
	"quality_batch", "source", "agent_id",
}

// Append adds e to the log at path as one line, in one write.
//
// The log and its directory must belong to the current user (ErrUntrustedPath):
// it never follows a link in the last component, never writes into another
// user's log, and never leaves a file its directory's owner could not write.
// Missing directories are created 0700 and a missing log 0600.
//
// The write is a single O_APPEND write under an exclusive flock, the lock
// `import-usage` takes, on the file that path names at that moment. The v0.29.0
// shell writers take no lock, and a single append never lands inside theirs. If
// the log ends in a torn row, the new row starts on a line of its own.
//
// It waits for the lock until ctx ends, 5 seconds at most (ErrBusy). A row with
// no event name is ErrInvalid; one with no ts gets the current time. The
// pipeline never stops because an event could not be written: callers report
// the error and go on.
func Append(ctx context.Context, path string, e Event) error {
	_, err := appendEvent(ctx, path, e, false)
	return err
}

// AppendOnce is Append for an event the log should hold once per PR: it writes
// nothing and returns false when a row with the same event and pr is already
// there. The check and the write are one step under the lock. An event with no
// pr is always written.
func AppendOnce(ctx context.Context, path string, e Event) (bool, error) {
	return appendEvent(ctx, path, e, true)
}

func appendEvent(ctx context.Context, path string, e Event, once bool) (bool, error) {
	if e.Kind() == "" {
		return false, fmt.Errorf("%w: event has no name", ErrInvalid)
	}
	if _, ok := e["ts"]; !ok {
		stamped := make(Event, len(e)+1)
		for k, v := range e {
			stamped[k] = v
		}
		stamped["ts"] = timestamp(time.Now())
		e = stamped
	}
	row, err := e.Row()
	if err != nil {
		return false, err
	}
	row = append(row, '\n')
	if len(row) > MaxRowBytes {
		return false, fmt.Errorf("%w: row of %d bytes", ErrInvalid, len(row))
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("events: create log directory: %w", err)
	}
	if err := checkDir(dir); err != nil {
		return false, err
	}
	bounded, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	for bounded.Err() == nil {
		written, moved, err := appendRow(bounded, path, e, row, once)
		if errors.Is(err, errLockWait) {
			break
		}
		if !moved {
			return written, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, ErrBusy
}

// appendRow makes one attempt. moved means the file it locked is no longer the
// one at path (a rotation won the race) and nothing was written.
func appendRow(ctx context.Context, path string, e Event, row []byte, once bool) (written, moved bool, err error) {
	flags := os.O_RDWR | os.O_APPEND | os.O_CREATE | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return false, false, fmt.Errorf("events: open log: %w", linkError(path, err))
	}
	defer f.Close() // releases the lock
	info, err := f.Stat()
	if err != nil {
		return false, false, fmt.Errorf("events: open log: %w", err)
	}
	if err := checkLog(path, info, true); err != nil {
		return false, false, err
	}
	if err := lock(ctx, f); err != nil {
		return false, false, err
	}
	named, err := os.Lstat(path)
	if isMissing(err) || (err == nil && !os.SameFile(named, info)) {
		return false, true, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("events: open log: %w", err)
	}
	if info, err = f.Stat(); err != nil {
		return false, false, fmt.Errorf("events: open log: %w", err)
	}
	if once {
		seen, err := holds(f, info.Size(), e)
		if err != nil || seen {
			return false, false, err
		}
	}
	if size := info.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return false, false, fmt.Errorf("events: read log: %w", err)
		}
		if last[0] != '\n' {
			row = append([]byte{'\n'}, row...)
		}
	}
	if err := writeOnce(f, row); err != nil {
		return false, false, err
	}
	return true, false, nil
}

func lock(ctx context.Context, f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			return fmt.Errorf("events: lock log: %w", err)
		}
		select {
		case <-ctx.Done():
			return errLockWait
		case <-time.After(lockRetry):
		}
	}
}

// writeOnce makes exactly one write call: a second one could land after another
// writer's row.
func writeOnce(f *os.File, row []byte) error {
	for {
		n, err := syscall.Write(int(f.Fd()), row)
		if err == syscall.EINTR && n <= 0 {
			continue
		}
		if err != nil {
			return fmt.Errorf("events: write log: %w", err)
		}
		if n != len(row) {
			return ErrPartialWrite
		}
		return nil
	}
}

// holds reports whether the log already has e's event for e's pr.
func holds(f *os.File, size int64, e Event) (bool, error) {
	pr, ok := e.Key("pr")
	if !ok {
		return false, nil
	}
	want := Filter{Kinds: []string{e.Kind()}, PR: pr}
	seen := false
	note := func(one Event) error {
		seen = seen || want.Match(one)
		return nil
	}
	at := newCursor()
	tail, _, err := scanRows(io.NewSectionReader(f, 0, size), at, note)
	if err != nil {
		return false, fmt.Errorf("events: read log: %w", err)
	}
	if one, ok := ParseRow(tail); ok && !at.skip && want.Match(one) {
		seen = true
	}
	return seen, nil
}

// checkDir refuses a log directory in which another user could swap the log, or
// in which this user (root, usually) would leave a log its owner cannot write.
func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("events: log directory: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return untrusted(dir, "has no known owner")
	}
	if st.Uid != uint32(os.Geteuid()) && st.Uid != 0 {
		return untrusted(dir, fmt.Sprintf("is owned by uid %d, not by uid %d", st.Uid, os.Geteuid()))
	}
	if info.Mode().Perm()&0o002 != 0 && info.Mode()&os.ModeSticky == 0 {
		return untrusted(dir, "is writable by every user")
	}
	return nil
}

// Row is the event as one line of the log, without its newline: ASCII JSON in
// the reference's layout, `{"event": "qa", "role": "qa", ...}`.
func (e Event) Row() ([]byte, error) {
	left := make(map[string]bool, len(e))
	for key := range e {
		left[key] = true
	}
	delete(left, "ts") // last, as post_stage writes it
	keys := make([]string, 0, len(e))
	for _, key := range rowOrder {
		if left[key] {
			keys = append(keys, key)
			delete(left, key)
		}
	}
	known := len(keys)
	for key := range left {
		keys = append(keys, key)
	}
	sort.Strings(keys[known:])
	if _, ok := e["ts"]; ok {
		keys = append(keys, "ts")
	}
	var row bytes.Buffer
	row.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			row.WriteString(", ")
		}
		if err := writeASCII(&row, key); err != nil {
			return nil, err
		}
		row.WriteString(": ")
		if err := writeASCII(&row, e[key]); err != nil {
			return nil, err
		}
	}
	row.WriteByte('}')
	return row.Bytes(), nil
}

func writeASCII(out *bytes.Buffer, v any) error {
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	for _, r := range strings.TrimSuffix(text.String(), "\n") {
		switch {
		case r < utf8.RuneSelf:
			out.WriteByte(byte(r))
		case r > 0xFFFF:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(out, "\\u%04x\\u%04x", high, low)
		default:
			fmt.Fprintf(out, "\\u%04x", r)
		}
	}
	return nil
}

// Count is a recorded figure, for the fields where nil means unrecorded.
func Count(n int64) *int64 {
	return &n
}

func timestamp(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05Z")
}

// figure is a count as a row holds it: null when unrecorded or negative.
func figure(n *int64) any {
	if n == nil || *n < 0 {
		return nil
	}
	return json.Number(strconv.FormatInt(*n, 10))
}

func orNull(text string) any {
	if text == "" {
		return nil
	}
	return text
}

var (
	runPattern      = regexp.MustCompile(`\A[a-zA-Z0-9._:-]{1,100}\z`)
	lineagePattern  = regexp.MustCompile(`\A[0-9-]{1,80}\z`)
	dispatchPattern = regexp.MustCompile(`\A[0-9]+(?:-[0-9]+)*\z`)
	shaPattern      = regexp.MustCompile(`\A[a-f0-9]{40}\z`)
	digestPattern   = regexp.MustCompile(`\A[a-f0-9]{64}\z`)
	contextPattern  = regexp.MustCompile(`\A[a-f0-9]{40}:spec-[a-f0-9]{16}:[a-f0-9]{64}:[a-f0-9]{64}\z`)
	stagePattern    = regexp.MustCompile(`\A[a-z-]+\z`)
)

// Identity ties an event to the driver dispatch that caused it. A field that
// does not have its form counts as empty, so no other text reaches the log.
type Identity struct {
	RunID      string
	DispatchID string
	InputSHA   string
	// ResultContext is <base sha>:<spec key>:<policy digest>:<environment digest>.
	ResultContext string
	ResultDigest  string
	// Effect is approval, qa-failure, findings, blocked, restamp or restamp-failure.
	Effect string
}

// EnvIdentity is the identity the driver exports to the stage it dispatches.
func EnvIdentity() Identity {
	return Identity{
		RunID:         os.Getenv("PIPELINE_RUN_ID"),
		DispatchID:    os.Getenv("TALOS_DISPATCH_ID"),
		InputSHA:      os.Getenv("TALOS_DISPATCH_SHA"),
		ResultContext: os.Getenv("TALOS_RESULT_CONTEXT"),
		ResultDigest:  os.Getenv("TALOS_RESULT_DIGEST"),
		Effect:        os.Getenv("TALOS_RESULT_EFFECT"),
	}
}

func (id Identity) checked() Identity {
	var ok Identity
	if runPattern.MatchString(id.RunID) {
		ok.RunID = id.RunID
	}
	if !lineagePattern.MatchString(id.DispatchID) {
		return ok
	}
	ok.DispatchID = id.DispatchID
	if !shaPattern.MatchString(id.InputSHA) {
		return ok
	}
	ok.InputSHA = id.InputSHA
	if !contextPattern.MatchString(id.ResultContext) {
		return ok
	}
	ok.ResultContext = id.ResultContext
	if _, known := effectVerdicts[id.Effect]; known && digestPattern.MatchString(id.ResultDigest) {
		ok.ResultDigest, ok.Effect = id.ResultDigest, id.Effect
	}
	return ok
}

// addContext records the inputs a judgment was bound to.
func (id Identity) addContext(e Event) {
	if id.ResultContext == "" {
		return
	}
	e["result_version"] = json.Number("1")
	parts := strings.Split(id.ResultContext, ":")
	for i, key := range []string{"base_sha", "spec_key", "policy_digest", "environment_digest"} {
		e[key] = parts[i]
	}
}

// Attempt is the retry round a stage was in.
type Attempt struct {
	Stage string
	Count *int64
	Total *int64
}

// Stage is an outcome of the pipeline: a stage's completion, a verdict, a merge
// or a queue step. A nil figure is unrecorded, which is not Count(0).
type Stage struct {
	Event   string
	Role    string
	Issue   *int64
	PR      *int64
	Repo    string
	SHA     string
	Verdict string
	// Summary is cut to 4096 characters.
	Summary string
	Details string
	Attempt *Attempt
	// Model and Runner are what the stage ran with, already resolved.
	Model     string
	Runner    string
	DurationS *int64
	// Tokens is fresh input + output + cache writes. Cache reads are never in it.
	Tokens   *int64
	ToolUses *int64

	// The fields below add their key only when they are set and valid.

	CIRuns           *int64
	InputTokens      *int64
	OutputTokens     *int64
	CacheWriteTokens *int64
	CacheReadTokens  *int64
	// Pool is what paid for a claude stage: api or plan.
	Pool string
	// Provider, RouteSource and ModelSource say where a launch went and where
	// its model name came from. Only the closed words below are written.
	Provider, RouteSource, ModelSource string
	// ReportedModel is the model the runner's usage named when it differs from
	// Model; ReportedModels, when above 1, says the usage named that many and
	// ReportedModel is the busiest. Only a plain model name is written.
	ReportedModel  string
	ReportedModels int64
	// Automatic marks a gate decision no stage made, such as the docs gate's
	// skip: no runner ran, so it has no usage and is no stage run. It is
	// written only on a docs row with no usage, runner or model.
	Automatic bool
	// PromptBytes is the size of the prompt one launch was given: a count,
	// never content. Absent when the launch did not say, so unknown, not zero.
	PromptBytes *int64
	BatchSize   *int64
	// CI is the gate a queued PR waits on: pr or candidate.
	CI string
	// Effort is low, medium, high or max. A pointer to anything else records null.
	Effort *string
	// AttemptIndex numbers the runner launches of one dispatch, from 1.
	AttemptIndex int64
	// Failure is the closed word of a failed launch's cause: only turn-limit,
	// with Turns (the reported count) and TurnLimit (the configured
	// --max-turns), each absent when unknown.
	Failure          string
	Turns, TurnLimit *int64
	// CIPending marks a QA FAIL that only waits for checks.
	CIPending bool
}

// The closed words of a launch's route, as the runner names them.
// modelName is a plain model name, the runner's own test of a reported one.
var modelName = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

var (
	Providers    = []string{"anthropic", "claude-plan", "claude-login", "gateway", "bedrock", "vertex", "foundry", "openai", "google", "unknown"}
	RouteSources = []string{"env", "profile", "config", "default"}
	ModelSources = []string{"configured", "reported"}
)

// PostStage is the event of a stage outcome. Its Row is also the JSON that
// hooks.post_stage reads on stdin.
func PostStage(s Stage, id Identity, at time.Time) Event {
	id = id.checked()
	e := Event{
		"event": s.Event, "role": s.Role, "issue": figure(s.Issue), "pr": figure(s.PR), "repo": s.Repo,
		"sha": orNull(s.SHA), "verdict": orNull(s.Verdict), "summary": cutRunes(s.Summary, summaryLimit),
		"details": s.Details, "attempt": nil, "model": orNull(s.Model), "runner": orNull(s.Runner),
		"duration_s": figure(s.DurationS), "tokens": figure(s.Tokens), "tool_uses": figure(s.ToolUses),
		"ts": timestamp(at),
	}
	if s.Attempt != nil && s.Attempt.Stage != "" {
		e["attempt"] = map[string]any{
			"stage": s.Attempt.Stage, "count": figure(s.Attempt.Count), "total": figure(s.Attempt.Total),
		}
	}
	launch := s.Event == "stage_attempt" || s.Event == "stage_complete"
	if s.Automatic && s.Event == "docs" && s.Role == "docs" && s.Tokens == nil && s.ToolUses == nil && s.DurationS == nil &&
		s.InputTokens == nil && s.OutputTokens == nil && s.CacheWriteTokens == nil && s.CacheReadTokens == nil {
		e["automatic"] = true
		e["model"], e["runner"] = nil, nil
	}
	if id.RunID != "" {
		e["run_id"] = id.RunID
	}
	indexed := launch && id.RunID != "" && id.DispatchID != "" && validIndex(s.AttemptIndex)
	if indexed {
		e["attempt_index"] = figure(&s.AttemptIndex)
	}
	if id.DispatchID != "" && (s.Event == "stage_complete" || s.Event == s.Role || indexed) {
		e["dispatch_id"] = id.DispatchID
		if id.InputSHA != "" {
			e["input_sha"] = id.InputSHA
			if launch && s.SHA == "" {
				e["sha"] = id.InputSHA
			}
		}
		id.addContext(e)
		if s.Event == s.Role && id.ResultDigest != "" {
			e["result_digest"] = id.ResultDigest
			e["effect"] = id.Effect
		}
	}
	if s.Event == "qa" && s.Verdict == "FAIL" && s.CIPending {
		e["reason"] = "ci-pending"
	}
	for key, n := range map[string]*int64{
		"ci_runs": s.CIRuns, "input_tokens": s.InputTokens, "output_tokens": s.OutputTokens,
		"cache_write_tokens": s.CacheWriteTokens, "cache_read_tokens": s.CacheReadTokens, "batch_size": s.BatchSize,
		"prompt_bytes": s.PromptBytes,
	} {
		if v := figure(n); v != nil {
			e[key] = v
		}
	}
	if launch && s.Failure == "turn-limit" {
		e["failure"] = s.Failure
		for key, n := range map[string]*int64{"turns": s.Turns, "turn_limit": s.TurnLimit} {
			if v := figure(n); v != nil {
				e[key] = v
			}
		}
	}
	if s.Pool == "api" || s.Pool == "plan" {
		e["pool"] = s.Pool
	}
	for key, v := range map[string]struct {
		value   string
		allowed []string
	}{
		"provider": {s.Provider, Providers}, "route_source": {s.RouteSource, RouteSources}, "model_source": {s.ModelSource, ModelSources},
	} {
		if slices.Contains(v.allowed, v.value) {
			e[key] = v.value
		}
	}
	if modelName.MatchString(s.ReportedModel) {
		e["reported_model"] = s.ReportedModel
	}
	if s.ReportedModels > 1 && s.ReportedModels < 1000 {
		e["reported_models"] = s.ReportedModels
	}
	if s.CI == "pr" || s.CI == "candidate" {
		e["ci"] = s.CI
	}
	if s.Effort != nil {
		e["effort"] = nil
		switch *s.Effort {
		case "low", "medium", "high", "max":
			e["effort"] = *s.Effort
		}
	}
	return e
}

func validIndex(n int64) bool {
	return n >= 1 && n < 1e15
}

// marker is a row about a stage that is not a run of it: it is recorded under
// role orchestrator, with the stage's role in stage.
func marker(event, stage string, issue int64, pr *int64, id Identity, at time.Time) (Event, error) {
	if !stagePattern.MatchString(stage) || issue < 0 {
		return nil, fmt.Errorf("%w: %s needs a role and an issue", ErrInvalid, event)
	}
	e := Event{
		"event": event, "role": "orchestrator", "stage": stage, "issue": figure(&issue), "pr": figure(pr),
		"ts": timestamp(at),
	}
	if id.RunID != "" {
		e["run_id"] = id.RunID
	}
	if id.DispatchID != "" {
		e["dispatch_id"] = id.DispatchID
	}
	if id.InputSHA != "" {
		e["input_sha"] = id.InputSHA
	}
	id.addContext(e)
	return e, nil
}

// StageStart marks the dispatch of a stage.
func StageStart(role string, issue int64, pr *int64, id Identity, at time.Time) (Event, error) {
	return marker("stage_start", role, issue, pr, id.checked(), at)
}

// StageEffect records a judgment's provider write. state is started, applied or
// failed; only applied confirms the write. Without a complete run, dispatch and
// result identity it is ErrNoIdentity.
func StageEffect(role string, issue, pr int64, state string, id Identity, at time.Time) (Event, error) {
	switch role {
	case "reviewer", "security", "adversarial", "qa", "docs":
	default:
		return nil, fmt.Errorf("%w: stage_effect role", ErrInvalid)
	}
	switch state {
	case "started", "applied", "failed":
	default:
		return nil, fmt.Errorf("%w: stage_effect state", ErrInvalid)
	}
	if issue < 1 || pr < 1 {
		return nil, fmt.Errorf("%w: stage_effect issue or pr", ErrInvalid)
	}
	id = id.checked()
	if id.RunID == "" || !dispatchPattern.MatchString(id.DispatchID) || id.ResultDigest == "" {
		return nil, ErrNoIdentity
	}
	e, err := marker("stage_effect", role, issue, &pr, id, at)
	if err != nil {
		return nil, err
	}
	e["effect"], e["state"], e["result_digest"] = id.Effect, state, id.ResultDigest
	return e, nil
}

// Interrupted is a runner launch that was stopped before stage_complete.
type Interrupted struct {
	Role         string
	Issue        int64
	PR           *int64
	AttemptIndex int64
	Runner       string
	DurationS    *int64
	// PromptBytes is the launch's prompt size, as on a stage_attempt.
	PromptBytes *int64
	// WritesFile and QAResultsFile are files the stage could write itself. Only
	// words of a fixed vocabulary are taken from them.
	WritesFile    string
	QAResultsFile string
}

var (
	criterionPattern = regexp.MustCompile(`\A(AC[0-9]{1,4} (?:PASS|FAIL|prose))(?: |\z)`)
	runnerPattern    = regexp.MustCompile(`\A[a-z]*\z`)
	writeVerbs       = map[string]bool{
		"comment-issue": true, "comment-pr": true, "edit-pr-body": true, "create-pr": true, "create-issue": true,
		"post-approval": true, "post-verdict": true, "approve-pr": true, "merge-pr": true, "close-issue": true,
		"record-attempt": true,
	}
)

// StageInterrupted records an interrupted launch. It never carries a verdict and
// is never verified: a reader may show what was observed, not act on it. Without
// a run, dispatch and attempt identity it is ErrNoIdentity.
func StageInterrupted(s Interrupted, id Identity, at time.Time) (Event, error) {
	if s.Issue < 1 || (s.PR != nil && *s.PR < 1) || !runnerPattern.MatchString(s.Runner) {
		return nil, fmt.Errorf("%w: stage_interrupted", ErrInvalid)
	}
	id = id.checked()
	if id.RunID == "" || id.DispatchID == "" || !validIndex(s.AttemptIndex) {
		return nil, ErrNoIdentity
	}
	e, err := marker("stage_interrupted", s.Role, s.Issue, s.PR, id, at)
	if err != nil {
		return nil, err
	}
	e["attempt_index"] = figure(&s.AttemptIndex)
	e["runner"] = orNull(s.Runner)
	e["duration_s"] = figure(s.DurationS)
	if n := figure(s.PromptBytes); n != nil {
		e["prompt_bytes"] = n
	}
	e["verified"] = false
	e["observed_writes"], e["observed_criteria"] = nil, nil
	if lines, ok := observed(s.WritesFile); ok {
		found := make(map[string]bool)
		for _, line := range lines {
			if writeVerbs[line] {
				found[line] = true
			}
		}
		verbs := make([]string, 0, len(found))
		for verb := range found {
			verbs = append(verbs, verb)
		}
		sort.Strings(verbs)
		e["observed_writes"] = list(verbs)
	}
	if lines, ok := observed(s.QAResultsFile); ok {
		var words []string
		for _, line := range lines {
			if m := criterionPattern.FindStringSubmatch(line); m != nil && len(words) < 50 {
				words = append(words, m[1])
			}
		}
		e["observed_criteria"] = list(words)
	}
	return e, nil
}

func list(words []string) []any {
	out := make([]any, len(words))
	for i, word := range words {
		out[i] = word
	}
	return out
}

// observed reads the start of a file a stage may have written: no link, no
// device, a bounded prefix. It is false when the file could not be read.
func observed(path string) ([]string, bool) {
	if path == "" {
		return nil, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, observedMax))
	if err != nil {
		return nil, false
	}
	return textLines(string(data)), true
}

// textLines splits text at every line boundary Python's splitlines knows. Empty
// lines are left out: no caller has a use for them.
func textLines(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return (r >= '\n' && r <= '\r') || (r >= 0x1C && r <= 0x1E) || r == 0x85 || r == 0x2028 || r == 0x2029
	})
}

// digits is the integer a string of ASCII digits spells.
func digits(text string) (int64, bool) {
	if text == "" || strings.Trim(text, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// RunEnd records the end of a run from its stop line, as printed: its verdict=,
// reason=, detail=, issue=, pr= and role= words, the first of each. issue is the
// run's target, used when the line names none.
func RunEnd(line string, issue *int64, repo string, id Identity, at time.Time) (Event, error) {
	if line == "" {
		return nil, fmt.Errorf("%w: run_end needs a stop line", ErrInvalid)
	}
	words := make(map[string]string)
	for _, word := range strings.Fields(line) {
		key, value, ok := strings.Cut(word, "=")
		if _, seen := words[key]; ok && !seen {
			words[key] = value
		}
	}
	target := issue
	if n, ok := digits(words["issue"]); ok && n > 0 {
		target = &n
	}
	var pr *int64
	if n, ok := digits(words["pr"]); ok {
		pr = &n
	}
	e := Event{
		"event": "run_end", "role": "orchestrator", "stage": orNull(words["role"]), "issue": figure(target),
		"pr": figure(pr), "repo": orNull(repo), "verdict": orNull(words["verdict"]), "reason": orNull(words["reason"]),
		"detail": orNull(words["detail"]), "line": cutRunes(line, 1024), "ts": timestamp(at),
	}
	if run := id.checked().RunID; run != "" {
		e["run_id"] = run
	}
	return e, nil
}

// HandNote records a hand intervention. kind is spec-revised, approval-posted,
// unblocked, relabelled or code-pushed; stage is the role it is about, or "".
// The body is cut to 500 bytes on a character edge.
func HandNote(kind string, issue, pr *int64, stage, repo, body string, at time.Time) (Event, error) {
	switch kind {
	case "spec-revised", "approval-posted", "unblocked", "relabelled", "code-pushed":
	default:
		return nil, fmt.Errorf("%w: hand_note kind", ErrInvalid)
	}
	switch stage {
	case "", "reviewer", "security", "qa", "docs", "adversarial":
	default:
		return nil, fmt.Errorf("%w: hand_note role", ErrInvalid)
	}
	if (issue != nil && *issue < 0) || (pr != nil && *pr < 0) {
		return nil, fmt.Errorf("%w: hand_note issue or pr", ErrInvalid)
	}
	e := Event{
		"event": "hand_note", "role": "orchestrator", "kind": kind, "repo": repo, "issue": figure(issue),
		"pr": figure(pr), "body": orNull(cutBytes(body, 500)), "ts": timestamp(at),
	}
	if stage != "" {
		e["stage"] = stage
	}
	return e, nil
}

func cutBytes(text string, n int) string {
	if !utf8.ValidString(text) {
		text = string(replaceInvalid([]byte(text)))
	}
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

// HandStage is an event a hand-driven run proves though no stage wrote it.
type HandStage struct {
	// Event is a gate's role, or merged or pr-opened.
	Event   string
	Issue   int64
	PR      *int64
	SHA     string
	Verdict string
	Repo    string
}

var (
	handSHA     = regexp.MustCompile(`\A[0-9a-fA-F]*\z`)
	handVerdict = regexp.MustCompile(`\A[A-Za-z_-]*\z`)
)

// HandEvent records a hand-driven outcome in PostStage's shape, marked
// "source": "hand". Write merged and pr-opened with AppendOnce.
func HandEvent(s HandStage, at time.Time) (Event, error) {
	role := s.Event
	switch s.Event {
	case "reviewer", "security", "qa", "docs", "adversarial":
	case "merged", "pr-opened":
		role = "orchestrator"
	default:
		return nil, fmt.Errorf("%w: hand event name", ErrInvalid)
	}
	if s.Issue < 0 || (s.PR != nil && *s.PR < 0) || !handSHA.MatchString(s.SHA) || !handVerdict.MatchString(s.Verdict) {
		return nil, fmt.Errorf("%w: hand event", ErrInvalid)
	}
	e := PostStage(Stage{
		Event: s.Event, Role: role, Issue: &s.Issue, PR: s.PR, Repo: s.Repo, SHA: s.SHA, Verdict: s.Verdict,
	}, Identity{}, at)
	e["source"] = "hand"
	return e, nil
}

// FindingReview is what decides how a stage's previous blocking findings ended:
// the texts of its previous message, its message now and the developer's reply.
type FindingReview struct {
	Role     string
	Issue    int64
	PR       int64
	Repo     string
	Previous string
	Now      string
	Reply    string
}

var (
	findingPattern = regexp.MustCompile(`\A- \[Important\] (\S+):([0-9]+) — (.*)\z`)
	replyPattern   = regexp.MustCompile(
		`\AFINDING (\S+:[0-9]+) (fixed|wrong|intentional|not-worth-it)(?: (\S+))?:[ \t]*(.*)\z`)
)

type finding struct {
	path string
	site string
	text string
}

func findings(message string) []finding {
	var found []finding
	for _, line := range textLines(message) {
		if m := findingPattern.FindStringSubmatch(line); m != nil {
			found = append(found, finding{path: m[1], site: m[1] + ":" + m[2], text: strings.TrimSpace(m[3])})
		}
	}
	return found
}

// FindingOutcomes returns one finding_outcome event per blocking finding of the
// previous message, 20 at most. The developer's marker decides wrong,
// intentional and not-worth-it; a finding is fixed only when the stage's message
// now cites its path no more, and unclassified otherwise.
func FindingOutcomes(r FindingReview, at time.Time) ([]Event, error) {
	switch r.Role {
	case "reviewer", "security", "adversarial":
	default:
		return nil, fmt.Errorf("%w: finding_outcome role", ErrInvalid)
	}
	if r.Issue < 0 || r.PR < 0 {
		return nil, fmt.Errorf("%w: finding_outcome issue or pr", ErrInvalid)
	}
	previous := findings(r.Previous)
	if len(previous) > 20 {
		previous = previous[:20]
	}
	cited := make(map[string]bool)
	for _, f := range findings(r.Now) {
		cited[f.path] = true
	}
	replies := make(map[string][]string)
	for _, line := range textLines(r.Reply) {
		if m := replyPattern.FindStringSubmatch(line); m != nil && replies[m[1]] == nil {
			replies[m[1]] = m // the first marker of a finding wins
		}
	}
	events := make([]Event, 0, len(previous))
	for _, f := range previous {
		outcome := "fixed"
		var note, cause any
		if m := replies[f.site]; m != nil {
			outcome = m[2]
			note = orNull(cutRunes(strings.TrimSpace(m[4]), 200))
			if isFindingCause(m[3]) {
				cause = m[3]
			}
		}
		if outcome == "fixed" && cited[f.path] {
			outcome = "unclassified" // a developer cannot claim fixed
		}
		events = append(events, Event{
			"event": "finding_outcome", "role": "orchestrator", "stage": r.Role, "repo": r.Repo,
			"issue": figure(&r.Issue), "pr": figure(&r.PR), "finding": f.site, "text": cutRunes(f.text, 200),
			"outcome": outcome, "note": note, "cause": cause, "ts": timestamp(at),
		})
	}
	return events, nil
}

// Score is one advisory grade from a sampled judge run.
type Score struct {
	Issue int64
	PR    int64
	Repo  string
	SHA   string
	// Scorer is the rubric's slug and Label the judge's word.
	Scorer string
	Label  string
	// Value and PassScore are in 0..1. Without a PassScore nothing passes.
	Value        float64
	PassScore    *float64
	Model        string
	Runner       string
	StageProfile string
	Rationale    string
	// Stage and QualityBatch (32 hex digits) come together, for a scheduled judge.
	Stage        string
	QualityBatch string
	// JudgeOutput is the judge runner's stderr. Its talos:usage lines, one per
	// attempt, are summed into the judge_ figures; nothing else is kept.
	JudgeOutput string
}

var (
	scorerPattern = regexp.MustCompile(`\A[a-z][a-z0-9-]*\z`)
	gradedPattern = regexp.MustCompile(`\A[a-z][a-z0-9_-]*\z`)
	batchPattern  = regexp.MustCompile(`\A[0-9a-fA-F]{32}\z`)
	usagePattern  = regexp.MustCompile(`\Atalos:usage runner=([a-z]+) tokens=(null|[0-9]{1,15}) ` +
		`input=(null|[0-9]{1,15}) output=(null|[0-9]{1,15}) cache_write=(null|[0-9]{1,15}) cache_read=(null|[0-9]{1,15})\z`)
)

// ScoreEvent records a grade. Role is orchestrator: no cost view counts it.
func ScoreEvent(s Score, at time.Time) (Event, error) {
	unit := func(v float64) bool { return v >= 0 && v <= 1 }
	if s.Issue < 0 || s.PR < 0 || !scorerPattern.MatchString(s.Scorer) || s.Label == "" || !unit(s.Value) ||
		(s.PassScore != nil && !unit(*s.PassScore)) {
		return nil, fmt.Errorf("%w: score", ErrInvalid)
	}
	profile := s.StageProfile
	if s.Stage != "" || s.QualityBatch != "" || s.JudgeOutput != "" {
		if !gradedPattern.MatchString(s.Stage) || !batchPattern.MatchString(s.QualityBatch) || s.Issue < 1 || s.PR < 1 {
			return nil, fmt.Errorf("%w: score stage and quality batch", ErrInvalid)
		}
		if profile == "" {
			profile = "unknown"
		}
	}
	if profile == "" {
		profile = "none"
	}
	e := PostStage(Stage{
		Event: "scorer", Role: "orchestrator", Issue: &s.Issue, PR: &s.PR, Repo: s.Repo, SHA: s.SHA, Verdict: s.Label,
		Summary: cutRunes(strings.Join(strings.Fields(s.Rationale), " "), 200), Model: s.Model, Runner: s.Runner,
	}, Identity{}, at)
	e["scorer"] = s.Scorer
	e["score"] = json.Number(pythonFloat(s.Value))
	e["pass"] = s.PassScore != nil && s.Value >= *s.PassScore
	e["stage_profile"] = profile
	if s.Stage != "" {
		e["stage"], e["quality_batch"] = s.Stage, s.QualityBatch
	}
	addJudgeUsage(e, s.JudgeOutput)
	return e, nil
}

func addJudgeUsage(e Event, output string) {
	runner := ""
	sums := make([]int64, 5)
	known := []bool{true, true, true, true, true}
	for _, line := range strings.Split(output, "\n") {
		m := usagePattern.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		runner = m[1]
		for i := range sums {
			n, ok := digits(m[i+2])
			sums[i] += n
			known[i] = known[i] && ok // one unreported attempt leaves the sum unknown
		}
	}
	if runner == "" {
		return
	}
	if e["runner"] != runner {
		e["runner"], e["model"] = runner, nil
	}
	keys := []string{
		"judge_tokens", "judge_input_tokens", "judge_output_tokens", "judge_cache_write_tokens", "judge_cache_read_tokens",
	}
	for i, key := range keys {
		if known[i] {
			e[key] = figure(&sums[i])
		}
	}
}

// PreDispatch is what hooks.pre_dispatch reads on stdin before a prompt is
// built.
type PreDispatch struct {
	Role         string   `json:"role"`
	Issue        *int64   `json:"issue"`
	PR           *int64   `json:"pr"`
	Repo         string   `json:"repo"`
	BaseBranch   string   `json:"base_branch"`
	WorktreePath string   `json:"worktree_path"`
	FilesHint    []string `json:"files_hint"`
}

// Payload is the JSON of p, with every key present.
func (p PreDispatch) Payload() ([]byte, error) {
	if p.FilesHint == nil {
		p.FilesHint = []string{}
	}
	return json.Marshal(p)
}

// ContextBlock is a pre_dispatch hook's output as it stands before the prompt,
// "" for no output.
func ContextBlock(output string) string {
	if output == "" {
		return ""
	}
	return "## Context\n" + output + "\n---\n"
}

// Hook is one run of the command that hooks.pre_dispatch or hooks.post_stage
// configures. Command is the user's own shell line and is run by sh; nothing
// from a payload is ever part of it.
type Hook struct {
	Command string
	// Timeout is hooks.timeout_s; 30 seconds when not positive.
	Timeout time.Duration
	// Role, Issue and Worktree reach the command as TALOS_ROLE,
	// TALOS_ISSUE_NUMBER and TALOS_WORKTREE_PATH.
	Role     string
	Issue    string
	Worktree string
}

// Run runs the command with payload on stdin and returns its stdout without the
// final newlines. A command that fails, exceeds its time limit (ErrHookTimeout)
// or outlives ctx returns an error and no output; its whole process group is
// stopped, and no process of the group outlives the call. An empty Command does
// nothing. A hook never blocks the pipeline: callers report the error and go on.
func (h Hook) Run(ctx context.Context, payload []byte) (string, error) {
	if h.Command == "" {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Files, not pipes: a process the command leaves behind cannot hold Wait.
	in, err := scratch(payload)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := scratch(nil)
	if err != nil {
		return "", err
	}
	defer out.Close()

	cmd := exec.Command("sh", "-c", h.Command)
	cmd.Stdin, cmd.Stdout = in, out
	cmd.Env = append(os.Environ(),
		"TALOS_ROLE="+h.Role, "TALOS_ISSUE_NUMBER="+h.Issue, "TALOS_WORKTREE_PATH="+h.Worktree)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("events: start hook: %w", err)
	}
	if err := waitGroup(ctx, cmd, h.Timeout); err != nil {
		return "", err
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("events: read hook output: %w", err)
	}
	text, err := io.ReadAll(out)
	if err != nil {
		return "", fmt.Errorf("events: read hook output: %w", err)
	}
	return strings.TrimRight(string(text), "\n"), nil
}

func waitGroup(ctx context.Context, cmd *exec.Cmd, limit time.Duration) error {
	if limit <= 0 {
		limit = hookTimeout
	}
	group := -cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var stopped error
	select {
	case err := <-done:
		_ = syscall.Kill(group, syscall.SIGKILL) // what it left in the background
		if err != nil {
			return fmt.Errorf("events: hook failed: %w", err)
		}
		return nil
	case <-timer.C:
		stopped = ErrHookTimeout
	case <-ctx.Done():
		stopped = ctx.Err()
	}
	_ = syscall.Kill(group, syscall.SIGTERM)
	exited := false
	select {
	case <-done:
		exited = true
	case <-time.After(hookGrace):
	}
	_ = syscall.Kill(group, syscall.SIGKILL)
	if !exited {
		<-done
	}
	return stopped
}

// scratch is an unnamed temporary file that holds data, at its start.
func scratch(data []byte) (*os.File, error) {
	f, err := os.CreateTemp("", "talos-hook-*")
	if err != nil {
		return nil, fmt.Errorf("events: hook file: %w", err)
	}
	err = os.Remove(f.Name())
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("events: hook file: %w", err)
	}
	return f, nil
}
