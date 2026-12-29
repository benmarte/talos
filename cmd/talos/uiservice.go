package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	uiLabel       = "dev.talos.ui"
	uiUnit        = "talos-ui.service"
	uiServicePath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	// uiCopy is the dashboard's own program on macOS, beside the CLI in
	// TALOS_HOME/bin: one path that only `ui --install-service` changes.
	uiCopy     = "talos-ui"
	uiCodesign = "/usr/bin/codesign"
)

type uiService struct {
	userHome, home, unit, program, domain string
	exec                                  func(context.Context, string, ...string) (string, error)
	// fleet is an explicit TALOS_FLEET_DIR to hand the service, "" for none:
	// without one the service finds the default share from HOME (#1713).
	fleet string
	// codesign runs /usr/bin/codesign (macOS only; nil on Linux).
	codesign func(context.Context, ...string) (string, error)
	// removal bounds the wait for launchd to finish removing a booted-out
	// job, polled every removalPoll (zero: the defaults below; tests inject).
	removal, removalPoll time.Duration
}

const (
	// launchd gives a job's process ExitTimeOut (20 s by default) to exit
	// before it kills it; the bound covers that.
	uiRemoval     = 30 * time.Second
	uiRemovalPoll = 100 * time.Millisecond
)

// errUIRemoving: launchd still listed the job when the wait ran out.
var errUIRemoving = errors.New("launchd did not finish removing the dashboard service")

// withFleet takes an explicit TALOS_FLEET_DIR from the installing shell: an
// absolute folder, or "off" (also for an empty value) to keep the service's
// dashboard out of the share.
func (s uiService) withFleet(lookup func(string) (string, bool)) (uiService, error) {
	value, set := lookup("TALOS_FLEET_DIR")
	switch {
	case !set:
	case value == "" || value == "off":
		s.fleet = "off"
	case uiAbsolute(value):
		s.fleet = value
	default:
		return s, errors.New("expected an absolute TALOS_FLEET_DIR without control characters, or off")
	}
	return s, nil
}

func runUIService(ctx context.Context, install bool, stdout, stderr io.Writer) int {
	s, err := newUIService(runtime.GOOS, os.Getenv("HOME"), os.Getenv("TALOS_HOME"), os.Getenv("XDG_CONFIG_HOME"))
	if err == nil {
		s, err = s.withFleet(os.LookupEnv)
	}
	var exe string
	if err == nil && install {
		// Check the account before creating even the parent directories.
		if err = s.checkAccount(); err != nil {
			fmt.Fprintln(stderr, "ui:", err)
			return 1
		}
		exe, err = os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
	}
	if err == nil {
		err = s.change(ctx, exe, stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, "ui:", err)
		return 1
	}
	return 0
}

func uiAbsolute(path string) bool {
	return filepath.IsAbs(path) && path != "/" && filepath.Clean(path) == path && utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
}

func newUIService(platform, userHome, home, xdg string) (uiService, error) {
	if home == "" {
		home = filepath.Join(userHome, ".talos")
	}
	s := uiService{userHome: userHome, home: home}
	if !uiAbsolute(userHome) || !uiAbsolute(home) {
		return s, errors.New("expected absolute HOME and TALOS_HOME without control characters")
	}
	switch platform {
	case "darwin":
		s.unit = filepath.Join(userHome, "Library/LaunchAgents", uiLabel+".plist")
		s.domain = fmt.Sprintf("gui/%d", os.Getuid())
		s.program = "/bin/launchctl"
		s.codesign = s.sign
	case "linux":
		if xdg == "" {
			xdg = filepath.Join(userHome, ".config")
		}
		if !uiAbsolute(xdg) {
			return s, errors.New("unsafe XDG_CONFIG_HOME")
		}
		s.unit = filepath.Join(xdg, "systemd/user", uiUnit)
		s.program = "/usr/bin/systemctl"
	default:
		return s, errors.New("no service manager found (launchd or systemd --user)")
	}
	s.exec = s.invoke
	return s, nil
}

func (s uiService) checkAccount() error {
	account, err := user.Current()
	if err != nil || account.HomeDir != s.userHome {
		return errors.New("HOME must match the service manager's user")
	}
	return nil
}

// Never pass the invoking project's PATH, config overrides, bus address or
// credentials to a manager. Its diagnostics (including launchctl's environment
// dump) are not suitable for the terminal or the dashboard log either.
func (s uiService) invoke(parent context.Context, program string, args ...string) (string, error) {
	if err := s.checkAccount(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + s.userHome, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	action := args[0]
	if action == "--user" {
		action = args[1]
		cmd.Env = append(cmd.Env, fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d", os.Getuid()), "XDG_CONFIG_HOME="+filepath.Dir(filepath.Dir(filepath.Dir(s.unit))))
	}
	var output bytes.Buffer
	if action == "show" || action == "print" {
		cmd.Stdout = &output
	}
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("no service manager found (launchd or systemd --user)")
		}
		if errors.As(err, &exit) {
			if action == "print" && (exit.ExitCode() == 113 || exit.ExitCode() == 3) {
				return "", os.ErrNotExist
			}
			if action == "show" && exit.ExitCode() == 4 {
				// A running unit whose fragment was deleted isn't absent.
				return output.String(), nil
			}
		}
		return "", fmt.Errorf("%s %s failed", filepath.Base(program), action)
	}
	return output.String(), nil
}

func (s uiService) manager(ctx context.Context, args ...string) (string, error) {
	if s.domain == "" {
		args = append([]string{"--user"}, args...)
	}
	return s.exec(ctx, s.program, args...)
}

func (s uiService) run(ctx context.Context, args ...string) error {
	_, err := s.manager(ctx, args...)
	return err
}

func (s uiService) contents(exe string) []byte {
	log := filepath.Join(s.home, "logs/ui.log")
	fleetKey, fleetLine := "", ""
	if s.fleet != "" {
		fleetKey = "<key>TALOS_FLEET_DIR</key><string>" + html.EscapeString(s.fleet) + "</string>"
	}
	if s.domain != "" {
		return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>ui</string><string>--no-open</string><string>--service</string></array>
<key>WorkingDirectory</key><string>/</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string><key>TALOS_HOME</key><string>%s</string>%s</dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>Umask</key><integer>63</integer>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, uiLabel, html.EscapeString(exe), uiServicePath, html.EscapeString(s.home), fleetKey, html.EscapeString(log), html.EscapeString(log))
	}
	quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
	if s.fleet != "" {
		fleetLine = "Environment=" + quote("TALOS_FLEET_DIR="+s.fleet) + "\n"
	}
	command := quote(exe)
	if strings.Contains(exe, "$") {
		command = ":" + command // Disable systemd environment expansion for this command.
	}
	log = strings.ReplaceAll(log, "%", "%%")
	return fmt.Appendf(nil, `[Unit]
Description=Talos dashboard (talos ui)

[Service]
Type=simple
WorkingDirectory=/
Environment="PATH=%s"
Environment=%s
%sExecStart=%s ui --no-open --service
Restart=on-failure
UMask=0077
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=default.target
`, uiServicePath, quote("TALOS_HOME="+s.home), fleetLine, command, log, log)
}

// A matching filename or label isn't ownership. Permit a moved/upgraded
// executable, but only our complete unit for this TALOS_HOME, with no edits.
func (s uiService) managed(data []byte) bool {
	var exe string
	if s.domain != "" {
		var plist struct {
			Args []string `xml:"dict>array>string"`
		}
		if xml.Unmarshal(data, &plist) != nil || len(plist.Args) == 0 {
			return false
		}
		exe = plist.Args[0]
	} else {
		_, command, _ := strings.Cut(string(data), "\nExecStart=")
		word, _, _ := strings.Cut(command, " ui --no-open --service\n")
		value, err := strconv.Unquote(strings.TrimPrefix(word, ":"))
		if err != nil {
			return false
		}
		exe = strings.ReplaceAll(value, "%%", "%")
	}
	// A unit written before #1713, without TALOS_FLEET_DIR, is ours too: the
	// next install writes the current one.
	bare := s
	bare.fleet = ""
	return uiAbsolute(exe) && (bytes.Equal(data, s.contents(exe)) || bytes.Equal(data, bare.contents(exe)))
}

// Check each component before creating the next. A sticky system temporary
// directory can be an ancestor, never the service's directory itself.
func uiDirectory(dir string, create, owned bool) error {
	if dir == "/" {
		return nil
	}
	if err := uiDirectory(filepath.Dir(dir), create, false); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	uid := info.Sys().(*syscall.Stat_t).Uid
	mode := info.Mode()
	if !info.IsDir() || uid != uint32(os.Getuid()) && (owned || uid != 0) ||
		mode&0022 != 0 && (owned || mode&os.ModeSticky == 0) ||
		owned && (mode.Perm()&0700 != 0700 || mode&(os.ModeSticky|os.ModeSetuid|os.ModeSetgid) != 0) {
		return fmt.Errorf("unsafe service directory: %s", dir)
	}
	return nil
}

func (s uiService) prepare(exe string) error {
	if !uiAbsolute(exe) {
		return errors.New("unsafe dashboard executable path")
	}
	if err := uiDirectory(filepath.Dir(exe), false, false); err != nil {
		return err
	}
	info, err := os.Lstat(exe)
	if err != nil {
		return err
	}
	uid := info.Sys().(*syscall.Stat_t).Uid
	if !info.Mode().IsRegular() || info.Mode()&0111 == 0 || info.Mode()&(0022|os.ModeSetuid|os.ModeSetgid) != 0 || uid != 0 && uid != uint32(os.Getuid()) {
		return errors.New("unsafe dashboard executable")
	}
	if err := uiDirectory(s.home, true, true); err != nil {
		return err
	}
	dir := filepath.Join(s.home, "logs")
	if err := uiDirectory(dir, true, true); err != nil {
		return err
	}
	logs, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer logs.Close()
	if err := logs.Chmod(0700); err != nil {
		return err
	}
	// Older dashboard logs may contain bootstrap URLs. Tighten, never
	// truncate them; do not chmod a link, device or another user's file.
	f, err := os.OpenFile(filepath.Join(dir, "ui.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("unsafe dashboard log")
	}
	return f.Chmod(0600)
}

func (s uiService) read() ([]byte, error) {
	data, err := qualityRead(s.unit, 128<<10, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !s.managed(data) {
		return nil, errors.New("refusing to change an unsafe or unrelated dashboard unit")
	}
	return data, nil
}

func (s uiService) expect(before []byte) error {
	now, err := s.read()
	if err != nil || !bytes.Equal(now, before) {
		return errors.New("dashboard unit changed during service operation")
	}
	return nil
}

func (s uiService) replace(before, after []byte) error {
	if err := s.expect(before); err != nil {
		return err
	}
	if bytes.Equal(before, after) {
		return nil
	}
	if after == nil {
		return os.Remove(s.unit)
	}
	return qualityWrite(s.unit, after)
}

type uiJob struct{ loaded, enabled, active bool }

// A stale job or a higher-priority fragment/drop-in can give the same name
// to a different service. Never stop, enable or restart it by name.
func (s uiService) job(ctx context.Context) (uiJob, error) {
	var text string
	var err error
	if s.domain != "" {
		text, err = s.manager(ctx, "print", s.domain+"/"+uiLabel)
	} else {
		text, err = s.manager(ctx, "show", "--property=LoadState,FragmentPath,DropInPaths,UnitFileState,ActiveState", uiUnit)
	}
	if errors.Is(err, os.ErrNotExist) {
		return uiJob{}, nil
	}
	if err != nil {
		return uiJob{}, err
	}
	if s.domain != "" {
		for line := range strings.SplitSeq(text, "\n") {
			if path, ok := strings.CutPrefix(line, "\tpath = "); ok && path == s.unit {
				return uiJob{loaded: true, active: true}, nil
			}
		}
	} else {
		fields := make(map[string]string)
		for line := range strings.SplitSeq(text, "\n") {
			if key, value, ok := strings.Cut(line, "="); ok {
				fields[key] = value
			}
		}
		if fields["LoadState"] == "not-found" && fields["FragmentPath"] == "" && fields["ActiveState"] == "inactive" {
			return uiJob{}, nil
		}
		file, active := fields["UnitFileState"], fields["ActiveState"]
		if fields["LoadState"] == "loaded" && fields["FragmentPath"] == s.unit && fields["DropInPaths"] == "" &&
			(file == "enabled" || file == "disabled") && (active == "active" || active == "inactive" || active == "failed") {
			return uiJob{loaded: true, enabled: file == "enabled", active: active == "active"}, nil
		}
	}
	return uiJob{}, errors.New("refusing to control a different or unrecognized dashboard job")
}

// removed waits until launchd no longer lists our job. `launchctl bootout`
// can return while launchd is still removing it (the process may take up to
// ExitTimeOut to exit), and a bootstrap of the same label then fails. Gone:
// nil. Still ours: wait, within the bound. Unreadable or another job: refuse.
// Nothing is retried: the caller bootstraps once, after this returns nil.
func (s uiService) removed(ctx context.Context) error {
	limit, every := s.removal, s.removalPoll
	if limit <= 0 {
		limit = uiRemoval
	}
	if every <= 0 {
		every = uiRemovalPoll
	}
	deadline := time.Now().Add(limit)
	for {
		job, err := s.job(ctx)
		if err != nil {
			return err
		}
		if !job.loaded {
			return nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return errUIRemoving
		}
		timer := time.NewTimer(min(every, left))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func refreshUIService(ctx context.Context, exe string) error {
	s, err := newUIService(runtime.GOOS, os.Getenv("HOME"), os.Getenv("TALOS_HOME"), os.Getenv("XDG_CONFIG_HOME"))
	if err == nil {
		s, err = s.withFleet(os.LookupEnv)
	}
	if err != nil {
		return err
	}
	return s.refresh(ctx, exe)
}

// Upgrade only a running, unmodified unit that points at the replaced
// binary. Never create a unit, enable a disabled job or clear a manual stop.
func (s uiService) refresh(ctx context.Context, exe string) error {
	if !operatorContext() {
		return errors.New("operator context required")
	}
	if _, err := os.Lstat(filepath.Join(s.home, "ui.stopped")); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(s.unit)
	if err := uiDirectory(dir, false, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another dashboard service operation is running")
	}
	before, err := s.read()
	if err == nil && s.domain != "" && before != nil && bytes.Equal(before, s.contents(s.copyPath())) {
		// Healthy, nothing to do. Never point the unit back at the CLI or
		// change its program: only `ui --install-service` updates the copy.
		return nil
	}
	if err != nil || !bytes.Equal(before, s.contents(exe)) {
		return err
	}
	job, err := s.job(ctx)
	if err != nil || !job.loaded || !job.active {
		return err
	}
	if err := s.expect(before); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(s.home, "ui.stopped")); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.domain != "" {
		return s.run(ctx, "kickstart", "-k", s.domain+"/"+uiLabel)
	}
	return s.run(ctx, "try-restart", uiUnit)
}

func (s uiService) change(ctx context.Context, exe string, stdout io.Writer) error {
	if !operatorContext() {
		return errors.New("operator context required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	install := exe != ""
	if err := uiDirectory(s.userHome, false, true); err != nil {
		return err
	}
	dir := filepath.Dir(s.unit)
	if err := uiDirectory(dir, install, true); err != nil {
		if !install && errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(stdout, "ui: no service installed")
			return nil
		}
		return err
	}
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another dashboard service operation is running")
	}
	before, err := s.read()
	if err != nil {
		return err
	}
	if !install && before == nil {
		fmt.Fprintln(stdout, "ui: no service installed")
		return nil
	}
	job, err := s.job(ctx)
	if err != nil {
		return err
	}
	if job.loaded && before == nil {
		return errors.New("another dashboard job is already loaded")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.expect(before); err != nil {
		return err
	}
	var after []byte
	var copied *uiStaged
	if install {
		if err := s.prepare(exe); err != nil {
			return err
		}
		if s.domain != "" {
			if copied, err = s.stage(ctx, exe, before); err != nil {
				return err
			}
			defer copied.discard()
			exe = copied.target
		}
		after = s.contents(exe)
		if copied != nil && copied.same && bytes.Equal(before, after) && job.loaded {
			// Same program, same unit: nothing to write or reload. A loaded job
			// may have no process (a stop, then a plain `talos ui` that ended):
			// kickstart without -k starts it and leaves a running one alone.
			stopped := filepath.Join(s.home, "ui.stopped")
			if _, err := os.Lstat(stopped); err == nil {
				fmt.Fprintf(stdout, "ui: service already installed, unchanged (%s)\n", s.unit)
				fmt.Fprintf(stdout, "ui: the dashboard stays off while %s exists; run talos ui to start it\n", stopped)
				return nil
			}
			if err := s.run(ctx, "kickstart", s.domain+"/"+uiLabel); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "ui: service already installed, unchanged (%s)\n", s.unit)
			return nil
		}
	}
	if err := s.apply(ctx, before, after, job, copied); err != nil {
		return err
	}
	if !install {
		fmt.Fprintf(stdout, "ui: service removed (%s)\n", s.unit)
		return nil
	}
	fmt.Fprintf(stdout, "ui: service installed (%s)\n", s.unit)
	stopped := filepath.Join(s.home, "ui.stopped")
	if _, err := os.Lstat(stopped); err == nil {
		fmt.Fprintf(stdout, "ui: the dashboard stays off while %s exists; run talos ui to start it\n", stopped)
	}
	return nil
}

func (s uiService) apply(ctx context.Context, before, after []byte, old uiJob, copied *uiStaged) (err error) {
	current := before
	var acted, swapped bool
	defer func() {
		if err != nil {
			// Put the previous program back before the previous unit can start it.
			restart := old
			if swapped {
				if undo := copied.rollback(); undo != nil {
					err = errors.Join(err, undo)
					// Not our program at the stable path: put the unit back,
					// but start nothing from it.
					if s.runsCopy(before) {
						restart = uiJob{}
					}
				}
			}
			err = errors.Join(err, s.restore(context.WithoutCancel(ctx), current, before, restart, acted, swapped))
		}
	}()
	if s.domain != "" && old.loaded {
		acted = true
		if err = s.run(ctx, "bootout", s.domain+"/"+uiLabel); err != nil {
			return err
		}
		// Swap nothing and bootstrap nothing until launchd has let go of it.
		if err = s.removed(ctx); errors.Is(err, errUIRemoving) {
			err = fmt.Errorf("%w; nothing was changed, run again", err)
		}
		if err != nil {
			return err
		}
	}
	// Swap the program only while no job of ours runs from it.
	if copied != nil && !copied.same {
		if err = copied.commit(); err != nil {
			return err
		}
		swapped = true
	}
	if s.domain == "" && after == nil {
		if !old.loaded {
			return errors.New("systemd did not identify the installed dashboard unit")
		}
		acted = true
		if err = s.run(ctx, "disable", "--now", uiUnit); err != nil {
			return err
		}
	}
	if err = s.replace(before, after); err != nil {
		return err
	}
	current = after
	if s.domain != "" {
		if after == nil {
			return nil
		}
		acted = true
		return s.run(ctx, "bootstrap", s.domain, s.unit)
	}
	if err = s.run(ctx, "daemon-reload"); err != nil || after == nil {
		return err
	}
	if job, err := s.job(ctx); err != nil {
		return err
	} else if !job.loaded {
		return errors.New("systemd did not load the dashboard unit")
	}
	if err = s.expect(after); err != nil {
		return err
	}
	acted = true
	if before == nil {
		return s.run(ctx, "enable", "--now", uiUnit)
	}
	if err = s.run(ctx, "enable", uiUnit); err != nil {
		return err
	}
	if err = s.expect(after); err != nil {
		return err
	}
	return s.run(ctx, "restart", uiUnit)
}

// A failed manager command may have partially succeeded. Preserve a previous
// disabled or stopped job as such, and never overwrite a concurrent unit edit.
func (s uiService) restore(ctx context.Context, current, before []byte, old uiJob, acted, swapped bool) error {
	if !acted && !swapped && bytes.Equal(current, before) {
		return nil
	}
	if err := s.expect(current); err != nil {
		return err
	}
	var undo error
	if acted && current != nil {
		job, err := s.job(ctx)
		if err != nil {
			undo = err
		} else if s.domain != "" {
			// A job started from a swapped program must not keep running it.
			if job.loaded && old.loaded && bytes.Equal(current, before) && !swapped {
				return nil
			}
			if job.loaded {
				undo = s.run(ctx, "bootout", s.domain+"/"+uiLabel)
				if undo == nil {
					// The previous unit is bootstrapped only once this job is gone.
					if undo = s.removed(ctx); errors.Is(undo, errUIRemoving) {
						undo = fmt.Errorf("%w during rollback; the previous plist is back but its job was not started, run again", undo)
					}
				}
			}
		} else if job.loaded {
			if !old.enabled && job.enabled {
				undo = s.run(ctx, "disable", uiUnit)
			}
			if !old.active && job.active {
				undo = errors.Join(undo, s.run(ctx, "stop", uiUnit))
			}
		}
	}
	if err := s.replace(current, before); err != nil {
		return errors.Join(undo, err)
	}
	if s.domain != "" {
		if old.loaded && undo == nil {
			return s.run(ctx, "bootstrap", s.domain, s.unit)
		}
		return undo
	}
	if err := s.run(ctx, "daemon-reload"); err != nil || !acted || before == nil || undo != nil {
		return errors.Join(undo, err)
	}
	job, err := s.job(ctx)
	if err != nil || !job.loaded {
		return errors.Join(err, errors.New("could not restore dashboard job"))
	}
	if old.enabled && !job.enabled {
		undo = s.run(ctx, "enable", uiUnit)
	}
	if old.active {
		undo = errors.Join(undo, s.run(ctx, "restart", uiUnit))
	}
	return undo
}
