package engine

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

// Execution carries the actual inputs and output of a dispatch. The message is
// not a decision: only bookkeeping can interpret it or accept a judgment.
type Execution struct {
	Message         []byte
	Dispatch        prompt.Dispatch
	Result          runner.Result
	Request         prompt.Request
	StampRecord     *string
	QARun           []byte
	QARunDriver     bool // The driver's own qa-run left results; QA can later replace QARun.
	work            *lanes.Repo
	workEnv         []string
	slotState       string
	unsaved         bool
	saved           lanes.SaveResult // what saveWork kept, for its report
	keptRef         string
	proofDir        string // QA's run-owned proof directory, outside the checkout (#1763)
	qaScratch       string // QA's run-owned scratch directory, TALOS_QA_SCRATCH (#1787)
	interruptedHead string // local tip before saving an interrupted developer fix
}

func (e *Engine) runModels() (map[string]string, error) {
	// Even an empty map is a pin: a sealed driver cannot ask a gateway again.
	models := make(map[string]string)
	rows := strings.TrimSuffix(envValue(e.Env, "TALOS_RUN_MODELS"), "\n")
	if rows == "" {
		return models, nil
	}
	for row := range strings.SplitSeq(rows, "\n") {
		owner, model, ok := strings.Cut(row, " ")
		if !ok || owner == "" || models[owner] != "" || !modelName.MatchString(model) || strings.HasPrefix(model, "env:") {
			return nil, &prompt.Stop{Reason: "model-resolve-failed", Code: 1}
		}
		models[owner] = model
	}
	return models, nil
}

func (e *Engine) stageRunner() (*runner.Runner, error) {
	cfg, err := runner.ResolveConfig(e.Config)
	if err != nil {
		return nil, err
	}
	list := func(key string) []string {
		text, _ := e.Config.Text(key)
		if text == "" {
			return nil
		}
		return strings.Split(text, "\n")
	}
	slots, err := runner.ParseProviderSlots(list("admission.provider_slots"))
	if err != nil {
		return nil, err
	}
	dir := envValue(e.Env, "TALOS_ADMISSION_DIR")
	if dir == "" {
		if home := envValue(e.Env, "TALOS_HOME"); home != "" {
			dir = filepath.Join(home, "admission")
		} else if home := envValue(e.Env, "HOME"); home != "" {
			dir = filepath.Join(home, ".talos", "admission")
		}
	}
	verify := list("verify.commands")
	if len(verify) == 0 {
		if v, _ := e.Config.Get("verify"); v != nil {
			switch v.(type) {
			case []any, string:
				verify = list("verify")
			}
		}
	}
	return &runner.Runner{Config: cfg, Verify: verify, Browser: decisionKey(e.Config, "qa.browser") == "playwright",
		DocsPaths: list("docs.paths"), Providers: runner.Providers{Dir: dir, Slots: slots,
			Adaptive: decisionKey(e.Config, "admission.mode") == "adaptive"}}, nil
}

// A sealed run already protects the effective personal settings and the exact
// project input. In a file-bound run also guard this checkout's own file: a
// legitimate checkout can change it, a commit made by the stage cannot.
func (e *Engine) stageGuard(ctx context.Context, dir, qaHead string) ([]string, func(string) bool, error) {
	user := e.Config.Sources().Global
	var files []string
	if user != "" {
		files = append(files, user)
	}
	if record := envValue(e.Env, envResumeFile); record != "" {
		files = append(files, record) // the run's pinned policy (#1712)
	}
	if envValue(e.Env, "TALOS_RUN_BASE_BLOB") != "" {
		return files, func(path string) bool { return path == user }, nil
	}
	project := envValue(e.Env, "TALOS_RUN_PROJECT")
	if project != "" && project != user {
		files = append(files, project)
	}
	repo := NewRepository(dir, e.Env)
	top, err := repo.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, err
	}
	local := filepath.Join(strings.TrimSuffix(string(top), "\n"), "talos.pipeline.json")
	if !slices.Contains(files, local) {
		files = append(files, local)
	}
	before, err := repo.Commit(ctx, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	refs, err := repo.git(ctx, "for-each-ref", "--format=%(objectname)")
	if err != nil {
		return nil, nil, err
	}
	allows := func(path string) bool {
		if path == user {
			return true // CheckPolicy has independently accepted this exact view.
		}
		if path != local {
			return false
		}
		head, err := repo.Commit(ctx, "HEAD")
		if err != nil || head == before {
			return false
		}
		// Only reachability from a pre-dispatch tip is authority. Never
		// consult a branch or tag name the agent could have moved.
		known := head == qaHead
		if !known {
			tips := append(strings.Fields(string(refs)), before)
			known = slices.Contains(tips, head) || slices.ContainsFunc(tips, func(tip string) bool {
				ok, err := repo.IsAncestor(ctx, head, tip)
				return err == nil && ok
			})
		}
		if !known {
			return false
		}
		entry, err := repo.git(ctx, "ls-tree", "--full-tree", head, "--", "talos.pipeline.json")
		if err != nil {
			return false
		}
		info, err := os.Lstat(local)
		if errors.Is(err, os.ErrNotExist) {
			return len(entry) == 0
		}
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		hash, err := repo.oid(ctx, "hash-object", "--no-filters", local)
		return err == nil && (string(entry) == "100644 blob "+hash+"\ttalos.pipeline.json\n" ||
			string(entry) == "100755 blob "+hash+"\ttalos.pipeline.json\n")
	}
	return files, allows, nil
}

func (e *Engine) stagePin(ctx context.Context, req *prompt.Request, renderer *prompt.Renderer) (bool, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return false, err
	}
	pin := prompt.Dispatch{ID: fmt.Sprintf("%d-%d-%d", time.Now().Unix(), os.Getpid(), binary.BigEndian.Uint64(random[:]))}
	judge := req.Role == router.StageQA || req.Role == router.StageReviewer || req.Role == router.StageSecurity || req.Role == router.StageAdversarial ||
		req.Role == router.StageDocs && req.Shape == prompt.Restamp && envValue(e.Env, "TALOS_STAGE_RESULTS") == "1"
	if judge {
		if req.PR < 1 {
			return false, &prompt.Stop{Reason: "head-unresolved", Code: 1}
		}
		out, err := e.Gate.Do(ctx, "pr-head", []string{strconv.Itoa(req.PR)}, nil)
		pin.SHA = strings.TrimRight(string(out), "\n")
		if err != nil || !receiptSHA.MatchString(pin.SHA) {
			return false, &prompt.Stop{Reason: "head-unresolved", Code: 1, Err: err}
		}
		if req.Role == router.StageDocs {
			head, err := NewRepository(req.Worktree, e.Env).Commit(ctx, "HEAD")
			if err != nil || head != pin.SHA {
				return false, &prompt.Stop{Reason: "head-moved", Code: 1}
			}
		} else if pin.Epoch, err = renderer.Epoch(ctx, req.PR); err != nil {
			return false, err
		}
	}
	if req.Dispatch.SHA != "" && req.Dispatch.SHA != pin.SHA {
		return false, &prompt.Stop{Reason: "head-moved", Code: 1}
	}
	req.Dispatch = pin
	return judge, nil
}

// Resolve every judge's override from a single fetched commit. In particular
// a missing checkout override and an unreadable base are not interchangeable.
func (e *Engine) stageProfile(ctx context.Context, renderer *prompt.Renderer, dir, role string, judge bool) ([]byte, string, error) {
	paths := []string{".claude/agents/" + role + ".md", ".agents/talos/agents/" + role + ".md"}
	var base string
	if judge {
		repo := NewRepository(e.Dir, e.Env)
		if _, err := repo.git(ctx, "check-ref-format", "refs/heads/"+e.Base); err != nil {
			return nil, "", err
		}
		git := landing.GitCLI{Dir: e.Dir, Env: lanes.GitEnv(e.Env)}
		if err := git.FetchBase(ctx, e.Base); err != nil {
			return nil, "", err
		}
		var err error
		base, err = repo.Commit(ctx, "refs/remotes/origin/"+e.Base)
		if err != nil {
			return nil, "", err
		}
		for _, path := range paths {
			entry, err := repo.git(ctx, "ls-tree", "--full-tree", base, "--", path)
			if err != nil {
				return nil, "", err
			}
			if bytes.HasPrefix(entry, []byte("100644 blob ")) || bytes.HasPrefix(entry, []byte("100755 blob ")) {
				_, data, err := repo.Blob(ctx, base, path)
				return data, base, err
			}
		}
	} else {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, "", err
		}
		defer root.Close()
		for _, path := range paths {
			// Local overrides must not redirect into an old user install.
			if regularBelow(root, path) {
				f, err := root.Open(path)
				if err != nil {
					return nil, "", err
				}
				defer f.Close()
				data, err := io.ReadAll(f)
				return data, "", err
			}
		}
	}
	data, err := renderer.Profile(role)
	return data, base, err
}

func regularBelow(root *os.Root, path string) bool {
	for name := path; name != "."; name = filepath.Dir(name) {
		info, err := root.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || name == path && !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func checkedSpec(issue int, doc []byte) (string, error) {
	var data struct {
		Number   *int `json:"number"`
		Body     string
		Comments []*struct{ Body string }
	}
	if err := json.Unmarshal(doc, &data); err != nil || data.Number != nil && *data.Number != issue {
		return "", errors.New("invalid spec document")
	}
	for _, row := range data.Comments {
		if row == nil {
			return "", errors.New("invalid spec comment")
		}
		data.Body = row.Body
	}
	if strings.TrimSpace(data.Body) == "" {
		return "", errors.New("missing spec")
	}
	return router.SpecKey(doc)
}

func (e *Engine) resultIdentity(ctx context.Context, issue int, base string, profile []byte) (string, error) {
	doc, err := e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
	if err != nil {
		return "", err
	}
	key, err := checkedSpec(issue, doc)
	if err != nil || !receiptSHA.MatchString(base) {
		return "", errors.New("invalid judgment inputs")
	}
	policy := sha256.New()
	if err := e.Config.Dump(policy); err != nil {
		return "", err
	}
	policy.Write([]byte{0})
	policy.Write(bytes.TrimRight(profile, "\n"))
	policy.Write([]byte{'\n'})
	// As in the result-v1 contract, hash system, release, machine and the
	// optional verification environment id. Never export their raw values.
	var uname bytes.Buffer
	out, err := runner.Bounded(ctx, 5*time.Second, runner.Command{Argv: []string{"uname", "-srm"}, Dir: e.Dir, Env: e.Env, Stdout: &uname})
	fields := strings.Fields(uname.String())
	if err != nil || out.ExitCode != 0 || out.TimedOut || len(fields) != 3 {
		return "", errors.New("verification environment unknown")
	}
	var host [4]string
	for i, field := range fields {
		host[i] = strconv.QuoteToASCII(field)
	}
	host[3] = "null"
	for _, kv := range e.Env {
		if id, ok := strings.CutPrefix(kv, "TALOS_VERIFY_ENV_ID="); ok {
			host[3] = strconv.QuoteToASCII(id)
		}
	}
	environment := sha256.Sum256([]byte("[" + strings.Join(host[:], ", ") + "]"))
	return fmt.Sprintf("%s:%s:%x:%x", base, key, policy.Sum(nil), environment), nil
}

func (e *Engine) dispatchStamp(ctx context.Context, issue int, doc []byte) (*string, error) {
	if _, err := checkedSpec(issue, doc); err != nil {
		return nil, err
	}
	stamp, err := router.SpecStamp(doc)
	if err != nil || stamp == "" {
		return nil, errors.New("missing spec stamp")
	}
	var input struct{ Labels []any }
	if err := json.Unmarshal(doc, &input); err != nil {
		return nil, err
	}
	parked := 0
	for _, label := range input.Labels {
		if obj, ok := label.(map[string]any); ok {
			label = obj["name"]
		}
		if label == "pipeline:spec-unusable" {
			parked = 1
		}
	}
	provenance, _, err := e.designStamp(ctx, issue, doc)
	if err != nil {
		return nil, err
	}
	if provenance != "" && !strings.HasSuffix(provenance, "\n") {
		provenance += "\n"
	}
	record := fmt.Sprintf("talos-stamp issue=%d parked=%d\n%s\n%stalos-stamp-end\n", issue, parked, stamp, provenance)
	return &record, nil
}

func (x *Execution) saveWork(ctx context.Context) error {
	if x.work == nil {
		return nil
	}
	if slices.ContainsFunc(x.Result.Attempts, func(a runner.Attempt) bool { return a.GroupAlive }) {
		return errors.New("stage is still writing")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if x.Result.Quota != nil && x.Request.Role == router.StageDeveloper && x.Request.Shape == prompt.FixRound {
		x.interruptedHead, _ = NewRepository(x.work.Dir(), x.workEnv).Commit(ctx, "HEAD")
	}
	saved, err := x.work.Save(ctx, x.Request.Issue, lanes.Role(x.Request.Role))
	if err != nil {
		return err
	}
	x.saved = saved
	if x.Result.Mutated != "" && saved.State == lanes.SaveDone && objectID.MatchString(saved.Commit) {
		// Restore consumes the ordinary WIP ref, but must never restore a
		// mutated policy. Keep the original evidence independently.
		ref := fmt.Sprintf("refs/talos/kept/%d/%s-%.8s", x.Request.Issue, x.Request.Role, saved.Commit)
		repo := NewRepository(x.work.Dir(), x.workEnv)
		if _, err := repo.git(ctx, "-c", "core.hooksPath="+os.DevNull, "update-ref", ref, saved.Commit, ""); err == nil {
			x.keptRef = ref
		}
	}
	if saved.State == lanes.SaveUnsupported || len(saved.Skipped) > 0 {
		return errors.New("work remains in checkout")
	}
	return nil
}

func (x *Execution) restore(ctx context.Context, e *Engine, r *runner.Runner, dir string) error {
	req := &x.Request
	if req.Shape == prompt.Restamp || req.Role != router.StageDeveloper && req.Role != router.StageDocs {
		return nil
	}
	work := e.Lanes
	if dir != e.Dir {
		var err error
		work, err = lanes.Open(ctx, dir, laneOptions(e, lanes.GitEnv(e.Env)))
		if err != nil {
			return err
		}
	}
	x.workEnv = e.Env
	restored, err := work.Restore(ctx, req.Issue, lanes.Role(req.Role))
	if err != nil {
		return err
	}
	switch restored.State {
	case lanes.RestoreDone:
		x.work = work
		req.SavedWork = fmt.Appendf(nil, "The unfinished work of an earlier %s stage, which did not finish, is back in this checkout: its branch, local commits and uncommitted changes (`git status`, `git diff`). Continue from it; do not reset it or start over.", req.Role)
		if restored.Branch == "" {
			req.SavedWork = append(req.SavedWork, " It was on no issue branch yet, and HEAD is detached: make or check out the branch before you commit."...)
		}
		if len(restored.Merge) > 0 {
			req.SavedWork = append(req.SavedWork, " A merge is in progress: `git status` lists the files still in conflict."...)
		}
		if len(restored.Held) > 0 {
			decisionWarning(e.Warn, fmt.Sprintf("talos:saved-work state=held commit=%s ref=%s", restored.Commit, restored.Ref))
		}
	case lanes.RestoreKept:
		req.SavedWork = fmt.Appendf(nil, "Unfinished work of an earlier %s stage is not in this checkout (%s). It is in the local commit %s (%s): `git diff %s^1 %s` shows its uncommitted part, `git log %s^1` its commits. Take what is still useful.", req.Role, restored.Why, restored.Commit, restored.Ref, restored.Commit, restored.Commit, restored.Commit)
	}
	for _, old := range restored.Older {
		decisionWarning(e.Warn, fmt.Sprintf("saved_work=kept why=older ref=%s", old.Ref))
	}
	if err := work.WriteBaseline(ctx, req.Issue); err != nil {
		return err
	}
	x.work = work
	if req.Role == router.StageDeveloper {
		_, err := work.ReadHandoff(ctx, req.Issue)
		req.Handoff = err == nil
		req.Brief = e.BriefText(ctx, work, req.Issue)
	}
	if restored.State != lanes.RestoreDone {
		r.Checkpoint = func(ctx context.Context, ask runner.Checkpoint) error {
			if ask.Killed || ask.DriverSaves {
				covered, err := work.SaveCovers(ctx)
				if err != nil || covered {
					return err
				}
			}
			_, err := work.Checkpoint(ctx, ask.Issue, lanes.CheckpointOptions{Local: ask.Killed || ask.DriverSaves})
			return err
		}
	}
	return nil
}

// QA output is not read back from the worktree. The trusted report stays in
// memory; the agent gets a fresh, exclusively created copy of the transcript.
func (x *Execution) preQA(ctx context.Context, e *Engine) error {
	req := &x.Request
	pr := strconv.Itoa(req.PR)
	var waited bool
	c := e.criteriaForRun(&waited)
	c.Stage = criteria.Stage{Role: req.Role, PR: pr, HeadSHA: req.Dispatch.SHA}
	result := c.QARun(ctx, criteria.QARunRequest{Issue: strconv.Itoa(req.Issue), PR: pr, Base: e.Base})
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := config.CheckRun(ctx, e.Dir, e.Env); err != nil {
		x.Result.Mutated, x.Result.ExitCode = "run-policy", runner.ExitConfigMutated
		return err
	}
	if result.ExitCode == criteria.ExitNoSlot {
		x.Result.ExitCode = runner.ExitGaveUp
		return &prompt.Stop{Reason: "verify-slot", Code: 1}
	}
	if waited {
		snap, err := e.replayState(ctx, req.Issue, req.PR)
		if err != nil {
			return &prompt.Stop{Reason: "state-unavailable", Code: 1, Err: err}
		}
		if !snap.open || snap.blocked || snap.head != req.Dispatch.SHA {
			return errRouteAgain
		}
	}
	if result.Head != "" && result.Head != req.Dispatch.SHA {
		return &prompt.Stop{Reason: "head-moved", Code: 1}
	}
	x.QARun, x.QARunDriver = []byte(result.Results), result.Results != ""
	req.QARunStatus = &result.ExitCode
	return writeStageFile(e.Dir, "qa-run-"+pr+".out", []byte(result.Stdout+result.Stderr))
}

func writeStageFile(dir, name string, body []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(".talos", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := root.Lstat(".talos")
	if err != nil || !info.IsDir() {
		return errors.New("unsafe stage state directory")
	}
	path := filepath.Join(".talos", name)
	if err := root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	return errors.Join(err, f.Close())
}

// readLatestQAResult reads the result of the highest claimed qa-run call. A
// latest call that published nothing yields no result, never an earlier one.
func readLatestQAResult(dir string) ([]byte, error) {
	name, ok := latestQAResult(dir)
	if !ok {
		return nil, os.ErrNotExist
	}
	return readQAResults(name)
}

func latestQAResult(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	latest := 0
	for _, entry := range entries {
		if n, ok := strings.CutPrefix(entry.Name(), "call."); ok {
			if v, err := strconv.Atoi(n); err == nil && v > latest {
				latest = v
			}
		}
	}
	if latest == 0 {
		return "", false
	}
	return filepath.Join(dir, "result."+strconv.Itoa(latest)), true
}

// The native criteria command may have produced a newer report, for example
// after QA acknowledged a changed test. Never follow a stage-created symlink.
func readQAResults(name string) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 1 << 20
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > limit {
		return nil, errors.New("unsafe QA report")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errors.New("unreadable QA report")
	}
	return raw, nil
}

// Rewrite instructions, never the source data a judgment is pinned to.
var promptDataStart = regexp.MustCompile(`(?m)^(BEGIN_DATA_[A-Za-z0-9]+|----- BEGIN GUIDE [A-Za-z0-9]+ -----)$`)

func nativeTask(commands *strings.Replacer, task []byte) string {
	var b strings.Builder
	text := string(task)
	for {
		pos := promptDataStart.FindStringIndex(text)
		if pos == nil {
			break
		}
		end := "\n" + strings.Replace(text[pos[0]:pos[1]], "BEGIN", "END", 1)
		at := strings.Index(text[pos[1]:], end)
		if at < 0 {
			break
		}
		b.WriteString(commands.Replace(text[:pos[0]]))
		next := pos[1] + at + len(end)
		b.WriteString(text[pos[0]:next])
		text = text[next:]
	}
	if b.Len() == 0 {
		return commands.Replace(text)
	}
	b.WriteString(commands.Replace(text))
	return b.String()
}

var plainProgram = regexp.MustCompile(`^/[A-Za-z0-9._/+@=:%-]+$`)

func nativeCommands(program, scripts, assets string) *strings.Replacer {
	if !plainProgram.MatchString(program) {
		if assets == "" {
			program = "'" + strings.ReplaceAll(program, "'", `'\''`) + "'"
		} else {
			program = `"$TALOS_BIN"`
		}
	}
	templates := filepath.Join(assets, "templates", "comments")
	if assets == "" {
		templates = "read a shipped comment with `" + program + " template NAME.md`"
	}
	pairs := []string{
		// The shipped role profiles name the program the way a plugin loaded
		// straight from the repository finds it (repoProgram in
		// internal/install); a driven stage runs this run's program instead.
		`"${TALOS_HOME:-$HOME/.talos}/bin/talos"`, program,
		"`scripts/` below means the `Talos scripts:` dir of your prompt (`bash <dir>/pipeline-x.sh`)", "Use only the native Talos executable shown below",
		"`scripts/` is the `Talos scripts:` dir of your prompt (`bash <dir>/pipeline-x.sh`)", "Use only the native Talos executable shown below",
		"Talos scripts: " + scripts, "Talos executable: " + program,
		scripts + "/../templates/comments", templates, filepath.Join(scripts, "..", "templates", "comments"), templates,
		"talos.sh run", "talos run",
	}
	for _, verb := range []string{"vcs", "criteria", "config", "verify", "worktree"} {
		file, command := "pipeline-"+verb+".sh", program+" "+verb
		if verb == "config" {
			command += " get"
		}
		for _, prefix := range []string{scripts + "/", "<Talos scripts dir>/", "./scripts/", "scripts/", ""} {
			pairs = append(pairs, "bash "+prefix+file, command, prefix+file, command)
		}
	}
	return strings.NewReplacer(pairs...)
}

// Execute runs a single driven dispatch. A result is retained on every exit,
// including quota, refusal and cancellation; no message is promoted to a verdict.
func (e *Engine) Execute(ctx context.Context, req prompt.Request, detached bool, stderr io.Writer) (x Execution, err error) {
	return e.execute(ctx, req, detached, stderr, nil)
}

// A prepared review has passed the same policy, budget, profile and checkout
// checks as the serial path. Defer both its receipt and inference until all
// siblings are pinned. No checkout-writing stage takes this path.
func (e *Engine) execute(ctx context.Context, req prompt.Request, detached bool, stderr io.Writer, prepared *preparedReview) (x Execution, err error) {
	x.Request = req
	if err := ctx.Err(); err != nil {
		return x, err
	}
	if !slices.Contains(prompt.Roles(), req.Role) || req.Issue < 1 || req.PR < 0 || e.Lanes == nil ||
		req.ResultContext != "" || req.QARunStatus != nil || envValue(e.Env, "TALOS_RESULT_READONLY") == "1" {
		return x, &prompt.Stop{Reason: "usage", Code: 2}
	}
	if err := config.CheckRun(ctx, e.Dir, e.Env); err != nil {
		return x, err
	}
	if err := e.DispatchBudget(ctx, req.Issue); err != nil {
		return x, err
	}
	r, err := e.stageRunner()
	if err != nil {
		return x, err
	}
	models, err := e.runModels()
	if err != nil {
		return x, err
	}
	primary, err := r.Config.Primary(req.Role, req.Shape == prompt.Restamp)
	if err != nil {
		return x, err
	}
	dir := e.Dir
	if req.Role == router.StageDocs {
		dir, err = filepath.EvalSymlinks(req.Worktree)
		if err != nil || req.PR == 0 || !filepath.IsAbs(dir) || dir == e.Lanes.Dir() {
			return x, &prompt.Stop{Reason: "worktree-unavailable", Code: 1, Err: err}
		}
		x.Request.Worktree = dir
	} else if req.Role == router.StageQA {
		// Criteria checks out the PR and restores it in the engine's lane.
		// Never run or publish its evidence for another stage checkout.
		if req.Worktree != "" && req.Worktree != e.Dir {
			target, err := filepath.EvalSymlinks(req.Worktree)
			if err != nil || !filepath.IsAbs(req.Worktree) || target != e.Lanes.Dir() {
				return x, &prompt.Stop{Reason: "worktree-unavailable", Code: 1, Err: err}
			}
		}
		x.Request.Worktree = e.Dir
	}
	if x.Request.Shape == "" {
		x.Request.Shape = prompt.First
	}
	program, err := os.Executable()
	if err != nil {
		return x, err
	}
	scripts, err := e.scriptsDir()
	if err != nil {
		return x, err
	}
	renderer, err := prompt.New(prompt.Options{Files: talos.Assets(), Client: e.Gate, Config: e.Config.Get, ScriptsDir: scripts, Checkout: e.Dir})
	if err != nil {
		return x, err
	}
	judge, err := e.stagePin(ctx, &x.Request, renderer)
	if err != nil {
		return x, err
	}
	x.Dispatch = x.Request.Dispatch
	env := x.stageEnv(e.Env, dir, program)
	check := func(ctx context.Context) error { return config.CheckRun(ctx, dir, env) }
	if err := check(ctx); err != nil {
		return x, err
	}
	// Deferred first, so it runs after the save below and sees what became of the work.
	var spec lanes.SpecID
	var at lanes.BriefPosition
	defer func() { x.writeBrief(ctx, e.Warn, e.Base, spec, at, err) }()
	defer func() {
		if err != nil && x.work != nil {
			if saveErr := x.saveWork(ctx); saveErr != nil {
				x.unsaved = true
				err = errors.Join(err, saveErr)
			}
		}
	}()
	// Runs first of the three: saving moves the checkout off the issue branch.
	defer func() {
		if x.work != nil && req.Role == router.StageDeveloper {
			held, cancel := context.WithTimeout(context.WithoutCancel(ctx), briefReserve)
			defer cancel()
			at, _ = x.work.Position(held, req.Issue)
		}
	}()
	if err := x.restore(ctx, e, r, dir); err != nil {
		return x, &prompt.Stop{Reason: "work-unsaved", Code: 1, Err: err}
	}
	profile, base, err := e.stageProfile(ctx, renderer, dir, req.Role, judge)
	if err != nil || len(bytes.TrimSpace(profile)) == 0 {
		return x, &prompt.Stop{Reason: "role-profile", Code: 1, Err: err}
	}
	if judge && (req.Role != router.StageQA || envValue(e.Env, "TALOS_STAGE_RESULTS") == "1") {
		identity, err := e.resultIdentity(ctx, req.Issue, base, profile)
		if envValue(e.Env, "TALOS_STAGE_RESULTS") == "1" {
			if err != nil {
				return x, &prompt.Stop{Reason: "result-inputs", Code: 1, Err: err}
			}
			x.Request.ResultContext = identity
		} else {
			x.Request.ReviewIdentity = identity // unknown means a full review
		}
	}
	// Check again in this checkout, including resumed stages. The runner
	// still owns the atomic claim; this prevents knowingly starting hooks,
	// QA or a judgment receipt when every provider is already blocked.
	ask := runner.Request{Role: req.Role, Issue: req.Issue, Dir: dir, Env: e.Env, Driven: true, Detached: detached,
		Restamp: req.Shape == prompt.Restamp, Models: models, NativeProgram: program, CheckPolicy: check, Stderr: stderr}
	if err := primary.CheckCommand(); err != nil {
		if e.Warn != nil {
			e.Warn("warn reason=runner-command-invalid role=" + req.Role + " msg=" + err.Error())
		}
		return x, &prompt.Stop{Reason: "runner-command-invalid", Code: 1, Err: err}
	}
	common, err := events.CommonDir(dir)
	if err != nil {
		return x, err
	}
	if prepared != nil {
		ask.Parallel = &runner.Parallel{ReadOnly: true, ResultContext: x.Request.ResultContext}
		ask.ProfileText = profile
		ask.Env = env
	}
	wait, err := r.Availability(ask, common)
	if err != nil {
		return x, err
	}
	if wait != nil {
		x.Result.ExitCode, x.Result.Wait = runner.ExitGaveUp, wait
		return x, &prompt.Stop{Reason: wait.Reason, Code: 1}
	}
	qaHead := ""
	if req.Role == router.StageQA {
		qaHead = x.Dispatch.SHA
	}
	ask.GuardFiles, ask.GuardAllows, err = e.stageGuard(ctx, dir, qaHead)
	if err != nil {
		return x, err
	}
	ask.PinGuard()
	if req.Role == router.StageQA && primary.Runner == runner.Claude {
		timeout, _ := strconv.Atoi(decisionKey(e.Config, "verify.timeout_ms"))
		if timeout > 600000 {
			qaErr := x.preQA(ctx, e)
			if file := ask.ChangedFile(); file != "" {
				x.Result.Mutated, x.Result.ExitCode = file, runner.ExitConfigMutated
				return x, &prompt.Stop{Reason: "config-mutated", Code: 1}
			}
			if qaErr != nil {
				return x, qaErr
			}
		}
	}
	var doc []byte
	rendered, err := e.render(ctx, x.Request, &doc)
	if err != nil {
		return x, err
	}
	if req.Role == router.StageDeveloper {
		if spec, _ = parseSpecIdentity(doc); spec.Hash == "" {
			spec, _ = e.specIdentity(ctx, req.Issue)
		}
	}
	for _, warning := range rendered.Warnings {
		decisionWarning(e.Warn, warning)
	}
	if req.Role == router.StageDeveloper && req.PR == 0 && decisionKey(e.Config, "design.approval") == "owner" {
		x.StampRecord, err = e.dispatchStamp(ctx, req.Issue, doc)
		if err != nil {
			return x, &prompt.Stop{Reason: "result-inputs", Code: 1, Err: err}
		}
	}
	tail, _ := ctx.Value(correctionTailKey{}).([]byte)
	rendered.Prompt = append(rendered.Prompt, tail...)
	x.Request.ReviewKey = rendered.ReviewKey
	if x.proofDir, err = proofDir(ctx, dir, common, req, x.Dispatch.ID); err != nil {
		return x, err
	}
	if x.qaScratch, err = qaScratchDir(common, req, x.Dispatch.ID); err != nil {
		return x, err
	}
	env = x.stageEnv(e.Env, dir, program)
	plan := stagePlan{runner: r, ask: ask, primary: primary, rendered: rendered, dir: dir, common: common, program: program, scripts: scripts, env: env, profile: profile}
	if prepared != nil {
		if !prompt.HoldsWholeChange(rendered.Prompt) {
			return x, errors.New("review needs additional tools")
		}
		prepared.plan, prepared.x = plan, x
		return x, nil
	}
	return e.launchStage(ctx, x, plan, true)
}

type stagePlan struct {
	runner                        *runner.Runner
	ask                           runner.Request
	primary                       runner.Connection
	rendered                      *prompt.Result
	dir, common, program, scripts string
	env                           []string
	profile                       []byte
}

func (e *Engine) launchStage(ctx context.Context, x Execution, plan stagePlan, lead bool) (Execution, error) {
	r, ask, primary, rendered := plan.runner, plan.ask, plan.primary, plan.rendered
	dir, common, program, scripts := plan.dir, plan.common, plan.program, plan.scripts
	env, profile, req, check := plan.env, plan.profile, x.Request, plan.ask.CheckPolicy
	install, cleanup, err := talos.Materialize("")
	if err != nil {
		return x, err
	}
	defer cleanup()
	r.Install = install
	var qaResults, waitDir string
	if req.Role == router.StageQA {
		qaResults = filepath.Join(install, "qa.results")
		if err := os.Mkdir(qaResults, 0o700); err != nil {
			return x, err
		}
		env = append(env, "TALOS_QA_RESULTS="+qaResults)
	}
	if slots, _ := strconv.Atoi(decisionKey(e.Config, "admission.verify_slots")); slots > 0 {
		waitDir = filepath.Join(install, "wait")
		if err := os.Mkdir(waitDir, 0o700); err != nil {
			return x, err
		}
		env = append(env, "TALOS_ADMISSION_WAIT_DIR="+waitDir)
	}
	commands := nativeCommands(program, scripts, install)
	if err := check(ctx); err != nil {
		return x, err
	}
	if ask.Parallel == nil {
		if err := e.RecordDispatch(ctx, x.Request, rendered); err != nil {
			return x, err
		}
	}
	log := stageLog{e: e, req: x.Request, dir: dir, env: env, ctx: ctx}
	if lead {
		log.startLane(common, primary)
	}
	if log.fleet != nil {
		defer log.fleet.ClearFleet(log.lane.Worktree)
	}
	r.Observe = log.observe
	if r.Config.Agents.ClaudeAPICredits || hasCreditProfile(r.Config) {
		r.CreditsKey = userSecret(e.Config.Sources().SecretsPath, "CLAUDE_API_CREDITS_KEY")
	}
	var message bytes.Buffer
	ask.Env, ask.Stdout = env, &message
	ask.ProfileText, ask.Task = []byte(commands.Replace(string(profile))), nativeTask(commands, rendered.Prompt)
	if err := log.start(&ask); err != nil {
		return x, err
	}
	defer log.stop()
	ask.Env, err = e.stageGit(ctx, ask.Env, dir, program, install, ask.Parallel != nil)
	if err != nil {
		return x, err
	}
	if lead {
		if launch, ok := ctx.Value(stageLeaseKey{}).(func(time.Duration, string)); ok {
			launch(primary.Timeout, waitDir)
			if err := ctx.Err(); err != nil {
				return x, err
			}
		}
	}
	var dispatchErr error
	if lead && req.Role == router.StageQA {
		if dispatch, ok := ctx.Value(qaRetryLaunchKey{}).(func(context.Context) error); ok {
			ask.BeforeLaunch = func(ctx context.Context) error {
				dispatchErr = dispatch(ctx)
				return dispatchErr
			}
		}
	}
	x.Result, err = r.Run(ctx, ask)
	if dispatchErr != nil {
		return x, &prompt.Stop{Reason: "qa-retry-dispatch", Code: 1, Err: dispatchErr}
	}
	if waitDir != "" {
		_, x.slotState = runner.WaitStatus(waitDir)
	}
	x.Message = message.Bytes()
	if x.Result.Canceled || ctx.Err() != nil {
		return x, cmp.Or(context.Cause(ctx), err, context.Canceled)
	}
	if qaResults != "" && err == nil && x.Result.ExitCode == 0 {
		if data, readErr := readLatestQAResult(qaResults); readErr == nil {
			x.QARun = data
		} else if !errors.Is(readErr, os.ErrNotExist) {
			x.Result.ExitCode, x.Result.Class, err = 1, runner.ClassTask, readErr
		}
	}
	if x.Result.Mutated == "" && check(ctx) != nil {
		x.Result.Mutated, x.Result.ExitCode = "run-policy", runner.ExitConfigMutated
	}
	if x.Result.Mutated == "" && !slices.ContainsFunc(x.Result.Attempts, func(a runner.Attempt) bool { return a.GroupAlive }) {
		if obsErr := log.finish(); obsErr != nil && err == nil && x.Result.ExitCode == 0 {
			x.Result.ExitCode, x.Result.Class, err = 1, runner.ClassTask, obsErr
		}
	} else if err == nil {
		err = errors.New("stage was interrupted or changed its configuration")
	}
	log.complete(x.Result)
	if ctx.Err() != nil {
		return x, context.Cause(ctx)
	}
	if x.Result.Mutated == "" && check(ctx) != nil {
		x.Result.Mutated, x.Result.ExitCode = "run-policy", runner.ExitConfigMutated
	}
	if err == nil && x.Result.ExitCode != 0 {
		err = fmt.Errorf("stage %s: runner exited %d", req.Role, x.Result.ExitCode)
	}
	return x, err
}

func hasCreditProfile(cfg runner.Config) bool {
	for _, profile := range cfg.Profiles {
		if profile.ClaudeAPICredits {
			return true
		}
	}
	return false
}

func (x *Execution) stageEnv(base []string, dir, program string) []string {
	req := x.Request
	pr := ""
	if req.PR != 0 {
		pr = strconv.Itoa(req.PR)
	}
	env := make([]string, 0, len(base)+16)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "TALOS_DISPATCH_ID", "TALOS_DISPATCH_SHA", "TALOS_DISPATCH_EPOCH", "TALOS_REVIEW_KEY", "TALOS_RESULT_CONTEXT",
			"TALOS_ADMISSION_HELD", "TALOS_ADMISSION_WAIT_DIR", "TALOS_ADMISSION_DIRECT", "TALOS_ADMISSION_ISSUE",
			"TALOS_RESULT_EFFECT", "TALOS_RESULT_DIGEST", "TALOS_QA_RESULTS", "TALOS_RUN_STAGE", "TALOS_WRITE_LOG", "TALOS_BIN",
			"TALOS_ROLE", "TALOS_ISSUE", "TALOS_ISSUE_NUMBER", "TALOS_PR", "TALOS_WORKTREE_PATH", "MODEL_FROM_TOKEN", "CLAUDE_API_CREDITS_KEY",
			"TALOS_PROOF_DIR", "TALOS_QA_SCRATCH":
			continue
		}
		env = append(env, entry)
	}
	if req.ResultContext != "" || req.Shape == prompt.DesignReview {
		env = append(env, "TALOS_RESULT_READONLY=1")
	}
	if x.proofDir != "" {
		env = append(env, "TALOS_PROOF_DIR="+x.proofDir)
	}
	if x.qaScratch != "" {
		env = append(env, "TALOS_QA_SCRATCH="+x.qaScratch)
	}
	return append(env, "TALOS_BIN="+program, "TALOS_ROLE="+req.Role, "TALOS_ISSUE="+strconv.Itoa(req.Issue), "TALOS_PR="+pr,
		"TALOS_ISSUE_NUMBER="+strconv.Itoa(req.Issue), "TALOS_WORKTREE_PATH="+dir, "TALOS_RUN_STAGE="+dir,
		"TALOS_DISPATCH_ID="+x.Dispatch.ID, "TALOS_DISPATCH_SHA="+x.Dispatch.SHA, "TALOS_DISPATCH_EPOCH="+x.Dispatch.Epoch,
		"TALOS_RESULT_CONTEXT="+req.ResultContext, "TALOS_REVIEW_KEY="+req.ReviewKey)
}

// proofDir makes QA's proof directory (#1763): screenshots, captured output and
// scratch scripts go there, so nothing QA keeps as evidence is a new file of the
// checkout that would hold the lane for the issue. It is .talos/proof/<name> in
// the checkout when Git ignores it there and tracks nothing under .talos/proof
// (QA can read it; .talos/ is Talos's own and excluded), else the same name
// under the repository's git directory. It is the run's own, one per dispatch:
// made new, never an existing directory, so it never writes into another
// dispatch's proof (a name already taken gets a fresh sibling) and never follows
// a link (a link at the name, or on the way to it, is refused). Talos never
// deletes it. Other roles get none.
func proofDir(ctx context.Context, checkout, common string, req prompt.Request, dispatch string) (string, error) {
	if req.Role != router.StageQA {
		return "", nil
	}
	name := runDirName(req, dispatch)
	root, parts := common, []string{"talos", "proof"}
	if proofIgnored(ctx, checkout, ".talos/proof/"+name) {
		root, parts = checkout, []string{".talos", "proof"}
	}
	return runOwnedDir(root, parts, name)
}

// qaScratchDir is QA's writable scratch directory (#1787), TALOS_QA_SCRATCH:
// build output and temporary files the walk needs, so QA never writes them into
// the checkout's tracked tree. It is always under the git directory, so it shows
// in no `git status`, and is made like the proof directory. Other roles get none.
func qaScratchDir(common string, req prompt.Request, dispatch string) (string, error) {
	if req.Role != router.StageQA {
		return "", nil
	}
	return runOwnedDir(common, []string{"talos", "scratch"}, runDirName(req, dispatch))
}

func runDirName(req prompt.Request, dispatch string) string {
	name := fmt.Sprintf("%d-%s", req.Issue, req.Role)
	if id := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return -1
	}, dispatch); id != "" {
		name += "-" + id
	}
	return name
}

// runOwnedDir makes name under root/parts as a new directory the run owns.
func runOwnedDir(root string, parts []string, name string) (string, error) {
	parent := filepath.Join(append([]string{root}, parts...)...)
	if err := worktreeDirs(root, parts...); err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("proof directory: %w", err)
	}
	// Again once it exists: a link put on the way meanwhile is refused too.
	if err := worktreeDirs(root, parts...); err != nil {
		return "", err
	}
	dir := filepath.Join(parent, name)
	err := os.Mkdir(dir, 0o700)
	if errors.Is(err, fs.ErrExist) {
		if info, lerr := os.Lstat(dir); lerr != nil || !info.IsDir() {
			return "", fmt.Errorf("unsafe proof directory: %q", dir)
		}
		dir, err = os.MkdirTemp(parent, name+"-")
	}
	if err != nil {
		return "", fmt.Errorf("proof directory: %w", err)
	}
	return dir, nil
}

// proofIgnored is true when Git ignores path in checkout and tracks nothing
// under .talos/proof, so no file QA writes there can be, or sit beside, a
// tracked file. Any git failure is false: the proof then goes outside.
func proofIgnored(ctx context.Context, checkout, path string) bool {
	if exec.CommandContext(ctx, "git", "-C", checkout, "check-ignore", "-q", "--", path).Run() != nil {
		return false
	}
	tracked, err := exec.CommandContext(ctx, "git", "-C", checkout, "ls-files", "-z", "--", ".talos/proof").Output()
	return err == nil && len(tracked) == 0
}

// handSave saves the work of a hand-started stage that did not succeed and
// says in one line where it went, or why it is still in the checkout.
func (x *Execution) handSave(ctx context.Context, stderr io.Writer) {
	role, issue := x.Request.Role, x.Request.Issue
	err := x.saveWork(ctx)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "talos:unfinished save-skipped role=%s issue=%d why=%s (the files stay in the worktree)\n", role, issue, saveWhy(err))
	case x.saved.State == lanes.SaveDone:
		fmt.Fprintf(stderr, "talos:unfinished saved role=%s issue=%d ref=%s commit=%s\n", role, issue, x.saved.Ref, x.saved.Commit)
	}
}

// saveWhy is one word for a failed save; never a path or provider text.
func saveWhy(err error) string {
	switch msg := err.Error(); {
	case strings.Contains(msg, "still writing"):
		return "stage-writing"
	case strings.Contains(msg, "remains in checkout"):
		return "not-savable"
	}
	return "save-failed"
}
