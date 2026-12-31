package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/webui"
)

// test-review-findings-1183.sh AC4 and AC5: the raw editor's pending list masks
// a literal at or below a secret-typed key, before and after, a list there and
// a value that only starts like a reference; it keeps non-secret values, the
// (unset) and (removed) markers, and a reference as it is.
func TestRetiredJ_PendingListMasksSecrets(t *testing.T) {
	f := setup(t, "", "")
	parse := func(text string) *object {
		t.Helper()
		o, err := parseFile("x", []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	pending := func(before, after string) string {
		var lines []string
		for _, one := range f.store.diff(parse(before), parse(after)) {
			lines = append(lines, one.Key+"|"+one.Before+"|"+one.After)
		}
		return strings.Join(lines, "\n")
	}
	cases := []struct{ name, before, after, want string }{
		{"a literal being replaced", `{"notifications":{"slack":{"webhook":"literal-on-disk"}}}`, `{"notifications":{"slack":{"webhook":"env:X"}}}`,
			`notifications.slack.webhook|<masked>|"env:X"`},
		// The native editor hides the whole value at the secret-typed key, so a
		// leaf below it is listed, masked, under that key.
		{"a leaf below a secret-typed key", `{}`, `{"notifications":{"slack":{"webhook":{"url":"nested-literal-1183"}}}}`,
			`notifications.slack.webhook|(unset)|<masked>`},
		{"a list at a secret-typed key", `{"notifications":{"slack":{"webhook":["listed-literal-1183"]}}}`, `{}`,
			`notifications.slack.webhook|<masked>|(removed)`},
		{"a value that only starts like a reference", `{"notifications":{"slack":{"webhook":"env:A"}}}`, `{"notifications":{"slack":{"webhook":"env:A and-literal-1183"}}}`,
			`notifications.slack.webhook|"env:A"|<masked>`},
		{"a non-secret key", `{"base_branch":"main"}`, `{"base_branch":"release/v2"}`, `base_branch|"main"|"release/v2"`},
		{"the (unset) marker", `{}`, `{"notifications":{"slack_channel":"C123"}}`, `notifications.slack_channel|(unset)|"C123"`},
		{"the (removed) marker", `{"notifications":{"cmd":"say"}}`, `{}`, `notifications.cmd|"say"|(removed)`},
		{"(unset) on a secret-typed key", `{}`, `{"notifications":{"slack":{"webhook":"env:X"}}}`, `notifications.slack.webhook|(unset)|"env:X"`},
	}
	for _, key := range []string{"slack.webhook", "discord.webhook", "teams.webhook", "slack.bot_token", "discord.bot_token", "buzz.bot_key"} {
		group, leaf, _ := strings.Cut(key, ".")
		cases = append(cases, struct{ name, before, after, want string }{"notifications." + key,
			`{"notifications":{"` + group + `":{"` + leaf + `":"old-literal-1183"}}}`, `{"notifications":{"` + group + `":{"` + leaf + `":"new-literal-1183"}}}`,
			"notifications." + key + "|<masked>|<masked>"})
	}
	for _, c := range cases {
		if got := pending(c.before, c.after); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// jCard is one profile card of a rendered page, up to its footer.
func jCard(t *testing.T, page, profile string) string {
	t.Helper()
	// The active card carries another class as well.
	at := regexp.MustCompile(`<div class="pcard[^"]*" data-profile="` + regexp.QuoteMeta(profile) + `">`).FindStringIndex(page)
	if at == nil {
		t.Fatalf("no %s card in the page", profile)
	}
	card, _, _ := strings.Cut(page[at[1]:], `<div class="pfoot">`)
	return card
}

// test-settings-endpoint-userinfo.sh AC1, AC2 (#1251): a card's Endpoint is
// the host and optional port of the profile's URL only. A query or fragment
// ends the host, even with an @ in it; user info cut by }, ", a space or \
// fails closed to -; and the page holds no part of any user info. A URL with
// no user info, or one inside a runner_args --settings string, shows as is.
func TestRetiredJ_EndpointNeverShowsUserInfo(t *testing.T) {
	urls := map[string]string{
		"secret":     "http://user:key@host.example:8080/v1",
		"apos":       "http://apuser:zqxpart'wvkpart@host:8080/v1",
		"query":      "http://host:8080?x=a@qtail",
		"apikey":     "https://host:8080?api_key=QSECRET",
		"email":      "http://host:8080?email=a@b.com",
		"brace":      "http://bruser:brpart}brtail@host:8080/v1",
		"dquote":     `http://dquser:dqpart"dqtail@host:8080/v1`,
		"space":      "http://spuser:sppart sptail@host:8080/v1",
		"bslash":     `http://bsuser:bspart\bstail@host:8080/v1`,
		"brace_num":  "http://bnuser:17771}bntail@host:8080/v1",
		"dquote_num": `http://dnuser:17772"dntail@host:8080/v1`,
		"space_num":  "http://snuser:17773 sntail@host:8080/v1",
		"bslash_num": `http://xnuser:17774\xntail@host:8080/v1`,
		"user_space": "http://wsuser wstail:wspass@host:8080/v1",
		"plain":      "http://127.0.0.1:9000/v1",
	}
	profiles := map[string]any{"args": map[string]any{"runner": "claude",
		"runner_args": []string{"--settings", `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:9000"}}`}}}
	for name, url := range urls {
		profiles[name] = map[string]any{"runner": "claude", "base_url": url}
	}
	global, err := json.Marshal(map[string]any{"agents": map[string]any{"profile": "plain", "profiles": profiles}})
	if err != nil {
		t.Fatal(err)
	}
	page := setup(t, string(global), "").renderPage(PageOptions{Writable: true})
	endpoint := func(profile string) string {
		_, fact, _ := strings.Cut(jCard(t, page, profile), "<dt>Endpoint</dt><dd>")
		fact, _, _ = strings.Cut(fact, "</dd>")
		return fact
	}
	for profile, want := range map[string]string{
		"secret": "host.example:8080", "apos": "host:8080", "query": "host:8080", "apikey": "host:8080", "email": "host:8080",
		"brace": "-", "dquote": "-", "space": "-", "bslash": "-",
		"brace_num": "-", "dquote_num": "-", "space_num": "-", "bslash_num": "-", "user_space": "-",
		"plain": "127.0.0.1:9000", "args": "127.0.0.1:9000",
	} {
		if got := endpoint(profile); got != want {
			t.Errorf("%s (%s): Endpoint %q, want %q", profile, urls[profile], got, want)
		}
	}
	for _, part := range []string{"user:key", "key@", "apuser", "zqxpart", "wvkpart",
		"bruser", "brpart", "brtail", "dquser", "dqpart", "dqtail", "spuser", "sppart", "sptail", "bsuser", "bspart", "bstail",
		"bnuser", "17771", "bntail", "dnuser", "17772", "dntail", "snuser", "17773", "sntail", "xnuser", "17774", "xntail",
		"wsuser", "wstail", "wspass"} {
		if strings.Contains(page, part) {
			t.Errorf("the page holds %q, a part of some user info", part)
		}
	}
}

// test-settings-cards-inheritance.sh AC1-AC4 (#1288): every profile card
// answers for its own profile. With alpha active, the inactive beta card shows
// the model beta would run with (the global file's haiku, marked inherited),
// never alpha's sonnet; it shows its own runner; its unset endpoint reads none,
// marked inherited, not a dash; and a profile that sets no roles says it uses
// the base stage settings. The active alpha card keeps its own model.
func TestRetiredJ_InactiveProfileCardAnswersForItself(t *testing.T) {
	f := setup(t, `{"agents": {"model": "haiku", "effort": "low", "profiles": {`+
		`"alpha": {"runner": "claude", "mode": "native", "model": "sonnet", "roles": {"pm": {"model": "opus"}}},`+
		`"beta": {"runner": "pi", "mode": "adapter"}}}}`,
		`{"agents": {"profile": "alpha", "profiles": {"alpha": {"mode": "adapter"}}}}`)
	for _, opt := range []PageOptions{{Slug: "acme/widget", Writable: true}, {Writable: true}} {
		page := f.renderPage(opt)
		beta := jCard(t, page, "beta")
		_, model, _ := strings.Cut(beta, `<div class="pmodel">`)
		model, _, _ = strings.Cut(model, `</div>`)
		if !strings.Contains(model, "haiku") || !strings.Contains(model, "inherited") || strings.Contains(model, "sonnet") || strings.Contains(model, "alpha") {
			t.Errorf("%+v: the beta card's model reads %s, want haiku marked inherited", opt, model)
		}
		_, endpoint, _ := strings.Cut(beta, `<dt>Endpoint</dt>`)
		endpoint, _, _ = strings.Cut(endpoint, `</dd>`)
		if !strings.Contains(endpoint, "none") || !strings.Contains(endpoint, "inherited") || strings.Contains(endpoint, "<dd>-") {
			t.Errorf("%+v: the beta card's endpoint reads %s, want none marked inherited", opt, endpoint)
		}
		if _, runner, _ := strings.Cut(beta, `<dt>Runner</dt>`); !strings.HasPrefix(strings.TrimSpace(runner), "<dd>pi") {
			t.Errorf("%+v: the beta card does not show its own runner pi", opt)
		}
		if !strings.Contains(beta, "Uses the base stage settings") {
			t.Errorf("%+v: the beta card, which sets no roles, does not say it uses the base stage settings", opt)
		}
		if !strings.Contains(jCard(t, page, "alpha"), "sonnet") {
			t.Errorf("%+v: the alpha card lost its own model", opt)
		}
	}
}

// jRow returns the key-table row for key, from its <tr> to its </tr>.
func jRow(t *testing.T, page, key string) string {
	t.Helper()
	_, row, ok := strings.Cut(page, `<tr data-key="`+key+`">`)
	if !ok {
		t.Fatalf("the page has no key-table row for %s", key)
	}
	row, _, _ = strings.Cut(row, `</tr>`)
	return row
}

// jRole returns the Stages row of one role, from its <tr> to its </tr>.
func jRole(t *testing.T, page, role string) string {
	t.Helper()
	_, row, ok := strings.Cut(page, `<tr data-role="`+role+`">`)
	if !ok {
		t.Fatalf("the page has no Stages row for %s", role)
	}
	row, _, _ = strings.Cut(row, `</tr>`)
	return row
}

// jLoaderPage returns a renderer of opt that the config loader can bind to
// acme/widget. The loader asks git for the checkout's root and matches it in
// maps/index.json, the only way the user file's projects.<slug> layer applies
// (#1209); setup's .git is a stub git cannot read and renderPage leaves git
// off PATH, so the repo is made real here and PATH kept.
func jLoaderPage(t *testing.T, f *fixture, opt PageOptions) func() string {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(f.repo, ".git")); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("git", "init", "-q", f.repo)
	git.Env = []string{"HOME=" + f.home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	opt.Env = []string{"HOME=" + f.home, "TALOS_HOME=" + f.home, "PATH=" + os.Getenv("PATH"), "TALOS_PROFILE_RUNNER_OPTIONAL=1"}
	return func() string {
		t.Helper()
		page, err := f.store.Page(context.Background(), opt)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
}

// test-settings-read.sh, the review regressions (#1150): every in-effect value
// is the loader's. No profile anywhere shows agents.profile unset with no
// banner; an explicit empty list is a setting, shown with its layer; an unset
// verify.qa_mode is derived from merge.required_checks (ci with checks, local
// without); unset restamp keys fall back to agents.model/effort; an empty role
// model falls through to agents.model; and a profile named "unset" is not
// activated by an unset agents.profile.
func TestRetiredJ_PageInEffectValuesAreTheLoaders(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet", "effort": "low"}}`,
		`{"merge": {"required_checks": ["ci"]}, "issues": {"skip_labels": []}}`)
	render := jLoaderPage(t, f, PageOptions{Slug: "acme/widget", Writable: true})
	in := func(page, key, value, source string) {
		t.Helper()
		// The class says whose value it is (inherited, set, ...); the retired
		// check read only the value and its source column.
		want := regexp.MustCompile(`<span class="value [a-z]+">` + regexp.QuoteMeta(value) + `</span></td><td>` + regexp.QuoteMeta(source) + `</td>`)
		if row := jRow(t, page, key); !want.MatchString(row) {
			t.Errorf("%s reads %s, want %s from %s", key, row, value, source)
		}
	}
	page := render()
	if strings.Contains(page, `<p class="banner">`) {
		t.Error("a config with no profile shows a banner")
	}
	in(page, "agents.profile", "unset", "default")
	in(page, "issues.skip_labels", "(empty)", "project")
	in(page, "verify.qa_mode", "ci", "derived from merge.required_checks")
	in(page, "agents.restamp_model", "sonnet", "global via agents.model")
	in(page, "agents.restamp_effort", "low", "global via agents.effort")

	put(t, f.project(), `{"agents": {"roles": {"pm": {"model": ""}}}, "verify": {"qa_mode": "ci"}}`, 0o644)
	page = render()
	if got := jModel(t, page, "pm"); got != "sonnet" {
		t.Errorf("an empty pm model runs %q, want agents.model's sonnet", got)
	}
	in(page, "verify.qa_mode", "local", "derived from merge.required_checks")

	put(t, f.global, `{"agents": {"profiles": {"unset": {"runner": "claude", "model": "from-unset"}}}}`, 0o600)
	put(t, f.project(), `{}`, 0o644)
	if got := jModel(t, render(), "pm"); got != "session default" {
		t.Error("a profile named unset was activated by an unset agents.profile")
	}
}

// test-settings-read.sh AC3-AC5 (#1150): the global page lists the whole
// schema table, every Advanced section with its key count, every non-wildcard
// any-scope key and no repo-scope key; its Agents table has the ten roles in
// order, with each model cell's source naming the layer (a profile layer reads
// "global (profile p1)"); and the agent page shows one value per layer, the
// value in effect outlined on the layer the loader takes it from.
func TestRetiredJ_GlobalPageAndAgentPageShowEveryLayer(t *testing.T) {
	f := setup(t, `{"agents": {"profile": "p1", "model": "sonnet", "roles": {"security": {"model": "g-sec"}},
 "profiles": {"p1": {"runner": "claude", "roles": {"pm": {"model": "opus"}, "security": {"model": "p1-sec"}}}, "p2": {"runner": "claude"}}},
 "limits": {"max_fix_attempts": 5}}`, `{"agents": {"roles": {"security": {"model": "proj-sec"}}}, "merge": {"required_checks": ["ci"]}}`)
	page := f.renderPage(PageOptions{Writable: true})

	counts := map[string]int{}
	for _, row := range pageRows {
		if row.Type != "map" {
			counts[strings.SplitN(row.Key, ".", 2)[0]]++
		}
	}
	got := map[string]int{}
	for _, m := range regexp.MustCompile(`<section[^>]* data-section="([^"]+)"[^>]* data-count="(\d+)"`).FindAllStringSubmatch(page, -1) {
		n := 0
		fmt.Sscan(m[2], &n)
		got[m[1]] = n
	}
	if len(got) == 0 || fmt.Sprint(got) != fmt.Sprint(counts) {
		t.Errorf("Advanced lists sections %v, want %v", got, counts)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`data-key="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		keys[m[1]] = true
	}
	var any, repo int
	for _, row := range pageRows {
		switch {
		case row.Scope == "any" && !strings.Contains(row.Key, "*"):
			any++
			if !keys[row.Key] {
				t.Errorf("the any-scope key %s is not on the global page", row.Key)
			}
		case row.Scope == "repo":
			repo++
			if keys[row.Key] {
				t.Errorf("the repo-scope key %s is on the global page", row.Key)
			}
		}
	}
	if any == 0 || repo == 0 {
		t.Fatalf("the table yielded %d any-scope and %d repo-scope keys", any, repo)
	}
	var roles []string
	for _, m := range regexp.MustCompile(`<tr data-role="([^"]+)">`).FindAllStringSubmatch(page, -1) {
		roles = append(roles, m[1])
	}
	if strings.Join(roles, " ") != "validator pm developer qa reviewer security adversarial docs planner designer" {
		t.Errorf("the Agents table's rows are %v", roles)
	}
	source := func(role string) string {
		_, cell, _ := strings.Cut(jRole(t, page, role), `data-col="model" data-source="`)
		cell, _, _ = strings.Cut(cell, `"`)
		return cell
	}
	if m, s := jModel(t, page, "pm"), source("pm"); m != "opus" || s != "global (profile p1)" {
		t.Errorf("the pm model cell is %s from %s, want opus from global (profile p1)", m, s)
	}
	if m, s := jModel(t, page, "qa"), source("qa"); m != "sonnet" || s != "global" {
		t.Errorf("the qa model cell is %s from %s, want sonnet from global", m, s)
	}

	render := jLoaderPage(t, f, PageOptions{Slug: "acme/widget", Role: "security", Writable: true})
	agent := render()
	row := jRow(t, agent, "agents.roles.security.model")
	for _, layer := range []string{`data-layer="default"`, `data-layer="global"`, `data-layer="profile:p1"`, `data-layer="project"`} {
		if !strings.Contains(row, layer) {
			t.Errorf("the security model row has no %s cell: %s", layer, row)
		}
	}
	effective := func(row string) string {
		m := regexp.MustCompile(`data-layer="([^"]+)"><div><span class="value effective">([^<]*)</span>`).FindStringSubmatch(row)
		if m == nil {
			return ""
		}
		return m[1] + " " + m[2]
	}
	for _, v := range []string{"g-sec", "p1-sec", "proj-sec"} {
		if !strings.Contains(row, v) {
			t.Errorf("the security model row lacks %s", v)
		}
	}
	if got := effective(row); got != "profile:p1 p1-sec" {
		t.Errorf("the value in effect is outlined at %q, want the profile's p1-sec", got)
	}
	put(t, f.project(), `{"agents": {"profile": "p2", "roles": {"security": {"model": "proj-sec"}}}}`, 0o644)
	if got := effective(jRow(t, render(), "agents.roles.security.model")); got != "project proj-sec" {
		t.Errorf("with p2 active the value in effect is outlined at %q, want the project's proj-sec", got)
	}
}

// test-settings-role-without-model.sh AC1-AC4 (#1291): a profile whose role
// override sets no model renders on the global and the project page; its docs
// chip is plain, the card never reads "(empty)", and the pm chip keeps its own
// model.
func TestRetiredJ_RoleOverrideWithoutAModelRenders(t *testing.T) {
	f := setup(t, `{"agents": {"model": "haiku", "profiles": {"alpha": {"runner": "claude", "model": "sonnet",
 "roles": {"pm": {"model": "opus"}, "docs": {"effort": "low"}}}}}}`, `{"agents": {"profile": "alpha"}}`)
	for _, opt := range []PageOptions{{Writable: true}, {Slug: "acme/widget", Writable: true}} {
		card := jCard(t, f.renderPage(opt), "alpha")
		if !strings.Contains(card, `<li class="rchip">docs</li>`) || strings.Contains(card, "(empty)") {
			t.Errorf("%+v: the alpha card's docs chip is not plain or the card reads (empty): %s", opt, card)
		}
		if !strings.Contains(card, `<li class="rchip own">pm<i>opus</i></li>`) {
			t.Errorf("%+v: the pm chip lost its own model opus", opt)
		}
	}
}

// test-settings-in-effect-resolver.sh AC1, AC2, AC5 and the hand-edit cases
// (#1238): the project page shows what the loader would run with. The user
// file's projects.<slug> layer picks profile p1 over the same file's own
// agents.profile, labelled as that layer, and the summary and the active card
// agree; p1's roles merge role by role over the base roles, so pm runs opus
// while security keeps the repo file's model; a hand edit shows on the next
// render, since nothing is kept between renders; and a profile the loader
// refuses still renders, with a banner naming it.
func TestRetiredJ_ProjectPageShowsWhatTheLoaderResolves(t *testing.T) {
	user := `{"agents": {"profile": "global-choice", "model": "g-model", "effort": "low",
 "roles": {"pm": {"model": "base-pm"}},
 "profiles": {"p1": {"runner": "custom", "runner_cmd": "/bin/true", "model": "team-model",
   "roles": {"pm": {"model": "PM"}}}}},
 "projects": {"acme/widget": {"agents": {"profile": "p1"}}}}`
	f := setup(t, strings.Replace(user, "PM", "opus", 1),
		`{"agents": {"roles": {"security": {"model": "proj-sec"}}}, "merge": {"required_checks": ["ci"]}, "limits": {"max_fix_attempts": 4}}`)
	render := jLoaderPage(t, f, PageOptions{Slug: "acme/widget", Writable: true})
	page := render()
	if i := strings.Index(page, "talos config show failed"); i >= 0 {
		t.Fatalf("the loader refused the fixture: %.300s", page[i:])
	}
	// The row's in-effect value and its source column; the other columns show
	// each file's own value, so the user file's global-choice is right there.
	if row := jRow(t, page, "agents.profile"); !strings.Contains(row, `<span class="value inherited">p1</span></td><td>user file projects.acme/widget</td>`) {
		t.Errorf("the agents.profile row reads %s, want p1 from user file projects.acme/widget", row)
	}
	if !strings.Contains(page, `<div class="pcard active" data-profile="p1">`) {
		t.Error("the active profile card is not p1")
	}
	_, summary, _ := strings.Cut(page, `<section class="card summary" id="summary">`)
	summary, _, _ = strings.Cut(summary, `</section>`)
	if !regexp.MustCompile(`\bp1\b`).MatchString(summary) {
		t.Errorf("the summary does not name profile p1: %s", summary)
	}
	for role, want := range map[string]string{"pm": "opus", "security": "proj-sec", "developer": "team-model"} {
		if got := jModel(t, page, role); got != want {
			t.Errorf("the %s Stages row runs model %q, want %q", role, got, want)
		}
	}

	put(t, f.global, strings.Replace(user, "PM", "opus-edited", 1), 0o600)
	if got := jModel(t, render(), "pm"); got != "opus-edited" {
		t.Errorf("after a hand edit of the user file the pm row runs %q, want opus-edited", got)
	}

	put(t, f.global, `{"agents": {"profile": "ghost", "model": "g-model"}}`, 0o600)
	ghost := render()
	if !strings.Contains(ghost, "reason=profile-unknown name=&#x27;ghost&#x27;") {
		t.Error("a page whose profile is undefined has no banner naming it")
	}
	if row := jRow(t, ghost, "agents.model"); !strings.Contains(row, `<span class="value inherited">-</span>`) {
		t.Errorf("with the loader refused, agents.model reads %s, want a dash in effect", row)
	}
}

// test-settings-json.sh AC4 and the bare-verify half of AC5 (#1150): the form
// and the raw editor share one draft. A form change checked through the editor
// shows in its text, and that text with an edit typed on top saves both in one
// write; a form change on top of a raw replace saves both too. A move reads
// verify and verify.commands as one key: verify.commands cannot move onto a
// project whose verify is a bare list, and a bare list moves into a project
// that sets only verify.qa_mode, keeping both.
func TestRetiredJ_FormAndRawEditorShareOneDraft(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}}`, "")
	ctx := context.Background()
	checked, err := f.store.Check(ctx, SaveRequest{Files: []FileDraft{f.draft("global", set("agents.effort", `"low"`))}})
	if err != nil {
		t.Fatal(err)
	}
	var text *string
	for _, one := range checked.Files {
		if one.File == "global" {
			text = one.Text
		}
	}
	if text == nil || !strings.Contains(*text, `"effort": "low"`) {
		t.Fatalf("the editor's text of the form's draft is %+v, want agents.effort low in it", checked.Files)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(*text), &doc); err != nil {
		t.Fatal(err)
	}
	doc["_note"] = "typed in the editor"
	typed, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := f.mustSave("global", replace(string(typed)))
	if len(out.Saved) != 1 {
		t.Errorf("the draft went in %d writes, want one", len(out.Saved))
	}
	if text := load(t, f.global); !strings.Contains(text, `"effort":"low"`) && !strings.Contains(text, `"effort": "low"`) || !strings.Contains(text, "typed in the editor") {
		t.Errorf("the saved file is %s, want the form change and the typed note", text)
	}
	f.mustSave("global", replace(`{"agents": {"model": "haiku"}}`), set("agents.effort", `"high"`))
	if text := load(t, f.global); !strings.Contains(text, "haiku") || !strings.Contains(text, "high") || strings.Contains(text, "typed in the editor") {
		t.Errorf("a form change on top of a raw replace saved %s, want haiku and high only", text)
	}

	other := filepath.Join(f.other, configName)
	put(t, f.global, `{"verify": {"commands": ["true"]}}`, 0o600)
	put(t, other, `{"verify": ["npm test"]}`, 0o644)
	_, err = f.store.Move(SaveRequest{Project: "acme/other.io", Files: []FileDraft{f.draft("global")}}, "verify.commands")
	wantRefused(t, err, 422, "invalid", "already sets")
	if text := load(t, other); text != `{"verify": ["npm test"]}` {
		t.Errorf("a refused move changed the project's file to %s", text)
	}
	put(t, f.global, `{"verify": ["true"]}`, 0o600)
	put(t, other, `{"verify": {"qa_mode": "local"}}`, 0o644)
	moved, err := f.store.Move(SaveRequest{Project: "acme/other.io", Files: []FileDraft{f.draft("global")}}, "verify")
	if err != nil {
		t.Fatalf("a bare verify list did not move into a project that sets only verify.qa_mode: %v", err)
	}
	if len(moved.Files) != 2 || strings.Contains(moved.Files[0].Text, "true") ||
		!regexp.MustCompile(`"commands": \[\s*"true"\s*\]`).MatchString(moved.Files[1].Text) || !strings.Contains(moved.Files[1].Text, `"qa_mode": "local"`) {
		t.Errorf("the moved drafts are %+v, want the project's to hold commands [true] and qa_mode local", moved.Files)
	}
}

// test-settings-projects.sh AC1-AC4 (#1148): the picker's empty search is the
// five most recently active projects, newest first, out of a total that counts
// all of them; a search matches slug or root, whatever the case, and may match
// nothing; a root that is gone, or a folder with no .git, is "folder missing"
// with no settings link, while a present one links its settings page.
func TestRetiredJ_PickerListsTheNewestAndSearchesSlugAndRoot(t *testing.T) {
	f := setup(t, "{}", "")
	box := filepath.Dir(f.repo)
	root := func(name string, git bool) string {
		dir := filepath.Join(box, name)
		if git {
			gitDir(t, dir)
		} else if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	// Written out of order: alpha is the newest, zeta the oldest.
	entries := []struct{ slug, root, updated string }{
		{"fixture/gamma", root("gamma", true), "2026-12-05"},
		{"fixture/zeta", root("zeta", true), "2026-12-01"},
		{"fixture/alpha", root("alpha", true), "2026-12-07"},
		{"fixture/delta", root("LIDAR-two", true), "2026-12-04"},
		{"fixture/lidar-one", filepath.Join(box, "gone"), "2026-12-06"},
		{"fixture/epsilon", root("epsilon", false), "2026-12-03"},
		{"fixture/beta", root("beta", true), "2026-12-02"},
	}
	var index []string
	for _, e := range entries {
		index = append(index, fmt.Sprintf(`%q: {"root": %q, "updated": %q}`, e.slug, e.root, e.updated))
	}
	f.register("{" + strings.Join(index, ", ") + "}")

	slugs := func(list *PickerList) string {
		var out []string
		for _, row := range list.Projects {
			out = append(out, row.Slug)
		}
		return strings.Join(out, " ")
	}
	recent := f.store.Picker("")
	if got := slugs(recent); got != "fixture/alpha fixture/lidar-one fixture/gamma fixture/delta fixture/epsilon" || recent.Total != 7 {
		t.Errorf("the empty search lists %q of %d, want the 5 newest of 7, newest first", got, recent.Total)
	}
	for _, q := range []string{"lidar", "LiDaR"} {
		if got := slugs(f.store.Picker(q)); got != "fixture/lidar-one fixture/delta" {
			t.Errorf("q=%s matches %q, want lidar-one by slug and delta by root", q, got)
		}
	}
	if got := f.store.Picker("no-such-project"); len(got.Projects) != 0 {
		t.Errorf("a search with no match lists %q", slugs(got))
	}
	for _, row := range recent.Projects {
		missing := row.Slug == "fixture/lidar-one" || row.Slug == "fixture/epsilon"
		if missing != row.Missing || missing != (row.Badge == "folder missing") || missing != (row.URL == "") {
			t.Errorf("%s: missing=%t badge=%q url=%q", row.Slug, row.Missing, row.Badge, row.URL)
		}
		if !missing && row.URL != "/project/"+row.Slug {
			t.Errorf("%s links %q, want its settings page", row.Slug, row.URL)
		}
	}
}

// jModel returns the model a role's Stages row shows in effect.
func jModel(t *testing.T, page, role string) string {
	t.Helper()
	_, cell, _ := strings.Cut(jRole(t, page, role), `data-col="model"`)
	cell, _, _ = strings.Cut(cell, `</td>`)
	// A set value is a pill; a default is dim text ("session default").
	m := regexp.MustCompile(`<span class="value (?:pill|dim)"[^>]*>([^<]*)</span>`).FindStringSubmatch(cell)
	if m == nil {
		t.Fatalf("the %s model cell shows no value: %s", role, cell)
	}
	return m[1]
}

// test-settings-cards-inheritance.sh AC5-AC8 (#1288): the project page's Stages
// table marks a value the active profile set (src-set) apart from one the
// viewed scope inherited (src-inh), and the stylesheet words the two; the
// summary has one run row per distinct runner and model, with pm alone on the
// row the profile moved it to; the sheet keeps the larger type and the phone
// layout; and every card carries the hooks the page script reads.
func TestRetiredJ_ProjectPageSummaryAndStageSources(t *testing.T) {
	f := setup(t, `{"agents": {"model": "haiku", "effort": "low", "profiles": {`+
		`"alpha": {"runner": "claude", "mode": "native", "model": "sonnet", "roles": {"pm": {"model": "opus"}}},`+
		`"beta": {"runner": "pi", "mode": "adapter"}}}}`,
		`{"agents": {"profile": "alpha", "profiles": {"alpha": {"mode": "adapter"}}}}`)
	page := f.renderPage(PageOptions{Slug: "acme/widget", Writable: true})
	for _, want := range []string{
		`<small class="src src-set">profile alpha</small>`,
		`<small class="src src-inh">global</small>`,
		`data-profile="alpha"`,
		`data-choose-profile="beta"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the project page lacks %s", want)
		}
	}
	runs := regexp.MustCompile(`(?s)<div class="run[^"]*"><span class="runon"><b>(.*?)</b><em>(.*?)</em></span><ul>(.*?)</ul>`).FindAllStringSubmatch(page, -1)
	chip := regexp.MustCompile(`<li class="(?:on|off)">([^<]*)</li>`)
	rows := map[string][]string{}
	for _, r := range runs {
		model := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(r[1], "")
		if r[2] != "claude" {
			t.Errorf("the %s run row names runner %q, want claude", model, r[2])
		}
		for _, c := range chip.FindAllStringSubmatch(r[3], -1) {
			rows[model] = append(rows[model], c[1])
		}
	}
	if len(runs) != 2 || strings.Join(rows["opus"], ",") != "pm" {
		t.Errorf("the summary's run rows are %v, want sonnet and opus with only pm on opus", rows)
	}
	if s := "," + strings.Join(rows["sonnet"], ",") + ","; !strings.Contains(s, ",developer,") || strings.Contains(s, ",pm,") {
		t.Errorf("the sonnet row's stages are %s, want developer and not pm", s)
	}
	for _, rule := range []string{
		`.src.src-inh::before{content:"inherited from "}`,
		`.src.src-set::before{content:"set in "}`,
	} {
		if !strings.Contains(webui.SettingsCSS, rule) {
			t.Errorf("the settings stylesheet lacks %s", rule)
		}
	}
	for _, rule := range []string{
		`main\{[^}]*font-size:1rem`,
		`\.pmodel b\{[^}]*1\.5rem`,
		`@media \(max-width:600px\)\{\.pcards\{grid-template-columns:1fr`,
		`table\.stages tr\{[^}]*display:block`,
	} {
		if !regexp.MustCompile(rule).MatchString(webui.SettingsCSS) {
			t.Errorf("the settings stylesheet has no rule matching %s", rule)
		}
	}
}
