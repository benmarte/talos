package ghvcs

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/provider/proposal"

	"github.com/benmarte/talos/internal/attemptkey"
)

// ── dispatch ────────────────────────────────────────────────────────────────

// readVerbs change nothing; TALOS_RESULT_READONLY=1 allows only these.
var readVerbs = []string{
	"base-protection", "capabilities", "check-approval-sha", "check-attempt", "check-closing-keyword", "check-epic-acceptance",
	"check-pr-body", "check-pr-files", "ci-failure-excerpt", "current-user", "diff-pr", "find-pr", "has-spec",
	"issue-assignees", "list-assignees", "list-default-commits", "list-issues", "list-merged-prs", "list-prs",
	"list-regresses", "list-sprint", "pr-behind", "pr-checks", "pr-checks-required", "pr-ci-runs",
	"pr-auto-merge", "pr-closes-issue", "pr-files", "pr-head", "pr-head-ref", "pr-is-draft", "pr-merge-commit", "pr-mergeable",
	"pr-state", "previous-comment", "rate-limit", "read-attempt", "read-comments", "ref-checks-required",
	"required-roles", "resolve-repo", "slug-for", "user-id", "view-issue", "view-pr",
}

// commonVerbs are verbs of pipeline-vcs.sh that no provider owns: approval
// policy, configuration and local files. The status is the one with which the
// reference refuses such a verb, or fails closed on it.
var commonVerbs = map[string]int{
	"assert-sync":              1,
	"capabilities":             2,
	"check-approval-sha":       1,
	"design-copy":              1,
	"design-kit":               1,
	"design-serve":             1,
	"design-write":             1,
	"draft-append":             2,
	"forbidden-files-judge":    1,
	"forbidden-files-patterns": 1,
	"post-approval":            1,
	"post-verdict":             1,
	"required-roles":           1,
	"slug-for":                 1,
}

// handler is the GitHub half of a verb, nil when there is no such verb.
func (r *run) handler() func() error {
	switch r.verb {
	case "approve-pr":
		return r.approvePR
	case "assign-issue":
		return func() error { r.assignIssue(r.arg(0)); return nil }
	case "assign-pr":
		return func() error { r.assignPR(r.arg(0)); return nil }
	case "attach-design":
		return r.attachDesign
	case "attach-files":
		return r.attachFiles
	case "base-protection":
		return r.baseProtection
	case "batch-members":
		return r.batchMembers
	case "cancel-pr-runs":
		return r.cancelPRRuns
	case "cancel-ref-runs":
		return r.cancelRefRuns
	case "check-attempt":
		return r.checkAttempt
	case "check-closing-keyword":
		return r.checkClosingKeyword
	case "check-epic-acceptance":
		return r.checkEpic
	case "check-pr-body":
		return r.checkPRBody
	case "check-pr-files", "pr-files":
		return r.prFiles
	case "checkout-pr":
		return r.checkoutPR
	case "ci-failure-excerpt":
		return r.failureExcerpt
	case "close-issue":
		return r.closeIssue
	case "comment-issue", "comment-pr":
		return r.comment
	case "conflict-files":
		return r.conflictFiles
	case "create-issue":
		return r.createIssue
	case "create-pr":
		return r.createPR
	case "current-user":
		return r.printUser
	case "diff-pr":
		return r.diffPR
	case "disarm-pr":
		return r.disarmPR
	case "draft-pr", "ready-pr":
		return r.setDraft
	case "edit-pr-body":
		return r.editPRBody
	case "enqueue-pr":
		return r.enqueuePR
	case "evidence-prune":
		return r.pruneEvidence
	case "find-pr":
		return r.findPR
	case "has-spec":
		return r.hasSpec
	case "issue-assignees":
		return r.issueAssignees
	case "label-issue", "label-pr":
		return r.editLabels
	case "list-assignees":
		return r.listAssignees
	case "list-default-commits":
		return r.listCommits
	case "list-issues":
		return r.listIssues
	case "list-merged-prs":
		return r.listMerged
	case "list-needs-owner":
		return r.listNeedsOwner
	case "list-prs":
		return r.listPRs
	case "list-regresses":
		return r.listRegresses
	case "list-sprint":
		return r.listSprint
	case "mark-needs-owner":
		return r.markNeedsOwner
	case "merge-pr":
		return r.mergePR
	case "post-threat-model", "post-design":
		return r.postSection
	case "pr-auto-merge":
		return r.prAutoMerge
	case "pr-behind":
		return r.prBehind
	case "pr-checks":
		return r.prChecks
	case "pr-checks-required":
		return r.prChecksRequired
	case "pr-ci-runs":
		return r.prRuns
	case "pr-closes-issue":
		return r.prClosesIssue
	case "pr-head", "pr-head-ref":
		return r.prHead
	case "pr-is-draft":
		return r.prIsDraft
	case "pr-merge-commit":
		return r.prMergeCommit
	case "pr-mergeable":
		return r.prMergeable
	case "pr-state":
		return r.prState
	case "previous-comment":
		return r.previousComment
	case "rate-limit":
		return r.rateLimit
	case "read-attempt":
		return r.readAttempt
	case "read-comments":
		return r.readComments
	case "record-attempt":
		return r.recordAttempt
	case "ref-checks-required":
		return r.refChecksRequired
	case "renders-mermaid":
		return func() error { return nil }
	case "rerun-ci":
		return r.rerunCI
	case "resolve-repo":
		return r.resolveRepo
	case "unassign-issue":
		return r.unassignIssue
	case "update-branch":
		return r.updateBranch
	case "upsert-pr-comment":
		return r.upsertComment
	case "user-id":
		return r.userID
	case "view-issue":
		return r.viewIssue
	case "view-pr":
		return r.viewPR
	}
	return nil
}

func (r *run) execute() error {
	if r.verb == "" {
		r.warnf("Usage: pipeline-vcs.sh [--dry-run] <verb> [args...]")
		return exit(1)
	}
	if r.env("TALOS_RESULT_READONLY") == "1" && !slices.Contains(readVerbs, r.verb) {
		r.warnf("pipeline-vcs: reason=result-readonly")
		return exit(2)
	}
	if status, ok := commonVerbs[r.verb]; ok {
		return r.fail(status, "not implemented by the GitHub adapter: it belongs to the common Talos logic; nothing done")
	}
	handle := r.handler()
	if handle == nil {
		r.warnf("pipeline-vcs: unknown verb: %s", r.verb)
		return exit(1)
	}
	if err := r.prepare(); err != nil {
		return err
	}
	switch r.verb {
	case "resolve-repo", "renders-mermaid", "has-spec", "previous-comment", "conflict-files", "post-threat-model", "post-design":
		return handle() // these ask other verbs, git, or nobody
	}
	if err := r.designGuard(); err != nil {
		return err
	}
	release, err := r.landingLock()
	if err != nil {
		return err
	}
	defer release()
	call := func() error {
		if err := r.init(); err != nil {
			return err
		}
		return handle()
	}
	switch r.verb {
	case "pr-is-draft", "pr-ci-runs", "pr-closes-issue", "ready-pr", "draft-pr":
		return r.draftGate(call)
	case "create-pr":
		if r.draft {
			return r.draftGate(call)
		}
	case "pr-checks-required":
		return r.waitForChecks(call)
	case "ref-checks-required":
		return r.refGate(call)
	case "ci-failure-excerpt":
		return handle() // never fails: it reports a missing token itself
	case "comment-pr":
		err := call()
		if err == nil && !r.dry && strings.HasPrefix(lastBodyLine(r.arg(1)), "<!--") && approvalMarker.MatchString(lastBodyLine(r.arg(1))) {
			r.warnf("pipeline-vcs: comment-pr: warning -- body ends with a hand-built talos:approval marker; " +
				"use post-approval instead to ensure correct format and label application")
		}
		return err
	}
	return call()
}

var approvalMarker = regexp.MustCompile(`^<!--` + ws + `*talos:approval\b[^>]*-->`)

func lastBodyLine(body string) string {
	body = stripRight(body)
	return strip(body[strings.LastIndex(body, "\n")+1:])
}

// prepare checks the arguments that the reference checks before it asks any
// provider, and reads the bodies they name.
func (r *run) prepare() error {
	switch r.verb {
	case "create-pr":
		if len(r.args) > 3 {
			kept := slices.Clone(r.args[:3])
			for _, arg := range r.args[3:] {
				if arg == "--draft" {
					r.draft = true
				} else {
					kept = append(kept, arg)
				}
			}
			r.args = kept
		}
		if r.arg(1) == "-" {
			title := ""
			for _, line := range strings.Split(string(r.s.stdin), "\n") {
				if !blank(line) {
					title = strings.Trim(line, " \t\n\v\f\r")
					break
				}
			}
			if title == "" {
				return r.fail(1, "no title on stdin")
			}
			r.args[1] = title
		}
		if len(r.args) < 3 {
			return r.fail(1, "usage: create-pr <branch> <title> <body-file> [--draft]")
		}
		r.loadBody(r.arg(2))
	case "create-issue":
		if len(r.args) < 2 {
			return r.fail(1, "usage: create-issue <title> <body-file> [--label <label>]...")
		}
		r.loadBody(r.arg(1))
	case "merge-pr", "rerun-ci", "enqueue-pr":
		return r.prepareSHA()
	case "ready-pr", "draft-pr":
		kept := []string{}
		for i := 0; i < len(r.args); i++ {
			if r.args[i] == "--issue" && i+1 < len(r.args) {
				i++ // for the event log of the caller
				continue
			}
			kept = append(kept, r.args[i])
		}
		r.args = kept
	case "comment-issue", "comment-pr", "edit-pr-body":
		return r.prepareComment()
	case "approve-pr", "close-issue", "mark-needs-owner":
		return r.prepareText()
	case "check-pr-body":
		if !allDigits(r.arg(0)) {
			return r.fail(2, "<pr> must be a number (got '%s')", r.arg(0))
		}
	case "list-needs-owner":
		for i := 0; i < len(r.args); i++ {
			switch r.args[i] {
			case "--json", "--clear-answered":
			case "--issue":
				i++
				if !allDigits(r.arg(i)) {
					return r.fail(1, "--issue expects an issue number (got '%s')", r.arg(i))
				}
				if slices.Contains(r.args, "--clear-answered") {
					return r.fail(1, "--issue and --clear-answered do not go together")
				}
			default:
				return r.fail(1, "unknown argument '%s'; Usage: list-needs-owner [--json] [--clear-answered] [--issue <n>]", r.args[i])
			}
		}
	case "upsert-pr-comment":
		return r.prepareUpsert()
	case "attach-files", "attach-design":
		return r.prepareAttachment()
	case "evidence-prune":
		return r.preparePrune()
	}
	return nil
}

// loadBody reads the body file of a create verb once, so that what is checked
// is what is sent. The verb itself reports a file that cannot be read.
func (r *run) loadBody(name string) {
	if data, err := r.readFile(name); err == nil {
		r.file = append([]byte{}, data...)
	}
}

// fileBody is the loaded body with LF line ends.
func (r *run) fileBody() string { return unixLines(string(r.file)) }

func unixLines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func (r *run) prepareSHA() error {
	kept := []string{}
	for i := 0; i < len(r.args); i++ {
		if r.args[i] != "--sha" {
			kept = append(kept, r.args[i])
			continue
		}
		i++
		r.sha = r.arg(i)
		if !shaPattern.MatchString(r.sha) {
			word := map[string]string{"merge-pr": "merged", "enqueue-pr": "queued", "rerun-ci": "re-run"}[r.verb]
			return r.fail(1, "--sha needs a 40-character lowercase hex commit sha (got '%s'); nothing %s", r.sha, word)
		}
	}
	r.args = kept
	if r.verb != "merge-pr" {
		return nil
	}
	return r.prepareGuard()
}

func (r *run) prepareComment() error {
	const usage = "Usage: edit-pr-body <pr> --body-file <path|->"
	if r.verb == "edit-pr-body" {
		switch {
		case !allDigits(r.arg(0)):
			return r.fail(2, "<pr> must be a number (got '%s'); %s", r.arg(0), usage)
		case len(r.args) == 2 && r.args[1] == "--body-file":
			return r.fail(2, "--body-file needs a value; %s", usage)
		case len(r.args) != 3 || r.args[1] != "--body-file":
			return r.fail(2, "the body comes only from --body-file <path|->; %s", usage)
		}
	}
	if r.arg(1) == "-" || r.arg(1) == "--body" && r.arg(2) == "-" {
		return r.fail(1, "a body of exactly '-' is not stdin; use: %s <number> --body-file - (text on stdin). Nothing posted.", r.verb)
	}
	fromFile := false
	if len(r.args) >= 3 {
		switch r.args[1] {
		case "--body-file":
			body, err := r.bodyFrom(r.args[2], "comment limit")
			if err != nil {
				return err
			}
			fromFile = true
			r.args = []string{r.args[0], body}
		case "--body":
			r.args = []string{r.args[0], r.args[2]}
		}
	}
	body := r.arg(1)
	if strings.HasPrefix(body, "--") {
		r.complain("body looks like a flag ('%s'), not comment text.", body)
		r.warnf("              Usage: %s <number> <body>            # body is POSITIONAL", r.verb)
		r.warnf("              or:    %s <number> --body-file <path>", r.verb)
		return exit(1)
	}
	if !fromFile && body != "" && !strings.ContainsAny(body, " \t\n\v\f\r") {
		if info, err := os.Stat(r.path(body)); err == nil && info.Mode().IsRegular() {
			r.complain("body looks like a file path ('%s'), not comment text.", body)
			r.warnf("pipeline-vcs:   Use --body-file to post a file:")
			r.warnf("pipeline-vcs:     %s %s --body-file %s", r.verb, r.arg(0), body)
			return exit(1)
		}
	}
	if len(r.args) < 2 {
		return r.fail(1, "a number and a body are required; nothing posted")
	}
	if err := r.bodyTooLong(body, "comment limit"); err != nil {
		return err
	}
	if left := r.leftoverVariables(body); len(left) > 0 {
		r.complain("body still contains unsubstituted template placeholder(s): %s -- nothing posted.", strings.Join(left, " "))
		r.warnf("              Export each variable before rendering the template (see SKILL.md \"Stage comment convention\").")
		return exit(1)
	}
	if r.verb == "edit-pr-body" && blank(body) {
		return r.fail(1, "the body is empty; nothing changed")
	}
	return nil
}

func (r *run) prepareText() error {
	if r.verb == "close-issue" && len(r.args) == 2 && r.args[1] == "--no-comment" {
		r.args, r.noComment = r.args[:1], true
	}
	if last := len(r.args) - 1; r.verb == "mark-needs-owner" && last >= 2 && r.args[last] == "--work-item" {
		r.args = r.args[:last] // GitHub numbers issues and pull requests together
	}
	if len(r.args) >= 3 && r.args[1] == "--body-file" {
		body, err := r.bodyFrom(r.args[2], "limit")
		if err != nil {
			return err
		}
		if err := r.bodyTooLong(body, "limit"); err != nil {
			return err
		}
		r.args = []string{r.args[0], body}
	}
	if r.verb != "mark-needs-owner" {
		return nil
	}
	const usage = "Usage: mark-needs-owner <n> <text> | <n> --body-file <path|-> [--work-item]"
	switch {
	case !allDigits(r.arg(0)):
		return r.fail(1, "<n> must be a number (got '%s')", r.arg(0))
	case len(r.args) != 2:
		return r.fail(1, "%s", usage)
	case strings.HasPrefix(r.args[1], "--"):
		return r.fail(1, "text looks like a flag ('%s'); %s", r.args[1], usage)
	case blank(r.args[1]):
		return r.fail(1, "the text is empty; nothing posted")
	}
	return r.bodyTooLong(r.args[1], "limit")
}

var (
	gateSeparators = regexp.MustCompile(`[\t-\r\x1c-\x20\x{85}\p{Z},;~"']+`)
	gateMarker     = regexp.MustCompile(`(?i)<!--` + ws + `*talos:owner-design`)
)

// designGuard refuses, under design.approval: owner, a write that would change
// the owner's gate. It keeps an honest stage from doing so by accident.
func (r *run) designGuard() error {
	if r.env("TALOS_DESIGN_SYNC") != "" || r.cfg("design.approval") != "owner" {
		return nil
	}
	var labels []string
	body := ""
	switch r.verb {
	case "label-issue", "label-pr":
		if len(r.args) > 1 {
			labels = r.args[1:]
		}
	case "create-issue":
		for i, arg := range r.args {
			if arg == "--label" {
				labels = append(labels, r.arg(i+1))
			}
		}
		body = string(r.file)
	case "create-pr":
		body = string(r.file)
	case "upsert-pr-comment":
		body = r.upsert.body
	case "comment-issue", "comment-pr", "edit-pr-body", "close-issue", "approve-pr", "mark-needs-owner":
		body = r.arg(1)
	default:
		return nil
	}
	why := ""
	for _, label := range labels {
		for _, name := range gateSeparators.Split(strings.ToLower(label), -1) {
			if name == "design:review" || name == "design:approved" || name == "design:changes" {
				why = "it names a design:review, design:approved or design:changes label"
			}
		}
	}
	if why == "" && gateMarker.MatchString(body) {
		why = "the text holds, or reads back as, the marker of the design gate"
	}
	if why == "" {
		return nil
	}
	return r.fail(1, "refused: %s. With design.approval: owner, only the owner decides on a design. Nothing changed.", why)
}

// landingLock serializes the writers that a guarded merge depends on across the
// linked worktrees of a repository. It is no lock on anyone else.
func (r *run) landingLock() (release func(), err error) {
	release = func() {}
	switch r.verb {
	case "merge-pr", "label-pr", "label-issue", "disarm-pr":
	case "list-needs-owner":
		if !slices.Contains(r.args, "--clear-answered") {
			return release, nil
		}
	default:
		return release, nil
	}
	if r.dry {
		return release, nil
	}
	dir, ok := r.commonDir()
	if !ok && !r.guarded {
		return release, nil // a verb on its own can run outside a checkout
	}
	if ok {
		release, ok = r.lock(filepath.Join(dir, "talos-landing"), 10)
	}
	if !ok {
		return release, r.fail(5, "landing lock unavailable; nothing written")
	}
	return release, nil
}

func (r *run) resolveRepo() error {
	repo := r.repository()
	if repo == "" {
		return exit(1)
	}
	r.println(repo)
	return nil
}

// ── issues: reads ───────────────────────────────────────────────────────────

func loginOf(v any) any { return newObject("login", text(field(v, "user.login"))) }

func (r *run) listIssues() error {
	if slices.Contains(r.args, "--issue") {
		return r.listOneIssue()
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues?state=open&per_page=100 (paginated via Link headers until exhausted)")
		return nil
	}
	got, ok := r.pages(r.api+"/issues?state=open&per_page=100", listing{})
	if !ok {
		return exit(1)
	}
	out := []any{}
	for _, item := range got.items {
		o, isObject := item.(*object)
		if !isObject {
			return r.fail(1, "unreadable issue list")
		}
		if o.has("pull_request") {
			continue
		}
		entry := newObject("number", o.get("number"), "title", orElse(o, "title", ""), "labels", labelObjects(o))
		if r.arg(0) != "--no-body" {
			entry.set("body", text(o.get("body")))
		}
		entry.set("author", loginOf(o))
		out = append(out, entry)
	}
	r.println(dumps(out))
	return nil
}

func (r *run) listOneIssue() error {
	n, noBody := "", false
	for i := 0; i < len(r.args); i++ {
		switch r.args[i] {
		case "--issue":
			i++
			n = r.arg(i)
		case "--no-body":
			noBody = true
		default:
			return r.fail(1, "--issue takes one number and --no-body, got '%s'", r.args[i])
		}
	}
	if !allDigits(n) {
		return r.fail(1, "--issue expects an issue number, got '%s'", n)
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues/" + n + " (one issue, with its assignees)")
		return nil
	}
	o, found, err := r.oneIssue(n)
	if err != nil {
		return err
	}
	if !found || o.has("pull_request") || strings.EqualFold(text(o.get("state")), "closed") {
		r.printf("[]")
		return nil
	}
	entry := newObject("number", o.get("number"), "title", text(o.get("title")), "labels", labelObjects(o))
	if !noBody {
		entry.set("body", text(o.get("body")))
	}
	assignees := []any{}
	for _, who := range listOf(o.get("assignees")) {
		assignees = append(assignees, newObject("login", field(who, "login")))
	}
	entry.set("author", loginOf(o))
	entry.set("assignees", assignees)
	r.printf("%s", dumps([]any{entry}))
	return nil
}

// oneIssue reads one issue; found is false when there is no such number.
func (r *run) oneIssue(n string) (o *object, found bool, err error) {
	res := r.get(r.api + "/issues/" + n)
	if !res.ok {
		if res.status == http.StatusNotFound {
			return nil, false, nil
		}
		return nil, false, exit(1)
	}
	v, decodeErr := decodeJSON(res.body)
	o, isObject := v.(*object)
	if _, numbered := intOf(field(v, "number")); decodeErr != nil || !isObject || !numbered {
		return nil, false, r.fail(1, "unreadable answer for issue #%s", n)
	}
	return o, true, nil
}

func (r *run) viewIssue() error {
	n := r.arg(0)
	spec, since := false, false
	for i := 1; i < len(r.args); i++ {
		spec = spec || r.args[i] == "--spec"
		since = since || r.args[i] == "--since-stage"
	}
	if err := r.number("issue", n); err != nil {
		return err
	}
	at := r.api + "/issues/" + n
	if r.dry {
		switch {
		case spec:
			r.println("[dry-run] GET " + at + "; read-comments " + n + " (filter to latest **PM spec:** comment, bare or under the pm or threat stage header line, dropping talos: markers and **Agent:** verdicts)")
		case since:
			r.println("[dry-run] GET " + at + "; read-comments " + n + " (keep the latest **PM spec:** / **Agent:** comment and the comments after it)")
		default:
			r.println("[dry-run] GET " + at + "; GET " + at + "/comments (paginated)")
		}
		return nil
	}
	issue, err := r.fetch(at)
	if err != nil {
		return err
	}
	if spec || since {
		comments, stderr, ok := r.askComments(n)
		r.stderr.WriteString(stderr)
		if !ok {
			return exit(1)
		}
		if spec {
			return r.specAnswer(n, issue, comments)
		}
		r.sinceStage(issue, comments)
		return nil
	}
	comments, ok := r.comments(n)
	if !ok {
		return exit(1)
	}
	for _, c := range comments {
		if o, isObject := c.(*object); isObject {
			o.set("url", orElse(o, "html_url", ""))
		}
	}
	r.println(dumps(newObject("title", orEmpty(issue, "title"), "body", text(field(issue, "body")),
		"state", orEmpty(issue, "state"), "labels", labelObjects(issue), "comments", comments)))
	return nil
}

func (r *run) readComments() error {
	n := r.arg(0)
	if n == "" {
		return r.fail(1, "missing issue/PR number")
	}
	if err := r.number("issue", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues/" + n + "/comments?per_page=100 (paginated)")
		return nil
	}
	comments, ok := r.comments(n)
	if !ok {
		return r.fail(1, "could not fetch issue #%s data", n)
	}
	r.printf("%s", dumps(newObject("comments", comments)))
	return nil
}

var (
	positiveNumber = regexp.MustCompile(`^[1-9][0-9]*$`)
	digestPattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// previousComment prints the one comment whose SHA-256 the caller names.
func (r *run) previousComment() error {
	if !positiveNumber.MatchString(r.arg(0)) || !digestPattern.MatchString(r.arg(1)) {
		r.warnf("pipeline-vcs: usage: previous-comment <pr> <sha256>")
		return exit(2)
	}
	out, stderr, code := r.ask("read-comments", r.arg(0))
	r.stderr.WriteString(stderr)
	if code != 0 {
		return exit(code)
	}
	doc, err := decodeJSON([]byte(out))
	if err != nil {
		return exit(1)
	}
	for _, c := range listOf(field(doc, "comments")) {
		body, ok := field(c, "body").(string)
		if sum := sha256.Sum256([]byte(body)); ok && hex.EncodeToString(sum[:]) == r.arg(1) {
			r.printf("%s", body)
			return nil
		}
	}
	return exit(1)
}

func (r *run) checkEpic() error {
	n := r.arg(0)
	if n == "" {
		return r.fail(1, "missing issue number")
	}
	if err := r.number("issue", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues/" + n + " | scan for unticked '- [ ]' checklist lines")
		return nil
	}
	issue, err := r.fetch(r.api + "/issues/" + n)
	if err != nil {
		return err
	}
	open := untickedPattern.FindAllStringSubmatch(shown(issue, "body"), -1)
	for _, m := range open {
		r.println(strip(m[1]))
	}
	if len(open) > 0 {
		return exit(1)
	}
	return nil
}

func (r *run) hasSpec() error {
	n := r.arg(0)
	if n == "" {
		return r.fail(1, "missing issue number")
	}
	if r.dry {
		r.println("[dry-run] has-spec: view-issue " + n + " | scan for an 'acceptance criteria' heading with a checklist item, or a spec:ready label")
		return nil
	}
	out, stderr, code := r.ask("view-issue", n)
	r.stderr.WriteString(stderr)
	doc, err := decodeJSON([]byte(out))
	if code != 0 || err != nil {
		return r.fail(1, "could not fetch issue #%s", n)
	}
	if !hasSpec(text(field(doc, "body")), labelNames(field(doc, "labels"))) {
		return exit(1)
	}
	return nil
}

// batchMembers lists the open epic members that are batched into a lead issue.
func (r *run) batchMembers() error {
	lead := r.arg(0)
	if !allDigits(lead) {
		return r.fail(2, "usage: batch-members <lead>")
	}
	if r.dry {
		r.println("[dry-run] list-issues, then the open issues with a line 'Batched into: #" + lead + "'")
		return nil
	}
	r.args = nil
	out, err := r.captureOut(r.listIssues)
	doc, decodeErr := decodeJSON([]byte(out))
	line := compile(`(?m)^[ \t]*Batched into:[ \t]*#` + lead + `(?:[^0-9]|\z)`)
	if err != nil || decodeErr != nil || line == nil {
		return r.fail(3, "could not read the issue list")
	}
	var members []int64
	for _, item := range listOf(doc) {
		n, ok := intOf(field(item, "number"))
		epic := slices.ContainsFunc(labelNames(field(item, "labels")), func(name string) bool { return strings.HasPrefix(name, "epic:") })
		if ok && epic && line.MatchString(text(field(item, "body"))) {
			members = append(members, n)
		}
	}
	slices.Sort(members)
	for _, n := range slices.Compact(members) {
		r.println(strconv.FormatInt(n, 10))
	}
	return nil
}

// since parses the only option of the scoreboard reads.
func (r *run) since() (string, error) {
	if len(r.args) == 0 {
		return "", nil
	}
	if len(r.args) == 2 && r.args[0] == "--since" && len(r.args[1]) == 10 {
		if _, err := time.Parse("2006-01-02", r.args[1]); err == nil {
			return r.args[1], nil
		}
	}
	return "", r.fail(1, "usage: %s [--since YYYY-MM-DD]", r.verb)
}

func (r *run) listCommits() error {
	since, err := r.since()
	if err != nil {
		return err
	}
	path := r.api + "/commits?per_page=100"
	if r.a.base != "" {
		path += "&sha=" + escape(r.a.base, "/")
	}
	if since != "" {
		path += "&since=" + since + "T00:00:00Z"
	}
	if r.dry {
		r.printf("[dry-run] GET %s (paginated via Link headers, up to %d pages)\n", path, readMaxPages)
		return nil
	}
	got, ok := r.pages(path, listing{max: readMaxPages, noun: "commits", strict: true})
	if !ok {
		return exit(1)
	}
	out := []any{}
	for _, c := range got.items {
		message, hasMessage := field(c, "commit.message").(string)
		date, hasDate := field(c, "commit.committer.date").(string)
		sha, hasSHA := field(c, "sha").(string)
		if !hasMessage || !hasDate || !hasSHA {
			return r.fail(1, "unreadable commit list")
		}
		subject := ""
		if lines := splitLines(message); len(lines) > 0 {
			subject = lines[0]
		}
		out = append(out, newObject("sha", sha, "subject", subject, "date", date))
	}
	r.println(dumps(out))
	return nil
}

var regressesPattern = regexp.MustCompile(`^\*\*Regresses:\*\*` + ws + `+#([0-9]+)`)

func (r *run) listRegresses() error {
	since, err := r.since()
	if err != nil {
		return err
	}
	path := r.api + "/issues?state=all&per_page=100"
	if since != "" {
		path += "&since=" + since + "T00:00:00Z"
	}
	if r.dry {
		r.printf("[dry-run] GET %s (paginated via Link headers, up to %d pages) | the **Regresses:** lines\n", path, readMaxPages)
		return nil
	}
	got, ok := r.pages(path, listing{max: readMaxPages, noun: "issues and PRs", strict: true})
	if !ok {
		return exit(1)
	}
	out := []any{}
	for _, item := range got.items {
		o, isObject := item.(*object)
		date, dated := o.get("created_at").(string)
		if !isObject || !dated || !o.has("number") {
			return r.fail(1, "unreadable issue or PR list")
		}
		kind := "issue"
		if o.has("pull_request") {
			kind = "pr"
		}
		if since != "" && firstRunes(date, 10) < since {
			continue
		}
		for _, line := range splitLines(text(o.get("body"))) {
			if m := regressesPattern.FindStringSubmatch(line); m != nil {
				n, err := strconv.ParseInt(m[1], 10, 64)
				if err != nil {
					return r.fail(1, "unreadable issue or PR list")
				}
				out = append(out, newObject("number", o.get("number"), "kind", kind, "date", date, "regresses", n))
			}
		}
	}
	r.println(dumps(out))
	return nil
}

const sprintQuery = `query($owner: String!, $num: Int!, $after: String) {
  repositoryOwner(login: $owner) { ... on ProjectV2Owner { projectV2(number: $num) {
    items(first: 100, after: $after) {
      nodes {
        content { __typename ... on Issue { number state repository { nameWithOwner } } }
        fieldValues(first: 50) { nodes { __typename ... on ProjectV2ItemFieldIterationValue {
          startDate duration field { ... on ProjectV2IterationField { name } } } } }
      }
      pageInfo { hasNextPage endCursor }
    } } } } }`

type sprintItem struct {
	content any
	values  []any
}

// listSprint reads every page of a project board and prints the open issues of
// this repository in the iteration that covers today.
func (r *run) listSprint() error {
	number, repo := r.cfg("board.project_number"), r.repository()
	owner := r.cfg("board.owner")
	if owner == "" {
		owner, _, _ = strings.Cut(repo, "/")
	}
	limit, err := strconv.Atoi(r.env("TALOS_BOARD_MAX_PAGES"))
	if err != nil || limit <= 0 {
		limit = 50
	}
	project, err := strconv.Atoi(number)
	if err != nil || !allDigits(number) {
		return r.fail(1, "board.project_number is not set")
	}
	if repo == "" {
		return r.fail(1, "cannot determine the repository (set vcs.repo)")
	}
	if r.dry {
		r.printf("[dry-run] POST graphql repositoryOwner(%s).projectV2(%d).items (100 a page, up to %d pages) | the open issues of %s in the current iteration\n", owner, project, limit, repo)
		return nil
	}
	if r.cfg("board.token_command") != "" {
		// The caller runs the command and hands its token over.
		token := r.env("TALOS_BOARD_TOKEN")
		if token == "" {
			return r.fail(1, "reason=board-token-command-failed (board.token_command failed or printed no token)")
		}
		if err := r.useToken(token); err != nil {
			return err
		}
	}
	var items []sprintItem
	var after any
	for page := 1; ; page++ {
		if page > limit {
			return r.fail(1, "read stopped at the %d-page cap; a partial sprint is not printed", limit)
		}
		res := r.write(http.MethodPost, "graphql", newObject("query", sprintQuery,
			"variables", newObject("owner", owner, "num", project, "after", after)))
		if !res.ok {
			return exit(1)
		}
		doc, err := decodeJSON(res.body)
		board := field(doc, "data.repositoryOwner.projectV2.items")
		info, readable := field(board, "pageInfo").(*object)
		nodes, listedNodes := field(board, "nodes").([]any)
		cursor := text(info.get("endCursor"))
		more := info.get("hasNextPage") == true
		if err != nil || !readable || more && cursor == "" {
			return r.fail(1, "project #%d of '%s' could not be read", project, owner)
		}
		if !listedNodes || field(doc, "errors") != nil && len(listOf(field(doc, "errors"))) > 0 {
			r.warnf("pipeline-next: sprint-items: the board answer is not readable")
			return exit(1)
		}
		for _, node := range nodes {
			item := sprintItem{content: field(node, "content")}
			for _, v := range listOf(field(node, "fieldValues.nodes")) {
				if text(field(v, "__typename")) == "ProjectV2ItemFieldIterationValue" {
					item.values = append(item.values, v)
				}
			}
			items = append(items, item)
		}
		if !more {
			break
		}
		after = cursor
	}
	found, ok := currentSprint(items, repo, r.cfg("board.iteration_field"), r.today())
	if !ok {
		r.warnf("pipeline-next: sprint-items: the board answer is not readable")
		return exit(1)
	}
	list := []any{}
	for _, n := range found {
		list = append(list, n)
	}
	r.println(dumps(newObject("issues", list)))
	return nil
}

// today is the date in UTC; TALOS_NOW, an epoch, stands in for the clock.
func (r *run) today() time.Time {
	now := time.Now()
	if v := r.env("TALOS_NOW"); allDigits(v) && len(v) <= 11 {
		if epoch, err := strconv.ParseInt(v, 10, 64); err == nil {
			now = time.Unix(epoch, 0)
		}
	}
	return now.UTC().Truncate(24 * time.Hour)
}

func currentSprint(items []sprintItem, repo, name string, today time.Time) ([]int64, bool) {
	for _, item := range items {
		for _, v := range item.values {
			if name == "" {
				name = text(field(v, "field.name"))
			}
		}
	}
	var found []int64
	for _, item := range items {
		n, numbered := intOf(field(item.content, "number"))
		if text(field(item.content, "__typename")) != "Issue" || text(field(item.content, "state")) != "OPEN" || !numbered || n <= 0 {
			continue
		}
		if !strings.EqualFold(text(field(item.content, "repository.nameWithOwner")), repo) {
			continue
		}
		for _, v := range item.values {
			if text(field(v, "field.name")) != name {
				continue
			}
			start, err := time.Parse("2006-01-02", text(field(v, "startDate")))
			days, ok := intOf(field(v, "duration"))
			if err != nil || !ok {
				return nil, false
			}
			if gone := int64(today.Sub(start) / (24 * time.Hour)); !today.Before(start) && gone < days {
				found = append(found, n)
				break
			}
		}
	}
	slices.Sort(found)
	return slices.Compact(found), true
}

// ── issues: writes ──────────────────────────────────────────────────────────

// comment posts on an issue or a pull request; GitHub keeps both as issues.
func (r *run) comment() error {
	n, body := r.arg(0), r.arg(1)
	kind, tag, path := "issue", "issue", "/issues/"
	if r.verb == "comment-pr" {
		kind, tag, path = "PR", "pr", "/pulls/"
	}
	if err := r.number(kind, n); err != nil {
		return err
	}
	if r.dry {
		if r.allowClosed {
			r.println("[dry-run] POST " + r.api + "/issues/" + n + "/comments body=" + body + " (--allow-closed; URL on stdout)")
		} else {
			r.println("[dry-run] GET " + r.api + path + n + " (state check); POST " + r.api + "/issues/" + n + "/comments body=" + body + " (URL on stdout)")
		}
		return nil
	}
	unverified := false
	if !r.allowClosed {
		var target any
		r.capture(func() {
			if res := r.get(r.api + path + n); res.ok {
				target, _ = decodeJSON(res.body)
			}
		})
		switch {
		case target == nil:
			r.warnf("pipeline-vcs: warning: could not determine state of %s #%s — proceeding", kind, n)
			unverified = true
		case text(field(target, "state")) == "closed" && field(target, "merged_at") == nil:
			if kind == "PR" {
				r.warnf("pipeline-vcs: comment-pr: PR #%s is CLOSED (not merged) — use --allow-closed to override", n)
			} else {
				r.warnf("pipeline-vcs: comment-issue: issue #%s is CLOSED (use --allow-closed to override)", n)
			}
			return exit(1)
		}
	}
	link, ok := r.postComment(n, body)
	if !ok {
		return exit(1)
	}
	r.println(link)
	if unverified {
		r.println("talos:comment-state-unverified target=" + tag + "#" + n + " reason=state-check-failed")
	}
	return nil
}

// postComment returns the URL of the new comment, "" when GitHub gave none.
func (r *run) postComment(n, body string) (string, bool) {
	res := r.write(http.MethodPost, r.api+"/issues/"+n+"/comments", newObject("body", body))
	if !res.ok {
		return "", false
	}
	v, _ := decodeJSON(res.body)
	return shown(v, "html_url"), true
}

func (r *run) closeIssue() error {
	n, body := r.arg(0), r.arg(1)
	if body == "" {
		body = "resolved"
	}
	if err := r.number("issue", n); err != nil {
		return err
	}
	at := r.api + "/issues/" + n
	if r.dry {
		if r.noComment {
			r.println("[dry-run] PATCH " + at + " state=closed (--no-comment)")
		} else {
			r.println("[dry-run] POST " + at + "/comments body=" + body + "; PATCH " + at + " state=closed")
		}
		return nil
	}
	if !r.noComment {
		if _, ok := r.postComment(n, body); !ok {
			return exit(1)
		}
	}
	if !r.write(http.MethodPatch, at, newObject("state", "closed")).ok {
		return exit(1)
	}
	r.println("Closed issue #" + n)
	return nil
}

func approvalLabel(label string) bool {
	switch label {
	case "qa:pass", "review:approved", "security:approved", "adversarial:approved", "docs:done":
		return true
	}
	return false
}

// editLabels adds in one request and removes one label at a time, so that a
// change someone else makes meanwhile is never overwritten.
func (r *run) editLabels() error {
	kind, usage := "issue", r.verb+" <n> [--add <label>]... [--remove <label>]..."
	if r.verb == "label-pr" {
		kind = "PR"
	}
	n := r.arg(0)
	var add, remove []string
	needsMarker := false
	for i := 1; i < len(r.args); i++ {
		switch arg := r.args[i]; {
		case arg == "--add" || arg == "--remove":
			i++
			if i >= len(r.args) {
				return r.fail(2, "%s needs a value; Usage: %s", arg, usage)
			}
			if arg == "--add" {
				add = append(add, r.args[i])
			} else {
				remove = append(remove, r.args[i])
			}
		case arg == "--require-marker" && kind == "PR":
			needsMarker = true
		default:
			add = append(add, arg)
		}
	}
	if err := r.number(kind, n); err != nil {
		return err
	}
	if needsMarker && slices.ContainsFunc(add, approvalLabel) && !r.dry {
		return r.fail(1, "--require-marker is an approval check of the common Talos logic, which has to pass before this call; label not applied")
	}
	at := r.api + "/issues/" + n + "/labels"
	if r.dry {
		list := func(labels []string) string {
			if len(labels) == 0 {
				return "<none>"
			}
			return strings.Join(labels, " ")
		}
		r.println("[dry-run] POST " + at + " labels=" + list(add) + "; DELETE " + at + "/<label> for: " + list(remove))
		return nil
	}
	if len(add) > 0 && !r.write(http.MethodPost, at, newObject("labels", add)).ok {
		return exit(1)
	}
	for _, label := range remove {
		var res reply
		said := r.capture(func() {
			res = r.send(query{method: http.MethodDelete, path: at + "/" + escape(label, "")})
		})
		if !res.ok && res.status != http.StatusNotFound {
			r.stderr.WriteString(said)
			return exit(1)
		}
	}
	r.println("Labels updated on " + kind + " #" + n)
	return nil
}

func (r *run) createIssue() error {
	title := r.arg(0)
	labels := []string{}
	for i := 2; i < len(r.args); i++ {
		if r.args[i] != "--label" {
			continue
		}
		i++
		if i >= len(r.args) {
			return r.fail(2, "--label needs a value; Usage: create-issue <title> <body-file> [--label <label>]...")
		}
		labels = append(labels, r.args[i])
	}
	if r.dry {
		shownLabels := strings.Join(labels, " ")
		if shownLabels == "" {
			shownLabels = "<none>"
		}
		r.println("[dry-run] POST " + r.api + "/issues title=" + title + " labels=" + shownLabels)
		return nil
	}
	if r.file == nil {
		return r.fail(1, "cannot read '%s'", r.arg(1))
	}
	res := r.write(http.MethodPost, r.api+"/issues", newObject("title", title, "body", r.fileBody(), "labels", labels))
	if !res.ok {
		return exit(1)
	}
	issue, err := decodeJSON(res.body)
	if err != nil {
		return r.fail(1, "GitHub's answer is not valid JSON; look the issue up before creating it again")
	}
	link := shown(issue, "html_url")
	if link == "" {
		link = shown(issue, "url")
	}
	n := shown(issue, "number")
	if link == "" {
		link = n
	}
	r.println(link)
	r.quietly(func() { r.assignIssue(n) })
	r.boardNotice(n, labels)
	return nil
}

// quietly sends what fn prints to stderr.
func (r *run) quietly(fn func()) {
	outer := r.stdout
	r.stdout = r.stderr
	fn()
	r.stdout = outer
}

// boardNotice puts a new pipeline issue on the project board through the
// board code the caller wired in (#1770); the move itself is not this
// package's work. A board that could not take it never fails the verb: it is
// one `warn reason=board-add-failed issue=N cause=<word>` line, the cause a
// fixed word (board-unavailable when no board code was wired in).
func (r *run) boardNotice(n string, labels []string) {
	if n == "" || strings.EqualFold(r.cfg("board.enabled"), "false") || r.cfg("board.project_number") == "" {
		return
	}
	if !slices.ContainsFunc(labels, func(label string) bool {
		switch label {
		case "pipeline:blocked", "pipeline:dev", "pipeline:confirmed", "pipeline:ready":
			return true
		}
		return false
	}) {
		return
	}
	cause := "board-unavailable"
	if issue, err := strconv.Atoi(n); err != nil || issue <= 0 {
		cause = "unverified"
	} else if r.a.boardAdd != nil {
		err := r.a.boardAdd(r.ctx, issue, slices.Clone(labels))
		if err == nil {
			return
		}
		cause = "unverified"
		var named interface{ Cause() string }
		if errors.As(err, &named) && causeWord.MatchString(named.Cause()) {
			cause = named.Cause()
		}
	}
	r.warnf("warn reason=board-add-failed issue=%s cause=%s", n, cause)
}

// causeWord is the shape of a cause that may be printed: a fixed word.
var causeWord = regexp.MustCompile(`^[a-z][a-z-]{0,39}$`)

// postSection publishes the latest trusted PM spec with the new section.
func (r *run) postSection() error {
	n := r.arg(0)
	if !allDigits(n) || len(r.args) != 3 || r.args[1] != "--body-file" {
		return r.fail(2, "Usage: %s <n> --body-file <path|->", r.verb)
	}
	section, err := r.bodyFrom(r.args[2], "limit")
	if err != nil {
		return err
	}
	section = strings.TrimRight(unixLines(section), "\n")
	design, heading := r.verb == "post-design", "## Threat model"
	if design {
		heading = "## Design"
	}
	if !slices.ContainsFunc(strings.Split(section, "\n"), func(line string) bool { return strings.Trim(line, " \t") == heading }) {
		return r.fail(1, "the body has no `%s` line; nothing posted.", heading)
	}
	if design && proposal.HoldsThreat(section) {
		return r.fail(1, "the section holds a threat model or HTML heading; only the threat stage writes one. Nothing posted.")
	}
	if r.dry {
		r.println("[dry-run] view-issue " + n + " --spec; then comment-issue " + n + " (the latest PM spec, a blank line, the section)")
		return nil
	}
	view := r.s.start("view-issue", []string{n, "--spec"})
	view.reviewMode = "0"
	if design {
		view.reviewMode = proposal.ReviewMode(r.cfg("design.approval"))
	}
	code := view.main()
	r.stderr.Write(view.stderr.Bytes())
	doc, decodeErr := decodeJSON(view.stdout.Bytes())
	if code != 0 || decodeErr != nil {
		return r.fail(1, "could not read the spec of issue #%s; nothing posted.", n)
	}
	specs := listOf(field(doc, "comments"))
	at := -1
	body := ""
	if len(specs) > 0 {
		body = bodyOf(specs[len(specs)-1])
		at = strings.Index(body, specLead)
	}
	if at < 0 {
		return r.fail(1, "issue #%s has no PM spec comment; nothing posted.", n)
	}
	spec := unixLines(body[at:])
	var combined string
	if design {
		version, ok := intOf(field(doc, "design_version"))
		if !ok {
			return r.fail(1, "could not read the design history of issue #%s; nothing posted.", n)
		}
		history := proposal.History{Version: int(version), Owner: r.cfg("design.approval") == "owner", Base: r.baseBranch(), Git: func(args ...string) string {
			out, code := r.git(args...)
			if code != 0 {
				return ""
			}
			return out
		}}
		for _, note := range listOf(field(doc, "design_comments")) {
			history.Note(bodyOf(note))
		}
		combined, err = history.Publish(spec, section)
		if err != nil {
			return r.fail(1, "%s", err)
		}
		if combined == "" {
			r.println("post-design: unchanged proposal for #" + n)
			return nil
		}
	} else {
		gap := "\n\n"
		if strings.HasSuffix(spec, "\n\n") {
			gap = ""
		} else if strings.HasSuffix(spec, "\n") {
			gap = "\n"
		}
		combined = spec + gap + section
	}
	if err := r.bodyTooLong(combined, "limit"); err != nil {
		return err
	}
	r.verb, r.args = "comment-issue", []string{n, combined}
	if err := r.designGuard(); err != nil {
		return err
	}
	if err := r.init(); err != nil {
		return err
	}
	return r.comment()
}

// ── identity and assignment ─────────────────────────────────────────────────

func (r *run) printUser() error {
	if r.dry {
		r.println("[dry-run] GET user")
		return nil
	}
	login, state := r.currentUser()
	switch state {
	case identityKnown:
		r.println(login)
		return nil
	case identityFailed:
		return exit(4)
	case identityRefused:
		return exit(3)
	}
	return exit(1)
}

func (r *run) userID() error {
	login := r.arg(0)
	if strings.ContainsAny(login, "@[].") || !validLogin(login) {
		return r.fail(1, "not a user login")
	}
	if r.dry {
		r.println("[dry-run] GET users/" + login)
		return nil
	}
	user, err := r.fetch("users/" + login)
	if err != nil {
		return err
	}
	id, ok := intOf(field(user, "id"))
	if !ok || id <= 0 {
		return exit(1)
	}
	r.println(strconv.FormatInt(id, 10))
	return nil
}

// assignees reads who has an issue or pull request.
func (r *run) assignees(n string) ([]string, bool) {
	res := r.get(r.api + "/issues/" + n)
	if !res.ok {
		return nil, false
	}
	v, err := decodeJSON(res.body)
	if _, isObject := v.(*object); err != nil || !isObject {
		return nil, false
	}
	var out []string
	for _, who := range listOf(field(v, "assignees")) {
		if login := text(field(who, "login")); !blank(login) {
			out = append(out, login)
		}
	}
	return out, true
}

func hasLogin(logins []string, login string) bool {
	return slices.ContainsFunc(logins, func(l string) bool { return strings.EqualFold(l, login) })
}

// wantedAssignee is issues.assignee, "" when assignment is off.
func (r *run) wantedAssignee(verb string) string {
	want := strings.Trim(r.cfg("issues.assignee"), " \t\n\v\f\r")
	if want == "" {
		r.warnf("pipeline-vcs: %s: issues.assignee is empty -- treating it as 'none' (not assigning); remove the key for 'self'", verb)
	}
	if strings.EqualFold(want, "none") {
		return ""
	}
	return want
}

// assignIssue and assignPR never fail the verb that asked: every problem is a
// warning, and success is printed only after it was read back.
func (r *run) assignIssue(n string) { r.assign("assign-issue", n) }

func (r *run) assignPR(n string) { r.assign("assign-pr", n) }

func (r *run) assign(verb, n string) {
	want := r.wantedAssignee(verb)
	if want == "" {
		return
	}
	pull := verb == "assign-pr"
	if !allDigits(n) {
		kind := "issue"
		if pull {
			kind = "PR"
		}
		r.warnf("pipeline-vcs: %s: WARNING -- %s number must be an integer, got '%s'; not assigned", verb, kind, n)
		return
	}
	if r.dry {
		if pull {
			r.printf("[dry-run] assign-pr #%s: read the assignees; unless '%s' is one, add it and read it back\n", n, want)
		} else {
			r.printf("[dry-run] assign-issue #%s: read the current assignee; if empty, assign '%s' and read it back\n", n, want)
		}
		return
	}
	var current []string
	ok := false
	r.capture(func() { current, ok = r.assignees(n) })
	switch {
	case !ok && pull:
		r.warnf("pipeline-vcs: assign-pr: WARNING -- could not read #%s's assignees; leaving them untouched", n)
		return
	case !ok:
		r.warnf("pipeline-vcs: assign-issue: WARNING -- could not read #%s's current assignee; leaving it untouched", n)
		return
	case !pull && len(current) > 0:
		r.warnf("pipeline-vcs: assign-issue: #%s already assigned to %s; preserving", n, strings.Join(current, ","))
		return
	}
	hint := "; Talos routes only assigned issues, so #" + n + " will not route until it is assigned (or run: talos.sh claim " + n + ")"
	if pull {
		hint = ""
	}
	id := want
	if strings.EqualFold(want, "self") {
		if id = strings.Trim(r.cfg("identity.name"), " \t\n\v\f\r"); id == "" {
			id, _ = r.currentUser()
		}
		if id == "" {
			r.warnf("pipeline-vcs: %s: WARNING -- could not resolve the operator identity (issues.assignee: self); #%s left unassigned%s", verb, n, hint)
			return
		}
	}
	if pull && hasLogin(current, id) {
		r.warnf("pipeline-vcs: assign-pr: #%s already assigned to %s", n, id)
		return
	}
	var res reply
	said := r.capture(func() {
		// This adds to the list; a PATCH of the issue would replace it.
		res = r.write(http.MethodPost, r.api+"/issues/"+n+"/assignees", newObject("assignees", []string{id}))
	})
	if !res.ok {
		r.warnf("pipeline-vcs: %s: WARNING -- could not assign #%s to '%s': %s%s", verb, n, id, lastBodyLine(said), hint)
		return
	}
	r.capture(func() { current, ok = r.assignees(n) })
	if !ok || !hasLogin(current, id) {
		r.warnf("pipeline-vcs: %s: WARNING -- '%s' is not #%s's assignee on read-back (not assignable in this project?); left unassigned%s", verb, id, n, hint)
		return
	}
	r.printf("%s: #%s assigned to %s\n", verb, n, id)
}

func (r *run) issueAssignees() error {
	n := r.arg(0)
	if !allDigits(n) {
		return r.fail(1, "issue number must be an integer, got '%s'", n)
	}
	if r.dry {
		r.println("[dry-run] issue-assignees #" + n + ": read the assignees")
		return nil
	}
	logins, ok := r.assignees(n)
	if !ok {
		return r.fail(1, "could not read #%s's assignees", n)
	}
	for _, login := range logins {
		r.println(login)
	}
	return nil
}

func (r *run) unassignIssue() error {
	n, login := r.arg(0), r.arg(1)
	if !allDigits(n) {
		return r.fail(1, "issue number must be an integer, got '%s'", n)
	}
	if login == "" {
		return r.fail(1, "usage: unassign-issue <n> <login>")
	}
	if r.dry {
		r.println("[dry-run] unassign-issue #" + n + ": read the assignees; if '" + login + "' is one, remove it and read it back")
		return nil
	}
	var current []string
	ok := false
	r.capture(func() { current, ok = r.assignees(n) })
	if !ok {
		return r.fail(1, "WARNING -- could not read #%s's assignees; nothing changed", n)
	}
	if !hasLogin(current, login) {
		r.println("unassign-issue: #" + n + " not assigned to " + login)
		return nil
	}
	var res reply
	said := r.capture(func() {
		res = r.write(http.MethodDelete, r.api+"/issues/"+n+"/assignees", newObject("assignees", []string{login}))
	})
	if !res.ok {
		return r.fail(1, "WARNING -- could not unassign '%s' from #%s: %s", login, n, lastBodyLine(said))
	}
	r.capture(func() { current, ok = r.assignees(n) })
	if !ok {
		return r.fail(1, "WARNING -- could not read #%s back; it is not known whether '%s' is still assigned", n, login)
	}
	if hasLogin(current, login) {
		return r.fail(1, "WARNING -- '%s' is still #%s's assignee on read-back", login, n)
	}
	r.println("unassign-issue: #" + n + " unassigned " + login)
	return nil
}

func (r *run) listAssignees() error {
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues?state=open&per_page=100 (paginated; assignees per issue)")
		return nil
	}
	got, ok := r.pages(r.api+"/issues?state=open&per_page=100", listing{})
	if !ok {
		return exit(1)
	}
	out := newObject()
	for _, item := range got.items {
		o, isObject := item.(*object)
		n, numbered := intOf(o.get("number"))
		if !isObject || !numbered || o.has("pull_request") {
			continue
		}
		logins := []string{}
		for _, who := range listOf(o.get("assignees")) {
			if login := text(field(who, "login")); login != "" {
				logins = append(logins, login)
			}
		}
		if len(logins) > 0 {
			out.set(strconv.FormatInt(n, 10), logins)
		}
	}
	r.println(dumps(out))
	return nil
}

// ── attempts ────────────────────────────────────────────────────────────────

func (r *run) readAttempt() error {
	n := r.arg(0)
	if n == "" {
		return r.fail(1, "missing issue number")
	}
	if err := r.number("issue", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] read-attempt " + n + ": GET " + r.api + "/issues/" + n + "/comments (paginated) and extract the last talos:attempt marker")
		return nil
	}
	found, err := r.attemptOf(n)
	if err != nil {
		return err
	}
	r.println(found.String())
	return nil
}

func (r *run) attemptOf(n string) (attempt, error) {
	comments, ok := r.comments(n)
	if !ok {
		r.warnf("pipeline-vcs: read-attempt: could not fetch issue #%s data", n)
		return attempt{}, exit(1)
	}
	return r.newestAttempt(comments)
}

// ceiling is a limits.* value; one that is no number allows nothing.
func (r *run) ceiling(key string) int64 {
	n, err := strconv.ParseInt(r.cfg(key), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (r *run) attemptsBlocked(count, total int64, stage string, replay bool) bool {
	maxTotal, maxStage := r.ceiling("limits.max_total_dispatches"), r.ceiling("limits.max_fix_attempts")
	over := func(value, limit int64) bool { return value > limit || value == limit && !replay }
	blocked := false
	if over(total, maxTotal) {
		r.complain("BLOCKED — total dispatches (%d) >= max_total_dispatches (%d)", total, maxTotal)
		blocked = true
	}
	if stage != "" && over(count, maxStage) {
		r.complain("BLOCKED — %s consecutive attempts (%d) >= max_fix_attempts (%d)", stage, count, maxStage)
		blocked = true
	}
	return blocked
}

func (r *run) conflictsBlocked(rounds int64, replay bool) bool {
	limit := r.ceiling("limits.max_conflict_rounds")
	if rounds < limit || rounds == limit && replay {
		return false
	}
	r.complain("BLOCKED — merge-conflict rounds (%d) >= max_conflict_rounds (%d)", rounds, limit)
	return true
}

var stagePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (r *run) checkAttempt() error {
	n, want, pull := r.arg(0), r.arg(1), ""
	if n == "" {
		return r.fail(1, "missing issue number")
	}
	if r.dry {
		r.println("[dry-run] check-attempt " + n + ": compare current attempt state against configured ceilings")
		return nil
	}
	if len(r.args) > 2 {
		if len(r.args) != 4 || r.args[2] != "--pr" {
			return r.fail(1, "usage: check-attempt <issue-n> [<stage> [--pr <pr-n>]]")
		}
		pull = r.args[3]
	}
	if want != "" && !stagePattern.MatchString(want) {
		return r.fail(1, "stage may only use letters, digits, '.', '_' and '-', got '%s'", want)
	}
	key := ""
	if pull != "" {
		out, _, code := r.ask("pr-head", pull)
		sha := strings.TrimSpace(out)
		if code != 0 || !shaPattern.MatchString(sha) {
			return r.fail(1, "could not resolve head SHA for PR #%s", pull)
		}
		key = want + "-" + sha
	}
	var now attempt
	var err error
	said := r.capture(func() {
		if err = r.number("issue", n); err == nil {
			now, err = r.attemptOf(n)
		}
	})
	if err != nil {
		return r.fail(1, "read-attempt failed: %s", strings.TrimRight(said, "\n"))
	}
	for _, line := range strings.Split(said, "\n") {
		if strings.HasPrefix(line, "talos:") {
			r.println(line)
		}
	}
	replay := false
	if want != "" {
		if key != "" && now.stage == want && attemptkey.Replay(now.key, key) {
			replay = true // that round is counted already
		} else if now.stage != want {
			now.count = 0
		}
		now.stage = want
	}
	if r.attemptsBlocked(now.count, now.total, now.stage, replay) {
		return exit(1)
	}
	r.printf("pipeline-vcs: check-attempt: ok (stage=%s count=%d total=%d; max_stage=%s max_total=%s)\n",
		now.stage, now.count, now.total, r.cfg("limits.max_fix_attempts"), r.cfg("limits.max_total_dispatches"))
	return nil
}

func (r *run) recordAttempt() error {
	n, stage := r.arg(0), r.arg(1)
	switch {
	case n == "":
		return r.fail(1, "missing issue number")
	case stage == "":
		return r.fail(1, "missing stage argument")
	case !stagePattern.MatchString(stage):
		return r.fail(1, "stage may only use letters, digits, '.', '_' and '-', got '%s'", stage)
	case !slices.Contains(roles, stage):
		return r.fail(2, "unknown stage \"%s\" (known: %s)", stage, strings.Join(roles, " "))
	}
	if r.dry {
		r.println("[dry-run] record-attempt " + n + " " + stage + ": read prior state, post <!-- talos:attempt stage=" + stage + " ... --> marker")
		return nil
	}
	key, pull, keyed, conflict, fresh := "", "", false, false, false
	for i := 2; i < len(r.args); i++ {
		switch r.args[i] {
		case "--idempotency-key":
			i++
			key, keyed = r.arg(i), true
		case "--pr":
			i++
			pull = r.arg(i)
		case "--conflict":
			conflict = true
		case "--fresh":
			fresh = true
		}
	}
	if pull != "" && keyed {
		return r.fail(1, "--pr and --idempotency-key are mutually exclusive")
	}
	if fresh && (pull == "" || conflict) {
		return r.fail(1, "--fresh needs --pr and is not a conflict round")
	}
	if conflict && stage != "developer" {
		return r.fail(1, "--conflict is a developer round, got '%s'", stage)
	}
	if pull != "" {
		out, _, code := r.ask("pr-head", pull)
		if code != 0 {
			return r.fail(1, "could not resolve head SHA for PR #%s", pull)
		}
		sha := strings.TrimSpace(out)
		if !shaPattern.MatchString(sha) {
			return r.fail(1, "SHA must be 40 hex chars, got %d: '%s'", len(sha), sha)
		}
		key, keyed = stage+"-"+sha, true
		if conflict {
			key = "merge-conflict-" + sha
		}
	}
	if keyed && !stagePattern.MatchString(key) {
		return r.fail(1, "--idempotency-key must match [A-Za-z0-9._-]+, got '%s'", key)
	}
	out, said, code := r.ask("read-attempt", n)
	if code != 0 {
		return r.fail(1, "read-attempt failed: %s", strings.TrimRight(out+said, "\n"))
	}
	var now attempt
	for _, line := range strings.Split(out+said, "\n") {
		if strings.HasPrefix(line, "talos:") {
			r.println(line)
		}
		if strings.HasPrefix(line, "stage=") {
			now = parseAttempt(line)
		}
	}
	if fresh && now.stage == stage {
		key = attemptkey.Fresh(now.key, key)
	}
	if keyed && now.key != "" && (now.key == key || pull != "" && attemptkey.Replay(now.key, key)) && (conflict || now.stage == stage) {
		r.complain("duplicate --idempotency-key '%s' for stage=%s; not posting again", key, stage)
		blocked := false
		if conflict {
			r.printf("stage=%s conflicts=%d total=%d\n", stage, now.conflicts, now.total)
			blocked = r.conflictsBlocked(now.conflicts, true)
		} else {
			r.printf("stage=%s count=%d total=%d\n", stage, now.count, now.total)
			blocked = r.attemptsBlocked(now.count, now.total, stage, true)
		}
		if blocked {
			return exit(1)
		}
		return nil
	}
	// A round with no room left is refused before anything is recorded.
	next := attempt{stage: stage, count: 1, total: now.total + 1, conflicts: now.conflicts}
	line := ""
	if conflict {
		if r.conflictsBlocked(now.conflicts, false) {
			return exit(1)
		}
		next = attempt{stage: now.stage, count: now.count, total: now.total, conflicts: now.conflicts + 1}
		if next.stage == "" {
			next.stage = stage
		}
		line = r.attemptMessage("merge-conflict", next.conflicts, r.cfg("limits.max_conflict_rounds"), pull)
	} else {
		if now.stage == stage {
			next.count = now.count + 1
		}
		if r.attemptsBlocked(next.count-1, now.total, stage, false) {
			return exit(1)
		}
		line = r.attemptMessage(stage, next.count, r.cfg("limits.max_fix_attempts"), pull)
	}
	if next.conflicts != 0 {
		next.conflictText = strconv.FormatInt(next.conflicts, 10)
	}
	if keyed {
		next.key = key
	}
	link, ok := r.postComment(n, line+"\n<!-- talos:attempt "+next.String()+" -->")
	if !ok {
		return r.fail(1, "failed to post attempt marker for issue #%s", n)
	}
	if link == "" {
		link = "<unknown>"
	}
	r.complain("marker posted at %s", link)
	if conflict {
		r.printf("stage=%s conflicts=%d total=%d\n", stage, next.conflicts, next.total)
	} else {
		r.printf("stage=%s count=%d total=%d\n", stage, next.count, next.total)
	}
	return nil
}

// parseAttempt reads read-attempt's answer back.
func parseAttempt(line string) attempt {
	var a attempt
	for _, part := range strings.Fields(line) {
		name, value, _ := strings.Cut(part, "=")
		n, _ := strconv.ParseInt(value, 10, 64)
		switch name {
		case "stage":
			a.stage = value
		case "count":
			a.count = n
		case "total":
			a.total = n
		case "conflicts":
			a.conflicts, a.conflictText = n, value
		case "key":
			a.key = value
		}
	}
	return a
}

// attemptMessage is the line of an attempt record that people read.
func (r *run) attemptMessage(stage string, count int64, limit, pull string) string {
	const quiet = "so you don't need to do anything."
	round := strconv.FormatInt(count, 10) + " of " + limit
	name := strings.ToUpper(stage[:1]) + stage[1:]
	if stage == "qa" || stage == "pm" {
		name = strings.ToUpper(stage)
	}
	if stage == "merge-conflict" {
		subject := "PR"
		if pull != "" {
			subject = "PR #" + pull
		}
		return "**" + subject + " conflicts with its base branch (conflict round " + round + ").** Talos is asking the developer to merge it, " + quiet
	}
	if pull != "" {
		under := name + " sent PR #" + pull + " back to the developer"
		if stage == "developer" {
			under = "PR #" + pull + " went back to the developer"
		}
		where := "a problem such as a failed check, a merge conflict or a changed spec"
		switch stage {
		case "qa", "reviewer", "security", "adversarial":
			if r.cfg("comments.enabled") == "true" {
				where = "in the " + name + " comment on the PR"
			}
		}
		return "**" + under + " (round " + round + ").** The reason is " + where + ". Talos is fixing it now, " + quiet
	}
	switch stage {
	case "threat", "designer":
		missing, heading := "threat model", "## Threat model"
		if stage == "designer" {
			missing, heading = "design", "## Design"
		}
		return "**The spec for this issue can't be used yet (try " + round + ").** It has no " + missing +
			", so Talos waits for the spec to change. Add a `" + heading + "` section to the spec, then run Talos again."
	case "pm":
		return "**The spec for this issue can't be used yet (try " + round + ").** Talos is asking for a new one, " + quiet
	}
	return "**The " + stage + " stage has to run again (try " + round + ").** Talos is retrying it, " + quiet
}

// ── needs-owner ─────────────────────────────────────────────────────────────

func (r *run) markNeedsOwner() error {
	n := r.arg(0)
	if r.dry {
		at := r.api + "/issues/" + n
		r.println("[dry-run] GET " + at + "/comments (read-comments); unless the newest trusted marker comment already has this body and is unanswered: POST " + at + "/comments; POST " + at + "/labels (" + needsOwnerLabel + ")")
		return nil
	}
	question := stripOwnerMarker(r.arg(1))
	if question == "" {
		return r.fail(1, "the text is empty; nothing posted")
	}
	comments, stderr, ok := r.askComments(n)
	r.stderr.WriteString(stderr)
	if !ok {
		return r.fail(1, "could not read the comments of #%s; nothing posted", n)
	}
	t := r.ownerTrust()
	state, rejected := ownerQuestion(comments, t)
	r.warnOwners("mark-needs-owner", t.verify && len(t.names) == 0, rejected)
	how := "existing"
	if !state.marked || state.answered || state.body != question {
		how = "posted"
		if _, ok := r.postComment(n, question+"\n\n"+ownerMarker); !ok {
			return r.fail(1, "could not post the comment on #%s; label not added", n)
		}
	}
	if !r.write(http.MethodPost, r.api+"/issues/"+n+"/labels", newObject("labels", []string{needsOwnerLabel})).ok {
		return r.fail(1, "could not add the label %s to #%s", needsOwnerLabel, n)
	}
	r.printf("marked n=%s comment=%s\n", n, how)
	return nil
}

type ownerRecord struct {
	n              int64
	kind, question string
	answered       bool
}

func (r *run) listNeedsOwner() error {
	scope := ""
	asJSON, clear := slices.Contains(r.args, "--json"), slices.Contains(r.args, "--clear-answered")
	for i, arg := range r.args {
		if arg == "--issue" {
			scope = r.arg(i + 1)
		}
	}
	list := r.api + "/issues?state=open&labels=" + needsOwnerPath + "&per_page=100"
	if r.dry {
		if scope != "" {
			r.println("[dry-run] GET " + r.api + "/issues/" + scope + "; read-comments " + scope + " when it carries " + needsOwnerLabel)
		} else {
			r.println("[dry-run] GET " + list + " (paginated); read-comments per item")
		}
		if clear {
			r.println("[dry-run] for each answered item: DELETE " + r.api + "/issues/<n>/labels/" + needsOwnerPath)
		}
		return nil
	}
	var items []any
	ok := true
	if scope != "" {
		o, found, err := r.oneIssue(scope)
		if ok = err == nil; found {
			items = []any{o}
		}
	} else {
		var got listed
		got, ok = r.pages(list, listing{})
		items = got.items
	}
	if !ok {
		return r.fail(1, "could not list the open items; nothing listed")
	}
	t := r.ownerTrust()
	unverified := t.verify && len(t.names) == 0
	records, rejected, err := r.ownerRecords(items, t)
	if err != nil {
		return err
	}
	r.warnOwners(r.verb, unverified && len(records) > 0, rejected)
	rows := []any{}
	for _, rec := range records {
		answered := "no"
		if rec.answered {
			answered = "yes"
		}
		if asJSON {
			rows = append(rows, newObject("n", rec.n, "kind", rec.kind, "answered", answered, "question", rec.question))
		} else {
			r.printf("needs-owner n=%d kind=%s answered=%s question=%s\n", rec.n, rec.kind, answered, rec.question)
		}
	}
	if asJSON {
		r.println(dumps(rows))
	}
	if !clear {
		return nil
	}
	if unverified && len(records) > 0 {
		return r.fail(1, "the author trust set is unverified (no markers.trusted_authors and no authenticated identity resolved); no label removed")
	}
	failed := false
	for _, rec := range records {
		if !rec.answered {
			continue
		}
		id := strconv.FormatInt(rec.n, 10)
		if !r.send(query{method: http.MethodDelete, path: r.api + "/issues/" + id + "/labels/" + needsOwnerPath}).ok {
			r.complain("could not remove the label from #%s", id)
			failed = true
		} else if asJSON {
			r.warnf("cleared n=%s", id)
		} else {
			r.println("cleared n=" + id)
		}
	}
	if failed {
		return exit(1)
	}
	return nil
}

// ownerRecords reads the thread of every open item with the label. Nothing is
// returned unless every read succeeded.
func (r *run) ownerRecords(items []any, t trust) (records []ownerRecord, rejected []string, err error) {
	kinds := map[int64]string{}
	var numbers []int64
	for _, item := range items {
		o, isObject := item.(*object)
		n, numbered := intOf(o.get("number"))
		if !isObject || !numbered {
			return nil, nil, r.fail(1, "unexpected entry in the issue listing; nothing listed")
		}
		if !slices.Contains(labelNames(o.get("labels")), needsOwnerLabel) || strings.EqualFold(text(o.get("state")), "closed") {
			continue
		}
		if _, seen := kinds[n]; !seen {
			numbers = append(numbers, n)
		}
		kinds[n] = "issue"
		if o.get("pull_request") != nil {
			kinds[n] = "pr"
		}
	}
	slices.Sort(numbers)
	for _, n := range numbers {
		comments, stderr, ok := r.askComments(strconv.FormatInt(n, 10))
		if !ok {
			return nil, nil, r.fail(1, "could not fetch the comments of #%d (%s); nothing listed", n, clean(stderr, 200))
		}
		state, refused := ownerQuestion(comments, t)
		for _, author := range refused {
			if !slices.Contains(rejected, author) {
				rejected = append(rejected, author)
			}
		}
		records = append(records, ownerRecord{n: n, kind: kinds[n], question: state.question, answered: state.answered})
	}
	return records, rejected, nil
}

// ── upsert-pr-comment ───────────────────────────────────────────────────────

// markers are the names --marker takes, without their "talos:" prefix.
var markers = []string{
	"approval", "attempt", "refused", "needs-owner", "reviewed", "test-budget", "observer-findings", "qa-verdict",
	"blocked-by", "ci-rerun", "review-roles", "forbidden-files-active", "forbidden-files-defaults-replaced",
	"closing-keyword-unverified", "comment-state-unverified", "marker-authors-unverified", "marker-authors-rejected",
	"board-unverified", "verify", "runner", "failover", "failover-refused", "usage", "canary-skipped",
	"worktree-sweep", "checkout", "pr-branch", "spend", "budget", "qa-evidence", "design", "design-state",
	"pm-design", "owner-design", "queue", "spec", "test-audit", "agent", "killed",
}

type upsertRequest struct{ marker, body string }

func (r *run) prepareUpsert() error {
	const usage = "Usage: upsert-pr-comment <pr> --marker <name> --body-file <path|->"
	marker, source, hasMarker, hasSource := "", "", false, false
	for i := 1; i < len(r.args); i += 2 {
		flag := r.args[i]
		if flag != "--marker" && flag != "--body-file" {
			return r.fail(2, "unexpected argument '%s' (the body comes only from --body-file <path|->); %s", flag, usage)
		}
		if i+1 >= len(r.args) {
			return r.fail(2, "%s needs a value; %s", flag, usage)
		}
		if flag == "--marker" {
			marker, hasMarker = r.args[i+1], true
		} else {
			source, hasSource = r.args[i+1], true
		}
	}
	if !allDigits(r.arg(0)) {
		return r.fail(2, "<pr> must be a number (got '%s'); %s", r.arg(0), usage)
	}
	if !hasMarker || !hasSource {
		return r.fail(2, "--marker and --body-file are both required; %s", usage)
	}
	role, perRole := strings.CutPrefix(marker, "observer-findings-")
	if !slices.Contains(markers, marker) && !(perRole && slices.Contains(roles, role)) {
		return r.fail(2, "--marker '%s' is not a TALOS_MARKERS member (give the name without the talos: prefix, e.g. spend)", marker)
	}
	body, err := r.bodyFrom(source, "comment limit")
	if err != nil {
		return err
	}
	if blank(body) {
		return r.fail(1, "the body is empty; nothing posted")
	}
	body += "\n\n<!-- talos:" + marker + " -->"
	if err := r.bodyTooLong(body, "limit"); err != nil {
		return err
	}
	r.args = r.args[:1]
	r.upsert = &upsertRequest{marker: marker, body: body}
	return nil
}

func (r *run) upsertComment() error {
	n := r.arg(0)
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/issues/" + n + "/comments?per_page=100 (paginated; newest own comment ending in <!-- talos:" + r.upsert.marker + " -->); then PATCH " +
			r.api + "/issues/comments/<id> (body on stdin), or POST " + r.api + "/issues/" + n + "/comments when there is none; no write when the body is unchanged")
		return nil
	}
	return r.upsertBody(n, r.upsert.marker, r.upsert.body)
}

// upsertBody edits the newest comment of the authenticated user that ends in
// the marker, or posts one. Nothing is written unless the thread was read.
func (r *run) upsertBody(n, marker, body string) error {
	say := func(format string, args ...any) error {
		r.warnf("pipeline-vcs: upsert-pr-comment: "+format, args...)
		return exit(1)
	}
	if marker == "qa-evidence" && r.evidencePR == "" {
		if err := r.bindEvidence(n); err != nil {
			return err
		}
	}
	user, state := r.currentUser()
	if state != identityKnown {
		return say("could not resolve the authenticated user (on GitHub, GET /user fails for an Actions GITHUB_TOKEN or a GitHub App token); nothing posted")
	}
	raw, ok := r.rawComments(n)
	if !ok {
		return say("could not read the comments of #%s; nothing posted", n)
	}
	normal := func(s string) string { return stripRight(stripFooter(strings.ReplaceAll(s, "\r\n", "\n"))) }
	line := "<!-- talos:" + marker + " -->"
	var hit any
	for _, c := range raw {
		login := text(field(c, "user.login"))
		if login == "" {
			login = text(field(c, "author.login"))
		}
		if strings.EqualFold(login, user) && lastLine(normal(bodyOf(c))) == line {
			hit = c
		}
	}
	body = unixLines(body)
	same := false
	if r.attach != nil && r.attach.design {
		var err error
		body, same, err = r.attach.render(hit != nil, normal(bodyOf(hit)), normal(body), line)
		if err != nil {
			return say("could not parse the comments of #%s; nothing posted", n)
		}
	}
	outcome, method, path := "created", http.MethodPost, r.api+"/issues/"+n+"/comments"
	link := ""
	if hit != nil {
		id, numbered := intOf(field(hit, "id"))
		if !numbered || id < 0 {
			return say("could not parse the comments of #%s; nothing posted", n)
		}
		outcome, method, path = "updated", http.MethodPatch, r.api+"/issues/comments/"+strconv.FormatInt(id, 10)
		link = text(field(hit, "html_url"))
		if same || normal(bodyOf(hit)) == normal(body) {
			outcome = "unchanged"
		}
	}
	if !r.evidenceCurrent("publication") {
		return exit(1)
	}
	if outcome != "unchanged" {
		if err := r.bodyTooLong(body, "limit"); err != nil {
			return err
		}
		res := r.write(method, path, newObject("body", body))
		if !res.ok {
			return say("%s %s failed; the comment on #%s was not changed", method, strings.TrimPrefix(path, r.api+"/"), n)
		}
		v, _ := decodeJSON(res.body)
		if posted := text(field(v, "html_url")); posted != "" {
			link = posted
		}
	}
	if link != "" {
		r.println(link)
	}
	r.printf("upserted pr=%s comment=%s\n", n, outcome)
	return nil
}

// ── evidence ────────────────────────────────────────────────────────────────

type upload struct {
	name   string
	width  int // pixels of a PNG, 0 otherwise
	source string
	data   []byte // read already when source is ""
}

// attachment is what attach-files and attach-design were asked to upload.
type attachment struct {
	design  bool
	built   bool
	merged  string // the line --merged adds
	pull    string // the reference --pr adds
	section string // the text of --section-file
	uploads []upload
}

var shortSHA = regexp.MustCompile(`^[0-9a-f]{8}$`)

func (r *run) prepareAttachment() error {
	at := &attachment{design: r.verb == "attach-design"}
	target, usage := "pr", "Usage: attach-files <pr> <file>..."
	if at.design {
		target = "issue"
		usage = "Usage: attach-design <issue> [--built [--pr <n>]] <file>... | attach-design <issue> --merged <pr> <sha8> [--section-file <file>]"
	}
	if !allDigits(r.arg(0)) {
		return r.fail(1, "<%s> must be a number (got '%s'); %s", target, r.arg(0), usage)
	}
	files := r.args[1:]
	switch {
	case at.design && r.arg(1) == "--built":
		at.built = true
		files = files[1:]
		if len(files) > 0 && files[0] == "--pr" {
			if len(files) < 2 || !allDigits(files[1]) {
				return r.fail(1, "--pr needs a number; %s", usage)
			}
			at.pull = "#" + files[1]
			files = files[2:]
		}
	case at.design && r.arg(1) == "--merged":
		if !allDigits(r.arg(2)) || !shortSHA.MatchString(r.arg(3)) {
			return r.fail(1, "--merged needs a PR number and an 8-character sha; %s", usage)
		}
		at.merged = "Built in PR #" + r.arg(2) + " (" + r.arg(3) + ")"
		if r.arg(4) == "--section-file" {
			data, err := r.readFile(r.arg(5))
			if err != nil {
				return r.fail(1, "--section-file '%s' is not a file; %s", r.arg(5), usage)
			}
			at.section = strip(unixLines(string(data)))
			if len(r.args) != 6 {
				return r.fail(1, "stray argument after --section-file; %s", usage)
			}
		} else if len(r.args) != 4 {
			return r.fail(1, "stray argument after the sha; %s", usage)
		}
		files = nil
	}
	if len(files) == 0 && at.merged == "" {
		return r.fail(1, "at least one file is required; %s", usage)
	}
	for _, name := range files {
		info, err := os.Lstat(r.path(name))
		switch {
		case err != nil:
			return r.fail(1, "'%s' does not exist; nothing uploaded", name)
		case info.Mode()&os.ModeSymlink != 0:
			return r.fail(1, "'%s' is a symlink; nothing uploaded", name)
		case !info.Mode().IsRegular():
			return r.fail(1, "'%s' is not a regular file; nothing uploaded", name)
		}
	}
	seen := map[string]bool{}
	for _, name := range files {
		u := upload{name: uploadName(name, at.design, seen), source: name}
		if at.design {
			if why := r.designFile(name, at.built); why != "" {
				return r.fail(1, "%s: %s; nothing uploaded", name, why)
			}
			data, err := readNoFollow(r.path(name))
			if err != nil {
				return r.fail(1, "could not prepare files; nothing uploaded")
			}
			u.data, u.source = data, ""
			if isPNG(data) {
				u.width = int(binary.BigEndian.Uint32(data[16:20]))
			} else if at.built {
				return r.fail(1, "%s: not a PNG file; nothing uploaded", name)
			}
			if !at.built {
				// Every proposal keeps its own file across redesigns.
				sum := sha256.Sum256(data)
				u.name = hex.EncodeToString(sum[:]) + "-" + u.name
			}
		}
		at.uploads = append(at.uploads, u)
	}
	r.args, r.attach = r.args[:1], at
	return nil
}

func isPNG(data []byte) bool {
	return len(data) >= 24 && string(data[:8]) == "\x89PNG\r\n\x1a\n" && string(data[12:16]) == "IHDR"
}

func readNoFollow(name string) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// designFile says why a file may not be attached to a design: only the fixed
// folders of the designer, or with --built those of QA, are taken from.
func (r *run) designFile(name string, built bool) string {
	folders := []string{"design", "design-shots"}
	if built {
		folders = []string{"qa-shots"}
	}
	root, err := filepath.Abs(r.path("."))
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	parent := ""
	if err == nil {
		parent, err = filepath.EvalSymlinks(filepath.Dir(r.path(name)))
	}
	if err == nil {
		parent, err = filepath.Abs(parent)
	}
	if err != nil {
		return "the files could not be checked"
	}
	for _, folder := range folders {
		if parent == filepath.Join(root, ".talos", folder) {
			return ""
		}
	}
	return "not in .talos/" + strings.Join(folders, " or .talos/")
}

// liveHead is the head of a pull request now, "" when it cannot be read.
func (r *run) liveHead(n string) string {
	sha := ""
	r.capture(func() {
		if res := r.get(r.api + "/pulls/" + n); res.ok {
			if v, err := decodeJSON(res.body); err == nil {
				sha = text(field(v, "head.sha"))
			}
		}
	})
	if !shaPattern.MatchString(sha) {
		return ""
	}
	return sha
}

var (
	dispatchID = regexp.MustCompile(`^[0-9][0-9-]{0,79}$`)
	receipt    = regexp.MustCompile(`^[0-9]+ ([0-9a-f]{40}) [0-9][0-9-]{0,79}( [0-9a-f]{32})?$`)
)

// bindEvidence ties QA evidence to the one commit that QA was dispatched on and
// that is still the head.
func (r *run) bindEvidence(n string) error {
	r.evidencePR, r.evidence = n, ""
	want, why := "", ""
	role, pull := r.env("TALOS_ROLE"), r.env("TALOS_PR")
	id, sha := r.env("TALOS_DISPATCH_ID"), r.env("TALOS_DISPATCH_SHA")
	switch {
	case role != "" && role != "qa" || pull != "" && pull != n:
		why = "this stage was not dispatched as qa on PR #" + n
	case id != "" || sha != "":
		want = sha
		if !dispatchID.MatchString(id) || !shaPattern.MatchString(sha) {
			why = "the dispatch names no valid head"
		}
	default:
		want, why = r.dispatchReceipt(n)
		if want == "" && why == "" && (role != "" || pull != "" || r.env("TALOS_RUN_STARTED") != "") {
			why = "the qa stage has no dispatch receipt"
		}
	}
	if tested := r.env("TALOS_EVIDENCE_HEAD"); why == "" && tested != "" {
		if !shaPattern.MatchString(tested) || want != "" && want != tested {
			why = "the tested commit is not the dispatched head"
		}
		want = tested
	}
	live := ""
	if why == "" {
		live = r.liveHead(n)
		if want != "" && live != want {
			now := live
			if now == "" {
				now = "unreadable"
			}
			why = "the head is no longer " + want + " (now " + now + ")"
		}
	}
	if why != "" {
		return r.fail(1, "PR #%s: %s; nothing uploaded or posted, dispatch QA again", n, why)
	}
	r.evidence = live
	return nil
}

// dispatchReceipt is the head a qa stage was started on, from the run state; ""
// when there is no receipt.
func (r *run) dispatchReceipt(n string) (sha, why string) {
	common, ok := r.commonDir()
	if !ok {
		return "", ""
	}
	folder := filepath.Join(common, "talos", "stage-start")
	name := filepath.Join(folder, "qa-pr"+n)
	info, err := os.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ""
		}
		return "", "the qa dispatch receipt is unreadable"
	}
	parent, err := os.Lstat(folder)
	if err == nil && parent.IsDir() && info.Mode().IsRegular() {
		if data, err := readNoFollow(name); err == nil {
			if m := receipt.FindStringSubmatch(shellText(data)); m != nil {
				return m[1], ""
			}
		}
	}
	return "", "the qa dispatch receipt is unreadable"
}

// evidenceCurrent is false when the head moved, or cannot be read, right before
// a write of evidence.
func (r *run) evidenceCurrent(step string) bool {
	if r.evidence == "" || r.liveHead(r.evidencePR) == r.evidence {
		return true
	}
	r.complain("PR #%s moved from %s, or its head could not be read, before the %s; no evidence posted, dispatch QA again", r.evidencePR, r.evidence, step)
	return false
}

// evidenceStore makes sure the evidence branch exists. It returns the URL of the
// repository, or why there is nowhere to put a file.
func (r *run) evidenceStore() (root, why string) {
	res := r.get(r.api)
	if !res.ok {
		return "", "could not read the repository"
	}
	repo, _ := decodeJSON(res.body)
	branch, root := text(field(repo, "default_branch")), text(field(repo, "html_url"))
	if branch == "" || root == "" {
		return "", "could not read the repository's default branch and URL"
	}
	found := false
	r.capture(func() { found = r.get(r.api + "/git/ref/heads/" + evidenceBranch).ok })
	if found {
		return root, ""
	}
	head := ""
	if res := r.get(r.api + "/git/ref/heads/" + escape(branch, "/")); res.ok {
		v, _ := decodeJSON(res.body)
		head = text(field(v, "object.sha"))
	}
	if head == "" {
		return "", "could not read the head of the default branch '" + branch + "' to create " + evidenceBranch
	}
	if !r.write(http.MethodPost, r.api+"/git/refs", newObject("ref", "refs/heads/"+evidenceBranch, "sha", head)).ok {
		return "", "could not create the " + evidenceBranch + " branch"
	}
	return root, ""
}

// store commits one file to the evidence branch and returns its line in the
// comment: an image, a link, or why it is not attached.
func (r *run) store(u upload, path, message, root string) string {
	at := r.api + "/contents/" + path
	old := ""
	r.capture(func() {
		// A file at that path from an earlier round has to be named to replace it.
		if res := r.get(at + "?ref=" + evidenceBranch); res.ok {
			v, _ := decodeJSON(res.body)
			old = text(field(v, "sha"))
		}
	})
	data := u.data
	if u.source != "" {
		var err error
		if data, err = readNoFollow(r.path(u.source)); err != nil {
			return notAttached(u.name, "could not read the file", 0)
		}
	}
	payload := newObject("message", message, "branch", evidenceBranch, "content", base64.StdEncoding.EncodeToString(data))
	if old != "" {
		payload.set("sha", old)
	}
	res := r.write(http.MethodPut, at, payload)
	if !res.ok {
		r.complain("could not upload '%s'; listed as not attached", u.name)
		v, _ := decodeJSON(res.body)
		return notAttached(u.name, text(field(v, "message")), res.status)
	}
	link := "[" + u.name + "](" + root + "/blob/" + evidenceBranch + "/" + path + "?raw=true)"
	switch strings.ToLower(filepath.Ext(u.name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return "!" + link
	}
	return link
}

var (
	controlRuns = regexp.MustCompile(`[\x00-\x20\x7f-\x{9f}\p{Z}]+`)
	markdown    = regexp.MustCompile("([\\\\!\\[\\]<>`])")
)

func notAttached(name, message string, status int) string {
	message = firstRunes(strip(controlRuns.ReplaceAllString(message, " ")), 120)
	message = markdown.ReplaceAllString(message, `\$1`)
	reason := message
	if status != 0 {
		reason = strconv.Itoa(status)
		if message != "" {
			reason += ": " + message
		}
	}
	if reason == "" {
		reason = "no response"
	}
	return name + ": not attached (" + reason + ")"
}

func attachmentBody(heading, marker string, lines []string) string {
	var b strings.Builder
	b.WriteString("### " + heading + "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "!") {
			b.WriteString("\n" + line + "\n")
		} else {
			b.WriteString("\n- " + line + "\n")
		}
	}
	b.WriteString("\n<!-- talos:" + marker + " -->")
	return b.String()
}

func (r *run) attachFiles() error {
	n := r.arg(0)
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/pulls/" + n + " (.head.sha); GET " + r.api + "/git/ref/heads/" + evidenceBranch + ", else POST " + r.api +
			"/git/refs from the default branch; for each file PUT " + r.api + "/contents/pr-" + n + "/<sha8>/<name> (branch " + evidenceBranch +
			", body from a file); then upsert-pr-comment's calls for <!-- talos:qa-evidence -->")
		return nil
	}
	if err := r.bindEvidence(n); err != nil {
		return err
	}
	short, root, why := "PR #"+n, "", "could not resolve the head SHA of PR #"+n
	if r.evidence != "" {
		short = r.evidence[:8]
		root, why = r.evidenceStore()
	}
	var lines []string
	if why != "" {
		r.complain("%s; no file attached", why)
	}
	for _, u := range r.attach.uploads {
		if why != "" {
			lines = append(lines, notAttached(u.name, why, 0))
			continue
		}
		if !r.evidenceCurrent("upload") {
			return exit(1)
		}
		lines = append(lines, r.store(u, "pr-"+n+"/"+short+"/"+u.name, "QA evidence for PR #"+n+" at "+short+": "+u.name, root))
	}
	body := attachmentBody("QA evidence for "+short, "qa-evidence", lines)
	if err := r.bodyTooLong(body, "limit"); err != nil {
		return err
	}
	return r.upsertBody(n, "qa-evidence", body)
}

func (r *run) attachDesign() error {
	n, sub := r.arg(0), "design"
	if r.attach.built {
		sub = "design/built"
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "; GET " + r.api + "/git/ref/heads/" + evidenceBranch + ", else POST " + r.api +
			"/git/refs from the default branch; for each file PUT " + r.api + "/contents/issue-" + n + "/" + sub + "/<name> (branch " + evidenceBranch +
			", body from a file); then upsert-pr-comment's calls on issue " + n + " for <!-- talos:design -->")
		return nil
	}
	heading := "Design for #" + n
	var lines []string
	if r.attach.merged == "" {
		root, why := r.evidenceStore()
		if why != "" {
			r.complain("%s; no file attached", why)
		}
		for _, u := range r.attach.uploads {
			if why != "" {
				lines = append(lines, notAttached(u.name, why, 0))
				continue
			}
			lines = append(lines, r.store(u, "issue-"+n+"/"+sub+"/"+u.name, heading+": "+u.name, root))
		}
	}
	return r.upsertBody(n, "design", attachmentBody(heading, "design", lines))
}

// designEntry is one file of a design comment.
type designEntry struct {
	name, link, missing string
	image               bool
	width               int
}

func (e designEntry) String() string {
	if e.missing != "" {
		return e.name + ": " + e.missing
	}
	mark := ""
	if e.image {
		mark = "!"
	}
	return mark + "[" + e.name + "](" + e.link + ")"
}

// designState is everything a design comment says. It rides in the comment as
// compressed JSON, so that the visible text is never parsed.
type designState struct {
	proposed, built []designEntry
	section, pull   string
	merged          []string
}

var (
	designStatePattern = regexp.MustCompile(`<!-- talos:design-state ([A-Za-z0-9+/=]+) -->`)
	designFilePattern  = regexp.MustCompile(`^(?:- )?(!?)\[([^\]]*)\]\(([^)\t-\r\x1c-\x20\x{85}\p{Z}]*)\)$`)
	designMissPattern  = regexp.MustCompile(`^(?:- )?([A-Za-z0-9_.-]+): (not attached \(.*\))$`)
)

func designEntries(body string, widths map[string]int) []designEntry {
	var out []designEntry
	for _, line := range strings.Split(body, "\n") {
		if m := designFilePattern.FindStringSubmatch(line); m != nil {
			out = append(out, designEntry{name: m[2], link: m[3], image: m[1] != "", width: widths[m[2]]})
		} else if m := designMissPattern.FindStringSubmatch(line); m != nil {
			out = append(out, designEntry{name: m[1], missing: m[2], width: widths[m[1]]})
		}
	}
	return out
}

func (s designState) json() string {
	entries := func(list []designEntry) []any {
		out := []any{}
		for _, e := range list {
			var width any
			if e.width > 0 {
				width = e.width
			}
			out = append(out, newObject("i", e.image, "n", e.name, "u", e.link, "w", width, "x", e.missing))
		}
		return out
	}
	merged := append([]string{}, s.merged...)
	return dumps(newObject("b", entries(s.built), "m", merged, "p", entries(s.proposed), "pr", s.pull, "s", s.section))
}

func parseDesignState(packed string) (designState, error) {
	var s designState
	raw, err := base64.StdEncoding.DecodeString(packed)
	if err != nil {
		return s, err
	}
	z, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return s, err
	}
	defer z.Close()
	const limit = 1 << 20
	plain, err := io.ReadAll(io.LimitReader(z, limit+1))
	if err != nil {
		return s, err
	}
	if len(plain) > limit {
		return s, errors.New("the design state is too large")
	}
	v, err := decodeJSON(plain)
	if err != nil {
		return s, err
	}
	o, isObject := v.(*object)
	for _, key := range []string{"b", "m", "p", "pr", "s"} {
		if !isObject || !o.has(key) {
			return s, errors.New("the design state is incomplete")
		}
	}
	entries := func(key string) []designEntry {
		var out []designEntry
		for _, item := range listOf(o.get(key)) {
			width, _ := intOf(field(item, "w"))
			out = append(out, designEntry{
				name: text(field(item, "n")), link: text(field(item, "u")), missing: text(field(item, "x")),
				image: field(item, "i") == true, width: int(width),
			})
		}
		return out
	}
	s.built, s.proposed = entries("b"), entries("p")
	s.section, s.pull = text(o.get("s")), text(o.get("pr"))
	for _, line := range listOf(o.get("m")) {
		s.merged = append(s.merged, text(line))
	}
	return s, nil
}

// render applies this call to the state in the old comment and returns the new
// comment, and whether it says the same.
func (at *attachment) render(exists bool, old, fresh, marker string) (body string, same bool, err error) {
	widths := map[string]int{}
	for _, u := range at.uploads {
		if u.width > 0 {
			widths[u.name] = u.width
		}
	}
	var s designState
	found := designStatePattern.FindAllStringSubmatch(old, -1)
	if len(found) > 0 {
		if s, err = parseDesignState(found[len(found)-1][1]); err != nil {
			return "", false, err
		}
	} else if exists {
		s.proposed = designEntries(old, nil) // no state yet: its files were proposed
	}
	before := s.json()
	switch {
	case at.merged != "":
		if !exists && at.section != "" {
			s.section = at.section
		}
		if !slices.Contains(s.merged, at.merged) {
			s.merged = append(s.merged, at.merged)
		}
	case at.built:
		s.built = designEntries(fresh, widths)
		if at.pull != "" {
			s.pull = at.pull
		}
	default:
		s.proposed = designEntries(fresh, widths)
	}
	after := s.json()

	heading, _, _ := strings.Cut(fresh, "\n")
	blocks := []string{heading}
	if s.section != "" {
		blocks = append(blocks, s.section)
	}
	rest := s.proposed
	if len(s.built) > 0 {
		blocks = append(blocks, designTable(s))
		rest = nil
		for _, e := range s.proposed {
			if e.width == 0 {
				rest = append(rest, e)
			}
		}
	}
	for _, e := range rest {
		if e.image {
			blocks = append(blocks, e.String())
		} else {
			blocks = append(blocks, "- "+e.String())
		}
	}
	if s.pull != "" {
		blocks = append(blocks, "Pull request: "+s.pull)
	}
	blocks = append(blocks, s.merged...)
	var packed bytes.Buffer
	z, err := zlib.NewWriterLevel(&packed, zlib.BestCompression)
	if err != nil {
		return "", false, err
	}
	_, err = io.WriteString(z, after)
	if err = errors.Join(err, z.Close()); err != nil {
		return "", false, err
	}
	blocks = append(blocks, "<!-- talos:design-state "+base64.StdEncoding.EncodeToString(packed.Bytes())+" -->", marker)
	return strings.Join(blocks, "\n\n"), len(found) > 0 && before == after, nil
}

// designTable sets the proposed and the built images side by side by width.
func designTable(s designState) string {
	var widths []int
	for _, e := range append(slices.Clone(s.proposed), s.built...) {
		if e.width > 0 && !slices.Contains(widths, e.width) {
			widths = append(widths, e.width)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(widths)))
	cell := func(entries []designEntry, width int) string {
		var parts []string
		for _, e := range entries {
			if e.width == width {
				parts = append(parts, e.String())
			}
		}
		if len(parts) == 0 {
			return "-"
		}
		return strings.ReplaceAll(strings.Join(parts, " "), "|", "/")
	}
	rows := []string{"| Width | Proposed | Built |", "| --- | --- | --- |"}
	for _, width := range widths {
		rows = append(rows, "| "+strconv.Itoa(width)+" px | "+cell(s.proposed, width)+" | "+cell(s.built, width)+" |")
	}
	return strings.Join(rows, "\n")
}

// ── evidence-prune ──────────────────────────────────────────────────────────

type pruneRequest struct {
	merged, list bool
	days         int // 0: no age limit
}

var daysPattern = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

func (r *run) preparePrune() error {
	const usage = "Usage: evidence-prune [--merged] [--older-than <days>] [--list]"
	for i := 0; i < len(r.args); i++ {
		switch r.args[i] {
		case "--merged":
			r.prune.merged = true
		case "--list":
			r.prune.list = true
		case "--older-than":
			i++
			if !daysPattern.MatchString(r.arg(i)) {
				return r.fail(2, "--older-than needs a positive whole number of days (got '%s'); %s", r.arg(i), usage)
			}
			r.prune.days, _ = strconv.Atoi(r.arg(i))
		default:
			return r.fail(2, "unknown argument '%s'; %s", r.args[i], usage)
		}
	}
	if !r.prune.merged && r.prune.days == 0 {
		return r.fail(2, "give --merged, --older-than <days> or both; %s", usage)
	}
	return nil
}

// pruneRefused is the one line for a read or write that GitHub refused.
func (r *run) pruneRefused(status int, message string) error {
	reason := "no response"
	if status != 0 {
		reason = strconv.Itoa(status)
	}
	message = strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return ' '
		}
		return c
	}, message)
	r.warnf("evidence-prune: github refused (%s): %s", reason, firstRunes(message, 300))
	return exit(1)
}

// pruneCall makes one request; on a refusal the line about it is written.
func (r *run) pruneCall(method, path string, payload any) (v any, status int, err error) {
	var res reply
	said := r.capture(func() {
		if payload == nil {
			res = r.get(path)
		} else {
			res = r.write(method, path, payload)
		}
	})
	v, decodeErr := decodeJSON(res.body)
	if res.ok && decodeErr == nil {
		return v, res.status, nil
	}
	message := text(field(v, "message"))
	if res.status == 0 {
		message = strings.TrimRight(said, "\n")
	} else if res.ok {
		message = "the answer is not valid JSON"
	}
	if method == http.MethodGet && res.status == http.StatusNotFound {
		return nil, res.status, exit(1) // the caller knows what is missing
	}
	return nil, res.status, r.pruneRefused(res.status, message)
}

var evidenceFolder = regexp.MustCompile(`^pr-([0-9]+)/.`)

func (r *run) pruneEvidence() error {
	branch := r.api + "/git/ref/heads/" + evidenceBranch
	if r.dry {
		r.println("[dry-run] GET " + branch + "; GET " + r.api + "/git/trees/<head>?recursive=1; per pr-<n> folder GET " + r.api +
			"/pulls/<n> (merged_at, state) and, with --older-than, GET " + r.api + "/commits?sha=" + evidenceBranch +
			"&path=pr-<n>&per_page=1; then the one commit: POST " + r.api + "/git/trees (base_tree, sha null per file), POST " + r.api +
			"/git/commits, PATCH " + r.api + "/git/refs/heads/" + evidenceBranch + " (no force); no write with --list")
		return nil
	}
	ref, status, err := r.pruneCall(http.MethodGet, branch, nil)
	if err != nil {
		if status == http.StatusNotFound {
			r.println("evidence-prune: no " + evidenceBranch + " branch")
			return nil
		}
		return err
	}
	head := text(field(ref, "object.sha"))
	if head == "" {
		return r.pruneRefused(200, "the branch head names no commit")
	}
	tree, status, err := r.pruneCall(http.MethodGet, r.api+"/git/trees/"+head+"?recursive=1", nil)
	if err != nil {
		if status == http.StatusNotFound {
			return r.pruneRefused(status, "Not Found")
		}
		return err
	}
	entries, listedTree := field(tree, "tree").([]any)
	if field(tree, "truncated") == true || !listedTree {
		return r.pruneRefused(200, "the evidence tree is truncated or unreadable; nothing pruned")
	}
	base := text(field(tree, "sha"))
	if base == "" {
		return r.pruneRefused(200, "the evidence tree has no sha")
	}
	files := map[int64][]string{}
	var folders []int64
	for _, entry := range entries {
		path := text(field(entry, "path"))
		m := evidenceFolder.FindStringSubmatch(path)
		if m == nil || text(field(entry, "type")) != "blob" {
			continue
		}
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		if files[n] == nil {
			folders = append(folders, n)
		}
		files[n] = append(files[n], path)
	}
	slices.Sort(folders)
	type pick struct {
		n      int64
		reason string
	}
	var picks []pick
	for _, n := range folders {
		if reason := r.pruneReason(strconv.FormatInt(n, 10)); reason != "" {
			picks = append(picks, pick{n, reason})
		}
	}
	if len(picks) == 0 {
		r.println("evidence-prune: nothing to prune")
		return nil
	}
	if r.prune.list {
		for _, p := range picks {
			r.printf("would-prune pr=%d reason=%s\n", p.n, p.reason)
		}
		return nil
	}
	gone := []any{}
	for _, p := range picks {
		for _, path := range files[p.n] {
			gone = append(gone, newObject("path", path, "mode", "100644", "type", "blob", "sha", nil))
		}
	}
	made, _, err := r.pruneCall(http.MethodPost, r.api+"/git/trees", newObject("base_tree", base, "tree", gone))
	if err != nil {
		return err
	}
	if text(field(made, "sha")) == "" {
		return r.pruneRefused(200, "the new tree has no sha")
	}
	commit, _, err := r.pruneCall(http.MethodPost, r.api+"/git/commits", newObject("message", "Prune QA evidence of finished PRs",
		"tree", field(made, "sha"), "parents", []string{head}))
	if err != nil {
		return err
	}
	if text(field(commit, "sha")) == "" {
		return r.pruneRefused(200, "the new commit has no sha")
	}
	// Without force a branch that moved since the read is refused, not overwritten.
	if _, _, err := r.pruneCall(http.MethodPatch, r.api+"/git/refs/heads/"+evidenceBranch, newObject("sha", field(commit, "sha"))); err != nil {
		return err
	}
	for _, p := range picks {
		r.printf("pruned pr=%d reason=%s\n", p.n, p.reason)
	}
	r.printf("pruned folders=%d files=%d\n", len(picks), len(gone))
	return nil
}

// pruneReason says why the evidence of a pull request may go, "" when it stays:
// it is open, too young, or cannot be read.
func (r *run) pruneReason(n string) string {
	read := func(path string) (v any) {
		r.capture(func() {
			if res := r.get(path); res.ok {
				v, _ = decodeJSON(res.body)
			}
		})
		return v
	}
	pull := read(r.api + "/pulls/" + n)
	state := ""
	if text(field(pull, "merged_at")) != "" {
		state = "merged"
	} else if text(field(pull, "state")) == "closed" {
		state = "closed"
	}
	if state == "" || r.prune.merged {
		return state
	}
	commits := listOf(read(r.api + "/commits?sha=" + evidenceBranch + "&path=pr-" + n + "&per_page=1"))
	if len(commits) == 0 {
		return ""
	}
	date := text(field(commits[0], "commit.committer.date"))
	if date == "" {
		date = text(field(commits[0], "commit.author.date"))
	}
	at, err := time.Parse(time.RFC3339, date)
	if err != nil || time.Since(at) <= time.Duration(r.prune.days)*24*time.Hour {
		return ""
	}
	return "older"
}
