package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/prompt"
)

type evidenceRepo struct {
	t   *testing.T
	dir string
	env []string
}

func newEvidenceRepo(t *testing.T) evidenceRepo {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "sample checkout")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := evidenceRepo{t, dir, []string{
		"HOME=" + home, "PATH=" + os.Getenv("PATH"), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	}}
	r.git("init", "--quiet", "--template=", "--initial-branch=main")
	return r
}

func (r evidenceRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "git", append([]string{"--literal-pathspecs", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func (r evidenceRepo) put(name, data string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r evidenceRepo) commit() string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-qm", "fixture")
	return r.git("rev-parse", "HEAD")
}

func TestRepositoryEvidence(t *testing.T) {
	ctx := t.Context()
	r := newEvidenceRepo(t)
	const magic, odd, binary = ":(glob)*", "-a\t b\n.txt ", "nested/ data.bin"
	const raw = "\x00\xff\r\n \n\n"
	r.put(".gitattributes", "* diff=custom filter=custom\n*.bin -diff\n")
	r.put(magic, "before\n")
	r.put(odd, "old\n")
	r.put(binary, "\x00old")
	fork := r.commit()
	r.put(magic, "selected\n")
	r.put(odd, "not selected\n")
	r.put(binary, raw)
	head := r.commit()
	blob := r.git("rev-parse", head+":"+binary)
	r.git("checkout", "-qb", "target", fork)
	r.put("only on target", "divergence\n")
	tip := r.commit()
	r.git("checkout", "-q", "main")
	r.git("replace", head, fork)
	r.put(binary, "worktree only")
	// None of the configured programs may be started while collecting evidence.
	const trap = `echo invoked > "$HOME/invoked"; exit 9`
	for _, key := range []string{"diff.custom.command", "diff.custom.textconv", "filter.custom.clean", "filter.custom.smudge", "filter.custom.process", "core.fsmonitor"} {
		r.git("config", key, trap)
	}
	repo := engine.NewRepository(r.dir, append(r.env, "GIT_EXTERNAL_DIFF="+trap, "GIT_DIR=nonexistent", "GIT_GLOB_PATHSPECS=1"))
	if id, err := repo.Commit(ctx, "HEAD"); err != nil || id != head {
		t.Fatalf("commit: %q, %v", id, err)
	}
	if id, err := repo.MergeBase(ctx, tip, head); err != nil || id != fork {
		t.Fatalf("merge base: %q, %v", id, err)
	}
	if ok, err := repo.IsAncestor(ctx, fork, head); err != nil || !ok {
		t.Errorf("ancestor: %v, %v", ok, err)
	}
	if ok, err := repo.IsAncestor(ctx, tip, head); err != nil || ok {
		t.Errorf("divergent: %v, %v", ok, err)
	}
	if _, err := repo.IsAncestor(ctx, strings.Repeat("f", 40), head); err == nil {
		t.Error("missing ancestor treated as a known negative")
	}
	if got, err := repo.ChangedPaths(ctx, fork, head); err != nil || !slices.Equal(got, []string{odd, magic, binary}) {
		t.Errorf("changed: %q, %v", got, err)
	}
	if got, err := repo.TrackedFiles(ctx, r.dir); err != nil || !slices.Equal(got, []string{odd, ".gitattributes", magic, binary}) {
		t.Errorf("tracked: %q, %v", got, err)
	}
	if id, data, err := repo.Blob(ctx, head, binary); err != nil || id != blob || string(data) != raw {
		t.Errorf("blob: %q %q, %v", id, data, err)
	}
	if _, data, err := repo.Blob(ctx, "main", odd); err != nil || string(data) != "not selected\n" {
		t.Errorf("unusual path blob: %q, %v", data, err)
	}
	patch, err := repo.Diff(ctx, fork, head, []string{magic})
	if err != nil || !bytes.Contains(patch, []byte("+selected\n")) || bytes.Contains(patch, []byte("not selected")) {
		t.Errorf("literal diff: %s, %v", patch, err)
	}
	patch, err = repo.RangeDiff(ctx, tip, head, 12)
	if err != nil || !bytes.Contains(patch, []byte(".."+blob[:12]+" ")) || !bytes.Contains(patch, []byte("+not selected\n")) || bytes.Contains(patch, []byte("divergence")) {
		t.Errorf("three-dot diff: %s, %v", patch, err)
	}
	if _, err := repo.Diff(ctx, fork, head, nil); err == nil {
		t.Error("empty selection expanded to a whole-tree diff")
	}
	if _, err := repo.RangeDiff(ctx, "--output=unexpected", head, 0); err == nil {
		t.Error("option accepted as a revision")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "..", "invoked")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a Git helper ran: %v", err)
	}
}

func TestRepositoryBaseTree(t *testing.T) {
	r := newEvidenceRepo(t)
	r.put("src/odd\tname\n", "\x00stored\n")
	r.put("src/components.json", "{}")
	first := r.commit()
	r.put("../outside", "not in the commit")
	for name, target := range map[string]string{"escape": "../outside", "alias": "src", "src/link.tsx": "components.json"} {
		if err := os.Symlink(target, filepath.Join(r.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	r.git("update-index", "--add", "--cacheinfo", "160000,"+first+",module")
	r.git("add", "--", "escape", "alias", "src/link.tsx")
	r.git("commit", "-qm", "links")
	repo := engine.NewRepository(r.dir, r.env)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tree, err := repo.BaseTree(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	list, err := repo.Tree(ctx, "HEAD")
	if err != nil || !slices.Contains(list, prompt.TreeEntry{Mode: "120000", Path: "escape"}) || !slices.Contains(list, prompt.TreeEntry{Mode: "100644", Path: "src/odd\tname\n"}) {
		t.Fatalf("tree entries: %+v, %v", list, err)
	}
	// Advance the ref before the first FS access. The base must remain pinned.
	r.put("src/odd\tname\n", "changed")
	r.git("add", "--", "src")
	r.git("commit", "-qm", "advance")
	var links []string
	err = fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSymlink != 0 {
			links = append(links, name)
		}
		return err
	})
	if err != nil || !slices.Equal(links, []string{"alias", "escape", "src/link.tsx"}) {
		t.Fatalf("walked links: %q, %v", links, err)
	}
	for _, name := range []string{"escape", "alias/components.json", "src/link.tsx", "module", "../outside", "/src/components.json"} {
		if data, err := fs.ReadFile(tree, name); err == nil {
			t.Errorf("opened %q: %q", name, data)
		}
	}
	if info, err := fs.Stat(tree, "module"); err != nil || info.Mode().IsRegular() || info.IsDir() {
		t.Errorf("gitlink: %v, %v", info, err)
	}
	f, err := tree.Open("src/odd\tname\n")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if data, err := io.ReadAll(f); err != nil || string(data) != "\x00stored\n" {
		t.Errorf("pinned bytes: %q, %v", data, err)
	}
	cancel()
	if _, err := fs.ReadFile(tree, "src/components.json"); !errors.Is(err, context.Canceled) {
		t.Errorf("walk must not preload file contents; got %v", err)
	}
}
