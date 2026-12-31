package install

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// installed compares only managed entries. Every directory in a package is
// implied by a file, so an empty directory or an extra leaf is stale, too.
func (p *oraclePackage) installed(tree string) bool {
	matched := 0
	var match func(string) bool
	match = func(name string) bool {
		file, want := p.files[name]
		dest := filepath.Join(tree, name)
		st, err := os.Lstat(dest)
		if err != nil {
			return name == "LICENSE" && !want && errors.Is(err, os.ErrNotExist)
		}
		if !want {
			if !st.IsDir() {
				return false
			}
			entries, err := os.ReadDir(dest)
			if err != nil || len(entries) == 0 {
				return false
			}
			for _, entry := range entries {
				if !match(name + "/" + entry.Name()) {
					return false
				}
			}
			return true
		}
		if !st.Mode().IsRegular() || st.Mode().Perm() != file.mode || st.Size() != int64(len(file.data)) {
			return false
		}
		data, current, err := readInstruction(dest)
		matched++
		return err == nil && current != nil && unchanged(st, current) && bytes.Equal(data, file.data)
	}
	for _, part := range oracleParts {
		if !match(part) {
			return false
		}
	}
	return matched == len(p.files)
}

// Save both sides of a subtree replacement before moving anything. Saving
// the old parts covers dropped files; saving every destination also records
// missing leaves and their missing ancestors, including tree itself.
func (p *oraclePackage) saveDestinations(tree string) error {
	if guard == nil || guard.backup == nil {
		return nil
	}
	for _, part := range oracleParts {
		if err := guard.save(filepath.Join(tree, part)); err != nil {
			return err
		}
	}
	for name := range p.files {
		dest := filepath.Join(tree, name)
		if err := guard.save(dest); err != nil {
			return err
		}
		// Don't change a directory into a file in a guarded swap. The
		// backup's ancestor check already refuses the inverse conflict.
		if st, err := os.Lstat(dest); err == nil && st.IsDir() {
			return fmt.Errorf("cannot safely replace directory %s with a file during upgrade", dest)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

const oracleStageName = ".install-oracles"

// The journal names the exclusive backup directory before any upgrade
// writes. A fixed child there needs no second record or wildcard cleanup.
func newOracleStage(tree string) (string, error) {
	if guard == nil || guard.oracleStage == "" {
		return os.MkdirTemp(filepath.Dir(tree), oracleStageName+".*")
	}
	stage := guard.oracleStage
	if err := checkAncestors(stage); err != nil {
		return "", err
	}
	return stage, os.Mkdir(stage, 0700)
}

func removeOracleStage(stage string) error {
	if err := checkAncestors(stage); err != nil {
		return err
	}
	if err := os.RemoveAll(stage); !errors.Is(err, fs.ErrPermission) {
		return err
	}
	// A displaced package may have read-only directories. Only change
	// directories in the private stage, never the targets of links in it.
	if err := filepath.WalkDir(stage, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chmod(path, 0700)
	}); err != nil {
		return err
	}
	return os.RemoveAll(stage)
}

func (p *oraclePackage) stage(next string) error {
	defer guard.pause()()
	for name, file := range p.files {
		dest := filepath.Join(next, filepath.FromSlash(name))
		if err := sharedDir(filepath.Dir(dest)); err != nil {
			return err
		}
		if err := writeFile(dest, file.data, file.mode, false); err != nil {
			return err
		}
	}
	return nil
}

// Oracles is optional. A failed swap must undo earlier moves immediately,
// even when the rest of the installation succeeds and no rollback runs.
func replaceOracleParts(tree, stage string) (err, undoErr error) {
	if err := os.Mkdir(filepath.Join(stage, "old"), 0700); err != nil {
		return err, nil
	}
	type move struct{ from, to string }
	moved := make([]move, 0, 2*len(oracleParts))
	defer func() {
		if err != nil {
			for _, m := range slices.Backward(moved) {
				undoErr = errors.Join(undoErr, os.Rename(m.to, m.from))
			}
		}
	}()
	for _, part := range oracleParts {
		dest := filepath.Join(tree, part)
		old := filepath.Join(stage, "old", part)
		if err := os.Rename(dest, old); err == nil {
			moved = append(moved, move{dest, old})
		} else if !errors.Is(err, os.ErrNotExist) {
			return err, nil
		}
		next := filepath.Join(stage, "new", part)
		if err := os.Rename(next, dest); err == nil {
			moved = append(moved, move{next, dest})
		} else if part != "LICENSE" || !errors.Is(err, os.ErrNotExist) {
			return err, nil
		}
	}
	return nil, nil
}
