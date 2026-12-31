package history

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/runner"
)

// Agent activity is one row for every launch of an agent in a run: a stage's
// first launch, each retry of it and each fix round. It reads the structured
// stage events of the run and nothing else, never the run's log text, and it
// joins them with internal/events: Dispatches for the launches of a dispatch,
// StageRuns for the older rows that carry no dispatch ID. A figure that a row
// does not hold is nil, which is not zero, and nothing is taken from the
// settings that are current now.

var verdictForm = regexp.MustCompile(`^[A-Z][A-Z_]{1,23}$`)

const (
	attemptsShown = 200
	attemptsText  = 80
)

// activityKinds are the events that Dispatches and StageRuns join, besides a
// role's own verdict row.
var activityKinds = map[string]bool{"stage_start": true, "stage_complete": true, "stage_attempt": true,
	"stage_interrupted": true, "stage_effect": true}

func activityKind(kind, role string) bool {
	return activityKinds[kind] || kind != "" && kind == role && role != "orchestrator"
}

// activityFields are all that is kept of a stage event. Free text is not one of
// them, except the start of a QA summary that says it only waits for checks.
var activityFields = []string{"event", "role", "stage", "issue", "pr", "repo", "verdict", "run_id", "dispatch_id",
	"attempt_index", "input_sha", "model", "runner", "effort", "pool", "provider", "route_source", "model_source", "reported_model", "reported_models", "duration_s", "tokens", "tool_uses",
	"input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens", "base_sha", "spec_key",
	"environment_digest", "policy_digest", "result_version", "effect", "result_digest", "state", "reason"}

func activityEvent(e events.Event) events.Event {
	out := make(events.Event, len(activityFields)+1)
	cut := func(v any) any {
		if s, ok := v.(string); ok && len(s) > 200 {
			return strings.ToValidUTF8(s[:200], "")
		}
		return v
	}
	for _, k := range activityFields {
		if v, ok := e[k]; ok {
			out[k] = cut(v)
		}
	}
	if e.Kind() == "qa" {
		if v, ok := e["summary"]; ok {
			out["summary"] = cut(v)
		}
	}
	return out
}

// Attempt is one launch of an agent. A nil figure or text is not recorded.
// Provider is the LLM provider that the launch recorded, a closed word. A
// legacy launch has none: only a recorded Claude billing pool, which was written
// when the plan's API credits were on, names it. It is never taken from a
// profile, the environment or a default at read time. RouteSource says where
// the launch's route was chosen, ModelSource whether the model is the
// configured one or the one the runner reported; both are nil when not recorded.
type Attempt struct {
	Step  string `json:"step"`
	Round int    `json:"round,omitempty"` // of a fix, from 1
	Role  string `json:"role"`
	Issue int    `json:"issue,omitempty"`
	// Dispatch is the dispatch's number in this run, from 1, and 0 for a row
	// that names none. Label is a short name derived from its ID, never the ID.
	Dispatch int    `json:"dispatch"`
	Label    string `json:"label,omitempty"`
	Launch   int64  `json:"launch,omitempty"` // the launch's number in its dispatch, from 1; 0 is unrecorded

	Runner     *string `json:"runner"`
	Model      *string `json:"model"`
	Provider   *string `json:"provider"`
	Effort     *string `json:"effort"`
	Pool       *string `json:"pool"`
	Seconds    *int64  `json:"seconds"`
	Tokens     *int64  `json:"tokens"`
	ToolUses   *int64  `json:"tool_uses"`
	Input      *int64  `json:"input_tokens"`
	Output     *int64  `json:"output_tokens"`
	CacheWrite *int64  `json:"cache_write_tokens"`
	CacheRead  *int64  `json:"cache_read_tokens"`

	RouteSource *string `json:"route_source"`
	ModelSource *string `json:"model_source"`
	// Reported is the model that the runner's usage named when it differs from
	// Model; Models above 1 says the usage named that many and Reported is the busiest.
	Reported *string `json:"reported_model"`
	Models   *int64  `json:"reported_models"`

	Result string `json:"result"`
	Tone   string `json:"tone"` // done, fix, bad or plain
}

// Totals add up the tokens of the launches that recorded them. Partial says
// that some launch did not, so that the sum is a lower bound.
type Totals struct {
	Tokens   *int64 `json:"tokens"`
	Recorded int    `json:"recorded"`
	Attempts int    `json:"attempts"`
	Partial  bool   `json:"partial"`
}

// Activity is the agent activity of one run.
type Activity struct {
	Attempts []Attempt `json:"attempts"`
	Totals   *Totals   `json:"totals"`
	More     int       `json:"more,omitempty"`
	Note     string    `json:"note,omitempty"`
}

func (v *view) activity(r *run) *Activity {
	if r.work == nil {
		return &Activity{Attempts: []Attempt{}, Note: "No entry of the project log can be tied to this run with certainty, so its agents are unknown."}
	}
	return buildActivity(r.work.id, r.work.acts, max(0, r.rec.Issue), r.work.actsOver)
}

// buildActivity takes the stage events of one run, in log order. Only rows with
// this run's ID, and with its issue when the run has one, are used.
func buildActivity(runID string, all []events.Event, issue int, over bool) *Activity {
	out := &Activity{Attempts: []Attempt{}}
	var bound, loose []events.Event
	for i, e := range all {
		if id, _ := e.Text("run_id"); id != runID {
			continue
		}
		if n, ok := e.Int("issue"); issue > 0 && (!ok || n != int64(issue)) {
			continue
		}
		c := make(events.Event, len(e)+1)
		for k, v := range e {
			c[k] = v
		}
		c["\x00at"] = i
		if e["dispatch_id"] != nil {
			bound = append(bound, c)
		} else {
			loose = append(loose, c)
		}
	}
	var rows []placed
	var notes []string
	if len(bound) > 0 {
		report, err := events.Dispatches(bound, 0, runID, "")
		switch {
		case errors.Is(err, events.ErrNoMatch):
		case err != nil:
			notes = append(notes, "The stage records of this run contradict each other, so its dispatches are not shown.")
		default:
			rows = append(rows, dispatchRows(runID, bound, report)...)
			if n := report.Coverage.InvalidDispatches; n > 0 {
				notes = append(notes, fmt.Sprintf("%s whose records contradict each other left out.", count(n, "dispatch is", "dispatches are")))
			}
			if n := report.Coverage.Unjoined; n > 0 {
				notes = append(notes, fmt.Sprintf("%s no usable dispatch ID and left out.", count(n, "stage record has", "stage records have")))
			}
		}
	}
	for _, s := range events.StageRuns(loose) {
		if a, ok := legacyRow(s); ok {
			rows = append(rows, a)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at < rows[j].at })
	if over {
		notes = append(notes, "This run has more stage records than are read here, so the table may miss some.")
	}
	for _, p := range rows {
		out.Attempts = append(out.Attempts, p.Attempt)
	}
	if n := len(out.Attempts); n > 0 {
		t := &Totals{Attempts: n}
		for _, a := range out.Attempts {
			if a.Tokens == nil {
				continue
			}
			t.Recorded++
			if t.Tokens == nil {
				t.Tokens = new(int64)
			}
			if *t.Tokens > math.MaxInt64-*a.Tokens {
				*t.Tokens = math.MaxInt64
			} else {
				*t.Tokens += *a.Tokens
			}
		}
		t.Partial = t.Recorded < n
		out.Totals = t
	}
	if len(out.Attempts) > attemptsShown {
		out.More = len(out.Attempts) - attemptsShown
		out.Attempts = out.Attempts[:attemptsShown]
	}
	out.Note = strings.Join(notes, " ")
	return out
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

type placed struct {
	Attempt
	at int
}

func at(e events.Event) int { n, _ := e["\x00at"].(int); return n }

func figure(e events.Event, key string) *int64 {
	if n, ok := e.Int(key); ok && n >= 0 {
		return &n
	}
	return nil
}

func words(e events.Event, key string) *string {
	s, _ := e.Text(key)
	if s = Plain(s, attemptsText); s == "" {
		return nil
	}
	return &s
}

// known is a field that holds one of the words that Talos itself writes.
func known(e events.Event, key string, allowed ...string) *string {
	if s, _ := e.Text(key); slices.Contains(allowed, s) {
		return &s
	}
	return nil
}

// launched fills what a launch's own row says it ran with.
func launched(a *Attempt, e events.Event) {
	a.Runner, a.Model = known(e, "runner", string(runner.Claude), string(runner.Pi), string(runner.Codex), string(runner.Gemini),
		string(runner.Antigravity), string(runner.Custom)), words(e, "model")
	a.Effort = known(e, "effort", "low", "medium", "high", "max")
	a.Pool = known(e, "pool", "api", "plan")
	a.Provider = known(e, "provider", events.Providers...)
	a.RouteSource = known(e, "route_source", events.RouteSources...)
	a.ModelSource = known(e, "model_source", events.ModelSources...)
	a.Reported = words(e, "reported_model")
	if n := figure(e, "reported_models"); n != nil && *n > 1 {
		a.Models = n
	}
	// A launch recorded before providers were has none: its pool says which key
	// it was given, not where a cloud or gateway setting sent it, so it names no
	// provider (Not recorded) and the pool is shown as recorded.
	a.Seconds = figure(e, "duration_s")
}

func spent(a *Attempt, u events.Usage) {
	a.Tokens, a.ToolUses, a.Input, a.Output = u["tokens"], u["tool_uses"], u["input_tokens"], u["output_tokens"]
	a.CacheWrite, a.CacheRead = u["cache_write_tokens"], u["cache_read_tokens"]
}

// label names a dispatch by a few hex digits of a hash, which cannot lead back
// to the ID.
func label(runID, dispatch string) string {
	sum := sha256.Sum256([]byte(runID + "\x00" + dispatch))
	return hex.EncodeToString(sum[:4])
}

func dispatchRows(runID string, rows []events.Event, report *events.DispatchReport) []placed {
	type mark struct {
		at    int
		issue int64
		owes  bool
	}
	first := func(d *events.Dispatch) int {
		low := math.MaxInt
		for _, order := range d.Order {
			low = min(low, order)
		}
		for _, l := range d.Attempts {
			low = min(low, l.Order)
		}
		return low
	}
	var marks []mark
	for _, d := range report.Dispatches {
		if order, ok := d.Order["decision"]; ok && d.Decision != nil {
			if gate(d.Role) && bad(*d.Decision) {
				marks = append(marks, mark{order, d.Issue, true})
			} else if d.Role == "developer" {
				marks = append(marks, mark{order, d.Issue, false})
			}
		}
	}
	owed := func(d *events.Dispatch) bool {
		own, begun := false, first(d)
		for _, m := range marks { // marks are in log order
			if m.issue == d.Issue && m.at < begun {
				own = m.owes
			}
		}
		return d.Role == "developer" && own
	}
	var out []placed
	rounds := map[int64]int{}
	for i, d := range report.Dispatches {
		// Role is the role that the dispatch's own rows recorded, a Fix round's included.
		base := Attempt{Role: Plain(d.Role, 40), Issue: int(min(d.Issue, math.MaxInt32)), Dispatch: i + 1, Label: label(runID, d.DispatchID),
			Step: mission.StageName(d.Role), Tone: "plain"}
		if owed(d) {
			rounds[d.Issue]++
			base.Step, base.Round = "Fix", rounds[d.Issue]
		}
		var launches []placed
		for k, l := range d.Attempts {
			a := base
			e := rows[l.Order-1]
			launched(&a, e)
			a.Launch = l.AttemptIndex
			spent(&a, l.Usage)
			a.Result, a.Tone = "Launch failed", "bad"
			if l.Interrupted {
				a.Result = "Interrupted"
			}
			if k < len(d.Attempts)-1 || d.Execution != nil {
				a.Result += ", retried"
			}
			launches = append(launches, placed{a, at(e)})
		}
		if order, ok := d.Order["execution"]; ok {
			a := base
			e := rows[order-1]
			launched(&a, e)
			a.Launch = d.AttemptIndex
			spent(&a, d.Usage)
			a.Seconds = d.Usage["duration_s"]
			a.Result, a.Tone = outcome(d)
			launches = append(launches, placed{a, at(e)})
		} else if len(launches) == 0 {
			// Started, and nothing says how it went.
			e := rows[first(d)-1]
			a := base
			a.Result = "No end recorded"
			spent(&a, d.Usage)
			launches = append(launches, placed{a, at(e)})
		}
		out = append(out, launches...)
	}
	return out
}

// outcome is how the last launch of a dispatch ended and what its role decided.
func outcome(d *events.Dispatch) (string, string) {
	if d.Decision != nil {
		text, tone := verdictWords[d.Role+" "+*d.Decision], "plain"
		if text == "" && verdictForm.MatchString(*d.Decision) {
			text = *d.Decision
		}
		switch {
		case *d.Decision == "BLOCKED":
			tone = "bad"
		case bad(*d.Decision):
			tone = "fix"
		case good(*d.Decision):
			tone = "done"
		}
		if d.Wait != nil {
			text += ", only waiting for checks"
		}
		return text, tone
	}
	if d.Execution != nil && *d.Execution == "FAIL" {
		return "Launch failed", "bad"
	}
	return "Finished, no verdict recorded", "plain"
}

// legacyRow is a stage run of a row that names no dispatch.
func legacyRow(s events.StageRun) (placed, bool) {
	u := s.Usage
	role := Plain(u.Role(), 40)
	if role == "" {
		return placed{}, false
	}
	a := Attempt{Role: role, Step: mission.StageName(role), Tone: "plain"}
	if n, ok := u.Int("issue"); ok && n > 0 {
		a.Issue = int(min(n, math.MaxInt32))
	}
	launched(&a, u)
	if n := figure(u, "attempt_index"); n != nil {
		a.Launch = *n
	}
	a.Tokens, a.ToolUses, a.Input, a.Output = figure(u, "tokens"), figure(u, "tool_uses"), figure(u, "input_tokens"), figure(u, "output_tokens")
	a.CacheWrite, a.CacheRead = figure(u, "cache_write_tokens"), figure(u, "cache_read_tokens")
	verdict, _ := u.Text("verdict")
	if s.Verdict != nil {
		verdict, _ = s.Verdict.Text("verdict")
	}
	exit := u.Kind() == "stage_complete" || u.Kind() == "stage_attempt"
	switch {
	case s.Verdict != nil && s.Verdict.Kind() == s.Verdict.Role() && verdict != "":
		a.Result, a.Tone = verdictWords[role+" "+verdict], "plain"
		if a.Result == "" && verdictForm.MatchString(verdict) {
			a.Result = verdict // a word of the kind that roles write; any other is not shown
		}
		switch {
		case verdict == "BLOCKED":
			a.Tone = "bad"
		case bad(verdict):
			a.Tone = "fix"
		case good(verdict):
			a.Tone = "done"
		}
	case u.Kind() == "stage_attempt":
		a.Result, a.Tone = "Launch failed, retried", "bad"
	case exit && verdict == "FAIL":
		a.Result, a.Tone = "Launch failed", "bad"
	case exit && verdict == "PASS":
		a.Result = "Finished, no verdict recorded"
	default:
		a.Result = "No end recorded"
	}
	return placed{a, at(u)}, true
}
