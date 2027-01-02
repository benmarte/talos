package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/provider"
)

// A title is a courtesy: one notice waits this long for both of its titles, and
// a host that let one wait, or answered with a rate limit, is not asked again
// for titleRest.
var (
	titleWait = 5 * time.Second
	titleRest = time.Minute
)

// titleReads is shared by the copies of an engine, one per lane.
type titleReads struct{ restUntil atomic.Int64 }

func (t *titleReads) resting() bool { return time.Now().UnixNano() < t.restUntil.Load() }
func (t *titleReads) rest()         { t.restUntil.Store(time.Now().Add(titleRest).UnixNano()) }

// usableTitle refuses what is not one line of text: an empty value, an error
// body that a host sent in place of a title, control characters that end a line.
func usableTitle(title string) bool {
	return title != "" && len(title) < 65536 && utf8.ValidString(title) && !strings.HasPrefix(strings.TrimSpace(title), "{") &&
		!strings.Contains(title, `"documentation_url"`) && !strings.ContainsAny(title, "\r\n\x00")
}

// noticeTitles are the titles of the issue and the PR of a notice: the caller's,
// else the private cache's, else, for a live notice, the provider's. A title
// that cannot be had is empty, and never holds up or fails the notice.
func (e *Engine) noticeTitles(ctx context.Context, repo, issue, pr string, live bool) (string, string) {
	kinds, numbers := [2]string{"issue", "pr"}, [2]string{issue, pr}
	titles := [2]string{envValue(e.Env, "PIPELINE_ISSUE_TITLE"), envValue(e.Env, "PIPELINE_PR_TITLE")}
	var missing []int
	for i := range titles {
		titles[i] = cmp.Or(titles[i], e.noticeTitle(repo, kinds[i], numbers[i]))
		if titles[i] == "" && discordID.MatchString(numbers[i]) {
			missing = append(missing, i)
		}
	}
	if !live || len(missing) == 0 || !e.mayReadTitles(repo) {
		return titles[0], titles[1]
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, titleWait)
	defer cancel()
	type answer struct {
		index int
		title string
		err   error
	}
	// Buffered: a read that ignores its deadline is left behind, not waited for.
	answers := make(chan answer, len(missing))
	for _, i := range missing {
		go func() {
			title, err := e.fetchTitle(ctx, repo, kinds[i], numbers[i])
			answers <- answer{i, title, err}
		}()
	}
	for range missing {
		select {
		case got := <-answers:
			titles[got.index] = got.title
			if provider.ExitCode(got.err) == 7 {
				e.titles.rest()
			}
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil && parent.Err() == nil {
		e.titles.rest()
	}
	return titles[0], titles[1]
}

// onGitHub says whether a repository's page is on github.com, the one host that
// the provider asks. A checkout of another host can have a namesake there.
func onGitHub(page string) bool {
	host, _, _ := strings.Cut(strings.TrimPrefix(page, "https://"), "/")
	return strings.EqualFold(host, "github.com") || strings.EqualFold(host, "ssh.github.com")
}

// mayReadTitles keeps the live read to the operator's own run on GitHub, as the
// script did. A stage, a read-only result and a preview have only the cache.
func (e *Engine) mayReadTitles(repo string) bool {
	if e.titles == nil || e.Gate == nil || e.mergeReadOnly() || !noticeSlug.MatchString(repo) || e.titles.resting() {
		return false
	}
	switch decisionKey(e.Config, "vcs.provider") {
	case "github", "github-api":
		return true
	}
	return false
}

// fetchTitle reads one title from the repository that the notice names, and
// from no other: the provider must resolve to the same one. Its errors stay
// here, because they can quote the host.
func (e *Engine) fetchTitle(ctx context.Context, repo, kind, num string) (string, error) {
	resolved, err := e.Gate.Do(ctx, "resolve-repo", nil, nil)
	if err != nil || !strings.EqualFold(strings.TrimSpace(string(resolved)), repo) {
		return "", err
	}
	verb := "view-issue"
	if kind == "pr" {
		verb = "view-pr"
	}
	data, err := e.Gate.Do(ctx, verb, []string{num}, nil)
	if err != nil {
		return "", err
	}
	var doc struct{ Title string }
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", err
	}
	if !usableTitle(doc.Title) || (&stageLog{env: e.Env}).laneSecret(doc.Title) {
		return "", nil
	}
	if ctx.Err() == nil {
		e.keepTitle(repo, kind, num, doc.Title)
	}
	return doc.Title, nil
}

// keepTitle writes the cache file that noticeTitle reads. A directory that is
// not the user's alone is left alone, and so is the title.
func (e *Engine) keepTitle(repo, kind, num, title string) {
	path := e.titleFile(repo, kind, num)
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0700) != nil || !privateDir(filepath.Dir(dir)) || !privateDir(dir) {
		return
	}
	f, err := os.CreateTemp(dir, ".title-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(title + "\n")
	if closed := f.Close(); err == nil && closed == nil {
		_ = os.Rename(f.Name(), path)
	}
}

func (e *Engine) titleFile(repo, kind, num string) string {
	base := cmp.Or(envValue(e.Env, "XDG_RUNTIME_DIR"), filepath.Join(envValue(e.Env, "HOME"), ".cache"))
	if !filepath.IsAbs(base) || !noticeSlug.MatchString(repo) || !discordID.MatchString(num) {
		return ""
	}
	return filepath.Join(base, "talos", "meta", control.TitleKey(repo)+"."+kind+"."+num)
}

func privateDir(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0022 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}
