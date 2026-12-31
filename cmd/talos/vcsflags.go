package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var vcsRepository = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*(/[A-Za-z0-9_.][A-Za-z0-9_.-]*)+$`)

type vcsRequest struct {
	verb        string
	args        []string
	env         []string
	dry, closed bool
}

// Keep option-like text inside titles and comments intact. Only --dry-run
// and --allow-closed are reserved everywhere by the release adapters.
func parseVCS(args []string) (vcsRequest, error) {
	var r vcsRequest
	var repo string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "--dry-run":
			r.dry = true
		case "--allow-closed":
			r.closed = true
		case "--repo":
			args = args[1:]
			if len(args) == 0 || repo != "" || !vcsRepository.MatchString(args[0]) || filepath.Clean(args[0]) != args[0] || !filepath.IsLocal(args[0]) {
				return r, errors.New("expected --repo OWNER/REPO")
			}
			if !operatorContext() {
				return r, errors.New("cannot redirect a run to another repository")
			}
			repo = args[0]
		default:
			return r, errors.New("expected a provider verb")
		}
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "" {
		return r, errors.New("usage: talos vcs [--repo OWNER/REPO] [--dry-run] VERB [ARGS...]")
	}
	r.verb, r.args = args[0], args[1:]
	if slices.Contains(r.args, "--dry-run") || slices.Contains(r.args, "--allow-closed") {
		r.args = slices.DeleteFunc(slices.Clone(r.args), func(arg string) bool {
			switch arg {
			case "--dry-run":
				r.dry = true
			case "--allow-closed":
				r.closed = true
			default:
				return false
			}
			return true
		})
	}
	r.env = os.Environ()
	if repo != "" {
		r.env = slices.DeleteFunc(r.env, func(kv string) bool { return strings.HasPrefix(kv, "PIPELINE_REPO=") })
		r.env = append(r.env, "PIPELINE_REPO="+repo)
	}
	return r, nil
}

func (r vcsRequest) adapterArgs() []string {
	args := slices.Clip(r.args)
	if r.closed {
		args = append(args, "--allow-closed")
	}
	if r.dry {
		args = append(args, "--dry-run")
	}
	return args
}
