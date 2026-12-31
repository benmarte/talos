package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeToken has a secret's shape and is none. It is put together at run time,
// so this file holds no text a secret scanner would report.
var fakeToken = "xo" + "xb-" + "FAKE-FAKE-FAKE-FAKE"

const literal = "not-a-reference-1169"

type fixture struct {
	t       *testing.T
	home    string
	global  string
	repo    string // acme/widget, the store's own checkout
	other   string // acme/other.io
	env     map[string]string
	options Options
	store   *Store
}

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func gitDir(t *testing.T, root string) {
	t.Helper()
	put(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n", 0o644)
	if err := os.MkdirAll(filepath.Join(root, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, global, project string, change ...func(*fixture)) *fixture {
	t.Helper()
	box, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "talos.pipeline.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, home: filepath.Join(box, "home"), repo: filepath.Join(box, "widget"),
		other: filepath.Join(box, "other"), env: map[string]string{}}
	f.global = filepath.Join(f.home, configName)
	gitDir(t, f.repo)
	gitDir(t, f.other)
	if global != "" {
		put(t, f.global, global, 0o600)
	}
	if project != "" {
		put(t, f.project(), project, 0o644)
	}
	f.register(fmt.Sprintf(`{"acme/widget": {"root": %q}, "acme/other.io": {"root": %q, "updated": "2026-12-07T10:00:00Z"}}`,
		f.repo, f.other))
	f.options = Options{GlobalPath: f.global, Schema: schema,
		Project:         &Project{Slug: "acme/widget", Path: f.project(), Root: f.repo},
		Getenv:          func(name string) string { return f.env[name] },
		RunnerAvailable: func(string) bool { return true }}
	for _, one := range change {
		one(f)
	}
	if f.store, err = New(f.options); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) project() string {
	return filepath.Join(f.repo, configName)
}

func (f *fixture) register(index string) {
	f.t.Helper()
	put(f.t, filepath.Join(f.home, "maps", "index.json"), index, 0o600)
}

// lane records a run in a checkout.
func (f *fixture) lane(root string, issue, pid int, age time.Duration) string {
	f.t.Helper()
	path := filepath.Join(root, ".git", "talos", "lanes", "aaaaaaaaaaaa.json")
	put(f.t, path, fmt.Sprintf(`{"worktree": %q, "issue": %d, "role": "qa", "pid": %d, "ts": %q}`,
		root, issue, pid, time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05Z")), 0o600)
	return path
}

func (f *fixture) draft(file string, changes ...Change) FileDraft {
	f.t.Helper()
	path := f.global
	if file == "project" {
		path = f.project()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		data = nil
	}
	return FileDraft{File: file, Path: path, SHA256: digest(data), Changes: changes}
}

func (f *fixture) save(file string, changes ...Change) (*SaveResult, error) {
	f.t.Helper()
	return f.store.Save(context.Background(), SaveRequest{Files: []FileDraft{f.draft(file, changes...)}})
}

func (f *fixture) mustSave(file string, changes ...Change) *SaveResult {
	f.t.Helper()
	out, err := f.save(file, changes...)
	if err != nil {
		f.t.Fatalf("the save was refused: %v", err)
	}
	return out
}

func set(key, value string) Change {
	return Change{Op: "set", Key: key, Value: json.RawMessage(value)}
}

func replace(text string) Change {
	return Change{Op: "replace", Text: &text}
}

func wantRefused(t *testing.T, err error, status int, reason, message string) *Refused {
	t.Helper()
	var refused *Refused
	if !errors.As(err, &refused) {
		t.Fatalf("got %v, want a refusal", err)
	}
	if refused.Status != status || refused.Reason != reason {
		t.Fatalf("got %d %s (%v), want %d %s", refused.Status, refused.Reason, err, status, reason)
	}
	for _, one := range refused.Errors {
		if strings.Contains(one.Message, message) {
			return refused
		}
	}
	t.Fatalf("no error says %q: %v", message, err)
	return nil
}

func wantText(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestJSONIsReadAndWrittenAsPythonDoes(t *testing.T) {
	value, err := parseBytes([]byte(`{"b": 1.0, "a": [1e5, 1E-7, -0, 12345678901234567890123], "b": "é\u00e9\ud83d\ude00\n", "c": {}, "d": []}`))
	if err != nil {
		t.Fatal(err)
	}
	data, ok := encode(value)
	if !ok {
		t.Fatal("not written")
	}
	wantText(t, string(data), "{\n  \"b\": \"éé😀\\n\",\n  \"a\": [\n    100000.0,\n    1e-07,\n    0,\n    12345678901234567890123\n  ],\n"+
		"  \"c\": {},\n  \"d\": []\n}\n")

	for text, want := range map[string]string{
		"{\n  \"a\": 1\n  \"b\": 2}": "Expecting ',' delimiter at line 3 column 3",
		`{"a": 01}`:                  "Expecting ',' delimiter at line 1 column 8",
		`{"a": 1,}`:                  "Expecting property name enclosed in double quotes at line 1 column 9",
		`{"a" 1}`:                    "Expecting ':' delimiter at line 1 column 6",
		`["a`:                        "Unterminated string starting at at line 1 column 2",
		`[1] 2`:                      "Extra data at line 1 column 5",
		``:                           "Expecting value at line 1 column 1",
	} {
		if _, err := parseStrict(text); err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %s", text, err, want)
		}
	}
	if _, err := parseStrict(`{"a": NaN}`); err == nil {
		t.Error("a request may not hold NaN")
	}
	if _, err := parseStrict(strings.Repeat("[", 5000)); !errors.Is(err, errDepth) {
		t.Errorf("deep nesting: got %v", err)
	}
	lone, err := parseStrict(`"\ud800"`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := encode(lone); ok {
		t.Error("a lone surrogate was written")
	}
}

func TestSchemaGivesTheKeyTable(t *testing.T) {
	f := setup(t, "", "")
	for name, want := range map[string]Key{
		"verify":                      {Type: "list", Scope: "repo"},
		"verify.targeted":             {Type: "bool", Scope: "any"},
		"board.project_number":        {Type: "int", Scope: "repo", Env: "PIPELINE_PROJECT_NUMBER"},
		"dashboard.remote":            {Type: "map", Scope: "user"},
		"dashboard.remote.port":       {Type: "int", Scope: "user"},
		"projects.*":                  {Type: "map", Scope: "any"},
		"agents.roles.*.model":        {Type: "str", Scope: "any", Derived: true},
		"notifications.slack.webhook": {Type: "secret", Scope: "any"},
	} {
		got, ok := f.store.schema.find(strings.Split(name, "."))
		if !ok || got.Type != want.Type || got.Scope != want.Scope || got.Env != want.Env || got.Derived != want.Derived {
			t.Errorf("%s: got %+v (%v)", name, got, ok)
		}
	}
	if got := f.store.schema.suggest([]string{"agents", "roles", "qa", "stage_timout_s"}); got != "agents.roles.qa.stage_timeout_s" {
		t.Errorf("suggestion %q", got)
	}
	if _, err := ParseSchema([]byte(`{"type": "object", "properties": {"a": {"type": "string"}}}`)); err == nil {
		t.Error("a schema that states no scope was taken")
	}
}

func TestSaveKeepsTheRestOfTheFile(t *testing.T) {
	f := setup(t, `{"_note": "kept", "zeta_unknown": 1, "limits": {"max_fix_attempts": 5}, "agents": {"model": "sonnet"}}`, "")
	if err := os.Chmod(f.global, 0o640); err != nil {
		t.Fatal(err)
	}
	out := f.mustSave("global", set("agents.roles.qa.stage_timeout_s", "1800"))
	wantText(t, load(t, f.global), `{
  "_note": "kept",
  "zeta_unknown": 1,
  "limits": {
    "max_fix_attempts": 5
  },
  "agents": {
    "model": "sonnet",
    "roles": {
      "qa": {
        "stage_timeout_s": 1800
      }
    }
  }
}
`)
	info, err := os.Stat(f.global)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("the mode is %v (%v)", info.Mode(), err)
	}
	if len(out.Saved) != 1 || out.Saved[0].Keys != 1 || out.Saved[0].SHA256 != digest([]byte(load(t, f.global))) {
		t.Errorf("saved %+v", out.Saved)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0].Message, "unknown config key 'zeta_unknown'") {
		t.Errorf("warnings %+v", out.Warnings)
	}
	left, err := filepath.Glob(filepath.Join(f.home, ".talos-settings.*"))
	if err != nil || len(left) != 0 {
		t.Errorf("left behind: %v (%v)", left, err)
	}

	// Clearing drops the mappings it empties; "" and null clear too.
	f.mustSave("global", Change{Op: "clear", Key: "agents.roles.qa.stage_timeout_s"}, set("limits.max_fix_attempts", `""`),
		set("zeta_unknown", "null"))
	wantText(t, load(t, f.global), "{\n  \"_note\": \"kept\",\n  \"agents\": {\n    \"model\": \"sonnet\"\n  }\n}\n")

	// A rename keeps the key's place.
	f.mustSave("global", Change{Op: "rename", Key: "_note", To: "_note_a"})
	if !strings.HasPrefix(load(t, f.global), "{\n  \"_note_a\"") {
		t.Errorf("the renamed key moved:\n%s", load(t, f.global))
	}

	// A project file that does not exist yet.
	f.mustSave("project", set("base_branch", `"trunk"`))
	wantText(t, load(t, f.project()), "{\n  \"base_branch\": \"trunk\"\n}\n")
	if info, err := os.Stat(f.project()); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("a new project file: %v (%v)", info, err)
	}
}

func TestVerifyListIsTheAliasOfItsCommands(t *testing.T) {
	f := setup(t, "", `{"verify": ["make test"]}`)
	f.mustSave("project", set("verify.guide", `"HOW.md"`))
	wantText(t, load(t, f.project()), "{\n  \"verify\": {\n    \"commands\": [\n      \"make test\"\n    ],\n    \"guide\": \"HOW.md\"\n  }\n}\n")
	f.mustSave("project", set("verify", `["make check"]`))
	if !strings.Contains(load(t, f.project()), `"make check"`) || !strings.Contains(load(t, f.project()), `"HOW.md"`) {
		t.Errorf("got %s", load(t, f.project()))
	}
	_, err := f.save("project", set("tests", `{}`), Change{Op: "rename", Key: "tests", To: "verify.commands"})
	wantRefused(t, err, 422, "invalid", "cannot rename it to verify.commands")
}

func TestLoaderRulesRefuseAndWriteNothing(t *testing.T) {
	for _, one := range []struct{ name, file, key, value, named, message string }{
		{"a repo-only key", "global", "verify.qa_mode", `"local"`, "verify.qa_mode", "ignoring repo-only key 'verify.qa_mode'"},
		{"a user-only key", "project", "dashboard.port", `7410`, "dashboard.port", "honoured from the user-level file's top level only"},
		{"an int out of range", "global", "limits.max_fix_attempts", `0`, "limits.max_fix_attempts", "must be a positive integer"},
		{"an int too high", "global", "dashboard.port", `70000`, "dashboard.port", "must be at most 65535"},
		{"a role's int", "global", "agents.roles.qa.stage_timeout_s", `5`, "agents.roles.qa.stage_timeout_s", "(seconds)"},
		{"a spend limit", "global", "limits.tokens_per_issue", `-5`, "limits.tokens_per_issue", "must be a positive integer"},
		{"a share", "global", "limits.warn_at", `1.5`, "limits.warn_at", "at most 1"},
		{"an effort", "global", "agents.effort", `"banana"`, "agents.effort", "must be one of low"},
		{"a fallback", "global", "agents.fallback", `["nope"]`, "agents.fallback", "distinct runners"},
		{"a blank test", "project", "verify.dev_tests", `[" ", "x"]`, "verify.dev_tests", "non-empty command strings"},
		{"ci with no checks", "project", "verify.qa_mode", `"ci"`, "verify.qa_mode", "resolving to 'local'"},
		{"a climbing path", "project", "tests.e2e_journeys", `["../x"]`, "tests.e2e_journeys", "repo-relative"},
		{"a pilot list", "project", "pipeline.role_pilot_issues", `[3, 3]`, "pipeline.role_pilot_issues", "distinct positive"},
		{"a budget", "project", "tests.budget.free_test_lines", `-1`, "tests.budget.free_test_lines", "a number of lines"},
		{"an observer", "project", "observers", `[{"name": "a", "stages": "*"}]`, "", "'a'.collect is required"},
		{"a profile name", "global", "agents.profiles.bad name", `{"model": "m"}`, "agents.profiles.bad name", "ignoring profile name"},
		{"no such profile", "global", "agents.profile", `"nope"`, "agents.profile", "reason=profile-unknown"},
		{"a profile's cap", "global", "agents.profiles.p", `{"max_parallel": 1.5}`, "agents.profile", "profile-max-parallel-invalid"},
		{"a remote gateway", "global", "agents.model_from", `"https://models.example.com/v1"`, "agents.model_from", "why=host-not-allowed"},
		{"the repo's own allow list", "project", "agents.model_from_allow", `["x.example"]`, "", "honoured from the user-level file only"},
		{"a secret's shape", "global", "agents.runner_args", `"` + fakeToken + `"`, "agents.runner_args", "holds a Slack token"},
		{"a secret in a list", "project", "merge.required_checks", `["ci", "` + fakeToken + `"]`, "merge.required_checks", "move the value to"},
		{"a secret under an odd key", "global", "agents.x unknown config key", `"` + fakeToken + `"`, "agents.x unknown config key", "a Slack token"},
	} {
		t.Run(one.name, func(t *testing.T) {
			f := setup(t, `{"agents": {"model": "sonnet"}}`, `{"base_branch": "main"}`)
			global, project := load(t, f.global), load(t, f.project())
			_, err := f.save(one.file, set(one.key, one.value))
			refused := wantRefused(t, err, 422, "invalid", one.message)
			named := ""
			for _, entry := range refused.Errors {
				if strings.Contains(entry.Message, one.message) {
					named = textOf(entry.Key)
				}
				if strings.Contains(entry.Message, fakeToken) || strings.Contains(entry.Message, "banana") {
					t.Errorf("the message holds the value: %s", entry.Message)
				}
			}
			if named != one.named {
				t.Errorf("the error names %q, want %q", named, one.named)
			}
			wantText(t, load(t, f.global), global)
			wantText(t, load(t, f.project()), project)
		})
	}
}

func TestEnvironmentAndCallerChecks(t *testing.T) {
	f := setup(t, `{"agents": {"profiles": {"p": {"runner": "pi"}}}}`, "{}")
	f.env["TALOS_PROFILE"] = "gone"
	_, err := f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "origin=env")
	f.env["TALOS_PROFILE"] = ""
	f.env["MAX_FIX_ATTEMPTS"] = "many"
	_, err = f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "MAX_FIX_ATTEMPTS must be")

	f = setup(t, `{"agents": {"profile": "p", "profiles": {"p": {"runner": "pi"}}}}`, "{}", func(f *fixture) {
		f.options.RunnerAvailable = func(string) bool { return false }
	})
	_, err = f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "p:runner-pi-not-on-path")

	f = setup(t, `{"notifications": {"slack": {"webhook": "`+literal+`"}}}`, "{}", func(f *fixture) {
		f.options.LoaderCheck = func(_ context.Context, files LoaderFiles) ([]string, error) {
			if !strings.Contains(string(files.Global), `"model": "m"`) || files.ProjectPath != f.project() {
				return nil, errors.New("not the drafts")
			}
			return []string{"pipeline-config: agents.model must be better -- got: '" + literal + "'"}, nil
		}
	})
	_, err = f.save("global", set("agents.model", `"m"`))
	refused := wantRefused(t, err, 422, "invalid", "agents.model must be better")
	if strings.Contains(refused.Error(), literal) || textOf(refused.Errors[0].Key) != "agents.model" {
		t.Errorf("the caller's line went out as %+v", refused.Errors[0])
	}

	f = setup(t, "{}", "{}", func(f *fixture) {
		f.options.LoaderCheck = func(context.Context, LoaderFiles) ([]string, error) { return nil, errors.New("crashed") }
	})
	_, err = f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "did not finish")
	wantText(t, load(t, f.global), "{}")
}

func TestSchemaTypesWarnOrRefuse(t *testing.T) {
	f := setup(t, `{"agents": {"model": 4}}`, "")
	out := f.mustSave("global", set("merge.auto", `"yes"`))
	if len(out.Warnings) != 1 || out.Warnings[0].Kind != "schema" || textOf(out.Warnings[0].Key) != "merge.auto" {
		t.Errorf("warnings %+v", out.Warnings)
	}
	f = setup(t, `{"agents": {"model": 4}}`, "", func(f *fixture) { f.options.StrictSchema = true })
	_, err := f.save("global", set("merge.auto", `"yes"`))
	wantRefused(t, err, 422, "invalid", "merge.auto: the schema expects boolean, got string")
	f.mustSave("global", set("merge.auto", "true")) // the old mistake blocks nothing
}

func TestAmbiguousCredentialsSurviveUnrelatedEdits(t *testing.T) {
	const original=`{"agents":{"model":"old","profiles":{"dev":{"base_url":"https://user:8080/p'w@host/v1","runner_args":"--header 'Authorization: Bearer private-literal'"}}}}`
	f:=setup(t,original,`{}`)
	raw,err:=f.store.Raw("")
	if err!=nil||!raw.Masked||strings.Contains(raw.Text,"private-literal")||strings.Contains(raw.Text,"8080"){t.Fatal("credential appeared in raw JSON",err)}
	f.mustSave("global",replace(strings.Replace(raw.Text,`"old"`,`"new"`,1)))
	wantText(t,load(t,f.global),strings.Replace(original,`"old"`,`"new"`,1)+"\n")
}

func TestSecretsStayInTheFile(t *testing.T) {
	text := `{"notifications": {"slack": {"webhook": "` + literal + `"}, "discord": {"webhook": "env:DISCORD_HOOK"}},
 "agents": {"model": "sonnet", "profiles": {"p": {"base_url": "http://user:` + literal + ` x@host:8080/v1"}}},
 "tool_password": 116911691169, "projects": {"acme/other.io": {"notifications": {"teams": {"webhook": ["` + literal + `"]}}}}}`
	f := setup(t, text, `{"notifications": {"teams": {"webhook": "`+literal+`"}}}`)
	hides := func(what string, value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{literal, "116911691169"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds a secret: %s", what, data)
			}
		}
		return string(data)
	}
	raw, err := f.store.Raw("")
	if err != nil {
		t.Fatal(err)
	}
	hides("the raw text", raw)
	if !raw.Masked || !strings.Contains(raw.Text, "env:DISCORD_HOOK") || strings.Count(raw.Text, Masked) != 4 {
		t.Errorf("the raw text is %s", raw.Text)
	}
	view, err := f.store.View(context.Background(), "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	hides("the view", view)

	// The text goes back with its masks: only what was typed changes.
	f.mustSave("global", replace(strings.Replace(raw.Text, "sonnet", "opus", 1)))
	wantText(t, load(t, f.global), strings.Replace(text, "sonnet", "opus", 1)+"\n")

	check, err := f.store.Check(context.Background(), SaveRequest{Files: []FileDraft{
		f.draft("global", Change{Op: "clear", Key: "notifications.slack.webhook"}, set("agents.effort", `"low"`))}})
	if err != nil {
		t.Fatal(err)
	}
	if got := hides("the check", check.Files[0].Diff); !strings.Contains(got, `"key":"notifications.slack.webhook"`) {
		t.Errorf("the diff is %s", got)
	}
	hides("the check", check)

	before := load(t, f.global)
	for _, one := range []struct {
		change Change
		says   string
	}{
		{set("notifications.slack.webhook", `"typed-1169"`), "is a secret"},
		{set("notifications.slack.webhook", `"<masked>"`), "is a secret"},
		{set("notifications.discord.webhook", `"env:typed-1169"`), "is a secret"},
		{set("notifications.slack", `{"webhook": "typed-1169"}`), "is a secret"},
		{set("notifications.buzz.bot_key.x", `"typed-1169"`), "notifications.buzz.bot_key is a secret"},
		{set("projects.acme/widget.notifications.slack.webhook", `"typed-1169"`), "is a secret"},
		{replace(`{"notifications": {"slack": {"webhook": "typed-1169"}}}`), "is a secret"},
		{replace(`{"agents": {"model": "<masked>"}}`), "stands for a hidden value"},
		{Change{Op: "rename", Key: "notifications.slack.webhook", To: "agents.note"}, "holds a value that is not shown"},
		{set("agents.profiles.q.base_url", `"http://user:typed-1169@host"`), "must not carry a user name or password"},
		{set("agents.profiles.q.base_url", `"http://user:typed-1169@[::1"`), "must be a valid URL"},
		{set("agents.profiles.q.base_url", `"typed-1169"`), "must be an http(s) URL"},
	} {
		_, err := f.save("global", one.change)
		wantRefused(t, err, 422, "invalid", one.says)
		if strings.Contains(err.Error(), "typed-1169") {
			t.Errorf("the refusal holds the value: %v", err)
		}
	}
	wantText(t, load(t, f.global), before)
	f.mustSave("global", set("notifications.slack.webhook", `"env:SLACK_HOOK"`))

	// A list is filled back only while it is as it was shown.
	list := `{"notes_token": ["` + literal + `-1", "` + literal + `-2"], "a": 1}`
	if got := f.store.schema.unmask(`{"notes_token": ["<masked>", "<masked>"], "a": 2}`, list); got != strings.Replace(list, `"a": 1`, `"a": 2`, 1) {
		t.Errorf("got %s", got)
	}
	if got := f.store.schema.unmask(`{"notes_token": ["<masked>"]}`, list); got != `{"notes_token": ["<masked>"]}` {
		t.Errorf("one item of a changed list was filled: %s", got)
	}

	// A file that does not parse cannot be masked, so none of it is shown.
	put(t, f.global, `{"notifications": {"slack": {"webhook": "`+literal+`"}`, 0o600)
	if raw, err = f.store.Raw(""); err != nil || !raw.Withheld || raw.Text != "" || raw.Problem == "" {
		t.Errorf("a broken file is shown as %+v (%v)", raw, err)
	}
	hides("a broken file", raw)
	_, err = f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "fix it by hand first")
	f.mustSave("global", replace(`{"agents": {}}`)) // the raw editor repairs it
}

func TestConflicts(t *testing.T) {
	f := setup(t, `{"agents": {}}`, "{}")
	stale := f.draft("global", set("agents.model", `"m"`))
	put(t, f.global, `{"agents": {"model": "theirs"}}`, 0o600)
	_, err := f.store.Save(context.Background(), SaveRequest{Files: []FileDraft{stale}})
	wantRefused(t, err, 409, "changed-on-disk", "reload")
	stale.SHA256 = ""
	_, err = f.store.Save(context.Background(), SaveRequest{Files: []FileDraft{stale}})
	wantRefused(t, err, 409, "changed-on-disk", "reload")
	stale = f.draft("global", set("agents.model", `"m"`))
	stale.Path = f.project()
	_, err = f.store.Save(context.Background(), SaveRequest{Files: []FileDraft{stale}})
	wantRefused(t, err, 409, "other-file", "not the file this page showed")
	wantText(t, load(t, f.global), `{"agents": {"model": "theirs"}}`)

	// The file changes while the draft is being checked.
	f = setup(t, `{"agents": {}}`, "{}", func(f *fixture) {
		f.options.LoaderCheck = func(context.Context, LoaderFiles) ([]string, error) {
			put(f.t, f.global, `{"agents": {"model": "theirs"}}`, 0o600)
			return nil, nil
		}
	})
	_, err = f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 409, "changed-on-disk", "reload")
	wantText(t, load(t, f.global), `{"agents": {"model": "theirs"}}`)

	// So does the project's file.
	f = setup(t, `{}`, "{}", func(f *fixture) {
		f.options.Project = nil
		f.options.LoaderCheck = func(context.Context, LoaderFiles) ([]string, error) {
			f.register(fmt.Sprintf(`{"acme/widget": {"root": %q, "config": %q}}`, f.repo, filepath.Join(f.home, "x.pipeline.json")))
			return nil, nil
		}
	})
	_, err = f.store.Save(context.Background(), SaveRequest{Project: "acme/widget",
		Files: []FileDraft{f.draft("project", set("base_branch", `"x"`))}})
	wantRefused(t, err, 409, "other-file", "reload")
	wantText(t, load(t, f.project()), "{}")
}

func TestLiveRunHoldsTheSave(t *testing.T) {
	f := setup(t, "{}", "{}")
	change := set("agents.effort", `"low"`)
	lane := f.lane(f.repo, 42, os.Getpid(), 0)
	for _, file := range []string{"global", "project"} {
		_, err := f.save(file, change)
		wantRefused(t, err, 409, "run-going", "run going: acme/widget issue #42")
	}
	f.lane(f.repo, 42, os.Getpid(), 7*time.Hour)
	f.mustSave("project", change) // a record older than six hours is no run
	f.lane(f.repo, 42, 1<<31-1, 0)
	f.mustSave("project", Change{Op: "clear", Key: "agents.effort"}) // nor is a dead process
	put(t, lane, "{", 0o600)
	_, err := f.save("project", change)
	wantRefused(t, err, 409, "run-unknown", "is unreadable")
	if err := os.Remove(lane); err != nil {
		t.Fatal(err)
	}

	f.lane(f.other, 7, os.Getpid(), 0)
	f.mustSave("project", change) // a run elsewhere does not hold a project
	_, err = f.save("global", change)
	wantRefused(t, err, 409, "run-going", "run going: acme/other.io issue #7")

	f.register(`{"acme/odd": {"root": 7}}`)
	_, err = f.save("global", change)
	wantRefused(t, err, 409, "run-unknown", "not a record Talos writes")
	f.register(`{not json`)
	_, err = f.save("global", change)
	wantRefused(t, err, 409, "run-unknown", "index.json")
	put(t, filepath.Join(f.home, "broken", ".git"), "gitdir: /nonexistent/talos\n", 0o644)
	f.register(fmt.Sprintf(`{"acme/broken": {"root": %q}}`, filepath.Join(f.home, "broken")))
	_, err = f.save("global", change)
	wantRefused(t, err, 409, "run-unknown", "acme/broken")
	f.register(fmt.Sprintf(`{"acme/gone": {"root": %q}, "acme/old": {}}`, filepath.Join(f.home, "gone")))
	f.mustSave("global", change)
}

func TestOnlyRegisteredFilesAreReached(t *testing.T) {
	f := setup(t, "{}", "{}")
	ctx := context.Background()
	for _, slug := range []string{"acme/none", "../widget", f.other} {
		_, err := f.store.Save(ctx, SaveRequest{Project: slug, Files: []FileDraft{}})
		wantRefused(t, err, 409, "unknown-project", "not in the list")
	}
	otherFile := filepath.Join(f.other, configName)
	request := SaveRequest{Project: "acme/other.io", Files: []FileDraft{{File: "project", Path: otherFile,
		Changes: []Change{set("base_branch", `"x"`)}}}}

	index := filepath.Join(f.home, "maps", "index.json")
	if err := os.Chmod(index, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.Save(ctx, request)
	wantRefused(t, err, 409, "unknown-project", "")
	if err := os.Chmod(index, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Save(ctx, request); err != nil {
		t.Fatal(err)
	}
	f.register(fmt.Sprintf(`{"a/b": {"root": %q}, "a/b": {"root": %q}}`, f.repo, f.other))
	if _, problem := f.store.registry(); problem == "" {
		t.Error("a registry that repeats a key was read")
	}
	f.register(fmt.Sprintf(`{"acme/other.io": {"root": %q, "config": "relative.json"}}`, f.other))
	if got := f.store.resolve("acme/other.io"); got != nil {
		t.Errorf("a relative config path was taken: %+v", got)
	}

	// A file can be linked only when it is in the list.
	f.register(fmt.Sprintf(`{"acme/other.io": {"root": %q}}`, f.other))
	lane := filepath.Join(f.home, "lane.pipeline.json")
	put(t, lane, "{}", 0o600)
	wantRefused(t, f.store.Link("acme/other.io", f.project()), 422, "invalid", "not one of the files listed")
	if err := f.store.Link("acme/other.io", lane); err != nil {
		t.Fatal(err)
	}
	if got := f.store.resolve("acme/other.io"); got == nil || got.Path != lane {
		t.Errorf("the linked project is %+v", got)
	}
}

func TestSymlinks(t *testing.T) {
	link := func(f *fixture, target string) {
		put(f.t, target, "{}", 0o600)
		os.Remove(f.global)
		if err := os.Symlink(target, f.global); err != nil {
			f.t.Fatal(err)
		}
	}
	f := setup(t, "{}", "{}")
	target := filepath.Join(f.home, "dotfiles", "talos.json")
	link(f, target)
	_, err := f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "a symbolic link")
	wantText(t, load(t, target), "{}")

	f = setup(t, "{}", "{}", func(f *fixture) { f.options.FollowSymlinks = true })
	target = filepath.Join(f.home, "dotfiles", "talos.json")
	link(f, target)
	f.mustSave("global", set("agents.model", `"m"`))
	if info, err := os.Lstat(f.global); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone (%v)", err)
	}
	if !strings.Contains(load(t, target), `"m"`) {
		t.Errorf("the target holds %s", load(t, target))
	}
	outside := filepath.Join(f.home, "outside.json")
	put(t, outside, "{}", 0o600)
	os.Remove(f.project())
	if err := os.Symlink(outside, f.project()); err != nil {
		t.Fatal(err)
	}
	_, err = f.store.Save(context.Background(), SaveRequest{Files: []FileDraft{f.draft("project", set("base_branch", `"x"`))}})
	wantRefused(t, err, 422, "invalid", "leaves the checkout")
}

func TestAWritableUserFileIsNotTrusted(t *testing.T) {
	f := setup(t, "{}", "{}")
	if err := os.Chmod(f.global, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := f.save("global", set("agents.model", `"m"`))
	wantRefused(t, err, 422, "invalid", "mode is 0666: group- or world-writable")
}

func TestProfiles(t *testing.T) {
	f := setup(t, `{"agents": {"profile": "p1", "profiles": {"p1": {"model": "opus"}}}}`, "{}")
	_, err := f.save("global", Change{Op: "delete_profile", Name: "p1"})
	wantRefused(t, err, 409, "active-profile", "cannot delete the active profile p1")
	_, err = f.save("global", Change{Op: "new_profile", Name: "p1"})
	wantRefused(t, err, 422, "invalid", "already exists")
	f.mustSave("global", Change{Op: "new_profile", Name: "p2"}, set("agents.profile", `"p2"`), Change{Op: "delete_profile", Name: "p1"})
	wantText(t, load(t, f.global), "{\n  \"agents\": {\n    \"profile\": \"p2\",\n    \"profiles\": {\n      \"p2\": {}\n    }\n  }\n}\n")

	// A copy finds its source in the other file, and lands under the section.
	f.mustSave("project", set("agents.profiles.p3.model", `"haiku"`))
	f.mustSave("global", Change{Op: "duplicate_profile", From: "p3", Name: "p4", Prefix: "projects.acme/widget"})
	if err := f.store.SwitchProfile(context.Background(), "acme/widget", "p4"); err != nil {
		t.Fatal(err)
	}
	data, err := parseBytes([]byte(load(t, f.global)))
	if err != nil {
		t.Fatal(err)
	}
	section := dumps(dig(data, []string{"projects", "acme/widget", "agents"}))
	wantText(t, section, `{"profiles": {"p4": {"model": "haiku"}}, "profile": "p4"}`)
	wantRefused(t, f.store.SwitchProfile(context.Background(), "acme/widget", "no such"), 422, "invalid", "a profile name is")
	wantRefused(t, f.store.SwitchProfile(context.Background(), "acme/widget", "gone"), 422, "invalid", "reason=profile-unknown")
}

func TestScopes(t *testing.T) {
	f := setup(t, "{}", "{}")
	for _, one := range []struct {
		scope Scope
		key   string
		want  string // the key to write, or empty when the scope may not hold it
	}{
		{ScopeProject, "merge.required_checks", "merge.required_checks"},
		{ScopeProject, "dashboard.port", ""},
		{ScopeMe, "agents.model", "projects.acme/other%2Eio.agents.model"},
		{ScopeMe, "merge.required_checks", ""},
		{ScopeMe, "dashboard.port", ""},
		{ScopeAll, "dashboard.port", "dashboard.port"},
		{ScopeAll, "base_branch", ""},
	} {
		got, err := f.store.Locate(one.scope, "acme/other.io", one.key)
		if one.want == "" && err == nil {
			t.Errorf("%s may not hold %s", one.scope, one.key)
		}
		if one.want != "" && (err != nil || got.Key != one.want) {
			t.Errorf("%s %s: got %q (%v)", one.scope, one.key, got.Key, err)
		}
	}
	// A slug with a dot is one segment, and a section is checked like a file.
	key := "projects.acme/other%2Eio."
	f.mustSave("global", set(key+"agents.model", `"m"`))
	if !strings.Contains(load(t, f.global), `"acme/other.io": {`) {
		t.Errorf("got %s", load(t, f.global))
	}
	_, err := f.save("global", set(key+"base_branch", `"x"`))
	wantRefused(t, err, 422, "invalid", "ignoring repo-only key 'base_branch'")
	_, err = f.save("global", set("projects.acme/widget.agents.effort", `"banana"`))
	wantRefused(t, err, 422, "invalid", "agents.effort must be one of")
}

func TestSeveralProjectsAreSavedWholeOrNotAtAll(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}, "verify": {"qa_mode": "local"}}`, `{"base_branch": "main"}`)
	otherFile := filepath.Join(f.other, configName)
	shared := f.draft("global", Change{Op: "clear", Key: "verify.qa_mode"})
	requests := func() []SaveRequest {
		return []SaveRequest{
			{Project: "acme/widget", Files: []FileDraft{shared, f.draft("project", set("base_branch", `"trunk"`))}},
			{Project: "acme/other.io", Files: []FileDraft{shared, {File: "project", Path: otherFile,
				Changes: []Change{set("verify.qa_mode", `"local"`)}}}},
		}
	}
	put(t, otherFile, `{"base_branch": "theirs"}`, 0o644)
	global, project := load(t, f.global), load(t, f.project())
	_, err := f.store.Save(context.Background(), requests()...)
	wantRefused(t, err, 409, "changed-on-disk", otherFile)
	wantText(t, load(t, f.global), global)
	wantText(t, load(t, f.project()), project)
	if err := os.Remove(otherFile); err != nil {
		t.Fatal(err)
	}
	out, err := f.store.Save(context.Background(), requests()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Saved) != 3 {
		t.Errorf("each file is written once: %+v", out.Saved)
	}
	if strings.Contains(load(t, f.global), "qa_mode") || !strings.Contains(load(t, otherFile), "qa_mode") {
		t.Error("the key did not move")
	}
}

func TestCheckListsProblemsAtTheirLines(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}}`, `{"base_branch": "main"}`)
	check := func(file string, changes ...Change) *CheckResult {
		t.Helper()
		out, err := f.store.Check(context.Background(), SaveRequest{Files: []FileDraft{f.draft(file, changes...)}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	states := func(out *CheckResult) string {
		var all []string
		for _, one := range out.Checks {
			all = append(all, one.Name+"="+one.State)
		}
		return strings.Join(all, " ")
	}
	line := func(p Problem) int {
		if p.Line == nil {
			return 0
		}
		return *p.Line
	}

	out := check("global", replace("{\n  \"agents\": {\"model\": \"m\"},\n\n  \"verify\": {\n    \"qa_mode\": \"local\"\n  }\n}\n"))
	if len(out.Problems) != 1 {
		t.Fatalf("problems %+v", out.Problems)
	}
	one := out.Problems[0]
	if one.Severity != "error" || one.Kind != "repo-only" || textOf(one.File) != "global" || textOf(one.Key) != "verify.qa_mode" || line(one) != 5 {
		t.Errorf("got %+v at line %d", one, line(one))
	}

	typo := "{\n  \"agents\": {\n    \"roles\": {\n      \"qa\": {\n        \"stage_timout_s\": 900\n      }\n    }\n  }\n}\n"
	out = check("global", replace(typo))
	if len(out.Problems) != 1 || out.Problems[0].Severity != "warning" || line(out.Problems[0]) != 5 ||
		textOf(out.Problems[0].Suggestion) != "agents.roles.qa.stage_timeout_s" {
		t.Errorf("problems %+v", out.Problems)
	}
	wantText(t, states(out), "json=ok secret=ok profile=ok repo-only=ok unknown=warning")
	out = check("global", replace(typo), Change{Op: "rename", Key: "agents.roles.qa.stage_timout_s", To: "agents.roles.qa.stage_timeout_s"})
	if len(out.Problems) != 0 {
		t.Errorf("the renamed draft has problems: %+v", out.Problems)
	}

	out = check("global", replace("{\n  \"agents\": {\n    \"model\": \"m\"\n    \"effort\": \"low\"\n  }\n}\n"))
	if len(out.Problems) != 1 || line(out.Problems[0]) != 4 || out.Problems[0].Kind != "json" {
		t.Errorf("problems %+v", out.Problems)
	}
	wantText(t, states(out), "json=failed secret=not checked profile=not checked repo-only=not checked unknown=not checked")
	out = check("global", replace(`{"agents": {"profile": "nope", "modle": "x"}}`))
	wantText(t, states(out), "json=ok secret=not checked profile=failed repo-only=not checked unknown=not checked")
	wantText(t, load(t, f.global), `{"agents": {"model": "sonnet"}}`)
}

func TestMoveToAProject(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}, "verify": {"qa_mode": "local"}}`, "")
	request := SaveRequest{Project: "acme/other.io", Files: []FileDraft{f.draft("global")}}
	out, err := f.store.Move(request, "verify.qa_mode")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Files[0].Text, "qa_mode") || !strings.Contains(out.Files[1].Text, `"qa_mode": "local"`) {
		t.Errorf("the drafts are %+v", out.Files)
	}
	if _, err := os.Stat(filepath.Join(f.other, configName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a move wrote the project's file (%v)", err)
	}
	body, err := json.Marshal(map[string]any{"project": out.Project, "files": out.Files})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.saveBody(context.Background(), body); err != nil {
		t.Fatalf("the moved drafts do not save: %v", err)
	}
	if !strings.Contains(load(t, filepath.Join(f.other, configName)), "qa_mode") || strings.Contains(load(t, f.global), "qa_mode") {
		t.Error("the key did not move")
	}
	request.Files[0] = f.draft("global")
	_, err = f.store.Move(request, "verify.qa_mode")
	wantRefused(t, err, 422, "invalid", "does not set it")
	f.mustSave("global", set("agents.runner", `"pi"`))
	put(t, filepath.Join(f.other, configName), `{"agents": {"runner": "claude"}}`, 0o644)
	request.Files[0] = f.draft("global")
	_, err = f.store.Move(request, "agents.runner")
	wantRefused(t, err, 422, "invalid", "acme/other.io already sets agents.runner")
}

func TestFindProjectCountsAWorktreeAsItsCheckout(t *testing.T) {
	f := setup(t, "{}", "{}")
	tree := filepath.Join(f.home, "tree")
	private := filepath.Join(f.repo, ".git", "worktrees", "tree")
	put(t, filepath.Join(tree, ".git"), "gitdir: "+private+"\n", 0o644)
	put(t, filepath.Join(private, "HEAD"), "ref: refs/heads/x\n", 0o644)
	put(t, filepath.Join(private, "commondir"), "../..\n", 0o644)
	inner := filepath.Join(tree, "deep", "er")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := FindProject(f.global, inner, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Slug != "acme/widget" || got.Root != tree || got.Path != filepath.Join(tree, configName) || got.Pointed {
		t.Errorf("got %+v", got)
	}
	f.lane(f.repo, 5, os.Getpid(), 0) // every worktree shares the repository's lanes
	if run, err := f.store.liveRun("acme/widget", tree); err != nil || run == nil || run.Issue != "5" {
		t.Errorf("the worktree's run is %+v (%v)", run, err)
	}
	f.register("{}")
	if _, err := FindProject(f.global, inner, "", ""); err == nil {
		t.Error("a checkout with no name was taken")
	}
	if got, err := FindProject(f.global, inner, "me/tree", filepath.Join(f.home, "x.json")); err != nil || got.Slug != "me/tree" || !got.Pointed {
		t.Errorf("got %+v (%v)", got, err)
	}
}

func TestViewShowsEachLayer(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet", "roles": {"qa": {"model": "opus"}}},
 "projects": {"acme/widget": {"agents": {"model": "mine"}}}}`, `{"agents": {"model": "ours"}}`, func(f *fixture) {
		f.options.Effective = func(_ context.Context, project *Project) (Lookup, error) {
			return func(key string) (any, bool) {
				if key == "notifications.slack.webhook" {
					return literal, true
				}
				return project.Slug, key == "agents.model"
			}, nil
		}
	})
	view, err := f.store.View(context.Background(), "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, key := range view.Keys {
		data, err := json.Marshal([]any{key.Global, key.Me, key.Project, key.Effective})
		if err != nil {
			t.Fatal(err)
		}
		seen[key.Key] = string(data)
	}
	wantText(t, seen["agents.model"], `["sonnet","mine","ours","acme/widget"]`)
	wantText(t, seen["agents.roles.qa.model"], `["opus",null,null,null]`)
	if strings.Contains(seen["notifications.slack.webhook"], literal) {
		t.Error("a value in effect shows a secret")
	}
	if _, ok := seen["dashboard.port"]; ok {
		t.Error("a user-only key is on a project's view")
	}
	if len(view.Files) != 2 || view.Files["project"].SHA256 != digest([]byte(load(t, f.project()))) {
		t.Errorf("files %+v", view.Files)
	}
}

// ── the handler ──────────────────────────────────────────────────────────────

const testOrigin = "http://127.0.0.1:7410"

type sending struct {
	method, path, body string
	change             func(r *http.Request)
}

func send(h http.Handler, one sending) *httptest.ResponseRecorder {
	r := httptest.NewRequest(one.method, testOrigin+one.path, strings.NewReader(one.body))
	r.RemoteAddr = "127.0.0.1:50000"
	if one.method == http.MethodPost {
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(CSRFHeader, "session-token")
	}
	if one.change != nil {
		one.change(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func testHandler(t *testing.T, f *fixture, change func(*HandlerOptions)) *Handler {
	t.Helper()
	options := HandlerOptions{Authorized: func(r *http.Request) bool { return r.Header.Get("X-Test-User") != "nobody" },
		Origins: []string{testOrigin}, CSRFToken: func(*http.Request) string { return "session-token" }, AllowWrites: true}
	if change != nil {
		change(&options)
	}
	h, err := NewHandler(f.store, options)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHandlerRefusesBeforeItReads(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}}`, "{}")
	h := testHandler(t, f, nil)
	data, err := json.Marshal(SaveRequest{Files: []FileDraft{f.draft("global", set("agents.model", `"opus"`))}})
	if err != nil {
		t.Fatal(err)
	}
	body, before := string(data), load(t, f.global)
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	for name, one := range map[string]struct {
		sending
		want int
	}{
		"no user":           {sending{"POST", "/save", body, header("X-Test-User", "nobody")}, 403},
		"a user, no page":   {sending{"GET", "/global", "", header("X-Test-User", "nobody")}, 403},
		"a foreign host":    {sending{"GET", "/global", "", func(r *http.Request) { r.Host = "evil.example:7410" }}, 403},
		"localhost":         {sending{"GET", "/global", "", func(r *http.Request) { r.Host = "localhost:7410" }}, 403},
		"another machine":   {sending{"GET", "/global", "", func(r *http.Request) { r.RemoteAddr = "192.0.2.1:9" }}, 403},
		"no origin":         {sending{"POST", "/save", body, func(r *http.Request) { r.Header.Del("Origin") }}, 403},
		"a foreign origin":  {sending{"POST", "/save", body, header("Origin", "http://evil.example")}, 403},
		"another port":      {sending{"POST", "/save", body, header("Origin", "http://127.0.0.1:1")}, 403},
		"two origins":       {sending{"POST", "/save", body, func(r *http.Request) { r.Header.Add("Origin", testOrigin) }}, 403},
		"a cross-site post": {sending{"POST", "/save", body, header("Sec-Fetch-Site", "cross-site")}, 403},
		"no token":          {sending{"POST", "/save", body, func(r *http.Request) { r.Header.Del(CSRFHeader) }}, 403},
		"a wrong token":     {sending{"POST", "/save", body, header(CSRFHeader, "session-tokem")}, 403},
		"a form":            {sending{"POST", "/save", body, header("Content-Type", "text/plain")}, 415},
		"a query":           {sending{"POST", "/save?x=1", body, nil}, 404},
		"a get of a post":   {sending{"GET", "/save", "", nil}, 405},
		"a put":             {sending{"PUT", "/global", body, nil}, 405},
		"no such page":      {sending{"GET", "/add", "", nil}, 404},
		"a large body":      {sending{"POST", "/save", strings.Repeat(" ", maxBody+1), nil}, 413},
		"a body of no size": {sending{"POST", "/save", strings.Repeat(" ", maxBody+1), func(r *http.Request) { r.ContentLength = -1 }}, 413},
		"no request":        {sending{"POST", "/save", "[]", nil}, 400},
	} {
		if w := send(h, one.sending); w.Code != one.want {
			t.Errorf("%s: got %d %s, want %d", name, w.Code, w.Body, one.want)
		}
	}
	wantText(t, load(t, f.global), before)

	w := send(h, sending{"POST", "/save", body, nil})
	var out SaveResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || !out.OK || len(out.Saved) != 1 {
		t.Fatalf("the good request: %d %s (%v)", w.Code, w.Body, err)
	}
	w = send(h, sending{"POST", "/save", body, nil})
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"reason":"changed-on-disk"`) {
		t.Errorf("the same draft again: %d %s", w.Code, w.Body)
	}
}

func TestHandlerIsReadOnlyByDefault(t *testing.T) {
	f := setup(t, `{"notifications": {"slack": {"webhook": "`+literal+`"}}}`, "{}")
	h := testHandler(t, f, func(o *HandlerOptions) { o.AllowWrites, o.BasePath = false, "/settings" })
	data, err := json.Marshal(SaveRequest{Files: []FileDraft{f.draft("global", set("agents.model", `"opus"`))}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/save", "/link", "/profile"} {
		if w := send(h, sending{"POST", "/settings" + path, string(data), nil}); w.Code != 403 || !strings.Contains(w.Body.String(), "read-only") {
			t.Errorf("%s: got %d %s", path, w.Code, w.Body)
		}
	}
	if w := send(h, sending{"POST", "/settings/json/check", string(data), nil}); w.Code != 200 || strings.Contains(w.Body.String(), literal) {
		t.Errorf("the check: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/schema", "/global", "/project/acme/other.io", "/json?file=global", "/json?project=acme%2Fwidget",
		"/picker?q=ACME", "/unlinked"} {
		w := send(h, sending{"GET", "/settings" + path, "", nil})
		if w.Code != 200 || strings.Contains(w.Body.String(), literal) || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := send(h, sending{"GET", "/global", "", nil}); w.Code != 404 {
		t.Errorf("outside the base path: %d", w.Code)
	}

	for name, change := range map[string]func(*HandlerOptions){
		"no authentication": func(o *HandlerOptions) { o.Authorized = nil },
		"writes, no token":  func(o *HandlerOptions) { o.CSRFToken = nil },
		"no origin":         func(o *HandlerOptions) { o.Origins = nil },
		"a public origin":   func(o *HandlerOptions) { o.Origins = []string{"https://talos.example"} },
		"an origin's path":  func(o *HandlerOptions) { o.Origins = []string{testOrigin + "/"} },
	} {
		options := HandlerOptions{Authorized: func(*http.Request) bool { return true }, Origins: []string{testOrigin},
			CSRFToken: func(*http.Request) string { return "session-token" }, AllowWrites: true}
		change(&options)
		if _, err := NewHandler(f.store, options); err == nil {
			t.Errorf("%s: the handler was built", name)
		}
	}
}

func TestProfileForm(t *testing.T) {
	f := setup(t, `{"agents": {"profiles": {"p1": {}}}}`, "{}")
	h := testHandler(t, f, func(o *HandlerOptions) { o.BasePath = "/settings" })
	form := func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Del(CSRFHeader)
	}
	if w := send(h, sending{"POST", "/settings/profile", "project=acme%2Fwidget&profile=p1", form}); w.Code != 403 {
		t.Errorf("a form with no token: %d", w.Code)
	}
	w := send(h, sending{"POST", "/settings/profile", "project=acme%2Fwidget&profile=p1&csrf_token=session-token", form})
	if w.Code != 303 || w.Header().Get("Location") != "/settings/project/acme/widget" {
		t.Fatalf("got %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	f.lane(f.repo, 42, os.Getpid(), 0)
	w = send(h, sending{"POST", "/settings/profile", "project=acme%2Fwidget&profile=p1&csrf_token=session-token", form})
	if w.Code != 409 || w.Body.String() != "run going: acme/widget issue #42\n" {
		t.Errorf("under a run: %d %s", w.Code, w.Body)
	}
}
