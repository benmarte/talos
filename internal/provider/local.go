package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/ghvcs"
	"github.com/benmarte/talos/internal/lanes"
)

type previewTransport struct{ read http.RoundTripper }

func (p previewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.read != nil && r.Method == http.MethodGet {
		return p.read.RoundTrip(r)
	}
	return nil, errors.New("provider requests are disabled during a dry run")
}

var slugSeparator = regexp.MustCompile(`[^a-z0-9]+`)

func (c *Client) local(ctx context.Context, verb string, args []string, input []byte, dry bool) ([]byte, error) {
	switch verb {
	case "renders-mermaid":
		if github(c.plan.Review) || c.plan.Review == "gitlab" {
			return nil, nil
		}
		return nil, failure{1, "renders-mermaid: provider " + c.plan.Review + " does not draw mermaid blocks"}
	case "slug-for":
		title := ""
		if len(args) > 0 {
			title = args[0]
		}
		if dry {
			return []byte("[dry-run] slug-for: would derive a <=40-char slug from title '" + title + "'\n"), nil
		}
		slug := strings.Trim(slugSeparator.ReplaceAllString(strings.ToLower(title), "-"), "-")
		return []byte(strings.TrimSuffix(slug[:min(40, len(slug))], "-") + "\n"), nil
	case "assert-sync":
		if dry {
			return []byte("[dry-run] assert-sync: would check dirty tree, fetch origin, compare HEAD to origin/<base_branch>\n"), nil
		}
		return nil, c.assertSync(ctx)
	case "forbidden-files-patterns":
		if dry {
			return []byte("[dry-run] forbidden-files-patterns: print the effective merge.forbidden_files pattern list\n"), nil
		}
	case "forbidden-files-judge":
		if dry {
			return []byte("[dry-run] forbidden-files-judge: print the paths on stdin that check-pr-files would refuse\n"), nil
		}
	}
	deny, ok := stringList(c.cfg, "merge.forbidden_files")
	replace, _ := c.cfg.Get("merge.forbidden_files_replace")
	if !ok || replace != true && replace != false && replace != "true" && replace != "false" {
		return nil, failure{1, "invalid merge.forbidden_files configuration"}
	}
	policy := lanes.ForbiddenFiles{Patterns: deny, Replace: replace == true || replace == "true"}
	if verb == "forbidden-files-patterns" {
		return []byte(strings.Join(policy.DenyPatterns(), "\n") + "\n"), nil
	}
	policy.Allow, ok = stringList(c.cfg, "merge.forbidden_files_allow")
	if !ok {
		return nil, failure{1, "invalid merge.forbidden_files_allow configuration"}
	}
	paths := strings.FieldsFunc(string(input), func(r rune) bool { return r == 0 })
	bad, rejected := policy.Judge(paths)
	if notify, _ := ctx.Value(noticesKey{}).(func(string)); notify != nil && len(rejected) > 0 {
		for _, line := range ghvcs.AllowErrors(policy.DenyPatterns(), rejected) {
			notify(line)
		}
	}
	out := fmt.Appendf(nil, "judged=%d\x00", len(paths))
	for _, path := range bad {
		out = append(out, path...)
		out = append(out, 0)
	}
	return out, nil
}

func (c *Client) baseBranch(ctx context.Context) string {
	if c.opts.Base != "" {
		return c.opts.Base
	}
	head := c.git(ctx, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if base, ok := strings.CutPrefix(head, "refs/remotes/origin/"); ok && base != "" {
		return base
	}
	return "main"
}

// Inspect the caller's checkout before contacting origin. A failed status or
// comparison is not evidence of a clean, up-to-date tree.
func (c *Client) assertSync(ctx context.Context) error {
	abort := func(message string) error { return failure{1, "assert-sync: ABORT -- " + message} }
	dirty, ok := c.commandOutput(ctx, "git", "status", "--porcelain")
	if !ok {
		return abort("git status failed")
	}
	if dirty != "" {
		return abort("working tree is dirty; commit or stash before running the pipeline.\nDirty files:\n" + dirty)
	}
	base := c.baseBranch(ctx)
	remote := "origin/" + base
	if _, ok := c.commandOutput(ctx, "git", "check-ref-format", "refs/remotes/"+remote); !ok {
		return abort("invalid base branch")
	}
	if _, ok := c.commandOutput(ctx, "git", "fetch", "origin"); !ok {
		return abort("git fetch origin failed; check network connectivity.")
	}
	head := c.git(ctx, "rev-parse", "--verify", "HEAD")
	origin := c.git(ctx, "rev-parse", "--verify", "refs/remotes/"+remote)
	if head == "" || origin == "" {
		return abort("could not resolve HEAD or " + remote)
	}
	if head == origin {
		return nil
	}
	counts := strings.Fields(c.git(ctx, "rev-list", "--left-right", "--count", head+"..."+origin))
	if len(counts) != 2 {
		return abort("could not compare HEAD to " + remote)
	}
	ahead, e1 := strconv.Atoi(counts[0])
	behind, e2 := strconv.Atoi(counts[1])
	if e1 != nil || e2 != nil || ahead < 0 || behind < 0 || ahead+behind == 0 {
		return abort("could not compare HEAD to " + remote)
	}
	if behind > 0 {
		detail := "\n  local:          " + head + "\n  " + remote + ": " + origin
		if ahead > 0 {
			return abort(fmt.Sprintf("working tree has diverged from %s (ahead %d, behind %d commits). Manual resolution required -- do NOT force-push; this may represent legitimate concurrent work.", remote, ahead, behind) + detail)
		}
		return abort(fmt.Sprintf("working tree is behind %s by %d commit(s). Run: git pull --ff-only", remote, behind) + detail)
	}
	if notify, _ := ctx.Value(noticesKey{}).(func(string)); notify != nil {
		notify(fmt.Sprintf("pipeline-vcs: assert-sync: WARNING -- working tree is ahead of %s by %d commit(s); non-isolated stages will read unpushed commits.", remote, ahead))
	}
	return nil
}
