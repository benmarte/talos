package landwork

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
)

// ErrNotMechanical distinguishes developer fallback (exit 3) from a setup error.
var ErrNotMechanical = errors.New("not mechanically resolvable")

// Policy belongs to the checkout which supplied the command, never to the PR.
type Policy struct {
	cfg                  *config.Config
	generatedOnly        bool
	union, deny, outputs []string
	pending, notes       []string
}

// Paths returns the requested list as an array even when generation is off.
func (p Policy) Paths() []string {
	if p.generatedOnly {
		return append([]string{}, p.outputs...)
	}
	return append([]string{}, p.union...)
}

func pathEntries(raw string) []string {
	raw = strings.TrimSpace(raw)
	var entries []string
	if !strings.HasPrefix(raw, "[") || json.Unmarshal([]byte(raw), &entries) != nil {
		entries = strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' })
	}
	out := entries[:0]
	for _, entry := range entries {
		if entry = strings.TrimSpace(entry); entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

// Like fnmatch, a star spans directory boundaries. Git paths cannot contain NUL.
func matches(pattern, name string) bool {
	pattern = strings.ReplaceAll(strings.ReplaceAll(pattern, "[!", "[^"), "/", "\x00")
	if ok, _ := path.Match(pattern, path.Base(name)); ok {
		return true
	}
	ok, _ := path.Match(pattern, strings.ReplaceAll(name, "/", "\x00"))
	return ok
}

var class = regexp.MustCompile(`\[[^]]*\]`)
var plainGlob = regexp.MustCompile(`^[A-Za-z0-9._*?@+][A-Za-z0-9._*?/@+-]*$`)

func validGlob(pattern string) bool {
	_, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), "")
	return err == nil && !strings.ContainsAny(pattern, "\\\r\n\x00")
}

// Resolve validates both lists before any PR or Git read. A generated-list
// query is independent of the union setting. Permission to commit a particular
// forbidden file is not permission to synthesize its contents.
func Resolve(c *config.Config, override string, generatedOnly bool, warn func(string)) (Policy, error) {
	if c == nil || len(c.LoadErrors()) != 0 {
		return Policy{}, errors.New("unreadable merge configuration")
	}
	extra, _ := c.Text("merge.forbidden_files")
	replace, _ := c.Text("merge.forbidden_files_replace")
	deny := lanes.ForbiddenFiles{Patterns: strings.Split(extra, "\n"), Replace: replace == "true"}
	p := Policy{cfg: c, generatedOnly: generatedOnly, deny: deny.DenyPatterns()}
	var samples []string
	for i, pattern := range p.deny {
		pattern = strings.ToLower(pattern)
		if !validGlob(pattern) {
			return Policy{}, errors.New("invalid merge.forbidden_files pattern")
		}
		p.deny[i] = pattern
		lit := strings.ReplaceAll(strings.ReplaceAll(class.ReplaceAllString(pattern, "x"), "*", "x"), "?", "x")
		samples = append(samples, lit, "sub/dir/"+lit, "config/"+lit)
	}
	coversForbidden := func(pattern string) bool {
		pattern = strings.ToLower(pattern)
		return p.blocked(pattern) || slices.ContainsFunc(samples, func(name string) bool { return matches(pattern, name) })
	}
	command, _ := c.Text("merge.generate_command")
	generated, _ := c.Text("merge.generated_paths")
	for _, entry := range pathEntries(generated) {
		var reason string
		switch {
		case !plainGlob.MatchString(entry) || path.Clean(entry) != entry || entry == "." || entry == ".." || strings.HasPrefix(entry, "../"):
			reason = "is not a plain path glob"
		case coversForbidden(entry):
			reason = "would cover forbidden-files-shaped content"
		case strings.TrimSpace(command) != "":
			p.outputs = append(p.outputs, entry)
		}
		if reason != "" && warn != nil {
			warn(fmt.Sprintf("pipeline-mergebase: merge.generated_paths entry %q %s -- ignored", entry, reason))
		}
	}
	if generatedOnly {
		return p, nil
	}
	if override == "" {
		override, _ = c.Text("merge.union_paths")
	}
	if strings.TrimSpace(override) == "" {
		override = "CHANGELOG.md"
	}
	p.union = pathEntries(override)
	var forbidden error
	for _, pat := range p.union {
		if !validGlob(pat) || structural(pat) {
			return Policy{}, fmt.Errorf("merge.union_paths entry %q is invalid or non-unionable", pat)
		}
		for _, name := range []string{"scripts/core.sh", "scripts/pipeline-vcs.sh", "sub/dir/scripts/x.sh", "tests/test-vcs.sh", "tests/run-tests.sh", "sub/dir/tests/y.sh", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json"} {
			if matches(pat, name) {
				return Policy{}, fmt.Errorf("merge.union_paths entry %q covers non-unionable path %q", pat, name)
			}
		}
		if coversForbidden(pat) {
			forbidden = fmt.Errorf("%w: merge.union_paths entry %q covers forbidden files", ErrNotMechanical, pat)
		}
	}
	if forbidden != nil {
		return Policy{}, forbidden
	}
	p.notes = []string{strings.Join(p.union, ", ")}
	return p, nil
}

func structural(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "scripts", "tests", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json":
		return true
	}
	return strings.HasPrefix(name, "scripts/") || strings.HasPrefix(name, "tests/")
}

func (p Policy) blocked(name string) bool {
	lower := strings.ToLower(name)
	return slices.ContainsFunc(p.deny, func(pat string) bool { return matches(pat, lower) })
}

func (p Policy) allowed(name string) bool {
	return !p.blocked(name) && (name == "tests/timings.txt" || name == "docs/reference.md" || p.isUnion(name) || p.generated(name))
}

func (p Policy) isUnion(name string) bool {
	return !structural(name) && slices.ContainsFunc(p.union, func(pat string) bool { return matches(pat, name) })
}

func (p Policy) generated(name string) bool {
	return slices.ContainsFunc(p.outputs, func(pat string) bool { return matches(pat, name) })
}

func (p Policy) Generated(name string) bool { return p.generated(name) && !p.blocked(name) }
