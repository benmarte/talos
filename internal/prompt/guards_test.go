package prompt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeveloperGuardsStayInWorktree(t *testing.T) {
	b := newBench(t)
	b.config["verify.dev_tests"] = []string{"go test ./widget"}
	work := filepath.Join(b.opt.Checkout, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join(work, "local_test.go"), filepath.Join(b.opt.Checkout, "outside_test.go")} {
		if err := os.WriteFile(name, []byte("filepath.WalkDir(root, visit)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../outside_test.go", filepath.Join(work, "link_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(work, "parent")); err != nil {
		t.Fatal(err)
	}
	b.repo.files = []string{"local_test.go", "link_test.go", "parent/outside_test.go"}
	text := string(b.render(t, Request{Role: "developer", Issue: 468, Worktree: work}).Prompt)
	has(t, text, "local_test.go")
	hasNot(t, text, "link_test.go", "outside_test.go")
}
