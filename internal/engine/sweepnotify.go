package engine

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/bookkeeping"
)

func (s *hostedSweep) backlog(ctx context.Context, issues, prs []int) {
	fmt.Fprintf(s.out, "blocked_issues=%d\nblocked_prs=%d\n", len(issues), len(prs))
	if len(issues)+len(prs) == 0 {
		return
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%d blocked issues, %d blocked PRs awaiting human action: ", len(issues), len(prs))
	sep := ""
	for _, n := range issues {
		fmt.Fprintf(&text, "%s#%d", sep, n)
		sep = ", "
	}
	for _, n := range prs {
		fmt.Fprintf(&text, "%sPR #%d", sep, n)
		sep = ", "
	}
	if err := s.e.notice(ctx, bookkeeping.Notice{Name: "info", Ref: "backlog", Text: text.String()}); err != nil {
		fmt.Fprintln(s.out, "warn reason=notify-failed")
	}
}

// As for issue-closed, a missing or broken template falls back to the inline
// comment. Neither template variables nor checklist text can read the process
// environment. Expand exactly once: a dollar in DETAILS is just a dollar.
var epicVariable = regexp.MustCompile(`\$(?:\$|\{[a-zA-Z_][a-zA-Z_0-9]*\}|[a-zA-Z_][a-zA-Z_0-9]*|)`)

func (e *Engine) epicComment(n, details string) string {
	const name = "epic-acceptance-pending.md"
	header, _ := e.Config.Text("comments.header")
	if header == "" {
		return ""
	}
	vars := map[string]string{
		"HEADER":  strings.ReplaceAll(header, "{role}", "orchestrator"),
		"ISSUE":   "#" + n,
		"PR":      "",
		"VERDICT": "Epic acceptance pending",
		"SUMMARY": "all sub-issues are closed; unticked acceptance boxes remain",
		"DETAILS": strings.TrimSpace(details),
	}
	dir, _ := e.Config.Text("comments.templates_dir")
	var template []byte
	if root, err := os.OpenRoot(e.Dir); err == nil {
		defer root.Close()
		for _, path := range []string{filepath.Join(dir, name), filepath.Join(".claude/talos/templates/comments", name)} {
			if filepath.IsLocal(path) {
				if template, err = verificationFile(root, path, 1<<20); err == nil {
					break
				}
			}
		}
	}
	if template == nil {
		template, _ = fs.ReadFile(talos.Assets(), "templates/comments/"+name)
	}
	ok := true
	body := epicVariable.ReplaceAllStringFunc(string(template), func(token string) string {
		if token == "$$" {
			return "$"
		}
		value, known := vars[strings.Trim(token, "${}")]
		ok = ok && known
		return value
	})
	if !ok || len(template) == 0 {
		body = vars["HEADER"] + "\n\n" + vars["VERDICT"] + " - " + vars["SUMMARY"] + "\n\n" + vars["DETAILS"]
	}
	return strings.TrimSpace(body)
}

// Only hand-driven stages persist an open observer. As in manualObservers,
// commands come from configuration, never from the checkout-writable record.
type openObserver struct {
	ID, Name, Role, Issue, PR, Worktree string
	Open                                bool
	PID                                 string `json:"stage_pid"`
}

func staleObserver(pid, own string) bool {
	n, err := strconv.ParseInt(pid, 10, 32)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != pid {
		return false
	}
	// The group can outlive its leader. EPERM is a live process too.
	return pid == own || syscall.Kill(int(n), 0) == syscall.ESRCH && syscall.Kill(-int(n), 0) == syscall.ESRCH
}

func observerDir(root *os.Root, path string) []os.DirEntry {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(-1)
	return entries
}

// Retire scratch only beneath its opened root. A link in scratch is removed,
// never followed, and cannot direct cleanup into another stage's directory.
func clearObserverDir(root *os.Root, path string) {
	for _, entry := range observerDir(root, path) {
		child := filepath.Join(path, entry.Name())
		if entry.IsDir() {
			clearObserverDir(root, child)
		}
		_ = root.Remove(child)
	}
}

func (e *Engine) sweepObservers(ctx context.Context) {
	dir, err := e.Lanes.StateDir(ctx)
	if err != nil {
		return
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0022 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return
	}
	state, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer state.Close()
	issues := observerDir(state, "observers")
	if len(issues) == 0 {
		return
	}
	trees, err := e.Lanes.Worktrees(ctx)
	if err != nil {
		return
	}
	own := cmp.Or(envValue(e.Env, "TALOS_RUN_PID"), envValue(e.Env, "TALOS_LEASE_PID"))
	for _, issue := range issues {
		n := issue.Name()
		id, err := strconv.Atoi(n)
		if !issue.IsDir() || err != nil || id <= 0 || strconv.Itoa(id) != n {
			continue
		}
		for _, stage := range observerDir(state, filepath.Join("observers", n)) {
			role := stage.Name()
			if !stage.IsDir() || !slices.Contains(bookkeeping.Roles, role) {
				continue
			}
			folder := filepath.Join("observers", n, role)
			for _, entry := range observerDir(state, folder) {
				if ctx.Err() != nil {
					return
				}
				name, ok := strings.CutSuffix(entry.Name(), ".json")
				if !ok || name == "" || name == "." || name == ".." {
					continue
				}
				var rec openObserver
				path := filepath.Join(folder, name)
				if !observerRecord(state, path+".json", false, &rec) || !rec.Open || rec.Name != name || rec.Issue != n || rec.Role != role ||
					!strings.HasPrefix(rec.ID, n+"-"+role+"-"+name+"-") || strings.ContainsAny(rec.ID+rec.PR, "\x00\r\n/") || !staleObserver(rec.PID, own) {
					continue
				}
				for _, tree := range trees {
					if tree.Path == rec.Worktree && (tree.Issue == 0 || tree.Issue == id) {
						e.stopObserver(ctx, state, dir, path, rec)
						break
					}
				}
			}
		}
	}
}

func (e *Engine) stopObserver(ctx context.Context, state *os.Root, dir, path string, rec openObserver) {
	scratch := path + ".state"
	info, err := state.Lstat(scratch)
	if err != nil || !info.IsDir() {
		return
	}
	root, err := state.OpenRoot(scratch)
	if err != nil {
		return
	}
	defer root.Close()
	// Consume before dispatch: stop is best effort, not a replayable write.
	if state.Remove(path+".json") != nil {
		return
	}
	raw, _ := e.Config.Get("observers")
	configured, _ := raw.([]any)
	for _, item := range configured {
		entry, _ := item.(map[string]any)
		o := observerFor(entry, rec.Role)
		if o == nil || o.name != rec.Name || o.stop == "" {
			continue
		}
		lane := "issue-" + rec.Issue
		if envValue(e.Env, "TALOS_LANE_DIR") == rec.Worktree {
			lane = filepath.Base(rec.Worktree)
		}
		env := append(slices.Clip(e.Env), "TALOS_OBSERVER_NAME="+o.name, "TALOS_OBSERVER_ID="+rec.ID,
			"TALOS_ISSUE_NUMBER="+rec.Issue, "TALOS_PR_NUMBER="+rec.PR, "TALOS_ROLE="+rec.Role, "TALOS_WORKTREE_PATH="+rec.Worktree,
			"TALOS_BASE_BRANCH="+e.Base, "TALOS_LANE="+lane, "TALOS_OBSERVER_STATE_DIR="+filepath.Join(dir, scratch))
		worker := *e
		worker.Dir = rec.Worktree
		_, _ = worker.deliveryCommand(ctx, o.stop, env, o.timeout, nil)
		break
	}
	base := cmp.Or(envValue(e.Env, "TALOS_HOME"), filepath.Join(envValue(e.Env, "HOME"), ".talos"))
	if filepath.IsAbs(base) {
		if home, err := os.OpenRoot(base); err == nil {
			proof := filepath.Join("observer-trust", observerRootID(filepath.Join(dir, "observers")), rec.Issue, rec.Role, rec.Name+".json")
			var record struct{}
			if observerRecord(home, proof, true, &record) {
				_ = home.Remove(proof)
			}
			home.Close()
		}
	}
	if assignments, err := verificationFile(root, "observer.env", 1<<20); err == nil && len(assignments) > 0 {
		retireObserverEnv(rec.Worktree, assignments)
	}
	clearObserverDir(root, ".")
	_ = state.Remove(scratch)
}

// Subtract this observer's exact lines, preserving assignments belonging to
// still-live observers. Never copy another worktree's data into this one.
func retireObserverEnv(dir string, assignments []byte) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	const path = ".talos/observers.env"
	data, err := verificationFile(root, path, 1<<20)
	if err != nil {
		return
	}
	remove := make(map[string]int)
	for line := range strings.Lines(string(assignments)) {
		remove[strings.TrimSuffix(line, "\n")]++
	}
	kept := data[:0]
	for line := range bytes.Lines(data) {
		key := string(bytes.TrimSuffix(line, []byte{'\n'}))
		if remove[key] > 0 {
			remove[key]--
		} else {
			kept = append(kept, line...)
		}
	}
	if len(kept) == 0 {
		_ = root.Remove(path)
	} else if len(kept) != len(data) {
		_ = writeStageFile(dir, "observers.env", kept)
	}
}
