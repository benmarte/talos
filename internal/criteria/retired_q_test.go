package criteria

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The recordings test-work-video-827.sh writes, as <path>:<bytes>.
const (
	walkLoginV = "test-results/login-signs-in-chromium/video.webm:4"
	walkLoginP = "test-results/login-signs-in-chromium/test-finished-1.png:7"
	walkCheckV = "test-results/checkout-pays-chromium/video.webm:5"
	walkCheckP = "test-results/checkout-pays-chromium/test-finished-1.png:6"
)

// walkCase is one qa-run of test-work-video-827.sh: the PR changes feature.txt
// and each touch file; three specs live at the base.
type walkCase struct {
	walk     map[string]any // the verify.walk.* keys; nil leaves them unset
	noE2E    bool           // no verify.e2e: the head test run writes the files
	noArt    bool           // verify.e2e_artifacts has no dir and include
	touch    []string
	files    []string // written by the e2e run, <path>:<bytes>
	failShot bool     // the head tests fail and the first run writes a screenshot
	uploadRC int
}

type walkResult struct {
	QARun
	attached []string // each upload as "<name>:<bytes> ..."
}

func walkRun(t *testing.T, c walkCase) walkResult {
	t.Helper()
	impl := map[string]string{greet: "check", "feature.txt": "hello"}
	if c.failShot {
		impl = map[string]string{greet: "check"}
	}
	specs := []string{"web/e2e/login.spec.ts", "web/e2e/login-failure.spec.ts", "web/e2e/checkout.spec.ts"}
	r := newRepo(t, map[string]string{greet: "check"}, impl)
	cfg := map[string]any{}
	if !c.noArt {
		cfg["verify.e2e_artifacts.dir"] = "test-results"
		cfg["verify.e2e_artifacts.include"] = []any{"*.png", "*.webm", "*.zip"}
	}
	if !c.noE2E {
		cfg["verify.e2e"] = "bash tools/e2e-art.sh"
	}
	for k, v := range c.walk {
		cfg["verify.walk."+k] = v
	}
	// The fake answers the walk's three listings: what the PR changed, what it
	// added, modified or renamed, and what is tracked.
	changed := append([]string{greet, "feature.txt"}, c.touch...)
	nul := func(paths []string) *GitResult {
		return &GitResult{Stdout: []byte(strings.Join(paths, "\x00") + "\x00")}
	}
	r.hook = func(call string) *GitResult {
		switch call {
		case "diff --name-only -z " + baseSHA + "..HEAD":
			return nul(changed)
		case "diff --name-only --diff-filter=AMR -z " + baseSHA + "..HEAD":
			return nul(changed)
		case "ls-files -z":
			return nul(append(append([]string{"README.md", greet}, specs...), "web/src/app.ts"))
		}
		return nil
	}
	e := r.engine(greetSpec, cfg)
	var out walkResult
	e.Attach = func(_ context.Context, pr, head string, files []string) error {
		line := "attach-files " + pr
		for _, f := range files {
			info, err := os.Stat(f)
			if err != nil {
				t.Errorf("an attached file is gone: %v", err)
				continue
			}
			line += fmt.Sprintf(" %s:%d", filepath.Base(f), info.Size())
		}
		out.attached = append(out.attached, line)
		if c.uploadRC != 0 {
			return exitError(c.uploadRC)
		}
		return nil
	}
	write := func() {
		for _, spec := range c.files {
			path, n, _ := strings.Cut(spec, ":")
			var size int
			fmt.Sscan(n, &size)
			r.write(r.dir, path, strings.Repeat("x", size))
		}
	}
	shot := false
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		switch {
		case cmd.Kind == CommandE2E:
			write()
			return CommandResult{}, nil
		case c.failShot && cmd.Kind == CommandTests && r.at[r.dir] == headSHA:
			if !shot {
				shot = true
				r.write(r.dir, "test-results/login-fails-chromium/test-failed-1.png", "FAIL")
			}
			return CommandResult{Output: []byte(badGreet), ExitCode: 1}, nil
		}
		return r.run(ctx, cmd)
	}
	out.QARun = qa(e, "")
	return out
}

func (w walkResult) lines(prefix string) []string {
	var out []string
	for _, l := range strings.Split(w.Stdout, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

// before says the first line starting with a comes ahead of the one with b.
func (w walkResult) before(a, b string) bool {
	i, j := strings.Index(w.Stdout, a), strings.Index(w.Stdout, b)
	return i >= 0 && j >= 0 && i < j
}

var walkSpecs = []any{"web/e2e/**/*.spec.ts"}

// test-work-video-827.sh AC2: with verify.walk.specs unset, {} or empty, qa-run
// attaches what verify.e2e_artifacts gives it and prints no work video line.
func TestRetiredQ_WalkUnsetKeepsTheArtifactUpload(t *testing.T) {
	for name, walk := range map[string]map[string]any{"unset": nil, "{}": {}, "empty specs": {"specs": []any{}}} {
		got := walkRun(t, walkCase{walk: walk, touch: []string{"web/e2e/login.spec.ts"},
			files: []string{walkLoginP, walkLoginV, walkCheckV, "test-results/login-signs-in-chromium/trace.zip:9"}})
		equal(t, name+" exit", got.ExitCode, ExitOK)
		equal(t, name+" work video lines", len(got.lines("qa-run: work video")), 0)
		equal(t, name+" upload", got.attached, []string{"attach-files 9 checkout-pays-chromium-video.webm:5 login-signs-in-chromium-test-finished-1.png:7 login-signs-in-chromium-trace.zip:9 login-signs-in-chromium-video.webm:4"})
		has(t, name, got.Stdout, "\nqa-run: verdict PASS (1 test criteria green, 1 prose to hand-check) e2e ok\n")
	}
}

// test-work-video-827.sh AC3/AC4/AC5: only the touched spec's recordings are
// attached; a longer spec slug (login-failure) owns its folders; per folder
// every video and the last picture, nothing else; the line comes ahead of
// the verdict.
func TestRetiredQ_WalkAttachesOnlyTheTouchedSpecsRecordings(t *testing.T) {
	got := walkRun(t, walkCase{walk: map[string]any{"specs": walkSpecs}, touch: []string{"web/e2e/login.spec.ts"},
		files: []string{walkLoginV, walkLoginP, walkCheckV, walkCheckP}})
	equal(t, "AC3 exit", got.ExitCode, ExitOK)
	equal(t, "AC3 upload", got.attached, []string{"attach-files 9 login-signs-in-chromium-test-finished-1.png:7 login-signs-in-chromium-video.webm:4"})
	equal(t, "AC3 line", got.lines("qa-run: work video"), []string{"qa-run: work video attached (2 file(s))"})
	lacks(t, "AC3", got.Stdout, "e2e artifacts")
	equal(t, "AC3 verdict", len(got.lines("qa-run: verdict PASS ")), 1)
	equal(t, "AC3 the line is ahead of the verdict", got.before("qa-run: work video", "qa-run: verdict PASS"), true)

	got = walkRun(t, walkCase{walk: map[string]any{"specs": walkSpecs}, touch: []string{"web/e2e/login.spec.ts"},
		files: []string{"test-results/login-failure-bad-pw-chromium/video.webm:3", "test-results/login-failure-bad-pw-chromium/test-failed-1.png:2", walkLoginV}})
	equal(t, "AC4 login-failure-* is not login's", got.attached, []string{"attach-files 9 login-signs-in-chromium-video.webm:4"})
	equal(t, "AC4 line", got.lines("qa-run: work video"), []string{"qa-run: work video attached (1 file(s))"})

	got = walkRun(t, walkCase{walk: map[string]any{"specs": walkSpecs}, touch: []string{"web/e2e/login-failure.spec.ts"},
		files: []string{"test-results/login-failure-bad-pw-chromium/video.webm:3", walkLoginV}})
	equal(t, "AC4 login-failure.spec.ts", got.attached, []string{"attach-files 9 login-failure-bad-pw-chromium-video.webm:3"})

	got = walkRun(t, walkCase{walk: map[string]any{"specs": walkSpecs}, touch: []string{"web/e2e/login.spec.ts"},
		files: []string{"test-results/login-a-chromium/video.webm:4", "test-results/login-a-chromium/test-failed-1.png:5",
			"test-results/login-a-chromium/test-failed-2.png:6", "test-results/login-a-chromium/trace.zip:9"}})
	equal(t, "AC5 upload", got.attached, []string{"attach-files 9 login-a-chromium-test-failed-2.png:6 login-a-chromium-video.webm:4"})
	equal(t, "AC5 line", got.lines("qa-run: work video"), []string{"qa-run: work video attached (2 file(s))"})
}

// test-work-video-827.sh AC6: verify.walk.max_mb keeps the sorted-order files
// that fit and says how many it skipped; with none fitting nothing is posted.
// Neither changes the exit code.
func TestRetiredQ_WalkCap(t *testing.T) {
	capped := map[string]any{"specs": walkSpecs, "max_mb": 1}
	got := walkRun(t, walkCase{walk: capped, touch: []string{"web/e2e/login.spec.ts"},
		files: []string{"test-results/login-a-chromium/video.webm:600000", "test-results/login-b-chromium/video.webm:600000", "test-results/login-b-chromium/test-finished-1.png:100"}})
	equal(t, "exit", got.ExitCode, ExitOK)
	equal(t, "upload", got.attached, []string{"attach-files 9 login-a-chromium-video.webm:600000 login-b-chromium-test-finished-1.png:100"})
	has(t, "attached", got.Stdout, "qa-run: work video attached (2 file(s))\n")
	has(t, "skipped", got.Stdout, "qa-run: work video skipped 1 file(s) over the 1 MB cap\n")

	got = walkRun(t, walkCase{walk: capped, touch: []string{"web/e2e/login.spec.ts"}, files: []string{"test-results/login-a-chromium/video.webm:2000000"}})
	equal(t, "none fits exit", got.ExitCode, ExitOK)
	equal(t, "none fits upload", len(got.attached), 0)
	equal(t, "none fits line", got.lines("qa-run: work video"), []string{"qa-run: work video not attached (over the 1 MB cap)"})
}

// test-work-video-827.sh AC7: each reason nothing was attached is one line,
// and none of them changes the exit code or the verdict.
func TestRetiredQ_WalkNotAttachedLines(t *testing.T) {
	walk := map[string]any{"specs": walkSpecs}
	for _, c := range []struct {
		name string
		run  walkCase
		line string
		post bool
	}{
		{"no spec touched", walkCase{touch: []string{"web/src/app.ts"}, files: []string{walkLoginV}}, "no e2e spec touched by the PR", false},
		{"no recording", walkCase{touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkCheckV}}, "no recording found for the touched spec(s)", false},
		{"upload failed", walkCase{touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkLoginV}, uploadRC: 3}, "upload failed (exit 3)", true},
		{"dir and include unset", walkCase{touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkLoginV}, noArt: true},
			"verify.e2e_artifacts.dir and include are not set", false},
	} {
		c.run.walk = walk
		got := walkRun(t, c.run)
		equal(t, c.name+" exit", got.ExitCode, ExitOK)
		equal(t, c.name+" line", got.lines("qa-run: work video"), []string{"qa-run: work video not attached (" + c.line + ")"})
		equal(t, c.name+" posted", len(got.attached) > 0, c.post)
		equal(t, c.name+" verdict", len(got.lines("qa-run: verdict PASS ")), 1)
	}
}

// test-work-video-827.sh AC8: a failing head run still attaches the touched
// spec's screenshot, ahead of the FAIL verdict.
func TestRetiredQ_WalkRunsOnAFail(t *testing.T) {
	got := walkRun(t, walkCase{walk: map[string]any{"specs": walkSpecs}, noE2E: true, failShot: true, touch: []string{"web/e2e/login.spec.ts"}})
	equal(t, "exit", got.ExitCode, ExitFail)
	equal(t, "upload", got.attached, []string{"attach-files 9 login-fails-chromium-test-failed-1.png:4"})
	equal(t, "line", got.lines("qa-run: work video"), []string{"qa-run: work video attached (1 file(s))"})
	equal(t, "the line is ahead of the FAIL verdict", got.before("qa-run: work video", "qa-run: verdict FAIL"), true)
}

// test-work-video-827.sh AC9: verify.walk.require_video turns a PASS without
// an attached video into a FAIL naming the reason; an upload failure does not,
// and verify.walk.ui_paths limits it to PRs that change those paths.
func TestRetiredQ_WalkRequireVideo(t *testing.T) {
	req := map[string]any{"specs": walkSpecs, "require_video": true, "max_mb": 1}
	ui := map[string]any{"specs": walkSpecs, "require_video": true, "ui_paths": []any{"web/src/**"}}
	for _, c := range []struct {
		name string
		run  walkCase
		code int
		line string
	}{
		{"no spec touched", walkCase{walk: req, touch: []string{"web/src/app.ts"}, files: []string{walkLoginV}}, ExitFail,
			"qa-run: verdict FAIL work video not attached (no e2e spec touched by the PR)"},
		{"no recording", walkCase{walk: req, touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkCheckV}}, ExitFail,
			"qa-run: verdict FAIL work video not attached (no recording found for the touched spec(s))"},
		{"over the cap", walkCase{walk: req, touch: []string{"web/e2e/login.spec.ts"}, files: []string{"test-results/login-a-chromium/video.webm:2000000"}}, ExitFail,
			"qa-run: verdict FAIL work video not attached (over the 1 MB cap)"},
		{"a video attached", walkCase{walk: req, touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkLoginV}}, ExitOK, "qa-run: verdict PASS"},
		{"upload failed", walkCase{walk: req, touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkLoginV}, uploadRC: 3}, ExitOK, "qa-run: verdict PASS"},
		{"only a screenshot", walkCase{walk: req, touch: []string{"web/e2e/login.spec.ts"}, files: []string{walkLoginP}}, ExitFail,
			"qa-run: verdict FAIL work video not attached ("},
		{"require_video false", walkCase{walk: map[string]any{"specs": walkSpecs, "require_video": false}, touch: []string{"web/src/app.ts"}}, ExitOK, "qa-run: verdict PASS"},
		{"outside ui_paths", walkCase{walk: ui}, ExitOK, "qa-run: work video not attached (no e2e spec touched by the PR)"},
		{"inside ui_paths", walkCase{walk: ui, touch: []string{"web/src/app.ts"}}, ExitFail,
			"qa-run: verdict FAIL work video not attached (no e2e spec touched by the PR)"},
	} {
		got := walkRun(t, c.run)
		equal(t, c.name+" exit", got.ExitCode, c.code)
		has(t, c.name, got.Stdout, c.line)
	}
}
