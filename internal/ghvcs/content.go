package ghvcs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// ── JSON with the member order and spelling the reference prints ────────────

// object is a JSON object that keeps the order of its members.
type object struct {
	keys   []string
	values map[string]any
}

func newObject(pairs ...any) *object {
	o := &object{values: make(map[string]any, len(pairs)/2)}
	for i := 0; i+1 < len(pairs); i += 2 {
		if key, ok := pairs[i].(string); ok {
			o.set(key, pairs[i+1])
		}
	}
	return o
}

func (o *object) set(key string, value any) {
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *object) get(key string) any {
	if o == nil {
		return nil
	}
	return o.values[key]
}

func (o *object) has(key string) bool {
	if o == nil {
		return false
	}
	_, ok := o.values[key]
	return ok
}

func (o *object) clone() *object {
	c := newObject()
	for _, key := range o.keys {
		c.set(key, o.values[key])
	}
	return c
}

const maxDepth = 512

func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("text after the JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("JSON is nested too deeply")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	open, isDelim := token.(json.Delim)
	if !isDelim {
		return token, nil
	}
	switch open {
	case '{':
		o := newObject()
		for dec.More() {
			name, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := name.(string)
			if !ok {
				return nil, errors.New("an object member has no name")
			}
			value, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			o.set(key, value)
		}
		_, err = dec.Token()
		return o, err
	case '[':
		list := []any{}
		for dec.More() {
			value, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		_, err = dec.Token()
		return list, err
	}
	return nil, errors.New("unexpected delimiter")
}

// dumps prints v as Python's json.dumps does by default: ", " and ": " between
// the parts and every character outside ASCII escaped.
func dumps(v any) string {
	var b strings.Builder
	writeJSON(&b, v)
	return b.String()
}

func writeJSON(b *strings.Builder, v any) {
	switch x := v.(type) {
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		writeString(b, x)
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case json.Number:
		b.WriteString(number(x))
	case []string:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeString(b, item)
		}
		b.WriteByte(']')
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeJSON(b, item)
		}
		b.WriteByte(']')
	case *object:
		b.WriteByte('{')
		for i, key := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			writeString(b, key)
			b.WriteString(": ")
			writeJSON(b, x.values[key])
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

// number spells a number as Python reads and prints it back.
func number(n json.Number) string {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := n.Float64()
	if err != nil {
		return s
	}
	if size := max(f, -f); size != 0 && (size < 1e-4 || size >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s = strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func writeString(b *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	unit := func(c uint16) {
		b.WriteString(`\u`)
		for shift := 12; shift >= 0; shift -= 4 {
			b.WriteByte(hex[c>>shift&15])
		}
	}
	b.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(byte(c))
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\b':
			b.WriteString(`\b`)
		case c == '\f':
			b.WriteString(`\f`)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(byte(c))
		case c > 0xffff:
			high, low := utf16.EncodeRune(c)
			unit(uint16(high))
			unit(uint16(low))
		default:
			unit(uint16(c))
		}
	}
	b.WriteByte('"')
}

// field walks the members that a dotted path names; nil when one is missing.
func field(v any, dotted string) any {
	for _, key := range strings.Split(dotted, ".") {
		o, ok := v.(*object)
		if !ok {
			return nil
		}
		v = o.get(key)
	}
	return v
}

// text is v when it is a string, else "".
func text(v any) string {
	s, _ := v.(string)
	return s
}

// shown is a member as the reference's _gh_field prints it.
func shown(v any, dotted string) string {
	switch x := field(v, dotted).(type) {
	case nil:
		return ""
	case string:
		return strings.TrimRight(x, "\n")
	case bool:
		if x {
			return "True"
		}
		return "False"
	default:
		return dumps(x)
	}
}

func intOf(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}

func listOf(v any) []any {
	list, _ := v.([]any)
	return list
}

// orElse is v, or other when v is a missing member.
func orElse(o *object, key string, other any) any {
	if o.has(key) {
		return o.get(key)
	}
	return other
}

// labelObjects reduces an item's labels to their names.
func labelObjects(v any) []any {
	out := []any{}
	for _, label := range listOf(field(v, "labels")) {
		out = append(out, newObject("name", field(label, "name")))
	}
	return out
}

// labelNames are the names of an item's labels, given as objects or as strings.
func labelNames(labels any) []string {
	var out []string
	for _, label := range listOf(labels) {
		if name, ok := label.(string); ok {
			out = append(out, name)
		} else {
			out = append(out, text(field(label, "name")))
		}
	}
	return out
}

// ── text, with Python's idea of white space and lines ───────────────────────

// ws and its complements are RE2 spellings of Python's \s, \d and \w for str.
const (
	ws     = `[\t-\r\x1c-\x20\x{85}\p{Z}]`
	noWord = `(?:^|[^\p{L}\p{N}_])`
	noNum  = `(?:[^\p{Nd}]|\z)`
)

func isSpace(c rune) bool {
	return unicode.IsSpace(c) || c >= 0x1c && c <= 0x1f || unicode.Is(unicode.Z, c)
}

func strip(s string) string { return strings.TrimFunc(s, isSpace) }

func stripRight(s string) string { return strings.TrimRightFunc(s, isSpace) }

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		c, size := utf8.DecodeRuneInString(s[i:])
		end := i + size
		if c >= '\n' && c <= '\r' || c >= 0x1c && c <= 0x1e || c == 0x85 || c == 0x2028 || c == 0x2029 {
			lines = append(lines, s[start:i])
			if c == '\r' && end < len(s) && s[end] == '\n' {
				end++
			}
			start = end
		}
		i = end
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// itemLines are the non-blank lines of a list value, trimmed.
func itemLines(s string) []string {
	var out []string
	for _, line := range splitLines(s) {
		if line = strip(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// shellText is what "$(cat ...)" makes of a file: no NUL and no final newline.
func shellText(data []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(data), "\x00", ""), "\n")
}

func blank(s string) bool { return strings.Trim(s, " \t\n\v\f\r") == "" }

// clean makes one printable line of at most limit characters.
func clean(s string, limit int) string {
	s = strings.Map(func(c rune) rune {
		if isSpace(c) {
			return ' '
		}
		if unicode.In(c, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S) {
			return c
		}
		return -1
	}, s)
	return strip(firstRunes(strings.Join(strings.Fields(s), " "), limit))
}

func compile(pattern string) *regexp.Regexp {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	return re
}

// ── comments and who may write a marker ─────────────────────────────────────

// cloudFooter is the line a Claude Code cloud session adds below what it posts.
const cloudFooter = "_Generated by [Claude Code](https://claude.ai/code)_"

func stripFooter(body string) string {
	lines := strings.Split(stripRight(strings.ReplaceAll(body, "\r\n", "\n")), "\n")
	if len(lines) >= 2 && strip(lines[len(lines)-1]) == cloudFooter {
		i := len(lines) - 2
		for i >= 0 && strip(lines[i]) == "" {
			i--
		}
		if i >= 0 && strip(lines[i]) == "---" {
			return stripRight(strings.Join(lines[:i], "\n"))
		}
	}
	return body
}

// lastLine is the only line of a comment where a marker counts.
func lastLine(body string) string {
	body = stripRight(stripFooter(body))
	return strip(body[strings.LastIndex(body, "\n")+1:])
}

func isTalosComment(body string) bool {
	return strings.Contains(body, "<!-- talos:") || strings.HasPrefix(strings.TrimLeftFunc(body, isSpace), "**Agent:**")
}

func bodyOf(comment any) string { return text(field(comment, "body")) }

func authorOf(comment any) string { return text(field(comment, "author.login")) }

// comments reads every comment of an issue or pull request, each with
// author.login, createdAt and updatedAt beside the REST members.
func (r *run) comments(n string) ([]any, bool) {
	raw, ok := r.rawComments(n)
	if !ok {
		return nil, false
	}
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		o, isObject := item.(*object)
		if !isObject {
			r.warnf("pipeline-vcs: read-comments: response holds a non-object comment entry")
			return nil, false
		}
		login := text(field(o, "user.login"))
		if login == "" {
			login = text(field(o, "author.login"))
		}
		c := o.clone()
		c.set("author", newObject("login", login))
		c.set("createdAt", orElse(o, "created_at", orElse(o, "createdAt", "")))
		c.set("updatedAt", orElse(o, "updated_at", orElse(o, "updatedAt", "")))
		out = append(out, c)
	}
	return out, true
}

func (r *run) rawComments(n string) ([]any, bool) {
	got, ok := r.pages(r.api+"/issues/"+n+"/comments?per_page=100", listing{})
	return got.items, ok
}

// askComments reads the comments through the read-comments verb, so that a rate
// limit there is that verb's failure, as it is in the reference.
func (r *run) askComments(n string) (comments []any, stderr string, ok bool) {
	out, stderr, code := r.ask("read-comments", n)
	if code != 0 {
		return nil, stderr, false
	}
	doc, err := decodeJSON([]byte(out))
	list, isList := field(doc, "comments").([]any)
	return list, stderr, err == nil && isList
}

type identity int

const (
	identityMissing identity = iota // the lookup answered with nothing usable to refuse
	identityKnown
	identityRefused // GET /user ran and was refused, or named no valid login
	identityFailed  // no reliable answer: transport, 5xx or a rate limit
)

var (
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9](-?[A-Za-z0-9])*(_[A-Za-z0-9]{1,39})?$`)
	upnPattern   = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

func validLogin(login string) bool {
	if upnPattern.MatchString(login) && len(login) <= 254 {
		return true
	}
	base := strings.TrimSuffix(login, "[bot]")
	handle, _, _ := strings.Cut(base, "_")
	return loginPattern.MatchString(base) && len(handle) <= 39
}

// currentUser asks once per call of Do who the token belongs to.
func (r *run) currentUser() (string, identity) {
	s := r.s
	if s.userKnown {
		return s.userLogin, s.userState
	}
	var res reply
	r.capture(func() { res = r.once(query{method: http.MethodGet, path: "user"}) })
	s.userKnown = true
	switch {
	case res.ok:
		s.userState = identityRefused
		if v, err := decodeJSON(res.body); err == nil {
			login, _, _ := strings.Cut(text(field(v, "login")), "\n")
			if login = strip(login); validLogin(login) {
				s.userLogin, s.userState = login, identityKnown
			}
		}
	case res.status == 0 || res.status >= 500 || res.limited:
		s.userState = identityFailed
	default:
		s.userState = identityRefused
	}
	return s.userLogin, s.userState
}

// trust is the set of authors whose Talos markers count.
type trust struct {
	verify  bool
	names   []string
	refused bool // the login lookup gave no login: only configured names count
	user    string
}

func (t trust) enforced() bool { return t.verify && (len(t.names) > 0 || t.refused) }

func (t trust) has(login string) bool { return slices.Contains(t.names, login) }

func (r *run) loadTrust(strict bool) trust {
	setting := r.cfg("markers.verify_authors")
	if strict {
		setting = "true"
	}
	var t trust
	if setting == "true" {
		login, state := r.currentUser()
		t.user = login
		t.refused = state == identityRefused || state == identityFailed
	}
	switch strings.ToLower(strip(setting)) {
	case "false", "0", "no", "off":
	default:
		t.verify = true
	}
	configured := strip(r.cfg("markers.trusted_authors"))
	if v, err := decodeJSON([]byte(configured)); err == nil && isList(v) {
		for _, item := range listOf(v) {
			name, ok := item.(string)
			if !ok {
				name = dumps(item)
			}
			if name = strip(name); name != "" {
				t.names = append(t.names, name)
			}
		}
	} else {
		t.names = itemLines(configured)
	}
	if t.verify && t.user != "" && !t.has(t.user) {
		t.names = append(t.names, t.user)
	}
	return t
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

func (r *run) warnRefused(reader string, t trust) {
	if t.verify && len(t.names) == 0 && t.refused {
		r.warnf("pipeline-vcs: %s: [warn] the authenticated-user lookup (GET /user) was refused and "+
			"markers.trusted_authors is not set -- every marker is rejected (fail closed). A GitHub Actions "+
			"GITHUB_TOKEN or a GitHub App token cannot call it: set markers.trusted_authors to the logins that "+
			"post Talos markers (e.g. github-actions[bot]).", reader)
	}
}

// ── attempt markers ─────────────────────────────────────────────────────────

var (
	roles          = []string{"developer", "qa", "reviewer", "security", "adversarial", "docs", "validator", "pm", "orchestrator", "planner", "threat", "designer"}
	attemptLoose   = regexp.MustCompile(`<!--` + ws + `*talos:attempt\b[^>]*-->`)
	attemptPattern = regexp.MustCompile(`^<!--` + ws + `*talos:attempt` + ws + `+stage=(\S+)` + ws + `+count=([0-9]+)` + ws + `+total=([0-9]+)` +
		`(?:` + ws + `+conflicts=([0-9]+))?(?:` + ws + `+key=([A-Za-z0-9._-]+))?` + ws + `*-->$`)
)

type attempt struct {
	stage                   string
	count, total, conflicts int64
	conflictText, key       string
}

func (t attempt) String() string {
	s := "stage=" + t.stage + " count=" + strconv.FormatInt(t.count, 10) + " total=" + strconv.FormatInt(t.total, 10)
	if t.conflictText != "" {
		s += " conflicts=" + t.conflictText
	}
	if t.key != "" {
		s += " key=" + t.key
	}
	return s
}

// newestAttempt finds the newest trusted attempt marker. A marker that does not
// parse is a failure, never "no attempts yet".
func (r *run) newestAttempt(comments []any) (attempt, error) {
	t := r.loadTrust(false)
	r.warnRefused("read-attempt", t)
	var found attempt
	var rejected []string
	warned := false
	for _, comment := range slices.Backward(comments) {
		line := lastLine(bodyOf(comment))
		if !attemptLoose.MatchString(line) {
			continue
		}
		if t.enforced() {
			if author := authorOf(comment); !t.has(author) {
				if !slices.Contains(rejected, author) {
					rejected = append(rejected, author)
				}
				continue
			}
		} else if t.verify && !warned {
			r.println("talos:marker-authors-unverified reader=read-attempt")
			r.warnf("pipeline-vcs: read-attempt: [warn] markers.trusted_authors not configured — author check skipped")
			warned = true
		}
		m := attemptPattern.FindStringSubmatch(line)
		if m == nil {
			r.warnf("pipeline-vcs: read-attempt: corrupt marker (does not parse): '%s' — fail-closed", line)
			return attempt{}, exit(1)
		}
		if !slices.Contains(roles, m[1]) {
			r.warnf("pipeline-vcs: read-attempt: unrecognised stage \"%s\" in marker — fail-closed", m[1])
			return attempt{}, exit(1)
		}
		count, errCount := strconv.ParseInt(m[2], 10, 64)
		total, errTotal := strconv.ParseInt(m[3], 10, 64)
		var conflicts int64
		var errConflicts error
		if m[4] != "" {
			conflicts, errConflicts = strconv.ParseInt(m[4], 10, 64)
		}
		if errors.Join(errCount, errTotal, errConflicts) != nil {
			r.warnf("pipeline-vcs: read-attempt: corrupt marker (a count is out of range) — fail-closed")
			return attempt{}, exit(1)
		}
		if total < count {
			r.warnf("pipeline-vcs: read-attempt: total < count in marker — fail-closed")
			return attempt{}, exit(1)
		}
		found = attempt{stage: m[1], count: count, total: total, conflicts: conflicts, conflictText: m[4], key: m[5]}
		break
	}
	if len(rejected) > 0 {
		r.warnf("talos:marker-authors-rejected authors=%s", strings.Join(rejected, ","))
	}
	return found, nil
}

// ── needs-owner markers ─────────────────────────────────────────────────────

const ownerMarker = "<!-- talos:needs-owner -->"

var (
	ownerPattern  = regexp.MustCompile(`^<!--` + ws + `*talos:needs-owner` + ws + `*-->$`)
	unsafeInLogin = regexp.MustCompile(`[^A-Za-z0-9_.\[\]-]`)
)

func stripOwnerMarker(body string) string {
	lines := strings.Split(stripRight(stripFooter(body)), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	if ownerPattern.MatchString(strip(lines[len(lines)-1])) {
		lines = lines[:len(lines)-1]
	}
	return strip(strings.Join(lines, "\n"))
}

type ownerState struct {
	marked, answered bool
	body, question   string
}

// ownerQuestion reads the newest trusted needs-owner marker of a thread and
// whether a trusted person answered below it.
func ownerQuestion(comments []any, t trust) (state ownerState, rejected []string) {
	counts := func(c any) bool { return !t.verify || len(t.names) == 0 || t.has(authorOf(c)) }
	state.question = "(no marker comment)"
	at := -1
	for i, comment := range slices.Backward(comments) {
		if !ownerPattern.MatchString(lastLine(bodyOf(comment))) {
			continue
		}
		if counts(comment) {
			at = i
			break
		}
		if author := unsafeInLogin.ReplaceAllString(authorOf(comment), ""); !slices.Contains(rejected, author) {
			rejected = append(rejected, author)
		}
	}
	if at < 0 {
		return state, rejected
	}
	state.marked = true
	state.body = stripOwnerMarker(bodyOf(comments[at]))
	for _, comment := range comments[at+1:] {
		body := bodyOf(comment)
		if strip(body) != "" && !isTalosComment(body) && counts(comment) {
			state.answered = true
			break
		}
	}
	state.question = "(empty marker comment)"
	for _, line := range strings.Split(state.body, "\n") {
		if line = strip(line); strings.HasPrefix(line, "**Agent:**") {
			continue
		}
		if q := clean(line, 200); q != "" {
			state.question = q
			break
		}
	}
	return state, rejected
}

func (r *run) warnOwners(verb string, unverified bool, rejected []string) {
	if unverified {
		r.warnf("talos:marker-authors-unverified reader=needs-owner")
		r.warnf("pipeline-vcs: %s: [warn] markers.trusted_authors not configured and no authenticated identity resolved -- author check skipped", verb)
	}
	if len(rejected) > 0 {
		r.warnf("talos:marker-authors-rejected authors=%s", strings.Join(rejected, ","))
	}
}

// ownerTrust is the trust set of the needs-owner verbs, where a lookup that was
// refused counts as one that was not made.
func (r *run) ownerTrust() trust {
	t := r.loadTrust(false)
	t.refused = false
	return t
}

// ── references to an issue ──────────────────────────────────────────────────

const closingWords = `(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)`

// closesIssue reports whether body has a closing keyword for issue n of repo; ok
// is false when the scan could not be made.
func closesIssue(body, n, repo, web string) (closes, ok bool) {
	num, own := regexp.QuoteMeta(n), regexp.QuoteMeta(repo)
	re := compile(`(?i)` + closingWords + ws + `+(?:(?:` + own + `|[A-Za-z0-9_.-]+|)#` + num + `|GH-` + num +
		`|https://` + regexp.QuoteMeta(web) + `/` + own + `/issues/` + num + `)` + noNum)
	if re == nil {
		return false, false
	}
	return re.MatchString(body), true
}

// siblingPattern matches a pull request that works on issue n: a closing keyword
// or "Part of" in front of a reference to it. A keyword with nothing after it
// can be followed only by the forms that need no boundary.
func siblingPattern(n, repo, web string) *regexp.Regexp {
	num, own := regexp.QuoteMeta(n), regexp.QuoteMeta(repo)
	loose := `GH-` + num + `|https://` + regexp.QuoteMeta(web) + `/` + own + `/issues/` + num
	bounded := `(?:` + own + `#` + num + `|#` + num + `|` + loose + `)`
	return compile(`(?i)(?:` + closingWords + `(?:(?:` + ws + `+:?` + ws + `*|:` + ws + `*)` + bounded + `|(?:` + loose + `))` +
		`|` + noWord + `part` + ws + `+of` + ws + `+` + bounded + `)` + noNum)
}

// mergedPattern is the strict match of find-pr merged and list-merged-prs. num
// is a pattern for the number.
func mergedPattern(num, repo string) *regexp.Regexp {
	bounded, loose := `#`+num, ``
	if validRepo(repo) {
		own := regexp.QuoteMeta(repo)
		loose = `GH-` + num + `|https?://[^/\t-\r\x1c-\x20\x{85}\p{Z}]+/` + own + `(?:/-)?/issues/` + num
		bounded += `|` + own + `#` + num + `|` + loose
	}
	tail := `(?:` + ws + `+:?` + ws + `*|:` + ws + `*)(?:` + bounded + `)`
	if loose != "" {
		tail = `(?:` + tail + `|(?:` + loose + `))`
	}
	return compile(`(?i)(?:^|[^\p{L}\p{N}_-])` + closingWords + tail + noNum)
}

func branchPattern(num string) *regexp.Regexp { return compile(`(?:^|/)issue-` + num + `(?:-|\n?\z)`) }

// ── forbidden files ─────────────────────────────────────────────────────────

var forbiddenDefaults = []string{
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.secrets", "secrets.*",
	"*id_rsa*", "*id_ecdsa*", "*id_ed25519*", "*id_dsa*", "*.ppk", "*.jks", "*.keystore",
	"*.pkcs12", "*.kdbx", "*.ovpn", ".netrc", "_netrc", ".npmrc", ".pypirc",
	".git-credentials", "credentials.json", "*-credentials.json", "*_credentials.json",
	".aws/credentials", "*/.aws/credentials", ".docker/config.json", "*/.docker/config.json",
}

// globMatch is Python's fnmatch.fnmatchcase: "*" crosses "/".
func globMatch(pattern, name string) bool {
	p, s := []rune(pattern), []rune(name)
	star, mark := -1, 0
	i, j := 0, 0
	for j < len(s) {
		if i < len(p) {
			if p[i] == '*' {
				star, mark = i, j
				i++
				continue
			}
			if width, ok := globOne(p[i:], s[j]); ok {
				i += width
				j++
				continue
			}
		}
		if star < 0 {
			return false
		}
		mark++
		i, j = star+1, mark
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// globOne matches c against the first element of p and returns its width.
func globOne(p []rune, c rune) (int, bool) {
	switch p[0] {
	case '?':
		return 1, true
	case '[':
		end := 1
		if end < len(p) && p[end] == '!' {
			end++
		}
		if end < len(p) && p[end] == ']' {
			end++
		}
		for end < len(p) && p[end] != ']' {
			end++
		}
		if end >= len(p) {
			return 1, c == '['
		}
		set, negate := p[1:end], false
		if len(set) > 0 && set[0] == '!' {
			set, negate = set[1:], true
		}
		hit := false
		for k := 0; k < len(set); k++ {
			if k+2 < len(set) && set[k+1] == '-' {
				hit = hit || set[k] <= c && c <= set[k+2]
				k += 2
				continue
			}
			hit = hit || set[k] == c
		}
		return end + 1, hit != negate
	}
	return 1, p[0] == c
}

// matchesAny ignores case and looks at the base name and at the whole path.
func matchesAny(name string, globs []string) bool {
	name = strings.ToLower(name)
	base := name[strings.LastIndex(name, "/")+1:]
	for _, glob := range globs {
		glob = strings.ToLower(glob)
		if globMatch(glob, base) || globMatch(glob, name) {
			return true
		}
	}
	return false
}

var bracketPattern = regexp.MustCompile(`\[[^\]]*\]`)

type canary struct {
	path    string
	literal string // the deny pattern itself when it holds no wildcard
}

// AllowErrors refuses every allow entry that would exempt what a deny pattern
// was written to catch. Only the exact text of a literal pattern may do that.
func AllowErrors(patterns, allow []string) []string {
	var canaries []canary
	for _, pattern := range patterns {
		literal, sample := "", pattern
		if strings.ContainsAny(pattern, "*?[]") {
			sample = strings.NewReplacer("*", "x", "?", "x").Replace(bracketPattern.ReplaceAllString(pattern, "x"))
		} else {
			literal = pattern
		}
		for _, folder := range []string{"", "sub/dir/", "config/"} {
			canaries = append(canaries, canary{folder + sample, literal})
		}
	}
	if len(canaries) == 0 {
		for _, sample := range []string{"x.env", "x.pem"} {
			for _, folder := range []string{"", "sub/dir/", "config/"} {
				canaries = append(canaries, canary{path: folder + sample})
			}
		}
	}
	var out []string
	for _, entry := range allow {
		for _, c := range canaries {
			if (c.literal == "" || entry != c.literal) && matchesAny(c.path, []string{entry}) {
				out = append(out, "pipeline-vcs: ERROR: merge.forbidden_files_allow entry '"+entry+"' would exempt '"+c.path+"' — rejected")
				break
			}
		}
	}
	return out
}

// checkForbidden is check-pr-files: the gate on the changed paths of a PR.
func (r *run) checkForbidden(paths []string) error {
	configured := r.cfg("merge.forbidden_files")
	patterns, inForce := append([]string{}, forbiddenDefaults...), "in-force"
	if configured != "" && r.cfg("merge.forbidden_files_replace") == "true" {
		r.warnf("pipeline-vcs: WARNING: merge.forbidden_files_replace=true — built-in secret-protection defaults are SUPPRESSED; only configured patterns are active")
		patterns, inForce = nil, "replaced"
	}
	patterns = append(patterns, itemLines(configured)...)
	r.printf("talos:forbidden-files-active patterns=%d defaults=%s\n", len(patterns), inForce)
	if inForce == "replaced" {
		r.printf("talos:forbidden-files-defaults-replaced patterns=%d\n", len(patterns))
	}
	allow := itemLines(r.cfg("merge.forbidden_files_allow"))
	if refused := AllowErrors(patterns, allow); len(refused) > 0 {
		r.warnf("%s", strings.Join(refused, "\n"))
		return exit(1)
	}
	var bad []string
	for _, name := range strings.Split(strings.Join(paths, "\n"), "\n") {
		for _, line := range strings.Split(name, "\r") {
			if line = strip(line); line != "" && !matchesAny(line, allow) && matchesAny(line, patterns) {
				bad = append(bad, strip(name))
				break
			}
		}
	}
	if len(bad) == 0 {
		r.printf("no forbidden files [%d patterns: defaults=%s]\n", len(patterns), inForce)
		return nil
	}
	r.println("FORBIDDEN FILES in PR — human review required before merge:")
	for _, name := range bad {
		r.println("  " + name)
	}
	return exit(1)
}

// ── bodies ──────────────────────────────────────────────────────────────────

// bodyTooLong checks both caps of a posted body: GitHub's own limit in
// characters and the reference's limit in bytes.
func (r *run) bodyTooLong(body, limitName string) error {
	if utf8.RuneCountInString(body) > maxComment {
		r.complain("body is longer than %d characters (GitHub's %s); nothing posted.", maxComment, limitName)
		return exit(1)
	}
	if len(body) > maxBodyBytes {
		r.complain("body is longer than %d bytes (Linux caps one argument at 128 KiB); nothing posted.", maxBodyBytes)
		return exit(1)
	}
	return nil
}

// bodyFrom reads the body that --body-file names, "-" being stdin.
func (r *run) bodyFrom(name, limitName string) (string, error) {
	if name == "-" {
		if r.s.stdin == nil {
			r.warnf("pipeline-vcs: %s --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)", r.verb)
			return "", exit(1)
		}
		return shellText(r.s.stdin), nil
	}
	data, err := r.readFile(name)
	if err != nil {
		r.warnf("pipeline-vcs: %s --body-file: cannot read '%s'", r.verb, name)
		return "", exit(1)
	}
	// No character takes more than 4 bytes.
	if len(data) > 4*maxComment {
		r.complain("body is longer than %d characters (GitHub's %s); nothing posted.", maxComment, limitName)
		return "", exit(1)
	}
	return shellText(data), nil
}

var (
	variablePattern = regexp.MustCompile(`\$(?:(\$)|\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)
	fencePattern    = regexp.MustCompile("^" + ws + "{0,3}(`{3,}|~{3,})")
	ticksPattern    = regexp.MustCompile("`+")
	// The variables of the shipped templates/comments/*.md.
	shippedVariables = []string{"ATTENTION_REPORT", "BLOCKED_BY", "DETAILS", "HEADER", "PR", "SUMMARY", "VERDICT"}
)

func variablesIn(s string) []string {
	var out []string
	for _, m := range variablePattern.FindAllStringSubmatch(s, -1) {
		if m[1] == "" {
			out = append(out, m[2]+m[3])
		}
	}
	return out
}

// withoutCode drops the inline code spans of a line: a run of k backticks is
// closed by the next run of exactly k.
func withoutCode(line string) string {
	runs := ticksPattern.FindAllStringIndex(line, -1)
	byLength, cursor := map[int][]int{}, map[int]int{}
	for i, at := range runs {
		byLength[at[1]-at[0]] = append(byLength[at[1]-at[0]], i)
	}
	var b strings.Builder
	pos := 0
	for i := 0; i < len(runs); {
		k := runs[i][1] - runs[i][0]
		same, c := byLength[k], cursor[k]
		for c < len(same) && same[c] <= i {
			c++
		}
		cursor[k] = c
		if c < len(same) {
			b.WriteString(line[pos:runs[i][0]])
			pos, i = runs[same[c]][1], same[c]+1
		} else {
			i++
		}
	}
	b.WriteString(line[pos:])
	return b.String()
}

// leftoverVariables are the template variables that a body still names outside
// code. A fence that is never closed exempts nothing.
func (r *run) leftoverVariables(body string) []string {
	known := append([]string{}, shippedVariables...)
	if dir := r.cfg("comments.templates_dir"); dir != "" {
		names, _ := filepath.Glob(filepath.Join(r.path(dir), "*.md"))
		for _, name := range names {
			data, err := r.readFile(name)
			if err != nil {
				r.warnf("pipeline-vcs: placeholder guard: skipping unreadable template %s", name)
				continue
			}
			known = append(known, variablesIn(string(data))...)
		}
	}
	var prose, held []string
	fence := ""
	for _, line := range splitLines(body) {
		m := fencePattern.FindStringSubmatch(line)
		switch {
		case fence != "":
			held = append(held, line)
			if m != nil && strings.HasPrefix(m[1], fence) {
				fence, held = "", nil
			}
		case m != nil:
			fence, held = m[1], []string{line}
		default:
			prose = append(prose, line)
		}
	}
	prose = append(prose, held...)
	for i := range prose {
		prose[i] = withoutCode(prose[i])
	}
	var left []string
	for _, name := range variablesIn(strings.Join(prose, "\n")) {
		if slices.Contains(known, name) && !slices.Contains(left, name) {
			left = append(left, name)
		}
	}
	sort.Strings(left)
	return left
}

var sectionLabels = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"positive-control list", regexp.MustCompile(`(?i)^positive controls[*_ \t]*(?::(.*))?$`)},
	{"AC to test map", regexp.MustCompile(`(?i)^ac[ -]to[ -]test map[*_ \t]*(?::(.*))?$`)},
}

// missingSections names the sections that a developer's PR body lacks.
func missingSections(body string) []string {
	lines := splitLines(body)
	label := func(line string) (name, rest string) {
		line = strings.TrimLeft(line, " \t#*->")
		for _, section := range sectionLabels {
			if m := section.pattern.FindStringSubmatch(line); m != nil {
				return section.name, m[1]
			}
		}
		return "", ""
	}
	filled := func(s string) bool { return strings.Trim(s, " \t*>#-") != "" }
	present := func(name string) bool {
		for i, line := range lines {
			found, rest := label(line)
			if found != name {
				continue
			}
			if filled(rest) {
				return true
			}
			for _, next := range lines[i+1:] {
				if strip(next) == "" {
					continue
				}
				if other, _ := label(next); other == "" && filled(next) {
					return true
				}
				break
			}
		}
		return false
	}
	var missing []string
	for _, section := range sectionLabels {
		if !present(section.name) {
			missing = append(missing, section.name)
		}
	}
	return missing
}

// ── specs ───────────────────────────────────────────────────────────────────

const specLead = "**PM spec:**"

var (
	checkboxPattern = regexp.MustCompile(`^` + ws + `*-` + ws + `*\[[ xX]\]` + ws + `*\S`)
	untickedPattern = regexp.MustCompile(`(?m)^` + ws + `*-` + ws + `*\[` + ws + `\]` + ws + `*(.*)$`)
	versionPattern  = regexp.MustCompile(`(?m)^## Design` + ws + `+kind: (?:flow|ui)` + ws + `+Design v([1-9][0-9]{0,8})` + ws + `*$`)
)

// hasSpec reports whether an issue is a usable spec already.
func hasSpec(body string, labels []string) bool {
	if slices.Contains(labels, "spec:ready") {
		return true
	}
	heading := false
	for _, line := range splitLines(body) {
		s := strip(line)
		if !heading {
			switch {
			case strings.HasPrefix(s, "#"):
				s = strip(strings.TrimLeft(s, "#"))
			case strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**") && len(s) > 4:
				s = strip(s[2 : len(s)-2])
			default:
				continue
			}
			heading = strings.ToLower(strip(strings.TrimRight(s, ":"))) == "acceptance criteria"
			continue
		}
		if strings.HasPrefix(s, "#") {
			return false
		}
		if checkboxPattern.MatchString(line) {
			return true
		}
	}
	return false
}

// specHeaders are the stage headers a spec comment may sit under.
func (r *run) specHeaders() []string {
	var out []string
	header := r.cfg("comments.header")
	for _, role := range []string{"pm", "threat", "designer"} {
		if h := strip(strings.ReplaceAll(header, "{role}", role)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func isSpec(comment any, headers []string) bool {
	lines := itemLines(bodyOf(comment))
	if len(lines) == 0 {
		return false
	}
	return strings.HasPrefix(lines[0], specLead) ||
		len(lines) > 1 && slices.Contains(headers, lines[0]) && strings.HasPrefix(lines[1], specLead)
}

// stageFilter decides which authors a stage comment counts from. Without any
// trust set it accepts everyone and says so once.
func (r *run) stageFilter(t trust, always bool) func(comment any) bool {
	enforced := always || t.enforced()
	warned := false
	return func(comment any) bool {
		if enforced {
			return t.has(authorOf(comment))
		}
		if t.verify && !warned {
			warned = true
			r.warnf("pipeline-vcs: view-issue: [warn] markers.trusted_authors not configured -- author check skipped")
		}
		return true
	}
}

// specAnswer is view-issue --spec: the issue with its latest trusted spec
// comment. TALOS_DESIGN_REVIEW adds what the design gates read.
func (r *run) specAnswer(n string, issue any, comments []any) error {
	mode := r.reviewMode
	if mode == "" {
		mode = r.env("TALOS_DESIGN_REVIEW")
	}
	owner := mode == "owner"
	review := owner || mode == "1"
	t := r.loadTrust(review)
	r.warnRefused("view-issue", t)
	trusted := r.stageFilter(t, review)
	headers := r.specHeaders()

	specs := []any{}
	for _, c := range comments {
		if isSpec(c, headers) && trusted(c) {
			specs = append(specs, c)
		}
	}
	kept := []any{}
	if len(specs) > 0 {
		kept = append(kept, specs[len(specs)-1])
	}
	labels := labelObjects(issue)
	doc := newObject("title", orEmpty(issue, "title"), "body", text(field(issue, "body")), "labels", labels, "comments", kept)
	if review || mode == "history" {
		version := 0
		for _, c := range specs {
			for _, m := range versionPattern.FindAllStringSubmatch(bodyOf(c), -1) {
				if v, err := strconv.Atoi(m[1]); err == nil {
					version = max(version, v)
				}
			}
		}
		doc.set("design_version", version)
		found := []any{}
		for _, c := range comments {
			body := strings.TrimRight(bodyOf(c), "\r\n")
			last := body[strings.LastIndex(body, "\n")+1:]
			if trusted(c) && (last == "<!-- talos:design -->" || last == "<!-- talos:pm-design -->") && !isSpec(c, headers) {
				found = append(found, c)
			}
		}
		doc.set("design_comments", found)
	}
	if !owner {
		r.println(dumps(doc))
		return nil
	}

	found, asked := []any{}, false
	for _, c := range comments {
		last := lastLine(bodyOf(c))
		if trusted(c) && !isSpec(c, headers) && (last == "<!-- talos:design -->" || last == "<!-- talos:owner-design -->") {
			found = append(found, c)
			asked = asked || strings.Contains(bodyOf(c), "<!-- talos:owner-design request=")
		}
	}
	doc.set("design_comments", found)
	doc.set("spec_comments", specs)
	doc.set("author", newObject("login", text(field(issue, "user.login"))))
	_, state := r.currentUser()
	approvers := []any{}
	for _, name := range itemLines(r.cfg("design.approvers")) {
		approvers = append(approvers, name)
	}
	doc.set("design_owner", newObject("agent", t.user, "refused", state == identityRefused, "trust", len(t.names) > 0, "approvers", approvers))
	approved, changes := false, false
	for _, name := range labelNames(labels) {
		approved = approved || strings.EqualFold(name, "design:approved")
		changes = changes || strings.EqualFold(name, "design:changes")
	}
	decided := asked && (approved || changes)
	doc.set("design_decision", decided)
	feedback := []any{}
	if asked && changes {
		for _, c := range comments {
			o, ok := c.(*object)
			if !ok || isTalosComment(bodyOf(c)) || isSpec(c, headers) {
				continue
			}
			o = o.clone()
			o.set("trusted", trusted(c))
			feedback = append(feedback, o)
		}
	}
	doc.set("design_feedback", feedback)
	if decided {
		events, ok := r.designEvents(n)
		if !ok {
			if r.limited > 0 {
				return exit(1) // a wait, not an answer
			}
			r.warnf("pipeline-vcs: view-issue: could not read the label history of issue #%s; no design decision counts", n)
		}
		doc.set("design_events", events)
	}
	r.println(dumps(doc))
	return nil
}

func orEmpty(v any, key string) any {
	o, ok := v.(*object)
	if !ok {
		return ""
	}
	return orElse(o, key, "")
}

// designEvents is the history of the design:* labels of an issue; nil when it
// could not be read whole.
func (r *run) designEvents(n string) (any, bool) {
	got, ok := r.pages(r.api+"/issues/"+n+"/events?per_page=100", listing{noun: "events"})
	if !ok {
		return nil, false
	}
	out := []any{}
	for _, e := range got.items {
		kind := text(field(e, "event"))
		if kind != "labeled" && kind != "unlabeled" {
			continue
		}
		label, named := field(e, "label.name").(string)
		at, dated := field(e, "created_at").(string)
		if !named {
			return nil, false
		}
		if !strings.HasPrefix(strings.ToLower(label), "design:") {
			continue
		}
		if !dated {
			return nil, false
		}
		action := "remove"
		if kind == "labeled" {
			action = "add"
		}
		human := text(field(e, "actor.type")) == "User" && field(e, "performed_via_github_app") == nil
		out = append(out, newObject("label", label, "action", action, "actor", text(field(e, "actor.login")), "human", human, "at", at))
	}
	return out, true
}

// sinceStage is view-issue --since-stage: the latest trusted stage comment and
// what people wrote after it.
func (r *run) sinceStage(issue any, comments []any) {
	t := r.loadTrust(false)
	r.warnRefused("view-issue", t)
	trusted := r.stageFilter(t, false)
	headers := r.specHeaders()
	stage := make([]bool, len(comments))
	cut := -1
	for i, c := range comments {
		body := strings.TrimLeftFunc(bodyOf(c), isSpace)
		stage[i] = (strings.HasPrefix(body, "**Agent:**") || isSpec(c, headers)) && trusted(c)
		if stage[i] {
			cut = i
		}
	}
	kept, earlier := []any{}, 0
	for i, c := range comments {
		human := !stage[i] && !strings.Contains(bodyOf(c), "<!-- talos:")
		if i >= cut && (i == cut || human) {
			kept = append(kept, c)
		}
		if i <= cut && human {
			earlier++
		}
	}
	r.println(dumps(newObject("title", orEmpty(issue, "title"), "body", text(field(issue, "body")),
		"labels", labelObjects(issue), "comments", kept, "earlier_comments", earlier)))
}

// ── check runs ──────────────────────────────────────────────────────────────

type check struct{ name, state, elapsed, link string }

func (c check) row() string { return c.name + "\t" + c.state + "\t" + c.elapsed + "\t" + c.link }

var (
	runLink = regexp.MustCompile(`/actions/runs/([0-9]+)`)
	jobLink = regexp.MustCompile(`/job/([0-9]+)`)
)

func elapsed(from, to string) string {
	const layout = "2006-01-02T15:04:05Z"
	start, errStart := time.Parse(layout, from)
	end, errEnd := time.Parse(layout, to)
	if errStart != nil || errEnd != nil || !end.After(start) {
		return "0"
	}
	total := int64(end.Sub(start) / time.Second)
	h, m, s := total/3600, total/60%60, total%60
	out := strconv.FormatInt(s, 10) + "s"
	if h > 0 || m > 0 {
		out = strconv.FormatInt(m, 10) + "m" + out
	}
	if h > 0 {
		out = strconv.FormatInt(h, 10) + "h" + out
	}
	return out
}

// newestRuns keeps one run of each name, the one that started last, in the
// order of the list.
func newestRuns(runs []any) []any {
	type rank struct {
		started string
		id      int64
		index   int
	}
	newest := map[string]rank{}
	for i, c := range runs {
		name := text(field(c, "name"))
		if name == "" {
			continue
		}
		id, _ := intOf(field(c, "id"))
		now := rank{text(field(c, "started_at")), id, i}
		old, ok := newest[name]
		if !ok || now.started > old.started || now.started == old.started && now.id > old.id {
			newest[name] = now
		}
	}
	var out []any
	for i, c := range runs {
		if best, ok := newest[text(field(c, "name"))]; ok && best.index == i {
			out = append(out, c)
		}
	}
	return out
}

// checkRows reduces check runs and commit statuses to one row each. With the
// workflow runs of the commit, a cancelled or skipped check that a newer live
// run of its workflow replaces is pending.
func checkRows(runs, statuses, workflows []any) []check {
	live := func(w any) bool { return text(field(w, "status")) != "completed" }
	superseded := func(c any) bool {
		suite, hasSuite := intOf(field(c, "check_suite.id"))
		m := runLink.FindStringSubmatch(text(field(c, "details_url")))
		var mine any
		for _, w := range workflows {
			ws, ok := intOf(field(w, "check_suite_id"))
			id, hasID := intOf(field(w, "id"))
			if hasSuite && ok && ws == suite || m != nil && hasID && strconv.FormatInt(id, 10) == m[1] {
				mine = w
				break
			}
		}
		if mine == nil {
			return false
		}
		if live(mine) {
			return true
		}
		myID, _ := intOf(field(mine, "id"))
		for _, w := range workflows {
			id, _ := intOf(field(w, "id"))
			if live(w) && dumps(field(w, "workflow_id")) == dumps(field(mine, "workflow_id")) && id > myID {
				return true
			}
		}
		return false
	}
	var out []check
	for _, c := range newestRuns(runs) {
		state := "pending"
		if text(field(c, "status")) == "completed" {
			switch text(field(c, "conclusion")) {
			case "success":
				state = "pass"
			case "skipped", "neutral":
				state = "skipping"
			case "cancelled":
				state = "cancel"
			default:
				state = "fail"
			}
			if (state == "cancel" || state == "skipping") && superseded(c) {
				state = "pending"
			}
		}
		link := text(field(c, "html_url"))
		if link == "" {
			link = text(field(c, "details_url"))
		}
		out = append(out, check{text(field(c, "name")), state, elapsed(text(field(c, "started_at")), text(field(c, "completed_at"))), link})
	}
	for _, s := range statuses {
		name := text(field(s, "context"))
		if name == "" {
			continue
		}
		state := "fail"
		switch text(field(s, "state")) {
		case "success":
			state = "pass"
		case "pending":
			state = "pending"
		}
		out = append(out, check{name, state, "0", text(field(s, "target_url"))})
	}
	return out
}

// judge evaluates the required checks: 0 all pass, 1 one failed or none is
// configured, 2 one is pending or not reported.
func (r *run) judge(required []string, rows []check) int {
	if len(required) == 0 {
		r.warnf("pr-checks-required: merge.required_checks is empty -- refusing to vacuously pass (see #195)")
		return 1
	}
	status := map[string]string{}
	for _, row := range rows {
		switch row.state {
		case "pass":
			status[row.name] = "pass"
		case "pending", "skipping":
			status[row.name] = "pending"
		default:
			status[row.name] = "fail"
		}
	}
	var failed, pending []string
	for _, name := range required {
		switch status[name] {
		case "pass":
		case "fail":
			failed = append(failed, name)
		default:
			pending = append(pending, name)
		}
	}
	if len(failed) > 0 {
		r.warnf("pr-checks-required: failed: %s", strings.Join(failed, ", "))
		return 1
	}
	if len(pending) > 0 {
		r.warnf("pr-checks-required: pending or missing: %s", strings.Join(pending, ", "))
		return 2
	}
	r.warnf("pr-checks-required: all required checks passed: %s", strings.Join(required, ", "))
	return 0
}

// uploadName makes the name a file is stored under: plain characters, at most
// 120 of them, and unique without regard to case.
func uploadName(name string, baseOnly bool, seen map[string]bool) string {
	if baseOnly || filepath.IsAbs(name) {
		name = path.Base(filepath.ToSlash(name))
	}
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	name = strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' {
			return c
		}
		return '-'
	}, name)
	if len(name) > 120 {
		name = name[len(name)-120:]
	}
	if name = strings.TrimLeft(name, ".-"); name == "" {
		name = "file"
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for k := 2; seen[strings.ToLower(name)]; k++ {
		name = stem + "-" + strconv.Itoa(k) + ext
	}
	seen[strings.ToLower(name)] = true
	return name
}
