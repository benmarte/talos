package projectmap

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/webui"
)

// Entry is private checkout metadata. In particular, never serve Root or Config
// in the dashboard's list of projects.
type Entry struct {
	Root   string `json:"root,omitempty"`
	Config string `json:"config,omitempty"`
	File   string `json:"file,omitempty"`
}

const maxMapBytes = 32 << 20

var (
	slugPattern  = regexp.MustCompile(`^[a-zA-Z0-9._-]+(/[a-zA-Z0-9._-]+)+$`)
	pagePattern  = regexp.MustCompile(`^[a-zA-Z0-9._-]+\.html$`)
	ErrUnknown   = errors.New("unknown project")
	ErrBusy      = errors.New("registry busy, not updated (no lock within 10 s)")
	errUnsafe    = errors.New("registry refused: check ownership, links and permissions under TALOS_HOME/maps; remove group and world write access with chmod go-w")
	errMalformed = errors.New("registry refused: repair maps/index.json; expected a JSON object with unique keys and safe project entries")
	errBound     = errors.New("registry refused: registered to another checkout; map explicitly outside the run to move it")
)

func validSlug(s string) bool {
	return len(s) <= 512 && slugPattern.MatchString(s) && filepath.IsLocal(s) && filepath.Clean(s) == s
}

func validPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && utf8.ValidString(p) && !strings.ContainsFunc(p, unicode.IsControl)
}

func owned(info os.FileInfo, dir bool) bool {
	st := info.Sys().(*syscall.Stat_t)
	return st.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0022 == 0 &&
		((dir && info.IsDir()) || (!dir && info.Mode().IsRegular() && st.Nlink == 1))
}

func checkDir(path string, create bool) error {
	if !validPath(path) {
		return errUnsafe
	}
	if create {
		if err := os.MkdirAll(path, 0700); err != nil {
			return errUnsafe
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !owned(info, true) {
		return errUnsafe
	}
	return nil
}

func mapDir(home string, create bool) (string, error) {
	if err := checkDir(home, create); err != nil {
		return "", err
	}
	dir := filepath.Join(home, "maps")
	return dir, checkDir(dir, create)
}

// Open nonblocking before checking the inode: even a FIFO swapped into a
// trusted directory must not stall a UI request or an automatic redraw.
func readOwned(path string, limit int64) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !owned(before, false) || before.Size() > limit {
		return nil, errUnsafe
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errUnsafe
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !owned(st, false) || !os.SameFile(before, st) || st.Size() > limit {
		return nil, errUnsafe
	}
	data := make([]byte, st.Size())
	if _, err = io.ReadFull(f, data); err != nil {
		return nil, errUnsafe
	}
	return data, nil
}

func replace(path string, body []byte) error {
	if len(body) > maxMapBytes {
		return errUnsafe
	}
	if info, err := os.Lstat(path); err == nil {
		if !owned(info, false) {
			return errUnsafe
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".map-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// The lock's inode is independent of the registry replaced by rename. It is
// also the lock used by the v0.29 renderer and --forget.
func registryLock(ctx context.Context, dir string, shared bool) (*os.File, error) {
	path := filepath.Join(dir, "index.json.lock")
	flags, mode := os.O_RDWR|os.O_CREATE, syscall.LOCK_EX
	if shared {
		flags, mode = os.O_RDONLY, syscall.LOCK_SH
	}
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	// A legacy read-only registry may predate the lock. Reading it must
	// not create any files.
	if shared && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errUnsafe
	}
	info, err := f.Stat()
	if err != nil || !owned(info, false) {
		f.Close()
		return nil, errUnsafe
	}
	until := time.Now().Add(10 * time.Second)
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		if time.Now().After(until) {
			err = ErrBusy
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	f.Close()
	return nil, err
}

// A duplicate anywhere would be silently collapsed by a map decoder. Do not
// turn an ambiguous registry into an apparently trustworthy run-policy input.
func uniqueValue(dec *json.Decoder, depth int) bool {
	t, err := dec.Token()
	if err != nil || depth > 64 {
		return false
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return true
	}
	var keys map[string]bool
	if delim == '{' {
		keys = make(map[string]bool)
	}
	for dec.More() {
		if keys != nil {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || keys[name] {
				return false
			}
			keys[name] = true
		}
		if !uniqueValue(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

type registry struct {
	raw     map[string]json.RawMessage
	entries map[string]Entry
}

func loadRegistry(dir string) (registry, error) {
	r := registry{make(map[string]json.RawMessage), make(map[string]Entry)}
	data, err := readOwned(filepath.Join(dir, "index.json"), maxMapBytes)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return registry{}, errUnsafe
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if !utf8.Valid(data) || !uniqueValue(dec, 0) || json.Unmarshal(data, &r.raw) != nil || r.raw == nil {
		return registry{}, errMalformed
	}
	used := make(map[string]bool)
	for slug, raw := range r.raw {
		var fields map[string]json.RawMessage
		if !validSlug(slug) || json.Unmarshal(raw, &fields) != nil || fields == nil {
			return registry{}, errMalformed
		}
		// Read exactly the field names the run policy sees. encoding/json's
		// case-insensitive struct matching would accept a shadowing "Root".
		var e Entry
		for k, to := range map[string]*string{"file": &e.File, "root": &e.Root, "config": &e.Config} {
			if val, ok := fields[k]; ok && (json.Unmarshal(val, to) != nil || *to == "") {
				return registry{}, errMalformed
			}
		}
		if e.Root != "" && !validPath(e.Root) || e.Config != "" && !validPath(e.Config) {
			return registry{}, errMalformed
		}
		if e.File != "" {
			key := strings.ToLower(e.File)
			if !pagePattern.MatchString(e.File) || len(e.File) > 255 || key == "index.html" || key == "fleet.html" || used[key] {
				return registry{}, errMalformed
			}
			used[key] = true
		}
		r.entries[slug] = e
	}
	return r, nil
}

// Entries reads one complete generation. A missing registry means no projects;
// an unsafe or corrupt one is not an empty registry.
func Entries(home string) (map[string]Entry, error) {
	dir, err := mapDir(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Entry{}, nil
	}
	if err != nil {
		return nil, errUnsafe
	}
	r, err := loadRegistry(dir)
	return r.entries, err
}

func (r registry) observations() map[string]mission.Entry {
	entries := make(map[string]mission.Entry, len(r.entries))
	for slug, e := range r.entries {
		entries[slug] = mission.Entry{Root: e.Root, Config: e.Config, File: e.File, Raw: r.raw[slug]}
	}
	return entries
}

// MissionEntries keeps display facts and checkout bindings in one generation.
func MissionEntries(home string) (map[string]mission.Entry, error) {
	dir, err := mapDir(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]mission.Entry{}, nil
	}
	if err != nil {
		return nil, errUnsafe
	}
	r, err := loadRegistry(dir)
	if err != nil {
		return nil, err
	}
	return r.observations(), nil
}

// Read returns only a registry-named, owned, bounded regular HTML file. The
// server must sandbox the page even when it was saved by an older version.
func Read(home, slug string) ([]byte, error) {
	if !validSlug(slug) {
		return nil, ErrUnknown
	}
	dir, err := mapDir(home, false)
	if err != nil {
		return nil, err
	}
	// Pin the association as well as the file. Forget and a colliding
	// registration must not change the meaning of a filename mid-request.
	lock, err := registryLock(context.Background(), dir, true)
	if err != nil {
		return nil, err
	}
	if lock != nil {
		defer lock.Close()
	}
	r, err := loadRegistry(dir)
	if err != nil {
		return nil, err
	}
	name := r.entries[slug].File
	if name == "" {
		return nil, ErrUnknown
	}
	return readOwned(filepath.Join(dir, name), maxMapBytes)
}

// LivePage only renders the embedded template. Never grant script privileges
// to a saved file, even one from the same user's private registry.
func LivePage(ctx context.Context, home, slug string, env []string, remote, writable bool, stamp string, shared []mission.SharedLane) ([]byte, error) {
	entries, err := MissionEntries(home)
	if err != nil {
		return nil, err
	}
	return LivePageOf(ctx, home, slug, entries, env, remote, writable, writable && !remote, stamp, shared)
}

// LivePageOf is LivePage for somebody who may see only entries: the page names
// no other project, in its menu of projects or anywhere else.
func LivePageOf(ctx context.Context, home, slug string, entries map[string]mission.Entry, env []string, remote, writable, history bool, stamp string, shared []mission.SharedLane) ([]byte, error) {
	entry, ok := entries[slug]
	if !ok || entry.File == "" || !filepath.IsAbs(entry.Root) {
		return nil, ErrUnknown
	}
	// A registered checkout can be drawn before its first saved copy exists.
	// An existing untrusted entry, including a dangling link, is not absence.
	info, err := os.Lstat(filepath.Join(home, "maps", entry.File))
	if !errors.Is(err, os.ErrNotExist) && (err != nil || !owned(info, false) || info.Size() > maxMapBytes) {
		return nil, errUnsafe
	}
	if pointer := variable(env, "PIPELINE_CONFIG"); pointer != "" {
		entry.Config = pointer
		entries[slug] = entry
	} else if entry.Config != "" {
		env = append(slices.Clip(env), "PIPELINE_CONFIG="+entry.Config)
	}
	cfg, err := config.Load(ctx, entry.Root, env)
	if err != nil || len(cfg.LoadErrors()) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The records are still there to show, with the layers that can be
		// read, or with the defaults when the settings cannot be resolved.
		// Only the operator sees that page.
		if remote {
			return nil, ErrUnknown
		}
		if err != nil {
			cfg = nil
		}
	}
	p, err := resolve(ctx, entry.Root, env, cfg, slug)
	if err != nil || !sameRoot(entry.Root, p.root) || remote && p.slug != slug {
		return nil, ErrUnknown
	}
	// A checkout whose repository was renamed keeps its page under the name
	// the registry has, until the operator maps it again.
	p.slug = slug
	if remote {
		shared = nil
	}
	pg, err := p.build(ctx, false, shared...)
	if err != nil {
		return nil, err
	}
	pg.Remote, pg.Entry = remote, Entry{Root: entry.Root, Config: entry.Config, File: entry.File}
	if remote {
		pg.Profile = ""
	}
	pg.Projects, pg.History = entries, history
	return p.render(ctx, pg, env, writable && !remote, stamp, shared)
}

func (r registry) pageName(slug string) (string, error) {
	if name := r.entries[slug].File; name != "" {
		return name, nil
	}
	stem := strings.ReplaceAll(slug, "/", "-")
	used := func(name string) bool {
		for _, e := range r.entries {
			if strings.EqualFold(name, e.File) {
				return true
			}
		}
		return false
	}
	name := stem + ".html"
	if len(name) > 255 || used(name) {
		sum := sha1.Sum([]byte(slug)) // v0.29 filename suffix, not a security decision
		name = fmt.Sprintf("%s-%x.html", stem[:min(len(stem), 241)], sum[:4])
		if used(name) {
			return "", errMalformed
		}
	}
	return name, nil
}

func sameRoot(path, root string) bool {
	if path == "" {
		return false
	}
	if path == root {
		return true
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == root
}

// A binding may outlive a disconnected volume. Only an operator's explicit
// map outside a run may move it. A rename always needs --forget first.
func (r registry) bind(p *Project, rebind bool) error {
	for slug, entry := range r.entries {
		if slug != p.slug && sameRoot(entry.Root, p.root) {
			return fmt.Errorf("registry refused: this checkout is already registered as %s; with no run going, check maps/index.json and run talos map --forget %s before mapping a rename", slug, slug)
		}
	}
	old := r.entries[p.slug]
	if old.Root != "" && !sameRoot(old.Root, p.root) && (!rebind || p.inRun) {
		return errBound
	}
	return nil
}

func (r registry) save(ctx context.Context, lock *os.File, dir, root string, env []string, now time.Time) error {
	data, err := json.MarshalIndent(r.raw, "", " ")
	if err != nil {
		return err
	}
	index := filepath.Join(dir, "index.json")
	if err = replace(index, data); err != nil {
		return err
	}
	legacy := filepath.Join(dir, "index.html")
	if st, err := os.Lstat(legacy); err == nil && owned(st, false) {
		_ = os.Remove(legacy)
	}
	// The registry is committed. Don't hold its lock while reading every
	// checkout. Keep the inode open so a later rename can't recycle it and
	// let a slower draw resurrect a project that was forgotten meanwhile.
	if ctx.Err() != nil {
		return nil
	}
	generation, err := os.OpenFile(index, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer generation.Close()
	before, err := generation.Stat()
	if err != nil || !owned(before, false) || syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) != nil {
		return nil
	}
	deck := mission.Build(ctx, mission.Options{Home: filepath.Dir(dir), ServerRoot: root, Now: now, Env: env, Entries: r.observations()})
	if ctx.Err() != nil {
		return nil
	}
	body := `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="refresh" content="30"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><title>Talos projects</title><style>` + webui.MapCSS + webui.MissionCSS + `</style></head><body><div class="wrap">` + plainTimes(deck.Fleet("")) + "</div></body></html>\n"
	publish, err := registryLock(ctx, dir, false)
	if err != nil {
		return nil
	}
	defer publish.Close()
	if current, err := os.Lstat(index); err == nil && os.SameFile(before, current) && ctx.Err() == nil {
		_ = replace(filepath.Join(dir, "fleet.html"), []byte(body))
	}
	return nil
}

// Forget is independent of checkout discovery and configuration. The page,
// title cache, project settings and checkout all survive removal from the list.
func Forget(home, slug string) error {
	if !validSlug(slug) {
		return ErrUnknown
	}
	dir, err := mapDir(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return ErrUnknown
	}
	if err != nil {
		return errUnsafe
	}
	lock, err := registryLock(context.Background(), dir, false)
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := loadRegistry(dir)
	if err != nil {
		return err
	}
	if _, ok := r.entries[slug]; !ok {
		return ErrUnknown
	}
	delete(r.entries, slug)
	delete(r.raw, slug)
	return r.save(context.Background(), lock, dir, "", []string{"TALOS_HOME=" + home, "HOME=" + filepath.Dir(home), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}, time.Now().UTC())
}

// Publish binds and renders from local records. It never opens a provider or
// runs a configured hook, token resolver or runner.
func Publish(ctx context.Context, dir string, env []string, cfg *config.Config, rebind bool) (string, error) {
	p, err := Resolve(ctx, dir, env, cfg)
	if err != nil {
		return "", err
	}
	_, err = p.Publish(ctx, rebind)
	// A second clone may still run. Its automatic redraw must neither move
	// the registered clone nor disable the driver's subsequent snapshots.
	if !rebind && p.inRun && errors.Is(err, errBound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return p.slug, nil
}

// Publish returns the actual file path, including any collision suffix. Resolve
// both binding and filename after taking the lock, not from a caller's list.
func (p *Project) Publish(ctx context.Context, rebind bool) (string, error) {
	dir, err := mapDir(p.home, true)
	if err != nil {
		return "", errUnsafe
	}
	lock, err := registryLock(ctx, dir, false)
	busy := errors.Is(err, ErrBusy)
	if err != nil && !busy {
		return "", err
	}
	if lock != nil {
		defer lock.Close()
	}
	r, err := loadRegistry(dir)
	if err != nil {
		return "", err
	}
	if err = r.bind(p, rebind && !busy); err != nil {
		return "", err
	}
	name, err := r.pageName(p.slug)
	if err != nil {
		return "", err
	}
	page, err := p.build(ctx, rebind)
	if err != nil {
		return "", err
	}
	page.Entry = Entry{Root: p.root, Config: p.config, File: name}
	page.Projects = r.observations()
	body, err := p.render(ctx, page, p.env, false, "", nil)
	if err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err = replace(path, body); err != nil {
		return "", err
	}
	if busy {
		return path, ErrBusy
	}
	r.entries[p.slug] = page.Entry
	r.raw[p.slug], err = json.Marshal(page.facts)
	if err != nil {
		return "", err
	}
	if err = r.save(ctx, lock, dir, p.root, p.env, p.now); err != nil {
		return "", err
	}
	return path, nil
}
