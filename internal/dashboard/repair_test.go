package dashboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/settings"
)

// broken settings, and the file that a repair writes
var brokenCheckouts = []struct{ name, user, project, repair string }{
	{"the project file is not JSON", "", `{"vcs": `, "project"},
	{"the project file asks for a profile that is not there", "", `{"vcs":{"provider":"github","repo":"acme/widget"},"agents":{"runner":"claude","profile":"nope","profiles":{"a":{"runner":"claude"}}}}`, "project"},
	{"the user file asks for a profile that is not there", `{"agents":{"runner":"claude","profile":"nope","profiles":{"a":{"runner":"claude"}}}}`, `{"vcs":{"provider":"github","repo":"acme/widget"}}`, "global"},
}

const repaired = `{"vcs":{"provider":"github","repo":"acme/widget"}}`

// unlisted takes the fixture's checkout out of the project list.
func (f *liveFixture) unlisted(user, project string) {
	f.t.Helper()
	f.write(filepath.Join(f.home, "maps", "index.json"), `{}`)
	if user != "" {
		f.write(filepath.Join(f.home, "talos.pipeline.json"), user)
	}
	f.write(filepath.Join(f.root, "talos.pipeline.json"), project)
}

func repairBody(t *testing.T, file, path, text string, extra ...map[string]any) string {
	t.Helper()
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changes := append([]map[string]any{}, extra...)
	if text != "" {
		changes = append(changes, map[string]any{"op": "replace", "text": text})
	}
	body, err := json.Marshal(map[string]any{"project": "acme/widget", "files": []any{map[string]any{
		"file": file, "path": path, "sha256": fmt.Sprintf("%x", sha256.Sum256(old)), "changes": changes}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// A checkout that is in no list opens in the local editor, which repairs it.
func TestRepairUnlistedCheckout(t *testing.T) {
	for _, tc := range brokenCheckouts {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFixture(t)
			f.unlisted(tc.user, tc.project)
			f.userFile()
			f.write(filepath.Join(f.home, "settings.lock"), "") // a save takes it before it looks at anything
			// Nothing is saved while a run goes on.
			for _, dir := range []string{filepath.Join(f.home, "run-control"), filepath.Join(f.root, ".git", "talos", "lanes")} {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
			origin, client := f.serve(true)
			page := func(path string, want int) string {
				t.Helper()
				text, _ := f.ask(client, "GET", origin+path, want, "", nil)
				return text
			}
			var session sessionInfo
			if err := json.Unmarshal([]byte(page("/api/session", 200)), &session); err != nil || session.Project != "acme/widget" {
				t.Fatalf("session: %+v, %v", session.Project, err)
			}
			fleet := page("/", 200)
			for _, want := range []string{"This checkout was not added to the list", `<a href="/project/acme/widget">Repair them</a>`, "this checkout, not in the list"} {
				if !strings.Contains(fleet, want) {
					t.Errorf("Fleet lacks %q", want)
				}
			}
			for _, path := range []string{"/project/acme/widget", "/json?project=acme%2Fwidget", "/json"} {
				if text := page(path, 200); !strings.Contains(text, filepath.Join(f.root, "talos.pipeline.json")) {
					t.Errorf("%s does not name the project file", path)
				}
			}
			page("/project/acme/other", 404)

			file := filepath.Join(f.root, "talos.pipeline.json")
			text := repaired
			if tc.repair == "global" {
				file, text = filepath.Join(f.home, "talos.pipeline.json"), `{"agents":{"runner":"claude","profile":"a","profiles":{"a":{"runner":"claude"}}}}`
			}
			good := http.Header{"Origin": {origin}, "Content-Type": {"application/json"}, http.CanonicalHeaderKey(settings.CSRFHeader): {session.CSRF}}
			but := func(key, value string) http.Header {
				h := good.Clone()
				h.Del(key)
				if value != "" {
					h.Set(key, value)
				}
				return h
			}
			body := repairBody(t, tc.repair, file, text)
			before := snapshot(t, f.root, f.home)
			stranger := &http.Client{Transport: &http.Transport{Proxy: nil}}
			defer stranger.CloseIdleConnections()
			for _, path := range []string{"/json/check", "/save"} {
				f.ask(client, "POST", origin+path, 403, body, but(settings.CSRFHeader, ""))
				f.ask(client, "POST", origin+path, 403, body, but(settings.CSRFHeader, "wrong"))
				f.ask(client, "POST", origin+path, 403, body, but("Origin", "https://evil.invalid"))
				f.ask(stranger, "POST", origin+path, 403, body, good)
			}
			f.ask(stranger, "GET", origin+"/project/acme/widget", 403, "", nil)
			// The remote's name is no proof of which projects.<slug> section is
			// this checkout's, so none is written under it.
			mine := repairBody(t, "global", f.userFile(), "", map[string]any{"op": "set", "key": "projects.acme/widget.agents.model", "value": "m"})
			if answer, _ := f.ask(client, "POST", origin+"/save", 422, mine, good); !strings.Contains(answer, "not in the project list yet") {
				t.Errorf("a section under a guessed name: %s", answer)
			}
			if now := snapshot(t, f.root, f.home); now != before {
				t.Errorf("a refused request changed a file\n%s\n%s", before, now)
			}

			answer, _ := f.ask(client, "POST", origin+"/json/check", 200, body, good)
			var checked struct {
				OK     bool  `json:"ok"`
				Errors []any `json:"errors"`
			}
			if err := json.Unmarshal([]byte(answer), &checked); err != nil || len(checked.Errors) != 0 {
				t.Errorf("check: %s", answer)
			}
			if now := snapshot(t, f.root, f.home); now != before {
				t.Error("a check changed a file")
			}
			f.ask(client, "POST", origin+"/save", 200, body, good)
			if data, _ := os.ReadFile(file); strings.TrimSpace(string(data)) != text {
				t.Errorf("saved %q", data)
			}
			if _, err := checkoutConfig(t.Context(), f.root, f.env); err != nil {
				t.Errorf("still broken: %v", err)
			}
			if fleet = page("/", 200); !strings.Contains(fleet, "is not in the list yet") {
				t.Error("Fleet does not say that the repaired checkout can be added")
			}
			f.ask(client, "POST", origin+"/add", 200, `{"path":"`+f.root+`"}`, good)
			if fleet = page("/", 200); strings.Contains(fleet, "not in the list") {
				t.Error("Fleet still calls the added checkout unlisted")
			}
			f.ask(client, "POST", origin+"/save", 200, repairBody(t, "global", f.userFile(), "", map[string]any{"op": "set", "key": "projects.acme/widget.agents.model", "value": "m"}), good)
		})
	}
}

func (f *liveFixture) userFile() string {
	path := filepath.Join(f.home, "talos.pipeline.json")
	if _, err := os.Stat(path); err != nil {
		f.write(path, `{}`)
	}
	return path
}

// Neither the read-only page nor the remote one opens, repairs or mentions it.
func TestUnlistedCheckoutStaysReadOnly(t *testing.T) {
	for _, tc := range brokenCheckouts[:2] {
		t.Run(tc.name, func(t *testing.T) {
			f := newLiveFixture(t)
			f.unlisted("", tc.project)
			f.remote("Authorization")
			origin, local := f.serve(false)
			away := &http.Client{Transport: &http.Transport{Proxy: nil}}
			defer away.CloseIdleConnections()
			signed := http.Header{"Authorization": {"Bearer " + f.jwt(nil)}}
			remote := fmt.Sprintf("http://127.0.0.1:%d", f.port)
			body := repairBody(t, "project", filepath.Join(f.root, "talos.pipeline.json"), repaired)
			before := snapshot(t, f.root)
			refused := func(client *http.Client, method, address string, headers http.Header) {
				t.Helper()
				r, err := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(map[bool]string{true: body}[method == "POST"]))
				if err != nil {
					t.Fatal(err)
				}
				r.Header = headers.Clone()
				res, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != 403 && res.StatusCode != 404 {
					t.Errorf("%s %s: HTTP %d", method, address, res.StatusCode)
				}
			}
			for _, v := range []struct {
				base    string
				client  *http.Client
				headers http.Header
			}{{origin, local, http.Header{}}, {remote, away, signed}} {
				fleet, _ := f.ask(v.client, "GET", v.base+"/", 200, "", v.headers)
				if strings.Contains(fleet, "This checkout") || strings.Contains(fleet, "Repair") || controls.MatchString(fleet) {
					t.Errorf("%s offers the repair", v.base)
				}
				for _, path := range []string{"/project/acme/widget", "/json", "/json?project=acme%2Fwidget", "/api/settings/project/acme/widget"} {
					if v.base == origin && strings.HasPrefix(path, "/api/") {
						continue // a signed-in local reader may read settings, as before
					}
					refused(v.client, "GET", v.base+path, v.headers)
				}
				for _, path := range []string{"/save", "/json/check", "/api/settings/save", "/api/settings/json/check"} {
					h := v.headers.Clone()
					h.Set("Content-Type", "application/json")
					h.Set("Origin", v.base)
					refused(v.client, "POST", v.base+path, h)
				}
			}
			if snapshot(t, f.root) != before {
				t.Error("a read-only page changed a file")
			}
		})
	}
}

func TestUnlistedCheckoutNames(t *testing.T) {
	f := newLiveFixture(t)
	home := filepath.Join(f.home, "talos.pipeline.json")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir, cmd.Env = f.root, f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v %s", args, err, out)
		}
	}
	// Another folder has the name already: the page would be that project's.
	f.unlisted("", `{"vcs": `)
	f.write(filepath.Join(f.home, "maps", "index.json"), `{"acme/widget":{"root":"/nowhere/else","file":"acme-widget.html"}}`)
	if p := unlistedProject(t.Context(), home, f.root, "", f.env); p != nil {
		t.Errorf("took a listed project's name: %+v", p)
	}
	f.write(filepath.Join(f.home, "maps", "index.json"), `{}`)
	for remote, want := range map[string]string{
		"git@example.invalid:acme/widget.git":                      "acme/widget",
		"https://user:pa55word@example.invalid/acme/widget.git/":   "acme/widget",
		"https://pa55word@example.invalid/widget":                  "example.invalid/widget",
		"https://example.invalid/acme/wid%20get?token=pa55word":    "acme/wid-20get",
		"https://example.invalid/org/project/_git/widget#pa55word": "_git/widget",
		"https://example.invalid/../..":                            "",
		"":                                                         filepath.Base(f.root),
	} {
		git("remote", "remove", "origin")
		if remote != "" {
			git("remote", "add", "origin", remote)
		} else {
			git("remote", "add", "other", "https://example.invalid/a/b")
		}
		p := unlistedProject(t.Context(), home, f.root, "", f.env)
		if want == "" && p != nil || want != "" && (p == nil || p.Slug != want || !p.Guessed) {
			t.Errorf("%q: %+v, want %q", remote, p, want)
		}
		if remote == "" {
			git("remote", "add", "origin", "https://example.invalid/x/y")
		}
		if want == "" {
			continue
		}
		if slug := projectmap.OriginSlug(t.Context(), f.root, f.env); strings.Contains(slug, "pa55word") {
			t.Errorf("%q shows the password", slug)
		}
	}
	if slug := projectmap.OriginSlug(t.Context(), f.home, f.env); slug != "" {
		t.Errorf("a folder in no checkout is %q", slug)
	}

	// The terminal gets the reason, and the editor opens on the broken project.
	var why []string
	opt := Options{Dir: f.root, Env: f.env, AllowWrites: true, SettingsPage: true, repair: "/project/acme/widget", Warn: func(err error) { why = append(why, err.Error()) }}
	opt.refreshCheckout(t.Context())
	if len(why) != 1 || !strings.Contains(why[0], "project talos.pipeline.json is not") {
		t.Errorf("warnings: %q", why)
	}
	var out bytes.Buffer
	if err := opt.announce(&out, "127.0.0.1:1", "x"); err != nil || !strings.HasPrefix(out.String(), "settings=http://127.0.0.1:1/project/acme/widget?t=") {
		t.Errorf("announced %q, %v", out.String(), err)
	}
	f.write(filepath.Join(f.home, "maps", "index.json"), `{"acme/widget":{"root":"`+f.root+`"}}`)
	why = nil
	opt.refreshCheckout(t.Context())
	if len(why) != 0 {
		t.Errorf("a listed checkout: %q", why)
	}
}
