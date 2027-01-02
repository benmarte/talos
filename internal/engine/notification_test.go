package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
)

// tests/fixtures/notify-goldens.txt is what v0.29.0's pipeline-notify.sh sent
// for each scenario of tests/test-notify-goldens.sh: URL, payload bytes, auth
// field, nak argv, thread state and stderr. These tests replay the scenarios
// through the engine, with an in-memory HTTP transport and a local nak stub.
//
// goldenGuards holds the only allowed differences. Each one is a guard that the
// script does not have.
var goldenGuards = []struct {
	pattern *regexp.Regexp
	with    string
}{
	// A Discord channel lands in a URL path, so it must be a numeric ID.
	{regexp.MustCompile(`channels/D0TEST/`), "channels/100/"},
	// Only an ID that the platform can have issued is stored or replied to.
	{regexp.MustCompile(`e=cccc;;reply`), "e=" + staleBuzzID + ";;reply"},
	// Neither an API answer nor the relay's words are repeated.
	{regexp.MustCompile(`(slack api delivery failed|falling back to inline replies): \{.*\}`), "$1"},
	{regexp.MustCompile(`(buzz relay rejected publish): connecting to relay\.\.\. ok\.\npublishing [^\n]*`), "$1: not a relay member"},
	// Shipped templates are in the binary, not in an install directory.
	{regexp.MustCompile(`<SB>/\.home/\.talos/`), ""},
}

const staleBuzzID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

const goldenLong = "CONFIRMED: reproduced on main; the null guard in login.ts is missing; add a regression test for the empty-password case; fix it behind the existing validator; run the full suite afterwards"

var goldenSinks = map[string][]string{
	"slack-webhook":   {"SLACK_WEBHOOK_URL=https://hooks.slack.test/T/B/X"},
	"slack-bot":       {"SLACK_BOT_TOKEN=xoxb-test", "PIPELINE_SLACK_CHANNEL=C0TEST"},
	"discord-webhook": {"DISCORD_WEBHOOK_URL=https://discord.test/api/webhooks/1/abc"},
	"discord-bot":     {"DISCORD_BOT_TOKEN=dtok", "PIPELINE_DISCORD_CHANNEL=100"},
	"teams":           {"TEAMS_WEBHOOK_URL=https://teams.test/webhook/1"},
	"buzz":            {"BUZZ_RELAY_URL=ws://localhost:3000", "BUZZ_BOT_PRIVATE_KEY=deadbeef", "PIPELINE_BUZZ_CHANNEL=chan-uuid-1"},
}

func goldenScenarios(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../tests/fixtures/notify-goldens.txt")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, guard := range goldenGuards {
		if !guard.pattern.MatchString(text) {
			t.Fatalf("golden difference %q no longer applies", guard.pattern)
		}
		text = guard.pattern.ReplaceAllString(text, guard.with)
	}
	scenarios := make(map[string]string)
	for _, block := range regexp.MustCompile(`(?m)\n^### `).Split("\n"+strings.TrimPrefix(text, "\n"), -1)[1:] {
		name, body, _ := strings.Cut(block, "\n")
		scenarios[name] = strings.TrimRight(body, "\n")
	}
	if len(scenarios) != 92 {
		t.Fatalf("golden has %d scenarios, want 92", len(scenarios))
	}
	return scenarios
}

// noticeWorld is one checkout, its stubs and the transcript of a scenario.
type noticeWorld struct {
	t    *testing.T
	dir  string
	home string
	bin  string

	mu      sync.Mutex
	replies []string // the next HTTP answers, then the platform's usual one
	down    bool     // the transport fails after it has seen the request
	http    strings.Builder
	posts   int
	text    strings.Builder
}

func newNoticeWorld(t *testing.T) *noticeWorld {
	t.Helper()
	root := t.TempDir()
	w := &noticeWorld{t: t, dir: filepath.Join(root, "checkout"), home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin")}
	for _, dir := range []string{w.dir, w.home, w.bin} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "--template=", "--initial-branch=main"}, {"remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir, cmd.Env = w.dir, w.env()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	// nak gets no environment but PATH and its key, so its files are named here.
	stub := `#!/bin/sh
cd ` + w.bin + ` || exit 9
printf '%s\n' "$*" | tr '\n' ' ' | sed 's/ $//' >>nak.log
echo >>nak.log
env | sed -n 's/^\(NOSTR_SECRET_KEY\)=deadbeef$/\1=<set>/p' >nak.env
next=
if [ -s nak.queue ]; then next=$(sed -n 1p nak.queue); sed 1d nak.queue >nak.rest; mv nak.rest nak.queue; fi
case "$next" in
reject) printf 'connecting to relay... ok.\npublishing to relay... auth error: msg: restricted: not a relay member. failed: msg: auth-required\n' >&2
  echo '{"id":"dddd000000000000000000000000000000000000000000000000000000000004"}' ;;
fail) exit 1 ;;
hang) exec sleep 30 ;;
'') echo '{"id":"aaaa000000000000000000000000000000000000000000000000000000000001","kind":9}' ;;
*) printf '%s\n' "$next" ;;
esac
`
	if err := os.WriteFile(filepath.Join(w.bin, "nak"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	previous := http.DefaultTransport
	http.DefaultTransport = w
	t.Cleanup(func() { http.DefaultTransport = previous })
	return w
}

func (w *noticeWorld) env(extra ...string) []string {
	return append([]string{"HOME=" + w.home, "PATH=" + w.bin + ":/usr/bin:/bin", "TALOS_HOME=" + filepath.Join(w.home, ".talos"),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "PIPELINE_ISSUE_TITLE=Fix login crash", "PIPELINE_THREAD_STATE=" + w.threads()}, extra...)
}

func (w *noticeWorld) threads() string { return filepath.Join(w.home, "threads.json") }

func (w *noticeWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	auth := r.Header.Get("Authorization")
	want := map[string]string{"slack.com": "Bearer xoxb-test", "discord.com": "Bot dtok"}[r.URL.Host]
	if auth != want || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
		w.t.Errorf("%s %s: wrong method, type or credential", r.Method, r.URL)
	}
	if strings.HasPrefix(auth, "Bearer ") {
		auth = "Authorization: Bearer"
	} else {
		auth = ""
	}
	w.posts++
	fmt.Fprintf(&w.http, "%s\t%s\t%s\t\n", r.URL, body, auth)
	if w.down {
		return nil, errors.New("connection refused to " + r.URL.String())
	}
	reply := map[string]string{"slack.com": `{"ok":true,"ts":"1111.2222"}`, "discord.com": `{"id":"900000000000000001"}`}[r.URL.Host]
	if len(w.replies) > 0 {
		reply, w.replies = w.replies[0], w.replies[1:]
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(reply))}, nil
}

func (w *noticeWorld) file(path, text string) {
	w.t.Helper()
	engineFile(w.t, filepath.Dir(path), filepath.Base(path), text)
}

func (w *noticeWorld) reset() {
	os.Remove(w.threads())
	os.Remove(filepath.Join(w.bin, "nak.queue"))
	w.replies, w.down = nil, false
	w.http.Reset()
	w.text.Reset()
}

// open builds the engine as cmd/talos does for a live message.
func (w *noticeWorld) open(warn func(string), extra ...string) *Engine {
	w.t.Helper()
	env := w.env(extra...)
	c, err := config.Load(w.t.Context(), w.dir, env)
	if err != nil {
		w.t.Fatal(err)
	}
	e, err := Open(w.t.Context(), w.dir, env, c, warn)
	if err != nil {
		w.t.Fatal(err)
	}
	return e
}

func (w *noticeWorld) notify(env []string, args ...string) {
	w.t.Helper()
	args = append(args, "", "", "")
	e := w.open(func(line string) { fmt.Fprintln(&w.text, line) }, env...)
	_ = e.Notify(w.t.Context(), args[0], args[1], args[2], args[3], "", &w.text)
}

// run is one live message, then what the stubs saw of it.
func (w *noticeWorld) run(sink string, env []string, args ...string) {
	w.t.Helper()
	w.notify(slices.Concat(env, goldenSinks[sink]), args...)
	w.text.WriteString("rc=0\n")
	if w.http.Len() > 0 {
		w.text.WriteString("-- curl (url, payload, auth, method)\n" + w.http.String())
		w.http.Reset()
	}
	log := filepath.Join(w.bin, "nak.log")
	if data, err := os.ReadFile(log); err == nil {
		w.text.WriteString("-- nak argv\n" + string(data))
		os.Remove(log)
	}
}

func (w *noticeWorld) state() {
	if data, err := os.ReadFile(w.threads()); err == nil {
		w.text.WriteString("-- thread state\n" + string(data))
	}
}

func TestNoticeGoldens(t *testing.T) {
	golden := goldenScenarios(t)
	w := newNoticeWorld(t)
	policy := func(text string) { w.file(filepath.Join(w.dir, "talos.pipeline.json"), text) }
	plain := func() { os.Remove(filepath.Join(w.dir, "talos.pipeline.json")) }
	seen := map[string]bool{}
	scenario := func(name string, body func()) {
		t.Helper()
		body()
		want, ok := golden[name]
		if !ok || seen[name] {
			t.Fatalf("no golden for %q", name)
		}
		seen[name] = true
		if got := strings.TrimRight(w.text.String(), "\n"); got != want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
		w.reset()
	}
	pr := []string{"PIPELINE_PR=9", "PIPELINE_PR_TITLE=fix: guard"}
	messages := map[string]string{
		"validator": goldenLong,
		"pr-opened": "PR https://github.com/acme/widget/pull/9 opened",
		"blocked":   "qa: 2 of 5 criteria failed",
		"merged":    "merged PR #9",
		"qa":        "PASS: 5/5 criteria verified",
		"security":  "FINDINGS — High: unsanitised input in <b>login</b> & \"quotes\" é ✓",
		"info":      "fence ``` inside `code` and **bold** and [link](https://x.test/a) and\n- a bullet\nsecond line",
	}
	for _, event := range strings.Fields("validator pr-opened blocked merged info issue-closed dispatched qa docs pm security") {
		msg := messages[event]
		if msg == "" {
			msg = event + " happened"
		}
		for sink := range goldenSinks {
			scenario("event="+event+" platform="+sink, func() {
				w.run(sink, pr, event, "#42", msg, "42")
				w.state()
			})
		}
	}
	// The third message names its PR but not the title: the private cache has it.
	w.file(filepath.Join(w.home, ".cache/talos/meta/acme%2Fwidget.pr.3"), "fix: guard null session\n")
	for _, sink := range []string{"slack-bot", "discord-bot", "buzz"} {
		scenario("thread "+sink+": root, reply, reply", func() {
			w.run(sink, nil, "dispatched", "#7", "kickoff", "7")
			w.run(sink, nil, "validator", "#7", "CONFIRMED: ok", "7")
			w.run(sink, []string{"PIPELINE_PR=3"}, "pr-opened", "#7", "PR opened", "7")
			w.state()
		})
	}
	scenario("discord thread id stored: later posts go to the thread channel", func() {
		w.replies = []string{`{"id":"700"}`, `{"id":"800"}`}
		w.run("discord-bot", nil, "dispatched", "#8", "kickoff", "8")
		w.replies = []string{`{"id":"701"}`}
		w.run("discord-bot", nil, "qa", "#8", "PASS: fine", "8")
		w.state()
	})
	scenario("discord thread creation fails: inline reply fallback", func() {
		w.replies = []string{`{"id":"710"}`, `{"message":"Missing Permissions","code":50013}`}
		w.run("discord-bot", nil, "dispatched", "#9", "kickoff", "9")
		w.run("discord-bot", nil, "qa", "#9", "PASS: fine", "9")
		w.state()
	})
	scenario("slack thread_not_found: clear the anchor and repost as a root", func() {
		w.file(w.threads(), `{"acme-widget:11": {"slack_ts": "1.1"}}`)
		w.replies = []string{`{"ok":false,"error":"thread_not_found"}`, `{"ok":true,"ts":"9.9"}`}
		w.run("slack-bot", nil, "qa", "#11", "PASS: fine", "11")
		w.state()
	})
	scenario("slack api error: one stderr line, no anchor", func() {
		w.replies = []string{`{"ok":false,"error":"channel_not_found"}`}
		w.run("slack-bot", nil, "qa", "#12", "PASS: fine", "12")
		w.state()
	})
	scenario("webhook transport failure: one stderr line", func() {
		w.down = true
		w.run("teams", nil, "info", "#13", "m", "13")
		w.run("slack-webhook", nil, "info", "#13", "m", "13")
	})
	queue := filepath.Join(w.bin, "nak.queue")
	scenario("buzz: reply rejected -> clear anchor, repost as root", func() {
		w.file(w.threads(), `{"acme-widget:14": {"buzz_event_id": "`+staleBuzzID+`"}}`)
		w.file(queue, "reject\n"+`{"id":"bbbb000000000000000000000000000000000000000000000000000000000002","kind":9}`+"\n")
		w.run("buzz", nil, "qa", "#14", "PASS: fine", "14")
		w.state()
	})
	scenario("buzz: publish failure on a root", func() {
		w.file(queue, "fail\n")
		w.run("buzz", nil, "qa", "#15", "PASS: fine", "15")
		w.state()
	})
	scenario("buzz: unresponsive relay is cut at buzz_timeout_s", func() {
		policy(`{"notifications": {"buzz_timeout_s": 1}}`)
		w.file(queue, "hang\n")
		w.run("buzz", nil, "qa", "#16", "PASS: fine", "16")
		w.state()
		plain()
	})
	scenario("buzz: key travels in NOSTR_SECRET_KEY, never argv", func() {
		w.run("buzz", nil, "qa", "#17", "PASS: fine", "17")
		env, err := os.ReadFile(filepath.Join(w.bin, "nak.env"))
		if err != nil {
			t.Fatal(err)
		}
		w.text.WriteString("-- nak env\n" + string(env))
	})
	policy(`{"notifications": {"templates_dir": "no-such-templates"}}`)
	for _, sink := range []string{"slack-bot", "discord-bot", "teams", "buzz"} {
		scenario("no templates: platform="+sink+" (grid fallback)", func() {
			w.run(sink, pr, "qa", "#42", "PASS: 5/5 criteria verified", "42")
			w.run(sink, pr[:1], "qa", "#42", "PASS: again", "42")
		})
	}
	plain()
	for _, platform := range []string{"slack", "discord", "teams", "buzz", "default"} {
		scenario("--render "+platform, func() {
			// A preview needs no checkout services, and sends nothing even
			// where every sink is configured.
			e := &Engine{Dir: w.dir, Env: w.env(slices.Concat(pr, goldenSinks["slack-webhook"])...)}
			var err error
			if e.Config, err = config.Load(t.Context(), w.dir, e.Env); err != nil {
				t.Fatal(err)
			}
			if err := e.Notify(t.Context(), "validator", "#42", goldenLong, "", platform, &w.text); err != nil {
				t.Fatal(err)
			}
			w.text.WriteString("rc=0\n")
			if w.http.Len() != 0 {
				t.Error("a preview was sent")
			}
		})
	}
	seen["--render unknown platform"] = true // cmd/talos: the exit status is the command's
	scenario("PIPELINE_NOTIFY_DEBUG=1: nothing posted, payloads printed", func() {
		before := w.posts
		for _, sink := range []string{"slack-webhook", "slack-bot", "discord-webhook", "discord-bot", "teams", "buzz"} {
			w.notify(append([]string{"PIPELINE_NOTIFY_DEBUG=1"}, goldenSinks[sink]...), "qa", "#42", "PASS: debug", "42")
		}
		fmt.Fprintf(&w.text, "-- curl calls: %d\n", w.posts-before)
		w.state()
		if _, err := os.Stat(filepath.Join(w.bin, "nak.log")); err == nil {
			t.Error("debug mode ran nak")
		}
	})
	scenario("message over the byte cap is truncated with a marker", func() {
		w.notify(goldenSinks["slack-webhook"], "info", "#1", strings.Repeat("x", 20000), "1")
		address, payload, _ := strings.Cut(w.http.String(), "\t")
		payload, _, _ = strings.Cut(payload, "\t")
		var sent slackPayload
		if err := json.Unmarshal([]byte(payload), &sent); err != nil {
			t.Fatal(err)
		}
		text := sent.Blocks[0].Text.Text
		fmt.Fprintf(&w.text, "rc=0\n-- curl (url, payload, auth, method)\n%s section text chars: %d longest x run: %d\n",
			address, utf8.RuneCountInString(text), len(longestRun(text, "x")))
	})
	out := filepath.Join(w.home, "cmd-in.json")
	received := func() string {
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(out)
		return string(data)
	}
	policy(`{"notifications": {"cmd": "cat > ` + out + `"}}`)
	scenario("multibyte message over the cap is cut at a UTF-8 boundary, in bytes", func() {
		w.notify(nil, "info", "#1", strings.Repeat("é", 9000), "1")
		var n struct{ Message string }
		if err := json.Unmarshal([]byte(received()), &n); err != nil {
			t.Fatal(err)
		}
		run := longestRun(n.Message, "é")
		marker := map[bool]string{true: "True", false: "False"}[strings.Contains(n.Message, "[message truncated to 16384 bytes]")]
		fmt.Fprintf(&w.text, "e-acute run: %d chars, %d bytes; marker: %s\n", utf8.RuneCountInString(run), len(run), marker)
	})
	scenario("notifications.cmd stdin payload", func() {
		w.run("", pr, "pr-opened", "#42", "PR opened", "42")
		w.text.WriteString(received() + "\n")
		w.notify(nil, "info", "#5", "x")
		w.text.WriteString(received() + "\n")
	})
	for name := range golden {
		if !seen[name] {
			t.Errorf("golden scenario %q was not replayed", name)
		}
	}
}

func longestRun(text, of string) string {
	var longest string
	for _, run := range regexp.MustCompile("(?:"+of+")+").FindAllString(text, -1) {
		if len(run) > len(longest) {
			longest = run
		}
	}
	return longest
}

// A failure says which sink failed and why, never what the platform or the
// transport said: that text can hold the webhook URL or the token.
func TestNoticeFailuresKeepSecrets(t *testing.T) {
	w := newNoticeWorld(t)
	w.down = true
	for _, sink := range []string{"slack-webhook", "discord-webhook", "teams", "slack-bot", "discord-bot"} {
		w.notify(goldenSinks[sink], "info", "#1", "m", "1")
	}
	w.down, w.replies = false, []string{`{"ok":false,"error":"xoxb-test"}`, `{"message":"dtok"}`}
	w.notify(goldenSinks["slack-bot"], "info", "#1", "m", "1")
	w.notify(goldenSinks["discord-bot"], "info", "#1", "m", "1")
	w.file(filepath.Join(w.bin, "nak.queue"), "{\"error\":\"deadbeef\"}\n")
	w.notify(goldenSinks["buzz"], "info", "#1", "m", "1")
	want := `pipeline-notify: slack webhook delivery failed
pipeline-notify: discord webhook delivery failed
pipeline-notify: teams webhook delivery failed
pipeline-notify: slack api delivery failed
pipeline-notify: discord api delivery failed
pipeline-notify: slack api delivery failed
pipeline-notify: discord api delivery failed
pipeline-notify: buzz publish failed
`
	if got := w.text.String(); got != want {
		t.Fatalf("diagnostics:\n%s", got)
	}
	if _, err := os.Stat(w.threads()); err == nil {
		t.Fatal("a failed delivery left a thread anchor")
	}
}

func TestNoticeRetriesAStaleAnchorOnce(t *testing.T) {
	w := newNoticeWorld(t)
	w.file(w.threads(), `{"acme-widget:1":{"slack_ts":"1.1","buzz_event_id":"`+staleBuzzID+`"},"acme-widget:2":{"slack_ts":"2.2"}}`)
	w.replies = []string{`{"ok":false,"error":"thread_not_found"}`, `{"ok":false,"error":"thread_not_found"}`}
	w.notify(goldenSinks["slack-bot"], "info", "#1", "m", "1")
	w.file(filepath.Join(w.bin, "nak.queue"), "fail\nfail\n")
	w.notify(goldenSinks["buzz"], "info", "#1", "m", "1")
	if got := w.text.String(); got != "pipeline-notify: slack retry (stale anchor recovery) failed\npipeline-notify: buzz retry (stale anchor recovery) failed\n" || w.posts != 2 {
		t.Fatalf("%d posts: %s", w.posts, got)
	}
	// Only this issue's anchors go: another lane's thread stays.
	if data, err := os.ReadFile(w.threads()); err != nil || string(data) != "{\n  \"acme-widget:2\": {\n    \"slack_ts\": \"2.2\"\n  }\n}\n" {
		t.Fatalf("thread state %s: %v", data, err)
	}
}

func TestNoticeThreadingOffAndConcurrentAnchors(t *testing.T) {
	w := newNoticeWorld(t)
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"threading":false}}`)
	w.notify(goldenSinks["slack-bot"], "info", "#1", "m", "1")
	w.notify(goldenSinks["slack-bot"], "info", "#1", "m", "1")
	if _, err := os.Stat(w.threads()); err == nil || strings.Contains(w.http.String(), "thread_ts") || w.posts != 2 {
		t.Fatal("threading is off")
	}
	os.Remove(filepath.Join(w.dir, "talos.pipeline.json"))
	e := w.open(func(line string) { t.Error(line) }, goldenSinks["slack-bot"]...)
	var wg sync.WaitGroup
	for issue := 1; issue <= 8; issue++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.notice(t.Context(), bookkeeping.Notice{Name: "info", Ref: fmt.Sprintf("#%d", issue), Issue: issue, Text: "m"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var state map[string]map[string]string
	data, err := os.ReadFile(w.threads())
	if err != nil || json.Unmarshal(data, &state) != nil || len(state) != 8 {
		t.Fatalf("lost anchors of parallel lanes: %s %v", data, err)
	}
}

func TestNoticeRepositoryIdentity(t *testing.T) {
	w := newNoticeWorld(t)
	remote := func(url string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", "remote", "set-url", "origin", url)
		cmd.Dir, cmd.Env = w.dir, w.env()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	for _, tc := range []struct {
		remote, config           string
		repo, slug, page, extras string
	}{
		{"https://user:secret@git.example.test:8443/acme/widget.git", `{}`, "acme/widget", "acme-widget", "https://git.example.test:8443/acme/widget", ""},
		{"ssh://git@git.example.test:2222/acme/widget", `{}`, "acme/widget", "acme-widget", "https://git.example.test/acme/widget", ""},
		{"https://gitlab.test/group/sub/widget.git", `{}`, "group/sub/widget", "sub-widget", "", ""},
		{"git@github.com:fork/widget.git", `{"vcs":{"repo":"acme/widget"}}`, "fork/widget", "fork-widget", "https://github.com/acme/widget", ""},
		{"git@github.com:acme/widget.git", `{}`, "other/repo", "acme-widget", "https://github.com/other/repo", "PIPELINE_REPO=other/repo"},
		{"/srv/git/acme/widget.git", `{}`, "", "acme-widget", "", ""},
		{"/srv/git/acme/widget.git", `{"vcs":{"repo":"acme/widget"}}`, "acme/widget", "acme-widget", "https://ghe.test/acme/widget", "GH_HOST=ghe.test"},
		{"/srv/git/acme/widget.git", `{"vcs":{"repo":"acme/widget"}}`, "acme/widget", "acme-widget", "", "GH_HOST=user@evil.test/x"},
	} {
		remote(tc.remote)
		w.file(filepath.Join(w.dir, "talos.pipeline.json"), tc.config)
		e := w.open(nil, tc.extras)
		if repo, slug, _, page := e.noticeRepo(t.Context()); repo != tc.repo || slug != tc.slug || page != tc.page {
			t.Errorf("%s %s: repo=%q slug=%q page=%q", tc.remote, tc.config, repo, slug, page)
		}
	}
}

// A merge announced by hand is a milestone of the event log, once per PR. A
// preview, debug output and a stage's own message are not.
func TestNoticeRecordsHandMergeOnce(t *testing.T) {
	w := newNoticeWorld(t)
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"events":["blocked"]}}`)
	merged := func(env ...string) { w.notify(env, "merged", "#42", "merged PR #9", "42") }
	merged("PIPELINE_NOTIFY_DEBUG=1")
	merged("TALOS_ROLE=developer")
	merged("TALOS_RUN_STARTED=1")
	merged()
	merged()
	e := w.open(nil)
	if err := e.Notify(t.Context(), "merged", "#43", "merged PR #10", "43", "slack", io.Discard); err != nil {
		t.Fatal(err)
	}
	path, err := e.eventLogPath()
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := events.Read(path)
	if err != nil || len(rows) != 1 || rows[0].Kind() != "merged" || rows[0]["source"] != "hand" ||
		rows[0]["pr"] != json.Number("9") || rows[0]["issue"] != json.Number("42") || rows[0]["repo"] != "acme/widget" {
		t.Fatalf("hand merge rows: %+v %v", rows, err)
	}
	if w.posts != 0 || w.text.Len() != 0 {
		t.Fatalf("a filtered event was sent: %s", w.text.String())
	}
}

func TestNoticeSaysWhyNothingWasTried(t *testing.T) {
	w := newNoticeWorld(t)
	w.notify(goldenSinks["slack-webhook"], "Not/An-Event", "#1", "m", "1")
	w.notify(append([]string{"TALOS_RESULT_READONLY=1"}, goldenSinks["slack-webhook"]...), "info", "#1", "m", "1")
	for _, want := range []string{"invalid event name; nothing sent\n", "a read-only stage, or not a git checkout); nothing sent\n"} {
		if !strings.Contains(w.text.String(), want) {
			t.Errorf("missing %q in %q", want, w.text.String())
		}
	}
	w.text.Reset()
	os.Remove(filepath.Join(w.bin, "nak"))
	w.notify(goldenSinks["buzz"], "info", "#1", "m", "1")
	w.notify(slices.Concat(goldenSinks["buzz"], []string{"BUZZ_RELAY_URL=ws://relay.example.test"}), "info", "#1", "m", "1")
	w.notify([]string{"DISCORD_BOT_TOKEN=dtok", "PIPELINE_DISCORD_CHANNEL=1/../2"}, "info", "#1", "m", "1")
	for _, want := range []string{"'nak' CLI not found", "relay must be a plain wss:// URL", "channel is not a numeric ID"} {
		if !strings.Contains(w.text.String(), want) {
			t.Errorf("missing %q in %q", want, w.text.String())
		}
	}
	if w.posts != 0 {
		t.Fatalf("%d posts", w.posts)
	}
}

func TestNoticeCommandIsBoundedAndSoft(t *testing.T) {
	w := newNoticeWorld(t)
	late := filepath.Join(w.home, "late")
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"cmd":"sleep 5; echo late > `+late+`","cmd_timeout_s":1}}`)
	w.notify(goldenSinks["slack-webhook"], "info", "#1", "m", "1")
	if w.posts != 1 || w.text.String() != "pipeline-notify: notifications.cmd failed\n" {
		t.Fatalf("%d posts: %s", w.posts, w.text.String())
	}
	if _, err := os.Stat(late); err == nil {
		t.Fatal("the command outlived its limit")
	}
	var internal bytes.Buffer
	e := w.open(func(line string) { fmt.Fprintln(&internal, line) })
	if err := e.notice(t.Context(), bookkeeping.Notice{Name: "info", Ref: "#1", Text: "m"}); !errors.Is(err, errDelivery) {
		t.Fatalf("the driver was not told: %v", err)
	}
}

// The expected rows are what the shell version's formatter printed.
func TestNoticeWrap(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"", []string{""}},
		{"short", []string{"short"}},
		{"one two three four five six seven eight nine ten eleven twelve thirteen", []string{"one two three four five six seven eight nine ten eleven", "twelve thirteen"}},
		{"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", []string{"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", "xxxxxxxxxxxxxx"}},
		{"word word word yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy end", []string{"word word word yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy", "yyyyyyyyyyyyyyyyyyyyyyyyyyy end"}},
		{"a well-known state-of-the-art problem with a long-standing self-explanatory multi-part-name here", []string{"a well-known state-of-the-art problem with a long-standing", "self-explanatory multi-part-name here"}},
		{"the command took a path--which nobody expected--and then the reviewer's comment--ended", []string{"the command took a path--which nobody expected--and then", "the reviewer's comment--ended"}},
		{"tab\there\tand a long line that goes on until it has to wrap somewhere sensible", []string{"tab     here    and a long line that goes on until it has", "to wrap somewhere sensible"}},
		{"nbsp keeps these words together even past the usual width of a row", []string{"nbsp keeps these words together even past the usual width", "of a row"}},
		{"ééééééééééééééééééééééééééééééééééééééééééééééééééééééééé ü漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢", []string{"ééééééééééééééééééééééééééééééééééééééééééééééééééééééééé", "ü漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢漢", "漢漢漢"}},
		{"v0.29.0-rc1 and 2026-12-26 are not split at their hyphens because digits - are not letters", []string{"v0.29.0-rc1 and 2026-12-26 are not split at their hyphens", "because digits - are not letters"}},
		{"https://example.test/a-very-long/path-with-hyphens/that-does-not-fit-on-one-line-of-the-grid/at-all", []string{"https://example.test/a-very-long/path-with-hyphens/that-", "does-not-fit-on-one-line-of-the-grid/at-all"}},
		{"exactly fifty-eight characters wide text that ends on edge.. next", []string{"exactly fifty-eight characters wide text that ends on", "edge.. next"}},
		{"trailing   spaces   inside   the   text   are   kept   within   a line", []string{"trailing   spaces   inside   the   text   are   kept", "within   a line"}},
	} {
		if got := noticeWrap(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("%q\n got %q\nwant %q", tc.text, got, tc.want)
		}
	}
}

// A reply leaves out the title line that its root shows, unless the title holds
// a fence: the line in the message is defused then and the script's own copy is
// not, so it stays. Expected texts are pipeline-notify.sh's.
func TestNoticeReplyKeepsAFencedTitleLine(t *testing.T) {
	const fenced = "`\u200b`\u200b`"
	for _, tc := range []struct{ title, kept string }{
		{"Fix login", ""},
		{"Fix ``login``", ""},
		{"Fix ```sh login", "[#42 Fix " + fenced + "sh login](https://github.com/acme/widget/issues/42)\n\n"},
	} {
		n := noticeData{values: map[string]string{"HEADLINE": "🧪 **QA** — PASS", "SUMMARY": "fine",
			"REF_LINK": "[#42 " + tc.title + "](https://github.com/acme/widget/issues/42)", "PR_LINK": "PR #9"}}
		n.prepare("discord", "qa.md", "${HEADLINE}\n\n${REF_LINK}\n\n${SUMMARY}\n")
		if want := tc.kept + "fine"; n.reply != want {
			t.Errorf("%s: reply %q, want %q", tc.title, n.reply, want)
		}
		if strings.Contains(n.Message, "```") {
			t.Errorf("%s: an open fence in %q", tc.title, n.Message)
		}
	}
}

func TestNoticeJSONMatchesTheScripts(t *testing.T) {
	// A real separator, then the six characters of its escape as plain text.
	const text = "a\u2028b\u2029c \\u2028 \\\\u2029 <&> é 😀, : \x7f"
	for _, tc := range []struct {
		ascii bool
		want  string
	}{
		{false, `{"t": "a` + "\u2028" + `b` + "\u2029" + `c \\u2028 \\\\u2029 <&> é 😀, : ` + "\x7f" + `", "l": ["x", "y"]}`},
		{true, `{"t": "a\u2028b\u2029c \\u2028 \\\\u2029 <&> \u00e9 \ud83d\ude00, : \u007f", "l": ["x", "y"]}`},
	} {
		got := string(noticeJSON(struct {
			T string   `json:"t"`
			L []string `json:"l"`
		}{text, []string{"x", "y"}}, tc.ascii))
		if got != tc.want {
			t.Errorf("ascii=%t\n got %q\nwant %q", tc.ascii, got, tc.want)
		}
	}
}

func TestNoticeTidiesWhatAnEmptyValueLeaves(t *testing.T) {
	for text, want := range map[string]string{
		"a\x1f \n\n\n\nb \u00a0": "a\n\nb", "[ ]( ) · **bold** · [x]()": "**bold**", "· a ·\n · \n[ x ](u) ·": "a\n\n[x](u)",
		"\u2028**  ** kept": "kept", "": "",
	} {
		if got := noticeDialect("", text); got != want {
			t.Errorf("%q = %q, want %q", text, got, want)
		}
	}
	d := noticeData{title: "[](x) *done* [link]() `now`"}
	if got := d.discord("", "").Embeds[0].Title; got != "done link now" {
		t.Errorf("title %q", got)
	}
}
