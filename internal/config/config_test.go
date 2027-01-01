package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ── The sandbox ─────────────────────────────────────────────────────────────

// sandbox is a checkout, a home and a complete environment of their own, so no
// test can read the developer's files or variables.
type sandbox struct {
	t          *testing.T
	repo, home string
	env        map[string]string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{t: t, repo: root + "/repo", home: root + "/home"}
	s.env = map[string]string{
		"PATH":                    os.Getenv("PATH"),
		"HOME":                    s.home,
		"GIT_CEILING_DIRECTORIES": root,
		"GIT_CONFIG_NOSYSTEM":     "1",
		"GIT_CONFIG_GLOBAL":       "/dev/null",
	}
	for _, dir := range []string{s.repo, s.home + "/.talos"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *sandbox) write(path, text string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sandbox) userFile() string    { return s.home + "/.talos/talos.pipeline.json" }
func (s *sandbox) projectFile() string { return s.repo + "/talos.pipeline.json" }
func (s *sandbox) user(text string)    { s.t.Helper(); s.write(s.userFile(), text) }
func (s *sandbox) project(text string) { s.t.Helper(); s.write(s.projectFile(), text) }

func (s *sandbox) register(slug string) {
	s.t.Helper()
	s.write(s.home+"/.talos/maps/index.json", fmt.Sprintf(`{%q: {"root": %q}}`, slug, s.repo))
}

func (s *sandbox) environ() []string {
	out := []string{}
	for name, value := range s.env {
		out = append(out, name+"="+value)
	}
	return out
}

func (s *sandbox) git(args ...string) {
	s.t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		s.t.Skip("git is not installed")
	}
	cmd := exec.Command(path, append([]string{"-C", s.repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
		"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = s.environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (s *sandbox) tryLoad() (*Config, error) {
	return Load(context.Background(), s.repo, s.environ())
}

func (s *sandbox) load() *Config {
	s.t.Helper()
	c, err := s.tryLoad()
	if err != nil {
		s.t.Fatalf("Load: %v", err)
	}
	return c
}

func (s *sandbox) loadFails(code int, reason string) *Error {
	s.t.Helper()
	c, err := s.tryLoad()
	return wantError(s.t, c == nil, err, code, reason)
}

func wantError(t *testing.T, noResult bool, err error, code int, reason string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("got error %v, want an *Error with reason %s", err, reason)
	}
	if e.ExitCode != code || e.Reason != reason {
		t.Fatalf("got exit %d reason %s, want exit %d reason %s (%s)", e.ExitCode, e.Reason, code, reason, e.Message)
	}
	if !noResult {
		t.Fatal("a result came back beside the error")
	}
	return e
}

func want(t *testing.T, c *Config, key string, value any, origin string) {
	t.Helper()
	got, ok := c.Get(key)
	if !ok || !reflect.DeepEqual(got, value) {
		t.Errorf("Get(%s) = %#v, %t; want %#v", key, got, ok, value)
	}
	if o := c.Origin(key); o != origin {
		t.Errorf("Origin(%s) = %q, want %q", key, o, origin)
	}
}

func wantUnset(t *testing.T, c *Config, key string) {
	t.Helper()
	if v, ok := c.Get(key); ok || v != nil {
		t.Errorf("Get(%s) = %#v, %t; want nothing", key, v, ok)
	}
}

func warningsOf(c *Config) string { return strings.Join(c.Warnings(), "\n") }

func wantWarnings(t *testing.T, c *Config, n int, parts ...string) {
	t.Helper()
	if got := len(c.Warnings()); got != n {
		t.Errorf("got %d warnings, want %d:\n%s", got, n, warningsOf(c))
	}
	for _, part := range parts {
		if !strings.Contains(warningsOf(c), part) {
			t.Errorf("no warning holds %q:\n%s", part, warningsOf(c))
		}
	}
}

func shownText(t *testing.T, c *Config, prefix string, originOnly bool) string {
	t.Helper()
	var b bytes.Buffer
	if err := c.Show(&b, prefix, originOnly); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func wantLine(t *testing.T, text, line string) {
	t.Helper()
	if !slices.Contains(strings.Split(text, "\n"), line) {
		t.Errorf("no line %q in:\n%s", line, text)
	}
}

func TestSecureEdgeKeysBelongToTheUserFile(t *testing.T) {
	const section = `{"dashboard":{"remote":{"port":7411,"issuer":"https://id.example.invalid","assertion_header":"Authorization"}}}`
	s := newSandbox(t)
	s.user(section)
	s.project(`{}`)
	c := s.load()
	want(t, c, "dashboard.remote.issuer", "https://id.example.invalid", "global")
	if all := warningsOf(c); strings.Contains(all, "dashboard") {
		t.Errorf("the user file's own keys are questioned: %s", all)
	}
	s.user(`{}`)
	s.project(section)
	c = s.load()
	if value, _ := c.Text("dashboard.remote.issuer"); value != "" {
		t.Errorf("a checkout chose the issuer %q", value)
	}
	if all := warningsOf(c); !strings.Contains(all, "dashboard.remote") {
		t.Errorf("no warning about a checkout's remote section: %s", all)
	}
}

// ── The table ───────────────────────────────────────────────────────────────

func TestDefaultsTableIsTheReferenceTable(t *testing.T) {
	// The digest of the heredoc body in scripts/pipeline-defaults.sh at v0.29.0.
	// defaults.tsv is that body with one row changed: docs.paths names the table
	// file, since the script is gone.
	const reference = "2b32e497a24535bdc4ab1ba88fb8000ea5eb01da6c46ce150989713c6cc4672f"
	const docsRow = "docs.paths\tlist\tREADME.md\\ndocs/*\\ninternal/config/defaults.tsv\t-\t-\tany\n"
	const releaseRow = "docs.paths\tlist\tREADME.md\\ndocs/*\\nscripts/pipeline-defaults.sh\t-\t-\tany\n"
	if strings.Count(DefaultsTSV, docsRow) != 1 {
		t.Fatalf("defaults.tsv has no single row %q", docsRow)
	}
	if got := sha256Hex(strings.Replace(DefaultsTSV, docsRow, releaseRow, 1)); got != reference {
		t.Errorf("table digest with the release's docs.paths row = %s, want %s", got, reference)
	}
	if text, ok := DefaultText("docs.paths"); !ok || text != "README.md\ndocs/*\ninternal/config/defaults.tsv" {
		t.Errorf("docs.paths defaults to %q, %t", text, ok)
	}
	lines := strings.Split(strings.TrimSuffix(DefaultsTSV, "\n"), "\n")
	if len(lines) != 219 || len(Keys()) != 219+3 {
		t.Fatalf("got %d lines and %d rows, want 219 and three native ones", len(lines), len(Keys()))
	}
	// The native keys follow the reference rows and are no other than these.
	if !slices.Equal(Keys()[219:], []string{"dashboard.remote.issuer", "dashboard.remote.assertion_header", "dashboard.release_check"}) {
		t.Errorf("native rows: %q", Keys()[219:])
	}
	for _, line := range lines {
		if strings.Count(line, "\t") != 5 {
			t.Errorf("row %q does not have six columns", line)
		}
	}
	if text, ok := DefaultText("issues.skip_labels"); !ok || text != "pipeline:blocked\nwontfix" {
		t.Errorf("a list default reads %q, %t", text, ok)
	}
	if text, ok := DefaultText("agents.roles.qa.model"); !ok || text != "" {
		t.Errorf("a derived wildcard default reads %q, %t", text, ok)
	}
	if _, ok := DefaultText("no.such.key"); ok {
		t.Error("an unknown key has a default")
	}
}

func TestDefaultsAreTyped(t *testing.T) {
	c := newSandbox(t).load()
	want(t, c, "merge.auto", true, "default")
	want(t, c, "roles.adversarial", false, "default")
	want(t, c, "limits.max_fix_attempts", int64(3), "default")
	want(t, c, "admission.verify_slots", int64(0), "default")
	want(t, c, "limits.warn_at", 0.8, "default")
	want(t, c, "issues.skip_labels", []any{"pipeline:blocked", "wontfix"}, "default")
	want(t, c, "verify.commands", []any{}, "default")
	want(t, c, "notifications.slack_channel", "", "default")
	want(t, c, "verify.qa_mode", "local", "default")
	wantUnset(t, c, "base_branch")          // derived: the caller computes it
	wantUnset(t, c, "board.project_number") // a number with an empty default
	wantUnset(t, c, "no.such.key")
	if o := c.Origin("no.such.key"); o != "" {
		t.Errorf("an unknown key has origin %q", o)
	}
}

// ── Layers ──────────────────────────────────────────────────────────────────

func TestLayerPrecedence(t *testing.T) {
	const key = "limits.max_fix_attempts"
	s := newSandbox(t)
	s.git("init", "-q")
	s.register("o/r")

	want(t, s.load(), key, int64(3), "default")
	s.user(`{"limits": {"max_fix_attempts": 4}}`)
	want(t, s.load(), key, int64(4), "global")
	s.project(`{"limits": {"max_fix_attempts": 5}}`)
	want(t, s.load(), key, int64(5), "repo")
	s.user(`{"limits": {"max_fix_attempts": 4}, "projects": {"o/r": {"limits": {"max_fix_attempts": 6}}}}`)
	want(t, s.load(), key, int64(6), "user-project")
	s.env["MAX_FIX_ATTEMPTS"] = "7"
	c := s.load()
	want(t, c, key, int64(7), "env")
	if has, err := c.Has(key); !has || err != nil {
		t.Errorf("Has = %t, %v", has, err)
	}

	// A bad or empty variable is not a layer.
	s.env["MAX_FIX_ATTEMPTS"] = "0"
	c = s.load()
	want(t, c, key, int64(6), "user-project")
	wantWarnings(t, c, 1, "MAX_FIX_ATTEMPTS must be an integer")
	s.env["MAX_FIX_ATTEMPTS"] = ""
	want(t, s.load(), key, int64(6), "user-project")
}

func TestEnvironmentWithoutFiles(t *testing.T) {
	s := newSandbox(t)
	s.env["PIPELINE_PROJECT_NUMBER"] = "12"
	s.env["PIPELINE_SLACK_CHANNEL"] = "C1"
	c := s.load()
	want(t, c, "board.project_number", int64(12), "env")
	want(t, c, "notifications.slack_channel", "C1", "env")
	if has, err := c.Has("notifications.slack_channel"); has || err != nil {
		t.Errorf("Has sees the environment: %t, %v", has, err)
	}
	if got := c.Sources().EnvKeys; !slices.Equal(got, []string{"PIPELINE_PROJECT_NUMBER", "PIPELINE_SLACK_CHANNEL"}) {
		t.Errorf("EnvKeys = %v", got)
	}
}

func TestFileLayersIgnoreBrokenProfile(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"agents":{"profile":"missing"},"pr":{"draft":false}}`)
	s.env["PIPELINE_PROJECT_NUMBER"] = "12"
	s.loadFails(ExitProfile, "profile-unknown")

	c, err := LoadFileLayers(context.Background(), s.repo, s.environ())
	if err != nil {
		t.Fatal(err)
	}
	if has, err := c.Has("pr.draft"); !has || err != nil {
		t.Errorf("Has lost an explicit false: %t, %v", has, err)
	}
	if has, err := c.Has("board.project_number"); has || err != nil {
		t.Errorf("Has sees the environment: %t, %v", has, err)
	}
}

func TestTypedOverrideWithoutFiles(t *testing.T) {
	s := newSandbox(t)
	s.env["PIPELINE_PROJECT_NUMBER"] = "abc"
	if v, ok := s.load().Get("board.project_number"); ok || v != nil {
		t.Errorf("Get accepted a non-number: %v, %t", v, ok)
	}
	s.env["TALOS_HARNESS"] = "claude-code"
	if text, ok := s.load().Text("board.project_number"); ok || text != "" {
		t.Errorf("Text bypassed validation with a harness: %q, %t", text, ok)
	}
}

func TestNilEnvironmentIsTheProcess(t *testing.T) {
	s := newSandbox(t)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "TALOS_") || strings.HasPrefix(name, "PIPELINE_") {
			t.Setenv(name, "") // restored when the test ends
			os.Unsetenv(name)
		}
	}
	t.Setenv("HOME", s.home)
	t.Setenv("MAX_FIX_ATTEMPTS", "9")
	c, err := Load(context.Background(), s.repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	want(t, c, "limits.max_fix_attempts", int64(9), "env")
}

func TestMergeKeepsNullFalseAndZeroApart(t *testing.T) {
	s := newSandbox(t)
	s.user(`{
		"agents": {"model": "g", "fallback": ["pi", "codex"],
			"roles": {"qa": {"model": "gq", "effort": "high"}, "docs": {"model": "gd"}}},
		"pr": {"draft": true},
		"notifications": {"events": ["a", "b"], "threading": false},
		"execution": {"worktree_warn_threshold": 5}}`)
	s.project(`{
		"agents": {"model": null, "fallback": ["gemini"], "roles": {"qa": {"model": "rq"}}},
		"pr": {"draft": false},
		"notifications": {"events": [], "threading": null},
		"execution": {"worktree_warn_threshold": 0},
		"identity": {"name": null}}`)
	c := s.load()
	want(t, c, "agents.model", "g", "global") // a null erases nothing
	want(t, c, "notifications.threading", false, "global")
	want(t, c, "pr.draft", false, "repo") // an explicit false is a value
	want(t, c, "execution.worktree_warn_threshold", int64(0), "repo")
	want(t, c, "notifications.events", []any{}, "repo") // a list replaces whole, empty too
	want(t, c, "agents.fallback", []any{"gemini"}, "repo")
	want(t, c, "agents.roles.qa.model", "rq", "repo") // mappings merge key by key
	want(t, c, "agents.roles.qa.effort", "high", "global")
	want(t, c, "agents.roles.docs.model", "gd", "global")
	want(t, c, "identity.name", "", "default") // a null alone is unset
	for key, set := range map[string]bool{"identity.name": false, "pr.draft": true, "agents.roles": true, "merge": false} {
		if has, err := c.Has(key); has != set || err != nil {
			t.Errorf("Has(%s) = %t, %v; want %t", key, has, err, set)
		}
	}
	wantWarnings(t, c, 0)
}

func TestRestrictedScopes(t *testing.T) {
	s := newSandbox(t)
	s.user(`{"board": {"owner": "planted-owner", "status_map": {"ready": "planted-status"}},
		"base_branch": "planted-base", "limits": {"warn_at": 0.5}, "dashboard": {"port": 4000}}`)
	s.project(`{"dashboard": {"port": 5000}, "agents": {"model_from_allow": ["planted-host"]},
		"projects": {"o/r": {"pr": {"draft": true}}}}`)
	c := s.load()
	wantUnset(t, c, "board.owner")
	wantUnset(t, c, "board.status_map.ready")
	wantUnset(t, c, "base_branch")
	wantUnset(t, c, "pr.draft")
	want(t, c, "limits.warn_at", 0.5, "global")
	want(t, c, "dashboard.port", int64(4000), "global")
	want(t, c, "agents.model_from_allow", []any{}, "default")
	wantWarnings(t, c, 5, "'board.owner'", "'board.status_map.ready'", "'base_branch'",
		"'dashboard.port'", "agents.model_from_allow")
	if strings.Contains(warningsOf(c), "planted") {
		t.Errorf("a warning quotes a dropped value:\n%s", warningsOf(c))
	}
	s.env["PIPELINE_BOARD_OWNER"] = "from-env" // the restriction is on the file only
	want(t, s.load(), "board.owner", "from-env", "env")
}

func TestProjectsSection(t *testing.T) {
	const repo = `{"agents": {"model": "repo"}, "verify": {"commands": ["make repo"]}}`
	tests := []struct {
		name, slug, user string
		model, origin    string
		warnings         []string
	}{
		{"registered", "o/r", `{"projects": {"o/r": {"agents": {"model": "mine"}}}}`, "mine", "user-project", nil},
		{"dotted slug", "o/r.io", `{"projects": {"o/r.io": {"agents": {"model": "mine"}}}}`, "mine", "user-project", nil},
		{"another project", "o/r", `{"projects": {"x/y": {"agents": {"model": "mine"}}}}`, "repo", "repo", nil},
		{"not registered", "", `{"projects": {"o/r": {"agents": {"model": "mine"}}}}`, "repo", "repo", nil},
		{"null", "o/r", `{"projects": null}`, "repo", "repo", nil},
		{"not a mapping", "o/r", `{"projects": "x"}`, "repo", "repo", []string{"projects must be a mapping"}},
		{"body not a mapping", "o/r", `{"projects": {"o/r": "x"}}`, "repo", "repo", []string{"projects.'o/r' must be a mapping"}},
		{"nested", "o/r", `{"projects": {"o/r": {"agents": {"model": "mine"}, "projects": {"o/r": {"agents": {"model": "deep"}}}}}}`,
			"mine", "user-project", []string{"one level deep only"}},
		{"repo-only key", "o/r", `{"projects": {"o/r": {"verify": {"commands": ["make mine"]}}}}`, "repo", "repo", []string{"repo-only"}},
		{"machine key", "o/r", `{"projects": {"o/r": {"dashboard": {"port": 4000}}}}`, "repo", "repo", []string{"'dashboard.port'"}},
		{"typo", "o/r", `{"projects": {"o/r": {"agents": {"modle": "x"}}}}`, "repo", "repo",
			[]string{"unknown config key 'projects.o/r.agents.modle' (did you mean 'agents.mode'?)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSandbox(t)
			s.git("init", "-q")
			if tt.slug != "" {
				s.register(tt.slug)
			}
			s.user(tt.user)
			s.project(repo)
			c := s.load()
			want(t, c, "agents.model", tt.model, tt.origin)
			want(t, c, "verify.commands", []any{"make repo"}, "repo")
			wantWarnings(t, c, len(tt.warnings), tt.warnings...)
			if c.Snapshot()["projects"] != nil {
				t.Error("projects reached the resolved config")
			}
		})
	}
}

func TestLinkedWorktreeUsesItsParentCheckout(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.git("commit", "-q", "--allow-empty", "-m", "seed")
	s.register("o/r")
	s.user(`{"projects": {"o/r": {"agents": {"model": "mine"}}}}`)
	s.project(`{"agents": {"model": "main"}}`)
	lane := filepath.Dir(s.repo) + "/lane"
	s.git("worktree", "add", "-q", "--detach", lane, "HEAD")
	s.write(lane+"/talos.pipeline.json", `{"agents": {"model": "lane", "effort": "low"}}`)
	s.write(lane+"/sub/file", "")

	// From a subfolder: the project layer is the worktree's own file, and the
	// section is the one of the checkout it was cut from.
	c, err := Load(context.Background(), lane+"/sub", s.environ())
	if err != nil {
		t.Fatal(err)
	}
	want(t, c, "agents.model", "mine", "user-project")
	want(t, c, "agents.effort", "low", "repo")
	if got := c.Sources().Project; got != lane+"/talos.pipeline.json" {
		t.Errorf("project layer = %s", got)
	}
}

func TestGate(t *testing.T) {
	tests := []struct {
		name   string
		files  []string // under the sandbox root
		env    string   // PIPELINE_CONFIG
		reason string
	}{
		{"stray beside the repo file", []string{"repo/talos.pipeline.json", "repo/talos.pipeline.yml"}, "", "config-shadowed"},
		{"lone yaml", []string{"repo/talos.pipeline.yaml"}, "", "config-legacy-file"},
		{"stray beside the user file", []string{"home/.talos/talos.pipeline.json", "home/.talos/talos.pipeline.yaml"}, "", "config-shadowed"},
		{"pointer at yaml", nil, "other.yml", "config-legacy-file"},
		{"pointer at nothing", nil, "missing.json", "config-pointer-missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSandbox(t)
			for _, f := range tt.files {
				s.write(filepath.Dir(s.repo)+"/"+f, "{}")
			}
			s.env["PIPELINE_CONFIG"] = tt.env
			s.loadFails(ExitUnreadable, tt.reason)
		})
	}

	// A pointer names the winner, so a stray in the checkout is not its concern.
	s := newSandbox(t)
	s.write(s.repo+"/talos.pipeline.yml", "x: 1")
	s.write(s.repo+"/other.json", `{"agents": {"model": "pointed"}}`)
	s.env["PIPELINE_CONFIG"] = "other.json"
	want(t, s.load(), "agents.model", "pointed", "repo")
}

func TestUnreadableLayersFailClosed(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"merge": {"auto": `)
	s.user(`{"merge": {"auto": false}}`)
	c := s.load()
	want(t, c, "merge.auto", false, "global")
	if !slices.Equal(c.LoadErrors(), []string{"project"}) {
		t.Errorf("LoadErrors = %v", c.LoadErrors())
	}
	wantWarnings(t, c, 1, "could not be parsed")
	if has, err := c.Has("merge.auto"); !has || err != nil {
		t.Errorf("a key in the good layer: Has = %t, %v", has, err)
	}
	has, err := c.Has("hooks.pre_dispatch")
	wantError(t, !has, err, ExitUnreadable, "has-unknown")
	_, err = c.StagePolicy()
	wantError(t, true, err, ExitUnreadable, "stage-policy-unreadable")
	if got := c.VCSPolicy(); got != "malformed" {
		t.Errorf("VCSPolicy = %q", got)
	}

	// A user file that someone else could have written drives nothing.
	s = newSandbox(t)
	s.user(`{"hooks": {"pre_dispatch": "planted"}}`)
	if err := os.Chmod(s.userFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	c = s.load()
	want(t, c, "hooks.pre_dispatch", "", "default")
	wantWarnings(t, c, 1, "refusing global config", "0666", "chmod go-w")

	for _, text := range []string{"", "null", "[1]", `"x"`, "{\"a\": \"\xff\"}", `{"agents": 1}`} {
		s.user(text)
		if err := os.Chmod(s.userFile(), 0o600); err != nil {
			t.Fatal(err)
		}
		wantWarnings(t, s.load(), 1)
	}
}

func TestCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newSandbox(t)
	if c, err := Load(ctx, s.repo, s.environ()); c != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Load = %v, %v", c, err)
	}
}

// ── Secrets ─────────────────────────────────────────────────────────────────

// Every sample is put together here from filler, so none is a real credential
// and none stands whole in the source.
func secretSamples() []string {
	x := strings.Repeat("0", 24)
	return []string{
		"xox" + "b-" + x,
		"https://hooks.slack" + ".com/services/T0/B0/" + x,
		"https://discord" + ".com/api/webhooks/1/" + x,
		"https://example.office" + ".com/webhook/" + x[:8] + "-" + x,
		"gh" + "p_" + x,
		"github" + "_pat_" + x,
		"gl" + "pat-" + x,
		"(s" + "k-" + x + ")",
		"AK" + "IA" + x,
		"-----BEGIN " + "PRIVATE KEY",
		"nsec" + "1" + strings.Repeat("q", 20),
	}
}

func TestSecretShapesAreDropped(t *testing.T) {
	for _, sample := range secretSamples() {
		s := newSandbox(t)
		s.project(fmt.Sprintf(`{"hooks": {"pre_dispatch": %q}, "docs": {"paths": ["README.md", %q]}}`, sample, sample))
		s.user(fmt.Sprintf(`{"notifications": {"cmd": %q}}`, sample))
		c := s.load()
		want(t, c, "hooks.pre_dispatch", "", "default")
		want(t, c, "docs.paths", []any{"README.md"}, "repo")
		want(t, c, "notifications.cmd", "", "default")
		wantWarnings(t, c, 3, "'hooks.pre_dispatch'", "'docs.paths[1]'", "'notifications.cmd'")
		if strings.Contains(warningsOf(c), sample) {
			t.Errorf("a warning quotes the value of shape %q", secretLabel(sample))
		}
	}
	x := strings.Repeat("0", 24)
	for _, plain := range []string{"env:" + secretSamples()[0], "#channel", "https://hooks.example.com/x", "ta" + "sk-" + x} {
		if label := secretLabel(plain); label != "" {
			t.Errorf("%q reads as %s", plain, label)
		}
	}
}

func TestShowNeverPrintsASecret(t *testing.T) {
	s := newSandbox(t)
	s.user(`{"notifications": {
			"slack": {"webhook": "https://hooks.example.test/planted-1"},
			"discord": {"bot_token": "env:T_SET"},
			"teams": {"webhook": "env:T_NONE"},
			"buzz": {"bot_key": "env:T_DOTENV"},
			"slack_api_token": "planted-2"},
		"agents": {"runner_cmd": "env:BAD NAME planted-3"},
		"vcs": {"token_env": "env:GH_TOKEN"}}`)
	s.project(`{"observers": [{"name": "x", "stages": "*", "collect": "true", "token": "planted-4"}]}`)
	s.write(s.repo+"/.env", "# note\nexport T_DOTENV='planted-5'\n")
	s.env["T_SET"] = "planted-6"
	s.env["GH_TOKEN"] = "planted-7"
	c := s.load()
	text := shownText(t, c, "", false)
	for _, line := range []string{
		"notifications.slack.webhook\t<masked>\tglobal",
		"notifications.discord.bot_token\tenv:T_SET (set)\tglobal",
		"notifications.teams.webhook\tenv:T_NONE (unset)\tglobal",
		"notifications.buzz.bot_key\tenv:T_DOTENV (set)\tglobal",
		"notifications.slack_api_token\t<masked>\tglobal",
		"agents.runner_cmd\t<masked>\tglobal",
		"vcs.token_env\tenv:GH_TOKEN (denied)\tglobal",
		"observers\t<masked>\trepo",
	} {
		wantLine(t, text, line)
	}
	all := text + shownText(t, c, "", true) + warningsOf(c) + fmt.Sprintf("%v %+v %#v", c, c, c)
	if i := strings.Index(all, "planted-"); i >= 0 {
		t.Errorf("a planted value is printed: %s", all[i:i+9])
	}
}

func TestUserSecretsFileMustBePrivate(t *testing.T) {
	s := newSandbox(t)
	s.user(`{"notifications": {"slack": {"webhook": "env:T_HOOK"}}}`)
	s.write(s.home+"/.talos/.env", "T_HOOK=x\n")
	wantLine(t, shownText(t, s.load(), "notifications.slack.", false), "notifications.slack.webhook\tenv:T_HOOK (set)\tglobal")
	if err := os.Chmod(s.home+"/.talos/.env", 0o644); err != nil {
		t.Fatal(err)
	}
	c := s.load()
	wantLine(t, shownText(t, c, "notifications.slack.", false), "notifications.slack.webhook\tenv:T_HOOK (unset)\tglobal")
	wantWarnings(t, c, 1, "refusing .env", "want 0600")
}

// ── Show ────────────────────────────────────────────────────────────────────

// $schema points an editor at talos.pipeline.schema.json. It is an opt-in, not
// a key: never listed and never warned about, while a real unknown key beside
// it still is.
func TestSchemaOptInIsNoKey(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"$schema": "./talos.pipeline.schema.json", "limits": {"bogus": 1}}`)
	c := s.load()
	if text := shownText(t, c, "", false) + shownText(t, c, "", true); strings.Contains(text, "$schema") {
		t.Errorf("the listing holds $schema:\n%s", text)
	}
	warnings := warningsOf(c)
	if strings.Contains(warnings, "$schema") || !strings.Contains(warnings, "limits.bogus") {
		t.Errorf("warnings = %q, want limits.bogus and no $schema", warnings)
	}
}

func TestShowFormat(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"hooks": {"pre_dispatch": "a\tb\nforged\u001b[31m\u202e"}, "evil\nkey": "v",
		"verify": {"qa_mode": "local"}, "merge": {"auto": false}, "_note": "prose",
		"docs": {"paths": ["x", "y"]}, "board": {"status_map": {"ready": "Todo"}}, "limits": {"warn_at": 5}}`)
	c := s.load()
	text := shownText(t, c, "", false)
	if !strings.HasPrefix(text, "base_branch\t\tdefault\nrepo\t\tdefault\n") {
		t.Errorf("the listing does not start in table order:\n%s", text)
	}
	for _, line := range []string{
		`hooks.pre_dispatch` + "\t" + `a\tb\nforged\x1b[31m\u202e` + "\trepo",
		`evil\nkey` + "\tv\trepo",
		"verify.qa_mode\tlocal\trepo",
		"merge.auto\tfalse\trepo",
		"docs.paths\t" + `x\ny` + "\trepo",
		"board.status_map.ready\tTodo\trepo",
		"issues.skip_labels\t" + `pipeline:blocked\nwontfix` + "\tdefault",
		"limits.warn_at\t5\trepo", // what the layer holds, though Get refuses it
	} {
		wantLine(t, text, line)
	}
	want(t, c, "limits.warn_at", 0.8, "repo")
	for _, part := range []string{"\nverify\t", "\nforged", "\nagents.roles.*", "prose"} {
		if strings.Contains(text, part) {
			t.Errorf("the listing holds %q", part)
		}
	}
	if got := shownText(t, c, "merge.auto", true); got != "merge.auto\trepo\nmerge.auto_sync\tdefault\n" {
		t.Errorf("prefix and origin only: %q", got)
	}
}

func TestDump(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"merge": {"auto": false, "required_checks": ["a", "b"]}, "limits": {"warn_at": 5}}`)
	var b bytes.Buffer
	if err := s.load().Dump(&b); err != nil {
		t.Fatal(err)
	}
	pairs := map[string]string{}
	fields := strings.Split(strings.TrimSuffix(b.String(), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		pairs[fields[i]] = fields[i+1]
	}
	for key, value := range map[string]string{
		"sources.project": "talos.pipeline.json", "sources.secrets_path": s.home + "/.talos/.env",
		"merge.auto": "false", "merge.required_checks": "a\nb", "verify.qa_mode": "ci",
	} {
		if got, ok := pairs[key]; !ok || got != value {
			t.Errorf("dump %s = %q, %t; want %q", key, got, ok, value)
		}
	}
	if _, ok := pairs["limits.warn_at"]; ok {
		t.Error("the dump holds a refused value")
	}
}

func TestResultsAreCopies(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"docs": {"paths": ["a"]}, "agents": {"roles": {"qa": {"model": "m"}}}}`)
	c := s.load()
	list, _ := c.Get("docs.paths")
	list.([]any)[0] = "changed"
	tree := c.Snapshot()
	tree["agents"].(map[string]any)["roles"] = nil
	want(t, c, "docs.paths", []any{"a"}, "repo")
	want(t, c, "agents.roles.qa.model", "m", "repo")
	want(t, c, "agents", map[string]any{"roles": map[string]any{"qa": map[string]any{"model": "m"}}}, "repo")
}

// ── Inferred and validated values ───────────────────────────────────────────

const completeRisk = `"vcs": {"provider": "github"},
	"roles": {"independent_risk": true, "required_when": {"security": ["src/auth/**"]}}`

func TestInferredConsolidation(t *testing.T) {
	tests := []struct {
		name, text string
		on         bool
		areas      []string
	}{
		{"unset", `{` + completeRisk + `, "pipeline": {"risk_areas": ["Auth"]}}`, true, []string{"auth"}},
		{"null", `{` + completeRisk + `, "pipeline": {"risk_areas": ["Auth"], "consolidate_roles": null}}`, true, []string{"auth"}},
		{"explicit false", `{` + completeRisk + `, "pipeline": {"risk_areas": ["Auth"], "consolidate_roles": false}}`, false, nil},
		{"no areas", `{` + completeRisk + `, "pipeline": {"risk_areas": []}}`, false, []string{}},
		{"unmatchable area", `{` + completeRisk + `, "pipeline": {"risk_areas": ["none"]}}`, false, []string{}},
		{"own reviewer stage rule", `{` + completeRisk + `, "pipeline": {"risk_areas": ["Auth"], "stage_when": {"reviewer": ["x"]}}}`,
			false, []string{}},
		{"another provider", `{"vcs": {"provider": "gitlab"}, "pipeline": {"risk_areas": ["Auth"]},
			"roles": {"independent_risk": true, "required_when": {"security": ["src/**"]}}}`, false, []string{}},
		{"independent risk off", `{"vcs": {"provider": "github"}, "pipeline": {"risk_areas": ["Auth"]},
			"roles": {"required_when": {"security": ["src/**"]}}}`, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSandbox(t)
			s.project(tt.text)
			c := s.load()
			if got, _ := c.Get("pipeline.consolidate_roles"); got != tt.on {
				t.Errorf("consolidate_roles = %v, want %t", got, tt.on)
			}
			p, err := c.StagePolicy()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.AutoAreas, tt.areas) {
				t.Errorf("AutoAreas = %#v, want %#v", p.AutoAreas, tt.areas)
			}
			if !p.RequiredWhen || p.Roles["security"] != true || p.Roles["adversarial"] != false {
				t.Errorf("StagePolicy = %+v", p)
			}
		})
	}
}

func TestInferredValues(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"merge": {"required_checks": ["ci"]}, "verify": {"commands": ["make"]},
		"agents": {"model": "m", "effort": "high", "roles": {"qa": {"restamp_effort": "low"}}}}`)
	c := s.load()
	want(t, c, "verify.qa_mode", "ci", "default")
	want(t, c, "agents.restamp_model", "m", "default")
	want(t, c, "agents.roles.pm.restamp_model", "m", "default")
	want(t, c, "agents.restamp_effort", "high", "default")
	want(t, c, "agents.roles.pm.restamp_effort", "high", "default")
	want(t, c, "agents.roles.qa.restamp_effort", "low", "repo")
	want(t, c, "verify", []any{"make"}, "repo")
	if got := c.RunnerPolicy(); got != "github git github github github checks claude configured" {
		t.Errorf("RunnerPolicy = %q", got)
	}

	// CI mode with nothing to poll would pass QA on nothing.
	s.project(`{"verify": {"qa_mode": "ci"}}`)
	c = s.load()
	want(t, c, "verify.qa_mode", "local", "repo")
	wantWarnings(t, c, 1, "verify.qa_mode=ci")
}

func TestValidators(t *testing.T) {
	tests := []struct {
		key, value string
		want       any // nil for unset
		warning    string
	}{
		{"verify.ci_wait_s", `"abc"`, int64(900), "positive integer (seconds)"},
		{"verify.ci_wait_s", `12.0`, int64(12), ""},
		{"verify.ci_wait_s", `" 30 "`, int64(30), ""},
		{"verify.ci_wait_s", `true`, int64(900), "positive integer"},
		{"limits.max_fix_attempts", `101`, int64(3), "at most 100"},
		{"agents.stage_timeout_s", `0`, int64(0), ""},
		{"agents.roles.qa.stage_timeout_s", `5`, nil, "agents.roles.qa.stage_timeout_s"},
		{"limits.tokens_per_issue", `0`, nil, ""},
		{"limits.tokens_per_issue", `"1_000"`, int64(1000), ""},
		{"limits.tokens_per_issue", `-1`, nil, "treating the guard as off"},
		{"limits.warn_at", `1`, 1.0, ""},
		{"limits.warn_at", `1.5`, 0.8, "at most 1"},
		{"spend.comment", `"false"`, true, "true or false"},
		{"pipeline.consolidate_roles", `"true"`, false, "true or false"},
		{"agents.effort", `"extreme"`, "", "low, medium, high, max"},
		{"agents.fallback", `["pi", "pi"]`, []any{}, "distinct runners"},
		{"agents.provider_down_s", `5`, int64(900), "60 to 86400"},
		{"pipeline.role_pilot_issues", `[1, 1]`, []any{}, "distinct positive issue numbers"},
		{"tests.e2e_journeys", `["../x"]`, []any{}, "repo-relative"},
		{"tests.budget.free_test_lines", `0`, int64(0), ""},
		{"tests.budget.override_label", `"a,b"`, "", "a label name"},
		{"verify.dev_tests", `[" "]`, []any{}, "non-empty command"},
		{"observers", `[{"name": "x"}]`, []any{}, "observers 'x'.stages"},
	}
	for _, tt := range tests {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			parts := strings.Split(tt.key, ".")
			text := tt.value
			for i := len(parts) - 1; i >= 0; i-- {
				text = fmt.Sprintf(`{%q: %s}`, parts[i], text)
			}
			s := newSandbox(t)
			s.project(text)
			c := s.load()
			if got, ok := c.Get(tt.key); !reflect.DeepEqual(got, tt.want) || ok != (tt.want != nil) {
				t.Errorf("Get = %#v, %t; want %#v", got, ok, tt.want)
			}
			if tt.warning == "" {
				wantWarnings(t, c, 0)
			} else {
				wantWarnings(t, c, 1, tt.warning)
			}
		})
	}
}

// ── Profiles ────────────────────────────────────────────────────────────────

func TestProfileOverlay(t *testing.T) {
	s := newSandbox(t)
	s.user(`{"agents": {"model": "base", "profile": "mine",
		"roles": {"qa": {"model": "bq", "effort": "high"}, "docs": {"model": "bd"}},
		"profiles": {
			"mine": {"runner": "custom", "runner_cmd": "true", "model": "mm", "roles": {"qa": {"model": "mq"}, "docs": null}},
			"team": {"runner": "custom", "runner_cmd": "true", "model": "tm"}}}}`)
	c := s.load()
	want(t, c, "agents.model", "mm", "global")
	want(t, c, "agents.profile", "mine", "global")
	want(t, c, "agents.roles.qa.model", "mq", "global")
	want(t, c, "agents.roles.qa.effort", "high", "global")
	wantUnset(t, c, "agents.roles.docs.model")
	if p := c.Profile(); p.Active != "mine" || p.Origin != "config" || !slices.Equal(p.Names, []string{"mine", "team"}) {
		t.Errorf("Profile = %+v", p)
	}

	s.env["TALOS_PROFILE"] = "team"
	c = s.load()
	want(t, c, "agents.model", "tm", "global")
	want(t, c, "agents.profile", "team", "env")
	want(t, c, "agents.roles.docs.model", "bd", "global")

	s.env["TALOS_PROFILE"] = "gone"
	e := s.loadFails(ExitProfile, "profile-unknown")
	if !strings.Contains(e.Message, "name='gone' origin=env valid=mine,team") {
		t.Errorf("message = %q", e.Message)
	}
}

func TestProfileFallback(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.user(`{"agents": {"profile": "a", "profiles": {
		"a": {"runner": "custom", "fallback": ["b"]}, "b": {"runner": "custom", "runner_cmd": "true"}}}}`)
	p := s.load().Profile()
	if p.Active != "b" || p.Origin != "fallback" ||
		!slices.Equal(p.Skipped, []SkippedProfile{{"a", "runner-custom-has-no-runner_cmd"}}) {
		t.Errorf("no command: Profile = %+v", p)
	}

	s.user(`{"agents": {"profile": "a", "runner": "custom", "runner_cmd": "true", "profiles": {"a": {"fallback": ["b"]}, "b": {}}}}`)
	s.write(s.repo+"/.talos/providers.json",
		`{"profile:a:custom": {"down_until": "2999-01-01T00:00:00Z", "reason": "provider:quota"},
		"profile:b:custom": {"down_until": "2001-01-01T00:00:00Z", "reason": "over"}}`)
	p = s.load().Profile()
	if p.Active != "b" || len(p.Skipped) != 1 ||
		p.Skipped[0].Reason != "provider-down until=2999-01-01T00:00:00Z reason=provider:quota" {
		t.Errorf("marked down: Profile = %+v", p)
	}

	s.user(`{"agents": {"profile": "a", "profiles": {"a": {"runner": "custom"}}}}`)
	s.loadFails(ExitProfile, "profile-unusable")
}

func TestProfileCapsParallelIssues(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"issues": {"max_parallel": 5}}`)
	s.user(`{"agents": {"profile": "a", "profiles": {"a": {"runner": "custom", "runner_cmd": "true", "max_parallel": 2.0}}}}`)
	want(t, s.load(), "issues.max_parallel", int64(2), "profile:a")
	s.project(`{"issues": {"max_parallel": 1}}`)
	want(t, s.load(), "issues.max_parallel", int64(1), "repo") // a ceiling, never a floor
}

func TestProfileErrors(t *testing.T) {
	for reason, text := range map[string]string{
		"role-profile-unknown":         `{"agents": {"roles": {"qa": {"profile": "zz"}}}}`,
		"role-profile-cycle":           `{"agents": {"profiles": {"a": {"roles": {"qa": {"profile": "a"}}}}}}`,
		"profile-max-parallel-invalid": `{"agents": {"profiles": {"a": {"max_parallel": "2"}}}}`,
		"model-from-refused":           `{"agents": {"model_from": "http://models.example.test/v1/models"}}`,
	} {
		s := newSandbox(t)
		s.user(text)
		s.loadFails(ExitProfile, reason)
	}
	// The allow-list counts from the user's own file only.
	s := newSandbox(t)
	s.project(`{"agents": {"model_from": "http://models.example.test/v1/models", "model_from_allow": ["models.example.test"]}}`)
	s.loadFails(ExitProfile, "model-from-refused")
	s.user(`{"agents": {"model_from_allow": ["models.example.test"]}}`)
	want(t, s.load(), "agents.model_from", "http://models.example.test/v1/models", "repo")
}

func TestModelSource(t *testing.T) {
	allow := map[string]bool{"ok.example.test": true}
	for url, why := range map[string]string{
		"http://localhost:1/v1/models":         "",
		"https://127.8.9.1/v1/models":          "",
		"http://[::1]:8080/v1":                 "",
		"https://OK.example.test/v1":           "",
		"https://no.example.test/v1":           "host-not-allowed",
		"https://localhost.example.test/":      "host-not-allowed",
		"http://127.0.0.1\\@no.example.test/":  "userinfo",
		"http://user@localhost/":               "userinfo",
		"file:///etc/hosts":                    "scheme",
		"localhost/v1":                         "scheme",
		"http://[::1/v1":                       "host-not-allowed",
		"http://ok.example.test\u3002evil/v1/": "host-not-allowed",
	} {
		if got := modelSourceProblem(url, allow); got != why {
			t.Errorf("%s: %q, want %q", url, got, why)
		}
	}
	if got := modelSourceProblem([]any{"http://localhost/"}, allow); got != "scheme" {
		t.Errorf("a list: %q", got)
	}
}

// ── Sealed runs ─────────────────────────────────────────────────────────────

func newRun(t *testing.T) *sandbox {
	t.Helper()
	s := newSandbox(t)
	s.git("init", "-q")
	s.env["TALOS_RUN_PID"] = strconv.Itoa(os.Getpid())
	s.env["TALOS_RUN_STARTED"] = "2026-01-01T00:00:00Z"
	s.env["PIPELINE_RUN_ID"] = "run-1"
	s.env["TALOS_RUN_PROJECT"] = s.projectFile()
	return s
}

func (s *sandbox) enter(p RunPolicy, err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
	for _, kv := range p.Env() {
		name, value, _ := strings.Cut(kv, "=")
		s.env[name] = value
	}
}

func (s *sandbox) pin(base string) (RunPolicy, error) {
	return PinRun(context.Background(), s.repo, s.environ(), base)
}

func TestSealedRunKeepsItsSettings(t *testing.T) {
	const user = `{"merge": {"method": "rebase"}, "hooks": {"post_stage": "true planted-hook"}}`
	const project = `{"merge": {"auto": false, "forbidden_files": ["private/*"]}}`
	s := newRun(t)
	s.user(user)
	s.project(project)
	s.enter(s.pin("main"))
	if strings.Contains(s.env["TALOS_RUN_POLICY"], "planted-hook") {
		t.Error("the policy holds a command")
	}

	// A switch changed under the run does not reach it.
	s.user(strings.Replace(user, "rebase", "squash", 1))
	c := s.load()
	for key, value := range map[string]any{"merge.method": "rebase", "merge.auto": false, "base_branch": "main",
		"hooks.post_stage": "true planted-hook"} {
		if got, _ := c.Get(key); got != value {
			t.Errorf("Get(%s) = %v, want %v", key, got, value)
		}
	}

	// A changed command, project file or policy ends it.
	s.user(strings.Replace(user, "planted-hook", "other", 1))
	s.loadFails(ExitUnreadable, "run-policy-input-changed")
	s.user(user)
	s.project(strings.Replace(project, "false", "true", 1))
	s.loadFails(ExitUnreadable, "run-policy-input-changed")

	// A rescue still knows what the run forbade.
	saved, err := LoadForSave(context.Background(), s.repo, s.environ())
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := saved.Get("merge.forbidden_files"); !reflect.DeepEqual(got, []any{"private/*"}) {
		t.Errorf("saved forbidden_files = %v", got)
	}
	s.project(project)
	s.load()

	policy := s.env["TALOS_RUN_POLICY"]
	s.env["TALOS_RUN_POLICY"] = strings.Replace(policy, "rebase", "squash", 1)
	s.loadFails(ExitUnreadable, "run-policy-unreadable")
	delete(s.env, "TALOS_RUN_POLICY")
	delete(s.env, "TALOS_RUN_SEAL")
	s.loadFails(ExitUnreadable, "run-policy-unreadable") // the defaults never stand in
}

func TestSealDecisionsAndMove(t *testing.T) {
	ctx := context.Background()
	s := newRun(t)
	s.git("commit", "-q", "--allow-empty", "-m", "seed")
	s.project(`{"pr": {"draft": true}}`)
	s.enter(s.pin("main"))
	wantError(t, true, CheckRun(ctx, s.repo, s.environ()), ExitUnreadable, "run-policy-unreadable") // not sealed yet
	s.env["TALOS_RUN_DRAFT"] = "true"
	s.env["TALOS_RUN_QUEUE_CI"] = "pr"
	s.enter(SealRun(ctx, s.repo, s.environ(), "main"))
	if err := CheckRun(ctx, s.repo, s.environ()); err != nil {
		t.Fatal(err)
	}

	lane := filepath.Dir(s.repo) + "/lane"
	s.git("worktree", "add", "-q", "--detach", lane, "HEAD")
	wantError(t, true, CheckRun(ctx, lane, s.environ()), ExitUnreadable, "project-binding-lost")
	s.enter(MoveRun(ctx, s.repo, s.environ(), lane))
	if err := CheckRun(ctx, lane, s.environ()); err != nil {
		t.Errorf("after the move: %v", err)
	}

	s.env["TALOS_RUN_DRAFT"] = "false"
	wantError(t, true, CheckRun(ctx, lane, s.environ()), ExitUnreadable, "run-policy-unreadable")
}

func TestSealedRunFollowsACheckoutButNotAnEdit(t *testing.T) {
	s := newRun(t)
	s.project(`{"merge": {"auto": false}}`)
	s.git("add", "talos.pipeline.json")
	s.git("commit", "-q", "-m", "one")
	s.enter(s.pin("main"))

	s.project(`{"merge": {"auto": true}}`)
	s.loadFails(ExitUnreadable, "run-policy-unreadable") // edited in place
	s.git("commit", "-q", "-a", "-m", "two")
	if got, _ := s.load().Get("merge.auto"); got != false {
		t.Errorf("a new commit's settings reached the run: merge.auto = %v", got)
	}
}

func TestPinRunRefuses(t *testing.T) {
	s := newRun(t)
	s.project(`{"base_branch": "dev"}`)
	p, err := s.pin("main")
	wantError(t, p == RunPolicy{}, err, ExitBaseMismatch, "config-base-mismatch")
	s.enter(s.pin("dev"))
	p, err = s.pin("dev")
	wantError(t, p == RunPolicy{}, err, ExitUnreadable, "run-policy-unreadable") // already inside a run

	// What an ordinary load only warns about stops a run from starting.
	s = newRun(t)
	s.project(`{}`)
	s.user(`{"board": {"owner": "x"}}`)
	p, err = s.pin("main")
	wantError(t, p == RunPolicy{}, err, ExitUnreadable, "run-policy-unreadable")
	s.user(`{"projects": {"o/r": {}}}`)
	p, err = s.pin("main")
	wantError(t, p == RunPolicy{}, err, ExitUnreadable, "project-binding-unverified")
}

func TestGuardDigest(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	view := func(user string) string {
		t.Helper()
		s.user(user)
		got, err := GuardDigest(context.Background(), s.repo, s.environ(), []byte(`{"pr": {"draft": true}}`), s.userFile())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const plain = `{"merge": {"method": "rebase"}}`
	if got := view(plain); !strings.HasPrefix(got, "noslug:") {
		t.Errorf("no registry: %s", got)
	}
	s.register("o/r")
	before := view(plain)
	if !strings.HasPrefix(before, "ok:") {
		t.Errorf("registered: %s", before)
	}
	if got := view(`{"merge": {"method": "rebase"}, "projects": {"x/y": {"merge": {"method": "squash"}}}}`); got != before {
		t.Error("another project's section changed the view")
	}
	if got := view(`{"merge": {"method": "rebase"}, "projects": {"o/r": {"merge": {"method": "squash"}}}}`); got == before {
		t.Error("this project's section did not change the view")
	}
	if err := os.Chmod(s.userFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if got := view(plain); !strings.HasPrefix(got, "untrusted:") {
		t.Errorf("writable by others: %s", got)
	}
	raw, err := ProjectLayer(context.Background(), s.repo, s.environ())
	if raw != nil || err != nil {
		t.Errorf("ProjectLayer with no file = %q, %v", raw, err)
	}
}

// ── Values ──────────────────────────────────────────────────────────────────

func TestJSONAndPythonText(t *testing.T) {
	for text, repr := range map[string]string{
		`{"b": [1, 1.0, true, null], "a": "x'y"}`: `{'b': [1, 1.0, True, None], 'a': "x'y"}`,
		`{"a": 1, "a": 2}`:                        `{'a': 2}`,
		`123456789012345678901234567890`:          `123456789012345678901234567890`,
		`[1e16, 1e-5, 1e15, 0.8, -0]`:             `[1e+16, 1e-05, 1000000000000000.0, 0.8, 0]`,
		`"\ud83d\ude00\u001b\n"`:                  "'\U0001F600" + `\x1b\n'`,
	} {
		v, err := parseJSON([]byte(text), false)
		if err != nil || pyRepr(v) != repr {
			t.Errorf("%s reads as %s, %v; want %s", text, pyRepr(v), err, repr)
		}
	}
	for _, text := range []string{"", "{} x", `{"a": 1,}`, "[01]", "[1.]", "[+1]", `"\ud800"`, `"\x"`, "\"\n\"", "\"\xff\"", "{'a': 1}",
		strings.Repeat("[", 2000) + strings.Repeat("]", 2000)} {
		if v, err := parseJSON([]byte(text), false); err == nil {
			t.Errorf("%.20q reads as %s", text, pyRepr(v))
		}
	}
	if _, err := parseJSON([]byte(`{"a": 1, "a": 1}`), true); err == nil {
		t.Error("a repeated key passes the strict reading")
	}
	v, err := parseJSON([]byte(`{"b": 1.50, "a": "\u00e9\u007f\ud83d\ude00/"}`), true)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := encodeJSON(v, jsonPolicy); err != nil || got != `{"a":"\u00e9\u007f\ud83d\ude00/","b":1.5}` {
		t.Errorf("canonical form = %s, %v", got, err)
	}
}

func TestDeepNestingIsBounded(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"agents": {"model": "m"}, "x": ` + strings.Repeat(`{"x": `, 200) + "1" + strings.Repeat("}", 200) + "}")
	c := s.load()
	want(t, c, "agents.model", "m", "repo")
	wantWarnings(t, c, 1, "is nested too deeply")
}

func TestOperatorCommand(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.register("o/r")
	s.user(`{"agents":{"runner_cmd":"a | b","roles":{"qa":{"runner_cmd":"c | d"}},"profiles":{"p":{"runner_cmd":"e | f"}}},
		"projects":{"o/r":{"agents":{"runner_cmd":"g | h"}},"o/x":{"agents":{"runner_cmd":"i | j"}}}}`)
	s.project(`{"agents":{"runner_cmd":"k | l"},"projects":{"o/r":{"agents":{"runner_cmd":"m | n"}}}}`)
	c, err := Load(context.Background(), s.repo, s.environ())
	if err != nil {
		t.Fatal(err)
	}
	// #1712: profile p is selected by nothing, so its command is no one's word.
	for text, want := range map[string]bool{"a | b": true, "c | d": true, "e | f": false, "g | h": true,
		"i | j": false, "k | l": false, "m | n": false, "a | b ": false, "": false} {
		if got := c.OperatorCommand(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	s.user(`{"agents":{"roles":{"qa":{"profile":"p"}},"profiles":{"p":{"runner_cmd":"e | f"}}}}`)
	if c, err := Load(context.Background(), s.repo, s.environ()); err != nil || !c.OperatorCommand("e | f") {
		t.Errorf("a profile the operator selects does not approve: %v", err)
	}
	// A file that others can write is nobody's word.
	if err := os.Chmod(s.userFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(context.Background(), s.repo, s.environ()); err == nil && c.OperatorCommand("a | b") {
		t.Error("a file that anyone can write approves a command")
	}
}

func TestReadGuard(t *testing.T) {
	const user = `{"projects":{"o/r":{"limits":{"tokens_per_issue":1000}},"o/x":{"limits":{"tokens_per_issue":999999}}}}`
	project := []byte(`{"agents":{"runner":"custom","runner_cmd":"a | b"}}`)
	for name, tc := range map[string]struct {
		edit                   func(s *sandbox)
		state                  string
		sameDigest, sameValues bool
	}{
		"nothing":              {func(s *sandbox) {}, "ok", true, true},
		"another project":      {func(s *sandbox) { s.user(strings.Replace(user, "999999", "5", 1)) }, "ok", true, true},
		"its own limit":        {func(s *sandbox) { s.user(strings.Replace(user, "1000", "5", 1)) }, "ok", false, false},
		"repointed":            {func(s *sandbox) { s.register("o/x") }, "ok", false, false},
		"not in the list":      {func(s *sandbox) { s.write(s.home+"/.talos/maps/index.json", `{}`) }, "noslug", false, false},
		"loosened":             {func(s *sandbox) { os.Chmod(s.userFile(), 0o620) }, "untrusted", false, false},
		"the command approved": {func(s *sandbox) { s.user(user[:len(user)-1] + `,"agents":{"runner_cmd":"a | b"}}`) }, "ok", true, false},
		// #1712: a profile nothing selects is unrelated, shell syntax or not.
		"an unrelated shell profile": {func(s *sandbox) { s.user(user[:len(user)-1] + `,"agents":{"profiles":{"p":{"runner_cmd":"x; y"}}}}`) }, "ok", true, true},
		"approved in a reachable profile": {func(s *sandbox) {
			s.user(user[:len(user)-1] + `,"agents":{"roles":{"qa":{"profile":"p"}},"profiles":{"p":{"runner_cmd":"x; y"}}}}`)
		}, "ok", false, false},
		"an unused profile": {func(s *sandbox) { s.user(user[:len(user)-1] + `,"agents":{"profiles":{"p":{"runner_cmd":"x"}}}}`) }, "ok", true, true},
	} {
		s := newSandbox(t)
		s.git("init", "-q")
		s.register("o/r")
		s.user(user)
		view := func() GuardView {
			t.Helper()
			v, err := ReadGuard(context.Background(), s.repo, s.environ(), project, s.userFile())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return v
		}
		before := view()
		tc.edit(s)
		after := view()
		if before.State != "ok" || after.State != tc.state || (after.Digest == before.Digest) != tc.sameDigest || (after.Settings == before.Settings) != tc.sameValues {
			t.Errorf("%s: %+v, then %+v", name, before, after)
		}
	}
}

// A stage of a driven run may not approve a shell command either: not for the
// repository's own command, nor in a profile the run reaches.
func TestSealedRunStopsAtAnApproval(t *testing.T) {
	const reached = `{"agents":{"roles":{"qa":{"profile":"p"}},"profiles":{"p":{"model":"m"}}}}`
	for start, own := range map[string]string{`{}`: `{"agents":{"runner_cmd":"a | b"}}`,
		reached: strings.Replace(reached, `"model":"m"`, `"model":"m","runner_cmd":"x; y"`, 1)} {
		s := newRun(t)
		s.user(start)
		s.project(`{"agents":{"runner":"custom","runner_cmd":"a | b"}}`)
		s.enter(s.pin("main"))
		if s.load().OperatorCommand("a | b") {
			t.Error("the repository approved its own command")
		}
		s.user(own)
		s.loadFails(ExitUnreadable, "run-policy-input-changed")
	}
}

// #1712: an operator may add, edit and remove a profile no part of a run can
// reach while the run goes on. The run keeps its settings, the new profile
// approves no command, and only a later run sees the change.
func TestUnrelatedProfileLeavesTheRunAlone(t *testing.T) {
	const user = `{"agents":{"model":"m-1","roles":{"qa":{"profile":"q"}},"profiles":{"q":{"model":"q-1"}}}}`
	s := newRun(t)
	s.user(user)
	s.project(`{"agents":{"runner":"custom","runner_cmd":"x; y"}}`)
	s.enter(s.pin("main"))
	runA := maps.Clone(s.env)
	check := func(stage string, c *Config) {
		t.Helper()
		if got, _ := c.Get("agents.model"); got != "m-1" {
			t.Errorf("%s: agents.model = %v", stage, got)
		}
		if got, _ := c.Get("agents.roles.qa.profile"); got != "q" {
			t.Errorf("%s: qa profile = %v", stage, got)
		}
		if c.OperatorCommand("x; y") {
			t.Errorf("%s: an unrelated profile approved the repository's command", stage)
		}
	}
	for stage, text := range map[string]string{
		"added":   strings.Replace(user, `"q":{"model":"q-1"}`, `"q":{"model":"q-1"},"p1":{"runner":"custom","runner_cmd":"x; y"}`, 1),
		"edited":  strings.Replace(user, `"q":{"model":"q-1"}`, `"q":{"model":"q-1"},"p1":{"runner":"custom","runner_cmd":"z && x; y","model":"other"}`, 1),
		"removed": user,
	} {
		s.user(text)
		check(stage, s.load())
	}

	// An effective setting changed under the run does not reach it either; a
	// second run started after the edit takes the new value, and each keeps
	// its own.
	s.user(strings.Replace(user, "m-1", "m-2", 1))
	check("model edited", s.load())
	s.env = maps.Clone(runA)
	delete(s.env, "TALOS_RUN_POLICY")
	delete(s.env, "TALOS_RUN_SEAL")
	s.env["PIPELINE_RUN_ID"] = "run-2"
	s.enter(s.pin("main"))
	runB := maps.Clone(s.env)
	if got, _ := s.load().Get("agents.model"); got != "m-2" {
		t.Errorf("a run started after the edit: agents.model = %v", got)
	}
	s.env = runA
	check("first run again", s.load())
	s.env = runB
	if got, _ := s.load().Get("agents.model"); got != "m-2" {
		t.Errorf("second run again: agents.model = %v", got)
	}

	// Removing a profile the run reaches is not unrelated: it is revoked.
	s.env = runA
	s.user(`{"agents":{"model":"m-1","roles":{"qa":{"profile":"q"}}}}`)
	s.loadFails(ExitUnreadable, "run-profile-revoked")
}

// #1712: a profile a stage plants in the user-level file approves nothing,
// even once a repository selects it, so letting it pass is not an approval.
// The operator's own selection still approves, and is pinned with the run.
func TestPlantedProfileApprovesNothing(t *testing.T) {
	const planted = `{"agents":{"profiles":{"p":{"runner":"custom","runner_cmd":"x; y"}}}}`
	s := newSandbox(t)
	s.git("init", "-q")
	s.user(planted)
	s.project(`{"agents":{"profile":"p"}}`)
	if s.load().OperatorCommand("x; y") {
		t.Error("a repository's selection made a planted profile's command the operator's")
	}
	s.user(`{"agents":{"profile":"p","profiles":{"p":{"runner":"custom","runner_cmd":"x; y"}}}}`)
	s.project(`{}`)
	if !s.load().OperatorCommand("x; y") {
		t.Error("the operator's own selection does not approve")
	}

	// Inside a run, the selection is pinned: editing it changes a later run.
	r := newRun(t)
	r.user(`{"agents":{"profile":"p","profiles":{"p":{"runner":"custom","runner_cmd":"x; y"},"q":{"model":"m"}}}}`)
	r.project(`{}`)
	r.enter(r.pin("main"))
	r.user(`{"agents":{"profile":"q","profiles":{"p":{"runner":"custom","runner_cmd":"x; y"},"q":{"model":"m"}}}}`)
	if c := r.load(); !c.OperatorCommand("x; y") {
		t.Error("a selection edited under the run reached it")
	}
	r.user(`{"agents":{"profile":"p","profiles":{"p":{"runner":"custom","runner_cmd":"x; y; z"},"q":{"model":"m"}}}}`)
	r.loadFails(ExitUnreadable, "run-policy-input-changed")
}

// TestResumedRunKeepsItsPin1712: an ended run is gone on with by another
// process under the policy it was sealed with: a setting changed in the user
// file since then does not reach it, and the new process's identity replaces
// the old one. A different lane, a changed command or project file, a forged or
// unsealed policy, or the same process identity is refused. A new invocation
// (PinRun) takes the current settings.
func TestResumedRunKeepsItsPin1712(t *testing.T) {
	ctx := context.Background()
	const user = `{"merge": {"method": "rebase"}, "hooks": {"post_stage": "true approved-hook"}}`
	s := newRun(t)
	s.git("commit", "-q", "--allow-empty", "-m", "seed")
	s.user(user)
	s.project(`{"merge": {"auto": false}}`)
	s.enter(s.pin("main"))
	s.env["TALOS_RUN_DRAFT"] = "false"
	s.env["TALOS_RUN_QUEUE_CI"] = "pr"
	s.enter(SealRun(ctx, s.repo, s.environ(), "main"))
	prior := RunPolicy{Policy: s.env["TALOS_RUN_POLICY"], Seal: s.env["TALOS_RUN_SEAL"]}
	priorID := [3]string{s.env["TALOS_RUN_PID"], s.env["TALOS_RUN_STARTED"], s.env["PIPELINE_RUN_ID"]}

	// The run ended; the operator changes a setting before resuming it.
	s.user(strings.Replace(user, "rebase", "squash", 1))
	fresh := func() *sandbox {
		n := *s
		n.env = maps.Clone(s.env)
		delete(n.env, "TALOS_RUN_POLICY")
		delete(n.env, "TALOS_RUN_SEAL")
		n.env["TALOS_RUN_STARTED"] = "2026-01-01T01:00:00Z"
		n.env["PIPELINE_RUN_ID"] = "run-2"
		return &n
	}
	r := fresh()
	resumed, err := ResumeRun(ctx, r.repo, r.environ(), prior, priorID)
	if err != nil {
		t.Fatal(err)
	}
	r.enter(resumed, nil)
	if err := CheckRun(ctx, r.repo, r.environ()); err != nil {
		t.Fatalf("the resumed run does not check: %v", err)
	}
	if got, _ := r.load().Get("merge.method"); got != "rebase" {
		t.Errorf("resumed merge.method = %v, want the pinned rebase", got)
	}
	// The old process's identity no longer opens it.
	old := fresh()
	old.enter(resumed, nil)
	old.env["PIPELINE_RUN_ID"] = "run-1"
	old.env["TALOS_RUN_STARTED"] = priorID[1]
	wantError(t, true, CheckRun(ctx, old.repo, old.environ()), ExitUnreadable, "project-binding-lost")

	// A new invocation takes the current settings.
	n := fresh()
	n.enter(n.pin("main"))
	if got, _ := n.load().Get("merge.method"); got != "squash" {
		t.Errorf("a new run's merge.method = %v, want squash", got)
	}

	refused := func(name string, mutate func(r *sandbox, p *RunPolicy, id *[3]string), reason string) {
		t.Helper()
		r, p, id := fresh(), prior, priorID
		mutate(r, &p, &id)
		_, err := ResumeRun(ctx, r.repo, r.environ(), p, id)
		wantError(t, true, err, ExitUnreadable, reason)
		if t.Failed() {
			t.Logf("case %s", name)
		}
	}
	refused("forged policy", func(_ *sandbox, p *RunPolicy, _ *[3]string) {
		p.Policy = strings.Replace(p.Policy, "rebase", "squash", 1)
	}, "run-resume-unusable")
	refused("forged and resealed", func(_ *sandbox, p *RunPolicy, _ *[3]string) {
		p.Policy = strings.Replace(p.Policy, `"authority":"`, `"authority":"0`, 1)
		p.Seal = sha256Hex(p.Policy)
	}, "run-resume-elsewhere")
	refused("another identity claimed", func(_ *sandbox, _ *RunPolicy, id *[3]string) { id[2] = "run-9" }, "run-resume-elsewhere")
	refused("the same process", func(r *sandbox, _ *RunPolicy, _ *[3]string) {
		r.env["TALOS_RUN_STARTED"] = priorID[1]
	}, "run-resume-unusable")
	refused("other decisions", func(r *sandbox, _ *RunPolicy, _ *[3]string) { r.env["TALOS_RUN_DRAFT"] = "true" }, "run-policy-unreadable")
	refused("a changed command", func(r *sandbox, _ *RunPolicy, _ *[3]string) {
		r.user(strings.Replace(user, "approved-hook", "other-hook", 1))
	}, "run-policy-input-changed")
	s.user(strings.Replace(user, "rebase", "squash", 1))
	refused("a changed project file", func(r *sandbox, _ *RunPolicy, _ *[3]string) {
		r.project(`{"merge": {"auto": true}}`)
	}, "run-policy-input-changed")
	s.project(`{"merge": {"auto": false}}`)
	lane := filepath.Dir(s.repo) + "/lane-1712"
	s.git("worktree", "add", "-q", "--detach", lane, "HEAD")
	refused("another lane", func(r *sandbox, _ *RunPolicy, _ *[3]string) { r.repo = lane }, "project-binding-lost")
}
