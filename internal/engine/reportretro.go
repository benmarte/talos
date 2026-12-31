package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/runner"
)

func (e *Engine) bindRetro(ctx context.Context, env *analytics.Env) {
	env.RunRetro = func(base analytics.Env, args []string, stdout, stderr io.Writer) int {
		if e.mergeReadOnly() {
			return reportStop(stdout, "result-readonly", 1)
		}
		if ctx.Err() != nil {
			return reportStop(stdout, "interrupted", 130)
		}
		enabled, _ := e.Config.Get("retro.propose")
		base.ProposeEnabled = enabled == true
		s := retroSession{e: e, ctx: ctx}
		defer s.close()
		code := s.backend().Run(base, args, stdout, stderr)
		if ctx.Err() != nil {
			return reportStop(stdout, "interrupted", 130)
		}
		return code
	}
}

// A session owns the interval from the live deduplication read to the last
// filing receipt. The model normally runs before we contend for this lock.
type retroSession struct {
	e         *Engine
	ctx       context.Context
	dir       string
	root      *os.Root
	lock      *os.File
	ledger    *os.File
	size      int64
	separator string
}

func (s *retroSession) backend() *analytics.RetroBackend {
	return &analytics.RetroBackend{Generate: s.generate, Lock: s.readLedger, File: s.file, Append: s.appendLine, Now: time.Now}
}

func (s *retroSession) allowed() error {
	if s.e.mergeReadOnly() || len(s.e.Config.LoadErrors()) != 0 {
		return os.ErrPermission
	}
	return s.e.checkRoute(s.ctx)
}

func (s *retroSession) generate(task string) (string, error) {
	if err := s.allowed(); err != nil {
		return "", err
	}
	// An absolute events.path alone does not identify an authorized checkout.
	if _, err := events.CommonDir(s.e.Dir); err != nil {
		return "", err
	}
	r, err := s.e.stageRunner()
	if err != nil {
		return "", err
	}
	// Resolve the role's actual profile first, then pin the effective model
	// and connection. No fallback may restore a custom CLI or extra tools.
	c, err := r.Config.Primary("retro", false)
	if err != nil {
		return "", err
	}
	a := r.Config.Agents
	if a.Roles["retro"].Profile != "" {
		a = r.Config.Profiles[c.Profile]
	}
	seconds := int(c.Timeout / time.Second)
	a.Roles = map[string]runner.Role{"retro": {Runner: c.Runner, Model: c.Model, Effort: c.Effort, ContextWindow: c.ContextWindow, StageTimeoutS: &seconds}}
	r.Config, err = promptOnlyConnection(a, c.Profile, "retro")
	if err != nil {
		return "", err
	}
	role, err := fs.ReadFile(talos.Assets(), "templates/prompts/retro.md")
	if err != nil {
		return "", err
	}
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "talos-retro-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"TALOS_RESULT_READONLY=1", "TALOS_PROFILE=" + c.Profile, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}
	for _, key := range []string{"PATH", "HOME", "LANG", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CONFIG_DIR"} {
		if value := envValue(s.e.Env, key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	log := stageLog{env: s.e.Env}
	var reply judgeReply
	result, err := r.Run(s.ctx, runner.Request{
		Role: "retro", Task: log.clean(task, len(task)), NativeProgram: program, ProfileText: role,
		Dir: dir, Env: env, Detached: true, Stdout: &reply, CheckPolicy: s.e.checkRoute,
	})
	if err != nil || reply.overflow || result.ExitCode != 0 || result.Mutated != "" || result.Wrote != "" || result.Canceled || len(result.Attempts) != 1 {
		return "", errors.New("retro model failed")
	}
	attempt := result.Attempts[0]
	if !attempt.Launched || attempt.GroupAlive || attempt.TimedOut || attempt.Canceled || attempt.ExitCode != 0 || log.laneSecret(reply.text.String()) {
		return "", errors.New("unsafe retro reply")
	}
	return reply.text.String(), s.allowed()
}

const (
	retroLedger = "retro-proposals.jsonl"
	retroLast   = "retro-last.json"
	retroLock   = "retro.lock"
)

func (s *retroSession) close() {
	if s.ledger != nil {
		s.ledger.Close()
	}
	if s.lock != nil {
		s.lock.Close()
	}
	if s.root != nil {
		s.root.Close()
	}
	s.ledger, s.lock, s.root = nil, nil, nil
}

func retroOwned(info os.FileInfo) bool {
	return info.Mode().Perm()&0o022 == 0 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func (s *retroSession) current(name string, f *os.File) bool {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !retroOwned(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false
	}
	named, err := s.root.Lstat(name)
	if err != nil || !os.SameFile(named, info) {
		return false
	}
	dir, err := s.root.Stat(".")
	if err != nil || !retroOwned(dir) {
		return false
	}
	live, err := os.Lstat(s.dir)
	return err == nil && os.SameFile(dir, live)
}

func (s *retroSession) open(name string, flags int) (*os.File, error) {
	if info, err := s.root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, os.ErrPermission
	}
	f, err := s.root.OpenFile(name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	if !s.current(name, f) {
		f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}

func (s *retroSession) acquire() error {
	if err := s.allowed(); err != nil {
		return err
	}
	if s.lock != nil {
		return nil
	}
	common, err := events.CommonDir(s.e.Dir)
	if err != nil {
		return err
	}
	log, err := s.e.eventLogPath()
	if err != nil {
		return err
	}
	s.dir = filepath.Join(common, "talos")
	for _, name := range []string{retroLedger, retroLast, retroLock} {
		if log == filepath.Join(s.dir, name) {
			return os.ErrPermission
		}
	}
	base, err := benchDirectory(common)
	if err != nil {
		return err
	}
	defer base.Close()
	if info, err := base.Stat("."); err != nil || !retroOwned(info) {
		return os.ErrPermission
	}
	if err := base.Mkdir("talos", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := base.Lstat("talos")
	if err != nil || !info.IsDir() || !retroOwned(info) {
		return os.ErrPermission
	}
	s.root, err = base.OpenRoot("talos")
	if err != nil {
		return err
	}
	if pinned, err := s.root.Stat("."); err != nil || !os.SameFile(info, pinned) {
		return os.ErrPermission
	}
	s.lock, err = s.open(retroLock, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	return syscall.Flock(int(s.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// Read the same descriptor that will receive the next record. If the ledger
// is absent, delay its exclusive creation until there is an issue to file.
func (s *retroSession) readLedger() ([]analytics.Event, error) {
	if err := s.acquire(); err != nil {
		return nil, err
	}
	f, err := s.open(retroLedger, os.O_RDWR|os.O_APPEND)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.ledger = f
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s.size = info.Size()
	var rows []analytics.Event
	scanner := bufio.NewScanner(io.NewSectionReader(f, 0, s.size))
	scanner.Buffer(nil, events.MaxRowBytes)
	for scanner.Scan() {
		if row, ok := events.ParseRow(scanner.Bytes()); ok {
			rows = append(rows, row)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if s.size > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], s.size-1); err != nil {
			return nil, err
		}
		if last[0] != '\n' {
			s.separator = "\n"
		}
	}
	return rows, nil
}

func (s *retroSession) writable() error {
	if !s.current(retroLock, s.lock) {
		return os.ErrPermission
	}
	if s.ledger == nil {
		var err error
		s.ledger, err = s.open(retroLedger, os.O_RDWR|os.O_CREATE|os.O_EXCL|os.O_APPEND)
		return err
	}
	info, err := s.ledger.Stat()
	if err != nil || info.Size() != s.size || !s.current(retroLedger, s.ledger) {
		return os.ErrPermission
	}
	return nil
}

func (s *retroSession) appendLine(line string) error {
	// Do not lose an already completed provider write to a late cancellation.
	if err := s.writable(); err != nil {
		return err
	}
	n, err := s.ledger.WriteString(s.separator + line + "\n")
	if err != nil {
		return err
	}
	s.size += int64(n)
	s.separator = ""
	return s.ledger.Sync()
}

func (s *retroSession) file(title, body string) (*int64, error) {
	log := stageLog{env: s.e.Env}
	if log.laneSecret(title) || log.laneSecret(body) || s.e.Gate == nil {
		return nil, os.ErrPermission
	}
	// create-issue takes a file on every transport. Never trust a checkout
	// path or ask a provider to interpret the model's output as arguments.
	dir, err := os.MkdirTemp("", "talos-proposal-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "body.md")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return nil, err
	}
	if err := s.allowed(); err != nil {
		return nil, err
	}
	if err := s.writable(); err != nil {
		return nil, err
	}
	out, err := s.e.Gate.Do(s.ctx, "create-issue", []string{title, path}, nil)
	if err != nil {
		return nil, err
	}
	return retroIssue(out), nil
}

var (
	retroIssueURL = regexp.MustCompile(`/(?:issues|edit)/([0-9]+)\b`)
	retroIssueID  = regexp.MustCompile(`(?m)^[ \t]*([0-9]+)[ \t\r]*$`)
)

func retroIssue(out []byte) *int64 {
	var id int64
	var obj map[string]json.RawMessage
	if json.Unmarshal(out, &obj) == nil {
		field, ok := obj["number"]
		if !ok {
			field = obj["id"]
		}
		if json.Unmarshal(field, &id) != nil || id <= 0 {
			return nil
		}
	} else if json.Valid(out) {
		// A bare number is the file tracker's reply. Never mine arbitrary
		// JSON strings or arrays for URLs or other numbers.
		if json.Unmarshal(out, &id) != nil || id <= 0 {
			return nil
		}
	} else {
		matches := retroIssueURL.FindAllSubmatch(out, -1)
		if len(matches) == 0 {
			matches = retroIssueID.FindAllSubmatch(out, -1)
		}
		if len(matches) == 0 {
			return nil
		}
		var err error
		id, err = strconv.ParseInt(string(matches[len(matches)-1][1]), 10, 64)
		if err != nil || id <= 0 {
			return nil
		}
	}
	return &id
}

// retroEveryMerges is called after run_end. Claim the count under the same
// cross-worktree lock used by manual retros, before any model or host call.
func (e *Engine) retroEveryMerges(ctx context.Context, stdout, stderr io.Writer) int {
	v, _ := e.Config.Get("retro.every_merges")
	every, _ := v.(int64)
	if every <= 0 {
		return 0
	}
	s := retroSession{e: e, ctx: ctx}
	defer s.close()
	if s.allowed() != nil {
		return 1
	}
	path, err := e.eventLogPath()
	if err != nil {
		return 1
	}
	log, err := readReportLog(path)
	if err != nil {
		return 1
	}
	env := analytics.Env{Log: log, Repo: e.reportRepo(ctx)}
	total := int64(len(analytics.Merges(log, env.Repo, analytics.RetroWindow{})))
	if total < every {
		return 0
	}
	due, err := s.claim(total, every)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return 0 // another lane has the retro lock
	}
	if err != nil {
		fmt.Fprintln(stderr, "retro: could not claim the merge interval")
		return 1
	}
	if !due {
		return 0
	}
	e.bindReportHistory(ctx, &env)
	if code := s.backend().Compare(env, stdout, stderr); code != 0 {
		return code
	}
	enabled, _ := e.Config.Get("retro.propose")
	if enabled != true {
		return 0
	}
	// Release the comparison lock before asking the model. The next live
	// ledger read will see any manual filings made while it was running.
	s.close()
	e.bindRetro(ctx, &env)
	return analytics.Run(env, "retro", []string{"--propose"}, stdout, stderr)
}

func (s *retroSession) claim(total, every int64) (bool, error) {
	if err := s.acquire(); err != nil {
		return false, err
	}
	var last struct {
		Merged *int64 `json:"merged"`
	}
	f, err := s.open(retroLast, os.O_RDONLY)
	if err == nil {
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, 4097))
		if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &last) != nil || last.Merged == nil || *last.Merged < 0 {
			return false, errors.New("invalid retro merge count")
		}
		if total-*last.Merged < every {
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if !s.current(retroLock, s.lock) {
		return false, os.ErrPermission
	}
	tmp, err := os.CreateTemp(s.dir, ".retro-last-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintf(tmp, "{\"merged\":%d,\"ts\":%q}\n", total, time.Now().UTC().Format(time.RFC3339))
	if err := errors.Join(err, tmp.Close()); err != nil {
		return false, err
	}
	if err := s.allowed(); err != nil {
		return false, err
	}
	if !s.current(retroLock, s.lock) || f != nil && !s.current(retroLast, f) {
		return false, os.ErrPermission
	}
	if f == nil {
		if _, err := s.root.Lstat(retroLast); !errors.Is(err, os.ErrNotExist) {
			return false, os.ErrPermission
		}
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, retroLast)); err != nil {
		return false, err
	}
	return true, nil
}
