package engine

import (
	"regexp"
	"strings"

	"github.com/benmarte/talos/internal/config"
)

var (
	// The rejected value stands between these, whatever it contains.
	configGot = regexp.MustCompile(`(?s) -- got: (.*) -- (using default|ignoring it|reading it as unset|treating the guard as off)$`)

	// A mistyped word or number may be shown back. Anything longer, or with
	// other characters, could be a value that was put under the wrong key.
	configPlain = regexp.MustCompile(`^(?:'[A-Za-z][A-Za-z_-]{0,19}'|-?[0-9]{1,9}(?:\.[0-9]{1,4})?|True|False|None|''|\[\]|\{\})$`)

	configRun    = regexp.MustCompile(`[A-Za-z0-9_+/=-]{20,}`)
	configLetter = regexp.MustCompile(`[A-Za-z]`)
	configDigit  = regexp.MustCompile(`[0-9]{2}`)
)

const configWithheld = "<withheld>"

// ConfigNotes are the warnings of a loaded configuration, each one safe line
// for the terminal: a setting is named, the value it was given is not. A file
// that didn't parse is left to the caller, which stops where the reference
// warns and goes on with defaults.
func ConfigNotes(cfg *config.Config) []string {
	var notes []string
	for _, line := range cfg.Warnings() {
		if !strings.Contains(line, " could not be parsed (") {
			notes = append(notes, configNote(line))
		}
	}
	return notes
}

func configNote(rest string) string {
	if m := configGot.FindStringSubmatchIndex(rest); m != nil && !configPlain.MatchString(rest[m[2]:m[3]]) {
		rest = rest[:m[2]] + configWithheld + rest[m[3]:]
	}
	// A key or a profile can itself be a pasted secret. Names are words, so a
	// long run that mixes letters with digits is not one of them.
	rest = configRun.ReplaceAllStringFunc(rest, func(run string) string {
		if configLetter.MatchString(run) && configDigit.MatchString(run) {
			return configWithheld
		}
		return run
	})
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, rest)
}
