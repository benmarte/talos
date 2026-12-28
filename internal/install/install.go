// Package install publishes the native Talos executable and the playbooks
// used by terminal and plugin entry points. It never invokes install.sh.
package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/benmarte/talos"
)

type Options struct {
	Home, UserHome, ClaudeDir, AgentsDir, Target, Executable, Plugin                                                                       string
	Harness                                                                                                                                []string
	PreviousAgents                                                                                                                         map[string]string // pre-update profile basename -> SHA256
	Global, Claude, Force, NoOverwrite, NoStatusline, Undo, NoSkills, NoOracles, NoAgentsMD, Import, LocalPlugin, KeepMarketplace, Browser bool
	Env                                                                                                                                    []string
	Out, Err                                                                                                                               io.Writer
}

var harnessName = regexp.MustCompile(`^[a-z0-9-]+$`)

func parse(args []string, out, errOut io.Writer) (Options, error) {
	o := Options{UserHome: os.Getenv("HOME"), Home: os.Getenv("TALOS_HOME"), ClaudeDir: os.Getenv("CLAUDE_CONFIG_DIR"), AgentsDir: os.Getenv("TALOS_AGENTS_HOME"), Env: os.Environ(), Out: out, Err: errOut}
	if !filepath.IsAbs(o.UserHome) {
		return o, errors.New("HOME must be absolute")
	}
	if o.Home == "" {
		o.Home = filepath.Join(o.UserHome, ".talos")
	}
	if o.AgentsDir == "" {
		o.AgentsDir = filepath.Join(o.UserHome, ".agents")
	}
	o.Claude = o.ClaudeDir != ""
	if o.ClaudeDir == "" {
		o.ClaudeDir = filepath.Join(o.UserHome, ".claude")
	}
	for _, dir := range []string{o.Home, o.UserHome, o.AgentsDir, o.ClaudeDir} {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" || strings.ContainsFunc(dir, unicode.IsControl) {
			return o, errors.New("expected absolute, printable installation paths")
		}
	}
	o.Home = filepath.Clean(o.Home)
	o.Executable = filepath.Join(o.Home, "bin", "talos")
	o.Plugin = filepath.Join(o.Home, "share", "plugin")
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--global":
			o.Global = true
		case "--force":
			o.Force, o.NoOverwrite = true, false
		case "--no-overwrite":
			o.Force, o.NoOverwrite = false, true
		case "--no-statusline":
			o.NoStatusline = true
		case "--statusline-undo":
			o.Global, o.Undo = true, true
		case "--no-agent-skills":
			o.NoSkills = true
		case "--no-oracles":
			o.NoOracles = true
		case "--no-agents-md":
			o.NoAgentsMD = true
		case "--import-agents-md":
			o.Import = true
		case "--local-plugin":
			o.LocalPlugin = true
		case "--keep-marketplace":
			o.KeepMarketplace = true
		case "--with-browser":
			o.Browser = true
		case "--no-legacy-aliases": // already removed in v0.29.0
		default:
			if arg == "--harness" {
				i++
				if i == len(args) {
					return o, errors.New("--harness needs a value")
				}
				arg += "=" + args[i]
			}
			if names, ok := strings.CutPrefix(arg, "--harness="); ok {
				for _, name := range strings.Split(names, ",") {
					if !harnessName.MatchString(name) {
						return o, errors.New("expected nonempty comma-separated harness names")
					}
					switch name {
					case "claude", "codex", "gemini", "antigravity", "pi", "cursor", "opencode", "generic":
					default:
						fmt.Fprintf(out, "note: unknown harness %q treated as generic\n", name)
						name = "generic"
					}
					if !slices.Contains(o.Harness, name) {
						o.Harness = append(o.Harness, name)
					}
				}
			} else if !strings.HasPrefix(arg, "-") && arg != "" && o.Target == "" && !strings.ContainsFunc(arg, unicode.IsControl) {
				o.Target = arg
			} else {
				return o, errors.New("unexpected installer argument")
			}
		}
	}
	if len(o.Harness) > 0 {
		o.Claude = slices.Contains(o.Harness, "claude")
	} else if !o.Claude {
		st, err := os.Stat(o.ClaudeDir)
		_, lookup := exec.LookPath("claude")
		o.Claude = err == nil && st.IsDir() || lookup == nil
	}
	if o.Global && o.Target != "" {
		return o, errors.New("select either a checkout or --global")
	}
	if !o.Global {
		if o.Target == "" {
			o.Target = "."
		}
		path, err := filepath.Abs(o.Target)
		if err != nil {
			return o, err
		}
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() {
			return o, errors.New("expected an existing checkout directory")
		}
		o.Target = path
	}
	return o, nil
}

// Check every component before creating a child. The OS aliases /tmp and
// /var on Darwin are the only links allowed; nested links must never direct a
// plugin install, generated hook or config update into an unrelated tree.
func parentDir(path string, create bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return os.ErrInvalid
	}
	dir := filepath.Dir(path)
	if dir == "/" {
		return nil
	}
	if err := parentDir(dir, create); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		st, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" && (dir == "/tmp" || dir == "/var") && st.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if !st.IsDir() {
		return fmt.Errorf("unsafe installation directory %q", dir)
	}
	return nil
}

func writeFile(path string, data []byte, mode os.FileMode, overwrite bool) error {
	return publish(path, mode, overwrite, func(dst *os.File) error { _, err := dst.Write(data); return err })
}

func publish(path string, mode os.FileMode, overwrite bool, fill func(*os.File) error) error {
	if err := parentDir(path, true); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	before, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	old, err := os.Lstat(path)
	if err == nil {
		if !old.Mode().IsRegular() || old.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return fmt.Errorf("refusing to replace %q", path)
		}
		if !overwrite {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(dir, ".talos-install-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	err = fill(f)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if after, err := os.Lstat(dir); err != nil || !os.SameFile(before, after) {
		return os.ErrPermission
	}
	if old == nil {
		return os.Link(name, path)
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(current, old) {
		return os.ErrPermission
	}
	return os.Rename(name, path)
}

func (o Options) binary() error {
	source, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()
	src, err := f.Stat()
	if err != nil {
		return err
	}
	if dst, err := os.Lstat(o.Executable); err == nil && (os.SameFile(src, dst) || sameContent(f, src, o.Executable, dst)) {
		return nil
	}
	if !o.NoOverwrite {
		if err := keepPrevious(o.Executable); err != nil {
			return err
		}
	}
	return publish(o.Executable, 0700, !o.NoOverwrite, func(dst *os.File) error { _, err := io.Copy(dst, f); return err })
}

// A rebuild of the same source is not a new version: replacing it would turn
// talos.previous into a copy of the current program and lose the rollback.
func sameContent(f *os.File, src os.FileInfo, path string, dst os.FileInfo) bool {
	if !dst.Mode().IsRegular() || dst.Size() != src.Size() {
		return false
	}
	g, err := os.Open(path)
	if err != nil {
		return false
	}
	defer g.Close()
	defer f.Seek(0, io.SeekStart)
	a := fileDigest(f)
	return a != "" && a == fileDigest(g)
}

func fileDigest(f *os.File) string {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ""
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The program an update replaces stays beside it as talos.previous (the same
// file, linked before the rename), so install.sh --rollback can run its own
// installer without a build, and a second rollback swaps them back. A running
// job keeps the file it started from either way.
func keepPrevious(path string) error {
	old, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ownRegular(old) {
		return fmt.Errorf("refusing to replace %q", path)
	}
	prev := path + ".previous"
	st, err := os.Lstat(prev)
	switch {
	case err == nil && !ownRegular(st):
		return fmt.Errorf("refusing to replace %q", prev)
	case err == nil && os.SameFile(st, old):
		return nil
	case err == nil:
		if err := os.Remove(prev); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	return os.Link(path, prev)
}

func ownRegular(st os.FileInfo) bool {
	return st.Mode().IsRegular() && st.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid())
}

func Run(ctx context.Context, args []string, out, errOut io.Writer, refresh func(context.Context, string) error) int {
	o, err := parse(args, out, errOut)
	if err == nil {
		err = o.apply(ctx)
	}
	if err != nil {
		fmt.Fprintln(errOut, "install:", err)
		return 1
	}
	if o.Global && !o.Undo && !o.NoOverwrite {
		if err := refresh(ctx, o.Executable); err != nil {
			fmt.Fprintln(errOut, "notice: could not restart the dashboard:", err)
		}
	}
	return 0
}

func (o Options) apply(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.Undo {
		return o.Statuslines(ctx)
	}
	if o.Global {
		if err := parentDir(o.Executable, true); err != nil {
			return err
		}
		for _, path := range []string{o.Home, filepath.Dir(o.Executable)} {
			st, err := os.Lstat(path)
			if err != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
				return fmt.Errorf("untrusted installation directory %q", path)
			}
		}
		if err := o.binary(); err != nil {
			return err
		}
		if o.Claude {
			o.PreviousAgents = o.previousAgents()
		}
		if err := o.bundle(ctx); err != nil {
			return err
		}
		if err := o.Pointers(); err != nil {
			return err
		}
		registered := false
		if o.Claude {
			var err error
			if registered, err = o.ClaudeAdapter(ctx); err != nil {
				return err
			}
		}
		if err := o.Statuslines(ctx); err != nil {
			return err
		}
		fmt.Fprintln(o.Out, "Talos executable:", o.Executable)
		fmt.Fprintln(o.Out, "Playbooks:", filepath.Join(o.Home, "skills"))
		setup := filepath.Join(o.Home, "skills/setup/SKILL.md")
		switch {
		case registered:
			fmt.Fprintln(o.Out, "Claude Code: run /talos:setup in your project, then /talos:pipeline.")
		case o.Claude:
			fmt.Fprintln(o.Out, "Claude Code: the talos plugin is not registered, so /talos:* commands are missing (see the plugin notice above). Until then, ask it to read", setup, "and follow it.")
		}
		fmt.Fprintln(o.Out, "In another harness, ask it to read", setup, "and follow it.")
		if ShellScripts(o.Home) {
			statusNotice(o.Out, "notice: the shell scripts in %s are still there and work as before, with their own role files in %s. Timers, aliases and login services that call them do not use native Talos until you change them to %s. Permission rules of your own that name the scripts do not cover that program.", filepath.Join(o.Home, "scripts"), filepath.Join(o.Home, "agents"), shellQuote(o.Executable))
		}
	} else {
		if !o.NoAgentsMD {
			args := []string{"write", o.Target}
			if len(o.Harness) > 0 {
				args = append(args, "--harness", strings.Join(o.Harness, ","))
			}
			if o.Import {
				args = append(args, "--import-agents-md")
			}
			if Instructions(args, o.Out, o.Err) != 0 {
				fmt.Fprintln(o.Err, "notice: could not write the Talos instructions; continuing with project setup")
			}
		}
		if err := writeFile(filepath.Join(o.Target, "talos.pipeline.schema.json"), talos.SettingsSchema(), 0644, true); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(o.Target, "talos.pipeline.json")); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(o.Out, "Configure talos.pipeline.json using", filepath.Join(o.Home, "talos.pipeline.json.example"))
		}
	}
	if err := o.Dependencies(ctx); err != nil {
		return err
	}
	dir := o.Target
	if o.Global {
		dir = o.Home
	}
	for _, ext := range []string{"yml", "yaml"} {
		if name := filepath.Join(dir, "talos.pipeline."+ext); isRegular(name) {
			fmt.Fprintf(o.Err, "notice: convert %q to talos.pipeline.json and remove the legacy file before running Talos.\n", name)
		}
	}
	if !o.Global {
		fmt.Fprintln(o.Out, "From the project, run talos config --show to check inherited settings, then talos env before talos run. For a new hosted project, run talos bootstrap-labels first.")
	}
	return nil
}

func isRegular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}
