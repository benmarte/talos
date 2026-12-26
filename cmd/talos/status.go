package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/router"
)

var statusBranch = regexp.MustCompile(`^(?:` + strings.Join(router.DefaultBranchPrefixes(), "|") + `)/issue-([0-9]{1,9})(?:-|$)`)

// Status is a prompt hook: missing or malformed input must never delay a
// terminal indefinitely or turn into terminal commands or diagnostics.
func statusInput(ctx context.Context, stdin io.Reader) (dir, transcript string) {
	if f, ok := stdin.(*os.File); ok {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return
		}
	}
	input := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(io.LimitReader(stdin, 1<<20)); input <- b }()
	var raw []byte
	select {
	case raw = <-input:
	case <-ctx.Done():
		return
	case <-time.After(300 * time.Millisecond):
		return
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(raw, &meta) != nil {
		return
	}
	var cwd string
	var workspace struct {
		Dir string `json:"current_dir"`
	}
	_ = json.Unmarshal(meta["transcript_path"], &transcript)
	_ = json.Unmarshal(meta["cwd"], &cwd)
	_ = json.Unmarshal(meta["workspace"], &workspace)
	for _, name := range []string{cwd, workspace.Dir} {
		if filepath.IsAbs(name) && !strings.ContainsFunc(name, unicode.IsControl) {
			if info, err := os.Stat(name); err == nil && info.IsDir() {
				return name, transcript
			}
		}
	}
	return
}

func statusRows(ctx context.Context, path string, tail int64, after time.Time, visit func(analytics.Event)) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || st.ModTime().Before(after) {
		return false
	}
	if after.IsZero() && st.Size() > 64<<20 {
		return false
	}
	start := max(0, st.Size()-tail)
	reader := bufio.NewReader(io.NewSectionReader(file, start, st.Size()-start))
	if start > 0 {
		_, _ = reader.ReadBytes('\n')
	}
	for ctx.Err() == nil {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 && line[0] == '{' {
			if row, ok := events.ParseRow(line); ok {
				visit(row)
			}
		}
		if err != nil {
			return err == io.EOF
		}
	}
	return false
}

func statusTranscripts(ctx context.Context, path string, since time.Time, visit func(analytics.Event)) {
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".jsonl") {
		return
	}
	statusRows(ctx, path, 8<<20, time.Unix(0, 0), visit)
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	defer f.Close()
	names, _ := f.Readdirnames(4096)
	slices.Sort(names)
	count := 0
	for _, name := range names {
		if count == 64 || ctx.Err() != nil {
			return
		}
		if strings.HasPrefix(name, "agent-") && strings.HasSuffix(name, ".jsonl") {
			statusRows(ctx, filepath.Join(dir, name), 8<<20, since.Add(-time.Second), visit)
			count++
		}
	}
}

func runStatus(ctx context.Context, stdin io.Reader, out io.Writer) {
	sec, _ := strconv.Atoi(os.Getenv("TALOS_STATUS_TIMEOUT_S"))
	if sec < 1 || sec > 10 {
		sec = 3
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(sec)*time.Second)
	defer cancel()
	dir, transcript := statusInput(ctx, stdin)
	env := lanes.GitEnv(os.Environ())
	git := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, env
		data, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSuffix(string(data), "\n")
	}
	top := git("rev-parse", "--show-toplevel")
	if !filepath.IsAbs(top) || strings.ContainsFunc(top, unicode.IsControl) {
		return
	}
	common, err := events.CommonDir(top)
	if err != nil {
		return
	}
	env = slices.DeleteFunc(env, func(v string) bool {
		return strings.HasPrefix(v, "PIPELINE_CONFIG=") || strings.HasPrefix(v, "PIPELINE_REPO=")
	})
	cfg, err := config.LoadFileLayers(ctx, top, env)
	if err != nil {
		return
	}
	project := filepath.Join(top, "talos.pipeline.json")
	regular := func(path string) bool { st, err := os.Stat(path); return err == nil && st.Mode().IsRegular() }
	own := regular(project)
	var issue int64
	if match := statusBranch.FindStringSubmatch(git("symbolic-ref", "--short", "-q", "HEAD")); match != nil {
		issue, _ = strconv.ParseInt(match[1], 10, 64)
	}
	path, _ := cfg.Text("events.path")
	var line string
	if !filepath.IsAbs(path) {
		if log, err := events.ResolvePath(common, path); err == nil {
			var rows []analytics.Event
			if statusRows(ctx, log, 16<<20, time.Time{}, func(row analytics.Event) { rows = append(rows, row) }) {
				line = analytics.StatusLine(rows, issue, time.Now(), func(role string) bool { v, _ := cfg.Text("roles." + role); return v != "false" }, func(since time.Time, visit func(analytics.Event)) { statusTranscripts(ctx, transcript, since, visit) })
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if line == "" {
		if !own && !regular(cfg.Sources().Global) {
			return
		}
		line = "talos idle"
	}
	profile := strings.TrimSpace(os.Getenv("TALOS_PROFILE"))
	if profile == "" {
		profile, _ = cfg.Text("agents.profile")
	}
	if name := analytics.StatusLabel(profile); name != "" {
		line += " · profile: " + name
	}
	if os.Getenv("TALOS_STATUSLINE_LINKS") != "0" && os.Getenv("TALOS_RESULT_READONLY") != "1" && os.Getenv("TALOS_ROLE") == "" && os.Getenv("TALOS_DISPATCH_ID") == "" && os.Getenv("TALOS_RUN_PID") == "" {
		line += statusLinks(top, own, cfg, git)
	}
	fmt.Fprintln(out, line)
}
