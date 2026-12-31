package hostauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/benmarte/talos/internal/config"
)

var (
	appSlug  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	errRepo  = errors.New("no repository: pass --repo owner/name")
	errKey   = errors.New("cannot read the app's private RSA key")
	errApp   = errors.New("missing or invalid GitHub App: run talos github-app create")
	errAPI   = errors.New("invalid response from GitHub")
)

type githubApp struct {
	checkout
	client *http.Client
}

func (c checkout) github() *githubApp {
	return &githubApp{c, &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
}

func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && domainLabel.MatchString(owner) && repoName.MatchString(name) && name != "." && name != ".."
}

func (c checkout) repo(ctx context.Context, explicit string) (string, error) {
	r := explicit
	if r == "" {
		if v, set := c.cfg.Get("vcs.repo"); set {
			var ok bool
			if r, ok = v.(string); !ok {
				return "", errRepo
			}
		}
	}
	if r == "" {
		remote := c.git(ctx, "remote", "get-url", "origin")
		if path, ok := strings.CutPrefix(remote, "git@github.com:"); ok {
			r = path
		} else {
			u, err := url.Parse(remote)
			if err != nil || !strings.EqualFold(u.Host, "github.com") || u.RawQuery != "" || u.Fragment != "" ||
				(u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "ssh") {
				return "", errRepo
			}
			r = strings.TrimPrefix(u.EscapedPath(), "/")
		}
		r = strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
	}
	if !validRepo(r) {
		return "", errRepo
	}
	return r, nil
}

// No URL, provider body, credential or transport error escapes this boundary.
// The one-time manifest conversion code is itself part of the request path.
func (g *githubApp) request(ctx context.Context, method, path, bearer string, body []byte) (int, []byte) {
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if strings.HasSuffix(path, "/contents/talos.pipeline.json") {
		req.Header.Set("Accept", "application/vnd.github.raw+json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, nil
	}
	const maxBody = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return 0, nil
	}
	return resp.StatusCode, data
}

func response(status, want int, data []byte, dst any, operation string) error {
	if status != want {
		return fmt.Errorf("%s answered HTTP %03d", operation, status)
	}
	if json.Unmarshal(data, dst) != nil || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errAPI
	}
	return nil
}

type appState struct {
	ID   int64  `json:"app_id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	Key  string `json:"key"`
}

func (s appState) valid() bool {
	return s.ID > 0 && appSlug.MatchString(s.Slug) && (s.Key == "file" || s.Key == "keychain")
}

func parseKey(data []byte) (*rsa.PrivateKey, error) {
	block, rest := pem.Decode(data)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errKey
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, _ = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		v, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
		key, _ = v.(*rsa.PrivateKey)
	}
	if key == nil || key.N.BitLen() < 2048 || key.Validate() != nil {
		return nil, errKey
	}
	return key, nil
}

func (c checkout) keychain(ctx context.Context, id int64) ([]byte, error) {
	if runtime.GOOS != "darwin" {
		return nil, errKey
	}
	data, err := c.output(ctx, nil, "/usr/bin/security", "find-generic-password", "-s", "talos-github-app", "-a", strconv.FormatInt(id, 10), "-w")
	if err != nil {
		return nil, errKey
	}
	key, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(data)))
	if err != nil {
		return nil, errKey
	}
	return key, nil
}

func (c checkout) save(ctx context.Context, dir string, s appState, key []byte) error {
	if _, err := parseKey(key); err != nil {
		return err
	}
	if s.Key == "keychain" {
		// security -i reads the password from stdin, not the process list.
		line := fmt.Sprintf("add-generic-password -U -s talos-github-app -a %d -w %s\n", s.ID, base64.StdEncoding.EncodeToString(key))
		if _, err := c.output(ctx, strings.NewReader(line), "/usr/bin/security", "-i"); err != nil {
			return errKey
		}
		got, err := c.keychain(ctx, s.ID)
		if err != nil || !bytes.Equal(got, key) {
			return errKey
		}
	} else if err := writePrivate(filepath.Join(dir, fmt.Sprintf("%d.pem", s.ID)), key); err != nil {
		return err
	}
	data, _ := json.Marshal(s)
	return writePrivate(filepath.Join(dir, "app.json"), append(data, '\n'))
}

func (c checkout) jwt(ctx context.Context) (appState, string, error) {
	var state appState
	dir, err := c.appDir(false)
	if os.IsNotExist(err) {
		return state, "", errApp
	}
	if err != nil {
		return state, "", err
	}
	data, err := readPrivate(filepath.Join(dir, "app.json"))
	if err != nil || json.Unmarshal(data, &state) != nil || !state.valid() {
		return state, "", errApp
	}
	if state.Key == "keychain" {
		data, err = c.keychain(ctx, state.ID)
	} else {
		data, err = readPrivate(filepath.Join(dir, fmt.Sprintf("%d.pem", state.ID)))
	}
	if err != nil {
		return state, "", errKey
	}
	key, err := parseKey(data)
	if err != nil {
		return state, "", err
	}
	now := c.now()
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":"%d"}`, now-60, now+480, state.ID)
	encode := base64.RawURLEncoding.EncodeToString
	message := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode([]byte(claims))
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return state, "", errKey
	}
	return state, message + "." + encode(sig), nil
}

type identifier struct {
	ID int64 `json:"id"`
}

func (g *githubApp) installation(ctx context.Context, repo, slug, jwt string) (int64, error) {
	status, data := g.request(ctx, "GET", "/repos/"+repo+"/installation", jwt, nil)
	if status == 404 {
		return 0, fmt.Errorf("the app is not installed on %s: install it at https://github.com/apps/%s/installations/new", repo, slug)
	}
	var inst identifier
	if err := response(status, 200, data, &inst, "reading the app's installation"); err != nil {
		return 0, err
	}
	if inst.ID <= 0 {
		return 0, errAPI
	}
	return inst.ID, nil
}

func (g *githubApp) mint(ctx context.Context, jwt string, id int64, repo string) (string, int64, error) {
	var body []byte
	if repo != "" {
		_, name, _ := strings.Cut(repo, "/")
		body, _ = json.Marshal(map[string][]string{"repositories": {name}})
	}
	status, data := g.request(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", id), jwt, body)
	var answer struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires_at"`
	}
	if err := response(status, 201, data, &answer, "the installation token exchange"); err != nil {
		return "", 0, err
	}
	if !repoName.MatchString(answer.Token) || !validToken(answer.Token) || answer.Expires.Unix() <= g.now() {
		return "", 0, errors.New("GitHub answered no usable installation token")
	}
	return answer.Token, answer.Expires.Unix(), nil
}

func (g *githubApp) repositoryToken(ctx context.Context, explicit string) (string, int64, error) {
	repo, err := g.repo(ctx, explicit)
	if err != nil {
		return "", 0, err
	}
	state, jwt, err := g.jwt(ctx)
	if err != nil {
		return "", 0, err
	}
	id, err := g.installation(ctx, repo, state.Slug, jwt)
	if err != nil {
		return "", 0, err
	}
	return g.mint(ctx, jwt, id, repo)
}

// Operator operations must never use an installation/stage identity. Resolve
// only the operator's stored github.com login; do not consult token_command.
func (c checkout) operator(ctx context.Context) (string, error) {
	if c.env == nil {
		c.env = os.Environ()
	} else {
		c.env = slices.Clone(c.env)
	}
	c.env = slices.DeleteFunc(c.env, func(e string) bool {
		key, _, _ := strings.Cut(e, "=")
		return key == "GH_TOKEN" || key == "GITHUB_TOKEN" || key == "GH_HOST" || key == "GH_ENTERPRISE_TOKEN" || key == "GITHUB_ENTERPRISE_TOKEN" || key == "GH_DEBUG"
	})
	out, err := c.output(ctx, nil, c.program("gh"), "auth", "token", "--hostname", "github.com")
	token := string(bytes.TrimSpace(out))
	if err != nil || !validToken(token) || strings.HasPrefix(token, "ghs_") {
		return "", errors.New("sign in to github.com as the operator with gh")
	}
	return token, nil
}

func manifest(name, home string) map[string]any {
	return map[string]any{
		"name": name, "url": home, "description": "Talos pipeline agents", "public": false, "default_events": []string{},
		"default_permissions": map[string]string{
			"contents": "write", "pull_requests": "write", "issues": "write", "statuses": "write", "checks": "write", "workflows": "write",
			"actions": "read", "administration": "read", "metadata": "read",
		},
	}
}

// The form is a one-use capability, not a public web server. The exact Host
// check blocks DNS rebinding; the callback requires a second, independent nonce.
func manifestPage(host, path, state string, data []byte, result chan<- string) http.Handler {
	var opened, finished atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action https://github.com; script-src 'unsafe-inline'; frame-ancestors 'none'")
		if r.Method != "GET" || r.Host != host {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case path:
			if !opened.CompareAndSwap(false, true) {
				w.WriteHeader(410)
				return
			}
			fmt.Fprintf(w, `<!doctype html><title>Talos GitHub App</title><form id="f" method="post" action="https://github.com/settings/apps/new?state=%s"><input type="hidden" name="manifest" value="%s"><button>Create the GitHub App on GitHub</button></form><script>document.getElementById("f").submit()</script>`, state, html.EscapeString(string(data)))
		case "/callback":
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || !opened.Load() || len(q["state"]) != 1 || q.Get("state") != state || len(q["code"]) != 1 || !appSlug.MatchString(q.Get("code")) {
				w.WriteHeader(400)
				return
			}
			if !finished.CompareAndSwap(false, true) {
				w.WriteHeader(410)
				return
			}
			io.WriteString(w, "<p>Done: go back to the terminal. This tab can be closed.</p>")
			result <- q.Get("code")
		default:
			w.WriteHeader(404)
		}
	})
}

func (c checkout) flow(ctx context.Context, m map[string]any, stderr io.Writer) (string, error) {
	failure := errors.New("GitHub sent back no code: the app was not created")
	if command := c.getenv("TALOS_GITHUB_APP_FLOW"); command != "" {
		data, _ := json.Marshal(m)
		out, err := c.shell(ctx, command, data)
		out = bytes.TrimRight(out, "\r\n")
		code := string(out[bytes.LastIndexByte(out, '\n')+1:])
		if err != nil || !appSlug.MatchString(code) {
			return "", failure
		}
		return code, nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", errors.New("cannot listen on loopback")
	}
	host := ln.Addr().String()
	path := "/" + rand.Text() + "/"
	m["redirect_url"] = "http://" + host + "/callback"
	data, _ := json.Marshal(m)
	result := make(chan string, 1)
	srv := &http.Server{Handler: manifestPage(host, path, rand.Text(), data, result), ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	defer srv.Close()
	done := make(chan struct{})
	go func() { _ = srv.Serve(ln); close(done) }()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	address := "http://" + host + path
	fmt.Fprintf(stderr, "github-app: open %s in a browser signed in to GitHub (waiting up to 10 minutes)\n", address)
	if runtime.GOOS == "darwin" {
		_, _ = c.output(ctx, strings.NewReader(`open location "`+address+`"`), "/usr/bin/osascript")
	}
	select {
	case code := <-result:
		// Finish flushing the callback before closing other idle clients.
		flush, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(flush)
		return code, nil
	case <-ctx.Done():
	case <-done:
	}
	return "", failure
}

func (g *githubApp) create(ctx context.Context, name string, stdout, stderr io.Writer) error {
	home := "https://github.com"
	if token, err := g.operator(ctx); err == nil {
		status, data := g.request(ctx, "GET", "/user", token, nil)
		var u struct{ Login string }
		if response(status, 200, data, &u, "reading operator login") == nil && domainLabel.MatchString(u.Login) {
			home += "/" + u.Login
			if name == "" {
				name = u.Login + "-agents"
			}
		}
	}
	if name == "" {
		return errors.New("could not read your GitHub login: pass --name <name>")
	}
	dir, err := g.appDir(true)
	if err != nil {
		return err
	}
	var old appState
	prev, err := readPrivate(filepath.Join(dir, "app.json"))
	if !os.IsNotExist(err) && (err != nil || json.Unmarshal(prev, &old) != nil || !old.valid()) {
		return errPrivate
	}
	code, err := g.flow(ctx, manifest(name, home), stderr)
	if err != nil {
		return err
	}
	status, data := g.request(ctx, "POST", "/app-manifests/"+code+"/conversions", "", nil)
	var result struct {
		ID        int64
		Slug, PEM string
	}
	if err := response(status, 201, data, &result, "exchanging GitHub's code"); err != nil {
		return err
	}
	s := appState{result.ID, result.Slug, name, "file"}
	if runtime.GOOS == "darwin" {
		s.Key = "keychain"
	}
	if !s.valid() {
		return errAPI
	}
	if err := g.save(ctx, dir, s, []byte(result.PEM)); err != nil {
		return err
	}
	if old.ID != 0 && old.ID != s.ID {
		fmt.Fprintf(stderr, "github-app: replaces app %d in app.json\n", old.ID)
	}
	fmt.Fprintf(stdout, "app_id=%d\napp=%s\nkey=%s\ninstall=https://github.com/apps/%s/installations/new\n", s.ID, s.Slug, s.Key, s.Slug)
	fmt.Fprintln(stderr, `github-app: install it, then set vcs.token_command to "talos github-app token"`)
	return nil
}

func (g *githubApp) doctor(ctx context.Context, stdout io.Writer) error {
	repo, err := g.repo(ctx, "")
	if err != nil {
		return err
	}
	state, jwt, err := g.jwt(ctx)
	if err != nil {
		return err
	}
	status, data := g.request(ctx, "GET", "/app", jwt, nil)
	var app struct{ Slug string }
	if err := response(status, 200, data, &app, "reading the app as itself"); err != nil {
		return err
	}
	if !appSlug.MatchString(app.Slug) || app.Slug != state.Slug {
		return errApp
	}
	bot := app.Slug + "[bot]"
	fmt.Fprintln(stdout, "bot="+bot)
	id, err := g.installation(ctx, repo, app.Slug, jwt)
	if err != nil {
		return err
	}
	scoped, _, err := g.mint(ctx, jwt, id, repo)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "token=minted repo="+repo)
	all, _, err := g.mint(ctx, jwt, id, "")
	if err != nil {
		return err
	}
	status, data = g.request(ctx, "GET", "/installation/repositories?per_page=1", all, nil)
	var answer struct {
		Count *int `json:"total_count"`
	}
	count := "unknown"
	if status == 200 && json.Unmarshal(data, &answer) == nil && answer.Count != nil && *answer.Count >= 0 {
		count = strconv.Itoa(*answer.Count)
	}
	fmt.Fprintf(stdout, "installation=%d repositories=%s\n", id, count)
	// Deliberately invalid twice: this can never create a ruleset, even if
	// the installation was accidentally granted administration write.
	status, _ = g.request(ctx, "POST", "/repos/"+repo+"/rulesets", scoped, []byte(`{"name":"","enforcement":"talos-doctor-probe","rules":[]}`))
	result := "ok"
	switch status {
	case 403:
		fmt.Fprintln(stdout, "ruleset_write=refused")
	case 200, 201, 422:
		fmt.Fprintln(stdout, "ruleset_write=allowed")
		result = "fail"
	default:
		fmt.Fprintf(stdout, "ruleset_write=unknown http=%03d\n", status)
		result = "warn"
	}
	command, _ := g.cfg.Get("vcs.token_command")
	text, _ := command.(string)
	wiring := "other"
	if text == "" {
		wiring = "unset"
	} else if appCommand.MatchString(text) {
		wiring = "set"
	}
	authors, _ := g.cfg.Get("markers.trusted_authors")
	list, _ := authors.([]any)
	trust := "missing-bot"
	if slices.Contains(list, any(bot)) {
		trust = "has-bot"
	}
	value, _ := g.cfg.Get("issues.assignee")
	login, _ := value.(string)
	assignee := "set"
	if login == "" || login == "self" {
		assignee = "self"
	}
	if result == "ok" && (wiring != "set" || trust != "has-bot" || assignee != "set" || count == "unknown") {
		result = "warn"
	}
	fmt.Fprintf(stdout, "vcs.token_command=%s\nmarkers.trusted_authors=%s\nissues.assignee=%s\ndoctor=%s\n", wiring, trust, assignee, result)
	if result == "fail" {
		return errors.New("the app may write rulesets: set its administration permission to read")
	}
	return nil
}

func (g *githubApp) repositories(ctx context.Context) ([]string, error) {
	_, jwt, err := g.jwt(ctx)
	if err != nil {
		return nil, err
	}
	var repos []string
	seen := make(map[string]bool)
	for page := 1; ; page++ {
		status, data := g.request(ctx, "GET", fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, nil)
		var installations []identifier
		if err := response(status, 200, data, &installations, "listing the app's installations"); err != nil {
			return nil, err
		}
		for _, inst := range installations {
			if inst.ID <= 0 {
				return nil, errAPI
			}
			token, _, err := g.mint(ctx, jwt, inst.ID, "")
			if err != nil {
				return nil, err
			}
			for n := 1; ; n++ {
				status, data := g.request(ctx, "GET", fmt.Sprintf("/installation/repositories?per_page=100&page=%d", n), token, nil)
				var result struct {
					Repos []struct {
						Name string `json:"full_name"`
					} `json:"repositories"`
				}
				if err := response(status, 200, data, &result, "listing repositories"); err != nil {
					return nil, err
				}
				if result.Repos == nil {
					return nil, errAPI
				}
				for _, r := range result.Repos {
					if !validRepo(r.Name) {
						return nil, errAPI
					}
					if !seen[r.Name] {
						repos = append(repos, r.Name)
						seen[r.Name] = true
					}
				}
				if len(result.Repos) < 100 {
					break
				}
			}
		}
		if len(installations) < 100 {
			return repos, nil
		}
	}
}

const rulesetName = "talos-default-branch"

func requiredChecks(root map[string]any) ([]string, error) {
	if root == nil {
		return nil, errConfig
	}
	section, present := root["merge"]
	if !present {
		return nil, nil
	}
	merge, ok := section.(map[string]any)
	if !ok {
		return nil, errConfig
	}
	value, present := merge["required_checks"]
	if !present {
		return nil, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, errConfig
	}
	checks := make([]string, 0, len(list))
	for _, v := range list {
		check, ok := v.(string)
		if !ok || strings.TrimSpace(check) == "" || strings.IndexFunc(check, func(r rune) bool { return r < 32 || r == 127 }) != -1 {
			return nil, errConfig
		}
		checks = append(checks, check)
	}
	return checks, nil
}

func (g *githubApp) checks(ctx context.Context, repo, local, operator string) ([]string, error) {
	if strings.EqualFold(repo, local) {
		// Only the project may set merge.required_checks. A dropped value
		// cannot stand in for an empty list when updating a live ruleset.
		for _, w := range g.cfg.Warnings() {
			if strings.Contains(w, "merge.required_checks") || strings.Contains(w, "partial-read") {
				return nil, errConfig
			}
		}
		return requiredChecks(g.cfg.Snapshot())
	}
	status, data := g.request(ctx, "GET", "/repos/"+repo+"/contents/talos.pipeline.json", operator, nil)
	if status == 404 {
		return nil, nil
	}
	var root map[string]any
	if err := response(status, 200, data, &root, "reading talos.pipeline.json"); err != nil {
		return nil, err
	}
	return requiredChecks(root)
}

func ruleset(checks []string) []byte {
	type object = map[string]any
	rules := []object{
		{"type": "deletion"}, {"type": "non_fast_forward"},
		{"type": "pull_request", "parameters": object{
			"required_approving_review_count": 0, "dismiss_stale_reviews_on_push": false, "require_code_owner_review": false,
			"require_last_push_approval": false, "required_review_thread_resolution": false,
		}},
	}
	if len(checks) != 0 {
		required := make([]object, 0, len(checks))
		for _, check := range checks {
			required = append(required, object{"context": check})
		}
		rules = append(rules, object{"type": "required_status_checks", "parameters": object{
			"strict_required_status_checks_policy": false, "required_status_checks": required,
		}})
	}
	data, _ := json.MarshalIndent(object{
		"name": rulesetName, "target": "branch", "enforcement": "active", "bypass_actors": []string{},
		"conditions": object{"ref_name": object{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}}, "rules": rules,
	}, "", "  ")
	return data
}

func (g *githubApp) protectOne(ctx context.Context, repo, local, operator string, yes bool, answers *bufio.Scanner, stdout, stderr io.Writer) error {
	checks, err := g.checks(ctx, repo, local, operator)
	if err != nil {
		return fmt.Errorf("skipped %s: its required checks are unknown (%w)", repo, err)
	}
	body := ruleset(checks)
	if _, err := fmt.Fprintf(stdout, "ruleset repo=%s\n%s\n", repo, body); err != nil {
		return errors.New("could not display the proposed ruleset")
	}
	if !yes {
		fmt.Fprintf(stderr, "github-app: write this ruleset to %s as your own login? [y/N] ", repo)
		if !answers.Scan() || (!strings.EqualFold(answers.Text(), "y") && !strings.EqualFold(answers.Text(), "yes")) {
			fmt.Fprintln(stdout, "skipped repo="+repo)
			return nil
		}
	}
	// An unreadable list is not evidence that we should create another
	// ruleset. Only touch rules belonging to this repository.
	path := "/repos/" + repo + "/rulesets"
	var id int64
	for page := 1; ; page++ {
		status, data := g.request(ctx, "GET", fmt.Sprintf("%s?includes_parents=false&per_page=100&page=%d", path, page), operator, nil)
		var existing []struct {
			Name string
			ID   int64
		}
		if err := response(status, 200, data, &existing, "reading rulesets"); err != nil {
			return err
		}
		for _, rule := range existing {
			if rule.Name == "" || rule.ID <= 0 {
				return errAPI
			}
			if rule.Name == rulesetName {
				if id != 0 {
					return errors.New("multiple matching rulesets")
				}
				id = rule.ID
			}
		}
		if len(existing) < 100 {
			break
		}
	}
	method, want := "POST", 201
	if id != 0 {
		method, want = "PUT", 200
		path += "/" + strconv.FormatInt(id, 10)
	}
	status, data := g.request(ctx, method, path, operator, body)
	var result identifier
	if err := response(status, want, data, &result, "writing the ruleset"); err != nil {
		return err
	}
	if result.ID <= 0 || id != 0 && id != result.ID {
		return errAPI
	}
	fmt.Fprintf(stdout, "protected repo=%s ruleset=%d\n", repo, result.ID)
	return nil
}

func (g *githubApp) protect(ctx context.Context, repo string, all, yes bool, stdin io.Reader, stdout, stderr io.Writer) error {
	local, _ := g.repo(ctx, "")
	var repos []string
	if !all {
		if repo == "" {
			repo = local
		}
		if !validRepo(repo) {
			return errRepo
		}
		repos = []string{repo}
	}
	operator, err := g.operator(ctx)
	if err != nil {
		return err
	}
	if all {
		repos, err = g.repositories(ctx)
		if err != nil {
			return err
		}
	}
	answers := bufio.NewScanner(stdin)
	var failures []error
	for _, repo := range repos {
		if err := g.protectOne(ctx, repo, local, operator, yes, answers, stdout, stderr); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", repo, err))
		}
	}
	return errors.Join(failures...)
}

// App runs the GitHub-only operator commands. Argument and output-channel
// checks precede every provider action, including loading a keychain key.
func App(ctx context.Context, dir string, env []string, cfg *config.Config, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := checkout{dir, env, cfg}
	usage := func() int {
		fmt.Fprintln(stderr, "usage: talos github-app create [--name <name>] | token [--repo owner/name] | protect [--repo owner/name | --all] [--yes] | doctor")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	verb := args[0]
	var name, repo string
	var all, yes bool
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--repo":
			if (verb != "token" && verb != "protect") || all || repo != "" || i+1 >= len(args) || !validRepo(args[i+1]) {
				return usage()
			}
			i++
			repo = args[i]
		case "--name":
			if verb != "create" || name != "" || i+1 >= len(args) {
				return usage()
			}
			i++
			name = args[i]
			if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
				return usage()
			}
		case "--all":
			if verb != "protect" || all || repo != "" {
				return usage()
			}
			all = true
		case "--yes":
			if verb != "protect" || yes {
				return usage()
			}
			yes = true
		default:
			return usage()
		}
	}
	provider, err := c.provider()
	if err != nil {
		if verb == "protect" && repo != "" {
			fmt.Fprintf(stderr, "github-app: skipped %s: its required checks are unknown\n", repo)
		}
		fmt.Fprintln(stderr, "github-app:", err)
		return 1
	}
	if provider != "github" {
		fmt.Fprintf(stderr, "github-app: vcs.provider is %s; github-app needs the github provider\n", provider)
		return 2
	}
	if c.getenv("TALOS_RESULT_READONLY") == "1" || c.getenv("TALOS_ROLE") != "" || c.getenv("TALOS_DISPATCH_ID") != "" || c.getenv("TALOS_RUN_PID") != "" || c.getenv("TALOS_RUN_POLICY") != "" {
		fmt.Fprintln(stderr, "github-app: operator command unavailable during a run")
		return 2
	}
	g := c.github()
	switch verb {
	case "create":
		err = g.create(ctx, name, stdout, stderr)
	case "doctor":
		err = g.doctor(ctx, stdout)
	case "protect":
		err = g.protect(ctx, repo, all, yes, stdin, stdout, stderr)
	case "token":
		// Preserve the explicit two-line token protocol only over a private
		// pipe. Never let it become terminal, log, or redirected file output.
		f, ok := stdout.(*os.File)
		if !ok || !privatePipe(f) {
			fmt.Fprintln(stderr, "github-app: token requires a private output pipe")
			return 2
		}
		var token string
		var expiry int64
		token, expiry, err = g.repositoryToken(ctx, repo)
		if err == nil {
			if _, writeErr := fmt.Fprintf(f, "%s\n%d\n", token, expiry); writeErr != nil {
				err = errors.New("token response failed")
			}
		}
	default:
		return usage()
	}
	if err != nil {
		fmt.Fprintln(stderr, "github-app:", err)
		return 1
	}
	return 0
}

func privatePipe(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeNamedPipe != 0 && fi.Mode().Perm()&0077 == 0 && owned(fi)
}
