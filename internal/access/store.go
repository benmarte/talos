package access

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	configFile   = "config.json"
	usersFile    = "users.json"
	sessionsFile = "sessions.json"
	auditFile    = "audit.jsonl"
	lockFile     = "lock"
	lockWait     = 5 * time.Second
	fileLimit    = 4 << 20
	auditLimit   = 1 << 20
)

// Store reads and changes the private files. A file that somebody else could
// have written, or that does not parse exactly, is an error and never a default.
type Store struct {
	home, dir string
	now       func() time.Time

	mu    sync.Mutex
	seen  [3]stamp
	state *State
	err   error
}

type stamp struct {
	there    bool
	dev, ino uint64
	links    uint64
	size     int64
	mod      int64
	mode     os.FileMode
}

// Open names the files of a Talos home. It creates nothing.
func Open(home string) *Store {
	return &Store{home: home, dir: filepath.Join(home, "access"), now: time.Now}
}

// Dir is where the files are.
func (s *Store) Dir() string { return s.dir }

func mine(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid() && (info.IsDir() || st.Nlink == 1)
}

func (s *Store) checkDir(create bool) (bool, error) {
	if !filepath.IsAbs(s.home) || filepath.Clean(s.home) != s.home {
		return false, errors.New("access: expected an absolute home directory")
	}
	if create {
		if err := os.MkdirAll(s.home, 0700); err != nil {
			return false, err
		}
		if err := os.Mkdir(s.dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return false, err
		}
	}
	home, err := os.Lstat(s.home)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !home.IsDir() || !mine(home) || home.Mode().Perm()&0022 != 0 {
		return false, errors.New("access: other accounts can change the Talos home; run chmod go-w on it")
	}
	dir, err := os.Lstat(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !dir.IsDir() || !mine(dir) || dir.Mode().Perm() != 0700 {
		return false, errors.New("access: the access folder must be yours and closed to others (chmod 700)")
	}
	return true, nil
}

func stat(path string) (stamp, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return stamp{}, nil
	}
	if err != nil {
		return stamp{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return stamp{}, os.ErrInvalid
	}
	return stamp{true, uint64(st.Dev), uint64(st.Ino), uint64(st.Nlink), info.Size(), info.ModTime().UnixNano(), info.Mode()}, nil
}

func read(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	unsafe := fmt.Errorf("access: %s must be a file of yours that nobody else can open (chmod 600)", filepath.Base(path))
	if err != nil {
		return nil, unsafe
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !mine(info) || info.Size() > fileLimit {
		return nil, unsafe
	}
	data, err := io.ReadAll(io.LimitReader(f, fileLimit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, unsafe
	}
	return data, nil
}

// decode refuses unknown and repeated keys: neither may decide who gets in.
func decode(name string, data []byte, into any) error {
	broken := fmt.Errorf("access: %s cannot be read; correct it, or restore a copy", name)
	if unique(json.NewDecoder(bytes.NewReader(data)), 0) != nil {
		return broken
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil || d.Decode(new(any)) != io.EOF {
		return broken
	}
	return nil
}

func unique(d *json.Decoder, depth int) error {
	tok, err := d.Token()
	if err != nil || depth > 16 {
		return errors.New("invalid JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	names := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || names[name] {
				return errors.New("repeated key")
			}
			names[name] = true
		}
		if err := unique(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

type usersDoc struct {
	Version int    `json:"version"`
	Users   []User `json:"users"`
}
type sessionsDoc struct {
	Version  int       `json:"version"`
	Sessions []Session `json:"sessions"`
}

func (s *Store) load() (*State, error) {
	state := &State{Config: Config{Version: 1}}
	there, err := s.checkDir(false)
	if err != nil || !there {
		return state, err
	}
	users, sessions := usersDoc{Version: 1}, sessionsDoc{Version: 1}
	for _, one := range []struct {
		name string
		into any
	}{{configFile, &state.Config}, {usersFile, &users}, {sessionsFile, &sessions}} {
		data, err := read(filepath.Join(s.dir, one.name))
		if err != nil {
			return nil, err
		}
		if data == nil {
			continue
		}
		if err := decode(one.name, data, one.into); err != nil {
			return nil, err
		}
	}
	if users.Version != 1 || sessions.Version != 1 {
		return nil, errors.New("access: a newer Talos wrote these files")
	}
	state.Users, state.Sessions = users.Users, sessions.Sessions
	return state, state.check()
}

// State returns the files as they are now. Callers must not change it: it is
// shared. With an error nobody is let in.
func (s *Store) State() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var now [3]stamp
	for i, name := range []string{configFile, usersFile, sessionsFile} {
		one, err := stat(filepath.Join(s.dir, name))
		if err != nil {
			return nil, errors.New("access: cannot look at the access files")
		}
		now[i] = one
	}
	if s.state == nil && s.err == nil || now != s.seen || s.err != nil {
		s.state, s.err = s.load()
		s.seen = now
	}
	if _, err := s.checkDir(false); err != nil {
		return nil, err
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.state, nil
}

// Queue writers across Store instances so only the head polls the OS lock.
// A waiter can only move forward. Bound stalled handoffs without charging
// all the writers in a busy queue against one five-second deadline.
var writers = struct {
	sync.Mutex
	byDir map[string][]chan struct{}
}{byDir: make(map[string][]chan struct{})}

var errBusy = errors.New("access: another change is still being saved")

func queueWriter(dir string) (func(), error) {
	ready := make(chan struct{})
	writers.Lock()
	queue := append(writers.byDir[dir], ready)
	writers.byDir[dir] = queue
	head := queue[0]
	writers.Unlock()

	for head != ready {
		select {
		case <-ready:
			head = ready
		case <-time.After(lockWait):
			writers.Lock()
			queue = writers.byDir[dir]
			if queue[0] != head {
				head = queue[0]
				writers.Unlock()
				continue
			}
			for i, waiter := range queue {
				if waiter == ready {
					writers.byDir[dir] = append(queue[:i], queue[i+1:]...)
					break
				}
			}
			writers.Unlock()
			return nil, errBusy
		}
	}
	return func() {
		writers.Lock()
		queue := writers.byDir[dir][1:]
		if len(queue) == 0 {
			delete(writers.byDir, dir)
		} else {
			writers.byDir[dir] = queue
			close(queue[0])
		}
		writers.Unlock()
	}, nil
}

func (s *Store) lock() (*os.File, error) {
	if _, err := s.checkDir(true); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, lockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !mine(info) {
		f.Close()
		return nil, errors.New("access: the lock file is not safe")
	}
	until := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR || time.Now().After(until) {
			f.Close()
			return nil, errBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Update changes the files as one step: no other process or request changes them
// in between, and an error from change leaves them as they were. What change
// checks and what it saves are therefore the same facts.
func (s *Store) Update(change func(*State) error) error {
	release, err := queueWriter(s.dir)
	if err != nil {
		return err
	}
	defer release()
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := s.load()
	if err != nil {
		return err
	}
	before, err := documents(state)
	if err != nil {
		return err
	}
	if err := change(state); err != nil {
		return err
	}
	state.prune(s.now())
	if err := state.check(); err != nil {
		return err
	}
	after, err := documents(state)
	if err != nil {
		return err
	}
	// Accounts first: whatever happens in between, an old session of an account
	// that changed no longer fits it.
	for _, i := range []int{1, 2, 0} {
		if !bytes.Equal(before[i], after[i]) {
			if err := s.write([]string{configFile, usersFile, sessionsFile}[i], after[i]); err != nil {
				return err
			}
		}
	}
	s.mu.Lock()
	s.state, s.err, s.seen = nil, nil, [3]stamp{}
	s.mu.Unlock()
	return nil
}

func documents(s *State) (out [3][]byte, err error) {
	for i, one := range []any{s.Config, usersDoc{1, s.Users}, sessionsDoc{1, s.Sessions}} {
		data, err := json.MarshalIndent(one, "", "  ")
		if err != nil || len(data) >= fileLimit {
			return out, errors.New("access: the files are too large")
		}
		out[i] = append(data, '\n')
	}
	return out, nil
}

func (s *Store) write(name string, data []byte) error {
	f, err := os.CreateTemp(s.dir, "."+name+".*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.dir, name)); err != nil {
		return err
	}
	if dir, err := os.Open(s.dir); err == nil {
		dir.Sync()
		dir.Close()
	}
	return nil
}

// Note adds a line to the private record of sign-ins and changes. It holds the
// names of accounts that exist and nothing that anybody typed.
func (s *Store) Note(event, user, by, detail string) {
	if there, err := s.checkDir(false); err != nil || !there {
		return
	}
	path := filepath.Join(s.dir, auditFile)
	if info, err := os.Lstat(path); err == nil && info.Size() > auditLimit {
		os.Rename(path, filepath.Join(s.dir, "audit.1.jsonl"))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !mine(info) {
		return
	}
	line, _ := json.Marshal(struct {
		TS     string `json:"ts"`
		Event  string `json:"event"`
		User   string `json:"user,omitempty"`
		By     string `json:"by,omitempty"`
		Detail string `json:"detail,omitempty"`
	}{s.now().UTC().Format(time.RFC3339), event, user, by, detail})
	f.Write(append(line, '\n'))
}
