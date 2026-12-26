package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/projectmap"
)

func TestCheckoutRegistrationIsOperatorOnly(t *testing.T) {
	home, dir, other := t.TempDir(), t.TempDir(), t.TempDir()
	env := []string{"TALOS_HOME=" + home, "HOME=" + home, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "PATH=/usr/bin:/bin"}
	for root, name := range map[string]string{dir: "first", other: "second"} {
		git := func(args ...string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "git", args...)
			cmd.Dir, cmd.Env = root, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(string(out), err)
			}
		}
		git("init", "-q", "--template=", "-b", "main")
		git("remote", "add", "origin", "https://github.com/example/"+name+".git")
		policy := `{"vcs":{"repo":"example/` + name + `","provider":"github-api"},"agents":{"model":"` + name + `-model"}}`
		if err := os.WriteFile(filepath.Join(root, "talos.pipeline.json"), []byte(policy), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "talos.pipeline.json")
		git("-c", "user.email=local@example.invalid", "-c", "user.name=Local", "commit", "-qm", "test")
	}
	env = append(env, "PIPELINE_CONFIG="+filepath.Join(dir, "talos.pipeline.json"), "PIPELINE_REPO=example/first")
	d := &dashboard{host: "127.0.0.1:48124", localhost: "localhost:48124", session: token(), bootstrap: token()}
	if err := d.initSettings(t.Context(), Options{Dir: dir, Env: env, AllowWrites: true}); err != nil {
		t.Fatal(err)
	}
	request := func(path, csrf string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		var buf bytes.Buffer
		if body != nil {
			method = "POST"
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, "http://"+d.host+path, &buf)
		r.RemoteAddr = "127.0.0.1:45678"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+d.host)
		r.Header.Set("X-CSRF-Token", csrf)
		if csrf != "" {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: status %d, want %d", path, w.Code, status)
		}
		return w
	}
	token := d.info.CSRF
	add := map[string]string{"path": other}
	request("/api/projects", "", nil, 403)
	request("/api/projects/add", "wrong", add, 403)
	d.info.Writable = false
	request("/api/projects/add", token, add, 403)
	d.info.Writable = true
	request("/api/projects/add", token, map[string]string{"path": home}, 422)
	request("/api/projects/add", token, add, 200)
	page := request("/api/projects", token, nil, 200).Body.String()
	if !strings.Contains(page, "example/second") || strings.Contains(page, other) || strings.Contains(page, home) {
		t.Fatal("missing slug or private path leaked", page)
	}
	path := "/maps/example/second"
	request(path, "", nil, 403)
	live := request(path, token, nil, 200)
	if !strings.Contains(live.Header().Get("Content-Security-Policy"), "script-src 'nonce-") || live.Header().Get("X-Talos-Live-Map") != "1" {
		t.Fatal("live page lacks script pin")
	}
	if !strings.Contains(request("/api/settings/project/example/second", token, nil, 200).Body.String(), "second-model") {
		t.Fatal("checkout pointers crossed projects")
	}
	entries, err := projectmap.Entries(home)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "maps", entries["example/second"].File)
	if got:=request("/map/"+filepath.Base(file),token,nil,200);got.Header().Get("X-Talos-Live-Map")!="1"||!strings.Contains(got.Body.String(),"example/second"){
		t.Fatal("the registered bookmark did not render its live project")
	}
	request("/map/unregistered.html", token, nil, 404)
	for _, route := range []string{"/api/maps", path} {
		w := httptest.NewRecorder()
		d.readOnly(w, httptest.NewRequest("GET", "http://access.invalid"+route, nil))
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "example/second") || strings.Contains(body, "/settings") || strings.Contains(body, home) || strings.Contains(body, other) || strings.Contains(body, "?t=") {
			t.Fatalf("unsafe or missing remote map: %s %d", route, w.Code)
		}
	}
	canonical, err := filepath.EvalSymlinks(other)
	if err != nil {
		t.Fatal(err)
	}
	if log, err := d.projectLog(t.Context(), "example/second"); err != nil || log != filepath.Join(canonical, ".git", "talos", "events.jsonl") {
		t.Fatalf("wrong selected project log: %q: %v", log, err)
	}
	request("/api/events/example/missing", token, nil, 404)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "talos.pipeline.json"), file); err != nil {
		t.Fatal(err)
	}
	request(path, token, nil, 404)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	const legacy = `<script>window.legacy=true</script>`
	if err := os.WriteFile(file, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(request(path, token, nil, 200).Body.String(), legacy) {
		t.Fatal("published raw file instead of native template")
	}
	if err := os.Rename(other, other+"-offline"); err != nil {
		t.Fatal(err)
	}
	saved := request(path, token, nil, 200)
	if !strings.Contains(saved.Header().Get("Content-Security-Policy"), "sandbox;") || saved.Body.String() != legacy || saved.Header().Get("X-Talos-Live-Map") != "" {
		t.Fatal("offline map received live privileges")
	}
	if err := os.Rename(other+"-offline", other); err != nil {
		t.Fatal(err)
	}
	request("/api/projects/forget", token, map[string]string{"slug": "example/second"}, 200)
	request(path, token, nil, 404)
	if _, err := os.Stat(filepath.Join(other, "talos.pipeline.json")); err != nil {
		t.Fatal("checkout removed on forget", err)
	}
}
