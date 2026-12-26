package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Masked stands for a value that is never shown: a literal in a secret-typed
// key, or a string that reads like a secret.
const Masked = "<masked>"

// maxDepth bounds the nesting of any JSON text this package reads.
const maxDepth = 500

// ── JSON values that keep a file's key order ─────────────────────────────────
//
// A parsed value is nil, bool, string, number, []any or *object. Numbers keep
// the text the reference would write, so a rewrite never loses precision.

type number struct {
	text  string
	float bool
}

type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object {
	return &object{vals: map[string]any{}}
}

func (o *object) has(key string) bool {
	_, ok := o.vals[key]
	return ok
}

// get returns the value at key, nil when it is absent or null.
func (o *object) get(key string) any {
	return o.vals[key]
}

// set keeps the place of a key that is already there, as a Python dict does.
func (o *object) set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

func (o *object) del(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	for i, name := range o.keys {
		if name == key {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}

// clone copies the containers of a value.
func clone(value any) any {
	switch v := value.(type) {
	case *object:
		out := newObject()
		for _, key := range v.keys {
			out.set(key, clone(v.vals[key]))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = clone(item)
		}
		return out
	}
	return value
}

// shallow copies one level of an object.
func shallow(o *object) *object {
	out := newObject()
	for _, key := range o.keys {
		out.set(key, o.vals[key])
	}
	return out
}

// dig follows keys through objects; nil when a step is missing.
func dig(value any, parts []string) any {
	for _, part := range parts {
		o, ok := value.(*object)
		if !ok || o == nil {
			return nil
		}
		value = o.get(part)
	}
	return value
}

// digObject is dig for a mapping, nil when there is none.
func digObject(value any, parts ...string) *object {
	o, _ := dig(value, parts).(*object)
	return o
}

// syntaxError is a JSON text the parser refuses, at the parser's own place.
type syntaxError struct {
	msg       string
	line, col int
}

func (e *syntaxError) Error() string {
	return fmt.Sprintf("%s at line %d column %d", e.msg, e.line, e.col)
}

// typeOf names an error without its text, which may echo file content.
func typeOf(err error) string {
	var syntax *syntaxError
	switch {
	case errors.As(err, &syntax):
		return "JSONDecodeError"
	case errors.Is(err, errDepth):
		return "RecursionError"
	case errors.Is(err, errNotUTF8):
		return "UnicodeDecodeError"
	}
	return "ValueError"
}

var (
	errDepth    = errors.New("nested too deeply")
	errNotUTF8  = errors.New("not UTF-8")
	errConstant = errors.New("not a JSON number")
	errRepeated = errors.New("duplicate key")
	errDigits   = errors.New("too many digits")
)

// indexMark starts a path segment that is a list index, not a key.
const indexMark = "\x00"

type parser struct {
	text      string
	at        int
	constants bool // accept NaN and Infinity, as Python's json.loads does
	unique    bool // refuse an object that repeats a key
	path      []string
	visit     func(path []string, start, end int, value any)
}

// parseBytes reads one JSON text the way json.loads reads a file: a repeated
// key keeps its first place and its last value.
func parseBytes(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errNotUTF8
	}
	return (&parser{text: string(data), constants: true}).parse()
}

// parseStrict reads a request, or text typed by a person: no NaN, no Infinity.
func parseStrict(text string) (any, error) {
	if !utf8.ValidString(text) {
		return nil, errNotUTF8
	}
	return (&parser{text: text}).parse()
}

func (p *parser) parse() (any, error) {
	if strings.HasPrefix(p.text, "\ufeff") {
		return nil, p.fail("Unexpected UTF-8 BOM (decode using utf-8-sig)", 0)
	}
	p.space()
	value, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.at < len(p.text) {
		return nil, p.fail("Extra data", p.at)
	}
	return value, nil
}

func (p *parser) fail(msg string, at int) error {
	before := p.text[:at]
	line := strings.Count(before, "\n") + 1
	column := utf8.RuneCountInString(before[strings.LastIndex(before, "\n")+1:]) + 1
	return &syntaxError{msg: msg, line: line, col: column}
}

func (p *parser) space() {
	for p.at < len(p.text) {
		switch p.text[p.at] {
		case ' ', '\t', '\n', '\r':
			p.at++
		default:
			return
		}
	}
}

func (p *parser) peek() byte {
	if p.at < len(p.text) {
		return p.text[p.at]
	}
	return 0
}

func (p *parser) value(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errDepth
	}
	start := p.at
	value, err := p.bare(depth)
	if err == nil && p.visit != nil {
		p.visit(p.path, start, p.at, value)
	}
	return value, err
}

func (p *parser) bare(depth int) (any, error) {
	rest := p.text[p.at:]
	for _, one := range []struct {
		word  string
		value any
	}{{"null", nil}, {"true", true}, {"false", false}} {
		if strings.HasPrefix(rest, one.word) {
			p.at += len(one.word)
			return one.value, nil
		}
	}
	for _, word := range []string{"NaN", "Infinity", "-Infinity"} {
		if strings.HasPrefix(rest, word) {
			if !p.constants {
				return nil, errConstant
			}
			p.at += len(word)
			return number{text: word, float: true}, nil
		}
	}
	switch c := p.peek(); {
	case c == '"':
		return p.str()
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.list(depth)
	case c == '-' || (c >= '0' && c <= '9'):
		return p.number()
	}
	return nil, p.fail("Expecting value", p.at)
}

func (p *parser) digits() bool {
	start := p.at
	for p.peek() >= '0' && p.peek() <= '9' {
		p.at++
	}
	return p.at > start
}

func (p *parser) number() (any, error) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	if p.peek() == '0' {
		p.at++
	} else if !p.digits() {
		p.at = start
		return nil, p.fail("Expecting value", start)
	}
	float := false
	if mark := p.at; p.peek() == '.' {
		p.at++
		if p.digits() {
			float = true
		} else {
			p.at = mark
		}
	}
	if mark := p.at; p.peek() == 'e' || p.peek() == 'E' {
		p.at++
		if p.peek() == '+' || p.peek() == '-' {
			p.at++
		}
		if p.digits() {
			float = true
		} else {
			p.at = mark
		}
	}
	text := p.text[start:p.at]
	if !float {
		if len(text) > 4300 { // Python's own limit on the digits of an int
			return nil, errDigits
		}
		if text == "-0" {
			text = "0"
		}
		return number{text: text}, nil
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil {
		text = floatText(f)
	} // out of range: the text stays as the file has it
	return number{text: text, float: true}, nil
}

// floatText is Python's repr of a finite float.
func floatText(f float64) string {
	text := strconv.FormatFloat(f, 'e', -1, 64)
	exp, _ := strconv.Atoi(text[strings.IndexByte(text, 'e')+1:])
	if exp < -4 || exp >= 16 {
		return text
	}
	text = strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

func (p *parser) str() (string, error) {
	start := p.at
	p.at++
	var out []byte
	for {
		if p.at >= len(p.text) {
			return "", p.fail("Unterminated string starting at", start)
		}
		c := p.text[p.at]
		switch {
		case c == '"':
			p.at++
			return string(out), nil
		case c < 0x20:
			return "", p.fail("Invalid control character at", p.at)
		case c != '\\':
			out = append(out, c)
			p.at++
			continue
		}
		escape := p.at
		p.at++
		if p.at >= len(p.text) {
			return "", p.fail("Unterminated string starting at", start)
		}
		c = p.text[p.at]
		p.at++
		switch c {
		case '"', '\\', '/':
			out = append(out, c)
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", p.fail("Invalid \\uXXXX escape", escape+1)
			}
			if r >= 0xD800 && r < 0xDC00 && strings.HasPrefix(p.text[p.at:], "\\u") {
				mark := p.at
				p.at += 2
				low, ok := p.hex4()
				if ok && low >= 0xDC00 && low < 0xE000 {
					r = 0x10000 + (r-0xD800)<<10 + (low - 0xDC00)
				} else {
					p.at = mark
				}
			}
			if r >= 0xD800 && r < 0xE000 {
				// A lone surrogate: kept as bytes that are not UTF-8, so
				// that nothing can write it.
				out = append(out, 0xE0|byte(r>>12), 0x80|byte(r>>6)&0x3F, 0x80|byte(r)&0x3F)
			} else {
				out = utf8.AppendRune(out, r)
			}
		default:
			return "", p.fail("Invalid \\escape: ", escape)
		}
	}
}

func (p *parser) hex4() (rune, bool) {
	if p.at+4 > len(p.text) {
		return 0, false
	}
	var r rune
	for _, c := range []byte(p.text[p.at : p.at+4]) {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	p.at += 4
	return r, true
}

func (p *parser) object(depth int) (any, error) {
	out := newObject()
	p.at++
	p.space()
	if p.peek() == '}' {
		p.at++
		return out, nil
	}
	for {
		if p.peek() != '"' {
			return nil, p.fail("Expecting property name enclosed in double quotes", p.at)
		}
		key, err := p.str()
		if err != nil {
			return nil, err
		}
		if p.unique && out.has(key) {
			return nil, errRepeated
		}
		p.space()
		if p.peek() != ':' {
			return nil, p.fail("Expecting ':' delimiter", p.at)
		}
		p.at++
		p.space()
		p.path = append(p.path, key)
		value, err := p.value(depth + 1)
		p.path = p.path[:len(p.path)-1]
		if err != nil {
			return nil, err
		}
		out.set(key, value)
		p.space()
		if p.peek() == '}' {
			p.at++
			return out, nil
		}
		if p.peek() != ',' {
			return nil, p.fail("Expecting ',' delimiter", p.at)
		}
		p.at++
		p.space()
	}
}

func (p *parser) list(depth int) (any, error) {
	out := []any{}
	p.at++
	p.space()
	if p.peek() == ']' {
		p.at++
		return out, nil
	}
	for {
		p.path = append(p.path, indexMark+strconv.Itoa(len(out)))
		value, err := p.value(depth + 1)
		p.path = p.path[:len(p.path)-1]
		if err != nil {
			return nil, err
		}
		out = append(out, value)
		p.space()
		if p.peek() == ']' {
			p.at++
			return out, nil
		}
		if p.peek() != ',' {
			return nil, p.fail("Expecting ',' delimiter", p.at)
		}
		p.at++
		p.space()
	}
}

// encode is what a save writes: json.dumps(data, indent=2, ensure_ascii=False)
// and a newline. ok is false for text that is not UTF-8.
func encode(value any) (data []byte, ok bool) {
	var out strings.Builder
	write(&out, value, 0, true)
	text := out.String()
	if !utf8.ValidString(text) {
		return nil, false
	}
	return []byte(text + "\n"), true
}

// dumps is the one-line json.dumps, to compare values and to show one.
func dumps(value any) string {
	var out strings.Builder
	write(&out, value, 0, false)
	return out.String()
}

func write(out *strings.Builder, value any, level int, indent bool) {
	newline := func(level int) {
		if indent {
			out.WriteByte('\n')
			out.WriteString(strings.Repeat("  ", level))
		}
	}
	comma := func(i int) {
		if i > 0 {
			out.WriteByte(',')
			if !indent {
				out.WriteByte(' ')
			}
		}
		newline(level + 1)
	}
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case number:
		out.WriteString(v.text)
	case string:
		writeString(out, v)
	case []any:
		if len(v) == 0 {
			out.WriteString("[]")
			return
		}
		out.WriteByte('[')
		for i, item := range v {
			comma(i)
			write(out, item, level+1, indent)
		}
		newline(level)
		out.WriteByte(']')
	case *object:
		if len(v.keys) == 0 {
			out.WriteString("{}")
			return
		}
		out.WriteByte('{')
		for i, key := range v.keys {
			comma(i)
			writeString(out, key)
			out.WriteString(": ")
			write(out, v.vals[key], level+1, indent)
		}
		newline(level)
		out.WriteByte('}')
	}
}

func writeString(out *strings.Builder, text string) {
	out.WriteByte('"')
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '"', '\\':
			out.WriteByte('\\')
			out.WriteByte(c)
		case '\n':
			out.WriteString("\\n")
		case '\r':
			out.WriteString("\\r")
		case '\t':
			out.WriteString("\\t")
		case '\f':
			out.WriteString("\\f")
		case '\b':
			out.WriteString("\\b")
		default:
			if c < 0x20 {
				fmt.Fprintf(out, "\\u%04x", c)
			} else {
				out.WriteByte(c)
			}
		}
	}
	out.WriteByte('"')
}

// repr is Python's repr of a string, so a key or path from a file can never
// carry a line break or a control sequence into a message.
func repr(text string) string {
	quote := '\''
	if strings.Contains(text, "'") && !strings.Contains(text, "\"") {
		quote = '"'
	}
	var out strings.Builder
	out.WriteRune(quote)
	for _, r := range text {
		switch {
		case r == quote || r == '\\':
			out.WriteByte('\\')
			out.WriteRune(r)
		case r == '\n':
			out.WriteString("\\n")
		case r == '\r':
			out.WriteString("\\r")
		case r == '\t':
			out.WriteString("\\t")
		case unicode.IsPrint(r):
			out.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&out, "\\x%02x", r)
		case r < 0x10000:
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			fmt.Fprintf(&out, "\\U%08x", r)
		}
	}
	out.WriteRune(quote)
	return out.String()
}

// cut keeps the first n characters of text.
func cut(text string, n int) string {
	for i := range text {
		if n == 0 {
			return text[:i]
		}
		n--
	}
	return text
}

// kindName names a value's type for a message that must not show the value.
func kindName(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case string:
		if v == "" {
			return "an empty string"
		}
		return "a string"
	case number:
		return "a number"
	case []any:
		return "a list"
	}
	return "a mapping"
}

// wholeNumber reads an int, or a float with no fraction. A number outside
// int64 comes back as the nearest int64.
func wholeNumber(value any) (n int64, ok bool) {
	v, isNumber := value.(number)
	if !isNumber {
		return 0, false
	}
	if !v.float {
		n, err := strconv.ParseInt(v.text, 10, 64)
		return n, err == nil || errors.Is(err, strconv.ErrRange)
	}
	f, err := strconv.ParseFloat(v.text, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	switch {
	case f >= math.MaxInt64:
		return math.MaxInt64, true
	case f <= math.MinInt64:
		return math.MinInt64, true
	}
	return int64(f), true
}

// isInt reports a JSON integer; a float never is one, as in Python.
func isInt(value any) bool {
	v, ok := value.(number)
	return ok && !v.float
}

// ── the key table, read from talos.pipeline.schema.json ──────────────────────

// Key is one documented config key. A "*" segment stands for any name.
type Key struct {
	Key     string `json:"key"`
	Type    string `json:"type"`  // str, int, float, bool, list, map or secret
	Scope   string `json:"scope"` // any, repo or user
	Env     string `json:"env,omitempty"`
	Default any    `json:"default,omitempty"`
	Derived bool   `json:"derived,omitempty"`
	parts   []string
}

// builtinSecrets are the secret-typed rows of v0.29.0's defaults table. The
// schema calls them plain strings, so it cannot tell them apart.
var builtinSecrets = []string{
	"notifications.slack.webhook",
	"notifications.discord.webhook",
	"notifications.teams.webhook",
	"notifications.slack.bot_token",
	"notifications.discord.bot_token",
	"notifications.buzz.bot_key",
}

// Schema is the key table: which keys exist, their types and where each may be
// set.
type Schema struct {
	root    *object
	keys    []Key
	exact   map[string]int
	secrets [][]string
}

const (
	notePattern = "^_note($|_)"
	anyPattern  = "^[^.]+$"
)

var (
	schemaTypes = map[string]string{"string": "str", "integer": "int", "number": "float",
		"boolean": "bool", "array": "list", "object": "map"}
	envNote = regexp.MustCompile(`Environment override: ([A-Za-z_][A-Za-z0-9_]*)\.`)
)

// ParseSchema reads the bytes of the repository's talos.pipeline.schema.json.
// secretKeys adds secret-typed keys to the ones v0.29.0 has. A schema that does
// not state where a key may be set, or lacks a secret key, is refused.
func ParseSchema(data []byte, secretKeys ...string) (*Schema, error) {
	value, err := parseBytes(data)
	if err != nil {
		return nil, fmt.Errorf("settings: the schema is not valid JSON (%s)", typeOf(err))
	}
	root, ok := value.(*object)
	if !ok || digObject(root, "properties") == nil {
		return nil, errors.New("settings: the schema is not a JSON object with properties")
	}
	s := &Schema{root: root, exact: map[string]int{}}
	if err := s.read(root, nil); err != nil {
		return nil, err
	}
	for i, key := range s.keys {
		s.exact[key.Key] = i
	}
	for _, name := range append(append([]string{}, builtinSecrets...), secretKeys...) {
		i, ok := s.exact[name]
		if !ok || strings.Contains(name, "*") {
			return nil, fmt.Errorf("settings: the schema has no key %s, which holds a secret", name)
		}
		s.keys[i].Type = "secret"
		s.secrets = append(s.secrets, s.keys[i].parts)
	}
	return s, nil
}

// Keys lists the table in the schema's order.
func (s *Schema) Keys() []Key {
	return append([]Key{}, s.keys...)
}

func (s *Schema) read(node *object, path []string) error {
	properties := digObject(node, "properties")
	wildcard := digObject(node, "patternProperties", anyPattern)
	name := strings.Join(path, ".")
	switch {
	case name == "$schema" || name == "agents.profiles":
		return nil // an editor's opt-in, and a section of agents.* keys
	case name == "projects":
		s.keys = append(s.keys, Key{Key: "projects.*", Type: "map", Scope: "any", parts: []string{"projects", "*"}})
		return nil
	}
	text, described := node.get("description").(string)
	leaf := properties == nil && wildcard == nil
	if len(path) > 0 && (leaf || described) {
		key := Key{Key: name, parts: append([]string{}, path...), Derived: strings.Contains(text, "Derived at runtime")}
		kind, _ := node.get("type").(string)
		if kinds, ok := node.get("type").([]any); ok && len(kinds) > 0 {
			kind, _ = kinds[0].(string)
		}
		switch {
		case strings.HasPrefix(text, "Repo-only:"):
			key.Scope = "repo"
		case strings.HasPrefix(text, "One choice per machine:"):
			key.Scope = "user"
		case strings.HasPrefix(text, "May be set in the user-level file"):
			key.Scope = "any"
		}
		key.Type = schemaTypes[kind]
		if key.Scope == "" || key.Type == "" {
			return fmt.Errorf("settings: the schema does not state the type and scope of %s", name)
		}
		if found := envNote.FindStringSubmatch(text); found != nil {
			key.Env = found[1]
		}
		if node.has("default") {
			key.Default = plain(node.get("default"))
		}
		s.keys = append(s.keys, key)
	}
	if properties != nil {
		for _, child := range properties.keys {
			if next, ok := properties.vals[child].(*object); ok {
				if err := s.read(next, append(path[:len(path):len(path)], child)); err != nil {
					return err
				}
			}
		}
	}
	if wildcard != nil {
		return s.read(wildcard, append(path[:len(path):len(path)], "*"))
	}
	return nil
}

// plain turns a parsed value into one that encoding/json writes unchanged.
func plain(value any) any {
	if value == nil {
		return nil
	}
	text := strings.ToValidUTF8(dumps(value), "?")
	if !json.Valid([]byte(text)) { // NaN or Infinity, which only Python writes
		return text
	}
	return json.RawMessage(text)
}

func matches(template, parts []string) bool {
	if len(template) != len(parts) {
		return false
	}
	for i, part := range template {
		if part != "*" && part != parts[i] {
			return false
		}
	}
	return true
}

// find returns the table row of a key: the exact one, else a "*" row.
func (s *Schema) find(parts []string) (Key, bool) {
	if i, ok := s.exact[strings.Join(parts, ".")]; ok {
		return s.keys[i], true
	}
	for _, key := range s.keys {
		if matches(key.parts, parts) {
			return key, true
		}
	}
	return Key{}, false
}

// known is the loader's rule: a profile may hold any agents.* key but profile
// and profiles, and max_parallel of its own.
func (s *Schema) known(parts []string) bool {
	if _, ok := s.find(parts); ok {
		return true
	}
	if len(parts) < 4 || parts[0] != "agents" || parts[1] != "profiles" {
		return false
	}
	if len(parts) == 4 && parts[3] == "max_parallel" {
		return true
	}
	if parts[3] == "profile" || parts[3] == "profiles" {
		return false
	}
	_, ok := s.find(append([]string{"agents"}, parts[3:]...))
	return ok
}

// repoOnly is the loader's rule for the user file: a key equal to a repo-only
// row, a shorter prefix of one, or below one that ends in "*".
func (s *Schema) repoOnly(parts []string) bool {
	for _, key := range s.keys {
		if key.Scope != "repo" {
			continue
		}
		n := min(len(key.parts), len(parts))
		if matches(key.parts[:n], parts[:n]) && (len(parts) <= len(key.parts) || key.parts[len(key.parts)-1] == "*") {
			return true
		}
	}
	return false
}

// suggest is difflib.get_close_matches(key, candidates, n=1, cutoff=0.6) over
// the table, "*" segments filled from the key itself.
func (s *Schema) suggest(parts []string) string {
	word := []rune(strings.Join(parts, "."))
	if len(word) >= 200 {
		return ""
	}
	best, score := "", 0.0
	for _, key := range s.keys {
		name := key.parts
		if len(name) == len(parts) {
			name = append([]string{}, name...)
			for i, part := range name {
				if part == "*" {
					name[i] = parts[i]
				}
			}
		}
		text := strings.Join(name, ".")
		runes := []rune(text)
		if float64(2*min(len(runes), len(word))) < 0.6*float64(len(runes)+len(word)) {
			continue
		}
		got := similarity(runes, word)
		if got >= 0.6 && (got > score || (got == score && text > best)) {
			best, score = text, got
		}
	}
	return best
}

// similarity is difflib's SequenceMatcher(None, a, b).ratio().
func similarity(a, b []rune) float64 {
	if len(a)+len(b) == 0 {
		return 1
	}
	return 2 * float64(common(a, b)) / float64(len(a)+len(b))
}

func common(a, b []rune) int {
	besti, bestj, size := 0, 0, 0
	previous := make([]int, len(b)+1)
	for i := range a {
		current := make([]int, len(b)+1)
		for j := range b {
			if a[i] == b[j] {
				k := previous[j] + 1
				current[j+1] = k
				if k > size {
					besti, bestj, size = i-k+1, j-k+1, k
				}
			}
		}
		previous = current
	}
	if size == 0 {
		return 0
	}
	return size + common(a[:besti], b[:bestj]) + common(a[besti+size:], b[bestj+size:])
}

// typeProblems checks a config object's values against the schema's types.
// Unknown keys are the loader check's own warning, and null means unset.
func (s *Schema) typeProblems(data *object) []Entry {
	var out []Entry
	s.types(data, s.root, nil, &out)
	if projects := digObject(data, "projects"); projects != nil {
		for _, slug := range projects.keys {
			if section, ok := projects.vals[slug].(*object); ok {
				s.types(section, s.root, []string{"projects", slug}, &out)
			}
		}
	}
	return out
}

func (s *Schema) types(value any, node *object, path []string, out *[]Entry) {
	if value == nil {
		return
	}
	var wants []string
	switch t := node.get("type").(type) {
	case string:
		wants = []string{t}
	case []any:
		for _, one := range t {
			if name, ok := one.(string); ok {
				wants = append(wants, name)
			}
		}
	}
	got := jsonType(value)
	fits := len(wants) == 0
	for _, want := range wants {
		fits = fits || want == got || (want == "number" && got == "integer")
	}
	if !fits {
		key := joinKey(path)
		*out = append(*out, Entry{Key: &key, Kind: "schema",
			Message: fmt.Sprintf("%s: the schema expects %s, got %s", key, strings.Join(wants, "|"), got)})
		return
	}
	data, ok := value.(*object)
	if !ok {
		return
	}
	for _, key := range data.keys {
		next := digObject(node, "properties", key)
		if next == nil && !isNote(key) && !strings.Contains(key, ".") {
			next = digObject(node, "patternProperties", anyPattern)
		}
		if next == nil && !isNote(key) {
			next = digObject(node, "additionalProperties")
		}
		if next != nil {
			s.types(data.vals[key], next, append(path[:len(path):len(path)], key), out)
		}
	}
}

func jsonType(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case number:
		if v.float {
			return "number"
		}
		return "integer"
	case []any:
		return "array"
	}
	return "object"
}

// isNote reports a key that is prose, never config.
func isNote(leaf string) bool {
	return leaf == "_note" || leaf == "$schema" || strings.HasPrefix(leaf, "_note_")
}

// ── dot paths ────────────────────────────────────────────────────────────────

// splitKey reads a request's dot path. A registry slug may hold dots, so a "."
// inside a segment is written %2E and a "%" %25.
func splitKey(key string) ([]string, bool) {
	parts := strings.Split(key, ".")
	for i, part := range parts {
		if part == "" {
			return nil, false
		}
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "%2E", "."), "%25", "%")
	}
	return parts, true
}

// joinKey writes a path as a request names it: only the slug under projects is
// escaped, because no key of the table can hold a dot or a percent sign.
func joinKey(parts []string) string {
	out := append([]string{}, parts...)
	if len(out) > 1 && out[0] == "projects" {
		out[1] = strings.ReplaceAll(strings.ReplaceAll(out[1], "%", "%25"), ".", "%2E")
	}
	return strings.Join(out, ".")
}

// ── secrets ──────────────────────────────────────────────────────────────────

// secretShapes is pipeline-secret-shapes.py's list.
var secretShapes = []struct {
	label string
	rx    *regexp.Regexp
}{
	{"a Slack token", regexp.MustCompile(`xox[abposr]-[A-Za-z0-9-]{8,}`)},
	{"a Slack webhook URL", regexp.MustCompile(`hooks\.slack\.com/services/[A-Za-z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,}`)},
	{"a Discord webhook URL", regexp.MustCompile(`discord(?:app)?\.com/api/(?:v\d+/)?webhooks/\d+/[A-Za-z0-9_-]{20,}`)},
	{"a Teams webhook URL", regexp.MustCompile(`office(?:365)?\.com/webhook(?:b2)?/[0-9A-Fa-f]{8}-[0-9A-Fa-f-]{20,}`)},
	{"a GitHub token", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`)},
	{"a GitHub token", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`)},
	{"a GitLab token", regexp.MustCompile(`glpat-[A-Za-z0-9_-]{20,}`)},
	{"an API key", regexp.MustCompile(`(^|[^A-Za-z0-9_-])sk-[A-Za-z0-9_-]{20,}`)},
	{"an AWS access key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"a Nostr secret key", regexp.MustCompile(`nsec1[02-9ac-hj-np-z]{16,}`)},
	// Last, because it takes the rest of the text with it.
	{"a private key", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY.*`)},
}

var (
	reference = regexp.MustCompile(`^env:[A-Za-z_][A-Za-z0-9_]*$`)
	// secretish is --show's rule for the name of a key the table lacks.
	secretish = regexp.MustCompile(`(?i)token|secret|passw|webhook|api_?key|bot_?key|credential|private`)
	// Treat malformed authority boundaries conservatively. A slash, quote
	// or fragment inside an unescaped password is not a safe place to stop.
	userInfo = regexp.MustCompile(`://[^\r\n]*@`)
	bearer = regexp.MustCompile(`(?i)\bbearer[ \t]+[^\s"']+`)
	// quotedUserInfo is the same inside a sentence.
	quotedUserInfo = regexp.MustCompile(`://[^/?#\s"']*@`)
	// assigned finds a secret inside a longer string, such as a runner's
	// arguments.
	assigned = regexp.MustCompile(`(?i)(?:token|secret|passw(?:or)?d|api[_-]?key)["']?\s*[:=]\s*["']?[^\s"'$]{6,}`)
)

// secretShape names what a string looks like, or is empty. A value that starts
// env: is a reference and is never checked.
func secretShape(text string) string {
	if strings.HasPrefix(text, "env:") {
		return ""
	}
	for _, shape := range secretShapes {
		if shape.rx.MatchString(text) {
			return shape.label
		}
	}
	return ""
}

// scrub removes every secret-shaped part and URL user info from a message.
func scrub(text string) string {
	for _, shape := range secretShapes {
		text = shape.rx.ReplaceAllString(text, "${1}"+Masked)
	}
	text = bearer.ReplaceAllString(text, Masked)
	return quotedUserInfo.ReplaceAllString(text, "://"+Masked+"@")
}

// IsReference reports whether a secret-typed key may hold value: env:NAME.
func IsReference(value string) bool {
	return reference.MatchString(value)
}

func isReference(value any) bool {
	text, ok := value.(string)
	return ok && IsReference(text)
}

func empty(value any) bool {
	return value == nil || value == ""
}

// plainKey drops what a key of the table may be written under: a projects
// section, then a profile.
func plainKey(path []string) []string {
	if len(path) > 2 && path[0] == "projects" {
		path = path[2:]
	}
	if len(path) > 3 && path[0] == "agents" && path[1] == "profiles" {
		path = append([]string{"agents"}, path[3:]...)
	}
	return path
}

// hidden reports whether the value at path may not be shown. path may hold
// list indexes.
func (s *Schema) hidden(path []string, value any) bool {
	if empty(value) || isReference(value) {
		return false
	}
	var names []string
	for _, part := range path {
		if !strings.HasPrefix(part, indexMark) {
			names = append(names, part)
		}
	}
	names = plainKey(names)
	for _, secret := range s.secrets {
		if len(names) >= len(secret) && matches(secret, names[:len(secret)]) {
			return true
		}
	}
	switch v := value.(type) {
	case *object, []any, bool:
		return false
	case string:
		if secretShape(v) != "" || strings.HasPrefix(v, "env:") || userInfo.MatchString(v) || assigned.MatchString(v) || bearer.MatchString(v) {
			return true
		}
	}
	if len(names) == 0 || isNote(names[len(names)-1]) || s.known(names) {
		return false
	}
	return secretish.MatchString(strings.Join(names, "."))
}

// mask copies a value without what may not be shown.
func (s *Schema) mask(path []string, value any) any {
	if s.hidden(path, value) {
		return Masked
	}
	switch v := value.(type) {
	case *object:
		out := newObject()
		for _, key := range v.keys {
			out.set(scrub(key), s.mask(append(path[:len(path):len(path)], key), v.vals[key]))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = s.mask(append(path[:len(path):len(path)], indexMark+strconv.Itoa(i)), item)
		}
		return out
	}
	return value
}

type span struct {
	path       []string
	start, end int
}

func pathID(path []string) string {
	return strings.Join(path, "\x01")
}

// hiddenSpans finds every value of a JSON text that may not be shown, the
// earlier copies of a repeated key included. Containers come after their
// contents, so an inner span is dropped for the outer one.
func (s *Schema) hiddenSpans(text string) ([]span, error) {
	var found []span
	p := &parser{text: text, constants: true}
	p.visit = func(path []string, start, end int, value any) {
		if !s.hidden(path, value) {
			return
		}
		for len(found) > 0 && found[len(found)-1].start >= start {
			found = found[:len(found)-1]
		}
		found = append(found, span{append([]string{}, path...), start, end})
	}
	_, err := p.parse()
	return found, err
}

// maskText is the text of a file as it may leave the process: byte for byte,
// but for the values that are hidden. ok is false when the text does not
// parse, since no rule can then tell what in it is a secret.
func (s *Schema) maskText(text string) (masked string, ok bool) {
	found, err := s.hiddenSpans(text)
	if err != nil {
		return "", false
	}
	var out strings.Builder
	at := 0
	for _, one := range found {
		out.WriteString(text[at:one.start])
		out.WriteString(`"` + Masked + `"`)
		at = one.end
	}
	out.WriteString(text[at:])
	masked = out.String()
	// What is left can only stand in the name of a key.
	for _, shape := range secretShapes[:len(secretShapes)-1] {
		masked = shape.rx.ReplaceAllString(masked, "${1}"+Masked)
	}
	return masked, true
}

// unmask puts the real values back into typed text that still holds the mask
// where maskText put it. A mask in any other place is left for the caller to
// refuse. A mask inside a list is filled only while the list is unchanged,
// since an index alone does not say which item it was.
func (s *Schema) unmask(typed, current string) string {
	if !strings.Contains(typed, Masked) {
		return typed
	}
	found, err := s.hiddenSpans(current)
	if err != nil || len(found) == 0 {
		return typed
	}
	real := map[string]string{}
	for _, one := range found {
		real[pathID(one.path)] = current[one.start:one.end]
	}
	draft, err := parseStrict(typed)
	if err != nil {
		return typed
	}
	before, err := parseBytes([]byte(current))
	if err != nil {
		return typed
	}
	shown := s.mask(nil, before)
	type fill struct {
		start, end int
		text       string
	}
	var fills []fill
	p := &parser{text: typed}
	p.visit = func(path []string, start, end int, value any) {
		if value != Masked {
			return
		}
		text, ok := real[pathID(path)]
		if !ok {
			return
		}
		for i, part := range path {
			if strings.HasPrefix(part, indexMark) {
				if dumps(dig(draft, path[:i])) != dumps(dig(shown, path[:i])) {
					return
				}
				break
			}
		}
		fills = append(fills, fill{start, end, text})
	}
	if _, err := p.parse(); err != nil {
		return typed
	}
	sort.Slice(fills, func(i, j int) bool { return fills[i].start < fills[j].start })
	var out strings.Builder
	at := 0
	for _, one := range fills {
		out.WriteString(typed[at:one.start])
		out.WriteString(one.text)
		at = one.end
	}
	out.WriteString(typed[at:])
	return out.String()
}

// ── URLs, split as Python's urllib.parse.urlsplit does ───────────────────────

type splitURL struct {
	scheme, netloc, host string
}

// parseURL returns ok false where urlsplit raises: brackets that do not match
// or do not hold an address.
func parseURL(text string) (out splitURL, ok bool) {
	text = strings.TrimLeftFunc(text, func(r rune) bool { return r <= ' ' })
	text = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(text)
	if i := strings.IndexByte(text, ':'); i > 0 && schemeName.MatchString(text[:i]) {
		out.scheme, text = strings.ToLower(text[:i]), text[i+1:]
	}
	if !strings.HasPrefix(text, "//") {
		return out, true
	}
	text = text[2:]
	if i := strings.IndexAny(text, "/?#"); i >= 0 {
		text = text[:i]
	}
	out.netloc = text
	host := text[strings.LastIndexByte(text, '@')+1:]
	if strings.ContainsAny(text, "[]") {
		end := strings.IndexByte(host, ']')
		if !strings.HasPrefix(host, "[") || end < 0 || strings.ContainsAny(text[:len(text)-len(host)], "[]") ||
			!addressText.MatchString(host[1:end]) {
			return out, false
		}
		out.host = strings.ToLower(host[1:end])
		return out, true
	}
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	out.host = strings.ToLower(host)
	return out, true
}

var (
	schemeName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)
	addressText = regexp.MustCompile(`^[0-9A-Fa-f:.]+(?:%[A-Za-z0-9_.-]+)?$`)
)
