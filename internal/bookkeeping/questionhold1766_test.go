package bookkeeping

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// #1766: QuestionHold is the read every merge-capable path and `talos next`
// share. It holds the PR in every state the stop can leave, holds it when the
// state cannot be read, holds only that PR, and never writes.

func questionDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func dirState(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out = append(out, e.Name()+"="+string(raw))
	}
	return out
}

func TestQuestionHoldHoldsThePROfEveryState(t *testing.T) {
	for _, state := range []string{"owed\n12\n", "asked\n12\n", "taken\n12\n", "owed\n0\n"} {
		dir := questionDir(t, map[string]string{"talos-owner-question.9": state})
		before := dirState(t, dir)
		held, err := QuestionHold(dir, 12, 9)
		if held != HoldQuestion || err != nil {
			t.Errorf("%q: held=%q err=%v", state, held, err)
		}
		// pr 0: the PR is not known yet, any hold of the issue holds it.
		if held, err := QuestionHold(dir, 0, 9); held != HoldQuestion || err != nil {
			t.Errorf("%q unknown PR: held=%q err=%v", state, held, err)
		}
		if after := dirState(t, dir); !slices.Equal(before, after) {
			t.Errorf("%q: the read wrote: %v -> %v", state, before, after)
		}
	}
}

func TestQuestionHoldIsPerPR(t *testing.T) {
	dir := questionDir(t, map[string]string{
		"talos-owner-question.9":        "asked\n12\n",
		"talos-owner-question.9.123456": "asked\n14\n", // a temporary file of writeState
	})
	for _, tc := range []struct {
		pr, issue int
		want      string
	}{
		{12, 9, HoldQuestion},
		{13, 9, ""},           // another PR of the issue is not held by it
		{14, 9, ""},           // a temporary file holds nothing
		{20, 8, ""},           // a sibling issue
		{12, 8, HoldQuestion}, // the same PR asked for under another issue
	} {
		if held, err := QuestionHold(dir, tc.pr, tc.issue); held != tc.want || err != nil {
			t.Errorf("pr=%d issue=%d: held=%q err=%v, want %q", tc.pr, tc.issue, held, err, tc.want)
		}
	}
}

func TestQuestionHoldUnreadableHolds(t *testing.T) {
	for name, setup := range map[string]func(dir string){
		"malformed": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "talos-owner-question.9"), []byte("cleared\n12\n"), 0o600)
		},
		"truncated": func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "talos-owner-question.9"), []byte("asked\n"), 0o600)
		},
		"not a file": func(dir string) {
			_ = os.Mkdir(filepath.Join(dir, "talos-owner-question.9"), 0o700)
		},
	} {
		dir := t.TempDir()
		setup(dir)
		if held, err := QuestionHold(dir, 12, 9); held != HoldQuestion || err == nil {
			t.Errorf("%s: held=%q err=%v", name, held, err)
		}
		// Another issue's unreadable state holds that issue, not this sibling.
		if held, err := QuestionHold(dir, 20, 8); held != "" || err != nil {
			t.Errorf("%s sibling: held=%q err=%v", name, held, err)
		}
	}
	if held, err := QuestionHold("", 12, 9); held != HoldQuestion || err == nil {
		t.Errorf("no state directory: held=%q err=%v", held, err)
	}
	if held, err := QuestionHold(filepath.Join(t.TempDir(), "absent"), 12, 9); held != "" || err != nil {
		t.Errorf("no state yet: held=%q err=%v", held, err)
	}
}

// The foreground's own read and the shared one agree on the same file.
func TestQuestionHoldMatchesOwed(t *testing.T) {
	dir := questionDir(t, map[string]string{"talos-owner-question.9": "taken\n12\n"})
	k := &Keeper{env: Env{StateDir: dir}}
	st, ok, err := k.owed(9)
	if !ok || err != nil || st.state != "taken" || st.pr != 12 {
		t.Fatalf("owed: %+v %v %v", st, ok, err)
	}
	if held, err := QuestionHold(dir, st.pr, 9); held != HoldQuestion || err != nil {
		t.Fatalf("held=%q err=%v", held, err)
	}
}
