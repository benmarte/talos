package install

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestUpgradeRefusesAnotherUsersNativeProgram(t *testing.T) {
	program := mustExecutable(t)
	st, err := os.Lstat(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledProgram(program, st, true); err != nil {
		t.Fatalf("own native build alongside shell scripts: %v", err)
	}
	// Change only the owner in the Lstat snapshot. No chown or privileges
	// are needed, and recognition sees the very same native executable.
	st.Sys().(*syscall.Stat_t).Uid ^= 1
	for _, shell := range []bool{true, false} {
		if err := checkInstalledProgram(program, st, shell); err == nil || !strings.Contains(err.Error(), "not a regular file of yours") {
			t.Fatalf("foreign native build with shell=%v: expected ownership refusal, got %v", shell, err)
		}
	}
}
