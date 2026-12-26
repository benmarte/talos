package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/benmarte/talos/internal/settings"
)

func TestSettingsSessionAndScope(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	env := []string{"HOME=" + home, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	cmd := exec.CommandContext(t.Context(), "git", "init", "-q", "--template=", root)
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(home, "talos.pipeline.json")
	project := filepath.Join(root, "talos.pipeline.json")
	for file, contents := range map[string]string{
		global:  `{"agents":{"model":"global-model"},"notifications":{"slack":{"webhook":"never-print-this-literal"}}}`,
		project: `{"vcs":{"repo":"example/widget"},"agents":{"model":"repo-model"}}`,
	} {
		if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(edit bool) *dashboard {
		d := &dashboard{host: "127.0.0.1:48123", localhost: "localhost:48123", session: token(), bootstrap: token()}
		if err := d.initSettings(t.Context(), Options{Dir: root, Env: env, AllowWrites: edit}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	request := func(d *dashboard, path, session, csrf string, data []byte, want int) []byte {
		t.Helper()
		method := "GET"
		if data != nil {
			method = "POST"
		}
		r := httptest.NewRequest(method, "http://"+d.host+path, bytes.NewReader(data))
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("Origin", "http://"+d.host)
		r.Header.Set(settings.CSRFHeader, csrf)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: session})
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, w.Code, want)
		}
		for _, private := range []string{d.session, d.bootstrap, "never-print-this-literal"} {
			if bytes.Contains(w.Body.Bytes(), []byte(private)) {
				t.Fatal("private value escaped in " + path)
			}
		}
		return w.Body.Bytes()
	}
	d := start(true)
	for _, path := range []string{"/api/session", "/settings", "/api/settings/global", "/api/settings/json?file=global", "/api/settings/project/example/widget"} {
		request(d, path, "", "", nil, 403)
	}
	var session sessionInfo
	if err := json.Unmarshal(request(d, "/api/session", d.session, "", nil, 200), &session); err != nil || session.Project != "example/widget" || !session.Writable || session.CSRF == "" {
		t.Fatal("wrong project or missing writable session")
	}
	check := func(path, model string) settings.View {
		t.Helper()
		var view settings.View
		if err := json.Unmarshal(request(d, "/api/settings/"+path, d.session, "", nil, 200), &view); err != nil {
			t.Fatal(err)
		}
		for _, key := range view.Keys {
			if key.Key == "agents.model" && key.Effective == model {
				return view
			}
		}
		t.Fatalf("%s: missing effective model %s; problems=%v", path, model, view.Problems)
		return view
	}
	check("project/example/widget", "repo-model")
	view := check("global", "global-model")
	ref := view.Files["global"]
	draft, err := json.Marshal(settings.SaveRequest{Files: []settings.FileDraft{{File: "global", Path: ref.Path, SHA256: ref.SHA256, Changes: []settings.Change{{Op: "set", Key: "agents.model", Value: json.RawMessage(`"new-model"`)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	ro := start(false)
	request(ro, "/api/settings/save", ro.session, ro.info.CSRF, draft, 403)
	request(d, "/api/settings/save", d.session, ro.info.CSRF, draft, 403)
	request(d, "/api/settings/save", ro.session, session.CSRF, draft, 403)
	request(d, "/api/settings/json/check", d.session, session.CSRF, draft, 200)
	check("global", "global-model")
	request(d, "/api/settings/save", d.session, session.CSRF, draft, 200)
	request(d, "/api/settings/save", d.session, session.CSRF, draft, 409)
	check("global", "new-model")
	check("project/example/widget", "repo-model")
}
