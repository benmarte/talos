package criteria

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// realGit runs the real git, with no user or system configuration.
func realGit(ctx context.Context, dir string, args []string) (GitResult, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return GitResult{Stdout: out.Bytes(), Stderr: errb.Bytes(), ExitCode: exit.ExitCode()}, nil
	}
	return GitResult{Stdout: out.Bytes(), Stderr: errb.Bytes()}, err
}

// #1761 against the real git: the correction must sit on the branch's own
// first-parent line after the red commit, never on a side branch merged in
// (whether or not that branch starts after red), never be a merge, and only
// edit the red commit's test files in place.
func TestRedCorrectionAncestry1761(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		build func(g func(...string) string, write func(path, text string)) // after red, on main
		why   string
	}{
		{"a fix on the branch line is accepted", func(g func(...string) string, write func(string, string)) {
			write(greet, "fixed\n")
			g("commit", "-qam", "fix fixture\n\nTalos-Red-Correction: RED")
		}, ""},
		{"a side branch from before red", func(g func(...string) string, write func(string, string)) {
			g("checkout", "-qb", "side", "BASE")
			write(greet, "fixed\n")
			g("add", greet)
			g("commit", "-qm", "fix fixture\n\nTalos-Red-Correction: RED")
			g("checkout", "-q", "main")
			g("merge", "-q", "--no-ff", "-X", "theirs", "-m", "merge side", "side")
		}, "it is not on the branch's own history after the red commit"},
		{"a side branch from red", func(g func(...string) string, write func(string, string)) {
			g("checkout", "-qb", "side", "RED")
			write(greet, "fixed\n")
			g("commit", "-qam", "fix fixture\n\nTalos-Red-Correction: RED")
			g("checkout", "-q", "main")
			write("src.txt", "more\n")
			g("commit", "-qam", "more code")
			g("merge", "-q", "--no-ff", "-m", "merge side", "side")
		}, "it is not on the branch's own history after the red commit"},
		{"a merge commit", func(g func(...string) string, write func(string, string)) {
			g("checkout", "-qb", "side", "RED")
			write("src.txt", "side\n")
			g("commit", "-qam", "side code")
			g("checkout", "-q", "main")
			write(greet, "fixed\n")
			g("commit", "-qam", "main fix")
			g("merge", "-q", "--no-ff", "-m", "merge side\n\nTalos-Red-Correction: RED", "side")
		}, "it is a merge commit"},
		{"a fix that drops a red test file", func(g func(...string) string, write func(string, string)) {
			g("rm", "-q", greet)
			g("commit", "-qm", "drop fixture\n\nTalos-Red-Correction: RED")
		}, "it drops tests/test-greet.sh, a test file of the red commit"},
		{"a fix that renames a red test file", func(g func(...string) string, write func(string, string)) {
			g("mv", greet, "tests/test-hello.sh")
			g("commit", "-qm", "rename fixture\n\nTalos-Red-Correction: RED")
		}, "it drops tests/test-greet.sh, a test file of the red commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			g := func(args ...string) string {
				t.Helper()
				res, err := realGit(ctx, dir, args)
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("git %v: %v %s", args, err, res.Stderr)
				}
				return strings.TrimSpace(string(res.Stdout))
			}
			write := func(path, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g("init", "-q", "-b", "main")
			write("src.txt", "base\n")
			g("add", ".")
			g("commit", "-qm", "base")
			base := g("rev-parse", "HEAD")
			write(greet, "broken\n")
			g("add", greet)
			g("commit", "-qm", "red tests")
			red := g("rev-parse", "HEAD")
			sub := func(args ...string) string {
				for i, a := range args {
					args[i] = strings.NewReplacer("RED", red, "BASE", base).Replace(a)
				}
				return g(args...)
			}
			tc.build(sub, write)
			head := g("rev-parse", "HEAD")

			j := &job{Engine: &Engine{Git: realGit}, ctx: ctx, top: dir, red: red, redLabel: short(red)}
			sha, files, refused := j.redCorrection(head)
			if tc.why == "" {
				equal(t, "refused", refused, "")
				equal(t, "files", strings.Join(files, ","), greet)
				if sha == "" {
					t.Fatal("no correction found")
				}
				return
			}
			if sha == "" || !strings.Contains(refused, tc.why) {
				t.Fatalf("refused %q (correction %q), want it to say %q", refused, sha, tc.why)
			}
			equal(t, "no files", len(files), 0)
		})
	}
}
