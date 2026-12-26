package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteUserLayer(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	global := filepath.Join(home, "talos.pipeline.json")
	project := filepath.Join(repo, "talos.pipeline.json")
	opt := Options{Dir: repo, Env: []string{"TALOS_HOME=" + home, "PIPELINE_CONFIG=" + project}}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Invalid when read as a listener; neither of these layers is authoritative.
	write(project, `{"dashboard":{"remote":true}}`)
	write(global, `{"projects":{"org/repo":{"dashboard":{"remote":true}}}}`)
	if port, stop, err := startRemote(t.Context(), opt, 7410, nil); err != nil || port != 0 || stop != nil {
		t.Fatal("untrusted layer influenced remote listener")
	}
	const valid = `{"dashboard":{"remote":{"port":7411,"team":"my-team","aud":" app ","emails":[" Owner@Example.Invalid "]}}}`
	write(global, valid)
	cfg, err := loadRemote(opt, 7410)
	if err != nil || cfg == nil || cfg.port != 7411 || cfg.audience != "app" || !cfg.emails["owner@example.invalid"] || cfg.certs.String() != "https://my-team.cloudflareaccess.com/cdn-cgi/access/certs" {
		t.Fatalf("invalid normalized remote configuration: %v", err)
	}
	for _, replace := range [][2]string{
		{"7411", "7410"}, {"7411", "1023"}, {"7411", "65536"}, {"7411", "7411.0"}, {"7411", `"7411"`},
		{"my-team", "other.example"}, {"my-team", "-invalid"}, {" app ", " "}, {`[" Owner@Example.Invalid "]`, `[]`},
		{`"port"`, `"certs_url":"http://keys.invalid","port"`}, {`"port"`, `"certs_url":"file://host/path","port"`},
	} {
		write(global, strings.Replace(valid, replace[0], replace[1], 1))
		if _, err := loadRemote(opt, 7410); err == nil {
			t.Errorf("accepted %q", replace[1])
		}
	}
	write(global, valid)
	if err := os.Chmod(global, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRemote(opt, 7410); err == nil {
		t.Error("trusted writable user file")
	}
	if err := os.Remove(global); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(project, global); err != nil {
		t.Fatal(err)
	}
	write(project, valid)
	if _, err := loadRemote(opt, 7410); err == nil {
		t.Error("followed user file symlink into project")
	}
}

func TestAccessReadOnlyBoundary(t *testing.T) {
	f := offlineAccess(t)
	jwt := f.sign(t, accessTestHeader, nil)
	h := f.gate.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header) != 0 {
			t.Error("forwarded client headers")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	check := func(method, path string, want int, assertions ...string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: "local"})
		r.Header.Set("X-Talos-Token", "bootstrap")
		r.Header.Set("Authorization", "Bearer local")
		for _, assertion := range assertions {
			r.Header.Add("CF-Access-JWT-Assertion", assertion)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: status %d, want %d; headers %v", method, path, w.Code, want, w.Header())
		}
	}
	for _, path := range []string{"/", "/api/events", "/api/fleet", "/api/maps", "/map/example.html", "/maps/org/repo","/style.css","/live.js","/app.js","/menus.js","/ui.js","/alive","/favicon.svg","/changed?page=%2F"} {
		check("GET", path, 403)
		check("GET", path, 403, jwt, jwt)
		check("GET", path, 204, jwt)
		check("POST", path, 404, jwt)
	}
	for _, path := range []string{"/settings", "/api/session", "/api/settings/global", "/api/events/org/repo", "/api/projects", "/shutdown", "/stop-lane", "/folders", "/map/org/repo", "/map/../page.html", "/maps/../secret", "/assets/app.js"} {
		check("GET", path, 403)
		check("GET", path, 404, jwt)
		check("POST", path, 404, jwt)
	}
	check("GET", "/?t=bootstrap", 403, jwt)
	check("GET","/changed?page=%2F&t=bootstrap",403,jwt)
	check("GET","/changed?page=%2F&page=another",403,jwt)
	check("GET", "/api/events?", 403, jwt)
	check("HEAD", "/", 404, jwt)
}
