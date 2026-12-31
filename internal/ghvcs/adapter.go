// Package ghvcs is the native GitHub transport of the Talos VCS adapter. It
// answers the verbs that scripts/pipeline-vcs.sh serves for the providers
// "github" and "github-api", with the same arguments, stdout and exit status.
//
// Both providers use one HTTPS client here: no gh, curl, bash or python process
// is started. Only the verbs that are git operations (checkout-pr, pr-behind,
// conflict-files, the tree check of a guarded merge) and the lookup of the
// origin remote run the git executable, directly and without a shell.
//
// # Configuration
//
// The caller resolves the Talos configuration and passes it in Options. A key
// with no field there travels in Options.Env as TALOS_CFG_ followed by the key in
// upper case with "_" for ".", for example TALOS_CFG_MERGE_REQUIRED_CHECKS. A list
// holds one item per line. A key that is absent has the default of the
// reference's schema table. When a name occurs twice the last one counts, so a
// caller appends its resolved values after an inherited environment.
//
// The output of board.token_command, which the caller runs, travels as
// TALOS_BOARD_TOKEN. That of vcs.token_command goes into Options.Token.
//
// # Diagnostics
//
// The text the reference writes to stderr is in the error of a failed call. A
// call that succeeds can have warnings too; WithDiagnostics says where they go.
package ghvcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// Options configures an Adapter. Repo is "owner/name"; when it is empty the
// origin remote of Dir names it. Endpoint is the REST root, by default
// https://api.github.com. Token wins over the variable vcs.token_env names, over
// GITHUB_TOKEN and over GH_TOKEN in Env. A nil Env means the environment of the
// process. Org and Project belong to other providers and are ignored.
type Options struct {
	Dir, Repo, Base, Org, Project, Endpoint, Token string
	Env                                            []string
	Client                                         *http.Client
	// BoardAdd puts an issue create-issue just made on the project board,
	// its status from the labels (#1770). The board code supplies it; nil
	// means no board is wired. A non-nil error may name its cause through
	// a Cause() string method.
	BoardAdd func(ctx context.Context, issue int, labels []string) error
}

// Adapter runs verbs against one GitHub repository. It is safe for concurrent
// use: every call keeps its own state.
type Adapter struct {
	dir, repo, base string
	token           string
	root            string // REST root, without a trailing slash
	graphql         string
	host, port      string // origin that pagination links are pinned to
	prefix          string // path of root
	web             string // host of the HTML pages
	env             map[string]string
	environ         []string
	client          *http.Client
	boardAdd        func(context.Context, int, []string) error
}

const (
	defaultEndpoint = "https://api.github.com"
	mediaJSON       = "application/vnd.github+json"
	mediaDiff       = "application/vnd.github.v3.diff"
	rateLimitStatus = 7
	maxComment      = 65536
	maxBodyBytes    = 120000
	readMaxPages    = 20
	needsOwnerLabel = "pipeline:needs-owner"
	needsOwnerPath  = "pipeline%3Aneeds-owner"
	evidenceBranch  = "talos-evidence"
)

// configDefaults holds the reference's defaults of the keys read here; a key
// that is not listed is empty by default.
var configDefaults = map[string]string{
	"board.enabled":                 "true",
	"merge.method":                  "squash",
	"merge.forbidden_files_replace": "false",
	"issues.assignee":               "self",
	"design.approval":               "none",
	"comments.enabled":              "true",
	"comments.header":               "**Agent:** {role} (talos)",
	"comments.templates_dir":        "templates/comments",
	"limits.max_fix_attempts":       "3",
	"limits.max_total_dispatches":   "8",
	"limits.max_conflict_rounds":    "3",
	"limits.max_retries":            "5",
	"markers.verify_authors":        "true",
}

// configVariables are the per-key environment overrides of the reference.
var configVariables = map[string]string{
	"limits.max_fix_attempts": "MAX_FIX_ATTEMPTS",
	"board.project_number":    "PIPELINE_PROJECT_NUMBER",
	"board.owner":             "PIPELINE_BOARD_OWNER",
}

var (
	repoPattern    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	scalePattern   = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	limitPattern   = regexp.MustCompile(`(?i)API rate limit exceeded|secondary rate limit|abuse detection`)
	nextPattern    = regexp.MustCompile(`<([^>]*)>; rel="next"`)
	remoteURL      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://(?:[^@/]*@)?([^/:@]+)(?::[0-9]+)?/(.+)$`)
	remoteSCP      = regexp.MustCompile(`^(?:[^@/:]+@)?([^/:@]+):(.+)$`)
)

// commandError is the failure of a verb: its exit status and what the verb said.
type commandError struct {
	code    int
	message string
	unknown bool
	cause   error
}

func (e *commandError) Error() string { return e.message }

// ExitCode returns the exit status of the verb.
func (e *commandError) ExitCode() int { return e.code }

// OutcomeUnknown reports whether a write was sent and no answer proves what
// became of it. Such a write must be looked up, never repeated blindly.
func (e *commandError) OutcomeUnknown() bool { return e.unknown }

func (e *commandError) Unwrap() error { return e.cause }

// exitStatus is how a verb stops with a status; what it has to say is already
// among its diagnostics.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }

func exit(code int) error {
	if code == 0 {
		return nil
	}
	return exitStatus(code)
}

func codeOf(err error) int {
	if err == nil {
		return 0
	}
	var status exitStatus
	if errors.As(err, &status) {
		return int(status)
	}
	return 1
}

type diagnosticsKey struct{}

// WithDiagnostics returns a context that makes Do write the warnings of a call
// that succeeds to w. The warnings of a call that fails are in its error.
func WithDiagnostics(ctx context.Context, w io.Writer) context.Context {
	return context.WithValue(ctx, diagnosticsKey{}, w)
}

// New checks opts and returns an Adapter. It makes no request.
func New(opts Options) (*Adapter, error) {
	source := opts.Env
	if source == nil {
		source = os.Environ()
	}
	a := &Adapter{
		dir:      opts.Dir,
		repo:     opts.Repo,
		base:     opts.Base,
		token:    opts.Token,
		boardAdd: opts.BoardAdd,
		env:      make(map[string]string, len(source)),
		environ:  append([]string{}, source...),
	}
	for _, pair := range source {
		if name, value, ok := strings.Cut(pair, "="); ok && name != "" {
			a.env[name] = value
		}
	}
	if a.repo == "" {
		a.repo = a.env["PIPELINE_REPO"]
	}
	if a.base == "" {
		a.base = a.env["PIPELINE_BASE_BRANCH"]
	}
	if a.repo != "" && !validRepo(a.repo) {
		return nil, &commandError{code: 1, message: "github: the repository must be owner/name (set vcs.repo)"}
	}
	if err := a.setEndpoint(opts.Endpoint); err != nil {
		return nil, err
	}
	client := &http.Client{}
	if opts.Client != nil {
		copied := *opts.Client
		client = &copied
	}
	// A redirect is an answer of its own, as it is for curl without -L: the
	// token never leaves the configured origin and a write is never replayed. The
	// one address that is opened from an answer is that of a CI log (download),
	// by a new GET without the token.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	a.client = client
	return a, nil
}

func (a *Adapter) setEndpoint(endpoint string) error {
	if endpoint == "" {
		// Falling back to github.com would send an enterprise token there.
		if host := a.env["GH_HOST"]; host != "" && !strings.EqualFold(host, "github.com") {
			return &commandError{code: 1, message: "github: GH_HOST names another host; set the API endpoint"}
		}
		endpoint = defaultEndpoint
	}
	u, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" {
		return &commandError{code: 1, message: "github: the API endpoint must be an https URL without credentials, query or fragment"}
	}
	a.prefix = u.EscapedPath()
	a.host, a.port = strings.ToLower(u.Hostname()), portOf(u)
	origin := "https://" + u.Host
	a.root = origin + a.prefix
	a.graphql = a.root + "/graphql"
	if base, ok := strings.CutSuffix(a.prefix, "/v3"); ok {
		a.graphql = origin + base + "/graphql"
	}
	a.web = a.host
	if a.host == "api.github.com" || strings.HasPrefix(a.host, "api.") && strings.HasSuffix(a.host, ".ghe.com") {
		a.web = strings.TrimPrefix(a.host, "api.")
	}
	return nil
}

func portOf(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func validRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	return owner != "." && owner != ".." && name != "." && name != ".."
}

// Do runs one verb. The flags --dry-run and --allow-closed may stand anywhere in
// args. stdin answers the forms that read it ("--body-file -"); nil means that
// there is no stdin. The returned stdout is meaningful on a failure too: several
// verbs print an answer and leave with a status other than 0. The error has the
// method ExitCode() int.
func (a *Adapter) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s := &session{a: a, ctx: ctx, stdin: stdin}
	r := s.start(verb, args)
	code := r.main()
	diagnostics := strings.TrimRight(s.redact(r.stderr.String()), "\n")
	stdout := r.stdout.Bytes()
	if code == 0 {
		if w, ok := ctx.Value(diagnosticsKey{}).(io.Writer); ok && diagnostics != "" {
			fmt.Fprintln(w, diagnostics)
		}
		return stdout, nil
	}
	if diagnostics == "" {
		diagnostics = fmt.Sprintf("pipeline-vcs: %s: exit status %d", verb, code)
	}
	return stdout, &commandError{code: code, message: diagnostics, unknown: s.unknown, cause: ctx.Err()}
}

// session is one call of Do: what the verb and the verbs it asks share.
type session struct {
	a       *Adapter
	ctx     context.Context
	stdin   []byte
	repo    string
	secrets []string
	unknown bool

	userKnown bool
	userLogin string
	userState identity
}

func (s *session) redact(text string) string {
	for _, secret := range s.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

// run is one verb: the counterpart of one pipeline-vcs.sh process.
type run struct {
	s           *session
	a           *Adapter
	ctx         context.Context
	verb        string
	args        []string
	dry         bool
	allowClosed bool
	reviewMode  string // scoped view-issue --spec projection for section publication
	stdout      *bytes.Buffer
	stderr      *bytes.Buffer

	api     string // repos/<owner>/<name>
	token   string
	limited int64 // epoch at which a rate limit given up on lifts

	draft      bool   // create-pr --draft
	sha        string // --sha
	guarded    bool   // merge-pr with a landing snapshot
	noComment  bool   // close-issue --no-comment
	file       []byte // body file of create-issue and create-pr
	attach     *attachment
	upsert     *upsertRequest
	prune      pruneRequest
	evidencePR string // PR that evidence is bound to
	evidence   string // head commit that evidence is bound to
}

func (s *session) start(verb string, args []string) *run {
	r := &run{s: s, a: s.a, ctx: s.ctx, verb: verb, stdout: new(bytes.Buffer), stderr: new(bytes.Buffer)}
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			r.dry = true
		case "--allow-closed":
			r.allowClosed = true
		default:
			r.args = append(r.args, arg)
		}
	}
	return r
}

// main runs the verb and returns its status. A rate limit that was given up on
// turns any failure into status 7 with the epoch at which the limit lifts.
func (r *run) main() int {
	code := codeOf(r.execute())
	if code != 0 && r.limited > 0 {
		r.warnf("rate-limited reset=%d", r.limited)
		code = rateLimitStatus
	}
	return code
}

// ask runs another verb the way the reference starts itself: with its own
// status, its own diagnostics and its own record of a rate limit.
func (r *run) ask(verb string, args ...string) (stdout, stderr string, code int) {
	c := r.s.start(verb, args)
	code = c.main()
	return c.stdout.String(), c.stderr.String(), code
}

func (r *run) printf(format string, args ...any) { fmt.Fprintf(r.stdout, format, args...) }

func (r *run) println(line string) {
	r.stdout.WriteString(line)
	r.stdout.WriteByte('\n')
}

func (r *run) warnf(format string, args ...any) {
	fmt.Fprintf(r.stderr, format, args...)
	r.stderr.WriteByte('\n')
}

// complain writes "pipeline-vcs: <verb>: <message>".
func (r *run) complain(format string, args ...any) {
	r.warnf("pipeline-vcs: %s: %s", r.verb, fmt.Sprintf(format, args...))
}

// fail complains and returns the status.
func (r *run) fail(code int, format string, args ...any) error {
	r.complain(format, args...)
	return exit(code)
}

// capture runs fn and returns what it wrote to stderr instead of passing it on.
func (r *run) capture(fn func()) string {
	outer := r.stderr
	r.stderr = new(bytes.Buffer)
	fn()
	text := r.stderr.String()
	r.stderr = outer
	return text
}

// captureOut runs fn and returns what it printed instead of passing it on.
func (r *run) captureOut(fn func() error) (string, error) {
	outer := r.stdout
	r.stdout = new(bytes.Buffer)
	err := fn()
	text := r.stdout.String()
	r.stdout = outer
	return text, err
}

func (r *run) arg(i int) string {
	if i < len(r.args) {
		return r.args[i]
	}
	return ""
}

func (r *run) env(name string) string { return r.a.env[name] }

func (r *run) cfg(key string) string {
	name := "TALOS_CFG_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
	if value, ok := r.a.env[name]; ok {
		return value
	}
	if variable, ok := configVariables[key]; ok && r.a.env[variable] != "" {
		return r.a.env[variable]
	}
	return configDefaults[key]
}

func (r *run) path(name string) string {
	if filepath.IsAbs(name) || r.a.dir == "" {
		return name
	}
	return filepath.Join(r.a.dir, name)
}

// readFile reads a file a caller named; /dev/stdin is the stdin of the call.
func (r *run) readFile(name string) ([]byte, error) {
	if name == "/dev/stdin" {
		if r.s.stdin == nil {
			return nil, os.ErrNotExist
		}
		return r.s.stdin, nil
	}
	if name == "" {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(r.path(name))
}

// setupStatus is the status of a failure before anything was sent: 5, "not
// merged", for a guarded merge.
func (r *run) setupStatus() int {
	if r.guarded {
		return 5
	}
	return 1
}

// init names the repository and, unless this is a dry run, picks the token.
func (r *run) init() error {
	if r.api != "" {
		return nil
	}
	repo := r.repository()
	if repo != "" {
		r.api = "repos/" + repo
	} else {
		r.api = "repos/{owner}/{repo}"
	}
	if r.dry {
		return nil
	}
	token := r.a.token
	if token == "" {
		if r.cfg("vcs.token_command") != "" {
			// The caller runs that command; an older login must not stand in for it.
			r.complain("reason=token-command-failed (vcs.token_command failed or printed no token)")
			return exit(r.setupStatus())
		}
		if name := r.cfg("vcs.token_env"); name != "" {
			if !envNamePattern.MatchString(name) {
				r.warnf("github: invalid vcs.token_env name")
				return exit(r.setupStatus())
			}
			token = r.env(name)
		}
		if token == "" {
			token = r.env("GITHUB_TOKEN")
		}
		if token == "" {
			token = r.env("GH_TOKEN")
		}
	}
	if token == "" {
		r.warnf("github: GITHUB_TOKEN or GH_TOKEN required")
		return exit(r.setupStatus())
	}
	if err := r.useToken(token); err != nil {
		return err
	}
	if repo == "" {
		r.warnf("github: cannot determine the repository (set vcs.repo)")
		return exit(r.setupStatus())
	}
	return nil
}

func (r *run) useToken(token string) error {
	r.s.secrets = append(r.s.secrets, token)
	for _, c := range []byte(token) {
		if c < 0x20 || c == 0x7f {
			r.warnf("talos: the GitHub token holds a control character; refusing to send it")
			return exit(r.setupStatus())
		}
	}
	r.token = token
	return nil
}

// repository is owner/name from the options, else from the origin remote when
// it is a repository on the configured host; empty when neither names one.
func (r *run) repository() string {
	if r.a.repo != "" {
		return r.a.repo
	}
	if r.s.repo != "" {
		return r.s.repo
	}
	remote, code := r.git("remote", "get-url", "origin")
	if code != 0 {
		return ""
	}
	m := remoteURL.FindStringSubmatch(remote)
	if m == nil {
		m = remoteSCP.FindStringSubmatch(remote)
	}
	if m == nil || !strings.EqualFold(m[1], r.a.web) && !strings.EqualFold(m[1], "ssh."+r.a.web) {
		return ""
	}
	repo := strings.TrimSuffix(strings.TrimSuffix(m[2], "/"), ".git")
	if !validRepo(repo) {
		return ""
	}
	r.s.repo = repo
	return repo
}

// baseBranch is the configured base branch, else the remote's default branch,
// else main.
func (r *run) baseBranch() string {
	if r.a.base != "" {
		return r.a.base
	}
	if ref, code := r.git("symbolic-ref", "refs/remotes/origin/HEAD"); code == 0 {
		if name := strings.TrimPrefix(ref, "refs/remotes/origin/"); name != "" {
			return name
		}
	}
	return "main"
}

// ── HTTP ────────────────────────────────────────────────────────────────────

type query struct {
	method, path string
	accept       string
	payload      []byte // nil: no body
	paged        bool   // a page of a list: the failure names the page
	quiet403     bool   // the caller has a line of its own for a refusal
	limit        int64  // >0: an answer longer than this is refused as too large
}

type reply struct {
	ok       bool
	tooLarge bool // the answer was over query.limit and was not kept
	status   int  // 0: no answer arrived
	body     []byte
	next     string // Link: rel="next"
	moved    string // Location of a redirect, which is never followed as it is

	limited    bool // a rate limit: 429, or 403 with a sign of one
	signed     bool // ... that carries a sign of one
	retryAfter int64
	epoch      int64 // when it lifts, 0 when the answer does not say
}

func digits(s string) string {
	return strings.Map(func(c rune) rune {
		if c < '0' || c > '9' {
			return -1
		}
		return c
	}, s)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// once makes one attempt.
func (r *run) once(q query) reply {
	target := r.a.root + "/" + q.path
	if q.path == "graphql" {
		target = r.a.graphql
	}
	var body io.Reader
	if q.payload != nil {
		body = bytes.NewReader(q.payload)
	}
	req, err := http.NewRequestWithContext(r.ctx, q.method, target, body)
	if err != nil {
		r.warnf("github: the request path is not usable on %s", r.verb)
		return reply{}
	}
	accept := q.accept
	if accept == "" {
		accept = mediaJSON
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("User-Agent", "talos")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if q.payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.a.client.Do(req)
	if err != nil {
		return r.noAnswer(q, err)
	}
	defer resp.Body.Close()
	var reader io.Reader = resp.Body
	if q.limit > 0 {
		reader = io.LimitReader(resp.Body, q.limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return r.noAnswer(q, err)
	}
	if q.limit > 0 && int64(len(data)) > q.limit {
		return reply{status: resp.StatusCode, tooLarge: true}
	}
	res := reply{ok: resp.StatusCode < 300, status: resp.StatusCode, body: data}
	for _, link := range resp.Header.Values("Link") {
		if m := nextPattern.FindStringSubmatch(link); m != nil {
			res.next = m[1]
			break
		}
	}
	if res.ok {
		return res
	}
	res.moved = resp.Header.Get("Location")
	after := digits(resp.Header.Get("Retry-After"))
	if len(after) > 9 {
		after = "999999999"
	}
	reset := digits(resp.Header.Get("X-RateLimit-Reset"))
	if len(reset) > 12 {
		reset = ""
	}
	remaining, _ := strconv.ParseInt(digits(resp.Header.Get("X-RateLimit-Remaining")), 10, 64)
	spent := digits(resp.Header.Get("X-RateLimit-Remaining")) != "" && remaining == 0
	res.signed = spent || after != "" || limitPattern.Match(data)
	res.limited = res.status == http.StatusTooManyRequests || res.status == http.StatusForbidden && res.signed
	res.signed = res.signed && res.limited
	switch {
	case res.limited:
		res.retryAfter, _ = strconv.ParseInt(after, 10, 64)
		if res.signed {
			if after != "" {
				res.epoch = time.Now().Unix() + res.retryAfter
			} else {
				res.epoch, _ = strconv.ParseInt(reset, 10, 64)
			}
		}
		note := ""
		if reset != "" {
			note = "; reset at " + reset
		}
		r.warnf("github: HTTP %d on %s (rate-limited%s)", res.status, r.verb, note)
	case q.paged:
		r.warnf("github: HTTP %d fetching page: %s", res.status, q.path)
	case res.status == http.StatusForbidden && q.quiet403:
	default:
		r.warnf("github: HTTP %d on %s", res.status, r.verb)
	}
	if res.status == http.StatusRequestTimeout || res.status >= 500 {
		r.unknownOutcome(q)
	}
	return res
}

// noAnswer is a transport failure. The cause is printed without the URL.
func (r *run) noAnswer(q query, err error) reply {
	var wrapped *url.Error
	if errors.As(err, &wrapped) {
		err = wrapped.Err
	}
	r.warnf("github: request failed (%s) on %s", oneLine(err.Error()), r.verb)
	r.unknownOutcome(q)
	return reply{}
}

// unknownOutcome holds a write whose result no answer proves. It is reported and
// never sent again here.
func (r *run) unknownOutcome(q query) {
	if q.method == http.MethodGet || bytes.HasPrefix(q.payload, []byte(`{"query": "query`)) {
		return
	}
	r.s.unknown = true
	r.warnf("github: the outcome of %s %s is unknown; check it before repeating the call", q.method, q.path)
}

func (r *run) maxRetries() int {
	if r.guarded {
		return 0 // a delayed retry would replay the merge without its guard
	}
	value := r.cfg("limits.max_retries")
	n, err := strconv.Atoi(value)
	if err != nil || !allDigits(value) {
		r.warnf("pipeline-vcs: limits.max_retries must be a non-negative integer, got %s; using default 5", value)
		return 5
	}
	return n
}

func (r *run) sleepScale() float64 {
	value := r.env("TALOS_RETRY_SLEEP_SCALE")
	if value == "" || !scalePattern.MatchString(value) {
		return 1
	}
	scale, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 1
	}
	return scale
}

// sleep waits seconds times the retry scale, or until the call is cancelled.
func (r *run) sleep(seconds float64) error {
	wait := time.Duration(seconds * r.sleepScale() * float64(time.Second))
	if wait <= 0 {
		return r.ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-timer.C:
		return nil
	}
}

// send makes a request and repeats it only when GitHub answered that a rate
// limit refused it. Only the last attempt's diagnostics are kept.
func (r *run) send(q query) reply {
	limit := r.maxRetries()
	for attempt := 1; ; attempt++ {
		var res reply
		text := strings.TrimRight(r.capture(func() { res = r.once(q) }), "\n")
		if !res.limited {
			if text != "" {
				r.warnf("%s", text)
			}
			return res
		}
		now := time.Now().Unix()
		if res.signed && res.epoch > now+60 {
			r.warnf("%s", text)
			r.complain("rate-limited until %d; not retrying here", res.epoch)
			r.recordLimit(res.epoch)
			return res
		}
		if attempt > limit {
			r.complain("rate-limited; exhausted %d retries; last error: %s", limit, text)
			if res.signed {
				r.recordLimit(res.epoch)
			}
			return res
		}
		wait := int64(60)
		switch {
		case res.retryAfter > 0:
			wait = res.retryAfter
		case res.signed && res.epoch > now:
			wait = res.epoch - now
		case attempt < 6:
			wait = int64(1) << attempt
		}
		wait = min(wait, 60)
		r.complain("rate-limited, retry %d/%d in %ds", attempt, limit, wait)
		if err := r.sleep(float64(wait)); err != nil {
			r.complain("stopped while waiting for a rate limit (%s)", err)
			return res
		}
	}
}

// recordLimit notes a rate limit that was given up on. When the answer did not
// say when it lifts, the core quota's reset does, else a minute from now.
func (r *run) recordLimit(epoch int64) {
	if epoch <= 0 {
		var res reply
		r.capture(func() { res = r.once(query{method: http.MethodGet, path: "rate_limit"}) })
		if res.ok {
			if v, err := decodeJSON(res.body); err == nil {
				if left, ok := intOf(field(v, "resources.core.remaining")); ok && left == 0 {
					epoch, _ = intOf(field(v, "resources.core.reset"))
				}
			}
		}
	}
	if epoch <= 0 {
		epoch = time.Now().Unix() + 60
	}
	r.limited = max(r.limited, epoch)
}

func (r *run) get(path string) reply {
	return r.send(query{method: http.MethodGet, path: path})
}

// write sends payload as JSON.
func (r *run) write(method, path string, payload any) reply {
	return r.send(query{method: method, path: path, payload: []byte(dumps(payload))})
}

// fetch reads one JSON document; a failure ends the verb with status 1.
func (r *run) fetch(path string) (any, error) {
	res := r.get(path)
	if !res.ok {
		return nil, exit(1)
	}
	v, err := decodeJSON(res.body)
	if err != nil {
		return nil, r.fail(1, "GitHub's answer is not valid JSON")
	}
	return v, nil
}

type listing struct {
	max    int    // pages, 0: all of them
	noun   string // what a capped list may miss
	key    string // the member that holds the list, "" when the page is the list
	strict bool   // a capped list is a failure
	since  string // YYYY-MM-DD: stop at the first page updated before it
}

type listed struct {
	items []any
	total any // total_count of the first page
}

// pages reads every page of a list. ok is false, and nothing usable comes back,
// when any page fails or has another shape.
func (r *run) pages(path string, o listing) (out listed, ok bool) {
	if o.noun == "" {
		o.noun = "items"
	}
	seen := map[string]bool{}
	for count := 1; ; count++ {
		seen[path] = true
		res := r.send(query{method: http.MethodGet, path: path, paged: true})
		if !res.ok {
			return listed{}, false
		}
		page, err := decodeJSON(res.body)
		var items []any
		if o.key != "" {
			doc, isObject := page.(*object)
			list, isList := field(page, o.key).([]any)
			if err != nil || !isObject || !isList {
				r.warnf("github: page is not a JSON object with a %s list: %s", o.key, path)
				return listed{}, false
			}
			items = list
			if count == 1 {
				out.total = doc.get("total_count")
			}
		} else {
			list, isList := page.([]any)
			if err != nil || !isList {
				r.warnf("github: page is not a JSON array: %s", path)
				return listed{}, false
			}
			items = list
		}
		out.items = append(out.items, items...)
		next := res.next
		if next == "" || o.since != "" && updatedBefore(items, o.since) {
			return out, true
		}
		if o.max > 0 && count >= o.max {
			if o.strict {
				r.complain("read stopped at the %d-page cap (github page cap); a partial list of %s is not printed", o.max, o.noun)
				return listed{}, false
			}
			r.complain("WARNING result capped at %d pages (github page cap) -- some %s may be missing", o.max, o.noun)
			return out, true
		}
		relative, refused := r.a.relative(next)
		if refused != "" {
			r.warnf("github: %s: refusing to follow pagination link to %s (not the API origin); no token sent", r.verb, refused)
			return listed{}, false
		}
		if seen[relative] {
			r.warnf("github: %s: a pagination link repeats a page: %s", r.verb, relative)
			return listed{}, false
		}
		path = relative
	}
}

func updatedBefore(items []any, since string) bool {
	for _, item := range items {
		o, ok := item.(*object)
		if !ok {
			return false
		}
		at := text(o.get("updated_at"))
		if at == "" {
			at = "9"
		}
		if at >= since {
			return false
		}
	}
	return len(items) > 0
}

// relative turns a next link into a path under the REST root. For a link that
// leaves the API origin it returns that origin as refused instead.
func (a *Adapter) relative(link string) (path, refused string) {
	u, err := url.Parse(link)
	if err != nil {
		return "", "<unparseable URL>"
	}
	odd := strings.ContainsFunc(link, func(c rune) bool { return c <= 0x20 || c == 0x7f || c == '\\' })
	full := u.EscapedPath()
	under := full == a.prefix || strings.HasPrefix(full, a.prefix+"/")
	if odd || u.User != nil || !strings.EqualFold(u.Scheme, "https") ||
		!strings.EqualFold(u.Hostname(), a.host) || portOf(u) != a.port || !under {
		scheme, host := strings.ToLower(u.Scheme), u.Hostname()
		if scheme == "" {
			scheme = "<no scheme>"
		}
		if host == "" {
			host = "<no host>"
		}
		refused = scheme + "://" + oneLine(host)
		if port := portOf(u); port != "" {
			refused += ":" + port
		}
		return "", refused
	}
	path = strings.TrimLeft(strings.TrimPrefix(full, a.prefix), "/")
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path, ""
}

// escape percent-encodes s for a URL path or query value; safe lists the
// reserved characters that stay.
func escape(s, safe string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// number refuses anything but digits: the value becomes a URL path segment.
func (r *run) number(kind, value string) error {
	if allDigits(value) {
		return nil
	}
	return r.fail(1, "%s number must be numeric (got '%s')", kind, value)
}

// ── git ─────────────────────────────────────────────────────────────────────

// git runs git in the adapter's directory and returns its stdout without the
// final line break, and its status (127 when it cannot be started).
func (r *run) git(args ...string) (string, int) {
	out, _, code := r.gitOutput(args...)
	return out, code
}

func (r *run) gitOutput(args ...string) (stdout, stderr string, code int) {
	cmd := exec.CommandContext(r.ctx, "git", args...)
	cmd.Dir = r.a.dir
	cmd.Env = append(append([]string{}, r.a.environ...), "GIT_TERMINAL_PROMPT=0")
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	if err := cmd.Run(); err != nil {
		code = 127
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			code = failed.ExitCode()
		}
	}
	return strings.TrimRight(out.String(), "\n"), strings.TrimRight(diag.String(), "\n"), code
}

// commonDir is the absolute git directory that all worktrees share.
func (r *run) commonDir() (string, bool) {
	dir, code := r.git("rev-parse", "--git-common-dir")
	if code != 0 || dir == "" {
		return "", false
	}
	abs, err := filepath.Abs(r.path(dir))
	return abs, err == nil
}

// ── advisory lock, as pipeline-lock.sh takes it ─────────────────────────────

var lockSequence atomic.Uint64

func lockToken() string {
	return fmt.Sprintf("%d:%d-%d", os.Getpid(), time.Now().UnixNano(), lockSequence.Add(1))
}

func createExclusive(name, content string) bool {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return false
	}
	_, err = f.WriteString(content + "\n")
	return errors.Join(err, f.Close()) == nil
}

func readToken(name string) string {
	data, err := os.ReadFile(name)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(data), "\n")
}

func olderThanGrace(name string) bool {
	info, err := os.Stat(name)
	return err == nil && time.Since(info.ModTime()) > time.Minute
}

func removeLock(dir string) {
	aside := dir + ".rm." + strings.ReplaceAll(lockToken(), ":", ".")
	if os.Rename(dir, aside) == nil {
		dir = aside
	}
	os.RemoveAll(dir)
}

// lock takes the lock of resource within seconds. release gives it back, unless
// another holder has it by then.
func (r *run) lock(resource string, seconds int) (release func(), ok bool) {
	dir := resource + ".lock.d"
	holderFile, gate := filepath.Join(dir, "pid"), dir+".reclaim"
	for try := 0; try < seconds*5 && r.ctx.Err() == nil; try++ {
		// The exclusive create of the holder file is the claim, not the mkdir.
		if os.Mkdir(dir, 0o777) == nil {
			token := lockToken()
			if createExclusive(holderFile, token) {
				return func() {
					if readToken(holderFile) == token {
						removeLock(dir)
					}
				}, true
			}
		}
		if reclaimLock(dir, holderFile, gate) {
			continue
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-r.ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	return func() {}, false
}

// reclaimLock removes the lock of a holder that is gone. It acts only under the
// gate, and only while the holder file still names that same holder.
func reclaimLock(dir, holderFile, gate string) bool {
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	holder := readToken(holderFile)
	owner, _, _ := strings.Cut(holder, ":")
	if owner != "" {
		pid, err := strconv.Atoi(owner)
		if err == nil && pid > 0 && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return false
		}
	} else if !olderThanGrace(dir) {
		return false
	}
	token := lockToken()
	if !createExclusive(gate, token) {
		return clearGate(gate)
	}
	if readToken(holderFile) == holder && (owner != "" || olderThanGrace(dir)) {
		removeLock(dir)
	}
	if readToken(gate) == token {
		os.Remove(gate)
	}
	return true
}

// clearGate removes a gate whose taker died inside it, under a claim that is
// keyed to the token that was read.
func clearGate(gate string) bool {
	seen := readToken(gate)
	if !olderThanGrace(gate) {
		return false
	}
	key := strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			return c
		}
		return '_'
	}, seen)
	if len(key) > 40 {
		key = key[:40]
	}
	claim := func(n int) string { return fmt.Sprintf("%s.clear.%s.%d", gate, key, n) }
	n := 0
	for olderThanGrace(claim(n)) {
		n++
	}
	if !createExclusive(claim(n), strconv.Itoa(os.Getpid())) {
		return false
	}
	cleared := readToken(gate) == seen && olderThanGrace(gate) && os.Remove(gate) == nil
	os.Remove(claim(n))
	for cleared && n > 0 {
		n--
		os.Remove(claim(n))
	}
	return cleared
}
