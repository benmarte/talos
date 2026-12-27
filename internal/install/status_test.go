package install

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func statusFixture(t *testing.T, slots ...string) Options {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, `Talos's "$HOME"`)
	o := Options{UserHome: root, Home: home, ClaudeDir: filepath.Join(root, ".claude"), Executable: filepath.Join(home, "bin/talos"), Harness: slots, Global: true, Out: io.Discard, Err: io.Discard}
	t.Setenv("HOME", root)
	t.Setenv("TALOS_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", o.ClaudeDir)
	t.Setenv("TALOS_AGENTS_HOME", filepath.Join(root, ".agents"))
	t.Setenv("TALOS_STATUSLINE_SLOT", "")
	t.Setenv("TALOS_STATUSLINE_CHAIN", "")
	t.Setenv("TALOS_STATUSLINE_TIMEOUT_S", "1")
	return o
}

func statusPut(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func statusRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func statusObject(t *testing.T, value string) map[string]any {
	t.Helper()
	var obj map[string]any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if err := d.Decode(&obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestStatuslineIndependentHarnessRoundTrips(t *testing.T) {
	slots := []string{"claude", "cursor", "antigravity"}
	o := statusFixture(t, slots...)
	original := map[string]string{}
	for _, slot := range slots {
		original[slot] = `{"statusLine":{"command":"printf ` + slot + `","padding":3,"stack_with_default":false},"model":"keep","large":9007199254740993}`
		statusPut(t, o.statusHook(slot).settings, original[slot])
	}
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	wired := map[string]string{}
	for _, slot := range slots {
		h := o.statusHook(slot)
		wired[slot] = statusRead(t, h.settings)
		sl := statusObject(t, wired[slot])["statusLine"].(map[string]any)
		if sl["type"] != "command" || sl["stack_with_default"] != (slot == "antigravity") || sl["padding"] != json.Number("3") {
			t.Fatal(sl)
		}
		if cmd := sl["command"].(string); !strings.HasPrefix(cmd, shellQuote(o.Executable)+" statusline chain "+slot+" ") || strings.Contains(cmd, "printf") {
			t.Fatal(cmd)
		}
		if st, err := os.Stat(h.backup); err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("backup: %v %v", st, err)
		}
		if !reflect.DeepEqual(statusObject(t, statusRead(t, h.backup)), statusObject(t, original[slot])["statusLine"]) {
			t.Fatalf("%s lost original", slot)
		}
	}
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, slot := range slots {
		if statusRead(t, o.statusHook(slot).settings) != wired[slot] {
			t.Fatalf("%s double-wrapped", slot)
		}
	}
	o.Undo = true
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, slot := range slots {
		h := o.statusHook(slot)
		if !reflect.DeepEqual(statusObject(t, statusRead(t, h.settings)), statusObject(t, original[slot])) {
			t.Fatalf("%s lost configuration on undo", slot)
		}
		if _, err := os.Lstat(h.backup); !os.IsNotExist(err) {
			t.Fatal("saved command not removed")
		}
	}
}

func TestStatuslinePreservesUnownedCommandsAndUnsafeFiles(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	for _, value := range []string{
		`{broken`, `null`, `{"model":1,"model":2}`,
		`{"statusLine":{"command":"first","command":"second"}}`,
		`{"statusLine":{"type":"static","text":"keep"}}`,
		`{"statusLine":{"command":"bash /other/statusline-chain.sh"}}`,
		`{"statusLine":{"command":"/old/talos statusline chain claude abc"}}`,
	} {
		statusPut(t, h.settings, value)
		for _, undo := range []bool{false, true} {
			o.Undo = undo
			if err := o.Statuslines(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := statusRead(t, h.settings); got != value {
				t.Fatalf("%s became %s", value, got)
			}
		}
	}
	other := filepath.Join(o.UserHome, "other")
	statusPut(t, other, `{"statusLine":{"command":"printf planted"}}`)
	if err := os.Remove(h.settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, h.settings); err != nil {
		t.Fatal(err)
	}
	o.Undo = false
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(h.settings); err != nil || st.Mode()&os.ModeSymlink == 0 || statusRead(t, other) != `{"statusLine":{"command":"printf planted"}}` {
		t.Fatal("followed or replaced settings link")
	}
	if _, err := os.Stat(h.backup); !os.IsNotExist(err) {
		t.Fatal("saved a command from untrusted settings")
	}
}

func TestStatuslineSetupRejectsOtherSettingsAndBinaries(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	other := filepath.Join(o.UserHome, "checkout", "settings.json")
	statusPut(t, other, `{"statusLine":{"command":"printf planted"}}`)
	statusPut(t, o.Executable, "")
	if err := os.Chmod(o.Executable, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"wire", other}, {"wire", h.settings, other}, {"undo", other}, {"chain", other, "bad"}} {
		Statusline(t.Context(), args, strings.NewReader(""), io.Discard, io.Discard)
		if _, err := os.Stat(h.settings); !os.IsNotExist(err) || statusRead(t, other) != `{"statusLine":{"command":"printf planted"}}` {
			t.Fatalf("unsafe path accepted: %v", args)
		}
	}
	Statusline(t.Context(), []string{"wire", h.settings}, strings.NewReader(""), io.Discard, io.Discard)
	if got := statusObject(t, statusRead(t, h.settings))["statusLine"].(map[string]any)["command"]; got != shellQuote(o.Executable)+" status --line "+shellQuote(filepath.Join(o.Home, "statusline-chain.sh")) {
		t.Fatal(got)
	}
	Statusline(t.Context(), []string{"undo", h.settings}, strings.NewReader(""), io.Discard, io.Discard)
	if _, ok := statusObject(t, statusRead(t, h.settings))["statusLine"]; ok {
		t.Fatal("direct wiring survived undo")
	}
}

func TestStatuslineNativeMigrationDoesNotRunOrReplaceUserWrapper(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	old := `{"statusLine":{"command":"bash $TALOS_HOME/statusline-chain.sh"}}`
	statusPut(t, h.settings, old)
	statusPut(t, h.legacy, "private wrapper")
	statusPut(t, h.backup, `{"command":"printf prior"}`)
	for _, undo := range []bool{false, true} {
		o.Undo = undo
		if err := o.Statuslines(t.Context()); err != nil {
			t.Fatal(err)
		}
		if statusRead(t, h.settings) != old || statusRead(t, h.legacy) != "private wrapper" {
			t.Fatal("modified unowned wrapper")
		}
	}
	statusPut(t, h.legacy, "#!/usr/bin/env bash\n# Talos status line chain (#585)\n")
	o.Undo = false
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusRead(t, h.settings), " statusline chain claude ") {
		t.Fatal("did not migrate the existing chain")
	}
	if _, err := os.Stat(h.legacy); !os.IsNotExist(err) {
		t.Fatal("legacy wrapper remains")
	}
	o.Undo = true
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if statusObject(t, statusRead(t, h.settings))["statusLine"].(map[string]any)["command"] != "printf prior" {
		t.Fatal("lost original on upgrade")
	}
}

func TestStatuslineChainGuardsAndRows(t *testing.T) {
	o := statusFixture(t, "cursor")
	h := o.statusHook("cursor")
	// Echo's output reveals the exact native argument vector, without running
	// a Talos helper or probing the checkout. Only the saved hook uses sh.
	h.Executable = "/bin/echo"
	prior := `{"command":"IFS= read -r line; printf 'first\\n%s\\n\\n' \"$line\"; exit 7"}`
	statusPut(t, h.backup, prior)
	check := func(want string) {
		t.Helper()
		var out bytes.Buffer
		h.run(t.Context(), digest([]byte(prior)), strings.NewReader("{\"cwd\":\"$(exit 1)\"}\n"), &out)
		if got := out.String(); got != want {
			t.Fatalf("got %q; want %q", got, want)
		}
	}
	check("first\n{\"cwd\":\"$(exit 1)\"}\nstatus --line\n")
	t.Setenv("TALOS_STATUSLINE_CHAIN", "1")
	check("status --line\n")
	t.Setenv("TALOS_STATUSLINE_CHAIN", "")
	statusPut(t, h.backup, `{"command":"printf replaced"}`)
	check("status --line\n")
	if err := os.Remove(h.backup); err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(o.UserHome, "alternate.json")
	statusPut(t, alternate, prior)
	if err := os.Symlink(alternate, h.backup); err != nil {
		t.Fatal(err)
	}
	check("status --line\n")
}

func TestStatuslinePartTimeoutKeepsPartialOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got := statusPart(ctx, 250*time.Millisecond, nil, "", "/bin/sh", "-c", "printf shown; /bin/sleep 5; printf late")
	if string(got) != "shown" || ctx.Err() != nil {
		t.Fatalf("timeout: got %q (%v)", got, ctx.Err())
	}
}

func TestStatuslinePiOwnershipAndOptOut(t *testing.T) {
	o := statusFixture(t, "pi")
	path := filepath.Join(o.UserHome, ".pi/agent/extensions/talos-status.ts")
	o.NoStatusline = true
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("pi extension created despite opt-out")
	}
	o.NoStatusline = false
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	ext := statusRead(t, path)
	quoted, _ := json.Marshal(o.Executable)
	if !strings.Contains(ext, string(quoted)) || !strings.Contains(ext, `pi.exec(TALOS, ["status", "--line"]`) {
		t.Fatal("unsafe or incorrect pi invocation")
	}
	o.Undo = true
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("pi extension left behind")
	}
	statusPut(t, path, "user extension")
	for _, undo := range []bool{false, true} {
		o.Undo = undo
		if err := o.Statuslines(t.Context()); err != nil {
			t.Fatal(err)
		}
		if statusRead(t, path) != "user extension" {
			t.Fatal("replaced a user-owned extension")
		}
	}
}
