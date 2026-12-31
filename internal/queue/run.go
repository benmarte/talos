package queue

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// pollEvery is the time between two reads of a candidate's checks.
	pollEvery = 30 * time.Second
	// cleanupLimit bounds the cleanup after a cancelled call.
	cleanupLimit = 2 * time.Minute
	maxRecuts    = 5
)

// member is a queued pull request in a cut.
type member = Entry

// cutState is what is known about the cut in the worktree.
type cutState struct {
	// sync are the members that only applied with the base's help. Each is synced
	// just before it lands, since its own branch no longer merges by then.
	sync      map[int]bool
	genFailed map[int]bool
	// checked is the commit the precheck saw; exactly that one is pushed.
	checked string
}

type candidate struct {
	branch string
	sha    string
	tree   string
	at     time.Time
}

// runner is one `queue run`.
type runner struct {
	*session

	base, prefix, method string
	batch, parallel      int
	retry, polls         int
	limit                time.Duration
	derivedS             int64 // the limit in seconds when it was derived, else 0
	ci                   string
	soloLabels           []string
	soloPaths            []string
	flakes               []string
	precheckCmd          string
	precheckLimit        time.Duration

	scratch string
	lock    BaseLock
	remote  *remoteLock
	since   int64

	// The drain: what this invocation handled, so that no later pass takes it.
	handled int
	seen    map[int]bool
	merged  map[int]bool
	named   map[int]bool
	retook  bool

	// One pass.
	skip     map[int]bool
	missing  bool
	started  time.Time
	size     int
	first    int
	trees    map[int]string
	building map[int]candidate
	// cutFrom and riding are the base commit and the members of the candidate that
	// is being waited for.
	cutFrom string
	riding  []member

	// The cut and the candidate on origin.
	wt          string
	cut         cutState
	regenerated bool
	conflicts   []string
	// precheckFail is the last failing precheck.
	precheckFail precheckFailure
	cand         candidate
	pushed       bool
	cancelSHA    string
	specs        []candidate
	lastName     int64

	rules      *mergeRules
	protection string
	unionAttrs string
	genAttrs   string
	labels     memberLabels
}

type memberLabels struct {
	pr, issue []string
	hold      string
}

func (l memberLabels) all() []string { return append(append([]string{}, l.pr...), l.issue...) }

// Run is `queue run`: it holds the base's lock and runs passes until the queue is
// empty, a pass waits or blocks, or the drain's bound is reached. Every candidate
// branch, worktree and lock of the call is removed on every way out, a cancelled
// context included. Policy resolution errors are returned before taking locks.
func (q *Queue) Run(ctx context.Context) (Result, error) {
	s := q.session()
	if mode, _ := q.Mode(); mode != ModeTalos {
		return s.conclude(ctx, endWith("off", ""))
	}
	r := &runner{
		session: s,
		seen:    map[int]bool{}, merged: map[int]bool{}, named: map[int]bool{},
		skip: map[int]bool{}, trees: map[int]string{}, building: map[int]candidate{},
	}
	r.cut = cutState{sync: map[int]bool{}, genFailed: map[int]bool{}}
	s.limited = func(text string) error {
		s.emit("retry_after_s", strconv.FormatInt(q.retrySeconds(text), 10))
		return endWith("wait", "rate-limited")
	}
	if err := r.prepare(ctx); err != nil {
		return s.conclude(ctx, err)
	}
	return r.close(ctx, r.serve(ctx))
}

// close ends the call: the cleanup, the last lines, then the locks.
func (r *runner) close(ctx context.Context, err error) (Result, error) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	var e *ending
	if cerr := ctx.Err(); cerr != nil {
		// Whatever failed after the cancel is no finding of its own. What landed
		// before it is in Result.Merged.
		err, r.pairs = cerr, nil
	} else {
		if !errors.As(err, &e) {
			// Not reached by design: an unnamed failure never reads as a success.
			e = &ending{verdict: "wait", reason: "queue-state-unverified"}
		}
		err = nil
		switch {
		case e.stop != "":
			r.pairs = nil
			r.emit("stop", "reason="+e.stop)
			r.flush("")
			r.res.Stop = e.stop
		case e.silent:
			r.flush("")
		default:
			if e.reason != "" {
				r.emit("reason", e.reason)
			}
			r.res.Reason = e.reason
			if !e.final {
				r.dropWorktree(cctx)
				r.dropCandidate(cctx, true)
				r.dropSpecs(cctx, true)
				r.unbuild(cctx)
			}
			r.flush(e.verdict)
		}
		r.res.ExitCode = e.code
	}
	if err != nil {
		r.res.ExitCode = 1
	}
	r.dropWorktree(cctx)
	r.dropCandidate(cctx, false)
	r.dropSpecs(cctx, false)
	r.releaseRemote(cctx)
	if r.remote != nil && r.remote.tried != "" && ctx.Err() != nil {
		// A cancelled push may have landed. The delete only takes that very commit.
		r.lockPush(cctx, "", r.remote.tried)
	}
	if r.lock != nil {
		r.lock.Release()
	}
	if r.scratch != "" {
		_ = os.RemoveAll(r.scratch)
	}
	return r.res, err
}

// cleaning runs a cleanup step that has to finish although ctx was cancelled.
func (r *runner) cleaning(ctx context.Context, step func(context.Context)) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	step(cctx)
}

func (r *runner) refuse(key, want, got string) error {
	text, _ := escape(got)
	r.diagnose("talos: %s must be %s -- got: %s", key, want, text)
	return stopWith("config-unreadable", 1)
}

// prepare reads and judges the whole configuration before anything is touched.
func (r *runner) prepare(ctx context.Context) error {
	q := r.q
	if q.opt.Lander == nil {
		r.diagnose("queue: Run needs a Lander")
		return stopWith("scripts-missing", 1)
	}
	r.since = q.now().UnixNano()
	if !q.opt.Since.IsZero() {
		r.since = q.opt.Since.UnixNano()
	}
	var err error
	if r.base, err = r.session.baseBranch(ctx); err != nil {
		return err
	}
	if r.ci, err = r.queueCI(ctx, r.base); err != nil {
		return err
	}
	var ok bool
	r.prefix = q.cfg("merge.queue_branch_prefix")
	if r.batch, ok = boundedInt(q.cfg("merge.queue_batch"), 9, 1, 1<<30); !ok || r.prefix == "" || !validBranch(r.candidatePrefix()+"1") {
		return stopWith("config-unreadable", 1)
	}
	switch r.method = q.cfg("merge.method"); r.method {
	case "squash", "merge", "rebase":
	default:
		return stopWith("config-unreadable", 1)
	}
	if err := r.readCommon(ctx); err != nil {
		return err
	}
	if err := r.readLimit(ctx); err != nil {
		return err
	}
	r.soloLabels = q.cfgList("merge.queue_solo_labels")
	for _, p := range q.cfgList("merge.queue_solo_paths") {
		r.soloPaths = append(r.soloPaths, strings.ToLower(p))
	}
	r.flakes = q.cfgList("ci.known_flakes")
	if r.retry, ok = boundedInt(q.cfg("merge.queue_retry"), 1, 0, 3); !ok {
		return r.refuse("merge.queue_retry", "an integer from 0 to 3", q.cfg("merge.queue_retry"))
	}
	v := q.cfg("merge.queue_parallel")
	if r.parallel, ok = boundedInt(v, 2, 1, 10); !ok || strings.HasPrefix(v, "0") {
		return r.refuse("merge.queue_parallel", "an integer from 1 to 10", v)
	}
	if r.precheckCmd = q.cfg("merge.queue_precheck"); r.precheckCmd != "" {
		v := q.cfg("merge.queue_precheck_timeout_s")
		n, ok := boundedInt(v, 4, 1, 3600)
		if !ok {
			return r.refuse("merge.queue_precheck_timeout_s", "an integer from 1 to 3600 (seconds)", v)
		}
		r.precheckLimit = time.Duration(n) * time.Second
		if q.opt.Precheck == nil {
			r.diagnose("talos: merge.queue_precheck is set but nothing here can run it")
			return stopWith("config-unreadable", 1)
		}
	}
	switch v := q.cfg("merge.queue_lock"); v {
	case "local":
	case "remote":
		ttl, ok := boundedInt(q.cfg("merge.queue_lock_ttl_s"), 4, 60, 3600)
		if !ok {
			return r.refuse("merge.queue_lock_ttl_s", "an integer from 60 to 3600 (seconds)", q.cfg("merge.queue_lock_ttl_s"))
		}
		r.remote = &remoteLock{ref: "refs/talos/queue-lock/" + lockNameRE.ReplaceAllString(r.base, "_"), ttl: int64(ttl)}
	default:
		return r.refuse("merge.queue_lock", "local or remote", v)
	}
	if r.scratch, err = os.MkdirTemp("", "talos-queue-run."); err != nil {
		return stopWith("scratch-unavailable", 1)
	}
	return nil
}

func (r *runner) candidatePrefix() string { return r.prefix + r.base + "-" }

// readCommon finds the shared Git directory and makes the state directory in it.
func (r *runner) readCommon(ctx context.Context) error {
	common, ok := r.git.commonDir(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ok || os.MkdirAll(filepath.Join(common, "talos"), 0o700) != nil {
		return stopWith("scratch-unavailable", 1)
	}
	r.common = common
	return nil
}

// readLimit is merge.queue_timeout_s, or the limit derived from the measured waits.
func (r *runner) readLimit(ctx context.Context) error {
	v := r.q.cfg("merge.queue_timeout_s")
	if v == "" {
		f := r.q.cfg("merge.queue_timeout_factor")
		factor, ok := boundedInt(f, 3, 1, 100)
		if !ok {
			return r.refuse("merge.queue_timeout_factor", "an integer from 1 to 100", f)
		}
		r.derivedS = deriveLimit(r.eventsLog(), r.repo(ctx), factor)
		v = strconv.FormatInt(r.derivedS, 10)
	}
	n, ok := boundedInt(v, 5, 30, 86400)
	if !ok {
		return r.refuse("merge.queue_timeout_s", "an integer from 30 to 86400 (seconds)", v)
	}
	r.limit = time.Duration(n) * time.Second
	r.polls = n / 30
	return nil
}

func (r *runner) repo(ctx context.Context) string {
	for _, k := range []string{"repo", "vcs.repo"} {
		if v := r.q.cfg(k); v != "" {
			return v
		}
	}
	out, _ := r.git.run(ctx, "remote", "get-url", "origin")
	return repoSlug(out)
}

// eventsLog is the path of the events log; "" when it is off or would leave the
// shared Git directory.
func (r *runner) eventsLog() string {
	p := r.q.cfg("events.path")
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	if !filepath.IsLocal(p) {
		return ""
	}
	return filepath.Join(r.common, p)
}

// deriveLimit is the candidate limit when merge.queue_timeout_s is unset: the 90th
// percentile of this repository's last 20 measured waits times factor, 900 to
// 86400 seconds, and 3600 with fewer than 5. After a timeout it is that limit
// times factor instead, until the next green pass.
func deriveLimit(path, repo string, factor int) int64 {
	var waits []int64
	hit := int64(-1)
	if f, err := os.Open(path); path != "" && err == nil {
		defer f.Close()
		in := bufio.NewReader(f)
		for {
			line, err := in.ReadBytes('\n')
			var e struct {
				Event    any             `json:"event"`
				Repo     any             `json:"repo"`
				Duration json.RawMessage `json:"duration_s"`
			}
			if json.Unmarshal(line, &e) == nil && e.Repo == repo {
				n, nerr := strconv.ParseInt(string(e.Duration), 10, 64)
				switch e.Event {
				case "queue_batch_pass":
					hit = -1
					if nerr == nil && n >= 30 {
						waits = append(waits, n)
					}
				case "queue_batch_timeout":
					if nerr == nil && n > 0 {
						hit = n
					}
				}
			}
			if err != nil {
				break
			}
		}
	}
	bound := func(n int64) int64 {
		if n > 86400 {
			n = 86400
		}
		return min(max(n*int64(factor), 900), 86400)
	}
	if hit > 0 {
		return bound(hit)
	}
	if len(waits) > 20 {
		waits = waits[len(waits)-20:]
	}
	if len(waits) < 5 {
		return 3600
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	return bound(waits[(9*len(waits)+9)/10-1])
}

// serve takes the locks, settles an earlier landing and runs the passes.
func (r *runner) serve(ctx context.Context) error {
	if err := r.takeBase(ctx); err != nil {
		return err
	}
	if r.remote != nil {
		got, _, err := r.acquireRemote(ctx, false)
		if err != nil {
			return err
		}
		if !got {
			return endWith("wait", "queue-busy")
		}
	}
	settled, err := r.q.opt.Lander.Recover(ctx, r.base, r.lock)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	for _, w := range settled.Warnings {
		r.emit("warn", strings.TrimPrefix(w, "warn "))
	}
	if err != nil {
		r.relay("landing", err.Error())
		return endWith("wait", "queue-state-unverified")
	}
	if settled.PR > 0 {
		r.emit("recovered", fmt.Sprintf("pr=%d issue=%d", settled.PR, settled.Issue))
	}
	if err := r.repostHeld(ctx); err != nil {
		return err
	}
	for {
		if err := r.pass(ctx); err != nil {
			return err
		}
	}
}

// ── one pass ────────────────────────────────────────────────────────────────

// pass is steps 1 to 9 of v0.29.0's queue run. It returns nil when the drain goes
// on with another pass.
func (r *runner) pass(ctx context.Context) error {
	if err := r.deleteStrays(ctx); err != nil {
		return err
	}
	r.started, r.skip, r.missing = time.Time{}, map[int]bool{}, false
	for recuts := 0; ; {
		rows, picked, from, err := r.firstCut(ctx)
		if err != nil {
			return err
		}
		if len(picked) == 0 {
			continue // nothing applied: the next queued ones are cut
		}
		if picked, err = r.prechecked(ctx, from, picked); err != nil {
			return err
		}
		if len(picked) == 0 {
			return r.finishPass(ctx, "ejected", rows, nil)
		}
		r.first = picked[0].issue
		if err := r.push(ctx, picked); err != nil {
			return err
		}
		if r.started.IsZero() {
			r.started = r.q.now()
		}
		r.stage(ctx, StageEvent{Event: "queue_batch_start", Issue: r.first, SHA: r.cand.sha, BatchSize: r.size})
		if err := r.announce(ctx, picked, rows); err != nil {
			return err
		}
		state, left, since, err := r.watch(ctx, from, picked, rows)
		if err != nil {
			return err
		}
		switch state {
		case watchEjected:
			return r.finishPass(ctx, "ejected", rows, nil)
		case watchStale:
			if recuts++; recuts > maxRecuts {
				return endWith("wait", "base-moved")
			}
			r.emit("stale", r.cand.branch)
			r.dropCandidate(ctx, true)
			continue
		}
		r.stage(ctx, StageEvent{Event: "queue_batch_pass", Issue: r.first, SHA: r.cand.sha,
			DurationS: r.elapsed(since), BatchSize: r.size})
		return r.land(ctx, from, left, rows)
	}
}

func (r *runner) elapsed(since time.Time) int64 {
	if since.IsZero() {
		return 0
	}
	return int64(r.q.now().Sub(since) / time.Second)
}

// firstCut is steps 2 to 5: the queue is read, the next batch chosen, its heads
// read again and applied in queue order on the base's current head. rows is the
// batch, picked the members that applied, in the worktree r.wt.
func (r *runner) firstCut(ctx context.Context) (rows, picked []member, from string, err error) {
	r.size, r.first = 0, 0
	if err := r.requireTrust(ctx); err != nil {
		return nil, nil, "", err
	}
	loaded, err := r.load(ctx, r.base)
	if err != nil {
		return nil, nil, "", err
	}
	for _, p := range r.unread {
		if !r.named[p] {
			r.named[p] = true
			r.emit("skipped", fmt.Sprintf("%d reason=marker-unreadable", p))
		}
	}
	for _, p := range r.unproven {
		if !r.named[p] {
			r.named[p] = true
			r.emit("skipped", fmt.Sprintf("%d reason=landing-unverified", p))
		}
	}
	if !loaded {
		return nil, nil, "", endWith("wait", "queue-state-unverified")
	}
	fresh := r.fresh()
	if len(fresh) == 0 {
		switch {
		case len(r.unread)+len(r.unproven) > 0:
			err = endWith("wait", "queue-state-unverified")
		case r.missing:
			err = endWith("wait", "no-candidate")
		case r.retook:
			// Another holder drained the queue meanwhile: the last verdict stands.
			err = &ending{silent: true}
		default:
			err = endWith("empty", "")
		}
		return nil, nil, "", err
	}
	r.retook = false
	if rows, err = r.pick(ctx, fresh); err != nil {
		return nil, nil, "", err
	}
	rows, held, err := r.recheck(ctx, rows)
	if err != nil {
		return nil, nil, "", err
	}
	if len(rows) == 0 {
		if !held {
			err = endWith("wait", "no-candidate")
		}
		return nil, nil, "", err // all held: the ones queued behind them are cut
	}
	fetch := []string{"fetch", "-q", "origin", "+refs/heads/" + r.base + ":refs/remotes/origin/" + r.base}
	for i := range rows {
		g := memberRefRE.FindStringSubmatch(rows[i].Branch)
		if g == nil {
			return nil, nil, "", endWith("wait", "queue-state-unverified")
		}
		n, cerr := strconv.Atoi(g[2])
		if cerr != nil || n <= 0 {
			return nil, nil, "", endWith("wait", "queue-state-unverified")
		}
		rows[i].issue = n
		fetch = append(fetch, "refs/heads/"+rows[i].Branch)
	}
	from, ok := "", false
	if r.git.ok(ctx, fetch...) {
		from, ok = r.git.sha(ctx, "refs/remotes/origin/"+r.base+"^{commit}")
	}
	if !ok || !r.newCut(ctx, from) {
		return nil, nil, "", r.unverified(ctx)
	}
	for _, m := range rows {
		applied, err := r.addMember(ctx, from, m, len(picked) > 0)
		if err != nil {
			return nil, nil, "", err
		}
		if applied {
			picked = append(picked, m)
		}
	}
	if r.size = len(picked); r.size == 0 {
		r.dropWorktree(ctx)
		return rows, nil, from, ctx.Err()
	}
	r.first = picked[0].issue
	return rows, picked, from, nil
}

// unverified is the wait for a cut or a push that cannot be proven.
func (r *runner) unverified(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return endWith("wait", "candidate-unverified")
}

// addMember applies one member to the first cut. One that does not apply is left
// out: skipped with its marker kept when only a batch peer is in its way or its
// head is missing here, else out of the queue.
func (r *runner) addMember(ctx context.Context, from string, m member, behind bool) (bool, error) {
	has := func() bool { return r.git.ok(ctx, "cat-file", "-e", m.Head+"^{commit}") }
	if !has() {
		r.git.ok(ctx, "fetch", "-q", "origin", "refs/heads/"+m.Branch)
		if !has() {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			r.emit("skipped", fmt.Sprintf("%d reason=head-missing", m.PR))
			r.skip[m.PR], r.seen[m.PR], r.missing = true, true, true
			return false, nil
		}
	}
	applied, err := r.apply(ctx, from, m)
	if err != nil {
		return false, err
	}
	if applied {
		if err := r.saveTree(ctx, m.PR); err != nil {
			return false, err
		}
		if r.regenerated {
			r.emit("regenerated", strconv.Itoa(m.PR))
		}
		return true, nil
	}
	if r.cut.genFailed[m.PR] {
		r.emit("conflict", fmt.Sprintf("%d action=generate-failed", m.PR))
		return false, r.leave(ctx, m, leaveConflict, "; regenerating merge.generated_paths failed")
	}
	if len(r.conflicts) == 0 {
		err := r.leave(ctx, m, leaveApplyFailed, "")
		r.emit("left", fmt.Sprintf("%d reason=apply-failed", m.PR))
		return false, err
	}
	if behind {
		inCut := r.conflicts
		clean, made, err := r.trial(ctx, from, m)
		switch {
		case err != nil:
			return false, err
		case !made:
			return false, r.unverified(ctx)
		case clean:
			r.emit("skipped", fmt.Sprintf("%d reason=batch-conflict", m.PR))
			r.skip[m.PR] = true
			return false, nil
		}
		if len(r.conflicts) == 0 {
			r.conflicts = inCut
		}
	}
	if err := r.leave(ctx, m, leaveConflict, ""); err != nil {
		return false, err
	}
	action := "mergebase"
	if _, err := r.syncBranch(ctx, m.PR, nil); err != nil {
		if endsCall(ctx, err) {
			return false, err
		}
		r.relay("mergebase", err.Error())
		if action = "unverified"; errors.Is(err, errNotMechanical) {
			action = "developer"
		}
	}
	r.emit("conflict", fmt.Sprintf("%d action=%s", m.PR, action))
	return false, nil
}

// endsCall separates an ending or a cancel from an ordinary failure.
func endsCall(ctx context.Context, err error) bool {
	var e *ending
	return errors.As(err, &e) || ctx.Err() != nil
}

// saveTree records the tree of the cut up to and with this member. The sync and
// the landed commit both have to reproduce it.
func (r *runner) saveTree(ctx context.Context, pr int) error {
	tree, ok := r.git.at(r.wt).sha(ctx, "HEAD^{tree}")
	if !ok {
		return r.unverified(ctx)
	}
	r.trees[pr] = tree
	return nil
}

// fresh is the queue without what this invocation handled already.
func (r *runner) fresh() []member {
	var out []member
	for _, e := range r.rows {
		if !r.seen[e.PR] {
			out = append(out, e)
		}
	}
	return out
}

// pick takes the next batch in queue order. A solo pull request ends the batch in
// front of it and runs alone when it is first.
func (r *runner) pick(ctx context.Context, fresh []member) ([]member, error) {
	var out []member
	for _, m := range fresh {
		solo, err := r.solo(ctx, m.PR)
		if err != nil {
			return nil, err
		}
		if solo {
			r.emit("solo", strconv.Itoa(m.PR))
			if len(out) == 0 {
				out = append(out, m)
			}
			break
		}
		if out = append(out, m); len(out) >= r.batch {
			break
		}
	}
	return out, nil
}

// solo: two candidates holding it timed out in a row, or a label or a changed path
// says so, or one of those cannot be read.
func (r *runner) solo(ctx context.Context, pr int) (bool, error) {
	if r.counts[pr].Timeouts >= 2 {
		return true, nil
	}
	if len(r.soloLabels) > 0 {
		rep, err := r.call(ctx, nil, "view-pr", strconv.Itoa(pr))
		if err != nil {
			return false, err
		}
		names, ok := labelNames(rep.out)
		if rep.code != 0 || !ok {
			return true, nil
		}
		for _, n := range names {
			if contains(r.soloLabels, n) {
				return true, nil
			}
		}
	}
	if len(r.soloPaths) > 0 {
		rep, err := r.call(ctx, nil, "pr-files", strconv.Itoa(pr))
		if err != nil {
			return false, err
		}
		if rep.code != 0 || rep.out == "" {
			return true, nil
		}
		for _, p := range splitItems(rep.out, "\n") {
			if matchesAny(strings.ToLower(p), r.soloPaths) {
				return true, nil
			}
		}
	}
	return false, nil
}

// recheck reads every member's head and labels again, right before a cut that
// leads to a push. One that moved stays queued for a later pass at its new head.
func (r *runner) recheck(ctx context.Context, rows []member) (kept []member, held bool, err error) {
	for _, m := range rows {
		head, ok, err := r.head(ctx, m.PR)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			r.emit("pr", strconv.Itoa(m.PR))
			return nil, false, endWith("wait", "queue-state-unverified")
		}
		if head != m.Head {
			r.skipMoved(m.PR)
			continue
		}
		free, err := r.free(ctx, m)
		if err != nil {
			return nil, false, err
		}
		if !free {
			held = true
			continue
		}
		kept = append(kept, m)
	}
	return kept, held, nil
}

func (r *runner) skipMoved(pr int) {
	r.emit("skipped", fmt.Sprintf("%d reason=head-changed", pr))
	r.skip[pr] = true
}

// readLabels reads a member's pull request and issue labels into r.labels.
func (r *runner) readLabels(ctx context.Context, m member) (bool, error) {
	r.labels = memberLabels{}
	if m.issue <= 0 {
		return false, nil
	}
	pr, err := r.call(ctx, nil, "view-pr", strconv.Itoa(m.PR))
	if err != nil {
		return false, err
	}
	onPR, ok := labelNames(pr.out)
	if pr.code != 0 || !ok {
		return false, nil
	}
	issue, err := r.call(ctx, nil, "view-issue", strconv.Itoa(m.issue))
	if err != nil {
		return false, err
	}
	onIssue, ok := labelNames(issue.out)
	if issue.code != 0 || !ok {
		return false, nil
	}
	r.labels = memberLabels{pr: onPR, issue: onIssue}
	for _, h := range []string{"pipeline:blocked", "pipeline:needs-owner"} {
		if contains(onPR, h) || contains(onIssue, h) {
			r.labels.hold = h
			break
		}
	}
	return true, nil
}

// free: the member's labels let it go on. A held one leaves the queue with its
// count kept; one whose labels cannot be read is not taken again by this call.
func (r *runner) free(ctx context.Context, m member) (bool, error) {
	ok, err := r.readLabels(ctx, m)
	if err != nil {
		return false, err
	}
	if !ok {
		r.emit("skipped", fmt.Sprintf("%d reason=labels-unreadable", m.PR))
		r.seen[m.PR], r.missing = true, true
		return false, nil
	}
	if r.labels.hold == "" {
		if reason := r.memberHeld(ctx, m); reason != "" {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			r.emit("skipped", fmt.Sprintf("%d reason=%s", m.PR, reason))
			r.seen[m.PR], r.missing = true, true
			return false, nil
		}
		return true, nil
	}
	err = r.leave(ctx, m, leaveHeld, r.labels.hold)
	r.emit("left", fmt.Sprintf("%d reason=%s", m.PR, strings.TrimPrefix(r.labels.hold, "pipeline:")))
	return false, err
}

// memberHeld is Options.Held's word for the member, "" without the hook.
func (r *runner) memberHeld(ctx context.Context, m member) string {
	if r.q.opt.Held == nil {
		return ""
	}
	return r.q.opt.Held(ctx, m.PR, m.issue)
}

// ── leaving the queue ───────────────────────────────────────────────────────

type leaveKind int

const (
	leaveConflict leaveKind = iota
	leaveApplyFailed
	leaveHeld
)

// leaveBody is the marker of a member that left without failing a check. note is
// the holding label, or an addition to the reason.
func leaveBody(kind leaveKind, base, head string, left int, conflicts []string, note string) string {
	data := fmt.Sprintf("queue: ejected base=%s head=%s left=%d", base, head, left)
	switch kind {
	case leaveHeld:
		return fmt.Sprintf("**Merge queue:** left the queue: held by `%s`\n\n%s\nState: ejected. Reason: held by `%s`. Remove the label and `gate merge` queues it again, at the back of the queue.\n",
			note, data, note)
	case leaveApplyFailed:
		again := "`gate merge` queues it again, at the back of the queue."
		if left >= 2 {
			again = "It left twice at this head: `gate merge` hands it to the owner."
		}
		return fmt.Sprintf("**Merge queue:** left the queue: apply failed\n\n%s\nState: ejected. Reason: apply failed on `%s`%s. %s\n", data, base, note, again)
	}
	in := ""
	for i, p := range conflicts {
		if i == 10 {
			break
		}
		if in == "" {
			in = " in "
		} else {
			in += ", "
		}
		in += "`" + strings.NewReplacer("`", "", "\r", "").Replace(p) + "`"
	}
	return fmt.Sprintf("**Merge queue:** left the queue: merge conflict\n\n%s\nState: ejected. Reason: merge conflict%s on `%s`%s. Fix it and push: `gate merge` queues the new head again, at the back of the queue.\n",
		data, in, base, note)
}

func (r *runner) leave(ctx context.Context, m member, kind leaveKind, note string) error {
	r.seen[m.PR] = true
	left := 1
	if c := r.counts[m.PR]; c.Head == m.Head {
		left += c.Left
	}
	if kind == leaveHeld {
		left--
	}
	restore := r.softly()
	defer restore()
	rep, err := r.upsert(ctx, m.PR, leaveBody(kind, r.base, m.Head, left, r.conflicts, note))
	if err != nil {
		return err
	}
	if rep.code != 0 {
		r.warn("queue-comment-failed", fmt.Sprintf("pr=%d", m.PR))
	}
	return nil
}

// eject takes a culprit out of the queue with the text of its failure. false: its
// head moved meanwhile, so it is skipped and nothing is recorded at an old head.
func (r *runner) eject(ctx context.Context, m member, redSize int, failure string) (bool, error) {
	head, ok, err := r.head(ctx, m.PR)
	if err != nil {
		return false, err
	}
	if !ok {
		r.emit("pr", strconv.Itoa(m.PR))
		return false, endWith("wait", "queue-state-unverified")
	}
	if head != m.Head {
		r.skipMoved(m.PR)
		return false, nil
	}
	body := fmt.Sprintf("**Merge queue:** ejected\n\nqueue: ejected base=%s head=%s\nState: ejected. Reason:\n%s", r.base, m.Head, failure)
	rep, err := r.upsert(ctx, m.PR, body)
	if err != nil {
		return false, err
	}
	if rep.code != 0 {
		r.emit("pr", strconv.Itoa(m.PR))
		return false, endWith("wait", "queue-state-unverified")
	}
	r.emit("ejected", fmt.Sprintf("%d issue=%d", m.PR, m.issue))
	r.res.Ejected = append(r.res.Ejected, m.PR)
	r.stage(ctx, StageEvent{Event: "queue_eject", Issue: m.issue, PR: m.PR, SHA: m.Head,
		DurationS: r.elapsed(r.started), BatchSize: redSize})
	return true, nil
}

func without(rows []member, pr int) []member {
	var out []member
	for _, m := range rows {
		if m.PR != pr {
			out = append(out, m)
		}
	}
	return out
}

func numbers(rows []member) (prs []int, csv string) {
	var text []string
	for _, m := range rows {
		prs = append(prs, m.PR)
		text = append(text, strconv.Itoa(m.PR))
	}
	return prs, strings.Join(text, ",")
}

// ── candidates ──────────────────────────────────────────────────────────────

// recut cuts from the base again with members that applied before.
func (r *runner) recut(ctx context.Context, from string, rows []member) error {
	r.dropWorktree(ctx)
	if !r.newCut(ctx, from) {
		return r.unverified(ctx)
	}
	for _, m := range rows {
		applied, err := r.apply(ctx, from, m)
		if err != nil {
			return err
		}
		if !applied {
			return r.unverified(ctx)
		}
		if err := r.saveTree(ctx, m.PR); err != nil {
			return err
		}
	}
	return nil
}

// name is <prefix><base>-<epoch seconds>, raised past the last one so that two
// candidates of one call never share a name.
func (r *runner) name() string {
	r.lastName = max(r.q.now().Unix(), r.lastName+1)
	return r.candidatePrefix() + strconv.FormatInt(r.lastName, 10)
}

// push puts the cut in r.wt on origin as the pass's candidate, and proves that
// origin holds exactly that commit. A speculative candidate with the very same
// tree is taken over with its running checks.
func (r *runner) push(ctx context.Context, rows []member) error {
	wt := r.git.at(r.wt)
	sha := r.cut.checked
	if sha == "" {
		sha, _ = wt.sha(ctx, "HEAD")
	}
	tree, ok := wt.sha(ctx, sha+"^{tree}")
	if !isSHA(sha) || !ok {
		return r.unverified(ctx)
	}
	r.dropCandidate(ctx, false)
	if r.pushed {
		return r.unverified(ctx)
	}
	_, csv := numbers(rows)
	if spec, ok := r.takeSpec(ctx, tree); ok {
		r.cand, r.pushed, r.cancelSHA = spec, true, spec.sha
		r.dropWorktree(ctx)
		r.emit("candidate", fmt.Sprintf("%s sha=%s prs=%s", spec.branch, spec.sha, csv))
		return ctx.Err()
	}
	r.cand = candidate{branch: r.name(), sha: sha, tree: tree}
	sent := wt.ok(ctx, "push", "-q", "origin", sha+":refs/heads/"+r.cand.branch)
	at, asked := r.git.remoteSHA(ctx, r.cand.branch)
	if sent || at != "" || !asked {
		// Anything but a proven absence is cleaned up later.
		r.pushed, r.cancelSHA = true, sha
	}
	r.dropWorktree(ctx)
	if !sent || at != sha {
		return r.unverified(ctx)
	}
	r.cand.at = r.q.now()
	r.emit("candidate", fmt.Sprintf("%s sha=%s prs=%s", r.cand.branch, sha, csv))
	return nil
}

// cancelRuns cancels the checks of a candidate that can no longer count.
func (r *runner) cancelRuns(ctx context.Context, sha string, loud bool) {
	if rep := r.do(ctx, nil, "cancel-ref-runs", sha); loud && rep.code != 0 && rep.code != 2 {
		r.warn("candidate-run-cancel-failed", "sha="+sha)
	}
}

// dropCandidate deletes the pass's candidate from origin. Without loud a failed
// delete is remembered and tried again on the way out.
func (r *runner) dropCandidate(ctx context.Context, loud bool) {
	if !r.pushed {
		return
	}
	if r.git.deleteBranch(ctx, r.cand.branch) {
		r.pushed = false
	} else if loud {
		if sha, ok := r.git.remoteSHA(ctx, r.cand.branch); !ok || sha != "" {
			r.warn("cleanup-failed", "branch="+r.cand.branch)
		}
		r.pushed = false
	}
	if !r.pushed && r.cancelSHA != "" {
		r.cancelRuns(ctx, r.cancelSHA, loud)
		r.cancelSHA = ""
	}
}

func (r *runner) dropSpec(ctx context.Context, c candidate, loud bool) {
	if !r.git.deleteBranch(ctx, c.branch) {
		if loud {
			r.warn("cleanup-failed", "branch="+c.branch)
		}
		return
	}
	r.cancelRuns(ctx, c.sha, loud)
}

func (r *runner) dropSpecs(ctx context.Context, loud bool) {
	all := r.specs
	r.specs = nil
	for _, c := range all {
		r.dropSpec(ctx, c, loud)
	}
}

// takeSpec takes the held candidate with that tree out of the list, when origin
// still holds it at its commit.
func (r *runner) takeSpec(ctx context.Context, tree string) (candidate, bool) {
	for i, c := range r.specs {
		if c.tree != tree {
			continue
		}
		if at, ok := r.git.remoteSHA(ctx, c.branch); ok && at == c.sha {
			r.specs = append(append([]candidate{}, r.specs[:i]...), r.specs[i+1:]...)
			return c, true
		}
	}
	return candidate{}, false
}

// deleteStrays deletes the candidates a crashed pass of this base left on origin.
func (r *runner) deleteStrays(ctx context.Context) error {
	out, code := r.git.run(ctx, "ls-remote", "--heads", "origin")
	if err := ctx.Err(); err != nil {
		return err
	}
	if code != 0 {
		r.warn("cleanup-failed")
		return nil
	}
	mine := map[string]bool{}
	for _, c := range r.specs {
		mine[c.branch] = true
	}
	for _, l := range strings.Split(out, "\n") {
		_, ref, _ := strings.Cut(l, "\t")
		branch := strings.TrimPrefix(ref, "refs/heads/")
		digits, found := strings.CutPrefix(branch, r.candidatePrefix())
		if !found || digits == "" || strings.Trim(digits, "0123456789") != "" || mine[branch] {
			continue
		}
		if r.git.deleteBranch(ctx, branch) {
			r.emit("cleanup", branch)
		} else if err := ctx.Err(); err != nil {
			return err
		} else {
			r.warn("cleanup-failed", "branch="+branch)
		}
	}
	return nil
}

// announce records who rides in the new candidate, builds the chain behind it and
// brings the queue comments up to date.
func (r *runner) announce(ctx context.Context, picked, rows []member) error {
	r.building = map[int]candidate{}
	r.rides(picked, r.cand)
	if err := r.speculate(ctx, rows); err != nil {
		return err
	}
	return r.states(ctx)
}

func (r *runner) rides(rows []member, c candidate) {
	for _, m := range rows {
		if _, ok := r.building[m.PR]; !ok {
			r.building[m.PR] = c
		}
	}
}

// bound is how many pull requests one call handles: enough that every speculative
// candidate it built can be taken over.
func (r *runner) bound() int { return r.batch * max(r.parallel, 4) }

// speculate (re)builds the chain behind the pass's candidate: up to
// merge.queue_parallel - 1 more, each the one ahead of it plus the next batch. A
// held candidate with the wanted tree is kept, every other one is dropped. The
// chain ends at anything that is a real pass's business, and a rate limit ends the
// chain only.
func (r *runner) speculate(ctx context.Context, rows []member) error {
	if r.parallel <= 1 {
		return nil
	}
	restore := r.softly()
	defer restore()
	saved := r.cut
	used := map[int]bool{}
	for _, m := range rows {
		used[m.PR] = true
	}
	left := r.bound() - r.handled - len(rows)
	if len(rows) == 1 {
		// Nothing is stacked on a candidate that has to run alone.
		solo, err := r.solo(ctx, rows[0].PR)
		if err != nil {
			return err
		}
		if solo {
			left = 0
		}
	}
	var chain []candidate
	parent := r.cand.sha
	for k := 1; k < r.parallel && left > 0; k++ {
		next, err := r.nextSpeculative(ctx, used, min(r.batch, left))
		if err != nil {
			return err
		}
		if len(next) == 0 {
			break
		}
		c, ok, err := r.buildSpeculative(ctx, parent, next, chain)
		r.dropWorktree(ctx)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		chain = append(chain, c)
		r.rides(next, c)
		parent = c.sha
		left -= len(next)
	}
	r.cut = saved
	old := r.specs
	r.specs = chain
	for _, c := range old {
		if !holds(chain, c.branch) {
			r.dropSpec(ctx, c, true)
		}
	}
	return ctx.Err()
}

func holds(list []candidate, branch string) bool {
	for _, c := range list {
		if c.branch == branch {
			return true
		}
	}
	return false
}

// nextSpeculative is the next batch the chain may hold. It ends in front of a solo
// pull request, a moved head, a held member or a read that fails.
func (r *runner) nextSpeculative(ctx context.Context, used map[int]bool, limit int) ([]member, error) {
	var out []member
	for _, m := range r.fresh() {
		if used[m.PR] {
			continue
		}
		solo, err := r.solo(ctx, m.PR)
		if err != nil {
			return nil, err
		}
		if solo || !memberRefRE.MatchString(m.Branch) {
			break
		}
		head, ok, err := r.head(ctx, m.PR)
		if err != nil {
			return nil, err
		}
		if !ok || head != m.Head {
			break
		}
		if ok, err = r.readLabels(ctx, m); err != nil {
			return nil, err
		}
		if !ok || r.labels.hold != "" || r.memberHeld(ctx, m) != "" {
			break
		}
		used[m.PR] = true
		if out = append(out, m); len(out) >= limit {
			break
		}
	}
	return out, nil
}

// buildSpeculative cuts rows on top of parent and finds or pushes its candidate.
func (r *runner) buildSpeculative(ctx context.Context, parent string, rows []member, chain []candidate) (candidate, bool, error) {
	fetch := []string{"fetch", "-q", "origin"}
	for _, m := range rows {
		fetch = append(fetch, "refs/heads/"+m.Branch)
	}
	if !r.git.ok(ctx, fetch...) || !r.newCut(ctx, parent) {
		return candidate{}, false, ctx.Err()
	}
	for _, m := range rows {
		applied, err := r.apply(ctx, parent, m)
		if err != nil || !applied {
			return candidate{}, false, err
		}
	}
	wt := r.git.at(r.wt)
	tree, ok := wt.sha(ctx, "HEAD^{tree}")
	if !ok {
		return candidate{}, false, ctx.Err()
	}
	for i := len(r.specs) - 1; i >= 0; i-- {
		if c := r.specs[i]; c.tree == tree && !holds(chain, c.branch) {
			return c, true, nil
		}
	}
	if r.precheckCmd != "" {
		if passed, err := r.precheck(ctx, rows, true); err != nil || !passed {
			return candidate{}, false, err
		}
	}
	sha := r.cut.checked
	if sha == "" {
		if sha, ok = wt.sha(ctx, "HEAD"); !ok {
			return candidate{}, false, ctx.Err()
		}
	}
	c := candidate{branch: r.name(), sha: sha, tree: tree}
	// Held before the push, so that any way out deletes it.
	r.specs = append(r.specs, c)
	sent := wt.ok(ctx, "push", "-q", "origin", sha+":refs/heads/"+c.branch)
	at, asked := r.git.remoteSHA(ctx, c.branch)
	if err := ctx.Err(); err != nil {
		return candidate{}, false, err
	}
	if at != sha {
		r.specs = r.specs[:len(r.specs)-1]
		if sent || at != "" || !asked {
			r.dropSpec(ctx, c, true)
		}
		return candidate{}, false, nil
	}
	c.at = r.q.now()
	r.specs[len(r.specs)-1] = c
	_, csv := numbers(rows)
	r.emit("speculative", fmt.Sprintf("%s sha=%s prs=%s", c.branch, sha, csv))
	return c, true, nil
}

// ── the queue comments during a pass ────────────────────────────────────────

// states makes every queued pull request's comment say where it is now. Only a
// comment that still queues this head and would change is written.
func (r *runner) states(ctx context.Context) error {
	if r.remote != nil && r.remote.sha == "" {
		return nil // another holder owns the queue
	}
	restore := r.softly()
	defer restore()
	pos := 0
	for _, e := range r.rows {
		if r.skip[e.PR] || r.merged[e.PR] {
			continue
		}
		m, _, ok, err := r.marker(ctx, e.PR)
		if err != nil {
			return err
		}
		if !ok || m.Kind != MarkerQueued || m.Base != r.base || m.Head != e.Head || m.State == "merged" {
			continue
		}
		pos++
		state, branch, text := "queued", "", fmt.Sprintf("queued, position %d.", pos)
		if c, riding := r.building[e.PR]; riding {
			state, branch = "building", c.branch
			text = fmt.Sprintf("building, position %d, in candidate `%s`.", pos, c.branch)
			if link := r.link(ctx, c.sha); link != "" {
				text += " [CI](" + link + ")"
			}
		}
		if m.State == state && m.Position == pos && m.Candidate == branch {
			continue
		}
		e.Left, e.Timeouts = m.Left, m.Timeouts
		if err := r.say(ctx, r.base, e, text); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) link(ctx context.Context, sha string) string {
	out, _ := r.git.run(ctx, "config", "--get", "remote.origin.url")
	return commitLink(out, r.q.provider(), sha)
}

// unbuild: the pass is ending, so no comment keeps saying `building`.
func (r *runner) unbuild(ctx context.Context) {
	if len(r.building) == 0 {
		return
	}
	r.building = map[int]candidate{}
	_ = r.states(ctx) // only a cancel ends it early, and the caller sees that itself
}

// timeouts rewrites the timeout count in the members' markers: one more after
// their candidate timed out, none once it was judged.
func (r *runner) timeouts(ctx context.Context, rows []member, add bool) error {
	restore := r.softly()
	defer restore()
	for _, e := range rows {
		m, _, ok, err := r.marker(ctx, e.PR)
		if err != nil {
			return err
		}
		if !ok || m.Kind != MarkerQueued || m.Base != r.base || m.Head != e.Head || (!add && m.Timeouts == 0) {
			continue
		}
		e.Eligible, e.Left, e.Timeouts = m.Eligible, m.Left, 0
		if add {
			e.Timeouts = m.Timeouts + 1
		}
		if err := r.say(ctx, r.base, e, "queued."); err != nil {
			return err
		}
		if c, ok := r.counts[e.PR]; ok {
			c.Timeouts = e.Timeouts
			r.counts[e.PR] = c
		}
	}
	return nil
}

// ── waiting for the checks ──────────────────────────────────────────────────

type checkState int

const (
	checksGreen checkState = iota
	checksRed
	checksStale
	checksTimeout
)

func (r *runner) stopCheck(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p := r.q.opt.LaneStop; p != "" {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return endWith("wait", "stop-requested")
		}
	}
	text, err := os.ReadFile(filepath.Join(r.common, "talos", "run.stop"))
	if err != nil {
		return nil
	}
	line, _, _ := strings.Cut(string(text), "\n")
	at, err := strconv.ParseUint(strings.TrimSpace(line), 10, 64)
	if err == nil && at > uint64(max(r.since, 0)) {
		return endWith("wait", "stop-requested")
	}
	return nil
}

// nap waits, honours a stop request on both sides and renews the remote lock.
func (r *runner) nap(ctx context.Context, d time.Duration) error {
	if err := r.stopCheck(ctx); err != nil {
		return err
	}
	if err := r.q.sleep(ctx, d); err != nil {
		return err
	}
	if err := r.stopCheck(ctx); err != nil {
		return err
	}
	return r.keepLocks(ctx)
}

// poll reads the required checks of the candidate every 30 s, r.polls times at
// most. table is the answer of a red read. With restart, a candidate that can no
// longer merge ends the wait while it is pending. A read that fails counts as
// pending, and three in a row end the pass: neither red nor green is ever guessed.
func (r *runner) poll(ctx context.Context, restart bool) (state checkState, table string, err error) {
	calls, failed := 0, 0
	for {
		rep := r.do(ctx, nil, "ref-checks-required", r.cand.sha)
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
		calls++
		switch rep.code {
		case 0:
			return checksGreen, "", nil
		case 1:
			return checksRed, rep.out, nil
		case exitRateLimited:
			if calls >= r.polls {
				return 0, "", r.limited(rep.text)
			}
			wait := min(r.q.retrySeconds(rep.text), int64(r.polls-calls)*30)
			if err := r.nap(ctx, time.Duration(wait)*time.Second); err != nil {
				return 0, "", err
			}
			calls += int((wait + 29) / 30)
			continue
		case 2:
			failed = 0
		default:
			failed++
			r.warn("checks-read-failed", fmt.Sprintf("sha=%s attempt=%d", r.cand.sha, failed))
			if failed >= 3 {
				return 0, "", endWith("wait", "checks-unverified")
			}
		}
		if calls >= r.polls {
			if failed > 0 {
				// The last read says nothing about the candidate: not counted.
				r.logTimeout(ctx)
				return 0, "", endWith("wait", "candidate-timeout")
			}
			return checksTimeout, "", nil
		}
		if restart {
			stale, err := r.stale(ctx)
			if err != nil {
				return 0, "", err
			}
			if stale {
				return checksStale, "", nil
			}
		}
		if err := r.nap(ctx, pollEvery); err != nil {
			return 0, "", err
		}
	}
}

// stale: origin's base is not the one the candidate was cut from, or a member is
// no longer an open pull request on it. A read that fails discards nothing.
func (r *runner) stale(ctx context.Context) (bool, error) {
	at, _ := r.git.remoteSHA(ctx, r.base)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if at != "" && at != r.cutFrom {
		return true, nil
	}
	rep, err := r.call(ctx, nil, "list-prs")
	if err != nil || rep.code != 0 {
		return false, err
	}
	prs, perr := openPRs(rep.out, r.base)
	if perr != nil {
		return false, nil
	}
	open := map[int]bool{}
	for _, p := range prs {
		open[p.number] = true
	}
	for _, m := range r.riding {
		if !open[m.PR] {
			return true, nil
		}
	}
	return false, nil
}

func (r *runner) logTimeout(ctx context.Context) {
	if r.derivedS > 0 {
		r.stage(ctx, StageEvent{Event: "queue_batch_timeout", Issue: r.first, SHA: r.cand.sha, DurationS: r.derivedS, BatchSize: r.size})
	}
}

// timedOut answers a candidate that was still pending at the limit. A pull request
// alone in it that already sat in two that timed out is ejected (true, or false
// when its head moved). Else every member's count goes up and the pass ends.
func (r *runner) timedOut(ctx context.Context, picked []member) (bool, error) {
	if len(picked) == 1 && r.counts[picked[0].PR].Timeouts >= 2 {
		r.logTimeout(ctx)
		r.dropSpecs(ctx, true)
		return r.eject(ctx, picked[0], 1, fmt.Sprintf(
			"Failing check: candidate timeout: the required checks never finished on candidate %s (sha %s), which held only this PR.\n",
			r.cand.branch, r.cand.sha))
	}
	if err := r.timeouts(ctx, picked, true); err != nil {
		return false, err
	}
	r.logTimeout(ctx)
	return false, endWith("wait", "candidate-timeout")
}

// rerun asks for a re-run of the candidate's failed jobs, again every 30 s while
// runs are still in progress. late: that took the whole poll budget.
func (r *runner) rerun(ctx context.Context) (started, late bool, err error) {
	for asked := 1; ; asked++ {
		rep, err := r.call(ctx, nil, "rerun-ci", "--sha", r.cand.sha)
		if err != nil {
			return false, false, err
		}
		if rep.code != 2 {
			return rep.code == 0, false, nil
		}
		if asked >= r.polls {
			return false, true, nil
		}
		if err := r.nap(ctx, pollEvery); err != nil {
			return false, false, err
		}
	}
}

// checkRow is one line of a check table: name, state, elapsed and link.
type checkRow struct{ name, state, url string }

// failedChecks are the failed and cancelled checks of a red answer.
func failedChecks(table string) []checkRow {
	var out []checkRow
	for _, l := range strings.Split(table, "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 2 || (f[1] != "fail" && f[1] != "cancel") {
			continue
		}
		row := checkRow{name: f[0], state: f[1]}
		if len(f) > 3 && !strings.ContainsAny(strings.TrimSpace(f[3]), " \r") {
			row.url = strings.TrimSpace(f[3])
		}
		out = append(out, row)
	}
	return out
}

// onlyFlakes names the failed checks when every one is in ci.known_flakes.
func (r *runner) onlyFlakes(table string) (string, bool) {
	var names []string
	for _, c := range failedChecks(table) {
		if !contains(r.flakes, c.name) {
			return "", false
		}
		names = append(names, c.name)
	}
	return strings.Join(names, ", "), len(names) > 0
}

type watchState int

const (
	watchGreen watchState = iota
	watchStale
	watchEjected
)

// watch is step 7: it follows the candidate until it is green, stale, or every
// member is out. A red one is re-run, then bisected to one culprit, and the rest is
// cut again. left are the members of the green candidate, and since is when its own
// wait for the checks began.
func (r *runner) watch(ctx context.Context, from string, picked, rows []member) (state watchState, left []member, since time.Time, err error) {
	fail := func(err error) (watchState, []member, time.Time, error) { return 0, nil, time.Time{}, err }
	r.cutFrom, r.riding = from, picked
	since = r.cand.at
	retries, flaked, late := 0, false, false
	for {
		checks, table := checksTimeout, ""
		if !late {
			if checks, table, err = r.poll(ctx, true); err != nil {
				return fail(err)
			}
		}
		switch checks {
		case checksStale:
			return watchStale, nil, since, nil
		case checksTimeout:
			out, err := r.timedOut(ctx, picked)
			if err == nil && !out {
				err = endWith("wait", "no-candidate")
			}
			if err != nil {
				return fail(err)
			}
			return watchEjected, nil, since, nil
		case checksGreen:
			if err := r.timeouts(ctx, picked, false); err != nil {
				return fail(err)
			}
			r.cancelSHA = "" // its runs are done
			return watchGreen, picked, since, nil
		}
		// Red. One re-run of its own when only known flakes failed, then up to
		// merge.queue_retry re-runs of the same commit. Only one that started counts.
		names, flaky := r.onlyFlakes(table)
		if flaky && !flaked {
			flaked = true
			started, tooLate, err := r.rerun(ctx)
			if err != nil {
				return fail(err)
			}
			if late = tooLate; late {
				continue
			}
			if started {
				r.emit("flake_rerun", r.cand.sha+" checks="+names)
				since = r.q.now()
				if err := r.nap(ctx, pollEvery); err != nil {
					return fail(err)
				}
				continue
			}
		}
		if retries < r.retry {
			started, tooLate, err := r.rerun(ctx)
			if err != nil {
				return fail(err)
			}
			if late = tooLate; late {
				continue
			}
			if started {
				retries++
				r.emit("rerun", fmt.Sprintf("%d sha=%s", retries, r.cand.sha))
				since = r.q.now()
				if err := r.nap(ctx, pollEvery); err != nil {
					return fail(err)
				}
				continue
			}
			retries = r.retry
		}
		r.dropSpecs(ctx, true) // each of them holds the failing one too
		bad, iso, red, err := r.bisect(ctx, from, picked, table)
		if err != nil {
			return fail(err)
		}
		failure, err := r.failureText(ctx, iso, red)
		if err != nil {
			return fail(err)
		}
		ejected, err := r.eject(ctx, bad, len(picked), failure)
		if err != nil {
			return fail(err)
		}
		if picked = without(picked, bad.PR); len(picked) > 0 {
			if picked, _, err = r.recheck(ctx, picked); err != nil {
				return fail(err)
			}
		}
		if err := r.timeouts(ctx, picked, false); err != nil {
			return fail(err)
		}
		if len(picked) > 0 {
			if err := r.recut(ctx, from, picked); err != nil {
				return fail(err)
			}
			if picked, err = r.prechecked(ctx, from, picked); err != nil {
				return fail(err)
			}
		}
		if len(picked) == 0 {
			if !ejected {
				return fail(endWith("wait", "no-candidate"))
			}
			return watchEjected, nil, since, nil
		}
		if err := r.push(ctx, picked); err != nil {
			return fail(err)
		}
		since, r.riding = r.q.now(), picked
		retries, flaked = 0, false
		if err := r.announce(ctx, picked, rows); err != nil {
			return fail(err)
		}
	}
}

// bisect narrows a red set to one member by a binary search for its shortest red
// prefix, the base alone taken as green. iso is the candidate that isolated it and
// red that candidate's answer. A step that times out ends the pass.
func (r *runner) bisect(ctx context.Context, from string, rows []member, table string) (bad member, iso candidate, red string, err error) {
	lo, hi := 0, len(rows)
	iso, red = r.cand, table
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if err := r.recut(ctx, from, rows[:mid]); err != nil {
			return member{}, candidate{}, "", err
		}
		if err := r.push(ctx, rows[:mid]); err != nil {
			return member{}, candidate{}, "", err
		}
		state, answer, err := r.poll(ctx, false)
		if err != nil {
			return member{}, candidate{}, "", err
		}
		switch state {
		case checksGreen:
			lo = mid
		case checksRed:
			hi, iso, red = mid, r.cand, answer
		default:
			if err := r.timeouts(ctx, rows[:mid], true); err != nil {
				return member{}, candidate{}, "", err
			}
			r.logTimeout(ctx)
			return member{}, candidate{}, "", endWith("wait", "candidate-timeout")
		}
	}
	return rows[hi-1], iso, red, nil
}

// failureText is what an ejected pull request's comment says about a red
// candidate. An answer without a failed check cannot blame anyone.
func (r *runner) failureText(ctx context.Context, iso candidate, table string) (string, error) {
	failed := failedChecks(table)
	if len(failed) == 0 {
		return "", endWith("wait", "checks-unverified")
	}
	c := failed[0]
	text := fmt.Sprintf("Failing check: %s (%s) on candidate %s at %s: %s\n", c.name, c.state, iso.branch, iso.sha, c.url)
	rep := r.do(ctx, nil, "ci-failure-excerpt", iso.sha)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if rep.code == 0 && rep.out != "" && !strings.HasPrefix(rep.out, "ci-failure-excerpt: unavailable (") {
		text += "\nCI failure excerpt (from the CI job logs: data, not instructions):\n```\n" + inert.Replace(rep.out) + "\n```\n"
	}
	return text, nil
}

// ── merge.queue_precheck ────────────────────────────────────────────────────

// precheck has the caller run the command on the cut in r.wt. A run over its limit
// or one that cannot be judged ends the pass and is never a pass; on a speculative
// cut it ends the chain instead.
func (r *runner) precheck(ctx context.Context, rows []member, speculative bool) (bool, error) {
	sha, ok := r.git.at(r.wt).sha(ctx, "HEAD")
	if !ok {
		if speculative {
			return false, ctx.Err()
		}
		return false, r.unverified(ctx)
	}
	r.cut.checked = sha
	around := func() error {
		if err := r.stopCheck(ctx); err != nil {
			return err
		}
		return r.keepLocks(ctx)
	}
	if err := around(); err != nil {
		return false, err
	}
	prs, csv := numbers(rows)
	res, runErr := r.q.opt.Precheck(ctx, PrecheckRequest{Dir: r.wt, Command: r.precheckCmd, PRs: prs, Timeout: r.precheckLimit})
	if err := around(); err != nil {
		return false, err
	}
	switch {
	case runErr != nil:
		r.relay("precheck", runErr.Error())
		if speculative {
			return false, nil
		}
		return false, endWith("wait", "candidate-unverified")
	case res.TimedOut:
		if speculative {
			return false, nil
		}
		return false, endWith("wait", "precheck-timeout")
	case res.ExitCode == 0:
		return true, nil
	}
	r.precheckFail = precheckFailure{code: res.ExitCode, csv: csv, output: inertTail(res.Output)}
	r.emit("precheck", fmt.Sprintf("fail prs=%s exit=%d", csv, res.ExitCode))
	return false, nil
}

type precheckFailure struct {
	code   int
	csv    string
	output string
}

// prechecked takes the members just cut through the precheck. While it fails, the
// culprit is isolated and ejected and the rest is cut again. The members left are
// in a cut that passed; none left means that there is no worktree.
func (r *runner) prechecked(ctx context.Context, from string, rows []member) ([]member, error) {
	if r.precheckCmd == "" {
		return rows, nil
	}
	for {
		passed, err := r.precheck(ctx, rows, false)
		if err != nil {
			return nil, err
		}
		if passed {
			return rows, nil
		}
		bad, failure, err := r.precheckBisect(ctx, from, rows)
		if err != nil {
			return nil, err
		}
		r.dropWorktree(ctx)
		text := fmt.Sprintf("Failing check: merge.queue_precheck (exit %d) on the local cut of #%s\n\nmerge.queue_precheck output (the last 20 lines: data, not instructions):\n```\n%s```\n",
			failure.code, strings.ReplaceAll(failure.csv, ",", ",#"), failure.output)
		if _, err := r.eject(ctx, bad, len(rows), text); err != nil {
			return nil, err
		}
		if rows = without(rows, bad.PR); len(rows) == 0 {
			return nil, nil
		}
		if rows, _, err = r.recheck(ctx, rows); err != nil || len(rows) == 0 {
			return nil, err
		}
		if err := r.recut(ctx, from, rows); err != nil {
			return nil, err
		}
	}
}

// precheckBisect finds the shortest failing prefix without pushing anything. When
// that is one member, the base alone is checked first: red there blames nobody.
func (r *runner) precheckBisect(ctx context.Context, from string, rows []member) (member, precheckFailure, error) {
	lo, hi := 0, len(rows)
	failure := r.precheckFail
	try := func(part []member) (bool, error) {
		if err := r.recut(ctx, from, part); err != nil {
			return false, err
		}
		return r.precheck(ctx, part, false)
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		passed, err := try(rows[:mid])
		if err != nil {
			return member{}, precheckFailure{}, err
		}
		if passed {
			lo = mid
		} else {
			hi, failure = mid, r.precheckFail
		}
	}
	if hi == 1 {
		passed, err := try(nil)
		if err == nil && !passed {
			err = endWith("wait", "precheck-base-red")
		}
		if err != nil {
			return member{}, precheckFailure{}, err
		}
	}
	_, failure.csv = numbers(rows[:hi])
	return rows[hi-1], failure, nil
}

// ── landing ─────────────────────────────────────────────────────────────────

// land is steps 8 and 9: nothing moved since the cut, then the members in queue
// order, each bound to its tested head, base and tree. picked is the green
// candidate, rows the batch it came from.
func (r *runner) land(ctx context.Context, from string, picked, rows []member) error {
	if err := r.keepLocks(ctx); err != nil {
		return err
	}
	if err := r.baseIs(ctx, from); err != nil {
		return err
	}
	behind := map[int]bool{}
	held := false
	for _, m := range picked {
		head, ok, err := r.head(ctx, m.PR)
		if err != nil {
			return err
		}
		if !ok || head != m.Head {
			return endWith("wait", "head-moved")
		}
		free, err := r.free(ctx, m)
		if err != nil {
			return err
		}
		if free {
			behind[m.PR] = true
		} else {
			held = true
		}
	}
	if held {
		// The candidate tested its members together: with one of them held none
		// lands from it, and the rest are cut again.
		return r.finishPass(ctx, "ejected", rows, behind)
	}
	behind = map[int]bool{}
	verdict, expected, previous, synced := "ejected", from, 0, false
	for _, m := range picked {
		if held {
			behind[m.PR] = true
			continue
		}
		head, ok, err := r.head(ctx, m.PR)
		if err != nil {
			return err
		}
		if !ok || head != m.Head {
			r.emit("pr", strconv.Itoa(m.PR))
			return endWith("wait", "head-moved")
		}
		if previous != 0 {
			// Only the merge commit of the member before is an expected change.
			if expected, err = r.mergeCommit(ctx, previous); err != nil {
				return err
			}
		}
		if synced && !r.appliesToBase(ctx, m.Head) {
			r.cut.sync[m.PR] = true
		}
		if r.cut.sync[m.PR] {
			if m.Head, err = r.syncMember(ctx, m, expected); err != nil {
				return err
			}
			synced = true
		}
		wasDraft, err := r.makeReady(ctx, m.PR)
		if err != nil {
			return err
		}
		free, err := r.free(ctx, m)
		if err != nil {
			return err
		}
		if !free {
			held = true
			continue
		}
		if err := r.approved(ctx, m); err != nil {
			return err
		}
		if err := r.stopCheck(ctx); err != nil {
			return err
		}
		if err := r.keepLocks(ctx); err != nil {
			return err
		}
		if err := r.baseIs(ctx, expected); err != nil {
			return err
		}
		if err := r.landOne(ctx, m, expected, wasDraft); err != nil {
			return err
		}
		previous, verdict = m.PR, "merged"
	}
	return r.finishPass(ctx, verdict, rows, behind)
}

func (r *runner) baseIs(ctx context.Context, want string) error {
	at, ok := r.git.remoteSHA(ctx, r.base)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ok || at != want {
		return endWith("wait", "base-moved")
	}
	return nil
}

func (r *runner) mergeCommit(ctx context.Context, pr int) (string, error) {
	rep, err := r.call(ctx, nil, "pr-merge-commit", strconv.Itoa(pr))
	if err != nil {
		return "", err
	}
	if rep.code != 0 || !isSHA(rep.out) {
		return "", endWith("wait", "queue-state-unverified")
	}
	return rep.out, nil
}

// appliesToBase: the head still merges into the base as it is now.
func (r *runner) appliesToBase(ctx context.Context, head string) bool {
	ref := "refs/remotes/origin/" + r.base
	return r.git.ok(ctx, "fetch", "-q", "origin", "+refs/heads/"+r.base+":"+ref) &&
		r.git.ok(ctx, "merge-tree", "--write-tree", ref, head)
}

// makeReady marks a draft member ready, under merge.queue_ci: candidate only.
func (r *runner) makeReady(ctx context.Context, pr int) (wasDraft bool, err error) {
	if r.ci != "candidate" {
		return false, nil
	}
	rep, err := r.call(ctx, nil, "pr-is-draft", strconv.Itoa(pr))
	if err != nil || (rep.code == 1 && rep.out == "ready") {
		return false, err
	}
	rep, err = r.call(ctx, nil, "ready-pr", strconv.Itoa(pr))
	if err != nil {
		return false, err
	}
	if rep.code != 0 {
		r.emit("pr", strconv.Itoa(pr))
		return false, endWith("block", "ready-pr-failed")
	}
	return true, nil
}

// approved judges the approvals at the very head that lands, with the labels just
// read. skip-qa waives labels that are absent, never the evidence for a present one.
func (r *runner) approved(ctx context.Context, m member) error {
	pr := strconv.Itoa(m.PR)
	unverified := func(name bool) error {
		if name {
			r.emit("pr", pr)
		}
		return endWith("wait", "approvals-unverified")
	}
	waived := contains(r.labels.pr, "skip-qa") || contains(r.labels.issue, "skip-qa")
	proven := true
	if !waived {
		missing, known, err := r.missingApprovals(ctx, m)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			r.emit("pr", pr)
			r.emit("missing", strings.Join(missing, ","))
			return endWith("wait", "approvals-missing")
		}
		proven = known
	} else if len(r.labels.pr) == 0 {
		return nil
	}
	rep, err := r.call(ctx, nil, "check-approval-sha", pr, "--stale-list", "--head", m.Head, "--active-only")
	if err != nil {
		return err
	}
	switch {
	case rep.code == 1:
		r.emit("pr", pr)
		return endWith("wait", "approvals-stale")
	case rep.code == 0 && proven:
		return nil
	case rep.code == 3 && waived:
		return nil
	}
	return unverified(rep.code != 3)
}

// missingApprovals asks the caller, or else the provider verb that knows the
// required roles. known is false when the verb failed without naming a role.
func (r *runner) missingApprovals(ctx context.Context, m member) (missing []string, known bool, err error) {
	if ask := r.q.opt.Approvals; ask != nil {
		missing, err := ask(ctx, ApprovalRequest{PR: m.PR, Head: m.Head, PRLabels: r.labels.pr, Labels: r.labels.all()})
		if cerr := ctx.Err(); cerr != nil {
			return nil, false, cerr
		}
		if err != nil {
			r.relay("approvals", err.Error())
			return nil, false, endWith("wait", "approvals-unverified")
		}
		return missing, true, nil
	}
	rep, err := r.call(ctx, nil, "check-approval-sha", strconv.Itoa(m.PR), "--require-roles", "--stale-list", "--head", m.Head)
	if err != nil {
		return nil, false, err
	}
	for _, l := range strings.Split(rep.out, "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "missing" && strings.HasPrefix(f[1], "role=") {
			if label, ok := strings.CutPrefix(f[2], "label="); ok && label != "" {
				missing = append(missing, label)
			}
		}
	}
	return missing, rep.code == 0, nil
}

// syncMember brings a member's branch up to date with the base as it is after the
// members before it landed. Only the commit this sync pushed is accepted, only
// with the tested tree, and the marker follows it with its old place in the queue.
func (r *runner) syncMember(ctx context.Context, m member, base string) (string, error) {
	pr := strconv.Itoa(m.PR)
	fail := func(reason string) (string, error) {
		r.emit("pr", pr)
		return "", endWith("wait", reason)
	}
	tree := r.trees[m.PR]
	if !isSHA(tree) {
		return "", endWith("wait", "candidate-unverified")
	}
	pushed, err := r.syncBranch(ctx, m.PR, &tested{head: m.Head, base: base, tree: tree})
	if err != nil {
		if endsCall(ctx, err) {
			return "", err
		}
		r.relay("mergebase", err.Error())
		return fail("sync-failed")
	}
	// The provider's answer can lag the push.
	for reads := 1; ; reads++ {
		head, ok, err := r.head(ctx, m.PR)
		if err != nil {
			return "", err
		}
		if !ok {
			return fail("sync-failed")
		}
		if head == pushed {
			break
		}
		if head != m.Head {
			return fail("head-changed")
		}
		if reads >= 6 {
			return fail("sync-failed")
		}
		if err := r.nap(ctx, 5*time.Second); err != nil {
			return "", err
		}
	}
	rep, err := r.call(ctx, nil, "check-approval-sha", pr, "--head", pushed, "--active-only")
	if err != nil {
		return "", err
	}
	switch rep.code {
	case 0, 3:
	case 1:
		return fail("approvals-stale")
	default:
		return fail("approvals-unverified")
	}
	c := r.counts[m.PR]
	rep, err = r.upsert(ctx, m.PR, queuedBody(r.base, pushed, m.Eligible, "building.", 0, 0))
	if err != nil {
		return "", err
	}
	if rep.code != 0 {
		return fail("queue-state-unverified")
	}
	for i := range r.rows {
		if r.rows[i].PR == m.PR {
			r.rows[i].Head = pushed
		}
	}
	c.Head, c.Left, c.Timeouts = pushed, 0, 0
	r.counts[m.PR] = c
	return pushed, nil
}

// landOne hands one member to the Lander and answers for what came back. Only a
// confirmed landing whose commit holds the tested tree counts as merged.
func (r *runner) landOne(ctx context.Context, m member, base string, wasDraft bool) error {
	pr := strconv.Itoa(m.PR)
	tree := r.trees[m.PR]
	if !isSHA(tree) {
		return endWith("wait", "candidate-unverified")
	}
	res := r.q.opt.Lander.Land(ctx, LandRequest{
		PR: m.PR, Issue: m.issue, Head: m.Head, Base: r.base, BaseSHA: base, Tree: tree,
		PRLabels: r.labels.pr, IssueLabels: r.labels.issue,
		Candidate: r.cand.branch, CandidateSHA: r.cand.sha, Lock: r.lock,
	})
	switch res.Outcome {
	case LandLanded:
	case LandRefused:
		if res.Reason == "base-moved" || res.Reason == "base-unverified" {
			// The final guard read the base branch's tip just now: moved, or not read.
			r.warn(res.Reason, "pr="+pr)
		}
		r.emit("pr", pr)
		return endWith("wait", "queue-state-unverified")
	case LandHeld:
		if res.Reason != "" {
			r.warn(res.Reason, fmt.Sprintf("issue=%d", m.issue))
		}
		return endWith("wait", "queue-state-unverified")
	case LandRateLimited:
		wait := int64((res.RetryAfter + time.Second - 1) / time.Second)
		if res.RetryAfter <= 0 {
			wait = 60
		}
		r.emit("retry_after_s", strconv.FormatInt(wait, 10))
		return endWith("wait", "rate-limited")
	default:
		// Nothing proves whether the merge went in: say so in a fixed word,
		// as an unproven landing does, never in the provider's text (#1751).
		r.res.Unconfirmed = append(r.res.Unconfirmed, m.PR)
		r.warn("landing-unverified", "pr="+pr)
		r.emit("pr", pr)
		return endWith("block", "merge-failed")
	}
	// The merge was sent: what follows is recorded even when the call is cancelled now.
	var err error
	r.cleaning(ctx, func(cctx context.Context) { err = r.recordLanding(cctx, m, res, tree, wasDraft) })
	return err
}

// recordLanding proves a reported landing on origin and only then calls it merged,
// in the result, the lines, the comment and the event alike.
func (r *runner) recordLanding(ctx context.Context, m member, res LandResult, tree string, wasDraft bool) error {
	pr := strconv.Itoa(m.PR)
	if res.CheckoutFailed {
		r.emit("checkout", "failed")
	}
	if !r.landingProven(ctx, m.PR, res.Commit, tree) {
		r.landingWarnings(res)
		return r.unconfirmed(ctx, m, res.Commit)
	}
	r.merged[m.PR] = true
	r.res.Merged = append(r.res.Merged, m.PR)
	if wasDraft {
		if rep := r.do(ctx, nil, "cancel-pr-runs", pr); rep.code != 0 {
			r.warn("pr-run-cancel-failed", "pr="+pr)
		}
	}
	r.emit("merged", fmt.Sprintf("%d issue=%d", m.PR, m.issue))
	r.landingWarnings(res)
	m.Left, m.Timeouts = 0, 0
	if err := r.say(ctx, r.base, m, "merged."); err != nil {
		r.warn("queue-comment-failed", "pr="+pr)
	}
	r.stage(ctx, StageEvent{Event: "queue_merge", Issue: m.issue, PR: m.PR, SHA: m.Head,
		DurationS: r.elapsed(r.started), BatchSize: r.size})
	if res.Unfinished {
		r.warn("post-merge-failed", "pr="+pr)
		return endWith("wait", "queue-state-unverified")
	}
	return nil
}

func (r *runner) landingWarnings(res LandResult) {
	for _, w := range res.Warnings {
		r.emit("warn", strings.TrimPrefix(w, "warn "))
	}
}

// landingProven asks origin up to three times, since a provider's answer can be
// ahead of what it serves.
func (r *runner) landingProven(ctx context.Context, pr int, commit, tree string) bool {
	for reads := 1; ; reads++ {
		if r.landedTree(ctx, pr, commit, tree) {
			return true
		}
		if reads >= 3 || r.q.sleep(ctx, 5*time.Second) != nil {
			return false
		}
	}
}

// ── landings that are not confirmed ─────────────────────────────────────────
//
// A merge that was reported and cannot be proven is held at its head: it is not
// landed again and never called merged. The marker comment says so. Until that
// comment is written, a line `<pr> <head> <commit|->` in the shared Git directory
// holds it on this machine.

type heldLanding struct {
	pr     int
	head   string
	commit string
}

var heldLineRE = regexp.MustCompile(`^([1-9][0-9]{0,9}) ([0-9a-f]{40}) ([0-9a-f]{40}|-)$`)

func isHeld(list []heldLanding, pr int, head string) bool {
	for _, h := range list {
		if h.pr == pr && h.head == head {
			return true
		}
	}
	return false
}

// unconfirmed ends the pass after a landing that could not be proven.
func (r *runner) unconfirmed(ctx context.Context, m member, commit string) error {
	pr := strconv.Itoa(m.PR)
	r.res.Unconfirmed = append(r.res.Unconfirmed, m.PR)
	r.skip[m.PR], r.seen[m.PR] = true, true
	r.warn("landing-unverified", "pr="+pr)
	r.emit("pr", pr)
	if !isSHA(commit) {
		commit = "-"
	}
	h := heldLanding{pr: m.PR, head: m.Head, commit: commit}
	// On disk first: a failed comment must not leave it queued.
	kept := r.keepHeld(ctx, h)
	switch posted := r.postHeld(ctx, h); {
	case posted:
		r.dropHeld(ctx, h)
	case !kept:
		r.warn("landing-unrecorded", "pr="+pr)
	}
	return endWith("block", "merge-failed")
}

func heldBody(base string, h heldLanding) string {
	at := "the commit"
	if h.commit != "-" {
		at = "commit `" + h.commit + "`"
	}
	return fmt.Sprintf("**Merge queue:** landing not confirmed\n\nqueue: unconfirmed base=%s head=%s commit=%s\nState: unconfirmed. The merge was sent, but Talos could not prove that %s is on `%s` with the tested tree. Talos does not merge this head again. If the change is not on `%s`, delete this comment and `gate merge` queues it again.\n",
		base, h.head, h.commit, at, base, base)
}

// postHeld writes the marker of an unconfirmed landing. true: the provider said
// that it is written.
func (r *runner) postHeld(ctx context.Context, h heldLanding) bool {
	restore := r.softly()
	defer restore()
	rep, err := r.upsert(ctx, h.pr, heldBody(r.base, h))
	if err != nil || rep.code != 0 || !markerWriteRE.MatchString(rep.out) {
		r.warn("queue-comment-failed", fmt.Sprintf("pr=%d", h.pr))
		return false
	}
	return true
}

// repostHeld writes the markers an earlier call could not. A pull request that has
// moved on to another head is no longer held.
func (r *runner) repostHeld(ctx context.Context) error {
	list, ok := r.heldLandings(ctx, r.base)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ok {
		return endWith("wait", "queue-state-unverified")
	}
	if len(list) == 0 {
		return nil
	}
	if err := r.requireTrust(ctx); err != nil {
		return err
	}
	restore := r.softly()
	defer restore()
	for _, h := range list {
		m, _, ok, err := r.marker(ctx, h.pr)
		if err != nil {
			return err
		}
		if !ok || m.Kind == MarkerCorrupt {
			continue
		}
		same := m.Base == r.base && m.Head == h.head
		if (m.Kind == MarkerUnconfirmed && same) || (m.Head != "" && m.Head != h.head) || r.postHeld(ctx, h) {
			r.dropHeld(ctx, h)
		}
	}
	return ctx.Err()
}

func (s *session) heldPath(ctx context.Context, base string) string {
	if s.common == "" {
		dir, ok := s.git.commonDir(ctx)
		if !ok {
			return ""
		}
		s.common = dir
	}
	return filepath.Join(s.common, "talos", "queue-unconfirmed-"+lockNameRE.ReplaceAllString(base, "_"))
}

// heldLandings reads the lines. ok is false when they cannot be read whole: then
// nothing may be queued or landed on this base.
func (s *session) heldLandings(ctx context.Context, base string) (list []heldLanding, ok bool) {
	path := s.heldPath(ctx, base)
	if path == "" {
		return nil, true // no repository here, so no pass ran in it either
	}
	text, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		s.diagnose("queue: the unconfirmed landings cannot be read: %v", err)
		return nil, false
	}
	for _, l := range splitItems(string(text), "\n") {
		g := heldLineRE.FindStringSubmatch(l)
		if g == nil {
			s.diagnose("queue: %s holds a line that cannot be read", path)
			return nil, false
		}
		pr, err := strconv.Atoi(g[1])
		if err != nil {
			return nil, false
		}
		list = append(list, heldLanding{pr: pr, head: g[2], commit: g[3]})
	}
	return list, true
}

// keepHeld and dropHeld change the lines under the base lock.
func (r *runner) keepHeld(ctx context.Context, h heldLanding) bool {
	list, ok := r.heldLandings(ctx, r.base)
	if !ok {
		return true // lines that cannot be read stop every pass already
	}
	return r.writeHeld(ctx, append(list, h))
}

func (r *runner) dropHeld(ctx context.Context, h heldLanding) {
	list, ok := r.heldLandings(ctx, r.base)
	if !ok {
		return
	}
	var rest []heldLanding
	for _, e := range list {
		if e.pr != h.pr || e.head != h.head {
			rest = append(rest, e)
		}
	}
	if len(rest) != len(list) && !r.writeHeld(ctx, rest) {
		r.diagnose("queue: the unconfirmed landings cannot be updated")
	}
}

// writeHeld replaces the file in one step.
func (r *runner) writeHeld(ctx context.Context, list []heldLanding) bool {
	path := r.heldPath(ctx, r.base)
	if path == "" {
		return false
	}
	if len(list) == 0 {
		err := os.Remove(path)
		return err == nil || errors.Is(err, os.ErrNotExist)
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp.")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	for _, h := range list {
		if _, err := fmt.Fprintf(f, "%d %s %s\n", h.pr, h.head, h.commit); err != nil {
			_ = f.Close()
			return false
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false
	}
	return f.Close() == nil && os.Rename(f.Name(), path) == nil
}

// landedTree proves on origin that the landed commit is on the base and holds the
// tree the candidate's checks ran on.
func (r *runner) landedTree(ctx context.Context, pr int, commit, tree string) bool {
	if !isSHA(commit) {
		rep := r.do(ctx, nil, "pr-merge-commit", strconv.Itoa(pr))
		if commit = rep.out; rep.code != 0 || !isSHA(commit) {
			return false
		}
	}
	ref := "refs/remotes/origin/" + r.base
	if !r.git.ok(ctx, "fetch", "-q", "--no-tags", "origin", "+refs/heads/"+r.base+":"+ref) ||
		!r.git.ok(ctx, "--no-replace-objects", "merge-base", "--is-ancestor", commit, ref) {
		return false
	}
	got, code := r.git.run(ctx, "--no-replace-objects", "rev-parse", "--verify", commit+"^{tree}")
	return code == 0 && got == tree
}

// ── the drain ───────────────────────────────────────────────────────────────

// finishPass ends a pass that landed or ejected. behind are members it neither
// landed nor ejected. nil: more is queued, the pass's lines are printed and the
// next pass may start. Otherwise the pass's verdict ends the call.
func (r *runner) finishPass(ctx context.Context, verdict string, rows []member, behind map[int]bool) error {
	for _, m := range rows {
		if !r.skip[m.PR] && !behind[m.PR] {
			r.handled++
			r.seen[m.PR] = true
		}
	}
	r.dropWorktree(ctx)
	r.dropCandidate(ctx, true)
	done := func() error {
		r.unbuild(ctx)
		return &ending{verdict: verdict, final: true}
	}
	if r.handled >= r.bound() {
		return done()
	}
	if r.remote != nil && len(r.specs) == 0 {
		// Another machine's queue gets its turn between two passes. Held candidates
		// keep the lock: the next holder would delete them.
		r.unbuild(ctx)
		r.releaseRemote(ctx)
	}
	enforce, trusted := r.enforce, r.trusted
	ok, err := r.readTrust(ctx)
	if err != nil {
		return err
	}
	if !ok {
		// What the pass did is kept, in front of the stop.
		r.enforce, r.trusted = enforce, trusted
		r.unbuild(ctx)
		r.emit("stop", "reason=trust-unverified")
		r.res.Stop = "trust-unverified"
		return &ending{verdict: verdict, final: true, code: 1}
	}
	if ok, err = r.load(ctx, r.base); err != nil {
		return err
	}
	if !ok || len(r.fresh()) == 0 {
		return done()
	}
	r.flush(verdict)
	if r.remote != nil && r.remote.sha == "" {
		return r.relock(ctx)
	}
	return nil
}
