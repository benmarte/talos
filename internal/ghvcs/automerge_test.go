package ghvcs

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		status int
		said   string
		want   string
	}{
		{401, "Bad credentials", "credentials"},
		{403, "Resource not accessible by integration", "no-permission"},
		{404, "Not Found", "not-found"},
		{405, "Pull Request is not mergeable", "not-mergeable"},
		{405, "Base branch was modified. Review and try the merge again.", "base-modified"},
		{405, "At least 1 approving review is required by reviewers with write access.", "branch-protection"},
		{405, "Squash merges are not allowed on this repository.", "method-not-allowed"},
		{405, "", noProviderReason},
		{405, "Something new", "unrecognized"},
		{409, "Head branch was modified. Review and try the merge again.", "head-moved"},
		// The words of an arming refusal in the answer to a merge are no policy.
		{405, "Auto merge is not allowed for this repository", "unrecognized"},
	} {
		if got := refusalReason(tc.status, tc.said); got != tc.want {
			t.Errorf("%d %q: %s, want %s", tc.status, tc.said, got, tc.want)
		}
	}
}

func TestCleanSaid(t *testing.T) {
	for in, want := range map[string]string{
		"token: abcdef0123 was refused":                  "token: [redacted] was refused",
		"Authorization: Bearer abc.def-123 no":           "Authorization: [redacted] no",
		"see https://user:pw@example.test/x?key=1 there": "see [link] there",
		"ask a.b@c.example now":                          "ask [address] now",
		"hook in /Users/someone/work failed":             "hook in [path] failed",
		"used ghp_" + strings.Repeat("Z", 36):            "used [redacted]",
		"two\nlines\x1b[31m\tand more":                   "two lines [31m and more",
		"5 of 6 required checks are expected.":           "5 of 6 required checks are expected.",
	} {
		if got := cleanSaid(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := cleanSaid(strings.Repeat("é", 500)); len([]rune(got)) != saidLimit+3 {
		t.Errorf("%d runes", len([]rune(got)))
	}
}

const (
	armedAt     = `"auto_merge":{"enabled_by":{"login":"bot"}}`
	armedAnswer = `{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"headRefOid":"` + shaA + `","autoMergeRequest":{"enabledAt":"2026-01-02T03:04:05Z"}}}}}`
	notAllowed  = `{"data":{"enablePullRequestAutoMerge":null},"errors":[{"type":"UNPROCESSABLE","message":"Auto merge is not allowed for this repository"}]}`
)

var refusalLine = regexp.MustCompile(`(?m)merge-pr: refused reason=([a-z0-9-]{1,40}) http=[0-9]{3}(?: said=(.*))?$`)

// treeRepository is a clone with an origin whose main holds one commit. The
// commit is what a pull request would be merged into and tree is its tree.
func treeRepository(t *testing.T) (dir, commit, tree string) {
	t.Helper()
	git := func(where string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...)
		cmd.Dir = where
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Skipf("git is not usable here: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, dir := t.TempDir(), t.TempDir()
	git(origin, "init", "-q", "--bare", "-b", "main")
	git(dir, "init", "-q", "-b", "main")
	git(dir, "commit", "-q", "--allow-empty", "-m", "base")
	git(dir, "remote", "add", "origin", origin)
	git(dir, "push", "-q", "origin", "main")
	return dir, git(dir, "rev-parse", "HEAD"), git(dir, "rev-parse", "HEAD^{tree}")
}

func mergedPull(commit string) string {
	return pullWith(shaA, "[]", `"merged_at":"2026-01-02T03:04:05Z","merge_commit_sha":"`+commit+`"`)
}

// TestGuardedMergeSendsOnlyWhatGitHubAllows checks the final guard of a landing:
// the merge is sent when the pull request just read is mergeable in a state
// where GitHub's own rules already let anyone merge, and in no other.
func TestGuardedMergeSendsOnlyWhatGitHubAllows(t *testing.T) {
	const labels = `[{"name":"review:approved"}]`
	pull := func(fields string) string { return pullWith(shaA, labels, fields) }
	noAuto := func(pull string) string { return strings.Replace(pull, `"auto_merge":null,`, "", 1) }
	state := func(mergeable, s string) string {
		return `"mergeable":` + mergeable + `,"mergeable_state":"` + s + `"`
	}
	issue := `{"number":7,"state":"open","labels":[{"name":"bug"}]}`
	merged := ok(`{"merged":true}`)
	for name, c := range map[string]struct {
		tree     bool
		pulls    []string // answers to GET pulls/9, the last stays
		graphql  answer
		said     string // part of the message
		reason   string // the refusal reason, "" for none
		code     int
		puts     int
		arms     int
		pullGets int      // 0: not checked
		tips     []string // live tips of main, one a read, the last stays; default shaB
	}{
		"direct clean":                      {pulls: []string{pull(state("true", "clean"))}, code: 0, puts: 1},
		"direct has_hooks":                  {pulls: []string{pull(state("true", "has_hooks"))}, code: 0, puts: 1},
		"direct blocked arms":               {pulls: []string{pull(state("true", "blocked"))}, graphql: ok(armedAnswer), code: 8, arms: 1},
		"direct blocked mergeable false":    {pulls: []string{pull(state("false", "blocked"))}, code: 5, reason: "not-mergeable", said: "mergeable=false"},
		"direct blocked mergeable string":   {pulls: []string{pull(`"mergeable":"true","mergeable_state":"blocked"`)}, code: 5, reason: "not-mergeable", said: "mergeable=unreadable"},
		"direct blocked mergeable missing":  {pulls: []string{pull(`"mergeable_state":"blocked"`)}, code: 5, reason: "not-mergeable", said: "mergeable=unreadable"},
		"direct blocked mergeable null":     {pulls: []string{pull(state("null", "blocked"))}, code: 5, reason: "mergeability-unknown", said: "mergeable_state=blocked", pullGets: mergeReads},
		"direct blocked null, then true":    {pulls: []string{pull(state("null", "blocked")), pull(state("true", "blocked"))}, graphql: ok(armedAnswer), code: 8, arms: 1, pullGets: 2},
		"direct blocked null, then false":   {pulls: []string{pull(state("null", "blocked")), pull(state("false", "blocked"))}, code: 5, reason: "not-mergeable", pullGets: 2},
		"direct clean mergeable string":     {pulls: []string{pull(`"mergeable":"true","mergeable_state":"clean"`)}, code: 5, reason: "not-mergeable"},
		"direct unknown, draft":             {pulls: []string{pull(state("null", "unknown")), strings.Replace(pull(state("true", "clean")), `"draft":false`, `"draft":true`, 1)}, code: 5, pullGets: 2},
		"direct blocked admin":              {pulls: []string{pull(state("true", "blocked") + `,"permissions":{"admin":true}`)}, graphql: ok(armedAnswer), code: 8, arms: 1},
		"direct blocked no auto":            {pulls: []string{pull(state("true", "blocked"))}, graphql: ok(notAllowed), code: 9, arms: 1, reason: "auto-merge-not-allowed"},
		"direct already armed":              {pulls: []string{pull(state("true", "clean") + "," + armedAt)}, code: 8},
		"direct armed, blocked":             {pulls: []string{pull(state("true", "blocked") + "," + armedAt)}, code: 8},
		"direct dirty":                      {pulls: []string{pull(state("false", "dirty"))}, code: 5, reason: "not-mergeable", said: "mergeable_state=dirty"},
		"direct behind":                     {pulls: []string{pull(state("true", "behind"))}, code: 5, reason: "not-mergeable", said: "mergeable_state=behind"},
		"direct draft":                      {pulls: []string{pull(state("true", "draft"))}, code: 5, reason: "not-mergeable", said: "mergeable_state=draft"},
		"direct mergeable false":            {pulls: []string{pull(state("false", "clean"))}, code: 5, reason: "not-mergeable", said: "mergeable=false"},
		"direct missing state":              {pulls: []string{pull(`"mergeable":true`)}, code: 5, reason: "not-mergeable", said: "mergeable_state=unreadable"},
		"direct odd state":                  {pulls: []string{pull(state("true", "Clean; rm -rf /"))}, code: 5, reason: "not-mergeable", said: "said=mergeable_state=unreadable"},
		"direct admin dirty":                {pulls: []string{pull(state("false", "dirty") + `,"permissions":{"admin":true}`)}, code: 5, reason: "not-mergeable"},
		"direct unknown always":             {pulls: []string{pull(state("null", "unknown"))}, code: 5, reason: "mergeability-unknown", said: "mergeable_state=unknown", pullGets: mergeReads},
		"direct mergeable null":             {pulls: []string{pull(`"mergeable":null`)}, code: 5, reason: "mergeability-unknown", pullGets: mergeReads},
		"direct unknown, clean":             {pulls: []string{pull(state("null", "unknown")), pull(state("null", "unknown")), pull(state("true", "clean"))}, code: 0, puts: 1, pullGets: 3},
		"direct unknown, blocked":           {pulls: []string{pull(state("null", "unknown")), pull(state("true", "blocked"))}, graphql: ok(armedAnswer), code: 8, arms: 1},
		"direct unknown, dirty":             {pulls: []string{pull(state("null", "unknown")), pull(state("false", "dirty"))}, code: 5, reason: "not-mergeable", pullGets: 2},
		"direct unknown, moved head":        {pulls: []string{pull(state("null", "unknown")), pullWith(shaB, labels, state("true", "clean"))}, code: 5, pullGets: 2},
		"tree unknown, moved base":          {tree: true, pulls: []string{pull(state("null", "unknown")), pull(state("true", "clean"))}, tips: []string{shaB, shaA}, code: 5, reason: "base-moved", pullGets: 2},
		"direct unknown, relabelled":        {pulls: []string{pull(state("null", "unknown")), pullWith(shaA, "[]", state("true", "clean"))}, code: 5, pullGets: 2},
		"tree blocked":                      {tree: true, pulls: []string{pull(state("true", "blocked"))}, code: 5, reason: "branch-protection", said: "mergeable_state=blocked"},
		"tree blocked armed":                {tree: true, pulls: []string{pull(state("true", "blocked") + "," + armedAt)}, code: 5, reason: "auto-merge-armed"},
		"tree clean armed":                  {tree: true, pulls: []string{pull(state("true", "clean") + "," + armedAt)}, code: 5, reason: "auto-merge-armed"},
		"tree has_hooks armed":              {tree: true, pulls: []string{pull(state("true", "has_hooks") + "," + armedAt)}, code: 5, reason: "auto-merge-armed"},
		"tree clean armed admin":            {tree: true, pulls: []string{pull(state("true", "clean") + "," + armedAt + `,"permissions":{"admin":true}`)}, code: 5, reason: "auto-merge-armed"},
		"tree unknown, then armed":          {tree: true, pulls: []string{pull(state("null", "unknown")), pull(state("true", "clean") + "," + armedAt)}, code: 5, reason: "auto-merge-armed", pullGets: 2},
		"tree unknown, relabelled":          {tree: true, pulls: []string{pull(state("null", "unknown")), pullWith(shaA, "[]", state("true", "clean"))}, code: 5, pullGets: 2},
		"tree blocked mergeable null":       {tree: true, pulls: []string{pull(state("null", "blocked"))}, code: 5, reason: "branch-protection"},
		"tree blocked admin":                {tree: true, pulls: []string{pull(state("true", "blocked") + `,"permissions":{"admin":true}`)}, code: 5, reason: "branch-protection"},
		"tree unknown":                      {tree: true, pulls: []string{pull(state("null", "unknown"))}, code: 5, reason: "mergeability-unknown", pullGets: mergeReads},
		"tree dirty":                        {tree: true, pulls: []string{pull(state("false", "dirty"))}, code: 5, reason: "not-mergeable"},
		"tree behind":                       {tree: true, pulls: []string{pull(state("true", "behind"))}, code: 5, reason: "not-mergeable"},
		"direct clean auto_merge missing":   {pulls: []string{noAuto(pull(state("true", "clean")))}, code: 0, puts: 1},
		"direct blocked auto_merge missing": {pulls: []string{noAuto(pull(state("true", "blocked")))}, graphql: ok(armedAnswer), code: 8, arms: 1},
		"tree clean auto_merge missing":     {tree: true, pulls: []string{noAuto(pull(state("true", "clean")))}, code: 5, reason: "auto-merge-unread", said: "auto_merge=missing"},
		"tree unknown, auto_merge missing":  {tree: true, pulls: []string{pull(state("null", "unknown")), noAuto(pull(state("true", "clean")))}, code: 5, reason: "auto-merge-unread", pullGets: 2},
		"tree unknown, moved head":          {tree: true, pulls: []string{pull(state("null", "unknown")), pullWith(shaB, labels, state("true", "clean"))}, code: 5, pullGets: 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			// A refusal comes before the check of the merged tree.
			env := []string{"TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=review:approved", "TALOS_MERGE_ISSUE_LABELS=bug"}
			if c.tree {
				env = append(env, "TALOS_MERGE_BASE_SHA="+shaB, "TALOS_MERGE_TREE="+strings.Repeat("c", 40))
				tips := c.tips
				if len(tips) == 0 {
					tips = []string{shaB}
				}
				refs := make([]answer, len(tips))
				for i, tip := range tips {
					refs[i] = ok(refJSON("main", tip))
				}
				f.on("GET "+repoPath+"/git/ref/heads/main", refs...)
			}
			answers := make([]answer, len(c.pulls))
			for i, body := range c.pulls {
				answers[i] = ok(body)
			}
			f.on("GET "+repoPath+"/pulls/9", answers...)
			f.on("GET "+repoPath+"/issues/7", ok(issue))
			f.on("PUT "+repoPath+"/pulls/9/merge", merged)
			f.on("POST /graphql", c.graphql)
			f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
			got := do(t, f.adapter(gitRepository(t), env...), "", "merge-pr", "9", "--sha", shaA)
			if got.code != c.code || len(f.sent("PUT ")) != c.puts || len(f.sent("POST /graphql")) != c.arms {
				t.Errorf("status %d, %d merge calls, %d arm calls; want %d, %d, %d: %s",
					got.code, len(f.sent("PUT ")), len(f.sent("POST /graphql")), c.code, c.puts, c.arms, got.message)
			}
			if c.pullGets != 0 && len(f.sent("GET "+repoPath+"/pulls/9")) != c.pullGets {
				t.Errorf("%d reads of the pull request, want %d", len(f.sent("GET "+repoPath+"/pulls/9")), c.pullGets)
			}
			for _, w := range f.sent("") {
				if w.key == "GET "+repoPath || strings.Contains(w.body, "autoMergeAllowed") || strings.Contains(w.body, "allow_auto_merge") {
					t.Errorf("the repository setting was read or changed: %s", w.key)
				}
				if strings.HasPrefix(w.key, "PUT "+repoPath+" ") || strings.HasPrefix(w.key, "PATCH ") {
					t.Errorf("a setting was written: %s", w.key)
				}
			}
			if c.reason != "" {
				m := refusalLine.FindStringSubmatch(got.message)
				if m == nil || m[1] != c.reason {
					t.Errorf("refusal %q, want reason %s", got.message, c.reason)
				}
			}
			if !strings.Contains(got.message, c.said) {
				t.Errorf("message %q lacks %q", got.message, c.said)
			}
			if c.reason == "mergeability-unknown" && !strings.Contains(got.message, "run again") {
				t.Errorf("no hint: %q", got.message)
			}
		})
	}
}

// TestGuardedTreeMerge sends the tested tree where GitHub's own rules allow it,
// never defers it, and checks the landed tree afterwards.
func TestGuardedTreeMerge(t *testing.T) {
	issue := `{"number":7,"state":"open","labels":[{"name":"bug"}]}`
	for name, fields := range map[string]string{
		"clean":           cleanFields,
		"auto_merge null": cleanFields + `,"auto_merge":null`,
		"has_hooks":       `"mergeable":true,"mergeable_state":"has_hooks"`,
		"unstable":        `"mergeable":true,"mergeable_state":"unstable"`,
		"admin is moot":   cleanFields + `,"permissions":{"admin":true}`,
	} {
		for _, wrongTree := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				dir, commit, tree := treeRepository(t)
				if wrongTree {
					tree = strings.Repeat("d", 40)
				}
				f := withChecks(newFixture(t), runJSON("test", "completed", "success"), "")
				f.on("GET "+repoPath+"/pulls/9", ok(pullWith(shaA, `[{"name":"review:approved"}]`, fields)), ok(mergedPull(commit)))
				f.on("GET "+repoPath+"/issues/7", ok(issue))
				f.on("GET "+repoPath+"/git/ref/heads/main", ok(refJSON("main", shaB)))
				f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
				f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
				a := f.adapter(dir, "TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=review:approved", "TALOS_MERGE_ISSUE_LABELS=bug", "TALOS_CFG_MERGE_REQUIRED_CHECKS=test", "TALOS_MERGE_BASE_SHA="+shaB, "TALOS_MERGE_TREE="+tree)
				got := do(t, a, "", "merge-pr", "9", "--sha", shaA)
				want := 0
				if wrongTree {
					want = 6
				}
				if got.code != want || len(f.sent("PUT ")) != 1 || len(f.sent("POST /graphql")) != 0 {
					t.Errorf("status %d (want %d), %d merge calls, %d arm calls: %s", got.code, want, len(f.sent("PUT ")), len(f.sent("POST /graphql")), got.message)
				}
			})
		}
	}
}

// refJSON is GitHub's answer to GET git/ref/heads/<branch>.
func refJSON(branch, sha string) string {
	return `{"ref":"refs/heads/` + branch + `","node_id":"REF_1","object":{"sha":"` + sha + `","type":"commit"}}`
}

// TestGuardedMergeReadsTheLiveBaseTip: the expected base is compared with the
// commit the base branch points at now, never with the pull request's base.sha,
// which GitHub leaves at the commit it recorded when the branch advances.
func TestGuardedMergeReadsTheLiveBaseTip(t *testing.T) {
	const labels = `[{"name":"review:approved"}]`
	old, current := shaB, strings.Repeat("e", 40) // pullWith's base.sha is shaB
	issue := `{"number":7,"state":"open","labels":[{"name":"bug"}]}`
	env := func(base, tree string) []string {
		return []string{"TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=review:approved", "TALOS_MERGE_ISSUE_LABELS=bug",
			"TALOS_MERGE_BASE_SHA=" + base, "TALOS_MERGE_TREE=" + tree}
	}

	t.Run("stale base.sha, live tip is the expected base", func(t *testing.T) {
		dir, commit, tree := treeRepository(t)
		f := newFixture(t)
		f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, labels)), ok(mergedPull(commit)))
		f.on("GET "+repoPath+"/issues/7", ok(issue))
		f.on("GET "+repoPath+"/git/ref/heads/main", ok(refJSON("main", current)))
		f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
		f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
		got := do(t, f.adapter(dir, env(current, tree)...), "", "merge-pr", "9", "--sha", shaA)
		if got.code != 0 || len(f.sent("PUT ")) != 1 || len(f.sent("GET "+repoPath+"/git/ref/heads/main")) != 1 {
			t.Errorf("status %d, %d merge calls, %d tip reads: %s", got.code, len(f.sent("PUT ")),
				len(f.sent("GET "+repoPath+"/git/ref/heads/main")), got.message)
		}
	})

	tree := strings.Repeat("c", 40)
	for name, c := range map[string]struct {
		expected string
		tip      answer
		reason   string
	}{
		"base moved":                  {current, ok(refJSON("main", strings.Repeat("d", 40))), "base-moved"},
		"stale base.sha, tip old":     {current, ok(refJSON("main", old)), "base-moved"},
		"base.sha matches, tip moved": {old, ok(refJSON("main", current)), "base-moved"},
		"tip not found":               {current, refused(404, `{"message":"Not Found","token":"`+fakeToken+`"}`), "base-unverified"},
		"tip read fails":              {current, refused(500, `{"message":"boom"}`), "base-unverified"},
		"tip not json":                {current, ok(`<html>`), "base-unverified"},
		"tip of another branch":       {current, ok(refJSON("main2", current)), "base-unverified"},
		"tip is a list":               {current, ok(`[` + refJSON("main", current) + `]`), "base-unverified"},
		"tip is a tag object":         {current, ok(strings.Replace(refJSON("main", current), `"commit"`, `"tag"`, 1)), "base-unverified"},
		"tip sha missing":             {current, ok(`{"ref":"refs/heads/main","object":{"type":"commit"}}`), "base-unverified"},
		"tip sha malformed":           {current, ok(refJSON("main", "E"+current[1:])), "base-unverified"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, labels)))
			f.on("GET "+repoPath+"/issues/7", ok(issue))
			f.on("GET "+repoPath+"/git/ref/heads/main", c.tip)
			f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
			got := do(t, f.adapter(gitRepository(t), env(c.expected, tree)...), "", "merge-pr", "9", "--sha", shaA)
			if got.code != 5 || len(f.sent("PUT ")) != 0 || len(f.sent("POST ")) != 0 {
				t.Errorf("status %d, %d merge calls, %d posts: %s", got.code, len(f.sent("PUT ")), len(f.sent("POST ")), got.message)
			}
			if m := refusalLine.FindStringSubmatch(got.message); m == nil || m[1] != c.reason || m[2] != "" {
				t.Errorf("refusal %q, want reason %s and nothing GitHub said", got.message, c.reason)
			}
			if strings.Contains(got.message, "boom") || strings.Contains(got.message, "Not Found") {
				t.Errorf("provider text passed on: %q", got.message)
			}
		})
	}

	t.Run("a base branch with a slash", func(t *testing.T) {
		const base = "release/v1.2+x"
		f := newFixture(t)
		pull := strings.Replace(pullJSON(shaA, labels), `"ref":"main"`, `"ref":"`+base+`"`, 1)
		f.on("GET "+repoPath+"/pulls/9", ok(pull))
		f.on("GET "+repoPath+"/issues/7", ok(issue))
		f.on("GET "+repoPath+"/git/ref/heads/release/v1.2%2Bx", ok(refJSON(base, current)))
		// The merge is answered as not done, so that no landed tree is checked.
		f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":false}`))
		a, err := New(Options{
			Dir: gitRepository(t), Repo: "acme/widget", Base: base, Token: fakeToken,
			Env:    append([]string{"TALOS_RETRY_SLEEP_SCALE=0"}, env(current, tree)...),
			Client: &http.Client{Transport: f},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := do(t, a, "", "merge-pr", "9", "--sha", shaA)
		if got.code != 5 || len(f.sent("PUT ")) != 1 || len(f.sent("GET "+repoPath+"/git/ref/heads/release/v1.2%2Bx")) != 1 {
			t.Errorf("status %d, %d merge calls: %s", got.code, len(f.sent("PUT ")), got.message)
		}
		// The ref of a branch whose name only starts the same is no answer.
		f = newFixture(t)
		f.on("GET "+repoPath+"/pulls/9", ok(pull))
		f.on("GET "+repoPath+"/issues/7", ok(issue))
		f.on("GET "+repoPath+"/git/ref/heads/release/v1.2%2Bx", ok(refJSON("release", current)))
		a, _ = New(Options{
			Dir: gitRepository(t), Repo: "acme/widget", Base: base, Token: fakeToken,
			Env:    append([]string{"TALOS_RETRY_SLEEP_SCALE=0"}, env(current, tree)...),
			Client: &http.Client{Transport: f},
		})
		got = do(t, a, "", "merge-pr", "9", "--sha", shaA)
		if m := refusalLine.FindStringSubmatch(got.message); got.code != 5 || len(f.sent("PUT ")) != 0 || m == nil || m[1] != "base-unverified" {
			t.Errorf("status %d, %d merge calls: %s", got.code, len(f.sent("PUT ")), got.message)
		}
	})

	t.Run("a direct merge reads no tip", func(t *testing.T) {
		f := newFixture(t)
		f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, labels)))
		f.on("GET "+repoPath+"/issues/7", ok(issue))
		f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
		f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
		a := f.adapter(gitRepository(t), "TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=review:approved", "TALOS_MERGE_ISSUE_LABELS=bug")
		if got := do(t, a, "", "merge-pr", "9", "--sha", shaA); got.code != 0 || len(f.sent("PUT ")) != 1 {
			t.Errorf("status %d: %s", got.code, got.message)
		}
	})
}

// withChecks answers the reads of the checks at the pinned head.
func withChecks(f *fixture, runs, statuses string) *fixture {
	count := func(list string) int { return strings.Count(list, `"mark"`) }
	f.on("GET "+repoPath+"/commits/"+shaA+"/check-runs?per_page=100", ok(fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, count(runs), runs)))
	f.on("GET "+repoPath+"/commits/"+shaA+"/status", ok(fmt.Sprintf(`{"total_count":%d,"statuses":[%s]}`, count(statuses), statuses)))
	return f
}

// TestGuardedMergeOfUnstable sends an unstable pull request only when the
// required checks at the pinned head are all green, read just now.
func TestGuardedMergeOfUnstable(t *testing.T) {
	pass, fail, wait := runJSON("test", "completed", "success"), runJSON("lint", "completed", "failure"), runJSON("slow", "queued", "")
	skipped := runJSON("opt", "completed", "skipped")
	unstable := pullWith(shaA, `[{"name":"review:approved"}]`, `"mergeable":true,"mergeable_state":"unstable"`)
	admin := pullWith(shaA, `[{"name":"review:approved"}]`, `"mergeable":true,"mergeable_state":"unstable","permissions":{"admin":true}`)
	for name, c := range map[string]struct {
		pull     string
		required string // merge.required_checks
		runs     string
		statuses string
		broken   bool // the check read fails
		code     int
		reason   string
	}{
		"required green":            {unstable, "test\nlint", pass + "," + runJSON("lint", "completed", "success"), "", false, 0, ""},
		"required green, extra red": {unstable, "test", pass + "," + fail, "", false, 0, ""},
		"required status green":     {unstable, "test\nlegacy", pass, `{"mark":1,"context":"legacy","state":"success"}`, false, 0, ""},
		"required failing":          {unstable, "test\nlint", pass + "," + fail, "", false, 5, "branch-protection"},
		"required failing, admin":   {admin, "test\nlint", pass + "," + fail, "", false, 5, "branch-protection"},
		"required pending":          {unstable, "test\nslow", pass + "," + wait, "", false, 5, "branch-protection"},
		"required missing":          {unstable, "test\nabsent", pass, "", false, 5, "branch-protection"},
		"check read fails":          {unstable, "test", pass, "", true, 5, "mergeability-unknown"},
		"every check green":         {unstable, "", pass + "," + runJSON("lint", "completed", "success"), "", false, 0, ""},
		"every check, one failing":  {unstable, "", pass + "," + fail, "", false, 5, "branch-protection"},
		"every check, one pending":  {unstable, "", pass + "," + wait, "", false, 5, "branch-protection"},
		"every check, one skipped":  {unstable, "", pass + "," + skipped, "", false, 5, "branch-protection"},
		"no checks at all":          {unstable, "", "", "", false, 5, "branch-protection"},
		"no checks at all, admin":   {admin, "", "", "", false, 5, "branch-protection"},
		"every check, read fails":   {unstable, "", pass, "", true, 5, "mergeability-unknown"},
	} {
		for _, tree := range []bool{false, true} {
			if tree && c.code == 0 {
				continue // a landed tree is checked in TestGuardedTreeMerge
			}
			t.Run(fmt.Sprintf("%s tree=%t", name, tree), func(t *testing.T) {
				f := withChecks(newFixture(t), c.runs, c.statuses)
				if c.broken {
					f.on("GET "+repoPath+"/commits/"+shaA+"/check-runs?per_page=100", refused(500, ""))
				}
				f.on("GET "+repoPath+"/pulls/9", ok(c.pull))
				f.on("GET "+repoPath+"/issues/7", ok(`{"number":7,"state":"open","labels":[{"name":"bug"}]}`))
				f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
				f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
				env := []string{"TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=review:approved", "TALOS_MERGE_ISSUE_LABELS=bug",
					"TALOS_CFG_MERGE_REQUIRED_CHECKS=" + c.required}
				if tree {
					env = append(env, "TALOS_MERGE_BASE_SHA="+shaB, "TALOS_MERGE_TREE="+strings.Repeat("c", 40))
					f.on("GET "+repoPath+"/git/ref/heads/main", ok(refJSON("main", shaB)))
				}
				got := do(t, f.adapter(gitRepository(t), env...), "", "merge-pr", "9", "--sha", shaA)
				puts := len(f.sent("PUT "))
				if got.code != c.code || puts != map[bool]int{true: 1}[c.code == 0] || len(f.sent("POST ")) != 0 {
					t.Errorf("status %d, %d merge calls, %d posts; want status %d: %s", got.code, puts, len(f.sent("POST ")), c.code, got.message)
				}
				if c.reason != "" {
					if m := refusalLine.FindStringSubmatch(got.message); m == nil || m[1] != c.reason {
						t.Errorf("refusal %q, want reason %s", got.message, c.reason)
					}
				}
			})
		}
	}
}
