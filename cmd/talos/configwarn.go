package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
)

// configCommandNotes: every warning concerns a command that acts on the whole
// configuration. noConfigNotes: the command's output is not for an operator.
var (
	configCommandNotes func(note string) bool
	noConfigNotes      = func(string) bool { return false }
)

// tellConfig relays the wanted ones of the load's warnings, each once.
func tellConfig(stderr io.Writer, cfg *config.Config, wanted func(note string) bool) {
	for _, note := range engine.ConfigNotes(cfg) {
		if wanted == nil || wanted(note) {
			fmt.Fprintln(stderr, note)
		}
	}
}

const (
	configWarn    = "pipeline-config: [warn] "
	configUnknown = configWarn + "unknown config key "
)

// configVerbNotes is the scope of a `talos config` verb. Reading one key says
// nothing about the values of others, and only a verb that reads the whole
// configuration looks for keys that nothing reads.
func configVerbNotes(verb, key string) func(string) bool {
	switch verb {
	case "validate", "--dump":
		return nil
	case "get", "lookup":
		return func(note string) bool {
			return strings.HasPrefix(note, configWarn) || strings.HasPrefix(note, "pipeline-config: "+key+" ") ||
				strings.HasPrefix(note, "pipeline-config: "+key+"=")
		}
	}
	return func(note string) bool {
		return strings.HasPrefix(note, configWarn) && !strings.HasPrefix(note, configUnknown)
	}
}
