package filevcs

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	bodyMaxRunes = 65536  // GitHub's comment limit, applied to every provider
	bodyMaxBytes = 120000 // below Linux's limit for one argument
	bodyMaxFile  = 4 * bodyMaxRunes
)

// spaceClass is the inside of a character class with the white space of the
// reference's text functions, which is wider than RE2's \s.
const spaceClass = `\t-\r\x1c-\x20\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r >= 0x1c && r <= 0x20, r >= 0x2000 && r <= 0x200a:
		return true
	}
	switch r {
	case 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return false
}

func trimSpace(s string) string { return strings.TrimFunc(s, isSpace) }

func trimRightSpace(s string) string { return strings.TrimRightFunc(s, isSpace) }

func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// splitLines splits at every line boundary of the reference's text functions.
// A final boundary starts no further line.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		default:
			continue
		}
		if r == '\n' && i > 0 && s[i-1] == '\r' {
			start = i + 1 // the second half of one \r\n
			continue
		}
		lines = append(lines, s[start:i])
		start = i + utf8.RuneLen(r)
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// shellText is the text a shell keeps of a captured output: no NUL bytes and no
// final newlines.
func shellText(b []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(b), "\x00", ""), "\n")
}

// firstTextLine is the first line with text on it, trimmed.
func firstTextLine(b []byte) string {
	for _, line := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// readBody reads the text of a --body-file argument: "-" is stdin. limit is how
// the verb's messages name the character limit.
func (a *Adapter) readBody(c *call, src, limit string) (string, error) {
	if src == "-" {
		if c.stdin == nil {
			return "", fail(1, "pipeline-vcs: %s --body-file -: stdin is closed or a terminal; pipe the text in (heredoc)", c.verb)
		}
		return shellText(c.stdin), nil
	}
	unreadable := fail(1, "pipeline-vcs: %s --body-file: cannot read '%s'", c.verb, src)
	if src == "" {
		return "", unreadable
	}
	f, err := os.Open(a.resolve(src))
	if err != nil {
		return "", unreadable
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.IsDir() {
		return "", unreadable
	}
	data, err := io.ReadAll(io.LimitReader(f, bodyMaxFile+1))
	if err != nil {
		return "", unreadable
	}
	if len(data) > bodyMaxFile {
		return "", tooManyRunes(c.verb, limit)
	}
	return shellText(data), nil
}

func tooManyRunes(verb, limit string) error {
	return fail(1, "pipeline-vcs: %s: body is longer than %d characters (%s); nothing posted.", verb, bodyMaxRunes, limit)
}

func checkCaps(verb, body, limit string) error {
	if utf8.RuneCountInString(body) > bodyMaxRunes {
		return tooManyRunes(verb, limit)
	}
	if len(body) > bodyMaxBytes {
		return fail(1, "pipeline-vcs: %s: body is longer than %d bytes (Linux caps one argument at 128 KiB); nothing posted.", verb, bodyMaxBytes)
	}
	return nil
}

// bodyFlag turns `<n> --body-file <path|->` into `<n> <text>` for the verbs with
// a plain free text (close-issue, approve-pr). Any other form is left alone.
func (a *Adapter) bodyFlag(c *call) error {
	if len(c.args) < 3 || c.args[1] != "--body-file" {
		return nil
	}
	const limit = "GitHub's limit"
	body, err := a.readBody(c, c.args[2], limit)
	if err != nil {
		return err
	}
	c.args = []string{c.args[0], body}
	return checkCaps(c.verb, body, limit)
}

// commentBody applies the checks every comment passes before a provider sees it
// and turns the arguments into `<n> <text>`.
func (a *Adapter) commentBody(c *call) error {
	const limit = "GitHub's comment limit"
	if c.arg(1) == "-" || (c.arg(1) == "--body" && c.arg(2) == "-") {
		return fail(1, "pipeline-vcs: %s: a body of exactly '-' is not stdin; use: %s <number> --body-file - (text on stdin). Nothing posted.", c.verb, c.verb)
	}
	fromFile := false
	if len(c.args) >= 3 {
		switch c.args[1] {
		case "--body-file":
			fromFile = true
			body, err := a.readBody(c, c.args[2], limit)
			if err != nil {
				return err
			}
			c.args = []string{c.args[0], body}
		case "--body":
			c.args = []string{c.args[0], c.args[2]}
		}
	}
	if len(c.args) < 2 {
		return nil
	}
	body := c.args[1]
	if strings.HasPrefix(body, "--") {
		return fail(1, "pipeline-vcs: %s: body looks like a flag ('%s'), not comment text.\n"+
			"              Usage: %s <number> <body>            # body is POSITIONAL\n"+
			"              or:    %s <number> --body-file <path>", c.verb, body, c.verb, c.verb)
	}
	if !fromFile && a.isBodyPath(body) {
		return fail(1, "pipeline-vcs: %s: body looks like a file path ('%s'), not comment text.\n"+
			"pipeline-vcs:   Use --body-file to post a file:\n"+
			"pipeline-vcs:     bash scripts/pipeline-vcs.sh %s %s --body-file %s", c.verb, body, c.verb, c.args[0], body)
	}
	if err := checkCaps(c.verb, body, limit); err != nil {
		return err
	}
	if left := a.placeholders(body); len(left) > 0 {
		return fail(1, "pipeline-vcs: %s: body still contains unsubstituted template placeholder(s): %s -- nothing posted.\n"+
			"              Export each variable before rendering the template (see SKILL.md \"Stage comment convention\").",
			c.verb, strings.Join(left, " "))
	}
	return nil
}

// isBodyPath reports whether a positional body is one word that names a readable
// regular file: the path of the text was given in place of the text.
func (a *Adapter) isBodyPath(body string) bool {
	if body == "" || strings.ContainsAny(body, " \t\n\v\f\r\x00") {
		return false
	}
	path := a.resolve(body)
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

var (
	tokenRE = regexp.MustCompile(`\$(?:(\$)|\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)
	fenceRE = regexp.MustCompile("^[" + spaceClass + "]{0,3}(`{3,}|~{3,})")
	ticksRE = regexp.MustCompile("`+")
)

// templateNames are the variables of the comment templates Talos ships.
var templateNames = []string{"ATTENTION_REPORT", "BLOCKED_BY", "DETAILS", "HEADER", "PR", "SUMMARY", "VERDICT"}

// tokenNames calls add with every $NAME and ${NAME} in the text; $$ is an
// escaped dollar sign.
func tokenNames(text string, add func(string)) {
	for _, m := range tokenRE.FindAllStringSubmatch(text, -1) {
		if m[1] == "" {
			add(m[2] + m[3])
		}
	}
}

// placeholders returns, sorted, the template variables that a body still holds
// outside code. A closed fence and an inline code span are code; an unclosed
// fence exempts nothing.
func (a *Adapter) placeholders(body string) []string {
	known := map[string]bool{}
	for _, name := range templateNames {
		known[name] = true
	}
	a.projectTemplateNames(func(name string) { known[name] = true })

	var prose, held []string
	fence := ""
	for _, line := range splitLines(strings.ToValidUTF8(body, "\uFFFD")) {
		m := fenceRE.FindStringSubmatch(line)
		if fence == "" {
			if m != nil {
				fence, held = m[1], []string{line}
			} else {
				prose = append(prose, line)
			}
			continue
		}
		held = append(held, line)
		if m != nil && strings.HasPrefix(m[1], fence) {
			fence, held = "", nil
		}
	}
	prose = append(prose, held...)
	for i, line := range prose {
		prose[i] = stripCode(line)
	}
	var left []string
	tokenNames(strings.Join(prose, "\n"), func(name string) {
		if known[name] && !slices.Contains(left, name) {
			left = append(left, name)
		}
	})
	slices.Sort(left)
	return left
}

// projectTemplateNames adds the variables of the project's own templates.
func (a *Adapter) projectTemplateNames(add func(string)) {
	dir, _ := a.lookup(EnvTemplatesDir)
	if dir == "" {
		dir = defaultTemplates
	}
	dir = a.resolve(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // no templates of its own
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		st, err := os.Stat(path)
		if err == nil && !st.Mode().IsRegular() {
			a.notice("pipeline-vcs: placeholder guard: skipping unreadable template %s (not a regular file)", path)
			continue
		}
		var data []byte
		if err == nil {
			data, err = os.ReadFile(path)
		}
		if err != nil {
			a.notice("pipeline-vcs: placeholder guard: skipping unreadable template %s (%v)", path, cause(err))
			continue
		}
		if !utf8.Valid(data) {
			a.notice("pipeline-vcs: placeholder guard: skipping unreadable template %s (not valid UTF-8)", path)
			continue
		}
		tokenNames(string(data), add)
	}
}

// stripCode removes the inline code spans of a line. A run of k backticks opens
// a span that the next run of exactly k closes; an unmatched run is text. Each
// cursor only moves forward, so a line costs time linear in its length.
func stripCode(line string) string {
	runs := ticksRE.FindAllStringIndex(line, -1)
	byLen := map[int][]int{}
	for i, r := range runs {
		byLen[r[1]-r[0]] = append(byLen[r[1]-r[0]], i)
	}
	cursor := map[int]int{}
	var out strings.Builder
	pos := 0
	for i := 0; i < len(runs); {
		k := runs[i][1] - runs[i][0]
		same, n := byLen[k], cursor[k]
		for n < len(same) && same[n] <= i {
			n++
		}
		cursor[k] = n
		if n == len(same) {
			i++
			continue
		}
		out.WriteString(line[pos:runs[i][0]])
		pos, i = runs[same[n]][1], same[n]+1
	}
	out.WriteString(line[pos:])
	return out.String()
}
