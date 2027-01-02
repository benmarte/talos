package projectmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/webui"
)

func mapFile(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func mapCheckout(t *testing.T, home, origin, settings string) (*Project, []string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"objects", "refs"} {
		if err = os.MkdirAll(filepath.Join(root, ".git", dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	mapFile(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	mapFile(t, filepath.Join(root, ".git", "config"), "[remote \"origin\"]\n\turl = "+origin+"\n")
	mapFile(t, filepath.Join(root, "talos.pipeline.json"), settings)
	env := []string{"HOME=" + root, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "TALOS_NOW=1767225600", "TALOS_PROFILE_RUNNER_OPTIONAL=1", "GIT_CONFIG_NOSYSTEM=1"}
	cfg, err := config.Load(t.Context(), root, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Resolve(t.Context(), root, env, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p, env
}

func TestSavedMapJudgesActivityAndRemoteHistory(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "https://example:private-value@code.test:8443/acme/widget.git", `{"vcs":{"provider":"github-api"},"map":{"enabled":false}}`)
	state := `{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T22:00:00Z","collect":{"queued":[5,4,3],"inflight":[2,7],"held":[4],"blocked":[["issue",6]],"owners":[{"n":1,"status":"unanswered","question":"Choose <script>x</script>?"}]},"priority":{"4":0},"merged_remote":[{"issue":2,"number":22,"title":"By another lane","mergedAt":"2025-12-31T23:12:00Z"},{"issue":3,"number":33,"title":"duplicate","mergedAt":"2025-12-31T23:13:00Z"},{"number":44,"title":"No issue","mergedAt":"2025-12-31T23:12:00Z"},{"number":99,"title":"too old","mergedAt":"2025-12-25T23:59:59Z"}]}`
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), state)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":2,"role":"developer","event":"developer","tokens":999,"ts":"2025-12-31T22:30:00Z"}
{"issue":2,"role":"developer","event":"usage","tokens":15,"ts":"2025-12-31T22:31:00Z"}
{"issue":3,"role":"developer","event":"developer","tokens":25,"ts":"2025-12-31T22:30:00Z"}
{"issue":3,"role":"orchestrator","event":"merged","pr":33,"ts":"2025-12-31T23:00:00Z"}
{"issue":7,"role":"reviewer","event":"reviewer","verdict":"CHANGES","ts":"2025-12-31T23:03:00Z"}
{"issue":7,"role":"orchestrator","event":"stage_start","stage":"developer","ts":"2025-12-31T23:30:00Z"}
{"issue":9,"role":"pm","event":"pm","verdict":"BLOCKED","summary":"split <b>this</b>","ts":"2025-12-31T23:05:00Z"}
{"issue":10,"role":"pm","event":"pm","summary":"not listed","tokens":404,"ts":"2025-12-31T23:05:00Z"}
`)
	mapFile(t, filepath.Join(p.StateDir(), "lanes", "live.json"), fmt.Sprintf(`{"issue":7,"worktree":"/path/lane-5","pid":%d,"ts":"2025-12-31T23:35:00Z","stage_start":"2025-12-31T23:30:00Z","role":"developer"}`, os.Getpid()))
	p.StoreTitles(t.Context(), []router.IssueTitle{{Issue: 1, Title: strings.Repeat("é", 210)}, {Issue: 4, Title: "A & B"}})
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	body, err := Read(home, "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Run going", "lane 5", "developer · running 30 min", "fix round 1", "Choose &lt;script&gt;x&lt;/script&gt;?", "split &lt;b&gt;this&lt;/b&gt;", "A &amp; B", "waiting on you", "continue issue #7", "By another lane", "No issue", "https://code.test:8443/acme/widget/pull/22", "target=\"_blank\" rel=\"noopener noreferrer\"", "Content-Security-Policy"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, bad := range []string{"private-value", "too old", "duplicate", "not listed", "<script>", p.Root()} {
		if bytes.Contains(body, []byte(bad)) {
			t.Errorf("unexpected page content %q", bad)
		}
	}
	if bytes.Count(body, []byte("merged elsewhere")) != 2 {
		t.Error("wrong count of externally merged rows")
	}
	index := filepath.Join(home, "maps", "index.json")
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]facts
	if err = json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	e := entries["acme/widget"]
	if e.Provider != "github" || e.Root != p.Root() || e.Config != "" || e.Tiles.Needs != 3 || e.Tiles.Flight != 1 || e.Tiles.Queued != 2 || e.Tiles.Merged != 3 || e.Tiles.Tokens == nil || *e.Tiles.Tokens != 40 || !e.Run.Going || e.Run.Issue != 7 || len(e.Needs) != 3 || len([]rune(e.Needs[0].Title)) != 200 || e.Needs[2].Kind != "epic · split proposed" {
		t.Fatalf("map and registry disagree: %s", data)
	}
	if info, err := os.Stat(index); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("registry is not private")
	}
}

func TestMapLiveRemoteOmitsLocalControlsAndPaths(t *testing.T) {
 home:=t.TempDir()
 p,env:=mapCheckout(t,home,"git@github.com:acme/widget.git",`{}`)
 mapFile(t,filepath.Join(p.StateDir(),"state.json"),`{"collect":{"inflight":[17]},"collect_ts":"2025-12-31T23:00:00Z","run":{"end":"stop reason=config-invalid detail=private"}}`)
 mapFile(t,filepath.Join(p.StateDir(),"events.jsonl"),`{"issue":17,"role":"orchestrator","event":"stage_start","stage":"qa","summary":"see /tmp/local-proof/secret","ts":"2025-12-31T23:45:00Z"}`+"\n")
 if _,err:=p.Publish(t.Context(),true);err!=nil {t.Fatal(err)}
 for _,remote:=range []bool{false,true} {
  raw,err:=LivePage(t.Context(),home,p.Slug(),env,remote,true,"snapshot",nil)
  if err!=nil {t.Fatal(err)}
  page:=string(raw)
  for _,want:=range []string{`data-stamp="snapshot"`,`<script src="/live.js" defer></script>`,`data-part="map-needs"></div>`,`Failed · last run ended: <code>stop reason=config-invalid</code>`,`<span class="tag run">QA · running <talos-since data-since="1767224700" data-form="words">15 min</talos-since></span>`} {
   if !strings.Contains(page,want){t.Errorf("remote=%t: missing %q",remote,want)}
  }
  if strings.Contains(page,"detail=private"){t.Error("leaked failure detail")}
  for _,local:=range []string{"/tmp/local-proof/secret",`href="/global"`,`href="/project/acme/widget"`,`class="dd profile-dd`} {
   if strings.Contains(page,local)==remote {t.Errorf("remote=%t: wrong exposure of %q",remote,local)}
  }
  if remote && strings.Contains(page,"<form"){t.Error("remote map offers local controls")}
 }
}

func TestRegistryBindingAndLockedCollision(t *testing.T) {
	home := t.TempDir()
	ctx := t.Context()
	a, _ := mapCheckout(t, home, "git@github.com:a-b/c.git", `{}`)
	b, _ := mapCheckout(t, home, "git@github.com:a/b-c.git", `{}`)
	ch := make(chan error, 2)
	for _, p := range []*Project{a, b} {
		go func() { _, err := p.Publish(ctx, true); ch <- err }()
	}
	for range 2 {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	r, err := Entries(home)
	if err != nil || len(r) != 2 || r[a.Slug()].File == r[b.Slug()].File {
		t.Fatalf("lost project: %v %v", r, err)
	}
	old, err := Read(home, a.Slug())
	if err != nil {
		t.Fatal(err)
	}
	clone, env := mapCheckout(t, home, "git@github.com:a-b/c.git", `{}`)
	if _, err = Publish(ctx, clone.Root(), env, clone.cfg, false); err == nil {
		t.Error("automatic redraw moved binding")
	}
	if _, err = Publish(ctx, clone.Root(), append(env, "TALOS_RUN_PID=98"), clone.cfg, true); err == nil {
		t.Error("run moved binding")
	}
	if data, err := Read(home, a.Slug()); err != nil || !bytes.Equal(data, old) {
		t.Fatal("refused bind overwrote page")
	}
	if _, err = clone.Publish(ctx, true); err != nil {
		t.Fatal(err)
	}
	mapFile(t, filepath.Join(clone.Root(), ".git", "config"), "[remote \"origin\"]\n url = git@github.com:new/name.git\n")
	if _, err = Publish(ctx, clone.Root(), env, clone.cfg, true); err == nil || !strings.Contains(err.Error(), "--forget a-b/c") {
		t.Fatalf("renamed checkout not refused: %v", err)
	}
	if err = Forget(home, a.Slug()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(home, "maps", r[a.Slug()].File)); err != nil {
		t.Fatal("forget deleted page")
	}
	if _, err = Read(home, a.Slug()); !errors.Is(err, ErrUnknown) {
		t.Fatal("forgotten page still served")
	}
	if _, err = Publish(ctx, clone.Root(), env, clone.cfg, true); err != nil {
		t.Fatal(err)
	}
	r, err = Entries(home)
	if err != nil || r["new/name"].Root != clone.Root() || r[b.Slug()].Root != b.Root() {
		t.Fatalf("rename damaged other entries: %v %v", r, err)
	}
}

func TestRegistryRejectsUnsafeStateWithoutRewriting(t *testing.T) {
	home := t.TempDir()
	index := filepath.Join(home, "maps", "index.json")
	for _, raw := range []string{`null`, `[]`, `{"a/b":{"file":"../x.html"}}`, `{"a/b":{"file":"fleet.html"}}`, `{"a/b":{"root":"relative"}}`, `{"a/b":{"config":"a.json"}}`, `{"a/b":{"tiles":{"queued":1,"queued":2}}}`, `{"a/b":{},"a\u002fb":{}}`, `{"a/b":{"file":"x.html"},"c/d":{"file":"X.html"}}`} {
		mapFile(t, index, raw)
		if _, err := Entries(home); err == nil {
			t.Errorf("accepted %s", raw)
		}
		if err := Forget(home, "a/b"); err == nil {
			t.Errorf("mutated %s", raw)
		}
		if data, err := os.ReadFile(index); err != nil || string(data) != raw {
			t.Fatalf("rewrote %q", raw)
		}
	}
}

func TestDashboardReadRefusesUntrustedFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "writable", "directory", "fifo", "oversize", "maps-link", "index-link", "index-writable", "lock-link"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "maps")
			file := filepath.Join(dir, "a-b.html")
			index := filepath.Join(dir, "index.json")
			mapFile(t, index, `{"a/b":{"file":"a-b.html"}}`)
			source := filepath.Join(home, "private")
			mapFile(t, source, "outside")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(source, file)
			case "hardlink":
				err = os.Link(source, file)
			case "writable":
				mapFile(t, file, "unsafe")
				err = os.Chmod(file, 0664)
			case "directory":
				err = os.Mkdir(file, 0700)
			case "fifo":
				err = syscall.Mkfifo(file, 0600)
			case "oversize":
				mapFile(t, file, "x")
				err = os.Truncate(file, maxMapBytes+1)
			case "maps-link":
				mapFile(t, file, "unsafe")
				if err = os.Rename(dir, dir+".real"); err == nil {
					err = os.Symlink(dir+".real", dir)
				}
			case "index-link":
				mapFile(t, file, "unsafe")
				if err = os.Rename(index, index+".real"); err == nil {
					err = os.Symlink(index+".real", index)
				}
			case "index-writable":
				mapFile(t, file, "unsafe")
				err = os.Chmod(index, 0664)
			case "lock-link":
				if err = os.Symlink(source, index+".lock"); err == nil {
					if Forget(home, "a/b") == nil {
						t.Fatal("followed external registry lock")
					}
					return
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if data, err := Read(home, "a/b"); err == nil || len(data) != 0 {
				t.Fatal("served untrusted page")
			}
		})
	}
}

func TestMapLinkedCheckoutRequiresReciprocalLink(t *testing.T) {
	main, env := mapCheckout(t, t.TempDir(), "git@github.com:acme/main.git", `{}`)
	laneRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dot := filepath.Join(laneRoot, ".git")
	admin := filepath.Join(main.common, "worktrees", "lane-1")
	mapFile(t, dot, "gitdir: "+admin+"\n")
	mapFile(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/lane-1\n")
	mapFile(t, filepath.Join(admin, "commondir"), "../..\n")
	mapFile(t, filepath.Join(admin, "gitdir"), dot+"\n")
	cfgFile := filepath.Join(main.Root(), "talos.pipeline.json")
	env = append(env, "PIPELINE_CONFIG="+cfgFile)
	cfg, err := config.Load(t.Context(), laneRoot, env)
	if err != nil {
		t.Fatal(err)
	}
	slug, err := Publish(t.Context(), laneRoot, env, cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Entries(main.home)
	if err != nil || entries[slug].Root != main.Root() || entries[slug].Config != cfgFile {
		t.Fatalf("wrong worktree binding %v: %v", entries, err)
	}
	base, err := Resolve(t.Context(), laneRoot, append(env, "TALOS_RUN_BASE_CONFIG="+cfgFile), cfg)
	if err != nil || base.config != "" {
		t.Fatal("run base recorded as editable settings")
	}
	mapFile(t, filepath.Join(admin, "gitdir"), filepath.Join(main.Root(), ".git")+"\n")
	if _, err := Resolve(t.Context(), laneRoot, env, cfg); err == nil {
		t.Fatal("accepted foreign worktree link")
	}
}

func TestMapLocalConfigurationCannotRedirectDashboard(t *testing.T) {
	external := filepath.Join(t.TempDir(), "other.jsonl")
	mapFile(t, external, `{"issue":83,"event":"blocked","summary":"private incident"}`+"\n")
	p, _ := mapCheckout(t, t.TempDir(), "git@github.com:acme/project.git", fmt.Sprintf(`{"events":{"path":%q}}`, external))
	if _, err := p.Publish(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(p.home, p.Slug())
	if err != nil || bytes.Contains(raw, []byte("private incident")) {
		t.Fatal("repository redirected a dashboard read")
	}
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	raw, err = Read(p.home, p.Slug())
	if err != nil || !bytes.Contains(raw, []byte("private incident")) {
		t.Fatal("explicit local map ignored the configured event file")
	}
}
func TestProviderNamesAndLinks(t *testing.T) {
	for _, tc := range []struct{ provider, origin, slug, issue, pr string }{
		{"gitlab", "ssh://git@git.example:2222/g/sub/project.git", "g/sub/project", "https://git.example/g/sub/project/-/issues/", "https://git.example/g/sub/project/-/merge_requests/"},
		{"azure", "git@ssh.dev.azure.com:v3/team/One%20Project/Repo%20A", "team/One-Project/Repo-A", "https://dev.azure.com/team/One%20Project/_workitems/edit/", "https://dev.azure.com/team/One%20Project/_git/Repo%20A/pullrequest/"},
		{"azure", "https://name@dev.azure.com/team/One%20Project/_git/Repo%20A", "team/One-Project/Repo-A", "https://dev.azure.com/team/One%20Project/_workitems/edit/", "https://dev.azure.com/team/One%20Project/_git/Repo%20A/pullrequest/"},
	} {
		p, _ := mapCheckout(t, t.TempDir(), tc.origin, fmt.Sprintf(`{"vcs":{"provider":%q}}`, tc.provider))
		if p.Slug() != tc.slug || p.issueBase != tc.issue || p.prBase != tc.pr {
			t.Errorf("unexpected %s identity: %s %s %s", tc.provider, p.Slug(), p.issueBase, p.prBase)
		}
	}
}

func TestHeaderFitsAPhone(t *testing.T) {
	t.Run("AC2 keeps the phone header, its spacer and its account menu on the page", func(t *testing.T) {
		// The tabs of an admin are 600 px in one row, so the row has to break, and its place in the header to shrink.
		at := strings.Index(webui.MissionCSS, "header [data-piece=tabs]{flex:0 1 auto}header .tabs{flex-wrap:wrap}")
		if at < 0 || at < strings.LastIndex(webui.MissionCSS, "header [data-piece]{flex:none}") {
			t.Error("the tabs stay in one row")
		}
		// The menu of an account hangs at the edge of the page's header, wherever its button lands in a header of several rows.
		for _, want := range []string{"header:has(.tx-who):not(.top){position:relative}", ".tx-who,.tx-who[open]{position:static;",
			".tx-who .mc-pop{position:absolute;z-index:31;top:calc(100% + 8px);right:32px;margin:0;width:min(300px,calc(100vw - 32px))}"} {
			if !strings.Contains(webui.AccessCSS, want) {
				t.Error("no rule", want)
			}
		}
		// Without a picker nothing grows, so the pill keeps the spacer that ends the row.
		if !strings.Contains(webui.MissionCSS, "header:not(:has([data-piece=switcher])) .livepill{margin-left:auto}") {
			t.Error("a header without a picker loses the spacer that ends its row")
		}
	})
}

// A closed menu has no boxes. Chromium lays the content of a closed <details> out all the same, against a box
// that is as narrow as the button: what hangs from the page's header while open then lands beyond the page.
func TestClosedMenusHaveNoBoxes(t *testing.T) {
	const shut = ".mc-menu:not([open])>.mc-pop{display:none}"
	at := strings.Index(webui.MissionCSS, shut)
	if at < 0 || strings.Count(webui.MissionCSS[:at], "{") != strings.Count(webui.MissionCSS[:at], "}") {
		t.Fatal("no rule, or one for some widths only")
	}
	// Nothing else may say how a menu's content is shown but the one weaker rule for the open one.
	if n := len(regexp.MustCompile(`mc-pop\{[^}]*display:`).FindAllString(webui.MissionCSS+webui.AccessCSS+webui.ServedCSS, -1)); n != 2 {
		t.Error(n, "rules show or hide a menu")
	}
}

// The tables under the map stay inside a phone's width: a cell of words may break,
// and only numbers and names stay whole.
func TestTablesFitAPhone(t *testing.T) {
	sheet := webui.MissionCSS
	const narrow = "@media (max-width:980px){" // where the layout has one column
	at := strings.Index(sheet, narrow+".mc-below td{overflow-wrap:anywhere}.mc-below td.num .muted{white-space:normal;")
	if at < 0 || strings.Count(sheet, ".mc-below td.num .muted{white-space:normal") != 1 || !strings.Contains(sheet[at:], "@media (max-width:640px){.mc-below tr>*{padding:10px 6px}") {
		t.Fatal("the sheet has no rule for them")
	}
	v := mapView{page: &page{}}
	one := &issue{Elsewhere: true}
	one.Issue, one.Title = 123456, strings.Repeat("x", 200)
	v.Merged = []*issue{one}
	v.mergedHTML()
	// The rule speaks of exactly this cell.
	if !strings.Contains(v.String(), `<td class="nw num"><span class="muted">merged elsewhere</span></td>`) {
		t.Error(v.String())
	}
}
