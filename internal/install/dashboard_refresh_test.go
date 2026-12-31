package install

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardRefreshOnlyOnProgramReplacement(t *testing.T) {
	for _, kind := range []string{"update", "finishing upgrade"} {
		t.Run(kind, func(t *testing.T) {
			o, out := upgradeHome(t)
			const old = "earlier build\n"
			statusPut(t, o.Executable, old)
			script := filepath.Join(o.Home, "scripts/talos.sh")
			if kind == "finishing upgrade" {
				shipped := shippedScripts
				shippedScripts = map[string]string{"talos.sh": digest([]byte(fakeScript))}
				t.Cleanup(func() { shippedScripts = shipped })
			}
			run := func(want int) {
				t.Helper()
				if kind == "finishing upgrade" {
					// Reintroduce a removable script so both runs take the transaction path.
					statusPut(t, script, fakeScript)
				}
				out.Reset()
				var diag bytes.Buffer
				calls := 0
				refresh := func(_ context.Context, exe string) error {
					calls++
					if exe != o.Executable || digestOf(t, exe) != digestOf(t, mustExecutable(t)) {
						t.Fatalf("dashboard refreshed before publishing the new build at %s", exe)
					}
					return errors.New("dashboard unavailable")
				}
				if code := Run(t.Context(), append([]string{"--global"}, nativeFlags...), out, &diag, refresh); code != 0 {
					t.Fatalf("install returned %d: %s%s", code, out, &diag)
				}
				if calls != want || strings.Contains(diag.String(), "dashboard unavailable") != (want > 0) {
					t.Fatalf("got %d refreshes, want %d: %s%s", calls, want, out, &diag)
				}
				if kind == "finishing upgrade" && isRegular(script) {
					t.Fatalf("did not finish migrating %s: %s", script, out)
				}
				if statusRead(t, o.Executable+".previous") != old {
					t.Fatal("lost the previous build for native rollback")
				}
			}
			run(1)
			run(0)
			if kind == "update" {
				if !strings.Contains(out.String(), "nothing was changed") {
					t.Fatalf("unchanged reinstall: %s", out)
				}
				playbook := filepath.Join(o.Home, "skills/setup/SKILL.md")
				if err := os.Remove(playbook); err != nil {
					t.Fatal(err)
				}
				run(0)
				if !isRegular(playbook) {
					t.Fatal("reinstall did not restore the missing playbook")
				}
			}
		})
	}
}
