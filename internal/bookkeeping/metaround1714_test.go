package bookkeeping

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	checklist "github.com/benmarte/talos/internal/review"
)

// #1714: a fix round that answers only PR-body findings is judged by the
// provider's readback of the same pull request at the same head, line by line,
// never by the head alone and never by an unrelated edit.

const (
	bodyFinding  = "- [Important] PR-body:1 — the criteria are classified as the wrong kind"
	line2Finding = "- [Important] PR-body:2 — How to revert omits the flag"
	titleFinding = "- [Important] PR-title:1 — the title names the wrong issue"
	codeFinding  = "- [Important] internal/x/x.go:3 — the map is written while nil"
	unchangedEnd = "reason=fix-round-unchanged-head pr=57 issue=42"
)

func reviewSummary(t *testing.T, role string, lines ...string) []byte {
	t.Helper()
	block, err := roleFindings(role, []byte("CHANGES: findings\n"+strings.Join(lines, "\n")+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	return block
}

func prView(title, body string) string {
	raw, err := json.Marshal(map[string]any{"number": 57, "title": title, "body": body, "headRefOid": headA})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func metaWorld(t *testing.T, views ...answer) *world {
	t.Helper()
	w := newWorld(t)
	w.say("pr-head", headA)
	w.answers["view-pr"] = views
	return w
}

func openMetaRound(t *testing.T, w *world, summary []byte) *Round {
	t.Helper()
	r := &Round{Issue: 42, PR: 57, Stage: "reviewer", Summary: summary}
	if s := w.keeper(t).OpenRound(t.Context(), r); s.Kind != StepDevelop {
		t.Fatalf("the round did not open: %+v", s)
	}
	return r
}

func metaRecordGone(t *testing.T, w *world) bool {
	t.Helper()
	path, ok := w.keeper(t).stateFile("talos-meta-round", 57)
	if !ok {
		t.Fatal("no state path")
	}
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

// rereviewPosts are the comments that carry the re-review marker for headA.
func rereviewPosts(w *world) []string {
	var posts []string
	for _, line := range w.journal {
		if strings.HasPrefix(line, "comment-pr 57") {
			if body := w.bodies[line]; strings.HasSuffix(body, checklist.RereviewMarker(headA, []string{"reviewer", "adversarial"})+"\n") {
				posts = append(posts, body)
			}
		}
	}
	return posts
}

// The reported case: the body line the reviewer asked about changed at the
// same head, and a restart came between the edit and the close. The round is
// counted once, the readback it started from survives the restart, the close
// does not stop, nothing is approved, one re-review marker voids the judging
// roles' approvals, and the next pass is a fresh review: the developer is not
// replayed, and a second close of the same round stops as today.
func TestMetadataRoundChangedGoesToFreshReview(t *testing.T) {
	w := metaWorld(t, answer{out: prView("T", "old")}, answer{out: prView("T", "new")})
	key := "record-attempt 42 reviewer --idempotency-key reviewer-" + headA
	opened := openMetaRound(t, w, reviewSummary(t, "reviewer", bodyFinding))
	same(t, "the developer is told to answer by the body", w.keeper(t).BodyOnly(opened), true)
	same(t, "attempt counted", w.calls(key), 1)
	same(t, "readback before the round", w.calls("view-pr"), 1)
	record, err := os.ReadFile(w.env.StateDir + "/talos-meta-round.57")
	if err != nil || strings.Contains(string(record), "old") {
		t.Fatalf("the record keeps text, or is missing: %q %v", record, err)
	}

	// Restart: another run resumes the kept round and closes it.
	s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true)
	if !ok || s.Round == nil || !s.Round.Resumed {
		t.Fatalf("the kept round was not resumed: %+v %v", s, ok)
	}
	if open := w.keeper(t).OpenRound(t.Context(), s.Round); open.Kind != StepDevelop {
		t.Fatalf("the resumed round did not open: %+v", open)
	}
	same(t, "the replay is not a new attempt", w.calls(key), 1)
	same(t, "the replay keeps the first readback", w.calls("view-pr"), 1)

	closed := w.keeper(t).CloseRound(t.Context(), s.Round)
	same(t, "kind", closed.Kind, StepNext)
	same(t, "line", closed.Line, "")
	same(t, "no PR block", w.calls("label-pr 57 --add pipeline:blocked"), 0)
	same(t, "no issue block", w.calls("label-issue 42 --add pipeline:blocked"), 0)
	for _, write := range []string{"post-approval", "approve-pr", "label-pr 57 --add review:approved", "post-verdict"} {
		same(t, "no "+write, w.calls(write), 0)
	}
	same(t, "one comment, the re-review marker", w.calls("comment-pr"), 1)
	same(t, "re-review marker", len(rereviewPosts(w)), 1)
	if !metaRecordGone(t, w) {
		t.Error("the readback record outlived the verified round")
	}
	if _, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); ok {
		t.Error("the developer would be replayed instead of a fresh review")
	}
	again := w.keeper(t).CloseRound(t.Context(), s.Round)
	same(t, "a second close proves nothing new", again.Line, unchangedEnd)
	same(t, "still one marker", w.calls("comment-pr"), 1)
}

// A metadata round that changed nothing the reviewer asked about stops as
// before: an unchanged or whitespace-only edit, an edit elsewhere in the body
// or the title, a line moved by an edit above it, a named line that cannot be
// told apart, a readback that fails before or after the round, or a code
// finding among them. A round that names the title stops whatever changed: no
// adapter edits a title, so only a PR-body round is ever judged by readback.
// None writes a re-review marker.
func TestMetadataRoundWithoutRequestedDeltaStops(t *testing.T) {
	unavailable := answer{err: &failure{code: 1, text: "unavailable"}}
	two := "first claim\nHow to revert: drop it"
	for name, tc := range map[string]struct {
		summary []string
		views   []answer
	}{
		"unchanged body":          {[]string{bodyFinding}, []answer{{out: prView("T", "old")}}},
		"whitespace-only body":    {[]string{bodyFinding}, []answer{{out: prView("T", "old")}, {out: prView("T", "  old \r\n\n")}}},
		"title only, unchanged":   {[]string{titleFinding}, []answer{{out: prView("T one", "b")}, {out: prView(" T\tone ", "b")}}},
		"title only, changed":     {[]string{titleFinding}, []answer{{out: prView("T", "old")}, {out: prView("T2", "old")}}},
		"unrelated title edit":    {[]string{bodyFinding}, []answer{{out: prView("T", "old")}, {out: prView("T2", "old")}}},
		"unrelated body edit":     {[]string{titleFinding}, []answer{{out: prView("T", "old")}, {out: prView("T", "new")}}},
		"body and title, both":    {[]string{bodyFinding, titleFinding}, []answer{{out: prView("T", "old")}, {out: prView("T2", "new")}}},
		"other body line edited":  {[]string{line2Finding}, []answer{{out: prView("T", two)}, {out: prView("T", "changed claim\nHow to revert: drop it")}}},
		"named line only moved":   {[]string{line2Finding}, []answer{{out: prView("T", two)}, {out: prView("T", "new first line\n"+two)}}},
		"named line blank":        {[]string{line2Finding}, []answer{{out: prView("T", "a\n \nb")}, {out: prView("T", "a\nc\nb")}}},
		"named line past the end": {[]string{line2Finding}, []answer{{out: prView("T", "only")}, {out: prView("T", "new")}}},
		"named line repeated":     {[]string{bodyFinding}, []answer{{out: prView("T", "same\nsame")}, {out: prView("T", "new\nsame")}}},
		"body and title, body":    {[]string{titleFinding, bodyFinding}, []answer{{out: prView("T", "old")}, {out: prView("T", "new")}}},
		"readback fails after":    {[]string{bodyFinding}, []answer{{out: prView("T", "old")}, unavailable}},
		"readback fails before":   {[]string{bodyFinding}, []answer{unavailable, {out: prView("T", "new")}}},
		"other head read back":    {[]string{bodyFinding}, []answer{{out: prView("T", "old")}, {out: strings.Replace(prView("T", "new"), headA, headB, 1)}}},
		"body is null":            {[]string{bodyFinding}, []answer{{out: prView("T", "old")}, {out: strings.Replace(prView("T", "new"), `"new"`, "null", 1)}}},
		"code finding mixed in":   {[]string{bodyFinding, codeFinding}, []answer{{out: prView("T", "old")}, {out: prView("T", "new")}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := metaWorld(t, tc.views...)
			r := openMetaRound(t, w, reviewSummary(t, "reviewer", tc.summary...))
			if name == "readback fails before" && w.keeper(t).BodyOnly(r) {
				t.Error("told to skip the commit with no readback to judge the body by")
			}
			s := w.keeper(t).CloseRound(t.Context(), r)
			same(t, "line", s.Line, unchangedEnd)
			same(t, "blocked", w.calls("label-pr 57 --add pipeline:blocked"), 1)
			same(t, "no re-review marker", w.calls("comment-pr"), 0)
		})
	}

	// A round with a code or a title finding is never read back at all, and
	// leaves no record: it is the backstop's alone.
	for name, summary := range map[string][]string{
		"body and code":  {bodyFinding, codeFinding},
		"title only":     {titleFinding},
		"body and title": {bodyFinding, titleFinding},
	} {
		t.Run("no readback: "+name, func(t *testing.T) {
			w := metaWorld(t, answer{out: prView("T", "old")}, answer{out: prView("T2", "new")})
			r := openMetaRound(t, w, reviewSummary(t, "reviewer", summary...))
			same(t, "no record", metaRecordGone(t, w), true)
			same(t, "not told to skip the commit", w.keeper(t).BodyOnly(r), false)
			same(t, "line", w.keeper(t).CloseRound(t.Context(), r).Line, unchangedEnd)
			same(t, "no readback", w.calls("view-pr"), 0)
			same(t, "no re-review marker", w.calls("comment-pr"), 0)
		})
	}
}

// A PR-body round whose developer pushed a commit is no metadata round: the
// head moved, so the close takes the normal path, with no stop and no marker.
func TestMetadataRoundWithCommitTakesNormalPath(t *testing.T) {
	w := metaWorld(t, answer{out: prView("T", "old")}, answer{out: prView("T", "new")})
	r := openMetaRound(t, w, reviewSummary(t, "reviewer", bodyFinding))
	w.answers["pr-head"] = []answer{{out: headB}}
	w.keeper(t).dropRound(57) // Settle's drop, before the close
	s := w.keeper(t).CloseRound(t.Context(), r)
	same(t, "kind", s.Kind, StepNext)
	same(t, "line", s.Line, "")
	same(t, "no block", w.calls("label-pr 57 --add pipeline:blocked"), 0)
	same(t, "no re-review marker", w.calls("comment-pr"), 0)
	// The next run spends the record: every approval is judged by the new head.
	if _, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); ok {
		t.Error("a moved head was held")
	}
	same(t, "record spent", metaRecordGone(t, w), true)
	same(t, "still no marker", w.calls("comment-pr"), 0)
}

// The named line changed, other lines stayed: that is the answer, whatever
// else moved. GitLab and Azure DevOps keep the description in `description`.
func TestMetadataRoundNamedLineChanged(t *testing.T) {
	two := "first claim\nHow to revert: drop it"
	for name, tc := range map[string]struct {
		provider string
		before   string
		after    string
	}{
		"github body":        {"github", prView("T", two), prView("T", "first claim\nHow to revert: drop it and unset the flag")},
		"gitlab description": {"gitlab", `{"title":"T","description":"first claim\nHow to revert: drop it","body":"x","sha":"` + headA + `"}`, `{"title":"T","description":"first claim\nHow to revert: unset the flag","body":"x","sha":"` + headA + `"}`},
		"azure description":  {"azure", `{"title":"T","description":"first claim\nHow to revert: drop it","lastMergeSourceCommit":{"commitId":"` + headA + `"}}`, `{"title":"T","description":"first claim\nHow to revert: unset the flag","lastMergeSourceCommit":{"commitId":"` + headA + `"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			w := metaWorld(t, answer{out: tc.before}, answer{out: tc.after})
			w.cfg["vcs.review"] = tc.provider
			r := openMetaRound(t, w, reviewSummary(t, "reviewer", line2Finding))
			s := w.keeper(t).CloseRound(t.Context(), r)
			if s.Kind != StepNext || s.Line != "" || len(rereviewPosts(w)) != 1 {
				t.Fatalf("the changed line stopped: %+v %v", s, w.journal)
			}
		})
	}
	// Azure DevOps' answer has no `body`, and GitLab's `body` is not read.
	for name, view := range map[string]string{
		"azure body only":  `{"title":"T","body":"first claim\nHow to revert: drop it"}`,
		"unknown provider": prView("T", two),
	} {
		t.Run(name, func(t *testing.T) {
			w := metaWorld(t, answer{out: view}, answer{out: view})
			w.cfg["vcs.review"] = map[string]string{"azure body only": "azure", "unknown provider": "file"}[name]
			r := openMetaRound(t, w, reviewSummary(t, "reviewer", line2Finding))
			same(t, "line", w.keeper(t).CloseRound(t.Context(), r).Line, unchangedEnd)
		})
	}
}

// A second metadata round on the same head is counted again and needs a change
// of its own: the first round's delta does not carry over.
func TestMetadataRoundRepeatedWithoutChangeStops(t *testing.T) {
	w := metaWorld(t, answer{out: prView("T", "old")}, answer{out: prView("T", "new")})
	w.answers["read-attempt"] = []answer{{out: "stage= count=0 total=0"}, {out: "stage=reviewer count=1 total=1 key=reviewer-" + headA}}
	summary := reviewSummary(t, "reviewer", bodyFinding)
	r := openMetaRound(t, w, summary)
	if s := w.keeper(t).CloseRound(t.Context(), r); s.Kind != StepNext {
		t.Fatalf("the changed body stopped: %+v", s)
	}
	r = openMetaRound(t, w, summary)
	same(t, "the second round is counted", w.calls("record-attempt 42 reviewer --idempotency-key reviewer-"+headA+".2"), 1)
	s := w.keeper(t).CloseRound(t.Context(), r)
	same(t, "no new delta", s.Line, unchangedEnd)
	same(t, "blocked", w.calls("label-pr 57 --add pipeline:blocked"), 1)
	same(t, "one marker, for the first round", w.calls("comment-pr"), 1)
}

// The run ended after the developer's result was settled and before the
// round's close (the kept round is gone, the record is not). The next run
// finishes the check before it routes the pull request: a changed line gets its
// marker, once, and the pull request is routed again; an unchanged one gets the
// backstop's stop unless the run's own stop came first; a readback that cannot
// be made stops the run and keeps the record; a new head spends it.
func TestMetadataRoundSettledBeforeCloseIsCheckedOnRestart(t *testing.T) {
	settled := func(t *testing.T, views ...answer) *world {
		t.Helper()
		w := metaWorld(t, views...)
		openMetaRound(t, w, reviewSummary(t, "reviewer", bodyFinding))
		w.keeper(t).dropRound(57) // Settle's drop; the close never ran
		w.say("current-user", "bot")
		w.say("read-comments 57", thread(t))
		return w
	}

	t.Run("changed", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")}, answer{out: prView("T", "new")})
		s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true)
		if !ok || s.Kind != StepNext || s.Round != nil {
			t.Fatalf("not routed again: %+v %v", s, ok)
		}
		same(t, "marker", len(rereviewPosts(w)), 1)
		same(t, "record spent", metaRecordGone(t, w), true)
		if _, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); ok {
			t.Error("a spent record was checked again")
		}
		same(t, "no block", w.calls("label-pr 57 --add pipeline:blocked"), 0)
	})

	t.Run("changed, marker already posted", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")}, answer{out: prView("T", "new")})
		m, ok := w.keeper(t).readMeta(57)
		if !ok {
			t.Fatal("no record")
		}
		w.answers["read-comments 57"] = []answer{{out: thread(t, rereviewText(m))}}
		if s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); !ok || s.Kind != StepNext {
			t.Fatalf("not routed again: %+v %v", s, ok)
		}
		same(t, "not posted twice", w.calls("comment-pr"), 0)
		same(t, "record spent", metaRecordGone(t, w), true)
	})

	t.Run("unchanged", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")})
		s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true)
		if !ok || s.Line != unchangedEnd {
			t.Fatalf("the backstop was skipped: %+v %v", s, ok)
		}
		same(t, "blocked", w.calls("label-pr 57 --add pipeline:blocked"), 1)
		same(t, "no marker", w.calls("comment-pr"), 0)
		same(t, "record spent", metaRecordGone(t, w), true)
	})

	t.Run("unchanged after the developer's own stop", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")})
		w.keeper(t).metaStopped(57)
		if s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); ok {
			t.Fatalf("stopped a second time: %+v", s)
		}
		same(t, "no block", w.calls("label-pr 57 --add pipeline:blocked"), 0)
		same(t, "record spent", metaRecordGone(t, w), true)
	})

	t.Run("readback unavailable", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")}, answer{err: &failure{code: 1, text: "unavailable"}})
		s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true)
		if !ok || s.Kind != StepStop || !strings.Contains(s.Line, "detail=meta-readback-unavailable") {
			t.Fatalf("an unread pull request was routed: %+v %v", s, ok)
		}
		same(t, "record kept", metaRecordGone(t, w), false)
		same(t, "no marker", w.calls("comment-pr"), 0)
	})

	t.Run("new head", func(t *testing.T) {
		w := settled(t, answer{out: prView("T", "old")})
		w.answers["pr-head"] = []answer{{out: headB}}
		if s, ok := w.keeper(t).ResumeRound(t.Context(), 57, 42, true); ok {
			t.Fatalf("a new head was held: %+v", s)
		}
		same(t, "record spent", metaRecordGone(t, w), true)
		same(t, "no marker", w.calls("comment-pr"), 0)
	})
}

// Only a summary of reviewer frames whose every finding names a PR-body site
// is a metadata round; the ask is the lines those sites name. A PR-title site
// anywhere makes it none.
func TestMetadataAsk(t *testing.T) {
	driver := func(finding string) []byte {
		block, err := roleFindings("reviewer", []byte(`{"version":1,"role":"reviewer","verdict":"CHANGES","summary":"1","evidence":["`+finding+`"]}`))
		if err != nil {
			t.Fatal(err)
		}
		return block
	}
	body := reviewSummary(t, "reviewer", bodyFinding)
	two := func(second []byte) []byte { return append(append(append([]byte{}, body...), '\n'), second...) }
	none := metaAsk{}
	for name, tc := range map[string]struct {
		round Round
		want  metaAsk
	}{
		"body":               {Round{Stage: "reviewer", Head: headA, Summary: body}, metaAsk{lines: []int{1}}},
		"title":              {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", titleFinding)}, none},
		"title and body":     {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", titleFinding, bodyFinding)}, none},
		"driver result":      {Round{Stage: "reviewer", Head: headA, Summary: driver(line2Finding)}, metaAsk{lines: []int{2}}},
		"driver title":       {Round{Stage: "reviewer", Head: headA, Summary: driver(titleFinding)}, none},
		"two reviewer runs":  {Round{Stage: "reviewer", Head: headA, Summary: two(reviewSummary(t, "reviewer", line2Finding))}, metaAsk{lines: []int{1, 2}}},
		"a later title run":  {Round{Stage: "reviewer", Head: headA, Summary: two(reviewSummary(t, "reviewer", titleFinding))}, none},
		"line range":         {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", "- [Important] PR-body:3-4 — both claims are wrong", line2Finding)}, metaAsk{lines: []int{2, 3, 4}}},
		"range too long":     {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", "- [Important] PR-body:1-40 — all of it")}, none},
		"title line 2":       {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", "- [Important] PR-title:2 — no such line")}, none},
		"code finding":       {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", bodyFinding, codeFinding)}, none},
		"unread finding":     {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer", bodyFinding, "- [Important] PR-body — no line")}, none},
		"no finding":         {Round{Stage: "reviewer", Head: headA, Summary: reviewSummary(t, "reviewer")}, none},
		"security frame":     {Round{Stage: "reviewer", Head: headA, Summary: append(append([]byte{}, body...), reviewSummary(t, "security", bodyFinding)...)}, none},
		"security stage":     {Round{Stage: "security", Head: headA, Summary: reviewSummary(t, "security", bodyFinding)}, none},
		"red CI":             {Round{Stage: "reviewer", Head: headA, Red: "checks", Summary: body}, none},
		"merge conflict":     {Round{Stage: "reviewer", Head: headA, Conflict: true, Summary: body}, none},
		"text after a frame": {Round{Stage: "reviewer", Head: headA, Summary: append(append([]byte{}, body...), "Fix it and push.\n"...)}, none},
		"cut-off frame":      {Round{Stage: "reviewer", Head: headA, Summary: body[:len(body)-5]}, none},
		"no head":            {Round{Stage: "reviewer", Summary: body}, none},
	} {
		got, ok := metadataAsk(&tc.round)
		if !ok {
			got = metaAsk{}
		}
		if !reflect.DeepEqual(got, tc.want) || ok != (len(tc.want.lines) > 0) {
			t.Errorf("%s: got %+v %v, want %+v", name, got, ok, tc.want)
		}
	}
}
