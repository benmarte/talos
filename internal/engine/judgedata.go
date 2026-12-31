package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/analytics"
)

// Read the two files once. A symlink in any component, non-regular file,
// or replacement between inspection and open is not a scheduled rubric.
func judgeFile(root *os.Root, path string, scheduled bool) []byte {
	if !regularBelow(root, path) {
		return nil
	}
	before, err := root.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || scheduled && before.Size() > 200000 {
		return nil
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, before.Size()+1))
	if err != nil || int64(len(data)) != before.Size() || !utf8.Valid(data) {
		return nil
	}
	return data
}

func (e *Engine) judgeInputs(ctx context.Context, issue int, only string, scheduled bool) (map[string]analytics.ScorerFiles, string, error) {
	dir := e.Dir
	if e.Lanes != nil {
		top, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-parse", "--show-toplevel")
		if err != nil {
			return nil, "", err
		}
		dir = strings.TrimSuffix(string(top), "\n")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	slugs := []string{only}
	if only == "" {
		slugs = nil
		info, err := root.Lstat("scorers")
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		if err != nil || !info.IsDir() {
			return nil, "", errors.New("unsafe scorers directory")
		}
		d, err := root.Open("scorers")
		if err != nil {
			return nil, "", err
		}
		defer d.Close()
		entries, err := d.ReadDir(-1)
		if err != nil {
			return nil, "", err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				slugs = append(slugs, entry.Name())
			}
		}
	}
	files := make(map[string]analytics.ScorerFiles, len(slugs))
	for _, slug := range slugs {
		base := filepath.Join("scorers", slug)
		files[slug] = analytics.ScorerFiles{
			Config: judgeFile(root, filepath.Join(base, "scorer.json"), scheduled),
			Rubric: judgeFile(root, filepath.Join(base, "rubric.md"), scheduled),
		}
	}
	var handoff string
	if !scheduled && len(files) != 0 && e.Lanes != nil {
		if h, err := e.Lanes.ReadHandoff(ctx, issue); err == nil {
			data, _ := json.Marshal(h)
			handoff = string(data)
		}
	}
	return files, handoff, ctx.Err()
}

// Even after finding the requested PR, reject a corrupt or mixed-state
// response. Partial provider output is not proof that a PR was merged.
func judgePR(data []byte, merged bool, wanted string) string {
	var found string
	for line := range bytes.Lines(data) {
		var row struct {
			Number int    `json:"number"`
			State  string `json:"state"`
		}
		if json.Unmarshal(line, &row) != nil || row.Number <= 0 || merged && row.State != "MERGED" {
			return ""
		}
		n := strconv.Itoa(row.Number)
		if !merged {
			return n
		}
		if wanted == "" || wanted == n {
			found = n
		}
	}
	return found
}

func (e *Engine) judgeEvidence(ctx context.Context, task analytics.JudgeTask, mergedOnly bool) analytics.ScoreInput {
	var in analytics.ScoreInput
	find := func(state string) string {
		data, err := e.Gate.Do(ctx, "find-pr", []string{task.Issue, state}, nil)
		if err != nil {
			return ""
		}
		return judgePR(data, state == "merged", task.PR)
	}
	if !task.Scheduled {
		in.PR = find("all")
		if in.PR == "" {
			return in
		}
	}
	if task.Scheduled || mergedOnly {
		in.Merged = find("merged") != ""
		if !in.Merged {
			return in
		}
	}
	// The provider's --spec projection owns trusted-author selection. Never
	// substitute the issue body or an arbitrary comment for that selection.
	data, err := e.Gate.Do(ctx, "view-issue", []string{task.Issue, "--spec"}, nil)
	var doc struct {
		Number   *int                    `json:"number"`
		Comments []struct{ Body string } `json:"comments"`
	}
	if err == nil && utf8.Valid(data) && json.Unmarshal(data, &doc) == nil && len(doc.Comments) == 1 &&
		(doc.Number == nil || strconv.Itoa(*doc.Number) == task.Issue) {
		in.Spec = doc.Comments[0].Body
	}
	return in
}

func (e *Engine) judgeDiff(ctx context.Context, pr string, scheduled bool) []byte {
	args := []string{pr}
	if scheduled {
		args = append(args, "--git")
	}
	data, err := e.Gate.Do(ctx, "diff-pr", args, nil)
	if err != nil {
		return nil
	}
	if scheduled {
		// Parse the complete patch, before bounding its prompt representation.
		// --numstat never applies it, and no provider text is a command argument.
		cmd := exec.CommandContext(ctx, "git", "apply", "--numstat")
		cmd.Dir, cmd.Env = e.Dir, NewRepository(e.Dir, e.Env).env
		cmd.Stdin = bytes.NewReader(data)
		if cmd.Run() != nil {
			return nil
		}
	}
	return data
}
