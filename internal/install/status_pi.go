package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const piStatusMarker = "// Talos status line (installed by talos install --global --harness pi)"
const legacyPiMarker = "// Talos status line (installed by install.sh --global --harness pi)"

// pi loads extensions as TypeScript. Pass the program as a JS string literal
// and arguments as an array: neither the path nor ctx.cwd is shell syntax.
// The v0.29.0 installer looks for its own marker anywhere in the file, so the
// second line lets it replace or undo this one.
const piStatusExtension = piStatusMarker + `. Do not edit; undo: talos install --global --harness pi --statusline-undo
` + legacyPiMarker + `: that installer may replace this file.
const TALOS = %s;
export default function (pi: any) {
  let ctx: any;
  let timer: any;
  const refresh = async () => {
    const current = ctx;
    if (!current) return;
    try {
      const r = await pi.exec(TALOS, ["status", "--line"], { cwd: current.cwd, timeout: 3000 });
      if (ctx === current) ctx.ui.setStatus("talos", String(r.stdout || "").trim() || undefined);
    } catch {}
  };
  const track = (_event: any, c: any) => { ctx = c; void refresh(); };
  pi.on("turn_start", track);
  pi.on("turn_end", track);
  pi.on("session_start", (event: any, c: any) => {
    clearInterval(timer);
    timer = setInterval(refresh, 5000);
    track(event, c);
  });
  pi.on("session_shutdown", () => { ctx = undefined; clearInterval(timer); });
}
`

func (o Options) piStatus() error {
	path := filepath.Join(o.UserHome, ".pi/agent/extensions/talos-status.ts")
	before, _, err := readStatusFile(path)
	if err != nil {
		return err
	}
	if before != nil && !bytes.HasPrefix(before, []byte(piStatusMarker)) && !bytes.HasPrefix(before, []byte(legacyPiMarker)) {
		return fmt.Errorf("%s is not a Talos extension, left in place", path)
	}
	if o.Undo {
		if before == nil {
			statusNotice(o.Out, "%s: nothing to undo", path)
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		statusNotice(o.Out, "removed: %s", path)
		return nil
	}
	program, err := json.Marshal(o.Executable)
	if err != nil {
		return err
	}
	data := fmt.Appendf(nil, piStatusExtension, program)
	if bytes.Equal(data, before) {
		statusNotice(o.Out, "skip (already wired): %s", path)
		return nil
	}
	if err := writeFile(path, data, 0644, true); err != nil {
		return err
	}
	statusNotice(o.Out, "installed: %s", path)
	return nil
}
