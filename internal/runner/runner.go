// Package runner runs one Talos stage through a headless agent CLI. It resolves
// the connection of a role, builds the prompt from the role's profile, runs the
// CLI by argument vector in a process group of its own, collects its usage and,
// when a provider fails, goes on to the next connection, but never after an
// attempt that may have written something. It also bounds single commands and
// paces work with host-wide admission slots.
//
// The behavior and the files on disk are those of pipeline-agent.sh,
// pipeline-bounded.sh and pipeline-admission.py in Talos v0.29.0.
package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Exit statuses with a meaning of their own. Any other is the runner's.
const (
	ExitUsage         = 2   // the request itself is wrong
	ExitIneligible    = 4   // the connection or a parallel child cannot be used
	ExitUnavailable   = 69  // every connection failed, or a retry was refused
	ExitProvider      = 75  // any runner's own word for a provider error
	ExitGaveUp        = 76  // no slot or provider yet: nothing ran, ask again
	ExitConfigMutated = 78  // the stage changed the pipeline's configuration
	ExitTimeout       = 124 // the stage timeout ended the runner
)

// ID names a kind of runner.
type ID string

// The supported runners.
const (
	Claude      ID = "claude"
	Pi          ID = "pi"
	Codex       ID = "codex"
	Gemini      ID = "gemini"
	Antigravity ID = "antigravity"
	Custom      ID = "custom"
)

// Valid reports whether id is a supported runner.
func (id ID) Valid() bool {
	return slices.Contains([]ID{Claude, Pi, Codex, Gemini, Antigravity, Custom}, id)
}

// program is the CLI that the runner needs on PATH.
func (id ID) program() string {
	if id == Antigravity {
		return "agy"
	}
	return string(id)
}

// Role holds the agents.roles.<role> keys. A zero value is unset.
type Role struct {
	// Profile borrows the connection of another profile for this role: its
	// runner, command, arguments, model, effort, context window and API credits.
	Profile              string
	Runner               ID
	RunnerCmd            string
	Model                string
	Effort               string
	RestampModel         string
	RestampEffort        string
	ContextWindow        int
	StageTimeoutS        *int // 0 is no timeout
	Fallback             []string
	ClaudeAllowedTools   []string
	ClaudePermissionMode string
}

// Agents holds the agents.* keys of one resolved view: either the active
// configuration, or one profile laid over the base. A zero value is unset.
type Agents struct {
	Runner               ID // unset is Claude
	RunnerCmd            string
	RunnerArgs           []string
	Model                string
	ModelFrom            string // a /v1/models address for a model of "" or "auto"
	ModelMatch           string
	Effort               string
	RestampModel         string
	RestampEffort        string
	ContextWindow        int
	StageTimeoutS        *int // 0 is no timeout
	Fallback             []string
	ProviderDownS        int   // unset is 900
	CaptureUsage         *bool // unset is true
	ClaudeAPICredits     bool
	ClaudeAllowedTools   []string
	ClaudePermissionMode string
	Roles                map[string]Role
	// Unusable says why this harness cannot use the profile. "" is usable.
	Unusable string
}

// Config is the agents configuration that stages resolve their connections from.
type Config struct {
	Agents   Agents            // the active view, with the active profile laid over it
	Profile  string            // the active profile's name, "" for none
	Profiles map[string]Agents // every profile's resolved view
	Operator []string          // the runner commands that the user-level file holds
}

// Connection is what one attempt runs on.
type Connection struct {
	Entry         string // the agents.fallback entry, "" for the primary
	Profile       string // the profile that provides it, "" for none
	Runner        ID
	Command       string // agents.runner_cmd, for a custom runner
	Operator      bool   // Command is the operator's own, so it may use a shell
	Args          []string
	Model         string
	Effort        string
	ContextWindow int
	Timeout       time.Duration // 0 is none
	Skip          string        // why the entry cannot be tried, "" when it can

	restampEffort string
	modelFrom     string
	modelMatch    string
	credits       bool
	gatewayModel  bool // Model came from modelFrom
}

// Account names the connection where its health and its slots are kept:
// profile:<name>:<runner> or bare:<runner>.
func (c Connection) Account() string {
	if c.Profile != "" {
		return "profile:" + c.Profile + ":" + string(c.Runner)
	}
	return "bare:" + string(c.Runner)
}

func (c Connection) label() string { return cmp.Or(c.Entry, string(c.Runner)) }

func stageTimeout(role string, seconds ...*int) time.Duration {
	for _, value := range seconds {
		if value != nil {
			return time.Duration(*value) * time.Second
		}
	}
	if role == "developer" {
		return 6 * time.Hour
	}
	return 2 * time.Hour
}

// Primary resolves the connection of a role: its own keys first, then those of
// the profile that it borrows, or else the active view's. With restamp, the
// restamp_model and restamp_effort keys come before the model and the effort.
func (c Config) Primary(role string, restamp bool) (Connection, error) {
	base, own := c.Agents, c.Agents.Roles[role]
	view, theirs := base, Role{}
	if own.Profile != "" {
		profile, ok := c.Profiles[own.Profile]
		if !ok {
			return Connection{}, refusal(ExitIneligible, "role-profile-unknown", "role=%s name=%s", role, own.Profile)
		}
		if profile.Unusable != "" {
			return Connection{}, refusal(ExitIneligible, "role-profile-unusable", "role=%s profile=%s detail=%s",
				role, own.Profile, profile.Unusable)
		}
		view, theirs = profile, profile.Roles[role]
	}
	primary := Connection{
		Profile:       cmp.Or(own.Profile, c.Profile),
		Runner:        cmp.Or(own.Runner, theirs.Runner, view.Runner, Claude),
		Command:       cmp.Or(own.RunnerCmd, theirs.RunnerCmd, view.RunnerCmd),
		Args:          view.RunnerArgs,
		Model:         cmp.Or(own.Model, theirs.Model, view.Model),
		Effort:        cmp.Or(own.Effort, theirs.Effort, view.Effort),
		ContextWindow: cmp.Or(own.ContextWindow, theirs.ContextWindow, view.ContextWindow),
		Timeout:       stageTimeout(role, own.StageTimeoutS, base.StageTimeoutS),
		modelFrom:     view.ModelFrom,
		modelMatch:    view.ModelMatch,
		credits:       view.ClaudeAPICredits,
	}
	if restamp {
		primary.Model = cmp.Or(own.RestampModel, base.RestampModel, primary.Model)
		primary.restampEffort = cmp.Or(own.RestampEffort, base.RestampEffort)
	}
	if !primary.Runner.Valid() {
		return Connection{}, refusal(1, "unknown-runner", "agents.runner=%q role=%s", primary.Runner, role)
	}
	return c.operator(primary), nil
}

// Fallbacks resolves the role's agents.fallback chain, or else the global one.
// An entry that names a profile brings that profile's whole connection. A bare
// runner brings only its own defaults. The notes name the entries left out
// because they are the primary itself.
func (c Config) Fallbacks(role string, primary Connection) (chain []Connection, notes []string) {
	own := c.Agents.Roles[role]
	entries := own.Fallback
	if len(entries) == 0 {
		entries = c.Agents.Fallback
	}
	for _, entry := range entries {
		profile, isProfile := c.Profiles[entry]
		if entry == "" {
			continue
		}
		if entry == string(primary.Runner) && !isProfile {
			notes = append(notes, fmt.Sprintf("agents.fallback lists the primary runner '%s' (role=%s) -- dropped", entry, role))
			continue
		}
		if entry == primary.Profile {
			notes = append(notes, fmt.Sprintf("agents.fallback lists the active profile '%s' (role=%s) -- dropped", entry, role))
			continue
		}
		var next Connection
		if isProfile {
			theirs := profile.Roles[role]
			next = Connection{
				Profile:       entry,
				Runner:        cmp.Or(theirs.Runner, profile.Runner, Claude),
				Command:       cmp.Or(theirs.RunnerCmd, profile.RunnerCmd),
				Args:          profile.RunnerArgs,
				Model:         cmp.Or(theirs.Model, profile.Model),
				Effort:        cmp.Or(theirs.Effort, profile.Effort),
				ContextWindow: cmp.Or(theirs.ContextWindow, profile.ContextWindow),
				Timeout:       stageTimeout(role, theirs.StageTimeoutS, profile.StageTimeoutS),
				Skip:          profile.Unusable,
				modelFrom:     profile.ModelFrom,
				modelMatch:    profile.ModelMatch,
				credits:       profile.ClaudeAPICredits,
			}
		} else {
			next = Connection{
				Runner:        ID(entry),
				Command:       primary.Command,
				Effort:        primary.Effort,
				ContextWindow: primary.ContextWindow,
				Timeout:       primary.Timeout,
				restampEffort: primary.restampEffort,
				credits:       primary.credits,
			}
		}
		if !next.Runner.Valid() && next.Skip == "" {
			next.Skip = "unknown-runner"
		}
		next.Entry = entry
		chain = append(chain, c.operator(next))
	}
	return chain, notes
}

// Error is a stage that was refused before any runner started.
type Error struct {
	Code   int // the exit status
	Reason string
	Detail string
}

func (e *Error) Error() string {
	return strings.TrimSpace("pipeline-agent: reason=" + e.Reason + " " + e.Detail)
}

func refusal(code int, reason, format string, args ...any) *Error {
	return &Error{Code: code, Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// Role profiles.

var roleName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// FindRoleProfile returns the role definition that a stage in dir uses. The
// checkout's .claude/agents comes first, then its .agents/talos/agents, which is
// never read through a symbolic link, then the install's agents. The threat role
// falls back to the install's security profile.
func FindRoleProfile(dir, install, role string) (string, error) {
	if !roleName.MatchString(role) {
		return "", refusal(ExitUsage, "invalid-role", "%q (lowercase letters, digits and '-' only, starting with a letter)", role)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", refusal(1, "bad-directory", "%v", err)
	}
	neutral := filepath.Join(dir, ".agents", "talos", "agents", role+".md")
	for path := neutral; len(path) > len(dir); path = filepath.Dir(path) {
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
			neutral = ""
			break
		}
	}
	paths := []string{filepath.Join(dir, ".claude", "agents", role+".md"), neutral}
	if install != "" {
		names := []string{role + ".md"}
		if role == "threat" {
			names = append(names, "security.md")
		}
		for _, name := range names {
			paths = append(paths, filepath.Join(install, "agents", name), filepath.Join(install, "..", "agents", name),
				filepath.Join(install, ".claude", "agents", name))
		}
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", refusal(1, "role-definition-not-found", "role=%s", role)
}

// BaseRoleProfile returns the text of the role definition for a stage that
// judges a pull request: the checkout's own as origin's branch holds it, which
// is fetched first, else the install's. Nothing is read from the working tree,
// which may be on the head of that pull request. Write the text to a file and
// pass it as Request.RoleProfile.
func BaseRoleProfile(ctx context.Context, dir, install, role, branch string) (string, error) {
	if !roleName.MatchString(role) || branch == "" || strings.HasPrefix(branch, "-") {
		return "", refusal(ExitUsage, "invalid-role", "role=%q branch=%q", role, branch)
	}
	env, ref := os.Environ(), "refs/remotes/origin/"+branch
	if _, code := git(ctx, dir, env, "", "fetch", "--quiet", "origin", "+refs/heads/"+branch+":"+ref); code != 0 {
		return "", refusal(1, "base-profile-unread", "cannot fetch %s from origin", branch)
	}
	for _, path := range []string{".claude/agents/" + role + ".md", ".agents/talos/agents/" + role + ".md"} {
		entry, code := git(ctx, dir, env, "", "ls-tree", "--full-tree", ref, "--", path)
		if code != 0 {
			return "", refusal(1, "base-profile-unread", "cannot read %s on origin/%s", path, branch)
		}
		// Only a regular file: a link, a directory or a submodule is passed over.
		fields := strings.Fields(entry)
		if len(fields) < 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		text, code := git(ctx, dir, env, "", "cat-file", "blob", fields[2])
		if code != 0 {
			return "", refusal(1, "base-profile-unread", "cannot read %s on origin/%s", path, branch)
		}
		return text, nil
	}
	names := []string{role + ".md"}
	if role == "threat" {
		names = append(names, "security.md")
	}
	for _, name := range names {
		if data, err := os.ReadFile(filepath.Join(install, "agents", name)); err == nil && filepath.IsAbs(install) {
			return string(data), nil
		}
	}
	return "", refusal(1, "role-definition-not-found", "role=%s", role)
}

// BuildPrompt joins what a stage reads: the context blocks, the role definition
// without its YAML frontmatter, a separator, the note on saved work and the task,
// byte for byte.
func BuildPrompt(profile string, context []string, note, task string) string {
	var prompt strings.Builder
	for _, block := range context {
		if block = strings.TrimRight(block, "\n"); block != "" {
			prompt.WriteString(block + "\n")
		}
	}
	prompt.WriteString(roleBody(profile) + "\n\n---\n\n")
	if note != "" {
		prompt.WriteString(note + "\n\n")
	}
	prompt.WriteString(task)
	return prompt.String()
}

func roleBody(profile string) string {
	var body []string
	front := false
	for i, line := range strings.Split(profile, "\n") {
		switch {
		case line == "---" && (i == 0 || front):
			front = i == 0
		case !front:
			body = append(body, line)
		}
	}
	return strings.TrimRight(strings.Join(body, "\n"), "\n")
}

// Runner runs the stages of one project.
type Runner struct {
	Config Config
	// Install is the root of the Talos install, with its agents, scripts and
	// templates.
	Install string
	// Providers limits driven stages by provider account.
	Providers Providers
	// Verify, DocsPaths and Browser are the verify commands, docs.paths and
	// whether qa.browser is playwright. They shape a claude stage's permissions.
	Verify    []string
	DocsPaths []string
	Browser   bool
	// CreditsKey is the key of the plan's API credits. Where a connection has
	// claude_api_credits, its claude child alone gets the key.
	CreditsKey string
	// ModelToken is the bearer token for ModelFrom addresses.
	ModelToken string
	// Checkpoint saves a developer's or docs stage's work. It is called before
	// another connection takes over, and after a signal killed the agent.
	Checkpoint func(context.Context, Checkpoint) error
	// Observe gets every event as it happens, on the goroutine of Run.
	Observe func(Event)
}

// Checkpoint asks for the work in a checkout to be saved.
type Checkpoint struct {
	Dir    string
	Role   string
	Issue  int
	Killed bool // the agent was killed: save locally, push nothing
	// DriverSaves is true when no connection is left to take over and the driver
	// that asked for this stage saves the work itself. A checkpoint is then needed
	// only for a checkout that its save does not cover.
	DriverSaves bool
}

// Event is one step of a stage.
type Event struct {
	Kind    EventKind
	Attempt Attempt // for EventLaunch and EventAttempt
	From    string  // for EventFailover
	To      string  // for EventFailover
	Reason  string  // for EventFailover and EventRefused
	// WritesFile is available to the observer during EventAttempt only.
	WritesFile string
}

// EventKind says what an Event reports.
type EventKind string

const (
	EventLaunch   EventKind = "launch"   // a runner is about to start
	EventAttempt  EventKind = "attempt"  // a runner ended
	EventFailover EventKind = "failover" // another connection takes over
	EventRefused  EventKind = "refused"  // no retry: something may have been written
)

// Request is one stage.
type Request struct {
	Role string
	Task string
	// Context holds blocks that come before the role definition, headings
	// included, such as the output of hooks.pre_dispatch.
	Context   []string
	SavedNote string // tells the agent about saved work that was put back
	Issue     int    // 0 is none
	Dir       string // the checkout, "" is the current directory
	Env       []string
	// RoleProfile is a role definition that the caller has pinned. It must be a
	// regular file. "" uses FindRoleProfile.
	RoleProfile string
	// NativeProgram identifies the driver's own executable. Native stages use
	// only the in-memory profile pinned by that driver, never an install on disk.
	NativeProgram string
	ProfileText   []byte
	Restamp       bool
	// Driven is true under `talos run`. The stage then waits for a provider
	// instead of failing on it, and takes provider slots.
	Driven bool
	// BeforeLaunch commits a pending admission once, after acquiring a
	// provider slot. A refusal prevents the runner process from starting.
	BeforeLaunch func(context.Context) error
	// Detached stages never change their provider, profile or billing pool.
	Detached bool
	// Parallel restricts the stage to a read-only judge next to others.
	Parallel *Parallel
	// Models holds the ModelFrom answers that a run has pinned, by profile name,
	// "-" being the active view. Nil asks the gateway.
	Models map[string]string
	// GuardFiles are the configuration files that the stage must not change.
	GuardFiles []string
	baseline   []string
	// GuardAllows may accept a change to one of them, such as a checkout of a
	// commit that existed before the stage. Nil accepts none.
	GuardAllows func(path string) bool
	// GuardView names a guarded file that is the same but no longer gives this
	// checkout the same settings, or "". Nil checks the files alone.
	GuardView func() string
	// CheckPolicy revalidates a sealed run before and after each command.
	CheckPolicy func(context.Context) error
	Stdout      io.Writer // the final attempt's output only
	Stderr      io.Writer // every attempt's, and the talos: markers
}

// Parallel is what the caller vouches for on a parallel judge.
type Parallel struct {
	ReadOnly      bool
	ResultContext string
	Hooks         bool // hooks are configured
	Observers     bool // observers are configured
}

// Attempt is one runner call.
type Attempt struct {
	Index    int // from 1
	Runner   ID
	Account  string
	Model    string // configured, else reported, "" when unknown
	Effort   string
	Pool     string // "api" or "plan" with API credits, else ""
	Usage    Usage
	ExitCode int
	Class    Class
	Detail   string
	Launched bool // false: it was refused before anything ran
	TimedOut bool
	Canceled bool
	// GroupAlive is true when the runner left a process behind.
	GroupAlive bool
	Started    time.Time
	Elapsed    time.Duration

	// Provider and RouteSource are closed words (see Connection.Route), set
	// where the launch's environment is final; "" when nothing was launched.
	Provider    string
	RouteSource string
	ModelSource string // "configured" or "reported", "" with no model
	// ReportedModel is the model that the runner's usage named when it differs
	// from the configured one; with several models in the report, the busiest,
	// and ReportedModels says how many there were.
	ReportedModel  string
	ReportedModels int
	// PromptBytes is the size of the prompt handed to the runner, set only when
	// the runner actually started; nil means no launch, so unknown, never zero.
	// Only the size is kept, never the text or a digest of it.
	PromptBytes *int64
	// Turns is the turn count that a turn-limit attempt reported, and
	// TurnLimit the --max-turns it was given; each is nil when unknown, and
	// neither is ever copied from the other.
	Turns, TurnLimit *int64
}

// Result is a finished stage.
type Result struct {
	ExitCode int
	Class    Class
	Detail   string
	Attempts []Attempt
	Elapsed  time.Duration
	Canceled bool
	// Refused says why a failed provider was not followed by another attempt:
	// wrote:<verbs>, write-log-unreadable or stage-writing.
	Refused string
	// Wrote guards a driver-level retry even when the agent exited zero.
	Wrote string
	// Mutated is the configuration file that the stage changed.
	Mutated string
	// Quota is set when the stage ended because its provider ran out of quota.
	Quota *QuotaReset
	// Wait is set with ExitGaveUp: no connection could start.
	Wait *ProviderWait
	// FailedOutput is a file with the end of a failed claude attempt's output.
	FailedOutput string
	// FailedStderr is the end of the last failed attempt's stderr, any runner.
	// It may hold a provider's or a credential's text: never print or store
	// it; only classify it (control.Driver.RunnerFailed, #1724).
	FailedStderr []byte
}

// stage is one Run.
type stage struct {
	r       *Runner
	ctx     context.Context
	req     Request
	dir     string
	env     []string
	tmp     string
	prompt  string
	common  string // the common Git directory, "" outside a repository
	primary Connection
	chain   []Connection
	marks   DownMarks
	groups  []int // of runners that left a process behind
	models  map[string]error
	ids     map[string]string
	noticed bool
	result  Result
}

// Run runs one stage to its end. The error is an *Error when the stage was
// refused before anything ran, and the cause of ctx when that ended the stage.
// A runner that fails is not an error: ExitCode, Class and Attempts tell.
//
// The runner has a process group of its own, so a Ctrl-C does not reach it. End
// ctx on a signal instead: that stops the whole group.
func (r *Runner) Run(ctx context.Context, req Request) (Result, error) {
	s := &stage{r: r, ctx: ctx, req: req, models: make(map[string]error), ids: make(map[string]string)}
	if s.req.Stdout == nil {
		s.req.Stdout = io.Discard
	}
	if s.req.Stderr == nil {
		s.req.Stderr = io.Discard
	}
	defer func() {
		if s.tmp != "" {
			_ = os.RemoveAll(s.tmp)
		}
	}()
	err := s.prepare()
	if err == nil {
		err = s.run()
	}
	var refused *Error
	if errors.As(err, &refused) {
		s.say("%s", refused.Error())
		s.result.ExitCode = refused.Code
	}
	return s.result, err
}

func (s *stage) say(format string, args ...any) {
	fmt.Fprintf(s.req.Stderr, format+"\n", args...)
}

func (s *stage) warn(format string, args ...any) {
	s.say("pipeline-agent: [warn] %s (role=%s)", fmt.Sprintf(format, args...), s.req.Role)
}

func (s *stage) observe(event Event) {
	if s.r.Observe != nil {
		s.r.Observe(event)
	}
}

// prepare does everything that can refuse the stage before a runner starts.
func (s *stage) prepare() error {
	req := &s.req
	if req.Role == "" || req.Task == "" {
		return refusal(ExitUsage, "usage", "a role and a task are needed")
	}
	if req.Issue < 0 {
		return refusal(ExitUsage, "usage", "the issue must be a positive number")
	}
	var err error
	if s.dir, err = filepath.Abs(req.Dir); err != nil {
		return refusal(1, "bad-directory", "%v", err)
	}
	req.GuardFiles = slices.Clone(req.GuardFiles)
	for i, file := range req.GuardFiles {
		if !filepath.IsAbs(file) {
			req.GuardFiles[i] = filepath.Join(s.dir, file)
		}
	}
	issue := ""
	if req.Issue > 0 {
		issue = strconv.Itoa(req.Issue)
	}
	env := req.Env
	if env == nil {
		env = os.Environ()
	}
	// None of these belongs to the agent, nor to a stage nested inside it.
	env = unsetenv(env, "TALOS_SHAPE", "TALOS_PARALLEL_CHILD", "TALOS_ROLE_PROFILE", "TALOS_RUN_SAVES",
		"TALOS_USAGE_FILE", "_STAGE_MARK", "_STAGE_OWNER", "_CR_KEY")
	env = setenv(env, "PWD", s.dir)
	env = setenv(env, "TALOS_ROLE", req.Role)
	env = setenv(env, "TALOS_ISSUE_NUMBER", issue)
	s.env = setenv(env, "TALOS_WORKTREE_PATH", s.dir)

	if s.primary, err = s.r.Config.Primary(req.Role, req.Restamp); err != nil {
		return err
	}
	var notes []string
	s.chain, notes = s.r.Config.Fallbacks(req.Role, s.primary)
	if req.Parallel != nil {
		if why := s.parallelRefusal(); why != "" {
			return refusal(ExitIneligible, "parallel-ineligible", "detail=%s", why)
		}
	}
	text := req.ProfileText
	if req.NativeProgram != "" {
		if !filepath.IsAbs(req.NativeProgram) || hasControl(req.NativeProgram) || roleBody(string(text)) == "" {
			return refusal(1, "role-profile", "missing pinned native profile or executable")
		}
	} else {
		profile := req.RoleProfile
		if profile == "" {
			if profile, err = FindRoleProfile(s.dir, s.r.Install, req.Role); err != nil {
				return err
			}
		} else if info, err := os.Lstat(profile); err != nil || !info.Mode().IsRegular() {
			return refusal(1, "role-profile", "the pinned role profile is not a regular file: %s", profile)
		}
		text, err = os.ReadFile(profile)
		if err != nil {
			return refusal(1, "role-profile", "%v", err)
		}
	}
	if s.r.Config.Agents.Roles[req.Role].Profile != "" && s.primary.Runner != Custom && s.unavailable(s.primary) {
		return refusal(ExitIneligible, "role-profile-unusable", "role=%s profile=%s detail=runner-%s-not-on-path",
			req.Role, s.primary.Profile, s.primary.Runner)
	}
	s.say("talos:runner role=%s runner=%s timeout_s=%s", req.Role, s.primary.Runner, seconds(s.primary.Timeout))
	for _, note := range notes {
		s.say("pipeline-agent: %s", note)
	}

	if s.tmp, err = os.MkdirTemp("", "talos-stage."); err != nil {
		return refusal(1, "no-temp-dir", "%v", err)
	}
	// A file, which every attempt opens again. A pipe would end a writer whose
	// child exits early.
	s.prompt = BuildPrompt(string(text), req.Context, req.SavedNote, req.Task)
	if err := os.WriteFile(filepath.Join(s.tmp, "prompt"), []byte(s.prompt), 0o600); err != nil {
		return refusal(1, "prompt-unwritten", "%v", err)
	}
	if common, err := commonDir(s.ctx, s.dir, s.env); err == nil {
		s.common = common
		s.marks.Path = filepath.Join(filepath.Dir(common), ".talos", "providers.json")
	}
	return nil
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }

var resultContext = regexp.MustCompile(`^[a-f0-9]{40}:spec-[a-f0-9]{16}:[a-f0-9]{64}:[a-f0-9]{64}$`)

// parallelRefusal says why a parallel judge cannot run, or nothing. A setting
// that the restricted child would have to ignore refuses it.
func (s *stage) parallelRefusal() string {
	agents, own, p := s.r.Config.Agents, s.r.Config.Agents.Roles[s.req.Role], s.req.Parallel
	isSet := func(name string) bool { return getenv(s.env, name) != "" }
	switch {
	case !slices.Contains([]string{"reviewer", "security", "adversarial"}, s.req.Role):
		return "role"
	case !p.ReadOnly:
		return "readonly"
	case !resultContext.MatchString(p.ResultContext):
		return "result-context"
	case s.req.RoleProfile == "" && len(s.req.ProfileText) == 0:
		return "role-profile"
	case s.primary.Runner != Claude || s.unavailable(s.primary):
		return "runner"
	case len(s.primary.Args) > 0:
		return "runner-args"
	case slices.ContainsFunc([]string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}, isSet) || claudeGateway(s.dir, s.env, s.primary.Args):
		return "gateway"
	case len(s.chain) > 0:
		return "fallback"
	case s.primary.credits:
		return "api-credits"
	case !s.capturesUsage():
		return "accounting"
	case own.ClaudePermissionMode != "" || agents.ClaudePermissionMode != "":
		return "permission-mode"
	case len(own.ClaudeAllowedTools) > 0 || len(agents.ClaudeAllowedTools) > 0:
		return "allowed-tools"
	case p.Hooks:
		return "hooks"
	case p.Observers:
		return "observers"
	case s.primary.Model == "" || s.primary.Model == "auto" || hasControl(s.primary.Model) ||
		strings.ContainsFunc(s.primary.Model, unicode.IsSpace):
		return "model"
	}
	return ""
}

func (s *stage) capturesUsage() bool {
	capture := s.r.Config.Agents.CaptureUsage
	return capture == nil || *capture
}

// unavailable reports whether a connection's program cannot be started here.
func (s *stage) unavailable(c Connection) bool {
	if c.Runner == Custom {
		return strings.TrimSpace(c.Command) == ""
	}
	_, err := lookPath(c.Runner.program(), s.dir, s.env)
	return err != nil
}

// skip says why a chain entry cannot be attempted, or nothing.
func (s *stage) skip(c Connection) string {
	if c.Skip != "" {
		return c.Skip
	}
	if s.unavailable(c) {
		return "unavailable"
	}
	if c.Runner == Antigravity {
		if err := checkArgument(s.prompt); err != nil {
			return err.Error()
		}
	}
	return ""
}

func (s *stage) run() error {
	marked := false
	if s.marks.Path != "" {
		info, err := os.Stat(s.marks.Path)
		marked = err == nil && info.Size() > 0
	}
	var ready []string
	if marked && (s.req.Driven || len(s.chain) > 0) || s.req.Driven && len(s.r.Providers.Slots) > 0 {
		providers := s.r.Providers
		if !s.req.Driven {
			providers = Providers{}
		}
		accounts, wait, err := providers.Availability(s.marks, s.candidates())
		if err != nil && s.req.Driven {
			return refusal(ExitConfigMutated, "provider-slots", "%v", err)
		}
		if wait != nil && s.req.Driven {
			s.say("pipeline-agent: provider-wait %s", wait)
			s.result.ExitCode, s.result.Wait = ExitGaveUp, wait
			return nil
		}
		ready = accounts
	}

	if s.req.baseline == nil {
		s.req.PinGuard()
	}
	began := time.Now()
	var err error
	if len(s.chain) == 0 {
		err = s.runSingle()
	} else {
		err = s.runChain(ready)
	}
	s.result.Elapsed = time.Since(began)
	if err != nil {
		return err
	}
	if s.result.Canceled {
		return context.Cause(s.ctx)
	}
	s.finish()
	return nil
}

// candidates lists the connections that this stage could start on.
func (s *stage) candidates() []Candidate {
	var list []Candidate
	for i, c := range append([]Connection{s.primary}, s.chain...) {
		if i > 0 && (s.req.Detached || c.Skip != "" || s.unavailable(c)) {
			continue
		}
		model := c.Model
		if s.wantsGateway(c) {
			if pinned := s.req.Models[s.modelOwner(c)]; pinned != "" {
				model = pinned
			}
		}
		if c.Runner == Claude {
			model = cmp.Or(flagValue(c.Args, "--model"), model)
		}
		list = append(list, Candidate{Account: c.Account(), Model: model})
	}
	return list
}

// Models from a gateway.

func (s *stage) wantsGateway(c Connection) bool {
	return c.modelFrom != "" && (c.Model == "" || c.Model == "auto") &&
		(c.Runner != Claude || flagValue(c.Args, "--model") == "")
}

// modelOwner is the name under which a run pins a connection's model.
func (s *stage) modelOwner(c Connection) string {
	if c.Entry != "" {
		return c.Profile
	}
	return cmp.Or(s.r.Config.Agents.Roles[s.req.Role].Profile, "-")
}

// settle resolves what only the attempt itself needs. A connection that is
// marked down is never asked for its models.
func (s *stage) settle(c *Connection) error {
	if s.wantsGateway(*c) {
		id, err := s.gatewayModel(*c)
		if err != nil {
			return refusal(ExitIneligible, "model-resolve-failed", "role=%s why=%v", s.req.Role, err)
		}
		c.Model, c.gatewayModel = id, true
	}
	if _, set := lookupEnv(s.env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"); c.Runner == Claude && !s.noticed &&
		c.ContextWindow == 0 && !set && claudeGateway(s.dir, s.env, c.Args) {
		s.noticed = true
		s.say("talos: notice: claude stage routes to a non-Anthropic endpoint with no agents.context_window set -- long stages will not auto-compact; set agents.context_window (tokens) to cap the window")
	}
	return nil
}

func (s *stage) gatewayModel(c Connection) (string, error) {
	if s.req.Models != nil {
		if id := s.req.Models[s.modelOwner(c)]; id != "" {
			return id, nil
		}
		return "", errors.New("run-model-missing")
	}
	key := c.modelFrom + "\n" + c.modelMatch
	if _, asked := s.models[key]; !asked {
		s.ids[key], s.models[key] = GatewayModel(s.ctx, c.modelFrom, c.modelMatch, s.r.ModelToken)
	}
	return s.ids[key], s.models[key]
}

// The write guard. A stage that may have written anything is never run again.
// Talos's own forge commands append their verb to the journal, and a push moves
// a remote-tracking ref. What cannot be told counts as a write.

type writeGuard struct {
	journal string
	created os.FileInfo
	refs    refSnapshot
	good    bool
}

func (s *stage) openGuard() *writeGuard {
	g := &writeGuard{}
	refs, ok := snapshotRefs(s.ctx, s.dir, s.env)
	g.refs = refs
	if f, err := os.CreateTemp(s.tmp, "writes."); err == nil {
		g.journal = f.Name()
		g.created, err = f.Stat()
		g.good = f.Close() == nil && err == nil && ok
	}
	return g
}

// wrote says why the stage must not run again, or nothing when it is proven
// that the attempts since the guard was opened wrote nothing.
func (s *stage) wrote(g *writeGuard) string {
	if !g.good {
		return "write-log-unreadable"
	}
	verbs, err := journalVerbs(g.journal, g.created)
	if err != nil {
		return "write-log-unreadable"
	}
	slices.Sort(verbs)
	verbs = slices.Compact(verbs)
	if g.refs.pushed(context.WithoutCancel(s.ctx), s.dir, s.env) {
		verbs = append(verbs, "push")
	}
	if len(verbs) > 0 {
		return "wrote:" + strings.Join(verbs, ",")
	}
	if slices.ContainsFunc(s.groups, groupAlive) {
		s.say("pipeline-agent: an earlier attempt may still be writing here; check it before a rerun")
		return "stage-writing"
	}
	return ""
}

// refuse ends the stage where another attempt would have started.
func (s *stage) refuse(a *launched, label, reason string) {
	a.Class, a.Detail, a.ExitCode = ClassRefused, "", ExitUnavailable
	s.result.Refused = reason
	s.say("talos:failover-refused role=%s runner=%s reason=%s", s.req.Role, label, reason)
	s.observe(Event{Kind: EventRefused, From: label, Reason: reason})
}

func (s *stage) failover(from, to, reason string) {
	s.say("talos:failover role=%s from=%s to=%s reason=%s", s.req.Role, from, to, reason)
	s.observe(Event{Kind: EventFailover, From: from, To: to, Reason: reason})
}

// launched is an attempt with its output, which is "" where it was not buffered.
type launched struct {
	Attempt
	stdout, stderr string // files
	raw            []byte // the end of a failed claude attempt's JSON
	turnLimit      *TurnLimit // set when that JSON is a turn-limit result
	writesFile     string
	tail           *tailBuffer // a detached, unbuffered attempt's stderr end
}

// stderrTail is the end of the attempt's stderr, from its file or its tail.
func (a *launched) stderrTail() []byte {
	if a.stderr != "" {
		return []byte(readTail(a.stderr))
	}
	if a.tail != nil {
		return slices.Clone(a.tail.data)
	}
	return nil
}

// tailBuffer keeps the last windowBytes written to it, in memory only.
type tailBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - windowBytes; over > 0 {
		t.data = append(t.data[:0], t.data[over:]...)
	}
	return len(p), nil
}

func (a *launched) quota() bool { return a.Class == ClassProvider && a.Detail == "quota" }

// attemptEnv is the environment of one attempt. What it adds never reaches the
// next one.
func (s *stage) attemptEnv(c Connection, pool string, g *writeGuard) []string {
	env := setenv(s.env, "TALOS_EFFORT", c.Effort)
	if c.Model != "" && !hasControl(c.Model) {
		env = setenv(env, "TALOS_MODEL", c.Model)
	} else {
		env = unsetenv(env, "TALOS_MODEL")
	}
	if c.gatewayModel {
		for _, name := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
			env = setenv(env, name, c.Model)
		}
	}
	if c.Runner == Custom && c.ContextWindow > 0 {
		env = setenv(env, "TALOS_CONTEXT_WINDOW", strconv.Itoa(c.ContextWindow))
	}
	if g != nil {
		env = setenv(env, "TALOS_WRITE_LOG", g.journal)
	}
	switch pool {
	case "api":
		env = setenv(env, "ANTHROPIC_API_KEY", s.r.CreditsKey)
	case "plan":
		env = unsetenv(env, "ANTHROPIC_API_KEY")
	}
	return env
}

// attempt runs one runner once and says what its end means. A buffered one
// keeps its stdout for the caller to replay or to drop.
func (s *stage) attempt(c Connection, pool string, g *writeGuard, buffered bool) *launched {
	a := &launched{Attempt: Attempt{
		Index: len(s.result.Attempts) + 1, Runner: c.Runner, Account: c.Account(), Pool: pool,
		ExitCode: 1, Class: ClassTask, Started: time.Now(),
	}}
	if c.Runner == Claude {
		a.Model = flagValue(c.Args, "--model")
	}
	a.Model = cmp.Or(a.Model, c.Model)
	configured := a.Model
	if !reportedModel.MatchString(a.Model) {
		a.Model = ""
	}
	if a.Model != "" {
		a.ModelSource = "configured"
	}
	stdout, stderr := s.req.Stdout, s.req.Stderr
	if !buffered && s.req.Detached {
		// A detached run has no terminal to keep: copy the end of stderr so
		// that a failure can be classified (#1724). It is never printed.
		a.tail = &tailBuffer{}
		if stderr != nil {
			stderr = io.MultiWriter(stderr, a.tail)
		} else {
			stderr = a.tail
		}
	}
	if buffered {
		a.stdout = filepath.Join(s.tmp, fmt.Sprintf("stdout.%d", a.Index))
		a.stderr = filepath.Join(s.tmp, fmt.Sprintf("stderr.%d", a.Index))
		outFile, outErr := createPrivate(a.stdout)
		errFile, errErr := createPrivate(a.stderr)
		if err := errors.Join(outErr, errErr); err != nil {
			s.say("pipeline-agent: cannot create temp files: %v", err)
			a.stdout, a.stderr = "", ""
			s.record(a, configured)
			return a
		}
		defer outFile.Close()
		defer errFile.Close()
		stdout, stderr = outFile, errFile
	}
	s.checkGuard()
	if s.result.Mutated != "" {
		a.ExitCode = ExitConfigMutated
	} else {
		s.launch(a, c, g, stdout, stderr)
	}
	if a.TimedOut {
		// A killed runner may have left half a line.
		fmt.Fprintf(stderr, "\npipeline-agent: reason=stage-timeout role=%s after_s=%s\n", s.req.Role, seconds(c.Timeout))
	}
	switch {
	case a.TimedOut:
		a.Class, a.Detail = ClassTask, "timeout"
	case a.Canceled:
		a.Class, a.Detail = ClassTask, "canceled"
	case !a.Launched:
		a.Class, a.Detail = ClassTask, ""
	default:
		a.Class, a.Detail = Classify(c.Runner, a.ExitCode, readTail(a.stderr), readTail(a.stdout))
		if a.Class == ClassTask && a.Detail == "" && a.turnLimit != nil {
			a.Detail, a.Usage, a.Turns = "turn-limit", a.turnLimit.Usage, a.turnLimit.Turns
			if n, err := strconv.ParseInt(flagValue(c.Args, "--max-turns"), 10, 64); err == nil && n > 0 {
				a.TurnLimit = &n
			}
		}
	}
	if buffered {
		replay(s.req.Stderr, a.stderr)
	}
	if g != nil {
		a.writesFile = g.journal
		if s.req.Driven && a.ExitCode == 0 {
			s.result.Wrote = s.wrote(g)
		}
	}
	s.record(a, configured)
	return a
}

func (s *stage) record(a *launched, configured string) {
	if a.Model == "" && a.Usage.Model != "" {
		a.ModelSource = "reported"
	}
	if a.Usage.Model != "" && a.Model != "" && a.Usage.Model != a.Model {
		a.ReportedModel = a.Usage.Model
	}
	if a.Usage.Models > 1 {
		a.ReportedModels = a.Usage.Models
	}
	a.Model = cmp.Or(a.Model, a.Usage.Model)
	figure := func(n *int64) string {
		if n == nil {
			return "null"
		}
		return strconv.FormatInt(*n, 10)
	}
	u := a.Usage
	s.say("talos:usage runner=%s tokens=%s input=%s output=%s cache_write=%s cache_read=%s", a.Runner, figure(u.Tokens),
		figure(u.InputTokens), figure(u.OutputTokens), figure(u.CacheWriteTokens), figure(u.CacheReadTokens))
	s.result.Attempts = append(s.result.Attempts, a.Attempt)
	s.result.Canceled = s.result.Canceled || a.Canceled
	s.checkGuard()
	s.observe(Event{Kind: EventAttempt, Attempt: a.Attempt, WritesFile: a.writesFile})
	if a.ExitCode == 0 && s.marks.Path != "" {
		if model := cmp.Or(configured, a.Usage.Model); model != "" {
			if err := s.marks.ClearModel(a.Account, model); err != nil {
				s.warn("could not write %s: %v", s.marks.Path, err)
			}
		}
	}
}

// launch starts the runner, waits for it and reads its usage.
func (s *stage) launch(a *launched, c Connection, g *writeGuard, stdout, stderr io.Writer) {
	fail := func(code int, format string, args ...any) {
		a.ExitCode = code
		fmt.Fprintf(stderr, "pipeline-agent: "+format+"\n", args...)
	}
	env := s.attemptEnv(c, a.Pool, g)
	asJSON := c.Runner == Claude && s.capturesUsage() && !hasFlag(c.Args, "--output-format")
	inv, err := s.invocation(c, env, asJSON)
	if err != nil {
		fail(1, "%v", err)
		return
	}
	a.Effort = inv.effort
	for _, entry := range inv.env {
		name, value, _ := strings.Cut(entry, "=")
		env = setenv(env, name, value)
	}
	a.Provider, a.RouteSource = c.Route(s.dir, env)
	if a.Provider == ProviderClaudeLogin && a.Pool == "plan" {
		a.Provider = ProviderClaudePlan // API credits ran out and this launch was sent to the plan
	}
	work, err := os.MkdirTemp(s.tmp, "attempt.")
	if err != nil {
		fail(1, "%v", err)
		return
	}
	defer os.RemoveAll(work)
	sidecar := filepath.Join(work, "usage.json")
	if c.Runner == Custom {
		env = setenv(env, "TALOS_USAGE_FILE", sidecar)
	}
	cmd := Command{Argv: inv.argv, Dir: s.dir, Env: env, Stdout: stdout, Stderr: stderr}
	if asJSON {
		raw, err := createPrivate(filepath.Join(work, "raw"))
		if err != nil {
			fail(1, "%v", err)
			return
		}
		defer raw.Close()
		cmd.Stdout = raw
	}
	if !inv.noStdin {
		if cmd.Stdin, err = os.Open(filepath.Join(s.tmp, "prompt")); err != nil {
			fail(1, "%v", err)
			return
		}
		defer cmd.Stdin.Close()
	}
	mark, err := stageMark(s.ctx, s.dir, s.env)
	if err != nil && (s.req.Driven || !errors.Is(err, errNoCheckout)) {
		fail(1, "reason=stage-unrecorded role=%s", s.req.Role)
		return
	}
	limited := s.req.Driven && len(s.r.Providers.Slots) > 0
	if limited {
		slot, err := s.r.Providers.Acquire(a.Account)
		if errors.Is(err, ErrProviderFull) {
			fail(ExitGaveUp, "provider-slot-full")
			s.result.Wait = &ProviderWait{Reason: "provider-slot", RetryAfter: 1, Account: a.Account}
			return
		}
		if err != nil {
			fail(1, "%v", err)
			return
		}
		defer slot.Release()
		if slot != nil {
			cmd.Files = append(cmd.Files, slot.File())
		}
	}
	if _, err := lookPath(inv.argv[0], s.dir, env); err != nil && s.req.BeforeLaunch != nil {
		fail(1, "%v", err)
		return
	} else if err == nil {
		if commit := s.req.BeforeLaunch; commit != nil {
			if err := commit(s.ctx); err != nil {
				fail(1, "admission: %v", err)
				return
			}
			s.req.BeforeLaunch = nil
		}
		s.observe(Event{Kind: EventLaunch, Attempt: a.Attempt})
		// A retry observer can run a post-stage hook between attempts.
		if a.Index > 1 {
			s.checkGuard()
			if s.result.Mutated != "" {
				a.ExitCode = ExitConfigMutated
				return
			}
		}
	}

	a.Started = time.Now()
	out, err := Supervise(s.ctx, cmd, Limits{
		Timeout: c.Timeout, WaitDir: getenv(s.env, "TALOS_ADMISSION_WAIT_DIR"), Record: mark,
	})
	a.ExitCode, a.Launched, a.Elapsed = out.ExitCode, out.Started, out.Elapsed
	if out.Started {
		n := int64(len(s.prompt)) // on stdin or as an argument, the same bytes
		a.PromptBytes = &n
	}
	a.TimedOut, a.Canceled, a.GroupAlive = out.TimedOut, out.Canceled, out.GroupAlive
	if out.GroupAlive {
		s.groups = append(s.groups, out.Group)
	}
	switch {
	case errors.Is(err, ErrUnrecorded):
		fail(1, "reason=stage-unrecorded role=%s", s.req.Role)
	case err != nil && !out.Canceled && !out.Started:
		fail(out.ExitCode, "%v", err)
	case err != nil && !out.Canceled:
		fail(1, "the runner's output could not be copied: %v", err)
	}
	if limited && out.Started && a.ExitCode == 0 {
		_ = s.r.Providers.Worked(a.Account, a.Started, out.Elapsed) // the work keeps its status
	}
	if c.Runner == Custom {
		a.Usage = ParseUsageFile(sidecar)
	}
	if asJSON {
		s.printResult(a, filepath.Join(work, "raw"), stdout)
	}
}

// printResult prints the message of a claude result object as text mode would.
// Anything that is not one is printed as it is, and its usage stays unknown.
func (s *stage) printResult(a *launched, path string, stdout io.Writer) {
	if a.ExitCode != 0 {
		a.raw = []byte(readTail(path))
	}
	if info, err := os.Stat(path); err == nil && info.Size() <= claudeOutput {
		if raw, err := os.ReadFile(path); err == nil {
			if message, usage, ok := ParseClaudeResult(raw); ok {
				a.Usage = usage
				_, _ = io.WriteString(stdout, message+"\n")
				return
			}
			if limit, ok := ParseClaudeTurnLimit(raw); ok && a.ExitCode != 0 {
				a.turnLimit = &limit
			}
		}
	}
	replay(stdout, path)
}

func createPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
}

func replay(to io.Writer, path string) {
	if path == "" {
		return
	}
	if file, err := os.Open(path); err == nil {
		_, _ = io.Copy(to, file)
		_ = file.Close()
	}
}

// readTail returns the last 64 KB of a file, "" when it cannot be read.
func readTail(path string) string {
	if path == "" {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	from := max(0, info.Size()-windowBytes)
	data, _ := io.ReadAll(io.NewSectionReader(file, from, windowBytes))
	return string(data)
}

// attemptPools is one attempt, or two where API credits are on: the first runs
// on the credits, and when those are used up and nothing was written, the second
// runs on the plan login.
func (s *stage) attemptPools(c Connection, g *writeGuard, buffered bool) *launched {
	pool := ""
	if c.Runner == Claude && c.credits && s.r.CreditsKey != "" {
		pool = "api"
	}
	a := s.attempt(c, pool, g, buffered)
	if pool == "" || !a.quota() || s.req.Detached || s.result.Mutated != "" {
		return a
	}
	if reason := s.wrote(g); reason != "" {
		s.refuse(a, string(Claude), reason)
		return a
	}
	s.failover("claude:api", "claude:plan", "provider:quota")
	return s.attempt(c, "plan", g, buffered)
}

func (s *stage) settleResult(a *launched) {
	s.result.ExitCode, s.result.Class, s.result.Detail = a.ExitCode, a.Class, a.Detail
}

// runSingle runs a stage that has no fallback. Its claude attempts are buffered
// and guarded all the same, because a quota wait is a request to run it again.
func (s *stage) runSingle() error {
	c := s.primary
	if err := s.settle(&c); err != nil {
		return err
	}
	buffered := c.Runner == Claude
	var g *writeGuard
	if buffered || s.req.Driven {
		g = s.openGuard()
	}
	a := s.attemptPools(c, g, buffered)
	defer func() { s.settleResult(a) }()
	if a.ExitCode != 0 {
		s.result.FailedStderr = a.stderrTail()
	}
	if s.result.Mutated != "" || s.result.Canceled {
		return nil
	}
	if a.quota() || (a.Detail == "timeout" && s.req.Driven) {
		reset := ReadQuotaReset(time.Now(), readTail(a.stderr), readTail(a.stdout))
		if reason := s.wrote(g); reason != "" {
			s.refuse(a, string(c.Runner), reason)
		} else if a.quota() {
			s.result.Quota = &reset
			s.markQuota(a.Account, reset)
		}
	}
	s.keepFailed(a)
	if a.Class != ClassRefused {
		replay(s.req.Stdout, a.stdout)
	}
	return nil
}

// runChain tries the primary and then its fallbacks. Only a provider error goes
// on to the next one, and only when nothing was written.
func (s *stage) runChain(ready []string) error {
	marks, err := s.marks.live(time.Now())
	if err != nil {
		s.say("pipeline-agent: [warn] %q unreadable or corrupt (%v) -- treating every runner as up", s.marks.Path, err)
	}
	var reasons, names []string
	var tries []Connection
	for i, c := range append([]Connection{s.primary}, s.chain...) {
		names = append(names, c.label())
		if s.req.Detached && i > 0 {
			continue
		}
		if isDown(marks, c) || (len(ready) > 0 && !slices.Contains(ready, c.Account())) {
			reasons = append(reasons, c.label()+":down-cached")
		} else {
			tries = append(tries, c)
		}
	}
	if len(tries) > 0 && tries[0].Entry != "" {
		s.failover(string(s.primary.Runner), tries[0].Entry, "down-cached")
	}
	s.result.Class = ClassProvider
	for i, c := range tries {
		label, next := c.label(), ""
		if i+1 < len(tries) {
			next = tries[i+1].label()
		}
		if c.Entry != "" {
			if why := s.skip(c); why != "" {
				reasons = append(reasons, label+":"+why)
				s.failover(label, cmp.Or(next, "none"), why)
				continue
			}
		}
		g := s.openGuard()
		if err := s.settle(&c); err != nil {
			return err
		}
		a := s.attemptPools(c, g, true)
		s.settleResult(a)
		if a.ExitCode != 0 {
			s.result.FailedStderr = a.stderrTail()
		}
		s.result.Quota = nil
		if s.result.Mutated != "" || s.result.Canceled {
			return nil
		}
		if a.Detail == "timeout" && s.req.Driven {
			if reason := s.wrote(g); reason != "" {
				s.refuse(a, label, reason)
				s.settleResult(a)
				return nil
			}
		}
		if a.Class != ClassProvider {
			s.keepFailed(a)
			if a.Class != ClassRefused {
				replay(s.req.Stdout, a.stdout)
			}
			return nil
		}

		why := "provider:" + a.Detail
		quota := a.quota()
		reset := ReadQuotaReset(time.Now(), readTail(a.stderr), readTail(a.stdout))
		// The connection's health is recorded even when the guard then forbids
		// another attempt.
		if !quota {
			s.markDown(a.Account, why, s.downSeconds())
		}
		if reason := s.wrote(g); reason != "" {
			if quota && reset.Model == "" {
				s.markDown(a.Account, why, s.downSeconds())
			}
			s.refuse(a, label, reason)
			s.settleResult(a)
			return nil
		}
		if quota {
			s.result.Quota = &reset
			s.markQuota(a.Account, reset)
		}
		reasons = append(reasons, label+":"+why)
		last := !slices.ContainsFunc(tries[i+1:], func(c Connection) bool { return s.skip(c) == "" })
		s.checkpoint(Checkpoint{DriverSaves: s.req.Driven && quota && last})
		if next != "" {
			s.failover(label, next, why)
		}
	}
	s.say("pipeline-agent: provider chain exhausted role=%s chain=%s reasons=%s (agents.fallback)", s.req.Role,
		strings.Join(names, ","), strings.Join(reasons, " "))
	s.result.ExitCode = ExitUnavailable
	return nil
}

// isDown reports whether a mark holds the connection or its whole runner.
func isDown(marks map[string]liveMark, c Connection) bool {
	if c.Profile != "" {
		if _, down := marks[c.Account()]; down {
			return true
		}
	}
	mark, down := marks[string(c.Runner)]
	return down && (mark.Scope != "bare" || c.Profile == "")
}

// finish does what follows the last attempt.
func (s *stage) finish() {
	s.checkGuard()
	if s.result.Mutated != "" {
		s.say("pipeline-agent: reason=config-mutated role=%s file=%s", s.req.Role, s.result.Mutated)
		s.result.ExitCode, s.result.Quota = ExitConfigMutated, nil
	}
	if s.result.ExitCode >= 129 && s.result.ExitCode <= 159 { // a signal killed the agent
		s.checkpoint(Checkpoint{Killed: true})
	}
	if quota := s.result.Quota; quota != nil && len(s.result.Attempts) > 0 {
		last := s.result.Attempts[len(s.result.Attempts)-1]
		note := "runner=" + string(last.Runner)
		if owner, ok := strings.CutPrefix(last.Account, "profile:"); ok {
			note += " profile=" + strings.TrimSuffix(owner, ":"+string(last.Runner))
		}
		if quota.Model != "" {
			note += " model=" + quota.Model
		}
		how := "unread"
		if quota.Read {
			how = "read"
		}
		s.say("pipeline-agent: note reason=quota-limit %s reset=%s", note, how)
		s.say("pipeline-agent: provider-quota-exhausted retry_after_s=%d", quota.Seconds)
	}
}

// checkGuard looks for a changed configuration file. It runs after every
// attempt, so neither a retry nor a checkpoint follows one that changed it.
func (s *stage) checkGuard() {
	if s.result.Mutated == "" && s.req.CheckPolicy != nil && s.ctx.Err() == nil {
		if err := s.req.CheckPolicy(s.ctx); err != nil && s.ctx.Err() == nil {
			s.result.Mutated = "run-policy"
		}
	}
	if s.result.Mutated == "" {
		s.result.Mutated = s.req.ChangedFile()
	}
}

func fileSum(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "-"
	}
	file, err := os.Open(path)
	if err != nil {
		return "unreadable"
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "unreadable"
	}
	return string(hash.Sum(nil))
}

func (s *stage) checkpoint(ask Checkpoint) {
	// Only the roles that edit files have work to save.
	if s.r.Checkpoint == nil || s.req.Issue <= 0 || (s.req.Role != "developer" && s.req.Role != "docs") {
		return
	}
	kind := "failover"
	if ask.Killed {
		kind = "killed"
	}
	if slices.ContainsFunc(s.groups, groupAlive) {
		s.say("talos:%s checkpoint-skipped role=%s why=stage-writing (the files stay in the worktree)", kind, s.req.Role)
		return
	}
	ask.Dir, ask.Role, ask.Issue = s.dir, s.req.Role, s.req.Issue
	if err := s.r.Checkpoint(s.ctx, ask); err != nil {
		s.say("talos:%s checkpoint-skipped role=%s error=%q (the files stay in the worktree)", kind, s.req.Role, err)
	}
}

func (s *stage) downSeconds() int { return cmp.Or(s.r.Config.Agents.ProviderDownS, defaultDownS) }

// markDown records a connection as down. Bookkeeping never fails a stage.
func (s *stage) markDown(name, reason string, seconds int) {
	if s.marks.Path == "" {
		s.say("pipeline-agent: [warn] not in a git repository -- cannot record %s as down", name)
		return
	}
	excludeState(s.common)
	if err := s.marks.Mark(name, reason, seconds); err != nil {
		s.say("pipeline-agent: [warn] could not write %s: %v", s.marks.Path, err)
	}
}

// markQuota records a quota end until the reset that it named. A limit on one
// model says nothing about the account's other models.
func (s *stage) markQuota(account string, reset QuotaReset) {
	if reset.Model != "" {
		s.markDown("model:"+account+":"+reset.Model, quotaReason, reset.Seconds)
		return
	}
	s.markDown(account, quotaReason, reset.Seconds)
	if err := s.r.Providers.Quota(account); err != nil {
		s.say("pipeline-agent: [warn] %v", err)
	}
}

// excludeState keeps Talos's own files in the checkout out of Git, through the
// repository's info/exclude and never through a tracked .gitignore.
func excludeState(common string) {
	path := filepath.Join(common, "info", "exclude")
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	have, add := strings.Split(string(data), "\n"), ""
	for _, pattern := range []string{".talos/", ".talos-lane-home", ".talos-lane-auto"} {
		if !slices.Contains(have, pattern) {
			add += pattern + "\n"
		}
	}
	if add == "" {
		return
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		add = "\n" + add
	}
	if file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = file.WriteString(add)
		_ = file.Close()
	}
}

// keepFailed keeps the end of a claude attempt that failed as a task, for the
// driver to quote. It is overwritten each time and is never committed.
func (s *stage) keepFailed(a *launched) {
	if a.Runner != Claude || a.ExitCode == 0 || a.Class != ClassTask || s.common == "" {
		return
	}
	text := "== stderr ==\n" + readTail(a.stderr) + "\n== stdout ==\n" + readTail(a.stdout)
	if len(a.raw) > 0 {
		text += "\n== raw claude output ==\n" + string(a.raw) + "\n"
	}
	dir := filepath.Join(s.common, "talos", "last-failed")
	path := filepath.Join(dir, s.req.Role+".out")
	temporary := fmt.Sprintf("%s.%d", path, os.Getpid())
	if os.MkdirAll(dir, 0o700) != nil || os.WriteFile(temporary, []byte(text), 0o600) != nil ||
		os.Rename(temporary, path) != nil {
		return
	}
	s.result.FailedOutput = path
	s.say("pipeline-agent: last-failed=%s", path)
}
