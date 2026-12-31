package install

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

// ── the write guard ─────────────────────────────────────────────────────────

// writeGuard sees every write, rename and removal a global install makes:
// publish, removeFile and the directories parentDir and sharedDir create call
// it first. During an upgrade it saves each path into the rollback backup
// before the path changes; at any other time it only counts the changes, so a
// second install can say that it changed nothing.
type writeGuard struct {
	backup      func(path string) error // nil: count only
	oracleStage string                  // private to the journaled upgrade
	paused      bool
	written     []string
}

// guard is the guard of the install that is running, nil outside one. An
// install is one sequential call; nothing in the package runs two at once.
var guard *writeGuard

func (g *writeGuard) save(path string) error {
	if g == nil || g.paused || g.backup == nil {
		return nil
	}
	return g.backup(path)
}

func (g *writeGuard) changed(path string) {
	if g != nil && !g.paused {
		g.written = append(g.written, path)
	}
}

// pause stops the guard for scratch files that are removed before the install
// ends, such as the stage of the Oracles tree. The result resumes it.
func (g *writeGuard) pause() func() {
	if g == nil {
		return func() {}
	}
	was := g.paused
	g.paused = true
	return func() { g.paused = was }
}

func withGuard(g *writeGuard) func() {
	prev := guard
	guard = g
	return func() { guard = prev }
}

// ── the backup ──────────────────────────────────────────────────────────────

const (
	backupsDir   = "backups"
	manifestName = "manifest.jsonl"
	blobsDir     = "blobs"
)

// backupEntry is one line of a backup's manifest: the state of one path
// before the upgrade changed it. Kind is file, dir, link or absent.
type backupEntry struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Mode   uint32 `json:"mode,omitempty"` // permission bits of a file or directory
	SHA256 string `json:"sha256,omitempty"`
	Target string `json:"target,omitempty"` // of a link, never followed
}

// backupStore is one inactive backup under TalosHome/backups. Its files are
// kept as blobs/<sha256>, mode 0600, and the directories are 0700, so nothing
// in it can be run in place or found as a program, skill or service. The
// manifest is appended and synced before the path it names is changed: after
// an interruption, every path that changed has its entry.
type backupStore struct {
	dir                            string
	userHome, talosHome, claudeDir string
	seen                           map[string]bool
	entries                        []backupEntry
	log                            *os.File
}

// protectedPaths are what an upgrade never writes: credentials, settings,
// history, run state and unfinished work. Native Talos reads all of them under
// the names v0.29.0 used, so nothing has to be copied under another name. The
// v0.29.0 scripts are not among them: the service step removes the ones whose
// bytes match what v0.29.0 shipped (and only when nothing still calls them),
// after saving each here, so a rollback puts them back.
func (b *backupStore) protectedPaths() []string {
	t, c, u := b.talosHome, b.claudeDir, b.userHome
	return []string{
		filepath.Join(t, "run-control"), filepath.Join(t, "admission"),
		filepath.Join(t, "maps"), filepath.Join(t, "access"), filepath.Join(t, "logs"), filepath.Join(t, "quality"),
		filepath.Join(t, "talos.pipeline.json"), filepath.Join(t, "talos.pipeline.yml"), filepath.Join(t, "talos.pipeline.yaml"),
		filepath.Join(t, ".install-manifest"), filepath.Join(t, journalName),
		filepath.Join(c, ".credentials.json"), filepath.Join(c, "history.jsonl"), filepath.Join(c, "projects"),
		filepath.Join(c, "todos"), filepath.Join(u, ".ssh"), filepath.Join(u, ".gnupg"), filepath.Join(u, ".netrc"),
		filepath.Join(u, ".git-credentials"), filepath.Join(u, ".config", "gh"),
	}
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// newBackup creates TalosHome/backups/<name> for an upgrade or a rollback.
func newBackup(env UpgradeEnv, name string) (*backupStore, error) {
	root := filepath.Join(env.TalosHome, backupsDir)
	if err := privateDir(root); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, fmt.Errorf("could not create the backup %s: %w", dir, err)
	}
	if err := os.Mkdir(filepath.Join(dir, blobsDir), 0700); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, manifestName), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		log.Close()
		return nil, err
	}
	return &backupStore{dir: dir, userHome: env.UserHome, talosHome: env.TalosHome, claudeDir: env.ClaudeDir, seen: map[string]bool{}, log: log}, nil
}

// openBackup continues the backup of an interrupted upgrade.
func openBackup(env UpgradeEnv, dir string) (*backupStore, error) {
	entries, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, manifestName), os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	b := &backupStore{dir: dir, userHome: env.UserHome, talosHome: env.TalosHome, claudeDir: env.ClaudeDir, seen: map[string]bool{}, entries: entries, log: log}
	for _, e := range entries {
		b.seen[e.Path] = true
	}
	return b, nil
}

func (b *backupStore) close() {
	if b != nil && b.log != nil {
		b.log.Close()
		b.log = nil
	}
}

// privateDir makes or accepts a real directory of this user, mode 0700.
func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s is not a directory of yours", dir)
	}
	if st.Mode().Perm() != 0700 {
		return os.Chmod(dir, 0700)
	}
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// checkAncestors refuses a path with a symbolic link above it: a backup or a
// restore must never read or write through one into another tree. The OS
// aliases /tmp and /var on Darwin are the only links allowed, as in parentDir.
func checkAncestors(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%q is not an absolute, clean path", path)
	}
	for dir := filepath.Dir(path); dir != "/"; dir = filepath.Dir(dir) {
		st, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			if runtime.GOOS == "darwin" && (dir == "/tmp" || dir == "/var") {
				continue
			}
			return fmt.Errorf("%s is a symbolic link; nothing is saved or restored through it", dir)
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
	}
	return nil
}

// save is UpgradeEnv.Backup: it records path's current state, and the absence
// of every missing directory above it, once. A directory is saved with
// everything under it; a link is saved as a link.
func (b *backupStore) save(path string) error {
	return b.savePath(path, true)
}

// A rollback snapshot already has a manifest naming every affected path.
// Save directories shallowly there: a created parent such as ~/.claude may
// now hold credentials or other files that rollback must never touch.
func (b *backupStore) savePath(path string, recursive bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("backup: %q is not an absolute, clean path", path)
	}
	if !within(path, b.userHome) && !within(path, b.talosHome) {
		return fmt.Errorf("backup: %s is outside %s; nothing was changed there", path, b.userHome)
	}
	if within(path, filepath.Join(b.talosHome, backupsDir)) {
		return fmt.Errorf("backup: %s is inside the backups themselves", path)
	}
	if err := checkAncestors(path); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	st, err := os.Lstat(path)
	for _, p := range b.protectedPaths() {
		if within(path, p) || err == nil && (recursive || !st.IsDir()) && within(p, path) {
			return fmt.Errorf("backup: %s holds credentials, settings, history or run state, which an upgrade never changes", path)
		}
	}
	if b.seen[path] {
		return nil
	}
	var missing []string
	for dir := filepath.Dir(path); dir != "/" && !b.seen[dir]; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		missing = append(missing, dir)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := b.add(backupEntry{Path: missing[i], Kind: "absent"}); err != nil {
			return err
		}
	}
	return b.record(path, st, err, recursive)
}

func (b *backupStore) record(path string, st fs.FileInfo, err error, recursive bool) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return b.add(backupEntry{Path: path, Kind: "absent"})
	case err != nil:
		return fmt.Errorf("backup: %w", err)
	case st.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		return b.add(backupEntry{Path: path, Kind: "link", Target: target})
	case st.IsDir():
		if err := b.add(backupEntry{Path: path, Kind: "dir", Mode: uint32(st.Mode().Perm())}); err != nil {
			return err
		}
		if !recursive {
			return nil
		}
		names, err := readNames(path)
		if err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		for _, name := range names {
			child := filepath.Join(path, name)
			if b.seen[child] {
				continue
			}
			info, err := os.Lstat(child)
			if err := b.record(child, info, err, true); err != nil {
				return err
			}
		}
		return nil
	case st.Mode().IsRegular():
		sum, err := b.blob(path)
		if err != nil {
			return fmt.Errorf("backup: %s: %w", path, err)
		}
		return b.add(backupEntry{Path: path, Kind: "file", Mode: uint32(st.Mode().Perm()), SHA256: sum})
	default:
		return fmt.Errorf("backup: %s is not a file, directory or link; nothing was changed there", path)
	}
}

func readNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	sort.Strings(names)
	return names, err
}

// blob copies a file into blobs/<sha256>, never through a link.
func (b *backupStore) blob(path string) (string, error) {
	src, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Join(b.dir, blobsDir), ".blob-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), src)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return sum, os.Rename(tmp.Name(), filepath.Join(b.dir, blobsDir, sum))
}

func (b *backupStore) add(e backupEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := b.log.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("backup: could not write the manifest: %w", err)
	}
	if err := b.log.Sync(); err != nil {
		return fmt.Errorf("backup: could not write the manifest: %w", err)
	}
	b.seen[e.Path] = true
	b.entries = append(b.entries, e)
	return nil
}

// readManifest reads every complete entry. A last line without its newline is
// an append the interruption cut short: the path it names was not changed yet.
func readManifest(dir string) ([]backupEntry, error) {
	f, err := os.OpenFile(filepath.Join(dir, manifestName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("the backup manifest in %s cannot be read: %w", dir, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if i := bytes.LastIndexByte(data, '\n'); i < len(data)-1 {
		data = data[:i+1]
	}
	var entries []backupEntry
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e backupEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || !filepath.IsAbs(e.Path) || filepath.Clean(e.Path) != e.Path {
			return nil, fmt.Errorf("the backup manifest in %s is damaged", dir)
		}
		switch e.Kind {
		case "absent", "dir", "link":
		case "file":
			if len(e.SHA256) != 64 || strings.Trim(e.SHA256, "0123456789abcdef") != "" {
				return nil, fmt.Errorf("the backup manifest in %s is damaged", dir)
			}
		default:
			return nil, fmt.Errorf("the backup manifest in %s is damaged", dir)
		}
		entries = append(entries, e)
	}
	return entries, sc.Err()
}

// ── the restore ─────────────────────────────────────────────────────────────

// restoreBackup puts every path of the backup in dir back as it was, byte for
// byte. Every blob and every path is checked before the first change. It can
// be run again after an interruption: each step puts one saved state in place.
// A directory that was absent and is not empty now is kept and reported, never
// removed with what is in it.
func restoreBackup(dir string) (kept []string, err error) {
	return restoreChain([]string{dir})
}

type restorePath struct {
	backupEntry
	dir         string      // backup holding this entry
	currentMode fs.FileMode // for undoing temporary directory permissions
	leaf        bool        // currently a file or link
	hidden      bool        // currently absent beneath a file
	early       bool        // must be removed before restoring a file above it
}

// The oldest entry for each path wins. Plan both the snapshot and the
// restore against that same set of paths, including across finishing runs.
func planRestore(chain []string, verifyBlobs bool) ([]restorePath, error) {
	var paths []restorePath
	index := map[string]int{}
	for i := len(chain) - 1; i >= 0; i-- {
		dir := chain[i]
		entries, err := readManifest(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if verifyBlobs && e.Kind == "file" {
				if err := checkBlob(filepath.Join(dir, blobsDir, e.SHA256), e.SHA256); err != nil {
					return nil, fmt.Errorf("the backup in %s is damaged (%s: %v)", dir, e.Path, err)
				}
			}
			if _, seen := index[e.Path]; !seen {
				index[e.Path] = len(paths)
				paths = append(paths, restorePath{backupEntry: e, dir: dir})
			}
		}
	}
	// Parents first, even when a step saved files before their directory.
	sort.SliceStable(paths, func(i, j int) bool {
		return strings.Count(paths[i].Path, string(filepath.Separator)) < strings.Count(paths[j].Path, string(filepath.Separator))
	})
	for i := range paths {
		index[paths[i].Path] = i
	}
	for i := range paths {
		e := &paths[i]
		for dir := filepath.Dir(e.Path); dir != "/"; dir = filepath.Dir(dir) {
			j, ok := index[dir]
			if !ok {
				continue
			}
			parent := &paths[j]
			if parent.Kind == "file" || parent.Kind == "link" {
				if e.Kind != "absent" {
					return nil, fmt.Errorf("cannot restore %s beneath the saved file %s", e.Path, dir)
				}
				e.early = true
			}
			if parent.leaf {
				e.hidden = true
			}
		}
		if e.hidden {
			continue // never look through a file or link, including on a retry
		}
		if err := checkAncestors(e.Path); err != nil {
			return nil, err
		}
		st, err := os.Lstat(e.Path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		e.currentMode = st.Mode()
		if e.Kind == "dir" && st.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("cannot restore directory %s over a symbolic link", e.Path)
		}
		e.leaf = st.Mode().IsRegular() || st.Mode()&fs.ModeSymlink != 0
		if st.IsDir() && (e.Kind == "file" || e.Kind == "link") {
			// Replacing this directory requires every descendant to go.
			// Refuse before deleting even a managed file if a user added
			// anything else. WalkDir does not follow links.
			err := filepath.WalkDir(e.Path, func(path string, _ fs.DirEntry, err error) error {
				if err != nil || path == e.Path {
					return err
				}
				if j, ok := index[path]; !ok || paths[j].Kind != "absent" {
					return fmt.Errorf("cannot restore %s without removing unrelated path %s", e.Path, path)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	return paths, nil
}

func (b *backupStore) saveRollback(e restorePath) error {
	if e.hidden {
		// The snapshot must also undo the children a restored directory
		// will contain, even though it is a regular file right now.
		return b.add(backupEntry{Path: e.Path, Kind: "absent"})
	}
	return b.savePath(e.Path, false)
}

func restoreChain(chain []string) (kept []string, err error) {
	paths, err := planRestore(chain, true)
	if err != nil {
		return nil, fmt.Errorf("%w; nothing was restored", err)
	}
	// Keep directories writable until their contents have been restored.
	// On a failure, undo temporary permissions even if another chmod fails.
	var prepared []restorePath
	defer func() {
		failed := err != nil
		for i := len(prepared) - 1; i >= 0; i-- {
			e := &prepared[i]
			if e.Kind != "dir" {
				continue
			}
			mode := fs.FileMode(e.Mode)
			if failed && e.currentMode.IsDir() {
				mode = e.currentMode.Perm()
			}
			if chmodErr := os.Chmod(e.Path, mode); chmodErr != nil {
				err = errors.Join(err, chmodErr)
			}
		}
	}()
	for i, e := range paths {
		if e.Kind != "dir" {
			continue
		}
		if err := checkAncestors(e.Path); err != nil {
			return kept, err
		}
		if err := putBack(e.dir, e.backupEntry); err != nil {
			return kept, fmt.Errorf("could not restore %s: %w", e.Path, err)
		}
		prepared = paths[:i+1]
	}
	// A finishing upgrade may have populated a directory where the first
	// backup had a file. Remove only its recorded additions, deepest first.
	remove := func(early bool) error {
		for i := len(paths) - 1; i >= 0; i-- {
			e := &paths[i]
			if e.Kind != "absent" || e.early != early || e.hidden {
				continue
			}
			if err := checkAncestors(e.Path); err != nil {
				return err
			}
			if err := os.Remove(e.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				if !early && (errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist)) {
					kept = append(kept, e.Path)
					continue
				}
				return fmt.Errorf("could not remove %s: %w", e.Path, err)
			}
		}
		return nil
	}
	if err := remove(true); err != nil {
		return kept, err
	}
	for _, e := range paths {
		if e.Kind != "file" && e.Kind != "link" {
			continue
		}
		if err := checkAncestors(e.Path); err != nil {
			return kept, err
		}
		if err := putBack(e.dir, e.backupEntry); err != nil {
			return kept, fmt.Errorf("could not restore %s: %w", e.Path, err)
		}
	}
	err = remove(false)
	return kept, err
}

func checkBlob(path, sum string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("checksum mismatch")
	}
	return nil
}

// putBack writes one saved path in place by an atomic rename. Whatever is
// there now has been saved in the snapshot, or was written by the upgrade.
func putBack(dir string, e backupEntry) error {
	st, err := os.Lstat(e.Path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if e.Kind == "dir" {
		if exists && st.IsDir() {
			return os.Chmod(e.Path, 0700)
		}
		if exists {
			if err := os.Remove(e.Path); err != nil {
				return err
			}
		}
		return os.Mkdir(e.Path, 0700)
	}
	if exists && st.IsDir() {
		// A file or link cannot replace a directory by rename; only an empty
		// one is removed.
		if err := os.Remove(e.Path); err != nil {
			return fmt.Errorf("a directory that is not empty is in its place: %w", err)
		}
	}
	parent := filepath.Dir(e.Path)
	if e.Kind == "link" {
		tmp := filepath.Join(parent, fmt.Sprintf(".talos-restore-%d", os.Getpid()))
		_ = os.Remove(tmp)
		if err := os.Symlink(e.Target, tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, e.Path); err != nil {
			os.Remove(tmp)
			return err
		}
		return nil
	}
	src, err := os.OpenFile(filepath.Join(dir, blobsDir, e.SHA256), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(parent, ".talos-restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, src)
	if err == nil {
		err = tmp.Chmod(fs.FileMode(e.Mode))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), e.Path)
}
