package install

import (
	"os"
	"runtime"
)

// testHooks is "on" only in a binary built by the end-to-end suite
// (internal/install/e2e) with
// -ldflags "-X github.com/benmarte/talos/internal/install.testHooks=on".
// In every other build TALOS_UPGRADE_FAIL_AT and TALOS_UPGRADE_GOOS are
// ignored, so no environment variable can interrupt or redirect a real
// upgrade.
var testHooks string

const (
	failAtEnv = "TALOS_UPGRADE_FAIL_AT" // stop the process at this journal step, as if killed
	goosEnv   = "TALOS_UPGRADE_GOOS"    // darwin or linux: the service layout to migrate
)

// failAtSteps maps the suite's step names to the journal steps.
var failAtSteps = map[string]string{
	"backup": stepBackedUp, "program": stepStaged, "playbooks": stepApplied,
	"services": stepServices, "commit": stepSwitched,
}

func init() {
	if testHooks != "on" {
		return
	}
	if want, ok := failAtSteps[os.Getenv(failAtEnv)]; ok && upgradeCrash == nil {
		upgradeCrash = func(step string) bool {
			if step == want {
				os.Exit(9) // no deferred cleanup runs, as with a kill
			}
			return false
		}
	}
}

// upgradeGOOS is the service layout an upgrade migrates: the host's, or in
// a test build the one TALOS_UPGRADE_GOOS names.
func upgradeGOOS() string {
	if testHooks == "on" {
		if v := os.Getenv(goosEnv); v == "darwin" || v == "linux" {
			return v
		}
	}
	return runtime.GOOS
}
