package glvcs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Provider answers are passed on with their raw keys, so JSON is kept as an
// ordered value and written the way the reference writes it: keys in arrival
// order, ", " and ": " separators, ASCII only.

const maxJSONDepth = 500

type member struct {
	key string
	val any
}

type object struct {
	members []member
}

// newObject builds an object from alternating keys and values.
func newObject(pairs ...any) *object {
	o := &object{}
	for i := 0; i+1 < len(pairs); i += 2 {
		key, _ := pairs[i].(string)
		o.set(key, pairs[i+1])
	}
	return o
}

func (o *object) lookup(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	for i := range o.members {
		if o.members[i].key == key {
			return o.members[i].val, true
		}
	}
	return nil, false
}

func (o *object) get(key string) any {
	v, _ := o.lookup(key)
	return v
}

func (o *object) set(key string, val any) {
	for i := range o.members {
		if o.members[i].key == key {
			o.members[i].val = val
			return
		}
	}
	o.members = append(o.members, member{key: key, val: val})
}

func (o *object) clone() *object {
	return &object{members: append([]member(nil), o.members...)}
}

// parseJSONStream reads every JSON value in data, back to back.
func parseJSONStream(data []byte) ([]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out []any
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		v, err := decodeValue(dec, tok, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

func parseJSON(data []byte) (any, error) {
	vals, err := parseJSONStream(data)
	if err != nil {
		return nil, err
	}
	if len(vals) != 1 {
		return nil, errors.New("expected one JSON value")
	}
	return vals[0], nil
}

func nextToken(dec *json.Decoder) (json.Token, error) {
	tok, err := dec.Token()
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return tok, err
}

func decodeValue(dec *json.Decoder, tok json.Token, depth int) (any, error) {
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth > maxJSONDepth {
		return nil, errors.New("JSON is nested too deeply")
	}
	switch delim {
	case '{':
		o := &object{}
		for {
			tok, err := nextToken(dec)
			if err != nil {
				return nil, err
			}
			if end, isDelim := tok.(json.Delim); isDelim && end == '}' {
				return o, nil
			}
			key, isKey := tok.(string)
			if !isKey {
				return nil, errors.New("JSON object key is not a string")
			}
			tok, err = nextToken(dec)
			if err != nil {
				return nil, err
			}
			val, err := decodeValue(dec, tok, depth+1)
			if err != nil {
				return nil, err
			}
			o.set(key, val)
		}
	case '[':
		list := []any{}
		for {
			tok, err := nextToken(dec)
			if err != nil {
				return nil, err
			}
			if end, isDelim := tok.(json.Delim); isDelim && end == ']' {
				return list, nil
			}
			val, err := decodeValue(dec, tok, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, val)
		}
	}
	return nil, errors.New("unexpected JSON delimiter")
}

func dumps(v any) string {
	return string(appendJSON(nil, v, false))
}

func dumpsSorted(v any) string {
	return string(appendJSON(nil, v, true))
}

func appendJSON(b []byte, v any, sorted bool) []byte {
	switch v := v.(type) {
	case nil:
		return append(b, "null"...)
	case bool:
		return strconv.AppendBool(b, v)
	case int:
		return strconv.AppendInt(b, int64(v), 10)
	case json.Number:
		return append(b, numberText(v)...)
	case string:
		return appendJSONString(b, v)
	case []any:
		b = append(b, '[')
		for i, item := range v {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = appendJSON(b, item, sorted)
		}
		return append(b, ']')
	case *object:
		members := v.members
		if sorted {
			members = append([]member(nil), members...)
			sort.SliceStable(members, func(i, j int) bool { return members[i].key < members[j].key })
		}
		b = append(b, '{')
		for i, m := range members {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = appendJSONString(b, m.key)
			b = append(b, ": "...)
			b = appendJSON(b, m.val, sorted)
		}
		return append(b, '}')
	}
	return appendJSONString(b, fmt.Sprint(v))
}

func appendJSONString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	unit := func(b []byte, u uint16) []byte {
		return append(b, '\\', 'u', hex[u>>12&15], hex[u>>8&15], hex[u>>4&15], hex[u&15])
	}
	b = append(b, '"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r == '\n':
			b = append(b, '\\', 'n')
		case r == '\r':
			b = append(b, '\\', 'r')
		case r == '\t':
			b = append(b, '\\', 't')
		case r == '\b':
			b = append(b, '\\', 'b')
		case r == '\f':
			b = append(b, '\\', 'f')
		case r >= ' ' && r <= '~':
			b = append(b, byte(r))
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			b = unit(unit(b, uint16(hi)), uint16(lo))
		default:
			b = unit(b, uint16(r))
		}
	}
	return append(b, '"')
}

func numberText(n json.Number) string {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		if s == "-0" {
			return "0"
		}
		return s
	}
	f, _ := strconv.ParseFloat(s, 64)
	return floatText(f)
}

// floatText writes a float as Python's repr does.
func floatText(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	exp, _ := strconv.Atoi(s[strings.IndexByte(s, 'e')+1:])
	if exp < -4 || exp >= 16 {
		return s
	}
	s = strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func asObject(v any) *object {
	o, _ := v.(*object)
	return o
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func asText(v any) string {
	s, _ := v.(string)
	return s
}

// intText is the decimal form of a JSON integer; false for anything else.
func intText(v any) (string, bool) {
	n, ok := v.(json.Number)
	if !ok || strings.ContainsAny(n.String(), ".eE") {
		return "", false
	}
	return numberText(n), true
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	case []any:
		return len(v) > 0
	case *object:
		return len(v.members) > 0
	}
	return true
}

func firstTruthy(vals ...any) any {
	for _, v := range vals {
		if truthy(v) {
			return v
		}
	}
	return nil
}

func sameValue(a, b any) bool {
	return dumpsSorted(a) == dumpsSorted(b)
}

func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func isWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

func strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

func rstrip(s string) string {
	return strings.TrimRightFunc(s, isSpace)
}

func lstrip(s string) string {
	return strings.TrimLeftFunc(s, isSpace)
}

// splitLines cuts at every line boundary, with no empty last line.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !isLineBreak(r) {
			i += size
			continue
		}
		out = append(out, s[start:i])
		i += size
		if r == '\r' && i < len(s) && s[i] == '\n' {
			i++
		}
		start = i
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// listLines is a list setting: one entry a line, blanks dropped.
func listLines(s string) []string {
	var out []string
	for _, l := range splitLines(s) {
		if l = strip(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func capRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// shellText is a file or stdin as command substitution hands it on: no NUL
// bytes and no trailing newlines.
func shellText(b []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(b), "\x00", ""), "\n")
}

func validText(s string) string {
	return strings.ToValidUTF8(s, "\ufffd")
}

// oneLine turns control characters and runs of blanks into one space.
func oneLine(s string, limit int) string {
	fields := strings.FieldsFunc(validText(s), func(r rune) bool { return isSpace(r) || unicode.IsControl(r) })
	return strip(capRunes(strings.Join(fields, " "), limit))
}

func quote(s, safe string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '_', c == '.', c == '-', c == '~', strings.IndexByte(safe, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isPositive(s string) bool {
	return isDigits(s) && s[0] != '0'
}

func isHex(s string, sizes ...int) bool {
	ok := false
	for _, n := range sizes {
		ok = ok || len(s) == n
	}
	if !ok {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

func containsFold(list []string, s string) bool {
	for _, item := range list {
		if strings.EqualFold(item, s) {
			return true
		}
	}
	return false
}
