package projectmap

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

func TestActivityShowsOtherScalarsAsThePagesDid(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"ts":["not a time"],"event":"reviewer","issue":109,"role":"reviewer","verdict":7}
{"ts":"2025-12-31T22:00:00Z","event":"qa","issue":110,"role":"qa","verdict":0}
{"ts":"2025-12-31T22:00:00Z","event":"qa","issue":111,"role":"qa","verdict":["FAIL"]}
{"ts":"2025-12-31T22:00:00Z","event":"qa","issue":112,"role":"qa","verdict":true}
`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	body, err := Read(home, p.Slug())
	if err != nil {
		t.Fatal(err)
	}
	_, feed, _ := strings.Cut(string(body), `<ul class="feed">`)
	for want, there := range map[string]bool{"<time>—</time>": true, "#109</a> reviewer 7": true, "#112</a> qa True": true, "#110": false, "#111": false} {
		if strings.Contains(feed, want) != there {
			t.Errorf("activity: %q shown is not %t", want, there)
		}
	}
}

func TestSavedPagesSwitcherPathsAndTimes(t *testing.T) {
	home := t.TempDir()
	p, env := mapCheckout(t, home, "git@github.com:acme/widget.git", `{}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"ts":"2025-12-31T22:00:00Z","event":"blocked","issue":5,"summary":"waits since 2025-12-31T21:00:00Z"}`+"\n")
	for _, row := range []string{
		// The list a first page shows does not have this project yet.
		`<a class="item cur" href="#" title="acme/widget"><span class="nm">acme/widget</span><span class="meta">this page</span></a>`,
		`<a class="item cur" href="acme-widget.html" title="acme/widget"><span class="nm">acme/widget</span><span class="meta">1 need you 0 merged · 0 in flight · 1 stuck · 0 not started</span></a>`,
	} {
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		saved, err := Read(home, p.Slug())
		if err != nil || !bytes.Contains(saved, []byte(row)) {
			t.Fatalf("saved page lacks %s: %v", row, err)
		}
		if bytes.Contains(saved, []byte(p.Root())) || !bytes.Contains(saved, []byte("in the project&#x27;s folder:</p><code>")) && !bytes.Contains(saved, []byte("in the project's folder:</p><code>")) {
			t.Error("the saved page must give the run command without the checkout's path")
		}
	}
	live, err := LivePage(t.Context(), home, p.Slug(), env, false, true, "s", nil)
	if err != nil || !bytes.Contains(live, []byte("cd "+p.Root()+" &amp;&amp; ")) {
		t.Errorf("the served page lost the full run command: %v", err)
	}
	fleet, err := os.ReadFile(filepath.Join(home, "maps", "fleet.html"))
	if err != nil || !bytes.Contains(fleet, []byte("waits since 2025-12-31 21:00 UTC")) || bytes.Contains(fleet, []byte("2025-12-31T21:00:00Z")) {
		t.Errorf("the saved fleet page shows a raw timestamp: %v", err)
	}
}

func TestLivePageOutlivesUnreadableSettingsAndRename(t *testing.T) {
	home := t.TempDir()
	p, env := mapCheckout(t, home, "git@github.com:acme/widget.git", `{}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"ts":"2025-12-31T22:00:00Z","event":"blocked","issue":5,"summary":"still here"}`+"\n")
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p.Root(), "talos.pipeline.json")
	for name, settings := range map[string]string{"broken": `{"agents":`, "unusable": `{"agents":{"profile":"absent","profiles":{"here":{"model":"m"}}}}`, "renamed": `{"vcs":{"repo":"acme/other"}}`} {
		mapFile(t, file, settings)
		if _, err := LivePage(t.Context(), home, "acme/widget", env, true, false, "s", nil); !errors.Is(err, ErrUnknown) {
			t.Errorf("%s: served beyond this machine: %v", name, err)
		}
		page, err := LivePage(t.Context(), home, "acme/widget", env, false, true, "s", nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Contains(page, []byte("Talos map: acme/widget")) || !bytes.Contains(page, []byte("still here")) {
			t.Errorf("%s: the page lost its records", name)
		}
		if name == "unusable" && !bytes.Contains(page, []byte("The config of acme/widget could not be read: its agents are not drawn and its issues in flight are under Elsewhere.")) {
			t.Error("the page does not say that its settings are unreadable")
		}
	}
	if _, err := Resolve(t.Context(), p.Root(), env, nil); err == nil {
		t.Error("a map was resolved without a configuration")
	}
	if cfg, err := config.Load(t.Context(), p.Root(), env); err == nil && len(cfg.LoadErrors()) == 0 {
		if _, err = Publish(t.Context(), p.Root(), env, cfg, true); err == nil {
			t.Error("a renamed checkout was published under a second name")
		}
	}
}

// The saved pages and the remote ones never say where a checkout is; the page
// served on this machine still gives the full run command.
func TestCheckoutPathStaysOnTheLocalPage(t *testing.T) {
	home := t.TempDir()
	p, env := mapCheckout(t, home, "git@github.com:acme/widget.git", `{}`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	saved, err := filepath.Glob(filepath.Join(home, "maps", "*.html"))
	if err != nil || len(saved) != 2 {
		t.Fatalf("saved pages: %q, %v", saved, err)
	}
	for _, file := range saved {
		page, err := os.ReadFile(file)
		if err != nil || strings.Contains(string(page), p.Root()) || !strings.Contains(string(page), "<code>talos run</code>") {
			t.Errorf("%s shows the checkout path or lost the run command (%v)", filepath.Base(file), err)
		}
	}
	for _, remote := range []bool{false, true} {
		page, err := LivePage(t.Context(), home, p.Slug(), env, remote, true, "snapshot", nil)
		if err != nil || strings.Contains(string(page), p.Root()) == remote || strings.Contains(string(page), "Runs start in a terminal") == remote {
			t.Errorf("remote=%t: wrong exposure of the checkout path (%v)", remote, err)
		}
	}
}
