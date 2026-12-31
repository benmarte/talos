package dashboard

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	postForm    = regexp.MustCompile(`(?s)<form method="post" action="([^"]*)">(.*?)</form>`)
	hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)
)

// press sends a form of a served page as a browser does: the hidden fields it
// was served with and the Origin that the page's own Referrer-Policy leaves. A
// form under no-referrer goes out with "Origin: null" (Fetch, "append a request
// Origin header"); a script's fetch() does not, so only the forms notice.
func (f *liveFixture) press(client *http.Client, page, action, holds string, want int) (string, http.Header) {
	f.t.Helper()
	at, err := url.Parse(page)
	if err != nil {
		f.t.Fatal(err)
	}
	text, headers := f.ask(client, "GET", page, 200, "", nil)
	origin := at.Scheme + "://" + at.Host
	switch policy := headers.Get("Referrer-Policy"); policy {
	case "same-origin", "strict-origin", "origin":
	default:
		f.t.Errorf("%s: its forms are sent under Referrer-Policy %q", at.Path, policy)
		origin = "null"
	}
	if csp := headers.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self'") {
		f.t.Errorf("%s: the browser would not send its forms: %s", at.Path, csp)
	}
	for _, form := range postForm.FindAllStringSubmatch(text, -1) {
		if form[1] != action || !strings.Contains(form[2], holds) {
			continue
		}
		fields := url.Values{}
		for _, field := range hiddenInput.FindAllStringSubmatch(form[2], -1) {
			fields.Add(field[1], html.UnescapeString(field[2]))
		}
		return f.ask(client, "POST", at.Scheme+"://"+at.Host+action, want, fields.Encode(),
			http.Header{"Origin": {origin}, "Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Mode": {"navigate"}})
	}
	f.t.Fatalf("%s has no form for %s with %s", at.Path, action, holds)
	return "", nil
}

func TestProfileFormGoesToTheProjectPage(t *testing.T) {
	f := newLiveFixture(t)
	origin, local := f.serve(true)
	local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	profile := func() any {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(f.home, "talos.pipeline.json"))
		if os.IsNotExist(err) {
			return nil
		}
		var file struct {
			Projects map[string]struct{ Agents struct{ Profile any } }
		}
		if err != nil || json.Unmarshal(data, &file) != nil {
			t.Fatalf("user file: %s, %v", data, err)
		}
		return file.Projects["acme/widget"].Agents.Profile
	}
	for _, path := range []string{"/map/acme-widget.html", "/project/acme/widget"} {
		if text, headers := f.press(local, origin+path, "/profile", `data-switch-profile="slow"`, 409); !strings.Contains(text, "in flight") && !strings.Contains(text, "run") || !strings.HasPrefix(headers.Get("Content-Type"), "text/plain") {
			t.Errorf("%s: the refusal during a run says %q", path, text)
		}
	}
	if profile() != nil {
		t.Fatal("a refused switch wrote the user file")
	}
	id := strings.Repeat("a", 32)
	for _, path := range []string{filepath.Join(f.root, ".git", "talos", "lanes", "1.json"), filepath.Join(f.home, "run-control", "active", id)} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for path, name := range map[string]string{"/map/acme-widget.html": "slow", "/project/acme/widget": "quick"} {
		if _, headers := f.press(local, origin+path, "/profile", `data-switch-profile="`+name+`"`, 303); headers.Get("Location") != "/project/acme/widget" {
			t.Errorf("%s: goes to %q after the switch", path, headers.Get("Location"))
		}
		if got := profile(); got != name {
			t.Errorf("%s: the user file holds %v, not %s", path, got, name)
		}
	}
	// What the policy is for stays: a form that does not say where it is from,
	// or says somewhere else, changes nothing, and gets a word to read.
	before := snapshot(t, f.home, f.root)
	for _, from := range []string{"null", "https://example.invalid", ""} {
		headers := http.Header{"Origin": {from}, "Content-Type": {"application/x-www-form-urlencoded"}}
		if from == "" {
			delete(headers, "Origin")
		}
		for path, body := range map[string]string{"/profile": "project=acme%2Fwidget&profile=slow", "/shutdown": ""} {
			if text, _ := f.ask(local, "POST", origin+path, 403, body, headers); text != "forbidden\n" {
				t.Errorf("POST %s from %q: %q", path, from, text)
			}
		}
	}
	if snapshot(t, f.home, f.root) != before {
		t.Error("a refused form changed a file")
	}
	for _, path := range []string{"/map/unlisted.html", "/project/acme/missing", "/nothing"} {
		if text, _ := f.ask(local, "GET", origin+path, 404, "", nil); text != "not found\n" {
			t.Errorf("GET %s: %q", path, text)
		}
	}
}

func TestTurnOffFormGetsItsAnswer(t *testing.T) {
	f := newLiveFixture(t)
	origin, local := f.serve(true)
	text, headers := f.press(local, origin+"/", "/shutdown", ">", 200)
	if !strings.Contains(text, "<p>Dashboard turned off. Start it again with talos ui.</p>") || !strings.HasPrefix(headers.Get("Content-Type"), "text/html") {
		t.Errorf("the answer to Turn off: %q", text)
	}
	if _, err := os.Stat(filepath.Join(f.home, "ui.stopped")); err != nil {
		t.Errorf("the stop is not remembered: %v", err)
	}
	for range 100 {
		if _, err := local.Get(origin + "/alive"); err != nil {
			return
		}
	}
	t.Error("the server still answers")
}

func TestPagesWithoutFormsSendNoReferrer(t *testing.T) {
	f := newLiveFixture(t)
	origin, local := f.serve(false)
	for _, path := range []string{"/", "/map/acme-widget.html"} {
		page, headers := f.ask(local, "GET", origin+path, 200, "", nil)
		if headers.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(headers.Get("Content-Security-Policy"), "form-action 'none'") || postForm.MatchString(page) {
			t.Errorf("%s: a page that only shows is served like the editor's", path)
		}
	}
}

func TestBrokenProjectListSaysSo(t *testing.T) {
	f := newLiveFixture(t)
	origin, local := f.serve(true)
	var session sessionInfo
	text, _ := f.ask(local, "GET", origin+"/api/session", 200, "", nil)
	if err := json.Unmarshal([]byte(text), &session); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(f.home, "maps", "index.json")
	whole, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Origin": {origin}, "Content-Type": {"application/json"}, "X-Csrf-Token": {session.CSRF}}
	change := func(path, body string, want int) string {
		t.Helper()
		var answer struct {
			OK     bool
			Errors []struct{ Message string }
		}
		text, _ := f.ask(local, "POST", origin+path, want, body, headers)
		if err := json.Unmarshal([]byte(text), &answer); err != nil || answer.OK != (want == 200) || len(answer.Errors) != 1 && want != 200 {
			t.Fatalf("%s: %q", path, text)
		}
		if want == 200 {
			return ""
		}
		return answer.Errors[0].Message
	}
	for _, tc := range []struct{ list, problem string }{
		{"{oops", ": unreadable (JSONDecodeError)"},
		{"[]", ": not a JSON object"},
		{`{"acme/widget":{},"acme/widget":{}}`, " is not a JSON object with unique keys"},
	} {
		f.write(index, tc.list)
		page, _ := f.ask(local, "GET", origin+"/", 200, "", nil)
		if !strings.Contains(page, `<p class="banner">`+html.EscapeString(index+tc.problem)+`</p>`) {
			t.Errorf("Fleet does not say what is wrong with %q", tc.list)
		}
		if !strings.Contains(page, `<a href="/project/acme/widget">acme/widget</a><small>this checkout, not in the list</small>`) {
			t.Errorf("%q: the picker lost this checkout", tc.list)
		}
		if !strings.Contains(page, filepath.Join(f.home, "spare.pipeline.json")) {
			t.Errorf("%q: the page says that every config file is linked", tc.list)
		}
		f.ask(local, "GET", origin+"/project/acme/widget", 200, "", nil)
		for path, body := range map[string]string{"/forget": `{"slug":"acme/widget"}`, "/add": `{"path":"` + f.root + `"}`} {
			if got := change(path, body, 422); got != index+tc.problem+", fix it first" {
				t.Errorf("%s with %q: %q", path, tc.list, got)
			}
		}
		if now, err := os.ReadFile(index); err != nil || string(now) != tc.list {
			t.Fatalf("a refusal rewrote the list: %q %v", now, err)
		}
	}
	// A project whose folder is gone can be taken off the list, once.
	f.write(index, string(whole))
	if change("/forget", `{"slug":"acme/gone"}`, 200); strings.Contains(string(must(os.ReadFile(index))), "acme/gone") {
		t.Error("a missing project stays in the list")
	}
	if got := change("/forget", `{"slug":"acme/gone"}`, 422); got != "that project is not in the list, reload" {
		t.Errorf("removed twice: %q", got)
	}
}

func must(data []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return data
}
