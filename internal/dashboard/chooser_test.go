package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #1746: the chooser stays open while the person looks for a folder. The
// server's deadlines are cut to a fraction of the pick here, as 15 s and 5 s are
// a fraction of a real one.
func TestFolderChooserOutlastsServerDeadlines(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "TALOS_HOME=" + filepath.Join(home, "talos"), "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	d := &dashboard{session: token(), bootstrap: token()}
	srv := httptest.NewUnstartedServer(d)
	d.host = srv.Listener.Addr().String()
	d.localhost = "localhost:" + strings.TrimPrefix(d.host, "127.0.0.1:")
	if err := d.initSettings(t.Context(), Options{Dir: t.TempDir(), Env: env, AllowWrites: true}); err != nil {
		t.Fatal(err)
	}
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 150*time.Millisecond, 150*time.Millisecond
	srv.Start()
	defer srv.Close()

	type pick struct {
		path string
		err  error
	}
	answer := make(chan pick, 1)
	gone := make(chan error, 1)
	old := chooseFolder
	t.Cleanup(func() { chooseFolder = old })
	chooseFolder = func(_ *dashboard, ctx context.Context) (string, error) {
		select {
		case <-time.After(700 * time.Millisecond): // the person is still looking
		case <-ctx.Done():
			gone <- ctx.Err()
			return "", ctx.Err()
		}
		p := <-answer
		return p.path, p.err
	}
	post := func(ctx context.Context) (int, string, error) {
		r, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/choose-folder", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", srv.URL)
		r.Header.Set("X-CSRF-Token", d.info.CSRF)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		res, err := srv.Client().Do(r)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res.StatusCode, string(body), err
	}
	for _, tc := range []struct{ name, picked string }{
		{"a slow pick, spaces and Unicode", "/Users/me/My Projects/wïdget ✓"},
		{"cancelled", ""},
	} {
		answer <- pick{path: tc.picked}
		code, body, err := post(t.Context())
		var got struct {
			OK   bool    `json:"ok"`
			Path *string `json:"path"`
		}
		if err != nil || code != 200 || json.Unmarshal([]byte(body), &got) != nil || !got.OK || got.Path == nil || *got.Path != tc.picked {
			t.Fatalf("%s: HTTP %d %q %v", tc.name, code, body, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "talos", "maps", "index.json")); !os.IsNotExist(err) {
		t.Error("choosing a folder registered a project")
	}
	// Leaving the page ends the request, and the dialog with it.
	ctx, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	if _, _, err := post(ctx); err == nil {
		t.Fatal("a cancelled request got an answer")
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the chooser stayed open after the page left")
	}
}
