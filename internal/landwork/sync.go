package landwork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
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
	pr     int
	Branch string `json:"headRefName"`
	Base   string `json:"baseRefName"`
	Head   string `json:"headRefOid"`
	Tip    string `json:"baseRefOid"`
	Fork   bool   `json:"isCrossRepository"`
	// Azure's view-pr uses fully qualified names.
	Source     string          `json:"sourceRefName"`
	Target     string          `json:"targetRefName"`
	ForkSource json.RawMessage `json:"forkSource"`
}

func (w *Workspace) SyncBase(ctx context.Context, pr int) error {
	if pr < 1 {
		return errors.New("sync: invalid pull request")
	}
	args := []string{strconv.Itoa(pr)}
	view, err := w.client.Do(ctx, "view-pr", args, nil)
	if err != nil {
		return err
	}
	var r request
	if json.Unmarshal(view, &r) != nil || r.Fork || len(r.ForkSource) != 0 && string(r.ForkSource) != "null" {
		return errors.New("sync: unreadable or cross-repository pull request")
	}
	if r.Branch == "" {
		r.Branch = strings.TrimPrefix(r.Source, "refs/heads/")
	}
	if r.Base == "" {
		r.Base = strings.TrimPrefix(r.Target, "refs/heads/")
	}
	if r.Head == "" {
		out, err := w.client.Do(ctx, "pr-head", args, nil)
		if err != nil {
			return err
		}
		r.Head = strings.TrimSpace(string(out))
	}
	r.pr = pr
	return w.sync(ctx, r)
}

func (w *Workspace) sync(ctx context.Context, r request) error {
	g := git{w.repo.Dir(), append(slices.Clip(w.env), "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1")}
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
		if name, err := g.line(ctx, "check-ref-format", "--branch", branch); err != nil || name != branch {
			return errors.New("sync: invalid branch")
		}
	}
	policy, err := w.policy()
	if err != nil {
		return err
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
				return errors.New("sync: tested revision changed")
			}
		case "TALOS_SYNC_TREE":
			tested = value
		}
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
		tree, err = w.Regenerate(ctx, r.pr, head, tree, policy.pending)
		if err != nil {
			return err
		}
		if !oid.MatchString(tree) {
			return errors.New("sync: invalid regenerated tree")
		}
	}
	commit, err := g.line(ctx, "-c", "user.name=talos-mergebase", "-c", "user.email=talos@local", "commit-tree", tree,
		"-p", head, "-p", tip, "-m", "chore: merge "+base+" into "+r.Branch+" (mechanical union)")
	if err != nil {
		return err
	}
	if !oid.MatchString(commit) {
		return errors.New("sync: invalid merge commit")
	}
	actual, err := g.line(ctx, "rev-parse", commit+"^{tree}")
	if err != nil || actual != tree || tested != "" && actual != tested {
		return errors.New("sync: committed tree differs from tested tree")
	}
	if _, err := g.line(ctx, "merge-base", "--is-ancestor", head, commit); err != nil {
		return err
	}
	_, err = g.line(ctx, "push", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+ref+":"+head, "origin", commit+":"+ref)
	return err
}

// merge-tree and a private index never materialize PR paths, even symlinks.
// Only objects are shared. In particular no repository merge drivers, hooks,
// filters, generators or rerere resolutions can run in the scratch repository.
func (p *policy) merge(ctx context.Context, objects, head, tip string, queue bool) (string, error) {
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
		return g.refreshTable(ctx, string(tree), tip)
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
			return "", fmt.Errorf("sync: not mechanically resolvable: %q", name)
		}
		s.mode, s.ids[parts[2][0]-'1'] = parts[0], parts[1]
		files[name] = s
	}
	if len(files) == 0 {
		return "", errors.New("sync: no resolvable conflict stages")
	}
	for name, s := range files {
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
		if !p.isUnion(name) && (s.ids[1] == "" || s.ids[2] == "") {
			return "", errors.New("sync: non-union file deleted on one side")
		}
		if !p.isUnion(name) && p.generated && slices.ContainsFunc(p.outputs, func(pat string) bool { return matches(pat, name) }) {
			p.pending = append(p.pending, name)
			resolved = data[2]
		} else if name == "docs/reference.md" && !p.isUnion(name) {
			defaults, ok := g.tableInputs(ctx, string(tree), tip)
			if !ok {
				return "", errors.New("sync: untrusted config table inputs")
			}
			resolved, err = mergetable.Merge(ctx, data, defaults)
		} else if name == "tests/timings.txt" {
			resolved, err = timings(data)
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
			return "", fmt.Errorf("sync: conflict markers remain in %q", name)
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
	return g.refreshTable(ctx, merged, tip)
}

var markers = regexp.MustCompile(`(?m)^(<<<<<<<|=======|>>>>>>>)`)

// All providers use this same baseline in check-pr-files. The provider API
// has no forbidden-files-patterns read; never interpret allow entries as
// permission to synthesize secret-shaped content.
const forbidden = `.env .env.* *.pem *.key *.p12 *.pfx *.secrets secrets.* *id_rsa* *id_ecdsa* *id_ed25519* *id_dsa* *.ppk *.jks *.keystore *.pkcs12 *.kdbx *.ovpn .netrc _netrc .npmrc .pypirc .git-credentials credentials.json *-credentials.json *_credentials.json .aws/credentials */.aws/credentials .docker/config.json */.docker/config.json`

type policy struct {
	union, deny, outputs, pending []string
	generated                     bool
}

// Like fnmatch, a star spans directory boundaries. NUL cannot occur in a
// Git pathname; substitute it for slash before using path.Match.
func matches(pattern, name string) bool {
	pattern = strings.ReplaceAll(pattern, "/", "\x00")
	for _, candidate := range []string{path.Base(name), name} {
		if ok, _ := path.Match(pattern, strings.ReplaceAll(candidate, "/", "\x00")); ok {
			return true
		}
	}
	return false
}

var class = regexp.MustCompile(`\[[^]]*\]`)

func (w *Workspace) policy() (policy, error) {
	var p policy
	if w.Regenerate != nil {
		raw, _ := w.cfg.Text("merge.generated_paths")
		p.outputs = strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' })
		p.generated = len(p.outputs) > 0
	}
	extra, _ := w.cfg.Text("merge.forbidden_files")
	replace, _ := w.cfg.Text("merge.forbidden_files_replace")
	if replace != "true" || strings.TrimSpace(extra) == "" {
		p.deny = strings.Fields(forbidden)
	}
	for line := range strings.Lines(strings.ToLower(extra)) {
		if pat := strings.TrimSpace(line); pat != "" {
			pat = strings.ReplaceAll(pat, "[!", "[^")
			if _, err := path.Match(pat, ""); err != nil || strings.Contains(pat, `\`) {
				return p, errors.New("sync: invalid forbidden pattern")
			}
			p.deny = append(p.deny, pat)
		}
	}
	raw, _ := w.cfg.Text("merge.union_paths")
	if strings.TrimSpace(raw) == "" {
		raw = "CHANGELOG.md"
	}
	for _, entry := range strings.FieldsFunc(raw, func(c rune) bool { return c == ',' || c == '\n' }) {
		pat := strings.TrimSpace(entry)
		if pat == "" {
			continue
		}
		if _, err := path.Match(pat, ""); err != nil || strings.Contains(pat, `\`) || structural(pat) {
			return p, fmt.Errorf("sync: unsafe union pattern %q", pat)
		}
		for _, name := range []string{"scripts/core.sh", "scripts/pipeline-vcs.sh", "sub/dir/scripts/x.sh", "tests/test-vcs.sh", "tests/run-tests.sh", "sub/dir/tests/y.sh", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json"} {
			if matches(pat, name) {
				return p, fmt.Errorf("sync: unsafe union pattern %q", pat)
			}
		}
		for _, deny := range p.deny {
			lit := strings.ReplaceAll(strings.ReplaceAll(class.ReplaceAllString(deny, "x"), "*", "x"), "?", "x")
			for _, prefix := range []string{"", "sub/dir/", "config/"} {
				if matches(strings.ToLower(pat), prefix+lit) {
					return p, fmt.Errorf("sync: union pattern %q covers forbidden files", pat)
				}
			}
		}
		p.union = append(p.union, pat)
	}
	return p, nil
}

func structural(name string) bool {
	switch strings.ToLower(name) {
	case "scripts", "tests", "talos.pipeline.yml", "talos.pipeline.yaml", "talos.pipeline.json":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "scripts/") || strings.HasPrefix(strings.ToLower(name), "tests/")
}

func (p policy) allowed(name string) bool {
	lower := strings.ToLower(name)
	for _, deny := range p.deny {
		if matches(deny, lower) {
			return false
		}
	}
	return name == "tests/timings.txt" || name == "docs/reference.md" || p.isUnion(name) || p.generated && slices.ContainsFunc(p.outputs, func(pat string) bool { return matches(pat, name) })
}

func (p policy) isUnion(name string) bool {
	return !structural(name) && slices.ContainsFunc(p.union, func(pat string) bool { return matches(pat, name) })
}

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
