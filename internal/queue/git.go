package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/mergetable"
)

// gitRepo runs Git in one directory, always from an argument list.
type gitRepo struct {
	dir, path string
	baseEnv   []string
	env       []string // command-specific overrides, e.g. the remote lock author
}

// Resolve once from the same environment Git will see. CommandContext("git")
// would search the driver's PATH, even with a completely separate cmd.Env.
func newGitRepo(dir string, env []string) gitRepo {
	if env == nil {
		env = os.Environ()
	}
	g := gitRepo{dir: dir, baseEnv: slices.Clip(append(slices.Clip(env), "GIT_TERMINAL_PROMPT=0"))}
	for _, entry := range slices.Backward(env) {
		path, ok := strings.CutPrefix(entry, "PATH=")
		if !ok {
			continue
		}
		for _, bin := range filepath.SplitList(path) {
			if !filepath.IsAbs(bin) {
				continue
			}
			name := filepath.Join(bin, "git")
			if info, err := os.Stat(name); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				g.path = name
				break
			}
		}
		break
	}
	return g
}

// gitArgs go ahead of every command: the repository's own Git hooks never run on
// what the queue cuts, fetches or pushes.
var gitArgs = []string{"-c", "core.hooksPath=" + os.DevNull}

// raw runs one command. code is its exit status, or -1 when it did not finish.
func (g gitRepo) raw(ctx context.Context, stdin []byte, args ...string) (out []byte, code int) {
	if g.path == "" {
		return nil, -1
	}
	cmd := exec.CommandContext(ctx, g.path, append(gitArgs, args...)...)
	cmd.Dir = g.dir
	cmd.Env = append(g.baseEnv, g.env...)
	cmd.WaitDelay = 10 * time.Second
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	err := cmd.Run()
	if err == nil {
		return buf.Bytes(), 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return buf.Bytes(), exit.ExitCode()
	}
	return buf.Bytes(), -1
}

// run is raw with the output as text, without its last line ends.
func (g gitRepo) run(ctx context.Context, args ...string) (string, int) {
	out, code := g.raw(ctx, nil, args...)
	return strings.TrimRight(string(out), "\n"), code
}

func (g gitRepo) ok(ctx context.Context, args ...string) bool {
	_, code := g.run(ctx, args...)
	return code == 0
}

func (g gitRepo) at(dir string) gitRepo {
	g.dir = dir
	return g
}

// sha resolves a revision to a 40-hex object id.
func (g gitRepo) sha(ctx context.Context, rev string) (string, bool) {
	out, code := g.run(ctx, "rev-parse", "-q", "--verify", rev)
	return out, code == 0 && isSHA(out)
}

// commonDir is the repository's shared Git directory, absolute.
func (g gitRepo) commonDir(ctx context.Context) (string, bool) {
	out, code := g.run(ctx, "rev-parse", "--git-common-dir")
	if code != 0 || out == "" {
		return "", false
	}
	if !filepath.IsAbs(out) {
		out = filepath.Join(g.dir, out)
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	st, err := os.Stat(abs)
	return abs, err == nil && st.IsDir()
}

// remoteSHA is the commit origin holds for a branch, "" when it has none. ok is
// false when origin could not be asked.
func (g gitRepo) remoteSHA(ctx context.Context, branch string) (sha string, ok bool) {
	ref := "refs/heads/" + branch
	out, code := g.run(ctx, "ls-remote", "origin", ref)
	if code != 0 {
		return "", false
	}
	for _, l := range strings.Split(out, "\n") {
		if id, name, found := strings.Cut(l, "\t"); found && name == ref && isSHA(id) {
			return id, true
		}
	}
	return "", true
}

func (g gitRepo) deleteBranch(ctx context.Context, branch string) bool {
	return g.ok(ctx, "push", "-q", "origin", "--delete", "refs/heads/"+branch)
}

// ── throwaway worktrees ─────────────────────────────────────────────────────

// addWorktree makes a detached worktree at sha under the temporary directory. The
// path is returned whenever a directory was made, so it can always be removed.
func (r *runner) addWorktree(ctx context.Context, pattern, sha string) (dir string, ok bool) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", false
	}
	r.withWorktreeLock(ctx, func() {
		ok = r.git.ok(ctx, "worktree", "add", "-q", "--detach", dir, sha)
	})
	return dir, ok
}

func (r *runner) removeWorktree(ctx context.Context, dir string) {
	if dir == "" {
		return
	}
	r.withWorktreeLock(ctx, func() {
		r.git.ok(ctx, "worktree", "remove", "--force", dir)
	})
	_ = os.RemoveAll(dir)
}

func (r *runner) dropWorktree(ctx context.Context) {
	r.removeWorktree(ctx, r.wt)
	r.wt = ""
}

// newCut starts a cut: a fresh worktree at sha and nothing known about its members.
func (r *runner) newCut(ctx context.Context, sha string) bool {
	r.cut = cutState{sync: map[int]bool{}, genFailed: map[int]bool{}}
	dir, ok := r.addWorktree(ctx, "talos-queue.", sha)
	r.wt = dir
	return ok
}

// ── applying a member ───────────────────────────────────────────────────────

var tableGlobRE = regexp.MustCompile(`^[A-Za-z0-9._*?@+][A-Za-z0-9._*?/@+-]*$`)

// attributeLines makes each glob use a merge driver. An entry Git would read as
// anything but a plain pattern is dropped.
func attributeLines(globs []string, driver string) string {
	var b strings.Builder
	for _, g := range globs {
		if tableGlobRE.MatchString(g) {
			b.WriteString(g + " merge=" + driver + "\n")
		}
	}
	return b.String()
}

// readProtection reads once per run whether the base takes a head that has no
// checks of its own. Only then may a member be applied with a union merge or with
// regenerated files, since its synced head has none. Any doubt is protected.
func (r *runner) readProtection(ctx context.Context) error {
	if r.protection != "" {
		return nil
	}
	rep, err := r.call(ctx, nil, "base-protection", r.base)
	if err != nil {
		return err
	}
	if rep.code == exitRateLimited {
		return nil // only on a speculative read: asked again by the next one
	}
	r.protection = "protected"
	if rep.code != 0 || rep.out != "open" {
		r.emit("note", r.base+" requires status checks on the PR head, or its protection could not be read: a PR that does not apply is synced and waits for its own CI; merge.queue: github batches it instead")
		return nil
	}
	r.protection = "open"
	rules, err := r.mergeRules(ctx)
	if err != nil || rules.limited {
		r.protection = ""
		return err
	}
	union := ""
	if rules.code == 0 {
		union = attributeLines(rules.union, "union")
	}
	if union != "" {
		if path := filepath.Join(r.scratch, "queue-attrs"); os.WriteFile(path, []byte(union), 0o600) == nil {
			r.unionAttrs = path
		}
	}
	if gen := attributeLines(rules.generated, "talosours"); rules.known && gen != "" {
		if path := filepath.Join(r.scratch, "queue-attrs-gen"); os.WriteFile(path, []byte(union+gen), 0o600) == nil {
			r.genAttrs = path
		}
	}
	return nil
}

// apply puts a member's queued head on top of the cut: plainly, then with
// merge.union_paths as union merges, then with merge.generated_paths regenerated.
// A member that needed the second or third way is synced just before it lands.
func (r *runner) apply(ctx context.Context, from string, m Entry) (bool, error) {
	r.regenerated = false
	r.conflicts = nil
	if r.applyOnce(ctx, r.wt, from, m, "") {
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := r.readProtection(ctx); err != nil {
		return false, err
	}
	if r.protection != "open" {
		return false, nil
	}
	if r.unionAttrs != "" && r.applyOnce(ctx, r.wt, from, m, r.unionAttrs) {
		r.cut.sync[m.PR] = true
		return true, nil
	}
	if r.genAttrs == "" {
		return false, ctx.Err()
	}
	before, ok := r.git.at(r.wt).sha(ctx, "HEAD")
	if !ok || !r.applyOnce(ctx, r.wt, from, m, r.genAttrs) {
		return false, ctx.Err()
	}
	if err := r.regenerate(ctx, r.wt, m.PR, true); err != nil {
		wt := r.git.at(r.wt)
		wt.ok(ctx, "reset", "-q", "--hard", before)
		wt.ok(ctx, "clean", "-fdxq")
		r.relay("mergebase", err.Error())
		r.cut.genFailed[m.PR] = true
		return false, ctx.Err()
	}
	r.cut.sync[m.PR] = true
	r.regenerated = true
	return true, nil
}

// applyOnce applies one head to the worktree dir by merge.method. When it does not
// apply, the worktree is back where it was and r.conflicts holds the paths.
func (r *runner) applyOnce(ctx context.Context, dir, from string, m Entry, attrs string) bool {
	wt := r.git.at(dir)
	opts := []string{"-c", "user.name=talos-queue", "-c", "user.email=talos@local", "-c", "commit.gpgsign=false"}
	if attrs != "" {
		// A path marked merge=talosours keeps the side that is in the cut already.
		opts = append(opts, "-c", "core.attributesFile="+attrs, "-c", "merge.talosours.driver=true")
	}
	do := func(args ...string) bool { return wt.ok(ctx, append(append([]string{}, opts...), args...)...) }
	before, ok := wt.sha(ctx, "HEAD")
	if !ok {
		return false
	}
	applied := false
	switch r.method {
	case "squash":
		applied = do("merge", "-q", "--squash", m.Head) &&
			do("commit", "-q", "--allow-empty", "-m", fmt.Sprintf("queue: #%d (squash)", m.PR))
	case "merge":
		applied = do("merge", "-q", "--no-ff", "--no-edit", "-m", fmt.Sprintf("queue: merge #%d", m.PR), m.Head)
	case "rebase":
		list, code := wt.run(ctx, "rev-list", "--reverse", "--no-merges", from+".."+m.Head)
		applied = code == 0
		for _, c := range strings.Fields(list) {
			if !applied {
				break
			}
			applied = do("cherry-pick", "--keep-redundant-commits", c)
		}
	}
	if applied {
		return true
	}
	out, _ := wt.run(ctx, "diff", "--name-only", "--diff-filter=U")
	r.conflicts = splitItems(out, "\n")
	wt.ok(ctx, "merge", "--abort")
	wt.ok(ctx, "cherry-pick", "--abort")
	wt.ok(ctx, "reset", "-q", "--hard", before)
	return false
}

// trial says whether a member that did not apply behind others applies alone at
// the base, in a worktree of its own. made is false when none could be made.
func (r *runner) trial(ctx context.Context, from string, m Entry) (clean, made bool, err error) {
	dir, ok := r.addWorktree(ctx, "talos-queue.", from)
	defer func() { r.cleaning(ctx, func(cctx context.Context) { r.removeWorktree(cctx, dir) }) }()
	if !ok {
		return false, false, ctx.Err()
	}
	r.conflicts = nil
	clean = r.applyOnce(ctx, dir, from, m, "")
	if !clean && ctx.Err() == nil {
		if err := r.readProtection(ctx); err != nil {
			return false, true, err
		}
		if r.protection == "open" && r.unionAttrs != "" {
			clean = r.applyOnce(ctx, dir, from, m, r.unionAttrs)
		}
	}
	return clean, true, ctx.Err()
}

// ── merge.union_paths and merge.generated_paths ─────────────────────────────

// mergeRules are the validated globs. known is false when the forbidden patterns
// cannot be read: then nothing is mechanical. code is the merge-base step's exit
// status for the union list: 0, 1 for a broken setting, 3 for a forbidden one.
type mergeRules struct {
	known     bool
	limited   bool
	code      int
	union     []string
	generated []string
	forbidden []string
}

var bracketRE = regexp.MustCompile(`\[[^\]]*\]`)

// globSample is a plain name the pattern was written to match.
func globSample(p string) string {
	if !strings.ContainsAny(p, "*?[]") {
		return p
	}
	return strings.NewReplacer("*", "x", "?", "x").Replace(bracketRE.ReplaceAllString(p, "x"))
}

func baseName(p string) string { return p[strings.LastIndex(p, "/")+1:] }

// covers says whether a glob would match any of the paths, by name or whole.
func covers(glob string, paths []string, fold bool) (string, bool) {
	g := glob
	if fold {
		g = strings.ToLower(g)
	}
	for _, p := range paths {
		c := p
		if fold {
			c = strings.ToLower(c)
		}
		if fnmatch(baseName(c), g) || fnmatch(c, g) {
			return p, true
		}
	}
	return "", false
}

func matchesAny(path string, globs []string) bool {
	for _, g := range globs {
		if fnmatch(baseName(path), g) || fnmatch(path, g) {
			return true
		}
	}
	return false
}

// neverUnion are paths a blind union would corrupt, whatever the setting says.
var neverUnion = []string{
	"scripts/core.sh", "scripts/pipeline-vcs.sh", "sub/dir/scripts/x.sh",
	"tests/test-vcs.sh", "tests/run-tests.sh", "sub/dir/tests/y.sh",
	"talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json",
}

func hardNonUnion(p string) bool {
	switch p {
	case "scripts", "tests", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json":
		return true
	}
	return strings.HasPrefix(p, "scripts/") || strings.HasPrefix(p, "tests/")
}

// forbiddenPatterns are the effective merge.forbidden_files patterns, from the
// caller or else from the provider verb. None is an answer that cannot be used, and
// limited says that a rate limit was the cause.
func (r *runner) forbiddenPatterns(ctx context.Context) (patterns []string, limited bool, err error) {
	if ask := r.q.opt.ForbiddenPatterns; ask != nil {
		list, err := ask(ctx)
		if cerr := ctx.Err(); cerr != nil {
			return nil, false, cerr
		}
		if err != nil {
			r.relay("forbidden-files", err.Error())
			if exitCode(err) != exitRateLimited {
				return nil, false, nil
			}
			if r.limited != nil {
				return nil, true, r.limited(err.Error())
			}
			return nil, true, nil
		}
		for _, p := range list {
			if strings.ContainsAny(p, "\r\n\x00") {
				r.diagnose("pipeline-mergebase: merge.forbidden_files pattern %q is not one line", p)
				return nil, false, nil
			}
			if p = strings.TrimSpace(p); p != "" {
				patterns = append(patterns, p)
			}
		}
	} else {
		rep, err := r.call(ctx, nil, "forbidden-files-patterns")
		if err != nil || rep.code != 0 {
			return nil, rep.code == exitRateLimited, err
		}
		patterns = splitItems(rep.out, "\n")
	}
	for i, p := range patterns {
		// One that never matches would let a forbidden file through.
		patterns[i] = strings.ToLower(p)
		if _, err := globRE(patterns[i]); err != nil {
			r.diagnose("pipeline-mergebase: merge.forbidden_files pattern %q cannot be read", p)
			return nil, false, nil
		}
	}
	return patterns, false, nil
}

func (r *runner) mergeRules(ctx context.Context) (mergeRules, error) {
	if r.rules != nil {
		return *r.rules, nil
	}
	patterns, limited, err := r.forbiddenPatterns(ctx)
	if err != nil {
		return mergeRules{}, err
	}
	rules := mergeRules{code: 1, limited: limited, forbidden: patterns}
	if len(patterns) == 0 {
		r.diagnose("pipeline-mergebase: could not resolve the effective merge.forbidden_files patterns")
		return rules, nil
	}
	rules.known, rules.code = true, 0
	var samples []string
	for _, p := range rules.forbidden {
		if s := globSample(p); s != "" {
			samples = append(samples, s, "sub/dir/"+s, "config/"+s)
		}
	}
	command := strings.TrimSpace(r.q.cfg("merge.generate_command"))
	for _, g := range r.q.cfgPaths("merge.generated_paths") {
		if !tableGlobRE.MatchString(g) {
			r.diagnose("pipeline-mergebase: merge.generated_paths entry %q is not a plain path glob -- ignored", g)
			continue
		}
		if hit, bad := covers(g, samples, true); bad {
			r.diagnose("pipeline-mergebase: merge.generated_paths entry %q would cover forbidden-files-shaped content (%q) -- ignored", g, hit)
			continue
		}
		rules.generated = append(rules.generated, g)
	}
	if command == "" {
		rules.generated = nil
	} else if r.q.opt.Generate == nil && len(rules.generated) > 0 {
		r.diagnose("talos: merge.generate_command is set but nothing here can run it: merge.generated_paths is not used")
		rules.generated = nil
	}
	union := r.q.cfgPaths("merge.union_paths")
	if len(union) == 0 {
		union = []string{"CHANGELOG.md"}
	}
	for _, g := range union {
		if hardNonUnion(g) {
			r.diagnose("pipeline-mergebase: ERROR: merge.union_paths entry %q is a hard-coded non-unionable path", g)
			rules.code = 1
			continue
		}
		if hit, bad := covers(g, neverUnion, false); bad {
			r.diagnose("pipeline-mergebase: ERROR: merge.union_paths entry %q would union %q -- rejected", g, hit)
			rules.code = 1
			continue
		}
		if hit, bad := covers(g, samples, true); bad {
			r.diagnose("pipeline-mergebase: ERROR: merge.union_paths entry %q would union forbidden-files-shaped content (%q) -- rejected", g, hit)
			if rules.code == 0 {
				rules.code = 3
			}
		}
	}
	if rules.code == 0 {
		rules.union = union
	}
	r.rules = &rules
	return rules, nil
}

// fnmatch is Python's fnmatchcase: `*` crosses slashes and `[!x]` negates.
func fnmatch(name, pattern string) bool {
	re, err := globRE(pattern)
	return err == nil && re.MatchString(name)
}

func globRE(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString(`(?s)\A`)
	p := []rune(pattern)
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(p) && p[j] == '!' {
				j++
			}
			if j < len(p) && p[j] == ']' {
				j++
			}
			for j < len(p) && p[j] != ']' {
				j++
			}
			if j >= len(p) {
				b.WriteString(`\[`)
				continue
			}
			set := p[i+1 : j]
			b.WriteString("[")
			if set[0] == '!' {
				b.WriteString("^")
				set = set[1:]
			}
			for _, c := range set {
				if strings.ContainsRune(`\[]^&~|`, c) {
					b.WriteString(`\`)
				}
				b.WriteRune(c)
			}
			b.WriteString("]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(p[i])))
		}
	}
	b.WriteString(`\z`)
	return regexp.Compile(b.String())
}

// ── regeneration ────────────────────────────────────────────────────────────

var (
	generatedMarkerRE = regexp.MustCompile(`(?m)^(?:<<<<<<<|>>>>>>>)(?: |\r?$)`)
	mergeMarkerRE     = regexp.MustCompile(`(?m)^(?:<<<<<<<|=======|>>>>>>>)`)
)

// regenerate has the caller run merge.generate_command on the merged tree in dir,
// refuses anything it wrote outside merge.generated_paths, and stages the rest.
// With commit, what was written becomes the member's part of the candidate.
func (r *runner) regenerate(ctx context.Context, dir string, pr int, commit bool) error {
	rules, err := r.mergeRules(ctx)
	if err != nil {
		return err
	}
	if len(rules.generated) == 0 || r.q.opt.Generate == nil {
		return errors.New("merge.generated_paths and merge.generate_command are not both set")
	}
	limit := 600 * time.Second
	if ms, ok := boundedInt(r.q.cfg("verify.timeout_ms"), 12, 0, 1<<31-1); ok {
		limit = time.Duration(ms/1000) * time.Second
	}
	// A sync already has the merged files staged. Compare against that index,
	// not HEAD: a generator may stage its own edits before returning.
	wt := r.git.at(dir)
	head, ok := wt.sha(ctx, "HEAD")
	if !ok {
		return errors.New("the generation head cannot be read")
	}
	before, code := wt.run(ctx, "write-tree")
	if code != 0 || !isSHA(before) {
		return errors.New("the generation index cannot be read")
	}
	err = r.q.opt.Generate(ctx, GenerateRequest{Dir: dir, Command: r.q.cfg("merge.generate_command"), PR: pr, Timeout: limit})
	if err != nil {
		return fmt.Errorf("merge.generate_command failed: %w", err)
	}
	if after, ok := wt.sha(ctx, "HEAD"); !ok || after != head {
		return errors.New("merge.generate_command moved the generation head")
	}
	staged, code := wt.raw(ctx, nil, "diff", "--cached", "--no-renames", "--name-only", "-z", before, "--")
	if code != 0 {
		return errors.New("the regenerated index cannot be read")
	}
	out, code := wt.raw(ctx, nil, "ls-files", "--modified", "--others", "--exclude-standard", "-z")
	if code != 0 {
		return errors.New("the regenerated worktree cannot be read")
	}
	for path := range strings.SplitSeq(string(append(staged, out...)), "\x00") {
		if path == "" {
			continue
		}
		if matchesAny(strings.ToLower(path), rules.forbidden) {
			return fmt.Errorf("merge.generate_command: %s is blocked by merge.forbidden_files", path)
		}
		if !matchesAny(path, rules.generated) {
			return fmt.Errorf("merge.generate_command: %s is outside merge.generated_paths", path)
		}
		full := filepath.Join(dir, filepath.FromSlash(path))
		st, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			continue // a generated file may be deleted
		}
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("merge.generate_command: %s is not a regular file", path)
		}
		text, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if generatedMarkerRE.Match(text) {
			return fmt.Errorf("merge.generate_command: %s holds a conflict marker", path)
		}
	}
	if !wt.ok(ctx, "add", "-A") {
		return errors.New("the regenerated files cannot be staged")
	}
	// Verify the index we will actually commit, including changes made
	// between inspecting a path and staging it. A pathspec is not a guard.
	final, code := wt.run(ctx, "write-tree")
	if code != 0 || !isSHA(final) {
		return errors.New("cannot pin the regenerated index")
	}
	changed, code := wt.raw(ctx, nil, "diff-tree", "-r", "--no-renames", "--name-only", "-z", before, final, "--")
	if code != 0 {
		return errors.New("cannot validate the regenerated tree")
	}
	for path := range strings.SplitSeq(string(changed), "\x00") {
		if path != "" && (!matchesAny(path, rules.generated) || matchesAny(strings.ToLower(path), rules.forbidden)) {
			return errors.New("unexpected change in the regenerated tree")
		}
	}
	if !commit || wt.ok(ctx, "diff", "--cached", "--quiet") {
		return nil
	}
	if !wt.ok(ctx, "-c", "user.name=talos-queue", "-c", "user.email=talos@local", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", fmt.Sprintf("queue: #%d regenerated", pr)) {
		return errors.New("the regenerated files cannot be committed")
	}
	return nil
}

// ── the mechanical sync of a branch with its base ───────────────────────────

// tested is what a queue sync has to reproduce: the head and base it starts from
// and the tree the candidate's checks ran on.
type tested struct{ head, base, tree string }

// errNotMechanical: a person or an agent has to resolve the conflict (exit 3).
var errNotMechanical = errors.New("not mechanically resolvable")

// syncBranch merges the base into a pull request's branch when every conflict
// has a mechanical resolution. With want, the result must be the tested tree.
func (r *runner) syncBranch(ctx context.Context, pr int, want *tested) (string, error) {
	rules, err := r.mergeRules(ctx)
	if err != nil {
		return "", err
	}
	switch rules.code {
	case 0:
	case 3:
		return "", errNotMechanical
	default:
		return "", errors.New("the mechanical merge settings cannot be used")
	}
	rep, err := r.call(ctx, nil, "view-pr", strconv.Itoa(pr))
	if err != nil {
		return "", err
	}
	type pull struct {
		Number int    `json:"number"`
		Branch string `json:"headRefName"`
		Base   string `json:"baseRefName"`
		Head   string `json:"headRefOid"`
		Tip    string `json:"baseRefOid"`
		Fork   *bool  `json:"isCrossRepository"`
		// Azure's view-pr returns the raw provider fields.
		ID         int             `json:"pullRequestId"`
		Source     string          `json:"sourceRefName"`
		Target     string          `json:"targetRefName"`
		ForkSource json.RawMessage `json:"forkSource"`
	}
	var view pull
	if rep.code != 0 || json.Unmarshal([]byte(rep.out), &view) != nil {
		return "", fmt.Errorf("could not read pull request #%d", pr)
	}
	if view.Number == 0 {
		view.Number = view.ID
	}
	if view.Branch == "" {
		view.Branch = strings.TrimPrefix(view.Source, "refs/heads/")
	}
	if view.Base == "" {
		view.Base = strings.TrimPrefix(view.Target, "refs/heads/")
	}
	if r.q.github() {
		// GitHub's baseRefOid is the base commit the pull request recorded, which
		// stays behind when the branch advances: the base is the commit fetched
		// below, held to the queue's expected base and to origin before the push.
		view.Tip = ""
	}
	branch := view.Branch
	if pr <= 0 || view.Number != pr || !validBranch(branch) || !validBranch(r.base) || strings.EqualFold(r.base, "HEAD") ||
		view.Base != r.base || strings.EqualFold(branch, r.base) || strings.EqualFold(branch, "HEAD") ||
		view.Fork != nil && *view.Fork || len(view.ForkSource) != 0 && string(view.ForkSource) != "null" {
		return "", fmt.Errorf("unsafe head or base for #%d", pr)
	}
	headRef, baseRef := "refs/remotes/origin/"+branch, "refs/remotes/origin/"+r.base
	if !r.git.ok(ctx, "fetch", "-q", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--refmap=", "origin",
		"+refs/heads/"+branch+":"+headRef, "+refs/heads/"+r.base+":"+baseRef) {
		return "", errors.New("the head or the base cannot be fetched")
	}
	head, ok1 := r.git.sha(ctx, headRef)
	base, ok2 := r.git.sha(ctx, baseRef)
	if !ok1 || !ok2 {
		return "", errors.New("the head or the base does not resolve after the fetch")
	}
	if view.Head != "" && view.Head != head || view.Tip != "" && view.Tip != base {
		return "", errors.New("pull request changed during fetch")
	}
	if queued, ok := r.counts[pr]; ok && (queued.Branch != branch || queued.Head != head) {
		return "", errors.New("queued branch or revision changed before sync")
	}
	if want != nil && (want.head != head || want.base != base) {
		return "", errors.New("queue head or base moved before sync")
	}
	dir, ok := r.addWorktree(ctx, "talos-mergebase.", head)
	defer func() { r.cleaning(ctx, func(cctx context.Context) { r.removeWorktree(cctx, dir) }) }()
	if !ok {
		return "", errors.New("could not create a worktree for the sync")
	}
	wt := r.git.at(dir)
	wt.env = append(slices.Clip(wt.env), "GIT_NO_REPLACE_OBJECTS=1")
	id := []string{"-c", "user.email=talos@local", "-c", "user.name=talos-mergebase", "-c", "commit.gpgsign=false", "-c", "rerere.enabled=false"}
	_, code := wt.run(ctx, append(append([]string{}, id...), "merge", "--no-commit", "--no-ff", base)...)
	if code != 0 && code != 1 {
		return "", fmt.Errorf("merge attempt exited %d", code)
	}
	more, err := r.resolve(ctx, wt, base, rules, pr, want != nil, code == 1)
	if err != nil {
		return "", err
	}
	notes := append([]string{strings.Join(rules.union, ", ")}, more...)
	message := fmt.Sprintf("chore: merge %s into %s (mechanical union: %s)", r.base, branch, strings.Join(notes, "; "))
	if !wt.ok(ctx, append(append([]string{}, id...), "commit", "-q", "-m", message)...) {
		return "", errors.New("commit failed")
	}
	pushed, ok1 := wt.sha(ctx, "HEAD")
	if !ok1 {
		return "", errors.New("could not resolve the merge commit")
	}
	tree, ok2 := wt.sha(ctx, pushed+"^{tree}")
	if !ok2 {
		return "", errors.New("could not resolve the committed tree")
	}
	if want != nil && tree != want.tree {
		return "", errors.New("synced tree differs from the tested candidate prefix")
	}
	if !wt.ok(ctx, "merge-base", "--is-ancestor", head, pushed) || !wt.ok(ctx, "merge-base", "--is-ancestor", base, pushed) {
		return "", errors.New("the sync does not contain the head and base it started from")
	}
	// Only list-prs supplies explicit same-repository evidence across all
	// providers. A fork can use an existing branch name and even the same SHA.
	rep, err = r.call(ctx, nil, "list-prs")
	if err != nil {
		return "", err
	}
	var open []pull
	if rep.code != 0 || json.Unmarshal([]byte(rep.out), &open) != nil {
		return "", errors.New("cannot verify the open pull requests")
	}
	found := false
	for _, p := range open {
		if p.Number != pr {
			continue
		}
		if found || p.Fork == nil || *p.Fork || p.Branch != branch || p.Base != r.base ||
			p.Head != "" && p.Head != head || p.Tip != "" && p.Tip != base ||
			len(p.ForkSource) != 0 && string(p.ForkSource) != "null" {
			return "", errors.New("cross-repository or changed pull request")
		}
		found = true
	}
	if !found {
		return "", errors.New("pull request is no longer open on this base")
	}
	current, ok, err := r.head(ctx, pr)
	if err != nil {
		return "", err
	}
	if !ok || current != head {
		return "", errors.New("pull request head changed before push")
	}
	if tip, ok := r.git.remoteSHA(ctx, r.base); !ok || tip != base {
		return "", errors.New("base changed before push")
	}
	if !wt.ok(ctx, "push", "-q", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease=refs/heads/"+branch+":"+head, "origin", pushed+":refs/heads/"+branch) {
		// A push whose answer was lost may have landed: only origin can say.
		if at, ok := r.git.remoteSHA(ctx, branch); !ok || at != pushed {
			return "", errors.New("push failed")
		}
	}
	return pushed, nil
}

// resolve settles the conflicts of the merge in wt. queueOrder keeps the base's
// side first, the order in which the candidate applied the member.
func (r *runner) resolve(ctx context.Context, wt gitRepo, base string, rules mergeRules, pr int, queueOrder, conflicted bool) ([]string, error) {
	const (
		doc       = "docs/reference.md"
		generator = "tests/gen-config-table.py"
	)
	var out []byte
	if conflicted {
		var code int
		out, code = wt.raw(ctx, nil, "ls-files", "--unmerged", "-z")
		if code != 0 {
			return nil, errors.New("the unmerged entries cannot be read")
		}
	}
	stages := map[string]map[string]string{}
	modes := map[string]string{}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, path, _ := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if len(f) != 3 || path == "" || !isSHA(f[1]) || len(f[2]) != 1 || f[2] < "1" || f[2] > "3" {
			return nil, errors.New("an unmerged entry cannot be read")
		}
		if f[0] != "100644" && f[0] != "100755" || modes[path] != "" && modes[path] != f[0] {
			return nil, fmt.Errorf("%s is not a regular file with a consistent mode, %w", path, errNotMechanical)
		}
		modes[path] = f[0]
		if stages[path] == nil {
			stages[path] = map[string]string{}
		}
		stages[path][f[2]] = f[1]
	}
	if conflicted && len(stages) == 0 {
		return nil, errors.New("merge failed without unmerged index entries")
	}
	paths := make([]string, 0, len(stages))
	for p := range stages {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	plan := map[string]string{}
	for _, p := range paths {
		switch {
		case matchesAny(strings.ToLower(p), rules.forbidden):
			return nil, fmt.Errorf("%s is blocked by merge.forbidden_files, %w", p, errNotMechanical)
		case p == doc:
			// Never delegate a table conflict to a project generator or a
			// blind union, even when a broad output glob includes it.
			plan[p] = "table"
		case matchesAny(p, rules.union):
			plan[p] = "union"
		case stages[p]["2"] == "" || stages[p]["3"] == "":
			return nil, fmt.Errorf("%s deleted on one side, %w", p, errNotMechanical)
		case matchesAny(p, rules.generated):
			plan[p] = "generated"
		case p == "tests/timings.txt":
			plan[p] = "timings"
		default:
			return nil, fmt.Errorf("%s is not covered by merge.union_paths, %w", p, errNotMechanical)
		}
	}
	blob := func(oid string) ([]byte, error) {
		if oid == "" {
			return nil, nil // add/add has no ancestor, and a union takes a missing side
		}
		text, code := wt.raw(ctx, nil, "cat-file", "blob", oid)
		if code != 0 {
			return nil, fmt.Errorf("could not read merge stage %s", oid)
		}
		return text, nil
	}
	// Read stage zero, not the checkout: a symlink, filter, unresolved input
	// or missing stage must never supply data for the table.
	indexFile := func(path string) (mode, id string, err error) {
		row, code := wt.run(ctx, "ls-files", "--stage", "--", path)
		if code != 0 {
			return "", "", fmt.Errorf("cannot read %s from the index", path)
		}
		if row == "" {
			return "", "", nil
		}
		f := strings.Fields(row)
		if len(f) != 4 || f[3] != path || f[2] != "0" || !isSHA(f[1]) || f[0] != "100644" && f[0] != "100755" {
			return "", "", fmt.Errorf("%s is not a regular merged file, %w", path, errNotMechanical)
		}
		return f[0], f[1], nil
	}
	// The table comes from the merged index: internal/config/defaults.tsv, or
	// the shell script of a tree from before the table left it. A conflict in
	// either, both at once, or neither leaves the merge to a person.
	tableInputs := func() (mergetable.Defaults, error) {
		none := mergetable.Defaults{}
		if stages[generator] != nil {
			return none, fmt.Errorf("conflicted config table inputs, %w", errNotMechanical)
		}
		for _, name := range mergetable.DefaultsFiles {
			if stages[name] != nil {
				return none, fmt.Errorf("conflicted config table inputs, %w", errNotMechanical)
			}
		}
		_, id, err := indexFile(generator)
		if err != nil {
			return none, err
		}
		row, code := wt.run(ctx, "ls-tree", base, "--", generator)
		f := strings.Fields(row)
		if code != 0 || len(f) != 4 || f[3] != generator || f[1] != "blob" || f[2] != id || f[0] != "100644" && f[0] != "100755" {
			return none, fmt.Errorf("missing or changed %s, %w", generator, errNotMechanical)
		}
		var found mergetable.Defaults
		for _, name := range mergetable.DefaultsFiles {
			_, id, err := indexFile(name)
			if err != nil {
				return none, err
			}
			if id == "" {
				continue
			}
			if found.File != "" {
				return none, fmt.Errorf("both %s and %s, %w", found.File, name, errNotMechanical)
			}
			text, err := blob(id)
			if err != nil {
				return none, err
			}
			found = mergetable.Defaults{File: name, Text: text}
		}
		if found.File == "" {
			return none, fmt.Errorf("missing %s, %w", mergetable.DefaultsFile, errNotMechanical)
		}
		return found, nil
	}
	// Write blobs directly into the index. In particular, never open a
	// worktree path for writing or let a clean filter rewrite a resolution.
	stage := func(path, mode string, text []byte) error {
		raw, code := wt.raw(ctx, text, "hash-object", "-w", "--stdin")
		id := strings.TrimSpace(string(raw))
		if code != 0 || !isSHA(id) || !wt.ok(ctx, "update-index", "--add", "--cacheinfo", mode+","+id+","+path) {
			return fmt.Errorf("cannot stage %s", path)
		}
		return nil
	}
	var notes []string
	generated := false
	for _, p := range paths {
		var sides [3][]byte // ancestor, ours (the branch), theirs (the base)
		for i := range sides {
			text, err := blob(stages[p][strconv.Itoa(i+1)])
			if err != nil {
				return nil, err
			}
			sides[i] = text
		}
		var merged []byte
		switch plan[p] {
		case "table":
			data, err := tableInputs()
			if err != nil {
				return nil, err
			}
			merged, err = mergetable.Merge(ctx, sides, data)
			if err != nil {
				return nil, fmt.Errorf("%s: %v, %w", p, err, errNotMechanical)
			}
			notes = append(notes, p+" config table regenerated")
		case "generated":
			merged, generated = sides[2], true
		case "timings":
			text, err := mergeTimings(sides[0], sides[1], sides[2])
			if err != nil {
				return nil, err
			}
			merged = text
			notes = append(notes, p+" by basename")
		default:
			first, second := sides[1], sides[2]
			if queueOrder {
				first, second = second, first
			}
			text, err := r.unionMerge(ctx, first, sides[0], second)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			if mergeMarkerRE.Match(text) {
				return nil, fmt.Errorf("%s still has conflict markers after union resolution", p)
			}
			merged = text
		}
		if err := stage(p, modes[p], merged); err != nil {
			return nil, err
		}
	}
	if generated {
		if matchesAny(doc, rules.generated) {
			// A second generated conflict must not let the command replace
			// or remove the table we would otherwise handle natively.
			_, id, err := indexFile(doc)
			if err != nil {
				return nil, err
			}
			text, err := blob(id)
			if err != nil {
				return nil, err
			}
			if bytes.Contains(text, []byte("<!-- config-table:")) {
				return nil, fmt.Errorf("%s overlaps merge.generated_paths, %w", doc, errNotMechanical)
			}
		}
		// Only a separately configured generation step needs the resolved
		// paths in the checkout. Git replaces entries instead of truncating
		// through an existing link.
		list := []byte(strings.Join(paths, "\x00") + "\x00")
		if _, code := wt.raw(ctx, list, "checkout-index", "--force", "-z", "--stdin"); code != 0 {
			return nil, errors.New("the resolved files cannot be checked out")
		}
		if err := r.regenerate(ctx, wt.dir, pr, false); err != nil {
			return nil, fmt.Errorf("%s, %w", err, errNotMechanical)
		}
		notes = append(notes, "generated files regenerated")
	}
	if conflicted && !wt.ok(ctx, "diff", "--quiet", "--diff-filter=U") {
		return nil, errors.New("unresolved conflicts remain after union resolution")
	}
	if plan[doc] == "table" && !generated {
		return notes, nil
	}
	// Even a clean text merge can leave the table out of date. If a separate
	// generator ran, re-read its final index and check provenance again.
	mode, id, err := indexFile(doc)
	if err != nil || id == "" {
		return notes, err
	}
	old, err := blob(id)
	if err != nil || !bytes.Contains(old, []byte("<!-- config-table:")) {
		return notes, err
	}
	data, err := tableInputs()
	if err != nil {
		return nil, err
	}
	text, err := mergetable.Refresh(old, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v, %w", doc, err, errNotMechanical)
	}
	if !bytes.Equal(old, text) {
		if matchesAny(doc, rules.forbidden) {
			return nil, fmt.Errorf("%s is blocked by merge.forbidden_files, %w", doc, errNotMechanical)
		}
		if err := stage(doc, mode, text); err != nil {
			return nil, err
		}
		notes = append(notes, doc+" config table regenerated")
	}
	return notes, nil
}

func (r *runner) unionMerge(ctx context.Context, first, ancestor, second []byte) ([]byte, error) {
	tmp, err := os.MkdirTemp(r.scratch, "union.")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	names := []string{"first", "ancestor", "second"}
	for i, text := range [][]byte{first, ancestor, second} {
		names[i] = filepath.Join(tmp, names[i])
		if err := os.WriteFile(names[i], text, 0o600); err != nil {
			return nil, err
		}
	}
	out, code := r.git.raw(ctx, nil, "merge-file", "--union", "-p", names[0], names[1], names[2])
	if code != 0 {
		return nil, errors.New("git merge-file --union failed")
	}
	return out, nil
}

var timingRE = regexp.MustCompile(`^([0-9]+) (\S+)$`)

// mergeTimings merges tests/timings.txt by test name: a deletion wins, and of two
// new timings the base branch's (theirs) stays.
func mergeTimings(ancestor, ours, theirs []byte) ([]byte, error) {
	load := func(text []byte) (comments []string, data map[string]string, err error) {
		data = map[string]string{}
		for _, l := range strings.Split(string(text), "\n") {
			switch {
			case strings.TrimSpace(l) == "":
			case strings.HasPrefix(l, "#"):
				comments = append(comments, l)
			default:
				g := timingRE.FindStringSubmatch(l)
				if g == nil {
					return nil, nil, fmt.Errorf("tests/timings.txt has a line that is not '<seconds> <test file>', %w", errNotMechanical)
				}
				data[g[2]] = g[1]
			}
		}
		return comments, data, nil
	}
	bc, b, err := load(ancestor)
	if err != nil {
		return nil, err
	}
	oc, o, err := load(ours)
	if err != nil {
		return nil, err
	}
	tc, t, err := load(theirs)
	if err != nil {
		return nil, err
	}
	same := func(x, y []string) bool { return strings.Join(x, "\n") == strings.Join(y, "\n") && len(x) == len(y) }
	comments := oc
	if same(oc, bc) {
		comments = tc
	} else if !same(tc, bc) {
		comments = append([]string{}, oc...)
		for _, c := range tc {
			if !contains(oc, c) {
				comments = append(comments, c)
			}
		}
	}
	names := map[string]bool{}
	for n := range o {
		names[n] = true
	}
	for n := range t {
		names[n] = true
	}
	order := make([]string, 0, len(names))
	for n := range names {
		order = append(order, n)
	}
	sort.Strings(order)
	var out strings.Builder
	for _, c := range comments {
		out.WriteString(c + "\n")
	}
	for _, n := range order {
		was, inBase := b[n]
		mine, inOurs := o[n]
		base, inTheirs := t[n]
		if inBase && (!inOurs || !inTheirs) {
			continue
		}
		value := base
		if inOurs && (!inTheirs || (inBase && base == was)) {
			value = mine
		}
		out.WriteString(value + " " + n + "\n")
	}
	return []byte(out.String()), nil
}

// ── links and names ─────────────────────────────────────────────────────────

var (
	webURLRE  = regexp.MustCompile(`^(https?)://(?:[^@/]*@)?([A-Za-z0-9.-]+(?::[0-9]+)?)/(.+)$`)
	sshURLRE  = regexp.MustCompile(`^(?:ssh://)?[A-Za-z0-9._-]+@([A-Za-z0-9.-]+)(?::[0-9]+/|[:/])(.+)$`)
	urlTailRE = regexp.MustCompile(`(\.git)?/*$`)
	urlPathRE = regexp.MustCompile(`^[A-Za-z0-9._~%/-]+$`)
)

// commitLink is the page listing a commit's checks, from origin's URL without any
// credential in it; "" for a remote with no web page of a known shape.
func commitLink(remote, provider, sha string) string {
	remote = strings.TrimSpace(remote)
	scheme, host, path := "https", "", ""
	if m := webURLRE.FindStringSubmatch(remote); m != nil {
		scheme, host, path = m[1], m[2], m[3]
	} else if m := sshURLRE.FindStringSubmatch(remote); m != nil {
		host, path = m[1], m[2]
	} else {
		return ""
	}
	path = path[:urlTailRE.FindStringIndex(path)[0]]
	tail := ""
	switch provider {
	case "github", "github-api":
		tail = "/commit/" + sha + "/checks"
	case "gitlab":
		tail = "/-/commit/" + sha + "/pipelines"
	case "azure":
		tail = "/commit/" + sha
	}
	if tail == "" || host == "ssh.dev.azure.com" || !urlPathRE.MatchString(path) {
		return ""
	}
	return scheme + "://" + host + "/" + path + tail
}

// repoSlug is the repository name events carry when none is configured.
func repoSlug(remote string) string {
	u := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(remote), ".git"), "/")
	if _, rest, found := strings.Cut(u, "://"); found {
		_, path, _ := strings.Cut(rest, "/")
		return path
	}
	if at := strings.Index(u, "@"); at >= 0 {
		if _, path, found := strings.Cut(u[at:], ":"); found {
			return path
		}
	}
	return ""
}
