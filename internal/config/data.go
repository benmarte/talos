package config

import (
	_ "embed"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// This file holds the two things every other file reads: the schema table and
// the value model (JSON in, Python-compatible text out).

// ── The schema table ────────────────────────────────────────────────────────

// DefaultsTSV is the config schema table: 219 rows of six tab-separated columns
// (key, type, default, derived, env override, scope), each ending in a newline.
// "*" stands for one dynamic path segment, and a list default joins its items
// with the two characters \n. The rows are v0.29.0's heredoc in
// scripts/pipeline-defaults.sh, except that docs.paths names this file in place
// of that script. It is a file of its own, not Go text, because the merge queue
// and the landing sync read it out of the Git tree of a Talos pull request to
// regenerate the config table of docs/reference.md (internal/mergetable).
//
//go:embed defaults.tsv
var DefaultsTSV string

type schemaRow struct {
	key     string
	parts   []string
	typ     string
	def     string
	derived bool
	native  bool   // not in v0.29.0
	env     string // "" when the key has no environment override
	scope   string
}

func (r *schemaRow) wildcard() bool { return strings.Contains(r.key, "*") }

// nativeTSV holds the keys that v0.29.0 does not have, in the same columns.
// The release's rows in defaults.tsv stay as they are. The settings form is
// drawn from that table, so these are written in the user file or in its
// Raw JSON page.
const nativeTSV = `dashboard.remote.issuer	str		-	-	user
dashboard.remote.assertion_header	str		-	-	user
dashboard.release_check	bool	true	-	-	user
`

type schemaTable struct {
	rows  []*schemaRow
	exact map[string]*schemaRow
}

// schema parses the table on first use, so importing the package does nothing.
var schema = sync.OnceValue(func() *schemaTable {
	t := &schemaTable{exact: map[string]*schemaRow{}}
	for _, line := range strings.Split(DefaultsTSV+nativeTSV, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 || f[0] == "" {
			continue
		}
		r := &schemaRow{
			key: f[0], parts: strings.Split(f[0], "."), typ: f[1], def: f[2],
			derived: f[3] == "derived", env: f[4], scope: f[5],
		}
		r.native = len(t.rows) >= strings.Count(DefaultsTSV, "\n")
		if r.env == "-" {
			r.env = ""
		}
		t.rows = append(t.rows, r)
		t.exact[r.key] = r
	}
	return t
})

// row finds key's row: the exact key first, then the first "*" template with
// the same number of segments. It returns nil for a key the table lacks.
func (t *schemaTable) row(key string) *schemaRow {
	if key == "" {
		return nil
	}
	if r, ok := t.exact[key]; ok {
		return r
	}
	parts := strings.Split(key, ".")
	for _, r := range t.rows {
		if r.wildcard() && matchTemplate(r.parts, parts) {
			return r
		}
	}
	return nil
}

func matchTemplate(tmpl, parts []string) bool {
	if len(tmpl) != len(parts) {
		return false
	}
	for i, t := range tmpl {
		if t != "*" && t != parts[i] {
			return false
		}
	}
	return true
}

// value is the row's default as a typed value. The second result is false when
// the table states none: a derived key, a mapping, or an empty number or bool.
func (r *schemaRow) value() (any, bool) {
	if r == nil || r.derived {
		return nil, false
	}
	switch r.typ {
	case "bool":
		if r.def == "true" || r.def == "false" {
			return r.def == "true", true
		}
		return nil, false
	case "int":
		n, err := strconv.ParseInt(r.def, 10, 64)
		if err != nil {
			return nil, false
		}
		return n, true
	case "float":
		f, err := strconv.ParseFloat(r.def, 64)
		if err != nil {
			return nil, false
		}
		return f, true
	case "list":
		out := []any{}
		if r.def != "" {
			for _, item := range strings.Split(r.def, `\n`) {
				out = append(out, item)
			}
		}
		return out, true
	case "map":
		return nil, false
	}
	return r.def, true
}

// DefaultText returns key's table default as `pipeline-config.sh KEY` prints it
// when no layer sets the key: list items on separate lines, and an empty string
// for a derived key. The second result is false when the table has no such key.
func DefaultText(key string) (string, bool) {
	r := schema().row(key)
	if r == nil {
		return "", false
	}
	if r.derived {
		return "", true
	}
	return strings.ReplaceAll(r.def, `\n`, "\n"), true
}

// Keys returns every key of the schema table, in table order. A "*" segment
// stands for a dynamic name.
func Keys() []string {
	rows := schema().rows
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.key
	}
	return out
}

// ── Values ──────────────────────────────────────────────────────────────────
//
// A loaded value is one of nil, bool, int64, *big.Int (an integer outside
// int64), float64, string, []any or *object. Nothing changes a value in place
// once it is part of a layer: a step that edits a mapping clones it first.

// object is a JSON object that keeps the order its keys were written in.
type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

func (o *object) get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.vals[k]
	return v, ok
}

// at is get without the presence flag: nil for an absent key.
func (o *object) at(k string) any {
	v, _ := o.get(k)
	return v
}

func (o *object) has(k string) bool {
	_, ok := o.get(k)
	return ok
}

func (o *object) size() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

func (o *object) names() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

func (o *object) set(k string, v any) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, name := range o.keys {
		if name == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}

// clone copies the mapping itself and shares the values.
func (o *object) clone() *object {
	out := &object{vals: make(map[string]any, o.size())}
	for _, k := range o.names() {
		out.set(k, o.vals[k])
	}
	return out
}

// mapping returns v as an object, or nil when it is anything else.
func mapping(v any) *object {
	o, _ := v.(*object)
	return o
}

// walk follows parts through nested mappings; nil when the path is not there.
func walk(o *object, parts []string) any {
	var cur any = o
	for _, p := range parts {
		m := mapping(cur)
		v, ok := m.get(p)
		if !ok {
			return nil
		}
		cur = v
	}
	if m, ok := cur.(*object); ok && m == nil {
		return nil
	}
	return cur
}

// deepMerge lays over on top of base: mappings merge, everything else replaces,
// and a null never erases a value that is already there.
func deepMerge(base, over *object) *object {
	out := base.clone()
	for _, k := range over.names() {
		v := over.vals[k]
		old, exists := out.get(k)
		if v == nil && exists {
			continue
		}
		vm, om := mapping(v), mapping(old)
		if vm != nil && om != nil {
			out.set(k, deepMerge(om, vm))
		} else {
			out.set(k, v)
		}
	}
	return out
}

// export makes a detached copy of a value for a caller: map[string]any for a
// mapping, []any for a list, scalars as they are.
func export(v any) any {
	switch x := v.(type) {
	case *object:
		out := make(map[string]any, x.size())
		for _, k := range x.names() {
			out[k] = export(x.vals[k])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = export(item)
		}
		return out
	case *big.Int:
		return new(big.Int).Set(x)
	}
	return v
}

func normInt(n *big.Int) any {
	if n.IsInt64() {
		return n.Int64()
	}
	return n
}

// intValue is v as an integer when v is one; a bool or a float is not.
func intValue(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	}
	return nil, false
}

// wholeValue is intValue that also takes a finite float with no fraction.
func wholeValue(v any) (*big.Int, bool) {
	if f, ok := v.(float64); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return nil, false
		}
		n, _ := new(big.Float).SetFloat64(f).Int(nil)
		return n, true
	}
	return intValue(v)
}

// truthy is Python's bool(v).
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *object:
		return x.size() > 0
	}
	return true
}

// ── JSON ────────────────────────────────────────────────────────────────────

var (
	errJSON = errors.New("JSONDecodeError")
	errUTF8 = errors.New("UnicodeDecodeError")
)

const (
	maxJSONDepth  = 990  // Python's parser gives up near its recursion limit
	maxIntegerLen = 4300 // and refuses a longer integer literal
)

type jsonParser struct {
	s      string
	i      int
	unique bool // refuse a key that appears twice in one object
}

// parseJSON reads one JSON document the way Python's json module does: integers
// keep their type and precision, a repeated key takes its last value (unless
// unique is set), and NaN and the infinities are accepted. An error never
// carries any of the text.
func parseJSON(raw []byte, unique bool) (any, error) {
	if !utf8.Valid(raw) {
		return nil, errUTF8
	}
	p := &jsonParser{s: string(raw), unique: unique}
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i != len(p.s) {
		return nil, errJSON
	}
	return v, nil
}

func (p *jsonParser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

// take consumes lit when the input continues with it.
func (p *jsonParser) take(lit string) bool {
	if strings.HasPrefix(p.s[p.i:], lit) {
		p.i += len(lit)
		return true
	}
	return false
}

func (p *jsonParser) value(depth int) (any, error) {
	if depth > maxJSONDepth {
		return nil, errJSON
	}
	p.space()
	if p.i >= len(p.s) {
		return nil, errJSON
	}
	switch c := p.s[p.i]; {
	case c == '{':
		p.i++
		return p.object(depth)
	case c == '[':
		p.i++
		return p.array(depth)
	case c == '"':
		p.i++
		return p.str()
	case p.take("null"):
		return nil, nil
	case p.take("true"):
		return true, nil
	case p.take("false"):
		return false, nil
	case p.take("NaN"):
		return math.NaN(), nil
	case p.take("Infinity"):
		return math.Inf(1), nil
	case p.take("-Infinity"):
		return math.Inf(-1), nil
	case c == '-' || isDigit(c):
		return p.number()
	}
	return nil, errJSON
}

func (p *jsonParser) object(depth int) (any, error) {
	out := newObject()
	p.space()
	if p.take("}") {
		return out, nil
	}
	for {
		p.space()
		if !p.take(`"`) {
			return nil, errJSON
		}
		k, err := p.str()
		if err != nil {
			return nil, err
		}
		if p.unique && out.has(k) {
			return nil, errJSON
		}
		p.space()
		if !p.take(":") {
			return nil, errJSON
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		out.set(k, v)
		p.space()
		if p.take("}") {
			return out, nil
		}
		if !p.take(",") {
			return nil, errJSON
		}
	}
}

func (p *jsonParser) array(depth int) (any, error) {
	out := []any{}
	p.space()
	if p.take("]") {
		return out, nil
	}
	for {
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.space()
		if p.take("]") {
			return out, nil
		}
		if !p.take(",") {
			return nil, errJSON
		}
	}
}

// str reads the rest of a string whose opening quote is already consumed.
func (p *jsonParser) str() (string, error) {
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		switch {
		case c == '"':
			return b.String(), nil
		case c < 0x20:
			return "", errJSON
		case c != '\\':
			b.WriteByte(c)
			continue
		}
		if p.i >= len(p.s) {
			return "", errJSON
		}
		c = p.s[p.i]
		p.i++
		switch c {
		case '"', '\\', '/':
			b.WriteByte(c)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", errJSON
			}
			if r >= 0xD800 && r < 0xE000 {
				// Only a proper pair is a character; half of one has no UTF-8
				// form, so the document is refused rather than altered.
				if r >= 0xDC00 || !p.take(`\u`) {
					return "", errJSON
				}
				low, ok := p.hex4()
				if !ok || low < 0xDC00 || low >= 0xE000 {
					return "", errJSON
				}
				r = 0x10000 + (r-0xD800)<<10 + (low - 0xDC00)
			}
			b.WriteRune(r)
		default:
			return "", errJSON
		}
	}
	return "", errJSON
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.i+4 > len(p.s) {
		return 0, false
	}
	var r rune
	for _, c := range []byte(p.s[p.i : p.i+4]) {
		switch {
		case isDigit(c):
			r = r<<4 + rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 + rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 + rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	p.i += 4
	return r, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *jsonParser) digits() int {
	start := p.i
	for p.i < len(p.s) && isDigit(p.s[p.i]) {
		p.i++
	}
	return p.i - start
}

func (p *jsonParser) number() (any, error) {
	start := p.i
	p.take("-")
	if !p.take("0") && p.digits() == 0 {
		return nil, errJSON
	}
	isFloat := false
	if mark := p.i; p.take(".") {
		if p.digits() == 0 {
			p.i = mark // "1." is the number 1 and then a stray dot
		} else {
			isFloat = true
		}
	}
	if mark := p.i; p.take("e") || p.take("E") {
		if !p.take("+") {
			p.take("-")
		}
		if p.digits() == 0 {
			p.i = mark
		} else {
			isFloat = true
		}
	}
	text := p.s[start:p.i]
	if isFloat {
		// A literal out of range is an infinity, as in Python.
		f, err := strconv.ParseFloat(text, 64)
		if err != nil && !math.IsInf(f, 0) {
			return nil, errJSON
		}
		return f, nil
	}
	if len(text) > maxIntegerLen {
		return nil, errJSON
	}
	n, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return nil, errJSON
	}
	return normInt(n), nil
}

// jsonStyle selects how encodeJSON lays a document out.
type jsonStyle struct {
	item, key string // the separators
	sorted    bool   // sort the keys of every object
	strict    bool   // refuse NaN and the infinities
}

var (
	jsonSpaced  = jsonStyle{item: ", ", key: ": "}
	jsonCompact = jsonStyle{item: ",", key: ":"}
	jsonGuard   = jsonStyle{item: ", ", key: ": ", sorted: true}
	jsonPolicy  = jsonStyle{item: ",", key: ":", sorted: true, strict: true}
)

// encodeJSON writes v exactly as Python's json.dumps does (ASCII only), because
// digests of the text are compared with ones the reference scripts made.
func encodeJSON(v any, style jsonStyle) (string, error) {
	b, err := appendJSON(nil, v, style)
	return string(b), err
}

func appendJSON(b []byte, v any, style jsonStyle) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, x), nil
	case int64:
		return strconv.AppendInt(b, x, 10), nil
	case *big.Int:
		return x.Append(b, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			if style.strict {
				return b, errJSON
			}
			switch {
			case x > 0:
				return append(b, "Infinity"...), nil
			case x < 0:
				return append(b, "-Infinity"...), nil
			}
			return append(b, "NaN"...), nil
		}
		return append(b, floatText(x)...), nil
	case string:
		return appendJSONString(b, x), nil
	case []any:
		b = append(b, '[')
		var err error
		for i, item := range x {
			if i > 0 {
				b = append(b, style.item...)
			}
			if b, err = appendJSON(b, item, style); err != nil {
				return b, err
			}
		}
		return append(b, ']'), nil
	case *object:
		b = append(b, '{')
		var err error
		keys := x.names()
		if style.sorted {
			keys = sortedCopy(keys)
		}
		for i, k := range keys {
			if i > 0 {
				b = append(b, style.item...)
			}
			b = appendJSONString(b, k)
			b = append(b, style.key...)
			if b, err = appendJSON(b, x.vals[k], style); err != nil {
				return b, err
			}
		}
		return append(b, '}'), nil
	}
	return b, errJSON
}

const hexDigits = "0123456789abcdef"

func appendUnit(b []byte, u rune) []byte {
	return append(b, '\\', 'u', hexDigits[u>>12&15], hexDigits[u>>8&15], hexDigits[u>>4&15], hexDigits[u&15])
}

func appendJSONString(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b = appendUnit(b, 0xDC00+rune(s[i])) // Python's surrogateescape
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r == '\n':
			b = append(b, `\n`...)
		case r == '\r':
			b = append(b, `\r`...)
		case r == '\t':
			b = append(b, `\t`...)
		case r == '\f':
			b = append(b, `\f`...)
		case r == '\b':
			b = append(b, `\b`...)
		case r >= 0x20 && r < 0x7f:
			b = append(b, byte(r))
		case r >= 0x10000:
			b = appendUnit(b, 0xD800+(r-0x10000)>>10)
			b = appendUnit(b, 0xDC00+(r-0x10000)&0x3ff)
		default:
			b = appendUnit(b, r)
		}
		i += n
	}
	return append(b, '"')
}

// ── Python text ─────────────────────────────────────────────────────────────

// floatText is Python's repr of a float: the shortest digits that read back,
// with an exponent only below 1e-4 and from 1e16 up.
func floatText(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyStr is Python's str(v).
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

// pyRepr is Python's repr(v).
func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(x, 10)
	case *big.Int:
		return x.String()
	case float64:
		return floatText(x)
	case string:
		return reprString(x)
	case []any:
		items := make([]string, len(x))
		for i, item := range x {
			items[i] = pyRepr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case *object:
		items := make([]string, 0, x.size())
		for _, k := range x.names() {
			items = append(items, reprString(k)+": "+pyRepr(x.vals[k]))
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return "?"
}

func reprString(s string) string {
	quote := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b.Write(appendUnit(nil, 0xDC00+rune(s[i])))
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
			b.WriteString(`\x`)
			b.WriteByte(hexDigits[r>>4&15])
			b.WriteByte(hexDigits[r&15])
		case r < 0x10000:
			b.Write(appendUnit(nil, r))
		default:
			b.WriteString(`\U`)
			for shift := 28; shift >= 0; shift -= 4 {
				b.WriteByte(hexDigits[r>>shift&15])
			}
		}
		i += n
	}
	b.WriteRune(quote)
	return b.String()
}

// cut keeps the first n characters of s.
func cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// printable is Python's str.isprintable.
func printable(s string) bool {
	for i, r := range s {
		if r == utf8.RuneError {
			if _, n := utf8.DecodeRuneInString(s[i:]); n == 1 {
				return false
			}
		}
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// strip is Python's str.strip.
func strip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
	})
}
