package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/events"
)

// ThroughputReport runs `talos throughput report` and `compare` over the logs
// their options name. It needs no checkout, no configuration and no provider.
func ThroughputReport(args []string, stdout, stderr io.Writer) int {
	return analytics.Throughput(analytics.ThroughputFiles{
		Log: readReportLog, Read: readReportFile,
		Resolve: func(path string) string {
			full, err := filepath.Abs(path)
			if err != nil {
				return path
			}
			if real, err := filepath.EvalSymlinks(full); err == nil {
				return real
			}
			return full
		},
		Regular: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.Mode().IsRegular()
		},
		Same: func(a, b string) bool {
			x, errX := os.Stat(a)
			y, errY := os.Stat(b)
			return errX == nil && errY == nil && os.SameFile(x, y)
		},
	}, args, stdout, stderr)
}

// EvalFolders are the cases and the saved runs of the checkout at dir, beside
// its events log and so the same for all its worktrees.
func EvalFolders(dir string) (cases, runs analytics.EvalStore, err error) {
	common, err := events.CommonDir(dir)
	if err != nil {
		return nil, nil, err
	}
	folder := filepath.Join(common, "talos", "eval")
	return evalFolder{folder, "cases"}, evalFolder{folder, "runs"}, nil
}

// EvalLog is this checkout's events log, and EvalRepo the name of its repository.
func (e *Engine) EvalLog() (analytics.Log, error) {
	path, err := e.eventLogPath()
	if err != nil {
		return analytics.Log{}, err
	}
	return readReportLog(path)
}

func (e *Engine) EvalRepo(ctx context.Context) string { return e.reportRepo(ctx) }

// EvalRunFile reads a run named by its path; false when there is no such file.
func EvalRunFile(path string) (data []byte, name string, ok bool) {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return nil, "", false
	}
	data, _ = readReportFile(path) // unreadable reads as no run at all
	return data, filepath.Base(path), true
}

type evalFolder struct{ parent, name string }

func (f evalFolder) path(name string) string { return filepath.Join(f.parent, f.name, name) }

func (f evalFolder) Names() []string {
	entries, err := os.ReadDir(f.path(""))
	if err != nil {
		return nil
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

func (f evalFolder) Read(name string) ([]byte, error) { return readReportFile(f.path(name)) }

// Create writes the whole file under another name and then links it in place,
// so that a reader never sees half of one and an existing one is never replaced.
// A case holds a private diff: only its owner reads it.
func (f evalFolder) Create(name string, data []byte) (bool, error) {
	if filepath.Base(name) != name {
		return false, os.ErrInvalid
	}
	dir := f.path("")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	for _, path := range []string{f.parent, dir} {
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			return false, errors.New("the eval set is not in a folder of its own")
		}
	}
	tmp, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Link(tmp.Name(), f.path(name))
	}
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	return err == nil, err
}
