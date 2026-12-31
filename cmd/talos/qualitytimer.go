package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func qualityKey(path string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(path)))[:16] }

func qualityWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".quality-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func qualityRead(path string, max int64, private bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > max || private && (info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1) {
		return nil, errors.New("refusing unsafe quality file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return nil, errors.New("quality file too large")
	}
	return b, err
}

type qualityTimer struct {
	paths            []string
	home, root, user string
	exec             func(context.Context, string, ...string) error
}

func qualityAbsolute(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsFunc(path, func(c rune) bool { return c < 32 || c == 127 })
}
func qualityUnits(platform, root, home, user, xdg string) (qualityTimer, error) {
	t := qualityTimer{home: home, user: user, root: root, exec: qualityManager}
	if !qualityAbsolute(root) || !qualityAbsolute(user) || !qualityAbsolute(home) {
		return t, errors.New("quality paths must be absolute without control characters")
	}
	key, scope := qualityKey(root), qualityKey(home)
	switch platform {
	case "darwin":
		t.paths = []string{filepath.Join(user, "Library/LaunchAgents/dev.talos.quality."+key+"."+scope+".plist")}
	case "linux":
		if xdg == "" {
			xdg = filepath.Join(user, ".config")
		}
		if !qualityAbsolute(xdg) {
			return t, errors.New("unsafe XDG_CONFIG_HOME")
		}
		stem := filepath.Join(xdg, "systemd/user/talos-quality-"+key+"-"+scope)
		t.paths = []string{stem + ".timer", stem + ".service"}
	default:
		return t, errors.New("quality wakeups require macOS launchd or Linux systemd --user")
	}
	return t, nil
}
func qualityManager(parent context.Context, program string, args ...string) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	err := cmd.Run()
	var exit *exec.ExitError
	if program == "/bin/launchctl" && args[0] == "bootout" && errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 113) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s %s failed: %w", filepath.Base(program), args[0], err)
	}
	return nil
}
func (t qualityTimer) contents(exe, at string) ([][]byte, error) {
	clock, err := time.Parse("15:04", at)
	if err != nil || len(at) != 5 || !qualityAbsolute(exe) {
		return nil, errors.New("unsafe quality wakeup")
	}
	path := "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	if !strings.Contains(t.user, ":") {
		path += ":" + filepath.Join(t.user, ".local/bin")
	}
	if len(t.paths) == 1 {
		label := strings.TrimSuffix(filepath.Base(t.paths[0]), ".plist")
		text := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>quality</string><string>due</string></array>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>TALOS_HOME</key><string>%s</string></dict>
<key>StartCalendarInterval</key><dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
<key>Umask</key><integer>63</integer></dict></plist>
`, label, html.EscapeString(exe), html.EscapeString(t.root), html.EscapeString(path), html.EscapeString(t.home), clock.Hour(), clock.Minute())
		return [][]byte{[]byte(text)}, nil
	}
	quote := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
	}
	cwd := strings.ReplaceAll(t.root, "%", "%%")
	if strings.HasSuffix(cwd, " ") || strings.HasSuffix(cwd, `\`) {
		cwd += "/"
	}
	timer := "[Unit]\nDescription=Talos quality wakeup\n\n[Timer]\nOnCalendar=*-*-* " + at + ":00\nPersistent=true\nAccuracySec=1s\n\n[Install]\nWantedBy=timers.target\n"
	service := fmt.Sprintf("[Unit]\nDescription=Talos quality due\n\n[Service]\nType=oneshot\nWorkingDirectory=%s\nEnvironment=%s\nEnvironment=%s\nExecStart=%s quality due\nUMask=0077\n", cwd, quote("PATH="+path), quote("TALOS_HOME="+t.home), quote(strings.ReplaceAll(exe, "$", "$$")))
	return [][]byte{[]byte(timer), []byte(service)}, nil
}
func (t qualityTimer) existing() (map[string][]byte, error) {
	old := map[string][]byte{}
	for _, path := range t.paths {
		b, err := qualityRead(path, 128<<10, true)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		owned := bytes.HasPrefix(b, []byte("[Unit]\nDescription=Talos quality "))
		if len(t.paths) == 1 {
			owned = bytes.Contains(b, []byte("<string>"+strings.TrimSuffix(filepath.Base(path), ".plist")+"</string>")) && bytes.Contains(b, []byte("<string>quality</string>")) && bytes.Contains(b, []byte("<string>due</string>"))
		}
		if !owned {
			return nil, errors.New("refusing to change an unrelated unit")
		}
		old[path] = b
	}
	return old, nil
}
func (t qualityTimer) change(ctx context.Context, at string) (err error) {
	old, err := t.existing()
	if err != nil {
		return err
	}
	install := at != ""
	if !install && len(old) == 0 {
		return nil
	}
	first := t.paths[0]
	unit := filepath.Base(first)
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	run := func(args ...string) error {
		if len(t.paths) == 1 {
			return t.exec(ctx, "/bin/launchctl", args...)
		}
		return t.exec(ctx, "/usr/bin/systemctl", append([]string{"--user"}, args...)...)
	}
	if !install {
		if len(t.paths) == 1 {
			err = run("bootout", domain+"/"+strings.TrimSuffix(unit, ".plist"))
		} else if old[first] != nil {
			err = run("disable", "--now", unit)
		}
		if err != nil {
			return err
		}
		for _, file := range t.paths {
			if old[file] != nil {
				if err := os.Remove(file); err != nil {
					return err
				}
			}
		}
		if len(t.paths) > 1 {
			return run("daemon-reload")
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	contents, err := t.contents(exe, at)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(first), 0700); err != nil {
		return err
	}
	var changed []string
	var unloaded, reloaded, enabled bool
	defer func() {
		if err == nil {
			return
		}
		ctx = context.WithoutCancel(ctx)
		if enabled && old[first] == nil {
			err = errors.Join(err, run("disable", "--now", unit))
		}
		for _, file := range changed {
			if old[file] == nil {
				err = errors.Join(err, os.Remove(file))
			} else {
				err = errors.Join(err, qualityWrite(file, old[file]))
			}
		}
		if unloaded {
			err = errors.Join(err, run("bootstrap", domain, first))
		}
		if reloaded {
			err = errors.Join(err, run("daemon-reload"))
			if enabled && old[first] != nil {
				err = errors.Join(err, run("restart", unit))
			}
		}
	}()
	for i, file := range t.paths {
		if !bytes.Equal(old[file], contents[i]) {
			if err = qualityWrite(file, contents[i]); err != nil {
				return err
			}
			changed = append(changed, file)
		}
	}
	if len(t.paths) == 1 {
		if old[first] != nil {
			if err = run("bootout", domain+"/"+strings.TrimSuffix(unit, ".plist")); err != nil {
				return err
			}
			unloaded = true
		}
		return run("bootstrap", domain, first)
	}
	if err = run("daemon-reload"); err != nil {
		return err
	}
	reloaded = true
	if err = run("enable", unit); err != nil {
		return err
	}
	enabled = true
	return run("restart", unit)
}

func localQualityTimer(root, home string) (qualityTimer, error) {
	return qualityUnits(runtime.GOOS, root, home, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"))
}
