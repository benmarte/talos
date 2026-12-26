package dashboard

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

func TestRejectNonLoopbackBind(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, addr := range []string{":0", "0.0.0.0:0", "[::1]:0", "localhost:0", "127.0.0.2:0", "127.0.0.1:http"} {
		if err := Serve(ctx, addr, "", io.Discard, Options{}); err == nil {
			t.Errorf("accepted bind address %q", addr)
		}
	}
}

func TestAccessBoundary(t *testing.T) {
	d := &dashboard{host: "127.0.0.1:7410", localhost: "localhost:7410", bootstrap: token(), session: token()}
	home:=t.TempDir()
	if err:=d.initSettings(t.Context(),Options{Dir:home,Env:[]string{"TALOS_HOME="+home,"HOME="+home,"GIT_CONFIG_NOSYSTEM=1"}});err!=nil{t.Fatal(err)}
	get := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://"+d.host+path, nil)
		r.RemoteAddr = "127.0.0.1:53000"
		return r
	}
	check := func(r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s: got HTTP %d, want %d", r.Method, r.URL.Path, w.Code, want)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Error("missing privacy headers")
		}
		if w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), d.bootstrap) || strings.Contains(w.Body.String(), d.session) {
			t.Error("response exposed a credential")
		}
	}
	for _, path := range []string{"/", "/api/events", "/?t=wrong", "/api/events?t=" + d.bootstrap, "/?t=" + d.bootstrap + "&t=second"} {
		check(get(path), http.StatusForbidden)
	}
	r := get("/")
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.bootstrap})
	check(r, http.StatusForbidden)
	for _, path := range []string{"/?t=" + d.bootstrap, "/", "/api/events"} {
		r := get(path)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		r.Host = "attacker.example:7410"
		check(r, http.StatusForbidden)
		r.Host = "127.0.0.1:7409"
		check(r, http.StatusForbidden)
		r.Host = d.host
		r.Header.Set("Origin", "http://127.0.0.1:7409")
		check(r, http.StatusForbidden)
		r.Header.Set("Origin", "http://"+d.host)
		r.Header.Add("Origin", "http://127.0.0.1:7409")
		check(r, http.StatusForbidden)
		r.Header.Del("Origin")
		r.RemoteAddr = "192.0.2.1:53000"
		check(r, http.StatusForbidden)
	}
	r = get("/")
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
	r.Host = d.localhost
	r.Header.Set("Origin", "http://"+d.localhost)
	check(r, http.StatusOK)
	r.Method = http.MethodPost
	check(r, http.StatusMethodNotAllowed)
	r = get("/api/events")
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
	for _, v := range [][]string{{"ok", "again"}, {"x\nevent: forged"}, {"a b"}, {strings.Repeat("x", 257)}} {
		r.Header[http.CanonicalHeaderKey("Last-Event-ID")] = v
		check(r, http.StatusBadRequest)
	}
}

func TestEventFramingAndPrivacy(t *testing.T) {
	var b strings.Builder
	for _, id := range []string{"x\revent: forged", "x\n\ndata: injected", "x\x00y", "", strings.Repeat("a", 257)} {
		if err := writeUpdate(&b, events.Update{ID: id}); err == nil || b.Len() != 0 {
			t.Fatal("unsafe event ID reached the stream")
		}
	}
	if err := writeUpdate(&b, events.Update{Reset: true}); err != nil || b.String() != "id: \nevent: reset\ndata: {}\n\n" {
		t.Fatalf("reset did not clear the browser cursor: %q (%v)", b.String(), err)
	}
	b.Reset()
	event := events.Event{
		"event": "stage_start", "issue": 7, "tokens": 0, "pr": nil,
		"repo": "owner/project", "ts": "2026-12-26T11:30:00Z", "dispatch_id": "2-1",
		"runner": "ghp_sensitive", "model": "provider/sk-sensitive", "run_id": "github_pat_sensitive",
		"summary": "private text", "details": "private text", "stage": "qa\r\nevent: reset\n\ndata: <script>",
		"role": []string{"private"}, "verdict": map[string]any{"token": "private"},
		"duration_s": "private", "attempt": json.Number("0\n\ndata: private"), "secret": "private",
	}
	if err := writeUpdate(&b, events.Update{ID: "a:2/+", Event: event}); err != nil {
		t.Fatal(err)
	}
	data, ok := strings.CutPrefix(b.String(), "id: a:2/+\nevent: stage\ndata: ")
	if !ok || !strings.HasSuffix(data, "\n\n") || strings.ContainsAny(strings.TrimSuffix(data, "\n\n"), "\r\n") {
		t.Fatalf("unsafe framing: %q", b.String())
	}
	want := events.Event{
		"event": "stage_start", "issue": float64(7), "tokens": float64(0), "pr": nil,
		"repo": "owner/project", "ts": "2026-12-26T11:30:00Z", "dispatch_id": "2-1",
	}
	var got events.Event
	if err := json.Unmarshal([]byte(data), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("unexpected or unsafe data: %q", data)
	}
}

func TestBootstrapReplayResumeAndShutdown(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"event":"stage_start","stage":"qa","issue":7,"summary":"private"}
{"event":"qa","issue":7,"verdict":"PASS","tokens":0}
`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	reader, writer := io.Pipe()
	opt := Options{Dir: t.TempDir(), Env: []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}}
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		err := Serve(ctx, "127.0.0.1:0", logPath, writer, opt)
		writer.CloseWithError(err)
		done <- err
	}()
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(strings.TrimSuffix(strings.TrimPrefix(line, "ui="), "\n"))
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "0" || u.Path != "/" {
		t.Fatal("expected local bootstrap URL")
	}
	boot := u.Query().Get("t")
	if key, err := hex.DecodeString(boot); err != nil || len(key) != 32 || u.RawQuery != "t="+boot {
		t.Fatal("expected only a 256-bit bootstrap credential in the query")
	}
	client := &http.Client{
		Timeout:       4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	res, err := client.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" || len(res.Cookies()) != 1 ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("expected private redirect to clean URL")
	}
	cookie := res.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Value == "" || cookie.Value == boot {
		t.Fatal("invalid session cookie")
	}
	stream := func(after string) io.ReadCloser {
		t.Helper()
		origin := "http://" + u.Host
		r, err := http.NewRequest(http.MethodGet, origin+"/api/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(cookie)
		r.Header.Set("Origin", origin)
		if after != "" {
			r.Header.Set("Last-Event-ID", after)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
			res.Body.Close()
			t.Fatalf("expected event stream, got HTTP %d", res.StatusCode)
		}
		return res.Body
	}
	read := func(r *bufio.Reader, want string) string {
		t.Helper()
		var id string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(line, boot) || strings.Contains(line, cookie.Value) || strings.Contains(line, "private") {
				t.Fatal("credential or private journal data in stream")
			}
			if s, ok := strings.CutPrefix(line, "id: "); ok {
				id = strings.TrimSpace(s)
			}
			if s, ok := strings.CutPrefix(line, "data: "); ok {
				var e events.Event
				if json.Unmarshal([]byte(s), &e) != nil || id == "" || e["event"] != want {
					t.Fatalf("expected %s with cursor, got %q", want, line)
				}
				return id
			}
		}
	}
	first := stream("")
	defer first.Close()
	id := read(bufio.NewReader(first), "stage_start")
	first.Close()
	live := stream(id)
	defer live.Close()
	r := bufio.NewReader(live)
	if read(r, "qa") == id {
		t.Fatal("resume cursor did not advance")
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(f, "{\"event\":\"merged\",\"issue\":7}\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	read(r, "merged")
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked on an idle stream")
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatalf("stream did not drain cleanly: %v", err)
	}
}

func TestClientCancellationStopsIdleHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{logPath: path, session: token()}
	returned := make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		d.ServeHTTP(w, r)
	}))
	d.host = s.Listener.Addr().String()
	s.Start()
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
	client := s.Client()
	client.Timeout = 3 * time.Second
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream not established: HTTP %d", res.StatusCode)
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("handler still waiting after client cancellation")
	}
}
