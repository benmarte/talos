package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/events"
)

func hookOpen(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, os.ErrInvalid
	}
	return f, info, nil
}

func hookRead(path string) (string, time.Time, error) {
	f, info, err := hookOpen(path)
	if err != nil {
		return "", time.Time{}, err
	}
	defer f.Close()
	if info.Size() > events.MaxRowBytes {
		return "", time.Time{}, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, events.MaxRowBytes+1))
	if err != nil || len(data) > events.MaxRowBytes {
		return "", time.Time{}, os.ErrInvalid
	}
	return string(data), info.ModTime(), nil
}

func (h *hookRun) invoke(ctx context.Context, payload []byte, role, issue, worktree string) {
	command := h.setting("hooks." + h.verb)
	if command == "" {
		return
	}
	timeout, _ := strconv.ParseUint(h.setting("hooks.timeout_s"), 10, 32)
	hook := events.Hook{Command: command, Timeout: time.Duration(timeout) * time.Second, Role: role, Issue: issue, Worktree: worktree}
	output, err := hook.Run(ctx, payload)
	if err != nil {
		fmt.Fprintf(h.diag, "pipeline-hooks: hooks.%s exited non-zero or timed out -- skipping\n", h.verb)
	} else if h.verb == "pre_dispatch" {
		if output == "" {
			fmt.Fprintln(h.diag, "pipeline-hooks: hooks.pre_dispatch produced no output -- skipping")
		} else {
			io.WriteString(h.out, events.ContextBlock(output))
		}
	}
}

func (h *hookRun) pre(ctx context.Context) error {
	if h.setting("hooks.pre_dispatch") == "" {
		return nil
	}
	p := h.pos
	req := events.PreDispatch{Role: p[0], Issue: hookCount(p[1]), Repo: h.repo, BaseBranch: h.setting("base_branch")}
	if len(p) >= 3 {
		req.PR = hookCount(p[2])
	}
	if len(p) >= 4 {
		req.WorktreePath, req.FilesHint = p[3], p[4:]
	}
	payload, err := req.Payload()
	if err == nil {
		h.invoke(ctx, payload, req.Role, p[1], req.WorktreePath)
	}
	return nil
}

func (h *hookRun) count(key string) *int64 {
	value := h.opt[key]
	if value == "" {
		return nil
	}
	n := hookCount(value)
	if n == nil {
		fmt.Fprintf(h.diag, "pipeline-hooks: --%s value %q is not a non-negative integer -- using null\n", key, value)
	}
	return n
}

func (h *hookRun) summary() string {
	var src io.Reader
	if path := h.opt["summary-file"]; path != "" {
		f, _, err := hookOpen(path)
		if err != nil {
			fmt.Fprintf(h.diag, "pipeline-hooks: --summary-file %q is not a file -- using an empty summary\n", path)
			return ""
		}
		defer f.Close()
		src = f
	} else if h.opt["summary"] == "-" {
		src = h.in
	} else {
		return h.opt["summary"]
	}
	if src == nil {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(src, 4*4096))
	return strings.TrimRight(string(data), "\n")
}

var hookModel = regexp.MustCompile(`^[A-Za-z0-9._:-]*$`)

func hookPlain(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
}

func (h *hookRun) post(ctx context.Context) error {
	p, o := h.pos, h.opt
	s := events.Stage{
		Event: p[0], Role: p[1], Issue: hookCount(p[2]), PR: hookCount(o["pr"]), Repo: h.repo,
		SHA: o["sha"], Verdict: o["verdict"], Summary: h.summary(), DurationS: hookCount(o["duration-s"]),
		Tokens: h.count("tokens"), ToolUses: h.count("tool-uses"), CIRuns: h.count("ci-runs"),
		InputTokens: h.count("input-tokens"), OutputTokens: h.count("output-tokens"),
		CacheWriteTokens: h.count("cache-write-tokens"), CacheReadTokens: h.count("cache-read-tokens"),
		BatchSize: h.count("batch-size"), Pool: o["pool"], CI: o["ci"], AttemptIndex: hookIndex(o["attempt-index"]),
		CIPending: os.Getenv("TALOS_QA_CI_PENDING") == "1",
	}
	if file := o["details-file"]; file != "" {
		details, _, _ := hookRead(file)
		s.Details = strings.TrimRight(details, "\n")
	}
	if name, rest, _ := strings.Cut(o["attempt"], ":"); name != "" {
		count, total, _ := strings.Cut(rest, ":")
		s.Attempt = &events.Attempt{Stage: name, Count: hookCount(count), Total: hookCount(total)}
	}
	if s.CI != "" && s.CI != "pr" && s.CI != "candidate" {
		fmt.Fprintln(h.diag, "pipeline-hooks: --ci value is not pr or candidate -- leaving it out")
	}
	if effort, ok := o["effort"]; ok {
		s.Effort = &effort
		switch effort {
		case "", "low", "medium", "high", "max":
		default:
			fmt.Fprintln(h.diag, "pipeline-hooks: --effort value is not low, medium, high or max -- the event records null")
		}
	}
	if s.Pool != "" && s.Pool != "api" && s.Pool != "plan" {
		fmt.Fprintln(h.diag, "pipeline-hooks: --pool value is not api or plan -- leaving it out")
	}
	s.Model = hookPlain(o["model"])
	if len(s.Model) > 100 {
		s.Model = s.Model[:100]
	}
	if !hookModel.MatchString(s.Model) {
		fmt.Fprintln(h.diag, "pipeline-hooks: --model value is outside [A-Za-z0-9._:-] -- ignoring it")
		s.Model = ""
	}
	prefix := "agents.roles." + s.Role + "."
	if s.Model == "" && (s.Verdict == "RESTAMP_PASS" || s.Verdict == "RESTAMP_FAIL") {
		s.Model = h.setting(prefix+"restamp_model", "agents.restamp_model")
	}
	if o["runner"] != "" {
		s.Runner = hookPlain(o["runner"])
	} else {
		s.Runner = h.setting("agents.runner")
		if s.Model == "" {
			s.Model = h.setting(prefix+"model", "agents.model")
		}
	}
	row := events.PostStage(s, events.EnvIdentity(), time.Now())
	h.append(ctx, row)
	if h.setting("hooks.post_stage") != "" {
		if data, err := row.Row(); err == nil {
			h.invoke(ctx, data, s.Role, p[2], "")
		}
	}
	return nil
}
