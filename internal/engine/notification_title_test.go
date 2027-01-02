package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
)

// titleHost answers the reads a live title needs and writes down each one. Any
// other verb fails the test: a notice never writes to the provider.
type titleHost struct {
	t     *testing.T
	repo  string
	issue string
	pull  string
	fail  error
	stall chan struct{} // reads hang on it, whatever their context says

	mu    sync.Mutex
	reads []string
}

func (h *titleHost) serve(verb string, args []string, _ []byte) ([]byte, error) {
	if verb == "resolve-repo" {
		return []byte(h.repo + "\n"), nil
	}
	h.mu.Lock()
	h.reads = append(h.reads, strings.Join(append([]string{verb}, args...), " "))
	h.mu.Unlock()
	if h.stall != nil {
		<-h.stall
	}
	if h.fail != nil {
		return nil, h.fail
	}
	title := h.issue
	switch verb {
	case "view-issue":
	case "view-pr":
		title = h.pull
	default:
		h.t.Errorf("a notice asked for %s %q", verb, args)
	}
	return json.Marshal(map[string]any{"title": title, "body": "not for a notice"})
}

func (h *titleHost) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := slices.Clone(h.reads)
	slices.Sort(seen)
	h.reads = nil
	return seen
}

type hostRefusal struct {
	code int
	text string
}

func (r hostRefusal) Error() string { return r.text }
func (r hostRefusal) ExitCode() int { return r.code }

// titleWorld sends to one local command, so the test sees the whole payload.
type titleWorld struct {
	*noticeWorld
	host *titleHost
	sent string
	diag strings.Builder
}

func newTitleWorld(t *testing.T) *titleWorld {
	w := &titleWorld{noticeWorld: newNoticeWorld(t), host: &titleHost{t: t, repo: "acme/widget", issue: "Fix the login crash", pull: "fix: guard null session"}}
	w.sent = filepath.Join(w.home, "sent")
	w.policy("")
	return w
}

func (w *titleWorld) policy(more string) {
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{`+more+`"notifications":{"cmd":"cat >> '`+w.sent+`'"}}`)
}

func (w *titleWorld) live(env ...string) *Engine {
	w.t.Helper()
	e := w.open(func(line string) { fmt.Fprintln(&w.diag, line) }, append([]string{"PIPELINE_ISSUE_TITLE="}, env...)...)
	nextGate(w.t, e, nextClient(w.host.serve))
	return e
}

func (w *titleWorld) payload() string {
	w.t.Helper()
	data, err := os.ReadFile(w.sent)
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	os.Remove(w.sent)
	return string(data)
}

func (w *titleWorld) cached(kind, num string) string {
	return filepath.Join(w.home, ".cache/talos/meta/acme%2Fwidget."+kind+"."+num)
}

func (w *titleWorld) forget() { os.RemoveAll(filepath.Join(w.home, ".cache")) }

func TestNoticeReadsMissingTitlesOnce(t *testing.T) {
	w := newTitleWorld(t)
	send := func(env ...string) string {
		t.Helper()
		if err := w.live(env...).Notify(t.Context(), "pr-opened", "#42", "PR #9 opened", "42", "", &w.text); err != nil {
			t.Fatal(err)
		}
		return w.payload()
	}
	want := []string{"view-issue 42", "view-pr 9"}
	if got := send(); !strings.Contains(got, "#42 Fix the login crash") || !strings.Contains(got, "fix: guard null session") {
		t.Fatalf("titles missing: %s", got)
	}
	if got := w.host.seen(); !slices.Equal(got, want) {
		t.Fatalf("reads %q, want %q", got, want)
	}
	for kind, num := range map[string]string{"issue": "42", "pr": "9"} {
		if info, err := os.Lstat(w.cached(kind, num)); err != nil || info.Mode() != 0600 {
			t.Errorf("%s cache: %v %v", kind, info, err)
		}
	}
	// The next message, from another process, has them in the private cache.
	if got := send(); !strings.Contains(got, "Fix the login crash") || !strings.Contains(got, "guard null session") || len(w.host.seen()) != 0 {
		t.Fatalf("cached titles not used: %s", got)
	}
	// A stale file is read again, and the caller's own title wins over both.
	old := time.Now().Add(-6 * time.Hour)
	for _, path := range []string{w.cached("issue", "42"), w.cached("pr", "9")} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if got := send("PIPELINE_ISSUE_TITLE=Mine"); !strings.Contains(got, "#42 Mine") {
		t.Fatalf("the caller's title lost: %s", got)
	}
	if got := w.host.seen(); !slices.Equal(got, want[1:]) {
		t.Fatalf("reads %q, want %q", got, want[1:])
	}
	if w.diag.Len() != 0 || w.text.Len() != 0 {
		t.Fatalf("unexpected output: %s%s", w.diag.String(), w.text.String())
	}
}

// Only the operator's own live message on GitHub may reach the provider.
func TestNoticeTitlesStayLocalOutsideALiveMessage(t *testing.T) {
	w := newTitleWorld(t)
	for name, tc := range map[string]struct {
		policy, render string
		env            []string
		event, ref     string
	}{
		"preview":         {render: "slack"},
		"plain preview":   {render: "default"},
		"debug":           {env: []string{"PIPELINE_NOTIFY_DEBUG=1"}},
		"read-only":       {env: []string{"TALOS_RESULT_READONLY=1"}},
		"a stage":         {env: []string{"TALOS_ROLE=developer"}},
		"a dispatch":      {env: []string{"TALOS_DISPATCH_ID=1-1"}},
		"a result":        {env: []string{"TALOS_RESULT_CONTEXT=x"}},
		"filtered":        {policy: `"events":{"enabled":true},`, event: "hidden"},
		"another tracker": {policy: `"vcs":{"provider":"gitlab"},`},
		"a plan file":     {policy: `"vcs":{"provider":"file","file":{"source":{"path":"plan.md"}}},`},
		"no number":       {ref: "backlog"},
	} {
		w.policy(tc.policy)
		if tc.event == "hidden" {
			w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"events":["blocked"],"cmd":"cat > /dev/null"}}`)
		}
		if tc.ref == "" {
			tc.ref = "#42"
		}
		if tc.event == "" || tc.event == "hidden" {
			tc.event = "merged" // also records a milestone, which needs no title
		}
		_ = w.live(tc.env...).Notify(t.Context(), tc.event, tc.ref, "text", tc.ref, tc.render, &w.text)
		if got := w.host.seen(); len(got) != 0 {
			t.Errorf("%s: asked for %q", name, got)
		}
	}
	// With no sink there is nobody to read the title for.
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{}`)
	_ = w.live().Notify(t.Context(), "merged", "#42", "merged PR #9", "42", "", &w.text)
	// Nor does a notice take another repository's title.
	w.policy("")
	w.host.repo = "acme/other"
	_ = w.live().Notify(t.Context(), "merged", "#42", "merged PR #9", "42", "", &w.text)
	// The same name on another host is another repository.
	w.host.repo = "acme/widget"
	cmd := exec.CommandContext(t.Context(), "git", "remote", "set-url", "origin", "https://git.example.test/acme/widget.git")
	cmd.Dir, cmd.Env = w.dir, w.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	w.policy(`"vcs":{"repo":"acme/widget"},`)
	_ = w.live().Notify(t.Context(), "merged", "#42", "merged PR #9", "42", "", &w.text)
	w.policy("")
	_ = w.live("GH_HOST=git.example.test").Notify(t.Context(), "merged", "#42", "merged PR #9", "42", "", &w.text)
	if got := w.host.seen(); len(got) != 0 {
		t.Errorf("asked for %q", got)
	}
	if _, err := os.Stat(filepath.Dir(w.cached("issue", "42"))); err == nil {
		t.Error("a cache directory was made for nothing")
	}
}

func TestNoticeSurvivesAFailedTitleRead(t *testing.T) {
	w := newTitleWorld(t)
	const private = "HTTP 401 for ghp_private at https://user:secret@host.test"
	send := func(e *Engine) {
		t.Helper()
		if err := e.notice(t.Context(), bookkeeping.Notice{Name: "qa", Ref: "#42", Issue: 42, Text: "PASS: PR #9 is good"}); err != nil {
			t.Fatal(err)
		}
		if got := w.payload(); !strings.Contains(got, "is good") || strings.Contains(got, "private") || strings.Contains(got, "secret") {
			t.Fatalf("payload %s", got)
		}
		if w.diag.Len() != 0 {
			t.Fatalf("a courtesy read was reported: %s", w.diag.String())
		}
		if _, err := os.Stat(w.cached("issue", "42")); err == nil {
			t.Fatal("a failed read was cached")
		}
	}
	// An ordinary failure can be another number's success, so the next asks.
	w.host.fail = hostRefusal{1, private}
	e := w.live()
	send(e)
	send(e)
	if got := w.host.seen(); len(got) != 4 {
		t.Fatalf("reads %q", got)
	}
	// A rate limit is not asked again, by any lane of this run.
	w.host.fail = hostRefusal{7, "rate-limited reset=1 " + private}
	send(e)
	w.host.seen()
	lane := *e
	send(&lane)
	if got := w.host.seen(); len(got) != 0 {
		t.Fatalf("asked a limited host for %q", got)
	}
	e.titles.restUntil.Store(0)
	w.host.fail = nil
	for _, title := range []string{"", `{"message":"Not Found"}`, "x \"documentation_url\"", "two\nlines", "cr\rhere", "nul\x00", strings.Repeat("x", 65536), "leaks ghp_private_token"} {
		w.host.issue, w.host.pull = title, title
		e.Env = append(e.Env, "GH_TOKEN=ghp_private_token")
		send(e)
	}
}

// A host that does not answer costs one notice a bounded wait and the next none,
// even where the read ignores its deadline.
func TestNoticeTitleReadIsBounded(t *testing.T) {
	w := newTitleWorld(t)
	before := titleWait
	titleWait = 200 * time.Millisecond
	t.Cleanup(func() { titleWait = before })
	w.host.stall = make(chan struct{})
	t.Cleanup(func() { close(w.host.stall) })
	e := w.live()
	for i, limit := range []time.Duration{3 * time.Second, 3 * time.Second} {
		start := time.Now()
		if err := e.notice(t.Context(), bookkeeping.Notice{Name: "qa", Ref: "#42", Text: "PASS: PR #9 is good"}); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > limit {
			t.Fatalf("notice %d took %s", i, took)
		}
		if got := w.payload(); !strings.Contains(got, "is good") {
			t.Fatalf("notice %d: %s", i, got)
		}
		if got, want := len(w.host.seen()), 2-2*i; got != want {
			t.Fatalf("notice %d: %d reads, want %d", i, got, want)
		}
	}
	if w.diag.Len() != 0 {
		t.Fatal(w.diag.String())
	}
}

// The cache is a shared path: a link or a directory others can write to is
// neither used nor changed, and the notice still gets its title.
func TestNoticeTitleCacheRefusesUnsafePaths(t *testing.T) {
	w := newTitleWorld(t)
	send := func() {
		t.Helper()
		if err := w.live().Notify(t.Context(), "qa", "#42", "PASS: fine", "42", "", &w.text); err != nil {
			t.Fatal(err)
		}
		if got := w.payload(); !strings.Contains(got, "#42 Fix the login crash") {
			t.Fatalf("title missing: %s", got)
		}
		if got := w.host.seen(); !slices.Equal(got, []string{"view-issue 42"}) {
			t.Fatalf("reads %q", got)
		}
	}
	outside := filepath.Join(w.home, "outside")
	w.file(filepath.Join(outside, "acme_widget.issue.42"), "Planted\n")
	meta := filepath.Dir(w.cached("issue", "42"))
	if err := os.MkdirAll(filepath.Dir(meta), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, meta); err != nil {
		t.Fatal(err)
	}
	send()
	if data, err := os.ReadFile(filepath.Join(outside, "acme_widget.issue.42")); err != nil || string(data) != "Planted\n" {
		t.Fatalf("wrote through a link: %q %v", data, err)
	}
	w.forget()
	if err := os.MkdirAll(meta, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(meta, 0777); err != nil {
		t.Fatal(err)
	}
	send()
	if entries, err := os.ReadDir(meta); err != nil || len(entries) != 0 {
		t.Fatalf("wrote to a shared directory: %v %v", entries, err)
	}
	// A planted link in the user's own directory is replaced, not followed.
	if err := os.Chmod(meta, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "acme_widget.issue.42"), w.cached("issue", "42")); err != nil {
		t.Fatal(err)
	}
	send()
	if data, _ := os.ReadFile(filepath.Join(outside, "acme_widget.issue.42")); string(data) != "Planted\n" {
		t.Fatalf("followed a link: %q", data)
	}
	if data, _ := os.ReadFile(w.cached("issue", "42")); string(data) != "Fix the login crash\n" {
		t.Fatalf("cache %q", data)
	}
}

func TestParallelNoticesReadTheirOwnTitles(t *testing.T) {
	w := newTitleWorld(t)
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"cmd":"cat > \"`+w.home+`/sent.$$\""}}`)
	e := w.live()
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		if verb == "resolve-repo" {
			return []byte("acme/widget\n"), nil
		}
		return json.Marshal(map[string]string{"title": "title of " + verb + " " + args[0]})
	}))
	var wg sync.WaitGroup
	for issue := 1; issue <= 8; issue++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lane := *e
			if err := lane.notice(t.Context(), bookkeeping.Notice{Name: "info", Ref: fmt.Sprintf("#%d", issue), Issue: issue, Text: "m"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	files, _ := filepath.Glob(w.home + "/sent.*")
	var got strings.Builder
	for _, file := range files {
		data, _ := os.ReadFile(file)
		got.Write(data)
	}
	for issue := 1; issue <= 8; issue++ {
		if !strings.Contains(got.String(), fmt.Sprintf("#%d title of view-issue %[1]d", issue)) {
			t.Errorf("issue %d has no title or another's", issue)
		}
	}
}
