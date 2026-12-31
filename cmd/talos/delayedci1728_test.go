package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDelayedCIParksAndResumes1728 is the delayed-CI trial of #1728 through the
// real CLI, router and GitHub adapter. One untargeted `run --wait-retry` (one
// issue at a time) meets two issues: A (#7, PR #19) still owes QA and its
// required check is pending, B (#8, PR #20) holds every approval and is green.
// A's QA parks on the pending check and gives its lease up, B lands, A's check
// turns green while B lands and A's QA then runs once, and A lands.
//
// The trial needs the real clock: a parked PR is due again 60 s after the park,
// so TALOS_NOW is left out and the sleeps are scaled by half. An untargeted
// --wait-retry run never ends by itself, so the trial stops it with `run --stop`
// once both pull requests landed. The same scenario runs on v0.29.0's scripts,
// whose QA stage posts through v0.29.0's own pipeline-vcs.sh. Both sides must
// play the scenario through (shared); how native gives the lease up and when
// it first sleeps is asserted on native only, and logged for both.
//
// It takes minutes of real time per side, so it runs only when asked for:
// TALOS_DELAYED_CI_TRIAL=1. The sides run one after the other, so neither
// slows the other down and their timelines can be compared.
// TestDelayedCIParksAndResumesOnce1728 (internal/engine) holds the same order
// without the clock and always runs.
func TestDelayedCIParksAndResumes1728(t *testing.T) {
	if os.Getenv(delayedTrialEnv) == "" {
		t.Skip("set " + delayedTrialEnv + "=1 to run the real-clock paired trial (minutes per side, give go test -timeout 30m)")
	}
	for _, native := range []bool{true, false} {
		name := map[bool]string{true: "native", false: "v0.29.0"}[native]
		t.Run(name, func(t *testing.T) {
			tr := newDelayedCITrial(t, native)
			tr.run(t)
			tr.report(t)
			tr.shared(t)
			if native {
				tr.nativeOnly(t)
			}
		})
	}
}

const delayedTrialEnv = "TALOS_DELAYED_CI_TRIAL"

// The trial's bounds. The longest quiet stretch either side is built to have
// is one wait for a parked PR, at most 60 s (CIRun.Park; v0.29.0's
// _talos_run_ticks ends by the clock too): a run that asks the host nothing
// for three of those is stuck and is stopped. A run that keeps working gets
// up to delayedCap, as v0.29.0's bash on a loaded macOS took four times as
// long as on Linux for every step and missed a fixed three minutes.
const (
	delayedIdle = 3 * time.Minute
	delayedCap  = 10 * time.Minute
)

// delayedStage plays QA for either issue: it posts the approval at the PR's
// head and passes. Any other stage is not part of the trial and blocks. vcs is
// the side's own helper: native `talos vcs`, or v0.29.0's pipeline-vcs.sh,
// which reads the policy the v0.29.0 run pinned.
const delayedStage = `set -eu
n=${TALOS_ISSUE_NUMBER:-${TALOS_ISSUE:-0}}
echo "$TALOS_ROLE:$n" >>"$KEEP/stages"
cat >/dev/null
if [ "$TALOS_ROLE" != qa ]; then
  echo "BLOCKED: the trial has no $TALOS_ROLE stage"
  exit 0
fi
pr=$((n + 12))
head=$(vcs pr-head "$pr")
printf 'Coverage %s | behavior=fix.txt:1 right | callers=fix.txt:1 none | boundary=fix.txt:1 none | edges=fix.txt:1 none\n' "$head" |
  vcs post-approval "$pr" qa --body-file - >/dev/null
echo "PASS: all criteria hold"
`

const (
	delayedMergeA = "PUT /repos/offline/widget/pulls/19/merge"
	delayedMergeB = "PUT /repos/offline/widget/pulls/20/merge"
)

type delayedEvent struct {
	at   time.Duration
	what string
}

// delayedCITrial is one side's run and what the host saw of it. Every field the
// host's hook writes is guarded by the host's own lock.
type delayedCITrial struct {
	s      *oracleSide
	native bool
	headA  string
	start  time.Time

	reads    map[string]int // requests served, by verb and path shape
	numbers  map[int]int    // requests that name an issue or PR, by number
	events   []delayedEvent
	pending  int    // reads of A's checks answered pending
	green    int    // reads of A's checks answered green
	ledgerAB string // the lease ledger when B's merge request came
	writes   []string
	unknown  []string
	last     time.Duration // when the host last served a request

	exit             string
	ended            string // what ended the wait: done, landed, idle or cap
	wall             time.Duration
	stopped          string
	stdout, stderr   *delayedLog
	stages           []string
	finished, landed bool
}

func newDelayedCITrial(t *testing.T, native bool) *delayedCITrial {
	t.Helper()
	tr := &delayedCITrial{native: native, reads: map[string]int{}, numbers: map[int]int{}}
	policy := driverPolicy(object{"require_current_base": false},
		object{"vcs": object{"provider": "github-api", "repo": oracleRepo}},
		object{"pr": object{"draft": false}},
		object{"issues": object{"max_parallel": 1}},
		object{"agents": object{"runner": "custom", "runner_cmd": "stage"}})
	tr.s = newOracleSide(t, native, policy, func(s *oracleSide, t *testing.T) {
		s.toDev(t)
		tr.headA = s.approved(t, 7, 19)
		s.approved(t, 8, 20)
		// A has not passed QA yet: no qa label and no QA approval.
		s.host.issues[19]["labels"] = slices.DeleteFunc(s.host.issues[19]["labels"].([]object), func(l object) bool { return l["name"] == "qa:pass" })
		s.host.notes[19] = slices.DeleteFunc(s.host.notes[19], func(n object) bool { return strings.Contains(n["body"].(string), "role=qa -->") })
	})
	s := tr.s
	vcs := `vcs() { talos vcs "$@"; }`
	if !native {
		// As v0.29.0's talos.sh calls it (_vcs). Its scripts never run a talos
		// binary, so the native one is refused and recorded on this side.
		quote := func(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }
		vcs = `vcs() { bash ` + quote(filepath.Join(oracleScripts(t), "pipeline-vcs.sh")) + ` "$@"; }`
		s.program(t, "talos", `echo "talos $*" >>`+quote(filepath.Join(s.root, "native"))+"\nexit 97")
	}
	s.program(t, "stage", "KEEP="+s.root+"\n"+vcs+"\n"+delayedStage)
	env := slices.DeleteFunc(slices.Clone(s.env), func(kv string) bool {
		return strings.HasPrefix(kv, "TALOS_NOW=") || strings.HasPrefix(kv, "TALOS_RETRY_SLEEP_SCALE=")
	})
	s.env = append(env, "TALOS_RETRY_SLEEP_SCALE=0.5")
	checksA := "/repos/" + oracleRepo + "/commits/" + tr.headA + "/check-runs"
	ledger := filepath.Join(s.dir, ".git", "talos-lease.ledger")
	s.host.before = func(r *http.Request, in []byte) (int, any) {
		at := time.Since(tr.start)
		tr.last = at
		tr.reads[delayedVerb(r)]++
		if n := delayedNumber(r); n != 0 {
			tr.numbers[n]++
		}
		event := func(what string) { tr.events = append(tr.events, delayedEvent{at, what}) }
		switch {
		case r.Method == "GET" && r.URL.Path == checksA:
			if s.host.issues[20]["merged"] != true {
				if tr.pending++; tr.pending == 1 {
					event("A's check read pending (first)")
				}
				return 200, object{"total_count": 1, "check_runs": []object{{"id": 15, "name": "unit", "head_sha": tr.headA, "status": "in_progress",
					"conclusion": nil, "started_at": "2026-12-01T00:00:00Z", "completed_at": nil, "app": object{"slug": "github-actions"},
					"html_url": "https://github.com/" + oracleRepo + "/runs/15"}}}
			}
			if tr.green++; tr.green == 1 {
				event("A's check read green (first)")
			}
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/pulls/20/merge"):
			data, _ := os.ReadFile(ledger)
			tr.ledgerAB = string(data)
			event("B's merge request")
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/pulls/19/merge"):
			event("A's merge request")
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues/19/comments") && strings.Contains(string(in), "role=qa"):
			event("A's QA approval")
		}
		return 0, nil
	}
	return tr
}

// delayedVerb is the shape of a request: its method and path, numbers and
// commits left out.
func delayedVerb(r *http.Request) string {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"+oracleRepo), "/")
	for i, p := range parts {
		if _, err := strconv.Atoi(p); err == nil && p != "" {
			parts[i] = ":n"
		} else if len(p) == 40 && strings.Trim(p, "0123456789abcdef") == "" {
			parts[i] = ":sha"
		}
	}
	return r.Method + " " + strings.Join(parts, "/")
}

func delayedNumber(r *http.Request) int {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"+oracleRepo+"/"), "/")
	if len(parts) < 2 || parts[0] != "issues" && parts[0] != "pulls" {
		return 0
	}
	n, _ := strconv.Atoi(parts[1])
	return n
}

// delayedLog keeps each output line with the time it came.
type delayedLog struct {
	mu    sync.Mutex
	start time.Time
	part  []byte
	lines []delayedEvent
}

func (l *delayedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.part = append(l.part, p...)
	for {
		i := bytes.IndexByte(l.part, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.lines = append(l.lines, delayedEvent{time.Since(l.start), string(l.part[:i])})
		l.part = l.part[i+1:]
	}
}

func (l *delayedLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, line := range l.lines {
		b.WriteString(line.what + "\n")
	}
	return b.String() + string(l.part)
}

// command is this side's `talos` with args, as oracleSide.run starts it.
func (tr *delayedCITrial) command(t *testing.T, ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	s := tr.s
	cmd := exec.CommandContext(ctx, filepath.Join(s.root, "bin", "talos"), args...)
	if !tr.native {
		cmd = exec.CommandContext(ctx, filepath.Join(s.root, "bin", "bash"), append([]string{filepath.Join(oracleScripts(t), "talos.sh")}, args...)...)
	}
	cmd.Dir, cmd.Env, cmd.WaitDelay = s.dir, s.env, time.Second
	return cmd
}

func (tr *delayedCITrial) merged() (a, b bool) {
	tr.s.host.mu.Lock()
	defer tr.s.host.mu.Unlock()
	return tr.s.host.issues[19]["merged"] == true, tr.s.host.issues[20]["merged"] == true
}

// quiet is how long the host has served nothing.
func (tr *delayedCITrial) quiet() time.Duration {
	tr.s.host.mu.Lock()
	defer tr.s.host.mu.Unlock()
	return time.Since(tr.start) - tr.last
}

// run starts the one queue run, waits until both pull requests landed, the run
// went quiet for delayedIdle or delayedCap passed, asks it to stop and waits
// for it to end. Only the processes it started are ever killed, and only when
// the context runs out.
func (tr *delayedCITrial) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), delayedCap+3*time.Minute) // the stop's minute and the 90 s it may take
	defer cancel()
	tr.start = time.Now()
	tr.stdout, tr.stderr = &delayedLog{start: tr.start}, &delayedLog{start: tr.start}
	tr.s.host.seen() // the host's hook reads tr.start under the same lock
	cmd := tr.command(t, ctx, "run", "--wait-retry")
	cmd.Stdout, cmd.Stderr = tr.stdout, tr.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	deadline := time.After(delayedCap)
wait:
	for {
		select {
		case <-done:
			tr.ended = "done"
			break wait
		case <-deadline:
			tr.ended = "cap"
			break wait
		case <-time.After(250 * time.Millisecond):
			if a, b := tr.merged(); a && b {
				tr.landed, tr.ended = true, "landed"
				break wait
			}
			if tr.quiet() > delayedIdle {
				tr.ended = "idle"
				break wait
			}
		}
	}
	select {
	case <-done:
	default:
		stopCtx, stopCancel := context.WithTimeout(ctx, time.Minute)
		out, _ := tr.command(t, stopCtx, "run", "--stop").CombinedOutput()
		stopCancel()
		tr.stopped = strings.TrimSpace(string(out))
		select {
		case <-done:
		case <-time.After(90 * time.Second):
			cancel()
			<-done
			t.Errorf("the run did not end within 90 s of the stop request")
		}
	}
	tr.wall = time.Since(tr.start)
	tr.finished = ctx.Err() == nil
	tr.exit = strconv.Itoa(cmd.ProcessState.ExitCode())
	tr.s.host.mu.Lock()
	tr.writes, tr.unknown = slices.Clone(tr.s.host.writes), slices.Clone(tr.s.host.unknown)
	tr.s.host.writes, tr.s.host.unknown = nil, nil
	tr.s.host.mu.Unlock()
	data, _ := os.ReadFile(filepath.Join(tr.s.root, "stages"))
	tr.stages = strings.Fields(string(data))
	if text, err := os.ReadFile(filepath.Join(tr.s.root, "refused")); err == nil {
		t.Fatalf("the run asked git for another remote: %s", text)
	}
	if text, err := os.ReadFile(filepath.Join(tr.s.root, "native")); err == nil {
		t.Fatalf("the v0.29.0 side ran the native binary: %s", text)
	}
}

func (tr *delayedCITrial) count(s string) int { return strings.Count(strings.Join(tr.writes, "\n"), s) }

func (tr *delayedCITrial) at(what string) (time.Duration, bool) {
	for _, e := range tr.events {
		if e.what == what {
			return e.at, true
		}
	}
	return 0, false
}

// report logs the measured facts; nothing here is asserted.
func (tr *delayedCITrial) report(t *testing.T) {
	t.Helper()
	s := tr.s
	s.host.mu.Lock()
	defer s.host.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "side native=%v exit=%s landed=%v ended=%s wall=%.1fs stop=%q\n", tr.native, tr.exit, tr.landed, tr.ended, tr.wall.Seconds(), tr.stopped)
	fmt.Fprintf(&b, "stage dispatch order: %v\n", tr.stages)
	fmt.Fprintf(&b, "reads of A's check: pending=%d green=%d\n", tr.pending, tr.green)
	b.WriteString("timeline (from the run's start):\n")
	for _, e := range tr.events {
		fmt.Fprintf(&b, "  +%6.1fs %s\n", e.at.Seconds(), e.what)
	}
	if park, ok := tr.at("A's check read pending (first)"); ok {
		if put, ok := tr.at("B's merge request"); ok {
			fmt.Fprintf(&b, "handoff: A parked at +%.1fs, B's merge %.1fs later\n", park.Seconds(), (put - park).Seconds())
		}
	}
	fmt.Fprintf(&b, "lease ledger at B's merge: %q\n", tr.ledgerAB)
	for _, n := range []int{7, 8, 19, 20} {
		attempts := 0
		for _, note := range s.host.notes[n] {
			if strings.Contains(note["body"].(string), "talos:attempt") {
				attempts++
			}
		}
		fmt.Fprintf(&b, "#%d: attempt records=%d comments=%d requests=%d state=%v merged=%v labels=%v\n", n, attempts, len(s.host.notes[n]),
			tr.numbers[n], s.host.issues[n]["state"], s.host.issues[n]["merged"] == true, s.host.labels(n))
	}
	b.WriteString("requests served, by verb:\n")
	for _, k := range slices.Sorted(maps.Keys(tr.reads)) {
		fmt.Fprintf(&b, "  %4d %s\n", tr.reads[k], k)
	}
	waits := 0
	for _, line := range tr.stderr.lines {
		if strings.HasPrefix(line.what, "wait-retry ") {
			waits++
		}
	}
	fmt.Fprintf(&b, "wait-retry lines=%d unknown requests=%d\n", waits, len(tr.unknown))
	for _, u := range tr.unknown {
		fmt.Fprintf(&b, "  unknown: %s\n", u)
	}
	clean := func(text string) string { return strings.ReplaceAll(text, s.root, "<fixture>") }
	fmt.Fprintf(&b, "WRITES\n%s\nOUT\n%sERR\n%s", clean(strings.Join(tr.writes, "\n")), clean(tr.stdout.text()), clean(tr.stderr.text()))
	t.Log(b.String())
}

// shared is the scenario, and holds on both sides: A parks on its pending
// check, B lands, A's check turns green, A's QA runs once and A lands, each
// merged once; nothing commented twice, and no secret in the output.
func (tr *delayedCITrial) shared(t *testing.T) {
	t.Helper()
	if !tr.finished {
		t.Error("the run had to be killed")
	}
	if tr.exit != "0" || !tr.landed {
		t.Errorf("exit %s, both landed %v, the wait ended: %s", tr.exit, tr.landed, tr.ended)
	}
	if tr.count(delayedMergeA) != 1 || tr.count(delayedMergeB) != 1 {
		t.Errorf("not one merge each: A %d, B %d", tr.count(delayedMergeA), tr.count(delayedMergeB))
	}
	park, parked := tr.at("A's check read pending (first)")
	putB, _ := tr.at("B's merge request")
	green, _ := tr.at("A's check read green (first)")
	qa, qaDone := tr.at("A's QA approval")
	putA, _ := tr.at("A's merge request")
	if !parked || !qaDone || !(park < putB && putB < green && green < qa && qa < putA) {
		t.Errorf("not park, B's merge, A's green check, A's QA, A's merge in that order: %v", tr.events)
	}
	if !slices.Equal(tr.stages, []string{"qa:7"}) {
		t.Errorf("stages %v, want A's QA once", tr.stages)
	}
	tr.s.host.mu.Lock()
	defer tr.s.host.mu.Unlock()
	for n, notes := range tr.s.host.notes {
		seen := map[string]bool{}
		for _, note := range notes {
			body := note["body"].(string)
			if seen[body] {
				t.Errorf("#%d has the same comment twice: %q", n, body)
			}
			seen[body] = true
		}
	}
	if strings.Contains(tr.stdout.text()+tr.stderr.text(), oracleToken) {
		t.Error("printed the token")
	}
}

// nativeOnly: A parks without a sleep and without its lease, so B lands in its
// place before anything sleeps; nothing is held at the end.
func (tr *delayedCITrial) nativeOnly(t *testing.T) {
	t.Helper()
	putB, merged := tr.at("B's merge request")
	if !merged {
		t.Fatal("B never merged")
	}
	if strings.Contains(tr.ledgerAB, "issue=7 ") {
		t.Errorf("A's lease was held while B merged: %q", tr.ledgerAB)
	}
	for _, line := range tr.stderr.lines {
		if strings.HasPrefix(line.what, "wait-retry ") && line.at < putB {
			t.Errorf("slept before B had its turn: %q at +%.1fs", line.what, line.at.Seconds())
		}
	}
	t.Logf("stage-start lines for A's QA: %d", strings.Count(tr.stderr.text(), "stage-start role=qa issue=7"))
	if left, _ := os.ReadFile(filepath.Join(tr.s.dir, ".git", "talos-lease.ledger")); strings.Contains(string(left), "issue=") {
		t.Errorf("a lease was left: %q", left)
	}
}
