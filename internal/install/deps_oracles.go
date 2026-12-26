package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	oraclesPackage = "@tanstack/oracles"
	maxOracles     = 64 << 20
)

// An oraclePackage is held in memory until all of it has been checked, so a
// package that is refused changes nothing on disk.
type oraclePackage struct {
	version string
	size    int64
	files   map[string]oracleFile
}

type oracleFile struct {
	data []byte
	mode os.FileMode
}

var oraclesVersion = regexp.MustCompile(`^[0-9A-Za-z.+-]+$`)

func oraclesPath(name string) bool {
	return name == "package.json" || name == "LICENSE" || strings.HasPrefix(name, "skills/") || strings.HasPrefix(name, "docs/")
}

// Any link is refused, also outside the copied directories: it could pull a
// file of this machine into the checkout.
func (p *oraclePackage) add(name string, mode os.FileMode, r io.Reader) error {
	switch {
	case mode&os.ModeSymlink != 0:
		return errors.New("holds a symlink; nothing was copied")
	case mode.IsDir():
		return nil
	case !mode.IsRegular():
		return errors.New("holds a special file; nothing was copied")
	case !fs.ValidPath(name):
		return errors.New("holds an unsafe path; nothing was copied")
	case !oraclesPath(name):
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxOracles-p.size+1))
	if err != nil {
		return err
	}
	if p.size += int64(len(data)); p.size > maxOracles {
		return errors.New("is too large; nothing was copied")
	}
	p.files[name] = oracleFile{data, 0644 | mode.Perm()&0111}
	return nil
}

func (p *oraclePackage) check() error {
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(p.files["package.json"].data, &manifest) != nil || !oraclesVersion.MatchString(manifest.Version) {
		return errors.New("has no usable version in package.json")
	}
	p.version = manifest.Version
	for _, dir := range []string{"skills/", "docs/"} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(p.files)), func(name string) bool { return strings.HasPrefix(name, dir) }) {
			return errors.New("has no skills/ and docs/")
		}
	}
	return nil
}

func (p *oraclePackage) fromDir(root string) error {
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || !oraclesPath(rel) {
			return p.add(rel, st.Mode(), nil)
		}
		if st.Size() > maxOracles {
			return errors.New("is too large; nothing was copied")
		}
		data, st, err := readInstruction(name)
		if err == nil && !st.Mode().IsRegular() {
			err = errors.New("changed while reading")
		}
		if err != nil {
			return err
		}
		return p.add(rel, st.Mode(), bytes.NewReader(data))
	})
}

func (p *oraclePackage) fromTarball(name string) error {
	st, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("is not a regular file")
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	unpacked, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("could not be extracted: %w", err)
	}
	// The limit also bounds the entries that are skipped.
	archive := tar.NewReader(io.LimitReader(unpacked, maxOracles))
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("could not be extracted: %w", err)
		}
		mode := header.FileInfo().Mode()
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if header.Typeflag == tar.TypeLink {
			mode |= os.ModeSymlink
		}
		rel, ok := strings.CutPrefix(path.Clean(header.Name), "package/")
		if !ok && mode.IsRegular() {
			continue
		}
		if err := p.add(rel, mode, archive); err != nil {
			return err
		}
	}
}

// fetchOracles reads TALOS_ORACLES_SOURCE, a directory shaped like the
// extracted package, or the latest release as `npm pack` verified it.
func (o Options) fetchOracles(ctx context.Context) (*oraclePackage, error) {
	p := &oraclePackage{files: map[string]oracleFile{}}
	if source := o.env("TALOS_ORACLES_SOURCE"); source != "" {
		root, err := filepath.EvalSymlinks(source)
		if st, statErr := os.Stat(root); err != nil || statErr != nil || !st.IsDir() {
			return nil, fmt.Errorf("TALOS_ORACLES_SOURCE is not a directory: %s", source)
		}
		err = p.fromDir(root)
		if err == nil {
			err = p.check()
		}
		if err != nil {
			return nil, fmt.Errorf("%s %w", source, err)
		}
		return p, nil
	}
	if o.look("npm") == "" {
		return nil, errors.New("npm not found")
	}
	tmp, cleanup, err := scratch()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	var rows statusRows
	if err := o.command(ctx, tmp, &rows, &rows, "npm", "pack", oraclesPackage+"@latest"); err != nil {
		why := outputLine(&rows, false)
		if why == "" {
			why = err.Error()
		}
		return nil, fmt.Errorf("'npm pack %s@latest' failed: %s", oraclesPackage, why)
	}
	tarballs, _ := filepath.Glob(filepath.Join(tmp, "*.tgz"))
	if len(tarballs) != 1 {
		return nil, fmt.Errorf("'npm pack %s@latest' left no single tarball", oraclesPackage)
	}
	err = p.fromTarball(tarballs[0])
	if err == nil {
		err = p.check()
	}
	if err != nil {
		return nil, fmt.Errorf("the %s tarball %w", oraclesPackage, err)
	}
	return p, nil
}

// vendor replaces the package's parts of tree. Talos rewrites them on every
// install, and VERSION records that it did; any other file there is left alone.
func (p *oraclePackage) vendor(tree string, force bool) error {
	if st, err := os.Lstat(tree); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; nothing was written through it", tree)
	}
	if err := usableDir(tree); err != nil {
		return err
	}
	exists := func(part string) bool { _, err := os.Lstat(filepath.Join(tree, part)); return err == nil }
	if (exists("skills") || exists("docs")) && !exists("VERSION") && !force {
		return fmt.Errorf("%s holds skills/ or docs/ but no VERSION, so Talos did not write it (pass --force to replace them)", tree)
	}
	if err := sharedDir(tree); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(tree, ".install-oracles.*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	p.files["VERSION"] = oracleFile{[]byte(p.version + "\n"), 0644}
	for name, file := range p.files {
		if name == "package.json" {
			continue
		}
		dest := filepath.Join(stage, "new", filepath.FromSlash(name))
		if err := sharedDir(filepath.Dir(dest)); err != nil {
			return err
		}
		if err := writeFile(dest, file.data, file.mode, false); err != nil {
			return err
		}
	}
	if err := os.Mkdir(filepath.Join(stage, "old"), 0700); err != nil {
		return err
	}
	for _, part := range []string{"VERSION", "skills", "docs", "LICENSE"} {
		if err := replacePart(tree, stage, part); err != nil {
			return err
		}
	}
	return nil
}

// replacePart moves the previous copy aside, so that a failure can put it back.
// Renaming moves a link itself, never what it points at.
func replacePart(tree, stage, part string) error {
	dest, old, next := filepath.Join(tree, part), filepath.Join(stage, "old", part), filepath.Join(stage, "new", part)
	err := os.Rename(dest, old)
	had := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	err = os.Rename(next, dest)
	if errors.Is(err, os.ErrNotExist) && part == "LICENSE" {
		return nil
	}
	if err != nil && had {
		err = errors.Join(err, os.Rename(old, dest))
	}
	return err
}

// oracleFrontmatter returns the name: and description: lines byte for byte,
// with the indented lines of a value that continues.
func oracleFrontmatter(data []byte) ([]byte, bool) {
	var kept []byte
	var name, description, keep bool
	first := true
	for line := range bytes.Lines(data) {
		text := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		fence := string(text) == "---"
		if first && !fence || !first && fence {
			break
		}
		if first {
			first = false
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("name:")):
			name, keep = true, true
		case bytes.HasPrefix(line, []byte("description:")):
			description, keep = true, true
		case keep && (line[0] == ' ' || line[0] == '\t'):
		default:
			keep = false
		}
		if keep {
			kept = append(kept, line...)
		}
	}
	return terminateInstruction(kept), name && description
}

func oraclePointer(name, fallback string, frontmatter []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\n%s---\n", frontmatter)
	fmt.Fprintln(&b, "This is a Talos pointer to a TanStack Oracles skill; the skill is not copied here.")
	fmt.Fprintf(&b, "When `node_modules/%s/skills/%s/SKILL.md` exists, read it in full and follow it: it matches the release this repo pins.\n", oraclesPackage, name)
	fmt.Fprintf(&b, "Otherwise read `%s/skills/%s/SKILL.md` in full and follow it.\n", fallback, name)
	fmt.Fprintln(&b, "Resolve its relative links from the file you read.")
	return b.Bytes()
}

// pointers writes one thin skill per upstream skill. The repo's own release
// comes first, then the vendored tree under the name fallback.
func (p *oraclePackage) pointers(o Options, skills, fallback string) error {
	list, err := readVendorList(filepath.Join(skills, ".oracles-manifest"))
	if err != nil {
		return fmt.Errorf("%s/.oracles-manifest: %w; no pointer was written", skills, err)
	}
	upstream, count := map[string]bool{}, 0
	for _, file := range slices.Sorted(maps.Keys(p.files)) {
		name, ok := strings.CutPrefix(file, "skills/")
		if name, ok = strings.CutSuffix(name, "/SKILL.md"); !ok || strings.Contains(name, "/") {
			continue
		}
		if !skillName.MatchString(name) {
			statusNotice(o.Out, "  oracles: notice: unusable skill name, no pointer: %s", name)
			continue
		}
		upstream[name] = true
		listed := list.prev[name]
		if listed {
			list.kept[name] = true
		}
		dest, st, link, err := skillFile(skills, name)
		frontmatter, usable := oracleFrontmatter(p.files[file].data)
		switch {
		case link:
			statusNotice(o.Out, "  skip (symlink): %s", dest)
			continue
		case err == nil && st != nil && !listed && !o.Force:
			statusNotice(o.Out, "  skip (exists): %s  (pass --force to overwrite)", dest)
			continue
		case err == nil && !usable:
			statusNotice(o.Out, "  oracles: notice: no name: and description: in skill %s, no pointer written", name)
			continue
		case err == nil:
			err = putShared(dest, oraclePointer(name, fallback, frontmatter), st)
		}
		if err != nil {
			statusNotice(o.Out, "  oracles: notice: could not write %s: %v", dest, err)
			continue
		}
		list.kept[name] = true
		count++
	}
	list.keepDropped(o.Out, "oracles", upstream)
	if err := list.save(); err != nil {
		statusNotice(o.Out, "  oracles: notice: could not write %s: %v", list.path, err)
	}
	statusNotice(o.Out, "oracles: %s (%s), %d skill(s) into %s/", p.version, oraclesPackage, count, skills)
	return nil
}

// oracles vendors the package into tree. An empty skills writes no pointers.
func (o Options) oracles(ctx context.Context, tree, skills, fallback string) {
	fmt.Fprintln(o.Out)
	if o.NoOracles {
		fmt.Fprintln(o.Out, "oracles: skipped (--no-oracles)")
		return
	}
	p, err := o.fetchOracles(ctx)
	if err == nil {
		err = p.vendor(tree, o.Force)
	}
	if err != nil {
		statusNotice(o.Out, "oracles: SKIPPED: %v", err)
		return
	}
	if skills == "" {
		statusNotice(o.Out, "oracles: %s (%s) into %s/; no pointer skills (Claude Code adapter skipped)", p.version, oraclesPackage, tree)
		return
	}
	if err = usableDir(skills); err == nil {
		err = p.pointers(o, skills, fallback)
	}
	if err != nil {
		statusNotice(o.Out, "oracles: %s (%s) into %s/; notice: %v", p.version, oraclesPackage, tree, err)
	}
}
