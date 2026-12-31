package landwork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/mergetable"
)

type git struct {
	dir string
	env []string
}

func (g git) run(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = g.dir, g.env
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// Neither remote diagnostics nor a configured URL belong in a landing log.
		return out, fmt.Errorf("sync: git %s: %w", args[0], err)
	}
	return out, nil
}

func (g git) line(ctx context.Context, args ...string) (string, error) {
	out, err := g.run(ctx, nil, args...)
	return strings.TrimSuffix(string(out), "\n"), err
}

var oid = regexp.MustCompile(`^[0-9a-f]{40}$`)

type request struct {
	Number int    `json:"number"`
	ID     int    `json:"pullRequestId"`
	Branch string `json:"headRefName"`
	Base   string `json:"baseRefName"`
	Head   string `json:"headRefOid"`
	Tip    string `json:"baseRefOid"`
	Fork   *bool  `json:"isCrossRepository"`
	// Azure's view-pr uses fully qualified names.
	Source     string          `json:"sourceRefName"`
	Target     string          `json:"targetRefName"`
	ForkSource json.RawMessage `json:"forkSource"`
}

func (r request) forked() bool {
	return r.Fork != nil && *r.Fork || len(r.ForkSource) != 0 && string(r.ForkSource) != "null"
}

// view-pr does not report repository identity on every host. Only the open
// list gives an explicit same-repository answer across all three adapters.
func (w *Workspace) confirm(ctx context.Context, r request) error {
	data, err := w.client.Do(ctx, "list-prs", nil, nil)
	if err != nil {
		return err
	}
	var open []request
	if json.Unmarshal(data, &open) != nil {
		return errors.New("sync: cannot verify the open pull requests")
	}
	found := false
	for _, p := range open {
		if p.Number != r.Number {
			continue
		}
		if found || p.ID != 0 && p.ID != r.Number || p.Fork == nil || p.forked() ||
			p.Branch != r.Branch || p.Base != r.Base || p.Head != "" && p.Head != r.Head || p.Tip != "" && p.Tip != r.Tip {
			return errors.New("sync: cross-repository or changed pull request")
		}
		found = true
	}
	if !found {
		return errors.New("sync: pull request is no longer open on this base")
	}
	head, err := w.client.Do(ctx, "pr-head", []string{strconv.Itoa(r.Number)}, nil)
	if err != nil {
		return err
	}
	if strings.TrimSuffix(string(head), "\n") != r.Head {
		return errors.New("sync: pull request head changed")
	}
	return nil
}

type Receipt struct {
	Base, Branch, Head, Notes string
}

func (w *Workspace) SyncBase(ctx context.Context, pr int) error {
	p, err := Resolve(w.cfg, "", false, nil)
	if err != nil {
		return err
	}
	_, err = w.Sync(ctx, pr, p, nil)
	return err
}

// Sync returns the exact object pushed, not a later read of the branch.
// A standalone command rechecks its operator grant before generation and push.
func (w *Workspace) Sync(ctx context.Context, pr int, p Policy, check func(context.Context, string) error) (Receipt, error) {
	var result Receipt
	if pr < 1 || p.cfg != w.cfg || p.generatedOnly {
		return result, errors.New("sync: invalid pull request or policy")
	}
	args := []string{strconv.Itoa(pr)}
	view, err := w.client.Do(ctx, "view-pr", args, nil)
	if err != nil {
		return result, err
	}
	var r request
	if json.Unmarshal(view, &r) != nil || r.forked() || r.ID != 0 && r.ID != pr ||
		r.Number != pr && (r.Number != 0 || r.ID != pr) {
		return result, errors.New("sync: unreadable or cross-repository pull request")
	}
	r.Number = pr
	if r.Branch == "" {
		r.Branch = strings.TrimPrefix(r.Source, "refs/heads/")
	}
	if r.Base == "" {
		r.Base = strings.TrimPrefix(r.Target, "refs/heads/")
	}
	if provider, _ := w.cfg.Text("vcs.provider"); provider == "github" || provider == "github-api" {
		// GitHub's baseRefOid is the base commit the pull request recorded, which
		// stays behind when the branch advances: the base is the commit fetched
		// in sync, held to TALOS_SYNC_BASE and to origin before the push.
		r.Tip = ""
	}
	if r.Head == "" {
		out, err := w.client.Do(ctx, "pr-head", args, nil)
		if err != nil {
			return result, err
		}
		r.Head = strings.TrimSuffix(string(out), "\n")
	}
	if err := w.sync(ctx, r, &p, check, &result); err != nil {
		return Receipt{}, err
	}
	return result, nil
}

func (w *Workspace) sync(ctx context.Context, r request, policy *Policy, check func(context.Context, string) error, result *Receipt) error {
	g := git{w.repo.Dir(), append(slices.Clip(w.env), "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)}
	base, _ := w.cfg.Text("base_branch")
	if base == "" {
		ref, err := g.line(ctx, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
		if err == nil {
			base = strings.TrimPrefix(ref, "refs/remotes/origin/")
		} else {
			for _, name := range []string{"main", "master"} {
				if _, err := g.line(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+name); err == nil {
					base = name
					break
				}
			}
		}
	}
	if !oid.MatchString(r.Head) || base == "" || base != r.Base || strings.EqualFold(base, r.Branch) {
		return errors.New("sync: missing head or unexpected target branch")
	}
	for _, branch := range []string{r.Branch, base} {
		if name, err := g.line(ctx, "check-ref-format", "--branch", branch); err != nil || name != branch || strings.EqualFold(name, "HEAD") {
			return errors.New("sync: invalid branch")
		}
	}
	if check != nil {
		if err := check(ctx, r.Branch); err != nil {
			return err
		}
	}
	const remote = "refs/remotes/origin/"
	ref := "refs/heads/" + r.Branch
	if _, err := g.line(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--refmap=", "origin",
		"+"+ref+":"+remote+r.Branch, "+refs/heads/"+base+":"+remote+base); err != nil {
		return err
	}
	refs, err := g.line(ctx, "rev-parse", remote+r.Branch, remote+base)
	if err != nil {
		return err
	}
	head, tip, ok := strings.Cut(refs, "\n")
	if !ok || head != r.Head || !oid.MatchString(tip) || r.Tip != "" && tip != r.Tip {
		return errors.New("sync: pull request changed during fetch")
	}
	var tested string
	for _, entry := range w.env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "TALOS_SYNC_HEAD", "TALOS_SYNC_BASE":
			if key == "TALOS_SYNC_HEAD" && value != head || key == "TALOS_SYNC_BASE" && value != tip {
				return errors.New("sync: queue head or base moved before sync")
			}
		case "TALOS_SYNC_TREE":
			if value != "" && !oid.MatchString(value) {
				return errors.New("sync: invalid tested tree")
			}
			tested = value
		}
	}
	r.Tip = tip
	confirm := func() error {
		if err := w.confirm(ctx, r); err != nil {
			return err
		}
		if check != nil {
			return check(ctx, r.Branch)
		}
		return nil
	}
	objects, err := g.line(ctx, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	tree, err := policy.merge(ctx, objects, head, tip, tested != "")
	if err != nil {
		return err
	}
	if len(policy.pending) > 0 {
		// Do not even check out the merged tree until the host proves that
		// this exact head is an open PR from the same repository.
		if err := confirm(); err != nil {
			return err
		}
		if w.Regenerate == nil {
			return fmt.Errorf("%w: generator unavailable", ErrNotMechanical)
		}
		tree, err = w.Regenerate(ctx, r.Number, head, tree, policy.pending)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotMechanical, err)
		}
		if !oid.MatchString(tree) {
			return errors.New("sync: invalid regenerated tree")
		}
		policy.notes = append(policy.notes, "generated files regenerated")
	}
	notes := strings.Join(policy.notes, "; ")
	commit, err := g.line(ctx, "-c", "user.name=talos-mergebase", "-c", "user.email=talos@local", "-c", "commit.gpgsign=false", "commit-tree", tree,
		"-p", head, "-p", tip, "-m", "chore: merge "+base+" into "+r.Branch+" (mechanical union: "+notes+")")
	if err != nil {
		return err
	}
	if !oid.MatchString(commit) {
		return errors.New("sync: invalid merge commit")
	}
	actual, err := g.line(ctx, "rev-parse", commit+"^{tree}")
	if err != nil || actual != tree || tested != "" && actual != tested {
		return errors.New("sync: synced tree differs from the tested candidate prefix")
	}
	parents, err := g.line(ctx, "rev-list", "--parents", "-n", "1", commit)
	if err != nil || parents != commit+" "+head+" "+tip {
		return errors.New("sync: incorrect merge parents")
	}
	if err := confirm(); err != nil {
		return err
	}
	baseRef := "refs/heads/" + base
	if current, err := g.line(ctx, "ls-remote", "--refs", "origin", baseRef); err != nil || current != tip+"\t"+baseRef {
		return errors.New("sync: base changed before push")
	}
	if _, err := g.line(ctx, "push", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+ref+":"+head, "origin", commit+":"+ref); err != nil {
		// The push may have succeeded despite a lost acknowledgement.
		if current, readErr := g.line(ctx, "ls-remote", "--refs", "origin", ref); readErr != nil || current != commit+"\t"+ref {
			return err
		}
	}
	*result = Receipt{Base: base, Branch: r.Branch, Head: commit, Notes: notes}
	return nil
}

// merge-tree and a private index never materialize PR paths, even symlinks.
// Only objects are shared. In particular no repository merge drivers, hooks,
// filters, generators or rerere resolutions can run in the scratch repository.
func (p *Policy) merge(ctx context.Context, objects, head, tip string, queue bool) (string, error) {
	dir, err := os.MkdirTemp("", "talos-mergebase-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	g := git{dir, []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1"}}
	if _, err := g.line(ctx, "init", "--bare", "--template=", "--object-format=sha1", "-q"); err != nil {
		return "", err
	}
	g.env = append(g.env, "GIT_OBJECT_DIRECTORY="+objects)
	if err := os.MkdirAll(filepath.Join(dir, "info"), 0700); err != nil {
		return "", err
	}
	// Do not let a branch select the built-in union driver for arbitrary files.
	if err := os.WriteFile(filepath.Join(dir, "info", "attributes"), []byte("* !merge\n"), 0600); err != nil {
		return "", err
	}
	ancestor, err := g.line(ctx, "merge-base", head, tip)
	if err != nil || ancestor == tip {
		return "", errors.New("sync: unrelated histories or already up to date")
	}
	out, err := g.run(ctx, nil, "merge-tree", "--write-tree", "--no-messages", "-z", head, tip)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return "", err
	}
	tree, records, ok := bytes.Cut(out, []byte{0})
	if !ok || !oid.Match(tree) {
		return "", errors.New("sync: missing merge tree")
	}
	if err == nil && len(records) == 0 {
		return p.refresh(ctx, g, string(tree), tip)
	}
	if _, err := g.line(ctx, "read-tree", string(tree)); err != nil {
		return "", err
	}
	type stages struct {
		mode string
		ids  [3]string
	}
	files := make(map[string]stages)
	for record := range bytes.SplitSeq(records, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		meta, raw, ok := bytes.Cut(record, []byte{'\t'})
		name := string(raw)
		parts := strings.Fields(string(meta))
		s := files[name]
		if !ok || !p.allowed(name) || len(parts) != 3 || !oid.MatchString(parts[1]) ||
			(parts[0] != "100644" && parts[0] != "100755") || s.mode != "" && s.mode != parts[0] ||
			len(parts[2]) != 1 || parts[2] < "1" || parts[2] > "3" {
			return "", fmt.Errorf("%w: conflicting path %q not covered by merge.union_paths or blocked by merge.forbidden_files", ErrNotMechanical, name)
		}
		s.mode, s.ids[parts[2][0]-'1'] = parts[0], parts[1]
		files[name] = s
	}
	if len(files) == 0 {
		return "", errors.New("sync: no resolvable conflict stages")
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		s := files[name]
		var data [3][]byte
		for i, id := range s.ids {
			if id != "" {
				data[i], err = g.run(ctx, nil, "cat-file", "blob", id)
				if err != nil {
					return "", err
				}
			}
		}
		var resolved []byte
		union := p.isUnion(name)
		if !union && (s.ids[1] == "" || s.ids[2] == "") {
			return "", fmt.Errorf("%w: %q deleted on one side", ErrNotMechanical, name)
		}
		if !union && p.Generated(name) {
			p.pending = append(p.pending, name)
			resolved = data[2]
		} else if name == "docs/reference.md" && !union {
			defaults, ok := g.tableInputs(ctx, string(tree), tip)
			if !ok {
				return "", fmt.Errorf("%w: untrusted config table inputs", ErrNotMechanical)
			}
			resolved, err = mergetable.Merge(ctx, data, defaults)
			if err != nil {
				return "", fmt.Errorf("%w: %w", ErrNotMechanical, err)
			}
			p.notes = append(p.notes, name+" config table regenerated")
		} else if name == "tests/timings.txt" {
			resolved, err = timings(data)
			if err != nil {
				return "", fmt.Errorf("%w: %w", ErrNotMechanical, err)
			}
			p.notes = append(p.notes, name+" by basename")
		} else {
			if queue {
				data[1], data[2] = data[2], data[1]
			}
			for i, file := range []string{"ancestor", "first", "second"} {
				if err := os.WriteFile(filepath.Join(dir, file), data[i], 0600); err != nil {
					return "", err
				}
			}
			resolved, err = g.run(ctx, nil, "merge-file", "--union", "-p", "first", "ancestor", "second")
		}
		if err != nil {
			return "", err
		}
		if markers.Match(resolved) {
			return "", fmt.Errorf("sync: %q still has conflict markers", name)
		}
		blob, err := g.run(ctx, resolved, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := g.line(ctx, "update-index", "--add", "--cacheinfo", s.mode, strings.TrimSpace(string(blob)), name); err != nil {
			return "", err
		}
	}
	merged, err := g.line(ctx, "write-tree")
	if err != nil {
		return "", err
	}
	return p.refresh(ctx, g, merged, tip)
}

func (p *Policy) refresh(ctx context.Context, g git, tree, base string) (string, error) {
	refreshed, err := g.refreshTable(ctx, tree, base)
	if err == nil && refreshed != tree {
		p.notes = append(p.notes, "docs/reference.md config table regenerated")
	}
	return refreshed, err
}

var markers = regexp.MustCompile(`(?m)^(<<<<<<<|=======|>>>>>>>)`)

var timing = regexp.MustCompile(`^([0-9]+) (\S+)$`)

func timings(data [3][]byte) ([]byte, error) {
	var comments [3][]string
	var rows [3]map[string]string
	for i, file := range data {
		if !utf8.Valid(file) {
			return nil, errors.New("sync: invalid timing file")
		}
		rows[i] = make(map[string]string)
		for line := range strings.Lines(string(file)) {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.TrimSpace(line) == "":
			case strings.HasPrefix(line, "#"):
				comments[i] = append(comments[i], line)
			default:
				m := timing.FindStringSubmatch(line)
				if m == nil {
					return nil, errors.New("sync: malformed timing row")
				}
				rows[i][m[2]] = m[1]
			}
		}
	}
	var out bytes.Buffer
	notes := comments[1]
	if slices.Equal(notes, comments[0]) {
		notes = comments[2]
	} else if !slices.Equal(comments[2], comments[0]) {
		for _, note := range comments[2] {
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	for _, note := range notes {
		fmt.Fprintln(&out, note)
	}
	ancestor, ours, theirs := rows[0], rows[1], rows[2]
	var names []string
	for name := range ours {
		if ancestor[name] == "" || theirs[name] != "" {
			names = append(names, name)
		}
	}
	for name := range theirs {
		if ancestor[name] == "" && ours[name] == "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		value := theirs[name]
		if value == "" || value == ancestor[name] {
			value = ours[name]
		}
		fmt.Fprintln(&out, value, name)
	}
	return out.Bytes(), nil
}
