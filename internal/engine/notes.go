package engine

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
)

type noteKey struct{}

// withNoteKey names the command whose provider calls and checkout work are told
// as `note <key>=<verb> msg=...` lines. Without one they are the merge gate's.
func withNoteKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, noteKey{}, func(verb, text string, tell func(string)) { planNotes(key, verb, text, tell) })
}

// withNestedNotes is for a landing inside another command, which passes on that
// landing's own post-merge lines.
func withNestedNotes(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, noteKey{}, func(verb, text string, tell func(string)) {
		planNotes("post-merge", verb, text, func(line string) { planNotes(key, "post-merge", line, tell) })
	})
}

// withoutNotes keeps them for a caller that reports the outcome itself. only
// names the verbs to leave out; with none, every one is.
func withoutNotes(ctx context.Context, only ...string) context.Context {
	write, _ := ctx.Value(noteKey{}).(func(string, string, func(string)))
	return context.WithValue(ctx, noteKey{}, func(verb, text string, tell func(string)) {
		if write != nil && len(only) > 0 && !slices.Contains(only, verb) {
			write(verb, text, tell)
		}
	})
}

func note(ctx context.Context, verb, text string, tell func(string)) {
	if tell == nil {
		return
	}
	if write, ok := ctx.Value(noteKey{}).(func(string, string, func(string))); ok {
		write(verb, text, tell)
		return
	}
	planNotes("gate", verb, text, tell)
}

// landingNotes tells the operator what the provider said beside its answers to
// the gate and to a landing, and why a call failed. The adapters have already
// taken credentials and response bodies out of both.
type landingNotes struct {
	landing.Client
	tell func(string)
}

func (c landingNotes) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	out, err := c.Client.Do(provider.WithNotices(ctx, func(line string) { note(ctx, verb, line, c.tell) }), verb, args, stdin)
	if err != nil && ctx.Err() == nil && !silentExit.MatchString(err.Error()) {
		note(ctx, verb, err.Error(), c.tell)
	}
	return out, err
}

// Some verbs answer with their exit status alone. That is no diagnostic.
var silentExit = regexp.MustCompile(`: exit status [0-9]+$`)

// landingTrouble holds diagnostics for an incomplete landing. Board warnings
// apply to the whole run and are not repeated, even when this landing succeeds.
type landingTrouble struct{ lines []string }

func (t *landingTrouble) keep(ctx context.Context) context.Context {
	return context.WithValue(ctx, noteKey{}, func(verb, text string, tell func(string)) {
		if verb != "board" || !strings.HasPrefix(text, "warn reason=") {
			tell = func(line string) { t.lines = append(t.lines, line) }
		}
		planNotes("post-merge", verb, text, tell)
	})
}

func (t *landingTrouble) tell(warn func(string)) {
	if warn == nil {
		return
	}
	for _, line := range t.lines {
		warn(line)
	}
}
