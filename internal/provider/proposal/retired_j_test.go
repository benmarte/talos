package proposal

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// test-pm-design-ui.sh: a shadcn UI proposal must cite exactly one existing
// component source of the configured base branch. A missing line, a file that
// is not there, a file only the feature branch has, a file that is not a
// component source, or two lines are all refused; the base branch's kit is
// read, never the checkout's.
func TestRetiredJ_UIProposalCitesOneBaseBranchComponent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, _ := cmd.Output()
		return string(out)
	}
	must := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("init", "-q", "-b", "dev")
	write("packages/ui/components.json", `{"$schema":"https://ui.shadcn.com/schema.json","style":"radix-nova","iconLibrary":"lucide"}`)
	write("packages/ui/src/button.tsx", "export function Button() { return <button />; }\n")
	write("packages/ui/src/button.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	must("add", "-A")
	must("commit", "-qm", "kit")
	must("update-ref", "refs/remotes/origin/dev", "HEAD")
	must("checkout", "-qb", "feature/search")
	write("packages/ui/src/local.tsx", "export function Local() { return <button />; }\n")
	must("add", "-A")
	must("commit", "-qm", "feature only")

	h := History{Base: "dev", Git: git}
	const spec = "**PM spec:** Search\n\n- [ ] AC1 (prose) Show the empty state"
	section := func(ref string) string {
		return "## Design\nkind: ui\nShow the empty state on desktop and mobile.\n" + ref
	}
	const good = "Components: `packages/ui/src/button.tsx` — Button (outline), Dialog"
	for _, ref := range []string{
		"",
		"Components: `packages/ui/src/missing.tsx` — Missing",
		"Components: `packages/ui/src/local.tsx` — Local",
		"Components: `packages/ui/src/button.svg` — Button",
		good + "\n" + good,
	} {
		if got, err := h.Publish(spec, section(ref)); err == nil || got != "" {
			t.Errorf("accepted %q: %q", ref, got)
		}
	}
	got, err := h.Publish(spec, section(good))
	if err != nil || !strings.Contains(got, good) {
		t.Fatalf("a cited base-branch component: %q, %v", got, err)
	}

	// An owner-approved design is not held to the PM's component rule.
	h.Owner = true
	if _, err := h.Publish(spec, section("")); err != nil {
		t.Errorf("owner approval: %v", err)
	}
}
