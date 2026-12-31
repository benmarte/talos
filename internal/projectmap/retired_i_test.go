package projectmap

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
)

// These tests carry over the user-visible behaviour of retired shell tests
// (tests/retired-audit.tsv names each one), with the same inputs and expected
// outcomes.

// test-hand-note-event.sh AC6: a hand_note after a BLOCKED developer event is
// no stage result, so the issue stays among those that need the owner.
func TestRetiredIHandNoteLeavesABlockedIssueStuck(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"),
		`{"event":"developer","role":"developer","issue":12,"pr":22,"verdict":"BLOCKED","tokens":100,"summary":"BLOCKED: spec: no criteria","ts":"2025-12-31T23:00:00Z"}
{"event":"hand_note","role":"orchestrator","issue":12,"pr":22,"kind":"spec-revised","body":"spec fixed","ts":"2025-12-31T23:10:00Z"}
`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]facts
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	e := entries["acme/widget"]
	stuck := false
	for _, n := range e.Needs {
		stuck = stuck || n.Issue == 12
	}
	if !stuck || e.Tiles.Flight != 0 {
		t.Errorf("issue 12 is not stuck after a hand note: needs %+v, in flight %d", e.Needs, e.Tiles.Flight)
	}
}

// test-hand-stage-events-897.sh AC8: the hand events alone move the map. Hand
// approvals leave the issue in flight, not merged; a hand merged event moves
// it to the merged tier.
func TestRetiredIHandEventsAloneDrawTheMap(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	log := filepath.Join(p.StateDir(), "events.jsonl")
	approvals := ""
	for i, role := range []string{"reviewer", "qa", "docs"} {
		verdict := map[string]string{"reviewer": "APPROVED", "qa": "PASS", "docs": "pass"}[role]
		approvals += `{"event":"` + role + `","role":"` + role + `","issue":7,"pr":12,"verdict":"` + verdict + `","sha":"aabb1122ccdd3344eeff556677889900aabb1122","source":"hand","ts":"2025-12-31T23:0` + string(rune('0'+i)) + `:00Z"}` + "\n"
	}
	tiles := func() (flight, merged int) {
		t.Helper()
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var entries map[string]facts
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatal(err)
		}
		return entries["acme/widget"].Tiles.Flight, entries["acme/widget"].Tiles.Merged
	}
	mapFile(t, log, approvals)
	if flight, merged := tiles(); flight != 1 || merged != 0 {
		t.Errorf("after the hand approvals: %d in flight, %d merged; want 1 and 0", flight, merged)
	}
	mapFile(t, log, approvals+`{"event":"merged","role":"orchestrator","issue":7,"pr":12,"source":"hand","ts":"2025-12-31T23:10:00Z"}`+"\n")
	if flight, merged := tiles(); flight != 0 || merged != 1 {
		t.Errorf("after the hand merge: %d in flight, %d merged; want 0 and 1", flight, merged)
	}
}

// test-import-usage-911.sh AC9-AC12: the map sums usage events into the
// tokens tile without treating them as stages or activity, a usage event does
// not unstick an issue, and a log without token figures reads "not recorded".
func TestRetiredIUsageEventsOnTheMap(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	// TALOS_NOW in mapCheckout is 2026-01-01T00:00:00Z; the shell used now-30m.
	const now = "2025-12-31T23:30:00Z"
	usage := func(issue, role string, tokens, cacheRead int, id string) string {
		return `{"event":"usage","role":"` + role + `","issue":` + issue + `,"pr":null,"repo":"acme/widget","model":null,"runner":"claude","duration_s":9,"tokens":` + strconv.Itoa(tokens) + `,"tool_uses":1,"input_tokens":1,"output_tokens":1,"cache_write_tokens":1,"cache_read_tokens":` + strconv.Itoa(cacheRead) + `,"agent_id":"` + id + `","source":"transcript","ts":"` + now + `"}` + "\n"
	}
	draw := func(state, log string) (facts, string) {
		t.Helper()
		home := t.TempDir()
		p, _ := mapCheckout(t, home, "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
		if state != "" {
			mapFile(t, filepath.Join(p.StateDir(), "state.json"), state)
		}
		mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), log)
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var entries map[string]facts
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatal(err)
		}
		page, err := Read(home, "acme/widget")
		if err != nil {
			t.Fatal(err)
		}
		return entries["acme/widget"], string(page)
	}
	tokensOf := func(e facts) string {
		if e.Tiles.Tokens == nil {
			return "null"
		}
		return strconv.FormatInt(*e.Tiles.Tokens, 10)
	}

	// AC9: a run's stage_complete and an imported usage event for #12 sum.
	e, page := draw("", `{"event":"stage_complete","role":"developer","issue":12,"pr":null,"verdict":"PR_OPENED","tokens":1000,"ts":"`+now+`"}`+"\n"+usage("12", "developer", 210, 1500, "r1"))
	if got := tokensOf(e); got != "1210" {
		t.Errorf("AC9: tokens_7d is %s, want the stage_complete and the usage event summed, 1210", got)
	}
	if !strings.Contains(page, ">1k<") {
		t.Error("AC9: the page does not show #12's tokens as 1k")
	}

	// AC10: only usage events; the tile and Top spend sum them, and none is a
	// stage-bar segment or an Activity row.
	e, page = draw("", usage("20", "developer", 300, 5000, "x20")+usage("21", "qa", 200, 2000, "x21"))
	if got := tokensOf(e); got != "500" {
		t.Errorf("AC10: tokens_7d is %s, want 500", got)
	}
	for _, want := range []string{"<b>500</b><span>tokens", "Top spend", ">300<"} {
		if !strings.Contains(page, want) {
			t.Errorf("AC10: page missing %q", want)
		}
	}
	if strings.Contains(page, "Activity") {
		t.Error("AC10: a usage event is an Activity row")
	}
	for _, segment := range []string{`class="s d"`, `class="s r"`, `class="s f"`, `class="s x"`} {
		if strings.Contains(page, segment) {
			t.Errorf("AC10: a usage event marks a stage-bar segment %s", segment)
		}
	}

	// AC11: an issue blocked in the collect stays Stuck after a later usage event.
	const before = "2025-12-31T23:20:00Z"
	e, _ = draw(`{"ts":"`+before+`","run":{},"collect":{"prs":[],"queued":[],"inflight":[],"held":[],"blocked":[["issue",30]],"capped":[],"owners":[]},"collect_ts":"`+before+`"}`, usage("30", "developer", 100, 0, "x30"))
	if e.Tiles.Needs != 1 {
		t.Errorf("AC11: needs tile is %d after a usage event, want 1", e.Tiles.Needs)
	}

	// AC12: no token-bearing event leaves the tile unknown, never 0.
	noTokens := `{"event":"developer","role":"developer","issue":40,"pr":null,"verdict":"PR_OPENED","tokens":null,"ts":"` + now + `"}` + "\n"
	e, page = draw("", noTokens)
	if got := tokensOf(e); got != "null" {
		t.Errorf("AC12: tokens_7d is %s with no token-bearing event, want null", got)
	}
	if !strings.Contains(page, `<b>—</b><span>tokens · 7 days · not recorded</span>`) {
		t.Error("AC12: the tokens tile does not read — · not recorded")
	}
	e, _ = draw("", noTokens+`{"event":"developer","role":"developer","issue":41,"pr":null,"verdict":"PR_OPENED","tokens":700,"ts":"`+now+`"}`+"\n")
	if got := tokensOf(e); got != "700" {
		t.Errorf("AC12: tokens_7d is %s with one token-bearing event, want 700", got)
	}
}

// test-map-usage-elsewhere-914.sh AC1-AC4 (#914): an issue the provider merged
// with no local merged event counts its usage events (1000 + 500 = 1500) and
// not a stage_complete (9000); merged-elsewhere issues with no usage event read
// "not recorded" (null); an issue merged locally sums its stage and usage
// events (9500), and an orchestrator event stays out.
func TestRetiredIMapUsageOfIssuesMergedElsewhere(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	// TALOS_NOW in mapCheckout is 2026-01-01T00:00:00Z.
	const merged, at = "2025-12-30T00:00:00Z", "2025-12-29T00:00:00Z"
	ev := func(kind, role string, issue, tokens int) string {
		return `{"event":"` + kind + `","role":"` + role + `","issue":` + strconv.Itoa(issue) + `,"tokens":` + strconv.Itoa(tokens) + `,"verdict":"PASS","ts":"` + at + `"}` + "\n"
	}
	remote := func(issues ...int) string {
		var prs []string
		for _, n := range issues {
			prs = append(prs, `{"number":`+strconv.Itoa(100+n)+`,"issue":`+strconv.Itoa(n)+`,"title":"feat: issue `+strconv.Itoa(n)+`","mergedAt":"`+merged+`"}`)
		}
		return `{"ts":"` + merged + `","priority":{},"collect":{},"run":{},"merged_remote":[` + strings.Join(prs, ",") + `],"merged_remote_ts":"` + merged + `"}`
	}
	tokens := func(state, log string) string {
		t.Helper()
		home := t.TempDir()
		p, _ := mapCheckout(t, home, "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
		mapFile(t, filepath.Join(p.StateDir(), "state.json"), state)
		mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), log)
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var all map[string]facts
		if err := json.Unmarshal(data, &all); err != nil {
			t.Fatal(err)
		}
		if n := all["acme/widget"].Tiles.Tokens; n != nil {
			return strconv.FormatInt(*n, 10)
		}
		return "null"
	}
	usage := ev("usage", "developer", 13, 1000) + ev("usage", "developer", 13, 500)
	if got := tokens(remote(13), usage); got != "1500" {
		t.Errorf("AC1 tokens_7d %s, want 1500", got)
	}
	if got := tokens(remote(13), usage+ev("stage_complete", "developer", 13, 9000)); got != "1500" {
		t.Errorf("AC2 tokens_7d %s, want 1500 (stage events excluded)", got)
	}
	if got := tokens(remote(13, 14), ""); got != "null" {
		t.Errorf("AC3 tokens_7d %s, want null", got)
	}
	local := ev("stage_complete", "developer", 15, 9000) + ev("usage", "developer", 15, 500) + ev("orchestrator", "orchestrator", 15, 7000) +
		`{"event":"merged","role":"orchestrator","issue":15,"pr":115,"ts":"` + merged + `"}` + "\n"
	if got := tokens(`{"ts":"`+merged+`","priority":{},"collect":{},"run":{}}`, local); got != "9500" {
		t.Errorf("AC4 tokens_7d %s, want 9500", got)
	}
}

// test-map-stale-collect-1294.sh AC2/AC3 (#1294): an open developer start 7
// hours old reads "stalled since" its date, then a trailing caveat naming
// `talos map --refresh`, and no running text; a start 2 hours old still reads
// running with no caveat and no stalled text.
func TestRetiredIMapStalledRowCaveat(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	// TALOS_NOW in mapCheckout is 2026-01-01T00:00:00Z.
	row := func(issue int, validated, started string) string {
		t.Helper()
		home := t.TempDir()
		p, _ := mapCheckout(t, home, "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
		n := strconv.Itoa(issue)
		mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"),
			`{"event":"validator","role":"validator","issue":`+n+`,"verdict":"CONFIRMED","ts":"`+validated+`"}`+"\n"+
				`{"event":"stage_start","role":"orchestrator","issue":`+n+`,"stage":"developer","ts":"`+started+`"}`+"\n")
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		page, err := Read(home, "acme/widget")
		if err != nil {
			t.Fatal(err)
		}
		text := string(page)
		at := strings.Index(text, `<section id="flight">`)
		if at < 0 {
			t.Fatalf("issue %d: no In flight section", issue)
		}
		flight := text[at:]
		if end := strings.Index(flight, "</section>"); end >= 0 {
			flight = flight[:end]
		}
		for _, r := range strings.Split(flight, `<div class="row">`) {
			if strings.Contains(r, ">#"+n+"</a>") {
				return r
			}
		}
		t.Fatalf("issue %d has no In flight row:\n%s", issue, flight)
		return ""
	}
	stalled := row(1238, "2025-12-31T16:58:20Z", "2025-12-31T17:00:00Z")
	tag, caveat := strings.Index(stalled, "stalled since"), strings.Index(stalled, "--refresh")
	if tag < 0 || caveat < tag || strings.Contains(stalled, "running") {
		t.Errorf("AC2/AC3 the stalled row: %s", stalled)
	}
	young := row(1239, "2025-12-31T21:58:20Z", "2025-12-31T22:00:00Z")
	if !strings.Contains(young, "running") || strings.Contains(young, "--refresh") || strings.Contains(young, "stalled") {
		t.Errorf("AC2/AC3 a young start: %s", young)
	}
}

// test-map-submodule-root-1170.sh AC1 (#1170): a map rendered in a git
// submodule records the submodule's checkout as the registry entry's root, not
// <super>/.git/modules/<name>.
func TestRetiredIMapSubmoduleRoot(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "talos-home")
	env := []string{"HOME=" + base, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "TALOS_NOW=1767225600", "TALOS_PROFILE_RUNNER_OPTIONAL=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(base)}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "protocol.file.allow=always", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	lib, super := filepath.Join(base, "lib"), filepath.Join(base, "super")
	for _, dir := range []string{lib, super} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		git(dir, "init", "-q")
	}
	mapFile(t, filepath.Join(lib, "talos.pipeline.json"), `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	git(lib, "add", ".")
	git(lib, "commit", "-qm", "lib")
	git(lib, "remote", "add", "origin", "https://github.com/acme/widget.git")
	git(super, "commit", "-q", "--allow-empty", "-m", "super")
	git(super, "submodule", "add", "-q", lib, "sub")
	sub := filepath.Join(super, "sub")
	git(sub, "remote", "set-url", "origin", "https://github.com/acme/widget.git")
	cfg, err := config.Load(t.Context(), sub, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Resolve(t.Context(), sub, env, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	entries, err := Entries(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := entries["acme/widget"].Root; got != sub {
		t.Errorf("AC1 the submodule's entry root is %q, want %q", got, sub)
	}
}

// test-map-registry-903.sh AC1/AC3 (#903): with no snapshot the registry entry
// has state_read null, an idle run and no needs; github-api is recorded as the
// provider github, and gitlab as gitlab.
func TestRetiredIMapRegistryEntryWithoutSnapshot(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	for provider, c := range map[string]struct{ origin, slug, want string }{
		"github-api": {"https://github.com/acme/widget.git", "acme/widget", "github"},
		"gitlab":     {"https://gitlab.com/acme/tool.git", "acme/tool", "gitlab"},
	} {
		home := t.TempDir()
		p, _ := mapCheckout(t, home, c.origin, `{"vcs":{"provider":"`+provider+`"},"map":{"enabled":false}}`)
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var entries map[string]map[string]json.RawMessage
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatal(err)
		}
		e := entries[c.slug]
		for key, want := range map[string]string{"provider": `"` + c.want + `"`, "state_read": "null", "run": `{"going":false,"lanes":0}`, "needs": "[]"} {
			if got := strings.Join(strings.Fields(string(e[key])), ""); got != want {
				t.Errorf("%s: %s is %s, want %s", provider, key, got, want)
			}
		}
	}
}

// test-map-dashboard-midnight.sh (#1023): the Activity shows today's entries as
// HH:MM and an older one as "YYYY-MM-DD HH:MM UTC", read against one clock that
// TALOS_NOW pins: five minutes after UTC midnight and at midday the same entries
// read the same; with no override the live clock decides.
func TestRetiredIMapActivityClock(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	rows := func(stamps ...string) []events.Event {
		var out []events.Event
		for i, role := range []string{"validator", "reviewer", "qa", "merged"} {
			verdict := map[string]string{"validator": "CONFIRMED", "reviewer": "APPROVED", "qa": "PASS", "merged": "merged"}[role]
			e, ok := events.ParseRow([]byte(`{"event":"` + role + `","role":"` + role + `","issue":21,"pr":31,"verdict":"` + verdict + `","ts":"` + stamps[i] + `"}`))
			if !ok {
				t.Fatalf("fixture row %d", i)
			}
			out = append(out, e)
		}
		return out
	}
	times := func(p *Project, rows []events.Event) string {
		var at []string
		for _, a := range p.feed(rows, time.Time{}) {
			at = append(at, a.At)
		}
		return strings.Join(at, "|")
	}
	p, _ := mapCheckout(t, t.TempDir(), "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	fixture := rows("2026-06-14T23:50:00Z", "2026-06-15T00:02:00Z", "2026-06-15T00:03:00Z", "2026-06-15T00:04:00Z")
	const want = "00:04|00:03|00:02|2026-06-14 23:50 UTC"
	for _, now := range []string{"2026-06-15T00:05:00Z", "2026-06-15T12:00:00Z"} {
		p.now, _ = time.Parse(time.RFC3339, now)
		if got := times(p, fixture); got != want {
			t.Errorf("at %s the Activity reads %q, want %q", now, got, want)
		}
	}

	// No override: the live clock.
	_, env := mapCheckout(t, t.TempDir(), "https://github.com/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	live := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "TALOS_NOW=") {
			live = append(live, kv)
		}
	}
	root := strings.TrimPrefix(env[0], "HOME=")
	cfg, err := config.Load(t.Context(), root, live)
	if err != nil {
		t.Fatal(err)
	}
	p, err = Resolve(t.Context(), root, live, cfg)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	yday := today.AddDate(0, 0, -1)
	fixture = rows(yday.Format("2006-01-02")+"T23:59:00Z", today.Format("2006-01-02")+"T00:00:00Z", today.Format("2006-01-02")+"T00:00:01Z", today.Format("2006-01-02")+"T00:00:02Z")
	if got, want := times(p, fixture), "00:00|00:00|00:00|"+yday.Format("2006-01-02")+" 23:59 UTC"; got != want {
		t.Errorf("with no override the Activity reads %q, want %q", got, want)
	}
}
