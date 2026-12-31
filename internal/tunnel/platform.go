package tunnel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/settings"
)

// Effects are per invocation. In particular there is no shared HTTP cookie jar,
// proxy, redirect policy or command shell between the two trust domains.
type operator struct {
	home, root  string
	out, errOut io.Writer
	lookup      func(string) (string, error)
	cloud       func(context.Context, string, ...string) ([]byte, error)
	http        http.RoundTripper
	alive       func(int) bool
}

func Run(ctx context.Context, args []string, home, root string, stdout, stderr io.Writer) int {
	return newOperator(home, root, stdout, stderr).run(ctx, args)
}

func newOperator(home, root string, stdout, stderr io.Writer) *operator {
	t := &operator{home: home, root: root, out: stdout, errOut: stderr, lookup: exec.LookPath,
		http:  &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10},
		alive: func(pid int) bool { return syscall.Kill(pid, 0) == nil }}
	t.cloud = t.cloudflared
	return t
}

const maxBytes = 4 << 20

func owned(info os.FileInfo) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Geteuid() && info.Mode()&022 == 0
}

func safeDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\r\n\x00") {
		return errors.New("expected an absolute home directory")
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || !owned(info) {
		return errors.New("unsafe directory: " + dir)
	}
	return nil
}

// Accept a missing file, not an unreadable one. Check the descriptor before
// reading; neither a FIFO nor a symlink should block or redirect a check.
func readOwn(path string, private bool, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !owned(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 || private && info.Mode() != 0600 || info.Size() > limit {
		return nil, errors.New("unsafe file: " + path)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("cannot read " + path)
	}
	return data, nil
}

// cloudflared alone reads these secrets. Check their metadata, not their bytes.
func credential(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || (info.Mode() != 0600 && info.Mode() != 0400) || !owned(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errors.New("expected an owner-only regular file (0400 or 0600): " + path)
	}
	return true, nil
}

func (t *operator) cfDir() string      { return filepath.Join(t.home, ".cloudflared") }
func (t *operator) configPath() string { return filepath.Join(t.cfDir(), "config.yml") }
func (t *operator) userPath() string   { return filepath.Join(t.root, "talos.pipeline.json") }

func (t *operator) lock(create bool) (func(), error) {
	if create {
		if err := os.Mkdir(t.cfDir(), 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	f, err := os.OpenFile(t.cfDir(), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another tunnel operation is running")
	}
	return func() { f.Close() }, nil
}

func (t *operator) backup(data []byte) error {
	if data == nil {
		return nil
	}
	base := t.configPath() + ".bak-" + time.Now().UTC().Format("20060102T150405Z")
	path := base
	for i := 1; ; i++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			path = base + "." + strconv.Itoa(i)
			continue
		}
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		err = errors.Join(err, f.Close())
		if err != nil {
			os.Remove(path)
			return err
		}
		fmt.Fprintln(t.out, "tunnel: kept the earlier config.yml as", path)
		return nil
	}
}

func (t *operator) replace(before, after []byte) error {
	path := t.configPath()
	current, err := readOwn(path, false, maxBytes)
	if err != nil {
		return err
	}
	if (current == nil) != (before == nil) || !bytes.Equal(current, before) {
		return errors.New("config.yml changed on disk, try again")
	}
	if after == nil {
		return os.Remove(path)
	}
	f, err := os.CreateTemp(t.cfDir(), ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(after)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// The settings store owns validation, the run interlock, concurrent edit
// detection and mode-preserving atomic writes. Never rewrite the user JSON here.
type draft struct {
	store   *settings.Store
	request settings.SaveRequest
}

func (t *operator) prepare(ctx context.Context, data []byte, changes ...settings.Change) (draft, error) {
	store, err := settings.New(settings.Options{GlobalPath: t.userPath(), Schema: talos.SettingsSchema()})
	if err != nil {
		return draft{}, err
	}
	file := settings.FileDraft{File: "global", Path: t.userPath(), Changes: changes}
	if data != nil {
		file.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	d := draft{store: store, request: settings.SaveRequest{Files: []settings.FileDraft{file}}}
	result, err := store.Check(ctx, d.request)
	if err != nil {
		return draft{}, err
	}
	for _, p := range result.Problems {
		if p.Severity == "error" {
			return draft{}, errors.New(p.Message)
		}
	}
	return d, nil
}

func (t *operator) apply(ctx context.Context, d draft, before, after []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if before != nil || after != nil {
		if err := t.backup(before); err != nil {
			return err
		}
		if err := t.replace(before, after); err != nil {
			return err
		}
	}
	if d.store != nil {
		if _, err := d.store.Save(ctx, d.request); err != nil {
			if after != nil {
				err = errors.Join(err, t.replace(after, before))
			}
			return err
		}
	}
	return nil
}

func (t *operator) binary() (string, error) {
	bin, err := t.lookup("cloudflared")
	if err != nil || !filepath.IsAbs(bin) || strings.ContainsAny(bin, "\r\n") {
		return "", errors.New("cloudflared is not on PATH")
	}
	return bin, nil
}

// Do not embed bytes.Buffer: its promoted ReadFrom bypasses Write's limit.
type limitedOutput struct{ buf bytes.Buffer }

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > maxBytes-w.buf.Len() {
		return 0, errors.New("cloudflared output too large")
	}
	return w.buf.Write(p)
}

func (t *operator) cloudflared(ctx context.Context, bin string, args ...string) ([]byte, error) {
	limit := 120 * time.Second
	if args[0] == "info" {
		limit = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"tunnel"}, args...)...)
	cmd.Dir = t.cfDir()
	cmd.Env = []string{"HOME=" + t.home, "PATH=" + os.Getenv("PATH")}
	cmd.WaitDelay = time.Second
	var out limitedOutput
	if args[0] == "login" {
		// Login is interactive only on explicit setup: show the operator the URL.
		cmd.Stdout, cmd.Stderr = t.errOut, t.errOut
	} else {
		cmd.Stdout = &out
	}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("cloudflared tunnel %s failed", args[0])
	}
	return out.buf.Bytes(), nil
}

func (t *operator) serviceInstructions(bin string, port int) {
	fmt.Fprintln(t.out, "Next, run these yourself (Talos never runs sudo):")
	if runtime.GOOS == "darwin" {
		const plist = "~/Library/LaunchAgents/com.cloudflare.cloudflared.plist"
		path, _ := json.Marshal(bin)
		quoted := strings.ReplaceAll(string(path), "'", "'\\''")
		fmt.Fprintln(t.out, "  cloudflared service install")
		fmt.Fprintf(t.out, "  plutil -replace ProgramArguments -json '[%s, \"tunnel\", \"--no-autoupdate\", \"run\"]' %s\n", quoted, plist)
		fmt.Fprintf(t.out, "  launchctl bootout gui/%d/com.cloudflare.cloudflared\n  launchctl bootstrap gui/%d %s\n", os.Getuid(), os.Getuid(), plist)
	} else {
		fmt.Fprintln(t.out, "  sudo cloudflared service install")
	}
	fmt.Fprintf(t.out, "  talos ui --stop, then talos ui (or restart its service) so the dashboard answers on port %d\n  talos tunnel verify\n", port)
}

func restart() string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("launchctl kickstart -k gui/%d/dev.talos.ui", os.Getuid())
	}
	return "systemctl --user restart talos-ui.service"
}
