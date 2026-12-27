// Package settings reads and edits Talos's two config files, the user file
// <TALOS_HOME>/talos.pipeline.json and a checkout's talos.pipeline.json, with
// the rules of v0.29.0's settings page: one draft per file, the sha256 it was
// built from, the config loader's own checks before anything is written, no
// save under a live run, and an atomic replace that keeps the file's mode.
//
// It starts no process and makes no network call. Resolving the config cascade
// belongs to the caller, who may pass it in as Options.Effective and
// Options.LoaderCheck.
package settings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/control"
)

const (
	configName    = "talos.pipeline.json"
	maxFileBytes  = 4 << 20
	runStaleAfter = 6 * time.Hour
	lockWait      = 10 * time.Second
	recentCount   = 5
)

// Lookup answers one key's value in effect; ok is false when nothing sets it.
type Lookup func(key string) (value any, ok bool)

// Project is one checkout a request may reach.
type Project struct {
	Slug    string // the map registry's owner/repo key
	Path    string // its config file
	Pointed bool   // the file was named, so its absence is a problem to show
	Root    string // the checkout; a linked worktree is a checkout of its own
	Guessed bool   // the checkout's remote gave the slug, so it selects no projects.<slug> section
}

// Options configures a Store. GlobalPath and Schema are required.
type Options struct {
	// GlobalPath is the absolute <TALOS_HOME>/talos.pipeline.json. The map
	// registry is read from maps/index.json beside it.
	GlobalPath string
	// Schema is the content of the repository's talos.pipeline.schema.json.
	Schema []byte
	// SecretKeys names secret-typed keys beyond v0.29.0's six.
	SecretKeys []string
	// Project is the checkout the caller runs in, if any (see FindProject).
	Project *Project
	// FollowSymlinks edits the target of a symlinked config file and keeps the
	// link, as v0.29.0 does. By default such a file is refused.
	FollowSymlinks bool
	// StrictSchema refuses a new value whose type is not the schema's. By
	// default it is a warning, since v0.29.0's loader accepts some of them.
	StrictSchema bool
	// Getenv reads the environment the checks depend on; nil is os.Getenv.
	Getenv func(name string) string
	// RunnerAvailable says whether a runner's command is on PATH; nil looks.
	RunnerAvailable func(command string) bool
	// LoaderCheck lets the real config loader check the drafts too. It returns
	// its lines as the loader prints them ("pipeline-config: ..."); an error
	// means that it did not finish, which refuses the save.
	LoaderCheck func(ctx context.Context, files LoaderFiles) ([]string, error)
	// Effective returns the values in effect for a project, nil for the global
	// scope. Without it a View has no effective column.
	Effective func(ctx context.Context, project *Project) (Lookup, error)
	// Log receives one line per written file, never a value.
	Log func(line string)
}

// Store edits the config files of one Talos home.
type Store struct {
	globalPath     string
	schema         *Schema
	own            *Project
	followSymlinks bool
	strictSchema   bool
	getenv         func(string) string
	available      func(string) bool
	loaderCheck    func(context.Context, LoaderFiles) ([]string, error)
	effective      func(context.Context, *Project) (Lookup, error)
	log            func(string)

	saving sync.Mutex // one request that may write at a time
	linkMu sync.Mutex
	links  map[string]string // slug -> file, for this process alone
}

// New checks the options and returns a Store. It touches no config file.
func New(options Options) (*Store, error) {
	if !cleanAbs(options.GlobalPath) || filepath.Base(options.GlobalPath) != configName {
		return nil, errors.New("settings: GlobalPath must be the absolute path of the user-level " + configName)
	}
	schema, err := ParseSchema(options.Schema, options.SecretKeys...)
	if err != nil {
		return nil, err
	}
	s := &Store{globalPath: options.GlobalPath, schema: schema, followSymlinks: options.FollowSymlinks,
		strictSchema: options.StrictSchema, getenv: options.Getenv, available: options.RunnerAvailable,
		loaderCheck: options.LoaderCheck, effective: options.Effective, log: options.Log, links: map[string]string{}}
	if options.Project != nil {
		own := *options.Project
		if own.Slug == "" || !cleanAbs(own.Path) || !cleanAbs(own.Root) {
			return nil, errors.New("settings: Project needs a slug and absolute paths")
		}
		s.own = &own
	}
	if s.getenv == nil {
		s.getenv = os.Getenv
	}
	if s.available == nil {
		s.available = func(command string) bool {
			_, err := exec.LookPath(command)
			return err == nil
		}
	}
	if s.log == nil {
		s.log = func(string) {}
	}
	return s, nil
}

func cleanAbs(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}

// Schema is the key table the store checks against.
func (s *Store) Schema() *Schema {
	return s.schema
}

// ── scopes ───────────────────────────────────────────────────────────────────

// Scope is where an edit lands: the "Saves to" choice of a settings page.
type Scope string

const (
	ScopeProject Scope = "repo" // the checkout's file, committed; every key but a user-only one
	ScopeMe      Scope = "me"   // the user file's projects.<slug> section; keys of scope "any"
	ScopeAll     Scope = "all"  // the user file's top level; every key but a repo-only one
)

// Location is where a scope keeps a key, and the state an edit of it is based
// on: the File, Path, SHA256 and Key of a save request.
type Location struct {
	File   string
	Path   string
	SHA256 string
	Key    string
}

// Locate finds where an edit of key in a scope must go. slug names the project,
// and may be empty for ScopeAll. A key the scope may not hold is refused.
func (s *Store) Locate(scope Scope, slug, key string) (Location, error) {
	parts, ok := splitKey(key)
	if !ok {
		return Location{}, refuse(400, "bad-request", "a change needs a dot-path key")
	}
	plain := plainKey(parts)
	row, known := s.schema.find(plain)
	repoOnly := s.schema.repoOnly(plain)
	userOnly := known && row.Scope == "user"
	var project *Project
	if slug != "" {
		if project = s.resolve(slug); project == nil {
			return Location{}, unknownProject()
		}
	}
	if scope != ScopeAll && project == nil {
		return Location{}, unknownProject()
	}
	out := Location{File: "global", Path: s.globalPath, Key: joinKey(parts)}
	switch scope {
	case ScopeProject:
		out.File, out.Path = "project", project.Path
		if userOnly || parts[0] == "projects" {
			return Location{}, bad(key+" is honoured from the user-level file only", key)
		}
	case ScopeMe:
		if repoOnly || userOnly || parts[0] == "projects" {
			return Location{}, bad(key+" cannot be set per person in one project", key)
		}
		if project.Guessed {
			return Location{}, notListed(key)
		}
		out.Key = joinKey(append([]string{"projects", slug}, parts...))
	case ScopeAll:
		if repoOnly {
			return Location{}, bad(key+" is honoured from the repo's own file only", key)
		}
	default:
		return Location{}, refuse(400, "bad-request", "unknown scope")
	}
	data, err := s.read(out.Path, projectOf(out.File, project))
	if err != nil {
		return Location{}, err
	}
	out.SHA256 = digest(data)
	return out, nil
}

// notListed refuses a projects.<slug> setting for a checkout that only its
// remote names: a remote is whatever the checkout says, and may be another's.
func notListed(key string) error {
	return bad("this checkout is not in the project list yet: repair its file and add it, then set "+key, key)
}

func projectOf(file string, project *Project) *Project {
	if file == "project" {
		return project
	}
	return nil
}

func unknownProject() error {
	return refuse(409, "unknown-project", "that project is not in the list, reload")
}

// ── files ────────────────────────────────────────────────────────────────────

func digest(data []byte) string {
	if data == nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ownedByMe(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// reasonOf is an I/O error without its path, which the message names already.
func reasonOf(err error) string {
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case errors.As(err, &path):
		return path.Err.Error()
	case errors.As(err, &link):
		return link.Err.Error()
	}
	return "I/O error"
}

// target is the file a config path stands for: itself, or with FollowSymlinks
// what the link points to. project is nil for the user file.
func (s *Store) target(path string, project *Project) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return resolveMissing(path), nil
	}
	if err != nil {
		return "", bad(path + ": unreadable (" + reasonOf(err) + ")")
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		if !s.followSymlinks {
			return "", bad(path + ": a symbolic link, edit the file it points to")
		}
		if !ownedByMe(info) {
			return "", bad(path + ": the symbolic link is not owned by you")
		}
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", bad(path + ": the symbolic link points nowhere")
	}
	if info.Mode()&fs.ModeSymlink != 0 && project != nil && !project.Pointed {
		root, err := filepath.EvalSymlinks(project.Root)
		if err != nil || !strings.HasPrefix(real, strings.TrimSuffix(root, "/")+"/") {
			return "", bad(path + ": the symbolic link leaves the checkout")
		}
	}
	return real, nil
}

// resolveMissing is the real name of a file that does not exist yet: the links
// of the folders that do are followed, so that one file has one name.
func resolveMissing(path string) string {
	rest := ""
	for at := path; ; {
		parent := filepath.Dir(at)
		if parent == at {
			return path
		}
		rest = filepath.Join(filepath.Base(at), rest)
		if real, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(real, rest)
		}
		at = parent
	}
}

// readOwn reads a regular file this user owns, nil when there is none. The
// descriptor is checked, so a file swapped after the look is not read.
func readOwn(path string) ([]byte, fs.FileInfo, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if errors.Is(err, syscall.ELOOP) {
		return nil, nil, errors.New("a symbolic link")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("unreadable (%s)", err)
	}
	_ = syscall.SetNonblock(fd, false) // it was for a pipe in the file's place
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("unreadable (%s)", reasonOf(err))
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file")
	}
	if !ownedByMe(info) {
		return nil, nil, errors.New("not owned by you")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("unreadable (%s)", reasonOf(err))
	}
	if len(data) > maxFileBytes {
		return nil, nil, errors.New("too large")
	}
	return data, info, nil
}

// read returns a config file's bytes, nil when there is no file.
func (s *Store) read(path string, project *Project) ([]byte, error) {
	real, err := s.target(path, project)
	if err != nil {
		return nil, err
	}
	data, _, err := readOwn(real)
	if err != nil {
		return nil, bad(path + ": " + err.Error())
	}
	return data, nil
}

// trust says why the loader would refuse the user file as it stands: a file
// that others can write may run commands as this user.
func (s *Store) trust() string {
	real, err := s.target(s.globalPath, nil)
	if err != nil {
		return ""
	}
	info, err := os.Stat(real)
	if err != nil || info.Mode().Perm()&0o022 == 0 {
		return ""
	}
	return fmt.Sprintf("mode is %04o: group- or world-writable; run: chmod go-w '%s'", uint32(info.Mode().Perm()), s.globalPath)
}

// parseFile reads a file that is about to be rewritten.
func parseFile(path string, data []byte) (*object, error) {
	if data == nil {
		return newObject(), nil
	}
	value, err := parseBytes(data)
	if err != nil {
		return nil, bad(fmt.Sprintf("%s: unreadable (%s), fix it by hand first", path, typeOf(err)))
	}
	if value == nil {
		return newObject(), nil
	}
	out, ok := value.(*object)
	if !ok {
		return nil, bad(path + ": not a JSON object, fix it by hand first")
	}
	return out, nil
}

// parseTyped reads the raw editor's text, refused at the parser's line.
func parseTyped(path, text string) (*object, error) {
	value, err := parseStrict(text)
	line := 1
	why := "the file must be one JSON object"
	if err != nil {
		var syntax *syntaxError
		if errors.As(err, &syntax) {
			line, why = syntax.line, syntax.Error()
		} else {
			line, why = 0, typeOf(err)
		}
	} else if out, ok := value.(*object); ok {
		return out, nil
	}
	entry := Entry{Kind: "json", Message: scrub(path + ": not valid JSON: " + why)}
	if line > 0 {
		entry.Line = &line
	}
	return nil, &Refused{Status: 422, Reason: "invalid", Errors: []Entry{entry}}
}

type fileChange struct {
	name    string // global or project
	path    string // as the request names it
	real    string
	project *Project // nil for the user file
	before  []byte
	after   []byte
	changes int
}

// writeAll replaces each file in one step. Every new file is complete on disk
// beside the old one before the first replace, and each old one is compared
// once more right before that.
func (s *Store) writeAll(changes []fileChange) error {
	type staged struct {
		temp   string
		change fileChange
	}
	var all []staged
	defer func() {
		for _, one := range all {
			if one.temp != "" {
				os.Remove(one.temp)
			}
		}
	}()
	for _, change := range changes {
		folder := filepath.Dir(change.real)
		mode, folderMode := fs.FileMode(0o600), fs.FileMode(0o700)
		if change.project != nil {
			mode, folderMode = 0o644, 0o755
		}
		if err := os.MkdirAll(folder, folderMode); err != nil {
			return bad("could not write: " + reasonOf(err))
		}
		if info, err := os.Lstat(change.real); err == nil {
			mode = info.Mode().Perm()
		}
		file, err := os.CreateTemp(folder, ".talos-settings.*.tmp")
		if err != nil {
			return bad("could not write: " + reasonOf(err))
		}
		all = append(all, staged{file.Name(), change})
		err = file.Chmod(mode)
		if err == nil {
			_, err = file.Write(change.after)
		}
		if err == nil {
			err = file.Sync()
		}
		if closing := file.Close(); err == nil {
			err = closing
		}
		if err != nil {
			return bad("could not write: " + reasonOf(err))
		}
	}
	for _, one := range all {
		real, err := s.target(one.change.path, one.change.project)
		if err != nil {
			return err
		}
		now, err := s.read(one.change.path, one.change.project)
		if err != nil {
			return err
		}
		if real != one.change.real || (now == nil) != (one.change.before == nil) || !bytes.Equal(now, one.change.before) {
			return changedOnDisk(one.change.path)
		}
	}
	var written []string
	for i := range all {
		if err := os.Rename(all[i].temp, all[i].change.real); err != nil {
			if len(written) == 0 {
				return bad("could not write: " + reasonOf(err))
			}
			return refuse(500, "write-incomplete", fmt.Sprintf("could not write %s: %s; already written: %s",
				all[i].change.path, reasonOf(err), strings.Join(written, ", ")))
		}
		all[i].temp = ""
		written = append(written, all[i].change.path)
		if folder, err := os.Open(filepath.Dir(all[i].change.real)); err == nil {
			_ = folder.Sync() // the file is in place; this only makes it survive a crash
			folder.Close()
		}
	}
	return nil
}

func changedOnDisk(path string) error {
	return refuse(409, "changed-on-disk", path+": changed on disk, reload")
}

// lock keeps two processes from saving at once. v0.29.0 has one server and one
// lock in it; the file covers a second program that embeds this package.
func (s *Store) lock(ctx context.Context) (release func(), err error) {
	folder := filepath.Dir(s.globalPath)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, bad("could not lock the settings: " + reasonOf(err))
	}
	flags := syscall.O_RDWR | syscall.O_CREAT | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK
	fd, err := syscall.Open(filepath.Join(folder, "settings.lock"), flags, 0o600)
	if err != nil {
		return nil, bad("could not lock the settings: " + err.Error())
	}
	end := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { syscall.Close(fd) }, nil // closing lets go of the lock
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			syscall.Close(fd)
			return nil, bad("could not lock the settings: " + err.Error())
		}
		if ctx.Err() != nil || time.Now().After(end) {
			syscall.Close(fd)
			return nil, refuse(409, "busy", "another save is going on, try again")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ── the map registry and the projects it allows ──────────────────────────────

func (s *Store) registryPath() string {
	return filepath.Join(filepath.Dir(s.globalPath), "maps", "index.json")
}

// registry reads the map's index, which decides the files a request can reach.
// So it must be a file only this user can write, with no key twice, as `talos.sh
// map` itself demands. problem says why it was not read; no file is no entries.
func (s *Store) registry() (entries *object, problem string) {
	path := s.registryPath()
	entries = newObject()
	data, info, err := readOwn(path)
	switch {
	case err != nil:
		return entries, path + " is " + err.Error()
	case data == nil:
		return entries, ""
	case info.Mode().Perm()&0o022 != 0:
		return entries, path + " is group- or world-writable"
	}
	if !utf8.Valid(data) {
		return entries, path + " is not UTF-8 text"
	}
	value, err := (&parser{text: string(data), unique: true}).parse()
	found, ok := value.(*object)
	if err != nil || !ok {
		return entries, path + " is not a JSON object with unique keys"
	}
	return found, ""
}

// RegistryProblem says why the list of projects cannot be used, or "". What
// v0.29.0 also refuses has its words; the stricter reasons have their own.
func (s *Store) RegistryProblem() string {
	_, problem := s.registry()
	if problem == "" {
		return ""
	}
	path := s.registryPath()
	if data, _, err := readOwn(path); err == nil && data != nil {
		value, err := parseBytes(data)
		if err != nil {
			return path + ": unreadable (" + typeOf(err) + ")"
		}
		if _, ok := value.(*object); !ok && value != nil {
			return path + ": not a JSON object"
		}
	}
	return problem
}

func entryText(entry *object, field string) string {
	text, _ := entry.get(field).(string)
	return text
}

// present reports whether an entry's root is still a checkout.
func present(entry *object) bool {
	root := entryText(entry, "root")
	if !cleanAbs(root) {
		return false
	}
	_, err := os.Stat(filepath.Join(root, ".git"))
	return err == nil
}

// projectAt is the project a registry entry names, or nil when its folder is
// gone or its paths are not absolute.
func projectAt(slug string, entries *object) *Project {
	entry := digObject(entries, slug)
	if entry == nil || !present(entry) {
		return nil
	}
	root, config := entryText(entry, "root"), entryText(entry, "config")
	if config == "" {
		return &Project{Slug: slug, Path: filepath.Join(root, configName), Root: root}
	}
	if !cleanAbs(config) {
		return nil
	}
	return &Project{Slug: slug, Path: config, Pointed: true, Root: root}
}

// resolve is the project a request for slug means: the store's own checkout, or
// a registered one whose folder is there, with the file linked to it. nil for
// anything else, so a request can never name a path of its own.
func (s *Store) resolve(slug string) *Project {
	var found *Project
	if s.own != nil && slug == s.own.Slug {
		own := *s.own
		found = &own
		if own.Guessed {
			entries, _ := s.registry()
			entry := digObject(entries, slug)
			found.Guessed = entry == nil || entryText(entry, "root") == "" || realPath(entryText(entry, "root")) != mainCheckout(own.Root)
		}
	} else {
		entries, _ := s.registry()
		found = projectAt(slug, entries)
	}
	if found == nil {
		return nil
	}
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	if linked := s.links[slug]; linked != "" {
		found.Path, found.Pointed = linked, true
	}
	return found
}

// Unlinked lists the <TALOS_HOME>/*.pipeline.json files no project uses.
func (s *Store) Unlinked() ([]string, error) {
	entries, problem := s.registry()
	if problem != "" {
		return nil, bad(problem + ", fix it first")
	}
	return s.unlinked(entries), nil
}

// ShownUnlinked is Unlinked for the page beside the banner that names a broken
// list. As in v0.29.0 it then holds every such file; Link still refuses them all.
func (s *Store) ShownUnlinked() []string {
	entries, _ := s.registry()
	return s.unlinked(entries)
}

func (s *Store) unlinked(entries *object) []string {
	taken := map[string]bool{}
	for _, slug := range entries.keys {
		if config := entryText(orEmpty(digObject(entries, slug)), "config"); config != "" {
			if real, err := filepath.EvalSymlinks(config); err == nil {
				config = real
			}
			taken[config] = true
		}
	}
	out := []string{}
	home := filepath.Dir(s.globalPath)
	names, err := os.ReadDir(home) // sorted by name
	if err != nil {
		return out
	}
	for _, name := range names {
		path := filepath.Join(home, name.Name())
		if !strings.HasSuffix(name.Name(), ".pipeline.json") || strings.HasPrefix(name.Name(), ".") || path == s.globalPath {
			continue
		}
		if real, err := s.target(path, nil); err == nil && !taken[real] {
			if info, err := os.Stat(real); err == nil && info.Mode().IsRegular() {
				out = append(out, path)
			}
		}
	}
	return out
}

func orEmpty(o *object) *object {
	if o == nil {
		return newObject()
	}
	return o
}

// Link opens one of the Unlinked files as a registered project's config, in this
// process alone: it writes nothing, and never takes another path.
func (s *Store) Link(slug, file string) error {
	entries, problem := s.registry()
	if problem != "" {
		return bad(problem + ", fix it first")
	}
	if !oneOf(file, s.unlinked(entries)) {
		return bad("not one of the files listed, reload")
	}
	if projectAt(slug, entries) == nil {
		return bad("that project cannot be opened, reload")
	}
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	s.links[slug] = file
	return nil
}

// Unlink drops a session-only association when a registry binding is removed.
func (s *Store) Unlink(slug string) {
	s.linkMu.Lock()
	defer s.linkMu.Unlock()
	delete(s.links, slug)
}

// FindProject is the project of the checkout that holds dir. Its slug is the
// registry's, where a linked worktree counts as the checkout it was cut from;
// fallbackSlug serves a checkout no entry names. pointer is the PIPELINE_CONFIG
// of the caller's environment, or empty.
func FindProject(globalPath, dir, fallbackSlug, pointer string) (*Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, errors.New("settings: the folder has no absolute path")
	}
	root := checkoutOf(dir)
	if root == "" {
		return nil, errors.New("settings: the folder is in no checkout")
	}
	project := &Project{Slug: fallbackSlug, Root: root}
	if pointer != "" {
		if !filepath.IsAbs(pointer) {
			pointer = filepath.Join(dir, pointer)
		}
		project.Path, project.Pointed = filepath.Clean(pointer), true
	} else {
		project.Path = filepath.Join(dir, configName)
		if info, err := os.Stat(project.Path); err != nil || !info.Mode().IsRegular() {
			project.Path = filepath.Join(root, configName)
		}
	}
	main := mainCheckout(root)
	entries, _ := (&Store{globalPath: globalPath}).registry()
	for _, slug := range newest(entries) {
		if recorded := entryText(digObject(entries, slug), "root"); recorded != "" && realPath(recorded) == main {
			project.Slug = slug
			break
		}
	}
	if project.Slug == "" {
		return nil, errors.New("settings: the map registry does not name this checkout")
	}
	return project, nil
}

// mainCheckout is the checkout that root was cut from, or root itself.
func mainCheckout(root string) string {
	if common, err := commonDir(root); err == nil && filepath.Base(common) == ".git" {
		return realPath(filepath.Dir(common))
	}
	return realPath(root)
}

func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return filepath.Clean(path)
}

// newest lists the slugs whose entry is a mapping, last active first.
func newest(entries *object) []string {
	var slugs []string
	for _, slug := range entries.keys {
		if digObject(entries, slug) != nil {
			slugs = append(slugs, slug)
		}
	}
	sort.Strings(slugs)
	sort.SliceStable(slugs, func(i, j int) bool {
		return entryText(digObject(entries, slugs[i]), "updated") > entryText(digObject(entries, slugs[j]), "updated")
	})
	return slugs
}

// ── git, read from its files ─────────────────────────────────────────────────

// checkoutOf is dir, or the nearest folder above it, that holds a .git entry.
func checkoutOf(dir string) string {
	for path := dir; ; path = filepath.Dir(path) {
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			return path
		}
		if path == filepath.Dir(path) {
			return ""
		}
	}
}

// commonDir is `git rev-parse --git-common-dir`: the folder every worktree of
// the repository shares.
func commonDir(root string) (string, error) {
	top := checkoutOf(root)
	if top == "" {
		return "", errors.New("no repository")
	}
	folder := filepath.Join(top, ".git")
	info, err := os.Stat(folder)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		text, err := os.ReadFile(folder)
		if err != nil {
			return "", err
		}
		named, ok := strings.CutPrefix(strings.TrimRight(string(text), "\r\n"), "gitdir: ")
		if !ok || named == "" {
			return "", errors.New("not a gitdir file")
		}
		if !filepath.IsAbs(named) {
			named = filepath.Join(top, named)
		}
		folder = named
	}
	if _, err := os.Lstat(filepath.Join(folder, "HEAD")); err != nil {
		return "", err
	}
	common := folder
	if text, err := os.ReadFile(filepath.Join(folder, "commondir")); err == nil {
		common = strings.TrimRight(string(text), "\r\n")
		if !filepath.IsAbs(common) {
			common = filepath.Join(folder, common)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if info, err := os.Stat(filepath.Join(common, "objects")); err != nil || !info.IsDir() {
		return "", errors.New("no object store")
	}
	return filepath.Clean(common), nil
}

// ── live runs ────────────────────────────────────────────────────────────────

// Run names a live lane: a save under it would trip the config guard.
type Run struct {
	Slug  string `json:"slug"`
	Issue string `json:"issue"`
}

// What is not there means no run. What is there and cannot be read holds the
// save: a run may be behind it.
func runUnknown(what string) error {
	return refuse(409, "run-unknown", "cannot tell whether a run is going: "+what+", fix it and save again")
}

func (s *Store) liveRun(slug, root string) (*Run, error) {
	info, err := os.Stat(root)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, runUnknown(fmt.Sprintf("%s: %s cannot be read", slug, root))
	}
	real := realPath(root)
	if !info.IsDir() || checkoutOf(real) == "" {
		return nil, nil
	}
	common, err := commonDir(real)
	if err != nil {
		return nil, runUnknown(fmt.Sprintf("%s: git cannot read the repository at %s", slug, root))
	}
	folder := filepath.Join(common, "talos", "lanes")
	names, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, runUnknown(fmt.Sprintf("%s: %s cannot be listed", slug, folder))
	}
	var live *Run
	first := ""
	for _, name := range names {
		if !strings.HasSuffix(name.Name(), ".json") {
			continue
		}
		path := filepath.Join(folder, name.Name())
		data, info, err := readOwn(path)
		if info == nil && err == nil {
			continue // the lane ended meanwhile
		}
		var value any
		if err == nil {
			value, err = parseBytes(data)
		}
		if err != nil {
			return nil, runUnknown(path + " is unreadable")
		}
		record, _ := value.(*object)
		worktree, hasWorktree := dig(value, []string{"worktree"}).(string)
		stamp, _ := dig(value, []string{"ts"}).(string)
		when, err := time.Parse("2006-01-02T15:04:05", stamp[:min(len(stamp), 19)])
		if record == nil || !isInt(record.get("issue")) || !hasWorktree || err != nil {
			return nil, runUnknown(path + " is not a record Talos writes")
		}
		issue, _ := wholeNumber(record.get("issue"))
		if issue != 0 && time.Since(when) <= runStaleAfter && alive(record.get("pid")) && (live == nil || worktree < first) {
			live, first = &Run{Slug: slug, Issue: dumps(record.get("issue"))}, worktree
		}
	}
	return live, nil
}

// alive reports whether a process of that pid exists; one this user may not
// signal does.
func alive(value any) bool {
	pid, ok := wholeNumber(value)
	if !ok || !isInt(value) || pid <= 0 || pid > 1<<31-1 {
		return false
	}
	return !errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH)
}

// checkNoRun refuses while a run holds a repository the write touches: the
// project's own, and for the user file every registered one.
func (s *Store) checkNoRun(project *Project, userFile bool) error {
	// An admitted driver also holds its config between dispatches, while
	// waiting for CI or quota. Its watcher lock, not a saved PID, proves life.
	store := control.Store{Home: filepath.Dir(s.globalPath)}
	for _, rec := range store.List("", false) {
		if rec.Live() && (userFile || project != nil && (project.Slug == rec.Slug || realPath(project.Root) == realPath(rec.Worktree))) {
			return refuse(409, "run-going", fmt.Sprintf("run going: issue #%d", rec.Issue))
		}
	}
	type repo struct{ slug, root string }
	var repos []repo
	if project != nil {
		repos = append(repos, repo{project.Slug, project.Root})
	}
	if userFile {
		entries, problem := s.registry()
		if s.own != nil && (project == nil || project.Root != s.own.Root) {
			repos = append(repos, repo{s.own.Slug, s.own.Root})
		}
		if problem != "" {
			return runUnknown(problem)
		}
		slugs := append([]string{}, entries.keys...)
		sort.Strings(slugs)
		for _, slug := range slugs {
			entry := digObject(entries, slug)
			if entry == nil {
				return runUnknown(s.registryPath() + " is not a record Talos writes")
			}
			if !entry.has("root") {
				continue
			}
			root := entryText(entry, "root")
			if root == "" {
				return runUnknown(s.registryPath() + " is not a record Talos writes")
			}
			repos = append(repos, repo{slug, root})
		}
	}
	for _, one := range repos {
		run, err := s.liveRun(one.slug, one.root)
		if err != nil {
			return err
		}
		if run != nil {
			return refuse(409, "run-going", fmt.Sprintf("run going: %s issue #%s", run.Slug, run.Issue))
		}
	}
	return nil
}

// ── changes ──────────────────────────────────────────────────────────────────

// spelled is a path as this mapping writes it: the bare `verify` list is the
// alias of verify.commands.
func spelled(data *object, parts []string) []string {
	if len(parts) == 1 && parts[0] == "verify" {
		if _, ok := data.get("verify").(*object); ok {
			return []string{"verify", "commands"}
		}
	}
	if len(parts) == 2 && parts[0] == "verify" && parts[1] == "commands" {
		if _, ok := data.get("verify").([]any); ok {
			return []string{"verify"}
		}
	}
	return parts
}

func setKey(data *object, parts []string, value any) error {
	if parts[0] == "verify" {
		if len(parts) == 1 {
			parts = spelled(data, parts)
		} else if list, ok := data.get("verify").([]any); ok {
			commands := newObject()
			commands.set("commands", list)
			data.set("verify", commands)
		}
	}
	node := data
	for i, part := range parts[:len(parts)-1] {
		if node.get(part) == nil {
			node.set(part, newObject())
		}
		next, ok := node.get(part).(*object)
		if !ok {
			return bad(joinKey(parts[:i+1])+" is not a mapping in this file", joinKey(parts))
		}
		node = next
	}
	node.set(parts[len(parts)-1], value)
	return nil
}

// clearKey drops a key and the mappings that dropping it emptied. A profile's
// own body stays: an empty profile is still a profile.
func clearKey(data *object, parts []string) {
	parts = spelled(data, parts)
	chain := []*object{data}
	for _, part := range parts[:len(parts)-1] {
		next, ok := chain[len(chain)-1].get(part).(*object)
		if !ok {
			return
		}
		chain = append(chain, next)
	}
	last := len(parts) - 1
	if !chain[last].has(parts[last]) {
		return
	}
	chain[last].del(parts[last])
	for i := last; i > 0; i-- {
		if len(chain[i].keys) > 0 || (i == 3 && parts[0] == "agents" && parts[1] == "profiles") ||
			(i == 5 && parts[0] == "projects" && parts[2] == "agents" && parts[3] == "profiles") {
			return
		}
		chain[i-1].del(parts[i-1])
	}
}

func holds(data *object, parts []string) bool {
	node := data
	for i, part := range parts {
		if node == nil || !node.has(part) {
			return false
		}
		if i < len(parts)-1 {
			node, _ = node.get(part).(*object)
		}
	}
	return true
}

// taken reports whether a file sets the key, under either spelling of verify.
func taken(data *object, parts []string) bool {
	return holds(data, parts) || holds(data, spelled(data, parts))
}

func renameKey(data *object, parts, to []string) error {
	key := joinKey(parts)
	if !holds(data, parts) {
		return bad("this file does not set it", key)
	}
	if oneOf("*", to) || taken(data, to) {
		return bad("cannot rename it to "+joinKey(to), key)
	}
	last := len(parts) - 1
	value := dig(data, parts)
	if joinKey(parts[:last]) != joinKey(to[:len(to)-1]) {
		clearKey(data, parts)
		return setKey(data, to, value)
	}
	parent := data
	if last > 0 {
		parent = digObject(data, parts[:last]...)
	}
	for i, name := range parent.keys { // in place: the key keeps its position
		if name == parts[last] {
			parent.keys[i] = to[last]
		}
	}
	delete(parent.vals, parts[last])
	parent.vals[to[last]] = value
	return nil
}

func profilesOf(data *object, lead []string) *object {
	return orEmpty(digObject(data, append(lead[:len(lead):len(lead)], "agents", "profiles")...))
}

// draft is one file under its changes.
type draft struct {
	data    *object
	payload []byte // what a save writes; the file's own bytes when nothing changed
	deleted []string
}

func requestText(change *object, field string) string {
	text, _ := change.get(field).(string)
	return text
}

func apply(data *object, change *object, out *draft, merged *object) error {
	op := requestText(change, "op")
	path := func(field string) ([]string, error) {
		parts, ok := splitKey(requestText(change, field))
		if !ok {
			return nil, refuse(400, "bad-request", "a change needs a dot-path key")
		}
		return parts, nil
	}
	switch op {
	case "set", "clear":
		parts, err := path("key")
		if err != nil {
			return err
		}
		value := change.get("value")
		if op == "clear" || empty(value) {
			clearKey(data, parts)
			return nil
		}
		return setKey(data, parts, clone(value))
	case "rename":
		parts, err := path("key")
		if err != nil {
			return err
		}
		to, err := path("to")
		if err != nil {
			return err
		}
		return renameKey(data, parts, to)
	case "new_profile", "duplicate_profile", "delete_profile":
	default:
		return refuse(400, "bad-request", "unknown change")
	}

	name := requestText(change, "name")
	if name == "" {
		return bad("a profile needs a name", "agents.profiles")
	}
	var lead []string
	if prefix := change.get("prefix"); !empty(prefix) {
		text, isString := prefix.(string)
		if !isString {
			return bad("a profile prefix must be a dot path", "agents.profiles")
		}
		var ok bool
		if lead, ok = splitKey(text); !ok {
			return refuse(400, "bad-request", "a change needs a dot-path key")
		}
	}
	parts := append(lead[:len(lead):len(lead)], "agents", "profiles", name)
	key := joinKey(parts)
	exists := profilesOf(data, lead).has(name)
	if op == "delete_profile" {
		if !exists {
			return bad("this file has no profile of that name", key)
		}
		clearKey(data, parts)
		out.deleted = append(out.deleted, name)
		return nil
	}
	if exists {
		return bad("a profile of that name already exists", key)
	}
	body := newObject()
	if op == "duplicate_profile" {
		from := requestText(change, "from")
		if from == "" {
			return bad("a profile needs a name", "agents.profiles")
		}
		// The section's own profile, else the file's, else the one the page
		// shows from the other file.
		source := digObject(profilesOf(data, lead), from)
		if source == nil && len(lead) > 0 {
			source = digObject(profilesOf(data, nil), from)
		}
		if source == nil {
			source = digObject(merged, from)
		}
		if source == nil {
			return bad("this file has no profile to copy", key)
		}
		body, _ = clone(source).(*object)
	}
	return setKey(data, parts, body)
}

// draftOf applies a file's changes. A draft that starts with a "replace" never
// needs the old content to parse, so the raw editor can repair a broken file.
func (s *Store) draftOf(path string, current []byte, changes []any, merged *object) (*draft, error) {
	isReplace := func(change any) bool { return dig(change, []string{"op"}) == "replace" }
	starts := len(changes) > 0 && isReplace(changes[0])
	out := &draft{data: newObject(), payload: current}
	before, _ := parseOrNil(current).(*object)
	if !starts {
		data, err := parseFile(path, current)
		if err != nil {
			return nil, err
		}
		out.data = data
	}
	start := dumps(out.data)
	typed, replaced := "", false
	for i, one := range changes {
		change, ok := one.(*object)
		if !ok {
			return nil, refuse(400, "bad-request", "unknown change")
		}
		if !isReplace(change) {
			if err := s.checkRename(out.data, change); err != nil {
				return nil, err
			}
			if err := apply(out.data, change, out, merged); err != nil {
				return nil, err
			}
			continue
		}
		text, ok := change.get("text").(string)
		if !ok {
			return nil, refuse(400, "bad-request", "a replace needs the file's text")
		}
		text = s.schema.unmask(text, string(current))
		data, err := parseTyped(path, text)
		if err != nil {
			return nil, err
		}
		out.data, replaced = data, true
		if i == len(changes)-1 {
			typed = text
		}
	}
	profiles := profilesOf(out.data, nil)
	gone := []string{}
	for _, name := range out.deleted {
		if !profiles.has(name) {
			gone = append(gone, name)
		}
	}
	out.deleted = gone
	if len(changes) == 0 {
		return out, nil
	}
	if err := s.checkIntroduced(orEmpty(before), out.data); err != nil {
		return nil, err
	}
	switch {
	case typed != "":
		if !strings.HasSuffix(typed, "\n") {
			typed += "\n"
		}
		out.payload = []byte(typed)
	case replaced || dumps(out.data) != start:
		data, ok := encode(out.data)
		if !ok {
			return nil, bad("a value cannot be written as UTF-8 JSON")
		}
		out.payload = data
	}
	return out, nil
}

// checkRename refuses to move a hidden value to a key that would show it.
func (s *Store) checkRename(data, change *object) error {
	from, okFrom := splitKey(requestText(change, "key"))
	to, okTo := splitKey(requestText(change, "to"))
	if change.get("op") != "rename" || !okFrom || !okTo {
		return nil // apply refuses a bad path itself
	}
	value := dig(data, from)
	hidden := dumps(s.schema.mask(from, value))
	if hidden != dumps(value) && hidden != dumps(s.schema.mask(to, value)) {
		key := joinKey(from)
		return bad(key+" holds a value that is not shown: "+joinKey(to)+" would show it", key)
	}
	return nil
}

// checkIntroduced refuses what no draft may bring into a file, however it was
// typed: a literal in a secret-typed key, the mask in place of a value, and an
// endpoint that carries a user name or password. What the file already holds is
// left alone, so an old problem does not block another change.
func (s *Store) checkIntroduced(before, after *object) error {
	leads := [][]string{nil}
	for _, slug := range keysOf(digObject(after, "projects")) {
		leads = append(leads, []string{"projects", slug})
	}
	for _, lead := range leads {
		for _, secret := range s.schema.secrets {
			parts := append(lead[:len(lead):len(lead)], secret...)
			value := dig(after, parts)
			if !empty(value) && !isReference(value) && dumps(value) != dumps(dig(before, parts)) {
				key := joinKey(parts)
				return bad(key+" is a secret: the form saves only an env:NAME reference there", key)
			}
		}
	}
	old := map[string]string{}
	var walk func(path []string, value any, see func(path []string, value any) error) error
	walk = func(path []string, value any, see func([]string, any) error) error {
		if err := see(path, value); err != nil {
			return err
		}
		switch v := value.(type) {
		case *object:
			for _, key := range v.keys {
				if err := walk(append(path[:len(path):len(path)], key), v.vals[key], see); err != nil {
					return err
				}
			}
		case []any:
			for i, item := range v {
				if err := walk(append(path[:len(path):len(path)], indexMark+strconv.Itoa(i)), item, see); err != nil {
					return err
				}
			}
		}
		return nil
	}
	_ = walk(nil, before, func(path []string, value any) error {
		if text, ok := value.(string); ok {
			old[pathID(path)] = text
		} else {
			old[pathID(path)] = "\x02" // there, and no string
		}
		return nil
	})
	return walk(nil, after, func(path []string, value any) error {
		text, _ := value.(string)
		had, was := old[pathID(path)]
		n := len(path)
		if n == 0 || (was && (had == text || had == "\x02" && text == "")) {
			return nil
		}
		names := path
		for i, part := range path {
			if strings.HasPrefix(part, indexMark) {
				names = path[:i]
				break
			}
		}
		key := joinKey(names)
		if text == Masked || strings.Contains(path[n-1], Masked) {
			return bad(key+" holds the mark that stands for a hidden value: type the value, or clear it", key)
		}
		if n < 4 || path[n-1] != "base_url" || path[n-3] != "profiles" || path[n-4] != "agents" || text == "" {
			return nil
		}
		parsed, ok := parseURL(text)
		switch {
		case !ok:
			return bad(key+" must be a valid URL", key)
		case strings.Contains(parsed.netloc, "@"):
			return bad(key+" must not carry a user name or password", key)
		case (parsed.scheme != "http" && parsed.scheme != "https") || parsed.host == "":
			return bad(key+" must be an http(s) URL", key)
		}
		return nil
	})
}

// ── requests ─────────────────────────────────────────────────────────────────

// Change is one edit of a draft. Op is one of
//
//	set                Key, Value; "" or null clears
//	clear              Key
//	rename             Key, To; the key keeps its place among its siblings
//	replace            Text, the whole file as typed
//	new_profile        Name, and optionally Prefix, the section it goes under
//	duplicate_profile  From, Name, Prefix
//	delete_profile     Name, Prefix
//
// A key is a dot path; under projects a dot in the slug is written %2E.
type Change struct {
	Op     string          `json:"op"`
	Key    string          `json:"key,omitempty"`
	Value  json.RawMessage `json:"value,omitempty"`
	To     string          `json:"to,omitempty"`
	Text   *string         `json:"text,omitempty"`
	Name   string          `json:"name,omitempty"`
	From   string          `json:"from,omitempty"`
	Prefix string          `json:"prefix,omitempty"`
}

// FileDraft is the changes of one file, "global" or "project", with the path
// and the sha256 they were built from: "" for a file that did not exist.
type FileDraft struct {
	File    string   `json:"file"`
	Path    string   `json:"path"`
	SHA256  string   `json:"sha256"`
	Changes []Change `json:"changes"`
}

// MarshalJSON writes no changes as an empty list, which a request must have.
func (f FileDraft) MarshalJSON() ([]byte, error) {
	type bare FileDraft
	if f.Changes == nil {
		f.Changes = []Change{}
	}
	return json.Marshal(bare(f))
}

// SaveRequest is the draft of one project, or of the user file alone. An empty
// Project means the store's own.
type SaveRequest struct {
	Project string      `json:"project,omitempty"`
	Files   []FileDraft `json:"files"`
}

// SavedFile is one file a save wrote.
type SavedFile struct {
	File   string `json:"file"`
	Keys   int    `json:"keys"` // how many changes it took
	SHA256 string `json:"sha256"`
}

// SaveResult is the answer of a save that passed.
type SaveResult struct {
	OK       bool        `json:"ok"`
	Warnings []Entry     `json:"warnings"`
	Saved    []SavedFile `json:"saved"`
}

type wantedFile struct {
	name, path, base string
	changes          []any
}

type request struct {
	project *Project
	wanted  []wantedFile
}

func (r *request) path(s *Store, name string) string {
	if name == "project" {
		return r.project.Path
	}
	return s.globalPath
}

// names lists the files of the request's scope, the user file first.
func (r *request) names() []string {
	if r.project == nil {
		return []string{"global"}
	}
	return []string{"global", "project"}
}

func (r *request) find(name string) *wantedFile {
	for i := range r.wanted {
		if r.wanted[i].name == name {
			return &r.wanted[i]
		}
	}
	return nil
}

func notSave() error {
	return refuse(400, "bad-request", "not a save request")
}

// readRequest reads one save request and the project it is for.
func (s *Store) readRequest(value any) (*request, error) {
	body, ok := value.(*object)
	if !ok {
		return nil, notSave()
	}
	out := &request{}
	if slug := body.get("project"); slug != nil {
		name, _ := slug.(string)
		if name != "" {
			out.project = s.resolve(name)
		}
		if out.project == nil {
			return nil, unknownProject()
		}
	} else if s.own != nil {
		if out.project = s.resolve(s.own.Slug); out.project == nil {
			return nil, unknownProject()
		}
	}
	files, ok := body.get("files").([]any)
	if !ok {
		return nil, notSave()
	}
	for _, one := range files {
		file, ok := one.(*object)
		if !ok {
			return nil, notSave()
		}
		name, okName := file.get("file").(string)
		path, okPath := file.get("path").(string)
		base, okBase := file.get("sha256").(string)
		changes, okChanges := file.get("changes").([]any)
		if !okName || !okPath || !okBase || !okChanges || !oneOf(name, out.names()) || out.find(name) != nil {
			return nil, notSave()
		}
		out.wanted = append(out.wanted, wantedFile{name, path, base, changes})
	}
	return out, nil
}

// sameFiles refuses a request built from another file: a map render or a link
// may have repointed the project since.
func (s *Store) sameFiles(r *request) error {
	for _, one := range r.wanted {
		if path := r.path(s, one.name); one.path != path {
			return refuse(409, "other-file", path+": not the file this page showed, reload")
		}
	}
	return nil
}

// checkedChanges runs every check of one request and writes nothing.
func (s *Store) checkedChanges(ctx context.Context, r *request) ([]Entry, []fileChange, error) {
	touched := &request{project: r.project}
	for _, one := range r.wanted {
		if len(one.changes) > 0 {
			touched.wanted = append(touched.wanted, one)
		}
	}
	current := map[string][]byte{}
	for _, name := range r.names() {
		data, err := s.read(r.path(s, name), projectOf(name, r.project))
		if err != nil {
			return nil, nil, err
		}
		current[name] = data
	}
	if err := s.sameFiles(touched); err != nil {
		return nil, nil, err
	}
	duplicates := false
	for _, one := range touched.wanted {
		if digest(current[one.name]) != one.base {
			return nil, nil, changedOnDisk(r.path(s, one.name))
		}
		for _, change := range one.changes {
			if one.name == "global" && r.project != nil && r.project.Guessed {
				for _, field := range []string{"key", "to"} {
					key, _ := dig(change, []string{field}).(string)
					if parts, ok := splitKey(key); ok && len(parts) > 1 && parts[0] == "projects" && parts[1] == r.project.Slug {
						return nil, nil, notListed(key)
					}
				}
			}
			duplicates = duplicates || dig(change, []string{"op"}) == "duplicate_profile"
		}
	}
	if len(touched.wanted) == 0 {
		return nil, nil, nil
	}
	if err := s.checkNoRun(r.project, touched.find("global") != nil); err != nil {
		return nil, nil, err
	}
	merged := newObject()
	if duplicates {
		var err error
		if merged, err = s.mergedProfiles(r.project, current); err != nil {
			return nil, nil, err
		}
	}
	drafts := map[string]*draft{}
	var changed []fileChange
	var deleted []string
	for _, name := range r.names() {
		path := r.path(s, name)
		var changes []any
		if one := touched.find(name); one != nil {
			changes = one.changes
		}
		made, err := s.draftOf(path, current[name], changes, merged)
		if err != nil {
			return nil, nil, err
		}
		drafts[name] = made
		deleted = append(deleted, made.deleted...)
		if (made.payload == nil) != (current[name] == nil) || !bytes.Equal(made.payload, current[name]) {
			project := projectOf(name, r.project)
			real, err := s.target(path, project)
			if err != nil {
				return nil, nil, err
			}
			changed = append(changed, fileChange{name, path, real, project, current[name], made.payload, len(changes)})
		}
	}
	if len(deleted) > 0 {
		active := []string{strings.TrimSpace(s.getenv("TALOS_PROFILE"))}
		for _, name := range r.names() {
			if chosen, ok := dig(drafts[name].data, []string{"agents", "profile"}).(string); ok {
				active = append(active, strings.TrimSpace(chosen))
			}
		}
		if r.project != nil {
			mine := dig(drafts["global"].data, []string{"projects", r.project.Slug, "agents", "profile"})
			if chosen, ok := mine.(string); ok {
				active = append(active, strings.TrimSpace(chosen))
			}
		}
		for _, name := range deleted {
			if oneOf(name, active) {
				return nil, nil, refuse(409, "active-profile", "cannot delete the active profile "+name, "agents.profiles."+name)
			}
		}
	}
	if len(changed) == 0 {
		return nil, nil, nil
	}
	in := checkInput{project: r.project, trust: s.trust(), globalBefore: current["global"], globalAfter: drafts["global"].payload}
	if r.project != nil {
		in.projectBefore, in.projectAfter = current["project"], drafts["project"].payload
	}
	warnings, err := s.check(ctx, in)
	return warnings, changed, err
}

// mergedProfiles is every profile a project page shows: the user file's top
// level, its section for the project over that, then the project's own.
func (s *Store) mergedProfiles(project *Project, current map[string][]byte) (*object, error) {
	out := newObject()
	add := func(profiles *object) {
		for _, name := range profiles.keys {
			out.set(name, profiles.vals[name])
		}
	}
	data, err := parseFile(s.globalPath, current["global"])
	if err != nil {
		return nil, err
	}
	add(profilesOf(data, nil))
	if project != nil {
		add(profilesOf(data, []string{"projects", project.Slug}))
		if data, err = parseFile(project.Path, current["project"]); err != nil {
			return nil, err
		}
		add(profilesOf(data, nil))
	}
	return out, nil
}

// Save checks every request and then writes, or writes nothing: a key moved out
// of the user file cannot be lost to a project whose part is refused. The error
// is a *Refused when the draft was turned down.
func (s *Store) Save(ctx context.Context, requests ...SaveRequest) (*SaveResult, error) {
	body, err := json.Marshal(struct {
		Saves []SaveRequest `json:"saves"`
	}{requests})
	if err != nil {
		return nil, notSave()
	}
	return s.saveBody(ctx, body)
}

// saveBody takes a save request, or {"saves": [...]} with one per project.
func (s *Store) saveBody(ctx context.Context, raw []byte) (*SaveResult, error) {
	body, err := parseStrict(string(raw))
	if err != nil {
		return nil, notSave()
	}
	bodies := []any{body}
	if saves := dig(body, []string{"saves"}); saves != nil {
		list, ok := saves.([]any)
		if !ok || len(list) == 0 {
			return nil, notSave()
		}
		bodies = list
	}

	s.saving.Lock()
	defer s.saving.Unlock()
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	out := &SaveResult{OK: true, Warnings: []Entry{}, Saved: []SavedFile{}}
	var requests []*request
	for _, one := range bodies {
		read, err := s.readRequest(one)
		if err != nil {
			return nil, err
		}
		requests = append(requests, read)
	}
	var files []fileChange
	at := map[string]int{}
	said := map[string]bool{}
	for _, one := range requests {
		warnings, changed, err := s.checkedChanges(ctx, one)
		if err != nil {
			return nil, err
		}
		for _, warning := range warnings {
			if !said[warning.Message] {
				said[warning.Message] = true
				out.Warnings = append(out.Warnings, warning)
			}
		}
		for _, change := range changed { // the user file comes with every request: once
			i, ok := at[change.real]
			if !ok {
				at[change.real] = len(files)
				files = append(files, change)
			} else if !bytes.Equal(files[i].after, change.after) {
				return nil, bad(change.path + ": the draft changes it in two ways, Discard and redo")
			}
		}
	}
	for _, one := range requests { // the registry may have moved a project meanwhile
		if one.project != nil {
			if now := s.resolve(one.project.Slug); now == nil || *now != *one.project {
				return nil, refuse(409, "other-file", one.project.Path+": not the file this page showed, reload")
			}
		}
	}
	if err := s.writeAll(files); err != nil {
		return nil, err
	}
	for _, file := range files {
		out.Saved = append(out.Saved, SavedFile{File: file.path, Keys: file.changes, SHA256: digest(file.after)})
		s.log(fmt.Sprintf("settings: saved file=%s keys=%d", file.path, file.changes))
	}
	return out, nil
}

// SwitchProfile writes projects.<slug>.agents.profile in the user file through
// the same checks as a save.
func (s *Store) SwitchProfile(ctx context.Context, slug, name string) error {
	project := s.resolve(slug)
	if slug == "" || project == nil {
		return unknownProject()
	}
	if !profileName.MatchString(name) {
		return bad("a profile name is 1-32 of A-Z a-z 0-9 _ -, starting with a letter or digit", "agents.profile")
	}
	where, err := s.Locate(ScopeMe, slug, "agents.profile")
	if err != nil {
		return err
	}
	value, err := json.Marshal(name)
	if err != nil {
		return notSave()
	}
	_, err = s.Save(ctx, SaveRequest{Project: slug, Files: []FileDraft{{File: where.File, Path: where.Path,
		SHA256: where.SHA256, Changes: []Change{{Op: "set", Key: where.Key, Value: value}}}}})
	return err
}

// ── checks that write nothing ────────────────────────────────────────────────

// KeyDiff is one key a draft changes.
type KeyDiff struct {
	Key    string `json:"key"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// CheckedFile is one file of a Check. Text is the draft's text, with hidden
// values masked. It is null for a draft that could not be made: the page then
// keeps what its editor holds.
type CheckedFile struct {
	File   string    `json:"file"`
	Path   string    `json:"path"`
	Text   *string   `json:"text"`
	Diff   []KeyDiff `json:"diff"`
	SHA256 string    `json:"sha256"`
}

// CheckResult is what a save of the draft would say, without the save.
type CheckResult struct {
	OK       bool          `json:"ok"`
	Project  string        `json:"project"`
	Problems []Problem     `json:"problems"`
	Checks   []CheckState  `json:"checks"`
	Files    []CheckedFile `json:"files"`
}

// Check is the preflight of a draft: every problem in it, and nothing written.
func (s *Store) Check(ctx context.Context, draft SaveRequest) (*CheckResult, error) {
	body, err := json.Marshal(draft)
	if err != nil {
		return nil, notSave()
	}
	return s.checkBody(ctx, body)
}

func (s *Store) readBody(raw []byte) (*request, *object, error) {
	value, err := parseStrict(string(raw))
	if err != nil {
		return nil, nil, notSave()
	}
	read, err := s.readRequest(value)
	if err != nil {
		return nil, nil, err
	}
	body, _ := value.(*object)
	return read, body, s.sameFiles(read)
}

func (s *Store) checkBody(ctx context.Context, raw []byte) (*CheckResult, error) {
	r, _, err := s.readBody(raw)
	if err != nil {
		return nil, err
	}
	type finding struct {
		entry    Entry
		severity string
	}
	var found []finding
	var drafts []draftFile
	out := &CheckResult{OK: true, Files: []CheckedFile{}}
	if r.project != nil {
		out.Project = r.project.Slug
	}
	order := []string{}
	for _, one := range r.wanted {
		order = append(order, one.name)
	}
	for _, name := range r.names() {
		if r.find(name) == nil {
			order = append(order, name)
		}
	}
	current, payloads := map[string][]byte{}, map[string][]byte{}
	for _, name := range order {
		path := r.path(s, name)
		data, err := s.read(path, projectOf(name, r.project))
		if err != nil {
			return nil, err
		}
		current[name] = data
	}
	merged, err := s.mergedProfiles(r.project, current)
	if err != nil {
		merged = newObject() // the file is reported below, at its line
	}
	for _, name := range order {
		path := r.path(s, name)
		file := CheckedFile{File: name, Path: path, Diff: []KeyDiff{}, SHA256: digest(current[name])}
		var changes []any
		if one := r.find(name); one != nil {
			changes, file.SHA256 = one.changes, one.base
		}
		made, err := s.draftToCheck(path, current[name], changes, merged)
		if err != nil {
			var refused *Refused
			if !errors.As(err, &refused) {
				return nil, err
			}
			for _, entry := range refused.Errors {
				entry.file = name
				found = append(found, finding{entry, "error"})
			}
			// The page's own typed text goes back to it as it came. Any other
			// draft that cannot be made has no text at all: an empty one would
			// replace the editor's.
			if n := len(changes); n > 0 && dig(changes[n-1], []string{"op"}) == "replace" {
				if text, ok := dig(changes[n-1], []string{"text"}).(string); ok {
					file.Text = &text
				}
			}
		} else {
			payloads[name] = made.payload
			shown, _ := s.schema.maskText(string(made.payload)) // it parsed, or it is no file
			file.Text = &shown
			before, _ := parseOrNil(current[name]).(*object)
			file.Diff = s.diff(orEmpty(before), made.data)
			drafts = append(drafts, draftFile{name, made.data, shown})
		}
		out.Files = append(out.Files, file)
	}
	parsed, checked := len(payloads) == len(order), false
	if parsed {
		in := checkInput{project: r.project, trust: s.trust(), everyProblem: true,
			globalBefore: current["global"], globalAfter: payloads["global"],
			projectBefore: current["project"], projectAfter: payloads["project"]}
		warnings, err := s.check(ctx, in)
		checked = true
		if err != nil {
			var refused *Refused
			if !errors.As(err, &refused) {
				return nil, err
			}
			warnings, checked = refused.Warnings, refused.checked
			for _, entry := range refused.Errors {
				found = append(found, finding{entry, "error"})
			}
		}
		for _, entry := range warnings {
			found = append(found, finding{entry, "warning"})
		}
	}
	problems := []Problem{}
	for _, one := range found {
		problems = append(problems, s.problem(one.entry, one.severity, r.project, drafts))
	}
	out.Problems = distinct(problems)
	out.Checks = checksOf(out.Problems, parsed, checked)
	return out, nil
}

// draftToCheck is draftOf, but a file on disk that does not parse is refused at
// the parser's line, as typed text is.
func (s *Store) draftToCheck(path string, current []byte, changes []any, merged *object) (*draft, error) {
	made, err := s.draftOf(path, current, changes, merged)
	if err != nil && current != nil && !(len(changes) > 0 && dig(changes[0], []string{"op"}) == "replace") {
		if _, broken := parseTyped(path, string(current)); broken != nil {
			return nil, broken
		}
	}
	return made, err
}

// diff lists the keys a draft changes, with hidden values masked.
func (s *Store) diff(before, after *object) []KeyDiff {
	leaves := func(data *object) *object {
		out := newObject()
		var walk func(path []string, value any)
		walk = func(path []string, value any) {
			node, ok := value.(*object)
			if !ok || len(node.keys) == 0 || s.schema.hidden(path, value) {
				if len(path) > 0 {
					shown := dumps(value)
					if masked := s.schema.mask(path, value); dumps(masked) != shown {
						// The real text is compared and never leaves here.
						out.set(joinKey(path), [2]string{shown, scrubbed(masked)})
						return
					}
					out.set(joinKey(path), [2]string{shown, scrub(shown)})
				}
				return
			}
			for _, key := range node.keys {
				walk(append(path[:len(path):len(path)], key), node.vals[key])
			}
		}
		walk(nil, data)
		return out
	}
	old, now := leaves(before), leaves(after)
	out := []KeyDiff{}
	seen := map[string]bool{}
	for _, key := range append(append([]string{}, old.keys...), now.keys...) {
		if seen[key] {
			continue
		}
		seen[key] = true
		was, hadIt := old.get(key).([2]string)
		is, hasIt := now.get(key).([2]string)
		if hadIt && hasIt && was[0] == is[0] {
			continue
		}
		one := KeyDiff{Key: scrub(key), Before: "(unset)", After: "(removed)"}
		if hadIt {
			one.Before = was[1]
		}
		if hasIt {
			one.After = is[1]
		}
		out = append(out, one)
	}
	return out
}

func scrubbed(masked any) string {
	if masked == Masked {
		return Masked
	}
	return dumps(masked)
}

// MovedFile is one file's draft after a Move, ready to be saved.
type MovedFile struct {
	File     string          `json:"file"`
	Path     string          `json:"path"`
	SHA256   string          `json:"sha256"`
	Changes  json.RawMessage `json:"changes"`
	Added    json.RawMessage `json:"added"`
	Text     string          `json:"text"`
	Withheld bool            `json:"withheld,omitempty"`
}

// MoveResult is the two drafts of a Move.
type MoveResult struct {
	OK      bool        `json:"ok"`
	Project string      `json:"project"`
	Files   []MovedFile `json:"files"`
}

// Move takes key out of the user file's draft and puts it into the project's.
// It writes nothing: save the two drafts it returns.
func (s *Store) Move(draft SaveRequest, key string) (*MoveResult, error) {
	body, err := json.Marshal(struct {
		SaveRequest
		Key string `json:"key"`
	}{draft, key})
	if err != nil {
		return nil, notSave()
	}
	return s.moveBody(body)
}

func (s *Store) moveBody(raw []byte) (*MoveResult, error) {
	r, body, err := s.readBody(raw)
	if err != nil {
		return nil, err
	}
	key, isKey := body.get("key").(string)
	if _, isProject := body.get("project").(string); !isKey || !isProject {
		return nil, refuse(400, "bad-request", "the request needs a key and a project")
	}
	parts, ok := splitKey(key)
	if !ok {
		return nil, refuse(400, "bad-request", "a change needs a dot-path key")
	}
	current := map[string][]byte{}
	for _, name := range r.names() {
		if current[name], err = s.read(r.path(s, name), projectOf(name, r.project)); err != nil {
			return nil, err
		}
	}
	merged, err := s.mergedProfiles(r.project, current)
	if err != nil {
		merged = newObject()
	}
	drafts := map[string]*draft{}
	for _, name := range r.names() {
		var changes []any
		if one := r.find(name); one != nil {
			changes = one.changes
		}
		if drafts[name], err = s.draftOf(r.path(s, name), current[name], changes, merged); err != nil {
			return nil, err
		}
	}
	// Each file may spell verify.commands either way: look it up as it does.
	from, to := spelled(drafts["global"].data, parts), spelled(drafts["project"].data, parts)
	value := dig(drafts["global"].data, from)
	if value == nil {
		return nil, bad("the global draft does not set it", key)
	}
	if dig(drafts["project"].data, to) != nil {
		return nil, bad(r.project.Slug+" already sets "+key+": remove one of the two", key)
	}
	if dumps(s.schema.mask(from, value)) != dumps(value) {
		return nil, bad(key+" holds a value that is not shown: replace it with an env:NAME reference first", key)
	}
	clearing, setting := newObject(), newObject()
	clearing.set("op", "clear")
	clearing.set("key", key)
	setting.set("op", "set")
	setting.set("key", joinKey(to))
	setting.set("value", value)
	added := map[string]*object{"global": clearing, "project": setting}
	out := &MoveResult{OK: true, Project: r.project.Slug, Files: []MovedFile{}}
	for _, name := range r.names() {
		path := r.path(s, name)
		file := MovedFile{File: name, Path: path, SHA256: digest(current[name]), Added: json.RawMessage(dumps(added[name]))}
		var changes []any
		if one := r.find(name); one != nil {
			changes, file.SHA256 = one.changes, one.base
		}
		changes = append(changes[:len(changes):len(changes)], added[name])
		made, err := s.draftOf(path, current[name], changes, merged)
		if err != nil {
			return nil, err
		}
		file.Changes = json.RawMessage(dumps(changes))
		text, shown := s.schema.maskText(string(made.payload))
		file.Text, file.Withheld = text, !shown && made.payload != nil
		out.Files = append(out.Files, file)
	}
	return out, nil
}

// ── views ────────────────────────────────────────────────────────────────────

// FileRef is a file as a page shows it: a save must send back both fields.
type FileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// KeyView is one key with what each layer's file holds. A hidden value is the
// mask. Global, Me and Project are absent when the layer does not set the key,
// or may not.
type KeyView struct {
	Key       string `json:"key"`
	Type      string `json:"type"`
	Scope     string `json:"scope"`
	Env       string `json:"env,omitempty"`
	EnvSet    bool   `json:"env_set,omitempty"`
	Derived   bool   `json:"derived,omitempty"`
	Default   any    `json:"default,omitempty"`
	Global    any    `json:"global,omitempty"`
	Me        any    `json:"me,omitempty"`
	Project   any    `json:"project,omitempty"`
	Effective any    `json:"effective,omitempty"`
}

// View is the state of one scope: the user file, or a project over it.
type View struct {
	Project    string             `json:"project"` // empty for the global scope
	Root       string             `json:"root,omitempty"`
	Files      map[string]FileRef `json:"files"` // a file that cannot be edited is left out
	Problems   []string           `json:"problems"`
	Profiles   []string           `json:"profiles"`
	Run        *Run               `json:"run"` // a live run, which holds a save
	RunUnknown bool               `json:"run_unknown,omitempty"`
	Keys       []KeyView          `json:"keys"`
}

// layer reads a file for a view: its mapping, its digest and what is wrong with
// it. ok is false when the file cannot be rewritten as it stands.
func (s *Store) layer(path string, project *Project) (data *object, base, problem string, ok bool) {
	raw, err := s.read(path, project)
	if err != nil {
		var refused *Refused
		if errors.As(err, &refused) && len(refused.Errors) > 0 {
			return newObject(), "", refused.Errors[0].Message, false
		}
		return newObject(), "", path + ": unreadable", false
	}
	if raw == nil {
		if project != nil && project.Pointed {
			problem = path + ": file not found"
		}
		return newObject(), "", problem, true
	}
	value, err := parseBytes(raw)
	if err != nil {
		return newObject(), "", fmt.Sprintf("%s: unreadable (%s)", path, typeOf(err)), false
	}
	found, isObject := value.(*object)
	if !isObject && value != nil {
		return newObject(), "", path + ": not a JSON object", false
	}
	return orEmpty(found), digest(raw), "", true
}

// View reads a scope. slug names a project; empty is the user file alone.
func (s *Store) View(ctx context.Context, slug string) (*View, error) {
	var project *Project
	if slug != "" {
		if project = s.resolve(slug); project == nil {
			return nil, refuse(404, "unknown-project", "that project is not in the list, reload")
		}
	}
	out := &View{Project: slug, Files: map[string]FileRef{}, Problems: []string{}, Profiles: []string{}, Keys: []KeyView{}}
	add := func(name, path, base, problem string, ok bool) {
		if ok {
			out.Files[name] = FileRef{path, base}
		}
		if problem != "" {
			out.Problems = append(out.Problems, scrub(problem))
		}
	}
	global, base, problem, ok := s.layer(s.globalPath, nil)
	add("global", s.globalPath, base, problem, ok)
	if why := s.trust(); why != "" {
		out.Problems = append(out.Problems, s.globalPath+": "+why)
	}
	mine, file := newObject(), newObject()
	if project != nil {
		out.Root = project.Root
		file, base, problem, ok = s.layer(project.Path, project)
		add("project", project.Path, base, problem, ok)
		mine = orEmpty(digObject(global, "projects", slug))
		run, err := s.liveRun(project.Slug, project.Root)
		out.Run, out.RunUnknown = run, err != nil
	}
	if _, problem := s.registry(); problem != "" {
		out.Problems = append(out.Problems, problem)
	}
	names := newObject()
	for _, profiles := range []*object{profilesOf(global, nil), profilesOf(mine, nil), profilesOf(file, nil)} {
		for _, name := range profiles.keys {
			if profileName.MatchString(name) && digObject(profiles, name) != nil && !names.has(name) {
				names.set(name, true)
				out.Profiles = append(out.Profiles, name)
			}
		}
	}
	var lookup Lookup
	if s.effective != nil && ok && len(out.Problems) == 0 && out.Files["global"].Path != "" {
		found, err := s.effective(ctx, project)
		if err != nil {
			out.Problems = append(out.Problems, "the values in effect are unavailable")
		} else {
			lookup = found
		}
	}
	for _, row := range s.schema.keys {
		if row.Type == "map" || (project == nil && row.Scope == "repo") || (project != nil && row.Scope == "user") {
			continue // no value of its own, or not settable from this scope
		}
		for _, parts := range s.expand(row, global, mine, file) {
			out.Keys = append(out.Keys, s.keyView(row, parts, global, mine, file, project != nil, lookup))
		}
	}
	return out, nil
}

// expand is a row's key, or for a "*" row every key the files hold under it.
func (s *Store) expand(row Key, layers ...*object) [][]string {
	if !strings.Contains(row.Key, "*") {
		return [][]string{row.parts}
	}
	seen := map[string]bool{}
	var out [][]string
	var walk func(node *object, at int, path []string)
	walk = func(node *object, at int, path []string) {
		part := row.parts[at]
		for _, key := range node.keys {
			if (part != "*" && part != key) || isNote(key) {
				continue
			}
			next := append(path[:len(path):len(path)], key)
			if at == len(row.parts)-1 {
				name := strings.Join(next, ".")
				if _, exact := s.schema.exact[name]; !exact && !seen[name] {
					seen[name] = true
					out = append(out, next)
				}
			} else if inner := digObject(node, key); inner != nil {
				walk(inner, at+1, next)
			}
		}
	}
	for _, layer := range layers {
		walk(layer, 0, nil)
	}
	return out
}

func (s *Store) keyView(row Key, parts []string, global, mine, file *object, inProject bool, lookup Lookup) KeyView {
	out := KeyView{Key: strings.Join(parts, "."), Type: row.Type, Scope: row.Scope, Env: row.Env,
		EnvSet: row.Env != "" && s.getenv(row.Env) != "", Derived: row.Derived, Default: row.Default}
	at := func(layer *object) any {
		value := dig(layer, parts)
		if len(parts) == 1 && parts[0] == "verify" {
			value = dig(layer, spelled(layer, parts))
		}
		return plain(s.schema.mask(parts, value))
	}
	if row.Scope != "repo" {
		out.Global = at(global)
	}
	if inProject {
		out.Project = at(file)
		if row.Scope == "any" {
			out.Me = at(mine)
		}
	}
	if lookup != nil {
		if value, ok := lookup(out.Key); ok && value != nil {
			out.Effective = Masked // unless it can be read and shown
			if text, err := json.Marshal(value); err == nil {
				if parsed, err := parseBytes(text); err == nil {
					out.Effective = plain(s.schema.mask(parts, parsed))
				}
			}
		}
	}
	return out
}

// RawFile is a file's text for a raw editor, with hidden values masked. A save
// that sends an untouched mask back keeps the value it stands for.
type RawFile struct {
	File     string  `json:"file"`
	Project  string  `json:"project"`
	Path     string  `json:"path"`
	Text     string  `json:"text"`
	SHA256   *string `json:"sha256"` // null when the file cannot be edited
	Masked   bool    `json:"masked,omitempty"`
	Withheld bool    `json:"withheld,omitempty"` // it does not parse: none of it is shown
	Problem  string  `json:"problem,omitempty"`
}

// Raw reads one file as text: slug names a project's file, empty the user file.
func (s *Store) Raw(slug string) (*RawFile, error) {
	out := &RawFile{File: "global", Path: s.globalPath}
	var project *Project
	if slug != "" {
		if project = s.resolve(slug); project == nil {
			return nil, refuse(404, "unknown-project", "that project is not in the list, reload")
		}
		out.File, out.Project, out.Path = "project", slug, project.Path
	}
	data, err := s.read(out.Path, project)
	if err != nil {
		var refused *Refused
		if errors.As(err, &refused) && len(refused.Errors) > 0 {
			out.Problem = refused.Errors[0].Message
			return out, nil
		}
		return nil, err
	}
	base := digest(data)
	out.SHA256 = &base
	if data == nil {
		return out, nil
	}
	text, ok := s.schema.maskText(string(data))
	if !ok {
		out.Withheld = true
		if _, broken := parseTyped(out.Path, string(data)); broken != nil {
			var refused *Refused
			if errors.As(broken, &refused) {
				out.Problem = refused.Errors[0].Message
			}
		}
		return out, nil
	}
	out.Text, out.Masked = text, text != string(data)
	return out, nil
}

// ── the project picker ───────────────────────────────────────────────────────

// PickerRow is one project of the list.
type PickerRow struct {
	Slug    string `json:"slug"`
	URL     string `json:"url"` // empty when the folder is gone
	Badge   string `json:"badge"`
	Missing bool   `json:"missing"`
	Detail  string `json:"detail"`
}

// PickerList is the newest projects, or every match of a search.
type PickerList struct {
	Total    int         `json:"total"`
	Title    string      `json:"title"`
	Projects []PickerRow `json:"projects"`
}

var stuckCount = regexp.MustCompile(`\b[1-9][0-9]* stuck\b`)

// Picker searches the registry by slug and folder.
func (s *Store) Picker(query string) *PickerList {
	entries, _ := s.registry()
	slugs := newest(entries)
	out := &PickerList{Total: len(slugs), Projects: []PickerRow{}}
	needle := strings.ToLower(strings.TrimSpace(query))
	var found []string
	for _, slug := range slugs {
		root := entryText(digObject(entries, slug), "root")
		if needle == "" && len(found) < recentCount ||
			needle != "" && (strings.Contains(strings.ToLower(slug), needle) || strings.Contains(strings.ToLower(root), needle)) {
			found = append(found, slug)
		}
	}
	for _, slug := range found {
		entry := digObject(entries, slug)
		row := PickerRow{Slug: slug, Missing: !present(entry)}
		keys, profile := "no file yet", ""
		if row.Missing {
			row.Badge = "folder missing"
		} else {
			row.URL = "/project/" + escapePath(slug)
			if run, err := s.liveRun(slug, entryText(entry, "root")); err == nil && run != nil {
				row.Badge = "run going"
			} else {
				row.Badge = stuckCount.FindString(entryText(entry, "line"))
			}
			if project := s.resolve(slug); project != nil {
				if raw, err := s.read(project.Path, project); err != nil || raw != nil {
					data, _, _, _ := s.layer(project.Path, project)
					n := countKeys(data)
					keys = fmt.Sprintf("%d keys set", n)
					if n == 1 {
						keys = "1 key set"
					}
					text, _ := dig(data, []string{"agents", "profile"}).(string)
					profile = strings.TrimSpace(text)
				}
			}
		}
		provider, active := entryText(entry, "provider"), cut(entryText(entry, "updated"), 10)
		if provider == "" {
			provider = "-"
		}
		if active == "" {
			active = "-"
		}
		detail := []string{provider, keys}
		if profile != "" {
			detail = append(detail, "profile "+scrub(profile))
		}
		row.Detail = strings.Join(append(detail, "last active "+active), " · ")
		out.Projects = append(out.Projects, row)
	}
	out.Title = fmt.Sprintf("Recent · %d of %d", len(found), len(slugs))
	if needle != "" {
		out.Title = fmt.Sprintf("%d matching", len(found))
	}
	return out
}

func countKeys(value any) int {
	node, ok := value.(*object)
	if !ok {
		if empty(value) {
			return 0
		}
		return 1
	}
	n := 0
	for _, key := range node.keys {
		if !strings.HasPrefix(key, "_") {
			n += countKeys(node.vals[key])
		}
	}
	return n
}

// escapePath is urllib.parse.quote: a slug keeps its slashes.
func escapePath(slug string) string {
	var out strings.Builder
	for _, c := range []byte(slug) {
		if c == '/' || c == '-' || c == '_' || c == '.' || c == '~' ||
			(c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}
