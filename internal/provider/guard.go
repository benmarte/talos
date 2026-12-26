package provider

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/benmarte/talos/internal/azvcs"
	"github.com/benmarte/talos/internal/ghvcs"
	"github.com/benmarte/talos/internal/glvcs"
	"github.com/benmarte/talos/internal/landing"
)

// ProviderLocks reports whether the adapters serialize merges and label
// changes themselves. Azure needs the landing service's outer lock.
func (c *Client) ProviderLocks() bool {
	return c.plan.Compatible && (github(c.plan.Review) || c.plan.Review == "gitlab")
}

// Only the merge adapter sees the landing's snapshot. Keep explicit empty
// values and remove all stale copies regardless of adapter lookup order.
func mergeEnv(ctx context.Context, env []string) []string {
	snapshot, ok := landing.SnapshotFrom(ctx)
	if !ok {
		return env
	}
	guard := snapshot.Environ()
	scoped := make([]string, 0, len(env)+len(guard))
	for _, entry := range env {
		if !strings.HasPrefix(entry, "TALOS_MERGE_") {
			scoped = append(scoped, entry)
		}
	}
	return append(scoped, guard...)
}

func (c *Client) guardedMerge(ctx context.Context) bool {
	if _, ok := landing.SnapshotFrom(ctx); ok {
		return true
	}
	// Direct commands may supply a partial snapshot, including empty labels.
	for _, k := range []string{"TALOS_MERGE_ISSUE", "TALOS_MERGE_PR_LABELS", "TALOS_MERGE_ISSUE_LABELS", "TALOS_MERGE_BASE_SHA", "TALOS_MERGE_TREE"} {
		if _, set := c.lookup(k); set {
			return true
		}
	}
	return false
}

// Forward only the adapters' redacted success notices, never stdout or
// failed-call diagnostics. A direct caller keeps its own diagnostic sink.
func dispatch(ctx context.Context, a adapter, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb != "merge-pr" {
		return a.Do(ctx, verb, args, stdin)
	}
	if _, ok := landing.SnapshotFrom(ctx); !ok {
		return a.Do(ctx, verb, args, stdin)
	}
	callCtx := ctx
	switch a := a.(type) {
	case *ghvcs.Adapter:
		var notices strings.Builder
		callCtx = ghvcs.WithDiagnostics(ctx, &notices)
		defer func() {
			for line := range strings.Lines(notices.String()) {
				landing.ReportDiagnostic(ctx, strings.TrimSuffix(line, "\n"))
			}
		}()
	case *azvcs.Adapter:
		callCtx = azvcs.WithNotes(ctx, func(line string) { landing.ReportDiagnostic(ctx, line) })
	case *glvcs.Adapter:
		defer func() {
			for _, line := range a.TakeNotices() {
				landing.ReportDiagnostic(ctx, line)
			}
		}()
	}
	return a.Do(callCtx, verb, args, stdin)
}

// journal mirrors pipeline-vcs's non-idempotent writes. It never logs an
// argument, body or provider diagnostic, and cannot change the verb's result.
func (c *Client) journal(verb string, out []byte, err error) {
	if err != nil && !(verb == "merge-pr" && ExitCode(err) == landing.ExitUnverified) {
		return
	}
	switch verb {
	case "comment-issue", "comment-pr", "edit-pr-body", "create-pr", "create-issue", "post-approval", "post-verdict",
		"approve-pr", "merge-pr", "close-issue", "record-attempt":
	case "post-design", "post-threat-model":
		// These dispatch as comment-issue, except a replay of the same design.
		if verb == "post-design" && bytes.HasPrefix(out, []byte("post-design: unchanged proposal for #")) {
			return
		}
		verb = "comment-issue"
	default:
		return
	}

	path := c.writeLog
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.opts.Dir, path)
	}
	dir := journalDir(filepath.Dir(path))
	if dir == nil {
		return
	}
	defer dir.Close()
	name := filepath.Base(path)
	flags := os.O_WRONLY | os.O_APPEND | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	f, openErr := dir.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(openErr) {
		info, e := dir.Lstat(name)
		if e != nil || !info.Mode().IsRegular() {
			return
		}
		f, openErr = dir.OpenFile(name, flags, 0)
	}
	if openErr != nil {
		return
	}
	defer f.Close()
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
		return
	}
	if named, e := dir.Lstat(name); e == nil && os.SameFile(info, named) {
		_, _ = f.WriteString(verb + "\n")
	}
}

// Pin each directory before descending. A symlink anywhere in a caller's
// journal path must not redirect the append or the creation of a new file.
func journalDir(path string) *os.Root {
	// Darwin spells its private temporary directories through system aliases.
	if runtime.GOOS == "darwin" && (path == "/tmp" || strings.HasPrefix(path, "/tmp/") || strings.HasPrefix(path, "/var/")) {
		path = "/private" + path
	}
	dir, err := os.OpenRoot("/")
	if err != nil {
		return nil
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" {
			continue
		}
		info, err := dir.Lstat(part)
		if err != nil || !info.IsDir() {
			dir.Close()
			return nil
		}
		next, err := dir.OpenRoot(part)
		dir.Close()
		if err != nil {
			return nil
		}
		if actual, err := next.Stat("."); err != nil || !os.SameFile(info, actual) {
			next.Close()
			return nil
		}
		dir = next
	}
	return dir
}
