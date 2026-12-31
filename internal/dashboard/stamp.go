package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/projectmap"
)

// Keep only the clocks and PIDs needed to notice expiry without another
// write. No config, paths, event data or run credentials survive a poll.
type stampCache struct {
	mu     sync.Mutex
	pulses map[stampFile]stampPulse
}

type stampPulse struct {
	written, collected time.Time
	pid, driver        int
}

type stampFile struct {
	dev, ino, links uint64
	uid             uint32
	mode            os.FileMode
	size, mod, ctime int64
}

// The two supported systems spell stat's change time differently. Unlike
// mtime it also catches a same-inode rewrite followed by restoring mtime.
var changeField = func() int {
	t := reflect.TypeOf(syscall.Stat_t{})
	field, ok := t.FieldByName("Ctim")
	if !ok {
		field, _ = t.FieldByName("Ctimespec")
	}
	return field.Index[0]
}()

func generation(info os.FileInfo) stampFile {
	st := info.Sys().(*syscall.Stat_t)
	id := stampFile{dev: uint64(st.Dev), ino: st.Ino, mode: info.Mode(), uid: st.Uid}
	// A Git directory's own times move for unrelated commands. Its inputs
	// are named separately, as are those of a checkout and the server home.
	if !info.IsDir() {
		ct := reflect.ValueOf(st).Elem().Field(changeField).Interface().(syscall.Timespec)
		id.links, id.size, id.mod, id.ctime = uint64(st.Nlink), info.Size(), info.ModTime().UnixNano(), ct.Nano()
	}
	return id
}

type stampPoll struct {
	h     hash.Hash
	now   time.Time
	cache *stampCache
	sees  func(slug string) bool // nil for everything
}

func (p stampPoll) mark(path string, info os.FileInfo) stampFile {
	var id stampFile
	if info != nil {
		id = generation(info)
	}
	fmt.Fprintf(p.h, "file %q %v\n", path, id)
	return id
}

func (p stampPoll) file(path string) os.FileInfo {
	info, _ := os.Lstat(path)
	p.mark(path, info)
	return info
}

// Polling must not block on a FIFO or follow a swapped artifact. Journals,
// observer results, private logs and secret files only ever need a stat.
func stampRead(path string, info os.FileInfo) []byte {
	if info == nil || !info.Mode().IsRegular() || !sameUser(info) || info.Mode().Perm()&0022 != 0 || info.Size() > 32<<20 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || generation(opened) != generation(info) {
		return nil
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil
	}
	return data
}

func stampTime(s string) time.Time {
	t, _ := time.Parse("2006-01-02T15:04:05", s[:min(len(s), 19)])
	return t
}

func stampAlive(pid int) bool {
	return pid > 0 && pid < 1<<31 && syscall.Kill(pid, 0) != syscall.ESRCH
}

func (p stampPoll) pulse(path string) {
	info, _ := os.Lstat(path)
	id := p.mark(path, info)
	if info == nil || !info.Mode().IsRegular() {
		return
	}
	c := p.cache
	c.mu.Lock()
	v, ok := c.pulses[id]
	c.mu.Unlock()
	if !ok {
		var doc struct {
			PID int
			TS string
			CollectTS string `json:"collect_ts"`
			Run struct{ PID int }
		}
		data := stampRead(path, info)
		if data == nil {
			return
		}
		if json.Unmarshal(data, &doc) == nil {
			v = stampPulse{stampTime(doc.TS), stampTime(doc.CollectTS), doc.PID, doc.Run.PID}
		}
		c.mu.Lock()
		if c.pulses == nil || len(c.pulses) >= 1024 {
			c.pulses = make(map[stampFile]stampPulse)
		}
		c.pulses[id] = v
		c.mu.Unlock()
	}
	fmt.Fprintln(p.h, "live", stampAlive(v.pid), stampAlive(v.driver), p.now.Sub(v.written) <= fleetStale, p.now.Sub(v.collected) <= fleetStale)
}

// events.path has no environment or profile override. Read just this leaf
// from global < selected project file < projects[slug]; resolving the full
// config here would spawn Git, query runner availability and reread the index.
type stampLayer struct {
	Events struct{ Path *string } `json:"events"`
}

type stampConfig struct {
	stampLayer
	Projects map[string]stampLayer `json:"projects"`
}

func (p stampPoll) config(path string) stampConfig {
	info := p.file(path)
	if info != nil && info.Mode()&os.ModeSymlink != 0 && sameUser(info) {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return stampConfig{}
		}
		path, info = target, p.file(target)
	}
	var cfg stampConfig
	data := stampRead(path, info)
	if data != nil {
		sum := sha256.Sum256(data)
		p.h.Write(sum[:])
		if json.Unmarshal(data, &cfg) != nil {
			return stampConfig{}
		}
	}
	return cfg
}

func (p stampPoll) layers(dir string) {
	for _, name := range []string{"talos.pipeline.yaml", "talos.pipeline.yml", ".env"} {
		p.file(filepath.Join(dir, name))
	}
}

func (p stampPoll) providers(path string) {
	var marks map[string]struct{ Until string `json:"down_until"` }
	if json.Unmarshal(stampRead(path, p.file(path)), &marks) != nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(marks)) {
		if stampTime(marks[name].Until).After(p.now) {
			fmt.Fprintf(p.h, "down %q\n", name)
		}
	}
}

func (p stampPoll) project(ctx context.Context, root, pointer string, global stampConfig, override stampLayer) {
	if !filepath.IsAbs(root) {
		return
	}
	if st, _ := os.Stat(root); st == nil || !st.IsDir() {
		return
	} else {
		p.mark(root, st)
	}
	p.layers(root)
	local := filepath.Join(root, "talos.pipeline.json")
	if pointer == "" {
		pointer = local
	} else if !filepath.IsAbs(pointer) {
		pointer = filepath.Join(root, pointer)
	}
	if pointer != local {
		p.file(local)
	}
	cfg := p.config(pointer)
	log := events.DefaultPath
	for _, path := range []*string{global.Events.Path, cfg.Events.Path, override.Events.Path} {
		if path != nil {
			log = *path
		}
	}
	common := filepath.Join(root, ".git")
	dot := p.file(common)
	if dot == nil || !dot.IsDir() && !dot.Mode().IsRegular() {
		return
	}
	if dot.Mode().IsRegular() {
		// Linked worktrees have a private HEAD and a shared journal.
		line, _, _ := strings.Cut(string(stampRead(common, dot)), "\n")
		git, ok := strings.CutPrefix(line, "gitdir:")
		git = strings.TrimSpace(git)
		if !ok || git == "" {
			return
		}
		if !filepath.IsAbs(git) {
			git = filepath.Join(root, git)
		}
		p.file(filepath.Join(git, "HEAD"))
		path := filepath.Join(git, "commondir")
		common = strings.TrimSpace(string(stampRead(path, p.file(path))))
		if !filepath.IsAbs(common) {
			common = filepath.Join(git, common)
		}
	} else {
		p.file(filepath.Join(common, "HEAD"))
	}
	p.file(filepath.Join(common, "config"))
	p.providers(filepath.Join(filepath.Dir(common), ".talos", "providers.json"))
	if log != "" && !filepath.IsAbs(log) {
		if path, err := events.ResolvePath(common, log); err == nil {
			p.file(path)
		}
	}
	state := filepath.Join(common, "talos")
	if info := p.file(state); info != nil && info.IsDir() {
		p.pulse(filepath.Join(state, "state.json"))
		p.file(filepath.Join(state, "quality", "latest.json"))
		dir := filepath.Join(state, "lanes")
		if info := p.file(dir); info != nil && info.IsDir() {
			lanes, _ := os.ReadDir(dir)
			for _, lane := range lanes {
				if strings.HasSuffix(lane.Name(), ".json") {
					p.pulse(filepath.Join(dir, lane.Name()))
				}
			}
		}
		observers := filepath.Join(state, "observers")
		_ = filepath.WalkDir(observers, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			if err == nil {
				// The deepest record is issue/role/results/name.json.
				if entry.IsDir() && strings.Count(path[len(observers):], "/") >= 4 {
					return fs.SkipDir
				}
				if !entry.IsDir() && strings.HasSuffix(path, ".json") {
					p.file(path)
				}
			}
			return nil
		})
	}
	scorers := filepath.Join(root, "scorers")
	if info := p.file(scorers); info != nil && info.IsDir() {
		names, _ := os.ReadDir(scorers)
		for _, entry := range names {
			if entry.IsDir() {
				p.file(filepath.Join(scorers, entry.Name(), "scorer.json"))
			}
		}
	}
}

// The status reader can invoke ps for an escalated process group on Darwin.
// A poll needs only the files, group existence and the watcher's lifetime lock.
func (p stampPoll) controls(ctx context.Context, home, slug string) {
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || !sameUser(info) || info.Mode().Perm()&0022 != 0 {
		return
	}
	base, err := ownedDir(nil, filepath.Join(home, "run-control"), false)
	if err != nil {
		return
	}
	defer base.Close()
	active, err := ownedDir(base, "active", false)
	if err != nil {
		return
	}
	names, err := fleetNames(active)
	active.Close()
	if err != nil {
		return
	}
	if data, err := ownedBytes(base, "recent", false); err == nil {
		names = append(names, strings.Split(string(data), "\n")...)
	} else if !os.IsNotExist(err) {
		return
	}
	slices.Sort(names)
	for _, id := range slices.Compact(names) {
		if ctx.Err() != nil {
			return
		}
		if runID.MatchString(id) {
			if dir, err := ownedDir(base, id, false); err == nil {
				p.run(dir, id, slug)
				dir.Close()
			}
		}
	}
}

func (p stampPoll) run(dir *os.Root, id, slug string) {
	var r struct {
		ID, Slug string
		Visible  bool
		PID      int
	}
	data, err := ownedBytes(dir, "info", false)
	if err != nil || json.Unmarshal(data, &r) != nil || !r.Visible || r.ID != id || slug != "" && r.Slug != slug || p.sees != nil && !p.sees(r.Slug) {
		return
	}
	fmt.Fprintf(p.h, "control %q\n", id)
	for _, name := range []string{"info", "stage", "live", "result", "stop", "now", "ended", "stop-failed", "escalated"} {
		info, _ := dir.Lstat(name)
		p.mark(name, info)
		if name == "escalated" && info != nil && r.PID > 1 && r.PID < 1<<31 {
			fmt.Fprintln(p.h, syscall.Kill(-r.PID, 0) == syscall.ESRCH)
		}
	}
	if live, _, err := ownedFile(dir, "live", false); err == nil {
		busy := syscall.Flock(int(live.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
		live.Close()
		fmt.Fprintln(p.h, "held", busy)
	}
}

func (d *dashboard) liveStamp(ctx context.Context, slug string, remote bool) string {
	return d.liveStampOf(ctx, nil, slug, remote)
}

// liveStampOf covers what the person v may see. For somebody who sees only some
// projects it leaves out every file that the other projects, or the machine as a
// whole, share: a stamp that changes says that something happened.
func (d *dashboard) liveStampOf(ctx context.Context, v *visit, slug string, remote bool) string {
	p := stampPoll{h: sha256.New(), now: d.pageTime(), cache: &d.stamps}
	// Elapsed counters tick in the browser. An hour boundary also covers UTC
	// day changes and stages becoming stalled without another journal write.
	fmt.Fprintf(p.h, "page %q %d\n", slug, p.now.Unix()/3600)
	home := d.runs.Home
	limited := v.limited()
	if !limited {
		p.file(filepath.Join(home, "maps", "index.json"))
	}
	entries, err := projectmap.MissionEntries(home)
	entries = v.only(entries)
	if limited {
		p.sees = func(slug string) bool { _, there := entries[slug]; return there }
	}
	fmt.Fprintln(p.h, "registry", err == nil)
	env := Options{Env: d.projects.env}
	user := env.variable("HOME")
	meta := env.variable("XDG_RUNTIME_DIR")
	if meta == "" && filepath.IsAbs(user) {
		meta = filepath.Join(user, ".cache")
	}
	if filepath.IsAbs(meta) && !limited {
		titles := filepath.Join(meta, "talos", "meta")
		if info := p.file(titles); info != nil && info.IsDir() {
			fmt.Fprintln(p.h, info.ModTime().UnixNano())
		}
	}
	hermes := env.variable("TALOS_HERMES_ENV")
	if hermes == "" && filepath.IsAbs(user) {
		hermes = filepath.Join(user, ".hermes", ".env")
	}
	if filepath.IsAbs(hermes) {
		p.file(hermes)
	}
	paths := filepath.SplitList(env.variable("PATH"))
	for _, cli := range []string{"claude", "pi", "codex", "gemini", "agy"} {
		for _, dir := range paths {
			if filepath.IsAbs(dir) {
				path := filepath.Join(dir, cli)
				if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 {
					fmt.Fprintf(p.h, "cli %q\n", path)
					break
				}
			}
		}
	}
	quiet := p
	if limited {
		quiet.h = sha256.New() // read it for the journal's path, and say nothing of it
	}
	quiet.layers(home)
	global := quiet.config(filepath.Join(home, "talos.pipeline.json"))
	files, _ := os.ReadDir(home)
	if limited {
		files = nil
	}
	for _, file := range files {
		if name := file.Name(); name != "talos.pipeline.json" && strings.HasSuffix(name, ".pipeline.json") {
			p.file(filepath.Join(home, name))
		}
	}
	var links map[string]string
	p.controls(ctx, home, slug) // every page draws the live runs
	if !remote {
		if d.projects.store != nil {
			links = d.projects.store.Links()
		}
		for _, lane := range d.fleet.source.records(ctx, p.now) {
			if slug == "" || lane.Repo == slug {
				_ = json.NewEncoder(p.h).Encode(lane)
			}
		}
		if path := filepath.Join(home, "bin", "talos"); slug == "" {
			if info, err := os.Lstat(path); err == nil {
				p.mark(path, info)
			}
		}
		if filepath.IsAbs(d.logPath) && (slug == "" || slug == d.info.Project) {
			p.file(d.logPath)
		}
	}
	configured := env.variable("PIPELINE_CONFIG")
	// The config loader selects the lexically first binding for a checkout
	// if a legacy registry has more than one name for it.
	bound := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if ctx.Err() != nil {
			break
		}
		entry := entries[name]
		fmt.Fprintf(p.h, "project %q %x\n", name, sha256.Sum256(entry.Raw))
		if len(global.Projects) != 0 && bound[entry.Root] == "" {
			bound[entry.Root] = name
		}
		if slug != "" && slug != name {
			continue
		}
		if slug == "" {
			var meta struct{ Read string `json:"state_read"` }
			if json.Unmarshal(entry.Raw, &meta) == nil && meta.Read != "" {
				fmt.Fprintln(p.h, "stale", p.now.Sub(stampTime(meta.Read)) > 7*24*time.Hour)
			}
		} else if entry.File != "" {
			p.file(filepath.Join(home, "maps", entry.File))
		}
		pointer := entry.Config
		if configured != "" && (name == d.info.Project || entry.Root == d.projects.root) {
			pointer = configured
		}
		if link := links[name]; link != "" {
			pointer = link
			fmt.Fprintf(p.h, "link %q %q\n", name, link)
		}
		p.project(ctx, entry.Root, pointer, global, global.Projects[bound[entry.Root]])
	}
	return hex.EncodeToString(p.h.Sum(nil))
}
