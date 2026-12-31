package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
)

type qualityOptions struct {
	cmd              string
	preview, install bool
	plan             analytics.QualityPlan
}

func parseQuality(args []string, now time.Time) (qualityOptions, error) {
	var opt qualityOptions
	invalid := errors.New("usage: talos quality {run,schedule,due,status,disable} ...")
	if len(args) == 0 {
		return opt, invalid
	}
	opt.cmd = args[0]
	p := &opt.plan
	switch opt.cmd {
	case "status", "disable", "due":
		if len(args) != 1 {
			return opt, invalid
		}
		return opt, nil
	case "run", "schedule":
	default:
		return opt, invalid
	}
	// The schedule parser accepts only long flags. In particular,
	// --dry-run=false must not turn a malformed preview into a paid run.
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") ||
			strings.HasPrefix(arg, "--dry-run=") || strings.HasPrefix(arg, "--install=") {
			return opt, invalid
		}
	}
	flags := flag.NewFlagSet("quality", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	decimal := func(name string, dest *int) {
		flags.Func(name, "", func(value string) error {
			n, err := strconv.Atoi(value)
			*dest = n
			return err
		})
	}
	weekday := "fri"
	days := 7
	if opt.cmd == "schedule" {
		flags.StringVar(&weekday, "weekday", "fri", "")
		flags.StringVar(&p.Anchor, "anchor", "", "")
		decimal("every-days", &days)
		flags.StringVar(&p.At, "at", "17:00", "")
		flags.BoolVar(&opt.install, "install", false, "")
	} else {
		decimal("days", &days)
		flags.BoolVar(&opt.preview, "dry-run", false, "")
	}
	flags.StringVar(&p.Role, "role", "", "")
	flags.StringVar(&p.Scorer, "scorer", "", "")
	p.Limit = 3
	decimal("limit", &p.Limit)
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return opt, invalid
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["scorer"] || set["role"] || set["limit"] {
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`).MatchString(p.Scorer) || !regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`).MatchString(p.Role) {
			return opt, errors.New("model judging needs both --scorer SLUG and --role ROLE")
		}
		if p.Limit < 1 || p.Limit > 20 {
			return opt, errors.New("--limit must be 1–20")
		}
	}
	if days < 1 || days > 365 {
		return opt, errors.New("review window must be 1–365 days")
	}
	p.Days = days
	if opt.cmd == "schedule" {
		if set["anchor"] != set["every-days"] || set["anchor"] && set["weekday"] {
			return opt, errors.New("use --anchor and --every-days together instead of --weekday")
		}
		clock, err := time.Parse("15:04", p.At)
		if err != nil || len(p.At) != 5 {
			return opt, errors.New("--at must be a local time HH:MM")
		}
		if set["anchor"] {
			if _, err := time.Parse(time.DateOnly, p.Anchor); err != nil {
				return opt, invalid
			}
		} else {
			i, ok := map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}[strings.ToLower(weekday)]
			if !ok {
				return opt, invalid
			}
			end := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location()).AddDate(0, 0, (i-int(now.Weekday())+7)%7)
			if end.Before(now) {
				end = end.AddDate(0, 0, 7)
			}
			p.Anchor = end.Format(time.DateOnly)
		}
	}
	return opt, nil
}

func qualityDirectory(path string, create bool) error {
	if create {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("quality state must be an owned directory not writable by others")
	}
	return nil
}
func qualityLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return nil, errors.New("unsafe quality lock")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another review is active")
	}
	return f, nil
}

func qualityPlanJSON(p *analytics.QualityPlan) []byte {
	data := map[string]any{"repo": p.Repo, "anchor": p.Anchor, "days": p.Days, "at": p.At}
	if p.Scorer != "" {
		data["role"], data["scorer"], data["rubric"], data["config"], data["limit"] = p.Role, p.Scorer, p.Rubric, p.Config, p.Limit
	}
	if p.Reserved != "" {
		data["reserved"] = p.Reserved
	}
	if p.Completed != "" {
		data["completed"] = p.Completed
	}
	raw, _ := json.Marshal(data)
	return append(raw, '\n')
}
func qualityRoot(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Env = lanes.GitEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("run inside a Git checkout")
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
}
func qualityScorer(root string) func(string) ([]byte, []byte, error) {
	return func(slug string) ([]byte, []byte, error) {
		dir := filepath.Join(root, "scorers", slug)
		if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
			return nil, nil, errors.New("unsafe scorer directory")
		}
		cfg, err := qualityRead(filepath.Join(dir, "scorer.json"), 200000, false)
		if err != nil {
			return nil, nil, err
		}
		rubric, err := qualityRead(filepath.Join(dir, "rubric.md"), 200000, false)
		return cfg, rubric, err
	}
}
func runQuality(ctx context.Context, args []string, out, diag io.Writer) int {
	now := time.Now().Truncate(time.Microsecond)
	opt, err := parseQuality(args, now)
	if err != nil {
		fmt.Fprintln(diag, "quality:", err)
		return 2
	}
	if opt.cmd != "status" && !opt.preview && (os.Getenv("TALOS_RESULT_READONLY") == "1" || os.Getenv("TALOS_DISPATCH_ID") != "" || os.Getenv("TALOS_ROLE") != "" || os.Getenv("TALOS_RUN_PID") != "" || os.Getenv("TALOS_RESULT_CONTEXT") != "") {
		return pipelineStop(out, "result-readonly", 1)
	}
	root, err := qualityRoot(ctx)
	if err != nil {
		fmt.Fprintln(diag, "quality:", err)
		return 1
	}
	home := os.Getenv("TALOS_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".talos")
	}
	if !filepath.IsAbs(home) {
		return pipelineStop(out, "state-unavailable", 1)
	}
	if real, e := filepath.EvalSymlinks(home); e == nil {
		home = real
	}
	timer, err := localQualityTimer(root, home)
	if err != nil {
		fmt.Fprintln(diag, "quality:", err)
		return 1
	}
	code, err := qualityCommand(ctx, opt, now, timer, out, diag)
	if err != nil {
		fmt.Fprintln(diag, "quality:", err)
		return 1
	}
	return code
}
func qualityCommand(ctx context.Context, opt qualityOptions, now time.Time, timer qualityTimer, out, diag io.Writer) (int, error) {
	root, home := timer.root, timer.home
	scheduleDir := filepath.Join(home, "quality")
	schedule := filepath.Join(scheduleDir, qualityKey(root)+".json")
	readPlan := func() ([]byte, error) {
		if err := qualityDirectory(scheduleDir, false); os.IsNotExist(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		data, err := qualityRead(schedule, 16384, true)
		if os.IsNotExist(err) {
			return nil, nil
		}
		return data, err
	}
	if opt.cmd != "run" {
		if rel, err := filepath.Rel(root, home); err != nil || filepath.IsLocal(rel) {
			return 1, errors.New("store TALOS_HOME outside the project before scheduling")
		}
	}
	// A due review owns its schedule until the last receipt and completion
	// marker are durable. Disable cannot race it into recreating a removed plan.
	if opt.cmd == "schedule" || opt.cmd == "due" || opt.cmd == "disable" {
		if err := qualityDirectory(home, true); err != nil {
			return 1, err
		}
		if err := qualityDirectory(scheduleDir, true); err != nil {
			return 1, err
		}
		lock, err := qualityLock(schedule + ".lock")
		if err != nil {
			return 1, err
		}
		defer lock.Close()
	}
	if opt.cmd == "disable" {
		if err := qualityDirectory(scheduleDir, false); err == nil {
			if err := os.Remove(schedule); err != nil && !os.IsNotExist(err) {
				return 1, err
			}
		} else if !os.IsNotExist(err) {
			return 1, err
		}
		if err := timer.change(ctx, ""); err != nil {
			return 1, err
		}
		fmt.Fprintln(out, `{"schedule":null}`)
		return 0, nil
	}
	var env analytics.Env
	env.Now = now
	env.Quality.Scorer = qualityScorer(root)
	if opt.cmd == "status" {
		data, err := readPlan()
		if err != nil {
			return 1, err
		}
		env.Quality.Schedule = data
		units, err := timer.existing()
		if err != nil {
			return 1, err
		}
		env.Quality.Installed = len(units) == len(timer.paths)
		return analytics.Run(env, "quality", []string{"status"}, out, diag), nil
	}
	gitEnv := lanes.GitEnv(pipelineEnvironment(false))
	cfg, code := loadConfig(ctx, gitEnv, diag, true)
	if code != 0 {
		return pipelineStop(out, "config-unreadable", 1), nil
	}
	if enabled, _ := cfg.Text("events.enabled"); enabled != "true" {
		return 1, errors.New("enable events in this repository")
	}
	repo := eventRepo(ctx, cfg, gitEnv)
	if repo == "" {
		return 1, errors.New("no repository: set vcs.repo or an origin remote that names one")
	}
	common, err := events.CommonDir(root)
	if err != nil {
		return 1, err
	}
	state := filepath.Join(common, "talos")
	output := filepath.Join(state, "quality")
	p := &opt.plan
	p.Repo = repo
	env.Repo = repo
	start, end := now.Add(-time.Duration(p.Days)*24*time.Hour), now
	var original []byte
	if opt.cmd == "due" {
		original, err = readPlan()
		if err != nil {
			return 1, err
		}
		if original == nil {
			fmt.Fprintln(out, `{"status":"disabled"}`)
			return 0, nil
		}
		p, err = analytics.ParseQualityPlan(original)
		if err != nil {
			return 1, err
		}
		if p.Repo != repo {
			return 1, errors.New("repository changed; review the schedule")
		}
		var due bool
		start, end, due, err = p.Window(now)
		if err != nil {
			return 1, err
		}
		if !due {
			fmt.Fprintln(out, `{"status":"not-due"}`)
			return 0, nil
		}
		if p.Reserved == end.Format(time.DateOnly) {
			return 1, errors.New("previous judge batch interrupted; inspect receipts before a manual review")
		}
	}
	if p.Scorer != "" {
		key, err := env.Quality.RubricKey(p.Scorer, p.Role)
		if err != nil {
			return 1, err
		}
		digest, err := qualityConfig(cfg)
		if err != nil {
			return 1, err
		}
		if opt.cmd == "due" && (p.Rubric != key || p.Config != digest) {
			return 1, errors.New("rubric or configuration changed; review and schedule again before judging")
		}
		p.Rubric, p.Config = key, digest
	}
	if !opt.preview {
		for _, dir := range []string{state, output} {
			if err := qualityDirectory(dir, true); err != nil {
				return 1, err
			}
		}
		lock, err := qualityLock(filepath.Join(output, "lock"))
		if err != nil {
			return 1, err
		}
		defer lock.Close()
	}
	if opt.cmd == "schedule" {
		existing, err := timer.existing()
		if err != nil {
			return 1, err
		}
		if len(existing) > 0 && !opt.install {
			return 1, errors.New("timer already installed; update with --install or disable it first")
		}
		previous, err := readPlan()
		if err != nil {
			return 1, err
		}
		raw := qualityPlanJSON(p)
		if err := qualityWrite(schedule, raw); err != nil {
			return 1, err
		}
		if opt.install {
			if err := timer.change(ctx, p.At); err != nil {
				if previous == nil {
					return 1, errors.Join(err, os.Remove(schedule))
				}
				return 1, errors.Join(err, qualityWrite(schedule, previous))
			}
		}
		env.Quality.Schedule = raw
		env.Quality.Installed = opt.install
		return analytics.Run(env, "quality", []string{"status"}, out, diag), nil
	}
	path, _ := cfg.Text("events.path")
	log, err := events.ResolvePath(common, path)
	if err != nil {
		return 1, err
	}
	rows, skip, err := events.Read(log)
	if err != nil {
		return 1, err
	}
	env.Log.Skipped = skip
	env.Log.Events = make([]analytics.Event, len(rows))
	for i := range rows {
		env.Log.Events[i] = rows[i]
	}
	attempts := filepath.Join(output, "attempts")
	env.Quality.Attempted = func(batch string) bool {
		_, err := os.Lstat(filepath.Join(attempts, batch))
		return !os.IsNotExist(err)
	}
	if opt.preview {
		report, err := analytics.QualityPreview(env.Log, *p, env.Quality, now)
		if err != nil {
			return 1, err
		}
		fmt.Fprintln(out, report.JSON())
		return 0, nil
	}
	if opt.cmd == "due" {
		live, err := readPlan()
		if err != nil {
			return 1, err
		}
		if !bytes.Equal(original, live) {
			fmt.Fprintln(out, `{"status":"schedule-changed"}`)
			return 0, nil
		}
		if p.Scorer != "" {
			p.Reserved = end.Format(time.DateOnly)
			original = qualityPlanJSON(p)
			if err := qualityWrite(schedule, original); err != nil {
				return 1, err
			}
		}
	}
	report, merged, graded := analytics.Quality(env.Log, repo, start, end)
	report.Repo = repo
	report.PeriodStart = start.Format("2006-01-02T15:04:05.999999-07:00")
	report.PeriodEnd = end.Format("2006-01-02T15:04:05.999999-07:00")
	j := &analytics.QualityJudging{Scorer: p.Scorer, Role: p.Role, Reasons: map[string]int{}}
	report.Judging = j
	if p.Scorer != "" {
		if err := qualityDirectory(attempts, true); err != nil {
			return 1, err
		}
		for _, pair := range merged {
			batch := analytics.QualityBatch(*p, pair)
			if graded[analytics.GradeKey{MergedPR: pair, Stage: p.Role, Scorer: p.Scorer}] || env.Quality.Attempted(batch) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return 1, err
			}
			current, err := env.Quality.RubricKey(p.Scorer, p.Role)
			if err != nil || current != p.Rubric {
				return 1, errors.New("rubric changed")
			}
			active, err := config.Load(ctx, ".", lanes.GitEnv(os.Environ()))
			if err != nil || len(active.LoadErrors()) != 0 {
				return 1, errors.New("configuration unreadable")
			}
			if sum, err := qualityConfig(active); err != nil || sum != p.Config {
				return 1, errors.New("configuration changed")
			}
			claim := filepath.Join(attempts, batch)
			f, err := os.OpenFile(claim, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return 1, err
			}
			if _, err = f.WriteString("started\n"); err == nil {
				err = f.Sync()
			}
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				return 1, err
			}
			j.Selected++
			reason := qualityJudge(ctx, log, p, pair, batch, func(ctx context.Context, args []string, out, diag io.Writer) int {
				return reportWithQuality(ctx, args, out, diag, env.Quality, p.Config)
			})
			result, _ := json.Marshal(reason)
			if err := qualityWrite(claim, append(result, '\n')); err != nil {
				return 1, err
			}
			if qualityCount(j, reason) || j.Selected >= p.Limit {
				break
			}
		}
	}
	raw := []byte(report.JSON() + "\n")
	for _, name := range []string{end.Format("20060102T150405-0700") + ".json", "latest.json"} {
		if err := qualityWrite(filepath.Join(output, name), raw); err != nil {
			return 1, err
		}
	}
	if opt.cmd == "due" {
		live, err := readPlan()
		if err != nil {
			return 1, err
		}
		if bytes.Equal(original, live) {
			p.Reserved = ""
			p.Completed = end.Format(time.DateOnly)
			if err := qualityWrite(schedule, qualityPlanJSON(p)); err != nil {
				return 1, err
			}
		}
	}
	if _, err = out.Write(raw); err != nil {
		return 1, err
	}
	if j.Failed != 0 {
		return 1, nil
	}
	return 0, nil
}
func qualityConfig(cfg *config.Config) (string, error) {
	h := sha256.New()
	if err := cfg.Dump(h); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// qualityUnjudged are the skips where no judge ran: the sample left the PR out
// or the evidence to grade it is missing. No score is not a failing score. A
// judge that ran and failed, a bad scorer or a missing receipt still fails.
var qualityUnjudged = map[string]bool{"sample": true, "not-merged": true, "no-spec": true, "no-diff": true,
	"no-pr": true, "no-role": true, "role-mismatch": true}

// qualityCount books one judging answer; true when judging must stop there.
func qualityCount(j *analytics.QualityJudging, reason string) bool {
	switch {
	case reason == "recorded":
		j.Recorded++
	case qualityUnjudged[reason]:
		j.Reasons[reason]++
		j.Skipped++
	default:
		j.Reasons[reason]++
		j.Failed++
		return true
	}
	return false
}

var qualitySkip = regexp.MustCompile(`^score: skipped reason=([a-z-]{1,64})(?:\s|$)`)

// Accept only a new, matching receipt in the same journal, never a model's
// successful exit or a previous grade for that issue.
func qualityJudge(ctx context.Context, log string, p *analytics.QualityPlan, pair analytics.MergedPR, batch string, run func(context.Context, []string, io.Writer, io.Writer) int) string {
	f, err := os.OpenFile(log, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "receipt-missing"
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return "receipt-missing"
	}
	at, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return "receipt-missing"
	}
	issue, pr := strconv.FormatInt(pair.Issue, 10), strconv.FormatInt(pair.PR, 10)
	var answer bytes.Buffer
	if run(ctx, []string{"score", issue, "--pr", pr, "--role", p.Role, "--scorer", p.Scorer, "--batch-id", batch}, &answer, io.Discard) != 0 {
		return "judge-failed"
	}
	if match := qualitySkip.FindSubmatch(answer.Bytes()); match != nil {
		return string(match[1])
	}
	after, err := os.Lstat(log)
	if err != nil || !os.SameFile(before, after) || after.Size() <= at {
		return "receipt-missing"
	}
	s := bufio.NewScanner(io.LimitReader(f, after.Size()-at))
	s.Buffer(nil, 4<<20)
	for s.Scan() {
		e, ok := events.ParseRow(s.Bytes())
		if _, pass := e["pass"].(bool); ok && pass && e["event"] == "scorer" && e["quality_batch"] == batch && e["issue"] == json.Number(issue) && e["pr"] == json.Number(pr) && e["stage"] == p.Role && e["scorer"] == p.Scorer && e["repo"] == p.Repo {
			return "recorded"
		}
	}
	return "receipt-missing"
}
