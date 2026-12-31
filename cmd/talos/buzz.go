package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
)

// Buzz appends untrusted argv to a fixed command. Never forward that slice
// to the main parser, including its help and global-option handling.
func runBuzz(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	say := func(line string) { fmt.Fprintln(stdout, "talos-buzz "+line) }
	refuse := func(reason string) int { say("error=" + reason); return 2 }
	if len(args) < 2 || len(args) > 3 {
		return refuse("usage")
	}
	verb, slug := args[0], args[1]
	switch verb {
	case "open":
	case "open-url":
		if len(args) != 3 {
			return refuse("usage")
		}
	case "redraw", "refresh", "forget":
		if len(args) != 2 {
			return refuse("usage")
		}
	default:
		return refuse("usage")
	}
	if len(slug) > 200 || !utf8.ValidString(slug) || !filepath.IsLocal(slug) || filepath.Clean(slug) != slug || strings.ContainsFunc(slug, unicode.IsControl) {
		return refuse("bad-slug")
	}
	home, err := filepath.Abs(projectmap.Home(nil))
	if err != nil || (os.Getenv("TALOS_HOME") == "" && os.Getenv("HOME") == "") || !uiAbsolute(home) || uiDirectory(home, false, true) != nil {
		return refuse("registry-unreadable")
	}
	entries, err := projectmap.MissionEntries(home)
	if err != nil {
		return refuse("registry-unreadable")
	}
	e, ok := entries[slug]
	if !ok {
		if _, err := os.Lstat(filepath.Join(home, "maps", "index.json")); err != nil {
			return refuse("registry-unreadable")
		}
		return refuse("unknown-slug")
	}
	if !uiAbsolute(e.Root) || uiDirectory(e.Root, false, true) != nil || !buzzCheckout(filepath.Join(e.Root, ".git")) {
		return refuse("root-invalid")
	}
	if e.Config != "" && (uiDirectory(filepath.Dir(e.Config), false, false) != nil || !buzzRegular(e.Config)) {
		return refuse("config-invalid")
	}
	if (verb == "open" || verb == "open-url" || verb == "refresh") && e.File == "" {
		return refuse("file-invalid")
	}
	if ctx.Err() != nil {
		say("failed reason=failed detail=interrupted")
		return 1
	}
	if verb == "open" || verb == "open-url" {
		var link, token, done string
		if verb == "open" {
			page := "/map/" + e.File
			if len(args) == 3 {
				page = buzzPage(args[2], entries)
			}
			if page == "" {
				return refuse("bad-page")
			}
			origin, key := buzzDashboard(ctx, home, e)
			if origin == "" || key == "" {
				say("failed reason=dashboard-unavailable")
				return 1
			}
			link, token, done = origin+page+"?t="+key, key, "opened="+page
		} else {
			link, done = args[2], "opened-url"
			if !buzzURL(link) {
				return refuse("bad-url")
			}
			if !buzzNeed(e.Raw, link) {
				page, err := projectmap.Read(home, slug)
				if err != nil || !buzzHref(page, link) {
					return refuse("url-not-on-map")
				}
			}
		}
		if detail := buzzOpen(ctx, link, token); detail != "" {
			say("failed reason=failed detail=" + detail)
			return 1
		}
		say("done " + done)
		return 0
	}

	var claim *buzzClaim
	switch verb {
	case "refresh":
		var busy, reason string
		claim, busy, reason = buzzAcquire(ctx, home, e.File)
		if reason != "" {
			return refuse(reason)
		}
		if busy != "" {
			say("busy since=" + busy)
			return 0
		}
		say("phase=reading")
	case "redraw":
		say("phase=render")
	}
	result := buzzMap(ctx, verb, slug, home, e)
	if claim != nil {
		claim.finish(result)
	}
	if !result.OK {
		say("failed reason=" + result.Reason + " detail=" + result.Detail)
		return 1
	}
	if verb == "forget" {
		say("done forgot=" + slug)
	} else {
		line := "done map=" + result.path
		if result.Detail != "" {
			line += " " + result.Detail
		}
		say(line)
	}
	return 0
}

func buzzSafeFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && info.Mode().Perm()&0022 == 0 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

func buzzRegular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && buzzSafeFile(info) && info.Mode().Perm()&0400 != 0
}

func buzzCheckout(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return uiDirectory(path, false, true) == nil
	}
	// A linked worktree has a gitfile, not a directory.
	return buzzSafeFile(info) && info.Mode().Perm()&0400 != 0
}

func buzzPage(page string, entries map[string]mission.Entry) string {
	if page == "/" || page == "/global" {
		return page
	}
	if key, ok := strings.CutPrefix(page, "/project/"); ok {
		// Rebuild from the validated registry key, never the encoded argument.
		key, err := url.PathUnescape(key)
		if _, found := entries[key]; err == nil && found {
			return "/project/" + key
		}
	}
	if leaf, ok := strings.CutPrefix(page, "/map/"); ok && leaf != "" {
		for _, e := range entries {
			if e.File == leaf {
				return "/map/" + e.File
			}
		}
	}
	return ""
}

// A child never inherits a checkout selector or an ambient config override.
// Provider credentials stay available to map --refresh, not the browser.
func buzzCommand(ctx context.Context, home string, e mission.Entry, args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		return nil, os.ErrInvalid
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = e.Root
	cmd.Env = []string{"PATH=" + uiServicePath, "HOME=" + os.Getenv("HOME"), "TALOS_HOME=" + home, "GIT_TERMINAL_PROMPT=0"}
	if e.Config != "" {
		cmd.Env = append(cmd.Env, "PIPELINE_CONFIG="+e.Config)
	}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		switch key {
		case "LANG", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "TALOS_SETTINGS_IDLE_S", "TALOS_FLEET_DIR":
			cmd.Env = append(cmd.Env, item)
		default:
			if len(args) == 2 && args[1] == "--refresh" && !strings.HasPrefix(key, "TALOS_") && !strings.HasPrefix(key, "PIPELINE_") && !strings.HasPrefix(key, "GIT_") && key != "PATH" && key != "HOME" && key != "PWD" {
				cmd.Env = append(cmd.Env, item)
			}
		}
	}
	return cmd, nil
}

func buzzDashboard(ctx context.Context, home string, e mission.Entry) (string, string) {
	if origin, key, _ := dashboard.StatusAddress(home); origin != "" {
		return origin, key
	}
	lock, err := buzzGuard(filepath.Join(home, "ui.start.lock"), true)
	if err != nil {
		return "", ""
	}
	defer lock.Close()
	// Share the statusline's start lock. The detached child inherits the
	// flock so a caller timing out cannot cause a second concurrent start.
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		if origin, key, _ := dashboard.StatusAddress(home); origin != "" {
			return origin, key
		}
		cmd, err := buzzCommand(context.Background(), home, e, "ui", "--no-open", "--repo", e.Root)
		if err != nil || ctx.Err() != nil {
			return "", ""
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.ExtraFiles = []*os.File{lock}
		if cmd.Start() != nil {
			return "", ""
		}
		_ = cmd.Process.Release()
	} else if err != syscall.EWOULDBLOCK {
		return "", ""
	}
	seconds, err := strconv.Atoi(os.Getenv("TALOS_BUZZ_UI_WAIT_S"))
	if err != nil {
		seconds = 20
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(min(max(seconds, 1), 60))*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ""
		case <-tick.C:
			if origin, key, _ := dashboard.StatusAddress(home); origin != "" {
				return origin, key
			}
		}
	}
}

func buzzOpen(ctx context.Context, link, token string) string {
	opener := "/usr/bin/xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "/usr/bin/open"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, opener, link)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	for _, key := range []string{"HOME", "LANG", "DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "XDG_CURRENT_DESKTOP", "DBUS_SESSION_BUS_ADDRESS"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	var diag buzzBuffer
	cmd.Stderr, cmd.WaitDelay = &diag, time.Second
	// A browser may keep the opener's stderr pipe open after a successful
	// exit. WaitDelay closes that pipe; it isn't an opener failure.
	if err := cmd.Run(); err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return ""
	}
	text := diag.String()
	if token != "" {
		text = strings.ReplaceAll(text, token, "***")
	}
	if !diag.overflow {
		if detail := buzzDetail(text); detail != "" {
			return detail
		}
	}
	return "opener failed"
}

// Drain both pipes without letting a noisy helper grow memory without bound.
type buzzBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *buzzBuffer) Write(data []byte) (int, error) {
	n := min(len(data), (64<<10)-b.buf.Len())
	b.buf.Write(data[:n])
	if n != len(data) {
		b.overflow = true
	}
	return len(data), nil
}
func (b *buzzBuffer) String() string { return b.buf.String() }

func buzzDetail(text string) string {
	for len(text) > 0 {
		i := strings.LastIndexAny(text, "\r\n")
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				return -1
			}
			return r
		}, text[i+1:]))
		if line != "" {
			if utf8.RuneCountInString(line) > 200 {
				return string([]rune(line)[:200])
			}
			return line
		}
		if i < 0 {
			break
		}
		text = text[:i]
	}
	return ""
}

var (
	buzzAuth    = regexp.MustCompile(`(?i)gh auth login|az login|http[ /:]*(401|403)\b`)
	buzzNetwork = regexp.MustCompile(`(?i)connection|timed? ?out|timeout|dns|could not resolve|name resolution|no such host|unreachable|no route`)
	buzzState   = regexp.MustCompile(`(?m)^stop reason=state-unavailable( detail=[a-z0-9:._-]+)?$`)
	buzzWarning = regexp.MustCompile(`(?m)^warn reason=merged-unavailable$`)
)

func buzzMap(ctx context.Context, verb, slug, home string, e mission.Entry) buzzResult {
	args := []string{"map"}
	switch verb {
	case "refresh":
		args = append(args, "--refresh")
	case "forget":
		args = append(args, "--forget", slug)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd, err := buzzCommand(ctx, home, e, args...)
	if err != nil {
		return buzzResult{Reason: "failed", Detail: "executable unavailable"}
	}
	var out, diag buzzBuffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &diag, time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err = cmd.Run()
	if ctx.Err() != nil {
		return buzzResult{Reason: "failed", Detail: "map interrupted"}
	}
	if out.overflow || diag.overflow {
		return buzzResult{Reason: "failed", Detail: "output too large"}
	}
	code := 0
	if err != nil {
		if cmd.ProcessState == nil {
			return buzzResult{Reason: "failed", Detail: "map unavailable"}
		}
		code = max(1, cmd.ProcessState.ExitCode())
	}
	return buzzClassify(verb, code, out.String(), diag.String())
}

func buzzClassify(verb string, code int, out, diag string) buzzResult {
	var path string
	for line := range strings.SplitSeq(out, "\n") {
		if value, ok := strings.CutPrefix(line, "map="); ok && uiAbsolute(value) {
			path = value
		}
	}
	if code == 0 && (verb == "forget" || path != "") {
		r := buzzResult{OK: true, Reason: "ok", path: path}
		if verb == "refresh" && (buzzWarning.MatchString(out) || buzzWarning.MatchString(diag)) {
			r.Detail = "warn=merged-unavailable"
		}
		return r
	}
	r := buzzResult{Reason: "failed", Detail: buzzDetail(diag)}
	switch {
	case buzzAuth.MatchString(diag):
		r.Reason = "auth"
	case buzzState.MatchString(out):
		r.Reason = "state-unavailable"
	case buzzNetwork.MatchString(diag):
		r.Reason = "network"
	}
	if r.Detail == "" {
		r.Detail = "no map path"
		if code != 0 {
			r.Detail = fmt.Sprintf("exit %d", code)
		}
	}
	return r
}
