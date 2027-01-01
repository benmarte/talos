package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/prompt"
)

func git1763(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// checkout1763 is a checkout whose git excludes .talos/, as Talos arranges for a
// lane, with one tracked file.
func checkout1763(t *testing.T, excluded bool) (dir, common string) {
	t.Helper()
	dir = t.TempDir()
	git1763(t, dir, "init", "-q", "-b", "main")
	if excluded {
		if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte(".talos/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git1763(t, dir, "add", "f.txt")
	git1763(t, dir, "commit", "-qm", "base")
	return dir, filepath.Join(dir, ".git")
}

// #1763: QA gets a proof directory of its own run; no other role does. It is in
// the checkout's ignored .talos/ when Git ignores it there, else under the git
// directory, and the stage sees it as TALOS_PROOF_DIR (an inherited value never).
func TestQAProofDirectoryIsRunOwned1763(t *testing.T) {
	ctx := context.Background()
	dir, common := checkout1763(t, true)
	got, err := proofDir(ctx, dir, common, prompt.Request{Role: "qa", Issue: 9}, "d-1/../x")
	if err != nil || got != filepath.Join(dir, ".talos", "proof", "9-qa-d-1x") {
		t.Fatalf("ignored .talos: %q %v", got, err)
	}
	if info, err := os.Stat(got); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("not made: %v %v", info, err)
	}
	if got, err := proofDir(ctx, dir, common, prompt.Request{Role: "developer", Issue: 9}, "d1"); err != nil || got != "" {
		t.Fatalf("developer: %q %v", got, err)
	}
	bare, bareCommon := checkout1763(t, false)
	if got, err := proofDir(ctx, bare, bareCommon, prompt.Request{Role: "qa", Issue: 9}, "d1"); err != nil || got != filepath.Join(bareCommon, "talos", "proof", "9-qa-d1") {
		t.Fatalf("not ignored: %q %v", got, err)
	}
	if out := git1763(t, bare, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Fatalf("a proof directory shows in the checkout: %q", out)
	}

	x := &Execution{Request: prompt.Request{Role: "qa", Issue: 9}, proofDir: "/p/9-qa-d1"}
	env := x.stageEnv([]string{"TALOS_PROOF_DIR=/elsewhere", "HOME=/h"}, dir, "talos")
	if !slices.Contains(env, "TALOS_PROOF_DIR=/p/9-qa-d1") || slices.Contains(env, "TALOS_PROOF_DIR=/elsewhere") {
		t.Fatalf("qa env: %q", env)
	}
	dev := &Execution{Request: prompt.Request{Role: "developer", Issue: 9}}
	for _, kv := range dev.stageEnv([]string{"TALOS_PROOF_DIR=/elsewhere"}, dir, "talos") {
		if strings.HasPrefix(kv, "TALOS_PROOF_DIR=") {
			t.Fatalf("developer env: %q", kv)
		}
	}
}

// #1787 AC4: QA also gets a scratch directory of its own dispatch, outside the
// checkout, as TALOS_QA_SCRATCH. No other role sees it, and an inherited value
// never reaches a stage.
func TestQAHasAScratchDirectoryOutsideTheCheckout1787(t *testing.T) {
	const inherited = "TALOS_QA_SCRATCH=/elsewhere"
	for _, role := range []string{"developer", "reviewer", "security", "docs", "pm"} {
		x := &Execution{Request: prompt.Request{Role: role, Issue: 7}}
		for _, kv := range x.stageEnv([]string{inherited}, t.TempDir(), "talos") {
			if strings.HasPrefix(kv, "TALOS_QA_SCRATCH=") {
				t.Errorf("AC4 %s env: %q", role, kv)
			}
		}
	}
	for _, excluded := range []bool{true, false} {
		t.Run(fmt.Sprintf("AC4 ignored=%v", excluded), func(t *testing.T) {
			dir, env, git := processCheckout(t)
			if excluded {
				engineFile(t, dir, ".git/info/exclude", ".talos/\n")
			}
			origin := t.TempDir()
			git("init", "-q", "--bare", "--template=", origin)
			git("remote", "add", "origin", origin)
			e := sealedFixture(t, dir, env, git, `{"runner":"custom","runner_cmd":"/bin/sh -c 'cat >/dev/null; printf scratch=%s \"$TALOS_QA_SCRATCH\"'"}`, "")
			e.Env = append(e.Env, inherited)
			git("push", "-q", "origin", "main")
			head := git("rev-parse", "HEAD")
			nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
				switch verb {
				case "pr-head":
					return []byte(head), nil
				case "read-comments":
					return []byte("[]"), nil
				case "view-issue":
					return []byte(migrationIssue), nil
				}
				return nil, fmt.Errorf("unexpected QA read %s %v", verb, args)
			}))
			x, err := e.Execute(t.Context(), prompt.Request{Role: "qa", Issue: 7, PR: 12}, false, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.TrimPrefix(strings.TrimSpace(string(x.Message)), "scratch=")
			if !filepath.IsAbs(got) || "TALOS_QA_SCRATCH="+got == inherited {
				t.Fatalf("QA did not receive its own scratch directory: %q", x.Message)
			}
			rel, err := filepath.Rel(git("rev-parse", "--show-toplevel"), got)
			if err != nil || (filepath.IsLocal(rel) && !strings.HasPrefix(rel, ".git"+string(filepath.Separator))) {
				t.Fatalf("scratch %q is inside the working tree: %q %v", got, rel, err)
			}
			info, err := os.Stat(got)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("excluded=%v: not made: %v %v", excluded, info, err)
			}
			before := git("status", "--porcelain", "--untracked-files=all")
			path := filepath.Join(got, "build", "artifact.bin")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("scratch\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out := git("status", "--porcelain", "--untracked-files=all"); out != before {
				t.Fatalf("scratch changed checkout status: %q -> %q", before, out)
			}
		})
	}
}

// #1763: proof QA keeps in its directory does not hold the checkout, so the next
// issue can start; a file it leaves elsewhere, or a tracked edit, still holds it
// with a reason that names the path, how many there are and a command that keeps
// them; nothing is deleted or moved.
func TestQAProofDoesNotBlockHandoff1763(t *testing.T) {
	ctx := context.Background()
	dir, common := checkout1763(t, true)
	repo, err := lanes.Open(ctx, dir, lanes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := &foreground{e: &Engine{Dir: dir, Lanes: repo}}
	open := func(context.Context, int) (bool, error) { return true, nil }
	stage := func(work func()) int {
		t.Helper()
		may, err := repo.MayMark(ctx, 9)
		if err != nil {
			t.Fatal(err)
		}
		work()
		if err := repo.MarkStage(ctx, 9, may); err != nil {
			t.Fatal(err)
		}
		pinned, err := repo.PinnedIssue(ctx, open)
		if err != nil {
			t.Fatal(err)
		}
		return pinned
	}

	proof, err := proofDir(ctx, dir, common, prompt.Request{Role: "qa", Issue: 9}, "d1")
	if err != nil {
		t.Fatal(err)
	}
	if pinned := stage(func() {
		for _, name := range []string{"run.out", "shots/home-390.png", "proof/steps.md"} {
			path := filepath.Join(proof, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("evidence\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}); pinned != 0 {
		t.Fatalf("QA's own proof held the checkout for #%d", pinned)
	}
	if data, err := os.ReadFile(filepath.Join(proof, "proof", "steps.md")); err != nil || string(data) != "evidence\n" {
		t.Fatalf("the evidence is gone: %q %v", data, err)
	}

	stray := filepath.Join(dir, "qa-proof", "notes.txt")
	pinned := stage(func() {
		if err := os.MkdirAll(filepath.Dir(stray), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stray, []byte("left behind\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if pinned != 9 {
		t.Fatalf("an unexplained new file did not hold the checkout: %d", pinned)
	}
	s := f.checkoutHeld(ctx, pinned, "target")
	for _, want := range []string{"action=wait reason=checkout-held issue=9 on=target path=qa-proof/", "dirty=1",
		"free=talos run --issue 9, or git stash push --include-untracked -m talos-held-9"} {
		if !strings.Contains(s.Line, want) {
			t.Errorf("missing %q in %q", want, s.Line)
		}
	}
	if data, err := os.ReadFile(stray); err != nil || string(data) != "left behind\n" {
		t.Fatalf("the stray file was touched: %q %v", data, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := f.checkoutHeld(ctx, 9, "target"); !strings.Contains(s.Line, "dirty=2") {
		t.Fatalf("a tracked edit too: %q", s.Line)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "f.txt")); string(data) != "edited\n" {
		t.Fatalf("the tracked edit was touched: %q", data)
	}
}

// #1763: the proof directory is always made new. A link at its name, or on the
// way to it, is refused and never written through; a name another dispatch has
// already used gets a fresh sibling, so no dispatch writes into another's proof;
// and the checkout is used only when nothing under .talos/proof is tracked.
func TestQAProofDirectoryIsNeverShared1763(t *testing.T) {
	ctx := context.Background()
	qa := prompt.Request{Role: "qa", Issue: 9}

	t.Run("a link at the name is refused", func(t *testing.T) {
		dir, common := checkout1763(t, true)
		elsewhere := t.TempDir()
		proof := filepath.Join(dir, ".talos", "proof")
		if err := os.MkdirAll(proof, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(proof, "9-qa-d1")); err != nil {
			t.Fatal(err)
		}
		if got, err := proofDir(ctx, dir, common, qa, "d1"); err == nil || !strings.Contains(err.Error(), "unsafe proof directory") {
			t.Fatalf("followed a link: %q %v", got, err)
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
			t.Fatalf("wrote through the link: %v", entries)
		}
	})
	t.Run("a link on the way is never followed", func(t *testing.T) {
		// In the checkout, Git itself will not look past the link, so the
		// proof goes under the git directory instead.
		dir, common := checkout1763(t, true)
		elsewhere := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".talos"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(dir, ".talos", "proof")); err != nil {
			t.Fatal(err)
		}
		if got, err := proofDir(ctx, dir, common, qa, "d1"); err != nil || got != filepath.Join(common, "talos", "proof", "9-qa-d1") {
			t.Fatalf("checkout link: %q %v", got, err)
		}
		// Under the git directory a link is refused outright.
		bare, bareCommon := checkout1763(t, false)
		if err := os.MkdirAll(filepath.Join(bareCommon, "talos"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(bareCommon, "talos", "proof")); err != nil {
			t.Fatal(err)
		}
		if got, err := proofDir(ctx, bare, bareCommon, qa, "d1"); err == nil {
			t.Fatalf("git directory link: %q", got)
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
			t.Fatalf("wrote through a link: %v", entries)
		}
	})
	t.Run("another dispatch's proof is never reused", func(t *testing.T) {
		dir, common := checkout1763(t, true)
		first, err := proofDir(ctx, dir, common, qa, "d1")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(first, "run.out"), []byte("first\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{first: true}
		for _, id := range []string{"d1", "", ""} { // a repeated id, and no id twice
			got, err := proofDir(ctx, dir, common, qa, id)
			if err != nil || seen[got] || filepath.Dir(got) != filepath.Dir(first) {
				t.Fatalf("id %q: %q %v (seen %v)", id, got, err, seen)
			}
			if entries, _ := os.ReadDir(got); len(entries) != 0 {
				t.Fatalf("id %q: not new: %v", id, entries)
			}
			seen[got] = true
		}
		if data, err := os.ReadFile(filepath.Join(first, "run.out")); err != nil || string(data) != "first\n" {
			t.Fatalf("the first proof changed: %q %v", data, err)
		}
	})
	t.Run("a checkout that tracks proof files keeps none", func(t *testing.T) {
		dir, common := checkout1763(t, true)
		kept := filepath.Join(dir, ".talos", "proof", "fixture.txt")
		if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(kept, []byte("tracked\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git1763(t, dir, "add", "-f", ".talos/proof/fixture.txt")
		git1763(t, dir, "commit", "-qm", "tracked proof")
		got, err := proofDir(ctx, dir, common, qa, "d1")
		if err != nil || got != filepath.Join(common, "talos", "proof", "9-qa-d1") {
			t.Fatalf("tracked .talos/proof: %q %v", got, err)
		}
	})
}
