package board

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
)

// Cache only the resolved states and diagnostic flags, never credentials,
// work-item data, or the raw discovery responses.
type azureSnapshot struct {
	States      map[string]string
	Unavailable string
	Unmatched   bool
	Warned      bool
}

type azureCache struct {
	mu         sync.Mutex
	base, name string
	snapshot   azureSnapshot
}

func newAzureCache(env []string, cfg *config.Config) *azureCache {
	if env == nil {
		env = os.Environ()
	}
	var run, base, home string
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "PIPELINE_RUN_ID":
			run = value
		case "XDG_RUNTIME_DIR":
			base = value
		case "HOME":
			home = value
		}
	}
	if run == "" {
		return nil
	}
	if base == "" && filepath.IsAbs(home) {
		base = filepath.Join(home, ".cache")
	}
	// The run ID and the project are caller-supplied. Neither is a path
	// component, and distinct teams or mapping overrides must not share data.
	h := sha256.New()
	io.WriteString(h, run)
	for _, key := range []string{"vcs.azure.org_url", "vcs.azure.project", "vcs.azure.area_path", "vcs.azure.work_item_type",
		"board.azure_team", "board.azure_board", "board.azure_columns", "board.azure_states"} {
		text, _ := cfg.Text(key)
		io.WriteString(h, "\x00")
		io.WriteString(h, text)
	}
	return &azureCache{base: filepath.Clean(base), name: fmt.Sprintf("azure-board-%x", h.Sum(nil))}
}

// Separate talos board invocations in one run share the same snapshot. Hold
// the file lock through discovery so that simultaneous moves only read once.
// If private storage is unavailable, still share within this Board instance.
func (c *azureCache) open(ctx context.Context) *os.File {
	if !filepath.IsAbs(c.base) {
		return nil
	}
	dir := filepath.Join(c.base, "talos")
	for _, path := range []string{c.base, dir} {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
			return nil
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, c.name), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil
	}
	info, err := f.Stat()
	if err != nil || info.Mode() != 0600 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return nil
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f
		}
		if err != syscall.EWOULDBLOCK {
			f.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Treat expired, truncated or malformed files as cache misses. In particular,
// only the fixed diagnostic words from discovery can reach the notice sink.
func readSnapshot(f *os.File) (azureSnapshot, bool) {
	const limit = 64 << 10
	info, err := f.Stat()
	if err != nil || info.Size() == 0 || info.Size() > limit || time.Since(info.ModTime()) >= 6*time.Hour {
		return azureSnapshot{}, false
	}
	var s azureSnapshot
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil || json.Unmarshal(data, &s) != nil || len(s.States) != len(azureMoves) {
		return azureSnapshot{}, false
	}
	switch s.Unavailable {
	case "", "teams", "backlogs", "columns":
	default:
		return azureSnapshot{}, false
	}
	for _, move := range azureMoves {
		if state, ok := s.States[move.key]; !ok || state != "" && !valid(state) {
			return azureSnapshot{}, false
		}
	}
	return s, true
}

func (c *azureCache) resolve(ctx context.Context, a *azureBoard, notices bool) (azureSnapshot, bool) {
	if c == nil {
		s := a.discover(ctx)
		return s, notices && ctx.Err() == nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snapshot.States != nil && (!notices || c.snapshot.Warned) {
		return c.snapshot, false
	}
	f := c.open(ctx)
	if f != nil {
		defer f.Close()
		if s, ok := readSnapshot(f); ok {
			c.snapshot = s
		}
	}
	if ctx.Err() != nil {
		return azureSnapshot{}, false
	}
	fresh := c.snapshot.States == nil
	if fresh {
		s := a.discover(ctx)
		if ctx.Err() != nil {
			return azureSnapshot{}, false
		}
		c.snapshot = s
	}
	warn := notices && !c.snapshot.Warned
	c.snapshot.Warned = c.snapshot.Warned || warn
	if f != nil && (fresh || warn) {
		data, err := json.Marshal(c.snapshot)
		if err == nil && f.Truncate(0) == nil {
			_, _ = f.WriteAt(data, 0)
		}
	}
	return c.snapshot, warn
}
