package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Probe in both preview and migration. The file may be Talos's while the
// effective service is someone else's or still depends on the scripts.
func (m *serviceMigration) serviceOwned(unit string) bool {
	var err error
	if m.env.GOOS == "darwin" {
		_, err = m.launchdLoaded(strings.TrimSuffix(filepath.Base(unit), ".plist"), unit)
	} else {
		err = m.systemdOwned(unit)
	}
	if err != nil {
		m.keepScripts(unit, "%v; left untouched", err)
		return false
	}
	return true
}

// A previous migration may have left scripts in place. Before retiring them
// later, check for an override even when the main unit is already native.
func (m *serviceMigration) checkNativeService(unit string) {
	if m.scriptsInUse {
		return
	}
	if st, _ := m.inspect(filepath.Join(m.env.TalosHome, "scripts")); st != nil && st.IsDir() {
		m.serviceOwned(unit)
	}
}

func (m *serviceMigration) systemdOwned(unit string) error {
	// A newly written local drop-in may not be visible to the manager until
	// the next daemon-reload. Check it before replacing even the main file.
	dir := unit + ".d"
	if st, err := m.inspect(dir); err != nil {
		return fmt.Errorf("cannot inspect systemd overrides in %s: %w", dir, err)
	} else if st != nil {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".conf") {
				return fmt.Errorf("systemd override in %s", dir)
			}
		}
	}
	// The manager also knows about higher-priority fragments, transient
	// units and drop-ins outside the user's own configuration directory.
	name := filepath.Base(unit)
	// Require an explicitly empty DropInPaths; --all includes empty fields.
	out, err := m.env.Run(m.ctx, "systemctl", "--user", "show", "--all", "--property=LoadState,FragmentPath,DropInPaths", name)
	if err != nil {
		return fmt.Errorf("systemctl --user show %s failed: %w", name, err)
	}
	var loaded, fragment, noOverrides bool
	for line := range strings.SplitSeq(out, "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "LoadState":
			loaded = value == "loaded"
		case "FragmentPath":
			fragment = value == unit
		case "DropInPaths":
			noOverrides = line == "DropInPaths="
		}
	}
	if !loaded || !fragment || !noOverrides {
		return fmt.Errorf("cannot verify %s as the loaded systemd unit without overrides; check FragmentPath and DropInPaths for %s", unit, name)
	}
	return nil
}
