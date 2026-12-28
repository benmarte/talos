package ghvcs

import (
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Statuses of a guarded merge-pr beside 0, 1, 5, 6 and 7.
const (
	mergeArmed = 8 // nothing merged yet: GitHub merges when its own rules are met
	mergeHuman = 9 // nothing merged: the repository does not let anyone arm auto-merge
)

const (
	autoMergeQuery   = "query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { autoMergeAllowed } }"
	armMutation      = "mutation($id: ID!, $sha: GitObjectID!, $method: PullRequestMergeMethod!) { enablePullRequestAutoMerge(input: {pullRequestId: $id, expectedHeadOid: $sha, mergeMethod: $method}) { pullRequest { headRefOid autoMergeRequest { enabledAt } } } }"
	disarmMutation   = "mutation($id: ID!) { disablePullRequestAutoMerge(input: {pullRequestId: $id}) { pullRequest { autoMergeRequest { enabledAt } } } }"
	saidLimit        = 200
	noProviderReason = "no-reason-given"
)

// autoMergeAllowed prints whether the repository lets a pull request be armed.
// REST leaves the member out for a login that may not read the settings, so
// GraphQL is asked then. An answer without it is unread, never a yes or a no.
func (r *run) autoMergeAllowed() error {
	if len(r.args) != 0 {
		return r.fail(1, "usage: auto-merge-allowed")
	}
	if r.dry {
		r.println("[dry-run] GET " + r.api + " (allow_auto_merge); POST graphql repository.autoMergeAllowed when it is missing")
		return nil
	}
	res := r.get(r.api)
	if !res.ok {
		return exit(1)
	}
	v, _ := decodeJSON(res.body)
	allowed, known := field(v, "allow_auto_merge").(bool)
	if !known {
		owner, name, _ := strings.Cut(strings.TrimPrefix(r.api, "repos/"), "/")
		res = r.write(http.MethodPost, "graphql", newObject("query", autoMergeQuery, "variables", newObject("owner", owner, "name", name)))
		if !res.ok {
			return exit(1)
		}
		v, _ = decodeJSON(res.body)
		if !truthy(field(v, "errors")) {
			allowed, known = field(v, "data.repository.autoMergeAllowed").(bool)
		}
	}
	switch {
	case !known:
		return r.fail(1, "GitHub does not show this login whether the repository allows auto-merge")
	case allowed:
		r.println("allowed")
	default:
		r.println("refused")
	}
	return nil
}

// prAutoMerge prints `armed <head>` or `off <head>`.
func (r *run) prAutoMerge() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (auto_merge)")
		return nil
	}
	v, err := r.fetch(r.pullPath(n))
	if err != nil {
		return err
	}
	pull, isObject := v.(*object)
	head := text(field(v, "head.sha"))
	if !isObject || !pull.has("auto_merge") || !shaPattern.MatchString(head) {
		return r.fail(1, "could not read whether PR #%s is armed", n)
	}
	word := "off"
	if pull.get("auto_merge") != nil {
		word = "armed"
	}
	r.println(word + " " + head)
	return nil
}

// disarmPR takes auto-merge off and answers 0 only once a fresh read shows it.
func (r *run) disarmPR() error {
	n := r.arg(0)
	if err := r.number("PR", n); err != nil {
		return err
	}
	if r.dry {
		r.println("[dry-run] GET " + r.pullPath(n) + " (node id, auto_merge); POST graphql disablePullRequestAutoMerge; GET " + r.pullPath(n))
		return nil
	}
	for try := 0; ; try++ {
		v, err := r.fetch(r.pullPath(n))
		if err != nil {
			return err
		}
		pull, isObject := v.(*object)
		node := text(field(v, "node_id"))
		if !isObject || !pull.has("auto_merge") || node == "" {
			return r.fail(1, "could not read whether PR #%s is armed", n)
		}
		if pull.get("auto_merge") == nil {
			r.println("PR #" + n + " auto-merge is off")
			return nil
		}
		if try > 0 {
			return r.fail(1, "PR #%s is still armed", n)
		}
		res := r.write(http.MethodPost, "graphql", newObject("query", disarmMutation, "variables", newObject("id", node)))
		if !res.ok {
			return exit(1)
		}
	}
}

// refuse reports a definite refusal: a bounded word for the program and what
// GitHub said, cleaned, for the person.
func (r *run) refuse(code int, reason string, status int, said string) error {
	line := "refused reason=" + reason + " http=" + strconv.Itoa(status)
	if said != "" {
		line += " said=" + said
	}
	r.complain("%s", line)
	if hint := refusalHints[reason]; hint != "" {
		r.complain("what to do: %s", hint)
	}
	return exit(code)
}

// mergeFailure is the end of a merge or arming request without an accepted
// answer: refused for the statuses that prove it, else not known.
func (r *run) mergeFailure(res reply, refused int) error {
	switch {
	case !slices.Contains(refusedMerge, res.status):
		return exit(1)
	case res.limited:
		return exit(refused)
	}
	said := r.said(res.body)
	return r.refuse(refused, refusalReason(res.status, said), res.status, said)
}

var refusalHints = map[string]string{
	"auto-merge-not-allowed": "the repository does not allow auto-merge, so a person merges this pull request",
	"branch-protection":      "a rule of the base branch is not met; see the merge box of the pull request",
	"not-mergeable":          "GitHub cannot merge this head now; see the merge box of the pull request",
	"base-modified":          "the base branch moved during the merge; run again",
	"head-moved":             "the head moved after the review; run again so that the new head is reviewed",
	"method-not-allowed":     "merge.method is not allowed in this repository; change merge.method or the repository setting",
	"credentials":            "GitHub did not accept the credentials; sign in again",
	"no-permission":          "this login or token may not merge here; it needs write access to contents and pull requests",
	"not-found":              "the pull request is not visible to this login",
	noProviderReason:         "GitHub gave no reason; see the merge box of the pull request",
	"unrecognized":           "see the merge box of the pull request",
}

var (
	saidProtection = regexp.MustCompile(`(?i)protected branch|branch protection|repository rule|required status check|status checks? (is|are)|approving review|review is required|changes must be made through|merge queue`)
	saidMethod     = regexp.MustCompile(`(?i)(merge commits|squash merges|rebase merges|squash merging|rebase merging|merge method)[^.]* (not allowed|disabled|not permitted|not enabled)`)
	saidBase       = regexp.MustCompile(`(?i)base branch was modified`)
	saidHead       = regexp.MustCompile(`(?i)head branch was modified|head sha|expected head`)
	saidMergeable  = regexp.MustCompile(`(?i)not mergeable|merge conflict|not in a mergeable state|is in (unstable|clean|dirty|draft|blocked|behind) status`)
	saidNoAuto     = regexp.MustCompile(`(?i)\bauto[- ]?merge is (not (allowed|enabled|permitted)|disabled) (for|on|in) (this|the) repository\b`)
)

// refusalReason sorts a definite refusal of a merge or of arming. A status is
// never read as more than it is: 405 alone says nothing about auto-merge.
func refusalReason(status int, said string) string {
	switch status {
	case http.StatusUnauthorized:
		return "credentials"
	case http.StatusForbidden:
		return "no-permission"
	case http.StatusNotFound:
		return "not-found"
	case http.StatusConflict:
		if saidHead.MatchString(said) {
			return "head-moved"
		}
	}
	switch {
	case said == "":
		return noProviderReason
	case saidMethod.MatchString(said):
		return "method-not-allowed"
	case saidBase.MatchString(said):
		return "base-modified"
	case saidHead.MatchString(said):
		return "head-moved"
	case saidProtection.MatchString(said):
		return "branch-protection"
	case saidMergeable.MatchString(said):
		return "not-mergeable"
	}
	return "unrecognized"
}

// arm asks GitHub to merge the exact head once its own rules are met. It is
// sent instead of the merge, never after one. Only GitHub's own statement that
// the repository does not allow auto-merge is a policy; every other refusal is
// a failure with its reason, and an answer that proves nothing stays unknown.
func (r *run) arm(pull any, n, method string) error {
	node := text(field(pull, "node_id"))
	if node == "" {
		return r.fail(5, "could not read PR #%s (node id); nothing armed", n)
	}
	res := r.write(http.MethodPost, "graphql", newObject("query", armMutation,
		"variables", newObject("id", node, "sha", r.sha, "method", strings.ToUpper(method))))
	v, err := decodeJSON(res.body)
	if !res.ok {
		return r.mergeFailure(res, 5)
	}
	errs, _ := field(v, "errors").([]any)
	request := field(v, "data.enablePullRequestAutoMerge.pullRequest.autoMergeRequest")
	switch {
	case err == nil && len(errs) == 0 && truthy(request) && text(field(v, "data.enablePullRequestAutoMerge.pullRequest.headRefOid")) == r.sha:
		r.println("Armed PR #" + n + " at " + r.sha)
		return exit(mergeArmed)
	case err == nil && len(errs) > 0 && !truthy(field(v, "data.enablePullRequestAutoMerge")):
		said := r.said(res.body)
		if len(errs) == 1 {
			kind := text(field(errs[0], "type"))
			if (kind == "" || kind == "UNPROCESSABLE") && saidNoAuto.MatchString(text(field(errs[0], "message"))) {
				return r.refuse(mergeHuman, "auto-merge-not-allowed", res.status, said)
			}
			switch kind {
			case "FORBIDDEN", "INSUFFICIENT_SCOPES":
				return r.refuse(5, "no-permission", res.status, said)
			case "NOT_FOUND":
				return r.refuse(5, "not-found", res.status, said)
			case "RATE_LIMITED":
				r.recordLimit(0)
				return exit(5)
			}
		}
		return r.refuse(5, refusalReason(res.status, said), res.status, said)
	}
	r.s.unknown = true
	r.complain("unreadable answer to arming PR #%s", n)
	return exit(1)
}

// said is GitHub's own explanation in a failed answer: one short line with
// credentials, addresses and local paths taken out, "" when there is none.
func (r *run) said(body []byte) string {
	v, err := decodeJSON(body)
	if err != nil {
		return ""
	}
	var parts []string
	add := func(v any) {
		if s := text(v); s != "" && !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	add(field(v, "message"))
	switch errs := field(v, "errors").(type) {
	case string:
		add(errs)
	case []any:
		for _, e := range errs[:min(len(errs), 3)] {
			if s, ok := e.(string); ok {
				add(s)
			} else {
				add(field(e, "message"))
			}
		}
	}
	return cleanSaid(r.s.redact(strings.Join(parts, "; ")))
}

var saidSecrets = []struct {
	pattern *regexp.Regexp
	with    string
}{
	{regexp.MustCompile(`(?i)(authorization|password|passwd|secret|token|api[_-]?key)(\s*[=:]\s*)(bearer\s+|basic\s+)?\S+`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9+/._~=-]{8,}`), "$1 [redacted]"},
	{regexp.MustCompile(`(gh[pousr]_|github_pat_|glpat-|\bsk-|xox[abposr]-|AKIA|nsec1|eyJ)[A-Za-z0-9_.=-]*`), "[redacted]"},
	{regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`), "[link]"},
	{regexp.MustCompile(`[\w.%+-]+@[\w.-]+\.[A-Za-z]{2,}`), "[address]"},
	{regexp.MustCompile(`(^|[\s"'(=:])(~|/(?:Users|home|root|private|var|tmp|opt|etc|Volumes))/[^\s"')]*`), "$1[path]"},
}

func cleanSaid(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) }), " ")
	for _, secret := range saidSecrets {
		s = secret.pattern.ReplaceAllString(s, secret.with)
	}
	if runes := []rune(s); len(runes) > saidLimit {
		s = strings.TrimSpace(string(runes[:saidLimit])) + "..."
	}
	return s
}
