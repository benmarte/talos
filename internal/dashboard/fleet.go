package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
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
	laneFile    = regexp.MustCompile(`^lane-[1-9][0-9]{0,9}\.json$`)
	projectFile = regexp.MustCompile(`^[0-9a-f]{12}\.json$`)
	launchFile  = regexp.MustCompile(`^(lane-[1-9][0-9]{0,9}|[0-9a-f]{12})\.launch$`)
	laneName    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
	laneSlug    = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`)
	runID       = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// FleetLane is one dispatch. Repo is a provider slug, not a URL. Worktree is
// the absolute checkout name, used for identity only. A zero StartedAt means now.
type FleetLane struct {
	Repo     string `json:"slug"`
	Worktree string `json:"worktree"`
	Stage    string `json:"role"`
	Issue    int    `json:"issue"`
	PR       int    `json:"pr,omitempty"`
	Runner   string `json:"runner,omitempty"`
	Profile  string `json:"profile,omitempty"`
	// Provider and Model are what the launch of this lane's runner used, as the
	// runner recorded them; empty when it did not say. Never a configured guess.
	// Not part of the lane record, whose key set older clients check strictly:
	// they travel in the launch sidecar beside it.
	Provider  string    `json:"-"`
	Model     string    `json:"-"`
	StartedAt time.Time `json:"-"`
}

type laneRecord struct {
	FleetLane
	PID        int    `json:"pid"`
	StageStart string `json:"stage_start"`
	Timestamp  string `json:"ts"`
}

// base is the part of a record that lives in the lane file itself.
func (r laneRecord) base() laneRecord {
	r.Provider, r.Model = "", ""
	return r
}

// launchRecord is the sidecar `<lane file minus .json>.launch`. It has no .json
// suffix on purpose: older clients, and other readers of the same folder, take
// every *.json there for a lane. It names the exact dispatch it describes, so a
// reused PID or checkout never inherits another run's provider or model.
type launchRecord struct {
	Repo       string `json:"slug"`
	Worktree   string `json:"worktree"`
	Issue      int    `json:"issue"`
	PID        int    `json:"pid"`
	StageStart string `json:"stage_start"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
}

func launchName(base string) string { return strings.TrimSuffix(base, ".json") + ".launch" }

func baseName(launch string) string { return strings.TrimSuffix(launch, ".launch") + ".json" }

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

// FleetDir is the per-user folder where every Talos home on this machine
// lists its live lanes, so one dashboard sees the runs of isolated homes and
// checkouts too (#1713). An absolute TALOS_FLEET_DIR names it; TALOS_FLEET_DIR
// set to "off" or empty keeps the run or dashboard out of it. Otherwise it is
// $HOME/.local/state/talos/fleet: it depends on the account alone, never on
// TALOS_HOME, so a run and the background service find the same folder.
// Only lane records go there: no settings, credentials, locks or controls.
func FleetDir(lookup func(string) (string, bool)) string {
	if value, set := lookup("TALOS_FLEET_DIR"); set {
		if value == "" || value == "off" {
			return ""
		}
		return fleetPath(value)
	}
	home, _ := lookup("HOME")
	if home = fleetPath(home); home == "" || home == "/" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "talos", "fleet")
}

// FleetDirFrom is FleetDir for an environment list.
func FleetDirFrom(env []string) string {
	return FleetDir(func(name string) (string, bool) {
		value, set := "", false
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok && k == name {
				value, set = v, true
			}
		}
		return value, set
	})
}

func fleetPath(path string) string {
	path = strings.TrimRight(path, "/")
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

var fleetWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// FleetWord reports whether a provider or model name may be written to a lane
// record: a plain token that holds no credential.
func FleetWord(s string) bool { return fleetWord.MatchString(s) && !credential.MatchString(s) }

func (r *laneRecord) valid() bool {
	if r.PID <= 0 || r.PID >= 1<<31 || r.Issue <= 0 || r.PR < 0 ||
		len(r.Repo) > 512 || !laneSlug.MatchString(r.Repo) || !filepath.IsLocal(r.Repo) || filepath.Clean(r.Repo) != r.Repo ||
		!filepath.IsAbs(r.Worktree) || r.Worktree == "/" || utf8.RuneCountInString(r.Worktree) > 4096 ||
		!printable(r.Worktree) || filepath.Clean(r.Worktree) != r.Worktree || !laneName.MatchString(r.Stage) ||
		(r.Profile != "" && !laneName.MatchString(r.Profile)) || credential.MatchString(r.Repo) ||
		credential.MatchString(r.Stage) || credential.MatchString(r.Profile) {
		return false
	}
	if r.Provider != "" && !FleetWord(r.Provider) || r.Model != "" && !FleetWord(r.Model) {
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
// Only git-local state can have legacy read/search bits from the user's
// umask. Run-control and the opt-in share must always be private.
func ownedDir(parent *os.Root, name string, project bool) (*os.Root, error) {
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
	if err != nil || !os.SameFile(before, info) || !laneDirMode(info, project) || !sameUser(info) {
		root.Close()
		return nil, os.ErrPermission
	}
	return root, nil
}

func laneDirMode(info os.FileInfo, project bool) bool {
	mode := info.Mode()
	if project {
		mode &^= 0055
	}
	return mode == os.ModeDir|0700
}

func sameUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && (info.IsDir() || st.Nlink == 1)
}

func ownedFile(root *os.Root, name string, project bool) (*os.File, int64, error) {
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
	allowed := os.FileMode(0)
	if project {
		allowed = 0044
	}
	if err != nil || !os.SameFile(before, info) || info.Mode()&^allowed != 0600 || !sameUser(info) || info.Size() > fleetFileLimit {
		f.Close()
		return nil, 0, os.ErrPermission
	}
	return f, info.Size(), nil
}

func ownedBytes(root *os.Root, name string, project bool) ([]byte, error) {
	f, size, err := ownedFile(root, name, project)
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

func projectFilename(worktree string) string {
	sum := sha1.Sum([]byte(worktree))
	return hex.EncodeToString(sum[:6]) + ".json"
}

func readLane(root *os.Root, name, project string) (laneRecord, error) {
	local := projectFile.MatchString(name)
	data, err := ownedBytes(root, name, local)
	if err != nil {
		return laneRecord{}, err
	}
	var r laneRecord
	missing := map[string]any{
		"slug": &r.Repo, "worktree": &r.Worktree, "pid": &r.PID, "role": &r.Stage,
		"issue": &r.Issue, "pr": &r.PR, "runner": &r.Runner, "profile": &r.Profile,
		"ts": &r.Timestamp, "stage_start": &r.StageStart,
	}
	if !decodeFields(data, missing) {
		return laneRecord{}, os.ErrInvalid
	}
	if local {
		if missing["slug"] != nil {
			r.Repo = project // v0.29 project records predate the slug field
		}
		if name != projectFilename(r.Worktree) || project != "" && r.Repo != project {
			return laneRecord{}, os.ErrInvalid
		}
	} else if name != laneFilename(r.PID) {
		return laneRecord{}, os.ErrInvalid
	}
	if !r.valid() ||
		(missing["pr"] == nil && r.PR == 0) || (missing["profile"] == nil && r.Profile == "") ||
		(missing["runner"] == nil && r.Runner == "") {
		return laneRecord{}, os.ErrInvalid
	}
	return r, nil
}

// withLaunch adds the provider and model of the sidecar beside a lane file, but
// only when it names exactly this record's dispatch. A missing, stale, foreign
// or malformed sidecar leaves them unknown; it never drops the lane.
func withLaunch(root *os.Root, name string, r laneRecord) laneRecord {
	var l launchRecord
	missing := map[string]any{
		"slug": &l.Repo, "worktree": &l.Worktree, "issue": &l.Issue, "pid": &l.PID,
		"stage_start": &l.StageStart, "provider": &l.Provider, "model": &l.Model,
	}
	data, err := ownedBytes(root, launchName(name), projectFile.MatchString(name))
	if err != nil || !decodeFields(data, missing) {
		return r
	}
	for _, key := range []string{"slug", "worktree", "issue", "pid", "stage_start"} {
		if _, absent := missing[key]; absent {
			return r
		}
	}
	if l.Repo != r.Repo || l.Worktree != r.Worktree || l.Issue != r.Issue || l.PID != r.PID || l.StageStart != r.StageStart ||
		l.Provider != "" && !FleetWord(l.Provider) || l.Model != "" && !FleetWord(l.Model) {
		return r
	}
	r.Provider, r.Model = l.Provider, l.Model
	return r
}

// A FleetWriter owns one dispatch. The checkout slot and the opt-in PID
// slot are independent: a missing or unsafe share never disables local lanes.
type FleetWriter struct {
	mu              sync.Mutex
	project, shared laneTarget
	last            laneRecord
}

type laneTarget struct {
	path   string
	owned  os.FileInfo
	record laneRecord
}

// NewFleetWriter binds the driver to its git-common talos state and to the
// explicit TALOS_FLEET_DIR of that run, never the ambient process environment.
func NewFleetWriter(state, shared string) *FleetWriter {
	w := &FleetWriter{}
	if state = fleetPath(state); state != "" {
		w.project.path = filepath.Join(state, "lanes")
	}
	w.shared.path = fleetPath(shared)
	return w
}

// PublishFleet updates the connection without changing the stage identity.
// Never retry a failed claim on a fallback: a successor may have taken over.
func (w *FleetWriter) PublishFleet(lane FleetLane) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.project.path == "" && w.shared.path == "" {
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
	if w.last.PID != 0 {
		updated := w.last
		updated.Runner, updated.Profile, updated.Provider, updated.Model = r.Runner, r.Profile, r.Provider, r.Model
		if updated != r {
			return os.ErrExist
		}
		if w.last == r {
			return nil
		}
	}
	first := w.last.PID == 0
	var errs []error
	// Only a change is written: a repeat of what is on disk touches nothing.
	if first || r.base() != w.last.base() {
		data, err := json.Marshal(r)
		if err != nil || len(data) > fleetFileLimit {
			return os.ErrInvalid
		}
		errs = append(errs,
			w.project.write(projectFilename(r.Worktree), r, data, first),
			w.shared.write(laneFilename(r.PID), r, data, first),
		)
	}
	if r.Provider != w.last.Provider || r.Model != w.last.Model {
		errs = append(errs,
			w.project.writeLaunch(projectFilename(r.Worktree), r),
			w.shared.writeLaunch(laneFilename(r.PID), r),
		)
	}
	w.last = r
	return errors.Join(errs...)
}

func laneDirectory(path string, project, create bool) (*os.Root, error) {
	var parent *os.Root
	mkdir := os.Mkdir
	if project {
		state := filepath.Dir(path)
		if create {
			if err := os.Mkdir(state, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		}
		var err error
		parent, err = ownedDir(nil, state, true)
		if err != nil {
			return nil, err
		}
		defer parent.Close()
		path, mkdir = "lanes", parent.Mkdir
	}
	if create {
		if !project {
			// The default share sits a few folders below HOME (#1713).
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return nil, err
			}
		}
		if err := mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return ownedDir(parent, path, project)
}

// The watcher and other processes use the same directory lock. Wait for
// simultaneous publications, but never let a wedged display stall a stage.
func (t *laneTarget) lock(create bool, project bool) (*os.Root, *os.File, error) {
	root, err := laneDirectory(t.path, project, create)
	if err != nil {
		return nil, nil, err
	}
	lock, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	until := time.Now().Add(250 * time.Millisecond)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return root, lock, nil
		}
		if (err != syscall.EINTR && err != syscall.EWOULDBLOCK) || time.Now().After(until) {
			lock.Close()
			root.Close()
			return nil, nil, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (t *laneTarget) write(name string, r laneRecord, data []byte, first bool) error {
	if t.path == "" || !first && t.owned == nil {
		return nil
	}
	project := projectFile.MatchString(name)
	root, lock, err := t.lock(first, project)
	if err != nil {
		return err
	}
	defer root.Close()
	defer lock.Close()
	if first {
		prune(root, name, project)
	}
	before, err := root.Lstat(name)
	if err == nil {
		previous, err := readLane(root, name, r.Repo)
		if err != nil || previous.Worktree != r.Worktree || previous.Repo != r.Repo {
			return os.ErrExist
		}
		if first {
			if !errors.Is(syscall.Kill(previous.PID, 0), syscall.ESRCH) {
				return os.ErrExist
			}
		} else if !os.SameFile(before, t.owned) || previous != t.record {
			return os.ErrExist
		}
	} else if !first || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := t.replace(root, name, data, project, before)
	if err != nil {
		return err
	}
	t.owned, t.record = info, r.base()
	if first {
		// The slot is now ours: a sidecar left in it belongs to its dead holder.
		if err := root.Remove(launchName(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// replace atomically puts data at name: a private tmp file, the pinned folder
// checked just before the rename. before is what name was, nil when absent.
func (t *laneTarget) replace(root *os.Root, name string, data []byte, project bool, before os.FileInfo) (os.FileInfo, error) {
	tmp := "." + name + "." + token()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if tmp != "" {
			root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	info, statErr := f.Stat()
	if err := errors.Join(err, statErr, f.Close()); err != nil {
		return nil, err
	}
	// Go 1.24 has no Root.Rename. Check that the private directory still
	// names the pinned directory immediately before the atomic replacement.
	pinned, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if current, err := os.Lstat(t.path); err != nil || !os.SameFile(pinned, current) || !laneDirMode(current, project) || !sameUser(current) {
		return nil, os.ErrPermission
	}
	if current, err := root.Lstat(name); before == nil && !errors.Is(err, os.ErrNotExist) || before != nil && (err != nil || !os.SameFile(before, current)) {
		return nil, os.ErrExist
	}
	if err := os.Rename(filepath.Join(t.path, tmp), filepath.Join(t.path, name)); err != nil {
		return nil, err
	}
	tmp = ""
	return info, nil
}

// writeLaunch records the provider and model beside the lane file base, under
// the same lock. Only the writer that published base, and still holds it, may.
func (t *laneTarget) writeLaunch(base string, r laneRecord) error {
	if t.path == "" || t.owned == nil {
		return nil
	}
	project := projectFile.MatchString(base)
	root, lock, err := t.lock(false, project)
	if err != nil {
		return err
	}
	defer root.Close()
	defer lock.Close()
	if current, err := root.Lstat(base); err != nil || !os.SameFile(current, t.owned) {
		return os.ErrExist
	}
	name := launchName(base)
	before, err := root.Lstat(name)
	if err != nil {
		before = nil
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if r.Provider == "" && r.Model == "" {
		if before == nil {
			return nil
		}
		return root.Remove(name)
	}
	data, err := json.Marshal(launchRecord{Repo: r.Repo, Worktree: r.Worktree, Issue: r.Issue, PID: r.PID, StageStart: r.StageStart, Provider: r.Provider, Model: r.Model})
	if err != nil || len(data) > fleetFileLimit {
		return os.ErrInvalid
	}
	_, err = t.replace(root, name, data, project, before)
	return err
}

// prune removes, under the folder lock, the records of drivers that no longer
// exist (#1713): a crashed or killed run never clears its own. Only a
// well-formed record whose process is gone is removed; a live process, one
// that is not ours to signal, or a file that does not parse is left to the
// readers, which already skip it. keep is the caller's own file.
func prune(root *os.Root, keep string, project bool) {
	names, err := fleetNames(root)
	if err != nil {
		return
	}
	pattern := laneFile
	if project {
		pattern = projectFile
	}
	for _, name := range names {
		if name == keep || !pattern.MatchString(name) {
			continue
		}
		r, err := readLane(root, name, "")
		if err != nil || !errors.Is(syscall.Kill(r.PID, 0), syscall.ESRCH) {
			continue
		}
		before, err := root.Lstat(name)
		if err != nil {
			continue
		}
		if again, err := readLane(root, name, ""); err != nil || again != r {
			continue
		}
		if current, err := root.Lstat(name); err == nil && os.SameFile(before, current) {
			_ = root.Remove(name)
		}
	}
	// A sidecar whose lane file is gone is an orphan: its writer died, or an
	// older client pruned the lane file. keep's own slot is claimed by the caller.
	for _, name := range names {
		if !launchFile.MatchString(name) || baseName(name) == keep || !pattern.MatchString(baseName(name)) {
			continue
		}
		if _, err := root.Lstat(baseName(name)); errors.Is(err, os.ErrNotExist) {
			_ = root.Remove(name)
		}
	}
}

// ClearFleet removes only the files this writer successfully published.
func (w *FleetWriter) ClearFleet(worktree string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.last
	if r.PID != os.Getpid() || r.Worktree != worktree {
		return nil
	}
	return errors.Join(w.project.clear(projectFilename(worktree)), w.shared.clear(laneFilename(r.PID)))
}

func (t *laneTarget) clear(name string) error {
	if t.owned == nil {
		return nil
	}
	root, lock, err := t.lock(false, projectFile.MatchString(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	defer lock.Close()
	r, err := readLane(root, name, t.record.Repo)
	if errors.Is(err, os.ErrNotExist) || err == nil && r != t.record {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := root.Lstat(name)
	if err != nil || !os.SameFile(current, t.owned) {
		return err
	}
	// The lane file is verified ours, so the sidecar slot beside it is too.
	if err := root.Remove(launchName(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.Remove(name); err != nil {
		return err
	}
	t.owned = nil
	return nil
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
	pid, issue     int
	repo, worktree string
}

// A live PID can have been reused. Only an explicitly configured home's
// visible, unfinished driver with a held lifetime lock can extend six hours.
func drivenRuns(ctx context.Context, home string) map[runIdentity]int64 {
	if home == "" {
		return nil
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || !sameUser(info) || info.Mode().Perm()&0022 != 0 {
		return nil
	}
	base, err := ownedDir(nil, filepath.Join(home, "run-control"), false)
	if err != nil {
		return nil
	}
	defer base.Close()
	active, err := ownedDir(base, "active", false)
	if err != nil {
		return nil
	}
	names, err := fleetNames(active)
	active.Close()
	if err != nil {
		return nil
	}
	if data, err := ownedBytes(base, "recent", false); err == nil {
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
	folder, err := ownedDir(base, name, false)
	if err != nil {
		return key, 0, false
	}
	defer folder.Close()
	var id, owner string
	var visible, detached bool
	var started int64
	var watcher int
	missing := map[string]any{
		"id": &id, "slug": &key.repo, "pid": &key.pid, "issue": &key.issue, "visible": &visible,
		"worktree": &key.worktree, "owner": &owner, "started": &started, "detached": &detached, "watcher": &watcher,
	}
	data, err := ownedBytes(folder, "info", false)
	if err != nil || !decodeFields(data, missing) || id != name || !visible || key.pid <= 1 || key.pid >= 1<<31 || started <= 0 {
		return key, 0, false
	}
	delete(missing, "watcher")
	if len(missing) != 0 {
		return key, 0, false
	}
	if stage, err := ownedBytes(folder, "stage", false); err == nil {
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
	if result, err := ownedBytes(folder, "result", false); (err != nil && !errors.Is(err, os.ErrNotExist)) || len(bytes.TrimSpace(result)) != 0 {
		return key, 0, false
	}
	lock, _, err := ownedFile(folder, "live", false)
	if err != nil {
		return key, 0, false
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	return key, started / 1e9, err == syscall.EWOULDBLOCK
}

type fleetSource struct {
	state, project, shared, home string
}

type checkout struct{ repo, worktree string }

func (s fleetSource) scan(ctx context.Context, now time.Time, newest map[checkout]laneRecord, runs func() map[runIdentity]int64, local bool) {
	path, pattern, project := s.shared, laneFile, ""
	if local {
		if s.state == "" {
			return
		}
		path, pattern, project = filepath.Join(s.state, "lanes"), projectFile, s.project
	}
	if path == "" {
		return
	}
	root, err := laneDirectory(path, local, false)
	if err != nil {
		return
	}
	defer root.Close()
	names, err := fleetNames(root)
	if err != nil {
		return
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if !pattern.MatchString(name) {
			continue
		}
		r, err := readLane(root, name, project)
		if err != nil || r.StartedAt.After(now) {
			continue
		}
		if err := syscall.Kill(r.PID, 0); err != nil && err != syscall.EPERM {
			continue
		}
		if now.Sub(r.StartedAt) > fleetStale {
			started, found := runs()[runIdentity{r.PID, r.Issue, r.Repo, r.Worktree}]
			if !found || started > r.StartedAt.Unix() {
				continue
			}
		}
		key := checkout{r.Repo, r.Worktree}
		if old, found := newest[key]; found && (r.Timestamp < old.Timestamp || r.Timestamp == old.Timestamp && r.PID <= old.PID) {
			continue
		}
		newest[key] = withLaunch(root, name, r)
	}
}

func (s fleetSource) records(ctx context.Context, now time.Time) []laneRecord {
	newest := make(map[checkout]laneRecord)
	runs := sync.OnceValue(func() map[runIdentity]int64 { return drivenRuns(ctx, s.home) })
	s.scan(ctx, now, newest, runs, true)
	s.scan(ctx, now, newest, runs, false)
	keys := make([]checkout, 0, len(newest))
	for key := range newest {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b checkout) int {
		return cmp.Or(strings.Compare(a.repo, b.repo), strings.Compare(a.worktree, b.worktree))
	})
	records := make([]laneRecord, len(keys))
	for i, key := range keys {
		records[i] = newest[key]
	}
	return records
}

func (s fleetSource) snapshot(ctx context.Context, now time.Time) []fleetRow {
	records := s.records(ctx, now)
	rows := make([]fleetRow, len(records))
	for i, r := range records {
		rows[i] = fleetRow{Repo: r.Repo, Issue: r.Issue, PR: r.PR, Stage: r.Stage,
			Runner: r.Runner, Profile: r.Profile, StartedAt: r.StageStart, UpdatedAt: r.Timestamp}
	}
	return rows
}

// One poller per dashboard, only while in use. Slow streams hold at most the
// latest snapshot and never delay the poller or other subscribers.
type fleetFeed struct {
	source  fleetSource
	mu      sync.Mutex
	clients map[chan []byte]bool // true for a remote stream
	current map[bool][]byte      // the latest frame of either kind
	stop    context.CancelFunc
}

// Bind once at server initialization. Never rediscover a checkout, home or
// share from a subscriber, record, or a later process environment change.
func (f *fleetFeed) configure(dir string, vars map[string]string, project string) {
	shared := FleetDir(func(name string) (string, bool) { value, set := vars[name]; return value, set })
	f.source = fleetSource{project: project, shared: shared, home: fleetPath(vars["TALOS_HOME"])}
	if vars["TALOS_HOME"] == "" {
		if home := fleetPath(vars["HOME"]); home != "" {
			f.source.home = filepath.Join(home, ".talos")
		}
	}
	if common, err := events.CommonDir(dir); err == nil {
		f.source.state = filepath.Join(common, "talos")
	}
}

func (f *fleetFeed) subscribe() (<-chan []byte, func()) { return f.join(false) }

// join subscribes a stream. A remote one gets rows without runner and profile,
// and no frame when nothing else changed.
func (f *fleetFeed) join(remote bool) (<-chan []byte, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.clients) >= events.MaxSubscribers {
		return nil, nil
	}
	if f.clients == nil {
		f.clients = make(map[chan []byte]bool)
		f.current = make(map[bool][]byte)
		ctx, stop := context.WithCancel(context.Background())
		f.stop = stop
		if f.source.shared != "" || f.source.state != "" {
			go f.poll(ctx)
		} else {
			none := []byte("event: fleet\ndata: []\n\n")
			f.current[false], f.current[true] = none, none
		}
	}
	ch := make(chan []byte, 1)
	f.clients[ch] = remote
	if frame := f.current[remote]; frame != nil {
		ch <- frame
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

func (f *fleetFeed) poll(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	previous := make(map[bool][]fleetRow)
	for ctx.Err() == nil {
		rows := f.source.snapshot(ctx, time.Now())
		for _, remote := range []bool{false, true} {
			if remote {
				for i := range rows {
					rows[i].Runner, rows[i].Profile = "", ""
				}
			}
			if sent, ok := previous[remote]; ok && slices.Equal(sent, rows) {
				continue
			}
			var frame bytes.Buffer
			frame.WriteString("event: fleet\ndata: ")
			if err := json.NewEncoder(&frame).Encode(rows); err != nil {
				return
			}
			frame.WriteByte('\n')
			f.mu.Lock()
			if ctx.Err() == nil {
				f.current[remote] = frame.Bytes()
				for ch, away := range f.clients {
					if away != remote {
						continue
					}
					select {
					case <-ch:
					default:
					}
					ch <- frame.Bytes()
				}
			}
			f.mu.Unlock()
			previous[remote] = slices.Clone(rows)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
