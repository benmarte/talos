package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/projectmap"
)

// On macOS the fleet view lists no checkout under home, so a new project
// comes from the folder chooser or a typed path. Both add it, from Documents
// too, and its card is shown, on every platform.
func TestAddsAProjectByChooserOrTypedPath(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	talos := filepath.Join(home, "talos")
	env := []string{"HOME=" + home, "TALOS_HOME=" + talos, "TALOS_FLEET_DIR=off", "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES=" + home}
	d := &dashboard{host: "127.0.0.1:48125", localhost: "localhost:48125", session: token(), bootstrap: token()}
	if err := d.initSettings(t.Context(), Options{Dir: t.TempDir(), Env: env, AllowWrites: true}); err != nil {
		t.Fatal(err)
	}
	checkout := func(name string) string {
		t.Helper()
		path := filepath.Join(home, "Documents", name)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q", "--template=", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/" + name + ".git"}} {
			cmd := exec.CommandContext(t.Context(), "git", args...)
			cmd.Dir, cmd.Env = path, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(string(out), err)
			}
		}
		return path
	}
	picked, typed := checkout("picked"), checkout("typed")

	serve := func(method, route, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+d.host+route, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:45678"
		if method == "POST" {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "http://"+d.host)
			r.Header.Set("X-CSRF-Token", d.info.CSRF)
		}
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		return w
	}
	fleet := func() string {
		t.Helper()
		w := serve("GET", "/", "")
		if w.Code != 200 {
			t.Fatalf("GET /: HTTP %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	add := func(path, slug string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"path": path})
		w := serve("POST", "/add", string(body))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"slug":"`+slug+`"`) {
			t.Fatalf("add %s: HTTP %d %s", path, w.Code, w.Body)
		}
	}

	// The panel offers the chooser and the path field, and lists neither
	// checkout although both sit under home.
	page := fleet()
	if !strings.Contains(page, `id="browse-btn"`) || !strings.Contains(page, `name="path"`) {
		t.Fatalf("the fleet view lacks the chooser or the path field")
	}
	if runtime.GOOS == "darwin" && (strings.Contains(page, `id="suggest"`) || strings.Contains(page, picked) || strings.Contains(page, typed)) {
		t.Errorf("the fleet view on macOS lists a checkout under home")
	}

	// The chooser runs only when asked, and its answer is what Add takes.
	chosen := 0
	oldChoose := chooseFolder
	t.Cleanup(func() { chooseFolder = oldChoose })
	chooseFolder = func(*dashboard, context.Context) (string, error) { chosen++; return picked, nil }
	if chosen != 0 {
		t.Fatal("drawing the fleet view opened the chooser")
	}
	w := serve("POST", "/choose-folder", `{}`)
	var answer struct {
		OK   bool   `json:"ok"`
		Path string `json:"path"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.OK || answer.Path != picked || chosen != 1 {
		t.Fatalf("choose-folder: HTTP %d %s, chooser opened %d times", w.Code, w.Body, chosen)
	}
	add(answer.Path, "acme/picked")
	add(typed, "acme/typed")

	entries, err := projectmap.Entries(talos)
	if err != nil {
		t.Fatal(err)
	}
	for slug, root := range map[string]string{"acme/picked": picked, "acme/typed": typed} {
		if entries[slug].Root != root {
			t.Errorf("registry %s = %q, want %q", slug, entries[slug].Root, root)
		}
		if page := fleet(); !strings.Contains(page, `data-project="`+slug+`"`) {
			t.Errorf("the fleet view has no card for %s", slug)
		}
	}
}
