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
func LivePage(ctx context.Context, home, slug string, env []string, remote bool, nonce string) ([]byte, error) {
	entries, err := Entries(home)
	if err != nil {
		return nil, err
	}
	entry, ok := entries[slug]
	if !ok || entry.File == "" || !filepath.IsAbs(entry.Root) {
		return nil, ErrUnknown
	}
	info, err := os.Lstat(filepath.Join(home, "maps", entry.File))
	if err != nil || !owned(info, false) || info.Size() > maxMapBytes {
		return nil, errUnsafe
	}
	if entry.Config != "" {
		env = append(slices.Clip(env), "PIPELINE_CONFIG="+entry.Config)
	}
	cfg, err := config.Load(ctx, entry.Root, env)
	if err != nil || len(cfg.LoadErrors()) != 0 {
		return nil, ErrUnknown
	}
	p, err := Resolve(ctx, entry.Root, env, cfg)
	if err != nil || p.slug != slug || !sameRoot(entry.Root, p.root) {
		return nil, ErrUnknown
	}
	pg, err := p.build(ctx, false)
	if err != nil {
		return nil, err
	}
	pg.Remote, pg.Nonce = remote, nonce
	if remote {
		pg.Profile = ""
	}
	for other, e := range entries {
		if e.File != "" && other != slug {
			pg.Projects = append(pg.Projects, fleetCard{Slug: other})
		}
	}
	slices.SortFunc(pg.Projects, func(a, b fleetCard) int { return strings.Compare(a.Slug, b.Slug) })
	var buf bytes.Buffer
	if err = mapTemplate.Execute(&buf, pg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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

func (r registry) save(dir string) error {
	data, err := json.MarshalIndent(r.raw, "", " ")
	if err != nil {
		return err
	}
	if err = replace(filepath.Join(dir, "index.json"), data); err != nil {
		return err
	}
	legacy := filepath.Join(dir, "index.html")
	if st, err := os.Lstat(legacy); err == nil && owned(st, false) {
		_ = os.Remove(legacy)
	}
	// The saved Fleet is a derived view; a refusal here cannot undo a
	// successful registry update. Never read another checkout's config.
	cards := make([]fleetCard, 0, len(r.raw))
	for slug, raw := range r.raw {
		var c fleetCard
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		c.Slug, c.File = slug, r.entries[slug].File
		cards = append(cards, c)
	}
	slices.SortFunc(cards, func(a, b fleetCard) int { return strings.Compare(a.Slug, b.Slug) })
	var buf bytes.Buffer
	if fleetTemplate.Execute(&buf, cards) == nil {
		_ = replace(filepath.Join(dir, "fleet.html"), buf.Bytes())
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
	return r.save(dir)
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
	page.Projects = make([]fleetCard, 0, len(r.entries))
	for slug, e := range r.entries {
		if e.File != "" && slug != p.slug {
			page.Projects = append(page.Projects, fleetCard{Slug: slug, File: e.File})
		}
	}
	slices.SortFunc(page.Projects, func(a, b fleetCard) int { return strings.Compare(a.Slug, b.Slug) })
	var buf bytes.Buffer
	if err = mapTemplate.Execute(&buf, page); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err = replace(path, buf.Bytes()); err != nil {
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
	if err = r.save(dir); err != nil {
		return "", err
	}
	return path, nil
}
