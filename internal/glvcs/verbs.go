package glvcs

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/provider/proposal"

	"github.com/benmarte/talos/internal/attemptkey"
)

const evidenceBranch = "talos-evidence"

var readOnlyVerbs = []string{
	"resolve-repo", "current-user", "issue-assignees", "list-assignees", "list-issues", "view-issue", "has-spec",
	"check-epic-acceptance", "read-comments", "previous-comment", "read-attempt", "check-attempt", "list-prs",
	"view-pr", "diff-pr", "pr-files", "pr-head", "pr-head-ref", "pr-merge-commit", "pr-state", "pr-is-draft",
	"pr-mergeable", "pr-closes-issue", "check-pr-body", "check-pr-files", "check-closing-keyword", "find-pr",
	"pr-ci-runs", "pr-checks", "pr-checks-required", "ref-checks-required", "ci-failure-excerpt",
	"list-default-commits", "list-regresses", "list-merged-prs",
	// Refused below, but not as writes.
	"capabilities", "slug-for", "user-id", "list-sprint", "check-approval-sha", "pr-behind", "base-protection",
	"required-roles", "rate-limit",
}

// run is the dispatcher: the verbs, and the refusals of what GitLab or this
// package does not do. Nothing falls through to a success.
func (c *call) run() error {
	if c.verb == "" {
		return c.fail(1, "Usage: pipeline-vcs.sh [--dry-run] <verb> [args...]")
	}
	if c.env("TALOS_RESULT_READONLY") == "1" && !contains(readOnlyVerbs, c.verb) {
		return c.fail(2, "pipeline-vcs: reason=result-readonly")
	}
	switch c.verb {
	case "resolve-repo":
		return c.resolveRepo()
	case "current-user":
		return c.currentUser()
	case "assign-issue":
		c.assign("issues", c.arg(0))
		return nil
	case "assign-pr":
		c.assign("merge_requests", c.arg(0))
		return nil
	case "issue-assignees":
		return c.issueAssignees()
	case "unassign-issue":
		return c.unassignIssue()
	case "list-assignees", "list-issues", "list-prs", "find-pr":
		return c.list()
	case "list-default-commits":
		return c.listDefaultCommits()
	case "list-regresses":
		return c.listRegresses()
	case "list-merged-prs":
		return c.listMerged()
	case "batch-members":
		return c.batchMembers()
	case "view-issue":
		return c.viewIssue()
	case "has-spec":
		return c.hasSpec()
	case "check-epic-acceptance":
		return c.checkEpic()
	case "comment-issue":
		return c.comment("issues")
	case "comment-pr":
		return c.comment("merge_requests")
	case "post-threat-model", "post-design":
		return c.postSection()
	case "close-issue":
		return c.closeIssue()
	case "label-issue":
		return c.label("issues")
	case "label-pr":
		return c.label("merge_requests")
	case "create-issue":
		return c.createIssue()
	case "create-pr":
		return c.createPR()
	case "ready-pr", "draft-pr":
		return c.setDraft()
	case "pr-is-draft":
		return c.isDraft()
	case "pr-ci-runs":
		return c.fail(2, "pipeline-vcs: pr-ci-runs: not supported for provider gitlab (exit 2, unverified)")
	case "view-pr":
		return c.viewPR()
	case "pr-state":
		return c.prState()
	case "pr-head-ref", "pr-head", "pr-merge-commit":
		return c.prField()
	case "read-comments":
		return c.readComments()
	case "previous-comment":
		return c.previousComment()
	case "read-attempt", "check-attempt":
		return c.attempts()
	case "record-attempt":
		return c.recordAttempt()
	case "diff-pr":
		return c.diffPR()
	case "pr-files", "check-pr-files":
		return c.prFiles()
	case "check-pr-body":
		return c.checkPRBody()
	case "check-closing-keyword":
		return c.checkClosingKeyword()
	case "pr-closes-issue":
		return c.prClosesIssue()
	case "checkout-pr":
		return c.checkoutPR()
	case "conflict-files":
		return c.conflictFiles()
	case "approve-pr":
		return c.approvePR()
	case "edit-pr-body":
		return c.editPRBody()
	case "upsert-pr-comment":
		return c.upsertPRComment()
	case "attach-files":
		return c.attachFiles()
	case "attach-design":
		return c.attachDesign()
	case "evidence-prune":
		return c.evidencePrune()
	case "mark-needs-owner":
		return c.markNeedsOwner()
	case "list-needs-owner":
		return c.listNeedsOwner()
	case "pr-mergeable":
		return c.prMergeable()
	case "update-branch":
		return c.updateBranch()
	case "merge-pr":
		return c.mergePR()
	case "enqueue-pr":
		return c.enqueuePR()
	case "rerun-ci":
		return c.rerunCI()
	case "pr-checks":
		return c.prChecks()
	case "pr-checks-required":
		return c.prChecksRequired()
	case "ref-checks-required":
		return c.refChecksRequired()
	case "ci-failure-excerpt":
		c.println("ci-failure-excerpt: unavailable (the gitlab provider has no CI log reader)")
		return nil
	case "renders-mermaid":
		return nil
	case "rate-limit", "cancel-pr-runs", "cancel-ref-runs", "list-sprint":
		return c.fail(2, "pipeline-vcs: %s: not implemented for provider 'gitlab'", c.verb)
	case "capabilities", "check-approval-sha", "post-approval", "post-verdict", "required-roles",
		"draft-append", "slug-for", "assert-sync", "forbidden-files-patterns", "forbidden-files-judge",
		"design-kit", "design-write", "design-copy", "design-serve":
		return c.fail(2, "pipeline-vcs: %s: not an operation of the GitLab adapter; the caller's shared layer runs it", c.verb)
	}
	return c.fail(1, "pipeline-vcs: unknown verb: %s", c.verb)
}

// ── Reads of one item ────────────────────────────────────────────────────────

func (c *call) requireIID(n string) error {
	if isDigits(n) {
		return nil
	}
	return c.fail(1, "pipeline-vcs: %s: expected a numeric MR iid, got '%s'", c.verb, n)
}

// item reads an issue or a merge request by its iid, never by its global id.
func (c *call) item(kind, n string) (*object, error) {
	p, err := c.project()
	if err != nil {
		return nil, err
	}
	return c.getObject(p + "/" + kind + "/" + n)
}

// findMR reads a merge request by iid or by source branch and returns its iid.
func (c *call) findMR(ref string) (string, *object, error) {
	n := strings.TrimPrefix(ref, "!")
	if !isDigits(n) {
		if ref == "" {
			return "", nil, errors.New("missing merge request number")
		}
		p, err := c.project()
		if err != nil {
			return "", nil, err
		}
		for _, state := range []string{"opened", "all"} {
			list, err := c.getAll(p + "/merge_requests?state=" + state + "&source_branch=" + url.QueryEscape(ref) + "&per_page=100")
			if err != nil {
				return "", nil, err
			}
			if len(list) > 1 {
				return "", nil, errors.New("more than one merge request has the source branch '" + ref + "'; give its number")
			}
			if len(list) == 1 {
				iid, ok := intText(asObject(list[0]).get("iid"))
				if !ok {
					return "", nil, errors.New("GitLab sent a merge request without an iid")
				}
				n = iid
				break
			}
		}
		if !isDigits(n) {
			return "", nil, errors.New("no merge request has the source branch '" + ref + "'")
		}
	}
	mr, err := c.item("merge_requests", n)
	return n, mr, err
}

// target of a kind of write: issues only by number, merge requests also by branch.
func (c *call) findItem(kind, ref string) (string, *object, error) {
	if kind == "merge_requests" {
		return c.findMR(ref)
	}
	n := strings.TrimPrefix(ref, "#")
	if !isDigits(n) {
		return "", nil, errors.New("expected a numeric issue number, got '" + ref + "'")
	}
	issue, err := c.item(kind, n)
	return n, issue, err
}

func headSHA(mr *object) string {
	return strings.ToLower(asText(firstTruthy(mr.get("sha"), asObject(mr.get("diff_refs")).get("head_sha"))))
}

// normalise adds the keys the router reads next to GitLab's own.
func normalise(item *object, mr bool) *object {
	item.set("number", item.get("iid"))
	item.set("body", asText(item.get("description")))
	labels := []any{}
	for _, l := range asList(item.get("labels")) {
		if asObject(l) == nil {
			l = newObject("name", l)
		}
		labels = append(labels, l)
	}
	item.set("labels", labels)
	if author := asObject(item.get("author")); author != nil {
		if _, ok := author.lookup("login"); !ok {
			author = author.clone()
			name, ok := author.lookup("username")
			if !ok {
				name = ""
			}
			author.set("login", name)
			item.set("author", author)
		}
	}
	if !mr {
		return item
	}
	from, to := item.get("source_project_id"), item.get("target_project_id")
	item.set("headRefName", asText(firstTruthy(item.get("source_branch"), item.get("sourceBranch"))))
	item.set("baseRefName", asText(firstTruthy(item.get("target_branch"), item.get("targetBranch"))))
	item.set("isDraft", truthy(item.get("draft")))
	item.set("isCrossRepository", from == nil || !sameValue(from, to))
	return item
}

// notes reads every note of an issue or merge request, oldest first, without
// GitLab's system notes, in the read-comments shape.
func (c *call) notes(kind, n string) ([]*object, error) {
	p, err := c.project()
	if err != nil {
		return nil, err
	}
	list, err := c.getAll(p + "/" + kind + "/" + n + "/notes?per_page=100&order_by=created_at&sort=asc")
	if err != nil {
		return nil, err
	}
	mode := c.env("TALOS_DESIGN_REVIEW")
	var out []*object
	for _, v := range list {
		note := asObject(v)
		id, ok := note.lookup("id")
		if !ok {
			return nil, errors.New("GitLab sent a note without an id")
		}
		if truthy(note.get("system")) {
			continue
		}
		comment := newObject("id", id, "body", asText(note.get("body")))
		if link := note.get("url"); (mode == "1" || mode == "owner") && truthy(link) {
			comment.set("url", link)
		}
		comment.set("author", newObject("login", asText(asObject(note.get("author")).get("username"))))
		comment.set("createdAt", asText(note.get("created_at")))
		comment.set("updatedAt", asText(note.get("updated_at")))
		out = append(out, comment)
	}
	return out, nil
}

func (c *call) resolveRepo() error {
	repo := c.a.repo
	if repo == "" {
		if r := splitRemote(c.origin()); r.host == defaultHost && strings.Contains(r.path, "/") {
			repo = r.path
		}
	}
	if repo == "" {
		return c.fail(1, "pipeline-vcs: resolve-repo: the origin remote does not name a gitlab.com project; set vcs.repo")
	}
	c.println(remoteLogin.ReplaceAllString(repo, "//"))
	return nil
}

func (c *call) currentUser() error {
	who := c.identity()
	switch who.state {
	case "ok":
		c.println(who.login)
		return nil
	case "failed":
		return c.fail(4, "pipeline-vcs: current-user: the lookup of the authenticated user failed")
	case "refused":
		return c.fail(3, "pipeline-vcs: current-user: the lookup of the authenticated user was refused, or gave no valid login")
	}
	return c.fail(1, "pipeline-vcs: current-user: no authenticated user resolved")
}

// ── Assignees ────────────────────────────────────────────────────────────────

func (c *call) assignees(kind, n string) (names []string, ids []any, err error) {
	item, err := c.item(kind, n)
	if err != nil {
		return nil, nil, err
	}
	for _, v := range asList(item.get("assignees")) {
		who := asObject(v)
		if name := asText(who.get("username")); name != "" {
			names = append(names, name)
			ids = append(ids, who.get("id"))
		}
	}
	return names, ids, nil
}

func (c *call) setAssignees(kind, n string, ids []any) error {
	p, err := c.project()
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		ids = []any{0} // GitLab's way to say nobody
	}
	_, err = c.write(http.MethodPut, p+"/"+kind+"/"+n, newObject("assignee_ids", ids))
	return err
}

func (c *call) addAssignee(kind, n, login string) error {
	_, ids, err := c.assignees(kind, n)
	if err != nil {
		return err
	}
	users, err := c.getList("users?username=" + url.QueryEscape(login))
	if err != nil {
		return err
	}
	for _, v := range users {
		user := asObject(v)
		if id, ok := intText(user.get("id")); ok && strings.EqualFold(asText(user.get("username")), login) {
			return c.setAssignees(kind, n, append(ids, json.Number(id)))
		}
	}
	return errors.New("GitLab has no user '" + login + "'")
}

// assign is assign-issue and assign-pr. Every failure is a warning: it never
// fails the verb that asked, and never reads as an assignment.
func (c *call) assign(kind, n string) {
	verb, what, them := "assign-issue", "issue number", "current assignee; leaving it untouched"
	if kind == "merge_requests" {
		verb, what, them = "assign-pr", "PR number", "assignees; leaving them untouched"
	}
	want := strip(c.cfg("issues.assignee"))
	if want == "" {
		c.warn("pipeline-vcs: %s: issues.assignee is empty -- treating it as 'none' (not assigning); remove the key for 'self'", verb)
		return
	}
	if strings.EqualFold(want, "none") {
		return
	}
	if !isDigits(n) {
		c.warn("pipeline-vcs: %s: WARNING -- %s must be an integer, got '%s'; not assigned", verb, what, n)
		return
	}
	if c.dry {
		if verb == "assign-pr" {
			_ = c.dryRun("assign-pr #%s: read the assignees; unless '%s' is one, add it and read it back", n, want)
		} else {
			_ = c.dryRun("assign-issue #%s: read the current assignee; if empty, assign '%s' and read it back", n, want)
		}
		return
	}
	hint := ""
	if verb == "assign-issue" {
		hint = "; Talos routes only assigned issues, so #" + n + " will not route until it is assigned (or run: talos.sh claim " + n + ")"
	}
	names, _, err := c.assignees(kind, n)
	if err != nil {
		c.warn("pipeline-vcs: %s: WARNING -- could not read #%s's %s", verb, n, them)
		return
	}
	if verb == "assign-issue" && len(names) > 0 {
		c.warn("pipeline-vcs: assign-issue: #%s already assigned to %s; preserving", n, strings.Join(names, ","))
		return
	}
	id := want
	if strings.EqualFold(want, "self") {
		if id = strip(c.cfg("identity.name")); id == "" {
			id = c.identity().login
		}
		if id == "" {
			c.warn("pipeline-vcs: %s: WARNING -- could not resolve the operator identity (issues.assignee: self); #%s left unassigned%s", verb, n, hint)
			return
		}
	}
	if containsFold(names, id) {
		c.warn("pipeline-vcs: %s: #%s already assigned to %s", verb, n, id)
		return
	}
	if err := c.addAssignee(kind, n, id); err != nil {
		c.warn("pipeline-vcs: %s: WARNING -- could not assign #%s to '%s': %s%s", verb, n, id, err.Error(), hint)
		return
	}
	if names, _, err = c.assignees(kind, n); err == nil && containsFold(names, id) {
		c.println(verb + ": #" + n + " assigned to " + id)
		return
	}
	c.warn("pipeline-vcs: %s: WARNING -- '%s' is not #%s's assignee on read-back (not assignable in this project?); left unassigned%s", verb, id, n, hint)
}

// assignNew assigns what create-issue or create-pr made; stdout keeps only the
// address of the new item.
func (c *call) assignNew(kind, n string) {
	out := c.out
	c.out = c.errb
	c.assign(kind, n)
	c.out = out
}

func (c *call) issueAssignees() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: issue-assignees: issue number must be an integer, got '%s'", n)
	}
	if c.dry {
		return c.dryRun("issue-assignees #%s: read the assignees", n)
	}
	names, _, err := c.assignees("issues", n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: issue-assignees: could not read #%s's assignees", n)
	}
	for _, name := range names {
		c.println(name)
	}
	return nil
}

func (c *call) unassignIssue() error {
	n, login := c.arg(0), c.arg(1)
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: unassign-issue: issue number must be an integer, got '%s'", n)
	}
	if login == "" {
		return c.fail(1, "pipeline-vcs: unassign-issue: usage: unassign-issue <n> <login>")
	}
	if c.dry {
		return c.dryRun("unassign-issue #%s: read the assignees; if '%s' is one, remove it and read it back", n, login)
	}
	names, ids, err := c.assignees("issues", n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not read #%s's assignees; nothing changed", n)
	}
	if !containsFold(names, login) {
		c.println("unassign-issue: #" + n + " not assigned to " + login)
		return nil
	}
	var keep []any
	for i, name := range names {
		if !strings.EqualFold(name, login) {
			keep = append(keep, ids[i])
		}
	}
	if err := c.setAssignees("issues", n, keep); err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not unassign '%s' from #%s: %s", login, n, err.Error())
	}
	names, _, err = c.assignees("issues", n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not read #%s back; '%s' may still be its assignee", n, login)
	}
	if containsFold(names, login) {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- '%s' is still #%s's assignee on read-back", login, n)
	}
	c.println("unassign-issue: #" + n + " unassigned " + login)
	return nil
}

// ── Lists ────────────────────────────────────────────────────────────────────

// records reads every page of issues or merge requests; each must have an iid.
func (c *call) records(path string) ([]*object, error) {
	list, err := c.getAll(path)
	if err != nil {
		return nil, err
	}
	out := make([]*object, 0, len(list))
	for _, v := range list {
		o := asObject(v)
		if _, ok := intText(o.get("iid")); !ok {
			return nil, errors.New("missing GitLab iid")
		}
		out = append(out, o)
	}
	return out, nil
}

func (c *call) list() error {
	resource, state := "issues", "opened"
	n, want := c.arg(0), firstText(c.arg(1), "open")
	switch c.verb {
	case "list-prs":
		resource = "merge_requests"
	case "find-pr":
		resource = "merge_requests"
		if !isDigits(n) {
			return c.fail(1, "pipeline-vcs: find-pr: issue number must be an integer, got '%s'", n)
		}
		if want == "merged" || want == "closed" || want == "all" {
			state = want
		}
	case "list-issues":
		if contains(c.args, "--issue") {
			return c.fail(2, "pipeline-vcs: list-issues: --issue is not implemented for provider gitlab")
		}
	}
	path := c.planProject() + "/" + resource + "?state=" + state + "&per_page=100"
	if c.dry {
		return c.dryRun("glab api --paginate %s", path)
	}
	items, err := c.records(path)
	if err != nil {
		return err
	}
	switch c.verb {
	case "list-assignees":
		out := &object{}
		for _, item := range items {
			who := []any{}
			for _, v := range asList(item.get("assignees")) {
				if name := asText(asObject(v).get("username")); name != "" {
					who = append(who, name)
				}
			}
			if key, _ := intText(item.get("iid")); len(who) > 0 {
				out.set(key, who)
			}
		}
		c.println(dumps(out))
	case "find-pr":
		c.findPR(items, n, want)
	default:
		out := []any{}
		for _, item := range items {
			out = append(out, normalise(item, c.verb == "list-prs"))
		}
		c.println(dumps(out))
	}
	return nil
}

func branchOf(mr *object) string {
	return asText(firstTruthy(mr.get("source_branch"), mr.get("sourceBranch")))
}

func (c *call) findPR(items []*object, n, want string) {
	ref := issueRef{number: n, host: c.repoHost()}
	if repo := c.repoPath(); projectPath.MatchString(repo) {
		ref.repo = repo
	}
	for _, mr := range items {
		title := asText(mr.get("title"))
		text := title + " " + asText(mr.get("description"))
		match := branchNames(branchOf(mr), n)
		if !match {
			if want == "merged" {
				match = ref.closes(text, true)
			} else {
				match = mentions(text, n)
			}
		}
		if !match {
			continue
		}
		state := "CLOSED"
		switch asText(mr.get("state")) {
		case "opened":
			state = "OPEN"
		case "merged":
			state = "MERGED"
		}
		c.println(dumps(newObject("number", mr.get("iid"), "state", state, "title", title, "headRefName", branchOf(mr))))
	}
}

// since reads the one optional flag of the history lists.
func (c *call) since() (string, error) {
	if len(c.args) == 0 {
		return "", nil
	}
	if len(c.args) == 2 && c.args[0] == "--since" {
		if _, err := time.Parse("2006-01-02", c.args[1]); err == nil {
			return c.args[1], nil
		}
	}
	return "", c.fail(1, "pipeline-vcs: %s: usage: %s [--since YYYY-MM-DD]", c.verb, c.verb)
}

func (c *call) listDefaultCommits() error {
	since, err := c.since()
	if err != nil {
		return err
	}
	path := c.planProject() + "/repository/commits?per_page=100"
	if c.a.base != "" {
		path += "&ref_name=" + url.QueryEscape(c.a.base)
	}
	if since != "" {
		path += "&since=" + since + "T00:00:00Z"
	}
	if c.dry {
		return c.dryRun("glab api --paginate %s", path)
	}
	list, err := c.getAll(path)
	if err != nil {
		return err
	}
	out := []any{}
	for _, v := range list {
		commit := asObject(v)
		sha, ok1 := commit.lookup("id")
		date, ok2 := commit.lookup("committed_date")
		message := firstTruthy(commit.get("message"))
		ok3 := true
		if message == nil {
			message, ok3 = commit.lookup("title")
		}
		if !ok1 || !ok2 || !ok3 {
			return c.fail(1, "pipeline-vcs: list-default-commits: unreadable commit list")
		}
		subject := ""
		if lines := splitLines(asText(message)); len(lines) > 0 {
			subject = lines[0]
		}
		out = append(out, newObject("sha", sha, "subject", subject, "date", date))
	}
	c.println(dumps(out))
	return nil
}

var regressLine = regexp.MustCompile(`^\*\*Regresses:\*\*\s+#([0-9]+)`)

func (c *call) listRegresses() error {
	since, err := c.since()
	if err != nil {
		return err
	}
	query := "?scope=all&state=all&per_page=100"
	if since != "" {
		query += "&created_after=" + since + "T00:00:00Z"
	}
	p := c.planProject()
	if c.dry {
		return c.dryRun("glab api --paginate %s/issues%s; glab api --paginate %s/merge_requests%s | the **Regresses:** lines", p, query, p, query)
	}
	out := []any{}
	for _, kind := range [][2]string{{"issues", "issue"}, {"merge_requests", "pr"}} {
		list, err := c.getAll(p + "/" + kind[0] + query)
		if err != nil {
			return err
		}
		for _, v := range list {
			item := asObject(v)
			number, ok1 := item.lookup("iid")
			created, ok2 := item.lookup("created_at")
			if !ok1 || !ok2 {
				return c.fail(1, "pipeline-vcs: list-regresses: unreadable issue or PR list")
			}
			date := asText(created)
			if since != "" && capRunes(date, 10) < since {
				continue
			}
			for _, line := range splitLines(asText(item.get("description"))) {
				if m := regressLine.FindStringSubmatch(line); m != nil {
					out = append(out, newObject("number", number, "kind", kind[1], "date", created,
						"regresses", json.Number(trimZeros(m[1]))))
				}
			}
		}
	}
	c.println(dumps(out))
	return nil
}

func trimZeros(digits string) string {
	return firstText(strings.TrimLeft(digits, "0"), "0")
}

func parseWhen(s string) (time.Time, error) {
	var err error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02"} {
		var t time.Time
		if t, err = time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, err
}

func (c *call) listMerged() error {
	since, err := c.since()
	if err != nil {
		return err
	}
	path := c.planProject() + "/merge_requests?state=merged&order_by=updated_at&sort=desc&per_page=100"
	if c.a.base != "" {
		path += "&target_branch=" + url.QueryEscape(c.a.base)
	}
	if since != "" {
		path += "&updated_after=" + since + "T00:00:00Z"
	}
	if c.dry {
		return c.dryRun("glab api --paginate %s", path)
	}
	list, err := c.getAll(path)
	if err != nil {
		return err
	}
	var floor time.Time
	if since != "" {
		floor, _ = time.Parse("2006-01-02", since)
	}
	type row struct {
		at  time.Time
		val *object
	}
	var rows []row
	for _, v := range list {
		mr := asObject(v)
		number, ok1 := mr.lookup("iid")
		title, ok2 := mr.lookup("title")
		if !ok1 || !ok2 {
			return c.fail(1, "pipeline-vcs: list-merged-prs: unreadable PR list")
		}
		merged := asText(mr.get("merged_at"))
		if asText(mr.get("state")) != "merged" || merged == "" {
			continue
		}
		at, err := parseWhen(merged)
		if err != nil {
			return c.fail(1, "pipeline-vcs: list-merged-prs: unreadable PR list")
		}
		if at.Before(floor) {
			continue
		}
		var issue any
		if n := closedIssue(asText(mr.get("source_branch")), asText(title)+" "+asText(mr.get("description")), c.repoPath()); n != "" {
			issue = json.Number(trimZeros(n))
		}
		rows = append(rows, row{at, newObject("number", number, "issue", issue, "title", asText(title), "mergedAt", merged)})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	out := []any{}
	for _, r := range rows {
		out = append(out, r.val)
	}
	c.println(dumps(out))
	return nil
}

func (c *call) batchMembers() error {
	lead := c.arg(0)
	if !isDigits(lead) {
		return c.fail(2, "pipeline-vcs: batch-members: usage: batch-members <lead>")
	}
	if c.dry {
		return c.dryRun("list-issues, then the open issues with a line 'Batched into: #%s'", lead)
	}
	items, err := c.records(c.planProject() + "/issues?state=opened&per_page=100")
	if err != nil {
		c.report(err)
		return c.fail(3, "pipeline-vcs: batch-members: could not read the issue list")
	}
	line := regexp.MustCompile(`(?m)^[ \t]*Batched into:[ \t]*#` + lead + `(?:[^0-9]|$)`)
	var found []int
	for _, item := range items {
		epic := false
		for _, name := range labelNames(item.get("labels")) {
			epic = epic || strings.HasPrefix(name, "epic:")
		}
		number, _ := intText(item.get("iid"))
		n, err := strconv.Atoi(number)
		if err == nil && epic && line.MatchString(asText(item.get("description"))) {
			found = append(found, n)
		}
	}
	sort.Ints(found)
	for i, n := range found {
		if i == 0 || found[i-1] != n {
			c.println(strconv.Itoa(n))
		}
	}
	return nil
}

// ── Issues ───────────────────────────────────────────────────────────────────

func (c *call) viewIssue() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: view-issue: expected a numeric issue number, got '%s'", n)
	}
	if c.dry {
		_ = c.dryRun("glab issue view %s --output json%s", n, c.rarg())
		return c.dryRun("glab api --paginate %s/issues/%s/notes?per_page=100&order_by=created_at&sort=asc", c.planProject(), n)
	}
	if !contains(c.args, "--spec") && !contains(c.args, "--since-stage") {
		issue, comments, err := c.issueWithNotes(n)
		if err != nil {
			return err
		}
		issue.set("comments", toList(comments))
		c.println(dumps(issue))
		return nil
	}
	doc, err := c.issueDocument(n, contains(c.args, "--spec"))
	if err != nil {
		return err
	}
	c.println(dumps(doc))
	return nil
}

func (c *call) issueWithNotes(n string) (*object, []*object, error) {
	issue, err := c.item("issues", n)
	if err != nil {
		return nil, nil, err
	}
	comments, err := c.notes("issues", n)
	if err != nil {
		c.report(err)
		return nil, nil, c.fail(1, "pipeline-vcs: view-issue: could not fetch issue #%s notes", n)
	}
	return normalise(issue, false), comments, nil
}

// issueDocument is view-issue with --spec or --since-stage.
func (c *call) issueDocument(n string, spec bool) (*object, error) {
	issue, comments, err := c.issueWithNotes(n)
	if err != nil {
		return nil, err
	}
	meta := newObject("title", asText(issue.get("title")), "body", asText(issue.get("body")),
		"labels", issue.get("labels"), "author", issue.get("author"))
	if !spec {
		return c.deltaDocument(meta, comments), nil
	}
	doc, decided := c.specDocument(meta, comments, c.env("TALOS_DESIGN_REVIEW"))
	if !decided {
		return doc, nil
	}
	events, err := c.designEvents(n)
	if err != nil {
		c.report(err)
		c.warn("pipeline-vcs: view-issue: could not read the label history of issue #%s; no design decision counts", n)
		doc.set("design_events", nil)
		return doc, nil
	}
	doc.set("design_events", events)
	return doc, nil
}

// designEvents is the design:* label history of an issue, every page.
func (c *call) designEvents(n string) ([]any, error) {
	p, err := c.project()
	if err != nil {
		return nil, err
	}
	list, err := c.getAll(p + "/issues/" + n + "/resource_label_events?per_page=100")
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, v := range list {
		event := asObject(v)
		action := asText(event.get("action"))
		_, ok1 := event.lookup("label")
		at, ok2 := event.lookup("created_at")
		if (action != "add" && action != "remove") || !ok1 || !ok2 {
			return nil, errors.New("GitLab sent an unreadable label event")
		}
		label := asText(asObject(event.get("label")).get("name"))
		if !strings.HasPrefix(strings.ToLower(label), "design:") {
			continue
		}
		who := asText(asObject(event.get("user")).get("username"))
		out = append(out, newObject("label", label, "action", action, "actor", who, "human", who != "", "at", at))
	}
	return out, nil
}

func (c *call) hasSpec() error {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: has-spec: missing issue number")
	}
	if c.dry {
		return c.dryRun("has-spec: view-issue %s | scan for an 'acceptance criteria' heading with a checklist item, or a spec:ready label", n)
	}
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: has-spec: expected a numeric issue number, got '%s'", n)
	}
	issue, err := c.item("issues", n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: has-spec: could not fetch issue #%s", n)
	}
	if !hasSpec(normalise(issue, false)) {
		return exit(1)
	}
	return nil
}

var openBox = regexp.MustCompile(`^\s*-\s*\[\s\]\s*(.*)$`)

func (c *call) checkEpic() error {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: check-epic-acceptance: missing issue number")
	}
	if c.dry {
		return c.dryRun("glab issue view %s --output json%s | .description | scan for unticked '- [ ]' checklist lines", n, c.rarg())
	}
	_, issue, err := c.findItem("issues", n)
	if err != nil {
		return err
	}
	if _, ok := issue.lookup("description"); !ok {
		return c.fail(1, "pipeline-vcs: check-epic-acceptance: could not read the description of issue #%s -- not closing", n)
	}
	open := false
	for _, line := range strings.Split(asText(issue.get("description")), "\n") {
		if m := openBox.FindStringSubmatch(line); m != nil {
			open = true
			c.println(strip(m[1]))
		}
	}
	if open {
		return exit(1)
	}
	return nil
}

// noteURL is the address glab prints for a new note.
func (c *call) noteURL(kind, n string, item *object, rep *reply) string {
	link := asText(item.get("web_url"))
	if link == "" && c.where != nil {
		link = c.where.server.root + "/" + c.where.path + "/-/" + kind + "/" + n
	}
	if id, ok := intText(rep.object().get("id")); ok {
		link += "#note_" + id
	}
	return link
}

// postNote writes one note and returns its address.
func (c *call) postNote(kind, ref, body string) (string, error) {
	n, item, err := c.findItem(kind, ref)
	if err != nil {
		return "", err
	}
	p, err := c.project()
	if err != nil {
		return "", err
	}
	rep, err := c.write(http.MethodPost, p+"/"+kind+"/"+n+"/notes", newObject("body", validText(body)))
	if err != nil {
		return "", err
	}
	return c.noteURL(kind, n, item, rep), nil
}

func glabKind(kind string) string {
	if kind == "issues" {
		return "issue"
	}
	return "mr"
}

func (c *call) comment(kind string) error {
	body, err := c.commentBody()
	if err != nil {
		return err
	}
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	if c.dry {
		return c.dryRun("glab %s note %s --message %s%s", glabKind(kind), c.args[0], body, c.rarg())
	}
	link, err := c.postNote(kind, c.args[0], body)
	if err != nil {
		return err
	}
	c.println(link)
	return nil
}

var threatHeading = regexp.MustCompile(`(?m)^[ \t]*## Threat model[ \t]*$`)
var designHeading = regexp.MustCompile(`(?m)^[ \t]*## Design[ \t]*$`)

func (c *call) postSection() error {
	n := c.arg(0)
	if !isDigits(n) || len(c.args) != 3 || c.args[1] != "--body-file" {
		return c.fail(2, "pipeline-vcs: %s: Usage: %s <n> --body-file <path|->", c.verb, c.verb)
	}
	section, err := c.source(c.args[2], "GitHub's limit")
	if err != nil {
		return err
	}
	unix := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	section = strings.TrimRight(unix.Replace(section), "\n")
	design, heading, pattern := c.verb == "post-design", "## Threat model", threatHeading
	if design {
		heading, pattern = "## Design", designHeading
	}
	if !pattern.MatchString(section) {
		return c.fail(1, "pipeline-vcs: %s: the body has no `%s` line; nothing posted.", c.verb, heading)
	}
	if design && proposal.HoldsThreat(section) {
		return c.fail(1, "pipeline-vcs: post-design: the section holds a threat model or HTML heading; only the threat stage writes one. Nothing posted.")
	}
	if c.dry {
		return c.dryRun("view-issue %s --spec; then comment-issue %s (the latest PM spec, a blank line, the section)", n, n)
	}
	issue, comments, err := c.issueWithNotes(n)
	if err != nil {
		var status *exitError
		if !errors.As(err, &status) {
			c.report(err)
		}
		return c.fail(1, "pipeline-vcs: %s: could not read the spec of issue #%s; nothing posted.", c.verb, n)
	}
	mode := "0"
	if design {
		mode = proposal.ReviewMode(c.cfg("design.approval"))
	}
	doc, _ := c.specDocument(issue, comments, mode)
	kept := asList(doc.get("comments"))
	spec := ""
	if len(kept) > 0 {
		text := bodyOf(asObject(kept[len(kept)-1]))
		if at := strings.Index(text, "**PM spec:**"); at >= 0 {
			spec = unix.Replace(text[at:])
		}
	}
	if spec == "" {
		return c.fail(1, "pipeline-vcs: %s: issue #%s has no PM spec comment; nothing posted.", c.verb, n)
	}
	var body string
	if design {
		version, _ := doc.get("design_version").(int)
		history := proposal.History{Version: version, Owner: c.cfg("design.approval") == "owner", Base: c.baseBranch(), Git: func(args ...string) string {
			out, err := c.git("", args...)
			if err != nil {
				return ""
			}
			return out
		}}
		for _, note := range asList(doc.get("design_comments")) {
			history.Note(bodyOf(asObject(note)))
		}
		body, err = history.Publish(spec, section)
		if err != nil {
			return c.fail(1, "pipeline-vcs: post-design: %s", err)
		}
		if body == "" {
			c.println("post-design: unchanged proposal for #" + n)
			return nil
		}
	} else {
		switch {
		case strings.HasSuffix(spec, "\n\n"):
		case strings.HasSuffix(spec, "\n"):
			spec += "\n"
		default:
			spec += "\n\n"
		}
		body = spec + section
	}
	if err := c.checkCaps(body, "GitHub's limit"); err != nil {
		return err
	}
	c.written = "comment-issue"
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	rep, err := c.write(http.MethodPost, p+"/issues/"+n+"/notes", newObject("body", validText(body)))
	if err != nil {
		return err
	}
	c.println(c.noteURL("issues", n, issue, rep))
	return nil
}

func (c *call) closeIssue() error {
	silent := len(c.args) == 2 && c.args[1] == "--no-comment"
	body := ""
	if !silent {
		var err error
		if body, err = c.freeText(); err != nil {
			return err
		}
		if err := c.designGuard(nil, body); err != nil {
			return err
		}
	}
	ref := c.arg(0)
	if c.dry {
		if silent {
			return c.dryRun("glab issue close %s%s (--no-comment)", ref, c.rarg())
		}
		return c.dryRun("glab issue note %s --message <body> && glab issue close %s%s", ref, ref, c.rarg())
	}
	if !silent {
		if strip(body) == "" {
			return c.fail(1, "pipeline-vcs: close-issue: comment on issue #%s was not posted; issue left open", ref)
		}
		link, err := c.postNote("issues", ref, body)
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: close-issue: comment on issue #%s was not posted; issue left open", ref)
		}
		c.println(link)
	}
	n := strings.TrimPrefix(ref, "#")
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: close-issue: expected a numeric issue number, got '%s'", ref)
	}
	return c.update("issues", n, newObject("state_event", "close"))
}

// update changes one item and prints its address, as glab does.
func (c *call) update(kind, n string, change *object) error {
	p, err := c.project()
	if err != nil {
		return err
	}
	rep, err := c.write(http.MethodPut, p+"/"+kind+"/"+n, change)
	if err != nil {
		return err
	}
	if link := asText(rep.object().get("web_url")); link != "" {
		c.println(link)
	}
	return nil
}

// landingLock keeps merges and label writes of this checkout apart, as the
// reference does. Only a guarded merge needs a checkout.
func (c *call) landingLock(guarded bool) error {
	dir := c.commonDir()
	if dir == "" && !guarded {
		return nil
	}
	if dir != "" {
		if _, ok := c.lock(filepath.Join(dir, "talos-landing"), 10); ok {
			return nil
		}
	}
	return c.fail(5, "pipeline-vcs: %s: landing lock unavailable; nothing written", c.verb)
}

func (c *call) label(kind string) error {
	var add, remove []string
	for i := 1; i < len(c.args); i++ {
		switch c.args[i] {
		case "--add", "--remove":
			if i+1 >= len(c.args) {
				return c.fail(2, "pipeline-vcs: %s: %s needs a value; Usage: %s <n> [--add <label>]... [--remove <label>]...", c.verb, c.args[i], c.verb)
			}
			if c.args[i] == "--add" {
				add = append(add, c.args[i+1])
			} else {
				remove = append(remove, c.args[i+1])
			}
			i++
		case "--require-marker":
			if kind == "issues" {
				add = append(add, c.args[i])
			}
		default:
			add = append(add, c.args[i])
		}
	}
	if err := c.designGuard(append(append([]string(nil), add...), remove...), ""); err != nil {
		return err
	}
	if c.dry {
		line := "glab " + glabKind(kind) + " update " + c.arg(0)
		for _, l := range add {
			line += " --label " + l
		}
		for _, l := range remove {
			line += " --unlabel " + l
		}
		return c.dryRun("%s%s", line, c.rarg())
	}
	change := &object{}
	if len(add) > 0 {
		change.set("add_labels", strings.Join(add, ","))
	}
	if len(remove) > 0 {
		change.set("remove_labels", strings.Join(remove, ","))
	}
	if len(change.members) == 0 {
		return c.fail(1, "pipeline-vcs: %s: no label to add or remove; nothing changed", c.verb)
	}
	n := strings.TrimLeft(c.arg(0), "#!")
	if !isDigits(n) {
		found, _, err := c.findItem(kind, c.arg(0))
		if err != nil {
			return err
		}
		n = found
	}
	if err := c.landingLock(false); err != nil {
		return err
	}
	return c.update(kind, n, change)
}

// bodyFile reads the description file of create-issue and create-pr once, so
// what is checked is what is sent.
func (c *call) bodyFile(name string) (string, error) {
	data, err := os.ReadFile(c.path(name))
	if err != nil {
		return "", c.fail(1, "pipeline-vcs: %s: cannot read the body file '%s'; nothing created", c.verb, name)
	}
	return shellText(data), nil
}

func (c *call) createIssue() error {
	if len(c.args) < 2 {
		return c.fail(1, "pipeline-vcs: create-issue: Usage: create-issue <title> <body-file> [--label <label>]...")
	}
	var labels []string
	for i := 2; i < len(c.args); i++ {
		if c.args[i] != "--label" {
			continue
		}
		if i+1 >= len(c.args) {
			return c.fail(2, "pipeline-vcs: create-issue: --label needs a value; Usage: create-issue <title> <body-file> [--label <label>]...")
		}
		i++
		labels = append(labels, c.args[i])
	}
	body, err := c.bodyFile(c.args[1])
	if err != nil {
		return err
	}
	if err := c.designGuard(labels, body); err != nil {
		return err
	}
	if c.dry {
		flags := ""
		for _, l := range labels {
			flags += " --label " + l
		}
		return c.dryRun("glab issue create --title %s --description %s%s%s", c.args[0], body, flags, c.rarg())
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	issue := newObject("title", validText(c.args[0]), "description", validText(body))
	if len(labels) > 0 {
		issue.set("labels", strings.Join(labels, ","))
	}
	return c.create("issues", p, issue)
}

func (c *call) create(kind, project string, payload *object) error {
	rep, err := c.write(http.MethodPost, project+"/"+kind, payload)
	if err != nil {
		return err
	}
	made := rep.object()
	link := asText(made.get("web_url"))
	number, ok := intText(made.get("iid"))
	if !ok {
		return c.fail(1, "pipeline-vcs: %s: GitLab accepted the request but did not say what it made; look before trying again", c.verb)
	}
	if link == "" && c.where != nil {
		link = c.where.server.root + "/" + c.where.path + "/-/" + kind + "/" + number
	}
	c.println(link)
	c.assignNew(kind, number)
	return nil
}

func (c *call) createPR() error {
	args := c.args
	draft := false
	if len(args) > 3 {
		keep := append([]string(nil), args[:3]...)
		for _, a := range args[3:] {
			if a == "--draft" {
				draft = true
			} else {
				keep = append(keep, a)
			}
		}
		args = keep
	}
	// A draft is a gate's answer: every failure of one exits 2.
	failed := func(err error) error {
		var status *exitError
		if !errors.As(err, &status) {
			c.report(err)
		} else if !draft {
			return err
		}
		if draft {
			return exit(2)
		}
		return exit(1)
	}
	if len(args) < 3 {
		return failed(c.fail(1, "pipeline-vcs: create-pr: Usage: create-pr <branch> <title> <body-file> [--draft]"))
	}
	branch, title := args[0], args[1]
	if title == "-" {
		title = ""
		for _, line := range strings.Split(string(c.stdin), "\n") {
			if title = strip(line); title != "" {
				break
			}
		}
		if title == "" {
			return c.fail(1, "pipeline-vcs: create-pr: no title on stdin")
		}
	}
	body, err := c.bodyFile(args[2])
	if err != nil {
		return failed(err)
	}
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	base := c.a.base
	if base == "" {
		base = "main"
		if p, err := c.project(); err == nil && !c.dry {
			if project, err := c.getObject(p); err == nil {
				base = firstText(asText(project.get("default_branch")), base)
			}
		}
	}
	if c.dry {
		line := c.rarg()
		if draft {
			line += " --draft"
		}
		return c.dryRun("glab mr create --source-branch %s --target-branch %s --yes --title %s --description %s%s", branch, base, title, body, line)
	}
	p, err := c.project()
	if err != nil {
		return failed(err)
	}
	if draft && !draftPrefix.MatchString(title) {
		title = "Draft: " + title
	}
	err = c.create("merge_requests", p, newObject("source_branch", branch, "target_branch", base,
		"title", validText(title), "description", validText(body)))
	if err != nil {
		return failed(err)
	}
	return nil
}

// ── Merge request state ──────────────────────────────────────────────────────

var draftPrefix = regexp.MustCompile(`(?i)^\s*(?:\[draft\]|\(draft\)|draft:|\[wip\]|wip:)\s*`)

// setDraft is ready-pr and draft-pr. GitLab keeps the draft state in the title.
// Every failure exits 2.
func (c *call) setDraft() error {
	var args []string
	for i := 0; i < len(c.args); i++ {
		if c.args[i] == "--issue" && i+1 < len(c.args) {
			i++ // names an issue for the caller's event, nothing for GitLab
			continue
		}
		args = append(args, c.args[i])
	}
	c.args = args
	n, draft := c.arg(0), c.verb == "draft-pr"
	if !isDigits(n) {
		return c.fail(2, "pipeline-vcs: %s: PR id must be numeric (got '%s')", c.verb, n)
	}
	if c.dry {
		return c.dryRun("glab mr update %s --%s%s", n, strings.TrimSuffix(c.verb, "-pr"), c.rarg())
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
		return exit(2)
	}
	title := asText(mr.get("title"))
	if title == "" {
		return c.fail(2, "pipeline-vcs: %s: could not read the title of MR !%s; nothing changed", c.verb, n)
	}
	if now, ok := mr.get("draft").(bool); ok && now == draft {
		c.println(asText(mr.get("web_url")))
		return nil
	}
	for draftPrefix.MatchString(title) {
		title = title[len(draftPrefix.FindString(title)):]
	}
	if draft {
		title = "Draft: " + title
	}
	if title == "" {
		return c.fail(2, "pipeline-vcs: %s: MR !%s has no title but its draft mark; nothing changed", c.verb, n)
	}
	p, err := c.project()
	if err != nil {
		c.report(err)
		return exit(2)
	}
	rep, err := c.write(http.MethodPut, p+"/merge_requests/"+n, newObject("title", title))
	if err != nil {
		c.report(err)
		return exit(2)
	}
	after := rep.object()
	if now, ok := after.get("draft").(bool); !ok || now != draft {
		return c.fail(2, "pipeline-vcs: %s: GitLab does not confirm the draft state of MR !%s", c.verb, n)
	}
	c.println(asText(after.get("web_url")))
	return nil
}

func (c *call) isDraft() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(2, "pipeline-vcs: pr-is-draft: PR id must be numeric (got '%s') -- unverified", n)
	}
	if c.dry {
		return c.fail(2, "[dry-run] glab mr view %s --output json%s", n, c.rarg())
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: pr-is-draft: could not fetch PR #%s -- unverified", n)
	}
	draft, ok := mr.get("draft").(bool)
	if !ok {
		return c.fail(2, "pipeline-vcs: pr-is-draft: PR #%s response has no boolean 'draft' -- unverified", n)
	}
	if draft {
		c.println("draft")
		return nil
	}
	c.println("ready")
	return exit(1)
}

func (c *call) viewPR() error {
	if c.dry {
		return c.dryRun("glab mr view %s --output json%s", c.arg(0), c.rarg())
	}
	_, mr, err := c.findMR(c.arg(0))
	if err != nil {
		return err
	}
	c.println(dumps(normalise(mr, true)))
	return nil
}

func (c *call) prState() error {
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	if c.dry {
		return c.dryRun("glab mr view %s --output json%s  # .state, .labels", n, c.rarg())
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		return err
	}
	state := map[string]string{"opened": "open", "open": "open", "closed": "closed", "merged": "merged"}[asText(mr.get("state"))]
	if truthy(mr.get("merged_at")) {
		state = "merged"
	}
	labels, ok := mr.get("labels").([]any)
	if state == "" || (c.arg(1) == "--labels" && !ok) {
		return c.fail(1, "pipeline-vcs: pr-state: PR #%s has no readable state", n)
	}
	c.println(state)
	if c.arg(1) == "--labels" {
		for _, name := range labelNames(labels) {
			c.println(name)
		}
	}
	return nil
}

// prField is pr-head, pr-head-ref and pr-merge-commit: one value, or exit 1
// with nothing on stdout.
func (c *call) prField() error {
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	plan, what := ".sha (else .diff_refs.head_sha)", "head SHA for"
	switch c.verb {
	case "pr-head-ref":
		plan, what = ".source_branch", "the head branch of"
	case "pr-merge-commit":
		plan, what = ".merge_commit_sha, .squash_commit_sha, .sha", "the merge commit of"
	}
	if c.dry {
		return c.dryRun("glab mr view %s --output json%s  # %s", n, c.rarg(), plan)
	}
	mr, err := c.item("merge_requests", n)
	value := ""
	if err != nil {
		c.report(err)
	} else {
		switch c.verb {
		case "pr-head-ref":
			value = branchOf(mr)
		case "pr-head":
			value = headSHA(mr)
		default:
			value = mergeCommit(mr)
		}
	}
	if value == "" {
		return c.fail(1, "pipeline-vcs: %s: could not resolve %s MR !%s", c.verb, what, n)
	}
	c.println(value)
	return nil
}

// mergeCommit is what a merged request became on its target branch: a merge or
// squash commit, else its head after a fast-forward.
func mergeCommit(mr *object) string {
	if asText(mr.get("state")) != "merged" {
		return ""
	}
	return strings.ToLower(asText(firstTruthy(mr.get("merge_commit_sha"), mr.get("squash_commit_sha"), mr.get("sha"))))
}

func (c *call) prMergeable() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: pr-mergeable: PR id must be numeric (got '%s')", n)
	}
	if c.dry {
		return c.dryRun("glab api %s/merge_requests/%s  # .merge_status", c.planProject(), n)
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
	}
	status := asText(firstTruthy(mr.get("merge_status"), mr.get("detailed_merge_status")))
	if conflicts, _ := mr.get("has_conflicts").(bool); conflicts || asText(mr.get("detailed_merge_status")) == "conflict" {
		status = "conflict"
	}
	switch status {
	case "can_be_merged", "mergeable":
		c.println("MERGEABLE")
		return nil
	case "cannot_be_merged", "conflict":
		c.println("CONFLICTING")
		return exit(1)
	}
	c.println("UNKNOWN")
	return c.fail(2, "pipeline-vcs: pr-mergeable: gitlab merge_status '%s' not conclusive — reporting UNKNOWN", status)
}

// ── Comments and attempts ────────────────────────────────────────────────────

func (c *call) readComments() error {
	n, kind := c.arg(0), "merge_requests"
	if c.arg(1) == "--work-item" {
		kind = "issues"
	}
	if n == "" {
		return c.fail(1, "pipeline-vcs: read-comments: missing MR number")
	}
	if err := c.requireIID(n); err != nil {
		return err
	}
	if c.dry {
		return c.dryRun("glab api --paginate %s/%s/%s/notes?per_page=100&order_by=created_at&sort=asc", c.planProject(), kind, n)
	}
	comments, err := c.notes(kind, n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: read-comments: could not fetch the %s #%s notes", kind, n)
	}
	c.println(dumps(newObject("comments", toList(comments))))
	return nil
}

func (c *call) previousComment() error {
	n, digest := c.arg(0), c.arg(1)
	if !isPositive(n) || !isHex(digest, 64) {
		return c.fail(2, "pipeline-vcs: usage: previous-comment <pr> <sha256>")
	}
	if c.dry {
		return c.dryRun("glab api --paginate %s/merge_requests/%s/notes?per_page=100&order_by=created_at&sort=asc", c.planProject(), n)
	}
	comments, err := c.notes("merge_requests", n)
	if err != nil {
		return err
	}
	for _, comment := range comments {
		sum := sha256.Sum256([]byte(bodyOf(comment)))
		if hex.EncodeToString(sum[:]) == digest {
			c.out.WriteString(bodyOf(comment))
			return nil
		}
	}
	return c.fail(1, "pipeline-vcs: previous-comment: no comment of MR !%s has that digest", n)
}

func (c *call) attempts() error {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: %s: missing issue number", c.verb)
	}
	if err := c.requireIID(n); err != nil {
		return err
	}
	if c.verb == "read-attempt" {
		if c.dry {
			return c.dryRun("read-attempt %s: GET %s/issues/%s/notes (paginated) and extract the last talos:attempt marker", n, c.planProject(), n)
		}
		_, err := c.readAttempt(n)
		return err
	}
	if c.dry {
		return c.dryRun("check-attempt %s: compare current attempt state against configured ceilings", n)
	}
	stage, key := c.arg(1), ""
	if len(c.args) > 2 && (len(c.args) != 4 || c.args[2] != "--pr") {
		return c.fail(1, "pipeline-vcs: check-attempt: usage: check-attempt <issue-n> [<stage> [--pr <pr-n>]]")
	}
	if stage != "" && !stageShape.MatchString(stage) {
		return c.fail(1, "pipeline-vcs: check-attempt: stage may only use letters, digits, '.', '_' and '-', got '%s'", stage)
	}
	if mr := c.arg(3); mr != "" {
		sha, err := c.liveHead(mr)
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: check-attempt: could not resolve head SHA for PR #%s", mr)
		}
		key = stage + "-" + sha
	}
	state, err := c.readAttemptInside(n)
	if err != nil {
		return err
	}
	replay := false
	if stage != "" {
		if key != "" && state.stage == stage && attemptkey.Replay(state.key, key) {
			replay = true
		} else if state.stage != stage {
			state.count = 0
		}
		state.stage = stage
	}
	if c.attemptBlocked(state.count, state.total, state.stage, replay) {
		return exit(1)
	}
	c.println(fmt.Sprintf("pipeline-vcs: check-attempt: ok (stage=%s count=%d total=%d; max_stage=%d max_total=%d)",
		state.stage, state.count, state.total, c.cfgInt("limits.max_fix_attempts"), c.cfgInt("limits.max_total_dispatches")))
	return nil
}

var stageShape = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// liveHead reads the head commit of a merge request now.
func (c *call) liveHead(n string) (string, error) {
	if !isDigits(n) {
		return "", errors.New("expected a numeric MR iid, got '" + n + "'")
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		return "", err
	}
	sha := headSHA(mr)
	if !isHex(sha, 40) {
		return "", errors.New("GitLab gave no head commit for MR !" + n)
	}
	return sha, nil
}

func (c *call) recordAttempt() error {
	n, stage := c.arg(0), c.arg(1)
	if n == "" {
		return c.fail(1, "pipeline-vcs: record-attempt: missing issue number")
	}
	if stage == "" {
		return c.fail(1, "pipeline-vcs: record-attempt: missing stage argument")
	}
	if err := c.requireIID(n); err != nil {
		return err
	}
	if !stageShape.MatchString(stage) {
		return c.fail(1, "pipeline-vcs: record-attempt: stage may only use letters, digits, '.', '_' and '-', got '%s'", stage)
	}
	if !contains(knownRoles, stage) {
		return c.fail(2, "pipeline-vcs: record-attempt: unknown stage \"%s\" (known: %s)", stage, strings.Join(knownRoles, " "))
	}
	if c.dry {
		return c.dryRun("record-attempt %s %s: read prior state, post <!-- talos:attempt stage=%s ... --> marker", n, stage, stage)
	}
	key, mr, keyed, conflict, fresh := "", "", false, false, false
	for i := 2; i < len(c.args); i++ {
		switch c.args[i] {
		case "--idempotency-key":
			key, keyed = c.arg(i+1), true
			i++
		case "--pr":
			mr = c.arg(i + 1)
			i++
		case "--conflict":
			conflict = true
		case "--fresh":
			fresh = true
		}
	}
	if fresh && (mr == "" || conflict) {
		return c.fail(1, "pipeline-vcs: record-attempt: --fresh needs --pr and is not a conflict round")
	}
	if mr != "" && keyed {
		return c.fail(1, "pipeline-vcs: record-attempt: --pr and --idempotency-key are mutually exclusive")
	}
	if conflict && stage != "developer" {
		return c.fail(1, "pipeline-vcs: record-attempt: --conflict is a developer round, got '%s'", stage)
	}
	if mr != "" {
		sha, err := c.liveHead(mr)
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: record-attempt: could not resolve head SHA for PR #%s", mr)
		}
		key, keyed = stage+"-"+sha, true
		if conflict {
			key = "merge-conflict-" + sha
		}
	}
	if keyed && !stageShape.MatchString(key) {
		return c.fail(1, "pipeline-vcs: record-attempt: --idempotency-key must match [A-Za-z0-9._-]+, got '%s'", key)
	}
	was, err := c.readAttemptInside(n)
	if err != nil {
		return err
	}
	counts := func(count, conflicts, total int) {
		if conflict {
			c.println(fmt.Sprintf("stage=%s conflicts=%d total=%d", stage, conflicts, total))
		} else {
			c.println(fmt.Sprintf("stage=%s count=%d total=%d", stage, count, total))
		}
	}
	if fresh && was.stage == stage {
		key = attemptkey.Fresh(was.key, key)
	}
	if keyed && was.key != "" && (was.key == key || mr != "" && attemptkey.Replay(was.key, key)) && (conflict || was.stage == stage) {
		c.warn("pipeline-vcs: record-attempt: duplicate --idempotency-key '%s' for stage=%s; not posting again", key, stage)
		counts(was.count, was.conflicts, was.total)
		blocked := false
		if conflict {
			blocked = c.conflictBlocked(was.conflicts, true)
		} else {
			blocked = c.attemptBlocked(was.count, was.total, stage, true)
		}
		if blocked {
			return exit(1)
		}
		return nil
	}
	next, message := was, ""
	if conflict {
		if c.conflictBlocked(was.conflicts, false) {
			return exit(1)
		}
		next.conflicts++
		next.stage = firstText(was.stage, stage)
		message = c.attemptMessage("merge-conflict", next.conflicts, c.cfgInt("limits.max_conflict_rounds"), mr)
	} else {
		if was.stage != stage {
			next.count = 0
		}
		if c.attemptBlocked(next.count, was.total, stage, false) {
			return exit(1)
		}
		next.stage = stage
		next.count++
		next.total++
		message = c.attemptMessage(stage, next.count, c.cfgInt("limits.max_fix_attempts"), mr)
	}
	marker := "<!-- talos:attempt " + next.line()
	if next.conflicts > 0 {
		marker += " conflicts=" + strconv.Itoa(next.conflicts)
	}
	if keyed {
		marker += " key=" + key
	}
	link, err := c.postNote("issues", n, message+"\n"+marker+" -->")
	if err != nil {
		c.report(err)
		if isUnknown(err) {
			return c.fail(1, "pipeline-vcs: record-attempt: the attempt marker for issue #%s may or may not be posted", n)
		}
		return c.fail(1, "pipeline-vcs: record-attempt: failed to post attempt marker for issue #%s", n)
	}
	c.warn("pipeline-vcs: record-attempt: marker posted at %s", firstText(link, "<unknown>"))
	counts(next.count, next.conflicts, next.total)
	return nil
}

// ── Changes ──────────────────────────────────────────────────────────────────

// diffs reads every page of a merge request's files; each must have a new path.
func (c *call) diffs(n string) ([]*object, error) {
	p, err := c.project()
	if err != nil {
		return nil, err
	}
	list, err := c.getAll(p + "/merge_requests/" + n + "/diffs?per_page=100")
	if err != nil {
		return nil, err
	}
	out := make([]*object, 0, len(list))
	for _, v := range list {
		d := asObject(v)
		if asText(d.get("new_path")) == "" {
			return nil, errors.New("GitLab sent a changed file without a path")
		}
		out = append(out, d)
	}
	return out, nil
}

func (c *call) diffPR() error {
	n := c.arg(0)
	switch c.arg(1) {
	case "--stat":
		if err := c.requireIID(n); err != nil {
			return err
		}
		if c.dry {
			return c.dryRun("glab api --paginate %s/merge_requests/%s/diffs?per_page=100 | git-diff-stat-style summary", c.planProject(), n)
		}
		files, err := c.diffs(n)
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: diff-pr: could not fetch the diffs of MR !%s", n)
		}
		c.printStat(files)
		return nil
	case "--git":
		if err := c.requireIID(n); err != nil {
			return err
		}
		if c.dry {
			return c.dryRun("glab api --paginate %s/merge_requests/%s/diffs?per_page=100 | git unified diff", c.planProject(), n)
		}
		return c.printGitDiff(n)
	}
	if c.dry {
		return c.dryRun("glab mr diff %s%s", n, c.rarg())
	}
	if !isDigits(n) {
		found, _, err := c.findMR(n)
		if err != nil {
			return err
		}
		n = found
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	rep, err := c.request(http.MethodGet, p+"/merge_requests/"+n+"/raw_diffs", nil)
	if statusOf(err) == http.StatusNotFound {
		return c.printGitDiff(n) // an instance older than raw_diffs
	}
	if err != nil {
		return err
	}
	c.out.Write(rep.body)
	return nil
}

func (c *call) printStat(files []*object) {
	adds, dels := 0, 0
	for _, f := range files {
		add, del, inside := 0, 0, false
		for _, line := range strings.Split(asText(f.get("diff")), "\n") {
			switch {
			case strings.HasPrefix(line, "@@"):
				inside = true
			case inside && strings.HasPrefix(line, "+"):
				add++
			case inside && strings.HasPrefix(line, "-"):
				del++
			}
		}
		adds += add
		dels += del
		c.println(fmt.Sprintf(" %s | +%d -%d", asText(f.get("new_path")), add, del))
	}
	noun := "files"
	if len(files) == 1 {
		noun = "file"
	}
	c.println(fmt.Sprintf(" %d %s changed, %d insertions(+), %d deletions(-)", len(files), noun, adds, dels))
}

// printGitDiff writes a unified diff with git headers. A file whose content
// GitLab withholds fails the whole read.
func (c *call) printGitDiff(n string) error {
	files, err := c.diffs(n)
	var b strings.Builder
	for _, f := range files {
		before, after, body := asText(f.get("old_path")), asText(f.get("new_path")), asText(f.get("diff"))
		if strings.Contains(before+after, "\n") || before == "" {
			err = errors.New("a changed file has an unusable path")
			break
		}
		if body == "" && (truthy(f.get("too_large")) || truthy(f.get("collapsed"))) {
			err = errors.New("GitLab withholds the diff of " + after)
			break
		}
		added, deleted := truthy(f.get("new_file")), truthy(f.get("deleted_file"))
		b.WriteString("diff --git a/" + before + " b/" + after + "\n")
		if added {
			b.WriteString("new file mode 100644\n")
		} else if deleted {
			b.WriteString("deleted file mode 100644\n")
		}
		if body == "" {
			continue
		}
		from, to := "a/"+before, "b/"+after
		if added {
			from = "/dev/null"
		}
		if deleted {
			to = "/dev/null"
		}
		b.WriteString("--- " + from + "\n+++ " + to + "\n" + body)
		if !strings.HasSuffix(body, "\n") {
			b.WriteString("\n")
		}
	}
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: diff-pr: could not build the diff of MR !%s", n)
	}
	c.out.WriteString(b.String())
	return nil
}

func (c *call) prFiles() error {
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	if c.dry {
		if c.verb == "check-pr-files" {
			return c.dryRun("pr-files %s | match against forbidden patterns", n)
		}
		return c.dryRun("glab api --paginate %s/merge_requests/%s/diffs?per_page=100", c.planProject(), n)
	}
	files, err := c.diffs(n)
	if err != nil {
		c.report(err)
		if c.verb == "check-pr-files" {
			return c.fail(1, "pipeline-vcs: check-pr-files: could not fetch the changed files of MR !%s -- failing closed, do not merge", n)
		}
		return c.fail(1, "pipeline-vcs: pr-files: could not fetch the changed files of MR !%s", n)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, asText(f.get("new_path")))
	}
	if c.verb == "check-pr-files" {
		return c.judgeFiles(paths)
	}
	for _, p := range paths {
		c.println(p)
	}
	return nil
}

func (c *call) checkPRBody() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(2, "pipeline-vcs: check-pr-body: <pr> must be a number (got '%s')", n)
	}
	if c.dry {
		return c.dryRun("glab mr view %s --output json%s | .description | check for the positive-control list and the AC to test map", n, c.rarg())
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: check-pr-body: could not fetch the description of MR !%s -- failing closed", n)
	}
	missing := missingSections(asText(mr.get("description")))
	for _, name := range missing {
		c.warn("check-pr-body: missing %s", name)
	}
	if len(missing) > 0 {
		return exit(1)
	}
	return nil
}

func (c *call) checkClosingKeyword() error {
	ref, n := c.arg(0), c.arg(1)
	if ref == "" {
		return c.fail(1, "pipeline-vcs: check-closing-keyword: missing MR ref")
	}
	if n == "" {
		return c.fail(1, "pipeline-vcs: check-closing-keyword: missing issue number")
	}
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: check-closing-keyword: issue number must be an integer, got '%s'", n)
	}
	list := c.planProject() + "/merge_requests?state=opened&per_page=100"
	if c.dry {
		return c.dryRun("check-closing-keyword %s %s: glab mr view (description), then glab api --paginate %s", ref, n, list)
	}
	unverified := func(pr, reason string) {
		c.println("talos:closing-keyword-unverified pr=" + pr + " issue=" + n + " reason=" + reason)
	}
	repo := c.repoPath()
	if repo == "" {
		unverified(ref, "repo-unresolved")
		return nil
	}
	number, mr, err := c.findMR(ref)
	if err != nil {
		c.report(err)
		c.warn("pipeline-vcs: check-closing-keyword: could not fetch MR '%s' — skipping check", ref)
		unverified(ref, "pr-fetch-failed")
		return nil
	}
	closing := issueRef{number: n, repo: repo, host: c.repoHost(), loose: true}
	if !closing.closes(asText(mr.get("description")), false) {
		return nil
	}
	open, err := c.records(list)
	if err != nil {
		c.report(err)
		c.warn("pipeline-vcs: check-closing-keyword: could not fetch open PR list — skipping sibling check")
		unverified(number, "sibling-fetch-failed")
		return nil
	}
	sibling := issueRef{number: n, repo: repo, host: c.repoHost()}
	var found []string
	for _, other := range open {
		iid, _ := intText(other.get("iid"))
		text := asText(other.get("title")) + " " + asText(other.get("description"))
		if iid != number && (branchNames(branchOf(other), n) || sibling.closes(text, false) || sibling.isPart(text)) {
			found = append(found, iid)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return c.fail(1, "pipeline-vcs: check-closing-keyword: PR #%s carries 'Closes #%s' but open sibling PR(s) still reference the same issue: #%s — merge the siblings first, or change this PR body to 'Part of #%s'",
		number, n, strings.Join(found, " #"), n)
}

func (c *call) prClosesIssue() error {
	n, issue := c.arg(0), c.arg(1)
	if !isDigits(n) || !isDigits(issue) {
		return c.fail(2, "pipeline-vcs: pr-closes-issue: MR and issue ids must be numeric (got '%s' '%s') -- unverified", n, issue)
	}
	if c.dry {
		return c.fail(2, "[dry-run] pr-closes-issue %s %s: glab mr view %s --output json (description, closing keyword)", n, issue, n)
	}
	repo := c.repoPath()
	if repo == "" {
		return c.fail(2, "pipeline-vcs: pr-closes-issue: project path unresolved -- unverified")
	}
	mr, err := c.item("merge_requests", n)
	if err == nil {
		if v := mr.get("description"); v != nil {
			if _, ok := v.(string); !ok {
				err = errors.New("the description is not text")
			}
		}
	}
	if err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: pr-closes-issue: could not read PR #%s -- unverified", n)
	}
	ref := issueRef{number: issue, repo: repo, host: c.repoHost(), loose: true}
	if ref.closes(asText(mr.get("description")), false) {
		c.println("closes")
	} else {
		c.println("part-of")
	}
	return nil
}

// ── The checkout ─────────────────────────────────────────────────────────────

// fetchCommit makes sha available locally, through ref or by itself. What ref
// points at is never the answer: it can lag behind the head.
func (c *call) fetchCommit(sha, ref string) bool {
	have := func() bool {
		_, err := c.git("", "cat-file", "-e", sha+"^{commit}")
		return err == nil
	}
	if have() {
		return true
	}
	for _, from := range []string{ref, sha} {
		if _, err := c.git("", "fetch", "-q", "origin", from); err == nil && have() {
			return true
		}
	}
	return false
}

func (c *call) checkoutPR() error {
	if c.dry {
		return c.dryRun("glab mr checkout %s%s", c.arg(0), c.rarg())
	}
	n, mr, err := c.findMR(c.arg(0))
	if err != nil {
		return err
	}
	branch, sha := branchOf(mr), headSHA(mr)
	if _, err := c.git("", "check-ref-format", "refs/heads/"+branch); err != nil || branch == "" || strings.HasPrefix(branch, "-") || !isHex(sha, 40, 64) {
		return c.fail(1, "pipeline-vcs: checkout-pr: MR !%s has no usable source branch or head", n)
	}
	mrRef := "refs/merge-requests/" + n + "/head"
	if !c.fetchCommit(sha, mrRef) {
		return c.fail(1, "pipeline-vcs: checkout-pr: the head %s of MR !%s cannot be fetched from origin", sha, n)
	}
	if _, err := c.git("", "rev-parse", "-q", "--verify", "refs/heads/"+branch); err == nil {
		// Never drop local work: the branch only moves forward.
		if _, err := c.git("", "checkout", "-q", branch, "--"); err != nil {
			return err
		}
		if _, err := c.git("", "merge", "-q", "--ff-only", sha); err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: checkout-pr: local branch '%s' has diverged from MR !%s; it was not changed", branch, n)
		}
	} else if _, err := c.git("", "checkout", "-q", "--no-track", "-b", branch, sha); err != nil {
		return err
	} else {
		upstream := mrRef
		if from := mr.get("source_project_id"); from != nil && sameValue(from, mr.get("target_project_id")) {
			upstream = "refs/heads/" + branch
		}
		for _, kv := range [][2]string{{"remote", "origin"}, {"merge", upstream}} {
			if _, err := c.git("", "config", "branch."+branch+"."+kv[0], kv[1]); err != nil {
				return err
			}
		}
	}
	c.println("checked out " + branch + " at " + sha)
	return nil
}

func (c *call) conflictFiles() error {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: conflict-files: missing PR number")
	}
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: conflict-files: PR number must be an integer, got '%s'", n)
	}
	base, ref := c.baseBranch(), "refs/merge-requests/"+n+"/head"
	if c.dry {
		return c.dryRun("conflict-files: git fetch origin %s %s; attempt a throwaway merge in a detached temp worktree; print conflicting paths", ref, base)
	}
	if _, err := c.git("", "fetch", "-q", "origin", "refs/heads/"+base); err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: conflict-files: git fetch origin %s failed", base)
	}
	if _, err := c.git("", "rev-parse", "-q", "--verify", "origin/"+base); err != nil {
		return c.fail(2, "pipeline-vcs: conflict-files: origin/%s does not resolve after fetch", base)
	}
	head, err := c.liveHead(n)
	if err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: conflict-files: could not resolve PR #%s head", n)
	}
	if !c.fetchCommit(head, ref) {
		return c.fail(2, "pipeline-vcs: conflict-files: could not determine: PR #%s head %s cannot be fetched from origin", n, head)
	}
	tmp, err := os.MkdirTemp(c.env("TMPDIR"), "talos-conflict-files.")
	if err != nil {
		return c.fail(2, "pipeline-vcs: conflict-files: mktemp failed")
	}
	// Worktree changes share one git directory with every other stage. As in
	// the reference, a lock that stays taken is waited for and then passed by.
	locked := func(args ...string) error {
		free := func() {}
		if dir := c.commonDir(); dir != "" {
			if unlock, ok := c.lock(filepath.Join(dir, "talos-worktree"), 10); ok {
				free = unlock
			}
		}
		defer free()
		_, err := c.git("", args...)
		return err
	}
	defer func() {
		// The caller may have given up; the worktree still has to go.
		ctx := c.ctx
		c.ctx = context.WithoutCancel(ctx)
		_ = locked("worktree", "remove", "--force", tmp)
		c.ctx = ctx
		_ = os.RemoveAll(tmp)
	}()
	if err := locked("worktree", "add", "-q", "--detach", tmp, head); err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: conflict-files: could not create temp worktree for PR #%s head", n)
	}
	_, err = c.git(tmp, "-c", "user.email=talos@local", "-c", "user.name=talos-conflict-files",
		"merge", "--no-commit", "--no-ff", "origin/"+base)
	if err == nil {
		return nil
	}
	if gitStatus(err) != 1 {
		return c.fail(2, "pipeline-vcs: conflict-files: merge attempt exited %d", gitStatus(err))
	}
	paths, err := c.git(tmp, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		c.report(err)
		return c.fail(2, "pipeline-vcs: conflict-files: the conflicting paths could not be read")
	}
	c.out.WriteString(paths)
	return nil
}

// ── Writes on a merge request ────────────────────────────────────────────────

func (c *call) approvePR() error {
	body, err := c.freeText()
	if err != nil {
		return err
	}
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	if c.dry {
		return c.dryRun("glab mr approve %s%s  # note: body not posted separately on approve", c.arg(0), c.rarg())
	}
	n, mr, err := c.findMR(c.arg(0))
	if err != nil {
		return err
	}
	sha := asText(mr.get("sha"))
	if sha == "" {
		return c.fail(1, "pipeline-vcs: approve-pr: MR !%s has no head commit; nothing approved", n)
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	// The head read above is the one approved: GitLab refuses a later push.
	if _, err := c.write(http.MethodPost, p+"/merge_requests/"+n+"/approve", newObject("sha", sha)); err != nil {
		return err
	}
	if strip(body) == "" {
		c.println(asText(mr.get("web_url")))
		return nil
	}
	rep, err := c.write(http.MethodPost, p+"/merge_requests/"+n+"/notes", newObject("body", validText(body)))
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: approve-pr: MR !%s is approved, but its comment was not confirmed", n)
	}
	c.println(c.noteURL("merge_requests", n, mr, rep))
	return nil
}

func (c *call) editPRBody() error {
	const usage = "Usage: edit-pr-body <pr> --body-file <path|->"
	n := c.arg(0)
	switch {
	case !isDigits(n):
		return c.fail(2, "pipeline-vcs: edit-pr-body: <pr> must be a number (got '%s'); %s", n, usage)
	case len(c.args) == 2 && c.args[1] == "--body-file":
		return c.fail(2, "pipeline-vcs: edit-pr-body: --body-file needs a value; %s", usage)
	case len(c.args) != 3 || c.args[1] != "--body-file":
		return c.fail(2, "pipeline-vcs: edit-pr-body: the body comes only from --body-file <path|->; %s", usage)
	}
	body, err := c.commentBody()
	if err != nil {
		return err
	}
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	if c.dry {
		return c.dryRun("glab api --method PUT %s/merge_requests/%s --input <file with {\"description\": <body>}>", c.planProject(), n)
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	if _, err := c.write(http.MethodPut, p+"/merge_requests/"+n, newObject("description", validText(body))); err != nil {
		c.report(err)
		if isUnknown(err) {
			return c.fail(1, "pipeline-vcs: edit-pr-body: the description of MR !%s may or may not be changed", n)
		}
		return c.fail(1, "pipeline-vcs: edit-pr-body: the PUT failed for MR !%s; nothing changed", n)
	}
	c.println("edited pr=" + n + " body")
	return nil
}

func (c *call) updateBranch() error {
	if c.dry {
		return c.dryRun("glab mr rebase %s%s", c.arg(0), c.rarg())
	}
	n := strings.TrimPrefix(c.arg(0), "!")
	if !isDigits(n) {
		found, _, err := c.findMR(n)
		if err != nil {
			return err
		}
		n = found
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	if _, err := c.write(http.MethodPut, p+"/merge_requests/"+n+"/rebase", nil); err != nil {
		return err
	}
	// The rebase runs in the background: it counts only once GitLab says so.
	for poll := 0; poll < 150; poll++ {
		mr, err := c.getObject(p + "/merge_requests/" + n + "?include_rebase_in_progress=true")
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: update-branch: the rebase of MR !%s was started, but its result could not be read; do not repeat it before reading the MR", n)
		}
		running, ok := mr.get("rebase_in_progress").(bool)
		if ok && !running {
			if why := asText(mr.get("merge_error")); why != "" {
				return c.fail(1, "pipeline-vcs: update-branch: the rebase of MR !%s failed: %s", n, oneLine(why, 300))
			}
			c.println("✓ Rebase successful!")
			return nil
		}
		if err := c.pause(2); err != nil {
			break
		}
	}
	return c.fail(1, "pipeline-vcs: update-branch: the rebase of MR !%s is not finished; do not repeat it before reading the MR", n)
}

// ── Merging ──────────────────────────────────────────────────────────────────

// takeSHA pulls --sha <commit> out of the arguments.
func (c *call) takeSHA(done string) (string, error) {
	sha, args := "", []string{}
	for i := 0; i < len(c.args); i++ {
		if c.args[i] != "--sha" {
			args = append(args, c.args[i])
			continue
		}
		i++
		sha = c.arg(i)
		if !isHex(sha, 40) {
			return "", c.fail(1, "pipeline-vcs: %s: --sha needs a 40-character lowercase hex commit sha (got '%s'); nothing %s", c.verb, sha, done)
		}
	}
	c.args = args
	return sha, nil
}

// refusedMerge tells whether a status proves that a merge was not done. 408,
// 409, 423 and 5xx do not: the merge may have landed or still be running.
func refusedMerge(status int) bool {
	switch status {
	case 400, 401, 403, 404, 405, 406, 413, 415, 422, 429:
		return true
	}
	return false
}

func (c *call) mergePR() error {
	sha, err := c.takeSHA("merged")
	if err != nil {
		return err
	}
	n := strings.TrimPrefix(c.arg(0), "!")
	base, tree := c.env("TALOS_MERGE_BASE_SHA"), c.env("TALOS_MERGE_TREE")
	prSet, issueSet := c.envSet("TALOS_MERGE_PR_LABELS"), c.envSet("TALOS_MERGE_ISSUE_LABELS")
	guarded := prSet || issueSet || c.envSet("TALOS_MERGE_ISSUE") || c.envSet("TALOS_MERGE_BASE_SHA") || c.envSet("TALOS_MERGE_TREE")
	if guarded && (sha == "" || !isPositive(c.arg(0)) || !isPositive(c.env("TALOS_MERGE_ISSUE")) || !prSet || !issueSet ||
		(base+tree != "" && (!isHex(base, 40) || !isHex(tree, 40)))) {
		return c.fail(5, "pipeline-vcs: merge-pr: invalid landing snapshot; nothing merged")
	}
	if c.dry {
		flags := ""
		if sha != "" {
			flags += " --sha " + sha
		}
		if guarded {
			flags += " --auto-merge=false"
		}
		return c.dryRun("glab mr merge %s%s%s", c.arg(0), flags, c.rarg())
	}
	// A guarded merge that never reached GitLab exits 5, any other failure 1.
	refused := 1
	if guarded {
		refused = 5
	}
	p, err := c.project()
	if err != nil || c.a.token == "" {
		return c.fail(refused, "pipeline-vcs: merge-pr: no GitLab project or token; nothing merged")
	}
	if err := c.landingLock(guarded); err != nil {
		return err
	}
	later := false
	if guarded {
		if err := c.landingGuard(p, n, sha); err != nil {
			return err
		}
	} else {
		found, mr, err := c.findMR(c.arg(0))
		if err != nil {
			return err
		}
		n = found
		if sha == "" {
			// Never merge a commit nobody has looked at: pin the head read here.
			if sha = headSHA(mr); !isHex(sha, 40, 64) {
				return c.fail(1, "pipeline-vcs: merge-pr: MR !%s has no head commit; nothing merged", n)
			}
		}
		switch asText(asObject(mr.get("head_pipeline")).get("status")) {
		case "created", "waiting_for_resource", "preparing", "pending", "running", "scheduled":
			later = true // glab's default: merge when the pipeline succeeds
		}
	}
	request := newObject("sha", sha, "auto_merge", later)
	if later {
		request.set("merge_when_pipeline_succeeds", true) // before GitLab 17.11
	}
	// One request, never repeated, not even after a rate limit: a later one
	// would act on a snapshot that is no longer checked.
	rep, err := c.send(http.MethodPut, p+"/merge_requests/"+n+"/merge", []byte(dumps(request)))
	if err != nil {
		status := statusOf(err)
		c.report(err)
		if refusedMerge(status) {
			return c.fail(refused, "pipeline-vcs: merge-pr: no merge confirmed for MR !%s (HTTP %d)", n, status)
		}
		shown := "none"
		if status != 0 {
			shown = strconv.Itoa(status)
		}
		return c.fail(1, "pipeline-vcs: merge-pr: no merge confirmed for MR !%s (HTTP %s)", n, shown)
	}
	answer := rep.object()
	iid, _ := intText(answer.get("iid"))
	switch {
	case iid == trimZeros(n) && asText(answer.get("state")) == "merged":
		c.println("Merged PR #" + n)
	case later && iid == trimZeros(n) && asText(answer.get("state")) == "opened" && truthy(answer.get("merge_when_pipeline_succeeds")):
		c.println("PR #" + n + " will be merged when its pipeline succeeds")
	default:
		c.journal()
		return c.fail(6, "pipeline-vcs: merge-pr: MR !%s merge unverified; do not repeat the merge", n)
	}
	if guarded && tree != "" {
		if err := c.verifyLanding(n, tree); err != nil {
			c.journal()
			c.report(err)
			return c.fail(6, "pipeline-landing: merged tree or target could not be verified; do not repeat the merge")
		}
	}
	return nil
}

// landingGuard reads the merge request, its issue and the target branch again,
// right before the merge, and compares them with the caller's snapshot.
func (c *call) landingGuard(p, n, sha string) error {
	stale := func(err error) error {
		if err != nil {
			c.report(err)
		}
		return c.fail(5, "pipeline-vcs: merge-pr: stale or unreadable landing snapshot; nothing merged")
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		return stale(err)
	}
	number, base := c.env("TALOS_MERGE_ISSUE"), c.baseBranch()
	issue, err := c.item("issues", number)
	if err != nil {
		return stale(err)
	}
	mrIID, _ := intText(mr.get("iid"))
	issueIID, _ := intText(issue.get("iid"))
	head := asText(firstTruthy(mr.get("sha"), asObject(mr.get("diff_refs")).get("head_sha")))
	target := asText(firstTruthy(mr.get("target_branch"), mr.get("targetBranch")))
	if mrIID != n || issueIID != number || asText(mr.get("state")) != "opened" || asText(issue.get("state")) != "opened" ||
		truthy(mr.get("draft")) || head != sha || target != base || truthy(mr.get("merge_when_pipeline_succeeds")) {
		return stale(nil)
	}
	if want := c.env("TALOS_MERGE_BASE_SHA"); want != "" {
		tip, err := c.getObject(p + "/repository/branches/" + quote(base, ""))
		if err != nil {
			return stale(err)
		}
		if asText(tip.get("name")) != base || asText(asObject(tip.get("commit")).get("id")) != want {
			return stale(nil)
		}
	}
	if !sameLabels(mr, c.env("TALOS_MERGE_PR_LABELS")) || !sameLabels(issue, c.env("TALOS_MERGE_ISSUE_LABELS")) {
		return stale(nil)
	}
	return nil
}

// sameLabels compares an item's labels with a saved set, one name a line. A
// missing field, an odd name or a label that stops the pipeline is a no.
func sameLabels(item *object, saved string) bool {
	list, ok := item.get("labels").([]any)
	if !ok {
		return false
	}
	names := labelNames(list)
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, "\x00\r\n") || name == "pipeline:blocked" || name == needsOwnerLabel {
			return false
		}
	}
	var want []string
	if saved != "" {
		want = strings.Split(saved, "\n")
	}
	sort.Strings(names)
	sort.Strings(want)
	return strings.Join(names, "\n") == strings.Join(want, "\n") && len(names) == len(want)
}

// verifyLanding proves that the merge is on the target branch with exactly the
// tree the caller tested.
func (c *call) verifyLanding(n, tree string) error {
	mr, err := c.item("merge_requests", n)
	if err != nil {
		return err
	}
	sha, base := mergeCommit(mr), c.baseBranch()
	if !isHex(sha, 40) {
		return errors.New("the merge commit of MR !" + n + " is not known")
	}
	tip := "refs/remotes/origin/" + base
	if _, err := c.git("", "check-ref-format", "refs/heads/"+base); err != nil {
		return err
	}
	if _, err := c.git("", "fetch", "-q", "--no-tags", "origin", "+refs/heads/"+base+":"+tip); err != nil {
		return err
	}
	if _, err := c.git("", "--no-replace-objects", "merge-base", "--is-ancestor", sha, tip); err != nil {
		return errors.New("the merge commit is not on the target branch")
	}
	actual, err := c.git("", "--no-replace-objects", "rev-parse", "--verify", sha+"^{tree}")
	if err != nil {
		return err
	}
	if strip(actual) != tree {
		return errors.New("the merged tree is not the tested one")
	}
	return nil
}

var (
	pushNote    = regexp.MustCompile(`^added [0-9]+ commits?\b`)
	unprintable = regexp.MustCompile(`[^ -~]`)
)

func (c *call) enqueuePR() error {
	pinned, err := c.takeSHA("queued")
	if err != nil {
		return err
	}
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	p := c.planProject()
	if c.dry {
		return c.dryRun("glab api %s (merge_trains_enabled); glab api %s/merge_requests/%s (state, sha, target branch); glab api --paginate %s/merge_trains?scope=active and .../merge_requests/%s/notes; glab api --method POST %s/merge_trains/merge_requests/%s -f sha=%s unless merged, queued or dropped",
			p, p, n, p, n, p, n, firstText(pinned, "<head>"))
	}
	project, err := c.getObject(p)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: enqueue-pr: could not read the project's merge train setting for MR !%s", n)
	}
	if on, _ := project.get("merge_trains_enabled").(bool); !on {
		return c.fail(3, "pipeline-vcs: enqueue-pr: the project has no merge trains")
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
	}
	state, head, base := asText(mr.get("state")), asText(mr.get("sha")), asText(mr.get("target_branch"))
	if state == "" || base == "" || !isHex(head, 40) {
		return c.fail(1, "pipeline-vcs: enqueue-pr: could not read MR !%s (state, head sha, target branch)", n)
	}
	switch {
	case state == "merged":
		c.println("PR #" + n + " merged by the merge train")
		return nil
	case state != "opened":
		return c.fail(1, "pipeline-vcs: enqueue-pr: MR !%s is %s", n, state)
	case pinned != "" && head != pinned:
		return c.fail(1, "pipeline-vcs: enqueue-pr: MR !%s head moved from %s to %s; nothing queued", n, pinned, head)
	}
	cars, err := c.getAll(p + "/merge_trains?scope=active&per_page=100")
	queued := false
	for _, v := range cars {
		car := asObject(v)
		if _, ok := car.lookup("merge_request"); !ok {
			err = errors.New("GitLab sent an unreadable merge train")
			break
		}
		iid, _ := intText(asObject(car.get("merge_request")).get("iid"))
		queued = queued || (iid == trimZeros(n) && asText(car.get("target_branch")) == base)
	}
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: enqueue-pr: could not read the merge train of '%s' for MR !%s", base, n)
	}
	if queued {
		c.println("PR #" + n + " already queued")
		return nil
	}
	// The newest train or push note tells whether the train dropped this head.
	notes, err := c.getAll(p + "/merge_requests/" + n + "/notes?per_page=100&order_by=created_at&sort=asc")
	last := ""
	for _, v := range notes {
		note := asObject(v)
		if _, ok := note.lookup("id"); !ok {
			err = errors.New("GitLab sent a note without an id")
			break
		}
		body := asText(note.get("body"))
		if truthy(note.get("system")) && (pushNote.MatchString(body) || strings.Contains(body, "merge train")) {
			last = body
		}
	}
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: enqueue-pr: could not read the notes of MR !%s", n)
	}
	if lines := splitLines(last); len(lines) > 0 && strings.HasPrefix(lines[0], "removed this merge request from the merge train") {
		return c.fail(4, "pipeline-vcs: enqueue-pr: MR !%s was dropped from the merge train at its head: %s", n, capRunes(unprintable.ReplaceAllString(lines[0], "?"), 200))
	}
	// Sent once: the caller reads the train again before a second try.
	if _, err := c.send(http.MethodPost, p+"/merge_trains/merge_requests/"+n, []byte(dumps(newObject("sha", head)))); err != nil {
		c.report(err)
		if isUnknown(err) {
			return c.fail(1, "pipeline-vcs: enqueue-pr: MR !%s may or may not be on the merge train", n)
		}
		return c.fail(1, "pipeline-vcs: enqueue-pr: GitLab refused to add MR !%s to the merge train", n)
	}
	c.println("Queued PR #" + n)
	return nil
}

// ── CI ───────────────────────────────────────────────────────────────────────

func (c *call) rerunCI() error {
	if _, err := c.takeSHA("re-run"); err != nil {
		return err
	}
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	p := c.planProject()
	if c.dry {
		return c.dryRun("glab api --method POST %s/pipelines/<head pipeline of MR !%s>/retry", p, n)
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
	}
	pipeline, ok := intText(asObject(firstTruthy(mr.get("head_pipeline"), mr.get("pipeline"))).get("id"))
	if !ok || !isDigits(pipeline) {
		return c.fail(1, "pipeline-vcs: rerun-ci: could not resolve a head pipeline for MR !%s", n)
	}
	if _, err := c.write(http.MethodPost, p+"/pipelines/"+pipeline+"/retry", nil); err != nil {
		c.report(err)
		if isUnknown(err) {
			return c.fail(1, "pipeline-vcs: rerun-ci: the retry of pipeline %s may or may not have started", pipeline)
		}
		return c.fail(1, "pipeline-vcs: rerun-ci: retry of pipeline %s failed", pipeline)
	}
	c.println("rerun-ci: retried pipeline " + pipeline + " for MR !" + n)
	return nil
}

// checkState maps a GitLab status to pass, fail or pending. Skipped and manual
// are never a pass, and a status nobody knows is a failure.
func checkState(v any) string {
	switch asText(v) {
	case "success":
		return "pass"
	case "created", "waiting_for_resource", "preparing", "pending", "running", "scheduled", "manual", "skipped":
		return "pending"
	}
	return "fail"
}

// headPipeline is the pipeline that speaks for a merge request.
type headPipeline struct {
	id     string // "" when there is none
	state  string // pass, fail, pending, or stale for another commit's pipeline
	absent string // the head commit, when a job that is not there can no longer come
}

func readPipeline(mr *object) (headPipeline, error) {
	var hp headPipeline
	head := asText(mr.get("sha"))
	pipe := asObject(mr.get("head_pipeline"))
	if pipe == nil {
		if v, ok := mr.lookup("head_pipeline"); ok && v == nil {
			hp.absent = head
		}
		return hp, nil
	}
	id, ok := intText(pipe.get("id"))
	if !ok || !isDigits(id) {
		return hp, errors.New("GitLab sent a pipeline without an id")
	}
	hp.id = id
	sha := pipe.get("sha")
	if sha != nil && mr.get("sha") != nil && asText(sha) != head {
		hp.state = "stale"
		return hp, nil
	}
	hp.state = checkState(pipe.get("status"))
	switch asText(pipe.get("status")) {
	case "success", "failed", "canceled":
		if sha != nil && asText(sha) == head {
			hp.absent = head
		}
	}
	return hp, nil
}

type job struct {
	id    int64
	name  string
	state string
	row   string // name, state, elapsed and URL, tab-separated
}

// jobs reads every page of a pipeline's jobs, the newest run of each name, in
// the order of the names' first runs.
func (c *call) jobs(p, pipeline string) ([]job, error) {
	list, err := c.getAll(p + "/pipelines/" + pipeline + "/jobs?per_page=100")
	if err != nil {
		return nil, err
	}
	var out []job
	at := map[string]int{}
	for _, v := range list {
		o := asObject(v)
		if o == nil {
			return nil, errors.New("GitLab sent an unreadable job")
		}
		name := asText(o.get("name"))
		if name == "" {
			continue
		}
		id := int64(-1)
		if text, ok := intText(o.get("id")); ok {
			if n, err := strconv.ParseInt(text, 10, 64); err == nil {
				id = n
			}
		}
		seconds := 0.0
		if n, ok := o.get("duration").(json.Number); ok {
			seconds, _ = n.Float64()
		}
		state := checkState(o.get("status"))
		link := strings.Join(strings.Fields(asText(o.get("web_url"))), " ")
		next := job{id: id, name: name, state: state, row: name + "\t" + state + "\t" + elapsed(seconds) + "\t" + link}
		if i, ok := at[name]; !ok {
			at[name] = len(out)
			out = append(out, next)
		} else if id > out[i].id {
			out[i] = next
		}
	}
	return out, nil
}

func elapsed(seconds float64) string {
	if seconds < 1 || seconds > 1e9 {
		return "0"
	}
	s := int(seconds)
	text := ""
	if s >= 3600 {
		text = strconv.Itoa(s/3600) + "h"
	}
	if s >= 60 {
		text += strconv.Itoa(s%3600/60) + "m"
	}
	return text + strconv.Itoa(s%60) + "s"
}

// evaluate judges the required names: 0 all passed, 1 one failed, 2 one is
// pending or missing.
func (c *call) evaluate(required []string, states map[string]string) int {
	var passed, failed, pending []string
	for _, name := range required {
		switch states[name] {
		case "pass":
			passed = append(passed, name)
		case "fail":
			failed = append(failed, name)
		default:
			pending = append(pending, name)
		}
	}
	switch {
	case len(failed) > 0:
		c.warn("pr-checks-required: failed: %s", strings.Join(failed, ", "))
		return 1
	case len(pending) > 0:
		c.warn("pr-checks-required: pending or missing: %s", strings.Join(pending, ", "))
		return 2
	}
	c.warn("pr-checks-required: all required checks passed: %s", strings.Join(passed, ", "))
	return 0
}

// sayMissing tells missing from pending, only where that is proven.
func (c *call) sayMissing(sha string, required []string, states map[string]string) {
	var absent []string
	for _, name := range required {
		if _, ok := states[name]; !ok {
			absent = append(absent, name)
		}
	}
	if isHex(sha, 40, 64) && len(absent) > 0 {
		c.warn("pr-checks-required: missing: head=%s %s", sha, strings.Join(absent, ", "))
	}
}

func (c *call) prChecks() error {
	if c.dry {
		return c.dryRun("glab mr ci status %s%s", c.arg(0), c.rarg())
	}
	n, mr, err := c.findMR(c.arg(0))
	if err != nil {
		return err
	}
	hp, err := readPipeline(mr)
	if err != nil {
		return err
	}
	if hp.id == "" {
		return c.fail(8, "pipeline-vcs: pr-checks: missing: no head pipeline on MR !%s", n)
	}
	if hp.state == "stale" {
		return c.fail(8, "pipeline-vcs: pr-checks: pending: head pipeline %s is not for the head commit of MR !%s", hp.id, n)
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	jobs, err := c.jobs(p, hp.id)
	if err != nil {
		return err
	}
	failed, pending := false, hp.state == "pending"
	for _, j := range jobs {
		c.println(j.row)
		failed = failed || j.state == "fail"
		pending = pending || j.state == "pending"
	}
	switch {
	case failed || hp.state == "fail":
		return exit(1)
	case pending:
		return exit(8)
	}
	return nil
}

func (c *call) prChecksRequired() error {
	var args []string
	for i := 0; i < len(c.args); i++ {
		if c.args[i] != "--wait" {
			args = append(args, c.args[i])
			continue
		}
		i++ // checked, then dropped: only GitHub polls
		seconds, err := strconv.Atoi(c.arg(i))
		if !isDigits(c.arg(i)) || len(c.arg(i)) > 4 || err != nil || seconds > 3600 {
			c.warn("pipeline-vcs: pr-checks-required: --wait needs <seconds>, digits, at most 3600")
			return c.fail(2, "Usage: pipeline-vcs.sh pr-checks-required <n> [--wait <seconds>]")
		}
	}
	c.args = args
	n := c.arg(0)
	if err := c.requireIID(n); err != nil {
		return err
	}
	p, required := c.planProject(), listLines(c.cfg("merge.required_checks"))
	if c.dry {
		return c.dryRun("glab api %s/merge_requests/%s; glab api --paginate %s/pipelines/<head pipeline of MR !%s>/jobs; evaluate against merge.required_checks, or the head pipeline's status when it is empty", p, n, p, n)
	}
	mr, err := c.item("merge_requests", n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: pr-checks-required: could not read MR !%s", n)
	}
	hp, err := readPipeline(mr)
	if err != nil {
		return c.fail(1, "pipeline-vcs: pr-checks-required: could not parse MR !%s", n)
	}
	if hp.id == "" {
		c.warn("pr-checks-required: pending or missing: no head pipeline on MR !%s", n)
		c.sayMissing(hp.absent, required, nil)
		return exit(2)
	}
	if hp.state == "stale" {
		return c.fail(2, "pr-checks-required: pending or missing: head pipeline %s is not for the head commit of MR !%s", hp.id, n)
	}
	states := map[string]string{}
	if len(required) == 0 {
		name := "pipeline " + hp.id
		states[name] = hp.state
		if code := c.evaluate([]string{name}, states); code != 0 {
			return exit(code)
		}
		return nil
	}
	jobs, err := c.jobs(p, hp.id)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: pr-checks-required: could not read the jobs of pipeline %s", hp.id)
	}
	for _, j := range jobs {
		states[j.name] = j.state
	}
	code := c.evaluate(required, states)
	if code == 2 {
		c.sayMissing(hp.absent, required, states)
	}
	if code != 0 {
		return exit(code)
	}
	return nil
}

var refShape = regexp.MustCompile(`^[0-9A-Za-z._/][0-9A-Za-z._/-]*$`)

// refChecksRequired judges one commit. Only a verdict exits 0, 1 or 2; whatever
// could not be judged exits 3.
func (c *call) refChecksRequired() error {
	fail := func(why string) error {
		return c.fail(3, "pipeline-vcs: ref-checks-required: %s", why)
	}
	if len(c.args) != 1 {
		return fail("usage: ref-checks-required <sha|branch>")
	}
	ref := c.args[0]
	if !refShape.MatchString(ref) || strings.Contains(ref, "..") {
		return fail("not a sha or a valid branch name")
	}
	required := listLines(c.cfg("merge.required_checks"))
	if len(required) == 0 {
		return fail("merge.required_checks is empty: nothing to judge")
	}
	p := c.planProject()
	if c.dry {
		return c.dryRun("glab api %s/repository/commits/<ref>; glab api %s/pipelines?sha=<sha>&order_by=id&sort=desc&per_page=1; glab api --paginate %s/pipelines/<id>/jobs; evaluate against merge.required_checks", p, p, p)
	}
	commit, err := c.getObject(p + "/repository/commits/" + quote(ref, ""))
	if err != nil {
		c.report(err)
		return fail("could not resolve " + ref)
	}
	sha := asText(commit.get("id"))
	if !isHex(sha, 40) {
		return fail("could not parse the commit of " + ref + " (no sha)")
	}
	pipelines, err := c.getList(p + "/pipelines?sha=" + sha + "&order_by=id&sort=desc&per_page=1")
	if err != nil {
		c.report(err)
		return fail("could not read the pipelines of " + sha)
	}
	states := map[string]string{}
	if len(pipelines) > 0 {
		id, ok := intText(asObject(pipelines[0]).get("id"))
		if !ok || !isDigits(id) {
			return fail("could not parse the pipelines of " + sha)
		}
		jobs, err := c.jobs(p, id)
		if err != nil {
			c.report(err)
			return fail("could not read the jobs of pipeline " + id)
		}
		rows := map[string]string{}
		for _, j := range jobs {
			states[j.name], rows[j.name] = j.state, j.row
		}
		for _, name := range required {
			if row, ok := rows[name]; ok {
				c.println(row)
			}
		}
	}
	if code := c.evaluate(required, states); code != 0 {
		return exit(code)
	}
	return nil
}

// ── The one comment a verb keeps ─────────────────────────────────────────────

func (c *call) upsertPRComment() error {
	const usage = "Usage: upsert-pr-comment <pr> --marker <name> --body-file <path|->"
	n, marker, from := c.arg(0), "", ""
	haveMarker, haveBody := false, false
	for i := 1; i < len(c.args); i += 2 {
		flag := c.args[i]
		if flag != "--marker" && flag != "--body-file" {
			return c.fail(2, "pipeline-vcs: upsert-pr-comment: unexpected argument '%s' (the body comes only from --body-file <path|->); %s", flag, usage)
		}
		if i+1 >= len(c.args) {
			return c.fail(2, "pipeline-vcs: upsert-pr-comment: %s needs a value; %s", flag, usage)
		}
		if flag == "--marker" {
			marker, haveMarker = c.args[i+1], true
		} else {
			from, haveBody = c.args[i+1], true
		}
	}
	if !isDigits(n) {
		return c.fail(2, "pipeline-vcs: upsert-pr-comment: <pr> must be a number (got '%s'); %s", n, usage)
	}
	if !haveMarker || !haveBody {
		return c.fail(2, "pipeline-vcs: upsert-pr-comment: --marker and --body-file are both required; %s", usage)
	}
	role, observer := strings.CutPrefix(marker, "observer-findings-")
	if !contains(knownMarkers, marker) && !(observer && contains(knownRoles, role)) {
		return c.fail(2, "pipeline-vcs: upsert-pr-comment: --marker '%s' is not a TALOS_MARKERS member (give the name without the talos: prefix, e.g. spend)", marker)
	}
	body, err := c.source(from, "GitHub's comment limit")
	if err != nil {
		return err
	}
	if strip(body) == "" {
		return c.fail(1, "pipeline-vcs: upsert-pr-comment: the body is empty; nothing posted")
	}
	body += "\n\n<!-- talos:" + marker + " -->"
	if err := c.checkCaps(body, "GitHub's limit"); err != nil {
		return err
	}
	if err := c.designGuard(nil, body); err != nil {
		return err
	}
	if c.dry {
		p := c.planProject()
		return c.dryRun("glab api --paginate %s/merge_requests/%s/notes?per_page=100 (newest own note ending in <!-- talos:%s -->); then glab api --method PUT %s/merge_requests/%s/notes/<note> (body from a file), or --method POST %s/merge_requests/%s/notes when there is none; no write when the body is unchanged",
			p, n, marker, p, n, p, n)
	}
	var bound *evidence
	if marker == "qa-evidence" {
		if bound, err = c.bindEvidence(n); err != nil {
			return err
		}
	}
	return c.upsert("merge_requests", n, marker, body, "", nil, bound)
}

// upsert edits the newest own comment that ends in the marker, or posts one. An
// unknown login or an unreadable list posts nothing; the same text writes
// nothing.
func (c *call) upsert(kind, n, marker, body, fallback string, design *designCall, bound *evidence) error {
	line := "<!-- talos:" + marker + " -->"
	who := c.identity()
	if who.state != "ok" {
		return c.fail(1, "pipeline-vcs: upsert-pr-comment: could not resolve the authenticated user; nothing posted")
	}
	comments, err := c.notes(kind, n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: upsert-pr-comment: could not read the comments of #%s; nothing posted", n)
	}
	norm := func(s string) string { return rstrip(stripFooter(strings.ReplaceAll(s, "\r\n", "\n"))) }
	body = norm(validText(body))
	id, old := "", ""
	for _, comment := range comments {
		text := norm(bodyOf(comment))
		if strings.EqualFold(loginOf(comment), who.login) && lastLine(text) == line {
			number, ok := intText(comment.get("id"))
			if !ok {
				return c.fail(1, "pipeline-vcs: upsert-pr-comment: could not parse the comments of #%s; nothing posted", n)
			}
			id, old = number, text
		}
	}
	same := false
	if design != nil {
		var before *string
		if id != "" {
			before = &old
		}
		if body, same, err = design.update(before, body, line); err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: upsert-pr-comment: could not parse the comments of #%s; nothing posted", n)
		}
	}
	state := "updated"
	switch {
	case id == "":
		state = "created"
	case same || old == body:
		state = "unchanged"
	}
	if err := c.fence(bound, "publication"); err != nil {
		return err
	}
	if state != "unchanged" {
		if err := c.checkCaps(body, "GitHub's limit"); err != nil {
			return err
		}
		p, err := c.project()
		if err != nil {
			return err
		}
		method, path := http.MethodPost, p+"/"+kind+"/"+n+"/notes"
		if state == "updated" {
			method, path = http.MethodPut, path+"/"+id
		}
		if _, err := c.write(method, path, newObject("body", body)); err != nil {
			c.report(err)
			if isUnknown(err) {
				return c.fail(1, "pipeline-vcs: upsert-pr-comment: the comment on #%s may or may not be changed", n)
			}
			return c.fail(1, "pipeline-vcs: upsert-pr-comment: %s failed; the comment on #%s was not changed", method, n)
		}
	}
	if fallback != "" {
		c.println(fallback)
	}
	c.println("upserted pr=" + n + " comment=" + state)
	return nil
}

// ── Evidence ─────────────────────────────────────────────────────────────────

// evidence ties QA files to one commit. head is empty for a manual call whose
// head cannot be read: it uploads nothing.
type evidence struct {
	mr, head string
}

var (
	dispatchID      = regexp.MustCompile(`^[0-9][0-9-]{0,79}$`)
	dispatchReceipt = regexp.MustCompile(`^[0-9]+ ([0-9a-f]{40}) [0-9][0-9-]{0,79}( [0-9a-f]{32})?$`)
)

// bindEvidence finds the commit QA was dispatched on and tested, and refuses
// when the merge request's head is another one.
func (c *call) bindEvidence(n string) (*evidence, error) {
	want, why := "", ""
	role, mr := c.env("TALOS_ROLE"), c.env("TALOS_PR")
	switch {
	case firstText(role, "qa") != "qa" || firstText(mr, n) != n:
		why = "this stage was not dispatched as qa on PR #" + n
	case c.env("TALOS_DISPATCH_ID")+c.env("TALOS_DISPATCH_SHA") != "":
		want = c.env("TALOS_DISPATCH_SHA")
		if !dispatchID.MatchString(c.env("TALOS_DISPATCH_ID")) || !isHex(want, 40) {
			why = "the dispatch names no valid head"
		}
	default:
		dir := c.commonDir()
		folder := filepath.Join(dir, "talos", "stage-start")
		file := filepath.Join(folder, "qa-pr"+n)
		info, err := os.Lstat(file)
		if dir != "" && err == nil {
			record := ""
			if up, err := os.Lstat(folder); err == nil && up.IsDir() && info.Mode().IsRegular() {
				if data, err := os.ReadFile(file); err == nil {
					record = strings.TrimRight(string(data), "\n")
				}
			}
			if m := dispatchReceipt.FindStringSubmatch(record); m != nil {
				want = m[1]
			} else {
				why = "the qa dispatch receipt is unreadable"
			}
		} else if role+mr+c.env("TALOS_RUN_STARTED") != "" {
			why = "the qa stage has no dispatch receipt"
		}
	}
	if tested := c.env("TALOS_EVIDENCE_HEAD"); why == "" && tested != "" {
		if isHex(tested, 40) && firstText(want, tested) == tested {
			want = tested
		} else {
			why = "the tested commit is not the dispatched head"
		}
	}
	live := ""
	if why == "" {
		var err error
		if live, err = c.liveHead(n); err != nil {
			c.report(err)
		}
		if want != "" && live != want {
			why = "the head is no longer " + want + " (now " + firstText(live, "unreadable") + ")"
		}
	}
	if why != "" {
		return nil, c.fail(1, "pipeline-vcs: %s: PR #%s: %s; nothing uploaded or posted, dispatch QA again", c.verb, n, why)
	}
	return &evidence{mr: n, head: live}, nil
}

// fence stops a write once the head is not the bound commit any more.
func (c *call) fence(e *evidence, step string) error {
	if e == nil || e.head == "" {
		return nil
	}
	if live, err := c.liveHead(e.mr); err == nil && live == e.head {
		return nil
	}
	return c.fail(1, "pipeline-vcs: %s: PR #%s moved from %s, or its head could not be read, before the %s; no evidence posted, dispatch QA again", c.verb, e.mr, e.head, step)
}

type upload struct {
	name  string
	data  []byte
	width int // of a PNG, else 0
}

const uploadUsage = "Usage: attach-design <issue> [--built [--pr <n>]] <file>... | attach-design <issue> --merged <pr> <sha8> [--section-file <file>]"

func pngWidth(data []byte) int {
	if len(data) < 24 || string(data[:8]) != "\x89PNG\r\n\x1a\n" || string(data[12:16]) != "IHDR" {
		return 0
	}
	return int(data[16])<<24 | int(data[17])<<16 | int(data[18])<<8 | int(data[19])
}

// readUploads checks and reads the files before any request. The bytes read here
// are the ones named, hashed and sent.
func (c *call) readUploads(files, folders []string, needPNG, hashed bool) ([]upload, error) {
	usage := uploadUsage
	if c.verb == "attach-files" {
		usage = "Usage: attach-files <pr> <file>..."
	}
	if len(files) == 0 {
		return nil, c.fail(1, "pipeline-vcs: %s: at least one file is required; %s", c.verb, usage)
	}
	for _, f := range files {
		info, err := os.Lstat(c.path(f))
		switch {
		case err != nil:
			return nil, c.fail(1, "pipeline-vcs: %s: '%s' does not exist; nothing uploaded", c.verb, f)
		case info.Mode()&os.ModeSymlink != 0:
			return nil, c.fail(1, "pipeline-vcs: %s: '%s' is a symlink; nothing uploaded", c.verb, f)
		case !info.Mode().IsRegular():
			return nil, c.fail(1, "pipeline-vcs: %s: '%s' is not a regular file; nothing uploaded", c.verb, f)
		}
	}
	if len(folders) > 0 {
		root, err := filepath.Abs(firstText(c.a.dir, "."))
		if err == nil {
			root, err = filepath.EvalSymlinks(root)
		}
		if err != nil {
			return nil, c.fail(1, "pipeline-vcs: %s: the files could not be checked; nothing uploaded", c.verb)
		}
		for _, f := range files {
			dir, err := filepath.Abs(filepath.Dir(c.path(f)))
			if err == nil {
				dir, err = filepath.EvalSymlinks(dir)
			}
			inside := false
			for _, name := range folders {
				inside = inside || (err == nil && dir == filepath.Join(root, ".talos", name))
			}
			if !inside {
				return nil, c.fail(1, "pipeline-vcs: %s: %s: not in .talos/%s; nothing uploaded", c.verb, f, strings.Join(folders, " or .talos/"))
			}
		}
	}
	var out []upload
	seen := map[string]bool{}
	for _, f := range files {
		data, err := readNoFollow(c.path(f))
		if err != nil {
			return nil, c.fail(1, "pipeline-vcs: %s: could not prepare files; nothing uploaded", c.verb)
		}
		if needPNG && pngWidth(data) == 0 {
			return nil, c.fail(1, "pipeline-vcs: %s: %s: not a PNG file; nothing uploaded", c.verb, f)
		}
		name := f
		if len(folders) > 0 || filepath.IsAbs(f) {
			name = filepath.Base(f)
		}
		for strings.HasPrefix(name, "./") {
			name = name[2:]
		}
		name = strings.Map(func(r rune) rune {
			if r < 0x80 && (isWord(r) || r == '.' || r == '-') {
				return r
			}
			return '-'
		}, name)
		if len(name) > 120 {
			name = name[len(name)-120:]
		}
		name = firstText(strings.TrimLeft(name, ".-"), "file")
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		for k := 2; seen[strings.ToLower(name)]; k++ {
			name = stem + "-" + strconv.Itoa(k) + ext
		}
		seen[strings.ToLower(name)] = true
		if hashed {
			sum := sha256.Sum256(data)
			name = hex.EncodeToString(sum[:]) + "-" + name
		}
		up := upload{name: name, data: data}
		if len(folders) > 0 {
			up.width = pngWidth(data)
		}
		out = append(out, up)
	}
	return out, nil
}

func readNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// commitFiles stores the files as one commit under dir on the evidence branch
// and returns the web address of the project.
func (c *call) commitFiles(dir, message string, files []upload, bound *evidence) (string, error) {
	p, err := c.project()
	if err != nil {
		return "", err
	}
	project, err := c.getObject(p)
	if err != nil {
		return "", err
	}
	root, def := asText(project.get("web_url")), asText(project.get("default_branch"))
	if root == "" || def == "" {
		return "", errors.New("could not read the project's default branch and URL")
	}
	have, start := map[string]bool{}, ""
	if _, err := c.getObject(p + "/repository/branches/" + evidenceBranch); err != nil {
		if statusOf(err) != http.StatusNotFound {
			return "", err
		}
		start = def
	} else {
		tree, err := c.getAll(p + "/repository/tree?path=" + quote(dir, "/") + "&ref=" + evidenceBranch + "&per_page=100")
		if err != nil && statusOf(err) != http.StatusNotFound { // 404: no such folder yet
			return "", err
		}
		for _, v := range tree {
			have[asText(asObject(v).get("path"))] = true
		}
	}
	actions := []any{}
	for _, f := range files {
		path, action := dir+"/"+f.name, "create"
		if have[path] {
			action = "update"
		}
		actions = append(actions, newObject("action", action, "file_path", path, "encoding", "base64",
			"content", base64.StdEncoding.EncodeToString(f.data)))
	}
	commit := newObject("branch", evidenceBranch, "commit_message", message, "actions", actions)
	if start != "" {
		commit.set("start_branch", start)
	}
	if err := c.fence(bound, "upload"); err != nil {
		return "", err
	}
	if _, err := c.write(http.MethodPost, p+"/repository/commits", commit); err != nil {
		return "", err
	}
	return root, nil
}

var markdownMarks = regexp.MustCompile("([\\\\!\\[\\]<>`])")

// uploadLines is the comment line of each file: an image, a link, or why it is
// not attached.
func uploadLines(files []upload, dir, root string, failure error) string {
	var b strings.Builder
	for _, f := range files {
		link := root + "/-/raw/" + evidenceBranch + "/" + dir + "/" + f.name
		switch strings.ToLower(filepath.Ext(f.name)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
			if failure == nil {
				b.WriteString("\n![" + f.name + "](" + link + ")\n")
				continue
			}
		}
		if failure == nil {
			b.WriteString("\n- [" + f.name + "](" + link + ")\n")
			continue
		}
		why := markdownMarks.ReplaceAllString(oneLine(reasonOf(failure), 120), `\$1`)
		b.WriteString("\n- " + f.name + ": not attached (" + firstText(why, "no response") + ")\n")
	}
	return b.String()
}

func (c *call) attachFiles() error {
	n := c.arg(0)
	if !isDigits(n) {
		return c.fail(1, "pipeline-vcs: attach-files: <pr> must be a number (got '%s'); Usage: attach-files <pr> <file>...", n)
	}
	files, err := c.readUploads(c.args[1:], nil, false, false)
	if err != nil {
		return err
	}
	if c.dry {
		p := c.planProject()
		return c.dryRun("glab mr view %s --output json (head sha); glab api %s (default branch, web_url); glab api %s/repository/branches/%s; glab api %s/repository/tree?path=pr-%s/<sha8>&ref=%s; one glab api --method POST %s/repository/commits --input <json file> (every file at pr-%s/<sha8>/<name>, create or update, base64; start_branch when the branch is absent); then upsert-pr-comment's calls for <!-- talos:qa-evidence -->",
			n, p, p, evidenceBranch, p, n, evidenceBranch, p, n)
	}
	bound, err := c.bindEvidence(n)
	if err != nil {
		return err
	}
	heading, dir, root := "PR #"+n, "", ""
	var failure error
	if bound.head == "" {
		c.warn("pipeline-vcs: attach-files: could not resolve head SHA for MR !%s; no file attached", n)
		failure = errors.New("could not resolve the head SHA of PR #" + n)
	} else {
		heading = bound.head[:8]
		dir = "pr-" + n + "/" + heading
		root, failure = c.commitFiles(dir, "QA evidence for PR #"+n+" at "+heading, files, bound)
		var status *exitError
		if errors.As(failure, &status) {
			return failure
		}
		if failure != nil {
			c.report(failure)
			c.warn("pipeline-vcs: attach-files: could not store the files on %s; listed as not attached", evidenceBranch)
		}
	}
	body := "### QA evidence for " + heading + "\n" + uploadLines(files, dir, root, failure) + "\n<!-- talos:qa-evidence -->"
	if err := c.checkCaps(body, "GitHub's limit"); err != nil {
		return err
	}
	return c.upsert("merge_requests", n, "qa-evidence", body, "", nil, bound)
}

func (c *call) attachDesign() error {
	bad := func(format string, args ...any) error {
		return c.fail(1, "pipeline-vcs: attach-design: "+format+"; "+uploadUsage, args...)
	}
	n := c.arg(0)
	if !isDigits(n) {
		return bad("<issue> must be a number (got '%s')", n)
	}
	args := c.args[1:]
	design, sub := &designCall{mode: "plain", widths: map[string]int{}}, "design"
	var files []upload
	var err error
	switch c.arg(1) {
	case "--merged":
		mr, sha := c.arg(2), c.arg(3)
		if !isDigits(mr) || !isHex(sha, 8) {
			return bad("--merged needs a PR number and an 8-character sha")
		}
		design.mode, design.line = "merged", "Built in PR !"+mr+" ("+sha+")"
		if c.arg(4) == "--section-file" {
			data, err := os.ReadFile(c.path(c.arg(5)))
			if err != nil || len(c.args) != 6 {
				return bad("--section-file '%s' is not a file, or is not the last argument", c.arg(5))
			}
			design.section = strip(validText(string(data)))
		} else if len(c.args) != 4 {
			return bad("stray argument after the sha")
		}
	case "--built":
		design.mode, sub, args = "built", "design/built", args[1:]
		if c.arg(2) == "--pr" {
			if !isDigits(c.arg(3)) {
				return bad("--pr needs a number")
			}
			design.mr, args = "!"+c.arg(3), args[2:]
		}
		files, err = c.readUploads(args, []string{"qa-shots"}, true, false)
	default:
		files, err = c.readUploads(args, []string{"design", "design-shots"}, false, true)
	}
	if err != nil {
		return err
	}
	dir := "issue-" + n + "/" + sub
	if c.dry {
		p := c.planProject()
		return c.dryRun("glab api %s (default branch, web_url); glab api %s/repository/branches/%s; glab api %s/repository/tree?path=%s&ref=%s; one glab api --method POST %s/repository/commits --input <json file> (every file at %s/<name>, create or update, base64; start_branch when the branch is absent); then glab api --paginate %s/issues/%s/notes (newest own note ending in <!-- talos:design -->), and PUT .../issues/%s/notes/<note> or POST .../issues/%s/notes",
			p, p, evidenceBranch, p, dir, evidenceBranch, p, dir, p, n, n, n)
	}
	body, fallback := "### Design for #"+n+"\n", ""
	if design.mode != "merged" {
		for _, f := range files {
			if f.width > 0 {
				design.widths[f.name] = f.width
			}
		}
		root, failure := c.commitFiles(dir, "Design for #"+n, files, nil)
		if failure != nil {
			c.report(failure)
			c.warn("pipeline-vcs: attach-design: could not store the files on %s; listed as not attached", evidenceBranch)
		} else {
			fallback = root + "/-/issues/" + n
		}
		body += uploadLines(files, dir, root, failure)
	}
	return c.upsert("issues", n, "design", body+"\n<!-- talos:design -->", fallback, design, nil)
}

var evidencePath = regexp.MustCompile(`^pr-([0-9]+)/.`)

func (c *call) evidencePrune() error {
	const usage = "Usage: evidence-prune [--merged] [--older-than <days>] [--list]"
	merged, only, days := false, false, 0
	for i := 0; i < len(c.args); i++ {
		switch c.args[i] {
		case "--merged":
			merged = true
		case "--list":
			only = true
		case "--older-than":
			i++
			if days, _ = strconv.Atoi(c.arg(i)); !isPositive(c.arg(i)) || len(c.arg(i)) > 9 {
				return c.fail(2, "pipeline-vcs: evidence-prune: --older-than needs a positive whole number of days (got '%s'); %s", c.arg(i), usage)
			}
		default:
			return c.fail(2, "pipeline-vcs: evidence-prune: unknown argument '%s'; %s", c.args[i], usage)
		}
	}
	if !merged && days == 0 {
		return c.fail(2, "pipeline-vcs: evidence-prune: give --merged, --older-than <days> or both; %s", usage)
	}
	p := c.planProject()
	if c.dry {
		return c.dryRun("glab api %s/repository/branches/%s; glab api --paginate %s/repository/tree?ref=%s&recursive=true&per_page=100; per pr-<n> folder glab api %s/merge_requests/<n> (state) and, with --older-than, glab api %s/repository/commits?ref_name=%s&path=pr-<n>&per_page=1; then one glab api --method POST %s/repository/commits --input <json file> (a delete action per file); no write with --list",
			p, evidenceBranch, p, evidenceBranch, p, p, evidenceBranch, p)
	}
	refuse := func(err error) error {
		status, why := "no response", err.Error()
		var h *httpError
		if errors.As(err, &h) {
			why = h.msg
			if h.status != 0 {
				status = strconv.Itoa(h.status)
			}
		}
		if isUnknown(err) {
			why += "; the outcome is unknown, list the branch before trying again"
		}
		return c.fail(1, "evidence-prune: gitlab refused (%s): %s", status, oneLine(why, 300))
	}
	if _, err := c.getObject(p + "/repository/branches/" + evidenceBranch); err != nil {
		if statusOf(err) == http.StatusNotFound {
			c.println("evidence-prune: no " + evidenceBranch + " branch")
			return nil
		}
		return refuse(err)
	}
	tree, err := c.getAll(p + "/repository/tree?ref=" + evidenceBranch + "&recursive=true&per_page=100")
	if err != nil {
		return refuse(err)
	}
	folders := map[int][]string{}
	for _, v := range tree {
		entry := asObject(v)
		path := asText(entry.get("path"))
		m := evidencePath.FindStringSubmatch(path)
		if asText(entry.get("type")) != "blob" || m == nil {
			continue
		}
		if n, err := strconv.Atoi(m[1]); err == nil && strconv.Itoa(n) == m[1] {
			folders[n] = append(folders[n], path)
		}
	}
	var numbers []int
	for n := range folders {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	var chosen []int
	reasons := map[int]string{}
	for _, n := range numbers {
		// An open request, or one whose state cannot be read, keeps its folder.
		mr, err := c.item("merge_requests", strconv.Itoa(n))
		state := asText(mr.get("state"))
		if err != nil || (state != "merged" && state != "closed") {
			continue
		}
		reason := ""
		if merged {
			reason = state
		} else if commits, err := c.getList(p + "/repository/commits?ref_name=" + evidenceBranch + "&path=pr-" + strconv.Itoa(n) + "&per_page=1"); err == nil && len(commits) > 0 {
			newest := asObject(commits[0])
			at, err := parseWhen(asText(firstTruthy(newest.get("committed_date"), newest.get("created_at"))))
			if err == nil && time.Since(at).Hours() > 24*float64(days) {
				reason = "older"
			}
		}
		if reason != "" {
			chosen = append(chosen, n)
			reasons[n] = reason
		}
	}
	if len(chosen) == 0 {
		c.println("evidence-prune: nothing to prune")
		return nil
	}
	if only {
		for _, n := range chosen {
			c.println("would-prune pr=" + strconv.Itoa(n) + " reason=" + reasons[n])
		}
		return nil
	}
	actions := []any{}
	for _, n := range chosen {
		for _, path := range folders[n] {
			actions = append(actions, newObject("action", "delete", "file_path", path))
		}
	}
	commit := newObject("branch", evidenceBranch, "commit_message", "Prune QA evidence of finished MRs", "actions", actions)
	if _, err := c.write(http.MethodPost, p+"/repository/commits", commit); err != nil {
		return refuse(err)
	}
	for _, n := range chosen {
		c.println("pruned pr=" + strconv.Itoa(n) + " reason=" + reasons[n])
	}
	c.println("pruned folders=" + strconv.Itoa(len(chosen)) + " files=" + strconv.Itoa(len(actions)))
	return nil
}

// ── Needs owner ──────────────────────────────────────────────────────────────

func (c *call) markNeedsOwner() error {
	const usage = "Usage: mark-needs-owner <n> <text> | <n> --body-file <path|-> [--work-item]"
	kind := "merge_requests"
	if last := len(c.args) - 1; last >= 2 && c.args[last] == "--work-item" {
		kind = "issues"
		c.args = c.args[:last]
	}
	text, err := c.freeText()
	if err != nil {
		return err
	}
	n := c.arg(0)
	switch {
	case !isDigits(n):
		return c.fail(1, "pipeline-vcs: mark-needs-owner: <n> must be a number (got '%s')", n)
	case len(c.args) != 2:
		return c.fail(1, "pipeline-vcs: mark-needs-owner: %s", usage)
	case strings.HasPrefix(text, "--"):
		return c.fail(1, "pipeline-vcs: mark-needs-owner: text looks like a flag ('%s'); %s", text, usage)
	}
	asked := stripOwnerMarker(validText(text))
	if asked == "" {
		return c.fail(1, "pipeline-vcs: mark-needs-owner: the text is empty; nothing posted")
	}
	if err := c.checkCaps(text, "GitHub's limit"); err != nil {
		return err
	}
	if err := c.designGuard(nil, text); err != nil {
		return err
	}
	if c.dry {
		g, prefix := glabKind(kind), ""
		if kind == "issues" {
			prefix = "--work-item: "
		}
		return c.dryRun("%sglab api --paginate %s/%s/%s/notes?per_page=100 (read-comments); unless the newest trusted marker note already has this body and is unanswered: glab %s note %s --message <body>; glab %s update %s --label %s",
			prefix, c.planProject(), kind, n, g, n, g, n, needsOwnerLabel)
	}
	if err := c.landingLock(false); err != nil {
		return err
	}
	comments, err := c.notes(kind, n)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: mark-needs-owner: could not read the comments of #%s; nothing posted", n)
	}
	var rejected []string
	q := readQuestion(comments, c.loadTrust(false), &rejected)
	c.warnOwnerTrust(q.unverified, rejected)
	how := "existing"
	if !q.marked || q.answered || q.body != asked {
		how = "posted"
		link, err := c.postNote(kind, n, asked+"\n\n"+needsOwnerMarker)
		if err != nil {
			c.report(err)
			return c.fail(1, "pipeline-vcs: mark-needs-owner: could not post the comment on #%s; label not added", n)
		}
		c.println(link)
	}
	if err := c.update(kind, n, newObject("add_labels", needsOwnerLabel)); err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: mark-needs-owner: could not add the label %s to #%s", needsOwnerLabel, n)
	}
	c.println("marked n=" + n + " comment=" + how)
	return nil
}

func (c *call) listNeedsOwner() error {
	asJSON, clean := false, false
	for i := 0; i < len(c.args); i++ {
		switch c.args[i] {
		case "--json":
			asJSON = true
		case "--clear-answered":
			clean = true
		case "--issue":
			if !isDigits(c.arg(i + 1)) {
				return c.fail(1, "pipeline-vcs: list-needs-owner: --issue expects an issue number (got '%s')", c.arg(i+1))
			}
			if contains(c.args, "--clear-answered") {
				return c.fail(1, "pipeline-vcs: list-needs-owner: --issue and --clear-answered do not go together")
			}
			return c.fail(2, "pipeline-vcs: list-needs-owner: --issue is not implemented for provider gitlab")
		default:
			return c.fail(1, "pipeline-vcs: list-needs-owner: unknown argument '%s'; Usage: list-needs-owner [--json] [--clear-answered] [--issue <n>]", c.args[i])
		}
	}
	path := c.planProject() + "/merge_requests?state=opened&labels=" + quote(needsOwnerLabel, "") + "&per_page=100"
	if c.dry {
		_ = c.dryRun("glab api --paginate %s; read-comments per MR", path)
		if clean {
			_ = c.dryRun("for each answered MR: glab mr update <n> --unlabel %s", needsOwnerLabel)
		}
		return nil
	}
	if clean {
		if err := c.landingLock(false); err != nil {
			return err
		}
	}
	items, err := c.records(path)
	if err != nil {
		c.report(err)
		return c.fail(1, "pipeline-vcs: list-needs-owner: could not list the open items; nothing listed")
	}
	var numbers []int
	for _, item := range items {
		// Filtered here again, for a server that ignores the filter.
		text, _ := intText(item.get("iid"))
		if n, err := strconv.Atoi(text); err == nil && contains(labelNames(item.get("labels")), needsOwnerLabel) {
			numbers = append(numbers, n)
		}
	}
	sort.Ints(numbers)
	t := c.loadTrust(false)
	records := []any{}
	var lines, rejected []string
	var answered []int
	unverified := false
	for i, n := range numbers {
		if i > 0 && numbers[i-1] == n {
			continue
		}
		comments, err := c.notes("merge_requests", strconv.Itoa(n))
		if err != nil {
			return c.fail(1, "pipeline-vcs: list-needs-owner: could not fetch the comments of #%d (%s); nothing listed", n, oneLine(err.Error(), 200))
		}
		q := readQuestion(comments, t, &rejected)
		unverified = unverified || q.unverified
		yes := "no"
		if q.answered {
			yes = "yes"
			answered = append(answered, n)
		}
		records = append(records, newObject("n", n, "kind", "pr", "answered", yes, "question", q.text))
		lines = append(lines, fmt.Sprintf("needs-owner n=%d kind=pr answered=%s question=%s", n, yes, q.text))
	}
	c.warnOwnerTrust(unverified, rejected)
	if asJSON {
		c.println(dumps(records))
	} else {
		for _, line := range lines {
			c.println(line)
		}
	}
	if !clean {
		return nil
	}
	if unverified {
		return c.fail(1, "pipeline-vcs: list-needs-owner: the author trust set is unverified (no markers.trusted_authors and no authenticated identity resolved); no label removed")
	}
	p, err := c.project()
	if err != nil {
		return err
	}
	failed := false
	for _, n := range answered {
		if _, err := c.write(http.MethodPut, p+"/merge_requests/"+strconv.Itoa(n), newObject("remove_labels", needsOwnerLabel)); err != nil {
			c.report(err)
			c.warn("pipeline-vcs: list-needs-owner: could not remove the label from #%d", n)
			failed = true
			continue
		}
		if asJSON {
			c.warn("cleared n=%d", n)
		} else {
			c.println("cleared n=" + strconv.Itoa(n))
		}
	}
	if failed {
		return exit(1)
	}
	return nil
}
