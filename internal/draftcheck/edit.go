package draftcheck

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	skipLine  = "if: " + draft + " != true"
	typesLine = "types: [opened, synchronize, reopened, ready_for_review]"
	readyItem = "- ready_for_review"
)

// Edit proposes the smallest change to one workflow that pairs it with draft
// pull requests: ready_for_review among the trigger's types, and a skip on each
// job with no condition. An existing condition is only reported, because
// rewriting one by lines is where a guard gets lost. The diff goes to out;
// write applies exactly that diff.
func Edit(dir, file string, write bool, out io.Writer) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	rel, err := filepath.Rel(dir, file)
	if err != nil || filepath.Dir(rel) != folder || !workflowName(rel) {
		return errors.New("not a workflow file directly under " + folder)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("cannot open the project directory")
	}
	defer root.Close()
	text, err := readWorkflow(root, rel)
	if err != nil {
		return err
	}
	p, err := propose(text)
	if err != nil {
		return err
	}
	if len(p.changes) == 0 {
		fmt.Fprintln(out, "no change needed")
	} else {
		lines := p.apply()
		if err := verify(p.lines, lines); err != nil {
			return fmt.Errorf("internal check: %w; nothing written", err)
		}
		if _, err := io.WriteString(out, p.diff(rel)); err != nil {
			return err // nobody saw the change
		}
		if write {
			if err := replace(root, dir, rel, text, strings.Join(lines, "")); err != nil {
				return err
			}
			fmt.Fprintln(out, "written: "+rel)
		}
	}
	for _, note := range p.manual {
		fmt.Fprintln(out, note)
	}
	return nil
}

func readWorkflow(root *os.Root, rel string) (string, error) {
	for _, path := range []string{filepath.Dir(folder), folder} {
		info, err := root.Lstat(path)
		if err != nil {
			return "", errors.New("cannot inspect " + path)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New(path + " is a symlink")
		}
		if !info.IsDir() {
			return "", errors.New(path + " is not a directory")
		}
	}
	text, _, err := read(root, rel)
	return text, err
}

// replace swaps the file in one step, and only if it still holds the text the
// change was made from.
func replace(root *os.Root, dir, rel, before, after string) (err error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return errors.New("cannot inspect " + rel)
	}
	f, err := os.CreateTemp(filepath.Join(dir, folder), ".talos-edit-")
	if err != nil {
		return errors.New("cannot write in " + folder)
	}
	defer func() {
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	_, err = f.WriteString(after)
	if err = errors.Join(err, f.Chmod(info.Mode().Perm()), f.Sync(), f.Close()); err != nil {
		return errors.New("cannot write in " + folder)
	}
	if current, err := readWorkflow(root, rel); err != nil {
		return err
	} else if current != before {
		return errors.New(rel + " changed during the edit; nothing written")
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, rel)); err != nil {
		return errors.New("cannot replace " + rel)
	}
	return nil
}

// change replaces line at, or inserts after it.
type change struct {
	at     int
	insert bool
	text   string
}

type proposal struct {
	lines   []string
	changes []change
	manual  []string
}

var (
	onKey       = regexp.MustCompile(`^(on|"on"|'on'):\s*(#.*)?$`)
	pullKey     = regexp.MustCompile(`^\s*pull_request:\s*(#.*)?$`)
	typesKey    = regexp.MustCompile(`^\s*types:`)
	typesBlock  = regexp.MustCompile(`^\s*types:\s*(#.*)?$`)
	typesFlow   = regexp.MustCompile(`^(\s*types:\s*\[)([^\]]*?)(\s*\]\s*(#.*)?)$`)
	listItem    = regexp.MustCompile(`^\s*-\s*(.+?)\s*(#.*)?$`)
	jobsKey     = regexp.MustCompile(`^jobs:\s*(#.*)?$`)
	jobKey      = regexp.MustCompile(`^\s*("[A-Za-z0-9_.-]+"|'[A-Za-z0-9_.-]+'|[A-Za-z0-9_.-]+):\s*(#.*)?$`)
	ifKey       = regexp.MustCompile(`^\s*if:\s*(.*?)\s*$`)
	plainKey    = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_-]*:(\s|$)`)
	wrappedCond = regexp.MustCompile(`^\$\{\{\s*(.*?)\s*\}\}$`)
)

func depth(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

func content(line string) bool {
	line = strings.TrimSpace(line)
	return line != "" && line[0] != '#'
}

// oddKey is any spelling but a plain key at this level: quoted, tagged,
// anchored, explicit or merged. It could already say if or types, and a second
// one would make the file invalid.
func oddKey(line string, level int) bool {
	s := strings.TrimSpace(line)
	return content(line) && depth(line) == level && s != "-" && !strings.HasPrefix(s, "- ") && !plainKey.MatchString(line)
}

// end is the first line after start that leaves its block.
func end(lines []string, start, level int) int {
	for i := start + 1; i < len(lines); i++ {
		if content(lines[i]) && depth(lines[i]) <= level {
			return i
		}
	}
	return len(lines)
}

func first(lines []string, from, to int) int {
	for i := from; i < to; i++ {
		if content(lines[i]) {
			return i
		}
	}
	return -1
}

func propose(text string) (*proposal, error) {
	// YAML also breaks lines at these, but the edit and its diff do not.
	if strings.ContainsAny(strings.ReplaceAll(text, "\r\n", "\n"), "\r\v\f\u0085\u2028\u2029") {
		return nil, errors.New("unsupported line endings")
	}
	p := &proposal{lines: slices.Collect(strings.Lines(text))}
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	if n := len(p.lines); n > 0 && !strings.HasSuffix(p.lines[n-1], "\n") {
		p.lines[n-1] += eol
	}
	lines := make([]string, len(p.lines))
	for i, line := range p.lines {
		lines[i] = strings.TrimRight(line, "\r\n")
		if blank := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]; strings.Contains(blank, "\t") {
			return nil, errors.New("tab indentation")
		}
	}
	if err := p.trigger(lines); err != nil {
		return nil, err
	}
	if err := p.jobs(lines); err != nil {
		return nil, err
	}
	for i := range p.changes {
		p.changes[i].text += eol
	}
	slices.SortFunc(p.changes, func(a, b change) int { return a.at - b.at })
	return p, nil
}

func (p *proposal) trigger(lines []string) error {
	on := slices.IndexFunc(lines, onKey.MatchString)
	if on < 0 {
		return errors.New("`on:` is not a block mapping (a list or scalar `on:` needs a hand edit)")
	}
	stop := end(lines, on, 0)
	event := first(lines, on+1, stop)
	if event < 0 {
		return errors.New("empty `on:`")
	}
	level, pull := depth(lines[event]), -1
	for i := event; i < stop && pull < 0; i++ {
		if depth(lines[i]) == level && pullKey.MatchString(lines[i]) {
			pull = i
		}
	}
	if pull < 0 {
		return errors.New("no block-style `pull_request:` trigger")
	}
	stop = end(lines, pull, level)
	kid := first(lines, pull+1, stop)
	if kid < 0 {
		p.insert(pull, level+2, typesLine)
		return nil
	}
	level = depth(lines[kid])
	types := -1
	const manual = "manual: trigger pull_request: existing types left unchanged; add ready_for_review manually: " + typesLine
	for i := kid; i < stop; i++ {
		if oddKey(lines[i], level) {
			p.manual = append(p.manual, manual)
			return nil
		}
		if types < 0 && depth(lines[i]) == level && typesKey.MatchString(lines[i]) {
			types = i
		}
	}
	if types < 0 {
		p.insert(pull, level, typesLine)
		return nil
	}
	if m := typesFlow.FindStringSubmatch(lines[types]); m != nil {
		if strings.TrimSpace(m[2]) == "" {
			p.manual = append(p.manual, manual)
			return nil
		}
		for item := range strings.SplitSeq(m[2], ",") {
			if strings.Trim(strings.TrimSpace(item), `"'`) == "ready_for_review" {
				return nil
			}
		}
		p.changes = append(p.changes, change{at: types, text: m[1] + m[2] + separator(m[2]) + "ready_for_review" + m[3]})
		return nil
	}
	shape := errors.New("`types:` has an unsupported shape")
	if !typesBlock.MatchString(lines[types]) {
		return shape
	}
	last := -1
	for i := types + 1; i < stop; i++ {
		if !content(lines[i]) {
			continue
		}
		if depth(lines[i]) <= level {
			break
		}
		m := listItem.FindStringSubmatch(lines[i])
		if m == nil {
			return shape
		}
		if strings.Trim(m[1], `"'`) == "ready_for_review" {
			return nil
		}
		last = i
	}
	if last < 0 {
		return shape
	}
	p.insert(last, depth(lines[last]), readyItem)
	return nil
}

func separator(items string) string {
	if strings.HasSuffix(items, ",") {
		return " "
	}
	return ", "
}

func (p *proposal) insert(after, level int, text string) {
	p.changes = append(p.changes, change{at: after, insert: true, text: strings.Repeat(" ", level) + text})
}

func (p *proposal) jobs(lines []string) error {
	jobs := slices.IndexFunc(lines, jobsKey.MatchString)
	if jobs < 0 {
		return errors.New("no block-style `jobs:`")
	}
	stop := end(lines, jobs, 0)
	i := first(lines, jobs+1, stop)
	if i < 0 {
		return errors.New("empty `jobs:`")
	}
	level := depth(lines[i])
	for ; i < stop; i++ {
		if !content(lines[i]) || depth(lines[i]) != level {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSpace(lines[i]), ":")
		name = strings.Trim(name, `"'`)
		suggestion := "(<your existing condition>) && " + draft + " != true"
		if jobKey.MatchString(lines[i]) {
			next := end(lines, i, level)
			field := first(lines, i+1, next)
			if field < 0 {
				continue
			}
			var done bool
			if done, suggestion = p.job(lines[:next], i, field, suggestion); done {
				continue
			}
		}
		p.manual = append(p.manual, fmt.Sprintf("manual: job %s: existing condition left unchanged; combine manually: if: %s", name, suggestion))
	}
	return nil
}

// job adds the skip to a job with no condition. Otherwise it returns what to
// suggest, unless the condition already holds drafts back.
func (p *proposal) job(lines []string, start, field int, generic string) (done bool, suggestion string) {
	level, at := depth(lines[field]), -1
	for i := field; i < len(lines); i++ {
		if oddKey(lines[i], level) {
			return false, generic
		}
		if at < 0 && depth(lines[i]) == level && ifKey.MatchString(lines[i]) {
			at = i
		}
	}
	if at < 0 {
		p.insert(start, level, skipLine)
		return true, ""
	}
	value := ifKey.FindStringSubmatch(lines[at])[1]
	next := first(lines, at+1, len(lines))
	if value == "" || value[0] == '>' || value[0] == '|' || next >= 0 && depth(lines[next]) > level {
		// Read it as the check does: a workflow with this one job skips drafts
		// when all it lacks is the trigger type.
		return signals("on: pull_request\njobs:\n  job:\n"+reindent(lines[at:end(lines, at, level)], level), false) == NoReadyTrigger, generic
	}
	plain := strings.TrimSpace(uncomment(value))
	if skipsDraft(plain) {
		return true, ""
	}
	// Suggest exact words only for a simple condition.
	if plain == "" || plain[0] == '\'' || plain[0] == '"' {
		return false, generic
	}
	if m := wrappedCond.FindStringSubmatch(plain); m != nil && !strings.Contains(m[1], "${{") && !strings.Contains(m[1], "}}") {
		return false, "${{ (" + m[1] + ") && " + draft + " != true }}"
	}
	if strings.Contains(plain, "${{") {
		return false, generic
	}
	return false, "(" + plain + ") && " + draft + " != true"
}

// reindent moves the lines of a field to the indent of a job's field.
func reindent(lines []string, level int) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString("    " + strings.TrimPrefix(line, strings.Repeat(" ", level)) + "\n")
	}
	return b.String()
}

func (p *proposal) apply() []string {
	lines := slices.Clone(p.lines)
	for _, c := range slices.Backward(p.changes) {
		if c.insert {
			lines = slices.Insert(lines, c.at+1, c.text)
		} else {
			lines[c.at] = c.text
		}
	}
	return lines
}

// verify proves the edit from the two texts alone: every old line is still
// there, in order, but for one flow list of types that gained its item, and
// nothing else is new.
func verify(before, after []string) error {
	added := func(line string) bool {
		line = strings.TrimSpace(line)
		return line == skipLine || line == typesLine || line == readyItem
	}
	j, replaced := 0, false
	for i, old := range before {
		for j < len(after) && after[j] != old && added(after[j]) {
			j++
		}
		if j == len(after) || after[j] != old && (replaced || !gainedItem(old, after[j])) {
			return fmt.Errorf("the edit would change a pre-existing line (line %d)", i+1)
		}
		replaced = replaced || after[j] != old
		j++
	}
	for ; j < len(after); j++ {
		if !added(after[j]) {
			return fmt.Errorf("the edit would add another line (line %d)", j+1)
		}
	}
	return nil
}

func gainedItem(before, after string) bool {
	m := typesFlow.FindStringSubmatch(strings.TrimRight(before, "\r\n"))
	eol := before[len(strings.TrimRight(before, "\r\n")):]
	return m != nil && after == m[1]+m[2]+separator(m[2])+"ready_for_review"+m[3]+eol
}

// diff prints the changes with two lines of context.
func (p *proposal) diff(name string) string {
	const context = 2
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s (proposed)\n", name, name)
	inserted := 0
	for i := 0; i < len(p.changes); {
		// from and to bound a hunk in the old file.
		edge := func(c change) (from, to int) {
			if c.insert {
				return c.at + 1, c.at + 1
			}
			return c.at, c.at + 1
		}
		from, to := edge(p.changes[i])
		n := i + 1
		for ; n < len(p.changes); n++ {
			start, stop := edge(p.changes[n])
			if start-to > 2*context {
				break
			}
			to = stop
		}
		from, to = max(0, from-context), min(len(p.lines), to+context)
		added := 0
		for _, c := range p.changes[i:n] {
			if c.insert {
				added++
			}
		}
		fmt.Fprintf(&b, "@@ -%s +%s @@\n", span(from, to-from), span(from+inserted, to-from+added))
		inserted += added
		for at := from; at < to; at++ {
			mark := " "
			if i < n && p.changes[i].at == at && !p.changes[i].insert {
				mark = "-"
			}
			b.WriteString(mark + p.lines[at])
			for i < n && p.changes[i].at == at {
				b.WriteString("+" + p.changes[i].text)
				i++
			}
		}
	}
	return b.String()
}

func span(start, length int) string {
	if length == 1 {
		return fmt.Sprint(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, length)
}
