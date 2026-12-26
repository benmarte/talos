package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The operator repairs the user file from the local pages, so an unreadable one
// must not stop them. It never opens the remote listener.
func TestBrokenUserFileKeepsLocalPages(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "talos.pipeline.json")
	opt := Options{Dir: home, AllowWrites: true, Env: []string{"TALOS_HOME=" + home, "HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}}
	remote := func(text string, mode os.FileMode) error {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		port, stop, err := startRemote(t.Context(), opt, 7410, nil)
		if port != 0 || stop != nil {
			t.Fatal("opened a remote listener")
		}
		return err
	}
	const valid = `{"dashboard":{"remote":{"port":7411,"team":"my-team","aud":"app","emails":["owner@example.invalid"]}}}`
	if err := remote(valid, 0666); err != nil {
		t.Errorf("a writable user file stops the local pages: %v", err)
	}
	if err := remote(strings.Replace(valid, "7411", "80", 1), 0600); err == nil {
		t.Error("a bad listener was accepted")
	}
	if err := remote(`{"dashboard":`, 0600); err != nil {
		t.Errorf("a broken user file stops the local pages: %v", err)
	}

	d := &dashboard{host: "127.0.0.1:48125", localhost: "localhost:48125", session: token(), bootstrap: token()}
	if err := d.initSettings(t.Context(), opt); err != nil {
		t.Fatal(err)
	}
	fleet := func() string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "http://"+d.host+"/", nil)
		r.RemoteAddr = "127.0.0.1:53001"
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("Fleet: HTTP %d", w.Code)
		}
		return w.Body.String()
	}
	if page := fleet(); !strings.Contains(page, `<p class="banner">`) || !strings.Contains(page, "unreadable") || !strings.Contains(page, `data-files="{}"`) {
		t.Error("Fleet does not say that the user file is broken")
	}
	if err := os.WriteFile(file, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if page := fleet(); strings.Contains(page, `<p class="banner">`) || !strings.Contains(page, "talos.pipeline.json&#34;, &#34;sha256&#34;: ") {
		t.Error("Fleet lost the file reference its drafts are checked against")
	}
}
