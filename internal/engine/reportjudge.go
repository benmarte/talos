package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/runner"
)

func (e *Engine) bindScore(ctx context.Context, env *analytics.Env) {
	env.Judge = func(args []string, stdout, stderr io.Writer) int {
		if e.mergeReadOnly() {
			return reportStop(stdout, "result-readonly", 1)
		}
		var path string
		log := stageLog{env: e.Env}
		backend := analytics.JudgeBackend{
			Repo: env.Repo, CheckBatch: env.Quality.Scorer != nil,
			Load: func(issue int, only string, scheduled bool) (map[string]analytics.ScorerFiles, string, error) {
				if err := e.checkRoute(ctx); err != nil {
					return nil, "", err
				}
				return e.judgeInputs(ctx, issue, only, scheduled)
			},
			Evidence: func(task analytics.JudgeTask, mergedOnly bool) analytics.ScoreInput {
				return e.judgeEvidence(ctx, task, mergedOnly)
			},
			Diff: func(pr string, scheduled bool) []byte { return e.judgeDiff(ctx, pr, scheduled) },
			Run: func(profile, prompt, batch string) (string, analytics.ScoreRecord, error) {
				var record analytics.ScoreRecord
				if log.laneSecret(profile) || decisionKey(e.Config, "events.enabled") == "false" || batch != "" && (env.Repo == "" || env.Repo == "<redacted>") {
					return "", record, errors.New("cannot record scorer event")
				}
				var err error
				path, err = e.eventLogPath()
				if err != nil {
					return "", record, err
				}
				return e.runJudge(ctx, profile, prompt, batch)
			},
			Append: func(row analytics.Event) error {
				if err := e.checkRoute(ctx); err != nil {
					return err
				}
				for _, key := range []string{"verdict", "scorer", "stage", "stage_profile", "model"} {
					if text, ok := row[key].(string); ok && log.laneSecret(text) {
						return errors.New("refusing sensitive scorer metadata")
					}
				}
				row["summary"] = log.clean(row["summary"].(string), 200)
				return events.Append(ctx, path, row)
			},
		}
		code := backend.Score(args, stdout, stderr)
		if ctx.Err() != nil {
			return reportStop(stdout, "interrupted", 130)
		}
		return code
	}
}

// Rebuild a single connection from the selected profile's resolved view.
// Never let a stage fallback, extra CLI switch, borrowed role, or permission
// override change the prompt-only contract after it has been checked.
func judgeConnection(cfg runner.Config, name string) (runner.Config, error) {
	a, ok := cfg.Profiles[name]
	if !ok {
		return runner.Config{}, analytics.ErrJudgeProfile
	}
	return promptOnlyConnection(a, name, "scorer")
}

func promptOnlyConnection(a runner.Agents, name, stage string) (runner.Config, error) {
	if a.Unusable != "" || a.Roles[stage].Profile != "" || len(a.RunnerArgs) != 0 {
		return runner.Config{}, analytics.ErrJudgeProfile
	}
	selected := runner.Config{Agents: a, Profile: name}
	c, err := selected.Primary(stage, false)
	if err != nil || strings.HasPrefix(c.Model, "-") || strings.ContainsAny(c.Model, "\r\n\x00") {
		return runner.Config{}, analytics.ErrJudgeProfile
	}
	role := a.Roles[stage]
	role.Fallback, role.ClaudeAllowedTools, role.ClaudePermissionMode = nil, nil, ""
	a.Roles = map[string]runner.Role{stage: role}
	a.Fallback, a.ClaudeAllowedTools, a.ClaudePermissionMode = nil, nil, ""
	switch c.Runner {
	case runner.Claude:
		a.RunnerArgs = []string{"--restricted", "--safe-mode", "--disable-slash-commands", "--strict-mcp-config", "--no-session-persistence", "--tools", "", "--permission-mode", "dontAsk"}
	case runner.Pi:
		a.RunnerArgs = []string{"--no-tools", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-session"}
		if c.Model != "" && c.Model != "auto" {
			a.RunnerArgs = append(a.RunnerArgs, "--model", c.Model)
		}
	default:
		// A generic read-only filesystem sandbox still exposes shell tools,
		// network clients and user MCP servers to instructions in the diff.
		return runner.Config{}, analytics.ErrJudgeProfile
	}
	selected.Agents = a
	return selected, nil
}

// Do not grade a prefix if a CLI dumps a transcript instead of its answer.
// A buffered runner can replay output without propagating the writer error.
type judgeReply struct {
	text     strings.Builder
	overflow bool
}

func (w *judgeReply) Write(p []byte) (int, error) {
	if len(p) > (1<<20)-w.text.Len() {
		w.overflow = true
		return 0, io.ErrShortWrite
	}
	return w.text.Write(p)
}

func (e *Engine) runJudge(ctx context.Context, profile, prompt, batch string) (string, analytics.ScoreRecord, error) {
	var record analytics.ScoreRecord
	r, err := e.stageRunner()
	if err != nil {
		return "", record, analytics.ErrJudgeProfile
	}
	record.StageProfile = r.Config.Profile
	r.Config, err = judgeConnection(r.Config, profile)
	if err != nil {
		return "", record, err
	}
	program, err := os.Executable()
	if err != nil {
		return "", record, err
	}
	role, err := fs.ReadFile(talos.Assets(), "agents/scorer.md")
	if err != nil {
		return "", record, err
	}
	// Do not load checkout instructions, MCP settings, hooks, or a previous
	// dispatch's identity. Only the model CLI's own authentication is relevant.
	dir, err := os.MkdirTemp("", "talos-score-")
	if err != nil {
		return "", record, err
	}
	defer os.RemoveAll(dir)
	env := []string{"TALOS_RESULT_READONLY=1", "TALOS_PROFILE=" + profile, "TALOS_QUALITY_BATCH=" + batch, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}
	for _, name := range []string{"PATH", "HOME", "LANG", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CONFIG_DIR"} {
		if value := envValue(e.Env, name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	var reply judgeReply
	log := stageLog{env: e.Env}
	result, err := r.Run(ctx, runner.Request{
		Role: "scorer", Task: log.clean(prompt, len(prompt)), NativeProgram: program, ProfileText: role,
		Dir: dir, Env: env, Detached: true, Stdout: &reply, CheckPolicy: e.checkRoute,
	})
	if err != nil || reply.overflow || result.ExitCode != 0 || result.Mutated != "" || result.Wrote != "" || result.Canceled || len(result.Attempts) != 1 {
		return "", record, errors.New("judge execution failed")
	}
	attempt := result.Attempts[0]
	if !attempt.Launched || attempt.GroupAlive || attempt.TimedOut || attempt.ExitCode != 0 {
		return "", record, errors.New("incomplete judge execution")
	}
	record.Runner, record.Model = string(attempt.Runner), attempt.Model
	if batch != "" {
		// Never parse a child's arbitrary stderr as a usage receipt. Only
		// the runner's structured, measured fields can contribute counts.
		figure := func(n *int64) string {
			if n == nil {
				return "null"
			}
			return strconv.FormatInt(*n, 10)
		}
		u := attempt.Usage
		record.JudgeLog = fmt.Appendf(nil, "talos:usage runner=%s tokens=%s input=%s output=%s cache_write=%s cache_read=%s\n", attempt.Runner,
			figure(u.Tokens), figure(u.InputTokens), figure(u.OutputTokens), figure(u.CacheWriteTokens), figure(u.CacheReadTokens))
	}
	answer := reply.text.String()
	for _, entry := range e.Env {
		key, secret, _ := strings.Cut(entry, "=")
		if len(secret) >= 8 && secretEnvName.MatchString(key) {
			answer = strings.ReplaceAll(answer, secret, "<redacted>")
		}
	}
	return answer, record, nil
}
