package landing

import (
	"errors"
	"strings"
	"testing"
)

func TestRetiredJTailMergeStopsBeforeWrites(t *testing.T) {
	for _, tc := range []struct {
		verb string
		code int
		out  string
		stop string
	}{
		{"pr-head", 0, "abc", "head-unresolved"},
		{"pr-head", 1, "", "head-unresolved"},
		{"view-pr", 0, "{", "labels-unreadable"},
		{"view-pr", 1, "", "view-failed"},
		{"view-issue", 0, "{", "labels-unreadable"},
		{"check-approval-sha", 1, "", "approval-sha-failed"},
		{"check-approval-sha", 1, "stale role=unknown label=unknown:pass", "approval-sha-failed"},
		{"check-pr-files", 2, "", "unsupported-verb:check-pr-files"},
		{"check-closing-keyword", 2, "", "unsupported-verb:check-closing-keyword"},
		{"pr-is-draft", 0, "ready", "draft-unverified"},
		{"pr-is-draft", 2, "", "draft-unverified"},
		{"pr-checks-required", 1, "", "ci-unverified"},
		{"read-comments", 0, "{", "comments-unreadable"},
		{"current-user", 3, "", "trust-unverified"},
		{"current-user", 4, "", "trust-unverified"},
	} {
		w := newWorld(t)
		if tc.verb == "current-user" || tc.verb == "read-comments" {
			w.fail("pr-checks-required", 1, "", "pr-checks-required: failed: build")
		}
		w.fail(tc.verb, tc.code, tc.out, "")
		res, err := w.service().Gate(t.Context(), GateRequest{PR: 12, Issue: 9})
		var stopped *StopError
		if !errors.As(err, &stopped) || stopped.Reason != tc.stop || res.Verdict != VerdictNone || len(res.Writes) != 0 || w.count("merge-pr") != 0 {
			t.Errorf("%+v: got %+v %v; calls %v", tc, res, err, w.calls)
		}
		if tc.verb == "pr-head" && w.count("check-approval-sha") != 0 {
			t.Error("judged approvals without resolving the head")
		}
	}
}

func TestRetiredJTailMergeGateOrderAndWaivers(t *testing.T) {
	for _, target := range []string{"view-pr", "view-issue"} {
		w := newWorld(t)
		w.set(target, `{"labels":["skip-qa"]}`)
		w.missing = []string{"qa:pass", "review:approved"}
		w.fail("pr-head", 1, "", "unavailable")
		s := w.service()
		pinned := GateRequest{PR: 12, Issue: 9, Head: headSHA}
		res, err := s.Gate(t.Context(), pinned)
		if err != nil || res.Verdict != VerdictMerge || w.count("pr-head") != 0 || w.count("check-approval-sha 12 --stale-list --head "+headSHA+" --active-only") != 1 {
			t.Fatalf("skip-qa on %s, supplied head: %+v %v %v", target, res, err, w.calls)
		}
		w.fail("check-closing-keyword", 1, "", "siblings open")
		w.fail("check-pr-files", 1, ".env", "")
		w.fail("check-approval-sha", 1, "stale role=qa label=qa:pass", "")
		for _, tc := range []struct{ reason, next, clear string }{
			{"stale-approvals", "check-pr-files", "check-approval-sha"},
			{"forbidden-files", "check-closing-keyword", "check-pr-files"},
			{"closing-keyword", "conflict-files", "check-closing-keyword"},
		} {
			w.calls = nil
			res, err := s.Gate(t.Context(), pinned)
			if err != nil || res.Reason != tc.reason || w.count(tc.next) != 0 || w.count("merge-pr") != 0 {
				t.Errorf("wanted %s before %s: %+v %v %v", tc.reason, tc.next, res, err, w.calls)
			}
			w.set(tc.clear, "")
		}
	}
}

func TestRetiredJTailMergeRerunsCountOnlyTrustedHeadMarkers(t *testing.T) {
	marker := func(login, kind, sha string) string {
		return `{"author":{"login":"` + login + `"},"body":"<!-- talos:ci-` + kind + ` ` + sha + ` -->"}`
	}
	mine := marker("bot", "rerun", headSHA)
	other := marker("other", "rerun", headSHA)
	failed := marker("bot", "failed", headSHA)
	for _, tc := range []struct {
		name     string
		comments []string
		attempt  int
		note     bool
	}{
		{"untrusted", []string{other, other}, 1, true},
		{"one on this head", []string{mine, marker("bot", "rerun", baseSHA)}, 2, true},
		{"listed author", []string{other, other}, 0, true},
		{"verification off", []string{other, other}, 0, true},
		{"no identity support", []string{other, other}, 0, true},
		{"already reported", []string{mine, mine, failed}, 0, false},
		{"untrusted failure", []string{mine, mine, marker("other", "failed", headSHA)}, 0, true},
	} {
		w := newWorld(t)
		switch tc.name {
		case "listed author":
			w.config["markers.trusted_authors"] = []any{"other"}
			w.fail("current-user", 3, "", "")
		case "verification off":
			w.config["markers.verify_authors"] = false
		case "no identity support":
			w.fail("current-user", 1, "", "")
		}
		w.fail("pr-checks-required", 1, "", "pr-checks-required: failed: build")
		w.set("read-comments", `{"comments":[`+strings.Join(tc.comments, ",")+`]}`)
		res, err := w.service().Gate(t.Context(), GateRequest{PR: 12, Issue: 9})
		want := "ci-failed"
		var verbs []string
		if tc.attempt > 0 {
			want = "ci-rerun"
			verbs = append(verbs, "rerun-ci")
		}
		if tc.note {
			verbs = append(verbs, "comment-pr")
		}
		if err != nil || res.Verdict != VerdictWait || res.Reason != want || res.Attempt != tc.attempt || len(res.Writes) != len(verbs) {
			t.Errorf("%s: got %+v, %v", tc.name, res, err)
			continue
		}
		for i, verb := range verbs {
			write := res.Writes[i]
			if write.Verb != verb || verb == "comment-pr" && (!strings.Contains(string(write.Stdin), headSHA) || write.AfterPrevious != (tc.attempt > 0)) {
				t.Errorf("%s: unsafe rerun report: %+v", tc.name, write)
			}
		}
	}
}

func TestRetiredJTailMergeConflictAfterUpdate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		auto      bool
		update    int
		mergeable int
		trial     answer
		want      Verdict
		reason    string
	}{
		{"still conflicts", true, 0, 1, answer{out: "src/app.go"}, VerdictRedispatch, "merge-conflict"},
		{"failed trial with partial paths", true, 0, 1, answer{code: 2, out: "src/app.go"}, VerdictWait, "conflict-check-unverified"},
		{"provider lags a clean trial merge", true, 0, 1, answer{}, VerdictWait, "base-synced"},
		{"unknown after push", true, 0, 2, answer{out: "src/app.go"}, VerdictWait, "base-synced"},
		{"update refused", true, 1, 0, answer{}, VerdictRedispatch, "merge-conflict"},
		{"update unsupported", true, 2, 0, answer{}, VerdictRedispatch, "merge-conflict"},
		{"automatic update disabled", false, 0, 0, answer{}, VerdictRedispatch, "merge-conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.config["merge.auto_sync"] = tc.auto
			w.set("conflict-files", "src/app.go")
			w.syncErr = errors.New("not a mechanical merge")
			w.fail("update-branch", tc.update, "", "")
			w.fail("pr-mergeable", tc.mergeable, "", "")
			w.hooks["update-branch"] = func([]string, []byte) {
				w.answers["conflict-files"] = tc.trial
			}
			s := w.service()
			res, err := s.Gate(t.Context(), GateRequest{PR: 12, Issue: 9})
			if err != nil {
				t.Fatal(err)
			}
			results, err := s.Apply(t.Context(), res.Writes)
			if err != nil {
				t.Fatal(err)
			}
			verdict, reason := res.After(results)
			if verdict != tc.want || reason != tc.reason || (w.count("update-branch 12") == 1) != tc.auto {
				t.Errorf("got %s %s, want %s %s; calls %q", verdict, reason, tc.want, tc.reason, w.calls)
			}
		})
	}
}

func TestRetiredJTailMergeConflictProviders(t *testing.T) {
	for _, tc := range []struct {
		provider string
		code     int
		files    string
		verdict  Verdict
		reason   string
		trial    int
	}{
		{"gitlab", 0, "", VerdictMerge, "", 0},
		{"gitlab", 1, "conflict.go", VerdictRedispatch, "merge-conflict", 1},
		{"gitlab", 1, "", VerdictWait, "base-synced", 1},
		{"gitlab", 2, "", VerdictWait, "conflict-check-unverified", 0},
		{"azure", 0, "", VerdictMerge, "", 0},
		{"github-api", 0, "", VerdictMerge, "", 1},
	} {
		w := newWorld(t)
		w.config["vcs.provider"] = tc.provider
		w.fail("pr-mergeable", tc.code, "", "")
		w.set("conflict-files", tc.files)
		res, err := w.service().Gate(t.Context(), GateRequest{PR: 12, Issue: 9})
		if err != nil || res.Verdict != tc.verdict || res.Reason != tc.reason || w.count("conflict-files") != tc.trial {
			t.Errorf("%+v: %+v %v %v", tc, res, err, w.calls)
		}
	}
}
