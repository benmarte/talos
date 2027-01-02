package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
)

func promptStop(stdout io.Writer, err error, reason string) int {
	var refusal *prompt.Stop
	if errors.As(err, &refusal) {
		return pipelineStop(stdout, refusal.Reason, refusal.Code)
	}
	return pipelineStop(stdout, reason, 1)
}

func renderPrompt(ctx context.Context, e *engine.Engine, req prompt.Request, tmp string, stdout, stderr io.Writer) int {
	if req.Dispatch.ID == "" {
		if err := e.DispatchBudget(ctx, req.Issue); err != nil {
			return promptStop(stdout, err, "budget-unknown")
		}
	}
	if req.Role == "developer" && e.Lanes != nil {
		_, err := e.Lanes.ReadHandoff(ctx, req.Issue)
		req.Handoff = err == nil
		req.Brief = e.BriefText(ctx, e.Lanes, req.Issue)
	}
	rendered, err := e.Render(ctx, req)
	if err != nil {
		if note := e.PromptNote(err); note != "" && ctx.Err() == nil {
			fmt.Fprintln(stderr, note)
		}
		return promptStop(stdout, err, "render-failed")
	}
	for _, warning := range rendered.Warnings {
		fmt.Fprintln(stderr, warning)
	}

	// prompt_file is consumed as a literal path, one line, not a shell word.
	// Refuse a scratch path that would need escaping or obscure that line.
	if !utf8.ValidString(tmp) || strings.IndexFunc(tmp, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return pipelineStop(stdout, "scratch-unavailable", 1)
	}
	f, err := os.CreateTemp(tmp, "talos-prompt.*")
	if err != nil {
		return promptStop(stdout, err, "scratch-unavailable")
	}
	path := f.Name()
	published := false
	defer func() {
		if !published {
			os.Remove(path)
		}
	}()
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(rendered.Prompt)
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return pipelineStop(stdout, "scratch-unavailable", 1)
	}
	if err := e.RecordDispatch(ctx, req, rendered); err != nil {
		return promptStop(stdout, err, "scratch-unavailable")
	}
	if _, err := fmt.Fprintln(stdout, "prompt_file="+path); err != nil {
		return 1
	}
	published = true
	return 0
}

func promptArgs(dir string, env, args []string) (prompt.Request, string, error) {
	var req prompt.Request
	if len(args) == 0 || !slices.Contains(prompt.Roles(), args[0]) {
		return req, "", &prompt.Stop{Reason: "unknown-role", Code: 2}
	}
	req.Role, req.Shape = args[0], prompt.First
	usageErr := &prompt.Stop{Reason: "usage", Code: 2}
	files := map[string]*[]byte{
		"--prior-file": &req.Prior, "--title-file": &req.Title, "--body-file": &req.Body,
		"--ci-failure-file": &req.CIFailure, "--docs-paths-file": &req.DocsPaths,
		"--restamp-file": &req.RestampInputs, "--preamble-file": &req.Preamble,
		"--saved-work-file": &req.SavedWork,
	}
	paths := make(map[string]string)
	for i := 1; i < len(args); i++ {
		flag := args[i]
		switch flag {
		case "--draft":
			req.Draft = true
			continue
		case "--embed-change":
			req.EmbedChange = true
			continue
		case "--driver-checkout":
			req.DriverCheckout = true
			continue
		}
		i++
		if i == len(args) || args[i] == "" {
			return req, "", usageErr
		}
		v := args[i]
		var err error
		switch flag {
		case "--issue":
			req.Issue, err = router.ParseIssue(v)
		case "--pr":
			req.PR, err = router.ParseIssue(v)
		case "--shape":
			req.Shape = prompt.Shape(v)
		case "--worktree":
			req.Worktree = v
		case "--spec-source":
			req.SpecSource = v
		case "--ci-sha":
			req.CandidateSHA = v
		case "--qa-run-rc":
			n, parseErr := strconv.ParseUint(v, 10, strconv.IntSize-1)
			if parseErr != nil {
				return req, "", usageErr
			}
			rc := int(n)
			req.QARunStatus = &rc
		default:
			if files[flag] == nil {
				return req, "", usageErr
			}
			paths[flag] = v
		}
		if err != nil {
			return req, "", usageErr
		}
	}
	tmp := ""
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		switch name {
		case "TMPDIR":
			tmp = value
		case "TALOS_DISPATCH_ID":
			req.Dispatch.ID = value
		case "TALOS_DISPATCH_SHA":
			req.Dispatch.SHA = value
		case "TALOS_DISPATCH_EPOCH":
			req.Dispatch.Epoch = value
		case "TALOS_RESULT_CONTEXT":
			req.ResultContext = value
		case "TALOS_REVIEW_KEY":
			req.ReviewKey = value
		case "TALOS_QA_CI_RC":
			red := value == "1"
			req.RequiredCIRed = &red
		}
	}
	if err := req.Validate(); err != nil {
		return req, "", err
	}
	for flag, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		data, err := readPromptInput(path)
		if err != nil {
			return req, "", &prompt.Stop{Reason: "file-unreadable", Code: 1, Err: err}
		}
		*files[flag] = data
	}
	if tmp == "" {
		tmp = "/tmp"
	} else if !filepath.IsAbs(tmp) {
		tmp = filepath.Join(dir, tmp)
	}
	return req, tmp, nil
}

// Each of the eight input slots is bounded independently. A repeated flag
// selects its last path, not another allocation. Never follow a file link or
// wait for a FIFO; check the actual descriptor and reject growth, not truncate.
const promptInputLimit = 1 << 20

func readPromptInput(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > promptInputLimit {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, os.ErrInvalid
	}
	return data, nil
}
