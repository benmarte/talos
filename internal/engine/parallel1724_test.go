package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

// TestParallelJudgesAreEachClassified1724: two read-only judges run side by
// side and both children fail, each in its own way. Each failure goes to the
// detached run's class log once, under its own role, including the one that
// is not the round's lead; a second pass writes nothing more.
func TestParallelJudgesAreEachClassified1724(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, ` ,"events":{"enabled":false},"map":{"enabled":false}`)
	bin := t.TempDir()
	fake := `#!/bin/sh
/bin/cat >/dev/null
case "$TALOS_ROLE" in
reviewer) echo "Not logged in. Please run /login (sk-test-SECRET-1724)" >&2 ;;
*) echo "open /private/key: permission denied (SECRET-1724)" >&2 ;;
esac
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var jobs []preparedReview
	for _, role := range []string{"reviewer", "security"} {
		pin := strings.Repeat("a", 40) + ":spec-" + strings.Repeat("b", 16) + ":" + strings.Repeat("c", 64) + ":" + strings.Repeat("d", 64)
		r := &runner.Runner{}
		r.Config.Agents.Runner = runner.Claude
		r.Config.Agents.Model = "opus"
		env := append(slices.Clone(e.Env), "PATH="+bin+":/usr/bin:/bin", "TALOS_RESULT_READONLY=1", "TALOS_RESULT_CONTEXT="+pin)
		ask := runner.Request{Role: role, Issue: 7, NativeProgram: "/private/talos", Dir: e.Dir, Env: env, Driven: true, Detached: true,
			Parallel: &runner.Parallel{ReadOnly: true, ResultContext: pin}, CheckPolicy: func(ctx context.Context) error { return config.CheckRun(ctx, e.Dir, env) }}
		x := Execution{Request: prompt.Request{Issue: 7, Role: role, ResultContext: pin, PR: 19}}
		jobs = append(jobs, preparedReview{x, stagePlan{runner: r, ask: ask, env: env, dir: e.Dir, program: ask.NativeProgram, scripts: "/private/scripts",
			profile: []byte("Review the change."), rendered: &prompt.Result{Prompt: []byte("Review as " + role)}}})
	}
	answers := parallelJudgments(ctx, jobs, io.Discard, e)
	logged := map[string]string{}
	f := &foreground{e: e, failed: func(role string, stderr []byte) error {
		if _, twice := logged[role]; twice {
			t.Errorf("%s classified twice", role)
		}
		logged[role] = string(stderr)
		return nil
	}}
	f.classifyAnswers(answers)
	f.classifyAnswers(answers)
	if !strings.Contains(logged["reviewer"], "/login") || !strings.Contains(logged["security"], "permission denied") || len(logged) != 2 {
		t.Fatalf("classified %q", logged)
	}
	for _, a := range answers {
		if a.x.Result.ExitCode == 0 || len(a.x.Result.FailedStderr) != 0 {
			t.Errorf("%s: exit %d, stderr kept after classification", a.x.Request.Role, a.x.Result.ExitCode)
		}
	}
}
