package provider

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// test-design-copy.sh AC12 (#1659): design-copy refuses .env, a symlinked
// stylesheet, a path outside the checkout, .git/config, a script, a path
// through a linked folder, an absolute path and a missing file, a non-numeric
// issue and a second path, each writing nothing; it never writes through a
// symlinked .talos/design; --dry-run writes nothing.
func TestRetiredIDesignCopyRefusesAndWritesNothing(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github-api"}}`, "PATH=")
	top := c.opts.Dir
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("web/styles.css", "body{}")
	write("web/app.js", "1")
	write(".env", "SECRET=1")
	write(".git/config", "[core]")
	write(filepath.Join("..", filepath.Base(top)+"-outside.css"), "x")
	if err := os.Symlink("styles.css", filepath.Join(top, "web/linked.css")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("web", filepath.Join(top, "linkdir")); err != nil {
		t.Fatal(err)
	}
	design := filepath.Join(top, designDir)
	absent := func(what string) {
		t.Helper()
		if _, err := os.Lstat(design); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s wrote .talos/design: %v", what, err)
		}
	}
	for _, args := range [][]string{
		{"7", ".env"}, {"7", "web/linked.css"}, {"7", "../" + filepath.Base(top) + "-outside.css"}, {"7", ".git/config"},
		{"7", "web/app.js"}, {"7", "linkdir/styles.css"}, {"7", "/etc/hosts.css"}, {"7", "web/missing.css"},
		{"x7", "web/styles.css"}, {"7", "web/styles.css", "web/app.js"},
	} {
		if _, err := c.Do(t.Context(), "design-copy", args, nil); ExitCode(err) != 1 {
			t.Errorf("design-copy %q: %v, want exit 1", args, err)
		}
		absent("design-copy " + args[1])
	}
	if _, err := c.Do(t.Context(), "design-copy", []string{"7", "web/styles.css", "--dry-run"}, nil); err != nil {
		t.Errorf("design-copy --dry-run: %v", err)
	}
	absent("design-copy --dry-run")

	elsewhere := filepath.Join(top, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(design), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../elsewhere", design); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(t.Context(), "design-copy", []string{"7", "web/styles.css"}, nil); ExitCode(err) != 1 {
		t.Errorf("design-copy through a symlinked .talos/design: %v, want exit 1", err)
	}
	if _, err := os.Lstat(filepath.Join(elsewhere, "web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("design-copy wrote through the symlink: %v", err)
	}
}

// These tests carry over the user-visible behaviour of retired shell tests for
// the provider package (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes.

// test-contract.sh (b)/(d) (#178, #250): bootstrap-labels creates every label
// of the v0.29.0 contract, and every name and description fits GitHub's 50
// and 100 character limits.
func TestRetiredIBootstrapLabelsAreTheContract(t *testing.T) {
	made := map[string]bool{}
	for _, l := range pipelineLabels {
		made[l.Name] = true
		if n := utf8.RuneCountInString(l.Name); n > 50 {
			t.Errorf("label %q has %d characters, over 50", l.Name, n)
		}
		if n := utf8.RuneCountInString(l.Description); n > 100 {
			t.Errorf("the description of %q has %d characters, over 100", l.Name, n)
		}
	}
	for _, name := range []string{
		"pipeline:ready", "pipeline:confirmed", "pipeline:dev", "pipeline:review", "pipeline:approved", "pipeline:merged",
		"pipeline:blocked", "pipeline:needs-owner", "pipeline:spec-unusable", "pipeline:epic-decomposed", "pipeline:epic-children-done",
		"qa:pass", "review:approved", "security:approved", "docs:done", "spec:ready", "skip-qa",
		"design:review", "design:approved", "design:changes",
	} {
		if !made[name] {
			t.Errorf("bootstrap-labels does not create %s", name)
		}
	}
}

// test-designer-stage.sh AC5: post-design posts a numbered proposal under the
// PM spec, and a retry of the same proposal posts nothing. With no PM spec
// comment, with no "## Design" line, or with a threat model heading of its own
// in the section (which would make `next` skip the threat stage) it exits
// non-zero and posts nothing.
func TestRetiredIPostDesignRefusesWhatIsNoDesign(t *testing.T) {
	const spec = "**PM spec:** login\n\n**Acceptance criteria:**\n- [ ] AC1 a login with a bad MFA code is refused (test)\n\n**Tests:** `tests/test-login.sh`"
	const design = "## Design\nkind: flow\n\n```mermaid\nflowchart LR\n  login --> mfa{code ok?}\n```\n\nThe MFA check moves before the session.\n"
	setup := func(text string) (*Client, *issueHistory) {
		c := client(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"acme/app"},"markers":{"verify_authors":true}}`, "GH_TOKEN=local")
		history := &issueHistory{host: "github-api", spec: text}
		c.connect = func(name string, o options) (adapter, error) {
			o.Client = &http.Client{Transport: history}
			return connect(name, o)
		}
		return c, history
	}
	publish := func(c *Client, section string) ([]byte, error) {
		return c.Do(t.Context(), "post-design", []string{"7", "--body-file", "-"}, []byte(section))
	}
	c, history := setup(spec)
	if out, err := publish(c, design); err != nil || history.writes != 1 || !strings.HasPrefix(history.posted, spec) || !strings.Contains(history.posted, "kind: flow\n\nDesign v1") {
		t.Fatalf("the first numbered proposal: %q %v, %d writes, %q", out, err, history.writes, history.posted)
	}
	history.spec = history.posted
	if out, err := publish(c, design); err != nil || history.writes != 1 {
		t.Errorf("a retry of the same proposal: %q %v, %d writes", out, err, history.writes)
	}
	c, history = setup("A note, not a spec.")
	if _, err := publish(c, design); err == nil || history.writes != 0 {
		t.Errorf("with no PM spec comment: %v, %d writes", err, history.writes)
	}
	for _, section := range []string{"no section\n", design + "\n## Threat model\nNone.\n", design + "\nThreat model\n---\nNone.\n",
		design + "\n## **Threat Model** ##\nNone.\n", design + "\n<h2>Threats</h2>\nNone.\n"} {
		c, history = setup(spec)
		if _, err := publish(c, section); ExitCode(err) != 1 || history.writes != 0 {
			t.Errorf("%q: %v, %d writes", section, err, history.writes)
		}
	}
}

// test-designer-stage.sh AC10, the write journal: once the Azure draft is
// posted a comment may remain, so a failover must not run the designer again.
// A refusal whose draft could not be deleted is journalled as comment-issue,
// as a successful post-design is.
func TestRetiredIPostDesignLeftoverDraftIsJournalled(t *testing.T) {
	const cfg = `{"base_branch":"main","vcs":{"provider":"azure","repo":"r","azure":{"org_url":"https://dev.azure.com/org","project":"team"}},"markers":{"verify_authors":false}}`
	for _, tc := range []struct {
		name, diagnostic, journal string
	}{
		{"refused post", "", ""},
		{"no comment ID", "no comment to check", "comment-issue\n"},
		{"undeletable draft", "delete it by hand", "comment-issue\n"},
		{"promoted", "", "comment-issue\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := client(t, cfg, "AZURE_DEVOPS_EXT_PAT=private", "TALOS_WRITE_LOG=writes")
			path := filepath.Join(c.opts.Dir, "writes")
			const comments = "/org/team/_apis/wit/workItems/22/comments"
			var draft string
			c.connect = func(name string, o options) (adapter, error) {
				o.Client.Transport = pullTransport(func(r *http.Request) *http.Response {
					switch r.Method + " " + r.URL.Path {
					case "GET /org/_apis/wit/workItems/22":
						return pullAnswer(200, `{"id":22,"fields":{"System.Title":"Login"}}`)
					case "GET " + comments:
						return pullAnswer(200, `{"comments":[{"id":4,"text":"<p>**PM spec:** Login</p>"}]}`)
					case "POST " + comments:
						if tc.name == "refused post" {
							return pullAnswer(403, `{}`)
						}
						if tc.name == "no comment ID" {
							return pullAnswer(200, `{}`)
						}
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Fatal(err)
						}
						draft = string(body)
						if tc.name == "undeletable draft" {
							draft = strings.ReplaceAll(draft, "Drawn.", "Drawn!")
						}
						return pullAnswer(200, `{"id":5}`)
					case "GET " + comments + "/5":
						if data, _ := os.ReadFile(path); string(data) != "comment-issue\n" {
							t.Errorf("journal before verification: %q", data)
						}
						return pullAnswer(200, draft)
					case "DELETE " + comments + "/5":
						return pullAnswer(403, `{}`)
					case "PATCH " + comments + "/5":
						return pullAnswer(200, `{"id":5}`)
					}
					t.Fatalf("unexpected Azure request: %s %s", r.Method, r.URL.Path)
					return nil
				})
				return connect(name, o)
			}
			_, err := c.Do(t.Context(), "post-design", []string{"22", "--body-file", "-"}, []byte("## Design\nkind: flow\nDrawn.\n"))
			if tc.name == "promoted" {
				if err != nil {
					t.Fatal(err)
				}
			} else if ExitCode(err) != 1 || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("the refusal changed: %v", err)
			}
			if data, _ := os.ReadFile(path); string(data) != tc.journal {
				t.Errorf("the journal is %q, want %q", data, tc.journal)
			}
		})
	}
}

// test-has-spec.sh, slug-for (#199): punctuation runs collapse to one hyphen,
// the title is lowercased and cut to 40 characters, leading and trailing runs
// are trimmed, and a dry run prints a plan instead.
func TestRetiredISlugFor(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github-api","repo":"acme/widget"}}`)
	for title, want := range map[string]string{
		"Fix: parseToken() dereferencing a null claim!!!": "fix-parsetoken-dereferencing-a-null-clai",
		"  --Leading and trailing punctuation--  ":        "leading-and-trailing-punctuation",
		"Short Title": "short-title",
	} {
		if out, err := c.Do(t.Context(), "slug-for", []string{title}, nil); err != nil || string(out) != want+"\n" {
			t.Errorf("slug-for %q = %q, %v; want %q", title, out, err, want)
		}
	}
	if out, err := c.Do(t.Context(), "slug-for", []string{"anything", "--dry-run"}, nil); err != nil || !strings.Contains(string(out), "[dry-run]") {
		t.Errorf("slug-for --dry-run = %q, %v", out, err)
	}
}
