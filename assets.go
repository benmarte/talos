// Package talos provides the role profiles and templates shipped with Talos.
package talos

import (
	"bytes"
	"embed"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Explicit globs include underscore-prefixed prompt fragments.
//
//go:embed agents/*.md templates/prompts/*.md templates/comments/*.md templates/notifications/*.md templates/mcp/*.json
var assets embed.FS

//go:embed talos.pipeline.schema.json
var releaseSchema []byte

// SettingsSchema is the shipped settings schema, separate from the files
// materialized for each agent. Callers must not modify the returned bytes.
// It is the v0.29.0 schema, whose file stays as released, with the dashboard
// keys that the native command adds or explains.
func SettingsSchema() []byte { return settingsSchema() }

const machineKey = "One choice per machine: honoured only at the top level of the user-level file."

var settingsSchema = sync.OnceValue(func() []byte {
	head, rest, ok := bytes.Cut(releaseSchema, []byte("\n    \"dashboard\": {\n"))
	section, tail, end := bytes.Cut(rest, []byte("\n    },\n"))
	if !ok || !end {
		panic("talos: the settings schema has no dashboard section")
	}
	text := string(section)
	// Each note extends the description of one key. The first sentence states
	// the key's scope and is read by the settings pages.
	describe := func(indent, key, note string) {
		at := "\n" + indent + `"` + key + `": {`
		before, after, found := strings.Cut(text, at)
		if !found || !strings.Contains(after, machineKey) {
			panic("talos: the settings schema does not describe dashboard " + key)
		}
		text = before + at + strings.Replace(after, machineKey, machineKey+" "+note, 1)
	}
	const local, remote = "        ", "            "
	describe(local, "port", "The editor's port on 127.0.0.1, 1024-65535; 7410 when unset. --port N outranks it. A busy port is an error, never another port.")
	describe(remote, "port", "The separate read-only listener on 127.0.0.1, 1024-65535, usually 7411; never dashboard.port. A tunnel or proxy points here, not at the editor.")
	describe(remote, "team", "Cloudflare Access only: the team name. Not together with issuer.")
	describe(remote, "aud", "The exact audience of the tokens: the Access application's AUD tag, or the one your issuer writes for this dashboard.")
	describe(remote, "emails", "The addresses that may look. With issuer, the token must also say email_verified: true.")
	describe(remote, "certs_url", "Where the RS256 signing keys (JWKS) are read: https:// or file:///. Required with issuer; that file must be readable by its owner only.")
	// The section's own description is the last one.
	at := strings.LastIndex(text, machineKey) + len(machineKey)
	text = text[:at] + " Read-only pages for a signed-in edge, off when unset. Use team for Cloudflare Access, or issuer, certs_url and assertion_header for another edge." + text[at:]
	certs, after, found := strings.Cut(text, "\n"+remote+"\"certs_url\": {")
	entry, after, closed := strings.Cut(after, "\n"+remote+"}")
	if !found || !closed {
		panic("talos: the settings schema has no dashboard.remote.certs_url")
	}
	added := ""
	for _, key := range [][2]string{
		{"issuer", "Another secure edge than Cloudflare Access: the exact https:// issuer (iss) of its RS256 tokens. Not together with team."},
		{"assertion_header", "With issuer: Authorization (a Bearer token), or the name of the one header in which your proxy passes the token."},
	} {
		added += ",\n" + remote + `"` + key[0] + "\": {\n" + remote + "  \"type\": \"string\",\n" + remote + `  "description": "` + machineKey + " " + key[1] + "\"\n" + remote + "}"
	}
	text = certs + "\n" + remote + "\"certs_url\": {" + entry + "\n" + remote + "}" + added + after
	return slices.Concat(head, []byte("\n    \"dashboard\": {\n"), []byte(text), []byte("\n    },\n"), tail)
})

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
