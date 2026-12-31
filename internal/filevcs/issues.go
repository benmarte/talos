package filevcs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	lockWait    = 10 * time.Second
	lockPoll    = 50 * time.Millisecond
	editRetries = 5
)

var (
	// itemRE is one work item: `- [ ] Title <!-- id: N -->`, indented or not.
	itemRE = regexp.MustCompile(`^([` + spaceClass + `]*)- \[([ x])\] ([^<\n]+?)(?:[` + spaceClass + `]*<!-- id: (\p{Nd}+) -->)?[` + spaceClass + `]*$`)
	idRE   = regexp.MustCompile(`<!-- id: (\p{Nd}+) -->`)
	// boxRE is a body line that would read back as a work item.
	boxRE = regexp.MustCompile(`^([` + spaceClass + `]*[-*+][` + spaceClass + `]+)\[([ xX])\]`)
)

// item is one work item of a plan.
type item struct {
	id      string // "" until one is assigned
	title   string
	checked bool
	indent  string
	line    int // index of its own line
	last    int // index of the last line of its detail block, or line
}

// planText is a plan file as lines and the line ends between them, so that a
// change to one line leaves every other byte of the file as it was.
type planText struct {
	lines []string
	ends  []string // ends[i] follows lines[i]; one shorter than lines
}

// parsePlan splits at \n, \r\n and a lone \r, which all read as a line end.
func parsePlan(text string) *planText {
	p := &planText{}
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '\n' && text[i] != '\r' {
			continue
		}
		end := i + 1
		if text[i] == '\r' && end < len(text) && text[end] == '\n' {
			end++
		}
		p.lines = append(p.lines, text[start:i])
		p.ends = append(p.ends, text[i:end])
		start, i = end, end-1
	}
	p.lines = append(p.lines, text[start:])
	return p
}

func (p *planText) String() string {
	var b strings.Builder
	for i, line := range p.lines {
		b.WriteString(line)
		if i < len(p.ends) {
			b.WriteString(p.ends[i])
		}
	}
	return b.String()
}

// newline is the line end to use for a line added beside line i.
func (p *planText) newline(i int) string {
	if i >= len(p.ends) {
		i = 0
	}
	if i < len(p.ends) && p.ends[i] == "\r\n" {
		return "\r\n"
	}
	return "\n"
}

// insertAfter puts lines behind line i.
func (p *planText) insertAfter(i int, add []string, end string) {
	lines := append([]string{}, p.lines[:i+1]...)
	lines = append(lines, add...)
	ends := append([]string{}, p.ends[:i]...)
	for range add {
		ends = append(ends, end)
	}
	p.lines, p.ends = append(lines, p.lines[i+1:]...), append(ends, p.ends[i:]...)
}

// items returns the work items in file order. The detail block of an item is
// the blank lines and the lines indented by two more columns that follow it, up
// to the next item.
func (p *planText) items() []item {
	var items []item
	for i := 0; i < len(p.lines); {
		m := itemRE.FindStringSubmatch(p.lines[i])
		if m == nil {
			i++
			continue
		}
		it := item{id: m[4], title: trimSpace(m[3]), checked: m[2] == "x", indent: m[1], line: i, last: i}
		for i++; i < len(p.lines); i++ {
			line := p.lines[i]
			if line != "" && (!strings.HasPrefix(line, it.indent+"  ") || itemRE.MatchString(line)) {
				break
			}
			it.last = i
		}
		items = append(items, it)
	}
	return items
}

// assignIDs gives every item without an id the next free one.
func (p *planText) assignIDs() {
	next := new(big.Int)
	items := p.items()
	for _, it := range items {
		if n := decimal(it.id); n.Cmp(next) > 0 {
			next = n
		}
	}
	for _, it := range items {
		if it.id == "" {
			next = new(big.Int).Add(next, big.NewInt(1))
			p.lines[it.line] = trimRightSpace(p.lines[it.line]) + " <!-- id: " + next.String() + " -->"
		}
	}
}

func (p *planText) find(id string) (item, bool) {
	for _, it := range p.items() {
		if it.id == id {
			return it, true
		}
	}
	return item{}, false
}

// decimal is the value of a run of decimal digits of any script; "" is 0.
func decimal(s string) *big.Int {
	digits := strings.Map(func(r rune) rune {
		if r <= '9' {
			return r
		}
		// The digits of a script are ten code points in a row, 0 first.
		for _, t := range unicode.Nd.R16 {
			if r >= rune(t.Lo) && r <= rune(t.Hi) {
				return '0' + (r-rune(t.Lo))%10
			}
		}
		for _, t := range unicode.Nd.R32 {
			if r >= rune(t.Lo) && r <= rune(t.Hi) {
				return '0' + (r-rune(t.Lo))%10
			}
		}
		return -1
	}, s)
	n, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return new(big.Int)
	}
	return n
}

// detailLines indents a free text into an item's detail block. A line shaped
// like a checklist item gets its bracket escaped, so that a comment can never
// add, tick or untick a work item.
func detailLines(it item, text string) []string {
	indent := strings.Repeat(" ", utf8.RuneCountInString(it.indent)+2)
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = indent + boxRE.ReplaceAllString(line, `${1}\[${2}]`)
	}
	return lines
}

// change is what a verb makes of the plan it was shown.
type change struct {
	next string // the new content; the old one when nothing changes
	out  string // stdout
	err  error  // returned after next is written
}

func (a *Adapter) issues(ctx context.Context, c *call) ([]byte, error) {
	switch c.verb {
	case "list-issues":
		for _, v := range c.args {
			if v == "--issue" {
				return nil, fail(2, "pipeline-vcs: list-issues: --issue is not implemented for provider file")
			}
		}
		return a.edit(ctx, c, func(text string) change {
			p := parsePlan(text)
			p.assignIDs()
			return change{next: p.String(), out: listJSON(p.items())}
		})

	case "view-issue":
		return a.viewIssue(ctx, c)

	case "comment-issue":
		if err := a.commentBody(c); err != nil {
			return nil, err
		}
		return a.commentIssue(ctx, c)

	case "close-issue":
		return a.closeIssue(ctx, c)

	case "create-issue":
		return a.createIssue(ctx, c)
	}

	// batch-members: an item has neither labels nor a body field here, so no
	// item can be a member. The list is still read, and must be readable.
	if !allDigits(c.arg(0)) {
		return nil, fail(2, "pipeline-vcs: batch-members: usage: batch-members <lead>")
	}
	if c.dry {
		return fmt.Appendf(nil, "[dry-run] list-issues, then the open issues with a line 'Batched into: #%s'\n", c.arg(0)), nil
	}
	if _, err := a.issues(ctx, &call{verb: "list-issues"}); err != nil {
		return nil, fail(3, "%s\npipeline-vcs: batch-members: could not read the issue list", err.Error())
	}
	return nil, nil
}

func (a *Adapter) noItem(id string) error {
	return fail(1, "pipeline-vcs: no item with id %s in %s", id, a.plan)
}

func missingID(verb string) error {
	return fail(1, "pipeline-vcs: %s: missing issue number", verb)
}

func (a *Adapter) notUTF8(verb string) error {
	return fail(1, "pipeline-vcs: %s: the text is not valid UTF-8; %s left unchanged", verb, a.plan)
}

func (a *Adapter) viewIssue(ctx context.Context, c *call) ([]byte, error) {
	if len(c.args) == 0 {
		return nil, missingID(c.verb)
	}
	for _, flag := range []string{"--spec", "--since-stage"} {
		for _, v := range c.args {
			if v == flag {
				a.notice("pipeline-vcs: view-issue %s: not implemented for provider 'file' -- falling back to full view-issue", flag)
				break
			}
		}
	}
	id := c.args[0]
	return a.edit(ctx, c, func(text string) change {
		p := parsePlan(text)
		p.assignIDs()
		ch := change{next: p.String()}
		it, ok := p.find(id)
		if !ok {
			ch.err = a.noItem(id)
			return ch
		}
		status := "open"
		if it.checked {
			status = "closed"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "id: %s\ntitle: %s\nstatus: %s\n", it.id, it.title, status)
		if it.last > it.line {
			b.WriteString("detail:\n")
			for _, line := range p.lines[it.line+1 : it.last+1] {
				b.WriteString("  " + line + "\n")
			}
		}
		ch.out = b.String()
		return ch
	})
}

func (a *Adapter) commentIssue(ctx context.Context, c *call) ([]byte, error) {
	if len(c.args) == 0 {
		return nil, missingID(c.verb)
	}
	id, body := c.args[0], c.arg(1)
	return a.edit(ctx, c, func(text string) change {
		p := parsePlan(text)
		p.assignIDs()
		it, ok := p.find(id)
		if !ok {
			return change{next: text, err: a.noItem(id)}
		}
		if !utf8.ValidString(body) {
			return change{next: text, err: a.notUTF8(c.verb)}
		}
		add := detailLines(it, body)
		if c.dry {
			out := fmt.Sprintf("[dry-run] would append to item #%s in %s:\n", id, a.plan)
			for _, line := range add[:min(5, len(add))] {
				out += "  " + line + "\n"
			}
			return change{next: text, out: out}
		}
		p.insertAfter(it.last, add, p.newline(it.line))
		return change{next: p.String(), out: "Commented on item #" + id + "\n"}
	})
}

func (a *Adapter) closeIssue(ctx context.Context, c *call) ([]byte, error) {
	noComment := len(c.args) == 2 && c.args[1] == "--no-comment"
	if noComment {
		c.args = c.args[:1]
	}
	if err := a.bodyFlag(c); err != nil {
		return nil, err
	}
	if len(c.args) == 0 {
		return nil, missingID(c.verb)
	}
	id, body := c.args[0], "resolved"
	if len(c.args) >= 2 {
		body = c.args[1]
	}
	return a.edit(ctx, c, func(text string) change {
		p := parsePlan(text)
		p.assignIDs()
		it, ok := p.find(id)
		if !ok {
			return change{next: text, err: a.noItem(id)}
		}
		if !utf8.ValidString(body) {
			return change{next: text, err: a.notUTF8(c.verb)}
		}
		var add []string
		if !noComment {
			add = detailLines(it, "resolved: "+body)
		}
		if c.dry {
			note := " (--no-comment)"
			if len(add) > 0 {
				note = " and append: " + add[0]
			}
			return change{next: text, out: fmt.Sprintf("[dry-run] would close item #%s in %s%s\n", id, a.plan, note)}
		}
		p.lines[it.line] = strings.Replace(p.lines[it.line], "- [ ]", "- [x]", 1)
		p.insertAfter(it.last, add, p.newline(it.line))
		return change{next: p.String(), out: "Closed item #" + id + "\n"}
	})
}

// createIssue appends one open item and prints its id. The body file and the
// labels are accepted and ignored: an item is its title and its checkbox.
func (a *Adapter) createIssue(ctx context.Context, c *call) ([]byte, error) {
	if len(c.args) == 0 {
		return nil, fail(1, "pipeline-vcs: create-issue: missing title")
	}
	title := c.args[0]
	if strings.ContainsAny(title, "\r\n") {
		// A second line would be a plan line of its own, or a work item.
		return nil, fail(1, "pipeline-vcs: create-issue: the title must be one line; nothing created")
	}
	if !utf8.ValidString(title) {
		return nil, a.notUTF8(c.verb)
	}
	if c.dry {
		return fmt.Appendf(nil, "[dry-run] file: would append '- [ ] %s' to %s\n", title, a.plan), nil
	}
	out, err := a.edit(ctx, c, func(text string) change {
		id := new(big.Int)
		for _, m := range idRE.FindAllStringSubmatch(text, -1) {
			if n := decimal(m[1]); n.Cmp(id) > 0 {
				id = n
			}
		}
		id = new(big.Int).Add(id, big.NewInt(1))
		end := parsePlan(text).newline(0)
		line := end + "- [ ] " + title + " <!-- id: " + id.String() + " -->" + end
		return change{next: text + line, out: id.String() + "\n"}
	})
	if err == nil && strings.Contains(title, "<") {
		a.notice("pipeline-vcs: create-issue: the title holds a '<', so list-issues does not read the line as a work item")
	}
	return out, err
}

// listJSON prints the open items as `json.dumps(..., indent=2)` does.
func listJSON(items []item) string {
	var b strings.Builder
	b.WriteString("[")
	sep := "\n"
	for _, it := range items {
		if it.checked {
			continue
		}
		b.WriteString(sep + "  {\n    \"id\": " + quoteJSON(it.id) + ",\n    \"title\": " + quoteJSON(it.title) + "\n  }")
		sep = ",\n"
	}
	if sep != "\n" {
		b.WriteString("\n")
	}
	b.WriteString("]\n")
	return b.String()
}

// quoteJSON is a JSON string in ASCII only.
func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			b.WriteRune(r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var (
	errPlanChanged = errors.New("changed by another writer")
	errNotRegular  = errors.New("not a regular file")
	errLockTimeout = errors.New("locked by another process")
)

// edit shows the plan to fn and writes what fn makes of it, under an exclusive
// lock from the read to the replace. A writer that takes no lock (an editor) is
// noticed before the replace, and fn is then asked again with the new text.
func (a *Adapter) edit(ctx context.Context, c *call, fn func(string) change) ([]byte, error) {
	for range editRetries {
		out, err := a.editOnce(ctx, c, fn)
		if !errors.Is(err, errPlanChanged) {
			return out, err
		}
	}
	return nil, fail(1, "pipeline-vcs: %s: %s keeps changing under another writer; nothing written", c.verb, a.plan)
}

func (a *Adapter) editOnce(ctx context.Context, c *call, fn func(string) change) ([]byte, error) {
	f, err := openLocked(ctx, a.plan, c.verb == "create-issue")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fail(1, "pipeline-vcs: file not found: %s", a.plan)
	case err != nil:
		return nil, fail(1, "pipeline-vcs: %s: could not open %s: %v; nothing written", c.verb, a.plan, cause(err))
	}
	defer f.Close() // also gives the lock back
	before, err := f.Stat()
	if err != nil {
		return nil, fail(1, "pipeline-vcs: %s: could not read %s: %v", c.verb, a.plan, cause(err))
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fail(1, "pipeline-vcs: %s: could not read %s: %v", c.verb, a.plan, cause(err))
	}
	if !utf8.Valid(data) {
		return nil, fail(1, "pipeline-vcs: %s: %s is not valid UTF-8; left unchanged", c.verb, a.plan)
	}
	text := string(data)
	ch := fn(text)
	if ch.next == text {
		return []byte(ch.out), ch.err
	}
	if c.dry {
		return []byte(a.preview(ch.next) + ch.out), ch.err
	}
	if err := a.replacePlan(ctx, before, ch.next); err != nil {
		if errors.Is(err, errPlanChanged) {
			return nil, err
		}
		return nil, fail(1, "pipeline-vcs: %s: could not write %s: %v", c.verb, a.plan, cause(err))
	}
	return []byte(ch.out), ch.err
}

// preview is what a dry run prints in place of a write.
func (a *Adapter) preview(next string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[dry-run] would write %s:\n", a.plan)
	lines := splitLines(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(next))
	for i, line := range lines[:min(10, len(lines))] {
		fmt.Fprintf(&b, "  %d: %s\n", i+1, line)
	}
	return b.String()
}

// openLocked opens the plan and takes the exclusive advisory lock of the file
// itself, so nothing is left beside it. A replace gives the path another file:
// the lock counts only while the path still names the file that is locked.
func openLocked(ctx context.Context, path string, create bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, flags, 0o666)
		if err != nil {
			return nil, err
		}
		ok, err := lockCurrent(f, path)
		if ok {
			return f, nil
		}
		f.Close()
		if err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errLockTimeout
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// lockCurrent tries once. It is false without an error when another process has
// the lock or has just replaced the file.
func lockCurrent(f *os.File, path string) (bool, error) {
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, errNotRegular
	}
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err {
	case nil:
	case syscall.EWOULDBLOCK, syscall.EINTR:
		return false, nil
	default:
		return false, os.NewSyscallError("flock", err)
	}
	now, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(st, now), nil
}

// replacePlan writes the new text to a temporary file beside the plan and
// renames it over the plan, with the plan's mode. A plan that is a symbolic
// link keeps being one: its target is replaced. On any error the plan is as it
// was.
func (a *Adapter) replacePlan(ctx context.Context, before os.FileInfo, next string) error {
	target, err := filepath.EvalSymlinks(a.plan)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".plan-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing to remove after the rename
	_, err = tmp.WriteString(next)
	if err == nil {
		err = tmp.Chmod(before.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !os.SameFile(before, now) || now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return errPlanChanged
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return err
	}
	// The change is in place; whether the directory entry is on disk yet can no
	// longer turn it into a failure.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
