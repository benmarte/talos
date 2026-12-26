package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/events"
)

const (
	fleetFileLimit = 16 << 10
	fleetScanLimit = 4096
	fleetStale     = 6 * time.Hour
)

var (
	laneFile = regexp.MustCompile(`^lane-[1-9][0-9]{0,9}\.json$`)
	laneName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
	laneSlug = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`)
	runID    = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// FleetLane is one dispatch. Repo is a provider slug, not a URL. Worktree is
// the absolute checkout name, used for identity only. A zero StartedAt means now.
type FleetLane struct {
	Repo      string    `json:"slug"`
	Worktree  string    `json:"worktree"`
	Stage     string    `json:"role"`
	Issue     int       `json:"issue"`
	PR        int       `json:"pr,omitempty"`
	Runner    string    `json:"runner,omitempty"`
	Profile   string    `json:"profile,omitempty"`
	StartedAt time.Time `json:"-"`
}

type laneRecord struct {
	FleetLane
	PID        int    `json:"pid"`
	StageStart string `json:"stage_start"`
	Timestamp  string `json:"ts"`
}

// Deliberately not the disk type: no paths, process IDs or run controls.
type fleetRow struct {
	Repo      string `json:"repo"`
	Issue     int    `json:"issue"`
	PR        int    `json:"pr,omitempty"`
	Stage     string `json:"stage"`
	Runner    string `json:"runner,omitempty"`
	Profile   string `json:"profile,omitempty"`
	StartedAt string `json:"started_at"`
	UpdatedAt string `json:"updated_at"`
}

func fleetPath(key string) string {
	path := strings.TrimRight(os.Getenv(key), "/")
	if !filepath.IsAbs(path) || !printable(path) {
		return ""
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "." || part == ".." {
			return ""
		}
	}
	return filepath.Clean(path)
}

func printable(s string) bool {
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func (r *laneRecord) valid() bool {
	if r.PID <= 0 || r.PID >= 1<<31 || r.Issue <= 0 || r.PR < 0 ||
		len(r.Repo) > 512 || !laneSlug.MatchString(r.Repo) || !filepath.IsLocal(r.Repo) || filepath.Clean(r.Repo) != r.Repo ||
		!filepath.IsAbs(r.Worktree) || r.Worktree == "/" || utf8.RuneCountInString(r.Worktree) > 4096 ||
		!printable(r.Worktree) || filepath.Clean(r.Worktree) != r.Worktree || !laneName.MatchString(r.Stage) ||
		(r.Profile != "" && !laneName.MatchString(r.Profile)) || credential.MatchString(r.Repo) ||
		credential.MatchString(r.Stage) || credential.MatchString(r.Profile) {
		return false
	}
	switch r.Runner {
	case "", "claude", "pi", "codex", "gemini", "antigravity", "custom":
	default:
		return false
	}
	if len(r.Timestamp) != len("2006-01-02T15:04:05Z") || r.Timestamp != r.StageStart {
		return false
	}
	start, err := time.Parse("2006-01-02T15:04:05Z", r.Timestamp)
	r.StartedAt = start
	return err == nil && start.Year() > 0
}

// Pin the directory inspected, including when opening a run-control child.
func privateDir(parent *os.Root, name string) (*os.Root, error) {
	lstat, open := os.Lstat, os.OpenRoot
	if parent != nil {
		lstat, open = parent.Lstat, parent.OpenRoot
	}
	before, err := lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, os.ErrPermission
	}
	root, err := open(name)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(before, info) || info.Mode() != os.ModeDir|0700 || !sameUser(info) {
		root.Close()
		return nil, os.ErrPermission
	}
	return root, nil
}

func sameUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && (info.IsDir() || st.Nlink == 1)
}

func privateFile(root *os.Root, name string) (*os.File, int64, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !before.Mode().IsRegular() {
		return nil, 0, os.ErrPermission
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || info.Mode() != 0600 || !sameUser(info) || info.Size() > fleetFileLimit {
		f.Close()
		return nil, 0, os.ErrPermission
	}
	return f, info.Size(), nil
}

func privateBytes(root *os.Root, name string) ([]byte, error) {
	f, size, err := privateFile(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, size+1)
	n, err := io.ReadFull(f, data)
	if int64(n) != size || (err != io.ErrUnexpectedEOF && err != io.EOF) || !utf8.Valid(data[:n]) {
		return nil, os.ErrInvalid
	}
	return data[:n], nil
}

// Both formats are flat. Struct decoding alone accepts duplicate keys,
// case-folded names and nulls, including nulls for optional scalar fields.
func decodeFields(data []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		ptr := fields[name]
		if err != nil || !ok || ptr == nil || d.Decode(&ptr) != nil || ptr == nil {
			return false
		}
		delete(fields, name)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

func laneFilename(pid int) string { return "lane-" + strconv.Itoa(pid) + ".json" }

func readLane(root *os.Root, name string) (laneRecord, error) {
	data, err := privateBytes(root, name)
	if err != nil {
		return laneRecord{}, err
	}
	var r laneRecord
	missing := map[string]any{
		"slug": &r.Repo, "worktree": &r.Worktree, "pid": &r.PID, "role": &r.Stage,
		"issue": &r.Issue, "pr": &r.PR, "runner": &r.Runner, "profile": &r.Profile,
		"ts": &r.Timestamp, "stage_start": &r.StageStart,
	}
	if !decodeFields(data, missing) || !r.valid() || name != laneFilename(r.PID) ||
		(missing["pr"] == nil && r.PR == 0) || (missing["profile"] == nil && r.Profile == "") ||
		(missing["runner"] == nil && r.Runner == "") {
		return laneRecord{}, os.ErrInvalid
	}
	return r, nil
}

// The disk protocol has one slot per process, not per goroutine. A delayed
// clear must not race a publication for a different worktree.
var fleetWriter sync.Mutex

// PublishFleet replaces only this process's lane. To publish a connection
// change, pass the original StartedAt and the newly selected runner/profile.
// Without an absolute TALOS_FLEET_DIR, publication and cleanup are disabled.
func PublishFleet(lane FleetLane) error {
	path := fleetPath("TALOS_FLEET_DIR")
	if path == "" {
		return nil
	}
	now := time.Now()
	if lane.StartedAt.IsZero() {
		lane.StartedAt = now
	}
	ts := lane.StartedAt.UTC().Format(time.RFC3339)
	r := laneRecord{FleetLane: lane, PID: os.Getpid(), StageStart: ts, Timestamp: ts}
	if !r.valid() || r.StartedAt.After(now) {
		return os.ErrInvalid
	}
	data, err := json.Marshal(r)
	if err != nil || len(data) > fleetFileLimit {
		return os.ErrInvalid
	}
	fleetWriter.Lock()
	defer fleetWriter.Unlock()
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	root, err := privateDir(nil, path)
	if err != nil {
		return err
	}
	defer root.Close()
	name := laneFilename(r.PID)
	previous, err := readLane(root, name)
	if err == nil && previous.Worktree != lane.Worktree {
		return os.ErrExist
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp := "." + name + "." + token()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if tmp != "" {
			root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	// Go 1.24 has no Root.Rename. Check that the private directory still
	// names the pinned directory immediately before the atomic replacement.
	pinned, err := root.Stat(".")
	if err != nil {
		return err
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(pinned, current) || current.Mode() != os.ModeDir|0700 || !sameUser(current) {
		return os.ErrPermission
	}
	if err := os.Rename(filepath.Join(path, tmp), filepath.Join(path, name)); err != nil {
		return err
	}
	tmp = ""
	return nil
}

// ClearFleet removes the current process's valid record only if it still
// identifies worktree. Reading a fleet never removes even a dead lane.
func ClearFleet(worktree string) error {
	path := fleetPath("TALOS_FLEET_DIR")
	if path == "" {
		return nil
	}
	fleetWriter.Lock()
	defer fleetWriter.Unlock()
	root, err := privateDir(nil, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	name := laneFilename(os.Getpid())
	r, err := readLane(root, name)
	if errors.Is(err, os.ErrNotExist) || (err == nil && r.Worktree != worktree) {
		return nil
	}
	if err != nil {
		return err
	}
	return root.Remove(name)
}

func fleetNames(root *os.Root) ([]string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(fleetScanLimit)
	if err == io.EOF {
		err = nil
	}
	return names, err
}

type runIdentity struct {
	pid, issue int
	repo       string
}

// A live PID can have been reused. Only an explicitly configured home's
// visible, unfinished driver with a held lifetime lock can extend six hours.
func drivenRuns(ctx context.Context) map[runIdentity]int64 {
	home := fleetPath("TALOS_HOME")
	if home == "" {
		return nil
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || !sameUser(info) || info.Mode().Perm()&0022 != 0 {
		return nil
	}
	base, err := privateDir(nil, filepath.Join(home, "run-control"))
	if err != nil {
		return nil
	}
	defer base.Close()
	active, err := privateDir(base, "active")
	if err != nil {
		return nil
	}
	names, err := fleetNames(active)
	active.Close()
	if err != nil {
		return nil
	}
	if data, err := privateBytes(base, "recent"); err == nil {
		names = append(names, strings.Split(string(data), "\n")...)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	runs := make(map[runIdentity]int64)
	for _, name := range names {
		if ctx.Err() != nil {
			return nil
		}
		if !runID.MatchString(name) {
			continue
		}
		key, started, ok := drivenRun(base, name)
		if other, found := runs[key]; ok && (!found || started < other) {
			runs[key] = started
		}
	}
	return runs
}

func drivenRun(base *os.Root, name string) (runIdentity, int64, bool) {
	var key runIdentity
	folder, err := privateDir(base, name)
	if err != nil {
		return key, 0, false
	}
	defer folder.Close()
	var id, owner, worktree string
	var visible, detached bool
	var started int64
	var watcher int
	missing := map[string]any{
		"id": &id, "slug": &key.repo, "pid": &key.pid, "issue": &key.issue, "visible": &visible,
		"worktree": &worktree, "owner": &owner, "started": &started, "detached": &detached, "watcher": &watcher,
	}
	data, err := privateBytes(folder, "info")
	if err != nil || !decodeFields(data, missing) || id != name || !visible || key.pid <= 1 || key.pid >= 1<<31 || started <= 0 {
		return key, 0, false
	}
	delete(missing, "watcher")
	if len(missing) != 0 {
		return key, 0, false
	}
	if stage, err := privateBytes(folder, "stage"); err == nil {
		fields := strings.Fields(string(stage))
		if len(fields) != 2 {
			return key, 0, false
		}
		if key.issue, err = strconv.Atoi(fields[1]); err != nil {
			return key, 0, false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return key, 0, false
	}
	for _, marker := range []string{"ended", "stop-failed"} {
		if _, err := folder.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			return key, 0, false
		}
	}
	if result, err := privateBytes(folder, "result"); (err != nil && !errors.Is(err, os.ErrNotExist)) || len(bytes.TrimSpace(result)) != 0 {
		return key, 0, false
	}
	lock, _, err := privateFile(folder, "live")
	if err != nil {
		return key, 0, false
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	return key, started / 1e9, err == syscall.EWOULDBLOCK
}

func fleetSnapshot(ctx context.Context, path string, now time.Time) []fleetRow {
	root, err := privateDir(nil, path)
	if err != nil {
		return []fleetRow{}
	}
	defer root.Close()
	names, err := fleetNames(root)
	if err != nil {
		return []fleetRow{}
	}
	type checkout struct{ repo, worktree string }
	newest := make(map[checkout]laneRecord)
	keys := make([]checkout, 0)
	runs := sync.OnceValue(func() map[runIdentity]int64 { return drivenRuns(ctx) })
	for _, name := range names {
		if ctx.Err() != nil {
			return nil
		}
		if !laneFile.MatchString(name) {
			continue
		}
		r, err := readLane(root, name)
		if err != nil || r.StartedAt.After(now) {
			continue
		}
		if err := syscall.Kill(r.PID, 0); err != nil && err != syscall.EPERM {
			continue
		}
		if now.Sub(r.StartedAt) > fleetStale {
			started, found := runs()[runIdentity{r.PID, r.Issue, r.Repo}]
			if !found || started > r.StartedAt.Unix() {
				continue
			}
		}
		key := checkout{r.Repo, r.Worktree}
		old, found := newest[key]
		if !found {
			keys = append(keys, key)
		} else if r.Timestamp < old.Timestamp || (r.Timestamp == old.Timestamp && r.PID <= old.PID) {
			continue
		}
		newest[key] = r
	}
	slices.SortFunc(keys, func(a, b checkout) int {
		return cmp.Or(strings.Compare(a.repo, b.repo), strings.Compare(a.worktree, b.worktree))
	})
	rows := make([]fleetRow, len(keys))
	for i, key := range keys {
		r := newest[key]
		rows[i] = fleetRow{Repo: r.Repo, Issue: r.Issue, PR: r.PR, Stage: r.Stage,
			Runner: r.Runner, Profile: r.Profile, StartedAt: r.StageStart, UpdatedAt: r.Timestamp}
	}
	return rows
}

// One poller per dashboard, only while in use. Slow streams hold at most the
// latest snapshot and never delay the poller or other subscribers.
type fleetFeed struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
	current []byte
	stop    context.CancelFunc
}

func (f *fleetFeed) subscribe() (<-chan []byte, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.clients) >= events.MaxSubscribers {
		return nil, nil
	}
	if f.clients == nil {
		f.clients = make(map[chan []byte]struct{})
		ctx, stop := context.WithCancel(context.Background())
		f.stop = stop
		if path := fleetPath("TALOS_FLEET_DIR"); path != "" {
			go f.poll(ctx, path)
		} else {
			f.current = []byte("event: fleet\ndata: []\n\n")
		}
	}
	ch := make(chan []byte, 1)
	f.clients[ch] = struct{}{}
	if f.current != nil {
		ch <- f.current
	}
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.clients, ch)
		if len(f.clients) == 0 {
			f.stop()
			f.clients, f.current, f.stop = nil, nil, nil
		}
	}
}

func (f *fleetFeed) poll(ctx context.Context, path string) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var previous []fleetRow
	for ctx.Err() == nil {
		rows := fleetSnapshot(ctx, path, time.Now())
		if previous == nil || !slices.Equal(previous, rows) {
			var frame bytes.Buffer
			frame.WriteString("event: fleet\ndata: ")
			if err := json.NewEncoder(&frame).Encode(rows); err != nil {
				return
			}
			frame.WriteByte('\n')
			f.mu.Lock()
			if ctx.Err() == nil {
				f.current = frame.Bytes()
				for ch := range f.clients {
					select {
					case <-ch:
					default:
					}
					ch <- f.current
				}
			}
			f.mu.Unlock()
			previous = rows
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
