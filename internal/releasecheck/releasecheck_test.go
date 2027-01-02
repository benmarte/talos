package releasecheck

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// fixture serves body with status and counts and records every request.
type fixture struct {
	srv  *httptest.Server
	hits atomic.Int32
	last atomic.Pointer[http.Request]
}

func serve(t *testing.T, status int, body string) *fixture {
	t.Helper()
	f := &fixture{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.last.Store(r)
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func releases(t *testing.T, rs ...release) string {
	t.Helper()
	b, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVersionOrdering(t *testing.T) {
	for _, tc := range []struct {
		name, running, latest string
		want                  bool
	}{
		{"AC1 newer", "v0.30.0", "v0.31.0", true},
		{"AC1 v0.10.0 is newer than v0.9.0", "v0.9.0", "v0.10.0", true},
		{"AC1 older is not newer", "v0.10.0", "v0.9.0", false},
		{"AC1 same is not newer", "v0.30.0", "v0.30.0", false},
		{"AC1 running prerelease is older than its release", "v0.31.0-rc.1", "v0.31.0", true},
		{"AC1 release is not older than its prerelease", "v0.31.0", "v0.31.0-rc.1", false},
		{"AC1 malformed latest", "v0.30.0", "bogus", false},
		{"AC1 empty running", "", "v0.31.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Newer(tc.running, tc.latest); got != tc.want {
				t.Errorf("Newer(%q, %q) = %v, want %v", tc.running, tc.latest, got, tc.want)
			}
		})
	}
	t.Run("AC1 drafts and prereleases are ignored whatever the order", func(t *testing.T) {
		f := serve(t, 200, releases(t, release{Tag: "v0.99.0", Draft: true}, release{Tag: "v0.32.0-rc.1", Prerelease: true}, release{Tag: "v0.9.0"}, release{Tag: "v0.31.0"}))
		c := &Checker{Home: t.TempDir(), URL: f.srv.URL}
		c.Refresh(t.Context())
		if tag, ok := c.Latest(); !ok || tag != "v0.31.0" {
			t.Errorf("Latest = %q %v, want v0.31.0", tag, ok)
		}
	})
}

func TestFailuresLeaveStateUnknown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"AC2 server error", 500, "oops"},
		{"AC2 forbidden rate limit", 403, `{"message":"API rate limit exceeded"}`},
		{"AC2 too many requests", 429, `[]`},
		{"AC2 invalid json", 200, "not json"},
		{"AC2 empty body", 200, ""},
		{"AC2 no stable release", 200, releases(t, release{Tag: "v1.0.0-rc.1", Prerelease: true})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serve(t, tc.status, tc.body)
			c := &Checker{Home: t.TempDir(), URL: f.srv.URL}
			c.Refresh(t.Context())
			if tag, ok := c.Latest(); ok {
				t.Errorf("state is %q, want unknown", tag)
			}
		})
	}
	t.Run("AC2 offline", func(t *testing.T) {
		f := serve(t, 200, "[]")
		f.srv.Close()
		c := &Checker{Home: t.TempDir(), URL: f.srv.URL}
		c.Refresh(t.Context())
		if _, ok := c.Latest(); ok {
			t.Error("offline reported a release")
		}
	})
	t.Run("AC2 timeout returns within the deadline", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
		defer srv.Close()
		defer close(release)
		c := &Checker{Home: t.TempDir(), URL: srv.URL, Timeout: 100 * time.Millisecond}
		start := time.Now()
		c.Refresh(t.Context())
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("Refresh took %v with a 100ms timeout", took)
		}
		if _, ok := c.Latest(); ok {
			t.Error("a timeout reported a release")
		}
	})
}

func TestRequestsAreBounded(t *testing.T) {
	home, now := t.TempDir(), time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	f := serve(t, 200, releases(t, release{Tag: "v0.31.0"}))
	a := &Checker{Home: home, URL: f.srv.URL, Now: clock}
	b := &Checker{Home: home, URL: f.srv.URL, Now: clock}
	for range 3 {
		a.Refresh(t.Context())
	}
	b.Refresh(t.Context())
	if got := f.hits.Load(); got != 1 {
		t.Errorf("AC3 %d requests for repeated checks and a second checker, want 1", got)
	}
	if tag, ok := b.Latest(); !ok || tag != "v0.31.0" {
		t.Errorf("AC3 second checker did not share the cache: %q %v", tag, ok)
	}
	now = now.Add(23 * time.Hour)
	a.Refresh(t.Context())
	if got := f.hits.Load(); got != 1 {
		t.Errorf("AC3 a check after 23h made a request (%d)", got)
	}
	now = now.Add(2 * time.Hour)
	b.Refresh(t.Context())
	if got := f.hits.Load(); got != 2 {
		t.Errorf("AC3 a check after 25h made %d requests in all, want 2", got)
	}
	t.Run("AC3 a failed check also waits a day", func(t *testing.T) {
		bad := serve(t, 500, "")
		c := &Checker{Home: t.TempDir(), URL: bad.srv.URL, Now: clock}
		c.Refresh(t.Context())
		c.Refresh(t.Context())
		if got := bad.hits.Load(); got != 1 {
			t.Errorf("AC3 %d requests after a failure, want 1", got)
		}
	})
	t.Run("AC3 disabled makes no request", func(t *testing.T) {
		off := serve(t, 200, "[]")
		c := &Checker{Home: t.TempDir(), URL: off.srv.URL, Enabled: func() bool { return false }}
		c.Refresh(t.Context())
		if got := off.hits.Load(); got != 0 {
			t.Errorf("AC3 %d requests while disabled", got)
		}
	})
}

func TestRequestIsPublicAndPlain(t *testing.T) {
	t.Run("AC4 the request is a plain GET of the fixed public URL", func(t *testing.T) {
		if URL != "https://api.github.com/repos/benmarte/talos/releases" {
			t.Errorf("URL = %q", URL)
		}
		home := t.TempDir()
		f := serve(t, 200, releases(t, release{Tag: "v0.31.0"}))
		(&Checker{Home: home, URL: f.srv.URL}).Refresh(t.Context())
		r := f.last.Load()
		if r == nil {
			t.Fatal("no request was made")
		}
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.Path != "/" {
			t.Errorf("request = %s %s", r.Method, r.URL.RequestURI())
		}
		for _, h := range []string{"Authorization", "Cookie", "Referer", "Origin"} {
			if v := r.Header.Get(h); v != "" {
				t.Errorf("header %s = %q", h, v)
			}
		}
		for name, values := range r.Header {
			for _, v := range values {
				if strings.Contains(v, home) {
					t.Errorf("header %s carries the home path", name)
				}
			}
		}
	})
}
