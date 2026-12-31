package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/ghvcs"
)

// #1770: a dry run, a status update and create-issue's board add name the
// repository the same way: the provider's resolve-repo, which honors
// vcs.repo / PIPELINE_REPO and otherwise reads a github.com origin. All of it
// runs offline: a stand-in git answers the origin, and any HTTP request the
// test does not answer fails it.

// spy passes calls on to the real provider client and records their verbs. A
// board credential is refused unless allowed.
type spy struct {
	t       *testing.T
	next    backend
	verbs   []string
	tokenOK bool
}

func (s *spy) Do(ctx context.Context, verb string, args []string, in []byte) ([]byte, error) {
	s.verbs = append(s.verbs, verb)
	return s.next.Do(ctx, verb, args, in)
}

func (s *spy) BoardToken(ctx context.Context) (string, error) {
	s.verbs = append(s.verbs, "token")
	if !s.tokenOK {
		s.t.Error("a board credential was asked for")
		return "", errors.New("refused by the test")
	}
	return s.next.BoardToken(ctx)
}

// wrote reports a call other than the local repository read.
func (s *spy) wrote() bool {
	for _, verb := range s.verbs {
		if verb != "resolve-repo" {
			return true
		}
	}
	return false
}

// fakeGit is a git that only answers `remote get-url origin`, from $ORIGIN;
// with no ORIGIN it fails as git does for a missing remote.
func fakeGit(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1 $2 $3\" = 'remote get-url origin' ] && [ -n \"$ORIGIN\" ]; then printf '%s\\n' \"$ORIGIN\"; exit 0; fi\nexit 2\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func preview(t *testing.T, b *Board) (out, diag string, s *spy) {
	t.Helper()
	s = &spy{t: t, next: b.client}
	b.client = s
	var o, d bytes.Buffer
	if err := b.Status(t.Context(), 393, "Ready", true, false, &o, &d); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	return o.String(), d.String(), s
}

func ghPreview(owner, slug string) string {
	return fmt.Sprintf("[dry-run] gh project item-add 7 --owner %s --url https://github.com/%s/issues/393\n"+
		"[dry-run] gh project item-edit --id <item-id> --project-id <project-id> --field-id <field-id> --single-select-option-id <option-id>\n"+
		"#393 → Ready (dry-run)\n", owner, slug)
}

func TestDryRunResolvesTheRepositoryLikeALiveMove(t *testing.T) {
	bin := fakeGit(t)
	const plain = `{"vcs":{"provider":"github"},"board":{"project_number":7}}`
	const personal = `{"vcs":{"provider":"github"},"board":{"project_number":7,"owner":"personal-user"}}`
	for _, tc := range []struct {
		name, config, origin string
		env                  []string
		want                 string // empty: skipped as repository-unresolved
	}{
		{"scp-like ssh", plain, "git@github.com:acme/widget.git", nil, ghPreview("acme", "acme/widget")},
		{"scp-like ssh without .git", plain, "git@github.com:acme/widget", nil, ghPreview("acme", "acme/widget")},
		{"ssh url", plain, "ssh://git@github.com/acme/widget", nil, ghPreview("acme", "acme/widget")},
		{"ssh url with port", plain, "ssh://git@ssh.github.com:443/acme/widget.git", nil, ghPreview("acme", "acme/widget")},
		{"https", plain, "https://github.com/acme/widget.git", nil, ghPreview("acme", "acme/widget")},
		{"https without .git", plain, "https://github.com/acme/widget", nil, ghPreview("acme", "acme/widget")},
		{"https with credentials", plain, "https://someone:s3cr3t@github.com/acme/widget.git", nil, ghPreview("acme", "acme/widget")},
		{"vcs.repo wins over origin", `{"vcs":{"provider":"github","repo":"other/thing"},"board":{"project_number":7}}`,
			"git@github.com:acme/widget.git", nil, ghPreview("other", "other/thing")},
		{"PIPELINE_REPO wins over origin", plain, "git@github.com:acme/widget.git", []string{"PIPELINE_REPO=other/thing"}, ghPreview("other", "other/thing")},
		{"personal board for an org repository", personal, "git@github.com:acme/widget.git", nil, ghPreview("personal-user", "acme/widget")},
		{"PIPELINE_BOARD_OWNER alone", plain, "git@github.com:acme/widget.git", []string{"PIPELINE_BOARD_OWNER=personal-user"}, ghPreview("personal-user", "acme/widget")},
		{"non-GitHub origin", plain, "git@gitlab.com:acme/widget.git", nil, ""},
		{"GitHub lookalike origin", plain, "https://github.com.example.test/acme/widget.git", nil, ""},
		{"no origin", plain, "", nil, ""},
		{"malformed origin", plain, "not a remote", nil, ""},
		{"too deep a path", plain, "https://github.com/acme/widget/extra.git", nil, ""},
		{"board owner but no repository", personal, "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, tc.config, append([]string{"PATH=" + bin, "ORIGIN=" + tc.origin}, tc.env...)...)
			out, diag, s := preview(t, b)
			if s.wrote() {
				t.Fatalf("a dry run asked the provider for %v", s.verbs)
			}
			for _, private := range []string{"someone", "s3cr3t", b.cfg.Sources().Project} {
				if private != "" && strings.Contains(out+diag, private) {
					t.Fatalf("private text %q in %q", private, out+diag)
				}
			}
			if tc.want == "" {
				if out != "" || diag != "pipeline-status: board update skipped cause=repository-unresolved; set vcs.repo (PIPELINE_REPO) or use a github.com origin\n" {
					t.Fatalf("out %q diag %q", out, diag)
				}
				return
			}
			if out != tc.want || diag != "" {
				t.Fatalf("out %q diag %q, want %q", out, diag, tc.want)
			}
		})
	}
}

func TestDryRunTokenGraphQLUsesTheResolvedRepository(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"github-api"},"board":{"project_number":7}}`, "PATH="+fakeGit(t), "ORIGIN=git@github.com:acme/widget.git")
	out, _, s := preview(t, b)
	if s.wrote() || !strings.Contains(out, "addProjectV2ItemById for https://github.com/acme/widget/issues/393\n") {
		t.Fatalf("%q %v", out, s.verbs)
	}
}

func TestDisabledBoardStaysSilent(t *testing.T) {
	for _, text := range []string{
		`{"vcs":{"provider":"github"},"board":{"enabled":false,"project_number":7}}`,
		`{"vcs":{"provider":"github"}}`,
	} {
		b := fixture(t, text, "PATH="+fakeGit(t), "ORIGIN=git@github.com:acme/widget.git")
		out, diag, s := preview(t, b)
		if out != "" || strings.Contains(diag, "cause=") || len(s.verbs) != 0 {
			t.Fatalf("%s: out %q diag %q calls %v", text, out, diag, s.verbs)
		}
		if err := b.AddIssue(t.Context(), 393, []string{"pipeline:ready"}); err != nil || len(s.verbs) != 0 {
			t.Fatalf("%s: %v %v", text, err, s.verbs)
		}
	}
}

// writeFile writes one file, making its directory.
func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A linked worktree: `.git` is a file, the origin lives in the common
// directory's config. The real git reads it (only `remote get-url`); the
// layout is written by hand, so no git command writes anything. A GIT_DIR
// inherited from a hook must not redirect the read.
func TestLinkedWorktreeWithSSHOrigin(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	if out, err := exec.Command(real, "--version").CombinedOutput(); err != nil {
		t.Skipf("git is not usable here: %v: %s", err, out)
	}
	root := t.TempDir()
	common := filepath.Join(root, "main", ".git")
	tree := filepath.Join(root, "lane")
	writeFile(t, filepath.Join(common, "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(common, "config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:acme/widget.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n")
	for _, dir := range []string{"objects", "refs/heads"} {
		if err := os.MkdirAll(filepath.Join(common, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	admin := filepath.Join(common, "worktrees", "lane")
	writeFile(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/lane\n")
	writeFile(t, filepath.Join(admin, "commondir"), "../..\n")
	writeFile(t, filepath.Join(admin, "gitdir"), filepath.Join(tree, ".git")+"\n")
	writeFile(t, filepath.Join(tree, ".git"), "gitdir: "+admin+"\n")
	writeFile(t, filepath.Join(tree, "talos.pipeline.json"), `{"vcs":{"provider":"github"},"board":{"project_number":7,"owner":"personal-user"}}`)

	elsewhere := filepath.Join(root, "elsewhere")
	writeFile(t, filepath.Join(elsewhere, "config"), "[remote \"origin\"]\n\turl = git@github.com:wrong/repo.git\n")
	env := []string{
		"PATH=" + filepath.Dir(real) + ":/usr/bin:/bin", "HOME=" + root, "TALOS_HOME=" + root + "/talos",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_DIR=" + elsewhere,
		"PIPELINE_CONFIG=" + filepath.Join(tree, "talos.pipeline.json"),
	}
	cfg, err := config.Load(t.Context(), tree, env)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(tree, env, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected HTTP request")
		return nil, nil
	})
	out, diag, s := preview(t, b)
	if out != ghPreview("personal-user", "acme/widget") || diag != "" || s.wrote() {
		t.Fatalf("out %q diag %q calls %v", out, diag, s.verbs)
	}
}

// lookupPage answers the board lookup for slug's issue n, its project
// holding a Status field with the given option names.
func lookupPage(slug string, n int, items string, options ...string) string {
	opts := make([]string, len(options))
	for i, name := range options {
		opts[i] = fmt.Sprintf(`{"name":%q,"id":"O%d"}`, name, i)
	}
	return fmt.Sprintf(`{"data":{"repositoryOwner":{"projectV2":{"id":"P","number":4,"field":{"id":"F","name":"Status","options":[%s]}}},"repository":{"nameWithOwner":%q,"issue":{"id":"I","number":%d,"projectItems":{"nodes":%s,"pageInfo":{"hasNextPage":false}}}}}}`,
		strings.Join(opts, ","), slug, n, items)
}

const movedReady = `{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"M","project":{"id":"P"},"content":{"id":"I"},"fieldValueByName":{"field":{"id":"F"},"optionId":"O0"}}}}}`

// graphQL is a fake GitHub GraphQL host: it records each request's
// variables and answers from replies in order.
type graphQL struct {
	t       *testing.T
	replies []string
	seen    []map[string]any
	queries []string
}

func (g *graphQL) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.String() != "https://api.github.com/graphql" || !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
		g.t.Fatalf("unexpected request %s %s", req.Method, req.URL)
	}
	var q struct {
		Query     string
		Variables map[string]any
	}
	if err := json.NewDecoder(req.Body).Decode(&q); err != nil {
		g.t.Fatal(err)
	}
	g.seen, g.queries = append(g.seen, q.Variables), append(g.queries, q.Query)
	if len(g.seen) > len(g.replies) {
		g.t.Fatalf("unexpected request %d: %v", len(g.seen), q.Variables)
	}
	return response(g.replies[len(g.seen)-1])
}

func TestLiveStatusUpdateUsesTheResolvedRepository(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"github"},"board":{"project_number":4,"owner":"personal-user"}}`,
		"PATH="+fakeGit(t), "ORIGIN=ssh://git@github.com/acme/widget.git")
	g := &graphQL{t: t, replies: []string{lookupPage("acme/widget", 393, `[{"id":"M","project":{"id":"P"}}]`, "Ready"), movedReady}}
	b.http.Transport = g
	var out, diag bytes.Buffer
	if err := b.Status(t.Context(), 393, "Ready", false, false, &out, &diag); err != nil || out.String() != "#393 → Ready\n" {
		t.Fatalf("%q %q %v", out.String(), diag.String(), err)
	}
	v := g.seen[0]
	if v["owner"] != "personal-user" || v["org"] != "acme" || v["repo"] != "widget" || v["project"] != float64(4) || v["number"] != float64(393) {
		t.Fatalf("lookup %v", v)
	}
}

// restHost answers create-issue's POST and refuses anything else.
type restHost struct {
	t     *testing.T
	posts []string
}

func (h *restHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.String() != "https://api.github.com/repos/acme/widget/issues" {
		h.t.Fatalf("unexpected REST request %s %s", req.Method, req.URL)
	}
	data, _ := io.ReadAll(req.Body)
	h.posts = append(h.posts, string(data))
	return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"number":7,"html_url":"https://github.com/acme/widget/issues/7"}`))}, nil
}

// createIssue runs GitHub's create-issue with this board wired in, as the
// provider client does after MirrorIssues.
func createIssue(t *testing.T, b *Board, labels ...string) (out, said string, err error) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "body.md"), "body\n")
	h := &restHost{t: t}
	a, err := ghvcs.New(ghvcs.Options{
		Dir: dir, Repo: "acme/widget", Base: "main", Token: "fixture-token",
		Env:    []string{"TALOS_RETRY_SLEEP_SCALE=0", "TALOS_CFG_ISSUES_ASSIGNEE=none", "TALOS_CFG_BOARD_PROJECT_NUMBER=4"},
		Client: &http.Client{Transport: h}, BoardAdd: b.AddIssue,
	})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"a title", "body.md"}
	for _, label := range labels {
		args = append(args, "--label", label)
	}
	var diag bytes.Buffer
	raw, err := a.Do(ghvcs.WithDiagnostics(t.Context(), &diag), "create-issue", args, nil)
	if len(h.posts) != 1 {
		t.Fatalf("%d issue creations", len(h.posts))
	}
	return string(raw), diag.String(), err
}

func TestCreateIssueAddsToTheBoardOfTheResolvedRepository(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"github"},"board":{"project_number":4,"owner":"personal-user"}}`,
		"PATH="+fakeGit(t), "ORIGIN=git@github.com:acme/widget.git")
	g := &graphQL{t: t, replies: []string{lookupPage("acme/widget", 7, "[]", "Ready"),
		`{"data":{"addProjectV2ItemById":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`, movedReady}}
	b.http.Transport = g
	out, said, err := createIssue(t, b, "pipeline:ready")
	if err != nil || out != "https://github.com/acme/widget/issues/7\n" || said != "" {
		t.Fatalf("out %q said %q err %v", out, said, err)
	}
	if len(g.seen) != 3 || !strings.Contains(g.queries[1], "addProjectV2ItemById") || !strings.Contains(g.queries[2], "updateProjectV2ItemFieldValue") {
		t.Fatalf("board requests %v", g.seen)
	}
	if v := g.seen[0]; v["owner"] != "personal-user" || v["org"] != "acme" || v["repo"] != "widget" || v["project"] != float64(4) || v["number"] != float64(7) {
		t.Fatalf("lookup %v", v)
	}
	if v := g.seen[2]; v["option"] != "O0" || v["item"] != "M" || v["project"] != "P" {
		t.Fatalf("status %v", v)
	}
}

func TestCreateIssueBoardFailureIsOneSanitizedWarn(t *testing.T) {
	const secret = "private-repo ghp_fixture https://example.test/x"
	bin := fakeGit(t)
	ssh := []string{"PATH=" + bin, "ORIGIN=git@github.com:acme/widget.git"}
	for _, tc := range []struct {
		name, cause string
		env         []string
		replies     []string
	}{
		{"unusable origin", CauseRepository, []string{"PATH=" + bin, "ORIGIN=git@gitlab.com:acme/widget.git"}, nil},
		{"no board credential", CauseToken, append([]string{"TALOS_RESULT_READONLY=1"}, ssh...), nil},
		{"unknown owner", CauseOwner, ssh, []string{`{"data":{"repositoryOwner":null,"repository":{"nameWithOwner":"acme/widget","issue":{"id":"I","number":7}}}}`}},
		{"unknown project", CauseProject, ssh, []string{`{"data":{"repositoryOwner":{"projectV2":null},"repository":null},"errors":[{"type":"NOT_FOUND","path":["repositoryOwner","projectV2"],"message":"` + secret + `"}]}`}},
		{"repository hidden from the board token", CauseRepoHidden, ssh, []string{`{"data":{"repositoryOwner":{"projectV2":null},"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"` + secret + `"}]}`}},
		{"no status field", CauseField, ssh, []string{strings.Replace(lookupPage("acme/widget", 7, "[]", "Ready"), `"name":"Status"`, `"name":"Other"`, 1)}},
		{"no Ready option", CauseField, ssh, []string{lookupPage("acme/widget", 7, "[]", "Todo"),
			`{"data":{"addProjectV2ItemById":{"item":{"id":"M","project":{"id":"P"},"content":{"id":"I"}}}}}`}},
		{"access denied", CauseDenied, ssh, []string{`{"data":null,"errors":[{"type":"FORBIDDEN","message":"` + secret + `"}]}`}},
		{"rate limited", CauseRate, ssh, []string{`{"data":null,"errors":[{"type":"RATE_LIMITED","message":"` + secret + `"}]}`}},
		{"project full", "project-full", ssh, []string{lookupPage("acme/widget", 7, "[]", "Ready"),
			`{"data":null,"errors":[{"message":"maximum number of items ` + secret + `","path":["addProjectV2ItemById"]}]}`,
			lookupPage("acme/widget", 7, "[]", "Ready")}}, // the one read-back after an uncertain add
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture(t, `{"vcs":{"provider":"github"},"board":{"project_number":4,"owner":"personal-user"}}`, tc.env...)
			g := &graphQL{t: t, replies: tc.replies}
			b.http.Transport = g
			out, said, err := createIssue(t, b, "pipeline:ready")
			if err != nil || out != "https://github.com/acme/widget/issues/7\n" {
				t.Fatalf("create-issue failed: %q %v", out, err)
			}
			if want := "warn reason=board-add-failed issue=7 cause=" + tc.cause + "\n"; said != want {
				t.Fatalf("said %q, want %q", said, want)
			}
			if len(g.seen) != len(tc.replies) {
				t.Fatalf("%d board requests, want %d", len(g.seen), len(tc.replies))
			}
		})
	}
}

func TestCauseNamesEveryBoardError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errConfig, CauseConfig},
		{errDenied, CauseDenied},
		{errRateLimited, CauseRate},
		{errTransient, CauseUnavailable},
		{context.Canceled, CauseCancelled},
		{during("map-status", errNoOption), CauseField},
		{errors.New("board: x"), CauseUnverified},
		{during("add-item", unverified([]graphqlError{{Message: "item limit"}}, false)), "project-full"},
		{during("read-item", unverified([]graphqlError{{Type: "NOT_FOUND", Path: []any{"repository", "issue"}}}, false)), CauseIssue},
	} {
		if got := Cause(tc.err); got != tc.want {
			t.Errorf("Cause(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
