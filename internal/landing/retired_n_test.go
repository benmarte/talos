package landing

import (
	"reflect"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// post-merge bookkeeping (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes.

// test-talos-post-merge-closing-822.sh AC2: a part-of merge comments once. A
// second post-merge that finds its own trusted part-of marker posts no second
// comment, never closes and sends no second notice; another PR's marker does
// not suppress this PR's comment.
func TestRetiredN_PartOfCommentIsPostedOnce(t *testing.T) {
	for _, c := range []struct {
		name     string
		marker   string
		comments int
	}{
		{"own marker", "<!-- talos:part-of pr=12 -->", 0},
		{"another PR's marker", "<!-- talos:part-of pr=11 -->", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.set("pr-closes-issue", "part-of")
			w.set("read-comments", `{"comments":[{"author":{"login":"bot"},"body":"PR merged (part of #9)\n`+c.marker+`"}]}`)
			res := land(t, w)
			if res.Outcome != OutcomeLanded || w.count("close-issue") != 0 {
				t.Fatalf("result %+v, calls %q", res, w.calls)
			}
			if got := w.count("comment-issue"); got != c.comments {
				t.Errorf("%d issue comments, want %d: %q", got, c.comments, w.bodies)
			}
			if c.comments == 0 && len(w.due) != 0 {
				t.Errorf("a second run sent notices again: %+v", w.due)
			}
			if !reflect.DeepEqual(w.board, []string{"9 In progress"}) {
				t.Errorf("board %q", w.board)
			}
		})
	}
}

// test-talos-postmerge.sh (a) the sibling sync: merge.auto_sync false skips
// the whole block, so the open pull requests are not even listed; on (the
// default) they are.
func TestRetiredN_AutoSyncOffSkipsTheSiblingSync(t *testing.T) {
	for _, c := range []struct {
		value any
		lists int
	}{{false, 0}, {nil, 1}} {
		w := newWorld(t)
		if c.value != nil {
			w.config["merge.auto_sync"] = c.value
		}
		res := land(t, w)
		if res.Outcome != OutcomeLanded || w.count("list-prs") != c.lists || len(w.synced) != 0 {
			t.Errorf("merge.auto_sync=%v: %+v, calls %q", c.value, res, w.calls)
		}
	}
}

// test-talos-post-merge-closing-822.sh AC5: an issue the forge already closed
// is closed: post-merge never asks pr-closes-issue (a "part-of" answer for it
// is ignored), posts the issue-closed comment and sets the board to Done
// without closing it again.
func TestRetiredN_IssueClosedByTheForgeIsNotAskedAboutClosing(t *testing.T) {
	w := newWorld(t)
	w.set("list-issues", `[{"number":7,"labels":[]}]`) // 9 is no longer open
	w.set("pr-closes-issue", "part-of")
	if res := land(t, w); res.Outcome != OutcomeLanded || w.count("close-issue") != 0 {
		t.Fatalf("result %+v, calls %q", res, w.calls)
	}
	if n := w.count("pr-closes-issue"); n != 0 {
		t.Errorf("pr-closes-issue was asked %d times for a closed issue", n)
	}
	if len(w.bodies) != 1 || !strings.Contains(w.bodies[0], "<!-- talos:issue-closed pr=12 -->") || strings.Contains(w.bodies[0], "part of") {
		t.Errorf("comments %q, want the one issue-closed comment", w.bodies)
	}
	if !reflect.DeepEqual(w.board, []string{"9 Done"}) {
		t.Errorf("board %q, want 9 Done", w.board)
	}
}
