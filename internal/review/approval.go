package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// GitRunner runs one local Git command from the repository root, as an argument
// list and never through a shell. exit is Git's own status. err is set only when
// Git gave none: it could not start, or it ran out of time.
type GitRunner interface {
	Git(ctx context.Context, args ...string) (stdout []byte, exit int, err error)
}

// LocalGit runs the git command of the host. Its zero value is not usable: get
// one from OpenGit.
type LocalGit struct {
	root    string
	env     []string
	timeout time.Duration
}

// OpenGit finds the repository root of dir. The approval check compares paths
// from there.
func OpenGit(ctx context.Context, dir string, env []string) (*LocalGit, error) {
	if env == nil {
		env = os.Environ()
	}
	g := &LocalGit{root: dir, env: append(env[:len(env):len(env)], "GIT_TERMINAL_PROMPT=0"), timeout: 30 * time.Second}
	out, exit, err := g.Git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root := strings.TrimRight(string(out), "\r\n")
	if exit != 0 || root == "" {
		return nil, fmt.Errorf("%s is not in a Git checkout", dir)
	}
	g.root = root
	return g, nil
}

// Git implements GitRunner.
func (g *LocalGit) Git(ctx context.Context, args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.root
	cmd.Env = g.env
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, 0, fmt.Errorf("git %s: %w", args[0], ctx.Err())
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() >= 0 {
		return out, exited.ExitCode(), nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, 0, nil
}

// Dispatch is the identity a stage was started with (TALOS_ROLE, TALOS_PR,
// TALOS_DISPATCH_ID, TALOS_DISPATCH_SHA, TALOS_RUN_STARTED and
// TALOS_RESULT_CONTEXT in v0.29.0). The zero value is a call by a person.
type Dispatch struct {
	Role          string
	PR            int
	ID            string
	Head          string
	Started       bool
	ResultContext string
}

func (d Dispatch) empty() bool {
	return d.Role == "" && d.PR == 0 && d.ID == "" && d.Head == "" && !d.Started
}

// Judgment is the snapshot a stage judged: when it started, the head it saw and
// the spec generation. The zero value is a call with no dispatch, which signs
// the live head.
type Judgment struct {
	Started int64
	Head    string
	Epoch   string
}

var receiptRE = regexp.MustCompile(`\A([0-9]+) ([0-9a-f]{40}) ([0-9][0-9-]{0,79})(?: ([0-9a-f]{32}))?\z`)

// LoadJudgment checks d against the one receipt its dispatch published under
// stateDir/stage-start. A superseding dispatch, a missing receipt or a stripped
// identity never turns the call into a manual approval.
func LoadJudgment(stateDir, verb string, pr int, role string, d Dispatch) (Judgment, error) {
	if (d.Role != "" && d.Role != role) || (d.PR != 0 && d.PR != pr) {
		return Judgment{}, refuse(1, "pipeline-vcs: %s: %s on PR #%d does not match the dispatched stage", verb, role, pr)
	}
	// A full docs stage commits before stamping. A read-only docs judgment signs
	// exactly the supplied head like any other reviewer.
	if role == "docs" && d.ResultContext == "" {
		return Judgment{}, nil
	}
	if stateDir == "" {
		if d.empty() {
			return Judgment{}, nil
		}
	} else {
		folder := filepath.Join(stateDir, "stage-start")
		name := filepath.Join(folder, role+"-pr"+strconv.Itoa(pr))
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) && d.empty() {
			return Judgment{}, nil
		}
		parent, parentErr := os.Lstat(folder)
		if err == nil && parentErr == nil && info.Mode().IsRegular() && parent.IsDir() {
			data, readErr := os.ReadFile(name)
			m := receiptRE.FindStringSubmatch(strings.TrimRight(string(data), "\n"))
			if readErr == nil && m != nil && m[3] == d.ID && m[2] == d.Head {
				if started, timeErr := strconv.ParseInt(m[1], 10, 64); timeErr == nil {
					return Judgment{Started: started, Head: m[2], Epoch: m[4]}, nil
				}
			}
		}
	}
	return Judgment{}, refuse(1, "pipeline-vcs: %s: missing or mismatched %s dispatch snapshot for PR #%d; dispatch again", verb, role, pr)
}

// Options is what a Gate needs from its driver. Client and Config are required.
type Options struct {
	Client Client
	Config Lookup
	// Git is the local clone that holds the pull request's commits and
	// origin/<base>. Without it an approval earned at another head is stale.
	Git GitRunner
	// Pulls answers the two GitHub reads no shared verb carries. Without it no
	// review role is ever waived.
	Pulls PullSource
	// ConsolidationOff says that the project itself sets
	// pipeline.consolidate_roles to false. A Lookup answers its default the same
	// way, so without it a false reads as unset and roles.independent_risk then
	// waives a review only under the complete risk policy.
	ConsolidationOff bool
	// ParallelCI answers whether CI runs in parallel with the final QA. Without
	// it, or on an error, a QA approval is refused.
	ParallelCI func(context.Context) (bool, error)
	// QueueCI answers the effective merge.queue_ci, "pr" or "candidate". Without
	// it the mode reads "pr".
	QueueCI func(context.Context) (string, error)
	// DocsPushed fails with the reason when the docs change of branch is not all
	// in head. Without it the check runs on Git.
	DocsPushed func(ctx context.Context, branch, head string) error
	// VerdictTemplate is the qa-verdict comment template, empty for v0.29.0's own.
	VerdictTemplate string
	// StateDir and Dispatch identify the calling stage for the verbs run through
	// Do. The typed methods take a Judgment instead.
	StateDir string
	Dispatch Dispatch
	// RetryDelay is the pause between reads after a CI re-run: zero is ten
	// seconds, a negative value is none.
	RetryDelay time.Duration
	// Warn receives the lines v0.29.0 prints on stderr for a verb run through Do.
	Warn func(line string)
}

// Gate is the approval layer above one provider. It holds no approval state:
// every answer is read again.
type Gate struct {
	opts   Options
	config settings

	mu    sync.Mutex
	login string
}

// NewGate checks the required options.
func NewGate(opts Options) (*Gate, error) {
	if opts.Client == nil || opts.Config == nil {
		return nil, errors.New("review: a gate needs a client and a config lookup")
	}
	return &Gate{opts: opts, config: settings{lookup: opts.Config}}, nil
}

func (g *Gate) do(ctx context.Context, verb string, args ...string) ([]byte, error) {
	return g.opts.Client.Do(ctx, verb, args, nil)
}

// Trust resolves whose markers count: markers.trusted_authors plus, unless
// markers.verify_authors is false, the authenticated login.
func (g *Gate) Trust(ctx context.Context) Trust {
	verify, valid := g.config.boolean("markers.verify_authors", true)
	t := Trust{Verify: verify || !valid, Authors: g.config.lines("markers.trusted_authors")}
	if !t.Verify {
		return t
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.login == "" {
		out, err := g.do(ctx, "current-user")
		if err != nil {
			switch exitCode(err) {
			case 1, 127:
				t.Identity = IdentityUnavailable
			case -1, 4, 7:
				t.Identity = IdentityFailed
			default:
				t.Identity = IdentityRefused
			}
			return t
		}
		first, _, _ := strings.Cut(string(out), "\n")
		switch first = strip(first); {
		case first == "":
			return t
		case !ValidLogin(first):
			t.Identity = IdentityRefused
			return t
		}
		g.login = first
	}
	t.Login, t.Identity = g.login, IdentityKnown
	return t
}

// Snapshot is one read of a pull request: labels and comments are judged
// against Head together, never read a second time for one answer.
type Snapshot struct {
	Head     string
	Base     string
	Labels   []string
	Comments []Comment
}

// Snapshot reads the pull request and its comments.
func (g *Gate) Snapshot(ctx context.Context, pr int) (Snapshot, error) {
	failed := func(err error) (Snapshot, error) {
		return Snapshot{}, refuse(1, "pipeline-vcs: check-approval-sha: could not fetch PR #%d data", pr).because(err)
	}
	n := strconv.Itoa(pr)
	out, err := g.do(ctx, "view-pr", n)
	if err != nil {
		return failed(err)
	}
	snap, err := parsePull(out)
	if err != nil {
		return failed(err)
	}
	if snap.Head == "" {
		if out, err = g.do(ctx, "pr-head", n); err != nil {
			return failed(err)
		}
		snap.Head = strip(string(out))
	}
	if out, err = g.do(ctx, "read-comments", n); err != nil {
		return failed(err)
	}
	if snap.Comments, err = ParseComments(out); err != nil {
		return failed(err)
	}
	return snap, nil
}

// parsePull reads view-pr as GitHub, GitLab and Azure DevOps answer it.
func parsePull(data []byte) (Snapshot, error) {
	doc, err := decodeObject(data)
	if err != nil {
		return Snapshot{}, err
	}
	object := func(key string) map[string]any {
		value, _ := doc[key].(map[string]any)
		return value
	}
	snap := Snapshot{Head: textOf(doc, "headRefOid"), Base: textOf(doc, "baseRefName")}
	for _, head := range []string{
		textOf(doc, "sha"), textOf(object("diff_refs"), "head_sha"), textOf(object("lastMergeSourceCommit"), "commitId"),
	} {
		if snap.Head == "" {
			snap.Head = strings.ToLower(head)
		}
	}
	for _, base := range []string{
		textOf(doc, "target_branch"), strings.TrimPrefix(textOf(doc, "targetRefName"), "refs/heads/"),
	} {
		if snap.Base == "" {
			snap.Base = base
		}
	}
	snap.Head, snap.Base = strip(snap.Head), strip(snap.Base)
	if snap.Labels, err = labelNames(doc); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// labelNames reads the labels of a pull request or issue. An answer with no
// label field is unreadable, not a pull request with no labels.
func labelNames(doc map[string]any) ([]string, error) {
	raw, ok := doc["labels"]
	if !ok {
		return nil, errors.New("the answer carries no labels")
	}
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("the labels are not a list")
	}
	var names []string
	for _, item := range list {
		name, isText := item.(string)
		if object, isObject := item.(map[string]any); isObject {
			name, isText = object["name"].(string)
		}
		if !isText || name == "" || strings.ContainsAny(name, "\r\n") {
			return nil, errors.New("a label has no usable name")
		}
		names = append(names, name)
	}
	return names, nil
}

// StaleApproval is an approval label whose judgment does not cover the head. SHA
// is the commit the approval was earned at, empty when its marker is unusable.
type StaleApproval struct {
	Role   string
	Label  string
	Reason string
	SHA    string
}

// CheckOptions are the flags of check-approval-sha.
type CheckOptions struct {
	// Head judges the labels against this commit instead of the live head.
	Head string
	// ActiveOnly checks the labels of active stages only.
	ActiveOnly bool
	// RequireRoles also fails when a required role has no label. It implies
	// ActiveOnly.
	RequireRoles bool
	// RequireCI first requires green required checks.
	RequireCI bool
	// StaleList prints one `stale role=` line per stale label.
	StaleList bool
}

// ApprovalCheck is one answer of check-approval-sha.
type ApprovalCheck struct {
	Head string
	// Current is the only pass: every label that was checked covers the head and,
	// with RequireRoles, no required one is absent. A pull request with no
	// approval labels exits 0 without RequireRoles and is not Current.
	Current bool
	Stale   []StaleApproval
	Missing []Approval
	Code    int
	Stdout  []string
	Stderr  []string
}

const allCurrent = "check-approval-sha: all approval labels are current"

// CheckApproval judges the approval labels of a pull request against its head.
// A stale or missing approval is an answer with Code 1. An error is a read that
// could not be made, or a usage error: never a pass.
func (g *Gate) CheckApproval(ctx context.Context, pr int, opts CheckOptions) (ApprovalCheck, error) {
	if opts.Head != "" && !shaRE.MatchString(opts.Head) {
		return ApprovalCheck{}, refuse(1, "pipeline-vcs: check-approval-sha: --head needs a 40-hex commit sha")
	}
	if opts.RequireCI {
		if kind, names := g.readCI(ctx, pr, -1); kind != ciGreen {
			line := "check-approval-sha: ci: " + kind + colonNames(names)
			return ApprovalCheck{Code: 1, Stderr: []string{line}}, nil
		}
	}
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return ApprovalCheck{}, err
	}
	if opts.Head != "" {
		snap.Head = opts.Head
	}
	var active []string
	scoped := opts.ActiveOnly || opts.RequireRoles
	if scoped {
		if !shaRE.MatchString(snap.Head) {
			return ApprovalCheck{}, refuse(1, "pipeline-vcs: check-approval-sha: invalid approval snapshot")
		}
		if active, err = g.ActiveApprovals(ctx, pr, snap.Labels, true); err != nil {
			return ApprovalCheck{}, err
		}
	}
	check, err := g.checkSnapshot(ctx, snap, active, scoped, opts.StaleList)
	if err != nil || !opts.RequireRoles || check.Code != 0 {
		return check, err
	}
	// The pass line and the "no labels" line of the first half are not the answer.
	check.Stdout, check.Current = nil, false
	skipped := []string{}
	if decision, err := g.RequiredRoles(ctx, pr, active); err == nil && decision.usable(snap.Head) {
		skipped = decision.Skipped
	}
	for _, a := range Approvals() {
		if !contains(active, a.Role) || contains(skipped, a.Role) || contains(snap.Labels, a.Label) {
			continue
		}
		check.Missing = append(check.Missing, a)
		check.Stdout = append(check.Stdout, "missing role="+a.Role+" label="+a.Label)
		check.Stderr = append(check.Stderr, "pipeline-vcs: check-approval-sha: MISSING "+a.Label+" ("+a.Role+")")
	}
	if len(check.Missing) > 0 {
		check.Code = 1
		return check, nil
	}
	check.Current = true
	check.Stdout = []string{allCurrent}
	return check, nil
}

// checkSnapshot is the marker and waiver comparison over one snapshot.
func (g *Gate) checkSnapshot(ctx context.Context, snap Snapshot, active []string, scoped, staleList bool) (ApprovalCheck, error) {
	check := ApprovalCheck{Head: snap.Head}
	reader, err := newMarkerReader(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return check, err
	}
	var present []Approval
	for _, a := range Approvals() {
		if contains(snap.Labels, a.Label) && (!scoped || contains(active, a.Role)) {
			present = append(present, a)
		}
	}
	marked := 0
	for _, c := range snap.Comments {
		if strings.Contains(c.Body, "talos:approval sha=") {
			marked++
		}
	}
	if len(present) == 0 {
		line := "check-approval-sha: no approval labels present"
		if scoped {
			line = "check-approval-sha: no active approval labels present"
		} else if marked > 0 {
			line += fmt.Sprintf(" (but %d approval marker(s) found in comments - did a stage post a marker without applying its label?)", marked)
		}
		check.Stdout, check.Stderr = []string{line}, reader.stderr
		return check, nil
	}
	type claim struct {
		Approval
		sha    string
		reason string
	}
	var claims []claim
	for _, a := range present {
		c := claim{Approval: a}
		c.sha, _ = reader.find(a.Role, false)
		switch {
		case c.sha == "" && reader.voided[a.Role]:
			c.reason = "the PR body changed after review findings at this head; " + a.Role + " reviews again (talos:rereview)"
		case c.sha == "":
			reader.stderr = append(reader.stderr, "pipeline-vcs: check-approval-sha: "+a.Label+" has no SHA marker — treating as stale")
			c.reason = "no SHA marker in PR comments"
			if marked > 0 {
				c.reason = "found talos:approval text but no valid marker -- expected <!-- talos:approval sha=<40-hex-lowercase> role=<role> --> as the last non-whitespace line"
			}
		case !shaRE.MatchString(c.sha):
			// An abbreviated SHA can expand to a real but wrong commit.
			c.reason = "marker SHA '" + c.sha + "' is not a valid 40-character commit SHA — the " + a.Role +
				" stage must obtain the SHA via talos vcs pr-head <PR>, not git rev-parse HEAD (which returns whatever commit is checked out locally)"
			c.sha = ""
		}
		claims = append(claims, c)
	}
	reader.finish()
	check.Stdout, check.Stderr = reader.stdout, reader.stderr
	policy, notes, err := g.waivers()
	if err != nil {
		return check, err
	}
	check.Stderr = append(check.Stderr, notes...)
	if snap.Head == "" {
		return check, refuse(1, "pipeline-vcs: check-approval-sha: could not resolve head SHA")
	}
	delta := &deltaReader{git: g.opts.Git, base: snap.Base, head: snap.Head, own: map[string]ownFiles{}}
	for _, c := range claims {
		stale := StaleApproval{Role: c.Role, Label: c.Label, Reason: c.reason, SHA: c.sha}
		if c.reason == "" {
			if c.sha == snap.Head {
				continue
			}
			var usable bool
			if stale.Reason, usable = delta.judge(ctx, c.Role, c.sha, policy); stale.Reason == "" {
				continue
			}
			if !usable {
				stale.SHA = ""
			}
		}
		check.Stale = append(check.Stale, stale)
	}
	for _, s := range check.Stale {
		check.Code = 1
		check.Stderr = append(check.Stderr, "pipeline-vcs: check-approval-sha: STALE "+s.Label+" ("+s.Role+"): "+s.Reason)
		if staleList {
			line := "stale role=" + s.Role + " label=" + s.Label
			if s.SHA != "" {
				line += " sha=" + s.SHA
			}
			check.Stdout = append(check.Stdout, line)
		}
	}
	if check.Code == 0 {
		check.Current = true
		check.Stdout = append(check.Stdout, allCurrent)
	}
	return check, nil
}

// EvidenceList says for each approval role whether its label is present, lost or
// missing at head, empty for the live head.
func (g *Gate) EvidenceList(ctx context.Context, pr int, head string) ([]Evidence, []string, error) {
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return nil, nil, err
	}
	if head != "" {
		snap.Head = head
	}
	if !shaRE.MatchString(snap.Head) {
		return nil, nil, refuse(1, "pipeline-vcs: check-approval-sha: no head SHA for the evidence read")
	}
	reader, err := newMarkerReader(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return nil, nil, err
	}
	rows := reader.evidence(snap.Head, snap.Labels)
	reader.finish()
	return rows, append(reader.stdout, reader.stderr...), nil
}

// VerdictList says for each approval role what its newest trusted verdict is,
// an approval or findings, and at which commit. No label is read.
func (g *Gate) VerdictList(ctx context.Context, pr int) ([]Verdict, []string, error) {
	comments, err := g.comments(ctx, pr)
	if err != nil {
		return nil, nil, refuse(1, "pipeline-vcs: check-approval-sha: could not fetch PR #%d data", pr).because(err)
	}
	reader, err := newMarkerReader(comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return nil, nil, err
	}
	rows := reader.verdicts()
	reader.finish()
	return rows, append(reader.stdout, reader.stderr...), nil
}

func (g *Gate) comments(ctx context.Context, pr int) ([]Comment, error) {
	out, err := g.do(ctx, "read-comments", strconv.Itoa(pr))
	if err != nil {
		return nil, err
	}
	return ParseComments(out)
}

// StampedRoles lists the roles with a whole approval marker at the live head.
func (g *Gate) StampedRoles(ctx context.Context, pr int) ([]string, error) {
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return nil, err
	}
	if snap.Head == "" {
		return nil, refuse(1, "pipeline-vcs: label-pr: could not resolve head SHA")
	}
	gate, err := newJudgments(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return nil, err
	}
	return stampedRoles(snap.Comments, snap.Head, gate), nil
}

// waiverPolicy says which changed files leave an approval standing.
type waiverPolicy struct {
	entries []string
	guides  map[string]bool
}

var (
	defaultWaivers      = []string{"*.md", "docs/**", "CHANGELOG.md", "*.example"}
	nonwaivablePrefixes = []string{"scripts/", "tests/", "agents/", "skills/", "templates/prompts/"}
	nonwaivableFolders  = []string{
		".claude/agents/", ".claude/skills/", ".claude/commands/", ".claude/talos/", ".claude/rules/", ".claude/oracles/",
		".agents/", ".agent/", ".gemini/", ".pi/", ".codex/",
	}
	nonwaivableFiles = []string{
		"talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json", ".claude-pipeline.yaml",
		".claude-pipeline.json", "pipeline.yaml", "pipeline.json",
	}
	nonwaivableNames = []string{
		"agents.md", "claude.md", "gemini.md", "agents.override.md", "claude.local.md", "review.md", "verify.md",
	}
	waiverCanaries = []string{
		"scripts/core.sh", "scripts/pipeline-vcs.sh", "sub/dir/scripts/x.sh", "tests/test-vcs.sh", "tests/run-tests.sh",
		"sub/dir/tests/y.sh", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json", ".claude-pipeline.yaml",
		".claude-pipeline.json", "pipeline.yaml", "pipeline.json", "src/arbitrary.js", "lib/main.py", "cmd/server.go",
		"sub/dir/arbitrary.js",
	}
)

func (g *Gate) waivers() (waiverPolicy, []string, error) {
	policy := waiverPolicy{entries: g.config.lines("merge.approval_waiver_paths"), guides: map[string]bool{}}
	if len(policy.entries) == 0 {
		policy.entries = defaultWaivers
	}
	for _, guide := range []string{g.config.text("review.guide", "REVIEW.md"), g.config.text("verify.guide", "VERIFY.md")} {
		if guide = foldCase(strip(guide)); guide != "" {
			policy.guides[guide] = true
		}
	}
	var broad, notes []string
	for _, entry := range policy.entries {
		for _, canary := range waiverCanaries {
			if fnmatch(path.Base(canary), entry) || fnmatch(canary, entry) {
				broad = append(broad, "pipeline-vcs: ERROR: merge.approval_waiver_paths entry '"+entry+"' would waive '"+canary+
					"' — rejected (catch-all or covers non-waivable paths)")
				break
			}
		}
		if policy.protected(entry) {
			notes = append(notes, "pipeline-vcs: check-approval-sha: note: merge.approval_waiver_paths entry '"+entry+
				"' ignored for agent-instruction paths")
		}
	}
	if len(broad) > 0 {
		return policy, nil, refuse(1, "%s", strings.Join(broad, "\n"))
	}
	return policy, notes, nil
}

// protected files are code, tests, agent instructions, guides and pipeline
// config. They are checked before the config, which can never waive them.
func (w waiverPolicy) protected(file string) bool {
	low := foldCase(file)
	for _, prefix := range nonwaivablePrefixes {
		if low == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(low, prefix) {
			return true
		}
	}
	for _, folder := range nonwaivableFolders {
		if strings.Contains("/"+low+"/", "/"+folder) {
			return true
		}
	}
	return contains(nonwaivableFiles, low) || w.guides[low] || contains(nonwaivableNames, baseName(low))
}

func (w waiverPolicy) waives(file string) bool {
	for _, entry := range w.entries {
		if fnmatch(baseName(file), entry) || fnmatch(file, entry) {
			return true
		}
	}
	return false
}

func baseName(file string) string { return file[strings.LastIndexByte(file, '/')+1:] }

type ownFiles struct {
	files map[string]bool
	ok    bool
}

// deltaReader decides from local Git what changed under an approval between the
// commit it was earned at and the head. Every Git failure keeps it stale.
type deltaReader struct {
	git  GitRunner
	base string
	head string
	own  map[string]ownFiles
}

func (d *deltaReader) run(ctx context.Context, accept int, args ...string) ([]byte, error) {
	if d.git == nil {
		return nil, errors.New("no local Git checkout")
	}
	out, exit, err := d.git.Git(ctx, args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 && exit != accept {
		return nil, fmt.Errorf("git %s failed", args[0])
	}
	return out, nil
}

func (d *deltaReader) line(ctx context.Context, args ...string) (string, error) {
	out, err := d.run(ctx, 0, args...)
	return strip(string(out)), err
}

func nulList(out []byte) []string {
	var items []string
	for _, item := range strings.Split(string(out), "\x00") {
		if item != "" {
			items = append(items, item)
		}
	}
	return items
}

// ownAt is the set of files the pull request itself changes at rev.
func (d *deltaReader) ownAt(ctx context.Context, rev string) ownFiles {
	if known, ok := d.own[rev]; ok {
		return known
	}
	own := ownFiles{files: map[string]bool{}}
	out, err := d.run(ctx, 0, "diff", "--name-only", "-z", "--no-renames", "origin/"+d.base+"..."+rev)
	if err == nil && utf8.Valid(out) {
		own.ok = true
		for _, file := range nulList(out) {
			own.files[file] = true
		}
	}
	d.own[rev] = own
	return own
}

// baseMoved is the files the base changed between the base commit the marker
// holds and the one the head holds: a conflict resolved by keeping the marker's
// copy drops the base's edit without touching the file.
func (d *deltaReader) baseMoved(ctx context.Context, sha string) ([]string, error) {
	before, err := d.line(ctx, "merge-base", "origin/"+d.base, sha)
	if err != nil {
		return nil, err
	}
	after, err := d.line(ctx, "merge-base", "origin/"+d.base, d.head)
	if err != nil {
		return nil, err
	}
	if before == "" || after == "" {
		return nil, errors.New("no merge base")
	}
	if before == after {
		return nil, nil
	}
	out, err := d.run(ctx, 0, "diff", "--name-only", "-z", "--no-renames", before, after)
	return nulList(out), err
}

// onlyBaseChanged: the file at the head is the file of a clean merge of the
// marker with the base commit the head already contains. A file that conflicts in
// that merge has no clean result, so it stays changed.
func (d *deltaReader) onlyBaseChanged(ctx context.Context, file, sha string) bool {
	base, err := d.line(ctx, "merge-base", "origin/"+d.base, d.head)
	if err != nil || base == "" {
		return false
	}
	// merge-tree exits 1 when any path conflicts, and still writes the tree.
	out, err := d.run(ctx, 1, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", sha, base)
	if err != nil {
		return false
	}
	rows := nulList(out)
	if len(rows) == 0 || contains(rows[1:], file) {
		return false
	}
	want, err := d.run(ctx, 0, "ls-tree", "-z", rows[0], "--", file)
	if err != nil {
		return false
	}
	got, err := d.run(ctx, 0, "ls-tree", "-z", d.head, "--", file)
	return err == nil && len(want) > 0 && bytes.Equal(want, got)
}

// judge gives the reason an approval earned at sha is stale at the head, or none
// when every file changed since is waived. usable is false when sha names no
// commit here, so nothing can be compared from it.
func (d *deltaReader) judge(ctx context.Context, role, sha string, policy waiverPolicy) (reason string, usable bool) {
	if d.git == nil {
		return "git diff failed: no local Git checkout", true
	}
	_, exit, err := d.git.Git(ctx, "cat-file", "-e", sha+"^{commit}")
	if err != nil {
		return "git diff failed: " + err.Error(), true
	}
	if exit != 0 {
		return "marker SHA " + sha + " does not exist in this repository -- the " + role +
			" stage posted an invalid SHA; it must re-run and re-post its marker using a SHA read from git, not reconstructed", false
	}
	own := map[string]bool{}
	var moved []string
	if d.base != "" {
		head := d.ownAt(ctx, d.head)
		if !head.ok {
			return "cannot list the files the PR changes against origin/" + d.base, true
		}
		marker := d.ownAt(ctx, sha)
		if !marker.ok {
			return "cannot list the files the PR changed at " + sha + " against origin/" + d.base, true
		}
		for file := range head.files {
			own[file] = true
		}
		for file := range marker.files {
			own[file] = true
		}
		if moved, err = d.baseMoved(ctx, sha); err != nil {
			// Every own file is a candidate then, and each is judged by itself.
			moved = nil
			for file := range own {
				moved = append(moved, file)
			}
		}
	}
	out, err := d.run(ctx, 0, "diff", "--name-only", "-z", "--no-renames", sha+".."+d.head)
	if err == nil && !utf8.Valid(out) {
		err = errors.New("a changed path is not UTF-8")
	}
	if err != nil {
		return "git diff failed: " + err.Error(), true
	}
	changed := nulList(out)
	if d.base != "" {
		since := map[string]bool{}
		for _, file := range changed {
			since[file] = true
		}
		sort.Strings(moved)
		candidates := changed
		for _, file := range moved {
			if !since[file] {
				since[file] = true
				candidates = append(candidates, file)
			}
		}
		changed = nil
		for _, file := range candidates {
			if own[file] && !d.onlyBaseChanged(ctx, file, sha) {
				changed = append(changed, file)
			}
		}
	}
	var blocked []string
	for _, file := range changed {
		if policy.protected(file) {
			blocked = append(blocked, file)
		}
	}
	if len(blocked) == 0 {
		for _, file := range changed {
			if !policy.waives(file) {
				blocked = append(blocked, file)
			}
		}
	}
	if len(blocked) == 0 {
		return "", true
	}
	if len(blocked) > 5 {
		blocked = blocked[:5]
	}
	return "non-waivable files changed since " + sha + ": " + strings.Join(blocked, ", "), true
}

const (
	ciGreen   = "green"
	ciPending = "pending"
	ciFailed  = "failed"
	ciMissing = "missing"
)

func colonNames(names string) string {
	if names == "" {
		return ""
	}
	return ": " + names
}

// readCI is one read of the required checks at the head. A negative wait polls
// nothing. names are the check names, comma-separated.
func (g *Gate) readCI(ctx context.Context, pr, wait int) (kind, names string) {
	args := []string{strconv.Itoa(pr)}
	if wait >= 0 {
		args = append(args, "--wait", strconv.Itoa(wait))
	}
	out, err := g.do(ctx, "pr-checks-required", args...)
	if err == nil {
		return ciGreen, ""
	}
	last := func(prefix string) (string, bool) {
		value, found := "", false
		for _, line := range strings.Split(string(out)+"\n"+err.Error(), "\n") {
			if i := strings.Index(line, prefix); i >= 0 {
				value, found = strip(line[i+len(prefix):]), true
			}
		}
		return value, found
	}
	switch exitCode(err) {
	case 2:
		names, _ = last("pr-checks-required: pending or missing: ")
		return ciPending, names
	case 1:
		if names, found := last("pr-checks-required: failed: "); found {
			return ciFailed, names
		}
	}
	return ciMissing, ""
}

func (g *Gate) ciWait() int {
	wait := g.config.number("verify.ci_wait_s", 900)
	if wait > 3600 {
		return 3600
	}
	return wait
}

func (g *Gate) pause(ctx context.Context) error {
	delay := g.opts.RetryDelay
	if delay == 0 {
		delay = 10 * time.Second
	}
	if delay < 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// qaNeedsGreenCI is the CI gate of a QA approval in parallel mode. Checks that
// failed by known flakes alone, on a head never re-run before, get one re-run.
func (g *Gate) qaNeedsGreenCI(ctx context.Context, pr int, sha string) error {
	kind, names := g.readCI(ctx, pr, -1)
	flakes := g.config.lines("ci.known_flakes")
	known := kind == ciFailed && names != "" && len(flakes) > 0
	for _, name := range strings.Split(names, ", ") {
		known = known && contains(flakes, name)
	}
	if known {
		marker := "<!-- talos:ci-rerun " + sha + " -->"
		comments, err := g.comments(ctx, pr)
		reruns := 0
		for _, c := range comments {
			if lastLine(c.Body) == marker {
				reruns++
			}
		}
		n := strconv.Itoa(pr)
		if err == nil && reruns == 0 {
			if _, err = g.do(ctx, "rerun-ci", n); err == nil {
				body := "CI re-run 1 of 2 for this head (a known flake).\n" + marker + "\n"
				if _, err = g.opts.Client.Do(ctx, "comment-pr", []string{n, "--body-file", "-"}, []byte(body)); err != nil {
					return refuse(1, "pipeline-vcs: post-approval: the CI re-run marker could not be posted for PR #%d; not re-running again", pr).because(err)
				}
				// A read right after the re-run can still show the old red check.
				for try := 1; try <= 3; try++ {
					if kind, names = g.readCI(ctx, pr, g.ciWait()); kind != ciFailed {
						break
					}
					if try < 3 {
						if err = g.pause(ctx); err != nil {
							return refuse(1, "post-approval: qa refused: required CI %s%s", kind, colonNames(names)).because(err)
						}
					}
				}
			}
		}
	}
	if kind == ciGreen {
		return nil
	}
	return refuse(1, "post-approval: qa refused: required CI %s%s", kind, colonNames(names))
}

// ApprovalRequest is one post-approval call. The caller's own gate authorizes
// it; the Gate checks what it stamps.
type ApprovalRequest struct {
	PR   int
	Role string
	// Issue is the issue a cleared QA block is lifted from, 0 for none.
	Issue int
	// Body is the review or verdict text, required for reviewer and security.
	Body []byte
	// BodyModified is the time of the file Body came from. Zero for a body that
	// was piped in, which is fresh by construction.
	BodyModified time.Time
	// RecoverOnly applies the label again when the exact marker stands at the live
	// head. It posts nothing.
	RecoverOnly bool
	DryRun      bool
	Judgment    Judgment
}

// PostResult says what a posting verb did.
type PostResult struct {
	Head string
	// Posted is true when a comment was written, false when it was there already.
	Posted bool
	// Stamped is true when the verb's own check read the approval back as current.
	Stamped bool
	// StaleElsewhere are other roles whose approvals are stale.
	StaleElsewhere []string
	Line           string
	Notes          []string
}

func supportsPosting(provider string) bool {
	return provider == "github" || provider == "github-api" || provider == "azure" || provider == "gitlab"
}

// judgedHead reads the live head and holds it to the dispatch's.
func (g *Gate) judgedHead(ctx context.Context, verb string, pr int, judged Judgment) (string, error) {
	out, err := g.do(ctx, "pr-head", strconv.Itoa(pr))
	if err != nil {
		return "", refuse(1, "pipeline-vcs: %s: could not resolve head SHA for PR #%d", verb, pr).because(err)
	}
	live := strings.TrimRight(string(out), "\n")
	if !shaRE.MatchString(live) {
		return "", refuse(1, "pipeline-vcs: %s: invalid SHA from pr-head: SHA must be 40 hex chars, got %d: '%s'", verb, len(live), live)
	}
	if judged.Head != "" && live != judged.Head {
		return "", refuse(1, "pipeline-vcs: %s: PR #%d head moved since dispatch (%s -> %s); dispatch again", verb, pr, judged.Head, live)
	}
	return live, nil
}

// PostDocsSkip stamps the automatic docs decision, not a stage result. Only
// this call uses the checkout's skip-specific publication check. A provider
// verb or an inherited environment flag cannot change the ordinary guard.
func (g *Gate) PostDocsSkip(ctx context.Context, pr, issue int, head string, summary []byte, check func(context.Context, string, string) error) (PostResult, error) {
	judged, err := LoadJudgment(g.opts.StateDir, "post-approval", pr, "docs", g.opts.Dispatch)
	if err != nil {
		return PostResult{}, err
	}
	if !shaRE.MatchString(head) || judged.Head != "" && judged.Head != head {
		return PostResult{}, refuse(1, "post-approval: docs refused: missing or mismatched head")
	}
	judged.Head = head
	opts := g.opts
	opts.DocsPushed = check
	skip := Gate{opts: opts, config: g.config}
	return skip.PostApproval(ctx, ApprovalRequest{PR: pr, Issue: issue, Role: "docs", Body: summary, Judgment: judged})
}

// PostApproval stamps one role's approval at the head it judged: the marker
// comment first, then the label, then a fresh check that reads the stamp back.
// The commit always comes from the pull request, never from the caller. A repeat
// at the same head posts nothing and applies the label again. RecoverOnly with
// no marker at the head is an error with status 3.
func (g *Gate) PostApproval(ctx context.Context, req ApprovalRequest) (PostResult, error) {
	var res PostResult
	if provider := g.config.provider(); !supportsPosting(provider) {
		return res, refuse(1, "pipeline-vcs: post-approval: not implemented for provider '%s'", provider)
	}
	if req.PR <= 0 {
		return res, refuse(1, "pipeline-vcs: post-approval: missing PR number")
	}
	if req.Role == "" {
		return res, refuse(1, "pipeline-vcs: post-approval: missing role (valid: %s)", validRoles)
	}
	label := labelOf(req.Role)
	if label == "" {
		return res, refuse(1, "pipeline-vcs: post-approval: unknown role '%s' (valid: %s)", req.Role, validRoles)
	}
	// Recovery can only restore an existing marker at the live head.
	judged, body := req.Judgment, req.Body
	if req.RecoverOnly {
		judged = Judgment{}
	}
	if !req.RecoverOnly && (req.Role == "reviewer" || req.Role == "security") {
		if body == nil {
			return res, refuse(1, "pipeline-vcs: post-approval: %s approval requires --body-file with the review text", req.Role)
		}
		if strip(string(body)) == "" {
			return res, refuse(1, "pipeline-vcs: post-approval: the body is empty; the %s review text is required", req.Role)
		}
		if judged.Started > 0 && !req.BodyModified.IsZero() && req.BodyModified.Unix() < judged.Started {
			return res, refuse(1, "pipeline-vcs: post-approval: the body is stale (older than this %s stage's start); write a fresh review for this PR", req.Role)
		}
	}
	if req.Role == "qa" && !req.RecoverOnly && body != nil {
		if moved, state := needsHuman(string(body), ""); state != qaNothingUnverified {
			if g.config.text("qa.unverifiable", "note") == "fail" {
				return res, refuse(1, "pipeline-vcs: post-approval: qa refused: qa.unverifiable is fail and the verdict names an unverified prose criterion; record the FAIL with post-verdict %d qa --fail", req.PR)
			}
			body = []byte(moved)
		}
	}
	if req.DryRun {
		res.Line = fmt.Sprintf("[dry-run] post-approval: would fetch head SHA for PR #%d, post marker role=%s, add label %s", req.PR, req.Role, label)
		return res, nil
	}
	sha, err := g.judgedHead(ctx, "post-approval", req.PR, judged)
	if err != nil {
		return res, err
	}
	res.Head = sha
	if !req.RecoverOnly && judged.Head != "" && isReviewRole(req.Role) {
		if field, reason := CoverageProblem(string(body), sha); field != "" {
			example := ""
			if slices.Contains(coverageNames, field) {
				example = "; e.g. " + field + "=src/a.go:12-30 checked"
			}
			return res, refuse(1, "talos: post-approval: Coverage %s: %s%s\n"+
				"talos: this is malformed review evidence, not an environment or sign-in fault: fix that field and run post-approval again, at most two more times; if it is still refused, end with BLOCKED: coverage: %s\n"+
				"talos: the approval body (--body-file -) needs exactly one line:\n%s\npipeline-vcs: post-approval: missing or stale review coverage", field, reason, example, field, CoverageFormat(sha))
		}
	}
	gated := !req.RecoverOnly && (req.Role == "qa" || req.Role == "docs")
	parallel := false
	if gated {
		if parallel, err = g.checksAllow(ctx, req.PR, req.Role, sha); err != nil {
			return res, err
		}
	}
	if gated && req.Role == "docs" {
		if err = g.docsArePushed(ctx, req.PR, sha); err != nil {
			return res, err
		}
	}
	comments, err := g.comments(ctx, req.PR)
	if err != nil {
		return res, refuse(1, "pipeline-vcs: post-approval: could not fetch PR #%d comments for duplicate check", req.PR).because(err)
	}
	trust, header := g.Trust(ctx), g.config.header()
	if gated {
		// Only "not ejected" lets the stamp through: an unjudged state refuses.
		switch queueEjection(comments, sha, trust) {
		case queueEjected:
			return res, refuse(1, "post-approval: %s refused: the merge queue ejected this head (talos:queue); push a fix first", req.Role)
		case queueUntrusted:
			return res, refuse(1, "post-approval: %s refused: cannot tell whether the merge queue ejected this head: the login lookup was refused and markers.trusted_authors is not set; set it or fix the token, then run again", req.Role)
		}
	}
	marker := approvalMarker(sha, req.Role)
	found, err := duplicateMarker(comments, marker, req.Role, req.RecoverOnly, judged.Epoch, trust, header)
	if err != nil {
		return res, err
	}
	action := "marker already present at " + sha + "; " + label + " label ensured"
	if found {
		res.Notes = append(res.Notes, "pipeline-vcs: post-approval: "+req.Role+" marker already exists at "+sha+"; not posting again")
	} else if req.RecoverOnly {
		return res, refuse(3, "pipeline-vcs: post-approval: --recover-only: no %s marker at %s; nothing posted, no label applied", req.Role, sha)
	} else {
		text := marker + "\n"
		if judged.Epoch != "" {
			text = "spec: judged=" + judged.Epoch + "\n" + text
		}
		if body != nil {
			text = string(body) + "\n" + text
		}
		if err = g.comment(ctx, req.PR, text); err != nil {
			return res, refuse(1, "pipeline-vcs: post-approval: comment-pr failed for PR #%d", req.PR).because(err)
		}
		res.Posted = true
		action = "marker posted and " + label + " label applied"
	}
	if _, err = g.do(ctx, "label-pr", strconv.Itoa(req.PR), "--add", label); err != nil {
		return res, refuse(1, "pipeline-vcs: post-approval: label-pr failed for PR #%d", req.PR).because(err)
	}
	if req.Role == "qa" {
		if err = g.clearQABlock(ctx, comments, sha, req.PR, req.Issue, trust); err != nil {
			return res, err
		}
	}
	return g.confirmStamp(ctx, res, req, action, parallel)
}

func (g *Gate) comment(ctx context.Context, pr int, body string) error {
	_, err := g.opts.Client.Do(ctx, "comment-pr", []string{strconv.Itoa(pr), "--body-file", "-"}, []byte(body))
	return err
}

// checksAllow is the CI part of a qa or docs approval. parallel is true when CI
// runs beside QA, so the approval needs green required checks at the head.
func (g *Gate) checksAllow(ctx context.Context, pr int, role, sha string) (parallel bool, err error) {
	if role == "qa" {
		if g.opts.ParallelCI == nil {
			return false, refuse(1, "pipeline-vcs: post-approval: qa refused: ci.parallel_with_qa could not be resolved")
		}
		if parallel, err = g.opts.ParallelCI(ctx); err != nil {
			return false, refuse(1, "pipeline-vcs: post-approval: qa refused: ci.parallel_with_qa could not be resolved").because(err)
		}
		if parallel {
			return true, g.qaNeedsGreenCI(ctx, pr, sha)
		}
	}
	judged := len(g.config.lines("merge.required_checks")) > 0
	if !judged && g.opts.QueueCI != nil {
		mode, modeErr := g.opts.QueueCI(ctx)
		judged = modeErr == nil && mode == "candidate"
	}
	if judged {
		if kind, names := g.readCI(ctx, pr, -1); kind == ciFailed {
			return false, refuse(1, "post-approval: %s refused: required CI failed%s", role, colonNames(names))
		}
	}
	return false, nil
}

func (g *Gate) clearQABlock(ctx context.Context, comments []Comment, sha string, pr, issue int, trust Trust) error {
	if trust.Verify && trust.Identity == IdentityFailed {
		return refuse(1, "pipeline-vcs: post-approval: cannot tell whose pipeline:blocked this is: login lookup failed")
	}
	armed, err := qaBlockArmed(comments, sha, trust, g.config.header())
	if err != nil || !armed {
		return err
	}
	if _, err = g.do(ctx, "label-pr", strconv.Itoa(pr), "--remove", labelBlocked); err != nil {
		return refuse(1, "pipeline-vcs: post-approval: label-pr failed for PR #%d", pr).because(err)
	}
	if issue > 0 {
		if _, err = g.do(ctx, "label-issue", strconv.Itoa(issue), "--remove", labelBlocked); err != nil {
			return refuse(1, "pipeline-vcs: post-approval: label-issue failed for issue #%d", issue).because(err)
		}
	}
	return nil
}

// confirmStamp reads the stamp back. Another role's stale approval is that
// role's to clear; anything else that is not the pass line fails this one.
func (g *Gate) confirmStamp(ctx context.Context, res PostResult, req ApprovalRequest, action string, parallel bool) (PostResult, error) {
	check, err := g.CheckApproval(ctx, req.PR, CheckOptions{StaleList: true, RequireCI: parallel})
	done := fmt.Sprintf("post-approval: PR #%d %s %s; stamp ", req.PR, req.Role, action)
	if err == nil && check.Current {
		res.Stamped, res.Line = true, done+"ok"
		return res, nil
	}
	mine := false
	for _, s := range check.Stale {
		mine = mine || s.Role == req.Role
		res.StaleElsewhere = append(res.StaleElsewhere, s.Role)
	}
	if err == nil && len(check.Stale) > 0 && !mine {
		res.Stamped, res.Line = true, done+"ok (stale elsewhere: "+strings.Join(res.StaleElsewhere, ",")+")"
		return res, nil
	}
	code, text := check.Code, append(append([]string(nil), check.Stderr...), check.Stdout...)
	if err != nil {
		code, text = exitCode(err), []string{err.Error()}
	}
	why := "no output"
	for _, line := range strings.Split(strings.Join(text, "\n"), "\n") {
		if strip(line) == "" {
			continue
		}
		why = strings.Map(func(r rune) rune {
			if r < ' ' || r > '~' {
				return -1
			}
			return r
		}, line)
		if len(why) > 160 {
			why = why[:160]
		}
		break
	}
	res.Line = done + fmt.Sprintf("FAILED (check-approval-sha rc=%d: %s)", code, why)
	return res, refuse(1, "%s", res.Line).because(err)
}

// docsArePushed refuses a docs stamp from a clone that still holds part of the
// docs change: a label taken off later does not take the marker back.
func (g *Gate) docsArePushed(ctx context.Context, pr int, sha string) error {
	out, err := g.do(ctx, "pr-head-ref", strconv.Itoa(pr))
	branch := strings.TrimRight(string(out), "\n")
	if err != nil || branch == "" {
		return refuse(1, "post-approval: docs refused: cannot read the head branch of PR #%d", pr).because(err)
	}
	check := g.opts.DocsPushed
	if check == nil {
		check = g.docsPushed
	}
	if err = check(ctx, branch, sha); err != nil {
		return refuse(1, "post-approval: docs refused: %s", err).because(err)
	}
	return nil
}

func (g *Gate) docsPushed(ctx context.Context, branch, sha string) error {
	if g.opts.Git == nil {
		return errors.New("git cannot read this checkout")
	}
	git := func(args ...string) (string, int) {
		out, exit, err := g.opts.Git.Git(ctx, args...)
		if err != nil {
			return "", -1
		}
		return strings.TrimRight(string(out), "\n"), exit
	}
	base := g.config.text("base_branch", "")
	if base == "" {
		ref, _ := git("symbolic-ref", "refs/remotes/origin/HEAD")
		if base = strings.TrimPrefix(ref, "refs/remotes/origin/"); base == "" {
			base = "main"
		}
	}
	// The docs stage never commits on a base branch.
	if branch == "main" || branch == "master" || branch == base {
		return nil
	}
	if _, exit := git("show-ref", "-q", "--verify", "refs/heads/"+branch); exit == 1 {
		return nil
	} else if exit != 0 {
		return fmt.Errorf("cannot read %s", branch)
	}
	if _, exit := git("cat-file", "-e", sha+"^{commit}"); exit != 0 {
		if _, exit = git("fetch", "-q", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); exit != 0 {
			return fmt.Errorf("could not read %s from origin", branch)
		}
	}
	ahead, exit := git("rev-list", "-n", "1", sha+"..refs/heads/"+branch)
	if exit != 0 {
		return fmt.Errorf("cannot compare %s with the PR head", branch)
	}
	if ahead != "" {
		return fmt.Errorf("%s holds commits that are not in the PR head: push them (commit-docs), or update a stale local branch", branch)
	}
	list, exit := git("worktree", "list", "--porcelain")
	if exit != 0 {
		return errors.New("cannot list the worktrees")
	}
	current, holder := "", ""
	for _, line := range strings.Split(list, "\n") {
		if folder, ok := strings.CutPrefix(line, "worktree "); ok {
			current = folder
		} else if line == "branch refs/heads/"+branch {
			holder = current
		}
	}
	if holder == "" {
		return nil
	}
	if info, err := os.Stat(holder); errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil
	}
	dirty, exit := git("-C", holder, "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all")
	if exit != 0 {
		return fmt.Errorf("cannot read %s", holder)
	}
	rows := nulList([]byte(dirty))
	for i := 0; i < len(rows); i++ {
		if len(rows[i]) < 4 {
			return fmt.Errorf("cannot read %s", holder)
		}
		state, file := rows[i][:2], rows[i][3:]
		if state == "??" {
			if strings.HasPrefix(file, ".talos/") || strings.HasPrefix(file, ".claude/worktrees/") || strings.HasPrefix(file, ".talos-lane-") {
				continue
			}
			return fmt.Errorf("%s has new files that were never committed: %q (commit-docs)", holder, file)
		}
		return fmt.Errorf("%s has changes that are not committed: %q (commit-docs)", holder, file)
	}
	return nil
}

// VerdictRequest is QA's FAIL.
type VerdictRequest struct {
	PR    int
	Issue int
	// Body is the failing criteria. Summary defaults to its first line with text.
	Body     []byte
	Summary  string
	DryRun   bool
	Judgment Judgment
}

// defaultVerdict is templates/comments/qa-verdict.md of v0.29.0.
const defaultVerdict = "${HEADER}\n\n**QA:** ${VERDICT} — ${SUMMARY}\n\n${DETAILS}\n\n" +
	"<!-- With ci.parallel_with_qa the details carry a `CI per-job results` table: job, result, known flake named. -->\n"

var ciPendingRE = regexp.MustCompile(`\A[\t-\r ]*FAIL:[\t-\r ]+ci-pending(?:[\t-\r ]|\z)`)

// PostVerdict records QA's FAIL in one comment per head and verdict content, and
// blocks the pull request (and the issue) with a line that lets QA's own later
// PASS lift that block. A `FAIL: ci-pending` is a wait: it blocks nothing. A
// body that names no failure, only unverified prose, is refused under
// qa.unverifiable note.
func (g *Gate) PostVerdict(ctx context.Context, req VerdictRequest) (PostResult, error) {
	var res PostResult
	if provider := g.config.provider(); !supportsPosting(provider) {
		return res, refuse(1, "pipeline-vcs: post-verdict: not implemented for provider '%s'", provider)
	}
	if req.PR <= 0 {
		return res, refuse(1, "pipeline-vcs: post-verdict: PR number must be an integer, got '%d'", req.PR)
	}
	details := strings.TrimRight(strings.ReplaceAll(string(req.Body), "\x00", ""), "\n")
	if strip(details) == "" {
		return res, refuse(1, "pipeline-vcs: post-verdict: the body is empty; the failing criteria are required")
	}
	first := ""
	for _, line := range strings.Split(details, "\n") {
		if strip(line) != "" {
			first = line
			break
		}
	}
	pending := ciPendingRE.MatchString(req.Summary) || ciPendingRE.MatchString(first)
	if g.config.text("qa.unverifiable", "note") != "fail" {
		moved, state := needsHuman(details, req.Summary)
		if state == qaOnlyUnverified && !pending {
			return res, refuse(1, "pipeline-vcs: post-verdict: refused: the body names no failure, only unverified prose criteria, and qa.unverifiable is note. If every test criterion is green and the code has no defect, record the PASS: post-approval %d qa --body-file - (they are listed under Needs a human). Otherwise name the failing criterion or the defect", req.PR)
		}
		if state != qaNothingUnverified {
			details = strings.TrimRight(moved, "\n")
		}
	}
	if req.DryRun {
		effect := ", add pipeline:blocked, remove pipeline:review"
		if pending {
			effect = " (ci-pending: no block)"
		}
		res.Line = fmt.Sprintf("[dry-run] post-verdict: would post the qa-verdict FAIL comment with a talos:qa-verdict marker on PR #%d%s", req.PR, effect)
		return res, nil
	}
	sha, err := g.judgedHead(ctx, "post-verdict", req.PR, req.Judgment)
	if err != nil {
		return res, err
	}
	res.Head = sha
	text, marker, err := g.renderVerdict(details, sha, pending, req)
	if err != nil {
		return res, err
	}
	comments, err := g.comments(ctx, req.PR)
	if err != nil {
		return res, refuse(1, "pipeline-vcs: post-verdict: could not fetch PR #%d comments for duplicate check", req.PR).because(err)
	}
	found, err := duplicateMarker(comments, marker, "qa", false, req.Judgment.Epoch, g.Trust(ctx), g.config.header())
	if err != nil {
		return res, err
	}
	if found {
		res.Notes = append(res.Notes, "pipeline-vcs: post-verdict: this qa verdict already exists at "+sha+"; not posting again")
	} else {
		if err = g.comment(ctx, req.PR, text); err != nil {
			why := []rune(err.Error())
			if len(why) > 300 {
				why = why[:300]
			}
			return res, refuse(1, "pipeline-vcs: post-verdict: comment-pr failed for PR #%d: %s", req.PR, string(why)).because(err)
		}
		res.Posted = true
	}
	if !pending {
		if _, err = g.do(ctx, "label-pr", strconv.Itoa(req.PR), "--add", labelBlocked, "--remove", labelReview); err != nil {
			return res, refuse(1, "pipeline-vcs: post-verdict: label-pr failed for PR #%d", req.PR).because(err)
		}
		if req.Issue > 0 {
			if _, err = g.do(ctx, "label-issue", strconv.Itoa(req.Issue), "--add", labelBlocked); err != nil {
				return res, refuse(1, "pipeline-vcs: post-verdict: label-issue failed for issue #%d", req.Issue).because(err)
			}
		}
	}
	verdict := fmt.Sprintf("post-verdict: PR #%d qa FAIL verdict", req.PR)
	switch {
	case found && pending:
		res.Line = verdict + " already present at " + sha + "; nothing blocked (ci-pending)"
	case found:
		res.Line = verdict + " already present at " + sha + "; blocked labels ensured"
	case pending:
		res.Line = verdict + " (ci-pending) posted at " + sha + "; nothing blocked"
	default:
		res.Line = verdict + " posted at " + sha + "; blocked labels applied"
	}
	return res, nil
}

// renderVerdict writes the comment. The marker names the commit and the SHA-256
// of the text above it, trailing whitespace dropped.
func (g *Gate) renderVerdict(details, sha string, pending bool, req VerdictRequest) (text, marker string, err error) {
	details = strip(universalNewlines(details))
	summary := strip(req.Summary)
	if summary == "" {
		for _, line := range splitLines(details) {
			if summary = strip(line); summary != "" {
				break
			}
		}
	}
	summary = strings.Join(strings.FieldsFunc(summary, isSpace), " ")
	if utf8.RuneCountInString(summary) > 200 {
		summary = string([]rune(summary)[:200])
	}
	issue := ""
	if req.Issue > 0 {
		issue = strconv.Itoa(req.Issue)
	}
	template := g.opts.VerdictTemplate
	if template == "" {
		template = defaultVerdict
	}
	text, err = substitute(universalNewlines(template), map[string]string{
		"HEADER": strings.ReplaceAll(g.config.header(), "{role}", "qa"), "VERDICT": "FAIL", "SUMMARY": summary,
		"DETAILS": details, "ISSUE": issue, "PR": strconv.Itoa(req.PR),
	})
	if err != nil {
		return "", "", refuse(1, "pipeline-vcs: post-verdict: cannot render the qa-verdict template: %s", err).because(err)
	}
	text = strip(text) + "\n"
	if !pending {
		// The block is QA's own, so QA's later PASS may clear it.
		text += "\n" + blockedByQA + "\n"
	}
	epoch := req.Judgment.Epoch
	if epoch != "" {
		text += "spec: judged=" + epoch + "\n"
	}
	marker = "<!-- talos:qa-verdict sha=" + sha + " digest=" + hexDigest([]byte(strings.TrimRight(text, " \t\n\r\v\f"))) + " -->"
	// The judged line only counts directly above the marker.
	if epoch == "" {
		text += "\n"
	}
	return text + marker + "\n", marker, nil
}

func universalNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

var placeholderRE = regexp.MustCompile(`\$(?:(\$)|([_A-Za-z][_A-Za-z0-9]*)|\{([_A-Za-z][_A-Za-z0-9]*)\}|)`)

// substitute is Python's string.Template: an unknown name or a stray `$` fails.
func substitute(template string, values map[string]string) (string, error) {
	var failed error
	text := placeholderRE.ReplaceAllStringFunc(template, func(match string) string {
		m := placeholderRE.FindStringSubmatch(match)
		if m[1] != "" {
			return "$"
		}
		name := m[2] + m[3]
		value, ok := values[name]
		if !ok && failed == nil {
			failed = fmt.Errorf("unknown placeholder %q", match)
		}
		return value
	})
	return text, failed
}

type qaState int

const (
	qaNothingUnverified qaState = iota
	qaUnverifiedAndMore
	qaOnlyUnverified
)

const (
	shortSHA      = `[0-9a-f]{7,64}`
	redSHA        = shortSHA + `(?:\+tests)?`
	greenAtHead   = `green@head(?: frozen@head)?`
	reportPath    = `[\w()\[\]-]*[./][\w./()\[\]-]*`
	videoReason   = `no e2e spec touched by the PR|no recording found for the touched spec\(s\)|over the \d+ MB cap|upload failed \(exit \d+\)|verify\.e2e_artifacts\.dir and include are not set`
	insideBracket = `(?:[^()]|\([^()]*\))`
)

var (
	criterionRE  = regexp.MustCompile(`(?i)\bAC\p{Nd}+\b`)
	unverifiedRE = regexp.MustCompile(`(?i)\bprose(?:-|` + spaceClass + `)+unverified\b`)
	bulletRE     = regexp.MustCompile(`\A[-*+]\s+(?:\[[ xX]?\]\s+)?`)
	listMarkRE   = regexp.MustCompile(`\A[-*+]\s+`)
	onlyRE       = regexp.MustCompile("(?i)\\A(?:[-*+]\\s+)?(?:\\[[ xX]?\\]\\s+)?[`*_]*(AC\\d+)[`*_]*(?::[`*_]*)?\\s+prose unverified\\s+\\((" + insideBracket + "+)\\)[`*_]*\\.?\\z")
	humanHeadRE  = regexp.MustCompile(`(?i)\A(?:#{1,6}\s*|\*\*)Needs a human:?(?:\*\*)?:?\z`)
	emphasisRE   = regexp.MustCompile("[*_`~]")
	// A line QA's report formats produce that names no failure. Anything else may
	// be one, so a new wording belongs here and nowhere else.
	quietRE = regexp.MustCompile(`\A(?:` + strings.Join([]string{
		"```[A-Za-z]*",
		`AC\d+ red@` + redSHA + ` ` + greenAtHead,
		`AC\d+ ` + greenAtHead + ` \(red: (?:missing|compile-only)\)`,
		`AC\d+ guard green@head \(green at red@` + redSHA + `\)`,
		`AC\d+ prose hand-checked`,
		`AC\d+ PASS same red@` + redSHA + ` ` + greenAtHead,
		`AC\d+ PASS same ` + greenAtHead + ` \(red: missing\)`,
		`AC\d+ PASS covered green@head`,
		`AC\d+ weakened-ack \(red-commit test fails at head; changed on purpose: [^()]*\)`,
		`qa-run: issue #\d+ PR #\d+ head ` + shortSHA + ` red (?:none|` + redSHA + `) runner [\w-]+ tests (?:none|` + reportPath + `(?: ` + reportPath + `)*)`,
		`qa-run: verdict PASS \((?:prose only: \d+ criteria to hand-check; no tests to run|\d+ test criteria green,(?: \d+ same,)? \d+ prose to hand-check)\)(?: e2e ok)?`,
		`qa-run: unverifiable prose policy: note \(report one you cannot check as .AC<n> prose unverified \(<why>\).; it is not a FAIL\)`,
		`qa-run: e2e ok`,
		`qa-run: e2e Docker teardown busy after green tests; retrying verify\.e2e once`,
		`qa-run: e2e artifacts (?:none found in \S+|upload failed \(exit \d+\)|kept the first \d+ of \d+ files \(max_files \d+\)|skipped \d+ file\(s\) over the \d+ MB total \(max_mb\))`,
		`qa-run: work video (?:attached \(\d+ file\(s\)\)|skipped \d+ file\(s\) over the \d+ MB cap|not attached \((?:` + videoReason + `)\))`,
		`qa-run: targeted_commands from \S+`,
		`qa-run: PR #\d+.s branch is held by another worktree; running detached at ` + shortSHA,
		`note: (?:(?:no test file to run|the head run left tracked files modified|(?:no test file exists at|could not check out) the red commit ` + redSHA + `); red proof skipped` +
			`|(?:no red commit found after the merge-base with \S+|red commit ` + shortSHA + ` is not tests-only \(` + insideBracket + `*\)); red proof (?:skipped|from ` + shortSHA + `\+tests))`,
		`note: frozen run: \S+ differs from red commit ` + shortSHA,
		`[Tt]argeted run skipped: (?:CI is the full run \(merge\.required_checks\)|CI ran the tests this change selects \(merge\.required_checks\)|estimated \d+ ?s over budget; CI is the full run)`,
		`CI: the merge-queue candidate is the gate \(merge\.queue_ci: candidate\)`,
		`(?:#{1,6} )?(?:\*\*)?.?CI per-job results.?(?: table)?(?: \(head ` + shortSHA + `\))?:?(?:\*\*)?:?`,
		`\|\s*[Jj]ob\s*\|\s*[Rr]esult\s*\|(?:\s*(?:[Kk]nown )?[Ff]lake(?: named)?\s*\|)?`,
		`\|(?:\s*:?-+:?\s*\|)+`,
		`\|[^|]*\|\s*(?:pass|passed|success|green|skipping|skipped)\s*\|(?:\s*(?:-|–|—|none|no|n/a)?\s*\|)?`,
	}, "|") + `|)\z`)
)

func quietLine(line string) bool {
	line = strip(line)
	if onlyRE.MatchString(line) {
		return true
	}
	line = strings.TrimSuffix(listMarkRE.ReplaceAllString(line, ""), ".")
	if strings.Count(line, "`") == 2 && len(line) > 2 && strings.HasPrefix(line, "`") && strings.HasSuffix(line, "`") {
		line = strings.TrimSuffix(line[1:len(line)-1], ".")
	}
	return quietRE.MatchString(line)
}

// needsHuman lists the prose criteria QA reported as `AC<n> prose unverified
// (<why>)` under a "Needs a human" heading. A line that says only that is moved
// there; one with more text also stays. The state says whether anything else,
// summary included, could be a failure.
func needsHuman(body, summary string) (string, qaState) {
	var found, rest []string
	for _, line := range strings.Split(body, "\n") {
		s := strip(line)
		if m := onlyRE.FindStringSubmatch(s); m != nil {
			found = append(found, "- "+strings.ToUpper(m[1])+" prose unverified ("+m[2]+")")
			continue
		}
		if humanHeadRE.MatchString(s) {
			continue
		}
		rest = append(rest, line)
		if plain := emphasisRE.ReplaceAllString(s, " "); criterionRE.MatchString(plain) && unverifiedRE.MatchString(plain) {
			found = append(found, "- "+bulletRE.ReplaceAllString(s, ""))
		}
	}
	if len(found) == 0 {
		return "", qaNothingUnverified
	}
	text := "### Needs a human\n\n" + strings.Join(found, "\n") + "\n"
	if above := strip(strings.Join(rest, "\n")); above != "" {
		text = above + "\n\n" + text
	}
	for _, line := range append(rest, strings.Split(summary, "\n")...) {
		if !quietLine(line) {
			return text, qaUnverifiedAndMore
		}
	}
	return text, qaOnlyUnverified
}

// Do runs the verbs this layer owns (check-approval-sha, post-approval,
// post-verdict, required-roles, previous-comment and label-pr --require-marker)
// with v0.29.0's arguments, stdout and exit statuses, and hands every other verb
// to the client, so a Gate can stand where a Client stands. An error's
// ExitCode() is the verb's status; stdout is returned beside it.
func (g *Gate) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	// A dry run is a property of the whole operation. Never drop the flag
	// in a composite verb and then dispatch ordinary provider writes.
	dry := slices.Contains(args, "--dry-run")
	if dry {
		switch verb {
		case "check-approval-sha", "post-approval", "post-verdict", "required-roles":
			args = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--dry-run" })
		case "previous-comment":
			return nil, refuse(2, "pipeline-vcs: previous-comment needs a provider read; cannot preview")
		}
	}
	switch verb {
	case "check-approval-sha":
		return g.doCheck(ctx, args, dry)
	case "post-approval":
		return g.doApproval(ctx, args, stdin, dry)
	case "post-verdict":
		return g.doVerdict(ctx, args, stdin, dry)
	case "required-roles":
		pr, err := verbNumber(verb, args)
		if err != nil {
			return nil, err
		}
		if dry {
			return fmt.Appendf(nil, "[dry-run] required-roles %d: read roles.required_when; GET <repo>/pulls/%d (head sha) and <repo>/pulls/%d/files?per_page=100 (paginated); print the decision\n", pr, pr, pr), nil
		}
		decision, err := g.RequiredRoles(ctx, pr, nil)
		if err != nil {
			return nil, err
		}
		return []byte(decision.Line() + "\n"), nil
	case "previous-comment":
		if len(args) != 2 || !digestRE.MatchString(args[1]) || !positiveNumber(args[0]) {
			return nil, refuse(2, "pipeline-vcs: usage: previous-comment <pr> <sha256>")
		}
		out, err := g.do(ctx, "read-comments", args[0])
		if err != nil {
			return nil, err
		}
		comments, err := ParseComments(out)
		if err != nil {
			return nil, refuse(1, "pipeline-vcs: previous-comment: %s", err).because(err)
		}
		body, ok := PreviousComment(comments, args[1])
		if !ok {
			return nil, refuse(1, "pipeline-vcs: previous-comment: no comment has that digest")
		}
		return []byte(body), nil
	case "label-pr":
		return g.doLabel(ctx, args, stdin)
	}
	return g.opts.Client.Do(ctx, verb, args, stdin)
}

func (g *Gate) warn(lines ...string) {
	if g.opts.Warn == nil {
		return
	}
	for _, line := range lines {
		g.opts.Warn(line)
	}
}

func positiveNumber(text string) bool {
	n, err := strconv.Atoi(text)
	return err == nil && n > 0 && strconv.Itoa(n) == text
}

func verbNumber(verb string, args []string) (int, error) {
	got := ""
	if len(args) > 0 {
		got = args[0]
	}
	n, err := strconv.Atoi(got)
	if err != nil || n <= 0 || strings.HasPrefix(got, "+") {
		return 0, refuse(1, "pipeline-vcs: %s: PR number must be numeric (got '%s')", verb, got)
	}
	return n, nil
}

func (g *Gate) doCheck(ctx context.Context, args []string, dry bool) ([]byte, error) {
	pr, err := verbNumber("check-approval-sha", args)
	if err != nil {
		return nil, err
	}
	var opts CheckOptions
	list := ""
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--stale-list":
			opts.StaleList = true
		case "--require-roles":
			opts.RequireRoles = true
		case "--active-only":
			opts.ActiveOnly = true
		case "--require-ci":
			opts.RequireCI = true
		case "--evidence-list", "--verdict-list":
			list = args[i]
		case "--head":
			i++
			if i >= len(args) || !shaRE.MatchString(args[i]) {
				return nil, refuse(1, "pipeline-vcs: check-approval-sha: --head needs a 40-hex commit sha")
			}
			opts.Head = args[i]
		}
	}
	if list != "" && (opts.RequireRoles || opts.ActiveOnly) {
		return nil, refuse(2, "pipeline-vcs: usage: check-approval-sha <n> --require-roles [--stale-list] (not with --evidence-list or --verdict-list)")
	}
	if dry {
		return fmt.Appendf(nil, "[dry-run] check-approval-sha %d: verify all approval labels match current head SHA\n", pr), nil
	}
	if list != "" && opts.RequireCI {
		if kind, names := g.readCI(ctx, pr, -1); kind != ciGreen {
			return nil, refuse(1, "check-approval-sha: ci: %s%s", kind, colonNames(names))
		}
	}
	var out strings.Builder
	switch list {
	case "--evidence-list":
		rows, notes, err := g.EvidenceList(ctx, pr, opts.Head)
		if err != nil {
			return nil, err
		}
		g.warn(notes...)
		for _, row := range rows {
			fmt.Fprintf(&out, "evidence role=%s label=%s state=%s\n", row.Role, row.Label, row.State)
		}
		return []byte(out.String()), nil
	case "--verdict-list":
		rows, notes, err := g.VerdictList(ctx, pr)
		if err != nil {
			return nil, err
		}
		g.warn(notes...)
		for _, row := range rows {
			fmt.Fprintf(&out, "verdict role=%s kind=%s", row.Role, row.Kind)
			if row.SHA != "" {
				out.WriteString(" sha=" + row.SHA)
			}
			out.WriteByte('\n')
		}
		return []byte(out.String()), nil
	}
	check, err := g.CheckApproval(ctx, pr, opts)
	if err != nil {
		return nil, err
	}
	for _, line := range check.Stdout {
		out.WriteString(line + "\n")
	}
	if check.Code != 0 {
		return []byte(out.String()), refuse(check.Code, "%s", strings.Join(check.Stderr, "\n"))
	}
	g.warn(check.Stderr...)
	return []byte(out.String()), nil
}

// readBody resolves --body-file: `-` is stdin, anything else a file.
func readBody(verb, name string, stdin []byte) (body []byte, modified time.Time, err error) {
	switch name {
	case "":
		return nil, time.Time{}, nil
	case "-", "/dev/stdin":
		return append([]byte{}, stdin...), time.Time{}, nil
	}
	info, err := os.Stat(name)
	if err == nil && info.Mode().IsRegular() {
		modified = info.ModTime()
	}
	if err == nil {
		body, err = os.ReadFile(name)
	}
	if err != nil {
		return nil, time.Time{}, refuse(1, "pipeline-vcs: %s: --body-file: cannot read '%s'", verb, name).because(err)
	}
	return append([]byte{}, body...), modified, nil
}

func (g *Gate) doApproval(ctx context.Context, args []string, stdin []byte, dry bool) ([]byte, error) {
	const verb = "post-approval"
	req, name := ApprovalRequest{DryRun: dry}, ""
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--recover-only":
			req.RecoverOnly = true
		case "--body-file", "--issue":
			value := ""
			if i+1 < len(args) {
				value = args[i+1]
			}
			if args[i] == "--body-file" {
				name = value
			} else if value != "" {
				n, err := strconv.Atoi(value)
				if err != nil || n < 0 {
					return nil, refuse(1, "pipeline-vcs: post-approval: --issue must be an issue number, got '%s'", value)
				}
				req.Issue = n
			}
			i++
		}
	}
	if len(args) == 0 || args[0] == "" {
		return nil, refuse(1, "pipeline-vcs: post-approval: missing PR number")
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n <= 0 {
		return nil, refuse(1, "pipeline-vcs: post-approval: PR number must be an integer, got '%s'", args[0])
	}
	req.PR = n
	if len(args) > 1 {
		req.Role = args[1]
	}
	if labelOf(req.Role) != "" && !req.RecoverOnly {
		if req.Body, req.BodyModified, err = readBody(verb, name, stdin); err != nil {
			return nil, err
		}
		if !dry {
			if req.Judgment, err = LoadJudgment(g.opts.StateDir, verb, req.PR, req.Role, g.opts.Dispatch); err != nil {
				return nil, err
			}
		}
	}
	res, err := g.PostApproval(ctx, req)
	if res.Posted && (req.Role == "reviewer" || req.Role == "security") && !req.BodyModified.IsZero() {
		// The review is on the pull request now. Its file must not stamp the
		// next head, or another pull request, with the same words. The verdicts
		// of docs and QA stay: their own gates read them again.
		_ = os.Remove(name)
	}
	return g.answer(res, err)
}

func (g *Gate) doVerdict(ctx context.Context, args []string, stdin []byte, dry bool) ([]byte, error) {
	const verb = "post-verdict"
	const usage = "usage: post-verdict <pr> qa --fail [--issue <n>] [--summary <one line>] --body-file <path|->"
	req, name, issue, failed := VerdictRequest{DryRun: dry}, "", "", false
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--fail":
			failed = true
			continue
		case "--issue", "--summary", "--body-file":
		default:
			return nil, refuse(1, "pipeline-vcs: post-verdict: unknown argument '%s' (%s)", args[i], usage)
		}
		if i+1 >= len(args) {
			return nil, refuse(1, "pipeline-vcs: post-verdict: %s needs a value (%s)", args[i], usage)
		}
		switch args[i] {
		case "--issue":
			issue = args[i+1]
		case "--summary":
			req.Summary = args[i+1]
		default:
			name = args[i+1]
		}
		i++
	}
	number, role := "", ""
	if len(args) > 0 {
		number = args[0]
	}
	if len(args) > 1 {
		role = args[1]
	}
	n, err := strconv.Atoi(number)
	if err != nil || n <= 0 {
		return nil, refuse(1, "pipeline-vcs: post-verdict: PR number must be an integer, got '%s' (%s)", number, usage)
	}
	req.PR = n
	if role != "qa" {
		return nil, refuse(1, "pipeline-vcs: post-verdict: only role qa is supported, got '%s'", role)
	}
	if !failed {
		return nil, refuse(1, "pipeline-vcs: post-verdict: --fail is required (%s)", usage)
	}
	if issue != "" {
		if req.Issue, err = strconv.Atoi(issue); err != nil || req.Issue < 0 {
			return nil, refuse(1, "pipeline-vcs: post-verdict: --issue must be an issue number, got '%s'", issue)
		}
	}
	if name == "" {
		return nil, refuse(1, "pipeline-vcs: post-verdict: --body-file is required (%s)", usage)
	}
	if req.Body, _, err = readBody(verb, name, stdin); err != nil {
		return nil, err
	}
	if !dry {
		if req.Judgment, err = LoadJudgment(g.opts.StateDir, verb, req.PR, "qa", g.opts.Dispatch); err != nil {
			return nil, err
		}
	}
	res, err := g.PostVerdict(ctx, req)
	return g.answer(res, err)
}

func (g *Gate) answer(res PostResult, err error) ([]byte, error) {
	g.warn(res.Notes...)
	if res.Line == "" {
		return nil, err
	}
	return []byte(res.Line + "\n"), err
}

// doLabel guards label-pr. With --require-marker, on GitHub, an approval label
// needs its marker at the live head before anything is applied. Without the flag
// a label with no marker is applied and warned about, as the gate rejects it.
func (g *Gate) doLabel(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	var kept, adding []string
	required := false
	for i := 0; i < len(args); i++ {
		if args[i] == "--require-marker" {
			required = true
			continue
		}
		kept = append(kept, args[i])
		if args[i] == "--add" && i+1 < len(args) {
			i++
			kept = append(kept, args[i])
			if role := roleOf(args[i]); role != "" {
				adding = append(adding, role)
			}
		}
	}
	if len(adding) == 0 || !g.config.github() || slices.Contains(kept, "--dry-run") {
		return g.opts.Client.Do(ctx, "label-pr", kept, stdin)
	}
	pr, err := verbNumber("label-pr", kept)
	if err != nil {
		return nil, err
	}
	stamped := func() bool {
		roles, err := g.StampedRoles(ctx, pr)
		for _, role := range adding {
			if err != nil || !contains(roles, role) {
				return false
			}
		}
		return true
	}
	if required && !stamped() {
		return nil, refuse(1, "pipeline-vcs: label-pr: ERROR -- --require-marker: no approval marker found at current head.")
	}
	out, err := g.opts.Client.Do(ctx, "label-pr", kept, stdin)
	if err == nil && !required {
		roles, readErr := g.StampedRoles(ctx, pr)
		for _, role := range adding {
			if readErr == nil && !contains(roles, role) {
				g.warn("pipeline-vcs: label-pr: WARNING — added approval label(s) but no approval marker found at current head.")
				break
			}
		}
	}
	return out, err
}
