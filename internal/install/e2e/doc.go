// Package e2e holds the end-to-end tests of the move from a v0.29.0 shell
// install to the native Talos program.
//
// Every test builds the real binary, extracts the v0.29.0 tag as the fixture
// (never a live path), and drives both installers as child processes inside a
// private sandbox: HOME, TALOS_HOME, CLAUDE_CONFIG_DIR and XDG_* are all under
// t.TempDir(), launchctl, systemctl and crontab are fakes that only log their
// argv, and the helper fails the test if any of those paths resolves outside
// the sandbox or if the real ~/.talos changes.
//
// The package contains only tests; run it with
//
//	go test ./internal/install/e2e/
//
// It needs go, git, bash and the v0.29.0 tag in the repository. A missing
// prerequisite fails the tests that need it.
package e2e
