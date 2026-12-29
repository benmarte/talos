package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A private filesystem and a per-test manager: no command, login session,
// system bus or actual unit directory is used, regardless of the host OS.
type uiTestManager struct {
	t                *testing.T
	s                uiService
	exe              string
	job              uiJob
	fragment, dropin string
	calls, actions   []string
	fail             string
	onFailure        func()
	// launchd removes a booted-out job asynchronously: after each bootout the
	// job stays listed for async prints (-1: it never goes), and a bootstrap
	// of a listed label fails as launchd's does.
	async, removing int
	printErr        error  // print fails like an unreadable launchctl
	onPrint         func() // called at each print
}

func newUITestManager(t *testing.T, platform string) *uiTestManager {
	t.Helper()
	for _, key := range []string{"TALOS_RESULT_READONLY", "TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RUN_PID", "TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_DRAFT", "TALOS_LANE_STOP", "TALOS_DETACHED"} {
		t.Setenv(key, "")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	userHome := filepath.Join(root, "account")
	if err := os.Mkdir(userHome, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := newUIService(platform, userHome, filepath.Join(root, `data & %h "Home"`), filepath.Join(userHome, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	m := &uiTestManager{t: t, s: s, exe: filepath.Join(root, `talos & %i "bin"`), fragment: s.unit}
	m.s.exec = m.invoke
	m.s.removal, m.s.removalPoll = 5*time.Second, time.Millisecond
	if m.s.codesign != nil {
		m.s.codesign = m.codesign
	}
	if err := os.WriteFile(m.exe, nil, 0700); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *uiTestManager) invoke(ctx context.Context, program string, args ...string) (string, error) {
	m.t.Helper()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if m.s.domain == "" {
		if program != "/usr/bin/systemctl" || args[0] != "--user" {
			m.t.Fatalf("unexpected manager: %q %q", program, args)
		}
		args = args[1:]
		if args[0] != "daemon-reload" && args[len(args)-1] != "talos-ui.service" {
			m.t.Fatalf("unexpected unit: %q", args)
		}
	} else if program != "/bin/launchctl" {
		m.t.Fatalf("unexpected manager: %q", program)
	}
	action := args[0]
	m.calls = append(m.calls, action)
	switch action {
	case "print":
		if args[1] != fmt.Sprintf("gui/%d/dev.talos.ui", os.Getuid()) {
			m.t.Fatalf("wrong launchd job: %q", args)
		}
		if m.onPrint != nil {
			m.onPrint()
		}
		if m.printErr != nil {
			return "", m.printErr
		}
		if m.removing > 0 {
			// Listed this time; gone from the next print on.
			if m.removing--; m.removing == 0 {
				defer func() { m.job = uiJob{} }()
			}
		}
		if !m.job.loaded {
			return "", os.ErrNotExist
		}
		return "job = {\n\tpath = " + m.fragment + "\n\tenvironment = {\n\t\tTOKEN => secret\n\t}\n}\n", nil
	case "show":
		if !m.job.loaded {
			return "LoadState=not-found\nActiveState=inactive\n", nil
		}
		file, active := "disabled", "inactive"
		if m.job.enabled {
			file = "enabled"
		}
		if m.job.active {
			active = "active"
		}
		return fmt.Sprintf("LoadState=loaded\nFragmentPath=%s\nDropInPaths=%s\nUnitFileState=%s\nActiveState=%s\n", m.fragment, m.dropin, file, active), nil
	case "daemon-reload":
		_, err := os.Lstat(m.s.unit)
		m.job.loaded = err == nil
	case "enable":
		m.job.enabled = true
		if slices.Contains(args, "--now") {
			m.job.active = true
		}
	case "disable":
		m.job.enabled = false
		if slices.Contains(args, "--now") {
			m.job.active = false
		}
	case "restart", "try-restart", "kickstart":
		m.job.active = true
	case "stop":
		m.job.active = false
	case "bootstrap":
		if !slices.Equal(args[1:], []string{fmt.Sprintf("gui/%d", os.Getuid()), m.s.unit}) {
			m.t.Fatalf("wrong domain: %q", args)
		}
		if m.job.loaded {
			m.actions = append(m.actions, strings.Join(args, " "))
			return "", errors.New("Bootstrap failed: 5: Input/output error")
		}
		m.job = uiJob{loaded: true, active: true}
	case "bootout":
		if args[1] != fmt.Sprintf("gui/%d/dev.talos.ui", os.Getuid()) {
			m.t.Fatalf("wrong bootout: %q", args)
		}
		if m.removing = m.async; m.async == 0 {
			m.job = uiJob{}
		}
	default:
		m.t.Fatalf("unexpected service operation: %q", args)
	}
	m.actions = append(m.actions, strings.Join(args, " "))
	if action == m.fail {
		m.fail = ""
		if m.onFailure != nil {
			m.onFailure()
		}
		return "", errors.New("manager refused " + action)
	}
	return "", nil
}

func TestUpgradeOnlyRefreshesItsRunningDashboard(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			m := newUITestManager(t, platform)
			s := m.s
			if err := s.refresh(t.Context(), m.exe); err != nil || len(m.calls) > 0 {
				t.Fatal(err, m.calls)
			}
			var out bytes.Buffer
			if err := s.change(t.Context(), m.exe, &out); err != nil {
				t.Fatal(err)
			}
			m.calls = nil
			if err := s.refresh(t.Context(), m.exe+"-elsewhere"); err != nil || len(m.calls) > 0 {
				t.Fatal(err, m.calls)
			}
			unit, _ := os.ReadFile(s.unit)
			if err := s.refresh(t.Context(), m.exe); err != nil {
				t.Fatal(err)
			}
			// macOS: the service runs its own copy. The CLI's update leaves
			// it, and its unit, as they are, and reports nothing wrong.
			want := []string{"show", "try-restart"}
			if platform == "darwin" {
				want = nil
				if after, _ := os.ReadFile(s.unit); !bytes.Equal(after, unit) {
					t.Fatal("refresh rewrote the unit")
				}
				if err := os.WriteFile(s.unit, s.contents(m.exe), 0600); err != nil {
					t.Fatal(err)
				}
				// A unit from before the copy still restarts with the CLI.
				if err := s.refresh(t.Context(), m.exe); err != nil || !slices.Equal(m.calls, []string{"print", "kickstart"}) {
					t.Fatal(err, m.calls)
				}
				m.calls = nil
			}
			if !slices.Equal(m.calls, want) {
				t.Fatal(m.calls)
			}
			m.calls = nil
			if err := os.WriteFile(filepath.Join(s.home, "ui.stopped"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.refresh(t.Context(), m.exe); err != nil || len(m.calls) > 0 {
				t.Fatal(err, m.calls)
			}
		})
	}
}

func TestUIServiceLifecycle(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			m := newUITestManager(t, platform)
			s := m.s
			t.Setenv("PATH", "project-secret")
			t.Setenv("PIPELINE_CONFIG", "project-secret")
			t.Setenv("GH_TOKEN", "project-secret")
			var out bytes.Buffer
			if err := s.change(t.Context(), "", &out); err != nil || out.String() != "ui: no service installed\n" || len(m.calls) != 0 {
				t.Fatal(err, out.String(), m.calls)
			}
			if _, err := os.Stat(filepath.Dir(s.unit)); !os.IsNotExist(err) {
				t.Fatal("missing uninstall created service tree")
			}
			logs := filepath.Join(s.home, "logs")
			log := filepath.Join(logs, "ui.log")
			config := filepath.Join(s.home, "talos.pipeline.json")
			stopped := filepath.Join(s.home, "ui.stopped")
			if err := os.MkdirAll(logs, 0755); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{log, config, stopped} {
				if err := os.WriteFile(path, []byte("private-data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(log, 0644); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := s.change(t.Context(), m.exe, &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), s.unit) || !strings.Contains(out.String(), "stays off") {
				t.Fatal(out.String())
			}
			for path, want := range map[string]os.FileMode{logs: 0700, log: 0600, s.unit: 0600} {
				info, err := os.Lstat(path)
				if err != nil || info.Mode().Perm() != want {
					t.Fatalf("%s: %v %v", path, info, err)
				}
			}
			data, err := os.ReadFile(s.unit)
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, bad := range []string{"talos.sh", "project-secret", "private-data", "--edit", "PIPELINE_CONFIG", "GH_TOKEN"} {
				if strings.Contains(text+out.String(), bad) {
					t.Fatalf("service persisted %q", bad)
				}
			}
			var expected []string
			if platform == "linux" {
				expected = []string{`ExecStart="` + strings.ReplaceAll(filepath.Dir(m.exe), "%", "%%") + `/talos & %%i \"bin\"" ui --no-open --service`, `data & %%h \"Home\"`, "WorkingDirectory=/", "Restart=on-failure", "UMask=0077", "StandardOutput=append:", "StandardError=append:", "WantedBy=default.target"}
				if !slices.Equal(m.actions, []string{"daemon-reload", "enable --now talos-ui.service"}) {
					t.Fatal(m.actions)
				}
			} else {
				expected = []string{`data &amp; %h &#34;Home&#34;/bin/talos-ui</string><string>ui</string><string>--no-open</string><string>--service</string>`, `<key>RunAtLoad</key><true/>`, `<key>SuccessfulExit</key><false/>`, `<key>Umask</key><integer>63</integer>`, `<key>StandardOutPath</key>`, `<key>StandardErrorPath</key>`}
			}
			for _, want := range expected {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q in %s", want, text)
				}
			}
			m.actions = nil
			if err := s.change(t.Context(), m.exe, &out); err != nil {
				t.Fatal(err)
			}
			if platform == "linux" && !slices.Equal(m.actions, []string{"daemon-reload", "enable talos-ui.service", "restart talos-ui.service"}) {
				t.Fatal(m.actions)
			}
			// macOS: the same build again changes nothing and touches no job.
			if platform == "darwin" && (len(m.actions) != 0 || !strings.Contains(out.String(), "unchanged")) {
				t.Fatal(m.actions, out.String())
			}
			if err := s.change(t.Context(), "", &out); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(s.unit); !os.IsNotExist(err) || m.job != (uiJob{}) || !strings.Contains(out.String(), "service removed") {
				t.Fatal(err, m.job, out.String())
			}
			for _, path := range []string{log, config, stopped} {
				if b, err := os.ReadFile(path); err != nil || string(b) != "private-data" {
					t.Fatalf("modified %s", path)
				}
			}
		})
	}
}

func TestUIServiceRefusesUnsafeContextAndPaths(t *testing.T) {
	m := newUITestManager(t, "linux")
	for _, k := range []string{"TALOS_ROLE", "TALOS_RESULT_READONLY", "TALOS_RESULT_CONTEXT", "TALOS_RUN_SEAL", "TALOS_DISPATCH_ID", "TALOS_RUN_POLICY", "TALOS_RUN_PID"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, "1")
			for _, exe := range []string{"", m.exe} {
				if err := m.s.change(t.Context(), exe, io.Discard); err == nil || len(m.calls) != 0 {
					t.Fatal(err, m.calls)
				}
			}
		})
	}
	for _, bad := range []string{"relative", "/tmp/../outside", "/tmp/x\nExecStart=/bad", "/tmp/\x00", "/tmp/\xff"} {
		if _, err := newUIService("linux", m.s.userHome, bad, ""); err == nil {
			t.Fatalf("accepted %q", bad)
		}
		if _, err := newUIService("linux", m.s.userHome, m.s.home, bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := os.Symlink(filepath.Dir(m.exe), filepath.Join(m.s.userHome, "cfg")); err != nil {
		t.Fatal(err)
	}
	if err := m.s.change(t.Context(), m.exe, io.Discard); err == nil || len(m.calls) != 0 {
		t.Fatal(err, m.calls)
	}
}

func TestUIServiceProtectsFilesAndOtherJobs(t *testing.T) {
	for _, what := range []string{"log symlink", "log hardlink", "linked logs", "writable home", "wrong unit", "another home", "open unit", "linked unit", "foreign job", "drop-in"} {
		t.Run(what, func(t *testing.T) {
			m := newUITestManager(t, "linux")
			s := m.s
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(os.MkdirAll(filepath.Dir(s.unit), 0700))
			check(os.Mkdir(s.home, 0700))
			victim := filepath.Join(s.home, "talos.pipeline.json")
			check(os.WriteFile(victim, []byte("must not change"), 0600))
			check(os.Chmod(victim, 0644))
			logs := filepath.Join(s.home, "logs")
			log := filepath.Join(logs, "ui.log")
			switch what {
			case "log symlink", "log hardlink":
				check(os.Mkdir(logs, 0700))
				if what == "log symlink" {
					check(os.Symlink(victim, log))
				} else {
					check(os.Link(victim, log))
				}
			case "linked logs":
				check(os.Symlink(s.userHome, logs))
			case "writable home":
				check(os.Chmod(s.home, 0777))
			case "wrong unit":
				check(os.WriteFile(s.unit, append(s.contents(m.exe), []byte("\n[Service]\nExecStartPost=/other\n")...), 0600))
			case "another home":
				other := s
				other.home += "-other"
				check(os.WriteFile(s.unit, other.contents(m.exe), 0600))
			case "open unit":
				check(os.WriteFile(s.unit, s.contents(m.exe), 0600))
				check(os.Chmod(s.unit, 0666))
			case "linked unit":
				check(os.Symlink(victim, s.unit))
			case "foreign job", "drop-in":
				check(os.WriteFile(s.unit, s.contents(m.exe), 0600))
				m.job.loaded = true
				if what == "foreign job" {
					m.fragment = "/etc/other"
				} else {
					m.dropin = "/etc/override.conf"
				}
			}
			before, _ := os.ReadFile(s.unit)
			if err := s.change(t.Context(), m.exe, io.Discard); err == nil {
				t.Fatal("unsafe install succeeded")
			}
			if before != nil && s.change(t.Context(), "", io.Discard) == nil {
				t.Fatal("removed unrelated unit")
			}
			after, _ := os.ReadFile(s.unit)
			info, err := os.Lstat(victim)
			check(err)
			data, err := os.ReadFile(victim)
			check(err)
			if !bytes.Equal(after, before) || info.Mode().Perm() != 0644 || string(data) != "must not change" || len(m.actions) != 0 {
				t.Fatal(info, m.actions)
			}
		})
	}
}

func TestUIServicePreflight(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			m := newUITestManager(t, platform)
			s := m.s
			unavailable := errors.New("no service manager found")
			s.exec = func(context.Context, string, ...string) (string, error) {
				return "", unavailable
			}
			if err := s.change(t.Context(), m.exe, io.Discard); !errors.Is(err, unavailable) {
				t.Fatal(err)
			}
			for _, path := range []string{s.unit, s.home} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("wrote %s without a manager", path)
				}
			}
			if err := os.Chmod(m.exe, 0777); err != nil {
				t.Fatal(err)
			}
			if err := m.s.change(t.Context(), m.exe, io.Discard); err == nil {
				t.Fatal("accepted writable executable")
			}
			if err := os.Chmod(m.exe, 0700); err != nil {
				t.Fatal(err)
			}
			if err := m.s.change(t.Context(), m.exe, io.Discard); err != nil {
				t.Fatal(err)
			}
			m.actions = nil
			m.fragment = "/other/service"
			if err := m.s.change(t.Context(), "", io.Discard); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal("foreign job accepted or output leaked")
			}
			if err := s.change(t.Context(), "", io.Discard); !errors.Is(err, unavailable) {
				t.Fatal(err)
			}
			if _, err := os.Lstat(s.unit); err != nil || len(m.actions) != 0 {
				t.Fatal(err, m.actions)
			}
		})
	}
}

func TestUIServiceRollsBackManagerFailures(t *testing.T) {
	for _, tc := range []struct{ platform, op, fail string }{
		{"linux", "install", "enable"}, {"darwin", "install", "bootstrap"},
		{"linux", "replace", "restart"}, {"darwin", "replace", "bootstrap"},
		{"linux", "disabled", "restart"}, {"linux", "remove", "daemon-reload"},
		{"linux", "remove", "disable"}, {"darwin", "remove", "bootout"},
	} {
		t.Run(tc.platform+"/"+tc.op+"/"+tc.fail, func(t *testing.T) {
			m := newUITestManager(t, tc.platform)
			s := m.s
			if tc.op != "install" {
				if err := s.change(t.Context(), m.exe, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			if tc.op == "disabled" {
				m.job.enabled, m.job.active = false, false
			}
			before, _ := os.ReadFile(s.unit)
			job := m.job
			exe := ""
			if tc.op != "remove" {
				exe = filepath.Join(filepath.Dir(m.exe), "$new")
				if err := os.WriteFile(exe, []byte("another build"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m.fail, m.onFailure = tc.fail, cancel
			if err := s.change(ctx, exe, io.Discard); err == nil || m.fail != "" {
				t.Fatal(err, m.actions)
			}
			after, err := os.ReadFile(s.unit)
			if !bytes.Equal(before, after) || before == nil && !os.IsNotExist(err) || m.job != job {
				t.Fatalf("rollback: %v vs %v, calls %q, file error %v", m.job, job, m.actions, err)
			}
		})
	}
}

func TestUIServiceRollbackPreservesConcurrentEdit(t *testing.T) {
	m := newUITestManager(t, "linux")
	m.fail = "enable"
	m.onFailure = func() {
		if err := os.WriteFile(m.s.unit, []byte("operator edit"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.s.change(t.Context(), m.exe, io.Discard); err == nil {
		t.Fatal("expected failure")
	}
	if data, err := os.ReadFile(m.s.unit); err != nil || string(data) != "operator edit" {
		t.Fatal(string(data), err)
	}
}

// #1713: the service gets an explicit TALOS_FLEET_DIR from the installing
// shell, so its dashboard reads the same share the runs write. A unit from
// before the change is still the one Talos manages.
func TestUIServiceCarriesTheFleetShare(t *testing.T) {
	lookup := func(value string, set bool) func(string) (string, bool) {
		return func(name string) (string, bool) {
			if name == "TALOS_FLEET_DIR" {
				return value, set
			}
			return "", false
		}
	}
	for _, platform := range []string{"darwin", "linux"} {
		s, err := newUIService(platform, "/home/u", "/home/u/.talos", "")
		if err != nil {
			t.Fatal(err)
		}
		legacy := s.contents("/opt/talos")
		shared, err := s.withFleet(lookup("/srv/fleet %1", true))
		if err != nil {
			t.Fatal(err)
		}
		unit := string(shared.contents("/opt/talos"))
		if !strings.Contains(unit, "TALOS_FLEET_DIR") || !strings.Contains(unit, "/srv/fleet %") {
			t.Errorf("%s: no share in %s", platform, unit)
		}
		if !shared.managed([]byte(unit)) || !shared.managed(legacy) || shared.managed(append(legacy, '#')) {
			t.Errorf("%s: managed units", platform)
		}
		if off, _ := s.withFleet(lookup("", true)); !strings.Contains(string(off.contents("/opt/talos")), "TALOS_FLEET_DIR=off") &&
			!strings.Contains(string(off.contents("/opt/talos")), "<string>off</string>") {
			t.Errorf("%s: an empty value does not opt out", platform)
		}
		if none, _ := s.withFleet(lookup("", false)); string(none.contents("/opt/talos")) != string(legacy) {
			t.Errorf("%s: no variable changed the unit", platform)
		}
		if _, err := s.withFleet(lookup("relative", true)); err == nil {
			t.Errorf("%s: a relative share was accepted", platform)
		}
	}
}
