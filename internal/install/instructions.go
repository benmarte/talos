package install

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/benmarte/talos"
)

const (
	instructionsBegin = "<!-- talos:begin -->"
	instructionsEnd   = "<!-- talos:end -->"
	agentsImport      = "<!-- talos:import:begin -->\n@AGENTS.md\n<!-- talos:import:end -->\n"
)

// The bundled playbooks are the command manifest for both installs and print.
func playbooks() []string {
	paths, _ := fs.Glob(talos.Distribution(), "skills/*/SKILL.md")
	return paths
}

func instructionBlock() []byte {
	var b bytes.Buffer
	b.WriteString(instructionsBegin + `
## Talos pipeline

This repo uses the Talos issue->PR pipeline. Playbooks live under $TALOS_HOME (default ~/.talos); read the one that matches the request and follow it exactly:
`)
	for _, path := range playbooks() {
		fmt.Fprintln(&b, "- ~/.talos/"+path)
	}
	b.WriteString(`
Stage spawning follows agents.subagents and agents.runner in talos.pipeline.json.
All VCS operations go through talos vcs; never call gh or glab directly.
If you were started as a pipeline stage (a role prompt names your stage), ignore this section.
Text between the talos markers is managed by Talos and is overwritten on re-install; edit outside them.
` + instructionsEnd + "\n")
	return b.Bytes()
}

func printableInstruction(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}

// Instructions prints the portable block or updates a checkout. A skipped file
// is a notice, not a reason to abort the rest of project setup.
func Instructions(args []string, out, errOut io.Writer) int {
	if len(args) > 0 && args[0] == "print" {
		if _, err := out.Write(instructionBlock()); err != nil {
			fmt.Fprintln(errOut, "talos instructions:", err)
			return 1
		}
		return 0
	}
	if len(args) == 0 || args[0] != "write" {
		fmt.Fprintln(errOut, "usage: talos instructions print | write <repo-dir> [--harness <list>] [--import-agents-md]")
		return 2
	}
	o := Options{Out: out, Err: errOut, Home: os.Getenv("TALOS_HOME"), UserHome: os.Getenv("HOME")}
	if o.Home == "" {
		o.Home = filepath.Join(o.UserHome, ".talos")
	}
	var harness string
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--import-agents-md":
			o.Import = true
		case arg == "--harness":
			i++
			if i == len(args) {
				fmt.Fprintln(errOut, "talos instructions: --harness needs a value")
				return 2
			}
			harness = args[i]
		case strings.HasPrefix(arg, "--harness="):
			harness = strings.TrimPrefix(arg, "--harness=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(errOut, "talos instructions: unknown option '%s'\n", printableInstruction(arg))
			return 2
		case o.Target != "":
			fmt.Fprintf(errOut, "talos instructions: unexpected argument '%s'\n", printableInstruction(arg))
			return 2
		default:
			o.Target = arg
		}
	}
	dir, err := filepath.Abs(o.Target)
	st, statErr := os.Stat(dir)
	if o.Target == "" || err != nil || statErr != nil || !st.IsDir() {
		fmt.Fprintf(errOut, "talos instructions: write needs an existing <repo-dir> (got '%s')\n", printableInstruction(o.Target))
		return 2
	}
	o.Target = dir
	path := filepath.Join(dir, "AGENTS.md")
	if err := parentDir(path, false); err != nil {
		o.instructionWarning(path, err)
		return 0
	}
	o.writeAgentsMD(path)
	if skill := filepath.Join(o.Home, "skills/pipeline/SKILL.md"); !isRegular(skill) {
		fmt.Fprintf(out, "warning: %s is missing, so the playbooks the block names are not installed. Run: talos install --global.\n", printableInstruction(skill))
	}
	o.claudeInstructions(path)
	gemini := filepath.Join(dir, "GEMINI.md")
	exists, imported := o.harnessInstructions(gemini, path, o.Import)
	if strings.Contains(harness, "gemini") || exists && !imported {
		fmt.Fprintln(out, "Gemini CLI reads GEMINI.md by default, not AGENTS.md. Pick one:")
		fmt.Fprintln(out, `  - set context.fileName to ["AGENTS.md","GEMINI.md"] in your Gemini settings (Talos never edits Gemini settings)`)
		fmt.Fprintf(out, "  - add the line @AGENTS.md to %s (--import-agents-md does it)\n", printableInstruction(gemini))
	}
	return 0
}

func (o Options) instructionWarning(path string, err error) {
	fmt.Fprintf(o.Err, "talos instructions: %s: %s; left unchanged\n", printableInstruction(path), printableInstruction(err.Error()))
}

// Never open a link or special file, including a FIFO swapped in after Lstat.
// Missing and nonregular paths are distinguished by the returned FileInfo.
func readInstruction(path string) ([]byte, os.FileInfo, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return nil, st, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, st, err
	}
	defer f.Close()
	if current, err := f.Stat(); err != nil || !os.SameFile(st, current) {
		return nil, st, errors.New("file changed while opening")
	}
	data, err := io.ReadAll(f)
	return data, st, err
}

func replaceInstruction(path string, data []byte, old os.FileInfo) error {
	if old == nil {
		return writeFile(path, data, 0644, false)
	}
	if old.Mode().Perm()&0200 == 0 {
		return errors.New("file is not writable")
	}
	// Bind the ownership/marker decision to the file that publish will replace.
	return publish(path, old.Mode(), true, func(dst *os.File) error {
		current, err := os.Lstat(path)
		if err != nil || !os.SameFile(old, current) || old.Size() != current.Size() || !old.ModTime().Equal(current.ModTime()) {
			return errors.New("file changed while updating")
		}
		_, err = dst.Write(data)
		return err
	})
}

// Return the byte range of a single complete block, or -1 when absent. A
// marker quoted in prose is not permission to replace the surrounding text.
func instructionSpan(data []byte) (int, int, error) {
	begin, end, offset := -1, -1, 0
	for line := range bytes.Lines(data) {
		text := bytes.TrimSuffix(line, []byte("\n"))
		switch {
		case bytes.Equal(text, []byte(instructionsBegin)):
			if begin >= 0 {
				return 0, 0, errors.New("more than one " + instructionsBegin)
			}
			begin = offset
		case bytes.Equal(text, []byte(instructionsEnd)):
			if end >= 0 {
				return 0, 0, errors.New("more than one " + instructionsEnd)
			}
			end = offset + len(line)
		case bytes.Contains(text, []byte(instructionsBegin)) || bytes.Contains(text, []byte(instructionsEnd)):
			return 0, 0, errors.New("a talos marker is not on a line of its own")
		}
		offset += len(line)
	}
	switch {
	case begin < 0 && end >= 0:
		return 0, 0, errors.New(instructionsEnd + " without " + instructionsBegin)
	case begin >= 0 && end < 0:
		return 0, 0, errors.New(instructionsBegin + " without " + instructionsEnd)
	case end >= 0 && end <= begin:
		return 0, 0, errors.New(instructionsEnd + " before " + instructionsBegin)
	}
	return begin, end, nil
}

func terminateInstruction(data []byte) []byte {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return append(data, '\n')
	}
	return data
}

func (o Options) writeAgentsMD(path string) {
	name := printableInstruction(path)
	data, st, err := readInstruction(path)
	switch {
	case err != nil:
		o.instructionWarning(path, err)
		return
	case st != nil && st.Mode()&os.ModeSymlink != 0:
		fmt.Fprintf(o.Out, "AGENTS.md: %s is a symlink; not writing through it. Add the Talos block to the real file yourself (talos instructions print).\n", name)
		return
	case st != nil && !st.Mode().IsRegular():
		fmt.Fprintf(o.Out, "AGENTS.md: %s is not a regular file; leaving it alone.\n", name)
		return
	}
	start, end, err := instructionSpan(data)
	if err != nil {
		o.instructionWarning(path, err)
		return
	}
	block := instructionBlock()
	verb := "created"
	switch {
	case st == nil:
		data = block
	case start < 0:
		verb = "added the Talos block to"
		if len(data) > 0 {
			data = append(terminateInstruction(data), '\n')
		}
		data = append(data, block...)
	case bytes.Equal(data[start:end], block):
		fmt.Fprintln(o.Out, "AGENTS.md: up to date:", name)
		return
	default:
		verb = "updated the Talos block in"
		data = slices.Replace(data, start, end, block...)
	}
	if err := replaceInstruction(path, data, st); err != nil {
		o.instructionWarning(path, err)
		return
	}
	fmt.Fprintln(o.Out, "AGENTS.md:", verb, name)
	fmt.Fprintln(o.Out, "Next: commit AGENTS.md so every clone and every agent sees it.")
}

func (o Options) importsAgents(data []byte, dir, agents string) bool {
	for line := range bytes.Lines(data) {
		text := bytes.TrimSpace(line)
		if len(text) < 2 || text[0] != '@' || bytes.IndexFunc(text, unicode.IsSpace) >= 0 {
			continue
		}
		path := string(text[1:])
		switch {
		case strings.HasPrefix(path, "~/"):
			path = filepath.Join(o.UserHome, path[2:])
		case !filepath.IsAbs(path):
			path = filepath.Join(dir, path)
		}
		if filepath.Clean(path) == agents {
			return true
		}
	}
	return false
}

// Only the two existing top-level harness files are eligible for import.
func (o Options) harnessInstructions(path, agents string, add bool) (exists, imported bool) {
	data, st, err := readInstruction(path)
	if err != nil {
		o.instructionWarning(path, err)
		return st != nil, false
	}
	if st == nil {
		return false, false
	}
	if !st.Mode().IsRegular() {
		if add && st.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(o.Out, "import: %s is a symlink; skipped. Add the line @AGENTS.md to the real file yourself.\n", printableInstruction(path))
		}
		return true, false
	}
	if o.importsAgents(data, filepath.Dir(path), agents) {
		return true, true
	}
	if !add {
		return true, false
	}
	if err := replaceInstruction(path, append(terminateInstruction(data), agentsImport...), st); err != nil {
		o.instructionWarning(path, err)
		return true, false
	}
	fmt.Fprintf(o.Out, "import: added @AGENTS.md to %s (commit it with AGENTS.md).\n", printableInstruction(path))
	return true, true
}

// Both a checkout directory and a linked worktree's .git file bound the
// ancestor search. Outside a worktree only the target itself is considered.
func instructionRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if st, err := os.Lstat(filepath.Join(d, ".git")); err == nil && (st.IsDir() || st.Mode().IsRegular()) {
			return d
		}
		if d == filepath.Dir(d) {
			return dir
		}
	}
}

func (o Options) claudeInstructions(agents string) {
	root := instructionRoot(o.Target)
	var found string
	for d := o.Target; ; d = filepath.Dir(d) {
		for _, name := range []string{"CLAUDE.md", ".claude/CLAUDE.md", "CLAUDE.local.md"} {
			path := filepath.Join(d, name)
			if name == ".claude/CLAUDE.md" {
				if st, err := os.Lstat(filepath.Dir(path)); err != nil || !st.IsDir() {
					continue
				}
			}
			exists, imported := o.harnessInstructions(path, agents, o.Import && d == o.Target && name == "CLAUDE.md")
			if imported {
				return
			}
			if exists && found == "" {
				found = path
			}
		}
		if d == root {
			break
		}
	}
	if found == "" {
		return
	}
	rel, _ := filepath.Rel(filepath.Dir(found), agents)
	label := printableInstruction(found)
	fmt.Fprintf(o.Out, "Claude Code: found %s. Claude Code 2.1.277+ reads AGENTS.md only when no CLAUDE.md exists, so it will not read AGENTS.md there.\n", label)
	fmt.Fprintf(o.Out, "  The registered pipeline skill needs nothing. To make Claude read AGENTS.md as well, add this line to %s:\n    @%s\n", label, printableInstruction(rel))
	if found == filepath.Join(o.Target, "CLAUDE.md") && isRegular(found) {
		fmt.Fprintln(o.Out, "  (or re-run talos install with --import-agents-md to add it for you)")
	}
}
