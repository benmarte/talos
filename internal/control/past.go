package control

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// pastScan bounds the names that one look at the run directory reads.
const pastScan = 100000

// Folder is one run directory. Changed moves when a record in it is added or
// replaced, so an unchanged Folder still holds what was read from it.
type Folder struct {
	ID      string
	Changed int64
	inode   uint64
}

// Folders names the run directories of this home, the last changed first, and
// counts what <limit> left out. A run directory outlives the short list that
// List reads: only that list forgets a run. A home without runs is no error.
func (s Store) Folders(limit int) (found []Folder, more int, err error) {
	base, err := s.root(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	dir, err := os.Open(base)
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	for seen := 0; seen < pastScan; {
		names, err := dir.Readdirnames(1024)
		seen += len(names)
		for _, name := range names {
			if !runID.MatchString(name) {
				continue
			}
			info, err := os.Lstat(filepath.Join(base, name))
			if err != nil || info.Mode() != fs.ModeDir|0o700 {
				continue
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Getuid() {
				found = append(found, Folder{ID: name, Changed: info.ModTime().UnixNano(), inode: uint64(st.Ino)})
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].Changed != found[j].Changed {
			return found[i].Changed > found[j].Changed
		}
		return found[i].ID < found[j].ID
	})
	if len(found) > limit {
		more = len(found) - limit
		found = found[:limit]
	}
	return found, more, nil
}

// EndedAt is when the watcher closed the record of a run, which it does once
// the driver has left. The record holds no such time: it is the time of the
// mark itself. A restored or copied home has the times of the copy instead, so
// it only counts while the liveness file, which is written once at the start,
// still has the time that the record itself gives.
func (s Store) EndedAt(r Record) (time.Time, bool) {
	dir, err := s.lookup(r.ID)
	if err != nil {
		return time.Time{}, false
	}
	started := time.Unix(0, r.Started)
	live, ok := markTime(filepath.Join(dir, "live"))
	if !ok || live.Sub(started).Abs() > time.Minute {
		return time.Time{}, false
	}
	ended, ok := markTime(filepath.Join(dir, "ended"))
	if !ok || ended.Before(started) || ended.After(time.Now().Add(time.Minute)) {
		return time.Time{}, false
	}
	return ended, true
}

func markTime(path string) (time.Time, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return time.Time{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() || st.Nlink != 1 {
		return time.Time{}, false
	}
	return info.ModTime(), true
}
