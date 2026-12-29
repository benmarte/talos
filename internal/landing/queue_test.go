package landing

import (
	"path/filepath"
	"testing"
)

func queueClaim(t *testing.T, w *world, s *Service) *BaseLock {
	t.Helper()
	common, err := filepath.EvalSymlinks(w.common)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := s.TryQueueBase(t.Context(), "main", common, filepath.Join(common, "talos-queue-main.lock.d"))
	if err != nil || !lock.HeldFor("main") {
		t.Fatalf("queue lock unavailable: %v", err)
	}
	t.Cleanup(lock.Release)
	return lock
}

func TestQueueLockBindsCheckoutPathAndBranch(t *testing.T) {
	w := newWorld(t)
	s := w.service()
	common, err := filepath.EvalSymlinks(w.common)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(common, "talos-queue-main.lock.d")
	for _, req := range []struct{ base, dir, path string }{
		{"other", common, path}, {"main", t.TempDir(), path}, {"main", common, path + ".other"},
	} {
		if l, err := s.TryQueueBase(t.Context(), req.base, req.dir, req.path); err == nil || l != nil || !absent(path) {
			t.Fatalf("wrong claim accepted: %+v", req)
		}
	}
	lock := queueClaim(t, w, s)
	if l, err := s.TryQueueBase(t.Context(), "main", common, path); err != nil || l != nil || !lock.HeldFor("main") {
		t.Fatalf("contending claim took over: %v", err)
	}
}

func TestQueueLockRefusesDriftAndStaleReads(t *testing.T) {
	for name, change := range map[string]func(*world){
		"checkout":         func(w *world) { w.common = w.t.TempDir() },
		"scope":            func(w *world) { w.origin = "https://example.test/other.git" },
		"manual":           func(w *world) { w.config["merge.auto"] = false },
		"mode":             func(w *world) { w.config["merge.queue"] = "off" },
		"head":             func(w *world) { w.set("pr-head", movedSHA) },
		"tip":              func(w *world) { w.tip = movedSHA },
		"tip unreadable":   func(w *world) { w.tip = "" },
		"view head":        func(w *world) { w.set("view-pr", `{"baseRefName":"main","headRefOid":"`+movedSHA+`"}`) },
		"view base branch": func(w *world) { w.set("view-pr", `{"baseRefName":"release/main"}`) },
		"view labels":      func(w *world) { w.set("view-pr", `{"baseRefName":"main","labels":[]}`) },
		"PR labels":        func(w *world) { w.set("pr-state", "open\nqa:pass\npipeline:blocked") },
		"issue labels":     func(w *world) { w.set("view-issue", `{"state":"open","labels":[]}`) },
		"missing approval": func(w *world) { w.missing = []string{"review:approved"} },
		"lost lock": func(w *world) {
			w.hooks["pr-head"] = func([]string, []byte) { w.hold("1:replacement") }
		},
		"origin changed after approval": func(w *world) {
			w.hooks["pr-head"] = func([]string, []byte) { w.origin = "https://example.test/other.git" }
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.config["merge.queue"] = "talos"
			s := w.service()
			lock := queueClaim(t, w, s)
			g := grant()
			g.BaseSHA, g.Tree = baseSHA, treeSHA
			change(w)
			result, _ := s.Merge(t.Context(), lock, authorize(t, g))
			if result.Sent || result.Merged || w.count("merge-pr") != 0 || len(w.removed) != 0 {
				t.Fatalf("unsafe landing: %+v", result)
			}
		})
	}
}

// TestQueueGuardReadsTheBaseTipNotTheRecordedBase: GitHub's view-pr baseRefOid
// is the base commit the pull request recorded, and stays there when the branch
// advances. Only the tip origin has now is evidence of where the base is.
func TestQueueGuardReadsTheBaseTipNotTheRecordedBase(t *testing.T) {
	const old = "0000000000000000000000000000000000000001"
	view := func(recorded string) string {
		return `{"number":12,"baseRefName":"main","baseRefOid":"` + recorded + `","headRefOid":"` + headSHA + `","labels":[{"name":"qa:pass"}]}`
	}
	for name, c := range map[string]struct {
		recorded, tip string
		reason        string // "" when the merge is sent
	}{
		"recorded base stale, tip is the expected base": {old, baseSHA, ""},
		"recorded base unreadable, tip expected":        {"", baseSHA, ""},
		"recorded base stale, tip still old":            {old, old, "base-moved"},
		"recorded base expected, tip moved":             {baseSHA, movedSHA, "base-moved"},
		"tip unreadable":                                {baseSHA, "", "base-unverified"},
		"tip malformed":                                 {baseSHA, "E" + baseSHA[1:], "base-unverified"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.config["merge.queue"] = "talos"
			w.set("view-pr", view(c.recorded))
			w.tip = c.tip
			s := w.service()
			lock := queueClaim(t, w, s)
			g := grant()
			g.BaseSHA, g.Tree = baseSHA, treeSHA
			result, _ := s.Merge(t.Context(), lock, authorize(t, g))
			if c.reason == "" {
				if !result.Sent || w.count("merge-pr") != 1 {
					t.Fatalf("merge not sent: %+v", result)
				}
				return
			}
			if result.Sent || result.Merged || result.Pending || w.count("merge-pr") != 0 ||
				result.Outcome != OutcomeRefused || result.Reason != c.reason {
				t.Fatalf("result %+v, %d merges; want refused %s", result, w.count("merge-pr"), c.reason)
			}
			if len(result.Warnings) != 1 || result.Warnings[0].Reason != c.reason {
				t.Fatalf("warnings %+v", result.Warnings)
			}
		})
	}
}

// TestQueueGuardKeepsOtherProvidersBase: off GitHub the guard is as before. A
// baseRefOid in view-pr is compared (GitLab and Azure do not print one today),
// origin's tip must be the expected base, and every refusal is stale-snapshot.
func TestQueueGuardKeepsOtherProvidersBase(t *testing.T) {
	const old = "0000000000000000000000000000000000000001"
	for _, provider := range []string{"gitlab", "azure"} {
		for name, c := range map[string]struct {
			recorded, tip string // recorded "": view-pr prints no baseRefOid
			sent          bool
		}{
			"no recorded base, tip expected": {"", baseSHA, true},
			"recorded base expected":         {baseSHA, baseSHA, true},
			"recorded base stale":            {old, baseSHA, false},
			"tip moved":                      {"", movedSHA, false},
			"tip unreadable":                 {"", "", false},
		} {
			t.Run(provider+"/"+name, func(t *testing.T) {
				w := newWorld(t)
				w.config["merge.queue"], w.config["vcs.provider"] = "talos", provider
				switch provider {
				case "gitlab":
					w.set("view-issue", `{"state":"opened","labels":[{"name":"pipeline:review"}]}`)
				case "azure":
					w.config["vcs.azure.org_url"], w.config["vcs.azure.project"] = "https://dev.example.test/acme", "widget"
				}
				recorded := ""
				if c.recorded != "" {
					recorded = `"baseRefOid":"` + c.recorded + `",`
				}
				w.set("view-pr", `{"number":12,"baseRefName":"main",`+recorded+`"headRefOid":"`+headSHA+`","labels":[{"name":"qa:pass"}]}`)
				w.tip = c.tip
				s := w.service()
				lock := queueClaim(t, w, s)
				g := grant()
				g.BaseSHA, g.Tree = baseSHA, treeSHA
				result, _ := s.Merge(t.Context(), lock, authorize(t, g))
				if c.sent {
					if !result.Sent || w.count("merge-pr") != 1 {
						t.Fatalf("merge not sent: %+v", result)
					}
					return
				}
				if result.Sent || w.count("merge-pr") != 0 || result.Outcome != OutcomeRefused || result.Reason != "stale-snapshot" {
					t.Fatalf("result %+v, %d merges; want refused stale-snapshot", result, w.count("merge-pr"))
				}
			})
		}
	}
}

func TestQueueProofPrecedesBookkeepingAndSurvivesRestart(t *testing.T) {
	w := newWorld(t)
	w.config["merge.queue"] = "talos"
	s := w.service()
	lock := queueClaim(t, w, s)
	g := grant()
	g.BaseSHA, g.Tree = baseSHA, treeSHA
	w.tree = movedSHA
	result, err := s.Merge(t.Context(), lock, authorize(t, g))
	if err != nil || result.Outcome != OutcomeUnverified || result.Commit != "" || !result.Pending || len(w.removed) != 0 {
		t.Fatalf("wrong landed tree: %+v, %v", result, err)
	}
	lock.Release()
	s = w.service()
	lock = queueClaim(t, w, s)
	if r := s.RecoverHeld(t.Context(), lock, 0); r.State != RecoveryUnverified || r.Record.Tree != treeSHA || len(w.removed) != 0 {
		t.Fatalf("accepted different tree during recovery: %+v", r)
	}
	w.tree = treeSHA
	if r := s.RecoverHeld(t.Context(), lock, 0); r.State != RecoveryDone || w.count("merge-pr") != 1 || w.count("close-issue") != 1 || w.recordText() != "" {
		t.Fatalf("did not settle proven tree once: %+v, calls %v", r, w.calls)
	}
}
