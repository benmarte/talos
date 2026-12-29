// Package analytics ports the reporting side of Talos v0.29.0: the end-of-run
// summary and spend views, the scoreboard, retro, the quality review, the
// offline replay and effectiveness comparisons, scorer grades and bench tables.
//
// The package reads events its caller has already decoded and opens nothing by
// itself: files, provider answers, Git state, model replies and the current
// time all arrive through typed arguments or Env. Live operations require
// explicit capabilities from the caller; a snapshot alone cannot launch them.
//
// Decode events with json.Decoder.UseNumber: Talos tells 7 from 7.0, and an
// integer above 2^53 loses digits as a float64. A plain float64 with no
// fraction is read as an integer below that bound.
package analytics

import (
	"bytes"
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/events"
)

// Event is one decoded record of the events log.
type Event = map[string]any

// Log is an events log or a saved snapshot of one, oldest record first.
type Log struct {
	Events []Event
	// Skipped counts the non-blank lines that held no JSON object. Reports show
	// it wherever Talos does.
	Skipped int
	// Missing says that there is no log file, which some reports tell apart
	// from an empty one.
	Missing bool
}

// Commit is one entry of the default branch, newest first, as
// `pipeline-vcs.sh list-default-commits` answers it.
type Commit struct {
	Subject string
	Date    string
}

// Regression is one entry of `pipeline-vcs.sh list-regresses`: a merged change
// that names the pull request it repairs.
type Regression struct {
	Regresses string
	Date      string
}

// Env is everything the CLI entry point reads. Unset callbacks read as "not
// available": the report says unknown or the verb refuses, never zero.
type Env struct {
	// Log is this checkout's events log.
	Log Log
	// Repo is vcs.repo (owner/name).
	Repo string
	// Now is the current time in the user's time zone. Only quality and
	// evidence use it.
	Now time.Time

	// ReadLog loads a snapshot named by --file or --baseline. It returns an
	// error for a path that is not a readable regular file.
	ReadLog func(path string) (Log, error)
	// ReadFile loads any other file an option names: a saved export, a bench
	// suite or one of its prompts.
	ReadFile func(path string) ([]byte, error)

	// Commits and Regresses are the two provider reads, on or after a
	// YYYY-MM-DD date, or all of them for "".
	Commits   func(since string) ([]Commit, error)
	Regresses func(since string) ([]Regression, error)

	// Budget is the JSON answer of `pipeline-budget.sh check --issue N --json`,
	// or "" when the guard is off or has no answer.
	Budget func(issue string) string
	// Header is comments.header and WarnAt limits.warn_at, for cost --markdown.
	Header string
	WarnAt string
	// Session is the orchestrating session's own usage; nil is not available.
	Session *SessionUsage
	// Worktrees is what the caller's own worktree sweep answered; nil says
	// that none was made.
	Worktrees *WorktreeResult
	// Evidence is the evidence branch, for `evidence prune --dry-run`.
	Evidence *EvidenceBranch

	// Ledger is retro-proposals.jsonl; HasLedger says that the file exists.
	Ledger    []Event
	HasLedger bool
	// ProposeEnabled is retro.propose and ProposeReply the model's answer to
	// RetroPrompt; nil when no model was run.
	ProposeEnabled bool
	ProposeReply   *string

	Quality QualityState
	Score   *ScoreInput
	// Bench answers with the recorded run of one configuration and task.
	Bench func(configuration, task string) (BenchRun, bool)

	// Optional operator capabilities, absent for offline snapshots.
	Judge    func(args []string, stdout, stderr io.Writer) int
	RunBench func(suite *Suite, measurements string, stdout, stderr io.Writer) int
	RunRetro func(base Env, args []string, stdout, stderr io.Writer) int
}

// cli is one invocation of Run.
type cli struct {
	retroBackend *RetroBackend
	Env
	out io.Writer
	err io.Writer
}

// Run is the CLI-shaped entry point: a verb of talos.sh (summary, retro,
// evidence, quality, score, bench) or a report of talos events (cost,
// scoreboard, replay, effectiveness) with its arguments. It writes what Talos
// writes and returns Talos's exit status.
func Run(env Env, verb string, args []string, stdout, stderr io.Writer) int {
	c := &cli{Env: env, out: stdout, err: stderr}
	switch verb {
	case "summary":
		return c.summary(args)
	case "retro":
		if action := env.RunRetro; action != nil {
			env.RunRetro = nil
			return action(env, args, stdout, stderr)
		}
		return c.retro(args)
	case "evidence":
		return c.evidence(args)
	case "quality":
		return c.quality(args)
	case "score":
		return c.score(args)
	case "bench":
		return c.bench(args)
	case "cost":
		return c.cost(args)
	case "scoreboard":
		return c.scoreboard(args)
	case "replay":
		return c.replay(args)
	case "effectiveness":
		return c.effectiveness(args)
	}
	return c.stop("unknown-verb", 2)
}

func (c *cli) printf(format string, args ...any) { fmt.Fprintf(c.out, format, args...) }
func (c *cli) errorf(format string, args ...any) { fmt.Fprintf(c.err, format, args...) }

// stop prints the one line a talos.sh verb leaves on.
func (c *cli) stop(reason string, code int) int {
	c.printf("stop reason=%s\n", reason)
	return code
}

const eventsUsage = `Usage: talos events path
       talos events list [--issue N] [--role R] [--event E] [--last K] [--json]
       talos events tail [--issue N]
       talos events cost [--issue N] [--pr M] [--json]
       talos events cost --issue N [--pr M] --line
       talos events cost --issue N [--pr M] --markdown
       talos events cost --summary --issue A [--issue B ...]
       talos events note --issue N [--pr M] --kind <spec-revised|approval-posted|unblocked|relabelled|code-pushed> [--body-file F|-]
       talos events scoreboard [--since YYYY-MM-DD] [--repo NAME] [--json]
       talos events retro [--since YYYY-MM-DD] [--json]
       talos events effectiveness --file F [--commits F] [--regresses F] [--json]
       talos events import-usage (--transcript F... | --session-dir D... | --projects-dir D...) [--since DATE] [--repo owner/name] [--dry-run]
`

// EventsUsage is the usage text of the events verbs, which this package and the
// event log's own commands share.
func EventsUsage() string { return eventsUsage }

// eventsUsageError is a usage error of the talos events verbs.
func (c *cli) eventsUsageError(format string, args ...any) int {
	c.errorf("pipeline-events: "+format+"\n", args...)
	c.errorf("%s", eventsUsage)
	return 2
}

// skippedNote reports the malformed lines once, on stderr.
func (c *cli) skippedNote(n int) {
	if n > 0 {
		c.errorf("pipeline-events: skipped %d malformed line(s)\n", n)
	}
}

// ── recorded figures ─────────────────────────────────────────────────────────

// Number is a recorded figure: an exact integer of any size, or a float. It
// prints as Python prints it, which is the form every Talos report uses. A nil
// *Number is an unrecorded figure, never zero.
type Number struct {
	i *big.Int
	f float64
}

// IntNumber is n as a recorded integer.
func IntNumber(n int64) Number { return Number{i: big.NewInt(n)} }

// FloatNumber is f as a recorded float.
func FloatNumber(f float64) Number { return Number{f: f} }

// IsInt says whether the figure was recorded as an integer.
func (n Number) IsInt() bool { return n.i != nil }

// Int64 is the figure as an int64, false for a float or an integer beyond it.
func (n Number) Int64() (int64, bool) {
	if n.i == nil || !n.i.IsInt64() {
		return 0, false
	}
	return n.i.Int64(), true
}

// Float64 is the figure as a float.
func (n Number) Float64() float64 {
	if n.i == nil {
		return n.f
	}
	f, _ := n.i.Float64()
	return f
}

// String is the figure as Python prints it.
func (n Number) String() string {
	if n.i != nil {
		return n.i.String()
	}
	return floatText(n.f)
}

// MarshalJSON writes the figure as Python's json module does.
func (n Number) MarshalJSON() ([]byte, error) {
	if n.i == nil && (math.IsNaN(n.f) || math.IsInf(n.f, 0)) {
		return nil, errors.New("analytics: a figure that is not finite has no JSON form")
	}
	return []byte(n.String()), nil
}

// truncate is Python's int(n).
func (n Number) truncate() *big.Int {
	if n.i != nil {
		return n.i
	}
	if math.IsNaN(n.f) || math.IsInf(n.f, 0) {
		return new(big.Int)
	}
	whole, _ := new(big.Float).SetFloat64(math.Trunc(n.f)).Int(nil)
	return whole
}

func (n Number) sign() int {
	if n.i != nil {
		return n.i.Sign()
	}
	switch {
	case n.f > 0:
		return 1
	case n.f < 0:
		return -1
	}
	return 0
}

func (n Number) cmp(o Number) int {
	if n.i != nil && o.i != nil {
		return n.i.Cmp(o.i)
	}
	a, b := n.Float64(), o.Float64()
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// plus adds two figures. A sum too large for a float is held at the largest
// one, so no report can print Infinity.
func (n Number) plus(o Number) Number {
	if n.i != nil && o.i != nil {
		return Number{i: new(big.Int).Add(n.i, o.i)}
	}
	sum := n.Float64() + o.Float64()
	if math.IsInf(sum, 0) || math.IsNaN(sum) {
		sum = math.MaxFloat64
	}
	return Number{f: sum}
}

// orZero is `n or 0`: an unrecorded figure adds nothing to a sum.
func orZero(n *Number) Number {
	if n == nil || n.sign() == 0 {
		return IntNumber(0)
	}
	return *n
}

// addSome adds b to a sum that stays nil until something was recorded.
func addSome(a, b *Number) *Number {
	if b == nil {
		return a
	}
	sum := orZero(a).plus(*b)
	return &sum
}

// floatText is Python's repr of a float.
func floatText(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case f == 0:
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	exponent, err := strconv.Atoi(scientific[strings.IndexByte(scientific, 'e')+1:])
	if err != nil || exponent < -4 || exponent >= 16 {
		return scientific
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// roundTo is Python's round(f, digits): correctly rounded, ties to even.
func roundTo(f float64, digits int) float64 {
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(f, 'f', digits, 64), 64)
	if err != nil {
		return f
	}
	return rounded
}

// toNumber reads any numeric value a decoder or a Go caller can hand over. A
// bool is not a number.
func toNumber(v any) (Number, bool) {
	switch x := v.(type) {
	case Number:
		return x, true
	case *Number:
		if x == nil {
			return Number{}, false
		}
		return *x, true
	case json.Number:
		text := string(x)
		if !strings.ContainsAny(text, ".eE") {
			i, ok := new(big.Int).SetString(text, 10)
			return Number{i: i}, ok
		}
		// An exponent beyond the range reads as infinity, as in Python.
		f, err := strconv.ParseFloat(text, 64)
		if err != nil && !math.IsInf(f, 0) {
			return Number{}, false
		}
		return Number{f: f}, true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return IntNumber(int64(x)), true
		}
		return Number{f: x}, true
	case float32:
		return toNumber(float64(x))
	case int:
		return IntNumber(int64(x)), true
	case int8:
		return IntNumber(int64(x)), true
	case int16:
		return IntNumber(int64(x)), true
	case int32:
		return IntNumber(int64(x)), true
	case int64:
		return IntNumber(x), true
	case uint:
		return Number{i: new(big.Int).SetUint64(uint64(x))}, true
	case uint8:
		return IntNumber(int64(x)), true
	case uint16:
		return IntNumber(int64(x)), true
	case uint32:
		return IntNumber(int64(x)), true
	case uint64:
		return Number{i: new(big.Int).SetUint64(x)}, true
	}
	return Number{}, false
}

// figureOf is a finite, non-negative recorded number, or nil: a string, bool,
// negative, Infinity or NaN is not a recorded figure.
func figureOf(v any) *Number {
	n, ok := toNumber(v)
	if !ok || n.sign() < 0 || (n.i == nil && (math.IsNaN(n.f) || math.IsInf(n.f, 0))) {
		return nil
	}
	return &n
}

// countOf is figureOf cut to a whole number.
func countOf(v any) *Number {
	n := figureOf(v)
	if n == nil {
		return nil
	}
	return &Number{i: n.truncate()}
}

// integer is a value recorded as an integer of 64 bits.
func integer(v any) (int64, bool) {
	n, ok := toNumber(v)
	if !ok {
		return 0, false
	}
	return n.Int64()
}

// identity is a count that can identify or measure a dispatch: an integer from
// zero to 2^63-1.
func identity(v any) (int64, bool) {
	n, ok := integer(v)
	return n, ok && n >= 0
}

// positive is an identity that is not zero: a usable issue or PR number.
func positive(v any) (int64, bool) {
	n, ok := identity(v)
	return n, ok && n > 0
}

// measured is an identity count as a figure, nil when unrecorded.
func measured(v any) *Number {
	n, ok := identity(v)
	if !ok {
		return nil
	}
	figure := IntNumber(n)
	return &figure
}

// ── Python values ────────────────────────────────────────────────────────────

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	if n, ok := toNumber(v); ok {
		return n.sign() != 0
	}
	return true
}

// text is Python's str(v).
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return repr(v)
}

func repr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return reprString(x)
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = repr(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		// A decoded map has lost its key order: sorted is the stable choice.
		parts := make([]string, 0, len(x))
		for _, key := range sortedKeys(x) {
			parts = append(parts, reprString(key)+": "+repr(x[key]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if n, ok := toNumber(v); ok {
		return n.String()
	}
	return fmt.Sprint(v)
}

func reprString(s string) string {
	quote := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}

// valueKey names a value so that two values share a name exactly when Python
// calls them equal: 21 and 21.0 do, 21 and "21" do not.
func valueKey(v any) string {
	switch x := v.(type) {
	case nil:
		return "z"
	case bool:
		if x {
			return "n1"
		}
		return "n0"
	case string:
		return "s" + x
	}
	if n, ok := toNumber(v); ok {
		if n.i == nil && n.f == math.Trunc(n.f) && !math.IsInf(n.f, 0) {
			return "n" + n.truncate().String()
		}
		return "n" + n.String()
	}
	return "o" + repr(v)
}

func same(a, b any) bool { return valueKey(a) == valueKey(b) }

// field is a string field of a record, "" when absent or not a string.
func field(rec Event, name string) string {
	s, _ := rec[name].(string)
	return s
}

// textKey is an issue or PR value as the text it is matched by; false when
// absent.
func textKey(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	return text(v), true
}

// label is a logged field as counted: absent is "none".
func label(v any) string {
	if v == nil {
		return "none"
	}
	return text(v)
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// firstRunes is s[:n] over characters.
func firstRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// splitLines is Python's str.splitlines().
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, s[start:i])
			i += size
			start = i
		case '\r':
			lines = append(lines, s[start:i])
			i++
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
		default:
			i += size
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// isSpace is Python's str.isspace() for one character.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func trimSpace(s string) string { return strings.TrimFunc(s, isSpace) }

// printable keeps the characters Python's isprintable() accepts.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

// ── ordered maps and JSON ────────────────────────────────────────────────────

type orderedEntry[K comparable, V any] struct {
	key   K
	value V
}

// orderedMap is a dict: it iterates in the order its keys were first set, and
// setting a key again keeps its place. Reports print in that order.
type orderedMap[K comparable, V any] struct {
	index map[K]*list.Element
	order *list.List
}

func newOrdered[K comparable, V any]() *orderedMap[K, V] {
	return &orderedMap[K, V]{index: map[K]*list.Element{}, order: list.New()}
}

func (m *orderedMap[K, V]) get(key K) (V, bool) {
	if e, ok := m.index[key]; ok {
		return e.Value.(*orderedEntry[K, V]).value, true
	}
	var zero V
	return zero, false
}

func (m *orderedMap[K, V]) has(key K) bool {
	_, ok := m.index[key]
	return ok
}

func (m *orderedMap[K, V]) set(key K, value V) {
	if e, ok := m.index[key]; ok {
		e.Value.(*orderedEntry[K, V]).value = value
		return
	}
	m.index[key] = m.order.PushBack(&orderedEntry[K, V]{key: key, value: value})
}

func (m *orderedMap[K, V]) pop(key K) (V, bool) {
	value, ok := m.get(key)
	if ok {
		m.order.Remove(m.index[key])
		delete(m.index, key)
	}
	return value, ok
}

func (m *orderedMap[K, V]) popOldest() {
	if e := m.order.Front(); e != nil {
		delete(m.index, e.Value.(*orderedEntry[K, V]).key)
		m.order.Remove(e)
	}
}

func (m *orderedMap[K, V]) size() int { return m.order.Len() }

func (m *orderedMap[K, V]) entries() []orderedEntry[K, V] {
	out := make([]orderedEntry[K, V], 0, m.order.Len())
	for e := m.order.Front(); e != nil; e = e.Next() {
		out = append(out, *e.Value.(*orderedEntry[K, V]))
	}
	return out
}

// tally counts names in the order they are first seen.
type tally struct{ counts *orderedMap[string, int] }

func newTally() *tally { return &tally{counts: newOrdered[string, int]()} }

func (t *tally) add(name string) {
	n, _ := t.counts.get(name)
	t.counts.set(name, n+1)
}

func (t *tally) object() object {
	out := object{}
	for _, e := range t.counts.entries() {
		out = append(out, member{e.key, e.value})
	}
	return out
}

type member struct {
	key   string
	value any
}

// object is a JSON object that keeps its order.
type object []member

func (o object) get(key string) (any, bool) {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].key == key {
			return o[i].value, true
		}
	}
	return nil, false
}

// Document is a finished report whose shape follows the log, as an ordered
// JSON object.
type Document struct{ root object }

// JSON is the report on one line, as Talos prints it with --json.
func (d Document) JSON() string { return dumps(d.root, false) }

// SortedJSON is the report with its keys in order at every level.
func (d Document) SortedJSON() string { return dumps(d.root, true) }

// Get follows keys into the report. An object answers as a Document, a list as
// []any, a figure as Number, an unrecorded value as nil. False when a key is
// not there.
func (d Document) Get(keys ...string) (any, bool) {
	var v any = d.root
	for _, key := range keys {
		o, ok := v.(object)
		if !ok {
			return nil, false
		}
		if v, ok = o.get(key); !ok {
			return nil, false
		}
	}
	return public(v), true
}

func public(v any) any {
	switch x := v.(type) {
	case object:
		return Document{root: x}
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = public(item)
		}
		return out
	case *Number:
		if x == nil {
			return nil
		}
		return *x
	}
	if n, ok := toNumber(v); ok {
		return n
	}
	return v
}

// dumps is Python's json.dumps: ", " and ": " separators, ASCII only.
func dumps(v any, sorted bool) string {
	var b strings.Builder
	writeJSON(&b, v, sorted)
	return b.String()
}

func writeJSON(b *strings.Builder, v any, sorted bool) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		writeJSONString(b, x)
	case *Number:
		if x == nil {
			b.WriteString("null")
			return
		}
		b.WriteString(x.String())
	case *float64:
		if x == nil {
			b.WriteString("null")
			return
		}
		b.WriteString(floatText(*x))
	case *int:
		if x == nil {
			b.WriteString("null")
			return
		}
		b.WriteString(strconv.Itoa(*x))
	case float64:
		b.WriteString(floatText(x))
	case object:
		members := x
		if sorted {
			members = append(object{}, x...)
			sort.SliceStable(members, func(i, j int) bool { return members[i].key < members[j].key })
		}
		b.WriteByte('{')
		for i, m := range members {
			if i > 0 {
				b.WriteString(", ")
			}
			writeJSONString(b, m.key)
			b.WriteString(": ")
			writeJSON(b, m.value, sorted)
		}
		b.WriteByte('}')
	case map[string]any:
		members := make(object, 0, len(x))
		for _, key := range sortedKeys(x) {
			members = append(members, member{key, x[key]})
		}
		writeJSON(b, members, sorted)
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeJSON(b, item, sorted)
		}
		b.WriteByte(']')
	case []string:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = item
		}
		writeJSON(b, items, sorted)
	case []int64:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = item
		}
		writeJSON(b, items, sorted)
	default:
		if n, ok := toNumber(v); ok {
			b.WriteString(n.String())
			return
		}
		data, err := json.Marshal(v)
		if err != nil {
			data = []byte("null")
		}
		b.Write(data)
	}
}

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= ' ' && r <= '~':
				b.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

var errNotJSON = errors.New("analytics: not one JSON value")

// loads parses one JSON value and keeps every member of an object in order,
// repeated keys included. Numbers keep their text.
func loads(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errNotJSON
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errNotJSON
	}
	return v, nil
}

func decodeOrdered(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		out := object{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errNotJSON
			}
			value, err := decodeOrdered(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, member{name, value})
		}
		_, err := dec.Token()
		return out, err
	case '[':
		out := []any{}
		for dec.More() {
			value, err := decodeOrdered(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		_, err := dec.Token()
		return out, err
	}
	return nil, errNotJSON
}

// unordered turns a parsed value into what encoding/json would have decoded.
func unordered(v any) any {
	switch x := v.(type) {
	case object:
		out := make(map[string]any, len(x))
		for _, m := range x {
			out[m.key] = unordered(m.value)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = unordered(item)
		}
		return out
	}
	return v
}

// ── the event rules every report shares ──────────────────────────────────────

// automaticSkip is a gate's own decision marked automatic, such as the docs
// gate's skip: no runner ran, so it is no stage run. The rule is the budget's.
func automaticSkip(rec Event) bool { return events.Event(rec).AutomaticSkip() }

var (
	// notStageRuns are dispatch and write markers, run stops, hand notes,
	// finding outcomes, grades and handoffs: none is another stage run.
	notStageRuns = []string{"stage_start", "stage_effect", "run_end", "hand_note", "finding_outcome",
		"scorer", "engineering_handoff", "stage_interrupted"}
	// findingCauses are the causes a blocking finding may carry.
	findingCauses = []string{"spec-gap", "missed-case", "two-sources-of-truth", "test-gap",
		"environment", "false-alarm"}
	// notFindings are a judgment's marker rows: nothing to report, or findings
	// that could not be read.
	notFindings = []string{"reviewed", "unreadable"}

	reviewRoles   = []string{"reviewer", "security", "adversarial"}
	gateRoles     = []string{"reviewer", "security", "adversarial", "qa"}
	blockVerdicts = []string{"CHANGES", "FINDINGS", "FAIL"}
	restamps      = []string{"RESTAMP_PASS", "RESTAMP_FAIL"}

	// verdicts lists what each role may decide; silentRoles may also end with
	// no verdict at all.
	verdicts = map[string][]string{
		"validator":   {"CONFIRMED", "ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT"},
		"developer":   {"PR_OPENED"},
		"qa":          {"PASS", "FAIL", "RESTAMP_PASS", "RESTAMP_FAIL"},
		"reviewer":    {"APPROVED", "CHANGES", "RESTAMP_PASS", "RESTAMP_FAIL"},
		"security":    {"CLEAR", "FINDINGS", "RESTAMP_PASS", "RESTAMP_FAIL"},
		"adversarial": {"CLEAR", "FINDINGS", "RESTAMP_PASS", "RESTAMP_FAIL"},
		"docs":        {"RESTAMP_PASS", "RESTAMP_FAIL"},
		"pm":          {}, "planner": {}, "designer": {}, "threat": {},
	}
	silentRoles = []string{"docs", "pm", "planner", "designer", "threat"}

	runPattern      = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,100}$`)
	dispatchPattern = regexp.MustCompile(`^[0-9]+(?:-[0-9]+)*$`)
	shaPattern      = regexp.MustCompile(`^[a-f0-9]{40}$`)
	digestPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)

	ciPendingSummary = regexp.MustCompile(`^[\s\v\x1c-\x1f\x{85}\p{Z}]*FAIL:[\s\v\x1c-\x1f\x{85}\p{Z}]+ci-pending(?:[\s\v\x1c-\x1f\x{85}\p{Z}]|$)`)
	titledSubject    = regexp.MustCompile(`^(.*) \(#([0-9]+)\)$`)
	quotedNumber     = regexp.MustCompile(`#([0-9]+)`)
)

// matches says whether v is a string the whole of which fits the pattern.
func matches(pattern *regexp.Regexp, v any) bool {
	s, ok := v.(string)
	return ok && pattern.MatchString(s)
}

func isRole(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, ok = verdicts[s]
	return ok
}

// isDispatchID also bounds the length, which the pattern leaves open.
func isDispatchID(v any) bool {
	s, ok := v.(string)
	return ok && len(s) <= 80 && dispatchPattern.MatchString(s)
}

// ciPending says whether a QA FAIL is only a wait for checks: it has a token
// cost but is neither a review nor a defect. Older events carry the marker in
// the verdict line alone.
func ciPending(rec Event) bool {
	return field(rec, "reason") == "ci-pending" || matches(ciPendingSummary, rec["summary"])
}

// findingState is a finding's outcome: the reviewer's verified one wins, until
// then the developer's word.
func findingState(rec Event) any {
	outcome := field(rec, "outcome")
	if outcome != "fixed" && outcome != "rejected" {
		switch reply := field(rec, "reply"); reply {
		case "wrong", "intentional", "not-worth-it":
			return reply
		}
	}
	return rec["outcome"]
}

// findingViews are the finding_outcome records as readers count them. A record
// with no task is itself an outcome; a head-bound one is one state of a task,
// of which the latest per stage counts, and a marker row is no finding.
func findingViews(records []Event) []Event {
	var out []Event
	latest := newOrdered[string, Event]()
	for _, rec := range records {
		if field(rec, "event") != "finding_outcome" {
			continue
		}
		if _, bound := rec["task"]; !bound {
			out = append(out, rec)
			continue
		}
		if contains(notFindings, field(rec, "outcome")) {
			continue
		}
		var key strings.Builder
		for _, name := range []string{"repo", "issue", "pr", "stage", "task"} {
			part, ok := textKey(rec[name])
			fmt.Fprintf(&key, "%t%q,", ok, part)
		}
		latest.set(key.String(), rec)
	}
	for _, e := range latest.entries() {
		out = append(out, e.value)
	}
	return out
}

// mergedRun is one merged (issue, PR), at its first record that counts.
type mergedRun struct {
	rec      Event
	issue    string
	hasIssue bool
	pr       string
}

func mergedRuns(records []Event, keep func(Event) bool) []mergedRun {
	type run struct {
		issue    string
		hasIssue bool
		pr       string
	}
	seen := map[run]bool{}
	var out []mergedRun
	for _, rec := range records {
		if field(rec, "event") != "merged" || field(rec, "role") != "orchestrator" || rec["pr"] == nil || !keep(rec) {
			continue
		}
		issue, hasIssue := textKey(rec["issue"])
		key := run{issue, hasIssue, text(rec["pr"])}
		if !seen[key] {
			seen[key] = true
			out = append(out, mergedRun{rec, issue, hasIssue, key.pr})
		}
	}
	return out
}

// developerRuns counts the developer events that name each PR.
func developerRuns(records []Event) map[string]int {
	runs := map[string]int{}
	for _, rec := range records {
		if pr, ok := textKey(rec["pr"]); ok && field(rec, "event") == "developer" {
			runs[pr]++
		}
	}
	return runs
}

// fixRounds are the developer runs on a PR after its first one.
func fixRounds(runs map[string]int, pr string) int {
	return max(runs[pr]-1, 0)
}

// doneFold tells the second record of one stage run. The code driver writes
// two: the runner's stage_complete with the usage, then `done`'s <role> event
// with the verdict and no usage. A stage_complete stays open per issue and role
// until the role's next event; its PR is null on the developer's first run.
type doneFold struct{ pending *orderedMap[[2]string, any] }

func newDoneFold() *doneFold { return &doneFold{pending: newOrdered[[2]string, any]()} }

// folds is asked about every stage run in file order.
func (f *doneFold) folds(rec Event) bool {
	key := [2]string{valueKey(rec["issue"]), valueKey(rec["role"])}
	if field(rec, "event") == "stage_complete" {
		f.pending.set(key, rec["pr"])
		return false
	}
	open, ok := f.pending.pop(key)
	if !ok || !same(rec["event"], rec["role"]) || (open != nil && !same(open, rec["pr"])) {
		return false
	}
	for _, name := range []string{"tokens", "tool_uses", "duration_s"} {
		if figureOf(rec[name]) != nil {
			return false
		}
	}
	return true
}

// reverted is the day each known PR was first reverted, from the default
// branch's commits, newest first. A `Revert "<title>"` commit counts against
// the listed `<title> (#<pr>)` subject nearest after it, else nearest before
// it, else the last number inside the quotes. What follows the closing quote is
// the revert's own number and is never read.
func reverted(commits []Commit, known map[string]bool) map[string]time.Time {
	type place struct {
		at int
		pr string
	}
	titled := map[string][]place{}
	for i, c := range commits {
		if m := titledSubject.FindStringSubmatch(c.Subject); m != nil {
			titled[m[1]] = append(titled[m[1]], place{i, m[2]})
		}
	}
	first := map[string]time.Time{}
	for i, c := range commits {
		quoted, ok := strings.CutPrefix(c.Subject, `Revert "`)
		if !ok {
			continue
		}
		if end := strings.LastIndexByte(quoted, '"'); end >= 0 {
			quoted = quoted[:end]
		}
		pr := ""
		if found := titled[quoted]; len(found) > 0 {
			pr = found[len(found)-1].pr
			for _, p := range found {
				if p.at > i {
					pr = p.pr
					break
				}
			}
		} else if numbers := quotedNumber.FindAllStringSubmatch(quoted, -1); len(numbers) > 0 {
			pr = numbers[len(numbers)-1][1]
		}
		earliest(first, pr, c.Date, known)
	}
	return first
}

// fixedForward is the day each known PR was first fixed forward.
func fixedForward(entries []Regression, known map[string]bool) map[string]time.Time {
	first := map[string]time.Time{}
	for _, e := range entries {
		earliest(first, e.Regresses, e.Date, known)
	}
	return first
}

func earliest(first map[string]time.Time, pr, date string, known map[string]bool) {
	day, ok := parseDay(firstRunes(date, 10))
	if !ok || pr == "" || !known[pr] {
		return
	}
	if old, seen := first[pr]; !seen || day.Before(old) {
		first[pr] = day
	}
}

// ── dates ────────────────────────────────────────────────────────────────────

const dayLayout = "2006-01-02"

// parseDay reads a real YYYY-MM-DD date and nothing else.
func parseDay(s string) (time.Time, bool) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' || !isDigits(s[:4]) || !isDigits(s[5:7]) || !isDigits(s[8:]) {
		return time.Time{}, false
	}
	day, err := time.Parse(dayLayout, s)
	return day, err == nil && day.Year() >= 1
}

// dayOf is the calendar day an event's own timestamp names, in no time zone.
func dayOf(rec Event) (time.Time, bool) {
	ts, ok := rec["ts"].(string)
	if !ok {
		return time.Time{}, false
	}
	return parseDay(firstRunes(ts, 10))
}

func weekOf(day time.Time) string {
	year, week := day.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

var (
	clockPattern  = regexp.MustCompile(`^([0-9]{2})(?::([0-9]{2})(?::([0-9]{2})(?:\.([0-9]{3}|[0-9]{6}))?)?)?$`)
	offsetPattern = regexp.MustCompile(`^([0-9]{2}):([0-9]{2})(?::([0-9]{2})(?:\.([0-9]{6}))?)?$`)
)

// parseInstant reads an ISO timestamp as Python 3.9's fromisoformat does. A
// closing Z is UTC. aware is false when no offset is given: the value then has
// no instant, and is returned as if it were UTC.
func parseInstant(s string) (at time.Time, aware, ok bool) {
	if trimmed, zulu := strings.CutSuffix(s, "Z"); zulu {
		s = trimmed + "+00:00"
	}
	if len(s) < 10 {
		return time.Time{}, false, false
	}
	day, valid := parseDay(s[:10])
	if !valid {
		return time.Time{}, false, false
	}
	if len(s) == 10 {
		return day, false, true
	}
	// Any one character may stand between the date and the time.
	_, size := utf8.DecodeRuneInString(s[10:])
	clock := s[10+size:]
	zone := time.UTC
	if i := strings.LastIndexAny(clock, "+-"); i >= 0 {
		m := offsetPattern.FindStringSubmatch(clock[i+1:])
		if m == nil {
			return time.Time{}, false, false
		}
		seconds := atoi(m[1])*3600 + atoi(m[2])*60 + atoi(m[3])
		if atoi(m[1]) > 23 || atoi(m[2]) > 59 || atoi(m[3]) > 59 {
			return time.Time{}, false, false
		}
		if clock[i] == '-' {
			seconds = -seconds
		}
		zone, aware = time.FixedZone("", seconds), true
		clock = clock[:i]
	}
	m := clockPattern.FindStringSubmatch(clock)
	if m == nil || atoi(m[1]) > 23 || atoi(m[2]) > 59 || atoi(m[3]) > 59 {
		return time.Time{}, false, false
	}
	micros := atoi((m[4] + "000000")[:6])
	return time.Date(day.Year(), day.Month(), day.Day(), atoi(m[1]), atoi(m[2]), atoi(m[3]), micros*1000, zone), aware, true
}

// atoi reads digits a pattern has already checked; "" is 0.
func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// isoTime is Python's datetime.isoformat(): microseconds only when there are
// any, always with the offset.
func isoTime(t time.Time) string {
	out := t.Format("2006-01-02T15:04:05")
	if micros := t.Nanosecond() / 1000; micros != 0 {
		out += fmt.Sprintf(".%06d", micros)
	}
	_, offset := t.Zone()
	sign := '+'
	if offset < 0 {
		sign, offset = '-', -offset
	}
	out += fmt.Sprintf("%c%02d:%02d", sign, offset/3600, offset/60%60)
	if offset%60 != 0 {
		out += fmt.Sprintf(":%02d", offset%60)
	}
	return out
}
