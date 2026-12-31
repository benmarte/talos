package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The label alone is not ownership. Only the top-level path in launchctl's
// job description identifies the plist, not text in arguments or environment.
func (m *serviceMigration) launchdLoaded(label, unit string) (bool, error) {
	target := m.domain + "/" + label
	out, err := m.env.Run(m.ctx, "launchctl", "print", target)
	if err == nil {
		found := false
		for line := range strings.SplitSeq(out, "\n") {
			if path, ok := strings.CutPrefix(line, "\tpath = "); ok {
				if found || path != unit {
					return false, fmt.Errorf("launchd job %s does not uniquely match %s", target, unit)
				}
				found = true
			}
		}
		if !found {
			return false, fmt.Errorf("launchd did not identify the plist for %s", target)
		}
		return true, nil
	}
	// Only a missing job is unloaded. A runner may return os.ErrNotExist
	// directly for that case; never unwrap a missing launchctl into it.
	var exit *exec.ExitError
	if err == os.ErrNotExist || errors.As(err, &exit) && (exit.ExitCode() == 113 || exit.ExitCode() == 3) {
		return false, nil
	}
	return false, fmt.Errorf("services: launchctl print %s failed: %w", target, err)
}

// stopLaunchd returns whether to bootstrap the plist. A previous attempt
// may already have stopped the job and been interrupted before bootstrap.
func (m *serviceMigration) stopLaunchd(label, unit string) (bool, error) {
	loaded, err := m.launchdLoaded(label, unit)
	if err != nil {
		return false, err
	}
	bootstrap := loaded
	if m.env.rememberLoaded != nil {
		bootstrap, err = m.env.rememberLoaded(unit, loaded)
		if err != nil {
			return false, err
		}
	}
	if !loaded {
		return bootstrap, nil
	}
	target := m.domain + "/" + label
	if err := m.run("launchctl", "bootout", target); err != nil {
		return false, err
	}
	deadline := time.Now().Add(serviceRemoval)
	for {
		loaded, err := m.launchdLoaded(label, unit)
		if err != nil || !loaded {
			return true, err
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("services: launchd did not finish removing %s", target)
		}
		select {
		case <-m.ctx.Done():
			return false, m.ctx.Err()
		case <-time.After(serviceRemovalPoll):
		}
	}
}

// reloadRestored asks the service manager to load the service files a
// rollback put back, the way the upgrade loaded the ones it migrated: a
// launchd job that is loaded is booted out and bootstrapped from the restored
// plist (launchd keeps the definition it loaded); systemd reloads its units
// and restarts a restored unit only if it is running. Only paths the rollback
// restored are touched, and only under the user's own LaunchAgents and
// systemd --user directories. It returns what it reloaded.
func reloadRestored(ctx context.Context, env UpgradeEnv, restored []string) ([]string, error) {
	m := &serviceMigration{ctx: ctx, env: env}
	m.domain = launchdDomain()
	agents := filepath.Join(env.UserHome, "Library/LaunchAgents")
	var units, done []string
	for _, path := range restored {
		dir, base := filepath.Dir(path), filepath.Base(path)
		launchd := env.GOOS == "darwin" && dir == agents && strings.HasSuffix(base, ".plist")
		systemd := env.GOOS == "linux" && restoredSystemdUnit(dir, base)
		if !launchd && !systemd {
			continue
		}
		// Recovery may resume a reload long after the files were restored.
		// Do not stop a running job for a since-removed or redirected unit.
		st, err := m.inspect(path)
		if err != nil {
			return done, fmt.Errorf("services: %s: %w", path, err)
		}
		if st == nil || !ownRegular(st) || st.Mode().Perm()&0022 != 0 {
			return done, fmt.Errorf("services: missing or unsafe restored unit %s", path)
		}
		if launchd {
			label := strings.TrimSuffix(base, ".plist")
			bootstrap, err := m.stopLaunchd(label, path)
			if err != nil {
				return done, err
			}
			if !bootstrap {
				continue
			}
			if err := m.run("launchctl", "bootstrap", m.domain, path); err != nil {
				return done, err
			}
			done = append(done, path)
		} else {
			if err := m.systemdOwned(path); err != nil {
				return nil, err
			}
			units = append(units, path)
		}
	}
	if len(units) == 0 {
		return done, nil
	}
	return m.reloadSystemd(units, true)
}

// launchdDomain is the user's GUI launchd domain, where Talos's agents live.
func launchdDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// The manifest holds the original absolute unit path. XDG_CONFIG_HOME in
// the recovering shell may have changed. Only accept our unit names in a
// systemd/user directory under HOME, checked by inspect and systemdOwned.
func restoredSystemdUnit(dir, base string) bool {
	if filepath.Base(dir) != "user" || filepath.Base(filepath.Dir(dir)) != "systemd" {
		return false
	}
	if stem, timer := strings.CutSuffix(base, ".timer"); timer {
		return qualityServiceName.MatchString(stem + ".service")
	}
	return base == DashboardUnit || qualityServiceName.MatchString(base)
}

// Recheck after daemon-reload: an override can become effective at that
// point. Never restart a different service by its shared name, even on undo.
func (m *serviceMigration) reloadSystemd(units []string, restart bool) ([]string, error) {
	if err := m.run("systemctl", "--user", "daemon-reload"); err != nil {
		return nil, err
	}
	for i, path := range units {
		if err := m.systemdOwned(path); err != nil {
			return units[:i], err
		}
		if restart {
			if err := m.run("systemctl", "--user", "try-restart", filepath.Base(path)); err != nil {
				return units[:i], err
			}
		}
	}
	return units, nil
}
