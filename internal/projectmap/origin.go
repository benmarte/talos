package projectmap

import (
	"context"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/benmarte/talos/internal/lanes"
)

var (
	gitSuffix  = regexp.MustCompile(`(\.git)?/*$`)
	nameUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// OriginSlug is what v0.29.0's settings page calls a checkout that no list and
// no readable file names: the last two parts of its origin, or its folder's
// name without one. It is a label to show and never proof of which project a
// checkout is. It is "" outside a checkout.
func OriginSlug(ctx context.Context, dir string, env []string) string {
	git := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, append(lanes.GitEnv(env), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	root := git("rev-parse", "--show-toplevel")
	if root == "" {
		return ""
	}
	remote, _, _ := strings.Cut(git("remote", "get-url", "origin"), "?")
	remote, _, _ = strings.Cut(remote, "#")
	var names []string
	for _, part := range strings.FieldsFunc(gitSuffix.ReplaceAllString(remote, ""), func(r rune) bool { return r == '/' || r == ':' }) {
		// A remote may hold a password before the @: never show that.
		names = append(names, part[strings.LastIndexByte(part, '@')+1:])
	}
	if names = names[max(0, len(names)-2):]; len(names) == 0 {
		names = []string{filepath.Base(root)}
	}
	for i, name := range names {
		names[i] = nameUnsafe.ReplaceAllString(name, "-")
	}
	return strings.Join(names, "/")
}
