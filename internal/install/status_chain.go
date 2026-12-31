package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const statusUsage = `usage: talos statusline wire [<user-settings> [<installed-executable>]]
       talos statusline undo [<user-settings>]
       talos statusline chain <claude|cursor|antigravity> <backup-digest> [<v0.29.0-wrapper>]`

// Statusline exposes setup and the generated hook. The chain does not accept
// command strings, settings paths, executables or directories from its caller.
func Statusline(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, statusUsage)
		return 0
	}
	if (len(args) == 3 || len(args) == 4) && args[0] == "chain" {
		// The wrapper's path is there for the v0.29.0 installer to find. Its name
		// is checked, and the file is never opened.
		if !slices.Contains([]string{"claude", "cursor", "antigravity"}, args[1]) || !statusDigest(args[2]) ||
			len(args) == 4 && (!filepath.IsAbs(args[3]) || filepath.Base(args[3]) != filepath.Base(Options{}.statusHook(args[1]).legacy)) {
			fmt.Fprintln(errOut, statusUsage)
			return 2
		}
		// Use the absolute running executable, including for a custom install
		// whose harness did not inherit TALOS_HOME. Never search PATH.
		program, err := os.Executable()
		if err != nil || !filepath.IsAbs(program) {
			return 0
		}
		o := Options{Executable: program, Home: filepath.Dir(filepath.Dir(program)), UserHome: os.Getenv("HOME")}
		o.statusHook(args[1]).run(ctx, args[2], in, out)
		return 0
	}
	if len(args) == 0 || !(args[0] == "wire" && len(args) <= 3 || args[0] == "undo" && len(args) <= 2) {
		fmt.Fprintln(errOut, statusUsage)
		return 2
	}
	o, err := parse([]string{"--global", "--harness", "claude"}, out, errOut)
	if err != nil {
		statusNotice(out, "notice: statusLine: %v", err)
		return 0
	}
	o.Undo = args[0] == "undo"
	slot := os.Getenv("TALOS_STATUSLINE_SLOT")
	if slot == "" {
		slot = "claude"
	}
	h := o.statusHook(slot)
	if h.settings == "" || len(args) >= 2 && args[1] != h.settings || len(args) == 3 && args[2] != o.Executable {
		statusNotice(out, "notice: only the user settings and the installed Talos executable may be wired; left unchanged")
		return 0
	}
	if !o.Undo {
		if !trustedStatusExecutable(o.Executable) {
			statusNotice(out, "notice: install the Talos executable first: talos install --global")
			return 0
		}
	}
	if err := ctx.Err(); err != nil {
		return 1
	}
	if err := h.update(); err != nil {
		statusNotice(out, "notice: %s statusLine: %v", h.slot, err)
	}
	return 0
}

func trustedStatusExecutable(path string) bool {
	if parentDir(path, false) != nil {
		return false
	}
	for _, name := range []string{path, filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		st, err := os.Lstat(name)
		if err != nil || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return false
		}
		if name == path && (!st.Mode().IsRegular() || st.Mode().Perm()&0100 == 0) {
			return false
		}
	}
	return true
}

func statusTimeout() time.Duration {
	v := os.Getenv("TALOS_STATUSLINE_TIMEOUT_S")
	if v == "" || strings.Trim(v, "0123456789") != "" {
		return 2 * time.Second
	}
	if len(v) > 2 {
		return 10 * time.Second
	}
	n, _ := strconv.Atoi(v)
	return time.Duration(min(10, max(1, n))) * time.Second
}

func (h statusHook) run(ctx context.Context, id string, in io.Reader, out io.Writer) {
	const maxInput = 8 << 20
	data, err := io.ReadAll(io.LimitReader(in, maxInput+1))
	if err != nil || len(data) > maxInput {
		return
	}
	var original string
	if os.Getenv("TALOS_STATUSLINE_CHAIN") == "" {
		// Bind execution to the exact object saved from the user's own hook.
		// A replaced backup, even one containing valid JSON, is not approved.
		if raw, mode, err := readStatusFile(h.backup); err == nil && mode&0077 == 0 && digest(raw) == id {
			original = h.original(raw)
		}
	}
	limit := statusTimeout()
	var prior chan []byte
	if original != "" {
		prior = make(chan []byte, 1)
		go func() {
			prior <- statusPart(ctx, limit, data, "", "/bin/sh", "-c", original)
		}()
	}
	line := statusPart(ctx, limit, data, h.Home, h.Executable, "status", "--line")
	if prior != nil {
		printStatusRows(out, <-prior)
	}
	printStatusRows(out, line)
}

func printStatusRows(out io.Writer, data []byte) {
	if data = bytes.TrimRight(data, "\n"); len(data) != 0 {
		out.Write(data)
		io.WriteString(out, "\n")
	}
}

// Drain even a noisy command without keeping unbounded output in memory.
type statusRows struct{ buf bytes.Buffer }

func (b *statusRows) Write(p []byte) (int, error) {
	const maxRows = 1 << 20
	if b.buf.Len() < maxRows {
		b.buf.Write(p[:min(len(p), maxRows-b.buf.Len())])
	}
	return len(p), nil
}

func statusPart(ctx context.Context, limit time.Duration, data []byte, home, program string, args ...string) []byte {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var rows statusRows
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), "TALOS_STATUSLINE_CHAIN=1")
	if home != "" {
		cmd.Env = append(cmd.Env, "TALOS_HOME="+home)
	}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(data), &rows
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 100 * time.Millisecond
	// Both commands may have useful rows even if their exit code is nonzero.
	_ = cmd.Run()
	return rows.buf.Bytes()
}
