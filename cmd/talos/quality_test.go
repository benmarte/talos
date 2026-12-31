package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/analytics"
)

func TestQualityPreviewRejectsAmbiguousOptions(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, args := range [][]string{
		{"run", "--dry-run=false"}, {"schedule", "--install=true"}, {"schedule", "-install"},
		{"run", "--days", "0x14"}, {"run", "--scorer", "fixture", "--role", "qa", "--limit", "0x10"},
	} {
		if _, err := parseQuality(args, now); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	opt, err := parseQuality([]string{"run", "--dry-run", "--days=010", "--role", "qa", "--scorer", "fixture", "--limit", "08"}, now)
	if err != nil || !opt.preview || opt.plan.Days != 10 || opt.plan.Limit != 8 {
		t.Fatalf("decimal preview: %+v: %v", opt, err)
	}
}

func TestQualityLocalReviewIsOncePerWindow(t *testing.T) {
	root := configDir(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TALOS_HARNESS", "codex")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := exec.CommandContext(t.Context(), "git", "init", "-q", "--template=").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("talos.pipeline.json", []byte(`{"vcs":{"repo":"example/widget"},"events":{"enabled":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"quality", "run", "--days", "0"}, {"quality", "schedule", "--anchor", "2026-03-02"}, {"quality", "schedule", "--scorer", "fit"}, {"quality", "schedule", "--every-days", "3"}, {"quality", "schedule", "--at", "25:30"}} {
		invoke(t, 2, args...)
	}
	preview := invoke(t, 0, "quality", "run", "--dry-run")
	if !strings.Contains(preview, `"preview": true`) {
		t.Fatal(preview)
	}
	latest := filepath.Join(root, ".git", "talos", "quality", "latest.json")
	if _, err := os.Stat(latest); !os.IsNotExist(err) {
		t.Fatal("preview wrote a report")
	}
	if got := invoke(t, 0, "quality", "schedule", "--anchor", "2020-02-01", "--every-days", "14", "--at", "15:10"); !strings.Contains(got, `"days": 14`) {
		t.Fatal(got)
	}
	first := invoke(t, 0, "quality", "due")
	if !strings.Contains(first, `"period_end"`) {
		t.Fatal(first)
	}
	b, err := os.ReadFile(latest)
	if err != nil || string(b) != first {
		t.Fatal("the report was not published atomically", err)
	}
	if next := invoke(t, 0, "quality", "due"); !strings.Contains(next, "not-due") {
		t.Fatalf("duplicate review: %s", next)
	}
	if err := os.WriteFile("talos.pipeline.json", []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, 0, "quality", "disable"); !strings.Contains(got, "null") {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "quality", "status"); !strings.Contains(got, `"schedule": null`) {
		t.Fatal(got)
	}
}
func TestQualityDueRequiresIntactAuthorization(t *testing.T) {
	configDir(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := exec.CommandContext(t.Context(), "git", "init", "-q", "--template=").Run(); err != nil {
		t.Fatal(err)
	}
	root, err := qualityRoot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("TALOS_HOME")
	dir := filepath.Join(root, "scorers", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("talos.pipeline.json", `{"vcs":{"repo":"example/widget"},"events":{"enabled":true}}`)
	write(filepath.Join(dir, "scorer.json"), `{"roles":["qa"]}`)
	write(filepath.Join(dir, "rubric.md"), "original")
	args := []string{"schedule", "--anchor", "2020-01-01", "--every-days", "7", "--scorer", "fixture", "--role", "qa"}
	invoke(t, 0, append([]string{"quality"}, args...)...)
	schedule := filepath.Join(home, "quality", qualityKey(root)+".json")
	raw, err := os.ReadFile(schedule)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := analytics.ParseQualityPlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	timer, err := qualityUnits("linux", root, home, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	timer.exec = func(context.Context, string, ...string) error { return errors.New("activation failed") }
	opt, err := parseQuality(append(args, "--install", "--at", "09:02"), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qualityCommand(t.Context(), opt, now, timer, io.Discard, io.Discard); err == nil {
		t.Fatal("failed activation accepted")
	}
	if saved, err := os.ReadFile(schedule); err != nil || !bytes.Equal(raw, saved) {
		t.Fatal("failed install replaced a valid schedule")
	}
	_, end, due, err := plan.Window(now)
	if !due || err != nil {
		t.Fatal("not due", err)
	}
	denied := func(cmd, why string) {
		t.Helper()
		_, err := qualityCommand(t.Context(), qualityOptions{cmd: cmd}, now, timer, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("wanted %q; got %v", why, err)
		}
	}
	lock, err := qualityLock(schedule + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	denied("disable", "another review")
	lock.Close()
	plan.Reserved = end.Format(time.DateOnly)
	write(schedule, string(qualityPlanJSON(plan)))
	denied("due", "interrupted")
	write(schedule, string(raw))
	write(filepath.Join(dir, "rubric.md"), "revised")
	denied("due", "rubric or configuration changed")
	write(filepath.Join(dir, "rubric.md"), "original")
	write("talos.pipeline.json", `{"vcs":{"repo":"example/widget"},"events":{"enabled":true},"agents":{"model":"revised"}}`)
	denied("due", "rubric or configuration changed")
	if _, err := os.Stat(filepath.Join(root, ".git", "talos", "quality", "latest.json")); !os.IsNotExist(err) {
		t.Fatal("refused review published a report")
	}
}

func TestQualityJudgeNeedsNewBoundReceipt(t *testing.T) {
	const row = `{"event":"scorer","quality_batch":"batch","issue":7,"pr":9,"pass":false,"stage":"qa","scorer":"fit","repo":"example/widget"}` + "\n"
	for _, mode := range []string{"missing", "wrong-stage", "rotate", "sample", "recorded"} {
		file := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.WriteFile(file, []byte(row), 0600); err != nil {
			t.Fatal(err)
		}
		p := &analytics.QualityPlan{Repo: "example/widget", Role: "qa", Scorer: "fit"}
		result := qualityJudge(t.Context(), file, p, analytics.MergedPR{Issue: 7, PR: 9}, "batch", func(_ context.Context, _ []string, out, _ io.Writer) int {
			text := row
			switch mode {
			case "missing":
				return 0
			case "wrong-stage":
				text = strings.Replace(row, `"qa"`, `"reviewer"`, 1)
			case "rotate":
				if err := os.Rename(file, file+".old"); err != nil {
					t.Fatal(err)
				}
			case "sample":
				io.WriteString(out, "score: skipped reason=sample\n")
				return 0
			}
			f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString(text); err != nil {
				t.Fatal(err)
			}
			f.Close()
			return 0
		})
		want := "receipt-missing"
		if mode == "recorded" || mode == "sample" {
			want = mode
		}
		if result != want {
			t.Fatalf("%s: %s", mode, result)
		}
	}
}
func TestQualityCalendarAndUnitRollback(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	opt, err := parseQuality([]string{"schedule"}, now)
	if err != nil || opt.plan.Anchor != "2027-01-01" {
		t.Fatal(opt, err)
	}
	for _, platform := range []string{"darwin", "linux"} {
		timer, err := qualityUnits(platform, filepath.Join(t.TempDir(), "a & b%"), t.TempDir(), t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		timer.exec = func(context.Context, string, ...string) error { return nil }
		if err = timer.change(t.Context(), "17:01"); err != nil {
			t.Fatal(err)
		}
		before, err := timer.existing()
		if err != nil {
			t.Fatal(err)
		}
		fail := true
		timer.exec = func(_ context.Context, _ string, args ...string) error {
			line := strings.Join(args, " ")
			if fail && (strings.Contains(line, "bootstrap") || strings.Contains(line, "restart")) {
				fail = false
				return errors.New("refused")
			}
			return nil
		}
		if err := timer.change(t.Context(), "19:05"); err == nil {
			t.Fatal("accepted failed installation")
		}
		after, err := timer.existing()
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range timer.paths {
			if len(before[file]) == 0 || !bytes.Equal(before[file], after[file]) {
				t.Fatal("did not restore prior unit")
			}
		}
		if err := timer.change(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(timer.paths[0]); !os.IsNotExist(err) {
			t.Fatal("unit retained")
		}
	}
}
func TestQualityReservationSurvivesRoundtrip(t *testing.T) {
	p := analytics.QualityPlan{Repo: "work/repo", Days: 7, Anchor: "2026-11-20", At: "17:00", Reserved: "2026-12-25", Scorer: "fit", Role: "qa", Limit: 3, Rubric: "pre", Config: "config"}
	b := qualityPlanJSON(&p)
	if !json.Valid(b) {
		t.Fatal("invalid schedule")
	}
	saved, err := analytics.ParseQualityPlan(b)
	if err != nil || saved.Reserved != p.Reserved || saved.Config != p.Config || saved.Limit != 3 {
		t.Fatal("lost authorization or crash reservation", err)
	}
}

// #1758: quality finds the repository the way the event writer does.
func TestQualityRepositoryFromOrigin(t *testing.T) {
	configDir(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TALOS_HARNESS", "codex")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v %s", args, err, out)
		}
	}
	git("init", "-q", "--template=")
	git("remote", "add", "origin", "https://github.com/acme/widget.git")
	repoOf := func(got string) string {
		var report struct{ Repo string }
		if err := json.Unmarshal([]byte(got), &report); err != nil {
			t.Fatalf("%v: %s", err, got)
		}
		return report.Repo
	}
	// Events are on by default; nothing is configured but the origin.
	if got := repoOf(invoke(t, 0, "quality", "run", "--dry-run")); got != "acme/widget" {
		t.Fatalf("origin: repo %q", got)
	}
	t.Setenv("PIPELINE_REPO", "other/name")
	if got := repoOf(invoke(t, 0, "quality", "run", "--dry-run")); got != "other/name" {
		t.Fatalf("override: repo %q", got)
	}
	t.Setenv("PIPELINE_REPO", "")
	if err := os.WriteFile("talos.pipeline.json", []byte(`{"events":{"enabled":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "quality", "run", "--dry-run")
	if err := os.Remove("talos.pipeline.json"); err != nil {
		t.Fatal(err)
	}
	git("remote", "set-url", "origin", t.TempDir())
	var out, diag bytes.Buffer
	if code := run(t.Context(), []string{"quality", "run", "--dry-run"}, &out, &diag); code != 1 || !strings.Contains(diag.String(), "no repository") {
		t.Fatalf("unusable origin: exit %d %q %q", code, out.String(), diag.String())
	}
}

// #1758: a PR the judge never graded is no failing score.
func TestQualityUnjudgedIsNotFailure(t *testing.T) {
	for reason, failed := range map[string]bool{"sample": false, "not-merged": false, "no-spec": false, "no-diff": false,
		"no-pr": false, "no-role": false, "role-mismatch": false, "judge-failed": true, "judge-answer-malformed": true,
		"scorer-invalid": true, "receipt-missing": true, "unheard-of": true} {
		j := &analytics.QualityJudging{Reasons: map[string]int{}}
		if stop := qualityCount(j, reason); stop != failed || (j.Failed == 1) != failed || (j.Skipped == 1) == failed || j.Reasons[reason] != 1 {
			t.Errorf("%s: stop=%v %+v", reason, stop, j)
		}
	}
	j := &analytics.QualityJudging{Reasons: map[string]int{}}
	if qualityCount(j, "recorded") || j.Recorded != 1 || j.Failed+j.Skipped != 0 {
		t.Errorf("recorded: %+v", j)
	}
}
