// Package glvcs is the GitLab transport of the Talos CLI: the provider
// operations of scripts/pipeline-vcs.sh, spoken natively to the GitLab REST API.
//
// Approval policy, provider routing and config resolution stay with the caller.
// A setting that a verb needs arrives in Options.Env as TALOS_CFG_<KEY>, the
// config key in upper case with "_" for ".", for example
// TALOS_CFG_MERGE_REQUIRED_CHECKS; a list has one entry a line. A setting that
// is not given has the default of the config table.
package glvcs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxAnswerBytes = 256 << 20
	maxPages       = 20000
	defaultHost    = "gitlab.com"
)

// Options configures an Adapter.
type Options struct {
	// Dir is the checkout that relative file arguments and git reads use.
	Dir string
	// Repo is vcs.repo: a project path, nested groups included, or a remote
	// URL. When empty the origin remote of Dir names the project.
	Repo string
	// Base is base_branch.
	Base string
	// Org and Project are Azure DevOps settings; GitLab has no use for them.
	Org, Project string
	// Endpoint is the address of the instance, with its sub-path when it is
	// served under one. When empty it follows the environment, then the remote.
	Endpoint string
	// Token is an access token. It is only ever sent to Endpoint.
	Token string
	// Env is the environment as KEY=value; nil means the process environment.
	Env []string
	// Client carries the requests; nil means a client with a timeout.
	Client *http.Client
}

// Adapter runs provider verbs against one GitLab project. It is safe for
// concurrent use.
type Adapter struct {
	dir, repo, base, token string
	env                    map[string]string
	envList                []string
	client                 *http.Client
	server                 *server

	mu      sync.Mutex
	notices []string
}

type server struct {
	root string // scheme, host and sub-path, no trailing slash
	host string // host name without the port
	sub  string // sub-path without slashes at the ends
}

// exitError is a failed verb: the exit status of the CLI and its stderr text.
type exitError struct {
	code int
	text string
}

func (e *exitError) Error() string {
	if e.text == "" {
		return "exit status " + strconv.Itoa(e.code)
	}
	return e.text
}

// ExitCode is the status the CLI exits with.
func (e *exitError) ExitCode() int { return e.code }

// New checks opts and returns an Adapter. It makes no request.
func New(opts Options) (*Adapter, error) {
	a := &Adapter{dir: opts.Dir, envList: opts.Env, env: map[string]string{}}
	if a.envList == nil {
		a.envList = os.Environ()
	}
	for _, kv := range a.envList {
		if key, val, ok := strings.Cut(kv, "="); ok {
			a.env[key] = val
		}
	}
	if a.dir != "" {
		if info, err := os.Stat(a.dir); err != nil || !info.IsDir() {
			return nil, &exitError{1, "glvcs: Dir is not a directory"}
		}
	}
	a.repo = firstText(strip(opts.Repo), strip(a.env["PIPELINE_REPO"]))
	a.base = firstText(opts.Base, a.env["PIPELINE_BASE_BRANCH"])
	a.token = opts.Token
	if a.token == "" {
		names := []string{"GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN"}
		if name := strip(a.env["TALOS_CFG_VCS_TOKEN_ENV"]); name != "" {
			names = append([]string{name}, names...)
		}
		for _, name := range names {
			if a.token = a.env[name]; a.token != "" {
				break
			}
		}
	}
	a.token = strip(a.token)
	for i := 0; i < len(a.token); i++ {
		if a.token[i] <= ' ' || a.token[i] > '~' {
			return nil, &exitError{1, "glvcs: the GitLab token holds a character that no token has"}
		}
	}
	if endpoint := firstText(opts.Endpoint, a.env["GITLAB_HOST"], a.env["GL_HOST"]); endpoint != "" {
		srv, err := parseEndpoint(endpoint)
		if err != nil {
			return nil, &exitError{1, "glvcs: " + err.Error()}
		}
		a.server = srv
	}
	client := http.Client{Timeout: 2 * time.Minute}
	if opts.Client != nil {
		client = http.Client{
			Transport: opts.Client.Transport,
			Jar:       opts.Client.Jar,
			Timeout:   opts.Client.Timeout,
		}
	}
	client.CheckRedirect = checkRedirect
	a.client = &client
	return a, nil
}

// TakeNotices returns, and forgets, the stderr lines of verbs that succeeded:
// warnings such as an assignment that did not land. A failed verb has its lines
// in its error.
func (a *Adapter) TakeNotices() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.notices
	a.notices = nil
	return out
}

// Do runs one verb with the arguments and the stdin of pipeline-vcs.sh and
// returns its stdout. A nil stdin is a closed one. The error of a failed verb
// has the CLI's status as ExitCode() int; stdout can come with it, as for
// pr-mergeable, which prints CONFLICTING and exits 1.
func (a *Adapter) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c := &call{a: a, ctx: ctx, verb: verb, stdin: stdin, out: &bytes.Buffer{}, errb: &bytes.Buffer{}}
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			c.dry = true
		case "--allow-closed": // a GitHub comment gate; GitLab has none
		default:
			c.args = append(c.args, arg)
		}
	}
	err := c.run()
	if err == nil && !c.dry {
		c.journal()
	}
	c.release()
	stdout := c.out.Bytes()
	if err == nil {
		if text := a.redact(c.errText()); text != "" {
			a.mu.Lock()
			a.notices = append(a.notices, strings.Split(text, "\n")...)
			a.mu.Unlock()
		}
		return stdout, nil
	}
	failure := &exitError{code: 1}
	var status *exitError
	if errors.As(err, &status) {
		failure.code = status.code
	} else {
		c.report(err)
	}
	failure.text = a.redact(c.errText())
	return stdout, failure
}

func (a *Adapter) redact(s string) string {
	if a.token == "" {
		return s
	}
	s = strings.ReplaceAll(s, a.token, "[redacted]")
	return strings.ReplaceAll(s, url.QueryEscape(a.token), "[redacted]")
}

func firstText(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseEndpoint(raw string) (*server, error) {
	raw = strip(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("the GitLab endpoint is not a URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("the GitLab endpoint must be an http or https URL")
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the GitLab endpoint must be a host with an optional path: no login, query or fragment")
	}
	sub := strings.Trim(u.EscapedPath(), "/")
	sub = strings.Trim(strings.TrimSuffix(sub, "api/v4"), "/")
	srv := &server{root: u.Scheme + "://" + strings.ToLower(u.Host), host: strings.ToLower(u.Hostname()), sub: sub}
	if sub != "" {
		srv.root += "/" + sub
	}
	return srv, nil
}

// checkRedirect follows a redirect only for a read, and only inside the API of
// the same scheme, host and sub-path. Any other redirect is the answer itself,
// so the token never leaves the configured instance.
func checkRedirect(req *http.Request, via []*http.Request) error {
	first := via[0]
	prefix, _, ok := strings.Cut(first.URL.EscapedPath(), "/api/v4/")
	if !ok || len(via) > 5 || first.Method != http.MethodGet || req.Method != http.MethodGet ||
		req.URL.Scheme != first.URL.Scheme || !strings.EqualFold(req.URL.Host, first.URL.Host) ||
		req.URL.User != nil || !strings.HasPrefix(req.URL.EscapedPath(), prefix+"/api/v4/") {
		return http.ErrUseLastResponse
	}
	return nil
}

// call is one run of one verb.
type call struct {
	a       *Adapter
	ctx     context.Context
	verb    string
	args    []string
	stdin   []byte
	dry     bool
	out     *bytes.Buffer
	errb    *bytes.Buffer
	who     *identity
	where   *target
	unlock  []func()
	written string // the verb the write journal names, when it is not verb
}

func (c *call) arg(i int) string {
	if i < len(c.args) {
		return c.args[i]
	}
	return ""
}

func (c *call) println(s string) { c.out.WriteString(s + "\n") }

func (c *call) warn(format string, args ...any) {
	fmt.Fprintf(c.errb, format+"\n", args...)
}

// fail writes one stderr line and returns the status to exit with.
func (c *call) fail(code int, format string, args ...any) error {
	c.warn(format, args...)
	return &exitError{code: code}
}

func exit(code int) error { return &exitError{code: code} }

// report passes on what a request or git said.
func (c *call) report(err error) {
	if text := strings.TrimSpace(err.Error()); text != "" {
		c.warn("pipeline-vcs: %s: %s", c.verb, text)
	}
}

func (c *call) errText() string { return strings.TrimRight(validText(c.errb.String()), "\n") }

// dryRun prints a plan line; the caller returns right after it.
func (c *call) dryRun(format string, args ...any) error {
	c.println("[dry-run] " + fmt.Sprintf(format, args...))
	return nil
}

func (c *call) release() {
	for i := len(c.unlock) - 1; i >= 0; i-- {
		c.unlock[i]()
	}
	c.unlock = nil
}

func (c *call) env(name string) string { return c.a.env[name] }

func (c *call) envSet(name string) bool {
	_, ok := c.a.env[name]
	return ok
}

var cfgDefaults = map[string]string{
	"comments.enabled":              "true",
	"comments.header":               "**Agent:** {role} (talos)",
	"comments.templates_dir":        "templates/comments",
	"design.approval":               "none",
	"issues.assignee":               "self",
	"limits.max_conflict_rounds":    "3",
	"limits.max_fix_attempts":       "3",
	"limits.max_retries":            "5",
	"limits.max_total_dispatches":   "8",
	"markers.verify_authors":        "true",
	"merge.forbidden_files_replace": "false",
}

func (c *call) cfg(key string) string {
	name := "TALOS_CFG_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
	if v, ok := c.a.env[name]; ok {
		return strings.TrimRight(v, "\n")
	}
	if key == "limits.max_fix_attempts" && c.env("MAX_FIX_ATTEMPTS") != "" {
		return c.env("MAX_FIX_ATTEMPTS")
	}
	return cfgDefaults[key]
}

func (c *call) cfgInt(key string) int {
	if n, err := strconv.Atoi(strip(c.cfg(key))); err == nil && n >= 0 {
		return n
	}
	n, _ := strconv.Atoi(cfgDefaults[key])
	return n
}

// path resolves a file argument against the checkout.
func (c *call) path(p string) string {
	if filepath.IsAbs(p) || c.a.dir == "" {
		return p
	}
	return filepath.Join(c.a.dir, p)
}

// journal notes a successful write that is not idempotent, so a failover never
// repeats it.
func (c *call) journal() {
	name := firstText(c.written, c.verb)
	file := c.env("TALOS_WRITE_LOG")
	if file == "" {
		return
	}
	switch name {
	case "comment-issue", "comment-pr", "edit-pr-body", "create-pr", "create-issue", "approve-pr",
		"merge-pr", "close-issue", "record-attempt":
	default:
		return
	}
	f, err := os.OpenFile(c.path(file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return
	}
	_, _ = f.WriteString(name + "\n")
	_ = f.Close()
}

// ── The project ──────────────────────────────────────────────────────────────

type target struct {
	server  *server
	path    string // group/sub/project
	ref     string // path as one escaped path part
	repoArg string // what -R shows in a dry run
	host    string // the web host of issue URLs, "" when unknown
}

var (
	remoteURL   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_+.-]*)://(?:[^@/]*@)?([^/:]*)(:[0-9]*)?(?:/(.*))?$`)
	remoteSCP   = regexp.MustCompile(`^(?:[^@/:]+@)?[^/:]+:`)
	remoteLogin = regexp.MustCompile(`//[^@/]*@`)
)

type remote struct {
	scheme, host, port, path string
}

// splitRemote reads a project path, a URL or an scp-style remote.
func splitRemote(raw string) remote {
	var r remote
	raw = strip(raw)
	if m := remoteURL.FindStringSubmatch(raw); m != nil {
		r = remote{scheme: strings.ToLower(m[1]), host: m[2], port: strings.TrimPrefix(m[3], ":"), path: m[4]}
	} else if remoteSCP.MatchString(raw) {
		left, path, _ := strings.Cut(raw, ":")
		r = remote{scheme: "ssh", host: left[strings.LastIndexByte(left, '@')+1:], path: path}
	} else {
		r.path = raw
	}
	r.host = strings.ToLower(r.host)
	r.path = strings.TrimSuffix(strings.Trim(r.path, "/"), ".git")
	return r
}

func (r remote) web() bool { return r.scheme == "https" || r.scheme == "http" }

func (c *call) origin() string {
	out, err := c.git("", "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return strip(out)
}

// target resolves the instance and the project once a call.
func (c *call) target() (*target, error) {
	if c.where != nil {
		return c.where, nil
	}
	raw := c.a.repo
	var origin remote
	if raw == "" || c.a.server == nil {
		origin = splitRemote(c.origin())
	}
	repo := splitRemote(raw)
	t := &target{server: c.a.server, repoArg: remoteLogin.ReplaceAllString(raw, "//")}
	if raw == "" {
		repo = origin
		t.repoArg = repo.path
		if repo.host != defaultHost {
			t.repoArg = remoteLogin.ReplaceAllString(strings.TrimSuffix(strings.TrimSuffix(c.origin(), "/"), ".git"), "//")
		}
	}
	for _, host := range []string{repo.host, origin.host} {
		if t.host == "" && strings.Contains(host, ".") {
			t.host = host
		}
	}
	if t.server == nil {
		from := repo
		if from.host == "" {
			from = origin
		}
		if from.scheme == "http" {
			return nil, errors.New("the project is on a plain http instance; give its address as the endpoint")
		}
		host := from.host
		if !strings.Contains(host, ".") || host == "github.com" {
			host = defaultHost
		} else if from.web() && from.port != "" {
			host += ":" + from.port
		}
		srv, err := parseEndpoint("https://" + host)
		if err != nil {
			return nil, err
		}
		t.server = srv
	} else {
		t.host = t.server.host
	}
	t.path = repo.path
	if t.server.sub != "" && repo.web() {
		t.path = strings.TrimPrefix(t.path, t.server.sub+"/")
	}
	if t.path == "" {
		return nil, errors.New("could not resolve the GitLab project; set vcs.repo")
	}
	t.ref = quote(t.path, "")
	c.where = t
	return t, nil
}

// project is the REST reference of the project, for a request path.
func (c *call) project() (string, error) {
	t, err := c.target()
	if err != nil {
		return "", err
	}
	return "projects/" + t.ref, nil
}

// planProject is project for a dry run, which shows ":id" when nothing resolves.
func (c *call) planProject() string {
	p, err := c.project()
	if err != nil {
		return "projects/:id"
	}
	return p
}

// rarg is the -R part of a dry-run line, with a leading space.
func (c *call) rarg() string {
	t, err := c.target()
	if err != nil || t.repoArg == "" {
		return ""
	}
	return " -R " + t.repoArg
}

func (c *call) repoPath() string {
	t, err := c.target()
	if err != nil {
		return ""
	}
	return t.path
}

func (c *call) repoHost() string {
	t, err := c.target()
	if err != nil {
		return ""
	}
	return t.host
}

// baseBranch is the configured base, else the branch origin/HEAD names, else main.
func (c *call) baseBranch() string {
	if c.a.base != "" {
		return c.a.base
	}
	out, err := c.git("", "symbolic-ref", "refs/remotes/origin/HEAD")
	if err != nil {
		return "main"
	}
	return firstText(strings.TrimPrefix(strip(out), "refs/remotes/origin/"), "main")
}

// ── Requests ─────────────────────────────────────────────────────────────────

type reply struct {
	status int
	header http.Header
	body   []byte
}

// httpError is a request with no usable answer. unknown means that a write may
// have been applied: it is reported and never sent again.
type httpError struct {
	method  string
	path    string
	status  int
	msg     string
	unknown bool
	noSend  bool
}

func (e *httpError) Error() string {
	path, _, _ := strings.Cut(e.path, "?")
	text := e.method + " " + path + ": " + e.reason()
	if e.unknown {
		text += "; the outcome is unknown and it was not repeated, read the item before trying again"
	}
	return text
}

func (e *httpError) reason() string {
	if e.status == 0 {
		return e.msg
	}
	if e.msg == "" {
		return "HTTP " + strconv.Itoa(e.status)
	}
	return "HTTP " + strconv.Itoa(e.status) + ": " + e.msg
}

func isUnknown(err error) bool {
	var h *httpError
	return errors.As(err, &h) && h.unknown
}

func statusOf(err error) int {
	var h *httpError
	if errors.As(err, &h) {
		return h.status
	}
	return 0
}

// reasonOf is an error as a short phrase, for a list line or a log.
func reasonOf(err error) string {
	var h *httpError
	if errors.As(err, &h) {
		return h.reason()
	}
	return err.Error()
}

// send makes one request. body nil means none.
func (c *call) send(method, path string, body []byte) (*reply, error) {
	failure := &httpError{method: method, path: path, noSend: true}
	t, err := c.target()
	if err != nil {
		failure.msg = err.Error()
		return nil, failure
	}
	if c.a.token == "" {
		failure.msg = "no GitLab token: give Options.Token or GITLAB_TOKEN"
		return nil, failure
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, t.server.root+"/api/v4/"+path, reader)
	if err != nil {
		failure.msg = "the request address is not valid"
		return nil, failure
	}
	req.Header.Set("Authorization", "Bearer "+c.a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "talos-glvcs")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	write := method != http.MethodGet
	if err := c.ctx.Err(); err != nil {
		failure.msg = err.Error()
		return nil, failure
	}
	resp, err := c.a.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		var op *net.OpError
		failure.noSend = errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
		failure.unknown = write && !failure.noSend
		failure.msg = "no answer: " + oneLine(err.Error(), 300)
		return nil, failure
	}
	defer resp.Body.Close()
	failure.noSend = false
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if ok && (err != nil || len(data) > maxAnswerBytes) {
		failure.unknown = write
		failure.msg = "the answer could not be read"
		return nil, failure
	}
	if ok {
		return &reply{status: resp.StatusCode, header: resp.Header, body: data}, nil
	}
	failure.status = resp.StatusCode
	failure.msg = answerMessage(data, resp.StatusCode)
	failure.unknown = write && (resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		failure.msg = "a redirect that is not followed"
	}
	return &reply{status: resp.StatusCode, header: resp.Header, body: data}, failure
}

func answerMessage(data []byte, status int) string {
	if v, err := parseJSON(data); err == nil {
		o := asObject(v)
		msg := firstTruthy(o.get("message"), o.get("error_description"), o.get("error"))
		if s, ok := msg.(string); ok {
			return oneLine(s, 300)
		}
		if msg != nil {
			return oneLine(dumps(msg), 300)
		}
	}
	return http.StatusText(status)
}

// request is send with the reference's wait on a rate limit. HTTP 429 refuses
// the request before it is run, so it is the one answer after which a write is
// sent again.
func (c *call) request(method, path string, body []byte) (*reply, error) {
	limit := 5
	if s := strip(c.cfg("limits.max_retries")); isDigits(s) && len(s) < 6 {
		limit, _ = strconv.Atoi(s)
	} else {
		c.warn("pipeline-vcs: limits.max_retries must be a non-negative integer, got %s; using default 5", s)
	}
	for attempt := 1; ; attempt++ {
		rep, err := c.send(method, path, body)
		if err == nil {
			return rep, nil
		}
		if statusOf(err) != http.StatusTooManyRequests {
			return nil, err
		}
		if attempt > limit {
			c.warn("pipeline-vcs: %s: rate-limited; exhausted %d retries; last error: %s", c.verb, limit, reasonOf(err))
			return nil, err
		}
		wait := 60
		if s := strip(rep.header.Get("Retry-After")); isPositive(s) && len(s) < 3 {
			wait, _ = strconv.Atoi(s)
		} else if !isPositive(s) && attempt < 6 {
			wait = 1 << attempt
		}
		if wait > 60 {
			wait = 60
		}
		c.warn("pipeline-vcs: %s: rate-limited, retry %d/%d in %ds", c.verb, attempt, limit, wait)
		if perr := c.pause(float64(wait)); perr != nil {
			return nil, err
		}
	}
}

var sleepScale = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// pause sleeps, scaled by TALOS_RETRY_SLEEP_SCALE.
func (c *call) pause(seconds float64) error {
	scale := 1.0
	if s := c.env("TALOS_RETRY_SLEEP_SCALE"); sleepScale.MatchString(s) {
		scale, _ = strconv.ParseFloat(s, 64)
	}
	timer := time.NewTimer(time.Duration(seconds * scale * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *call) getObject(path string) (*object, error) {
	rep, err := c.request(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	v, err := parseJSON(rep.body)
	o := asObject(v)
	if err != nil || o == nil {
		return nil, &httpError{method: http.MethodGet, path: path, msg: "GitLab did not send the expected JSON object"}
	}
	return o, nil
}

func (c *call) getList(path string) ([]any, error) {
	rep, err := c.request(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	v, err := parseJSON(rep.body)
	list, ok := v.([]any)
	if err != nil || !ok {
		return nil, &httpError{method: http.MethodGet, path: path, msg: "GitLab did not send the expected JSON array"}
	}
	return list, nil
}

var nextLink = regexp.MustCompile(`<([^<>]*)>\s*;[^,<]*\brel="?next"?`)

// getAll reads every page of a list. Only the query of a next link is used, on
// the address asked for first, so a page never comes from another host. A page
// that fails or is no array fails the whole read: no partial list.
func (c *call) getAll(path string) ([]any, error) {
	bad := func(msg string) error { return &httpError{method: http.MethodGet, path: path, msg: msg} }
	base, query, _ := strings.Cut(path, "?")
	seen := map[string]bool{}
	all := []any{}
	for len(seen) < maxPages {
		if seen[query] {
			return nil, bad("the page links of GitLab repeat")
		}
		seen[query] = true
		at := base
		if query != "" {
			at += "?" + query
		}
		rep, err := c.request(http.MethodGet, at, nil)
		if err != nil {
			return nil, err
		}
		v, err := parseJSON(rep.body)
		list, ok := v.([]any)
		if err != nil || !ok {
			return nil, bad("expected a GitLab array")
		}
		all = append(all, list...)
		next := ""
		for _, link := range rep.header.Values("Link") {
			if m := nextLink.FindStringSubmatch(link); m != nil {
				u, err := url.Parse(m[1])
				if err != nil || u.RawQuery == "" {
					return nil, bad("a page link of GitLab is unreadable")
				}
				next = u.RawQuery
			}
		}
		if page := strip(rep.header.Get("X-Next-Page")); next == "" && page != "" {
			vals, err := url.ParseQuery(query)
			if err != nil || !isPositive(page) {
				return nil, bad("the next page of GitLab is unreadable")
			}
			vals.Set("page", page)
			next = vals.Encode()
		}
		if next == "" {
			return all, nil
		}
		query = next
	}
	return nil, bad("the list has too many pages")
}

// write sends a JSON object once; only a rate limit makes it go out again.
func (c *call) write(method, path string, payload *object) (*reply, error) {
	var body []byte
	if payload != nil {
		body = []byte(dumps(payload))
	}
	return c.request(method, path, body)
}

// object reads a write's answer; nil when it is no JSON object.
func (r *reply) object() *object {
	v, err := parseJSON(r.body)
	if err != nil {
		return nil
	}
	return asObject(v)
}

// ── git ──────────────────────────────────────────────────────────────────────

type gitError struct {
	code int
	msg  string
}

func (e *gitError) Error() string { return e.msg }

// git runs one git command, without a shell, in dir or the checkout.
func (c *call) git(dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(c.ctx, "git", args...)
	cmd.Dir = firstText(dir, c.a.dir)
	cmd.Env = append(append([]string(nil), c.a.envList...), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	failure := &gitError{code: -1, msg: "git " + args[0] + " failed"}
	var status *exec.ExitError
	if errors.As(err, &status) {
		failure.code = status.ExitCode()
	}
	if text := oneLine(remoteLogin.ReplaceAllString(stderr.String(), "//"), 300); text != "" {
		failure.msg += ": " + text
	}
	return stdout.String(), failure
}

func gitStatus(err error) int {
	var g *gitError
	if errors.As(err, &g) {
		return g.code
	}
	return 0
}

// commonDir is the git directory all linked worktrees share, "" outside git.
func (c *call) commonDir() string {
	out, err := c.git("", "rev-parse", "--git-common-dir")
	dir := strings.TrimRight(out, "\n")
	if err != nil || dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) {
		abs, err := filepath.Abs(filepath.Join(firstText(c.a.dir, "."), dir))
		if err != nil {
			return ""
		}
		dir = abs
	}
	return dir
}

// lock takes the lock directory of pipeline-lock.sh, so native and shell runs
// exclude each other, and frees it when the call ends or unlock is called.
func (c *call) lock(resource string, seconds int) (func(), bool) {
	dir := resource + ".lock.d"
	pidFile := filepath.Join(dir, "pid")
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return nil, false
	}
	token := strconv.Itoa(os.Getpid()) + ":" + hex.EncodeToString(random)
	old := func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && time.Since(info.ModTime()) > time.Minute
	}
	for try := 0; try < seconds*5; try++ {
		if os.Mkdir(dir, 0o777) == nil && createExclusive(pidFile, token) {
			free := func() {
				if readToken(pidFile) == token {
					removeAside(dir, token)
				}
			}
			c.unlock = append(c.unlock, free)
			return free, true
		}
		holder := readToken(pidFile)
		pid, _, _ := strings.Cut(holder, ":")
		if (pid != "" && !alive(pid)) || (pid == "" && old(dir)) {
			// Only the holder of the gate may remove a dead holder's lock, and
			// only while it is still that holder's.
			gate := dir + ".reclaim"
			if createExclusive(gate, token) {
				if readToken(pidFile) == holder && (pid != "" || old(dir)) {
					removeAside(dir, token)
				}
				if readToken(gate) == token {
					_ = os.Remove(gate)
				}
				continue
			}
		}
		select {
		case <-c.ctx.Done():
			return nil, false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, false
}

func createExclusive(path, token string) bool {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return false
	}
	_, werr := f.WriteString(token + "\n")
	return f.Close() == nil && werr == nil
}

func readToken(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(data), "\n")
}

func removeAside(dir, token string) {
	aside := dir + ".rm." + strings.ReplaceAll(token, ":", ".")
	if os.Rename(dir, aside) == nil {
		_ = os.RemoveAll(aside)
		return
	}
	_ = os.RemoveAll(dir)
}

func alive(pid string) bool {
	n, err := strconv.Atoi(pid)
	if err != nil || n <= 0 {
		return false
	}
	p, err := os.FindProcess(n)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ── Identity ─────────────────────────────────────────────────────────────────

// identity is the authenticated login, or why there is none: "unavailable" (not
// looked up, or no name), "refused" (a definite no) or "failed" (no reliable
// answer).
type identity struct {
	state string
	login string
}

var (
	loginShape = regexp.MustCompile(`^[A-Za-z0-9](-?[A-Za-z0-9])*(_[A-Za-z0-9]{1,39})?$`)
	upnShape   = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

func validLogin(s string) bool {
	if upnShape.MatchString(s) && len(s) <= 254 {
		return true
	}
	base := strings.TrimSuffix(s, "[bot]")
	handle, _, _ := strings.Cut(base, "_")
	return loginShape.MatchString(base) && len(handle) <= 39
}

func (c *call) identity() identity {
	if c.who != nil {
		return *c.who
	}
	who := identity{state: "refused"}
	if c.a.token == "" {
		who.state = "unavailable"
	} else if rep, err := c.request(http.MethodGet, "user", nil); err != nil {
		var h *httpError
		if errors.As(err, &h) && (h.status == 0 || h.status == http.StatusTooManyRequests ||
			h.status == http.StatusRequestTimeout || h.status >= 500) {
			who.state = "failed"
		}
	} else if o := rep.object(); o != nil {
		first, _, _ := strings.Cut(asText(o.get("username")), "\n")
		switch login := strip(first); {
		case login == "":
			who.state = "unavailable"
		case validLogin(login):
			who = identity{state: "ok", login: login}
		}
	}
	c.who = &who
	return who
}
