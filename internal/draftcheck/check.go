// Package draftcheck reads whether a repository's GitHub workflows pair with
// draft pull requests, and proposes the smallest edit that would make them.
package draftcheck

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Status is ordered. The worst answer wins across workflows: an unrelated or
// unreadable one must not hide a draft skip that would leave QA waiting forever.
type Status int

const (
	None    Status = iota // no workflow runs on pull_request
	Unknown               // some workflow could not be judged
	OK
	NoSkip         // a workflow runs on every push to a draft
	NoReadyTrigger // drafts are skipped, but marking one ready starts no run
)

func (s Status) String() string {
	switch s {
	case None:
		return "none"
	case OK:
		return "ok"
	case NoSkip:
		return "no-skip"
	case NoReadyTrigger:
		return "no-ready-trigger"
	}
	return "unknown"
}

const (
	folder  = ".github/workflows"
	maxSize = 1 << 20
	draft   = "github.event.pull_request.draft"
)

// Check judges the workflows of the project at dir. It does not follow a
// symlink out of the project. With lineOnly, a condition that spans lines is
// Unknown, as it is for the script without a YAML parser.
func Check(dir string, lineOnly bool) Status {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Unknown
	}
	defer root.Close()
	for _, path := range []string{".github", folder} {
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return None
		}
		if err != nil || !info.IsDir() {
			return Unknown
		}
	}
	return scan(root, folder, lineOnly)
}

// CheckDir is Check for the workflow files directly in dir.
func CheckDir(dir string, lineOnly bool) Status {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return None
	}
	if err != nil {
		return Unknown
	}
	defer root.Close()
	return scan(root, ".", lineOnly)
}

func scan(root *os.Root, dir string, lineOnly bool) Status {
	f, err := root.Open(dir)
	if err != nil {
		return Unknown
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	result := None
	if err != nil {
		result = Unknown
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !workflowName(name) {
			continue
		}
		text, _, err := read(root, filepath.Join(dir, name))
		if err != nil {
			result = max(result, Unknown)
			continue
		}
		result = max(result, signals(text, lineOnly))
		if result == NoReadyTrigger {
			break
		}
	}
	return result
}

func workflowName(name string) bool {
	return strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")
}

// read returns a regular file of at most 1 MB, never through a symlink.
func read(root *os.Root, path string) (string, fs.FileInfo, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return "", nil, errors.New("cannot inspect " + path)
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return "", nil, errors.New(path + " is a symlink")
	case !info.Mode().IsRegular():
		return "", nil, errors.New(path + " is not a regular file")
	case info.Size() > maxSize:
		return "", nil, errors.New(path + " is over 1 MB")
	}
	unreadable := errors.New("cannot read " + path + " as UTF-8")
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, unreadable
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return "", nil, unreadable
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize || !utf8.Valid(data) {
		return "", nil, unreadable
	}
	return string(data), info, nil
}

var (
	prTrigger = regexp.MustCompile(`(^|[\s\[,{])['"]?pull_request['"]?($|[\s\],}:])`)
	readyType = regexp.MustCompile(`\bready_for_review\b`)
)

// signals reads the trigger, its types and the job conditions by indentation.
// It is not a YAML parser: what could hide a condition is Unknown, never OK.
// Track the mapping depth so neither a step's if: nor shell text is a job
// condition.
func signals(text string, lineOnly bool) Status {
	var events, trigger, otherEvent, ready, skip, uncertain, hidden bool
	var section string
	job, field, pr, types := -1, -1, -1, -1

	condition := -1 // the indent of an if: whose value may go on
	var value []string
	var block, long bool // a block scalar; a value past its first line
	finish := func() {
		if condition >= 0 {
			if lineOnly && long {
				uncertain = true
			}
			skip = skip || skipsDraft(strings.Join(value, " "))
		}
		condition, value, block, long = -1, nil, false, false
	}
	for raw := range strings.Lines(text) {
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		if condition >= 0 && indent > condition {
			if !block { // a comment sign is text inside a block scalar
				raw = uncomment(raw)
			}
			if line := strings.TrimSpace(raw); line != "" {
				value, long = append(value, line), true
			}
			continue
		}
		line := strings.TrimSpace(uncomment(raw))
		if line == "" {
			continue
		}
		finish()
		key, rest, _ := strings.Cut(line, ":")
		key, rest = strings.Trim(strings.TrimSpace(key), `"'`), strings.TrimSpace(rest)
		if indent == 0 && !strings.HasPrefix(line, "- ") {
			section = key
		}
		switch section {
		case "on", "true":
			events = events || indent > 0 || rest != ""
			if strings.Contains(line, "pull_request_target") || strings.Contains(line, "workflow_call") {
				otherEvent = true
			}
			if strings.HasPrefix(rest, "{") && !strings.HasSuffix(rest, "}") {
				return Unknown
			}
			item := strings.HasPrefix(line, "-")
			if pr >= 0 && indent <= pr {
				pr, types = -1, -1
			}
			if types >= 0 && indent <= types && !(item && indent == types) {
				types = -1
			}
			switch {
			case prTrigger.MatchString(line):
				trigger, pr = true, indent
				ready = ready || strings.Contains(rest, "types:") && readyType.MatchString(rest)
			case pr >= 0 && key == "types":
				types = indent
				ready = ready || readyType.MatchString(rest)
			case types >= 0:
				ready = ready || readyType.MatchString(line)
			}
			continue
		case "jobs":
			// A flow mapping or an alias is not read, so it may hold the skip.
			if indent == 0 || job < 0 || indent <= job {
				hidden = hidden || strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "*")
			}
			if indent == 0 {
				continue
			}
			if job < 0 || indent <= job {
				job, field = indent, -1
				continue
			}
			if field < 0 {
				field = indent
			}
			if indent != field {
				continue
			}
			if key == "uses" || key == "<<" {
				hidden = true
			}
		}
		if key == "if" && (indent == 0 || section == "jobs") {
			condition = indent
			switch {
			case rest == "":
				long = true
			case rest[0] == '>' || rest[0] == '|':
				block, long = true, true
			default:
				value = []string{rest}
				// An alias, an anchor or a tag, which GitHub reads differently.
				uncertain = uncertain || !lineOnly && strings.IndexByte("*&!", rest[0]) >= 0
			}
		}
	}
	finish()
	switch {
	case !trigger && (otherEvent || !events && !lineOnly):
		return Unknown
	case !trigger:
		return None
	case uncertain || !skip && hidden:
		return Unknown
	case !skip:
		return NoSkip
	case !ready:
		return NoReadyTrigger
	default:
		return OK
	}
}

// uncomment drops a trailing comment. A # starts one only after a blank, and
// not inside a scalar that opened with a quote.
func uncomment(line string) string {
	var quote byte
	token := true // at the start of a scalar
	flow := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		case token && (c == '"' || c == '\''):
			quote = c
		case token && (c == '[' || c == '{'):
			flow++
			continue
		case c == ' ' || c == '\t':
			continue // still between tokens
		}
		next := i+1 == len(line) || strings.IndexByte(" \t\r\n", line[i+1]) >= 0
		token = next && (c == ':' || c == '-' && token) || flow > 0 && c == ','
	}
	return line
}

func skipsDraft(value string) bool {
	if !strings.Contains(value, draft) {
		return false
	}
	expr := strings.Join(strings.Fields(strings.Trim(value, `"'`)), "")
	if strings.HasPrefix(expr, "${{") && strings.HasSuffix(expr, "}}") {
		expr = expr[3 : len(expr)-2]
	}
	return draftCondition(expr, 0)
}

// A skip must be a necessary condition: one conjunct suffices, but never
// accept a disjunction. Bound nesting on untrusted workflow text.
func draftCondition(expr string, level int) bool {
	if level > 64 {
		return false
	}
	depth, start := 0, 0
	found := false
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		case '|':
			if depth == 0 && strings.HasPrefix(expr[i:], "||") {
				return false
			}
		case '&':
			if depth == 0 && strings.HasPrefix(expr[i:], "&&") {
				found = found || draftCondition(expr[start:i], level+1)
				i++
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return false
	}
	if start != 0 {
		return found || draftCondition(expr[start:], level+1)
	}
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return draftCondition(expr[1:len(expr)-1], level+1)
	}
	return expr == draft+"!=true" || expr == draft+"==false" || expr == "!"+draft || expr == "!("+draft+")"
}
