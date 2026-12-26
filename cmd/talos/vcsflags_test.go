package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVCSOverrideAndReviewPreview(t *testing.T) {
	offlineProject(t, `{"vcs":{"provider":"github","repo":"other/base"}}`)
	if got := invoke(t, 0, "vcs", "--repo", "team/widget", "resolve-repo"); strings.TrimSpace(got) != "team/widget" {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "vcs", "--dry-run", "post-approval", "5", "qa"); !strings.Contains(got, "post marker role=qa") {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "vcs", "check-approval-sha", "5", "--require-ci", "--dry-run"); !strings.Contains(got, "[dry-run] check-approval-sha 5:") {
		t.Fatal(got)
	}
	invoke(t, 1, "vcs", "--dry-run", "post-approval", "5", "reviewer")
	invoke(t, 2, "vcs", "--repo", "x/../widget", "resolve-repo")
	t.Setenv("TALOS_RUN_SEAL", "run")
	invoke(t, 2, "vcs", "--repo", "team/widget", "resolve-repo")
}

func TestVCSJudgePreservesNULBoundaries(t *testing.T) {
	dir := offlineProject(t, `{"vcs":{"provider":"github","repo":"owner/repo"}}`)
	input := filepath.Join(dir, "paths")
	if err := os.WriteFile(input, []byte("safe path\x00folder with spaces/.env\x00\nother\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out, diag bytes.Buffer
	if code := runVCS(t.Context(), []string{"forbidden-files-judge"}, f, &out, &diag); code != 0 || out.String() != "judged=3\x00folder with spaces/.env\x00" {
		t.Fatalf("exit=%d output=%q error=%s", code, out.String(), diag.String())
	}
}
