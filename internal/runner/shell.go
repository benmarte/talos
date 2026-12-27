package runner

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// v0.29.0 runs every agents.runner_cmd with sh -c. This package runs one as an
// argument vector, and a shell only for a command that needs it and that is the
// operator's: the user-level file, which no one else can write, holds the same
// text. A repository's file can name a program but never a shell script, since
// whoever can change that file could otherwise run one on this machine.
//
// The shell gets the text as the operator wrote it. The prompt arrives on stdin
// and every other value in the environment. Neither is ever put into the text,
// and a text that would do that itself is refused.

const operatorShell = "/bin/sh"

// errNotOperator tells how to approve a command, and holds none of its text.
var errNotOperator = errors.New("a command that uses the shell runs only when your own user-level talos.pipeline.json holds it too: " +
	"put it there as agents.runner_cmd, or under projects.<owner/repo> for this repository alone, or name a script instead")

// CheckCommand says why a custom connection's command cannot run, or nil. The
// text of the error names the syntax and no part of the command's own words.
func (c Connection) CheckCommand() error {
	if c.Runner != Custom {
		return nil
	}
	_, err := c.template()
	return err
}

// template is the parsed command, or nil for one that the operator's shell runs.
func (c Connection) template() (*Template, error) {
	template, err := ParseTemplate(c.Command)
	switch {
	case !errors.Is(err, ErrShellSyntax):
		return template, err
	case !c.Operator:
		return nil, fmt.Errorf("%w; %w", err, errNotOperator)
	}
	if err := checkArgument(c.Command); err != nil {
		return nil, err
	}
	return nil, checkScript(c.Command)
}

func (c Connection) custom(env []string, prompt string) (invocation, error) {
	template, err := c.template()
	if err != nil {
		return invocation{}, err
	}
	if template == nil {
		return invocation{argv: []string{operatorShell, "-c", c.Command}}, nil
	}
	argv, settings, err := template.Expand(env, prompt)
	return invocation{argv: argv, env: settings, noStdin: template.UsesPrompt()}, err
}

// operator marks the connections whose command the user-level file holds.
func (c Config) operator(conn Connection) Connection {
	conn.Operator = conn.Command != "" && slices.Contains(c.Operator, conn.Command)
	return conn
}

// checkScript refuses what Expand refuses in a plain command: a value that
// becomes part of a script, where a shell would read the prompt's words as
// commands. It reads the text only as far as that needs and runs nothing.
func checkScript(text string) error {
	s := scriptReader{text: text}
	s.read("")
	return s.err
}

type scriptWord struct {
	text           string
	dynamic, plain bool // holds a substitution; holds no quote
}

type scriptReader struct {
	text string
	at   int
	err  error
}

// read takes commands until one of the bytes in end, which it leaves behind.
func (s *scriptReader) read(end string) {
	var words []scriptWord
	var word scriptWord
	started, target := false, false
	stop := func() {
		if started && !target {
			words = append(words, word)
			s.check(words)
		}
		if started {
			target = false // the name after < or > is no argument
		}
		word, started = scriptWord{plain: true}, false
	}
	stop()
	for s.at < len(s.text) {
		c := s.text[s.at]
		if strings.IndexByte(end, c) >= 0 {
			break
		}
		s.at++
		switch {
		case c == ' ' || c == '\t':
			stop()
			continue
		case strings.IndexByte("|&;()\n", c) >= 0:
			if c == '&' && target {
				continue // 2>&1
			}
			stop()
			words, target = nil, false
			if c == '(' {
				s.read(")")
				s.at++
			}
			continue
		case c == '<' || c == '>':
			stop()
			target = true
			continue
		case c == '#' && !started:
			if n := strings.IndexByte(s.text[s.at:], '\n'); n >= 0 {
				s.at += n
			} else {
				s.at = len(s.text)
			}
			continue
		case c == '\'':
			word.plain = false
			n := strings.IndexByte(s.text[s.at:], '\'')
			if n < 0 {
				n = len(s.text) - s.at
			}
			word.text += s.text[s.at : s.at+n]
			s.at += n + 1
		case c == '"':
			word.plain = false
			s.quoted(&word)
		case c == '\\':
			if s.at < len(s.text) {
				if s.text[s.at] != '\n' {
					word.text += s.text[s.at : s.at+1]
				}
				s.at++
			}
		case c == '$' || c == '`':
			s.value(&word, c)
		default:
			word.text += string(c)
		}
		started = true
	}
	stop()
}

func (s *scriptReader) quoted(word *scriptWord) {
	for s.at < len(s.text) {
		c := s.text[s.at]
		s.at++
		switch c {
		case '"':
			return
		case '\\':
			if s.at < len(s.text) {
				word.text += s.text[s.at : s.at+1]
				s.at++
			}
		case '$', '`':
			s.value(word, c)
		default:
			word.text += string(c)
		}
	}
}

// value takes what follows a $ or a backquote. The commands inside a command
// substitution are read like any others.
func (s *scriptReader) value(word *scriptWord, c byte) {
	rest := s.text[min(s.at, len(s.text)):]
	switch {
	case c == '`':
		s.read("`")
		s.at++
	case strings.HasPrefix(rest, "("):
		s.at++
		s.read(")")
		s.at++
	case strings.HasPrefix(rest, "{"):
		name := variable.FindString(rest[1:])
		s.at++
		s.braces()
		word.text += knownShell(name)
	default:
		name := variable.FindString(rest)
		if name == "" && (rest == "" || strings.IndexByte("@*#?$!-0123456789", rest[0]) < 0) {
			word.text += "$"
			return
		}
		s.at += max(1, len(name))
		word.text += knownShell(name)
	}
	word.dynamic = true
}

// braces goes to the end of a ${...}, whose word may hold more values.
func (s *scriptReader) braces() {
	for s.at < len(s.text) {
		c := s.text[s.at]
		s.at++
		switch c {
		case '}':
			return
		case '\\':
			s.at++
		case '$', '`':
			s.value(&scriptWord{}, c)
		}
	}
}

// knownShell stands for the value of a variable that names a shell.
func knownShell(name string) string {
	if name == "SHELL" || name == "BASH" {
		return "sh"
	}
	return ""
}

// check judges the last of the words of one command.
func (s *scriptReader) check(words []scriptWord) {
	last := words[len(words)-1]
	if s.err != nil || !last.dynamic {
		return
	}
	argv := make([]string, 0, len(words))
	for _, w := range words[:len(words)-1] {
		if w.plain && w.text == "eval" && !w.dynamic {
			s.err = shellError("a value substituted into eval")
			return
		}
		argv = append(argv, w.text)
	}
	if scriptNext(argv) {
		s.err = shellError("a value substituted into the script of a shell's -c")
	}
}
