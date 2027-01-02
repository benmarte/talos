package ghvcs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// truthy is Python's idea of a value that counts.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *object:
		return len(x.keys) > 0
	}
	n, ok := intOf(v)
	return !ok || n != 0
}

func (r *run) pullPath(n string) string { return r.api + "/pulls/" + n }

// quietPull reads a pull request without a word when it cannot.
func (r *run) quietPull(n string) *object {
	var pull *object
	r.capture(func() {
		if res := r.get(r.pullPath(n)); res.ok {
			v, _ := decodeJSON(res.body)
			pull, _ = v.(*object)
		}
	})
	return pull
}

// pullNumber is the number of a pull request given by number or by branch: the
// open one of that head, else the newest of any state. "" when there is none.
func (r *run) pullNumber(ref string) string {
	if allDigits(ref) {
		return ref
	}
	head := ref
	if !strings.Contains(head, ":") {
		owner, _, _ := strings.Cut(r.repository(), "/")
		head = owner + ":" + head
	}
	for _, state := range []string{"open", "all"} {
		res := r.get(r.api + "/pulls?state=" + state + "&head=" + escape(head, ":/") + "&per_page=1")
		if !res.ok {
			return ""
		}
		v, err := decodeJSON(res.body)
		if err != nil {
			return ""
		}
		if list := listOf(v); len(list) > 0 {
			if n, ok := intOf(field(list[0], "number")); ok {
				return strconv.FormatInt(n, 10)
			}
			return ""
		}
	}
	return ""
}

// pull reads the pull request that a number or a branch names.
func (r *run) pull(ref string) (any, error) {
	n := r.pullNumber(ref)
	if n == "" {
		return nil, r.fail(1, "no pull request found for '%s'", ref)
	}
	return r.fetch(r.pullPath(n))
}

// ── pull requests: reads ────────────────────────────────────────────────────

func (r *run) viewPR() error {
	ref := r.arg(0)
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(ref))
		return nil
	}
	d, err := r.pull(ref)
	if err != nil {
		return err
	}
	if _, isObject := d.(*object); !isObject {
		return r.fail(1, "unreadable answer for PR '%s'", ref)
	}
	r.println(dumps(newObject("number", field(d, "number"), "title", orEmpty(d, "title"),
		"headRefName", text(field(d, "head.ref")), "headRefOid", text(field(d, "head.sha")),
		"baseRefName", text(field(d, "base.ref")), "baseRefOid", text(field(d, "base.sha")),
		"baseRepo", text(field(d, "base.repo.full_name")), "labels", labelObjects(d),
		"url", orEmpty(d, "html_url"), "body", text(field(d, "body")))))
	return nil
}

// listPRs lists the open pull requests into the configured base branch only, so
// that one lane never adopts the work of another.
func (r *run) listPRs() error {
	path := r.api + "/pulls?state=open&per_page=100"
	if r.a.base != "" {
		path += "&base=" + escape(r.a.base, "/")
	}
	if r.dry {
		r.println("[dry-run] GET " + path + " (paginated via Link headers until exhausted)")
		return nil
	}
	got, ok := r.pages(path, listing{})
	if !ok {
		return exit(1)
	}
	out := []any{}
	for _, p := range got.items {
		head := text(field(p, "head.repo.full_name"))
		out = append(out, newObject("number", field(p, "number"), "title", orEmpty(p, "title"),
			"headRefName", text(field(p, "head.ref")), "baseRefName", text(field(p, "base.ref")),
			"labels", labelObjects(p),
			// A deleted fork has no head repository.
			"isCrossRepository", head == "" || head != text(field(p, "base.repo.full_name")),
			"headRefOid", text(field(p, "head.sha")), "isDraft", field(p, "draft")))
	}
	r.println(dumps(out))
	return nil
}

func (r *run) listMerged() error {
	since, err := r.since()
	if err != nil {
		return err
	}
	path := r.api + "/pulls?state=closed&sort=updated&direction=desc&per_page=100"
	if r.a.base != "" {
		path += "&base=" + escape(r.a.base, "/")
	}
	if r.dry {
		note := ""
		if since != "" {
			note = " since " + since
		}
		r.printf("[dry-run] GET %s (paginated via Link headers, up to %d pages) | keep merged_at set%s\n", path, readMaxPages, note)
		return nil
	}
	got, ok := r.pages(path, listing{max: readMaxPages, noun: "merged PRs", strict: true, since: since})
	if !ok {
		return exit(1)
	}
	unreadable := func() error {
		r.warnf("pipeline-vcs: list-merged-prs: unreadable PR list")
		return exit(1)
	}
	var floor time.Time
	if since != "" {
		floor, _ = time.Parse("2006-01-02", since) // checked by since
	}
	branch := branchPattern(`([0-9]+)`)
	closing := mergedPattern(`([0-9]+)`, r.repository())
	if branch == nil || closing == nil {
		return unreadable()
	}
	type row struct {
		at    time.Time
		entry *object
	}
	var rows []row
	for _, p := range got.items {
		o, isObject := p.(*object)
		if !isObject || !o.has("number") || !o.has("title") {
			return unreadable()
		}
		if !truthy(o.get("merged_at")) {
			continue
		}
		merged := text(o.get("merged_at"))
		at, err := time.Parse(time.RFC3339, merged)
		if err != nil {
			return unreadable()
		}
		if at.Before(floor) {
			continue
		}
		number := ""
		if m := branch.FindStringSubmatch(text(field(o, "head.ref"))); m != nil {
			number = m[1]
		} else if m := closing.FindStringSubmatch(firstRunes(text(o.get("title"))+" "+text(o.get("body")), 65536)); m != nil {
			for _, group := range m[1:] {
				if group != "" {
					number = group
					break
				}
			}
		}
		var issue any
		if number != "" {
			n, err := strconv.ParseInt(number, 10, 64)
			if err != nil {
				return unreadable()
			}
			issue = n
		}
		rows = append(rows, row{at, newObject("number", o.get("number"), "issue", issue, "title", text(o.get("title")), "mergedAt", merged)})
	}
	slices.SortStableFunc(rows, func(a, b row) int { return b.at.Compare(a.at) })
	out := []any{}
	for _, item := range rows {
		out = append(out, item.entry)
	}
	r.println(dumps(out))
	return nil
}

// findPR prints one line per pull request that refers to an issue: by its branch,
// or by its text. For "merged" only a closing keyword in front of a reference to
// this repository counts, since the caller closes the issue on it.
func (r *run) findPR() error {
	const maxPages = 10
	n, state := r.arg(0), r.arg(1)
	if state == "" {
		state = "open"
	}
	asked := state
	if state == "merged" {
		asked = "closed" // REST has no merged state
	}
	path := r.api + "/pulls?state=" + escape(asked, "") + "&per_page=100"
	if r.dry {
		r.printf("[dry-run] GET %s (paginated via Link headers, up to %d pages) | filter issue-%s / #%s\n", path, maxPages, n, n)
		return nil
	}
	got, ok := r.pages(path, listing{max: maxPages, noun: "PRs"})
	if !ok {
		return exit(1)
	}
	num := regexp.QuoteMeta(n)
	branch, mention := branchPattern(num), compile(`#`+num+noNum)
	if state == "merged" {
		mention = mergedPattern(num, r.repository())
	}
	if branch == nil || mention == nil {
		return r.fail(1, "unusable issue number '%s'", n)
	}
	for _, p := range got.items {
		merged := truthy(field(p, "merged_at"))
		if state == "merged" && !merged {
			continue
		}
		is := "CLOSED"
		if merged {
			is = "MERGED"
		} else if strings.EqualFold(text(field(p, "state")), "open") {
			is = "OPEN"
		}
		ref := text(field(p, "head.ref"))
		if !branch.MatchString(ref) && !mention.MatchString(text(field(p, "title"))+" "+text(field(p, "body"))) {
			continue
		}
		row := newObject("number", field(p, "number"), "state", is, "title", orEmpty(p, "title"), "headRefName", ref)
		if sha := text(field(p, "head.sha")); sha != "" {
			row.set("headRefOid", sha)
		}
		r.println(dumps(row))
	}
	return nil
}

func (r *run) checkPRBody() error {
	n := r.arg(0)
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " | .body | check for the positive-control list and the AC to test map")
		return nil
	}
	d, err := r.pull(n)
	if err != nil {
		return r.fail(1, "could not fetch the body of PR #%s -- failing closed", n)
	}
	body := field(d, "body")
	if _, isText := body.(string); body != nil && !isText {
		return r.fail(1, "could not fetch the body of PR #%s -- failing closed", n)
	}
	missing := missingSections(text(body))
	for _, name := range missing {
		r.warnf("check-pr-body: missing %s", name)
	}
	if len(missing) > 0 {
		return exit(1)
	}
	return nil
}

// changedFiles reads every page of the changed files of a pull request.
func (r *run) changedFiles(n string) ([]any, bool) {
	got, ok := r.pages(r.pullPath(n)+"/files?per_page=100", listing{})
	return got.items, ok
}

func (r *run) prFiles() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + "/files?per_page=100 (paginated via Link headers until exhausted) | print .filename, one per line")
		return nil
	}
	files, ok := r.changedFiles(n)
	if !ok {
		return exit(1)
	}
	var paths []string
	for _, f := range files {
		if _, isObject := f.(*object); !isObject {
			return r.fail(1, "the files list of PR #%s is not readable", n)
		}
		if name := text(field(f, "filename")); name != "" {
			paths = append(paths, name)
		}
	}
	if r.verb == "check-pr-files" {
		return r.checkForbidden(paths)
	}
	for _, name := range paths {
		r.println(name)
	}
	return nil
}

func (r *run) diffPR() error {
	n, stat := r.arg(0), false
	if len(r.args) > 1 {
		stat = slices.Contains(r.args[1:], "--stat")
	}
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		if stat {
			r.println("[dry-run] GET " + r.pullPath(n) + "/files?per_page=100 (paginated) | git-diff-stat-style summary")
		} else {
			r.println("[dry-run] GET " + r.pullPath(n) + " (Accept: " + mediaDiff + ")")
		}
		return nil
	}
	if stat {
		files, ok := r.changedFiles(n)
		if !ok {
			return exit(1)
		}
		r.diffStat(files)
		return nil
	}
	res := r.send(query{method: http.MethodGet, path: r.pullPath(n), accept: mediaDiff})
	if res.ok {
		r.println(shellText(res.body))
		return nil
	}
	// Only a diff over GitHub's limits is rebuilt from the list of files.
	if res.status != http.StatusNotAcceptable {
		return exit(1)
	}
	files, ok := r.changedFiles(n)
	if !ok {
		return exit(1)
	}
	diff, why := rebuildDiff(n, files)
	if why != "" {
		return r.fail(1, "%s", why)
	}
	r.stdout.WriteString(diff)
	r.complain("PR #%s is over GitHub's diff limits (the 406 above); its diff was rebuilt from the files API", n)
	return nil
}

func (r *run) diffStat(files []any) {
	var added, deleted, count int64
	for _, f := range files {
		name := text(field(f, "filename"))
		if name == "" {
			continue
		}
		plus, _ := intOf(field(f, "additions"))
		minus, _ := intOf(field(f, "deletions"))
		count, added, deleted = count+1, added+plus, deleted+minus
		r.printf(" %s | +%d -%d\n", name, plus, minus)
	}
	noun := "files"
	if count == 1 {
		noun = "file"
	}
	r.printf(" %d %s changed, %d insertions(+), %d deletions(-)\n", count, noun, added, deleted)
}

// rebuildDiff makes a git diff of the files API's patches. It says why when the
// result could be partial: a diff that lacks a file must never pass for whole.
func rebuildDiff(n string, files []any) (diff, why string) {
	if len(files) == 0 {
		return "", "the files list of PR #" + n + " is empty: GitHub refused the diff, so it cannot be empty"
	}
	if len(files) >= 3000 {
		return "", "the files list of PR #" + n + " holds " + strconv.Itoa(len(files)) + " entries, GitHub's cap: it may be truncated"
	}
	var b strings.Builder
	for _, f := range files {
		name := text(field(f, "filename"))
		if name == "" {
			return "", "the files list of PR #" + n + " is not readable"
		}
		old := text(field(f, "previous_filename"))
		if old == "" {
			old = name
		}
		if strings.Contains(old+name, "\n") {
			return "", "a path holds a newline"
		}
		patch := text(field(f, "patch"))
		plus, _ := intOf(field(f, "additions"))
		minus, _ := intOf(field(f, "deletions"))
		if patch == "" && plus+minus > 0 {
			return "", "GitHub withholds the patch of " + name
		}
		from, to := "a/"+old, "b/"+name
		b.WriteString("diff --git " + from + " " + to + "\n")
		switch text(field(f, "status")) {
		case "added":
			from = "/dev/null"
			b.WriteString("new file mode 100644\n")
		case "removed":
			to = "/dev/null"
			b.WriteString("deleted file mode 100644\n")
		}
		if patch == "" {
			continue // binary, a pure rename or a mode change
		}
		b.WriteString("--- " + from + "\n+++ " + to + "\n" + patch)
		if !strings.HasSuffix(patch, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), ""
}

func (r *run) prHead() error {
	n := r.arg(0)
	member, what := "head.sha", "head SHA for"
	if r.verb == "pr-head-ref" {
		member, what = "head.ref", "the head branch of"
	}
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (." + member + ")")
		return nil
	}
	var value string
	if res := r.get(r.pullPath(n)); res.ok {
		v, _ := decodeJSON(res.body)
		value = text(field(v, member))
	}
	if value == "" {
		return r.fail(1, "could not resolve %s PR #%s", what, n)
	}
	r.println(value)
	return nil
}

func (r *run) prMergeCommit() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (.merge_commit_sha)")
		return nil
	}
	sha := ""
	if res := r.get(r.pullPath(n)); res.ok {
		if v, _ := decodeJSON(res.body); truthy(field(v, "merged_at")) {
			sha = text(field(v, "merge_commit_sha"))
		}
	}
	if sha == "" {
		return r.fail(1, "could not resolve the merge commit of PR #%s", n)
	}
	r.println(sha)
	return nil
}

func (r *run) prState() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (.state, .merged_at, .labels)")
		return nil
	}
	res := r.get(r.pullPath(n))
	if !res.ok {
		return exit(1)
	}
	d, _ := decodeJSON(res.body)
	state := text(field(d, "state"))
	if truthy(field(d, "merged_at")) {
		state = "merged"
	}
	lines, readable := []string{state}, state == "open" || state == "closed" || state == "merged"
	if r.arg(1) == "--labels" {
		labels := field(d, "labels")
		readable = readable && isList(labels)
		lines = append(lines, labelNames(labels)...)
	}
	if !readable {
		return r.fail(1, "PR #%s has no readable state", n)
	}
	for _, line := range lines {
		r.println(line)
	}
	return nil
}

func (r *run) prMergeable() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (.mergeable)")
		return nil
	}
	// GitHub computes the answer on demand; null means not yet.
	for attempt := 0; ; attempt++ {
		if res := r.get(r.pullPath(n)); res.ok {
			v, _ := decodeJSON(res.body)
			switch field(v, "mergeable") {
			case true:
				r.println("MERGEABLE")
				return nil
			case false:
				r.println("CONFLICTING")
				return exit(1)
			}
		}
		if attempt == 4 || r.sleep(2) != nil {
			r.println("UNKNOWN")
			return exit(2)
		}
	}
}

func (r *run) prIsDraft() error {
	n := r.arg(0)
	if !allDigits(n) {
		return r.fail(2, "PR id must be numeric (got '%s') -- unverified", n)
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (.draft)")
		return nil
	}
	res := r.get(r.pullPath(n))
	if !res.ok {
		return r.fail(2, "could not fetch PR #%s -- unverified", n)
	}
	v, _ := decodeJSON(res.body)
	switch field(v, "draft") {
	case true:
		r.println("draft")
		return nil
	case false:
		r.println("ready")
		return exit(1)
	}
	return r.fail(2, "PR #%s response has no boolean 'draft' -- unverified", n)
}

// draftGate lets only the exact answers of a verb through that a gate reads.
// Whatever else happened, a missing token included, is status 2.
func (r *run) draftGate(call func() error) error {
	out, err := r.captureOut(call)
	code, answer := codeOf(err), strings.TrimRight(out, "\n")
	good := code == 0 && !r.dry
	switch r.verb {
	case "pr-is-draft":
		good = good && answer == "draft" || !r.dry && code == 1 && answer == "ready"
	case "pr-closes-issue":
		good = good && (answer == "closes" || answer == "part-of")
	case "pr-ci-runs":
		good = good && allDigits(answer)
	default:
		good = code == 0
	}
	if good {
		if answer != "" {
			r.println(answer)
		}
		return exit(code)
	}
	if r.dry && answer != "" {
		r.warnf("%s", answer)
	}
	return exit(2)
}

func (r *run) prClosesIssue() error {
	n, issue := r.arg(0), r.arg(1)
	if !allDigits(n) || !allDigits(issue) {
		return r.fail(2, "PR and issue ids must be numeric (got '%s' '%s') -- unverified", n, issue)
	}
	if r.dry {
		r.println("[dry-run] pr-closes-issue " + n + " " + issue + ": GET " + r.pullPath(n) + " (.body, closing keyword)")
		return nil
	}
	pull := r.quietPull(n)
	body := pull.get("body")
	if _, isText := body.(string); pull == nil || body != nil && !isText {
		return r.fail(2, "could not read PR #%s -- unverified", n)
	}
	closes, ok := closesIssue(text(body), issue, r.repository(), r.a.web)
	if !ok {
		return r.fail(2, "could not scan the PR body for a closing keyword -- unverified")
	}
	if closes {
		r.println("closes")
	} else {
		r.println("part-of")
	}
	return nil
}

// checkClosingKeyword blocks a pull request that closes an issue while others for
// that issue are open. A read that fails is a marker and status 0: the merge gate
// reads the marker as a wait.
func (r *run) checkClosingKeyword() error {
	const maxPages = 100
	ref, issue := r.arg(0), r.arg(1)
	if ref == "" {
		return r.fail(1, "missing PR ref")
	}
	if issue == "" {
		return r.fail(1, "missing issue number")
	}
	list := r.api + "/pulls?state=open&per_page=100"
	if r.dry {
		r.println("[dry-run] check-closing-keyword " + ref + " " + issue + ": GET " + r.pullPath(ref) + " (body, closing keyword), then GET " + list + " (siblings)")
		return nil
	}
	n := ""
	r.capture(func() { n = r.pullNumber(ref) })
	unverified := func(pr, reason string) error {
		r.println("talos:closing-keyword-unverified pr=" + pr + " issue=" + issue + " reason=" + reason)
		return nil
	}
	var pull *object
	if n != "" {
		pull = r.quietPull(n)
	}
	if pull == nil {
		r.complain("could not fetch PR '%s' — skipping check", ref)
		return unverified(ref, "pr-fetch-failed")
	}
	repo := r.repository()
	closes, ok := closesIssue(text(pull.get("body")), issue, repo, r.a.web)
	sibling, branch := siblingPattern(issue, repo, r.a.web), branchPattern(regexp.QuoteMeta(issue))
	if !ok || sibling == nil || branch == nil {
		r.complain("could not scan the PR body for a closing keyword — skipping check")
		return unverified(n, "keyword-scan-failed")
	}
	if !closes {
		return nil
	}
	got, ok := r.pages(list, listing{max: maxPages, noun: "PRs"})
	capped := false
	if ok && len(got.items) == maxPages*100 {
		// Exactly full: one probe past the cap says whether anything is missing.
		res := r.get(list + "&page=" + strconv.Itoa(maxPages+1))
		v, err := decodeJSON(res.body)
		ok = res.ok && err == nil && isList(v)
		capped = len(listOf(v)) > 0
	}
	if !ok {
		r.complain("could not fetch open PR list — skipping sibling check")
		return unverified(n, "sibling-fetch-failed")
	}
	var siblings []string
	for _, p := range got.items {
		id, _ := intOf(field(p, "number"))
		number := strconv.FormatInt(id, 10)
		if number == n {
			continue
		}
		if branch.MatchString(text(field(p, "head.ref"))) || sibling.MatchString(text(field(p, "title"))+" "+text(field(p, "body"))) {
			siblings = append(siblings, number)
		}
	}
	if len(siblings) > 0 {
		return r.fail(1, "PR #%s carries 'Closes #%s' but open sibling PR(s) still reference the same issue: #%s — merge the siblings first, or change this PR body to 'Part of #%s'",
			n, issue, strings.Replace(strings.Join(siblings, ","), ",", " #", 1), issue)
	}
	if capped {
		r.complain("the open-PR list hit its cap, so a sibling of #%s may be missing -- check the open PRs by hand before merging", issue)
		return unverified(n, "siblings-capped")
	}
	return nil
}

// ── pull requests: writes ───────────────────────────────────────────────────

var pullURL = regexp.MustCompile(`/pull/([0-9]+)$`)

func (r *run) createPR() error {
	branch, title, base := r.arg(0), r.arg(1), r.a.base
	if r.dry {
		if base == "" {
			base = "<default branch>"
		}
		r.printf("[dry-run] POST %s/pulls head=%s base=%s title=%s draft=%t\n", r.api, branch, base, title, r.draft)
		return nil
	}
	if r.file == nil {
		return r.fail(1, "cannot read '%s'", r.arg(2))
	}
	if base == "" {
		if res := r.get(r.api); res.ok {
			v, _ := decodeJSON(res.body)
			base = text(field(v, "default_branch"))
		}
		if base == "" {
			return r.fail(1, "could not resolve the default branch")
		}
	}
	res := r.write(http.MethodPost, r.api+"/pulls",
		newObject("title", title, "head", branch, "base", base, "draft", r.draft, "body", r.fileBody()))
	if !res.ok {
		return exit(1)
	}
	v, _ := decodeJSON(res.body)
	link, n := text(field(v, "html_url")), ""
	if id, ok := intOf(field(v, "number")); ok {
		n = strconv.FormatInt(id, 10)
	} else if m := pullURL.FindStringSubmatch(link); m != nil {
		n = m[1]
	}
	if link == "" || n == "" {
		return r.fail(1, "the API answer carries no PR number or URL")
	}
	r.println("PR #" + n + " " + link)
	r.quietly(func() { r.assignPR(n) })
	return nil
}

func (r *run) editPRBody() error {
	n := r.arg(0)
	if r.dry {
		r.println("[dry-run] PATCH " + r.pullPath(n) + " (body on stdin)")
		return nil
	}
	if !r.write(http.MethodPatch, r.pullPath(n), newObject("body", r.arg(1))).ok {
		return exit(1)
	}
	r.println("edited pr=" + n + " body")
	return nil
}

func (r *run) approvePR() error {
	n, body := r.arg(0), r.arg(1)
	if body == "" {
		body = "approved"
	}
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] POST " + r.pullPath(n) + "/reviews event=APPROVE body=" + body)
		return nil
	}
	if !r.write(http.MethodPost, r.pullPath(n)+"/reviews", newObject("body", body, "event", "APPROVE")).ok {
		return exit(1)
	}
	r.println("Approved PR #" + n)
	return nil
}

// setDraft is ready-pr and draft-pr. Only a GraphQL mutation can change the draft
// state; a gateway that refuses GraphQL serves the change on a route of its own.
func (r *run) setDraft() error {
	n := r.arg(0)
	mutation, said, route := "markPullRequestReadyForReview", "is ready for review", "ready_for_review"
	if r.verb == "draft-pr" {
		mutation, said, route = "convertPullRequestToDraft", "is a draft again", "convert_to_draft"
	}
	if !allDigits(n) {
		return r.fail(1, "PR id must be numeric (got '%s')", n)
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (node id); POST graphql " + mutation)
		return nil
	}
	node := ""
	if res := r.get(r.pullPath(n)); res.ok {
		v, _ := decodeJSON(res.body)
		node = text(field(v, "node_id"))
	}
	if node == "" {
		return r.fail(1, "could not read PR #%s", n)
	}
	request := newObject("query", "mutation($id: ID!) { "+mutation+"(input: {pullRequestId: $id}) { pullRequest { isDraft } } }",
		"variables", newObject("id", node))
	res := r.send(query{method: http.MethodPost, path: "graphql", payload: []byte(dumps(request)), quiet403: true})
	switch {
	case res.ok:
		v, err := decodeJSON(res.body)
		if err != nil || truthy(field(v, "errors")) || !truthy(field(v, "data")) {
			return r.fail(1, "GitHub refused the change for PR #%s", n)
		}
	case res.status == http.StatusForbidden && !res.limited:
		if !r.write(http.MethodPost, r.pullPath(n)+"/ccr/"+route, newObject()).ok {
			return r.fail(1, "GitHub refused the change for PR #%s", n)
		}
	default:
		return exit(1)
	}
	r.println("PR #" + n + " " + said)
	return nil
}

// updateBranch merges the base into the head on the server, only while the head
// is the one that was read.
func (r *run) updateBranch() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	at := r.pullPath(n) + "/update-branch"
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (head SHA); PUT " + at + " expected_head_sha=<sha>")
		return nil
	}
	sha := text(field(r.quietPull(n), "head.sha"))
	if sha == "" {
		return r.fail(1, "could not resolve head SHA for PR #%s", n)
	}
	ok := false
	said := r.capture(func() { ok = r.write(http.MethodPut, at, newObject("expected_head_sha", sha)).ok })
	if !ok {
		if r.s.unknown {
			r.stderr.WriteString(said)
			return exit(1)
		}
		return r.fail(1, "GitHub refused the branch update for PR #%s (head moved, or conflicts unresolved server-side)", n)
	}
	r.println("update-branch: PR #" + n + " branch updated with its base")
	return nil
}

const queueQuery = `query($owner: String!, $name: String!, $branch: String!, $id: ID!) { repository(owner: $owner, name: $name) { mergeQueue(branch: $branch) { id } } node(id: $id) { ... on PullRequest { isInMergeQueue } } }`
const queueMutation = `mutation($id: ID!, $sha: GitObjectID!) { enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $sha}) { mergeQueueEntry { id } } }`

// enqueuePR puts a pull request into the merge queue of its base. It never merges.
func (r *run) enqueuePR() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		pin := ""
		if r.sha != "" {
			pin = "=" + r.sha
		}
		r.println("[dry-run] GET " + r.pullPath(n) + " (node id, head sha, base); POST graphql mergeQueue(branch: <base>) and isInMergeQueue; " +
			"POST graphql enqueuePullRequest(pullRequestId, expectedHeadOid" + pin + ") unless the base has no queue or the PR is in it")
		return nil
	}
	var pull any
	if res := r.get(r.pullPath(n)); res.ok {
		pull, _ = decodeJSON(res.body)
	}
	node, sha := text(field(pull, "node_id")), text(field(pull, "head.sha"))
	base := text(field(pull, "base.ref"))
	owner, name, named := strings.Cut(text(field(pull, "base.repo.full_name")), "/")
	if node == "" || sha == "" || base == "" || !named {
		return r.fail(1, "could not read PR #%s (node id, head sha, base)", n)
	}
	// A push after this read is refused by GitHub, by expectedHeadOid.
	if r.sha != "" && sha != r.sha {
		return r.fail(1, "PR #%s head moved from %s to %s; nothing queued", n, r.sha, sha)
	}
	res := r.write(http.MethodPost, "graphql", newObject("query", queueQuery,
		"variables", newObject("owner", owner, "name", name, "branch", base, "id", node)))
	if !res.ok {
		return r.fail(1, "could not read the merge queue of '%s' for PR #%s", base, n)
	}
	v, err := decodeJSON(res.body)
	repo, hasRepo := field(v, "data.repository").(*object)
	item, hasItem := field(v, "data.node").(*object)
	if err != nil || truthy(field(v, "errors")) || !hasRepo || !hasItem {
		return r.fail(1, "GitHub refused the merge-queue read for PR #%s", n)
	}
	if repo.get("mergeQueue") == nil {
		return r.fail(3, "base branch '%s' has no merge queue", base)
	}
	if item.get("isInMergeQueue") == true {
		r.println("PR #" + n + " already queued")
		return nil
	}
	res = r.write(http.MethodPost, "graphql", newObject("query", queueMutation, "variables", newObject("id", node, "sha", sha)))
	if !res.ok {
		return r.fail(1, "could not enqueue PR #%s", n)
	}
	v, err = decodeJSON(res.body)
	if err != nil || truthy(field(v, "errors")) || !truthy(field(v, "data.enqueuePullRequest.mergeQueueEntry")) {
		return r.fail(1, "GitHub refused to enqueue PR #%s", n)
	}
	r.println("Queued PR #" + n)
	return nil
}

// ── merge ───────────────────────────────────────────────────────────────────

var guardNames = []string{"TALOS_MERGE_ISSUE", "TALOS_MERGE_PR_LABELS", "TALOS_MERGE_ISSUE_LABELS", "TALOS_MERGE_BASE_SHA", "TALOS_MERGE_TREE"}

// prepareGuard turns merge-pr into a guarded merge when any part of a landing
// snapshot is set. A partial snapshot never falls back to an unguarded merge.
func (r *run) prepareGuard() error {
	set := map[string]bool{}
	for _, name := range guardNames {
		if _, ok := r.a.env[name]; ok {
			set[name], r.guarded = true, true
		}
	}
	if !r.guarded {
		return nil
	}
	base, tree := r.env("TALOS_MERGE_BASE_SHA"), r.env("TALOS_MERGE_TREE")
	if r.sha == "" || !positiveNumber.MatchString(r.arg(0)) || !positiveNumber.MatchString(r.env("TALOS_MERGE_ISSUE")) ||
		!set["TALOS_MERGE_PR_LABELS"] || !set["TALOS_MERGE_ISSUE_LABELS"] ||
		base+tree != "" && !(shaPattern.MatchString(base) && shaPattern.MatchString(tree)) {
		return r.fail(5, "invalid landing snapshot; nothing merged")
	}
	return nil
}

// sameLabels compares the labels of an item with a saved set, one name a line.
func sameLabels(v any, saved string) bool {
	labels, ok := field(v, "labels").([]any)
	if !ok {
		return false // a missing field is not an empty set
	}
	names := []string{}
	for _, label := range labels {
		name := text(field(label, "name"))
		if name == "" || strings.ContainsAny(name, "\x00\r\n") || name == "pipeline:blocked" || name == needsOwnerLabel {
			return false
		}
		names = append(names, name)
	}
	want := []string{}
	if saved != "" {
		want = strings.Split(saved, "\n")
	}
	slices.Sort(names)
	slices.Sort(want)
	return slices.Equal(names, want)
}

// landable compares the pull request and its issue, read just now, with the
// snapshot that the gates approved, and the base branch's live tip with the
// expected base. The pull request's base.sha is not that tip: GitHub records it
// when the pull request changes and does not move it when the branch advances.
func (r *run) landable(n string, pull any) bool {
	res := r.get(r.api + "/issues/" + r.env("TALOS_MERGE_ISSUE"))
	if !res.ok {
		return false
	}
	issue, _ := decodeJSON(res.body)
	tracked, isObject := issue.(*object)
	number, okNumber := intOf(field(pull, "number"))
	issueNumber, okIssue := intOf(field(issue, "number"))
	if !isObject || !okNumber || !okIssue ||
		strconv.FormatInt(number, 10) != n || strconv.FormatInt(issueNumber, 10) != r.env("TALOS_MERGE_ISSUE") ||
		text(field(pull, "state")) != "open" || text(tracked.get("state")) != "open" || tracked.has("pull_request") ||
		truthy(field(pull, "draft")) ||
		text(field(pull, "head.sha")) != r.sha || text(field(pull, "base.ref")) != r.baseBranch() ||
		!sameLabels(pull, r.env("TALOS_MERGE_PR_LABELS")) || !sameLabels(issue, r.env("TALOS_MERGE_ISSUE_LABELS")) {
		r.complain("stale or unreadable landing snapshot; nothing merged")
		return false
	}
	base := r.env("TALOS_MERGE_BASE_SHA")
	if base == "" {
		return true
	}
	// An unreadable tip is no evidence either way, and is refused as such.
	tip, status := r.branchTip(r.baseBranch())
	switch {
	case tip == "":
		r.refuse(5, "base-unverified", status, "")
	case tip != base:
		r.refuse(5, "base-moved", status, "")
	default:
		return true
	}
	return false
}

// branchTip reads the commit a branch of this repository points at now, "" when
// the answer is not exactly that branch's commit. What GitHub said is not passed on.
func (r *run) branchTip(branch string) (string, int) {
	if branch == "" {
		return "", 0
	}
	var res reply
	r.capture(func() { res = r.get(r.api + "/git/ref/heads/" + escape(branch, "/")) })
	if !res.ok {
		return "", res.status
	}
	v, err := decodeJSON(res.body)
	ref, isObject := v.(*object)
	sha := text(field(v, "object.sha"))
	if err != nil || !isObject || text(ref.get("ref")) != "refs/heads/"+branch ||
		text(field(v, "object.type")) != "commit" || !shaPattern.MatchString(sha) {
		return "", res.status
	}
	return sha, res.status
}

// refusedMerge lists the statuses that prove a merge did not happen.
var refusedMerge = []int{400, 401, 403, 404, 405, 406, 409, 410, 412, 413, 415, 422, 423, 428, 429, 451}

// mergePR merges. With --sha GitHub refuses the merge once the head is another
// commit. A guarded merge is sent at most once and its status says what is known:
// 5 nothing was merged, 1 not known, 6 merged but the result is not as expected,
// 8 GitHub holds the merge until its rules are met, 9 a person has to merge.
// It is sent only where GitHub's own rules already let anyone merge (mergeGate).
func (r *run) mergePR() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	method := "merge"
	if m := r.cfg("merge.method"); m == "squash" || m == "rebase" {
		method = m
	}
	body, pin := newObject("merge_method", method), ""
	if r.sha != "" {
		body.set("sha", r.sha)
		pin = " sha=" + r.sha
	}
	at := r.pullPath(n) + "/merge"
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + "; PUT " + at + " merge_method=" + method + pin + "; DELETE the head branch ref")
		return nil
	}
	res := r.get(r.pullPath(n))
	if !res.ok {
		return exit(r.setupStatus())
	}
	pull, _ := decodeJSON(res.body)
	if r.guarded && !r.landable(n, pull) {
		return exit(5)
	}
	if r.guarded {
		var err error
		if pull, err = r.mergeGate(n, method, pull, res.status, r.env("TALOS_MERGE_TREE") != ""); err != nil {
			return err
		}
	}
	res = r.write(http.MethodPut, at, body)
	if !res.ok {
		return r.mergeFailure(res, r.setupStatus())
	}
	if r.guarded {
		answer, _ := decodeJSON(res.body)
		o, isObject := answer.(*object)
		switch merged := o.get("merged"); {
		case merged == true:
		case merged == false:
			said := r.said(res.body)
			return r.refuse(5, refusalReason(res.status, said), res.status, said)
		default:
			r.s.unknown = true
			if !isObject || !o.has("merged") {
				r.complain("unreadable merge response")
			}
			return exit(1)
		}
	}
	// The branch of a fork is not ours to delete.
	ref, repo := text(field(pull, "head.ref")), text(field(pull, "head.repo.full_name"))
	if ref != "" && repo != "" && repo == text(field(pull, "base.repo.full_name")) {
		unknown := r.s.unknown
		gone := r.send(query{method: http.MethodDelete, path: r.api + "/git/refs/heads/" + escape(ref, "/"), quiet403: true})
		if !gone.ok {
			r.complain("PR #%s merged, but its branch '%s' could not be deleted", n, ref)
			r.s.unknown = unknown // the merge itself is known
		}
	}
	r.println("Merged PR #" + n)
	if tree := r.env("TALOS_MERGE_TREE"); r.guarded && tree != "" {
		// The merge happened: from here on nothing may read as a retryable failure.
		r.limited = 0
		if !r.landed(n, tree) {
			r.warnf("pipeline-landing: merged tree or target could not be verified; do not repeat the merge")
			return exit(6)
		}
	}
	return nil
}

// landed checks that the merge commit is on the base branch of the remote and
// holds exactly the tree that was tested.
func (r *run) landed(n, tree string) bool {
	base := r.baseBranch()
	if out, stderr, code := r.gitOutput("check-ref-format", "refs/heads/"+base); code != 0 {
		r.say(out, stderr)
		return false
	}
	sha, stderr, code := r.ask("pr-merge-commit", n)
	r.stderr.WriteString(stderr)
	if sha = strings.TrimRight(sha, "\n"); code != 0 || !shaPattern.MatchString(sha) {
		return false
	}
	tip := "refs/remotes/origin/" + base
	if out, stderr, code := r.gitOutput("fetch", "-q", "--no-tags", "origin", "+refs/heads/"+base+":"+tip); code != 0 {
		r.say(out, stderr)
		return false
	}
	if _, code := r.git("--no-replace-objects", "merge-base", "--is-ancestor", sha, tip); code != 0 {
		return false
	}
	actual, code := r.git("--no-replace-objects", "rev-parse", "--verify", sha+"^{tree}")
	return code == 0 && actual == tree
}

// say passes on what git wrote, as diagnostics.
func (r *run) say(parts ...string) {
	for _, part := range parts {
		if part != "" {
			r.warnf("%s", part)
		}
	}
}

// ── checks ──────────────────────────────────────────────────────────────────

type table struct {
	rows  []check
	whole bool // both answers listed as many well-formed entries as they count
}

func wholeList(items []any, total any, members ...string) bool {
	n, ok := intOf(total)
	if !ok || n != int64(len(items)) {
		return false
	}
	for _, item := range items {
		for _, member := range members {
			if text(field(item, member)) == "" {
				return false
			}
		}
	}
	return true
}

func hasRow(rows []check, name string, states ...string) bool {
	return slices.ContainsFunc(rows, func(c check) bool {
		return c.name == name && (len(states) == 0 || slices.Contains(states, c.state))
	})
}

// checksOf reads the check runs of a commit and its commit statuses. With
// required names the statuses are read only when a name has no check run, and the
// workflow runs only when a required check is cancelled or skipped.
func (r *run) checksOf(sha string, required []string) (table, bool) {
	runs, ok := r.pages(r.api+"/commits/"+sha+"/check-runs?per_page=100", listing{noun: "check runs", key: "check_runs"})
	if !ok {
		return table{}, false
	}
	t := table{rows: checkRows(runs.items, nil, nil)}
	var statuses []any
	if len(required) == 0 || slices.ContainsFunc(required, func(name string) bool { return !hasRow(t.rows, name) }) {
		res := r.get(r.api + "/commits/" + sha + "/status")
		if !res.ok {
			return table{}, false
		}
		v, _ := decodeJSON(res.body)
		statuses = listOf(field(v, "statuses"))
		t.rows = checkRows(runs.items, statuses, nil)
		t.whole = wholeList(runs.items, runs.total, "name", "status") && isList(field(v, "statuses")) &&
			wholeList(statuses, field(v, "total_count"), "context", "state")
	}
	if slices.ContainsFunc(required, func(name string) bool { return hasRow(t.rows, name, "cancel", "skipping") }) {
		flows, ok := r.workflowRuns("head_sha=" + sha)
		if !ok {
			return table{}, false
		}
		t.rows = checkRows(runs.items, statuses, flows.items)
	}
	return t, true
}

func (r *run) workflowRuns(filter string) (listed, bool) {
	return r.pages(r.api+"/actions/runs?"+filter+"&per_page=100", listing{noun: "workflow runs", key: "workflow_runs"})
}

// idle reports whether nothing on a commit can still start a check: no check is
// pending and every workflow run, all of them listed, is completed.
func (r *run) idle(sha string, rows []check) bool {
	if slices.ContainsFunc(rows, func(c check) bool { return c.state == "pending" }) {
		return false
	}
	var flows listed
	ok := false
	r.capture(func() { flows, ok = r.workflowRuns("head_sha=" + sha) })
	return ok && wholeList(flows.items, flows.total) &&
		!slices.ContainsFunc(flows.items, func(w any) bool { return text(field(w, "status")) != "completed" })
}

func (r *run) prChecks() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + "; GET " + r.api + "/commits/<sha>/check-runs; GET " + r.api + "/commits/<sha>/status")
		return nil
	}
	sha := r.headSHA(n)
	if sha == "" {
		return exit(1)
	}
	t, ok := r.checksOf(sha, nil)
	if !ok {
		return exit(1)
	}
	status := 0
	for _, c := range t.rows {
		r.println(c.row())
		switch {
		case c.state == "fail" || c.state == "cancel":
			status = 1
		case c.state == "pending" && status == 0:
			status = 8
		}
	}
	return exit(status)
}

// headSHA is the head commit of a pull request, "" when it cannot be read.
func (r *run) headSHA(n string) string {
	res := r.get(r.pullPath(n))
	if !res.ok {
		return ""
	}
	v, _ := decodeJSON(res.body)
	return text(field(v, "head.sha"))
}

// prChecksRequired judges merge.required_checks alone. A read that fails, like a
// check that is not there yet, is pending: it is never a pass.
func (r *run) prChecksRequired() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + "; GET " + r.api + "/commits/<sha>/check-runs; evaluate against merge.required_checks")
		return nil
	}
	required := itemLines(r.cfg("merge.required_checks"))
	if len(required) == 0 {
		return exit(r.judge(required, nil))
	}
	sha := r.headSHA(n)
	var t table
	ok := false
	if sha != "" {
		t, ok = r.checksOf(sha, required)
	}
	if !ok {
		r.warnf("pr-checks-required: unread: could not read the checks of PR #%s", n)
	}
	status := r.judge(required, t.rows)
	if status != 2 || !t.whole {
		return exit(status)
	}
	var absent []string
	for _, name := range required {
		if !hasRow(t.rows, name) {
			absent = append(absent, name)
		}
	}
	// "missing" is said only when whole answers prove that no run is to come.
	if len(absent) > 0 && commitPattern.MatchString(sha) && r.idle(sha, t.rows) {
		r.warnf("pr-checks-required: missing: head=%s %s", sha, strings.Join(absent, ", "))
	}
	return exit(status)
}

var commitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// WaitForLocalChecks applies the GitHub wait budget and stop-file policy
// when CI is local. The caller fences each poll with two fresh head reads.
func WaitForLocalChecks(ctx context.Context, dir string, env, args []string, read func([]string) ([]byte, error)) ([]byte, error) {
	a, err := New(Options{Dir: dir, Env: env})
	if err != nil {
		return nil, err
	}
	s := session{a: a, ctx: ctx}
	r := s.start("pr-checks-required", args)
	var out []byte
	var verdict error
	err = r.waitForChecks(func() error {
		pos := r.args
		if r.dry {
			pos = append(slices.Clip(pos), "--dry-run")
		}
		out, verdict = read(pos)
		var status interface{ ExitCode() int }
		if errors.As(verdict, &status) {
			if status.ExitCode() == 7 {
				_, reset, _ := strings.Cut(verdict.Error(), "rate-limited reset=")
				r.limited, _ = strconv.ParseInt(strings.TrimSpace(reset), 10, 64)
			}
			return exit(status.ExitCode())
		}
		return verdict
	})
	if r.stderr.Len() > 0 {
		return nil, &commandError{code: codeOf(err), message: strings.TrimSpace(r.stderr.String())}
	}
	if codeOf(err) == 2 && r.limited > 0 {
		return nil, &commandError{code: 2, message: "pr-checks-required: stopped"}
	}
	return out, verdict
}

// waitForChecks adds --wait to pr-checks-required: it polls until the checks are
// decided or the time is up, and waits out a rate limit within that time.
func (r *run) waitForChecks(call func() error) error {
	kept, budget := []string{}, int64(-1)
	for i := 0; i < len(r.args); i++ {
		if r.args[i] != "--wait" {
			kept = append(kept, r.args[i])
			continue
		}
		i++
		value, err := strconv.ParseInt(r.arg(i), 10, 64)
		if err != nil || !allDigits(r.arg(i)) || len(r.arg(i)) > 4 || value > 3600 {
			r.complain("--wait needs <seconds>, digits, at most 3600")
			r.warnf("Usage: talos vcs pr-checks-required <n> [--wait <seconds>]")
			return exit(2)
		}
		budget = value
	}
	if budget < 0 {
		return call()
	}
	r.args = kept
	if r.dry {
		return call()
	}
	start, slept := time.Now(), int64(0)
	for polls := 0; ; polls++ {
		r.limited = 0
		err := call()
		if r.limited == 0 && codeOf(err) != 2 {
			return err
		}
		gone := max(int64(time.Since(start)/time.Second), slept)
		if r.sleepScale() == 0 {
			gone = slept
		}
		left := budget - gone
		if left <= 0 {
			return err
		}
		step := int64(120)
		switch {
		case r.limited > 0:
			step = max(r.limited-time.Now().Unix(), 1)
		case polls == 0:
			step = 30
		case polls == 1:
			step = 60
		}
		step = min(step, left)
		if r.stopRequested() {
			return exit(2)
		}
		if r.sleep(float64(step)) != nil {
			return err
		}
		slept += step
		if r.stopRequested() {
			return exit(2)
		}
	}
}

// stopRequested reports a request to end the wait: the stop file of the lane, or
// that of the run when it was written after the run began.
func (r *run) stopRequested() bool {
	if name := r.env("TALOS_LANE_STOP"); name != "" {
		if info, err := os.Stat(r.path(name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	name, since := r.env("TALOS_STOP_FILE"), r.env("TALOS_STOP_SINCE")
	if name == "" {
		return false
	}
	if _, err := os.Stat(r.path(name)); err != nil {
		return false
	}
	if since == "" {
		return true
	}
	data, _ := os.ReadFile(r.path(name))
	line, _, _ := strings.Cut(string(data), "\n")
	at, errAt := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
	from, errFrom := strconv.ParseInt(since, 10, 64)
	return errAt == nil && errFrom == nil && at > from
}

// judgedRef is added to a verdict of refChecksRequired, so that a failure to
// start can never be read as one.
const judgedRef = 10

var refCharacters = regexp.MustCompile(`^[0-9A-Za-z._/-]+$`)

func validRef(ref string) bool {
	return refCharacters.MatchString(ref) && !strings.HasPrefix(ref, "-") && !strings.Contains(ref, "..")
}

func (r *run) refGate(call func() error) error {
	switch {
	case len(r.args) != 1:
		return r.fail(3, "usage: ref-checks-required <sha|branch>")
	case !validRef(r.args[0]):
		return r.fail(3, "not a sha or a valid branch name")
	case r.cfg("merge.required_checks") == "":
		return r.fail(3, "merge.required_checks is empty: nothing to judge")
	}
	out, err := r.captureOut(call)
	code := codeOf(err)
	switch {
	case r.dry && code == 0:
		r.stdout.WriteString(out)
		return nil
	case code >= judgedRef && code <= judgedRef+2:
		r.stdout.WriteString(out)
		return exit(code - judgedRef)
	case code == 3:
		return err
	}
	return r.fail(3, "the github provider could not run (exit %d): nothing judged", code)
}

func (r *run) refChecksRequired() error {
	ref := r.arg(0)
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/commits/<ref>; GET " + r.api + "/commits/<sha>/check-runs; evaluate against merge.required_checks")
		return nil
	}
	res := r.get(r.api + "/commits/" + escape(ref, ""))
	if !res.ok {
		return r.fail(3, "could not resolve %s", ref)
	}
	v, err := decodeJSON(res.body)
	if err != nil {
		return r.fail(3, "could not parse the commit of %s", ref)
	}
	sha := text(field(v, "sha"))
	if !shaPattern.MatchString(sha) {
		return r.fail(3, "could not parse the commit of %s (no sha)", ref)
	}
	required := itemLines(r.cfg("merge.required_checks"))
	t, ok := r.checksOf(sha, required)
	if !ok {
		return r.fail(3, "could not read the checks of %s", sha)
	}
	for _, c := range t.rows {
		if slices.Contains(required, c.name) {
			r.println(c.row())
		}
	}
	return exit(judgedRef + r.judge(required, t.rows))
}

// ── workflow runs ───────────────────────────────────────────────────────────

// prRuns counts the pull_request workflow runs that executed for a pull request.
// A listing that is short, or a run that names no pull request, is no count.
func (r *run) prRuns() error {
	n := r.arg(0)
	if !allDigits(n) {
		return r.fail(2, "PR id must be numeric (got '%s') -- unverified", n)
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (head branch); GET " + r.api + "/actions/runs?event=pull_request&branch=<head>&per_page=100 (paginated)")
		return nil
	}
	res := r.get(r.pullPath(n))
	if !res.ok {
		return r.fail(2, "could not fetch PR #%s -- unverified", n)
	}
	v, _ := decodeJSON(res.body)
	branch := text(field(v, "head.ref"))
	if branch == "" {
		return r.fail(2, "PR #%s has no head branch -- unverified", n)
	}
	got, ok := r.workflowRuns("event=pull_request&branch=" + escape(branch, ""))
	if !ok {
		return r.fail(2, "could not list workflow runs for PR #%s -- unverified", n)
	}
	total, counted := intOf(got.total)
	readable := counted && total >= 0 && total < 1000 && total == int64(len(got.items))
	count := 0
	for _, w := range got.items {
		pulls := listOf(field(w, "pull_requests"))
		mine := false
		for _, p := range pulls {
			id, ok := intOf(field(p, "number"))
			readable = readable && ok
			mine = mine || strconv.FormatInt(id, 10) == strings.TrimLeft(n, "0")
		}
		readable = readable && len(pulls) > 0
		if mine && text(field(w, "conclusion")) != "skipped" {
			count++
		}
	}
	if !readable {
		return r.fail(2, "workflow runs for PR #%s are malformed, truncated, cannot be attributed to a PR, or are at GitHub's 1000-result cap -- unverified", n)
	}
	r.println(strconv.Itoa(count))
	return nil
}

// rerunCI re-runs the failed jobs of the newest run of each workflow. An older run
// is never re-run: a concurrency group would cancel the current one for it.
func (r *run) rerunCI() error {
	n, sha := r.arg(0), r.sha
	what := "PR #" + n
	if sha != "" {
		if n != "" {
			return r.fail(1, "--sha takes no PR number")
		}
		what = "commit " + sha
		if r.dry {
			r.println("[dry-run] GET " + r.api + "/actions/runs?head_sha=" + sha + "; POST " + r.api + "/actions/runs/<id>/rerun-failed-jobs for each failed run")
			return nil
		}
	} else {
		if err := r.number("PR", n); err != nil {
			return err
		}
		if r.dry {
			r.println("[dry-run] GET " + r.pullPath(n) + " (head SHA); GET " + r.api + "/actions/runs?head_sha=<sha>; POST " + r.api + "/actions/runs/<id>/rerun-failed-jobs for each failed run")
			return nil
		}
		if sha = r.headSHA(n); sha == "" {
			r.warnf("pipeline-vcs: could not resolve head SHA for PR #%s", n)
			return exit(1)
		}
	}
	got, ok := r.workflowRuns("head_sha=" + sha)
	if !ok {
		return exit(1)
	}
	type flow struct {
		number, id int64
		run        any
	}
	newest := map[string]flow{}
	for _, w := range got.items {
		id, ok := intOf(field(w, "id"))
		if !ok {
			return r.fail(1, "unreadable workflow run list")
		}
		number, _ := intOf(field(w, "run_number"))
		key := "run " + strconv.FormatInt(id, 10)
		if workflow := field(w, "workflow_id"); workflow != nil {
			key = "workflow " + dumps(workflow)
		}
		if old, seen := newest[key]; !seen || number > old.number || number == old.number && id > old.id {
			newest[key] = flow{number, id, w}
		}
	}
	flows := []flow{}
	for _, f := range newest {
		flows = append(flows, f)
	}
	sort.Slice(flows, func(i, j int) bool {
		if flows[i].number != flows[j].number {
			return flows[i].number < flows[j].number
		}
		return flows[i].id < flows[j].id
	})
	var failed []int64
	running := false
	for _, f := range flows {
		switch text(field(f.run, "conclusion")) {
		case "failure", "timed_out", "cancelled":
			failed = append(failed, f.id)
		case "":
			running = running || text(field(f.run, "status")) != "completed"
		}
	}
	if len(failed) == 0 {
		if running {
			r.println("rerun-ci: runs of " + what + " (" + sha + ") are still in progress; nothing to re-run yet")
			if r.sha != "" {
				return exit(2) // nothing was started: ask again
			}
			return nil
		}
		none := "rerun-ci: no failed runs found for " + what + " (" + sha + ")"
		if r.sha != "" {
			r.warnf("%s", none)
			return exit(1)
		}
		r.println(none)
		return nil
	}
	for _, id := range failed {
		if !r.write(http.MethodPost, r.api+"/actions/runs/"+strconv.FormatInt(id, 10)+"/rerun-failed-jobs", newObject()).ok {
			return exit(1)
		}
	}
	r.println("rerun-ci: re-ran failed runs for " + what + " (" + sha + ")")
	return nil
}

// cancelRuns cancels every run that is not completed and that ours accepts.
func (r *run) cancelRuns(filter string, ours func(w any) bool) (int, error) {
	got, ok := r.workflowRuns(filter)
	if !ok {
		return 0, exit(1)
	}
	count := 0
	for _, w := range got.items {
		id, ok := intOf(field(w, "id"))
		switch text(field(w, "status")) {
		case "queued", "in_progress", "waiting", "pending", "requested":
			if !ok || !ours(w) {
				continue
			}
		default:
			continue
		}
		if !r.write(http.MethodPost, r.api+"/actions/runs/"+strconv.FormatInt(id, 10)+"/cancel", newObject()).ok {
			return count, exit(1)
		}
		count++
	}
	return count, nil
}

func (r *run) cancelPRRuns() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (head SHA); GET " + r.api + "/actions/runs?head_sha=<sha>&event=pull_request; POST " + r.api + "/actions/runs/<id>/cancel for each queued or in-progress run")
		return nil
	}
	sha := r.headSHA(n)
	if sha == "" {
		return r.fail(1, "could not resolve head SHA for PR #%s", n)
	}
	count, err := r.cancelRuns("head_sha="+sha+"&event=pull_request", func(w any) bool { return text(field(w, "event")) == "pull_request" })
	if err != nil {
		return err
	}
	r.printf("cancel-pr-runs: cancelled %d run(s) of PR #%s (%s)\n", count, n, sha)
	return nil
}

func (r *run) cancelRefRuns() error {
	sha := r.arg(0)
	if !shaPattern.MatchString(sha) {
		return r.fail(2, "<sha> must be 40 lowercase hex")
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/actions/runs?head_sha=" + sha + "; POST " + r.api + "/actions/runs/<id>/cancel for each queued or in-progress run")
		return nil
	}
	count, err := r.cancelRuns("head_sha="+sha, func(w any) bool { return text(field(w, "head_sha")) == sha })
	if err != nil {
		return err
	}
	r.printf("cancel-ref-runs: cancelled %d run(s) at %s\n", count, sha)
	return nil
}

// ── repository ──────────────────────────────────────────────────────────────

func (r *run) rateLimit() error {
	if r.dry {
		r.println("[dry-run] GET rate_limit")
		return nil
	}
	res := r.get("rate_limit")
	v, _ := decodeJSON(res.body)
	out, ok := newObject(), res.ok
	for _, kind := range []string{"core", "graphql"} {
		quota := newObject()
		for _, member := range []string{"limit", "remaining", "reset"} {
			n, isNumber := intOf(field(v, "resources."+kind+"."+member))
			ok = ok && isNumber
			quota.set(member, n)
		}
		out.set(kind, quota)
	}
	if !ok {
		return r.fail(1, "could not read the quota")
	}
	r.println(dumps(out))
	return nil
}

// requiringRulesets are the rules in force that require status checks: the ids of
// their rulesets, -1 for one without an id.
func requiringRulesets(rules []any) []int64 {
	var ids []int64
	for _, rule := range rules {
		if text(field(rule, "type")) != "required_status_checks" || !truthy(field(rule, "parameters.required_status_checks")) {
			continue
		}
		id, ok := intOf(field(rule, "ruleset_id"))
		if !ok {
			id = -1
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// classicRule reads a part of the classic protection. absent is GitHub's 404
// "Branch not protected": the branch is protected by a ruleset alone.
func (r *run) classicRule(path string) (v any, absent, ok bool) {
	var res reply
	said := r.capture(func() { res = r.get(path) })
	v, err := decodeJSON(res.body)
	if res.status == http.StatusNotFound && text(field(v, "message")) == "Branch not protected" {
		return nil, true, false
	}
	r.stderr.WriteString(said)
	return v, false, res.ok && err == nil
}

func (r *run) isAdmin() bool {
	res := r.get(r.api)
	if !res.ok {
		return false
	}
	v, _ := decodeJSON(res.body)
	return field(v, "permissions.admin") == true
}

// mayBypass reports whether every ruleset names the repository admin role, or the
// authenticated user, as one that may bypass it.
func (r *run) mayBypass(ids []int64) bool {
	const adminRole = 5
	user := int64(0)
	for _, id := range ids {
		if id < 0 {
			return false
		}
		res := r.get(r.api + "/rulesets/" + strconv.FormatInt(id, 10))
		if !res.ok {
			return false
		}
		v, _ := decodeJSON(res.body)
		role := false
		var users []int64
		for _, actor := range listOf(field(v, "bypass_actors")) {
			who, ok := intOf(field(actor, "actor_id"))
			switch text(field(actor, "actor_type")) {
			case "RepositoryRole":
				role = role || ok && who == adminRole
			case "User":
				if ok {
					users = append(users, who)
				}
			}
		}
		if role {
			continue
		}
		if len(users) > 0 && user == 0 {
			res := r.get("user")
			if !res.ok {
				return false
			}
			me, _ := decodeJSON(res.body)
			user, _ = intOf(field(me, "id"))
		}
		if user == 0 || !slices.Contains(users, user) {
			return false
		}
	}
	return true
}

// baseProtection says whether the protection or a ruleset of a branch requires
// status checks: "open" (0), "checks" or "checks-bypass" (1), or status 2 when a
// read failed.
func (r *run) baseProtection() error {
	branch := r.arg(0)
	if branch == "" {
		return r.fail(2, "branch name required")
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + "/branches/<branch> (+ /protection/required_status_checks, " + r.api + "/rules/branches/<branch>)")
		return nil
	}
	answer := func(word string) error {
		r.println(word)
		return exit(1)
	}
	name := escape(branch, "/")
	at := r.api + "/branches/" + name
	res := r.get(at)
	v, _ := decodeJSON(res.body)
	protected, readable := field(v, "protected").(bool)
	if !res.ok || !readable {
		return exit(2)
	}
	classic := false
	if protected {
		rule, absent, ok := r.classicRule(at + "/protection/required_status_checks")
		if !absent {
			if _, isObject := rule.(*object); !ok || !isObject {
				return exit(2)
			}
			classic = truthy(field(rule, "contexts")) || truthy(field(rule, "checks"))
		}
	}
	admin := false
	if classic {
		if admin = r.isAdmin(); !admin {
			return answer("checks")
		}
		if rule, _, ok := r.classicRule(at + "/protection/enforce_admins"); !ok || field(rule, "enabled") != false {
			return answer("checks")
		}
	}
	res = r.get(r.api + "/rules/branches/" + name)
	v, _ = decodeJSON(res.body)
	rules, isRules := v.([]any)
	if !res.ok || !isRules {
		if classic {
			return answer("checks")
		}
		return exit(2)
	}
	if ids := requiringRulesets(rules); len(ids) > 0 {
		if (admin || r.isAdmin()) && r.mayBypass(ids) {
			return answer("checks-bypass")
		}
		return answer("checks")
	}
	if classic {
		return answer("checks-bypass")
	}
	r.println("open")
	return nil
}

// ── git ─────────────────────────────────────────────────────────────────────

// checkoutPR fetches the pull ref of GitHub into a branch of the PR's head name.
func (r *run) checkoutPR() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] gh pr checkout " + n + " (token only: GET " + r.pullPath(n) + "; git fetch origin refs/pull/" + n + "/head:<head ref>; git checkout <head ref>)")
		return nil
	}
	var pull any
	if res := r.get(r.pullPath(n)); res.ok {
		pull, _ = decodeJSON(res.body)
	}
	branch := text(field(pull, "head.ref"))
	if branch == "" {
		return r.fail(1, "could not resolve head ref for PR #%s", n)
	}
	// As gh does: the default branch of a fork must not land on ours.
	head := text(field(pull, "head.repo.full_name"))
	if head != text(field(pull, "base.repo.full_name")) && branch == text(field(pull, "base.repo.default_branch")) {
		owner := text(field(pull, "head.user.login"))
		if owner == "" {
			owner = "pr-" + n
		}
		branch = owner + "/" + branch
	}
	if _, code := r.git("check-ref-format", "refs/heads/"+branch); code != 0 || strings.HasPrefix(branch, "-") {
		return r.fail(1, "the head ref of PR #%s is not a usable branch name", n)
	}
	for _, args := range [][]string{
		{"fetch", "origin", "refs/pull/" + n + "/head:refs/heads/" + branch},
		{"checkout", branch, "--"},
	} {
		out, stderr, code := r.gitOutput(args...)
		if out != "" {
			r.println(out)
		}
		r.say(stderr)
		if code != 0 {
			return exit(code)
		}
	}
	return nil
}

func (r *run) hasCommit(sha string) bool {
	_, code := r.git("cat-file", "-e", sha+"^{commit}")
	return code == 0
}

// fetchCommit gets a commit into the clone, through ref, else by its own name. The
// ref can lag behind the head, so what it points at is never the answer.
func (r *run) fetchCommit(sha, ref string) bool {
	if r.hasCommit(sha) {
		return true
	}
	for _, source := range []string{ref, sha} {
		if _, code := r.git("fetch", "-q", "origin", source); code == 0 && r.hasCommit(sha) {
			return true
		}
	}
	return false
}

func fullBranch(name string) string {
	if strings.HasPrefix(name, "refs/") {
		return name
	}
	return "refs/heads/" + name
}

// prBehind compares the head with the base in git, else by the compare API.
func (r *run) prBehind() error {
	n, base := r.arg(0), r.baseBranch()
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (.head.sha); git fetch origin " + base + " refs/pull/" + n + "/head; git merge-base --is-ancestor <base> <head> (fallback GET " + r.api + "/compare/" + base + "...<head>)")
		return nil
	}
	head := r.headSHA(n)
	if !shaPattern.MatchString(head) {
		return r.fail(2, "could not determine whether PR #%s is behind %s (no head SHA)", n, base)
	}
	behind := func(is bool) error {
		if is {
			r.println("behind")
			return exit(1)
		}
		r.println("current")
		return nil
	}
	if _, code := r.git("fetch", "-q", "origin", fullBranch(base)); code == 0 {
		tip, code := r.git("rev-parse", "-q", "--verify", "FETCH_HEAD")
		if code == 0 && tip != "" && r.fetchCommit(head, "refs/pull/"+n+"/head") {
			switch _, code := r.git("merge-base", "--is-ancestor", tip, head); code {
			case 0, 1:
				return behind(code == 1)
			}
		}
	}
	if res := r.get(r.api + "/compare/" + escape(base, "/") + "..." + head); res.ok {
		v, _ := decodeJSON(res.body)
		if by, ok := intOf(field(v, "behind_by")); ok && by >= 0 {
			return behind(by > 0)
		}
	}
	return r.fail(2, "could not determine whether PR #%s is behind %s", n, base)
}

// conflictFiles merges the base into the head of a pull request in a throwaway
// worktree and prints the paths in conflict. The caller's checkout is not touched.
func (r *run) conflictFiles() error {
	n, base := r.arg(0), r.baseBranch()
	if n == "" {
		return r.fail(1, "missing PR number")
	}
	if !allDigits(n) {
		return r.fail(1, "PR number must be an integer, got '%s'", n)
	}
	ref := "refs/pull/" + n + "/head"
	if r.dry {
		r.printf("[dry-run] conflict-files: git fetch origin %s %s; attempt a throwaway merge in a detached temp worktree; print conflicting paths\n", ref, base)
		return nil
	}
	if _, code := r.git("fetch", "-q", "origin", fullBranch(base)); code != 0 {
		return r.fail(2, "git fetch origin %s failed", base)
	}
	if _, code := r.git("rev-parse", "-q", "--verify", "origin/"+base); code != 0 {
		return r.fail(2, "origin/%s does not resolve after fetch", base)
	}
	head, stderr, _ := r.ask("pr-head", n)
	r.stderr.WriteString(stderr)
	head = strings.TrimSpace(head)
	if !shaPattern.MatchString(head) {
		return r.fail(2, "could not resolve PR #%s head", n)
	}
	if !r.fetchCommit(head, ref) {
		return r.fail(2, "could not determine: PR #%s head %s cannot be fetched from origin", n, head)
	}
	parent := r.env("TMPDIR")
	if parent == "" {
		parent = "/tmp"
	}
	dir, err := os.MkdirTemp(parent, "talos-conflict-files.")
	if err != nil {
		return r.fail(2, "mktemp failed")
	}
	locked := func(args ...string) bool {
		common, ok := r.commonDir()
		if !ok {
			return false
		}
		release, ok := r.lock(filepath.Join(common, "talos-worktree"), 10)
		defer release()
		if !ok {
			return false
		}
		_, code := r.git(args...)
		return code == 0
	}
	defer func() {
		// The worktree goes even when the call was cancelled.
		outer := r.ctx
		var stop context.CancelFunc
		r.ctx, stop = context.WithTimeout(context.WithoutCancel(outer), 30*time.Second)
		defer stop()
		locked("worktree", "remove", "--force", dir)
		os.RemoveAll(dir)
		r.ctx = outer
	}()
	if !locked("worktree", "add", "-q", "--detach", dir, head) {
		return r.fail(2, "could not create temp worktree for PR #%s head", n)
	}
	_, code := r.git("-C", dir, "-c", "user.email=talos@local", "-c", "user.name=talos-conflict-files",
		"merge", "--no-commit", "--no-ff", "origin/"+base)
	switch code {
	case 0:
		return nil
	case 1:
		paths, code := r.git("-C", dir, "diff", "--name-only", "--diff-filter=U")
		if code != 0 {
			return r.fail(2, "could not list the conflicting paths of PR #%s", n)
		}
		if paths != "" {
			r.println(paths)
		}
		return nil
	}
	return r.fail(2, "merge attempt exited %d", code)
}

// ── ci-failure-excerpt ──────────────────────────────────────────────────────

const (
	excerptLines = 120
	jobLines     = 40
	excerptJobs  = 60
	maxLogBytes  = 256 << 20
)

type failedJob struct {
	name, run, job string
	required       bool
	runID, jobID   int64
}

type jobLog struct {
	failedJob
	log   string
	lines []string
	share int
}

// ExcerptPreview describes the shared command before a provider is initialized.
func ExcerptPreview(api string) string {
	return "[dry-run] GET " + api + "/pulls/<n> (head SHA); GET " + api + "/commits/<sha>/check-runs; for a PR with no failed required job: GET " +
		api + "/issues/<n>/comments (read-comments) and, when its talos:queue marker is ejected at the head, GET " + api +
		"/commits/<candidate sha>/check-runs; gh run view <run> --job <job> --log-failed for every failed job (required first, then the run's job order) when a required check failed, the 120 lines shared fairly\n"
}

// failureExcerpt prints the failure lines of the logs of the failed jobs. It never
// fails: what stops it is one line that says so.
func (r *run) failureExcerpt() error {
	if r.dry {
		r.printf("%s", ExcerptPreview(r.api))
		return nil
	}
	out, why := "", ""
	r.capture(func() { out, why = r.excerpt() })
	if why != "" {
		out = "ci-failure-excerpt: unavailable (" + why + ")"
	}
	r.println(strings.TrimRight(out, "\n"))
	return nil
}

func (r *run) excerpt() (out, why string) {
	const usage = "usage: ci-failure-excerpt <pr|sha>"
	if len(r.args) > 0 && r.args[0] == "--run" {
		return r.runExcerpt()
	}
	required := itemLines(r.cfg("merge.required_checks"))
	if len(r.args) != 1 {
		return "", usage
	}
	if len(required) == 0 {
		return "", "merge.required_checks is empty"
	}
	if r.init() != nil {
		return "", "the excerpt could not be read"
	}
	ref, sha, pull := r.args[0], r.args[0], ""
	if !shaPattern.MatchString(ref) {
		if !allDigits(ref) {
			return "", usage
		}
		pull = ref
		if sha = r.headSHA(ref); !shaPattern.MatchString(sha) {
			return "", "could not read the head of PR #" + ref
		}
	}
	jobs, ok := r.failedJobs(sha, required)
	if !ok {
		return "", "could not read the check runs of " + sha
	}
	if len(jobs) == 0 && pull != "" {
		// A PR that the merge queue ejected failed on the queue's candidate.
		if candidate := r.queueCandidate(pull, sha); candidate != "" {
			if jobs, ok = r.failedJobs(candidate, required); !ok {
				return "", "could not read the check runs of " + candidate
			}
		}
	}
	why = "no failed required job found"
	var logs []*jobLog
	archives := map[string]*zip.Reader{}
	for _, job := range jobs {
		if len(logs) == excerptJobs {
			break
		}
		log, ok := r.failedLog(job, archives)
		if !ok {
			why = "could not read the log of run " + job.run
			continue
		}
		lines := failureLines(log, jobLines)
		if len(lines) == 0 {
			why = "the log of run " + job.run + " is empty"
			continue
		}
		logs = append(logs, &jobLog{failedJob: job, log: log, lines: lines})
	}
	if len(logs) == 0 {
		return "", why
	}
	shareLines(logs)
	var b strings.Builder
	for _, l := range logs {
		if l.share < len(l.lines) {
			l.lines = failureLines(l.log, l.share)
		}
		if len(l.lines) > 0 {
			b.WriteString("job " + r.jobName(l.name) + " (run " + l.run + "):\n" + strings.Join(l.lines, "\n") + "\n")
		}
	}
	return b.String(), ""
}

// Bounds of the evidence a linked run gives (#1754).
const (
	runJobs     = 4
	runLines    = 60
	runBytes    = 8 << 10
	runDeadline = 45 * time.Second
	runMeta     = 1 << 20  // a run or job listing answer
	runLogRead  = 32 << 20 // the most of one job's log that is read
	runLogKeep  = 1 << 20  // the end of it that is searched
	runJobPage  = 100      // one page of the run's jobs (#1762)
)

// runLog reads the end of one job's log, at most runLogRead bytes in all: the
// API's own answer or the one short-lived address it redirects to, over https
// and without the token.
func (r *run) runLog(job string) (string, reply, bool) {
	res := r.send(query{method: http.MethodGet, path: r.api + "/actions/jobs/" + job + "/logs", limit: runLogRead})
	data := res.body
	if !res.ok {
		u, err := url.Parse(res.moved)
		if err != nil || res.status < 300 || res.status > 399 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return "", res, false
		}
		req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, res.moved, nil)
		if err != nil {
			return "", res, false
		}
		req.Header.Set("User-Agent", "talos")
		resp, err := r.a.client.Do(req)
		if err != nil {
			return "", reply{}, false
		}
		defer resp.Body.Close()
		if data, err = io.ReadAll(io.LimitReader(resp.Body, runLogRead)); err != nil || resp.StatusCode != http.StatusOK {
			return "", reply{status: resp.StatusCode}, false
		}
	}
	if len(data) > runLogKeep {
		data = data[len(data)-runLogKeep:]
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	return string(data), res, true
}

// runExcerpt reads the failure lines of one Actions run of this repository, the
// one an issue links to: `ci-failure-excerpt --run <run> [--job <job>]`. Only
// the repository's own runs are read (the path is the repository's, and the
// run must say so), a few failed jobs, in bounded lines, bytes and time.
// Unavailable evidence says why and never that the run passed.
func (r *run) runExcerpt() (string, string) {
	const usage = "usage: ci-failure-excerpt --run <run> [--job <job>]"
	args := r.args[1:]
	if len(args) != 1 && (len(args) != 3 || args[1] != "--job") {
		return "", usage
	}
	runID, jobID := args[0], ""
	if len(args) == 3 {
		jobID = args[2]
	}
	if !idDigits(runID) || jobID != "" && !idDigits(jobID) {
		return "", usage
	}
	if r.init() != nil {
		return "", "the excerpt could not be read"
	}
	outer := r.ctx
	ctx, stop := context.WithTimeout(outer, runDeadline)
	defer func() { stop(); r.ctx = outer }()
	r.ctx = ctx
	unread := func(res reply, what string) string {
		switch {
		case ctx.Err() != nil:
			return "reading " + what + " took too long"
		case res.status == http.StatusNotFound:
			return what + " was not found in this repository"
		case res.status == http.StatusGone:
			return what + " has expired"
		case res.status == http.StatusUnauthorized || res.status == http.StatusForbidden && !res.limited:
			return "no permission to read " + what
		case res.limited:
			return "rate limited reading " + what
		}
		return "could not read " + what
	}
	res := r.send(query{method: http.MethodGet, path: r.api + "/actions/runs/" + runID, limit: runMeta})
	if res.tooLarge {
		return "", "the answer for run " + runID + " is too large"
	}
	if !res.ok {
		return "", unread(res, "run "+runID)
	}
	// An answer that cannot be decoded, or that carries no run id, is an
	// incomplete lookup: it says nothing about the run's home, so it is never
	// read as "not a run of this repository" (#1762).
	doc, err := decodeJSON(res.body)
	id, hasID := intOf(field(doc, "id"))
	full, state := text(field(field(doc, "repository"), "full_name")), text(field(doc, "status"))
	if err != nil || !hasID || full == "" || state == "" {
		return "", "the answer for run " + runID + " could not be read"
	}
	if strconv.FormatInt(id, 10) != runID || !strings.EqualFold(full, r.repository()) {
		return "", "run " + runID + " is not a run of this repository"
	}
	if state != "completed" {
		return "", "run " + runID + " has not finished"
	}
	conclusion := text(field(doc, "conclusion"))
	// One page of the run's latest jobs: a run with more is read in part.
	listed := r.send(query{method: http.MethodGet, path: r.api + "/actions/runs/" + runID + "/jobs?filter=latest&per_page=" + strconv.Itoa(runJobPage), limit: runMeta})
	if listed.tooLarge {
		return "", "the job list of run " + runID + " is too large"
	}
	if !listed.ok {
		return "", unread(listed, "the jobs of run "+runID)
	}
	// An undecodable job list is an incomplete lookup, never "no failed job"
	// (#1762); a run whose job count exceeds one page is read in part, and the
	// part says so (#1762).
	jobsDoc, err := decodeJSON(listed.body)
	if err != nil {
		return "", "the job list of run " + runID + " could not be read"
	}
	total, hasTotal := intOf(field(jobsDoc, "total_count"))
	jobList, isList := field(jobsDoc, "jobs").([]any)
	if !hasTotal || !isList {
		return "", "the job list of run " + runID + " could not be read"
	}
	partial := total > runJobPage
	var logs []*jobLog
	why := "run " + runID + " has no failed job (conclusion " + safeWord(conclusion) + "); that is not proof the reported failure is gone"
	if partial {
		why = "run " + runID + " has " + strconv.FormatInt(total, 10) + " jobs and this read covers only the first " + strconv.Itoa(runJobPage) +
			"; none of those failed (conclusion " + safeWord(conclusion) + "); that is not proof the reported failure is gone"
	}
	found := false
	for _, j := range jobList {
		id, _ := intOf(field(j, "id"))
		job := failedJob{name: text(field(j, "name")), run: runID, job: strconv.FormatInt(id, 10)}
		if jobID != "" && job.job != jobID {
			continue
		}
		if run, _ := intOf(field(j, "run_id")); strconv.FormatInt(run, 10) != runID {
			continue
		}
		found = true
		switch text(field(j, "conclusion")) {
		case "failure", "timed_out", "startup_failure":
		default:
			continue
		}
		if len(logs) == runJobs {
			break
		}
		log, answer, ok := r.runLog(job.job)
		if !ok {
			why = unread(answer, "the log of job "+job.job)
			continue
		}
		lines := failureLines(r.s.redact(log), jobLines)
		if len(lines) == 0 {
			why = "the log of job " + job.job + " is empty"
			continue
		}
		logs = append(logs, &jobLog{failedJob: job, log: r.s.redact(log), lines: lines})
	}
	if jobID != "" && len(logs) == 0 && strings.HasPrefix(why, "run ") {
		switch {
		case found:
			why = "job " + jobID + " is not a failed job of run " + runID
		case partial:
			why = "job " + jobID + " is not among the first " + strconv.Itoa(runJobPage) + " jobs of run " + runID + "; the rest were not read"
		default:
			why = "job " + jobID + " is not among the jobs listed for the latest attempt of run " + runID + "; that says nothing about it"
		}
	}
	if len(logs) == 0 {
		return "", why
	}
	for _, l := range logs {
		l.share = min(len(l.lines), runLines/len(logs))
		l.lines = failureLines(l.log, l.share)
	}
	var b strings.Builder
	b.WriteString("run " + runID + " conclusion=" + safeWord(conclusion) + " head=" + safeWord(firstRunes(text(field(doc, "head_sha")), 12)) + "\n")
	if partial {
		b.WriteString("partial: run " + runID + " has " + strconv.FormatInt(total, 10) + " jobs; only the first " + strconv.Itoa(runJobPage) + " were read\n")
	}
	for _, l := range logs {
		b.WriteString("job " + r.jobName(l.name) + " (" + l.job + "):\n" + strings.Join(l.lines, "\n") + "\n")
	}
	out := b.String()
	if len(out) > runBytes {
		out = strings.ToValidUTF8(out[:runBytes], "") + "\n[excerpt cut at " + strconv.Itoa(runBytes) + " bytes]\n"
	}
	return out, ""
}

// jobName is a job's own name as an excerpt prints it: the credential masking
// the log lines get, the control characters and the fence shapes a name may
// carry removed, and the length bounded (#1762). Redaction runs before the cut,
// so a credential cannot survive its own partial form.
func (r *run) jobName(name string) string {
	return logQuote.Replace(firstRunes(redactLine(controls.ReplaceAllString(r.s.redact(strings.ReplaceAll(name, "\t", " ")), "")), 100))
}

func idDigits(s string) bool { return len(s) > 0 && len(s) <= 20 && allDigits(s) && s[0] != '0' }

var wordOnly = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

func safeWord(s string) string {
	if wordOnly.MatchString(s) {
		return s
	}
	return "unknown"
}

// shareLines divides what the headers leave: a job that needs less than an equal
// share gives the rest to the others.
func shareLines(logs []*jobLog) {
	order := make([]int, len(logs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		i, j := order[a], order[b]
		if len(logs[i].lines) != len(logs[j].lines) {
			return len(logs[i].lines) < len(logs[j].lines)
		}
		return i > j
	})
	left := excerptLines - len(logs)
	for k, i := range order {
		logs[i].share = min(len(logs[i].lines), left/(len(order)-k))
		left -= logs[i].share
	}
}

var controls = regexp.MustCompile(`[\x00-\x1f\x7f-\x{9f}]`)

// failedJobs lists the failed check runs of a commit, the required ones first by
// name, then the others in the order of their run. None unless a required one is
// among them.
func (r *run) failedJobs(sha string, required []string) ([]failedJob, bool) {
	got, ok := r.pages(r.api+"/commits/"+sha+"/check-runs?per_page=100", listing{noun: "check runs", key: "check_runs"})
	if !ok {
		return nil, false
	}
	var jobs []failedJob
	red := false
	for _, c := range newestRuns(got.items) {
		conclusion := text(field(c, "conclusion"))
		if text(field(c, "status")) != "completed" || conclusion == "success" || conclusion == "skipped" || conclusion == "neutral" {
			continue
		}
		link := text(field(c, "html_url"))
		if link == "" {
			link = text(field(c, "details_url"))
		}
		job := failedJob{name: text(field(c, "name"))}
		job.required = slices.Contains(required, job.name)
		red = red || job.required
		if m := runLink.FindStringSubmatch(link); m != nil {
			job.run = m[1]
			job.runID, _ = strconv.ParseInt(m[1], 10, 64)
		}
		if m := jobLink.FindStringSubmatch(link); m != nil {
			job.job = m[1]
		} else if id, ok := intOf(field(c, "id")); ok {
			job.job = strconv.FormatInt(id, 10)
		}
		job.jobID, _ = strconv.ParseInt(job.job, 10, 64)
		if job.run != "" && job.job != "" {
			jobs = append(jobs, job)
		}
	}
	if !red {
		return nil, true
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		a, b := jobs[i], jobs[j]
		switch {
		case a.required != b.required:
			return a.required
		case a.required:
			return a.name < b.name
		case a.runID != b.runID:
			return a.runID < b.runID
		}
		return a.jobID < b.jobID
	})
	for i := range jobs {
		jobs[i].name = controls.ReplaceAllString(jobs[i].name, " ")
	}
	return jobs, true
}

// failedLog is the log of the failed steps of a job.
func (r *run) failedLog(job failedJob, archives map[string]*zip.Reader) (string, bool) {
	res := r.get(r.api + "/actions/jobs/" + job.job)
	if !res.ok {
		return "", false
	}
	doc, _ := decodeJSON(res.body)
	var steps []string
	for _, step := range listOf(field(doc, "steps")) {
		switch text(field(step, "conclusion")) {
		case "failure", "timed_out", "startup_failure", "action_required":
			if n, ok := intOf(field(step, "number")); ok {
				steps = append(steps, strconv.FormatInt(n, 10))
			}
		}
	}
	if len(steps) > 0 {
		archive, seen := archives[job.run]
		if !seen {
			if data, ok := r.download(r.api + "/actions/runs/" + job.run + "/logs"); ok {
				archive, _ = zip.NewReader(bytes.NewReader(data), int64(len(data)))
			}
			archives[job.run] = archive
		}
		if archive != nil {
			if log, ok := stepLogs(archive, text(field(doc, "name")), steps); ok {
				return log, true
			}
		}
	}
	// The archive has no file for these steps: the log of the job has them all.
	data, ok := r.download(r.api + "/actions/jobs/" + job.job + "/logs")
	return string(data), ok
}

// logFolder is the folder of a job in the archive of a run.
func logFolder(job string) string {
	units := utf16.Encode([]rune(strings.NewReplacer("/", "", ":", "").Replace(job)))
	if len(units) > 90 {
		units = units[:90]
	}
	return strings.TrimSpace(string(utf16.Decode(units)))
}

func stepLogs(archive *zip.Reader, job string, steps []string) (string, bool) {
	var b strings.Builder
	found, left := false, int64(maxLogBytes)
	for _, step := range steps {
		for _, f := range archive.File {
			folder, name, ok := strings.Cut(f.Name, "/")
			if !ok || strings.TrimSpace(folder) != logFolder(job) || !strings.HasPrefix(name, step+"_") || strings.Contains(name, "/") {
				continue
			}
			file, err := f.Open()
			if err != nil {
				return "", false
			}
			data, err := io.ReadAll(io.LimitReader(file, left+1))
			file.Close()
			if left -= int64(len(data)); err != nil || left < 0 {
				return "", false
			}
			found = true
			b.Write(data)
			b.WriteByte('\n')
			break
		}
	}
	return b.String(), found
}

// download reads a log. GitHub answers with a redirect to a short-lived address
// that needs no credential: that one hop is made over https and without the token.
func (r *run) download(path string) ([]byte, bool) {
	res := r.get(path)
	if res.ok {
		return res.body, true
	}
	u, err := url.Parse(res.moved)
	if err != nil || res.status < 300 || res.status > 399 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, res.moved, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "talos")
	resp, err := r.a.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLogBytes+1))
	return data, err == nil && resp.StatusCode == http.StatusOK && len(data) <= maxLogBytes
}

var (
	logStamp   = regexp.MustCompile(`^\x{feff}?(?:[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z ?)?`)
	ansiCode   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-_]`)
	logControl = regexp.MustCompile(`[\x00-\x08\x0a-\x1f\x7f-\x{9f}]`)
	logKeep    = regexp.MustCompile(`^(?:FAIL  |RESULT:|` + ws + `*first failure:)`)
	logFollow  = regexp.MustCompile(`^` + ws + `*(?:expected|actual|missing):`)
	// Other runners' own failure lines (#1762): Go's `--- FAIL:`, its package
	// `FAIL <pkg>` summary and a panic; pytest's `FAILED`, collection `ERROR` and
	// `E ` assertion detail.
	logRunner = regexp.MustCompile(`^(?:--- FAIL: |FAIL( |$)|panic: |FAILED |ERROR |E {2,}\S)`)
	// A Go failure's own message lines: `    file_test.go:12: ...`.
	logGoFollow = regexp.MustCompile(`^ {4,}\S+\.go:[0-9]+: `)
	// The end of a failed step and the steps GitHub runs after the job's own.
	logStepFailed = regexp.MustCompile(`^##\[error\]Process completed with exit code `)
	logPostStep   = regexp.MustCompile(`^(?:##\[group\]Post |Post job cleanup\.|Cleaning up orphan processes)`)
	// No line may carry a Talos marker or close the fence it is quoted in.
	logQuote = strings.NewReplacer("<!--", "<!- -", "-->", "- ->", "```", "` ` `")
	// Shapes of credentials that a log may print despite the provider's masking.
	logSecret = regexp.MustCompile(`(?i)\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})|\b(bearer|token|password|passwd|secret|api[_-]?key)(\s*[:=]\s*|\s+)[^\s'"]{6,}`)
)

// redactLine hides credential shapes in a log line.
func redactLine(line string) string {
	return logSecret.ReplaceAllStringFunc(line, func(m string) string {
		if sub := logSecret.FindStringSubmatch(m); sub[1] != "" {
			return sub[1] + sub[2] + "[redacted]"
		}
		return "[redacted]"
	})
}

// failureLines are the lines of a log that name a failure, at most limit; for a
// log without any, its last 20 lines that are not blank. A whole job's log is
// read only as far as its failed step goes (failedStep).
func failureLines(log string, limit int) []string {
	const tailLines = 20
	var out, tail, lines []string
	for _, line := range strings.Split(strings.ToValidUTF8(log, "\ufffd"), "\n") {
		line = strings.ReplaceAll(logStamp.ReplaceAllString(line, ""), "\t", " ")
		line = logControl.ReplaceAllString(ansiCode.ReplaceAllString(line, ""), "")
		lines = append(lines, logQuote.Replace(firstRunes(stripRight(redactLine(line)), 300)))
	}
	afterFail, afterGo := false, false
	for _, line := range failedStep(lines) {
		if line != "" {
			if tail = append(tail, line); len(tail) > tailLines {
				tail = tail[1:]
			}
		}
		switch {
		case logKeep.MatchString(line):
			out = append(out, line)
			afterFail, afterGo = strings.HasPrefix(line, "FAIL  "), false
		case afterFail && logFollow.MatchString(line):
			out = append(out, line)
			afterFail = false
		case afterGo && logGoFollow.MatchString(line):
			out = append(out, line)
		case logRunner.MatchString(line):
			out = append(out, line)
			afterFail, afterGo = false, strings.HasPrefix(line, "--- FAIL: ")
		default:
			afterFail, afterGo = false, false
		}
		if len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		out = tail[max(0, len(tail)-limit):]
	}
	return out
}

// failedStep narrows a whole job's log to its failed step (#1762): from that
// step's `##[group]Run` header to the first `##[error]Process completed with
// exit code` line. Without such a line it is everything before the first step
// that GitHub runs after the job's own (post-job cleanup). A step's own log has
// neither and is kept whole.
func failedStep(lines []string) []string {
	end := slices.IndexFunc(lines, logStepFailed.MatchString)
	if end < 0 {
		if post := slices.IndexFunc(lines, logPostStep.MatchString); post >= 0 {
			return lines[:post]
		}
		return lines
	}
	start := 0
	for i := end - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "##[group]Run ") {
			start = i
			break
		}
	}
	return lines[start:end]
}

const queueMarker = "<!-- talos:queue -->"

var (
	stampPattern     = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]+))?(Z|[+-][0-9]{2}:?[0-9]{2})?$`)
	ejectedPattern   = regexp.MustCompile(`^queue: ejected base=\S+ head=([0-9a-f]{40})(?: left=[0-9]+)?$`)
	candidatePattern = regexp.MustCompile(`^Failing check: .* on candidate \S+ at ([0-9a-f]{40}):(?: \S*)?$`)
)

// writtenAt is when a comment was last written, in microseconds.
func writtenAt(comment any) (int64, bool) {
	for _, member := range []string{"updatedAt", "updated_at", "createdAt"} {
		value := text(field(comment, member))
		if value == "" {
			continue
		}
		m := stampPattern.FindStringSubmatch(strip(value))
		if m == nil {
			return 0, false
		}
		zone := strings.ReplaceAll(m[3], ":", "")
		if zone == "" || zone == "Z" {
			zone = "+0000"
		}
		at, err := time.Parse("2006-01-02T15:04:05-0700", m[1]+zone)
		if err != nil {
			return 0, false
		}
		micros, _ := strconv.ParseInt((m[2] + "000000")[:6], 10, 64)
		return at.Unix()*1e6 + micros, true
	}
	return 0, false
}

// queueCandidate is the commit that the newest trusted talos:queue comment names
// as the failed candidate, when it says that the PR was ejected at head.
func (r *run) queueCandidate(n, head string) string {
	comments, _, ok := r.askComments(n)
	if !ok {
		return ""
	}
	var queue []any
	for _, c := range comments {
		if lastLine(bodyOf(c)) == queueMarker {
			queue = append(queue, c)
		}
	}
	if len(queue) == 0 {
		return ""
	}
	t := r.loadTrust(false)
	var pick any
	newest, timed := int64(0), true
	for _, c := range queue {
		if t.enforced() && !t.has(authorOf(c)) {
			continue
		}
		at, ok := writtenAt(c)
		timed = timed && ok
		if pick == nil || at >= newest {
			pick, newest = c, at
		}
	}
	if !timed {
		// Without every time only the order of the thread is left.
		for _, c := range queue {
			if !t.enforced() || t.has(authorOf(c)) {
				pick = c
			}
		}
	}
	above, _, _ := strings.Cut(strings.ReplaceAll(stripFooter(bodyOf(pick)), "\r\n", "\n"), "\n```")
	var states, candidates []string
	for _, line := range strings.Split(above, "\n") {
		line = strip(line)
		if strings.HasPrefix(line, "State: ejected. Reason: held by ") {
			return "" // it left the queue for a label: its head never failed
		}
		if strings.HasPrefix(line, "queue:") {
			states = append(states, line)
		}
		if m := candidatePattern.FindStringSubmatch(line); m != nil {
			candidates = append(candidates, m[1])
		}
	}
	if len(states) != 1 || len(candidates) != 1 {
		return ""
	}
	if m := ejectedPattern.FindStringSubmatch(states[0]); m == nil || m[1] != head {
		return ""
	}
	return candidates[0]
}
