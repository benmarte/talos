package engine

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
)

func TestPostMergeValidatesBeforeAccess(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	for _, args := range []string{
		"", "9", "9 x", "0 42", "9 -42", "9 +42", "9 42 extra", "9 42 --ci-runs", "9 42 --ci-runs 9223372036854775808",
		"9 42 --ci-runs -1", "9 42 --handoff --heal", "9 42 --ci-runs 0 --handoff", "9 42 --details-file missing",
		"9 42 --handoff --details-file .", "9 42 --details-file missing --handoff", "9 42 --handoff --details-file",
	} {
		if _, ok := PostMergeArgs(e.Dir, strings.Fields(args)); ok {
			t.Errorf("accepted invalid request %q", args)
		}
	}
	var out bytes.Buffer
	if code := e.PostMerge(t.Context(), landing.ManualRequest{PR: 9, Issue: 42}, &out, io.Discard); code != 1 || out.String() != "stop reason=scratch-unavailable\n" {
		t.Fatalf("without hosted checkout: %d %q", code, out.String())
	}
}

func TestPostMergeDetailsAreOnlyData(t *testing.T) {
	dir := t.TempDir()
	const text = "- Evidence: https://example.test/item\n$(untrusted) ${TOKEN}"
	engineFile(t, dir, "evidence.txt", text+"\n")
	args := []string{"9", "42", "--details-file", "evidence.txt", "--handoff"}
	if req, ok := PostMergeArgs(dir, []string{"009", "42", "--ci-runs", "5", "--ci-runs", "0"}); !ok || req.PR != 9 || req.CIRuns != "0" {
		t.Fatalf("last CI count did not win: %+v valid=%v", req, ok)
	}
	if req, ok := PostMergeArgs(dir, args); !ok || req.Details != text || !req.Handoff {
		t.Fatalf("details changed: %+v valid=%v", req, ok)
	}
	if err := os.Symlink("evidence.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	args[3] = "link"
	if _, ok := PostMergeArgs(dir, args); ok {
		t.Fatal("followed a linked details file")
	}
	if req, ok := PostMergeArgs(dir, []string{"9", "42", "--heal", "--ci-runs", "0"}); !ok || req.CIRuns != "0" || !req.Heal {
		t.Fatalf("explicit zero CI count became unknown: %+v valid=%v", req, ok)
	}
}

func TestPostMergeCannotEscapeDispatchScope(t *testing.T) {
	for _, pin := range []string{"TALOS_ROLE=developer", "TALOS_ISSUE=41", "TALOS_PR_NUMBER=99", "TALOS_RESULT_READONLY=1"} {
		e := &Engine{Dir: t.TempDir(), Env: []string{pin}, Landing: &landing.Service{}, Lanes: &lanes.Repo{}}
		var out bytes.Buffer
		if code := e.PostMerge(t.Context(), landing.ManualRequest{PR: 9, Issue: 42, Handoff: true}, &out, io.Discard); code != 1 || out.String() != "stop reason=result-readonly\n" {
			t.Errorf("%q did not deny handoff: %d %q", pin, code, out.String())
		}
	}
}
