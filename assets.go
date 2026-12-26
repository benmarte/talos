// Package talos provides the role profiles and templates shipped with Talos.
package talos

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Explicit globs include underscore-prefixed prompt fragments.
//
//go:embed agents/*.md templates/prompts/*.md templates/comments/*.md templates/notifications/*.md templates/mcp/*.json
var assets embed.FS

//go:embed talos.pipeline.schema.json
var settingsSchema []byte

// SettingsSchema is the shipped settings schema, separate from the files
// materialized for each agent. Callers must not modify the returned bytes.
func SettingsSchema() []byte { return settingsSchema }

// Assets returns the read-only shipped files, rooted at agents/ and templates/.
func Assets() fs.FS { return assets }

// Materialize creates a private copy for a runner requiring filesystem paths.
// parent must be a trusted temporary directory; empty selects os.TempDir().
// Call cleanup after the runner exits.
func Materialize(parent string) (dir string, cleanup func() error, err error) {
	if parent == "" {
		parent = os.TempDir()
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", nil, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", nil, err
	}
	run, err := os.MkdirTemp(parent, "talos-assets-")
	if err != nil {
		return "", nil, err
	}
	original, err := os.Lstat(run)
	if err != nil {
		return "", nil, errors.Join(err, os.Remove(run))
	}
	cleanup = sync.OnceValue(func() error {
		current, err := os.Lstat(run)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !os.SameFile(original, current) {
			return errors.New("talos: refusing to remove replaced assets directory")
		}
		return os.RemoveAll(run)
	})
	if err := copyAssets(run); err != nil {
		return "", nil, errors.Join(err, cleanup())
	}
	return run, cleanup, nil
}

func copyAssets(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		local, err := filepath.Localize(name)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return root.Mkdir(local, 0o700)
		}
		src, err := assets.Open(name)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		return errors.Join(err, dst.Close())
	})
}
