package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// noticeProject is a checkout whose only sink is a local command. It writes
// down each payload and cannot reach a network.
func noticeProject(t *testing.T) string {
	t.Helper()
	worktreeFixture(t)
	sent := filepath.Join(t.TempDir(), "sent")
	wtWrite(t, "talos.pipeline.json", `{"base_branch":"main","vcs":{"provider":"github-api","repo":"example/widget"},"notifications":{"events":["blocked","merged"],"cmd":"cat >> '`+sent+`'; echo >> '`+sent+`'"}}`)
	return sent
}

func notify(t *testing.T, want int, stdin *os.File, args ...string) (string, string) {
	t.Helper()
	var out, diag bytes.Buffer
	if code := runNotify(t.Context(), args, stdin, &out, &diag); code != want {
		t.Fatalf("notify %q: exit %d, want %d, stderr %q", args, code, want, diag.String())
	}
	return out.String(), diag.String()
}

func payloads(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func pipeWith(t *testing.T, text string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	_, err = w.WriteString(text)
	if closed := w.Close(); err != nil || closed != nil {
		t.Fatal(err, closed)
	}
	return r
}

func TestNotifyRender(t *testing.T) {
	sent := noticeProject(t)
	for _, platform := range []string{"slack", "discord", "teams", "buzz", "default"} {
		out, diag := notify(t, 0, nil, "--render", platform, "pr-opened", "PR #9", "ready to look at")
		if !strings.Contains(out, "ready to look at") || diag != "" {
			t.Errorf("%s: stdout %q, stderr %q", platform, out, diag)
		}
	}
	if out, _ := notify(t, 0, nil, "--render"); !strings.Contains(out, "Sample message body for template preview.") {
		t.Errorf("bare preview: %q", out)
	}
	if out, _ := notify(t, 0, pipeWith(t, "from stdin\n\n"), "--render", "buzz", "info", "#7", "-"); !strings.Contains(out, "from stdin") {
		t.Errorf("preview of stdin: %q", out)
	}
	out, diag := notify(t, 2, nil, "--render", "pager", "info", "#7", "text")
	if want := "pipeline-notify: --render: unknown platform 'pager' (slack|discord|teams|buzz|default)\n"; out != "" || diag != want {
		t.Errorf("unknown platform: stdout %q, stderr %q", out, diag)
	}
	if got := payloads(t, sent); got != "" {
		t.Fatalf("a preview was sent: %q", got)
	}
}

func TestNotifySendsToTheConfiguredCommand(t *testing.T) {
	sent := noticeProject(t)
	notify(t, 0, nil, "qa", "#7", "not subscribed")
	if got := payloads(t, sent); got != "" {
		t.Fatalf("sent a filtered event: %q", got)
	}
	notify(t, 0, nil, "blocked", "#7", "needs a person", "thread-1")
	got := payloads(t, sent)
	for _, want := range []string{`"event": "blocked"`, `"ref": "#7"`, "needs a person", `"thread_key": "thread-1"`, `"repo": "example/widget"`, `"issue": 7`} {
		if !strings.Contains(got, want) {
			t.Errorf("payload lacks %s: %q", want, got)
		}
	}
	t.Setenv("TALOS_RESULT_READONLY", "1")
	notify(t, 0, nil, "blocked", "#7", "from a restricted stage")
	if payloads(t, sent) != got {
		t.Fatal("a restricted stage sent a notice")
	}
}

func TestNotifyMessageFromStdin(t *testing.T) {
	sent := noticeProject(t)
	notify(t, 0, pipeWith(t, "line \"one\"\nline $HOME\n\n"), "merged", "PR #9", "-")
	if got := payloads(t, sent); !strings.Contains(got, `line \"one\"\nline $HOME`) {
		t.Fatalf("message changed on the way: %q", got)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if _, diag := notify(t, 0, null, "--render", "slack", "info", "#7", "-"); diag != "" {
		t.Fatalf("empty stdin refused: %q", diag)
	}
	shut := pipeWith(t, "")
	shut.Close()
	before := payloads(t, sent)
	if _, diag := notify(t, 0, shut, "merged", "PR #9", "-"); !strings.Contains(diag, "needs text on stdin") || payloads(t, sent) != before {
		t.Fatalf("closed stdin: %q", diag)
	}
}

// noticeHost is GitHub as a live title read sees it. It has no answer to a write
// or to another repository.
type noticeHost struct {
	mu    sync.Mutex
	reads []string
	down  bool
}

func (h *noticeHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/example/widget/")
	h.reads = append(h.reads, r.Method+" "+path)
	if !ok || r.Method != http.MethodGet || r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer offline-fixture" {
		return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
	}
	status, body := 200, `{"number":7,"title":"Greet the caller","state":"closed","labels":[]}`
	switch {
	case h.down:
		status, body = 502, `{"title":"private provider text"}`
	case path == "issues/7/comments":
		body = `[]`
	case path == "pulls/9":
		body = `{"number":9,"title":"feat: greet","state":"open","labels":[]}`
	case path != "issues/7":
		status, body = 404, `{"message":"Not Found"}`
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestNotifyAsksForTitlesOnlyWhenItSends(t *testing.T) {
	sent := noticeProject(t)
	host := &noticeHost{}
	http.DefaultTransport = host // restored by worktreeFixture
	t.Setenv("XDG_RUNTIME_DIR", "")
	for _, platform := range []string{"slack", "default"} {
		if out, _ := notify(t, 0, nil, "--render", platform, "merged", "#7", "merged PR #9"); strings.Contains(out, "Greet") {
			t.Errorf("preview with a live title: %q", out)
		}
	}
	t.Setenv("PIPELINE_NOTIFY_DEBUG", "1")
	notify(t, 0, nil, "merged", "#7", "merged PR #9")
	t.Setenv("PIPELINE_NOTIFY_DEBUG", "")
	notify(t, 0, nil, "qa", "#7", "not subscribed")
	t.Setenv("TALOS_ROLE", "developer")
	notify(t, 0, nil, "merged", "#7", "merged PR #9")
	t.Setenv("TALOS_ROLE", "")
	if len(host.reads) != 0 || strings.Contains(payloads(t, sent), "Greet") {
		t.Fatalf("asked GitHub for %q", host.reads)
	}
	host.down = true
	if out, diag := notify(t, 0, nil, "merged", "#7", "merged PR #9"); out+diag != "" || strings.Contains(payloads(t, sent), "private") {
		t.Fatalf("a failed title read showed: %q %q", out, diag)
	}
	host.down, host.reads = false, nil
	if out, diag := notify(t, 0, nil, "merged", "#7", "merged PR #9"); out+diag != "" {
		t.Fatalf("stdout %q, stderr %q", out, diag)
	}
	got := payloads(t, sent)
	if !strings.Contains(got, "Greet the caller") || !strings.Contains(got, "feat: greet") {
		t.Fatalf("no titles: %s", got)
	}
	slices.Sort(host.reads)
	if want := []string{"GET issues/7", "GET issues/7/comments", "GET pulls/9"}; !slices.Equal(host.reads, want) {
		t.Fatalf("reads %q, want %q", host.reads, want)
	}
	// Without a credential there is no read, and the cache still serves.
	host.reads = nil
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", "/usr/bin:/bin")
	notify(t, 0, nil, "merged", "#7", "merged PR #9")
	notify(t, 0, nil, "merged", "#8", "merged PR #10")
	if got := strings.Count(payloads(t, sent), "Greet the caller"); got != 2 || len(host.reads) != 0 {
		t.Fatalf("%d payloads with the title, reads %q", got, host.reads)
	}
}

// A notice is never the reason that a pipeline stops.
func TestNotifyNeverFailsTheCaller(t *testing.T) {
	sent := noticeProject(t)
	config, err := os.ReadFile("talos.pipeline.json")
	if err != nil {
		t.Fatal(err)
	}
	wtWrite(t, "talos.pipeline.json", strings.Replace(string(config), "cat >>", "exit 9; cat >>", 1))
	if _, diag := notify(t, 0, nil, "blocked", "#7", "private words"); !strings.Contains(diag, "pipeline-notify: ") || strings.Contains(diag, "private words") {
		t.Errorf("failing command: %q", diag)
	}
	wtWrite(t, "talos.pipeline.json", `{"notifications":`)
	notify(t, 0, nil, "blocked", "#7", "text")
	wtWrite(t, "talos.pipeline.json", string(config))
	outside := t.TempDir()
	wtWrite(t, filepath.Join(outside, "talos.pipeline.json"), string(config))
	t.Chdir(outside)
	if _, diag := notify(t, 0, nil, "blocked", "#7", "text"); !strings.Contains(diag, "nothing sent") {
		t.Errorf("outside a checkout: %q", diag)
	}
	if got := payloads(t, sent); got != "" {
		t.Fatalf("sent anyway: %q", got)
	}
}

func TestNotifyTemplateKeepsSecretsLiteral(t *testing.T) {
	noticeProject(t)
	const key = "SLACK_BOT_TOKEN"
	t.Setenv(key, "synthetic-private-value")
	wtWrite(t, "talos.pipeline.json", `{"base_branch":"main","vcs":{"provider":"github-api","repo":"example/widget"},"notifications":{"templates_dir":"notices"}}`)
	if err := os.Mkdir("notices", 0o700); err != nil {
		t.Fatal(err)
	}
	wtWrite(t, "notices/blocked.md", "Custom $REF $MSG $"+key+" ${HOME} $$5\n")
	out, _ := notify(t, 0, nil, "--render", "default", "blocked", "#7", "words")
	if !strings.Contains(out, "Custom #7 words $"+key+" ${HOME} $5") || strings.Contains(out, "synthetic") {
		t.Fatalf("template: %q", out)
	}
}

func TestNotifyFromTheCommandLine(t *testing.T) {
	sent := noticeProject(t)
	before := os.Stdin
	os.Stdin = pipeWith(t, "piped words\n")
	defer func() { os.Stdin = before }()
	invoke(t, 0, "notify", "blocked", "#7", "-")
	if got := payloads(t, sent); !strings.Contains(got, "piped words") {
		t.Fatalf("payload %q", got)
	}
}
