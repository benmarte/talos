// Package projectmap renders the local, script-free view of a checkout. It
// reads observations only; the CLI owns the optional provider refresh.
package projectmap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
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
	root, common, slug, home, config string
	provider, issueBase, prBase      string
	titles, titleKey                 string
	inRun                            bool
	cfg                              *config.Config
	now                              time.Time
}

func (p *Project) StateDir() string          { return filepath.Join(p.common, "talos") }
func (p *Project) Slug() string              { return p.slug }
func (p *Project) Root() string              { return p.root }
func (p *Project) setting(key string) string { v, _ := p.cfg.Text(key); return v }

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
		if host != "" {
			base := "https://" + host + "/" + p.slug + "/-/"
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
	if err = p.locate(remote); err != nil {
		return nil, err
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
func stamp(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t.UTC() }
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
type fleetCard struct {
	Slug, File              string
	Line, Updated, Provider string
	Run                     runCard
	Needs                   []need
	Tiles                   tiles
}
type lane struct {
	PID, Issue, PR     int
	Worktree, Role, TS string
	Start              string `json:"stage_start"`
	Number             int
	Age, URL           string
}

var laneSuffix = regexp.MustCompile(`([0-9]+)$`)

func alive(pid int) bool {
	if pid <= 0 || pid > 2147483647 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
func (p *Project) lanes() (live []lane, seen map[int]bool) {
	seen = map[int]bool{}
	dir := filepath.Join(p.StateDir(), "lanes")
	if checkDir(dir, false) != nil {
		return
	}
	files, _ := os.ReadDir(dir)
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
		l.URL = link(p.issueBase, l.Issue)
		l.Age = ""
		if at := stamp(l.Start); !at.IsZero() {
			l.Age = duration(p.now.Sub(at))
		}
		live = append(live, l)
	}
	slices.SortFunc(live, func(a, b lane) int { return strings.Compare(a.Worktree, b.Worktree) })
	for i := range live {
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
	PR, Position, Rounds                                          int
	Scale                                                         int64
	PRURL, Stage, Place, Tag, Last, Question, Age, Priority, Wait string
	Tokens                                                        *int64
	Steps                                                         []step
	Elsewhere                                                     bool
	merged, queued, inflight, held, blocked, asked                bool
	at                                                            time.Time
	rows                                                          []events.Event
}
type activity struct {
	Issue                int
	URL, At, What, Class string
}
type metric struct {
	Name        string
	Total, Done int
	Tokens      *int64
	Current     bool
}
type page struct {
	facts
	Remote                                  bool
	Nonce                                   string
	Slug, Profile, When, Status, Next, AsOf string
	Projects                                []fleetCard
	Stuck, Flight, Queued, Merged, Spend    []*issue
	Lanes                                   []lane
	Feed                                    []activity
	RunStarted                              bool
	Tiers, Stages, Days, Pipeline           []metric
	Passed, Failed                          int
	Quality                                 string
	Scores                                  map[string]map[string]*scoreGroup
}

// The quality file may contain paths and free text. Only a report for this
// exact project contributes counts, never its raw contents.
func (p *Project) quality() string {
	dir := filepath.Join(p.StateDir(), "quality")
	if checkDir(dir, false) != nil {
		return ""
	}
	data, err := readOwned(filepath.Join(dir, "latest.json"), 64<<10)
	if err != nil {
		return ""
	}
	var q struct {
		Version        int
		Repo           string
		End            string `json:"period_end"`
		Merged, Scores *int32
		Judging        struct{ Recorded, Skipped, Failed int32 }
	}
	if json.Unmarshal(data, &q) != nil || q.Version != 1 || q.Repo != p.slug || q.Merged == nil || q.Scores == nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339, q.End)
	if err != nil || *q.Merged < 0 || *q.Scores < 0 || q.Judging.Recorded < 0 || q.Judging.Skipped < 0 || q.Judging.Failed < 0 {
		return ""
	}
	return fmt.Sprintf("Latest report · window ending %s · %d merged · %d scores · judging: %d recorded, %d skipped, %d failed", at.Format(time.DateOnly), *q.Merged, *q.Scores, q.Judging.Recorded, q.Judging.Skipped, q.Judging.Failed)
}

type scoreGroup struct {
	sum   float64
	count int
}

func (s *scoreGroup) Average() string { return fmt.Sprintf("%.2f", s.sum/float64(s.count)) }

func (pg *page) score(e events.Event) {
	n, ok := e.Amount("score")
	if !ok || n > 1 {
		return
	}
	if pg.Scores == nil {
		pg.Scores = map[string]map[string]*scoreGroup{"stage": {}, "profile": {}, "model": {}}
	}
	for group, name := range map[string]string{"stage": cmp.Or(text(e, "stage"), "several stages"), "profile": cmp.Or(text(e, "stage_profile"), "none"), "model": cmp.Or(text(e, "model"), "unknown")} {
		m := pg.Scores[group]
		s := m[name]
		if s == nil {
			s = &scoreGroup{}
			m[name] = s
		}
		s.sum += n
		s.count++
	}
}

func (pg *page) pipeline(cfg *config.Config) {
	policy, err := router.PolicyFromLookup(cfg.Get)
	if err != nil {
		return
	}
	places := map[string]int{}
	for _, rows := range [][]*issue{pg.Flight, pg.Stuck} {
		for _, v := range rows {
			place := v.Place
			switch place {
			case "ready", "ci", "human-merge":
				place = "merge"
			}
			if place != "" {
				places[place]++
			}
		}
	}
	for _, name := range policy.Stages {
		if policy.Enabled[name] {
			pg.Pipeline = append(pg.Pipeline, metric{Name: name, Total: places[name]})
		}
	}
	pg.Pipeline = append(pg.Pipeline, metric{Name: "merge", Total: places["merge"]})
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
func text(e events.Event, k string) string { s, _ := e.Text(k); return s }
func number(e events.Event, k string) int  { n, _ := e.Int(k); return int(n) }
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
				failed = ""
				stuck = true
			}
		case kind == "merged" || kind == "issue-closed":
			stuck = false
		case blocked(e):
			stuck, hard, failed, by = true, true, role, role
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
	var lastAt, blockAt time.Time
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
		}
		if kind == "blocked" || blocked(e) || failing(verdict) {
			v.Why = cmp.Or(line, verdict)
		}
		if kind == "blocked" || blocked(e) {
			blockRole, blockAt = role, at
		}
		isCI := text(e, "reason") == "ci" || text(e, "reason") == "ci-pending"
		if (kind == "stage_start" || kind == role && kind != "orchestrator" || kind == "run_end" && isCI) && at.After(ciAt) {
			ci, ciAt = isCI, at
		}
		switch {
		case kind == "stage_start":
			lastStart, ended, stopped = i, false, false
			if stage := text(e, "stage"); stage != "" {
				open[stage] = i
			}
		case kind == "stage_complete":
			if lastStart >= 0 && text(v.rows[lastStart], "stage") == role {
				ended = true
			}
		case kind == "blocked":
			stopped = true
		case kind == role && role != "orchestrator":
			v.Place = role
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
	if live != nil {
		active = live.Role
		v.Tag = active + " · running " + live.Age
		running = true
	}
	if lastStart >= 0 && !ended && live == nil {
		e := v.rows[lastStart]
		stage := text(e, "stage")
		at, ok := e.Time()
		if idx, exists := open[stage]; exists && idx == lastStart && !seen {
			limit := p.timeout(stage)
			switch {
			case ok && limit > 0 && int64(p.now.Sub(at).Seconds()) > limit:
				v.Tag = stage + " · stalled since " + at.Format(time.DateOnly) + " · data may be stale — run `talos map --refresh`"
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
			if t, ok := v.rows[newest].Time(); ok {
				v.Tag += " · running " + duration(p.now.Sub(t))
			}
		}
	}
	if v.Stage != "" && v.Stage != "blocked" && v.Stage != "unverified" {
		v.Place = v.Stage
	}
	if blockRole != "" && v.blocked {
		v.Place = blockRole
	}
	if running {
		v.Place = active
	}
	if strings.HasPrefix(v.Tag, "qa · ") {
		v.Tag = "QA" + v.Tag[2:]
	}
	if ci && !running && p.now.Sub(ciAt) <= 6*time.Hour {
		v.Tag = "waiting for CI"
	}
	if active == "developer" && qa && len(failed) == 0 {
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
		if at.Format(time.DateOnly) == p.now.Format(time.DateOnly) {
			a.At = at.Format("15:04")
		}
		switch {
		case e.Kind() == "merged":
			a.What = "merged"
			if pr := number(e, "pr"); pr > 0 {
				a.What += fmt.Sprintf(" PR #%d", pr)
			}
		case e.Kind() == "blocked":
			a.Class = "failed"
			a.What = "blocked: " + clip(text(e, "summary"), 160)
		case e.Kind() == e.Role() && v != "":
			a.What = e.Role() + " " + v
			if pass(v) {
				a.Class = "done"
			} else if failing(v) {
				a.Class = "failed"
			}
		default:
			continue
		}
		out = append(out, a)
	}
	return out
}

func (p *Project) build(ctx context.Context, explicit bool) (*page, error) {
	if err := checkDir(p.StateDir(), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	snap, err := snapshotRead(filepath.Join(p.StateDir(), "state.json"))
	if err != nil {
		return nil, err
	}
	var col router.State
	var run Run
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
	pg := &page{Slug: p.slug, Profile: p.setting("agents.profile"), When: display(p.now), RunStarted: run.Started != ""}
	pg.Updated, pg.Provider, pg.Needs = iso(p.now), p.provider, []need{}
	if !read.IsZero() {
		t := iso(read)
		pg.StateRead = &t
		pg.AsOf = display(read) + " (" + p.age(read) + ")"
	}
	var rows []events.Event
	path := p.setting("events.path")
	if path != "" && (explicit || !filepath.IsAbs(path)) {
		if file, err := events.ResolvePath(p.common, path); err == nil {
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
	pg.Quality = p.quality()
	live, seen := p.lanes()
	pg.Lanes = live
	lanesByIssue := map[int]*lane{}
	pg.Run.Lanes = len(live)
	pg.Run.Going = len(live) > 0
	for i := range live {
		l := &live[i]
		lanesByIssue[l.Issue] = l
		if pg.Run.Issue == 0 || stamp(l.Start).After(stamp(pg.Run.Since)) {
			pg.Run.Issue, pg.Run.Role, pg.Run.Since = l.Issue, l.Role, l.Start
		}
	}
	if len(seen) == 0 {
		pg.Run.Going = run.Active && (run.PID == 0 || alive(run.PID)) && (updated == "" || p.now.Sub(stamp(updated)) <= 6*time.Hour)
	}
	switch {
	case pg.Run.Going:
		pg.Status = "Run going"
		if len(live) > 1 {
			pg.Status += fmt.Sprintf(" · %d lanes", len(live))
		}
		if at := stamp(run.Started); !at.IsZero() {
			pg.Status += " · started " + duration(p.now.Sub(at)) + " ago"
		}
	case run.End != "":
		line := run.End
		if strings.HasPrefix(line, "stop ") {
			words := strings.Fields(line)
			for _, w := range words {
				if strings.HasPrefix(w, "reason=") {
					line = "stop " + w
					break
				}
			}
		}
		pg.Status = "Idle · last run ended: " + clip(line, 300)
	case run.Active:
		pg.Status = "Idle · last run ended (no end line: it stopped without one)"
	default:
		pg.Status = "Idle · no run recorded"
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
	for i := range 7 {
		pg.Days = append(pg.Days, metric{Name: start.AddDate(0, 0, i).Format("Jan 2")})
	}
	var runEnd time.Time
	localPRs := map[int]bool{}
	stages := map[string]*metric{}
	for _, e := range rows {
		at, _ := e.Time()
		if e.Kind() == "run_end" && at.After(runEnd) {
			runEnd = at
		}
		if e.Kind() == "scorer" {
			pg.score(e)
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
		if role := e.Role(); role != "" && role != "orchestrator" && !at.Before(start) {
			m := stages[role]
			if m == nil {
				m = &metric{Name: role}
				stages[role] = m
			}
			if t, ok := e.Int("tokens"); ok && t >= 0 {
				addTokens(&m.Tokens, t)
			}
			if role == e.Kind() {
				if pass(text(e, "verdict")) {
					m.Total++
					m.Done++
					pg.Passed++
				} else if failing(text(e, "verdict")) {
					m.Total++
					pg.Failed++
				}
			}
		}
	}
	for _, role := range slices.Sorted(maps.Keys(stages)) {
		pg.Stages = append(pg.Stages, *stages[role])
	}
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
		if at.After(v.at) {
			v.merged, v.Elsewhere, v.PR, v.at, v.Title = true, true, m.Number, at, m.Title
		}
	}
	for _, v := range orphans {
		v.PRURL = link(p.prBase, v.PR)
		v.Age = p.age(v.at)
		v.Title = cmp.Or(v.Title, "(no title)")
		pg.Merged = append(pg.Merged, v)
	}
	prIssues := map[int]int{}
	for _, pr := range col.PRs {
		if pr.Issue > 0 {
			v := get(pr.Issue)
			v.PR, v.Stage, v.inflight = pr.N, pr.Stage, true
			prIssues[pr.N] = pr.Issue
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
		v.PRURL = link(p.prBase, v.PR)
		tier := 3
		if t, ok := priority[n]; ok && t >= 0 && t < 3 {
			tier = t
			v.Priority = tiers[t].Name
		}
		tiers[tier].Total++
		if v.Tokens != nil {
			addTokens(&pg.Tiles.Tokens, *v.Tokens)
			if *v.Tokens > 0 {
				pg.Spend = append(pg.Spend, v)
			}
		}
		switch {
		case v.merged:
			tiers[tier].Done++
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
	for _, v := range pg.Merged {
		if !v.at.Before(start) && !v.at.After(p.now) {
			pg.Days[int(v.at.Sub(start)/(24*time.Hour))].Total++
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
	slices.SortFunc(pg.Merged, func(a, b *issue) int {
		return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.PR, b.PR))
	})
	pg.pipeline(p.cfg)
	var widest int64 = 1
	for _, v := range pg.Merged {
		if v.Tokens != nil {
			widest = max(widest, *v.Tokens)
		}
	}
	for _, v := range pg.Merged {
		v.Scale = widest
	}
	for _, v := range pg.Spend {
		v.Scale = *pg.Spend[0].Tokens
	}
	pg.Tiles.Needs, pg.Tiles.Flight, pg.Tiles.Queued, pg.Tiles.Merged = len(pg.Stuck), len(pg.Flight), len(pg.Queued), len(pg.Merged)
	pg.Line = fmt.Sprintf("%d merged · %d in flight · %d stuck · %d not started", len(pg.Merged), len(pg.Flight), len(pg.Stuck), len(pg.Queued))
	return pg, nil
}

const head = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`
const savedPolicy = `<meta http-equiv="refresh" content="30"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">`
const mapStyle = `<style>
:root{color-scheme:light;--bg:#f4f6fa;--panel:#fff;--fg:#142237;--sub:#53647c;--border:#dbe1ea;--link:#1455bc;--ok:#087255;--error:#b42338;--amber:#96510d}
@media(prefers-color-scheme:dark){:root:not([data-theme="light"]){color-scheme:dark;--bg:#0c121b;--panel:#151e2b;--fg:#e5eafa;--sub:#a4b2ca;--border:#303d52;--link:#94baff;--ok:#58d6ab;--error:#ff8d94;--amber:#ffbb64}}
:root[data-theme="dark"],:root:has(#ui-dark:target){color-scheme:dark;--bg:#0c121b;--panel:#151e2b;--fg:#e5eafa;--sub:#a4b2ca;--border:#303d52;--link:#94baff;--ok:#58d6ab;--error:#ff8d94;--amber:#ffbb64}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.55 system-ui,sans-serif;overflow-wrap:anywhere;font-variant-numeric:tabular-nums}
.wrap{max-width:1400px;margin:auto;padding:clamp(12px,3vw,36px)}header,nav,.between,.kpis{display:flex;align-items:center;gap:12px;flex-wrap:wrap}header{margin-bottom:20px}h1,h2,p{margin:0}h1{font-size:1.4rem}h2{font-size:1.05rem;margin-bottom:10px}a,.running{color:var(--link)}a{text-underline-offset:3px}summary{cursor:pointer}small,.sub,time,.key{color:var(--sub);font-size:.86rem}.between{justify-content:space-between}
section,.kpi,.next{background:var(--panel);border:1px solid var(--border);border-radius:12px;padding:16px;margin-bottom:14px;min-width:0}.kpi{flex:1 1 124px;align-self:stretch;text-decoration:none;color:inherit;margin:0}.kpi b,.kpi span{display:block}.kpi b{font-size:1.65rem}.kpi span{font-size:.83rem;color:var(--sub)}.kpis{margin-bottom:14px}
.grid,.deck{display:grid;gap:14px;grid-template-columns:minmax(0,2fr) minmax(0,1fr)}.deck{grid-template-columns:repeat(auto-fit,minmax(min(100%,260px),1fr));gap:0 14px}main,aside{min-width:0}.row{padding:14px 0;border-top:1px solid var(--border)}.t{font-weight:600}.why,.ask,.do{margin-top:6px}.ask{white-space:pre-wrap}.done{color:var(--ok)}.failed,.alert{color:var(--error)}.redone{color:var(--amber)}
.steps{list-style:none;display:flex;gap:5px;padding:0;margin:12px 0 0;color:var(--sub)}.steps li{flex:1;min-width:0;border-top:5px solid currentColor;font-size:clamp(.62rem,1.5vw,.78rem)}.running{font-weight:700}.key{margin-bottom:12px}table{border-collapse:collapse;width:100%;font-size:.9rem}td,th{padding:8px 5px;border-top:1px solid var(--border);text-align:left}td:not(.long){white-space:nowrap}.long{width:100%;overflow-wrap:anywhere}.scroll{overflow:auto}progress{display:block;max-width:100%;width:100%;accent-color:var(--ok)}.feed{list-style:none;padding:0;margin:0}.feed li{padding:6px 0}.pill{padding:4px 10px;border-radius:20px;background:var(--panel);border:1px solid var(--border)}@media(max-width:980px){.grid{grid-template-columns:minmax(0,1fr)}}@media(max-width:580px){.hide-sm{display:none}section{padding:10px}.steps{gap:3px}.grid{gap:0}td,th{padding:6px 3px}.kpi{padding:10px}}
</style>`
const foot = `</div></body></html>`
const partials = `
{{define "issue"}}{{if .URL}}<a href="{{.URL}}" target="_blank" rel="noopener noreferrer">#{{.Issue}}</a>{{else}}#{{.Issue}}{{end}}{{end}}
{{define "pr"}}{{if .PR}}{{if .PRURL}}<a href="{{.PRURL}}" target="_blank" rel="noopener noreferrer">#{{.PR}}</a>{{else}}#{{.PR}}{{end}}{{else}}—{{end}}{{end}}
{{define "label"}}<div class="t">{{template "issue" .}} {{.Title}}</div>{{end}}
{{define "sub"}}{{if .PR}} · PR {{template "pr" .}}{{if .Stage}} · stage {{.Stage}}{{end}}{{end}} · {{if .Tokens}}{{tokens .Tokens}} tokens{{else}}tokens —{{end}}{{end}}
{{define "steps"}}<ol class="steps">{{range .Steps}}<li class="{{.Status}}" title="{{.Name}} · {{.Status}}">{{.Name}}</li>{{end}}</ol>{{end}}
{{define "merged"}}<tr><td>{{if .Issue}}{{template "issue" .}}{{else}}—{{end}}</td><td class="long">{{.Title}}</td><td>{{template "pr" .}}</td><td class="hide-sm">{{.Age}}</td><td>{{if .Elsewhere}}merged elsewhere{{else}}{{tokens .Tokens}}{{if .Tokens}} <meter min="0" max="{{.Scale}}" value="{{.Tokens}}"></meter>{{end}}{{end}}</td></tr>{{end}}
{{define "feed"}}<li><time>{{.At}}</time> {{template "issue" .}} <span class="{{.Class}}">{{.What}}</span></li>{{end}}`

// Only files opened from disk self-reload. The live, nonce-bound page updates
// from the same authenticated route; its header and scroll position survive.
const liveHead = head + `{{if not .Nonce}}` + savedPolicy + `{{end}}` + mapStyle

var mapTemplate = template.Must(template.New("map").Funcs(template.FuncMap{"tokens": tokens}).Parse(liveHead + `
<title>Talos map: {{.Slug}}</title></head><body id="ui-dark"><div class="wrap">
<header><b>Talos</b><details><summary>Switch project</summary><nav><a href="/">All projects</a>{{range .Projects}}<a href="/maps/{{.Slug}}">{{.Slug}}</a>{{end}}{{if not .Remote}}<a href="/settings#/global">Global</a>{{end}}</nav></details>
<h1>{{.Slug}}</h1><span class="pill{{if .Run.Going}} running{{end}}">{{.Status}}</span>
<nav><a href="/maps/{{.Slug}}">Dashboard</a>{{if not .Remote}}<a href="/settings#/project/{{.Slug}}">Settings</a>{{end}}</nav>
{{if .Profile}}<small>Profile: {{.Profile}}</small>{{end}}<small id="freshness">updated {{.When}} · {{if .Nonce}}live{{else}}reloads every 30 s{{end}}</small></header>
<div id="facts">
<div class="kpis"><a class="kpi{{if .Tiles.Needs}} alert{{end}}" href="#needs"><b>{{.Tiles.Needs}}</b><span>needs you</span></a>
<a class="kpi" href="#flight"><b>{{.Tiles.Flight}}</b><span>in flight</span></a>
<a class="kpi" href="#queue"><b>{{.Tiles.Queued}}</b><span>queued</span></a>
<div class="kpi"><b>{{.Tiles.Merged}}</b><span>merged · 7 days</span></div>
<div class="kpi"><b>{{tokens .Tiles.Tokens}}</b><span>tokens · 7 days{{if not .Tiles.Tokens}} · not recorded{{end}}</span></div></div>
{{if .Next}}<div class="next"><b>Next step</b> · {{.Next}} {{if .AsOf}}<small>(queue as of {{.AsOf}})</small>{{end}}</div>{{else}}<section>No run state yet: the queue, the next step and the owner questions appear after a run. This page shows what the events log knows.</section>{{end}}
{{if .Pipeline}}<section><h2>Pipeline</h2><div class="between">{{range .Pipeline}}<span class="pill{{if .Total}} running{{end}}">{{.Name}} · {{.Total}}</span>{{end}}</div></section>{{end}}
<div class="deck"><section><h2>Throughput · 7 days</h2>{{range .Days}}<div class="between"><span>{{.Name}}</span><b>{{.Total}} merged</b></div>{{end}}</section>
{{if .Stages}}<section><h2>Tokens by stage · 7 days</h2>{{range .Stages}}<div class="between"><span>{{.Name}}</span><b>{{tokens .Tokens}}</b></div>{{end}}</section>
<section><h2>Gate verdicts · 7 days</h2><p><b class="done">{{.Passed}} passed</b> · <b class="failed">{{.Failed}} failed</b></p>{{range .Stages}}{{if .Total}}<div class="between"><span>{{.Name}}</span><span>{{.Done}} passes / {{.Total}} results</span></div>{{end}}{{end}}</section>{{end}}
<section><h2>Quality</h2>{{if .Quality}}<p>{{.Quality}}</p>{{end}}{{range $group,$rows:=.Scores}}<details><summary>Average score by {{$group}}</summary>{{range $name,$score:=$rows}}<div class="between"><span>{{$name}}</span><b>{{$score.Average}}</b></div>{{end}}</details>{{else}}<small>No scores yet</small>{{end}}</section></div>
<div class="grid"><main>
{{if .Stuck}}<section class="needs" id="needs"><h2>Needs you <span>{{len .Stuck}}</span></h2>{{range .Stuck}}<div class="row">{{template "label" .}}
<div class="sub"><b class="failed">{{.Kind}}{{if .Age}} · {{.Age}}{{end}}</b>{{template "sub" .}}</div>
{{if .Question}}<div class="ask"><b>Question:</b> {{.Question}}</div>{{else}}<div class="why">{{.Why}}</div>{{end}}
<div class="do">To continue: {{if and .URL (or .Question (eq .Kind "epic · split proposed"))}}<a href="{{.URL}}" target="_blank" rel="noopener noreferrer">{{.Next}}</a>{{else}}{{.Next}}{{end}}</div>{{template "steps" .}}</div>{{end}}</section>{{end}}
<section id="flight"><h2>In flight <span>{{len .Flight}}</span></h2><div class="key"><span class="done">done</span> · <b class="running">running now</b> · <span class="failed">failed</span> · <span class="redone">redone after a failure</span> · not reached</div>
{{range .Flight}}<div class="row">{{template "label" .}}<div class="sub"><b>{{.Tag}}</b>{{if .Rounds}} · fix round {{.Rounds}}{{end}}{{template "sub" .}}</div>{{if .Last}}<div class="why">Last: {{.Last}}</div>{{end}}{{template "steps" .}}</div>{{else}}<p>nothing in flight</p>{{end}}</section>
{{if .Queued}}<section id="queue"><h2>Queued <span>{{len .Queued}}</span></h2><div class="scroll"><table><tr><th>#</th><th>issue</th><th>title</th><th>priority</th><th class="hide-sm">why it waits</th></tr>
{{range .Queued}}<tr><td>{{.Position}}</td><td>{{template "issue" .}}</td><td class="long">{{.Title}}</td><td>{{if .Priority}}{{.Priority}}{{else}}—{{end}}</td><td class="long hide-sm">{{.Wait}}</td></tr>{{end}}</table></div></section>{{end}}
{{if .Merged}}<section><h2>Merged · last 7 days <span>{{len .Merged}}</span></h2><div class="scroll"><table><tr><th>issue</th><th>title</th><th>PR</th><th class="hide-sm">merged</th><th>tokens</th></tr>
{{range $i,$row:=.Merged}}{{if lt $i 8}}{{template "merged" .}}{{end}}{{end}}</table></div>{{if gt (len .Merged) 8}}<details><summary>Show earlier</summary><div class="scroll"><table>{{range (slice .Merged 8)}}{{template "merged" .}}{{end}}</table></div></details>{{end}}</section>{{end}}
</main><aside>
{{if .Lanes}}<section id="lanes"><h2>Lanes <span>{{len .Lanes}}</span></h2>{{range .Lanes}}<div class="between"><span>lane {{.Number}} · {{template "issue" .}}</span><small>{{.Role}} · {{.Age}}</small></div>{{end}}</section>{{end}}
{{if .Feed}}<section><h2>Activity · {{if .RunStarted}}this run{{else}}latest{{end}}</h2><ul class="feed">{{range $i,$a:=.Feed}}{{if lt $i 7}}{{template "feed" .}}{{end}}{{end}}</ul>
{{if gt (len .Feed) 7}}<details><summary>Show earlier</summary><ul class="feed">{{range (slice .Feed 7)}}{{template "feed" .}}{{end}}</ul></details>{{end}}</section>{{end}}
{{if .Tiers}}<section><h2>Priority track</h2>{{range .Tiers}}<div class="between"><b>{{.Name}}{{if .Current}} · you are here{{end}}</b><small>{{.Done}} of {{.Total}} merged</small></div><progress max="{{.Total}}" value="{{.Done}}"></progress>{{end}}</section>{{end}}
{{if .Spend}}<section><h2>Top spend · 7 days</h2>{{range .Spend}}<div class="between">{{template "issue" .}}<meter min="0" max="{{.Scale}}" value="{{.Tokens}}"></meter><b>{{tokens .Tokens}}</b></div>{{end}}<div class="between">total <b>{{tokens .Tiles.Tokens}}</b></div></section>{{end}}
</aside></div></div>
{{if .Nonce}}<script nonce="{{.Nonce}}">
(function () {
  const remote = {{.Remote}};
  const status = document.getElementById('freshness');
  let busy = false, timer, pending = false;
  function schedule() {
    if (!timer) timer = setTimeout(update, 450);
  }
  async function update() {
    clearTimeout(timer); timer = null;
    if (document.hidden) return;
    if (busy) { pending = true; return; }
    busy = true;
    try {
      const res = await fetch(location.pathname, {cache:'no-store',redirect:'error',signal:AbortSignal.timeout(10000)});
      if (!res.ok || res.headers.get('X-Talos-Live-Map') !== '1') throw new Error();
      const doc = new DOMParser().parseFromString(await res.text(), 'text/html');
      const current = document.getElementById('facts'), next = doc.getElementById('facts');
      if (!next || !doc.getElementById('freshness')) throw new Error();
      if (current.contains(document.activeElement) || !getSelection().isCollapsed || current.querySelector('details[open], :active')) return;
      if (!current.isEqualNode(next)) current.replaceWith(next);
      document.querySelector('header .pill').replaceWith(doc.querySelector('header .pill'));
      status.textContent = doc.getElementById('freshness').textContent;
    } catch (_) { status.textContent = 'Updates paused · retrying'; }
    finally { busy = false; if (pending) { pending = false; schedule(); } }
  }
  if (!remote) {
    const events = new EventSource('/api/events/' + location.pathname.slice('/maps/'.length));
    events.addEventListener('stage', schedule);
    events.addEventListener('reset', schedule);
    window.addEventListener('pagehide', () => events.close(), {once:true});
  }
  document.addEventListener('visibilitychange', schedule);
  setInterval(update, remote ? 5000 : 15000);
})();
</script>{{end}}` + foot + partials))

var fleetTemplate = template.Must(template.New("fleet").Parse(head + savedPolicy + mapStyle + `
<title>Talos projects</title></head><body id="ui-dark"><div class="wrap"><header><b>Talos</b><h1>All projects</h1><small>Fleet view · reloads every 30 s</small></header><div class="deck">
{{range .}}<section><small>{{.Provider}} · {{if .Run.Going}}Run going · {{.Run.Lanes}} lanes{{else}}Idle{{end}}</small><h2>{{if .File}}<a href="{{.File}}">{{.Slug}}</a>{{else}}{{.Slug}}{{end}}</h2><p>{{.Line}}</p>
{{range .Needs}}<div class="row"><b class="failed">{{.Kind}}</b> · #{{.Issue}} {{.Title}}<p>{{.Why}}</p><small>To continue: {{.Next}}</small></div>{{end}}<small>{{.Updated}}</small></section>{{else}}<p>No registered projects.</p>{{end}}</div>` + foot))
