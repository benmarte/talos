package filevcs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

// The check evidence of a commit is <git-common-dir>/talos-checks/<sha>.tsv, so
// every linked worktree reads the same one: a line per check, name TAB state TAB
// elapsed TAB url.
const evidenceDir = "talos-checks"

var (
	checkStates = []string{"pass", "fail", "pending", "skipping", "cancel"}
	refRE       = regexp.MustCompile(`^[0-9A-Za-z._/][0-9A-Za-z._/-]*$`)
)

func validRef(ref string) bool {
	return refRE.MatchString(ref) && !strings.Contains(ref, "..")
}

// refFail says that ref-checks-required could not judge. It is never exit 1,
// which a caller reads as a red commit.
func refFail(why string) error {
	return fail(3, "pipeline-vcs: ref-checks-required: %s", why)
}

// refChecksRequired judges the required checks of a commit or of a branch head
// from the local evidence: 0 passed, 1 failed, 2 pending or missing, 3 not
// judged. The lines of the required checks are printed in every verdict.
func (a *Adapter) refChecksRequired(ctx context.Context, c *call) ([]byte, error) {
	if len(c.args) != 1 {
		return nil, refFail("usage: ref-checks-required <sha|branch>")
	}
	ref := c.args[0]
	if !validRef(ref) {
		return nil, refFail("not a sha or a valid branch name")
	}
	required, _ := a.lookup(EnvRequiredChecks)
	if strings.TrimRight(required, "\n") == "" {
		return nil, refFail("merge.required_checks is empty: nothing to judge")
	}
	if c.dry {
		return []byte("[dry-run] git rev-parse --verify <ref>^{commit}; read <git-common-dir>/talos-checks/<sha>.tsv; evaluate against merge.required_checks\n"), nil
	}
	sha, err := a.git(ctx, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return nil, refFail("could not resolve " + ref)
	}
	if !sha40.MatchString(sha) {
		return nil, refFail("could not resolve " + ref + " (not a 40-character sha)")
	}
	table, err := a.evidence(ctx, sha)
	if err != nil {
		return nil, err
	}
	names := requiredNames(required)
	var rows strings.Builder
	for _, row := range table {
		if slices.Contains(names, row[0]) {
			rows.WriteString(strings.Join(row, "\t") + "\n")
		}
	}
	return []byte(rows.String()), a.judge(names, table)
}

// evidence reads the whole table of one commit. No file is no evidence yet, an
// empty table. A link, a repeated check or a malformed line refuses the table,
// and nothing of its content is shown.
func (a *Adapter) evidence(ctx context.Context, sha string) ([][]string, error) {
	common, err := a.git(ctx, "rev-parse", "--git-common-dir")
	if err != nil || common == "" {
		return nil, refFail("could not read the git directory")
	}
	data, err := readEvidence(filepath.Join(a.resolve(common), evidenceDir), sha+".tsv")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, refFail("could not read check evidence")
	}
	table, ok := parseEvidence(data)
	if !ok {
		return nil, refFail("could not parse check evidence")
	}
	return table, nil
}

// readEvidence reads dir/name without following a link at either of the two.
func readEvidence(dir, name string) ([]byte, error) {
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errNotRegular
	}
	// The file was opened by path: the directory must still be the one that
	// was checked not to be a link.
	opened, err := d.Stat()
	if err != nil {
		return nil, err
	}
	named, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(opened, named) {
		return nil, errors.New("the evidence directory was replaced")
	}
	return io.ReadAll(f)
}

func parseEvidence(data []byte) ([][]string, bool) {
	if !utf8.Valid(data) {
		return nil, false
	}
	var table [][]string
	seen := map[string]bool{}
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(data))
	for _, line := range strings.Split(text, "\n") {
		if trimSpace(line) == "" {
			continue
		}
		row := strings.Split(line, "\t")
		if len(row) != 4 || trimSpace(row[0]) == "" || !slices.Contains(checkStates, row[1]) ||
			seen[row[0]] || strings.Contains(line, "\x00") {
			return nil, false
		}
		seen[row[0]] = true
		table = append(table, row)
	}
	return table, true
}

func requiredNames(required string) []string {
	var names []string
	for _, line := range splitLines(required) {
		if name := trimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// judge decides on the required checks: nil when all pass, exit 1 when one
// failed or none is required, exit 2 while one is pending or missing. A
// cancelled check failed, a skipped one is pending.
func (a *Adapter) judge(names []string, table [][]string) error {
	if len(names) == 0 {
		return fail(1, "pr-checks-required: merge.required_checks is empty -- refusing to vacuously pass (see #195)")
	}
	state := map[string]string{}
	for _, row := range table {
		state[row[0]] = row[1]
	}
	var failed, pending []string
	for _, name := range names {
		switch state[name] {
		case "pass":
		case "fail", "cancel":
			failed = append(failed, name)
		default:
			pending = append(pending, name)
		}
	}
	if len(failed) > 0 {
		return fail(1, "pr-checks-required: failed: %s", strings.Join(failed, ", "))
	}
	if len(pending) > 0 {
		return fail(2, "pr-checks-required: pending or missing: %s", strings.Join(pending, ", "))
	}
	a.notice("pr-checks-required: all required checks passed: %s", strings.Join(names, ", "))
	return nil
}

// takeWait checks every --wait <seconds> and returns the other arguments.
func takeWait(args []string) ([]string, error) {
	var keep []string
	for i := 0; i < len(args); i++ {
		if args[i] != "--wait" {
			keep = append(keep, args[i])
			continue
		}
		i++
		seconds := -1
		if i < len(args) && allDigits(args[i]) && len(args[i]) <= 4 {
			seconds, _ = strconv.Atoi(args[i])
		}
		if seconds < 0 || seconds > 3600 {
			return nil, fail(2, "pipeline-vcs: pr-checks-required: --wait needs <seconds>, digits, at most 3600\n"+
				"Usage: pipeline-vcs.sh pr-checks-required <n> [--wait <seconds>]")
		}
	}
	return keep, nil
}

// HostedPRChecks answers pr-checks and pr-checks-required for a pull request of
// a hosted review provider whose CI is the local evidence (vcs.ci: file). head
// is the review provider's pr-head read; it must not be cached, because it is
// asked before and after the evidence is read, and a head that moved is not
// judged. It reads once: polling for --wait is the caller's.
//
// pr-checks is exit 1 when a check failed, 8 while one is pending or there is no
// evidence, else 0. pr-checks-required is exit 1, 2 or 0. Exit 2 also says that
// nothing could be judged.
func (a *Adapter) HostedPRChecks(ctx context.Context, verb string, args []string, head func(ctx context.Context, pr string) (string, error)) ([]byte, error) {
	out, err := a.hostedPRChecks(ctx, newCall(verb, args, nil), head)
	return out, a.clean(err)
}

func (a *Adapter) hostedPRChecks(ctx context.Context, c *call, head func(context.Context, string) (string, error)) ([]byte, error) {
	if c.verb != "pr-checks" && c.verb != "pr-checks-required" {
		return nil, fail(2, "pipeline-vcs: %s: not a check verb of a pull request", c.verb)
	}
	if c.verb == "pr-checks-required" {
		rest, err := takeWait(c.args)
		if err != nil {
			return nil, err
		}
		c.args = rest
	}
	pr := c.arg(0)
	if !allDigits(pr) {
		return nil, fail(2, "pipeline-vcs: %s: PR id must be numeric (got '%s')", c.verb, pr)
	}
	if c.dry {
		return []byte("[dry-run] pr-head " + pr + "; read talos-checks/<head>.tsv; recheck pr-head\n"), nil
	}
	sha, err := head(ctx, pr)
	if err != nil || !sha40.MatchString(sha) {
		return nil, fail(2, "pipeline-vcs: %s: could not read the head of PR #%s; checks unverified", c.verb, pr)
	}
	table, err := a.evidence(ctx, sha)
	if err != nil {
		return nil, fail(2, "%s", err.Error())
	}
	if after, err := head(ctx, pr); err != nil || after != sha {
		return nil, fail(2, "pipeline-vcs: PR head changed or unreadable; checks unverified")
	}
	if c.verb == "pr-checks-required" {
		required, _ := a.lookup(EnvRequiredChecks)
		return nil, a.judge(requiredNames(required), table)
	}
	if len(table) == 0 {
		return nil, fail(8, "pipeline-vcs: pr-checks: no check evidence for the head of PR #%s", pr)
	}
	var rows strings.Builder
	var failed, pending []string
	for _, row := range table {
		rows.WriteString(strings.Join(row, "\t") + "\n")
		switch row[1] {
		case "fail", "cancel":
			failed = append(failed, row[0])
		case "pending", "skipping":
			pending = append(pending, row[0])
		}
	}
	out := []byte(rows.String())
	if len(failed) > 0 {
		return out, fail(1, "pipeline-vcs: pr-checks: failed: %s", strings.Join(failed, ", "))
	}
	if len(pending) > 0 {
		return out, fail(8, "pipeline-vcs: pr-checks: pending: %s", strings.Join(pending, ", "))
	}
	return out, nil
}
