package install

import (
	"context"
	"io"
)

// Upgrade contract between the upgrade core (upgrade*.go) and the service
// layer (services_migrate*.go). Both sides compile against exactly this file.

// UpgradeEnv is everything a migration step may use. Paths are absolute.
// A step writes only under UserHome (TalosHome, Claude/harness settings, the
// user's own launchd/systemd unit directories) and only through Backup first.
type UpgradeEnv struct {
	UserHome   string // $HOME (a temporary directory in every test)
	TalosHome  string // $TALOS_HOME, default UserHome/.talos
	ClaudeDir  string // Claude Code settings directory (CLAUDE_CONFIG_DIR or UserHome/.claude)
	GOOS       string // runtime.GOOS; tests set "darwin" or "linux"
	Executable string // the native talos program being installed (absolute)
	DryRun     bool   // plan only: no write, no Backup, no Run with side effects
	Out        io.Writer

	NoStatusline bool // inspect status hooks for dependencies but do not migrate them

	// Backup saves path's current state (bytes, mode, symlink target, or its
	// absence) into the upgrade's inactive rollback backup. A step calls it
	// before every write, rename or removal of path; restore puts it back
	// byte for byte. It refuses (error) a path outside UserHome.
	Backup func(path string) error

	// rememberLoaded records a loaded job before bootout and returns whether
	// this transaction owes a bootstrap, even if interrupted after bootout.
	rememberLoaded func(path string, loaded bool) (bool, error)

	// Run runs a service manager command (launchctl, systemctl --user). Always
	// injected: tests pass a fake and never reach a real service manager.
	Run func(ctx context.Context, name string, args ...string) (string, error)
}

// ServiceReport is what the service step did and what it left alone.
type ServiceReport struct {
	Migrated []string // Talos-owned items rewritten to call the native program
	Removed  []string // obsolete Talos-owned items removed, ownership verified
	Manual   []string // ambiguous, custom or unsafe references left untouched: "<path>: <why>"
}

// The service step, implemented in services_migrate.go:
//
//	func migrateServices(ctx context.Context, env UpgradeEnv) (ServiceReport, error)
//
// The core calls it after the new program and playbooks are staged and before
// the upgrade commits. It must be idempotent (a second run migrates and
// removes nothing) and must never delete content it cannot prove Talos owns.
