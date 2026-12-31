package events

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// UsageSources names only operator-selected inputs. Repository destinations
// come from the map registry and explicit --repo entries, never a transcript.
type UsageSources struct {
	Transcripts, Sessions, Projects, Repos []string
	Since                                  string
	DryRun                                 bool
}

var (
	agentFile  = regexp.MustCompile(`^agent-([A-Za-z0-9_-]+)\.jsonl$`)
	usageSlug  = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`)
	briefRole  = regexp.MustCompile(`(?i)^\s*You are the\s+([a-z]+)`)
	briefIssue = regexp.MustCompile(`(?i)\(#([0-9]{1,9})\)|\b(?:issue|closes)\s+#([0-9]{1,9})`)
	briefRef   = regexp.MustCompile(`#([0-9]{1,9})`)
)

func usageTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil && t.Year() > 0 {
			return t.UTC().Truncate(time.Second)
		}
	}
	return time.Time{}
}

func (s UsageSources) Validate() error {
	if len(s.Transcripts)+len(s.Sessions)+len(s.Projects) == 0 {
		return errors.New("import-usage needs --transcript, --session-dir or --projects-dir")
	}
	if s.Since != "" && usageTime(s.Since).IsZero() {
		return errors.New("--since must be an ISO date")
	}
	for _, repo := range s.Repos {
		if !usageSlug.MatchString(repo) {
			return errors.New("--repo must be owner/name")
		}
	}
	return nil
}

// Descend only through actual directories at the two supported depths, not
// symlinks in a projects tree. Treat directory names literally, not as globs.
func usageFiles(dir string, depth int, files *[]string) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	if depth < 2 {
		sub := filepath.Join(dir, "subagents")
		if info, err := os.Lstat(sub); err == nil && info.IsDir() {
			entries, _ := os.ReadDir(sub)
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "agent-") && strings.HasSuffix(entry.Name(), ".jsonl") {
					*files = append(*files, filepath.Join(sub, entry.Name()))
				}
			}
		}
	}
	if depth > 0 {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				usageFiles(filepath.Join(dir, entry.Name()), depth-1, files)
			}
		}
	}
}

func usageObject(path string) Event {
	f, info, err := openLog(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info.Size() > MaxRowBytes {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxRowBytes+1))
	if err != nil || len(data) > MaxRowBytes {
		return nil
	}
	obj, _ := ParseRow(data)
	return obj
}

type usageRepo struct {
	slug, root, config, log string
	resolved                bool
	mention                 *regexp.Regexp
	worktrees               []string
}

func usageRegistry(home string, repos []string) map[string]*usageRepo {
	all := map[string]*usageRepo{}
	register := func(slug, root, file string) {
		if !usageSlug.MatchString(slug) || !filepath.IsAbs(root) {
			return
		}
		if real, err := filepath.EvalSymlinks(root); err == nil {
			root = real
		}
		if file != "" {
			if info, err := os.Lstat(file); !filepath.IsAbs(file) || err != nil || !info.Mode().IsRegular() {
				file = ""
			}
		}
		all[slug] = &usageRepo{slug: slug, root: root, config: file, mention: regexp.MustCompile(`(?:^|[^A-Za-z0-9._-])` + regexp.QuoteMeta(slug) + `(?:$|[^A-Za-z0-9._-]|\.(?:$|[^A-Za-z0-9]))`)}
	}
	if filepath.IsAbs(home) {
		for slug, value := range usageObject(filepath.Join(home, "maps", "index.json")) {
			entry, _ := value.(map[string]any)
			root, _ := entry["root"].(string)
			file, _ := entry["config"].(string)
			register(slug, root, file)
		}
	}
	if len(repos) != 0 {
		dir, _ := os.Getwd()
		for filepath.IsAbs(dir) {
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				for _, slug := range repos {
					if all[slug] == nil {
						register(slug, dir, "")
					}
				}
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return all
}

// Match linked worktrees from the registered repository's own records. Never
// open a file or run Git in a cwd supplied by an untrusted conversation.
func (r *usageRepo) contains(cwd string) bool {
	if within(r.root, cwd) {
		return true
	}
	if r.worktrees == nil {
		r.worktrees = []string{}
		r.loadWorktrees()
	}
	for _, root := range r.worktrees {
		if within(root, cwd) {
			return true
		}
	}
	return false
}

func (r *usageRepo) loadWorktrees() {
	common, err := CommonDir(r.root)
	if err != nil {
		return
	}
	if filepath.Base(common) == ".git" {
		r.worktrees = append(r.worktrees, filepath.Dir(common))
	}
	dir := filepath.Join(common, "worktrees")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		f, _, err := openLog(filepath.Join(dir, entry.Name(), "gitdir"))
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 8192))
		f.Close()
		dot := strings.TrimSpace(string(data))
		if err == nil && filepath.IsAbs(dot) && filepath.Base(dot) == ".git" {
			r.worktrees = append(r.worktrees, filepath.Dir(dot))
		}
	}
}

func usageOwner(repos map[string]*usageRepo, brief, cwd string) *usageRepo {
	var hit *usageRepo
	for _, repo := range repos {
		if repo.mention.MatchString(brief) {
			if hit != nil {
				return nil
			}
			hit = repo
		}
	}
	if hit == nil && filepath.IsAbs(cwd) {
		for _, repo := range repos {
			if repo.contains(cwd) {
				if hit != nil {
					return nil
				}
				hit = repo
			}
		}
	}
	return hit
}

func usageRoleName(s string) bool {
	switch s {
	case "validator", "pm", "planner", "designer", "developer", "qa", "reviewer", "security", "docs", "adversarial":
		return true
	}
	return false
}

func usageRole(meta Event, brief string) string {
	kind, _ := meta.Text("agentType")
	kind = strings.TrimPrefix(kind, "talos:")
	if usageRoleName(kind) {
		return kind
	}
	if m := briefRole.FindStringSubmatch(brief); m != nil && usageRoleName(strings.ToLower(m[1])) {
		return strings.ToLower(m[1])
	}
	return "other"
}

func usageBrief(content any) string {
	if s, ok := content.(string); ok {
		return cutRunes(s, 256<<10)
	}
	blocks, _ := content.([]any)
	var text []string
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		if s, ok := block["text"].(string); ok && block["type"] == "text" {
			text = append(text, s)
		}
	}
	return cutRunes(strings.Join(text, "\n"), 256<<10)
}

// Keep the last complete usage for a streamed message, including unknown
// fields. Sum integers exactly; finite fractional counts truncate as in as_count.
type usageFigures [4]any

func usageAdd(total **big.Int, value any) {
	n, ok := value.(json.Number)
	if !ok {
		return
	}
	var count big.Int
	if isInteger(n.String()) {
		if _, ok := count.SetString(n.String(), 10); !ok || count.Sign() < 0 {
			return
		}
	} else {
		v, ok := amount(value)
		if !ok {
			return
		}
		new(big.Float).SetFloat64(v).Int(&count)
	}
	if *total == nil {
		*total = new(big.Int)
	}
	(*total).Add(*total, &count)
}

func usageTotals(messages map[string]usageFigures) Event {
	var sums [4]*big.Int
	for _, figures := range messages {
		for i, n := range figures {
			usageAdd(&sums[i], n)
		}
	}
	row := Event{"event": "usage", "runner": "claude", "source": "transcript", "tokens": nil}
	var tokens big.Int
	for i, key := range []string{"input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens"} {
		row[key] = nil
		if sums[i] != nil {
			row[key] = json.Number(sums[i].String())
			if i != 3 {
				tokens.Add(&tokens, sums[i])
				row["tokens"] = json.Number(tokens.String())
			}
		}
	}
	return row
}

type usageRecord struct {
	path  string
	stamp os.FileInfo
	row   Event
	issue *int64
	refs  []int64
}

func (r *usageRecord) references(brief string, meta Event) {
	if m := briefIssue.FindStringSubmatch(brief); m != nil {
		n, _ := strconv.ParseInt(m[1]+m[2], 10, 64)
		r.issue = Count(n)
		return
	}
	desc, _ := meta.Text("description")
	for _, m := range briefRef.FindAllStringSubmatch(desc+"\n"+cutRunes(brief, 600), -1) {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		r.refs = append(r.refs, n)
	}
}

func unchanged(path string, before os.FileInfo) bool {
	after, err := os.Lstat(path)
	return err == nil && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func readUsage(ctx context.Context, path, id string, since time.Time) (*usageRecord, string, string) {
	f, info, err := openLog(path)
	if err != nil {
		return nil, "", ""
	}
	defer f.Close()
	var first, last time.Time
	var brief, cwd, model string
	messages := map[string]usageFigures{}
	tools := map[string]bool{}
	anonymous := 0
	var offset int64
	rows := rowReader{src: bufio.NewReaderSize(io.LimitReader(f, info.Size()), readBuffer)}
	for ctx.Err() == nil {
		line, ended, err := rows.next()
		if err == io.EOF && len(line) == 0 {
			break
		}
		if err != io.EOF && (err != nil || !ended) {
			return nil, "", ""
		}
		start := offset
		offset += int64(len(line))
		row, ok := ParseRow(line)
		if !ok {
			if !ended && !isBlank(line) {
				return nil, "", ""
			}
			continue
		}
		if ts, ok := row.Text("timestamp"); ok {
			if t := usageTime(ts); !t.IsZero() {
				if first.IsZero() || t.Before(first) {
					first = t
				}
				if t.After(last) {
					last = t
				}
			}
		}
		if cwd == "" {
			cwd, _ = row.Text("cwd")
		}
		msg, ok := row["message"].(map[string]any)
		if !ok {
			continue
		}
		if brief == "" && row["type"] == "user" && msg["role"] == "user" {
			if text := usageBrief(msg["content"]); strings.TrimSpace(text) != "" {
				brief = text
			}
		}
		if msg["role"] == "assistant" {
			if name, ok := msg["model"].(string); ok && name != "" && !strings.HasPrefix(name, "<") {
				model = name
			}
			blocks, _ := msg["content"].([]any)
			for _, block := range blocks {
				b, _ := block.(map[string]any)
				if b["type"] != "tool_use" {
					continue
				}
				if tool, _ := b["id"].(string); tool != "" {
					tools[tool] = true
				} else {
					anonymous++
				}
			}
		}
		// Only usage figures are tail-capped; the brief and duration span the file.
		if info.Size() > 64<<20 && start <= info.Size()-(64<<20) {
			continue
		}
		if u, ok := msg["usage"].(map[string]any); ok {
			key, _ := msg["id"].(string)
			if key == "" {
				key = ":" + strconv.FormatInt(start, 10)
			} else {
				key = "id:" + key
			}
			messages[key] = usageFigures{u["input_tokens"], u["output_tokens"], u["cache_creation_input_tokens"], u["cache_read_input_tokens"]}
		}
	}
	if last.IsZero() {
		first, last = info.ModTime(), info.ModTime()
	}
	if ctx.Err() != nil || offset != info.Size() || len(messages) == 0 || last.Before(since) || !unchanged(path, info) {
		return nil, "", ""
	}
	meta := usageObject(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
	row := usageTotals(messages)
	row["agent_id"], row["role"], row["model"] = id, usageRole(meta, brief), orNull(model)
	row["ts"], row["duration_s"], row["tool_uses"] = timestamp(last), last.Unix()-first.Unix(), len(tools)+anonymous
	r := &usageRecord{path: path, stamp: info, row: row}
	r.references(brief, meta)
	return r, brief, cwd
}

type usageIndex struct {
	agents map[string]bool
	issues map[int64]bool
	prs    map[int64]int64
}

func (x usageIndex) add(row Event) error {
	if row.Kind() == "usage" {
		if id, ok := row.Text("agent_id"); ok {
			x.agents[id] = true
		}
	}
	if n, ok := row.Int("issue"); ok {
		x.issues[n] = true
		if pr, ok := row.Int("pr"); ok {
			x.prs[pr] = n
		}
	}
	return nil
}

func (x usageIndex) resolve(r *usageRecord) (*int64, *int64) {
	if r.issue != nil {
		return r.issue, nil
	}
	for _, n := range r.refs {
		if x.issues[n] {
			return Count(n), nil
		}
	}
	for _, n := range r.refs {
		if issue, ok := x.prs[n]; ok {
			return Count(issue), Count(n)
		}
	}
	return nil, nil
}

type usageStats struct {
	imported, skipped, noRepo, noIssue, seen, other int
	tokens                                          *big.Int
}

func (s usageStats) String() string {
	return fmt.Sprintf("imported=%d skipped=%d (no-repo=%d no-issue=%d seen=%d not-subagent=%d) tokens=%s", s.imported, s.skipped, s.noRepo, s.noIssue, s.seen, s.other, s.tokens)
}

// Group by log so even a large backfill needs one index scan. The lock covers
// both attribution and deduplication; the files are parsed before taking it.
func (s *usageStats) apply(ctx context.Context, path string, records []*usageRecord, dry bool) {
	var f *os.File
	var err error
	if dry {
		f, _, err = openLog(path)
		if err != nil && !isMissing(err) {
			return
		}
	} else {
		if _, err := os.Lstat(path); isMissing(err) && !slices.ContainsFunc(records, func(r *usageRecord) bool { return r.issue != nil }) {
			s.noIssue += len(records)
			return
		}
		dir := filepath.Dir(path)
		if os.MkdirAll(dir, 0700) != nil || checkDir(dir) != nil {
			return
		}
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if err != nil {
			return
		}
	}
	x := usageIndex{map[string]bool{}, map[int64]bool{}, map[int64]int64{}}
	var info os.FileInfo
	var size int64
	var separator, torn bool
	if f != nil {
		defer f.Close()
		if !dry {
			info, err = f.Stat()
			if err != nil || checkLog(path, info, true) != nil {
				return
			}
			bounded, cancel := context.WithTimeout(ctx, time.Second)
			err = lock(bounded, f)
			cancel()
			if err != nil {
				return
			}
		}
		info, err = f.Stat()
		if err != nil || !unchanged(path, info) {
			return
		}
		size = info.Size()
		at := newCursor()
		tail, _, err := scanRows(io.NewSectionReader(f, 0, size), at, func(row Event) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return x.add(row)
		})
		if err != nil || !unchanged(path, info) {
			return
		}
		separator = len(tail) != 0
		torn = at.skip
		if !isBlank(tail) {
			if row, ok := ParseRow(tail); ok && !torn {
				x.add(row)
			} else {
				torn = true
			}
		}
	}
	for _, r := range records {
		if ctx.Err() != nil {
			return
		}
		id, _ := r.row.Text("agent_id")
		if x.agents[id] {
			s.seen++
			continue
		}
		if torn || !unchanged(r.path, r.stamp) {
			continue
		}
		issue, pr := x.resolve(r)
		if issue == nil {
			s.noIssue++
			continue
		}
		r.row["issue"], r.row["pr"] = figure(issue), figure(pr)
		if hasHugeInt(map[string]any(r.row)) {
			continue
		}
		data, err := r.row.Row()
		if err != nil || len(data)+1 > MaxRowBytes {
			continue
		}
		if !dry {
			if separator {
				data = append([]byte{'\n'}, data...)
				separator = false
			}
			data = append(data, '\n')
			if !unchanged(path, info) || ctx.Err() != nil || writeOnce(f, data) != nil {
				return
			}
			size += int64(len(data))
			info, err = f.Stat()
			if err != nil || info.Size() != size || !unchanged(path, info) {
				return
			}
		}
		x.add(r.row)
		s.imported++
		s.skipped--
		usageAdd(&s.tokens, r.row["tokens"])
	}
}

// Import resolves a target at most once per selected repository. An empty
// target means events are disabled or the checkout cannot safely be used.
func (s UsageSources) Import(ctx context.Context, home string, resolve func(root, file string) string) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	files := slices.Clone(s.Transcripts)
	for _, dir := range s.Sessions {
		usageFiles(dir, 0, &files)
	}
	for _, dir := range s.Projects {
		start := len(files)
		usageFiles(dir, 2, &files)
		slices.Sort(files[start:])
	}
	repos := usageRegistry(home, s.Repos)
	since := usageTime(s.Since)
	stats := usageStats{tokens: new(big.Int)}
	batches := map[string][]*usageRecord{}
	seen := map[string]bool{}
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		stats.skipped++
		match := agentFile.FindStringSubmatch(filepath.Base(path))
		if match == nil {
			stats.other++
			continue
		}
		r, brief, cwd := readUsage(ctx, path, match[1], since)
		if r == nil {
			continue
		}
		repo := usageOwner(repos, brief, cwd)
		if repo == nil {
			stats.noRepo++
			continue
		}
		if !repo.resolved {
			repo.log, repo.resolved = resolve(repo.root, repo.config), true
		}
		if !filepath.IsAbs(repo.log) {
			continue
		}
		r.row["repo"] = repo.slug
		batches[repo.log] = append(batches[repo.log], r)
	}
	for path, records := range batches {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		stats.apply(ctx, path, records, s.DryRun)
	}
	return stats.String(), ctx.Err()
}
