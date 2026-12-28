// Package projectmap renders the saved and live views of a checkout. It
// reads observations only; the CLI owns the optional provider refresh.
package projectmap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/router"
)

func variable(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

// Home also works outside a repository, including when --forget is run with
// an unrelated (or broken) working-directory configuration.
func Home(env []string) string {
	if env == nil {
		env = os.Environ()
	}
	if s := variable(env, "TALOS_HOME"); s != "" {
		return filepath.Clean(s)
	}
	return filepath.Join(variable(env, "HOME"), ".talos")
}

type Project struct {
	env                              []string
	root, common, slug, home, config string
	provider, issueBase, prBase      string
	titles, titleKey                 string
	inRun                            bool
	cfg                              *config.Config
	now                              time.Time
}

func (p *Project) StateDir() string { return filepath.Join(p.common, "talos") }
func (p *Project) Slug() string     { return p.slug }
func (p *Project) Root() string     { return p.root }

// setting is empty without a readable configuration: the page draws defaults.
func (p *Project) setting(key string) string {
	if p.cfg == nil {
		return ""
	}
	v, _ := p.cfg.Text(key)
	return v
}

var scp = regexp.MustCompile(`^(?:[^/@:]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
var titleUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Never propagate userinfo, query strings or the SSH port into a slug, a
// title-cache path, a registry field or the HTML. Keep escaped path segments
// for Azure until each component has been selected.
func webRemote(raw string) (host string, parts []string) {
	if m := scp.FindStringSubmatch(raw); m != nil {
		raw = "ssh://" + m[1] + "/" + m[2]
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Host, "\\<>'\"@ \t\r\n") {
		return "", nil
	}
	switch u.Scheme {
	case "https", "http":
		host = u.Host
	case "ssh", "git", "git+ssh":
		host = u.Hostname()
	default:
		return "", nil
	}
	path := strings.TrimSuffix(strings.Trim(u.EscapedPath(), "/"), ".git")
	for _, s := range strings.Split(path, "/") {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return host, parts
}

func component(s string) string {
	if text, err := url.PathUnescape(s); err == nil {
		s = text
	}
	if s == "." || s == ".." {
		return ""
	}
	return url.PathEscape(s)
}

func (p *Project) locate(raw string) error {
	host, parts := webRemote(raw)
	repo := p.setting("vcs.repo")
	provider := strings.ToLower(p.setting("vcs.provider"))
	if provider == "" || provider == "github-api" {
		provider = "github"
	}
	p.provider = provider
	org, project := p.setting("vcs.azure.org_url"), p.setting("vcs.azure.project")
	if org != "" && provider == "azure" {
		u, err := url.Parse(org)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return os.ErrInvalid
		}
		org = strings.TrimRight(u.String(), "/")
	}
	remote := ""
	if host != "" {
		remote = "https://" + host + "/" + strings.Join(parts, "/")
	}
	p.slug = control.ProjectSlug(provider, repo, remote, org, project, "")
	if !validSlug(p.slug) {
		return errors.New("map: no repository slug")
	}
	key := repo
	if strings.Count(key, "/") != 1 {
		key = strings.Join(parts[max(0, len(parts)-2):], "/")
	}
	p.titleKey = titleUnsafe.ReplaceAllString(cmp.Or(key, "cwd"), "_")
	switch provider {
	case "github":
		base := "https://" + cmp.Or(host, "github.com") + "/" + p.slug
		p.issueBase, p.prBase = base+"/issues/", base+"/pull/"
	case "gitlab":
		if host != "" && len(parts) > 0 {
			base := "https://" + host + "/" + strings.Join(parts, "/") + "/-/"
			p.issueBase, p.prBase = base+"issues/", base+"merge_requests/"
		}
	case "azure":
		name := filepath.Base(repo)
		if repo == "" {
			name = ""
		}
		if len(parts) == 4 && parts[0] == "v3" {
			org = cmp.Or(org, "https://dev.azure.com/"+parts[1])
			project = cmp.Or(project, parts[2])
			name = cmp.Or(name, parts[3])
		} else if i := slices.Index(parts, "_git"); i > 0 && i < len(parts)-1 {
			org = cmp.Or(org, strings.TrimRight("https://"+host+"/"+strings.Join(parts[:i-1], "/"), "/"))
			project = cmp.Or(project, parts[i-1])
			name = cmp.Or(name, parts[i+1])
		}
		if org != "" && project != "" && name != "" {
			base := org + "/" + component(project)
			p.issueBase, p.prBase = base+"/_workitems/edit/", base+"/_git/"+component(name)+"/pullrequest/"
		}
	}
	return nil
}

// Resolve binds a worktree to the main checkout, except for a submodule whose
// common dir is not itself a .git. No configured executable is consulted.
func Resolve(ctx context.Context, dir string, env []string, cfg *config.Config) (*Project, error) {
	if cfg == nil || len(cfg.LoadErrors()) != 0 {
		return nil, os.ErrInvalid
	}
	return resolve(ctx, dir, env, cfg, "")
}

// resolve without a configuration draws a page whose settings cannot be read.
// The registry then names the project, not the origin.
func resolve(ctx context.Context, dir string, env []string, cfg *config.Config, registered string) (*Project, error) {
	if env == nil {
		env = os.Environ()
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	gitEnv := append(lanes.GitEnv(env), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, gitEnv
		out, err := cmd.Output()
		return strings.TrimSuffix(string(out), "\n"), err
	}
	out, err := git("rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--absolute-git-dir")
	paths := strings.Split(out, "\n")
	if err != nil || len(paths) != 3 {
		return nil, events.ErrNoRepository
	}
	for i, path := range paths {
		if !validPath(path) {
			return nil, os.ErrInvalid
		}
		paths[i], err = filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
	}
	top, common, gitDir := paths[0], paths[1], paths[2]
	if err = checkDir(common, false); err != nil {
		return nil, err
	}
	dot := filepath.Join(top, ".git")
	info, err := os.Lstat(dot)
	if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
		return nil, os.ErrPermission
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(top, physical)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, os.ErrPermission
	}
	root := top
	if filepath.Base(common) == ".git" {
		root = filepath.Dir(common)
		if top != root {
			// A .git file naming a different clone is not proof of a linked
			// worktree. Git records the reciprocal link in that clone.
			if filepath.Dir(gitDir) != filepath.Join(common, "worktrees") {
				return nil, os.ErrPermission
			}
			back, err := readOwned(filepath.Join(gitDir, "gitdir"), 16384)
			if err != nil {
				return nil, err
			}
			link := strings.TrimSuffix(string(back), "\n")
			if !filepath.IsAbs(link) {
				link = filepath.Join(gitDir, link)
			}
			if !sameRoot(link, dot) {
				return nil, os.ErrPermission
			}
		}
	}
	p := &Project{root: root, common: common, cfg: cfg, home: Home(env), now: time.Now().UTC(), inRun: variable(env, "TALOS_RUN_PID") != "" || variable(env, "TALOS_DISPATCH_ID") != "" || variable(env, "TALOS_ROLE") != ""}
	p.env = gitEnv
	if !validPath(p.home) {
		return nil, errUnsafe
	}
	if now, err := strconv.ParseInt(variable(env, "TALOS_NOW"), 10, 64); err == nil && now >= 0 {
		p.now = time.Unix(now, 0).UTC()
	}
	if f := variable(env, "PIPELINE_CONFIG"); f != "" && f != variable(env, "TALOS_RUN_BASE_CONFIG") {
		if !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		if info, err := os.Lstat(f); err == nil && owned(info, false) && validPath(f) {
			p.config = f
		}
	}
	base := variable(env, "XDG_RUNTIME_DIR")
	if base == "" {
		base = filepath.Join(variable(env, "HOME"), ".cache")
	}
	if validPath(base) {
		p.titles = filepath.Join(base, "talos", "meta")
	}
	remote, _ := git("remote", "get-url", "origin")
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = p.locate(remote); err != nil && cfg != nil {
		return nil, err
	}
	if cfg == nil {
		p.slug = registered
	}
	return p, nil
}

func (p *Project) titleFile(n int) string {
	return filepath.Join(p.titles, p.titleKey+".issue."+strconv.Itoa(n))
}
func goodTitle(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.HasPrefix(strings.TrimSpace(s), "{") && !strings.Contains(s, `"documentation_url"`) && !strings.ContainsAny(s, "\r\n\x00")
}
func (p *Project) cacheDir(create bool) bool {
	if p.titles == "" {
		return false
	}
	parent := filepath.Dir(p.titles)
	return checkDir(filepath.Dir(parent), create) == nil && checkDir(parent, create) == nil && checkDir(p.titles, create) == nil
}
func (p *Project) title(n int) string {
	if p.titles == "" || n <= 0 {
		return ""
	}
	raw, err := readOwned(p.titleFile(n), 64<<10)
	if err != nil {
		return ""
	}
	t := strings.TrimSuffix(string(raw), "\n")
	if !goodTitle(t) {
		return ""
	}
	return clip(t, 300)
}

// RefreshTitle is the stage_start title cache. Unlike a collect, the hook
// needs a provider read only when its private copy is missing or stale.
func (p *Project) RefreshTitle(ctx context.Context, issue int, fetch func(context.Context, int) (string, error)) {
	if issue <= 0 || ctx.Err() != nil || !p.cacheDir(true) {
		return
	}
	path := p.titleFile(issue)
	if info, err := os.Lstat(path); err == nil {
		if !owned(info, false) {
			return
		}
		if p.now.Sub(info.ModTime()) < 6*time.Hour && p.title(issue) != "" {
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	title, err := fetch(ctx, issue)
	if err != nil || ctx.Err() != nil || !goodTitle(title) || len(title) >= 64<<10 {
		return
	}
	// A successful refresh renews the timestamp even for an unchanged title.
	_ = replace(path, []byte(title+"\n"))
}

// CacheTitles consumes a successful collect's titles without fetching them
// again. A missing or unsafe cache must not turn a good state read into a stop.
func CacheTitles(ctx context.Context, dir string, env []string, cfg *config.Config, rows []router.IssueTitle) {
	if len(rows) == 0 {
		return
	}
	p, err := Resolve(ctx, dir, env, cfg)
	if err == nil {
		p.StoreTitles(ctx, rows)
	}
}
func (p *Project) StoreTitles(ctx context.Context, rows []router.IssueTitle) {
	if !p.cacheDir(true) {
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		if row.Issue <= 0 || !goodTitle(row.Title) || len(row.Title) >= 64<<10 {
			continue
		}
		path := p.titleFile(row.Issue)
		if p.title(row.Issue) != row.Title {
			_ = replace(path, []byte(row.Title+"\n"))
		}
	}
}
func (p *Project) MissingTitles(s *router.State) bool {
	available := p.cacheDir(false)
	missing := func(n int) bool { return n > 0 && (!available || p.title(n) == "") }
	for _, list := range [][]int{s.Queued, s.Inflight, s.Held} {
		if slices.ContainsFunc(list, missing) {
			return true
		}
	}
	for _, pr := range s.PRs {
		if missing(pr.Issue) {
			return true
		}
	}
	for _, m := range s.Blocked {
		if m.Kind == "issue" && missing(m.N) {
			return true
		}
	}
	for _, o := range s.Owners {
		if missing(o.N) {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
func stamp(s string) time.Time {
	if len(s) < 19 {
		return time.Time{}
	}
	t, _ := time.Parse("2006-01-02T15:04:05", s[:19])
	return t
}
func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
func display(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}
func duration(d time.Duration) string {
	m := int(d.Minutes())
	if m < 1 {
		return "<1 min"
	}
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}
func (p *Project) age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	s := int(p.now.Sub(t).Seconds())
	switch {
	case s < 60:
		return "just now"
	case s < 3600:
		return fmt.Sprintf("%d min ago", s/60)
	case s < 86400:
		return fmt.Sprintf("%d h ago", s/3600)
	default:
		return fmt.Sprintf("%d d ago", s/86400)
	}
}
func tokens(v *int64) string {
	if v == nil {
		return "—"
	}
	if *v >= 1000000 {
		return fmt.Sprintf("%.2fM", float64(*v)/1e6)
	}
	if *v >= 1000 {
		return fmt.Sprintf("%.0fk", float64(*v)/1000)
	}
	return strconv.FormatInt(*v, 10)
}
func addTokens(to **int64, n int64) {
	if *to == nil {
		*to = new(int64)
	}
	**to += n
}
func link(base string, n int) string {
	if base == "" || n < 1 {
		return ""
	}
	return base + strconv.Itoa(n)
}

type tiles struct {
	Needs  int    `json:"needs"`
	Flight int    `json:"in_flight"`
	Queued int    `json:"queued"`
	Merged int    `json:"merged_7d"`
	Tokens *int64 `json:"tokens_7d"`
}
type need struct {
	Issue int    `json:"issue"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	Since string `json:"since"`
	Why   string `json:"why"`
	Next  string `json:"next"`
	URL   string `json:"url"`
}
type runCard struct {
	Going bool   `json:"going"`
	Lanes int    `json:"lanes"`
	Issue int    `json:"issue,omitempty"`
	Role  string `json:"role,omitempty"`
	Since string `json:"stage_since,omitempty"`
}
type facts struct {
	Entry
	Provider  string  `json:"provider"`
	Updated   string  `json:"updated"`
	Line      string  `json:"line"`
	Tiles     tiles   `json:"tiles"`
	Needs     []need  `json:"needs"`
	Run       runCard `json:"run"`
	StateRead *string `json:"state_read"`
}
type lane struct {
	PID, Issue, PR     int
	Worktree, Role, TS string
	Start              string `json:"stage_start"`
	Number             int
	Age, URL           string
	participating      bool
}

var laneSuffix = regexp.MustCompile(`([0-9]+)$`)

func alive(pid int) bool {
	if pid <= 0 || pid > 2147483647 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
func (p *Project) lanes(shared []mission.SharedLane) (live []lane, seen map[int]bool) {
	seen = map[int]bool{}
	dir := filepath.Join(p.StateDir(), "lanes")
	var files []os.DirEntry
	if checkDir(dir, false) == nil {
		files, _ = os.ReadDir(dir)
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		raw, err := readOwned(filepath.Join(dir, file.Name()), 64<<10)
		var l lane
		if err != nil || json.Unmarshal(raw, &l) != nil || l.Issue <= 0 || l.Worktree == "" {
			continue
		}
		seen[l.Issue] = true
		if p.now.Sub(stamp(l.TS)) > 6*time.Hour || !alive(l.PID) {
			continue
		}
		l.PR = 0 // Only the authenticated local overlay supplies a lane's PR.
		live = append(live, l)
	}
	if len(shared) > 0 {
		local := map[string]int{}
		for i, l := range live {
			local[l.Worktree] = i
		}
		extra := map[string]lane{}
		for _, s := range shared {
			if s.Repo != p.slug {
				continue
			}
			if idx, ok := local[s.Worktree]; ok {
				l := &live[idx]
				if l.PID == s.PID && l.TS == s.UpdatedAt && l.Issue == s.Issue && l.Role == s.Stage {
					l.participating, l.PR = true, s.PR
				}
				continue
			}
			extra[s.Worktree] = lane{Issue: s.Issue, Worktree: s.Worktree, Role: s.Stage, Start: s.StartedAt, PR: s.PR, participating: true}
		}
		for _, l := range extra {
			live = append(live, l)
			seen[l.Issue] = true
		}
	}
	slices.SortStableFunc(live, func(a, b lane) int { return strings.Compare(a.Worktree, b.Worktree) })
	for i := range live {
		l := &live[i]
		l.URL = link(p.issueBase, l.Issue)
		l.Age = ""
		if at := stamp(l.Start); !at.IsZero() {
			l.Age = duration(p.now.Sub(at))
		}
		live[i].Number = i + 1
		if digits := laneSuffix.FindString(filepath.Base(live[i].Worktree)); len(digits) > 0 && len(digits) <= 9 {
			live[i].Number, _ = strconv.Atoi(digits)
		}
	}
	return
}

type mergeRecord struct {
	Number, Issue   int
	Title, MergedAt string
}
type step struct{ Name, Status string }
type issue struct {
	need
	PR, Position, Rounds, remotePR                         int
	PRURL, Stage, Tag, Last, Question, Age, Priority, Wait string
	began, blockAt                                         time.Time
	stalled                                                bool
	Tokens                                                 *int64
	Steps                                                  []step
	Elsewhere                                              bool
	merged, queued, inflight, held, blocked, asked         bool
	at                                                     time.Time
	rows                                                   []events.Event
}
type activity struct {
	Issue                         int
	URL, At, What, Class, Verdict string
}
type metric struct {
	Name        string
	Total, Done int
	Current     bool
}
type page struct {
	facts
	Remote, History                      bool
	Slug, Profile, When, Next, Log       string
	collected                            bool
	run                                  Run
	runEnd                               time.Time
	widest                               int64
	Projects                             map[string]mission.Entry
	Stuck, Flight, Queued, Merged, Spend []*issue
	Lanes                                []lane
	Feed                                 []activity
	Tiers                                []metric
}

var stageNames = []string{"validator", "pm", "dev", "review", "qa", "docs", "merge"}
var stageID = map[string]int{"validator": 0, "pm": 1, "developer": 2, "reviewer": 3, "security": 3, "adversarial": 3, "qa": 4, "docs": 5, "merge": 6}

func failing(verdict string) bool {
	switch verdict {
	case "FAIL", "BLOCKED", "CHANGES", "FINDINGS", "RESTAMP_FAIL":
		return true
	}
	return false
}
func pass(verdict string) bool {
	switch verdict {
	case "PASS", "APPROVED", "CLEAR", "CONFIRMED", "RESTAMP_PASS", "PR_OPENED", "ALREADY_FIXED", "DUPLICATE":
		return true
	}
	return false
}

// text is a scalar field as the records' older readers print it. A string is
// itself; any other value counts only when it is true in Python's sense, so a
// verdict of 7 is shown and one of 0 is not. A list or mapping reads as absent.
func text(e events.Event, k string) string {
	switch v := e[k].(type) {
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
	case json.Number:
		if n, err := v.Float64(); err == nil && n == 0 {
			return ""
		}
	default:
		return ""
	}
	s, _ := e.Key(k)
	return s
}
func number(e events.Event, k string) int { n, _ := e.Int(k); return int(n) }
func blocked(e events.Event) bool {
	if text(e, "verdict") == "BLOCKED" {
		return true
	}
	s := strings.TrimSpace(text(e, "summary"))
	return e.Kind() != "" && e.Kind() == e.Role() && (strings.HasPrefix(s, "BLOCKED:") || strings.HasPrefix(s, "**BLOCKED:"))
}

// A provider read supersedes old blocks but not events appended in another
// lane after the read. A failing gate's fix round is not a request for help
// while a driver is there to handle it.
func (v *issue) judgeBlocks(collected bool, read time.Time, driving bool) (stuck, moved bool) {
	hard := false
	failed, by := "", ""
	apply := func(e events.Event) {
		kind, role, verdict := e.Kind(), e.Role(), text(e, "verdict")
		switch {
		case kind == "blocked" || kind == "budget-blocked":
			if failed != "closed" {
				hard = kind != "blocked" || failed == "" || stuck && hard
				if !stuck || failed != "" {
					by = failed
				}
				v.blockAt, _ = e.Time()
				failed = ""
				stuck = true
			}
		case kind == "merged" || kind == "issue-closed":
			stuck = false
		case blocked(e):
			stuck, hard, failed, by = true, true, role, role
			v.blockAt, _ = e.Time()
		case kind == "stage_start" || kind != "" && kind == role && kind != "stage_complete":
			stage := role
			if kind == "stage_start" {
				stage = text(e, "stage")
			}
			if failed == "closed" {
				failed = ""
			}
			switch {
			case kind != "stage_start" && verdict != "" && !pass(verdict):
				failed = stage
			case verdict == "ALREADY_FIXED" || verdict == "DUPLICATE":
				failed = "closed"
				stuck = false
			case stage == "developer" || by == "" || by == stage:
				stuck = false
			}
		}
	}
	if collected {
		for _, e := range v.rows {
			at, ok := e.Time()
			if read.IsZero() || ok && at.Before(read) {
				apply(e)
			}
		}
		stuck, hard = v.blocked, true
	}
	if !collected || !read.IsZero() {
		for _, e := range v.rows {
			at, ok := e.Time()
			if !collected || !ok || !at.Before(read) {
				apply(e)
				moved = true
			}
		}
	}
	return stuck && (hard || !driving), moved
}

func (p *Project) timeout(role string) int64 {
	for _, key := range []string{"agents.roles." + role + ".stage_timeout_s", "agents.stage_timeout_s"} {
		if n, err := strconv.ParseInt(p.setting(key), 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	if role == "developer" {
		return 21600
	}
	return 7200
}

// Project all of an issue's stage history once. Only the newest start can
// keep it in flight; a stalled attempt must not hide a later result.
func (p *Project) describe(v *issue, read, runEnd time.Time, live *lane, seen bool) bool {
	var done, bad, had [7]bool
	open := map[string]int{}
	lastStart := -1
	ended, stopped, qa := false, false, false
	failed := map[string]bool{}
	blockRole := ""
	var lastAt time.Time
	blockAt := v.blockAt
	ci, ciAt := v.Stage == "ci", read
	for i, e := range v.rows {
		kind, role, verdict := e.Kind(), e.Role(), text(e, "verdict")
		at, _ := e.Time()
		lastAt = at
		if n, ok := e.Int("tokens"); ok && n >= 0 && role != "orchestrator" && (!v.Elsewhere || kind == "usage") {
			addTokens(&v.Tokens, n)
		}
		line, _, _ := strings.Cut(strings.TrimSpace(text(e, "summary")), "\n")
		if line != "" {
			v.Last = clip(line, 120)
			if len(line) > len(v.Last) {
				v.Last = clip(line, 119) + "…"
			}
		}
		if kind == "blocked" || blocked(e) || failing(verdict) {
			v.Why = clip(cmp.Or(line, verdict), 200)
		}
		if kind == "blocked" || blocked(e) {
			blockRole = role
		}
		isCI := text(e, "reason") == "ci" || text(e, "reason") == "ci-pending"
		if kind == "stage_start" || kind == role && kind != "" && kind != "orchestrator" || kind == "run_end" && isCI {
			ci, ciAt = v.Stage == "ci", read
			if at.After(read) {
				ci, ciAt = isCI, at
			}
		}
		switch {
		case kind == "stage_start":
			lastStart, ended, stopped = i, false, false
			if stage, _ := e.Text("stage"); stage != "" {
				open[stage] = i
			}
		case kind == "stage_complete":
			if lastStart >= 0 && text(v.rows[lastStart], "stage") == role {
				ended = true
			}
		case kind == "blocked":
			stopped = true
		case kind == role && role != "orchestrator":
			delete(open, role)
			if id, ok := stageID[role]; ok {
				bad[id] = failing(verdict)
				if bad[id] {
					had[id] = true
					if id == 3 || id == 4 {
						for j := 2; j <= 4; j++ {
							had[j] = had[j] || done[j]
							done[j] = false
						}
					}
				} else {
					done[id] = true
				}
			}
		}
		if kind != "stage_complete" && verdict != "" {
			switch role {
			case "developer":
				if qa && len(failed) == 0 {
					v.Rounds++
				}
				clear(failed)
				qa = false
			case "qa":
				qa = verdict == "FAIL"
			case "reviewer", "security", "adversarial":
				if verdict == "CHANGES" || verdict == "FINDINGS" {
					if qa && len(failed) == 0 {
						v.Rounds++
					}
					qa = false
					if len(failed) == 0 || failed[role] {
						v.Rounds++
						clear(failed)
					}
					failed[role] = true
				}
			}
		}
	}
	if v.merged {
		return false
	}
	active := ""
	running := false
	if live != nil && live.participating {
		active, v.Tag, v.began = live.Role, live.Role, stamp(live.Start)
		running = true
	} else if lastStart >= 0 && !ended {
		e := v.rows[lastStart]
		stage := text(e, "stage")
		at, ok := e.Time()
		if idx, exists := open[stage]; exists && idx == lastStart {
			limit := p.timeout(stage)
			switch {
			case seen:
				running = live != nil && !stopped
			case ok && limit > 0 && int64(p.now.Sub(at).Seconds()) > limit:
				v.Tag, v.began, v.stalled = stage, at, true
				clear(open)
			case !stopped && (!ok || !at.Before(read) && !at.Before(runEnd)):
				active = stage
				running = true
			}
		}
	}
	if v.Tag == "" {
		newest := -1
		for role, i := range open {
			if i > newest {
				active, newest = role, i
			}
		}
		if newest >= 0 {
			v.Tag = active
			v.began, _ = v.rows[newest].Time()
		}
	}
	if v.Tag == "qa" {
		v.Tag = "QA"
	}
	if ci && live == nil && !running && !ciAt.IsZero() && p.now.Sub(ciAt) <= 6*time.Hour {
		v.Tag = "waiting for CI"
	}
	_, developing := open["developer"]
	if (developing || live != nil && live.Role == "developer") && qa && len(failed) == 0 {
		v.Rounds++
	}
	mergeFailed := true
	for i, name := range stageNames {
		status := "not reached"
		switch {
		case bad[i]:
			status = "failed"
		case done[i] && had[i]:
			status = "redone"
		case done[i]:
			status = "done"
		}
		for role := range open {
			if id, ok := stageID[role]; ok && id == i {
				status = "running"
			}
		}
		if id, ok := stageID[active]; ok && running && id == i {
			status = "running"
		}
		if i < 6 && status != "done" && status != "redone" {
			mergeFailed = false
		}
		v.Steps = append(v.Steps, step{name, status})
	}
	if v.asked || blockAt.IsZero() {
		blockAt = lastAt
	}
	if blockAt.IsZero() {
		blockAt = read
	}
	v.Since, v.Age = iso(blockAt), p.age(blockAt)
	switch {
	case v.asked:
		v.Kind = "owner question"
		v.Why = strings.Join(strings.Fields(v.Question), " ")
		v.Next = "answer on the issue."
	case blockRole == "pm" || blockRole == "planner":
		v.Kind = "epic · split proposed"
		v.Next = "approve or edit the split."
	case mergeFailed && v.Steps[6].Status == "not reached" && v.blocked:
		v.Kind = "merge failed"
		v.Steps[6].Status = "failed"
		v.Why = cmp.Or(v.Why, "every stage passed, but the merge did not complete")
		v.Next = "rerun the issue. Talos merges main in a fix round."
	default:
		v.Kind = "blocked"
		v.Next = "read the issue's latest comment, resolve what it names, then run again."
	}
	v.Why = cmp.Or(v.Why, "waiting on a person")
	return running
}

func (p *Project) feed(rows []events.Event, since time.Time) []activity {
	var out []activity
	for i := len(rows) - 1; i >= 0 && len(out) < 60; i-- {
		e := rows[i]
		at, _ := e.Time()
		n := number(e, "issue")
		if n <= 0 || at.Before(since) {
			continue
		}
		v := text(e, "verdict")
		a := activity{Issue: n, URL: link(p.issueBase, n), At: display(at)}
		if !at.Before(p.now.Truncate(24 * time.Hour)) {
			a.At = at.Format("15:04")
		}
		switch {
		case e.Kind() == "merged":
			a.What = "merged"
			if pr := number(e, "pr"); pr > 0 {
				a.What += fmt.Sprintf(" PR #%d", pr)
			}
		case e.Kind() == "blocked":
			a.Class = "v-bad"
			a.Verdict, a.What = "blocked", clip(text(e, "summary"), 160)
		case e.Kind() == e.Role() && v != "":
			a.What, a.Verdict = e.Role(), v
			if v == "PASS" || v == "APPROVED" || v == "CLEAR" || v == "CONFIRMED" {
				a.Class = "v-ok"
			} else if failing(v) {
				a.Class = "v-bad"
			}
		default:
			continue
		}
		out = append(out, a)
	}
	return out
}

func (p *Project) build(ctx context.Context, explicit bool, shared ...mission.SharedLane) (*page, error) {
	if err := checkDir(p.StateDir(), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	snap, err := snapshotRead(filepath.Join(p.StateDir(), "state.json"))
	if err != nil {
		return nil, err
	}
	var col router.State
	var run struct {
		Run
		PID *int `json:"pid"`
	}
	var history []mergeRecord
	var readAt, updated string
	var priority map[int]int
	_ = json.Unmarshal(snap["run"], &run)
	_ = json.Unmarshal(snap["ts"], &updated)
	_ = json.Unmarshal(snap["priority"], &priority)
	_ = json.Unmarshal(snap["merged_remote"], &history)
	var fields snapshotObject
	collected := json.Unmarshal(snap["collect"], &fields) == nil && len(fields) > 0 && json.Unmarshal(snap["collect"], &col) == nil
	if collected {
		_ = json.Unmarshal(snap["collect_ts"], &readAt)
	}
	read := stamp(readAt)
	pg := &page{Slug: p.slug, Profile: p.setting("agents.profile"), When: display(p.now), run: run.Run, collected: collected, widest: 1}
	pg.Updated, pg.Provider, pg.Needs = iso(p.now), p.provider, []need{}
	if !read.IsZero() {
		t := iso(read)
		pg.StateRead = &t
	}
	var rows []events.Event
	path := p.setting("events.path")
	if p.cfg == nil {
		path = events.DefaultPath
	}
	if path != "" && (explicit || !filepath.IsAbs(path)) {
		if file, err := events.ResolvePath(p.common, path); err == nil {
			pg.Log = file
			rows, _, err = events.Read(file)
			if err != nil && !errors.Is(err, events.ErrUntrustedPath) {
				return nil, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pg.Feed = p.feed(rows, stamp(run.Started))
	live, seen := p.lanes(shared)
	pg.Lanes = live
	lanesByIssue := map[int]*lane{}
	pg.Run.Lanes = len(live)
	pg.Run.Going = len(live) > 0
	for i := range live {
		l := &live[i]
		if current := lanesByIssue[l.Issue]; current == nil || l.participating || !current.participating && l.Role == "developer" {
			lanesByIssue[l.Issue] = l
		}
		if pg.Run.Issue == 0 || stamp(l.Start).After(stamp(pg.Run.Since)) {
			pg.Run.Issue, pg.Run.Role, pg.Run.Since = l.Issue, l.Role, l.Start
		}
	}
	if len(seen) == 0 {
		at := stamp(updated)
		pg.Run.Going = run.Active && (run.PID == nil || alive(*run.PID)) && (at.IsZero() || p.now.Sub(at) <= 6*time.Hour)
	}
	items := map[int]*issue{}
	get := func(n int) *issue {
		v := items[n]
		if v == nil {
			v = &issue{need: need{Issue: n, URL: link(p.issueBase, n)}}
			items[n] = v
		}
		return v
	}
	start := p.now.Truncate(24*time.Hour).AddDate(0, 0, -6)
	var runEnd time.Time
	localPRs := map[int]bool{}
	for _, e := range rows {
		at, _ := e.Time()
		if e.Kind() == "run_end" && at.After(runEnd) {
			runEnd = at
		}
		n := number(e, "issue")
		if n <= 0 {
			continue
		}
		v := get(n)
		v.rows = append(v.rows, e)
		pr := number(e, "pr")
		if pr > 0 {
			v.PR = pr
		}
		if e.Kind() == "merged" {
			v.merged, v.at = true, at
			if pr > 0 {
				localPRs[pr] = true
			}
		}
	}
	pg.runEnd = runEnd
	orphans := map[int]*issue{}
	for _, m := range history {
		at := stamp(m.MergedAt)
		if m.Number <= 0 || localPRs[m.Number] || at.Before(start) {
			continue
		}
		var v *issue
		if m.Issue > 0 {
			v = get(m.Issue)
			if v.merged && !v.Elsewhere {
				continue
			}
		} else {
			v = orphans[m.Number]
			if v == nil {
				v = &issue{}
				orphans[m.Number] = v
			}
		}
		if m.Issue <= 0 || at.After(v.at) {
			v.remotePR = m.Number
			v.merged, v.Elsewhere, v.at, v.Title = true, true, at, m.Title
		}
	}
	for _, v := range orphans {
		v.PR = v.remotePR
		v.PRURL = link(p.prBase, v.PR)
		v.Age = p.age(v.at)
		v.Title = cmp.Or(v.Title, "(no title)")
		pg.Merged = append(pg.Merged, v)
	}
	prIssues := map[int]int{}
	for _, pr := range col.PRs {
		if pr.Issue > 0 {
			v := get(pr.Issue)
			v.Stage, v.inflight = pr.Stage, true
			if pr.N > 0 {
				v.PR = pr.N
				prIssues[pr.N] = pr.Issue
			}
		}
	}
	for _, n := range col.Inflight {
		get(n).inflight = true
	}
	for _, n := range col.Queued {
		get(n).queued = true
	}
	for _, n := range col.Held {
		get(n).held = true
	}
	for _, m := range col.Blocked {
		n := m.N
		if m.Kind == "PR" {
			n = cmp.Or(prIssues[n], n)
		}
		get(n).blocked = true
	}
	for _, o := range col.Owners {
		if o.Status == "unanswered" {
			v := get(o.N)
			v.asked, v.Question = true, cmp.Or(o.Question, "(question not readable)")
		}
	}
	for _, l := range live {
		v := get(l.Issue)
		if l.PR > 0 {
			v.PR = l.PR
		}
	}
	cached := p.cacheDir(false)
	tiers := []metric{{Name: "p0"}, {Name: "p1"}, {Name: "p2"}, {Name: "unlabelled"}}
	for _, n := range slices.Sorted(maps.Keys(items)) {
		if n <= 0 {
			continue
		}
		v := items[n]
		l := lanesByIssue[n]
		if v.merged && v.at.Before(start) && !v.queued && !v.inflight {
			continue
		}
		driving := pg.Run.Going
		if len(seen) > 0 {
			driving = l != nil
		}
		stuck, moved := v.judgeBlocks(collected, read, driving)
		v.blocked = stuck
		running := p.describe(v, read, runEnd, l, seen[n])
		stuck = v.asked || stuck && !running
		if collected && !v.queued && !v.inflight && !v.held && !stuck && l == nil && !running {
			moved = false
		}
		if !v.merged && !stuck && !running && !moved && !v.queued && !v.inflight {
			continue
		}
		if cached {
			v.Title = cmp.Or(p.title(n), v.Title)
		}
		v.Title = cmp.Or(v.Title, "(title not cached)")
		v.PR = cmp.Or(v.PR, v.remotePR)
		v.PRURL = link(p.prBase, v.PR)
		tier, labelled := priority[n]
		if !labelled {
			tier = 3
		} else if tier >= 0 {
			v.Priority = "p" + strconv.Itoa(tier)
		}
		if !labelled || tier >= 0 && tier < 3 {
			tiers[tier].Total++
			if v.merged {
				tiers[tier].Done++
			}
		}
		if v.Tokens != nil {
			addTokens(&pg.Tiles.Tokens, *v.Tokens)
			if *v.Tokens > 0 {
				pg.Spend = append(pg.Spend, v)
			}
		}
		switch {
		case v.merged:
			v.Age = p.age(v.at)
			pg.Merged = append(pg.Merged, v)
		case stuck:
			pg.Stuck = append(pg.Stuck, v)
			if len(pg.Needs) < 3 {
				row := v.need
				row.Title, row.Why = clip(row.Title, 200), clip(row.Why, 200)
				pg.Needs = append(pg.Needs, row)
			}
		case v.inflight || running || moved:
			pg.Flight = append(pg.Flight, v)
		case v.queued:
			v.Wait = "next free lane"
			if v.held {
				v.Wait = "waiting on you · pipeline:needs-owner"
			}
		}
	}
	for _, n := range col.Queued {
		if v := items[n]; v.Wait != "" && v.Position == 0 {
			v.Position = len(pg.Queued) + 1
			pg.Queued = append(pg.Queued, v)
		}
	}
	if collected {
		merged := func(n int) bool { return items[n] != nil && items[n].merged }
		col.Queued = slices.DeleteFunc(col.Queued, merged)
		col.Inflight = slices.DeleteFunc(col.Inflight, merged)
		col.PRs = slices.DeleteFunc(col.PRs, func(pr router.PR) bool { return merged(pr.Issue) })
		for _, line := range router.Where(&col) {
			if next, ok := strings.CutPrefix(line, "next: "); ok {
				pg.Next = next
			}
		}
	}
	current := true
	for _, m := range tiers {
		if m.Total > 0 {
			m.Current = current && m.Done < m.Total
			if m.Current {
				current = false
			}
			pg.Tiers = append(pg.Tiers, m)
		}
	}
	slices.SortFunc(pg.Spend, func(a, b *issue) int { return cmp.Or(cmp.Compare(*b.Tokens, *a.Tokens), cmp.Compare(a.Issue, b.Issue)) })
	pg.Spend = pg.Spend[:min(5, len(pg.Spend))]
	mergedAt := func(i *issue) time.Time {
		if i.at.IsZero() {
			return p.now
		}
		return i.at
	}
	slices.SortFunc(pg.Merged, func(a, b *issue) int {
		if order := mergedAt(b).Compare(mergedAt(a)); order != 0 {
			return order
		}
		// At equal times the reference lists issue rows before orphan PRs.
		if a.Issue == 0 && b.Issue != 0 {
			return 1
		}
		if b.Issue == 0 && a.Issue != 0 {
			return -1
		}
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.PR, b.PR))
	})
	for _, v := range pg.Merged {
		if v.Tokens != nil {
			pg.widest = max(pg.widest, *v.Tokens)
		}
	}
	pg.Tiles.Needs, pg.Tiles.Flight, pg.Tiles.Queued, pg.Tiles.Merged = len(pg.Stuck), len(pg.Flight), len(pg.Queued), len(pg.Merged)
	pg.Line = fmt.Sprintf("%d merged · %d in flight · %d stuck · %d not started", len(pg.Merged), len(pg.Flight), len(pg.Stuck), len(pg.Queued))
	return pg, nil
}
