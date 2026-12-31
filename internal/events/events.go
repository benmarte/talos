// Package events reads, writes, summarises and follows the Talos events log,
// <git common dir>/talos/events.jsonl: one JSON object per line, appended by
// every stage, run and hand intervention.
//
// Rows are read by the rules of Talos v0.29.0 (scripts/talos_events.py), so a
// log written by the shell pipeline and a log written by this package are the
// same log. The package runs on macOS and Linux.
package events

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultPath is the default events.path, relative to the git common dir.
	DefaultPath = "talos/events.jsonl"

	// MaxRowBytes bounds one row, terminator included. A longer row is skipped
	// and counted once, and Append refuses to write one.
	MaxRowBytes = 8 << 20

	readBuffer = 64 << 10

	// Python refuses to read a longer integer, so such a row was never valid.
	maxIntDigits = 4300
)

var (
	// ErrUntrustedPath reports a log that this package will not open: a symbolic
	// link, not a regular file, owned by another user, writable by every user, or
	// configured outside the git common dir.
	ErrUntrustedPath = errors.New("events: untrusted path")

	// ErrNoRepository reports a directory that is in no git checkout.
	ErrNoRepository = errors.New("events: not in a git repository")

	// ErrInvalid reports an argument that the event's schema does not allow.
	ErrInvalid = errors.New("events: invalid argument")
)

// Event is one row of the log, as recorded. JSON numbers are json.Number,
// so an integer keeps every digit and a float stays a float. Non-finite
// Python constants in identity fields remain distinct from a genuine null
// for replay but marshal as null.
//
// A key that is absent, a null and a figure that is not a finite non-negative
// number all mean "unrecorded", never zero; use Amount, Int, Key and Text to
// tell them apart from a recorded value.
type Event map[string]any

// notStageRuns are the events that mark, annotate or grade a stage run and are
// not one themselves.
var notStageRuns = map[string]bool{
	"stage_start": true, "stage_effect": true, "run_end": true, "hand_note": true, "finding_outcome": true,
	"scorer": true, "engineering_handoff": true, "stage_interrupted": true,
}

// Read returns the rows of the log at path, oldest first, which is file order.
//
// The int counts the skipped rows: every non-blank line that is not one JSON
// object (malformed, truncated, a list, a bare value, or longer than
// MaxRowBytes). Blank lines are neither returned nor counted. A last line with
// no newline is returned when it is a complete object and counted otherwise.
//
// A log that does not exist is an empty log: no rows and no error. A log that
// exists and cannot be read, or that is not trusted (ErrUntrustedPath), is an
// error, returned with whatever was read before it, so that "unreadable" is
// never mistaken for "nothing recorded".
func Read(path string) ([]Event, int, error) {
	events, skipped, tail, at, err := load(path)
	if err != nil {
		return events, skipped, err
	}
	if at.skip || isBlank(tail) {
		return events, skipped, nil
	}
	if e, ok := ParseRow(tail); ok {
		return append(events, e), skipped, nil
	}
	return events, skipped + 1, nil
}

// Snapshot is Read for a caller that goes on with Watch: it returns only rows
// whose line is complete, and the ID to pass as Watch's after. Every later row
// is then delivered exactly once, with none missed in between.
func Snapshot(path string) ([]Event, int, string, error) {
	events, skipped, _, at, err := load(path)
	return events, skipped, at.id(), err
}

func load(path string) (events []Event, skipped int, tail []byte, at *cursor, err error) {
	at = newCursor()
	f, info, err := openLog(path)
	if isMissing(err) {
		return nil, 0, nil, at, nil
	}
	if err != nil {
		return nil, 0, nil, at, fmt.Errorf("events: open log: %w", err)
	}
	defer f.Close()
	// The size at open bounds the read: a row appended later belongs to the
	// next read, not half of it to this one.
	body := io.NewSectionReader(f, 0, info.Size())
	tail, skipped, err = scanRows(body, at, func(e Event) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		err = fmt.Errorf("events: read log: %w", err)
	}
	return events, skipped, tail, at, err
}

// ParseRow decodes one line. It is false for a line that is blank, not valid
// JSON, or JSON that is not an object.
//
// The dialect is Python's: undecodable bytes read as U+FFFD, and the bare words
// NaN, Infinity and -Infinity are accepted as unrecorded figures.
func ParseRow(line []byte) (Event, bool) {
	if !utf8.Valid(line) {
		line = replaceInvalid(line)
	}
	e, ok := decodeRow(line)
	if ok {
		return e, true
	}
	return decodeNonFinite(line)
}

func decodeRow(line []byte) (Event, bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var e Event
	if err := dec.Decode(&e); err != nil || e == nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	if len(line) > maxIntDigits && hasHugeInt(map[string]any(e)) {
		return nil, false
	}
	return e, true
}

func hasHugeInt(v any) bool {
	switch x := v.(type) {
	case json.Number:
		return isInteger(string(x)) && len(strings.TrimPrefix(string(x), "-")) > maxIntDigits
	case map[string]any:
		for _, one := range x {
			if hasHugeInt(one) {
				return true
			}
		}
	case []any:
		for _, one := range x {
			if hasHugeInt(one) {
				return true
			}
		}
	}
	return false
}

// A non-finite number is not a missing identity. Keep it only where replay
// distinguishes a present, invalid value from an optional null.
type nonFinite string

func (nonFinite) MarshalJSON() ([]byte, error) {
	return []byte("null"), nil
}

// decodeNonFinite rewrites Python constants outside strings as null for the
// JSON decoder. Track top-level keys so nested values and duplicate keys
// follow the same rules as an ordinary row.
func decodeNonFinite(line []byte) (Event, bool) {
	var out []byte
	var invalid map[string]nonFinite
	var field string
	kept, depth, start := 0, 0, 0
	inString := false
	for i := 0; i < len(line); i++ {
		if inString {
			switch line[i] {
			case '\\':
				i++
			case '"':
				inString = false
			}
			continue
		}
		switch line[i] {
		case '"':
			inString = true
			start = i
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ':':
			if depth == 1 {
				if err := json.Unmarshal(line[start:i], &field); err != nil {
					return nil, false
				}
				delete(invalid, field)
			}
		}
		for _, word := range []string{"NaN", "Infinity", "-Infinity"} {
			if bytes.HasPrefix(line[i:], []byte(word)) {
				if depth == 1 {
					switch field {
					case "repo", "dispatch_id", "pr", "input_sha", "verdict", "reason":
						if invalid == nil {
							invalid = make(map[string]nonFinite)
						}
						invalid[field] = nonFinite(word)
					}
				}
				out = append(out, line[kept:i]...)
				out = append(out, "null"...)
				i += len(word) - 1
				kept = i + 1
				break
			}
		}
	}
	if out == nil {
		return nil, false
	}
	e, ok := decodeRow(append(out, line[kept:]...))
	if !ok {
		return nil, false
	}
	for key, value := range invalid {
		e[key] = value
	}
	return e, true
}

// replaceInvalid decodes line as UTF-8 with one U+FFFD per undecodable
// sequence, where a truncated character is one sequence.
func replaceInvalid(line []byte) []byte {
	out := make([]byte, 0, len(line)+16)
	for len(line) > 0 {
		r, size := utf8.DecodeRune(line)
		if r != utf8.RuneError || size > 1 {
			out = append(out, line[:size]...)
			line = line[size:]
			continue
		}
		out = utf8.AppendRune(out, utf8.RuneError)
		line = line[invalidLength(line):]
	}
	return out
}

// invalidLength is the length of the longest prefix of b, which does not start
// a valid character, that could have started one.
func invalidLength(b []byte) int {
	low, high, want := byte(0x80), byte(0xBF), 0
	switch lead := b[0]; {
	case lead >= 0xE0 && lead <= 0xEF:
		want = 2
		if lead == 0xE0 {
			low = 0xA0
		} else if lead == 0xED {
			high = 0x9F
		}
	case lead >= 0xF0 && lead <= 0xF4:
		want = 3
		if lead == 0xF0 {
			low = 0x90
		} else if lead == 0xF4 {
			high = 0x8F
		}
	}
	n := 1
	for n < want && n < len(b) && b[n] >= low && b[n] <= high {
		n++
		low, high = 0x80, 0xBF
	}
	return n
}

func isBlank(line []byte) bool {
	return len(bytes.TrimLeftFunc(line, isSpace)) == 0
}

// isSpace is Python's str.isspace, which also counts the four separators.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1C && r <= 0x1F)
}

// cursor is a position in a log: how many bytes were consumed and what they
// were. The digest is what makes a position checkable after a restart, a
// rotation or a truncation.
type cursor struct {
	offset int64
	sum    hash.Hash
	skip   bool // inside a row that is already over MaxRowBytes
}

func newCursor() *cursor {
	return &cursor{sum: sha256.New()}
}

func (c *cursor) id() string {
	return fmt.Sprintf("%d-%x", c.offset, c.sum.Sum(nil)[:16])
}

// take consumes one piece of the log. It returns the event the piece completes,
// if any, and whether the piece is a row to count as skipped.
func (c *cursor) take(piece []byte, ended bool) (Event, bool) {
	c.offset += int64(len(piece))
	c.sum.Write(piece)
	counted := c.skip
	c.skip = !ended
	if counted {
		return nil, false
	}
	if !ended {
		return nil, true
	}
	if isBlank(piece) {
		return nil, false
	}
	e, ok := ParseRow(piece)
	return e, !ok
}

// scanRows feeds the complete lines of r to at and each of their events to
// each. The returned tail is the last, unterminated line, which at did not
// consume.
func scanRows(r io.Reader, at *cursor, each func(Event) error) ([]byte, int, error) {
	rows := &rowReader{src: bufio.NewReaderSize(r, readBuffer)}
	skipped := 0
	for {
		piece, ended, err := rows.next()
		if err == io.EOF {
			return piece, skipped, nil
		}
		if err != nil {
			return nil, skipped, err
		}
		e, bad := at.take(piece, ended)
		if bad {
			skipped++
			continue
		}
		if e == nil {
			continue
		}
		if err := each(e); err != nil {
			return nil, skipped, err
		}
	}
}

// rowReader cuts a log into lines. A line ends at \n, \r or \r\n, as in Python's
// text mode; the \n of a \r\n comes out as a blank line of its own.
type rowReader struct {
	src *bufio.Reader
	buf []byte
}

// next returns the next line with its terminator (true), or the first
// MaxRowBytes of a longer one (false). At the end of the input it returns io.EOF
// with the unterminated rest. The slice is valid until the next call.
func (r *rowReader) next() ([]byte, bool, error) {
	r.buf = r.buf[:0]
	for {
		if _, err := r.src.Peek(1); err != nil {
			return r.buf, false, err
		}
		chunk, err := r.src.Peek(r.src.Buffered())
		if err != nil {
			return r.buf, false, err
		}
		if room := MaxRowBytes - len(r.buf); len(chunk) > room {
			chunk = chunk[:room]
		}
		end := bytes.IndexAny(chunk, "\r\n")
		if end >= 0 {
			chunk = chunk[:end+1]
		}
		r.buf = append(r.buf, chunk...)
		if _, err := r.src.Discard(len(chunk)); err != nil {
			return r.buf, false, err
		}
		if end >= 0 || len(r.buf) == MaxRowBytes {
			return r.buf, end >= 0, nil
		}
	}
}

// openLog opens a log for reading without following a link in its last
// component or blocking on a device, and checks the opened file, not the name.
func openLog(path string) (*os.File, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, linkError(path, err)
	}
	info, err := f.Stat()
	if err == nil {
		err = checkLog(path, info, false)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func linkError(path string, err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return untrusted(path, "is a symbolic link")
	}
	return err
}

func untrusted(path, why string) error {
	return fmt.Errorf("%w: %s %s", ErrUntrustedPath, path, why)
}

// checkLog refuses a file that someone else could have written. A writer must
// own the log; a reader may also read root's, and root may read anyone's.
func checkLog(path string, info fs.FileInfo, write bool) error {
	if !info.Mode().IsRegular() {
		return untrusted(path, "is not a regular file")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return untrusted(path, "has no known owner")
	}
	me := uint32(os.Geteuid())
	if st.Uid != me && (write || (st.Uid != 0 && me != 0)) {
		return untrusted(path, fmt.Sprintf("is owned by uid %d, not by uid %d", st.Uid, me))
	}
	if info.Mode().Perm()&0o002 != 0 {
		return untrusted(path, "is writable by every user")
	}
	return nil
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// ResolvePath returns the absolute path of the log that events.path names.
//
// An empty value is DefaultPath. A relative one is under commonDir, the git
// common dir, which it may leave neither by its text ("../x") nor through a
// symbolic link (ErrUntrustedPath). An absolute one is used as it is, as the
// v0.29.0 writers do. The log and its directory need not exist.
func ResolvePath(commonDir, eventsPath string) (string, error) {
	if eventsPath == "" {
		eventsPath = DefaultPath
	}
	if filepath.IsAbs(eventsPath) {
		return filepath.Clean(eventsPath), nil
	}
	if !filepath.IsLocal(eventsPath) || filepath.Clean(eventsPath) == "." {
		return "", untrusted(eventsPath, "leaves the git common dir")
	}
	base, err := filepath.Abs(commonDir)
	if err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	log := filepath.Join(base, eventsPath)
	for dir := filepath.Dir(log); dir != base; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); isMissing(err) {
			continue // Append creates it, as a plain directory
		} else if err != nil {
			return "", fmt.Errorf("events: resolve log: %w", err)
		}
		// The deepest directory that exists settles where the log lands. A
		// dangling link exists too, and resolves to nothing: refuse it.
		landed, err := filepath.EvalSymlinks(dir)
		if err != nil || !within(base, landed) {
			return "", untrusted(eventsPath, "resolves outside the git common dir")
		}
		break
	}
	return log, nil
}

func within(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && filepath.IsLocal(rel)
}

// CommonDir returns the git common dir of the checkout that holds dir, read
// from the files git keeps: every linked worktree of a repository has the same
// one. It starts no process and ignores GIT_DIR.
func CommonDir(dir string) (string, error) {
	top, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	for {
		dot := filepath.Join(top, ".git")
		info, err := os.Stat(dot)
		if err == nil {
			common := dot
			if !info.IsDir() {
				if common, err = linkedCommonDir(top, dot); err != nil {
					return "", err
				}
			}
			landed, err := filepath.EvalSymlinks(common)
			if err != nil {
				return "", fmt.Errorf("events: git common dir: %w", err)
			}
			return landed, nil
		}
		if !isMissing(err) {
			return "", fmt.Errorf("events: git common dir: %w", err)
		}
		parent := filepath.Dir(top)
		if parent == top {
			return "", ErrNoRepository
		}
		top = parent
	}
}

// linkedCommonDir follows the .git file of a linked worktree or a submodule.
func linkedCommonDir(top, dot string) (string, error) {
	data, err := os.ReadFile(dot)
	if err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	name, ok := strings.CutPrefix(line, "gitdir:")
	gitDir := strings.TrimSpace(name)
	if !ok || gitDir == "" {
		return "", ErrNoRepository
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(top, gitDir)
	}
	data, err = os.ReadFile(filepath.Join(gitDir, "commondir"))
	if isMissing(err) {
		return gitDir, nil // a submodule: its git dir is its own common dir
	}
	if err != nil {
		return "", fmt.Errorf("events: git common dir: %w", err)
	}
	common := strings.TrimSpace(string(data))
	if common == "" {
		return gitDir, nil
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return common, nil
}

// AutomaticSkip is true for a proven automatic gate decision: the docs gate's
// own "no docs stage needed" stamp, marked "automatic": true when written.
// No runner ran, so it is no stage run and carries no usage. A docs row
// without the marker, or with any usage, runner, model or dispatch, is a
// stage run as before, and its missing usage stays unrecorded.
func (e Event) AutomaticSkip() bool {
	if e["automatic"] != true || e.Kind() != "docs" || e.Role() != "docs" {
		return false
	}
	for _, key := range []string{"tokens", "tool_uses", "duration_s", "input_tokens", "output_tokens",
		"cache_write_tokens", "cache_read_tokens", "model", "runner", "dispatch_id"} {
		if e[key] != nil {
			return false
		}
	}
	return true
}

// notStageRun: a marker, annotation or grade, or a gate's automatic decision.
func notStageRun(e Event) bool { return notStageRuns[e.Kind()] || e.AutomaticSkip() }

// Kind is the event's name, "" when it has none.
func (e Event) Kind() string {
	name, _ := e["event"].(string)
	return name
}

// Role is the role the event is recorded under, "" when it has none.
func (e Event) Role() string {
	role, _ := e["role"].(string)
	return role
}

// Text is a field that holds a string.
func (e Event) Text(key string) (string, bool) {
	text, ok := e[key].(string)
	return text, ok
}

// Key is a field as the text it is matched by, so issue 24 and issue "24" are
// the same issue. It is false for a field that is absent or null.
func (e Event) Key(key string) (string, bool) {
	v := e[key]
	if v == nil {
		return "", false
	}
	return pythonText(v), true
}

// Int is a field that holds an integer. 5.0, "5" and true are not integers.
func (e Event) Int(key string) (int64, bool) {
	return wholeNumber(e[key])
}

// Amount is a recorded figure: a finite number that is not negative. It is
// false for anything else, which means unrecorded and is not a zero.
func (e Event) Amount(key string) (float64, bool) {
	return amount(e[key])
}

// Time is the event's ts, read to the second as UTC.
func (e Event) Time() (time.Time, bool) {
	ts, _ := e["ts"].(string)
	if len(ts) < 19 {
		return time.Time{}, false
	}
	at, err := time.Parse("2006-01-02T15:04:05", ts[:19])
	return at, err == nil
}

// Line is the event as `pipeline-events.sh list` prints it: ts, event, role,
// issue, pr, verdict and the first 80 characters of the summary, tab-separated.
func (e Event) Line() string {
	cells := make([]string, 0, 7)
	for _, key := range []string{"ts", "event", "role", "issue", "pr", "verdict"} {
		text, _ := e.Key(key)
		cells = append(cells, text)
	}
	summary, _ := e.Text("summary")
	return strings.Join(append(cells, cutRunes(summary, 80)), "\t")
}

// Filter selects rows. The zero value selects every row.
type Filter struct {
	// Since keeps rows whose ts is a string at or after this ISO prefix.
	Since string
	// Issue and PR keep rows whose issue or pr, as text, is this one.
	Issue string
	PR    string
	Role  string
	// Kinds keeps rows whose event is one of these names.
	Kinds []string
	// Last keeps only the last n selected rows, when positive.
	Last int
}

// Match reports whether the row passes every filter but Last.
func (f Filter) Match(e Event) bool {
	if f.Since != "" {
		if ts, ok := e.Text("ts"); !ok || ts < f.Since {
			return false
		}
	}
	if f.Issue != "" && !e.keyIs("issue", f.Issue) {
		return false
	}
	if f.PR != "" && !e.keyIs("pr", f.PR) {
		return false
	}
	if f.Role != "" && e.Role() != f.Role {
		return false
	}
	if len(f.Kinds) == 0 {
		return true
	}
	for _, kind := range f.Kinds {
		if e["event"] == kind {
			return true
		}
	}
	return false
}

// Select returns the rows of events that pass f, in the same order.
func Select(events []Event, f Filter) []Event {
	var kept []Event
	for _, e := range events {
		if f.Match(e) {
			kept = append(kept, e)
		}
	}
	if f.Last > 0 && len(kept) > f.Last {
		kept = kept[len(kept)-f.Last:]
	}
	return kept
}

func (e Event) keyIs(key, want string) bool {
	text, ok := e.Key(key)
	return ok && text == want
}

// truthy applies Python's truth test to a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) != 0
	case map[string]any:
		return len(x) != 0
	case json.Number:
		n, err := x.Float64()
		return err != nil || n != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	}
	return true
}

// literal is a number's JSON text. Rows that were read hold json.Number; the
// other types are for an Event that a caller built.
func literal(v any) (string, bool) {
	switch n := v.(type) {
	case json.Number:
		return string(n), true
	case int:
		return strconv.Itoa(n), true
	case int64:
		return strconv.FormatInt(n, 10), true
	case float64:
		return strconv.FormatFloat(n, 'g', -1, 64), true
	}
	return "", false
}

func isInteger(lit string) bool {
	digits := strings.TrimPrefix(lit, "-")
	return digits != "" && strings.Trim(digits, "0123456789") == ""
}

func wholeNumber(v any) (int64, bool) {
	lit, ok := literal(v)
	if !ok || !isInteger(lit) {
		return 0, false
	}
	n, err := strconv.ParseInt(lit, 10, 64)
	return n, err == nil
}

func amount(v any) (float64, bool) {
	lit, ok := literal(v)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil && isInteger(lit) && math.IsInf(f, 1) {
		return math.MaxFloat64, true // an integer too big for a float is still a figure
	}
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

// add is a + b, clamped: a sum must stay representable in JSON.
func add(a, b float64) float64 {
	return math.Min(a+b, math.MaxFloat64)
}

// pythonText is Python's str() of a row's value: what the reference compares,
// sorts and prints.
func pythonText(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case nonFinite:
		switch x {
		case "NaN":
			return "nan"
		case "-Infinity":
			return "-inf"
		default:
			return "inf"
		}
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	lit, ok := literal(v)
	if !ok {
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(data)
	}
	if isInteger(lit) {
		if strings.Trim(lit, "-0") == "" {
			return "0"
		}
		return lit
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil {
		return lit
	}
	return pythonFloat(f)
}

func pythonFloat(f float64) string {
	if size := math.Abs(f); size != 0 && (size < 1e-4 || size >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// identity is a value as a map key: 21 and 21.0 are one key, 21 and "21" two.
func identity(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return "s" + x
	}
	if lit, ok := literal(v); ok {
		f, err := strconv.ParseFloat(lit, 64)
		if err == nil && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
			return "n" + strconv.FormatInt(int64(f), 10)
		}
		return "n" + lit
	}
	return "j" + pythonText(v)
}

func cutRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
