package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
)

// Use the telemetry reader's trust, line-size and JSON number rules. It
// deliberately treats a missing file as empty; reports distinguish the two.
func readReportLog(path string) (analytics.Log, error) {
	return loadReportLog(path, nil)
}

func loadReportLog(path string, budget *budgetLog) (analytics.Log, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return analytics.Log{Missing: true}, nil
	}
	if err != nil {
		return analytics.Log{}, err
	}
	rows, skipped, err := events.Read(path)
	if err != nil {
		return analytics.Log{}, err
	}
	if len(rows) == 0 && skipped == 0 {
		if after, err := os.Lstat(path); err != nil || !os.SameFile(info, after) {
			return analytics.Log{}, errors.New("report log changed while opening")
		}
	}
	if budget != nil {
		*budget = budgetLog{path: path, rows: rows, skipped: skipped}
	}
	log := analytics.Log{Events: make([]analytics.Event, len(rows)), Skipped: skipped}
	for i, row := range rows {
		log.Events[i] = row
	}
	return log, nil
}

// Pin the descriptor before testing it. In particular, a pipe cannot stall a
// report and a later symlink swap cannot change what the report reads.
func openReportFile(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, 0, errors.New("not a readable regular file")
	}
	return f, info.Size(), nil
}

func readReportFile(path string) ([]byte, error) {
	f, size, err := openReportFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.NewSectionReader(f, 0, size))
}

func reportSession(path string) *analytics.SessionUsage {
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".jsonl") {
		return nil
	}
	f, size, err := openReportFile(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const tail = 64 << 20
	start := max(int64(0), size-tail)
	reader := bufio.NewReader(io.NewSectionReader(f, start, size-start))
	if start > 0 {
		// The first message may be cut. Discard it without buffering it all.
		for {
			_, err = reader.ReadSlice('\n')
			if err != bufio.ErrBufferFull {
				break
			}
		}
		if err != nil && err != io.EOF {
			return nil
		}
	}
	usage, err := analytics.SessionFromTranscript(reader, path, start > 0)
	if err != nil {
		return nil
	}
	return &usage
}

func (e *Engine) reportRepo(ctx context.Context) string {
	stage := stageLog{e: e, env: e.Env}
	if name := stage.repo(); name != "" {
		// Never pass a URL with embedded userinfo or a secret as a heading.
		if strings.ContainsAny(name, "@\r\n") || strings.Contains(name, "://") || stage.laneSecret(name) {
			return "<redacted>"
		}
		return name
	}
	// ProjectSlug strips URL userinfo and accepts only a slug, never the
	// raw origin. Do not substitute a directory name for an unknown repo.
	remote, _ := (landing.GitCLI{Dir: e.Dir, Env: lanes.GitEnv(e.Env)}).OriginURL(ctx)
	if slug := control.ProjectSlug("", "", remote, "", "", ""); slug != "." && !stage.laneSecret(slug) {
		return slug
	}
	return ""
}

func (e *Engine) reportLedger() (analytics.Log, error) {
	common, err := events.CommonDir(e.Dir)
	if errors.Is(err, events.ErrNoRepository) {
		return analytics.Log{Missing: true}, nil
	}
	if err != nil {
		return analytics.Log{}, err
	}
	path, err := events.ResolvePath(common, "talos/retro-proposals.jsonl")
	if err != nil {
		return analytics.Log{}, err
	}
	return readReportLog(path)
}

// The gate owns grant accounting, strict coverage, threshold rounding and
// arbitrary-size figures. Project its public fields into the cost renderer.
func (e *Engine) reportBudget(ctx context.Context, issue string, snapshot *budgetLog) string {
	n, err := strconv.Atoi(issue)
	if err != nil || n < 1 {
		return ""
	}
	v, err := e.checkBudget(ctx, n, false, snapshot)
	if err != nil || v.status == "" || v.status == "unknown" {
		return ""
	}
	return fmt.Sprintf(`{"status":%q,"effective":%s,"pct":%s}`, v.status, v.effective, v.pct)
}

var errReportAnswer = errors.New("invalid provider report")

// Invalid answers are unknown columns, not evidence that there were no
// escapes. Never include response bodies or provider diagnostics in a report.
func reportCommits(data []byte) ([]analytics.Commit, error) {
	var rows []struct {
		Subject *string
		Date    string
	}
	if json.Unmarshal(data, &rows) != nil || rows == nil {
		return nil, errReportAnswer
	}
	out := make([]analytics.Commit, len(rows))
	for i, row := range rows {
		if !reportDate(row.Date) || row.Subject == nil {
			return nil, errReportAnswer
		}
		out[i] = analytics.Commit{Subject: *row.Subject, Date: row.Date}
	}
	return out, nil
}

func reportRegresses(data []byte) ([]analytics.Regression, error) {
	var rows []struct {
		Regresses json.Number
		Date      string
	}
	if json.Unmarshal(data, &rows) != nil || rows == nil {
		return nil, errReportAnswer
	}
	out := make([]analytics.Regression, len(rows))
	for i, row := range rows {
		n, err := row.Regresses.Int64()
		if err != nil || n <= 0 || !reportDate(row.Date) {
			return nil, errReportAnswer
		}
		out[i] = analytics.Regression{Regresses: row.Regresses.String(), Date: row.Date}
	}
	return out, nil
}

func reportDate(s string) bool {
	if len(s) < len(time.DateOnly) {
		return false
	}
	date, err := time.Parse(time.DateOnly, s[:len(time.DateOnly)])
	return err == nil && date.Year() > 0
}

// Only analytics decides when the two escape signals are needed. Merely
// asking for a scoreboard, or parsing a retro ledger, is not a provider read.
func (e *Engine) bindReportHistory(ctx context.Context, env *analytics.Env) {
	client := e.Provider
	read := func(verb, since string) ([]byte, error) {
		if e.checkRoute(ctx) != nil {
			return nil, errors.New("policy unavailable")
		}
		if client == nil {
			var err error
			client, err = provider.Open(ctx, e.Dir, e.Env, e.Config)
			if err != nil {
				return nil, errors.New("provider unavailable")
			}
		}
		var args []string
		if since != "" {
			args = []string{"--since", since}
		}
		out, err := client.Do(ctx, verb, args, nil)
		if err != nil {
			return nil, fmt.Errorf("exit %d", provider.ExitCode(err))
		}
		return out, nil
	}
	env.Commits = func(since string) ([]analytics.Commit, error) {
		data, err := read("list-default-commits", since)
		if err != nil {
			return nil, err
		}
		return reportCommits(data)
	}
	env.Regresses = func(since string) ([]analytics.Regression, error) {
		data, err := read("list-regresses", since)
		if err != nil {
			return nil, err
		}
		return reportRegresses(data)
	}
}
