package engine

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/events"
)

var noticeRoles = map[string]struct{ icon, label string }{
	"validator": {"🔎", "Validator"}, "pm": {"📝", "PM"}, "developer": {"🛠", "Developer"}, "qa": {"🧪", "QA"}, "reviewer": {"👀", "Reviewer"}, "security": {"🔐", "Security"}, "docs": {"📚", "Docs"}, "documentation": {"📚", "Docs"}, "planner": {"🗺", "Planner"}, "adversarial": {"😈", "Adversarial"}, "designer": {"🎨", "Designer"},
}
var noticeIcons = map[string]string{"merged": "✅", "pr-opened": "🔀", "blocked": "🛑", "issue-closed": "🏁", "validator": "🔎", "pm": "📋", "developer": "🛠", "qa": "🧪", "reviewer": "👀", "security": "🔐", "docs": "📚", "orchestrator": "🤖", "dispatched": "🧵"}
var noticeActions = map[string]string{"pr-opened": "PR opened", "merged": "merged", "blocked": "blocked", "issue-closed": "issue closed", "dispatched": "dispatched", "info": "info", "pm": "spec posted", "docs": "docs updated", "documentation": "docs updated"}
var noticeColors = map[string]int{"merged": 0x2ecc71, "issue-closed": 0x2ecc71, "qa": 0x2ecc71, "blocked": 0xe74c3c, "security": 0xe67e22, "reviewer": 0x9b59b6}
var noticeSlug = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
var noticeHost = regexp.MustCompile(`^[A-Za-z0-9.-]+(?::[0-9]+)?$`)
var noticeCacheKey = regexp.MustCompile(`[^A-Za-z0-9_-]`)
var noticeFence = regexp.MustCompile("`{3,}")

// Only the exported fields go to notifications.cmd. Template substitution
// uses the separate documented vocabulary, never the process environment.
type noticeData struct {
	Event                            string              `json:"event"`
	Ref                              string              `json:"ref"`
	Message                          string              `json:"message"`
	Thread                           string              `json:"thread_key"`
	Fields                           []map[string]string `json:"fields"`
	Repo                             string              `json:"repo"`
	Issue                            *int                `json:"issue"`
	values                           map[string]string
	slug, primary, context, fallback string
	color                            int
	path, title, body, reply         string
	rich                             bool
}

func (n *noticeData) stateKey() string { return n.slug + ":" + n.Thread }

func noticeLink(text, url string) string {
	if url == "" {
		return text
	}
	return "[" + text + "](" + url + ")"
}

func defuseNotice(s string) string {
	if !strings.Contains(s, "```") {
		return s
	}
	return noticeFence.ReplaceAllStringFunc(s, func(run string) string { return "`" + strings.Repeat("\u200b`", len(run)-1) })
}

// noticeTitle reads a title from the fresh, private stage/collect metadata.
func (e *Engine) noticeTitle(repo, kind, num string) string {
	path := e.titleFile(repo, kind, num)
	if path == "" || !privateDir(filepath.Dir(path)) {
		return ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Sys().(*syscall.Stat_t).Nlink != 1 || time.Since(info.ModTime()) >= 6*time.Hour || info.Size() > 65536 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	title := strings.TrimRight(string(data), "\n")
	if err != nil || !usableTitle(title) {
		return ""
	}
	return title
}

// noticeOrigin splits a remote URL. The host never carries the URL's user, and
// a path or a file URL names no repository on a host.
func noticeOrigin(remote string) (host, path string) {
	remote = strings.TrimSuffix(strings.TrimSuffix(remote, ".git"), "/")
	if scheme, rest, ok := strings.Cut(remote, "://"); ok {
		host, path, _ = strings.Cut(rest, "/")
		host = host[strings.LastIndexByte(host, '@')+1:]
		if scheme != "https" && scheme != "http" {
			host, _, _ = strings.Cut(host, ":") // a transport port is no web port
		}
		return host, path
	}
	user, path, ok := strings.Cut(remote, ":")
	if at := strings.LastIndexByte(user, '@'); ok && at >= 0 {
		return user[at+1:], path
	}
	return "", ""
}

// lastTwo is the owner and name of a repository path of any depth.
func lastTwo(path string) string {
	parts := slices.DeleteFunc(strings.Split(path, "/"), func(s string) bool { return s == "" })
	return strings.Join(parts[max(0, len(parts)-2):], "/")
}

// noticeRepo names the repository: as shown, as the key of its threads, and its
// page. The checkout's remote comes first for the first two, so threads that
// v0.29.0 started go on. name is what a page and the title cache go by.
func (e *Engine) noticeRepo(ctx context.Context) (repo, slug, name, page string) {
	raw, _ := NewRepository(e.Dir, e.Env).git(ctx, "remote", "get-url", "origin")
	remote := strings.TrimSuffix(string(raw), "\n")
	host, path := noticeOrigin(remote)
	configured := cmp.Or(decisionKey(e.Config, "vcs.repo"), decisionKey(e.Config, "repo"))
	repo = cmp.Or(envValue(e.Env, "PIPELINE_REPO"), path, configured)
	slug = lastTwo(cmp.Or(path, strings.TrimSuffix(remote, ".git"), repo))
	slug = cmp.Or(strings.ReplaceAll(slug, "/", "-"), "default")
	if name = configured; noticeSlug.MatchString(name) {
		host = cmp.Or(host, envValue(e.Env, "GH_HOST"), "github.com")
	} else if name = lastTwo(path); !noticeSlug.MatchString(name) {
		return repo, slug, "", ""
	} else if name != path {
		return repo, slug, name, "" // the page of a nested group needs the whole path
	}
	if noticeHost.MatchString(host) {
		page = "https://" + host + "/" + name
	}
	return repo, slug, name, page
}

// noticeText is the message, cut to what one sink call may carry.
func (e *Engine) noticeText(v bookkeeping.Notice) string {
	msg := v.Text
	if v.Body != nil {
		msg = strings.TrimRight(string(v.Body), "\n")
	}
	if len(msg) > 16384 {
		decisionWarning(e.Warn, fmt.Sprintf("pipeline-notify: message was %d bytes; truncated to at most 16384 bytes", len(msg)))
		cut := 16384
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + fmt.Sprintf("\n[message truncated to %d bytes]", cut)
	}
	return msg
}

// noticeData gathers what the templates may name. Only a live message, one that
// a sink is about to get, may ask the provider for a title.
func (e *Engine) noticeData(ctx context.Context, v bookkeeping.Notice, thread string, live bool) noticeData {
	event, ref, msg := v.Name, v.Ref, v.Text
	repo, slug, name, page := e.noticeRepo(ctx)
	n := noticeData{Event: event, Ref: ref, Thread: thread, Repo: repo, slug: slug, color: cmp.Or(noticeColors[event], 0x3498db)}
	n.context = slug + " · " + event
	if ref != "" {
		n.context += " · " + ref
	}
	num := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, cmp.Or(ref, thread))
	if issue, err := strconv.Atoi(num); err == nil {
		n.Issue = &issue
	}
	pr := envValue(e.Env, "PIPELINE_PR")
	if pr == "" {
		if m := noticePR.FindStringSubmatch(msg); m != nil {
			pr = m[1]
		}
	}
	if !discordID.MatchString(pr) {
		pr = ""
	}
	title, prTitle := e.noticeTitles(ctx, name, num, pr, live && onGitHub(page))
	base := strings.TrimSuffix(envValue(e.Env, "PIPELINE_REPO_URL"), "/")
	if base == "" {
		base = page
	}
	var issueURL, prURL string
	if num != "" && base != "" {
		issueURL = base + "/issues/" + num
	}
	if pr != "" && base != "" {
		prURL = base + "/pull/" + pr
	}
	n.primary = cmp.Or(issueURL, prURL)
	if event == "merged" || event == "pr-opened" {
		n.primary = cmp.Or(prURL, issueURL)
	}
	field := func(label, text, url string) {
		n.Fields = append(n.Fields, map[string]string{"label": label, "text": text, "url": url})
	}
	if pr != "" {
		field("PR", "#"+pr, prURL)
	}
	if num != "" {
		field("Issue", "#"+num, issueURL)
	}
	field("Stage", event, "")
	field("Repo", cmp.Or(repo, slug), "")
	refTitle := cmp.Or(ref, "#"+num)
	prRef := refTitle
	if title != "" {
		refTitle += " " + title
	}
	if pr != "" {
		prRef = "PR #" + pr
		if prTitle != "" {
			prRef += ": " + prTitle
		}
	}
	role := event
	switch event {
	case "pm":
		role = "project-manager"
	case "security":
		role = "security-analyst"
	case "docs":
		role = "documentation"
	}
	speaker := noticeRoles[event]
	if speaker.label == "" {
		speaker.icon, speaker.label = "🤖", "Talos"
	}
	action := cmp.Or(noticeActions[event], "update")
	verdict, summary := "", noticeTrim(msg)
	if m := noticeVerdict.FindStringSubmatch(msg); m != nil {
		verdict, summary = strings.ToUpper(m[1]), noticeTrim(m[2])
	}
	if !strings.Contains(summary, "\n") && strings.Count(summary, "; ") >= 2 && utf8.RuneCountInString(summary) > 160 {
		lead, rest, _ := strings.Cut(summary, "; ")
		summary = lead + "\n\n- " + strings.ReplaceAll(rest, "; ", "\n- ")
	}
	if event == "blocked" && verdict == "" {
		stage, rest, ok := strings.Cut(summary, ":")
		stage = strings.ToLower(strings.TrimRight(stage, " \t"))
		if ok && (stage == "orchestrator" || stage != "documentation" && noticeRoles[stage].label != "") {
			action, summary = "blocked by "+stage, noticeTrim(rest)
		}
	}
	if prTitle != "" && (event == "pr-opened" || event == "merged" || event == "issue-closed") {
		summary = prTitle
	}
	headline := speaker.icon + " **" + speaker.label + "** — " + cmp.Or(verdict, action)
	if ref != "" {
		headline += " · " + noticeLink(ref, n.primary)
	}
	icon := cmp.Or(noticeIcons[event], "ℹ️")
	board := envValue(e.Env, "PIPELINE_BOARD")
	if board == "" {
		board = cmp.Or(strings.ReplaceAll(name, "/", "-"), filepath.Base(e.Dir))
	}
	n.values = map[string]string{"ICON": icon, "EVENT": event, "REF": ref, "MSG": msg, "SUMMARY": summary, "VERDICT": verdict, "ROLE": role, "HEADLINE": headline, "TITLE": title, "PR": pr, "PR_TITLE": prTitle, "REF_TITLE": refTitle, "PR_REF": prRef, "REPO": cmp.Or(repo, slug), "ISSUE_URL": issueURL, "PR_URL": prURL, "REF_LINK": noticeLink(refTitle, issueURL), "PR_LINK": noticeLink(prRef, prURL), "BOARD": board, "ROLE_LABEL": speaker.label, "ROLE_ICON": speaker.icon}
	return n
}

func (e *Engine) handMerge(ctx context.Context, n *noticeData) {
	if n.Event != "merged" || n.Issue == nil || decisionKey(e.Config, "events.enabled") != "true" || envValue(e.Env, "TALOS_ROLE") != "" || envValue(e.Env, "TALOS_RUN_STARTED") != "" || envValue(e.Env, "PIPELINE_NOTIFY_DEBUG") != "" {
		return
	}
	pr, err := strconv.ParseInt(n.values["PR"], 10, 64)
	if err != nil {
		return
	}
	repo := cmp.Or((&stageLog{e: e}).repo(), n.Repo)
	row, err := events.HandEvent(events.HandStage{Event: "merged", Issue: int64(*n.Issue), PR: &pr, Repo: repo}, time.Now())
	if err != nil {
		return
	}
	if path, err := e.eventLogPath(); err == nil {
		_, _ = events.AppendOnce(ctx, path, row)
	}
}

func (e *Engine) noticeTemplate(name, platform string) (string, string) {
	folder, _ := e.Config.Text("notifications.templates_dir")
	if folder == "" || !noticeEvent.MatchString(name) {
		return "", ""
	}
	paths := []string{name + ".md"}
	if platform != "" {
		paths = []string{filepath.Join(platform, name+".md"), name + ".md"}
	}
	rootDir := e.Dir
	absolute := filepath.IsAbs(folder)
	if absolute {
		rootDir, folder = folder, "."
	}
	if root, err := os.OpenRoot(rootDir); err == nil {
		defer root.Close()
		for _, path := range paths {
			path = filepath.Join(folder, path)
			if !filepath.IsLocal(path) || !regularBelow(root, path) {
				continue
			}
			f, err := root.Open(path)
			if err != nil {
				continue
			}
			data, err := io.ReadAll(io.LimitReader(f, 1<<20))
			f.Close()
			if err == nil && len(data) < 1<<20 && utf8.Valid(data) {
				return filepath.Join(rootDir, path), string(data)
			}
			return filepath.Join(rootDir, path), ""
		}
	}
	if !absolute {
		for _, path := range paths {
			path = filepath.Join(folder, path)
			if data, err := fs.ReadFile(talos.Assets(), path); err == nil {
				return path, string(data)
			}
		}
	}
	return "", ""
}
