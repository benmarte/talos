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
		"view head":        func(w *world) { w.set("view-pr", `{"baseRefName":"main","headRefOid":"`+movedSHA+`"}`) },
		"view tip":         func(w *world) { w.set("view-pr", `{"baseRefName":"main","baseRefOid":null}`) },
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
