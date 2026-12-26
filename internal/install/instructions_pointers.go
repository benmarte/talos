package install

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/benmarte/talos"
)

const pointerMarker = "<!-- talos:pointer -->"

// Pointers registers thin user-level skills only on explicit selection. A
// collision at one command must not prevent the other commands from installing.
func (o Options) Pointers() error {
	if !o.Global {
		return nil
	}
	var selected []string
	for _, h := range []string{"codex", "pi", "cursor", "opencode"} {
		if slices.Contains(o.Harness, h) {
			selected = append(selected, h)
		}
	}
	if len(selected) == 0 {
		fmt.Fprintf(o.Out, "Agents pointer skills skipped (not selected: --harness has none of codex, pi, cursor, opencode; nothing is written under %s).\n", o.AgentsDir)
		return nil
	}
	skills := filepath.Join(o.AgentsDir, "skills")
	fmt.Fprintf(o.Out, "\nAgents pointer skills (%s; selected: %s):\n", skills, strings.Join(selected, ", "))
	if err := parentDir(o.AgentsDir, false); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(o.Out, "  notice: %v; nothing was written.\n", err)
		return nil
	}
	if !o.pointerDirectory(o.AgentsDir) || !o.pointerDirectory(skills) {
		return nil
	}
	for _, src := range playbooks() {
		cmd := filepath.Base(filepath.Dir(src))
		dir := filepath.Join(skills, "talos-"+cmd)
		if !o.pointerDirectory(dir) {
			continue
		}
		dest := filepath.Join(dir, "SKILL.md")
		if err := o.installPointer(src, cmd, dest); err != nil {
			fmt.Fprintf(o.Out, "  notice: %s: %v; nothing was written.\n", dest, err)
		}
	}
	return nil
}

func (o Options) pointerDirectory(path string) bool {
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist), err == nil && st.IsDir():
		return true
	case err != nil:
		fmt.Fprintf(o.Out, "  notice: %v; nothing was written.\n", err)
	case st.Mode()&os.ModeSymlink != 0:
		fmt.Fprintf(o.Out, "  notice: %s is a symlink; nothing was written through it.\n", path)
	default:
		fmt.Fprintf(o.Out, "  notice: %s is not a directory; nothing was written.\n", path)
	}
	return false
}

func pointerDescription(src string) (string, error) {
	f, err := talos.Distribution().Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	if s.Scan() && s.Text() == "---" {
		for s.Scan() && s.Text() != "---" {
			if bytes.HasPrefix(s.Bytes(), []byte("description:")) {
				return s.Text(), nil
			}
		}
	}
	if err := s.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%s has no description line", src)
}

func (o Options) installPointer(src, cmd, dest string) error {
	old, st, err := readInstruction(dest)
	if err != nil {
		return err
	}
	if st != nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return errors.New("is a symlink")
		}
		if !st.Mode().IsRegular() {
			return errors.New("is not a regular file")
		}
		managed := false
		for line := range bytes.Lines(old) {
			if bytes.Equal(bytes.TrimSuffix(line, []byte("\n")), []byte(pointerMarker)) {
				managed = true
				break
			}
		}
		if !managed {
			fmt.Fprintf(o.Out, "  warning: %s exists and is not a Talos pointer; left untouched.\n", dest)
			return nil
		}
		if o.NoOverwrite {
			fmt.Fprintf(o.Out, "  skip (exists): %s  (pass --force to overwrite)\n", dest)
			return nil
		}
	}
	desc, err := pointerDescription(src)
	if err != nil {
		return err
	}
	data := []byte("---\nname: talos-" + cmd + "\n" + desc + "\n---\n" + pointerMarker + "\n" +
		"This is a thin Talos pointer; the playbook is not copied here, so it cannot drift.\n" +
		"Read `~/.talos/" + src + "` (or `$TALOS_HOME/" + src + "` when TALOS_HOME is set) with your file-read tool, then follow it exactly.\n" +
		"If that file does not exist, tell the user to run `talos install --global`, and stop.\n")
	if !bytes.Equal(old, data) {
		if err := replaceInstruction(dest, data, st); err != nil {
			return err
		}
	}
	fmt.Fprintln(o.Out, "  installed:", dest)
	return nil
}
