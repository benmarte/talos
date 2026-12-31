package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/edge"
	"github.com/benmarte/talos/internal/projectmap"
)

func statusLink(target, label string) string {
	u, err := url.Parse(target)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || strings.ContainsFunc(target, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) || !unicode.IsPrint(c) }) {
		return ""
	}
	return " · \x1b]8;;" + target + "\x1b\\" + label + "\x1b]8;;\x1b\\"
}

func statusLinks(top string, own bool, cfg *config.Config, git func(...string) string) string {
	get := func(key string) string { v, _ := cfg.Text(key); return v }
	// Where the user's settings would be: a home without that file is complete,
	// and its dashboard follows the documented defaults.
	home := os.Getenv("TALOS_HOME")
	if home == "" && os.Getenv("HOME") != "" {
		home = filepath.Join(os.Getenv("HOME"), ".talos")
	}
	home = filepath.Clean(home)
	dash := " · dashboard: talos ui"
	if filepath.IsAbs(home) {
		origin, token, stopped := dashboard.StatusAddress(home)
		switch {
		case origin != "" && token != "":
			path := "/"
			if entries, err := projectmap.Entries(home); err == nil {
				for slug, e := range entries {
					if e.Root == top && e.File != "" && filepath.IsLocal(slug) && filepath.Clean(slug) == slug {
						path = "/map/" + url.PathEscape(e.File)
						break
					}
				}
			}
			dash = statusLink(origin+path+"?t="+url.QueryEscape(token), "dashboard ↗")
		case stopped:
			dash = " · dashboard: stopped (talos ui)"
		case own && get("dashboard.autostart") != "false" && len(cfg.LoadErrors()) == 0:
			// The same answer as the server that would start: one file, one default.
			port, _, err := edge.Local(filepath.Join(home, "talos.pipeline.json"))
			if err != nil {
				dash = " · dashboard: correct dashboard.port"
			} else if statusPortBusy(port) {
				dash = fmt.Sprintf(" · dashboard: port %d busy", port)
			} else if startStatusUI(top, home) {
				dash = " · dashboard: starting"
			}
		}
	}
	if get("board.enabled") == "false" {
		return dash
	}
	if link := statusLink(get("board.url"), "board ↗"); link != "" {
		return dash + link
	}
	var target string
	switch get("vcs.provider") {
	case "azure":
		org := strings.TrimRight(get("vcs.azure.org_url"), "/")
		project, team, name := get("vcs.azure.project"), get("board.azure_team"), get("board.azure_board")
		if org != "" && project != "" && team != "" && name != "" {
			target = org + "/" + url.PathEscape(project) + "/_boards/board/t/" + url.PathEscape(team) + "/" + url.PathEscape(name)
		}
	case "gitlab":
		remote := git("remote", "get-url", "origin")
		if !strings.Contains(remote, "://") {
			if host, path, ok := strings.Cut(remote, ":"); ok {
				remote = "ssh://" + host + "/" + path
			}
		}
		if u, err := url.Parse(remote); err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "ssh") {
			if u.Scheme == "ssh" {
				u.Scheme, u.Host = "https", u.Hostname()
			}
			u.User, u.RawQuery, u.Fragment, u.RawPath = nil, "", "", ""
			u.ForceQuery = false
			u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git") + "/-/boards"
			target = u.String()
		}
	}
	return dash + statusLink(target, "board ↗")
}

var statusPortBusy = func(port int) bool {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		return true
	}
	listener.Close()
	return false
}

// The child inherits the nonblocking lock. Repeated prompt draws cannot
// create a burst of children before the first server publishes its record.
var startStatusUI = func(top, home string) bool {
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		return false
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return false
	}
	dir, err := os.Lstat(home)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0022 != 0 || dir.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return false
	}
	lock, err := os.OpenFile(filepath.Join(home, "ui.start.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return false
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err == syscall.EWOULDBLOCK
	}
	if origin, _, stopped := dashboard.StatusAddress(home); origin != "" || stopped {
		return false
	}
	cmd := exec.Command(exe, "ui", "--service", "--no-open")
	cmd.Dir = top
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_TERMINAL_PROMPT=0"}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if slices.Contains([]string{"TALOS_FLEET_DIR", "TALOS_SETTINGS_IDLE_S", "LANG", "TMPDIR"}, key) {
			cmd.Env = append(cmd.Env, item)
		}
	}
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return false
	}
	_ = cmd.Process.Release()
	return true
}
