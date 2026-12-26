package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Git invokes the binary through a stage-private commit-msg symlink. The
// operator's hook gets the original arguments and can still veto the commit.
func commitMessage(args []string) int {
	original, trailer := os.Getenv("TALOS_COMMIT_HOOK"), os.Getenv("TALOS_COAUTHOR")
	if len(args) != 1 || args[0] == "" || !filepath.IsAbs(original) || filepath.Base(original) != "commit-msg" || !strings.HasPrefix(trailer, "Co-authored-by: ") || strings.ContainsAny(trailer, "\r\n") {
		return 1
	}
	run := func(cmd *exec.Cmd) int {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() > 0 {
				return exit.ExitCode()
			}
			return 1
		}
		return 0
	}
	info, err := os.Stat(original)
	if err != nil && !os.IsNotExist(err) {
		return 1
	}
	if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
		if self, err := os.Stat(os.Args[0]); err == nil && os.SameFile(info, self) {
			return 1
		}
		if code := run(exec.Command(original, args...)); code != 0 {
			return code
		}
	}
	return run(exec.Command("git", "interpret-trailers", "--in-place", "--if-exists", "addIfDifferent", "--trailer", trailer, "--", args[0]))
}
