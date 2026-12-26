package leases

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// LedgerName is the ledger's file name in the git common directory.
const LedgerName = "talos-lease.ledger"

const maxLedgerBytes = 8 << 20

var (
	errNotRepository = errors.New("not inside a git repository")
	errNotRegular    = errors.New("the ledger is not a regular file")
	errTooLarge      = errors.New("the ledger is too large")
)

// LedgerPath is the ledger of the repository that holds dir. Every linked
// worktree of a repository gets the same path, because the file lives in the git
// common directory. getenv supplies GIT_DIR and GIT_COMMON_DIR as git reads
// them; nil means that neither is set. Git itself is not run.
func LedgerPath(dir string, getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	start, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if start, err = filepath.EvalSymlinks(start); err != nil {
		return "", err
	}
	var gitDir string
	if named := getenv("GIT_DIR"); named != "" {
		gitDir, err = followGitFile(from(start, named))
		if err == nil && !isGitDir(gitDir) {
			err = fmt.Errorf("GIT_DIR %q: %w", named, errNotRepository)
		}
	} else {
		gitDir, err = discoverGitDir(start)
	}
	if err != nil {
		return "", err
	}
	common := gitDir
	if named := getenv("GIT_COMMON_DIR"); named != "" {
		common = from(start, named)
	} else if data, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = from(gitDir, strings.TrimRight(string(data), "\r\n"))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if common, err = filepath.EvalSymlinks(common); err != nil {
		return "", err
	}
	if !isDir(common) {
		return "", fmt.Errorf("git common directory %q: %w", common, errNotRepository)
	}
	return filepath.Join(common, LedgerName), nil
}

func from(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isGitDir(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "commondir")); err == nil {
		return true
	}
	return isDir(filepath.Join(dir, "objects")) && isDir(filepath.Join(dir, "refs"))
}

func discoverGitDir(start string) (string, error) {
	for dir := start; ; {
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			if info.Mode().IsRegular() {
				gitDir, err := followGitFile(dotGit)
				if err == nil && !isGitDir(gitDir) {
					err = fmt.Errorf("%s: %w", dotGit, errNotRepository)
				}
				return gitDir, err
			}
			if isGitDir(dotGit) {
				return dotGit, nil
			}
		}
		if isGitDir(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errNotRepository
		}
		dir = parent
	}
}

// followGitFile resolves the ".git" file of a linked worktree or a submodule. A
// directory is returned as it is.
func followGitFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return path, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	target, ok := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), "gitdir: ")
	if !ok || target == "" {
		return "", fmt.Errorf("%s: %w", path, errNotRepository)
	}
	return from(filepath.Dir(path), target), nil
}

// entry is one ledger line. held, expires and pid are -1 when the field is
// missing or is not a number.
type entry struct {
	raw     string
	issue   string // the digits after "issue="; empty when this is no lease line
	held    int64
	expires int64
	pid     int64
}

func parseEntry(line string) entry {
	e := entry{
		raw:     line,
		held:    number(lastField(line, "held")),
		expires: number(lastField(line, "expires")),
		pid:     pidNumber(lastField(line, "pid")),
	}
	word, _, _ := strings.Cut(line, " ")
	if issue, ok := strings.CutPrefix(word, "issue="); ok && allDigits(issue) {
		e.issue = issue
	}
	return e
}

// lastField is the value of the last " key=" in line, up to the next space.
func lastField(line, key string) string {
	marker := " " + key + "="
	at := strings.LastIndex(line, marker)
	if at < 0 {
		return ""
	}
	value, _, _ := strings.Cut(line[at+len(marker):], " ")
	return value
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func number(s string) int64 {
	if !allDigits(s) {
		return -1
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// pidNumber keeps a number that is too large for any process apart from a field
// that is no number: the first names a process that cannot exist.
func pidNumber(s string) int64 {
	n := number(s)
	if n < 0 && allDigits(s) {
		return math.MaxInt64
	}
	return n
}

func formatLine(issue string, held, expires, pid int64) string {
	return fmt.Sprintf("issue=%s held=%d expires=%d pid=%d", issue, held, expires, pid)
}

// checkLedger refuses a ledger path that is a link or is not a regular file.
func checkLedger(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return errNotRegular
	}
	return nil
}

// readLedger reads every line. A missing ledger has none. mode is 0 when there
// is no file yet.
func readLedger(path string) (entries []entry, mode os.FileMode, err error) {
	if err := checkLedger(path); err != nil {
		return nil, 0, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, maxLedgerBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxLedgerBytes {
		return nil, 0, errTooLarge
	}
	lines := strings.Split(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	entries = make([]entry, 0, len(lines))
	for _, line := range lines {
		entries = append(entries, parseEntry(line))
	}
	return entries, info.Mode().Perm(), nil
}

// writeLedger replaces the ledger in one rename, so that no reader ever sees a
// half-written line. ready is asked last, right before the rename.
func writeLedger(path string, lines []string, mode os.FileMode, ready func() error) (err error) {
	tmp := path + ".tmp." + strconv.Itoa(os.Getpid()) + "." + randomHex()
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o666)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	var body strings.Builder
	for _, line := range lines {
		body.WriteString(line)
		body.WriteByte('\n')
	}
	_, err = f.WriteString(body.String())
	if err == nil && mode != 0 {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = ready()
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	return err
}
