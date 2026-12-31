package install

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// An upgrade moves a v0.29.0 shell install to the native program as one
// transaction: refuse while work is in progress, save an inactive rollback
// backup, stage, migrate services, switch by rename, commit. The journal in
// TalosHome records each step as it ends, so an interruption anywhere is
// found by the next install, which completes or restores it. docs/upgrade.md
// is the user's description of the same.

// ── what the home holds ─────────────────────────────────────────────────────

type homeState int

const (
	homeFresh       homeState = iota // nothing Talos installed
	homeShell                        // the v0.29.0 shell installer's scripts and manifest
	homeNative                       // a native program, with or without shell scripts beside it
	homeInterrupted                  // an upgrade or rollback stopped before it ended
)

func (s homeState) String() string {
	return [...]string{"no Talos install", "a v0.29.0 shell install", "a native Talos install", "an interrupted upgrade"}[s]
}

// The first lines of scripts/talos.sh as v0.29.0 ships it.
const shellEntryHeader = "#!/usr/bin/env bash\n# talos.sh -- the orchestrator's one entry point."

// detectHome tells the states apart by what the files hold, never by a name
// alone. A state that is none of them is an error that names what was found;
// the caller changes nothing.
func detectHome(home string) (homeState, error) {
	st, err := os.Lstat(home)
	if errors.Is(err, fs.ErrNotExist) {
		return homeFresh, nil
	}
	if err != nil {
		return 0, fmt.Errorf("the Talos home %s cannot be read: %w", home, err)
	}
	if !st.IsDir() {
		return 0, fmt.Errorf("the Talos home %s is not a directory", home)
	}
	if _, err := os.Lstat(filepath.Join(home, journalName)); err == nil {
		return homeInterrupted, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("the upgrade journal in %s cannot be read: %w", home, err)
	}
	entry, err := startsWith(filepath.Join(home, "scripts", "talos.sh"), shellEntryHeader)
	if err != nil {
		return 0, err
	}
	listed, err := manifestLists(filepath.Join(home, ".install-manifest"), "scripts/talos.sh")
	if err != nil {
		return 0, err
	}
	program := filepath.Join(home, "bin", "talos")
	if st, err := os.Lstat(program); err == nil {
		if err := checkInstalledProgram(program, st, entry || listed); err != nil {
			return 0, err
		}
		return homeNative, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("%s cannot be read: %w", program, err)
	}
	// The entry point decides: v0.29.0 treats a manifest it could not write
	// as a notice, so a real shell install can lack one. A manifest that lists
	// an entry point that is not there is a damaged install.
	switch {
	case entry:
		return homeShell, nil
	case listed:
		return 0, fmt.Errorf("%s holds part of a shell install (.install-manifest lists scripts/talos.sh, which is missing or not the v0.29.0 entry point); run the v0.29.0 installer to repair it first", home)
	}
	if _, err := os.Lstat(filepath.Join(home, "scripts")); err == nil {
		return 0, fmt.Errorf("%s has a scripts directory without the v0.29.0 entry point scripts/talos.sh; it is not an install this version knows how to upgrade", home)
	}
	if isRegular(filepath.Join(home, ".native-manifest.json")) {
		return homeNative, nil // an earlier native install that lost its program
	}
	return homeFresh, nil
}

// Ownership is required even for an identical native build: a finishing
// upgrade can switch it by rename without needing to call keepPrevious.
func checkInstalledProgram(program string, st os.FileInfo, shell bool) error {
	if !ownRegular(st) {
		return fmt.Errorf("%s is not a regular file of yours; it was left as it is", program)
	}
	native, err := nativeProgram(program)
	if err != nil {
		return fmt.Errorf("%s cannot be read: %w", program, err)
	}
	// Without a shell install, a native update keeps another program
	// of the user's own as talos.previous.
	if !native && shell {
		return fmt.Errorf("%s is not a native Talos program, and v0.29.0 never wrote one there, yet a v0.29.0 install is beside it; it was left as it is", program)
	}
	return nil
}

// startsWith reads a regular file, never a link, and compares its first bytes.
func startsWith(path, prefix string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", path)
	}
	buf := make([]byte, len(prefix))
	n, _ := io.ReadFull(f, buf)
	return string(buf[:n]) == prefix, nil
}

func manifestLists(path, entry string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 16<<20))
	for sc.Scan() {
		if strings.TrimRight(sc.Text(), "\r") == entry {
			return true, nil
		}
	}
	return false, sc.Err()
}

// nativeProgram is an executable of this module: an ELF or Mach-O file whose
// bytes name github.com/benmarte/talos. A script, a link or another program
// at bin/talos is not.
func nativeProgram(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false, err
	}
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil {
		return false, nil
	}
	switch string(magic) {
	case "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
	default:
		return false, nil
	}
	const mark = "github.com/benmarte/talos"
	buf := make([]byte, 1<<20)
	var tail []byte
	r := io.LimitReader(f, 1<<30)
	for {
		n, err := r.Read(buf)
		chunk := append(tail, buf[:n]...)
		if bytes.Contains(chunk, []byte(mark)) {
			return true, nil
		}
		if len(chunk) >= len(mark) {
			tail = append([]byte(nil), chunk[len(chunk)-len(mark)+1:]...)
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// ── the journal ─────────────────────────────────────────────────────────────

const journalName = ".upgrade-journal"

const (
	stepBegin     = "begin"
	stepBackedUp  = "backed-up"
	stepStaged    = "staged"
	stepApplied   = "applied"
	stepServices  = "services"
	stepSwitched  = "switched"
	stepCommitted = "committed"
	stepRestoring = "restoring"
	stepRestored  = "restored"
	stepReloaded  = "reloaded"
)

var backupNamePattern = regexp.MustCompile(`^(upgrade|rollback)-([0-9]{8}T[0-9]{6}Z)(?:-([0-9]+))?-from-(v0\.29\.0|native)$`)

// journalLine is one step. The first line names the transaction: an upgrade
// and its backup, or a rollback, the backup it restores and the snapshot of
// what was there before it.
type journalLine struct {
	Step     string `json:"step"`
	Kind     string `json:"kind,omitempty"`
	Backup   string `json:"backup,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
	Loaded   string `json:"loaded,omitempty"` // plist of a job this transaction is about to stop
	Time     string `json:"time,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"` // switched to a different native build
}

type journal struct {
	path       string
	first      journalLine
	last       string
	loaded     map[string]bool
	truncateAt int64 // discard a torn final record before appending again
	refresh    bool
}

func startJournal(home string, first journalLine) (*journal, error) {
	path := filepath.Join(home, journalName)
	first.Step, first.Time = stepBegin, time.Now().UTC().Format(time.RFC3339)
	line, err := json.Marshal(first)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("could not start the upgrade journal %s: %w", path, err)
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncDir(home)
	}
	if err != nil {
		os.Remove(path)
		return nil, fmt.Errorf("could not start the upgrade journal %s: %w", path, err)
	}
	return &journal{path: path, first: first, last: stepBegin}, nil
}

func readJournal(home string) (*journal, error) {
	return readJournalFile(filepath.Join(home, journalName), "")
}

// An active journal may end mid-append. An archived one must be complete
// and belong to its directory; a missing archive was never committed.
func readJournalFile(path, archive string) (*journal, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if archive != "" && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the upgrade journal %s cannot be read: %w", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("the upgrade journal %s cannot be inspected: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("the upgrade journal %s is not a regular file", path)
	}
	damaged := func() (*journal, error) {
		return nil, fmt.Errorf("the upgrade journal %s is damaged", path)
	}
	j := &journal{path: path}
	// Bound each record, not the number of jobs that can be recovered.
	r := bufio.NewReaderSize(f, 16<<10)
	var offset int64
	for {
		raw, err := r.ReadSlice('\n')
		if err == io.EOF && (len(raw) == 0 || archive == "") {
			if len(raw) != 0 {
				j.truncateAt = offset
			}
			break
		}
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("the upgrade journal %s cannot be read: %w", path, err)
		}
		var line journalLine
		if json.Unmarshal(raw, &line) != nil {
			return damaged()
		}
		switch line.Step {
		case stepBegin:
			if offset != 0 {
				return damaged()
			}
		case stepBackedUp, stepStaged, stepApplied, stepServices, stepSwitched, stepCommitted, stepRestoring, stepRestored, stepReloaded:
			if line.Kind != "" || line.Backup != "" || line.Snapshot != "" {
				return damaged()
			}
		default:
			return damaged()
		}
		if offset == 0 {
			j.first = line
		} else if j.first.Step != stepBegin {
			return damaged()
		}
		offset += int64(len(raw))
		if archive == "" {
			j.record(line)
		} else {
			j.last = line.Step
		}
	}
	f0 := j.first
	if archive != "" {
		switch j.last {
		case stepCommitted, stepRestored, stepReloaded:
			// Also accept a standalone terminal record in older backups.
			if f0.Step != stepBegin {
				return j, nil
			}
		default:
			return damaged()
		}
		if f0.Kind != "upgrade" || f0.Backup != archive {
			return damaged()
		}
	}
	ok := f0.Step == stepBegin && backupNamePattern.MatchString(f0.Backup) &&
		(f0.Kind == "upgrade" && strings.HasPrefix(f0.Backup, "upgrade-") && f0.Snapshot == "" ||
			f0.Kind == "rollback" && strings.HasPrefix(f0.Backup, "upgrade-") && strings.HasPrefix(f0.Snapshot, "rollback-") && backupNamePattern.MatchString(f0.Snapshot))
	if !ok {
		return damaged()
	}
	return j, nil
}

func (j *journal) record(line journalLine) {
	if line.Step == stepSwitched {
		j.refresh = line.Refresh
	}
	j.last = line.Step
	if line.Loaded != "" {
		if j.loaded == nil {
			j.loaded = make(map[string]bool)
		}
		j.loaded[line.Loaded] = true
	}
}

func (j *journal) rememberLoaded(path string, loaded bool) (bool, error) {
	if j.loaded[path] {
		return true, nil
	}
	if !loaded {
		return false, nil
	}
	// Keep the current phase: recovery still needs to know whether to
	// restore files or only to finish reloading them.
	return true, j.appendLine(journalLine{Step: j.last, Loaded: path})
}

func (j *journal) add(step string) error {
	return j.appendLine(journalLine{Step: step})
}

func (j *journal) appendLine(entry journalLine) error {
	entry.Time = time.Now().UTC().Format(time.RFC3339)
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("could not write the upgrade journal: %w", err)
	}
	if j.truncateAt != 0 {
		err = f.Truncate(j.truncateAt)
	}
	if err == nil {
		_, err = f.Write(append(line, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("could not write the upgrade journal: %w", err)
	}
	j.truncateAt = 0
	j.record(entry)
	return nil
}

// finish moves the journal into the backup it belongs to, where it stays as
// the record of what happened. Without that directory there is nothing to
// keep it with, and the journal, which only Talos writes, is removed.
func (j *journal) finish(home string) error {
	name := j.first.Backup
	if j.first.Kind == "rollback" {
		name = j.first.Snapshot
	}
	dir := filepath.Join(home, backupsDir, name)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return os.Remove(j.path)
	}
	// The journal identifies the transaction's private staging directory
	// even if the installer died between two Oracles renames.
	if j.first.Kind == "upgrade" {
		if err := removeOracleStage(filepath.Join(dir, oracleStageName)); err != nil {
			return fmt.Errorf("could not clear the Oracles stage: %w; the journal is kept", err)
		}
	}
	if err := os.Rename(j.path, filepath.Join(dir, "journal")); err != nil {
		return fmt.Errorf("could not close the upgrade journal: %w", err)
	}
	return syncDir(home)
}

// ── test seams ──────────────────────────────────────────────────────────────

// upgradeCrash, when set, is asked after each journal step; true stops the
// transaction there as a killed process would, without any cleanup.
var upgradeCrash func(step string) bool

var errCrashed = errors.New("stopped as if killed")

// serviceStep is lane B's migrateServices; tests replace it.
var serviceStep = migrateServices

var upgradeNow = time.Now

// ── the dispatch ────────────────────────────────────────────────────────────

// global serializes installation, rollback and status-line undo.
func (o Options) global(ctx context.Context) error {
	lock, err := o.lockInstallation()
	if err != nil {
		return fmt.Errorf("could not lock the Talos home %s: %w; nothing was changed", o.Home, err)
	}
	defer lock.Close()
	if o.Undo {
		return o.Statuslines(ctx)
	}
	o.installLock = lock
	if o.Rollback {
		return o.rollback(ctx)
	}
	return o.dispatch(ctx)
}

func (o Options) dispatch(ctx context.Context) error {
	for range 2 {
		state, err := detectHome(o.Home)
		if err != nil {
			return fmt.Errorf("%w; nothing was changed", err)
		}
		switch state {
		case homeInterrupted:
			j, err := readJournal(o.Home)
			if err != nil {
				return err
			}
			// The user may be running bin/talos from the interrupted
			// switch. Restoration can unlink it or put an older build
			// at that name before the next upgrade or native update.
			if !o.DryRun && j.first.Kind == "upgrade" {
				o.recoverySource, err = runningProgram()
				if err != nil {
					return fmt.Errorf("could not open the running program before recovery: %w", err)
				}
				defer o.recoverySource.Close()
			}
			// A recovered rollback must not immediately upgrade again.
			if err := o.resume(ctx, j); err != nil || o.DryRun || j.first.Kind == "rollback" {
				return err
			}
		case homeShell:
			return o.upgrade(ctx, false)
		case homeNative:
			if o.leftovers(ctx) {
				return o.upgrade(ctx, true)
			}
			return o.update(ctx, state)
		default:
			return o.update(ctx, state)
		}
	}
	return errors.New("the interrupted upgrade is still in the journal; nothing else was changed")
}

// leftovers is whether a native home still holds v0.29.0 services, skills or
// scripts that the service step can migrate or remove now: an upgrade that
// kept them because something still called the scripts, or because the
// plugin was missing, said to run it again once that was fixed. Only a home
// with a scripts directory is checked, and only with a dry run.
func (o Options) leftovers(ctx context.Context) bool {
	if st, err := os.Lstat(filepath.Join(o.Home, "scripts")); err != nil || !st.IsDir() {
		return false
	}
	report, err := serviceStep(ctx, o.upgradeEnv(nil, true))
	if err != nil {
		return false
	}
	work := len(report.Migrated)
	for _, path := range report.Removed {
		// An empty directory is harmless and the real run keeps it when it
		// cannot be backed up: it alone must not start another upgrade.
		if names, err := os.ReadDir(path); err != nil || len(names) > 0 {
			work++
		}
	}
	return work > 0
}

// finishing is whether the backup named belongs to a run that finished an
// earlier upgrade: it holds the native home as that upgrade left it, and the
// v0.29.0 install is in the upgrade backups before it.
func finishing(backup string) bool { return strings.HasSuffix(backup, "-from-native") }

// update installs a fresh home or updates a native one, as before the
// upgrade existed; talos.previous keeps the program it replaces.
func (o Options) update(ctx context.Context, state homeState) error {
	if o.DryRun {
		if o.NoOverwrite && state == homeNative && isRegular(o.Executable) {
			fmt.Fprintf(o.Out, "Dry run: --no-overwrite would keep %s and install missing playbooks. Nothing was written.\n", o.Executable)
			return nil
		}
		fmt.Fprintf(o.Out, "Dry run: %s has %s. install --global would publish %s and its playbooks, as described in docs/upgrade.md. Nothing was written.\n", o.Home, state, o.Executable)
		return nil
	}
	g := &writeGuard{}
	defer withGuard(g)()
	if err := o.installGlobal(ctx, true); err != nil {
		return err
	}
	if state == homeNative {
		if len(g.written) == 0 {
			fmt.Fprintln(o.Out, "Already up to date: nothing was changed.")
		} else if !o.NoOverwrite && slices.Contains(g.written, o.Executable) {
			o.refreshDashboard(ctx)
		}
	}
	return nil
}

func (o Options) upgradeEnv(backup func(string) error, dry bool) UpgradeEnv {
	env := UpgradeEnv{UserHome: o.UserHome, TalosHome: o.Home, ClaudeDir: o.ClaudeDir, GOOS: o.GOOS, Executable: o.Executable, DryRun: dry, NoStatusline: o.NoStatusline, Out: o.Out, Backup: backup, Run: o.RunService}
	if env.GOOS == "" {
		env.GOOS = upgradeGOOS()
	}
	if env.Out == nil {
		env.Out = io.Discard
	}
	if env.Backup == nil {
		env.Backup = func(path string) error {
			return fmt.Errorf("backup: a dry run records nothing; %s was not changed", path)
		}
	}
	if env.Run == nil {
		env.Run = func(_ context.Context, name string, _ ...string) (string, error) {
			return "", fmt.Errorf("no service manager runner is configured; %s was not run", name)
		}
	}
	return env
}

// serviceCommand is the real UpgradeEnv.Run, for launchctl and systemctl only.
func serviceCommand(ctx context.Context, name string, args ...string) (string, error) {
	if name != "launchctl" && name != "systemctl" {
		return "", fmt.Errorf("%s is not a service manager; it was not run", name)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

type datedBackup struct {
	name  string
	stamp string
	seq   uint64
	isDir bool
}

// Older installers numbered collisions separately for each source. At equal
// positions the run finishing an upgrade follows the one that started it.
func (b datedBackup) newerThan(other datedBackup) bool {
	if b.stamp != other.stamp {
		return b.stamp > other.stamp
	}
	if b.seq != other.seq {
		return b.seq > other.seq
	}
	return finishing(b.name) && !finishing(other.name)
}

func backupNames(home, kind string) ([]datedBackup, error) {
	entries, err := os.ReadDir(filepath.Join(home, backupsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the backups in %s cannot be read: %w", home, err)
	}
	var names []datedBackup
	for _, e := range entries {
		m := backupNamePattern.FindStringSubmatch(e.Name())
		if m == nil || m[1] != kind {
			continue
		}
		b := datedBackup{name: e.Name(), stamp: m[2], seq: 1, isDir: e.IsDir()}
		if m[3] != "" {
			b.seq, err = strconv.ParseUint(m[3], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid backup number in %s: %w", b.name, err)
			}
		}
		names = append(names, b)
	}
	return names, nil
}

// Share a sequence across both upgrade sources. Take the high-water mark,
// not the first hole: removing an archive must not reorder later backups.
func uniqueBackupName(home, kind, from string) (string, error) {
	names, err := backupNames(home, kind)
	if err != nil {
		return "", err
	}
	last := datedBackup{stamp: upgradeNow().UTC().Format("20060102T150405Z")}
	for _, b := range names {
		if b.newerThan(last) {
			last = b
		}
	}
	if last.seq == math.MaxUint64 {
		return "", fmt.Errorf("backup numbers exhausted for %s-%s", kind, last.stamp)
	}
	prefix := kind + "-" + last.stamp
	if last.seq != 0 {
		prefix += "-" + strconv.FormatUint(last.seq+1, 10)
	}
	// Reading the directory does not imply permission to search it. Check
	// the candidate once, even for a dry run; Mkdir reserves it on install.
	name := prefix + "-from-" + from
	path := filepath.Join(home, backupsDir, name)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return "", fmt.Errorf("cannot use backup %s: %w", path, err)
	}
	return name, nil
}

// refuseBlocked is the check made before any write.
func (o Options) refuseBlocked(ctx context.Context, what string, liveOnly bool) error {
	work, err := blockers(ctx, o.Home, o.Env, liveOnly)
	return o.workError(what, work.reasons, err)
}

func (o Options) workError(what string, found []string, err error) error {
	if err != nil {
		return fmt.Errorf("refusing to %s: %w; nothing was changed", what, err)
	}
	if len(found) > 0 {
		program := "talos"
		if _, err := os.Lstat(o.Executable); errors.Is(err, fs.ErrNotExist) {
			program = `bash "${TALOS_HOME:-$HOME/.talos}/scripts/talos.sh"`
		}
		return fmt.Errorf("refusing to %s while Talos has work in progress; nothing was changed:\n  %s\nList runs: %s run --list\nInspect one: %s run --status RUN_ID\nLet it finish, stop it or resolve it, then run this again", what, strings.Join(found, "\n  "), program, program)
	}
	return nil
}

// ── the upgrade ─────────────────────────────────────────────────────────────

// externalPaths are what an install changes without publish: the program and
// talos.previous, files the claude CLI rewrites while it registers the
// plugin, and files the status line step removes. The adapter backs up
// retired skills only when it removes them.
func (o Options) externalPaths() []string {
	paths := []string{o.Executable, o.Executable + ".previous",
		filepath.Join(o.ClaudeDir, "plugins", "known_marketplaces.json"),
		filepath.Join(o.ClaudeDir, "plugins", "installed_plugins.json")}
	if !o.NoStatusline {
		paths = append(paths, filepath.Join(o.UserHome, ".pi/agent/extensions/talos-status.ts"))
		for _, slot := range statusSlotsAll {
			h := o.statusHook(slot)
			paths = append(paths, h.settings, h.backup, h.legacy)
		}
	} else if o.Claude {
		// Claude's plugin registration can still change enabledPlugins.
		paths = append(paths, o.statusHook("claude").settings)
	}
	return paths
}

var statusSlotsAll = []string{"claude", "cursor", "antigravity"}

// upgrade runs the upgrade transaction. again is a native home that an
// earlier upgrade left with v0.29.0 services or scripts to migrate.
func (o Options) upgrade(ctx context.Context, again bool) error {
	// Even with an identical native program, retiring scripts can require
	// replacing existing role files and service commands that refer to them.
	if o.NoOverwrite {
		return fmt.Errorf("cannot migrate the v0.29.0 files in %s with --no-overwrite: existing commands may need to be replaced before removing scripts; nothing was changed. Repeat the same command without --no-overwrite", o.Home)
	}
	work, err := blockers(ctx, o.Home, o.Env, false)
	if err != nil || work.busy || (!again && len(work.reasons) != 0) {
		return o.workError("upgrade", work.reasons, err)
	}
	if err := trustedDir(o.Home); err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if len(work.reasons) != 0 {
		// A manifest alone (or a user program beside a partial script
		// tree) does not establish that this is a native update.
		native, err := nativeProgram(o.Executable)
		if err != nil || !native {
			return o.workError("upgrade", work.reasons, err)
		}
		fmt.Fprintf(o.Out, "Deferring v0.29.0 cleanup: %d unfinished run or worktree entries. Updating native Talos only; keeping shell scripts, services and legacy skills. Repeat talos install --global when the work is resolved.\n", len(work.reasons))
		o.deferCleanup = true
		return o.update(ctx, homeNative)
	}
	from := "v0.29.0"
	if again {
		from = "native"
	}
	name, err := uniqueBackupName(o.Home, "upgrade", from)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if o.DryRun {
		return o.upgradePlan(ctx, name, again)
	}
	if again {
		fmt.Fprintf(o.Out, "Finishing the upgrade of %s: migrating the v0.29.0 services and scripts the last upgrade kept.\n", o.Home)
	} else {
		fmt.Fprintf(o.Out, "Upgrading the v0.29.0 shell install in %s to native Talos.\n", o.Home)
	}
	j, err := startJournal(o.Home, journalLine{Kind: "upgrade", Backup: name})
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if upgradeCrash != nil && upgradeCrash(stepBegin) {
		return errCrashed
	}
	store, err := newBackup(o.upgradeEnv(nil, false), name)
	if err != nil {
		os.Remove(j.path)
		return fmt.Errorf("%w; nothing was changed", err)
	}
	defer store.close()
	err = o.transact(ctx, j, store)
	if err == nil || errors.Is(err, errCrashed) {
		return err
	}
	return o.abandon(context.WithoutCancel(ctx), j, store, err)
}

func (o Options) transact(ctx context.Context, j *journal, store *backupStore) error {
	var replacing bool
	step := func(name string) error {
		refresh := name == stepSwitched && replacing
		if err := j.appendLine(journalLine{Step: name, Refresh: refresh}); err != nil {
			return err
		}
		if upgradeCrash != nil && upgradeCrash(name) {
			return errCrashed
		}
		return ctx.Err()
	}
	for _, path := range o.externalPaths() {
		if err := checkAncestors(path); err != nil {
			statusNotice(o.Out, "notice: %v; Talos writes nothing there.", err)
			continue
		}
		if err := store.save(path); err != nil {
			return err
		}
	}
	if err := step(stepBackedUp); err != nil {
		return err
	}
	oracleStage := filepath.Join(store.dir, oracleStageName)
	defer withGuard(&writeGuard{backup: store.save, oracleStage: oracleStage})()

	staged := filepath.Join(filepath.Dir(o.Executable), ".talos-upgrade-staged")
	if err := parentDir(o.Executable, true); err != nil {
		return err
	}
	if err := o.trustedHome(); err != nil {
		return err
	}
	if err := o.stageProgram(staged); err != nil {
		return fmt.Errorf("could not stage the native program: %w", err)
	}
	if err := step(stepStaged); err != nil {
		return err
	}
	if err := o.installGlobal(ctx, false); err != nil {
		return err
	}
	// An optional fetch can be skipped, but a swap that couldn't be undone
	// or cleaned up must be restored before we discard its displaced files.
	if _, err := os.Lstat(oracleStage); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("could not confirm cleanup of the Oracles stage in %s", oracleStage)
	}
	if err := step(stepApplied); err != nil {
		return err
	}
	// The program goes in place before the service step, which points the
	// services at it and restarts them: a unit must never start a program
	// that is not there yet. Until the switched step the journal still
	// restores, and the backup has the program this replaces.
	if err := store.save(o.Executable); err != nil {
		return err
	}
	replacing = finishing(j.first.Backup) && pathDigest(staged) != pathDigest(o.Executable)
	if replacing {
		// The native program this replaces stays as talos.previous, as an
		// update keeps it, for install.sh --rollback.
		if err := keepPrevious(o.Executable); err != nil {
			return err
		}
	}
	if err := os.Rename(staged, o.Executable); err != nil {
		return fmt.Errorf("could not switch to the native program: %w", err)
	}
	env := o.upgradeEnv(store.save, false)
	env.rememberLoaded = j.rememberLoaded
	report, err := serviceStep(ctx, env)
	printServices(o.Out, report, false)
	if err != nil {
		return fmt.Errorf("the service step failed: %w", err)
	}
	// The role files were published while the v0.29.0 scripts were still
	// there, so they hold the scripts' text. Once the service step has removed
	// the scripts, publish them again for the native program; otherwise every
	// stage would be told to run scripts that are gone. Still under the guard,
	// so a failure or rollback restores them too.
	if !ShellScripts(o.Home) {
		if err := o.bundle(ctx); err != nil {
			return fmt.Errorf("could not publish the native role files: %w", err)
		}
	} else {
		o.shellScriptsNotice()
	}
	if err := step(stepServices); err != nil {
		return err
	}
	if err := step(stepSwitched); err != nil {
		return err
	}
	if err := o.commitUpgrade(ctx, j); err != nil {
		return err
	}
	if finishing(j.first.Backup) {
		fmt.Fprintf(o.Out, "Finished the upgrade. What this run changed is saved, inactive, in %s; talos install --rollback restores it and then the earlier upgrade backup, which holds the v0.29.0 install.\n", store.dir)
		return nil
	}
	fmt.Fprintf(o.Out, "Upgraded to native Talos. The v0.29.0 install is saved, inactive, in %s; talos install --rollback restores it.\n", store.dir)
	return nil
}

// Keep the journal active until the dashboard has had a chance to pick up
// the new build. A resumed install sees identical bytes and won't refresh it.
func (o Options) commitUpgrade(ctx context.Context, j *journal) error {
	if j.last != stepCommitted {
		if err := j.add(stepCommitted); err != nil {
			return err
		}
		if upgradeCrash != nil && upgradeCrash(stepCommitted) {
			return errCrashed
		}
	}
	if j.refresh {
		o.refreshDashboard(ctx)
	}
	return j.finish(o.Home)
}

// pathDigest is the SHA-256 of a file, or "" when it cannot be read.
func pathDigest(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	return fileDigest(f)
}

// stageProgram copies this program beside its final place.
func (o Options) stageProgram(staged string) error {
	return o.withProgram(func(f *os.File) error {
		return publish(staged, 0700, true, func(dst *os.File) error { _, err := io.Copy(dst, f); return err })
	})
}

// abandon restores everything a failed upgrade changed.
func (o Options) abandon(ctx context.Context, j *journal, store *backupStore, cause error) error {
	if j.last == stepBegin {
		// No installation write precedes backed-up. A partial snapshot
		// may already be stale, and is not safe to replay.
		return fmt.Errorf("the upgrade failed before any changes: %w", errors.Join(cause, os.Remove(j.path)))
	}
	if err := o.restoreAndReload(ctx, j, []string{store.dir}); err != nil {
		return fmt.Errorf("the upgrade failed (%v), and recovery from %s stopped: %w", cause, store.dir, err)
	}
	if finishing(j.first.Backup) {
		return fmt.Errorf("the upgrade failed: %v. Everything it changed was restored from %s; the install is as it was before this run", cause, store.dir)
	}
	return fmt.Errorf("the upgrade failed: %v. Everything it changed was restored from %s; the v0.29.0 install is as it was", cause, store.dir)
}

func reportKept(out io.Writer, kept []string) {
	for _, dir := range kept {
		statusNotice(out, "notice: %s was created by the upgrade and now holds files that are not in the backup; it was kept.", dir)
	}
}

func printServices(out io.Writer, r ServiceReport, dry bool) {
	if len(r.Migrated)+len(r.Removed)+len(r.Manual) == 0 {
		fmt.Fprintln(out, "Services: nothing to migrate.")
		return
	}
	verb := map[bool][2]string{false: {"migrated", "removed"}, true: {"would migrate", "would remove"}}[dry]
	fmt.Fprintln(out, "Services:")
	for _, item := range r.Migrated {
		statusNotice(out, "  %s: %s", verb[0], item)
	}
	for _, item := range r.Removed {
		statusNotice(out, "  %s: %s", verb[1], item)
	}
	for _, item := range r.Manual {
		statusNotice(out, "  left for you: %s", item)
	}
}

func (o Options) upgradePlan(ctx context.Context, name string, again bool) error {
	what := "a v0.29.0 shell install"
	if again {
		what = "native Talos with v0.29.0 services or scripts the last upgrade kept"
	}
	fmt.Fprintf(o.Out, "Dry run: %s has %s and no work in progress. install --global would:\n", o.Home, what)
	fmt.Fprintf(o.Out, "  1. save an inactive rollback backup in %s (mode 0700, with a manifest of every path it changes)\n", filepath.Join(o.Home, backupsDir, name))
	assets := "playbooks, plugin, adapters and status lines"
	if o.NoStatusline {
		assets = "playbooks, plugin and adapters (status lines skipped: --no-statusline)"
	}
	fmt.Fprintf(o.Out, "  2. stage the native program beside %s, then write its %s\n", o.Executable, assets)
	fmt.Fprintf(o.Out, "  3. switch %s to the native program by rename\n", o.Executable)
	fmt.Fprintln(o.Out, "  4. migrate the services that run the shell scripts, and remove the v0.29.0 scripts it can prove are unchanged:")
	report, err := serviceStep(ctx, o.upgradeEnv(nil, true))
	printServices(o.Out, report, true)
	if err != nil {
		statusNotice(o.Out, "     the service step would fail: %v", err)
	}
	fmt.Fprintln(o.Out, "  5. commit")
	fmt.Fprintln(o.Out, "Kept as they are: your settings, credentials, history and run state, and any script listed above as left in place.")
	fmt.Fprintln(o.Out, "Nothing was written.")
	return nil
}

func trustedDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("untrusted installation directory %q", path)
	}
	return nil
}

// ── an interrupted upgrade or rollback ──────────────────────────────────────

// resume closes transactions still taking their initial snapshot, completes
// a switched upgrade, and finishes any pending restore or service reload.
func (o Options) resume(ctx context.Context, j *journal) error {
	if err := o.refuseBlocked(ctx, "resolve the interrupted "+j.first.Kind, true); err != nil {
		return err
	}
	dir := filepath.Join(o.Home, backupsDir, j.first.Backup)
	complete := j.first.Kind == "upgrade" && (j.last == stepSwitched || j.last == stepCommitted)
	drop := j.last == stepReloaded || j.last == stepBegin
	if o.DryRun {
		switch {
		case complete:
			fmt.Fprintf(o.Out, "Dry run: the upgrade in %s was interrupted after it switched to the native program; install --global would complete it. Nothing was written.\n", o.Home)
		case drop:
			fmt.Fprintf(o.Out, "Dry run: the interrupted %s in %s changed nothing that is not already restored; install --global would close its journal. Nothing was written.\n", j.first.Kind, o.Home)
		case j.last == stepRestored:
			fmt.Fprintf(o.Out, "Dry run: the interrupted %s in %s restored its files; install --global would finish reloading services. Nothing was written.\n", j.first.Kind, o.Home)
		default:
			fmt.Fprintf(o.Out, "Dry run: the %s in %s was interrupted at %q; install --global would restore %s byte for byte and reload services. Nothing was written.\n", j.first.Kind, o.Home, j.last, dir)
		}
		return nil
	}
	switch {
	case complete:
		if err := o.commitUpgrade(ctx, j); err != nil {
			return err
		}
		fmt.Fprintf(o.Out, "Completed the interrupted upgrade; its rollback backup is %s.\n", dir)
		return nil
	case drop:
		// Even a nonempty manifest at begin is only a partial snapshot.
		// Discard the active record, including any torn backed-up append.
		if j.last == stepBegin && j.first.Kind == "upgrade" {
			if err := os.Remove(j.path); err != nil {
				return err
			}
		} else if err := j.finish(o.Home); err != nil {
			return err
		}
		fmt.Fprintf(o.Out, "Closed the journal of the interrupted %s; it had nothing left to restore.\n", j.first.Kind)
		return nil
	}
	dirs := []string{dir}
	if j.first.Kind == "rollback" {
		// The same chain the rollback was restoring; backups never change.
		var err error
		if dirs, err = rollbackChain(o.Home, dir); err != nil {
			return fmt.Errorf("%w. The journal is kept for the next try", err)
		}
	}
	if err := o.restoreAndReload(ctx, j, dirs); err != nil {
		return fmt.Errorf("could not finish the interrupted %s from %s: %w", j.first.Kind, strings.Join(dirs, " and "), err)
	}
	fmt.Fprintf(o.Out, "Restored %s from %s after the %s was interrupted.\n", o.Home, strings.Join(dirs, " and "), j.first.Kind)
	return nil
}

// ── rollback ────────────────────────────────────────────────────────────────

// committedUpgrades is every upgrade backup whose journal says it committed,
// newest first.
func committedUpgrades(home string) ([]string, error) {
	names, err := backupNames(home, "upgrade")
	if err != nil {
		return nil, err
	}
	sort.Slice(names, func(i, j int) bool { return names[i].newerThan(names[j]) })
	var dirs []string
	for _, b := range names {
		if !b.isDir {
			continue
		}
		dir := filepath.Join(home, backupsDir, b.name)
		j, err := readJournalFile(filepath.Join(dir, "journal"), b.name)
		if err != nil {
			return nil, err
		}
		if j != nil && j.last == stepCommitted {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// newestBackup is the newest committed upgrade backup, or "".
func newestBackup(home string) (string, error) {
	dirs, err := committedUpgrades(home)
	if err != nil || len(dirs) == 0 {
		return "", err
	}
	return dirs[0], nil
}

// rollbackChain is what a rollback from the backup newest restores, in order:
// newest, and while that one only finished an earlier upgrade (finishing),
// the committed upgrade backup before it, down to the one that holds the
// v0.29.0 install. restoreChain puts each path back as the oldest of them
// saved it: as it was before the first upgrade changed it.
func rollbackChain(home, newest string) ([]string, error) {
	dirs, err := committedUpgrades(home)
	if err != nil {
		return nil, err
	}
	chain := []string{newest}
	for i, dir := range dirs {
		if dir != newest {
			continue
		}
		for _, older := range dirs[i+1:] {
			if !finishing(filepath.Base(chain[len(chain)-1])) {
				break
			}
			chain = append(chain, older)
		}
		break
	}
	return chain, nil
}

// rollback restores the newest upgrade backup byte for byte: the v0.29.0
// scripts, settings and services as they were. What is there now is saved in
// a snapshot first. Without an upgrade backup it does what install.sh
// --rollback does: bin/talos.previous installs itself again.
func (o Options) rollback(ctx context.Context) error {
	if state, err := detectHome(o.Home); err == nil && state == homeInterrupted {
		return errors.New("an upgrade or rollback was interrupted; run talos install --global to complete or restore it first. Nothing was changed")
	}
	if err := o.refuseBlocked(ctx, "roll back", true); err != nil {
		return err
	}
	dir, err := newestBackup(o.Home)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if dir == "" {
		return o.previousProgram(ctx)
	}
	chain, err := rollbackChain(o.Home, dir)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	entries, err := planRestore(chain, false)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	from := strings.Join(chain, " and ")
	if o.DryRun {
		fmt.Fprintf(o.Out, "Dry run: install --rollback would restore %d paths from %s byte for byte, after saving what is there now in %s. Nothing was written.\n", len(entries), from, filepath.Join(o.Home, backupsDir, "rollback-<time>-from-native"))
		return nil
	}
	name, err := uniqueBackupName(o.Home, "rollback", "native")
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	j, err := startJournal(o.Home, journalLine{Kind: "rollback", Backup: filepath.Base(dir), Snapshot: name})
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	snap, err := newBackup(o.upgradeEnv(nil, false), name)
	if err != nil {
		os.Remove(j.path)
		return fmt.Errorf("%w; nothing was changed", err)
	}
	defer snap.close()
	for _, e := range entries {
		if err := snap.saveRollback(e); err != nil {
			j.finish(o.Home)
			return fmt.Errorf("could not save the current state of %s before the rollback: %w; nothing was changed", e.Path, err)
		}
	}
	if upgradeCrash != nil && upgradeCrash(stepBegin) {
		return errCrashed
	}
	if err := o.restoreAndReload(ctx, j, chain); err != nil {
		return fmt.Errorf("the rollback from %s stopped: %w", from, err)
	}
	fmt.Fprintf(o.Out, "Rolled back: restored %d paths from %s. What was there before the rollback is saved in %s.\n", len(entries), from, snap.dir)
	return nil
}

// A restored journal still owes the service manager a reload. Never replay
// the file restore for this phase: the user may have made changes since.
func (o Options) restoreAndReload(ctx context.Context, j *journal, dirs []string) error {
	step := func(name string) error {
		if j.last != name {
			if err := j.add(name); err != nil {
				return err
			}
		}
		if upgradeCrash != nil && upgradeCrash(name) {
			return errCrashed
		}
		return nil
	}
	if j.last != stepRestored {
		if err := step(stepRestoring); err != nil {
			return err
		}
		kept, err := restoreChain(dirs)
		if err != nil {
			return fmt.Errorf("%w. The journal is kept: run talos install --global to finish restoring files", err)
		}
		reportKept(o.Out, kept)
		if err := step(stepRestored); err != nil {
			return err
		}
	}
	if err := o.reloadAfterRestore(ctx, j, dirs); err != nil {
		return fmt.Errorf("files restored but service reload failed: %w. The journal is kept: correct the error and run talos install --global again (if bin/talos is missing, run bash install.sh --global from the new checkout)", err)
	}
	if err := step(stepReloaded); err != nil {
		return err
	}
	return j.finish(o.Home)
}

// As in restoreChain, the oldest entry for each path wins.
func (o Options) reloadAfterRestore(ctx context.Context, j *journal, dirs []string) error {
	var restored []string
	seen := map[string]bool{}
	for i := len(dirs) - 1; i >= 0; i-- {
		entries, err := readManifest(dirs[i])
		if err != nil {
			return err
		}
		for _, e := range entries {
			if seen[e.Path] {
				continue
			}
			seen[e.Path] = true
			if e.Kind == "file" {
				restored = append(restored, e.Path)
			}
		}
	}
	env := o.upgradeEnv(nil, false)
	env.rememberLoaded = j.rememberLoaded
	reloaded, err := reloadRestored(ctx, env, restored)
	for _, path := range reloaded {
		fmt.Fprintf(o.Out, "  reloaded %s\n", path)
	}
	return err
}

// previousProgram runs bin/talos.previous as install --global, as
// install.sh --rollback does, with the flags of this call.
func (o Options) previousProgram(ctx context.Context) error {
	prev := o.Executable + ".previous"
	st, err := os.Lstat(prev)
	if err != nil || !ownRegular(st) || st.Mode().Perm()&0100 == 0 {
		return fmt.Errorf("there is no upgrade backup in %s and no previous native program at %s; nothing was changed", filepath.Join(o.Home, backupsDir), prev)
	}
	args := o.passFlags()
	if o.DryRun {
		statusNotice(o.Out, "Dry run: install --rollback would run %s install %s. Nothing was written.", prev, strings.Join(args, " "))
		return nil
	}
	statusNotice(o.Out, "Rolling back to %s", prev)
	cmd := exec.CommandContext(ctx, prev, append([]string{"install"}, args...)...)
	cmd.Stdout, cmd.Stderr, cmd.Env = o.Out, o.Err, o.Env
	// A previous installer with transaction locking must use this same
	// open file description. Older builds may pass it to their children,
	// so explicitly release the lock once the installer exits.
	cmd.ExtraFiles = []*os.File{o.installLock}
	defer syscall.Flock(int(o.installLock.Fd()), syscall.LOCK_UN)
	return cmd.Run()
}

func (o Options) passFlags() []string {
	args := []string{"--global"}
	if len(o.Harness) > 0 {
		args = append(args, "--harness="+strings.Join(o.Harness, ","))
	}
	for _, f := range []struct {
		on   bool
		flag string
	}{{o.Force, "--force"}, {o.NoOverwrite, "--no-overwrite"}, {o.NoStatusline, "--no-statusline"}, {o.NoSkills, "--no-agent-skills"},
		{o.NoOracles, "--no-oracles"}, {o.LocalPlugin, "--local-plugin"}, {o.KeepMarketplace, "--keep-marketplace"}, {o.Browser, "--with-browser"}} {
		if f.on {
			args = append(args, f.flag)
		}
	}
	return args
}
