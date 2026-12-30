package router

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// test-branch-prefix-adoption.sh AC1/AC2/AC5 (#1073): a pull request on any
// conventional branch prefix is collected as its issue's pull request, as fix/
// and feat/ always were; an unlisted prefix such as wip/ is not.
func TestRetiredIEveryConventionalBranchPrefixIsAdopted(t *testing.T) {
	o, err := CollectOptionsFromLookup(config(`{}`), Resolved{BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"fix", "feat", "refactor", "chore", "docs", "test", "perf", "ci", "build", "style", "wip"} {
		f := provider(nil, map[string]string{
			"list-prs.json":    asJSON([]row{prRow(107, prefix+"/issue-7-x", "qa:pass")}),
			"list-issues.json": asJSON([]row{issueRow(7, DevLabel)}), "list-needs-owner.rc": "2",
			"pr-head.json": headA + "\n", "pr-is-draft.rc": "1", "check-approval-sha.rc": "0", "pr-checks-required.rc": "0",
		})
		s, err := f.reads().Collect(context.Background(), o)
		if err != nil {
			t.Fatalf("%s: %v", prefix, err)
		}
		adopted := false
		for _, p := range s.PRs {
			adopted = adopted || p.N == 107 && p.Issue == 7
		}
		if adopted != (prefix != "wip") {
			t.Errorf("%s/issue-7-x: adopted=%v, state %s", prefix, adopted, s.JSON())
		}
	}
}

// test-blocked-resume-freeform-1129.sh AC6/AC7 (#1129): an untargeted next
// passes over a blocked pull request: to a later pull request's stage, which
// the summary names with its own pull request, and to an in-flight issue.
func TestRetiredIBlockedPRIsPassedOver(t *testing.T) {
	blocked := []Mark{{"PR", 12}}
	for _, c := range []struct {
		name  string
		state State
		want  string
	}{
		{"AC6 a later pull request", State{PRs: []PR{onePR(12, 9, PRBlocked), onePR(14, 11, StageQA)}, Blocked: blocked},
			"action=dispatch stage=qa pr=14 issue=11"},
		{"AC7 an in-flight issue", State{PRs: []PR{onePR(12, 9, PRBlocked)}, Inflight: []int{21}, Blocked: blocked},
			"action=dispatch stage=developer issue=21"},
	} {
		f := provider([]testIssue{issue(21, DevLabel)}, map[string]string{"view-issue.json": `{"body": ""}`, "check-attempt.21.rc": "0"})
		r := &Router{Reads: f.reads(), Options: RouteOptions{MaxParallel: 2}}
		got, err := r.Next(context.Background(), &c.state)
		equalText(t, c.name, answer(t, got, err), c.want)
	}
	for stage, want := range map[string]string{StageQA: "next: dispatch qa on PR #14 (#11)", PRMerge: "next: merge PR #14 (#11)"} {
		where := Where(&State{PRs: []PR{onePR(12, 9, PRBlocked), onePR(14, 11, stage)}, Blocked: blocked})
		equalText(t, "AC6 the summary of "+stage, where[len(where)-1], want)
	}
}

// test-next-lease-gaps-1158.sh AC1, AC2, AC6, AC7, AC9: the ready walk passes
// over an issue another run leases, even a p0 one; an unleased draft PR keeps its
// draft wait; a full cap that other runs' leases fill makes an unleased PR wait on
// the cap, a draft one too; a PR whose stage is itself a wait keeps that wait.
func TestRetiredILeasedWorkAndTheCap(t *testing.T) {
	for _, c := range []struct {
		name   string
		state  State
		leased []int
		max    int
		want   string
	}{
		{"AC1 a leased ready issue is passed over", State{Queued: []int{5, 6}}, []int{5}, 4, "action=dispatch stage=validator issue=6"},
		{"AC2 a leased p0 issue is passed over", State{Queued: []int{5, 6}, Priority: map[int]int{5: 0}}, []int{5}, 4,
			"action=dispatch stage=validator issue=6"},
		{"AC6 an unleased draft PR keeps its draft wait", State{PRs: []PR{onePR(70, 7, PRReady)}}, nil, 4, "action=wait reason=draft pr=70 issue=7"},
		{"AC7 an unleased PR waits on a full cap", State{PRs: []PR{onePR(70, 7, StageQA)}}, []int{8, 9}, 2, "action=wait reason=cap held=8,9"},
		{"AC7 an unleased PR ready to merge waits on a full cap", State{PRs: []PR{onePR(70, 7, PRMerge)}}, []int{8, 9}, 2, "action=wait reason=cap held=8,9"},
		{"AC7 an unleased draft PR waits on a full cap", State{PRs: []PR{onePR(70, 7, PRReady)}}, []int{8, 9}, 2, "action=wait reason=cap held=8,9"},
		{"AC9 a wait stage is kept at a full cap", State{PRs: []PR{onePR(70, 7, PRHumanMerge)}}, []int{8, 9}, 2, "action=wait reason=human-merge pr=70 issue=7"},
		// test-next-pr-side-lease-1133.sh AC2, AC3: with the only PR leased, or a
		// leased answered owner PR, the walk goes on to the next work.
		{"1133 AC2 the only PR leased", State{PRs: []PR{onePR(20, 18, StageQA)}, Queued: []int{81}}, []int{18}, 4,
			"action=dispatch stage=validator issue=81"},
		{"1133 AC3 a leased answered owner PR", State{PRs: []PR{askedPR(20, 18, StageQA), onePR(22, 72, StageQA)},
			Owners: []OwnerEntry{ask(18, "", "answered", "which db?")}}, []int{18}, 4, "action=dispatch stage=qa pr=22 issue=72"},
	} {
		f := provider([]testIssue{issue(5, ReadyLabel, "p0"), issue(6, ReadyLabel), issue(81, ReadyLabel)}, map[string]string{"view-issue.json": `{"body": ""}`})
		r := &Router{Reads: f.reads(), Options: RouteOptions{MaxParallel: c.max, Leased: c.leased}}
		got, err := r.Next(context.Background(), &c.state)
		equalText(t, c.name, answer(t, got, err), c.want)
	}
}

// These tests carry over the user-visible behaviour of retired shell tests for
// the router (tests/retired-audit.tsv names each one), with the same inputs
// and expected outcomes.

// test-batching-834.sh AC2/AC4 (#834, #1651): a member waits reason=batched
// while its lead is open, targeted or not, and is dispatched once the lead is
// finished. Azure reports a finished work item as Closed, Done or Removed.
func TestRetiredIBatchedMemberWaitsUntilTheLeadIsFinished(t *testing.T) {
	member := issue(6, ReadyLabel).text("<p>small one</p>\nBatched into: #5\n")
	for _, c := range []struct {
		lead, target, want string
	}{
		{"Active", "6", "action=wait reason=batched"},
		{"Active", "", "action=wait reason=batched"},
		{"Closed", "6", "action=dispatch stage=validator issue=6"},
		{"Done", "6", "action=dispatch stage=validator issue=6"},
		{"Removed", "6", "action=dispatch stage=validator issue=6"},
		{"Done", "", "action=dispatch stage=validator issue=6"},
	} {
		lead := issue(5)
		lead.state = c.lead
		got := runIssueCase(t, issueCase{name: "batched", state: State{Queued: []int{6}}, issues: []testIssue{member, lead}, issue: c.target})
		if len(got) < 2 || got[1] != "out: "+c.want {
			t.Errorf("lead %s, target %q: %q, want %q", c.lead, c.target, strings.Join(got, " | "), c.want)
		}
	}
}

// test-ci-park-resume.sh AC74: while a pull request is parked on CI, the
// status line names the external wait and how long it has run, not a stage.
func TestRetiredIParkedCIWaitShowsElapsedTime(t *testing.T) {
	s := &State{PRs: []PR{{N: 12, Issue: 9, Stage: PRCI, CI: &PRWait{Parked: true, Seconds: 30, Gate: "qa"}}}}
	lines := strings.Join(Where(s), "\n")
	if !strings.Contains(lines, "waiting: CI PR #12 (#9) 30s") {
		t.Fatalf("status does not show the CI wait:\n%s", lines)
	}
	if strings.Contains(lines, "PR #12 (#9) at") {
		t.Fatalf("a parked CI wait is shown as a stage:\n%s", lines)
	}
}

// retiredIUpload is an upload note for one picture named by sha, and the file
// it lists, as the designer's upload writes them.
func retiredIUpload(t *testing.T, sha string) (url, note string) {
	t.Helper()
	name := strings.Repeat(sha, 64) + "-a.png"
	url = "https://x.test/" + name
	data, err := json.Marshal(map[string]any{"p": []any{map[string]any{"n": name, "u": url, "i": true, "w": 1280, "x": ""}}})
	if err != nil {
		t.Fatal(err)
	}
	var packed bytes.Buffer
	z := zlib.NewWriter(&packed)
	if _, err := z.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return url, "<!-- talos:design-state " + base64.StdEncoding.EncodeToString(packed.Bytes()) + " -->"
}

// retiredIRevision is revisionOf, and whether it refused the text.
func retiredIRevision(body, picture string, described bool) (r *revision, refused bool) {
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(unverified); !ok {
				panic(v)
			}
			r, refused = nil, true
		}
	}()
	return revisionOf(body, picture, described), false
}

// test-design-approval.sh, "what an edit does to an approval" (#1563): the
// revision the owner approves binds every attached file by the hash of its
// content and every word of the visible text; a threat model right below the
// design (or an agent line above it) keeps the approval, anything else added
// does not; a description counts every word, whatever it quotes; an example
// that looks like a threat model hides nothing below it; an upload the design
// does not show, a second Design section or an open fence is refused.
func TestRetiredIDesignRevisionBindsAttachmentsAndText(t *testing.T) {
	const threat = "\n\n## Threat model\nNone."
	a, na := retiredIUpload(t, "a")
	b, nb := retiredIUpload(t, "b")
	spec := func(url string) string {
		return "**PM spec:** x\n\n## Design\nkind: ui\n\nDesign v1\n\n![a.png](" + url + ")"
	}
	sha := func(body, picture string, described bool) string {
		t.Helper()
		r, refused := retiredIRevision(body, picture, described)
		if r == nil || refused {
			t.Fatalf("no revision of %q (refused %t)", body, refused)
		}
		return r.sha
	}
	keeps := func(rev *revision, body, picture string, description bool) bool {
		t.Helper()
		return requestedRevision(body, picture, request{sha: rev.sha, note: object{"body": rev.snapshot}}, description) != nil
	}

	one := sha(spec(a), na, false)
	if one == sha(strings.ReplaceAll(spec(a), "\n\n", "\n"), na, false) {
		t.Error("a change of layout keeps the revision")
	}
	if one == sha(spec(b), nb, false) {
		t.Error("another attachment keeps the revision")
	}
	if one == sha(strings.Replace(spec(a), "**PM spec:** x", "**PM spec:** y", 1), na, false) {
		t.Error("a change of the spec's words keeps the revision")
	}
	// The same words with another attached file: only the file tells them apart.
	unlinked := "**PM spec:** x\n\n## Design\nkind: ui\n\nA design."
	if sha(unlinked, na, false) == sha(unlinked, nb, false) {
		t.Error("another attachment under the same words keeps the revision")
	}
	rev, _ := retiredIRevision(spec(a), na, false)
	if !keeps(rev, spec(a)+threat, na, false) || !keeps(rev, "**Agent:** threat\n\n"+spec(a)+threat, na, false) {
		t.Error("a threat model below, or an agent line above, loses the approval")
	}
	for _, more := range []string{"\n\n## Notes\nx", "\n# Notes", "\n![b](https://x.test/b.png)", "\nkind: ui\nnew", threat} {
		if keeps(rev, spec(a)+threat+more, na, false) {
			t.Errorf("%q added below the threat model keeps the approval", more)
		}
	}
	if keeps(rev, spec(a)+"\nMore design."+threat, na, false) {
		t.Error("more design above the threat model keeps the approval")
	}

	// A description: every word counts, whatever it quotes.
	words := "Intro.\n\n## Design\nkind: flow\n\nThe label says **PM spec:** here."
	seen, _ := retiredIRevision(words, "", true)
	if seen == nil || seen.sha == sha(strings.Replace(words, "Intro", "Other", 1), "", true) ||
		seen.sha == sha(strings.Replace(words, "kind: flow", "kind: flow\nmore", 1), "", true) {
		t.Fatal("a description's words are not all in its revision")
	}
	if !keeps(seen, words+threat, "", true) || !keeps(seen, "**PM spec:** "+words+threat, "", false) {
		t.Error("a reviewed description repeated with a threat model loses the approval")
	}
	for name, body := range map[string]string{"more words": "**PM spec:** " + words + " More." + threat, "a new scope": "**PM spec:** New scope. " + words + threat} {
		if keeps(seen, body, "", false) {
			t.Errorf("%s keeps the approval of the description", name)
		}
	}
	if keeps(seen, "**PM spec:** "+words+threat, na, false) {
		t.Error("a new attachment keeps the approval of the description")
	}
	if r, refused := retiredIRevision("An ordinary issue.\n\n```\nopen", "", true); r != nil || refused {
		t.Error("an ordinary issue has a revision")
	}

	// An example that looks like a threat model hides nothing below it.
	for _, example := range []string{"<pre>\n## Threat model\n</pre>\nVisible %s.", "```\n## Threat model\n```\nVisible %s."} {
		for _, form := range []struct {
			lead      string
			described bool
		}{{"", true}, {"**PM spec:** ", false}} {
			text := form.lead + "Intro.\n\n## Design\nkind: flow\n" + example
			rev, _ := retiredIRevision(strings.Replace(text, "%s", "one", 1), "", form.described)
			if rev == nil || !strings.Contains(rev.design, "Visible one.") {
				t.Fatalf("%q: the design hides what is below the example", text)
			}
			if keeps(rev, strings.Replace(text, "%s", "two", 1), "", form.described) || !keeps(rev, strings.Replace(text, "%s", "one", 1)+threat, "", form.described) {
				t.Errorf("%q: an edit below the example is not seen", text)
			}
		}
	}
	if _, refused := retiredIRevision(spec(a), nb, false); !refused {
		t.Error("an upload the design does not show is accepted")
	}
	for _, broken := range []string{spec(a) + "\n\n## Design\nkind: flow\nsecond", spec(a) + "\n\n```\nopen"} {
		if _, refused := retiredIRevision(broken, na, false); !refused {
			t.Errorf("an ambiguous boundary is accepted: %q", broken)
		}
	}
}

// test-design-batch.sh (#1563): with design.approval owner, a batch lead (#22)
// goes to the developer only when no member design is waiting: a member
// without a design holds nothing; one nobody approved (or only put up for
// review) holds the lead by name, on the issue; an approved member releases
// it, and its key is part of the evidence; a membership list or a member that
// cannot be read holds the lead and is never taken for "no member" or "no
// design"; a fix round is not held and does not read the members.
func TestRetiredIBatchLeadWaitsForItsMembersDesigns(t *testing.T) {
	// The designer is off, as in the retired test: the lead has no design of its own.
	policy := policyOf(t, `{"roles": {"designer": false, "pm_skip_when_spec_present": false}}`)
	lead := &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{said("talos", 1, designSpec)}}
	route := func(files map[string]string, s State) (string, *fakeProvider, map[int]string) {
		t.Helper()
		all := map[string]string{"view-issue.22.json": lead.json(), "check-attempt.rc": "0", "read-attempt.json": "stage= count=0 total=0\n"}
		for k, v := range files {
			all[k] = v
		}
		f := provider(nil, all)
		r := &Router{Policy: policy, Reads: f.reads(), Options: RouteOptions{Issue: 22, MaxParallel: 4, DesignApproval: "owner", Evidence: true}}
		got, err := r.Next(context.Background(), &s)
		return answer(t, got, err), f, got.Evidence.DesignMembers
	}
	const developer, held = "action=dispatch stage=developer issue=22", "action=wait reason=owner issue=22 on=issue hint=design-member:23"
	plain := &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{said("talos", 1, designSpec)}}
	waiting := requestedDesign(t)
	approved := requestedDesign(t)
	approved.act("owner", 3, "add", designApprove)

	if got, _, _ := route(map[string]string{"batch-members.json": "23\n", "view-issue.23.json": plain.json()}, State{}); got != developer {
		t.Errorf("a member without a design holds the lead: %s", got)
	}
	if got, _, _ := route(map[string]string{"batch-members.json": "23\n25\n", "view-issue.23.json": waiting.json(), "view-issue.25.json": plain.json()}, State{}); got != held {
		t.Errorf("a member design nobody approved: %s, want %s", got, held)
	}
	got, _, members := route(map[string]string{"batch-members.json": "23\n", "view-issue.23.json": approved.json()}, State{})
	if got != developer || members[22] != "23 "+approved.gate(t).Key()+"\n" {
		t.Errorf("an approved member design: %s, evidence %q", got, members)
	}
	approved.specs[0]["body"], approved.specs[0]["updatedAt"] = designSpec+flowDesign("admin"), "2026-10-03T00:09:00Z"
	if got, _, _ := route(map[string]string{"batch-members.json": "23\n", "view-issue.23.json": approved.json()}, State{}); got != held {
		t.Errorf("an edited member design is still approved: %s", got)
	}
	for name, files := range map[string]map[string]string{
		"a failed list":  {"batch-members.rc": "1"},
		"a garbled list": {"batch-members.json": "23 x\n"},
	} {
		if got, _, _ := route(files, State{}); got != "action=wait reason=owner issue=22 hint=design-members-unread" {
			t.Errorf("%s is taken for no members: %s", name, got)
		}
	}
	if got, _, _ := route(map[string]string{"batch-members.json": "23\n", "view-issue.23.rc": "1"}, State{}); got != "action=wait reason=owner issue=22 hint=design-member-unread:23" {
		t.Errorf("an unreadable member is taken for no design: %s", got)
	}
	got, f, _ := route(map[string]string{"batch-members.json": "23\n", "view-issue.23.json": waiting.json()}, State{PRs: []PR{onePR(12, 22, StageQA)}})
	if got != developer || f.count("batch-members") != 0 {
		t.Errorf("a fix round: %s, %d member reads", got, f.count("batch-members"))
	}

	// It holds only its lead: the walk goes on to the next issue.
	f = provider(nil, map[string]string{"view-issue.22.json": lead.json(), "view-issue.24.json": plain.json(), "check-attempt.rc": "0",
		"read-attempt.json": "stage= count=0 total=0\n", "batch-members.22.json": "23\n", "batch-members.24.json": "", "view-issue.23.json": waiting.json()})
	r := &Router{Policy: policy, Reads: f.reads(), Options: RouteOptions{MaxParallel: 4, DesignApproval: "owner"}}
	next, err := r.Next(context.Background(), &State{Queued: []int{22, 24}})
	if line := answer(t, next, err); line != "action=dispatch stage=developer issue=24" {
		t.Errorf("a held lead stops the walk: %s", line)
	}
	next, err = r.Next(context.Background(), &State{Queued: []int{22}})
	if line := answer(t, next, err); line != held {
		t.Errorf("alone in the queue, the lead's wait is %s, want %s", line, held)
	}

	// Without the owner gate a member design holds nothing, and no member is read.
	f = provider(nil, map[string]string{"view-issue.22.json": lead.json(), "check-attempt.rc": "0", "read-attempt.json": "stage= count=0 total=0\n",
		"batch-members.json": "23\n", "view-issue.23.json": waiting.json()})
	r = &Router{Policy: policy, Reads: f.reads(), Options: RouteOptions{Issue: 22, MaxParallel: 4}}
	next, err = r.Next(context.Background(), &State{})
	if line := answer(t, next, err); line != developer || f.count("batch-members") != 0 {
		t.Errorf("without the owner gate: %s, %d member reads", line, f.count("batch-members"))
	}
}

// test-design-providers.sh, "a design in the description": the author of the
// description cannot approve its design, nor can anyone while that author is
// unknown, and nobody is asked. Somebody else's description is put up for
// review and can be approved; the same text posted as a PM spec with a threat
// model keeps the approval, another design in that spec does not. An ordinary
// issue needs no known author.
func TestRetiredIDesignInTheDescription(t *testing.T) {
	words := "Login flow.\n- [ ] AC1 (prose: flow diagram) A valid login starts a session." + flowDesign("session")
	d := &designIssue{labels: []string{DevLabel}, trust: true}
	body, writer := words, "owner"
	doc := func() []byte {
		var o map[string]any
		if err := json.Unmarshal([]byte(d.json()), &o); err != nil {
			t.Fatal(err)
		}
		o["body"], o["author"] = body, map[string]any{"login": writer}
		if len(d.specs) == 0 {
			o["comments"] = []any{}
		}
		return []byte(asJSON(o))
	}
	expect := func(what string, state DesignState, hint string) {
		t.Helper()
		g, err := OwnerDesignGate(doc())
		if err != nil {
			t.Fatal(err)
		}
		if g.State != state || g.Hint != hint {
			t.Errorf("%s: %s %q (%s), want %s %q", what, g.State, g.Hint, g.Reason, state, hint)
		}
	}
	sync := func(minute int) string {
		t.Helper()
		note, remove, add, err := OwnerPlan(doc(), false)
		if err != nil {
			t.Fatal(err)
		}
		if note != "" {
			d.notes = append(d.notes, said("talos", minute, note))
		}
		for _, l := range remove {
			d.act("talos", minute, "remove", l)
		}
		for _, l := range add {
			d.act("talos", minute, "add", l)
		}
		return note
	}
	expect("the author of the description", DesignWaiting, "design-identity")
	writer = ""
	expect("an unknown author", DesignWaiting, "design-identity")
	if note := sync(1); note != "" || len(d.events) != 0 {
		t.Errorf("somebody was asked: note %q, events %v", note, d.events)
	}
	writer = "reporter"
	if note := sync(2); !strings.Contains(note, "talos:owner-design request=") {
		t.Errorf("somebody else's description was not put up for review: %q", note)
	}
	expect("somebody else's description", DesignWaiting, "design-review")
	d.act("owner", 3, "add", designApprove)
	expect("the owner's label", DesignApproved, "")
	d.specs = []row{said("talos", 4, "**PM spec:** "+words+"\n\n## Threat model\nNone beyond the session.")}
	expect("the same text as a PM spec with a threat model", DesignApproved, "")
	if note := sync(5); note != "" {
		t.Errorf("a second request: %q", note)
	}
	d.specs = []row{said("talos", 6, "**PM spec:** Login flow."+flowDesign("admin")+"\n\n## Threat model\nNone beyond the session.")}
	if g, err := OwnerDesignGate(doc()); err != nil || g.State == DesignApproved {
		t.Errorf("another design in that spec kept the approval: %v, %v", g.State, err)
	}
	d.specs, body, writer = nil, "Login flow.", ""
	expect("an ordinary issue", DesignMissing, "")
}

// retiredIGate is issue 22's owner gate with design.approvers set to approvers
// and, when author is not empty, the description written by author.
type retiredIGate struct {
	*designIssue
	approvers    []string
	body, author string
}

func (g *retiredIGate) doc(t *testing.T) []byte {
	t.Helper()
	var o map[string]any
	if err := json.Unmarshal([]byte(g.json()), &o); err != nil {
		t.Fatal(err)
	}
	o["design_owner"].(map[string]any)["approvers"] = g.approvers
	if g.author != "" {
		o["body"], o["author"] = g.body, map[string]any{"login": g.author}
	}
	if len(g.specs) == 0 {
		o["comments"] = []any{}
	}
	return []byte(asJSON(o))
}

func (g *retiredIGate) expect(t *testing.T, what string, state DesignState, hint string) {
	t.Helper()
	got, err := OwnerDesignGate(g.doc(t))
	if err != nil {
		t.Fatal(err)
	}
	if got.State != state || got.Hint != hint {
		t.Errorf("%s: %s %q (%s), want %s %q", what, got.State, got.Hint, got.Reason, state, hint)
	}
}

// sync does what the driver does with OwnerPlan and returns the note.
func (g *retiredIGate) sync(t *testing.T, minute int) string {
	t.Helper()
	note, remove, add, err := OwnerPlan(g.doc(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if note != "" {
		g.notes = append(g.notes, said("talos", minute, note))
	}
	for _, l := range remove {
		g.act("talos", minute, "remove", l)
	}
	for _, l := range add {
		g.act("talos", minute, "add", l)
	}
	return note
}

func (g *retiredIGate) requests() int {
	n := 0
	for _, note := range g.notes {
		if strings.Contains(note["body"].(string), "talos:owner-design request=") {
			n++
		}
	}
	return n
}

// test-design-trust.sh: what counts as the owner's decision under
// design.approval: owner, and what only looks like one: the agents' or a
// stranger's label, one no person is on record for, a decision on an earlier
// design, an objection somebody else took back, an approver who wrote the
// design. Logins compare without regard to case, and a second approver's
// independent approval outlives a threat-model repost.
func TestRetiredIOwnerDecisionTrust(t *testing.T) {
	asked := func(approvers ...string) *retiredIGate {
		t.Helper()
		g := &retiredIGate{designIssue: newDesignIssue("session"), approvers: approvers}
		g.sync(t, 2)
		g.expect(t, "a requested design", DesignWaiting, "design-review")
		return g
	}
	for _, who := range []string{"talos", "stranger"} {
		g := asked("owner")
		g.act(who, 3, "add", designApprove)
		g.expect(t, "design:approved by "+who, DesignWaiting, "design-approver")
		if g.sync(t, 4); !slices.Contains(g.labels, designApprove) {
			t.Errorf("design:approved by %s: Talos took the label off: %q", who, g.labels)
		}
	}
	g := asked("owner")
	g.act("owner", 3, "add", designApprove)
	g.events[len(g.events)-1]["human"] = false // an app or a bot that acts as the owner
	g.expect(t, "an app that acts for the owner", DesignWaiting, "design-approver")
	g.act("owner", 4, "add", designApprove)
	g.expect(t, "the owner settles it with a label of their own", DesignApproved, "")

	g = asked("Owner")
	g.act("owner", 3, "add", designApprove)
	g.expect(t, "logins compare without regard to case", DesignApproved, "")

	g = asked("owner")
	g.act("owner", 3, "add", designApprove)
	g.specs = append(g.specs, said("talos", 4, designSpec+flowDesign("mfa")))
	g.sync(t, 5)
	g.expect(t, "an approval does not move on to the next design", DesignWaiting, "design-review")
	if slices.Contains(g.labels, designApprove) {
		t.Errorf("the approval of the earlier design is still on: %q", g.labels)
	}
	g.specs = append(g.specs, said("talos", 6, designSpec+flowDesign("session")))
	g.sync(t, 7)
	g.expect(t, "going back to the old text is asked again", DesignWaiting, "design-review")
	if n := g.requests(); n != 3 {
		t.Errorf("going back to the old text: %d requests, want 3", n)
	}

	g = asked("owner")
	g.act("owner", 3, "add", designApprove)
	g.act("owner", 4, "add", designChanges)
	g.act("talos", 5, "remove", designChanges)
	g.expect(t, "an objection stands until an approver takes it back", DesignWaiting, "design-approver")
	g.act("owner", 6, "add", designChanges)
	g.act("owner", 7, "remove", designChanges)
	g.expect(t, "which the approver can do", DesignApproved, "")

	g = &retiredIGate{designIssue: newDesignIssue("session"), approvers: []string{}}
	g.expect(t, "without design.approvers", DesignWaiting, "design-setup")
	if note := g.sync(t, 2); note != "" || len(g.events) != 0 {
		t.Errorf("without design.approvers somebody was asked: %q, %v", note, g.events)
	}
	g.approvers = []string{"talos"}
	g.expect(t, "the agents' account as the approver", DesignWaiting, "design-identity")

	spec := said("owner", 1, designSpec+flowDesign("session"))
	g = &retiredIGate{designIssue: &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{spec}}, approvers: []string{"owner"}}
	g.expect(t, "the author of the spec that holds the design", DesignWaiting, "design-identity")
	g.approvers = []string{"owner", "second"}
	g.sync(t, 2)
	g.expect(t, "another approver can review the spec", DesignWaiting, "design-review")
	g.act("second", 3, "add", designApprove)
	g.expect(t, "the second approver", DesignApproved, "")
	g.specs = append(g.specs, said("talos", 4, designSpec+flowDesign("session")+"\n\n## Threat model\nNone."))
	g.expect(t, "the independent approval survives the repost", DesignApproved, "")
	g.act("second", 5, "remove", designApprove)
	g.act("owner", 6, "add", designApprove)
	g.expect(t, "the original author after a threat-model repost", DesignWaiting, "design-approver")
	g.act("owner", 7, "remove", designApprove)
	g.act("second", 8, "add", designApprove)
	g.expect(t, "the second approver still can", DesignApproved, "")
	if n := g.requests(); n != 1 {
		t.Errorf("%d requests, want all on one", n)
	}

	g = &retiredIGate{designIssue: &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{spec, said("talos", 2, designSpec+flowDesign("mfa"))}}, approvers: []string{"owner"}}
	g.sync(t, 3)
	g.expect(t, "a replacement design gets a review", DesignWaiting, "design-review")
	g.act("owner", 4, "add", designApprove)
	g.expect(t, "the author of a different earlier design", DesignApproved, "")

	words := "login\n\n**Acceptance criteria:**\n\n- [ ] AC1 a valid login starts a session (test)" + flowDesign("session")
	g = &retiredIGate{designIssue: &designIssue{labels: []string{DevLabel}, trust: true}, approvers: []string{"owner", "second"}, body: words, author: "Owner"}
	g.sync(t, 1)
	g.expect(t, "a description is put up for the other approver", DesignWaiting, "design-review")
	g.act("owner", 2, "add", designApprove)
	g.expect(t, "its author", DesignWaiting, "design-approver")
	g.act("owner", 3, "remove", designApprove)
	g.act("second", 4, "add", designApprove)
	g.expect(t, "the other approver", DesignApproved, "")
	g.specs = []row{said("talos", 5, "**PM spec:** "+words+"\n\n## Threat model\nNone.")}
	g.expect(t, "that approval outlives the threat model", DesignApproved, "")
	g.act("second", 6, "remove", designApprove)
	g.act("owner", 7, "add", designApprove)
	g.expect(t, "a PM spec that repeats the description", DesignWaiting, "design-approver")
}

// test-designer-stage.sh AC1-AC4, AC6 (#1658): with roles.designer unset or
// false a spec goes to the developer as before; with it on, a spec with no
// "## Design" line goes to the designer first (pipeline.stages may name it),
// one with a design goes on, and with a risk area the designer comes before
// threat. An issue with an open pull request gets the developer, never the
// designer. A designer that already ran on this spec is not sent again
// (design-unresolved); a changed spec sends it again.
func TestRetiredIDesignerStageRouting(t *testing.T) {
	const spec = "**PM spec:** login\n\n**Acceptance criteria:**\n- [ ] AC1 a login with a bad MFA code is refused (test)\n\n" +
		"**Goal:** harden the auth/authz/MFA path.\n\n**Tests:** `tests/test-login.sh`"
	const designed = spec + "\n\n## Design\nkind: flow\n\n```mermaid\nflowchart LR\n  login --> mfa{code ok?}\n```\n\nThe MFA check moves before the session."
	route := func(designer, pipeline, body, attempt string, risk bool, state State) string {
		t.Helper()
		roles := `"validator": true, "planner": false, "pm": true, "pm_skip_when_spec_present": false`
		if designer != "" {
			roles += `, "designer": ` + designer
		}
		if pipeline == "" {
			pipeline = "{}"
		}
		doc := asJSON(row{"comments": []row{{"body": body, "author": row{"login": "x"}}}})
		f := provider(nil, map[string]string{
			"view-issue.json": asJSON(row{"labels": labelRows([]string{DevLabel})}), "has-spec.rc": "0",
			"read-attempt.json": attempt, "view-issue.22.spec.json": doc, "batch-members.rc": "0", "check-attempt.rc": "0",
		})
		o := RouteOptions{Issue: 22, MaxParallel: 4}
		if risk {
			o.RiskAreas = []string{"auth/authz/MFA"}
		}
		r := &Router{Policy: policyOf(t, `{"roles": {`+roles+`}, "pipeline": `+pipeline+`}`), Reads: f.reads(), Options: o}
		got, err := r.IssueSide(context.Background(), &state)
		return answer(t, got, err)
	}
	const none = "stage= count=0 total=0\n"
	designer, developer, threat := "action=dispatch stage=designer issue=22", "action=dispatch stage=developer issue=22", "action=dispatch stage=threat issue=22"
	for _, c := range []struct {
		name, designer, pipeline, body, attempt string
		risk                                    bool
		state                                   State
		want                                    string
	}{
		{"AC1 roles.designer unset", "", "", spec, none, false, State{}, developer},
		{"AC1 roles.designer false", "false", "", spec, none, false, State{}, developer},
		{"AC2 a spec with no ## Design line", "true", "", spec, none, false, State{}, designer},
		{"AC2 pipeline.stages names the designer", "true", `{"stages": ["validator", "pm", "designer", "developer", "reviewer", "qa"]}`, spec, none, false, State{}, designer},
		{"AC2 a spec with a ## Design line", "true", "", designed, none, false, State{}, developer},
		{"AC3 the designer before threat", "true", "", spec, none, true, State{}, designer},
		{"AC3 threat once the spec has its design", "true", "", designed, none, true, State{}, threat},
		{"AC4 an open PR gets the developer", "true", "", spec, none, false, State{PRs: []PR{onePR(12, 22, StageQA)}}, developer},
		{"AC6 a changed spec sends the designer again", "true", "", spec + "\nRevised by the owner.", "stage=designer count=1 total=1 key=" + specKey(object{"comments": []any{object{"body": spec}}}) + "\n", false, State{}, designer},
	} {
		if got := route(c.designer, c.pipeline, c.body, c.attempt, c.risk, c.state); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	key := specKey(object{"comments": []any{object{"body": spec}}})
	if got := route("true", "", spec, "stage=designer count=1 total=1 key="+key+"\n", false, State{}); got != "stop reason=design-unresolved issue=22" {
		t.Errorf("AC6 the designer is sent on the same spec again: %s", got)
	}
}

// test-fix-on-first-findings.sh AC1 and AC5 (#833): with
// roles.fix_on_first_findings on, a non-draft PR walks docs, reviewer,
// security, adversarial and only then qa; with the key off qa comes first; a
// draft PR waits on the same stages either way.
func TestRetiredIFixOnFirstFindingsOrdersQALast(t *testing.T) {
	const every = "qa,docs,reviewer,security,adversarial"
	fixFirst := func(o *CollectOptions) { o.FixOnFirstFindings = true }
	walk := []struct{ labels, want string }{
		{"", "docs"},
		{"docs:done", "reviewer"},
		{"docs:done,review:approved", "security"},
		{"docs:done,review:approved,security:approved", "adversarial"},
		{"docs:done,review:approved,security:approved,adversarial:approved", "qa"},
		{allApprovals, "merge"},
	}
	for _, step := range walk {
		stageCase{name: "key on " + step.labels, labels: step.labels, roles: every, set: fixFirst, want: step.want}.check(t)
	}
	stageCase{name: "key off", roles: every, want: "qa"}.check(t)
	stageCase{name: "key off, the review roles done", labels: "docs:done,review:approved,security:approved,adversarial:approved", roles: every, want: "qa"}.check(t)
	for _, labels := range []string{"", "docs:done,review:approved,security:approved,adversarial:approved"} {
		on, _ := stageCase{labels: labels, roles: every, draft: true, set: fixFirst}.collect(t)
		off, _ := stageCase{labels: labels, roles: every, draft: true}.collect(t)
		if on.Stage != off.Stage {
			t.Errorf("a draft with %q: %s with the key, %s without", labels, on.Stage, off.Stage)
		}
	}
}

// test-findings-parked.sh AC2 and AC4: issues.findings_label (default
// talos:findings) is one of the labels that hold an issue out of routing, next
// to issues.skip_labels; "" opts out and leaves only the skip labels.
func TestRetiredIFindingsLabelParksAnIssue(t *testing.T) {
	for policy, want := range map[string][]string{
		`{}`:                                  {BlockedLabel, "wontfix", "talos:findings"},
		`{"issues":{"findings_label":""}}`:    {BlockedLabel, "wontfix"},
		`{"issues":{"findings_label":"x:y"}}`: {BlockedLabel, "wontfix", "x:y"},
	} {
		o, err := RouteOptionsFromLookup(config(policy))
		if err != nil || !slices.Equal(o.SkipLabels, want) {
			t.Errorf("%s: skip labels %q, %v; want %q", policy, o.SkipLabels, err, want)
		}
	}
}

// test-draft-complete-qa-fresh.sh (#689): once the draft is made ready, a
// qa:pass that is current at the head skips QA and the PR goes to the merge arm
// (AC1, AC2); a qa:pass stamped at an older sha (AC3), no qa:pass (AC4), or a
// check-approval-sha read that fails without naming a stale role (AC5) still
// gives QA, never the merge.
func TestRetiredIFreshQAPassSkipsQAOnTheReadyPR(t *testing.T) {
	type files = map[string]string
	const noQA = "docs:done,review:approved,security:approved,adversarial:approved"
	for _, c := range []stageCase{
		{name: "AC1/AC2 fresh qa:pass on the PR made ready", labels: allApprovals, want: "merge"},
		{name: "AC1 fresh qa:pass on the draft goes to ready", labels: allApprovals, draft: true, want: "ready"},
		{name: "AC3 stale qa:pass", labels: allApprovals, files: files{
			"check-approval-sha.7.stale-list.rc": "1", "check-approval-sha.7.stale-list.json": "stale role=qa label=qa:pass\n"}, want: "qa"},
		{name: "AC4 no qa:pass", labels: noQA, want: "qa"},
	} {
		t.Run(c.name, c.check)
	}
	// AC5: natively a failed approval read fails the collect closed (the run
	// stops state-unavailable, as the shell test's unreadable-labels case did)
	// instead of routing on it: the PR never reaches the merge arm unproven.
	pr := with(with(prRow(7, "fix/issue-3", strings.Split(allApprovals, ",")...), "headRefOid", headA), "isCrossRepository", false)
	for _, rc := range []string{"1", "3"} {
		f := provider(nil, map[string]string{
			"list-prs.json": asJSON([]row{pr}), "list-issues.json": "[]", "list-needs-owner.json": "[]",
			"check-approval-sha.rc": rc, "pr-mergeable.rc": "0", "pr-checks-required.rc": "0", "pr-files.rc": "0", "required-roles.rc": "0",
		})
		s, err := f.reads().Collect(context.Background(), CollectOptions{Policy: policyOf(t, "{}"), MergeAuto: true, BaseBranch: "main",
			TalosLabels: DefaultTalosLabels(), BranchPrefixes: DefaultBranchPrefixes()})
		if err == nil {
			t.Errorf("AC5 check-approval-sha exit %s: collected %+v, want the read to fail closed", rc, s.PRs)
		}
	}
}
