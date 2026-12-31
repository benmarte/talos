package main

import (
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
)

type buzzResult struct {
	Started  string `json:"started"`
	Finished string `json:"finished"`
	OK       bool   `json:"ok"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail"`
	path     string
}

type buzzClaim struct {
	base, started string
	identity      os.FileInfo
}

func buzzGuard(path string, private bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !buzzSafeFile(info) || private && info.Mode().Perm() != 0600 {
		f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}

// The stable guard serializes claim replacement and publication, not the
// provider read. Never wait indefinitely on a wedged guard holder.
func (c *buzzClaim) guard(ctx context.Context) (*os.File, error) {
	// Legacy refresh guards can be 0644. They contain no credentials.
	f, err := buzzGuard(c.base+".lock.guard", false)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for ctx.Err() == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
	f.Close()
	return nil, os.ErrPermission
}

func buzzBusy(path string, now time.Time) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !buzzSafeFile(info) {
		return "", os.ErrPermission
	}
	data, err := io.ReadAll(io.LimitReader(f, 129))
	if err != nil {
		return "", err
	}
	parts := strings.Fields(string(data))
	if len(data) > 128 || len(parts) != 2 {
		return "", nil
	}
	pid, err := strconv.ParseInt(parts[0], 10, 32)
	if err != nil || pid <= 0 {
		return "", nil
	}
	const layout = "2006-01-02T15:04:05Z"
	start, err := time.Parse(layout, parts[1])
	if err != nil || start.Format(layout) != parts[1] || start.After(now) || now.Sub(start) >= 10*time.Minute {
		return "", nil
	}
	if err := syscall.Kill(int(pid), 0); err == syscall.ESRCH {
		return "", nil
	}
	return parts[1], nil
}

func buzzReplace(path string, data []byte) (os.FileInfo, error) {
	if info, err := os.Lstat(path); err == nil {
		if !buzzSafeFile(info) {
			return nil, os.ErrPermission
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".buzz-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	info, err := f.Stat()
	if err == nil {
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return info, os.Rename(f.Name(), path)
}

func buzzAcquire(ctx context.Context, home, file string) (*buzzClaim, string, string) {
	dir := filepath.Join(home, "maps", ".refresh")
	if uiDirectory(dir, true, true) != nil {
		return nil, "", "refresh-dir-unavailable"
	}
	c := &buzzClaim{base: filepath.Join(dir, file)}
	guard, err := c.guard(ctx)
	if err != nil {
		return nil, "", "lock-unavailable"
	}
	defer guard.Close()
	path := c.base + ".lock"
	now := time.Now().UTC()
	c.started = now.Format(time.RFC3339)
	busy, err := buzzBusy(path, now)
	if err != nil {
		return nil, "", "lock-unavailable"
	}
	if busy != "" {
		return nil, busy, ""
	}
	c.identity, err = buzzReplace(path, []byte(fmt.Sprintf("%d %s\n", os.Getpid(), c.started)))
	if err != nil {
		return nil, "", "lock-unavailable"
	}
	return c, "", ""
}

func (c *buzzClaim) finish(result buzzResult) {
	// A timeout or cancellation must still release our own claim, but an
	// overrun must never erase a successor's lock or overwrite its result.
	if uiDirectory(filepath.Dir(c.base), false, true) != nil {
		return
	}
	guard, err := c.guard(context.Background())
	if err != nil {
		return
	}
	defer guard.Close()
	lock := c.base + ".lock"
	f, err := os.OpenFile(lock, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !buzzSafeFile(info) || !os.SameFile(info, c.identity) {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, 129))
	if err != nil || string(data) != fmt.Sprintf("%d %s\n", os.Getpid(), c.started) {
		return
	}
	defer os.Remove(lock)
	result.Started = c.started
	result.Finished = time.Now().UTC().Format(time.RFC3339)
	if data, err := json.Marshal(result); err == nil {
		_, _ = buzzReplace(c.base+".json", append(data, '\n'))
	}
}
