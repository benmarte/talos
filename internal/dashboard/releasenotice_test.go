package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/releasecheck"
	"github.com/benmarte/talos/internal/settings"
)

// releaseServer answers the releases request with one stable release per tag,
// or with a server error when there is none.
func releaseServer(t *testing.T, tags ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(tags) == 0 {
			w.WriteHeader(500)
			return
		}
		parts := make([]string, len(tags))
		for i, tag := range tags {
			parts[i] = `{"tag_name":"` + tag + `","draft":false,"prerelease":false}`
		}
		w.Write([]byte("[" + strings.Join(parts, ",") + "]"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// waitRelease joins the background release check. It asserts the method through
// an interface so a tree without it still compiles and fails on an assertion.
func waitRelease(d *dashboard) {
	if w, ok := any(d).(interface{ releaseWait() }); ok {
		w.releaseWait()
	}
}

// noticeDash is a dashboard on home that runs the given release ("" for a
// build that cannot be compared) and asks srv for the latest one.
func noticeDash(t *testing.T, home string, writable bool, running, url string, later time.Duration) *dashboard {
	t.Helper()
	d := &dashboard{host: "127.0.0.1:32015", localhost: "localhost:32015", session: token()}
	env := []string{"TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	if err := d.initSettings(t.Context(), Options{Dir: t.TempDir(), Env: env, AllowWrites: writable}); err != nil {
		t.Fatal(err)
	}
	d.releases = &releasecheck.Checker{Home: home, URL: url, Now: func() time.Time { return time.Now().Add(later) }}
	d.build = &buildIdentity{ID: "Talos build-" + running + "-id", Release: running}
	t.Cleanup(func() { waitRelease(d) }) // runs before the caller's home and fixture server go
	return d
}

func (d *dashboard) fetch(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(method, "http://"+d.host+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:9999"
	r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+d.host)
		r.Header.Set(settings.CSRFHeader, d.info.CSRF)
	}
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestReleaseNotice(t *testing.T) {
	const notes = "https://github.com/benmarte/talos/releases/tag/v0.31.0"
	for _, tc := range []struct {
		name, running string
		tags          []string
		want          bool
	}{
		{"AC7 newer release", "v0.30.0", []string{"v0.31.0"}, true},
		{"AC7 same release", "v0.31.0", []string{"v0.31.0"}, false},
		{"AC7 running a newer build", "v0.32.0", []string{"v0.31.0"}, false},
		{"AC7 incomparable build", "", []string{"v0.31.0"}, false},
		{"AC7 unknown check", "v0.30.0", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			d := noticeDash(t, home, true, tc.running, releaseServer(t, tc.tags...).URL, 0)
			d.releases.Refresh(t.Context())
			for _, path := range []string{"/", "/global"} {
				code, page := d.fetch(t, "GET", path, "")
				if code != 200 {
					t.Fatalf("GET %s = %d", path, code)
				}
				if got := strings.Count(page, `class="release-notice"`); (got == 1) != tc.want || got > 1 {
					t.Errorf("%s has %d notices, want %v", path, got, tc.want)
				}
				if tc.want {
					for _, part := range []string{"Talos v0.31.0 available", "Running v0.30.0", `href="` + notes + `"`, "docs/upgrade.md", `aria-label="Dismiss`} {
						if !strings.Contains(page, part) {
							t.Errorf("%s notice lacks %q", path, part)
						}
					}
				}
			}
		})
	}
}

func TestReleaseNoticeAccessBoundary(t *testing.T) {
	home := t.TempDir()
	d := noticeDash(t, home, true, "v0.30.0", releaseServer(t, "v0.31.0").URL, 0)
	d.releases.Refresh(t.Context())
	secret := []string{"release-notice", "v0.30.0", "build-v0.30.0-id", "Latest stable release"}
	for name, serve := range map[string]func(w http.ResponseWriter, r *http.Request){
		"AC8 viewer and public fleet pages": func(w http.ResponseWriter, r *http.Request) { d.fleetPage(w, r, true) },
		"AC8 local public page":             func(w http.ResponseWriter, r *http.Request) { d.ServeHTTP(w, r) }, // no key
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://"+d.host+"/", nil)
			r.RemoteAddr = "127.0.0.1:9999"
			w := httptest.NewRecorder()
			serve(w, r)
			for _, s := range secret {
				if strings.Contains(w.Body.String(), s) {
					t.Errorf("page carries %q", s)
				}
			}
		})
	}
}

func TestReleaseNoticeDismissal(t *testing.T) {
	home := t.TempDir()
	srv := releaseServer(t, "v0.31.0")
	d := noticeDash(t, home, true, "v0.30.0", srv.URL, 0)
	d.releases.Refresh(t.Context())
	if _, page := d.fetch(t, "GET", "/", ""); !strings.Contains(page, `class="release-notice"`) {
		t.Fatal("AC9 no notice before dismissing")
	}
	if code, _ := d.fetch(t, "POST", "/release/dismiss", `{"release":"v0.31.0"}`); code/100 != 2 {
		t.Fatalf("AC9 dismiss = %d", code)
	}
	again := noticeDash(t, home, true, "v0.30.0", srv.URL, 0) // a new server, the same home
	for _, dd := range []*dashboard{d, again} {
		if _, page := dd.fetch(t, "GET", "/", ""); strings.Contains(page, `class="release-notice"`) {
			t.Error("AC9 a dismissed release shows again")
		}
	}
	waitRelease(d)
	waitRelease(again) // no background check may write the cache after this point
	later := noticeDash(t, home, true, "v0.30.0", releaseServer(t, "v0.32.0", "v0.31.0").URL, 48*time.Hour)
	later.releases.Refresh(t.Context())
	if _, page := later.fetch(t, "GET", "/", ""); !strings.Contains(page, "Talos v0.32.0 available") {
		t.Error("AC9 the next release does not show")
	}
	t.Run("AC9 a read-only server refuses", func(t *testing.T) {
		home := t.TempDir()
		ro := noticeDash(t, home, false, "v0.30.0", srv.URL, 0)
		if code, _ := ro.fetch(t, "POST", "/release/dismiss", `{"release":"v0.31.0"}`); code/100 == 2 {
			t.Errorf("AC9 read-only dismiss = %d", code)
		}
		if entries, _ := filepath.Glob(filepath.Join(home, "release*")); len(entries) != 0 {
			t.Errorf("AC9 read-only server recorded %v", entries)
		}
	})
}

func TestReleaseSettings(t *testing.T) {
	for _, tc := range []struct {
		name, running, config string
		tags                  []string
		dismiss               bool
		want                  []string
	}{
		{"AC10 comparable build", "v0.30.0", "", []string{"v0.31.0"}, false, []string{"build-v0.30.0-id", "v0.31.0"}},
		{"AC10 incomparable build", "", "", []string{"v0.31.0"}, false, []string{"Talos build--id", "v0.31.0"}},
		{"AC10 after dismissal", "v0.30.0", "", []string{"v0.31.0"}, true, []string{"build-v0.30.0-id", "v0.31.0"}},
		{"AC10 unknown latest", "v0.30.0", "", nil, false, []string{"build-v0.30.0-id", "unknown"}},
		{"AC10 checks disabled", "v0.30.0", `{"dashboard":{"release_check":false}}`, []string{"v0.31.0"}, false, []string{"build-v0.30.0-id", "checks disabled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.config != "" {
				if err := os.WriteFile(filepath.Join(home, "talos.pipeline.json"), []byte(tc.config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			d := noticeDash(t, home, true, tc.running, releaseServer(t, tc.tags...).URL, 0)
			d.releases.Refresh(t.Context())
			if tc.dismiss {
				d.fetch(t, "POST", "/release/dismiss", `{"release":"v0.31.0"}`)
			}
			_, page := d.fetch(t, "GET", "/global", "")
			for _, part := range append([]string{"Running build", "Latest stable release"}, tc.want...) {
				if !strings.Contains(page, part) {
					t.Errorf("AC10 settings page lacks %q", part)
				}
			}
		})
	}
}

func TestReleaseCheckNeverBlocksAPage(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
	}))
	t.Cleanup(srv.Close)
	d := noticeDash(t, t.TempDir(), true, "v0.30.0", srv.URL, 0)
	t.Cleanup(func() { close(release) }) // runs before the fixture's wait, so the joined check can finish
	t.Run("AC11 a page returns while the fetch is blocked", func(t *testing.T) {
		start := time.Now()
		code, page := d.fetch(t, "GET", "/", "")
		if took := time.Since(start); code != 200 || took > 3*time.Second || strings.Contains(page, `class="release-notice"`) {
			t.Fatalf("page = %d in %v with a blocked fetch", code, took)
		}
		for deadline := time.Now().Add(3 * time.Second); hits.Load() == 0 && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		if hits.Load() == 0 {
			t.Error("the check never started in the background")
		}
	})
}

func TestReleaseCheckIsJoinable(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`[{"tag_name":"v0.31.0","draft":false,"prerelease":false}]`))
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	d := noticeDash(t, home, true, "v0.30.0", srv.URL, 0)
	t.Run("AC12 the wait covers the page-load check", func(t *testing.T) {
		d.fetch(t, "GET", "/", "")
		waitRelease(d)
		if tag, ok := d.releases.Latest(); !ok || tag != "v0.31.0" {
			t.Errorf("AC12 latest = %q, %v after the wait", tag, ok)
		}
		if n := hits.Load(); n != 1 {
			t.Errorf("AC12 fixture hits = %d, want 1", n)
		}
		if tmp, _ := filepath.Glob(filepath.Join(home, "release-check.json.*")); len(tmp) != 0 {
			t.Errorf("AC12 temp files left: %v", tmp)
		}
	})
}
