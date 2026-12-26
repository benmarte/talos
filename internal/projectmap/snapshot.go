package projectmap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"time"
)

// Run is the checkout's last driver observation. Independent live lanes are
// tracked separately; an older driver's exit must not retire its successor.
type Run struct {
	Active  bool   `json:"active"`
	Started string `json:"started"`
	End     string `json:"end"`
	PID     int    `json:"pid"`
}

type snapshotObject = map[string]json.RawMessage

func snapshotLock(ctx context.Context, dir string) (*os.File, error) {
	if !filepath.IsAbs(dir) {
		return nil, os.ErrInvalid
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return nil, os.ErrPermission
	}
	// Lock the shared directory rather than state.json: a rename changes the
	// file's inode and would give concurrent writers different locks.
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(time.Second)
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(until) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func snapshotRead(path string) (snapshotObject, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return snapshotObject{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const maxSize = 32 << 20
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > maxSize || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, os.ErrPermission
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	var v snapshotObject
	if len(raw) > maxSize || json.Unmarshal(raw, &v) != nil || v == nil {
		return nil, errors.New("map: malformed snapshot")
	}
	return v, nil
}

func snapshotValue(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func snapshotCollect(s snapshotObject, raw []byte, stamp json.RawMessage) error {
	var col snapshotObject
	if json.Unmarshal(raw, &col) != nil || len(col) == 0 {
		return errors.New("map: invalid collection")
	}
	if scope := col["scope"]; scope != nil {
		var issue int
		if json.Unmarshal(scope, &issue) != nil || issue < 1 {
			return errors.New("map: invalid scope")
		}
		delete(col, "scope")
		type entry struct {
			raw json.RawMessage
			n   int
		}
		var keep []entry
		for i, data := range []json.RawMessage{s["collect"], raw} {
			if data == nil {
				continue
			}
			var state struct {
				PRs []json.RawMessage `json:"prs"`
			}
			if err := json.Unmarshal(data, &state); err != nil {
				return err
			}
			for _, item := range state.PRs {
				var pr struct{ N, Issue int }
				if json.Unmarshal(item, &pr) != nil || pr.N <= 0 {
					return errors.New("map: invalid pull request")
				}
				if i == 0 && pr.Issue == issue {
					continue
				}
				keep = append(keep, entry{item, pr.N})
			}
		}
		sort.SliceStable(keep, func(i, j int) bool { return keep[i].n < keep[j].n })
		prs := make([]json.RawMessage, len(keep))
		for i, p := range keep {
			prs[i] = p.raw
		}
		col["prs"] = snapshotValue(prs)
	}
	priority := snapshotObject{}
	if prior := s["priority"]; prior != nil {
		if err := json.Unmarshal(prior, &priority); err != nil {
			return err
		}
	}
	if priority == nil {
		priority = snapshotObject{}
	}
	for _, key := range []string{"queued", "inflight"} {
		var ns []int
		if raw := col[key]; raw != nil {
			if err := json.Unmarshal(raw, &ns); err != nil {
				return err
			}
		}
		for _, n := range ns {
			delete(priority, strconv.Itoa(n))
		}
	}
	if next := col["priority"]; next != nil {
		var values snapshotObject
		if err := json.Unmarshal(next, &values); err != nil {
			return err
		}
		for k, v := range values {
			priority[k] = v
		}
	}
	s["priority"], s["collect"], s["collect_ts"] = snapshotValue(priority), snapshotValue(col), stamp
	return nil
}

// Update merges a single completed provider observation under a short local
// lock. Never discard another issue's PRs on a targeted refresh, and never
// replace the last confirmed remote history on a partial read.
func Update(ctx context.Context, stateDir string, collect, merged []byte, run *Run) error {
	lock, err := snapshotLock(ctx, stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(stateDir, "state.json")
	doc, err := snapshotRead(path)
	if err != nil {
		return err
	}
	stamp := snapshotValue(time.Now().UTC().Format(time.RFC3339))
	doc["ts"] = stamp
	if len(collect) > 0 {
		if err := snapshotCollect(doc, collect, stamp); err != nil {
			return err
		}
	}
	if doc["collect"] == nil {
		doc["collect"] = json.RawMessage(`{}`)
	}
	if len(merged) > 0 {
		var rows []json.RawMessage
		if json.Unmarshal(merged, &rows) != nil || rows == nil {
			return errors.New("map: invalid merge history")
		}
		doc["merged_remote"], doc["merged_remote_ts"] = merged, stamp
	}
	if run != nil && run.PID > 0 {
		var old Run
		_ = json.Unmarshal(doc["run"], &old)
		if run.Active || !old.Active || old.PID == run.PID && old.Started == run.Started {
			doc["run"] = snapshotValue(run)
		}
	}
	if doc["run"] == nil {
		doc["run"] = json.RawMessage(`{}`)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(stateDir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(doc); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
