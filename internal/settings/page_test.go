package settings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *fixture) renderPage(opt PageOptions) string {
	f.t.Helper()
	opt.Env=[]string{"HOME="+f.home,"PATH="+filepath.Join(f.home,"bin"),"TALOS_PROFILE_RUNNER_OPTIONAL=1","TEST_NOTICE=not-for-the-page"}
	text,err:=f.store.Page(context.Background(),opt)
	if err!=nil { f.t.Fatal(err) }
	return text
}

func TestInactiveProfileInheritsFromBaseNotActive(t *testing.T) {
	f:=setup(t,`{"agents":{"profile":"fast","model":"shared","profiles":{"fast":{"model":"speedy","roles":{"docs":{"effort":"low"},"pm":{"model":"special"}}},"other":{"runner":"pi"}}}}`,``)
	page:=f.renderPage(PageOptions{Writable:true})
	_,tail,ok:=strings.Cut(page,`<div class="pcard" data-profile="other">`)
	card,_,_:=strings.Cut(tail,`<div class="pfoot">`)
	if !ok || !strings.Contains(card,`<span class="dim">shared</span> <span class="chip global">inherited · global</span>`) || strings.Contains(card,"speedy") { t.Error("inactive profile took the wrong model or origin") }
	if !strings.Contains(page,`<li class="rchip">docs</li>`) || !strings.Contains(page,`<li class="rchip own">pm<i>special</i></li>`) { t.Error("a role without a model should not claim a model override") }
	agent:=f.renderPage(PageOptions{Role:"pm",Writable:true})
	if !strings.Contains(agent,`data-layer="profile:fast"><div><span class="value effective">special</span>`) { t.Error("agent page did not mark the winning profile's role value") }
}

func TestPageNeverExposesMaskedValues(t *testing.T) {
	f:=setup(t,`{"notifications":{"slack":{"webhook":"literal-notice"},"teams":{"webhook":"env:TEST_NOTICE"}},"agents":{"profiles":{"gateway":{"base_url":"https://alice:passwd@gateway.example:443/v1"},"cut":{"base_url":"http://split:123}passwd@hidden.example/v1"}},"roles":{"qa":{"runner_cmd":"token=masked-argument"}}}}`, `{"issues":{"assignee":"</textarea><script>bad()</script>"}}`)
	for _,opt:=range []PageOptions{{Writable:true},{Slug:"acme/widget",Writable:true},{Raw:true,Writable:true},{Role:"qa",Writable:true}} {
		page:=f.renderPage(opt)
		for _,bad:=range []string{"literal-notice","not-for-the-page","alice:","passwd@","split:123","masked-argument","<script>bad()"} {
			if strings.Contains(page,bad) { t.Errorf("%+v: unmasked or unescaped %q",opt,bad) }
		}
		if opt.Role=="" && (!strings.Contains(page,"env:TEST_NOTICE") || !strings.Contains(page,"&lt;masked&gt;")) { t.Error("reference or mask missing") }
		if !opt.Raw && opt.Role=="" && (!strings.Contains(page,`<dt>Endpoint</dt><dd>gateway.example:443</dd>`) || !strings.Contains(page,`<dt>Endpoint</dt><dd>-</dd>`) || !strings.Contains(page,`https://gateway.example:443/v1`)) { t.Error("endpoint must remove complete user info and withhold partial credentials") }
	}
	put(t,f.global,`{"notifications":{"slack":{"webhook":"literal-notice"`,0600)
	if strings.Contains(f.renderPage(PageOptions{Raw:true}),"literal-notice") { t.Error("unparseable raw file must not be echoed") }
}

func TestProjectPageSaveTargetsAndRunGuard(t *testing.T) {
	f:=setup(t,`{"projects":{"acme/other.io":{"agents":{"model":"local"}}},"agents":{"model":"shared"}}`,``)
	put(t,filepath.Join(f.other,configName),`{"merge":{"required_checks":["test"]},"observers":[{"name":"lint","stages":"*"}]}`,0600)
	f.lane(f.other,31,os.Getpid(),time.Second)
	opt:=PageOptions{Slug:"acme/other.io",Writable:true,MapFile:"../map.html"}
	page:=f.renderPage(opt)
	for _,want:=range []string{`data-prefix="projects.acme/other%2Eio"`,`<option value="me" selected>`,`data-old-me="&quot;local&quot;" data-old-all="&quot;shared&quot;"`,`data-path="pipeline.stages" data-type="list" data-repo`,`>ci</span></td><td>derived from merge.required_checks</td>`,`ignored: collect is missing`,`data-live="true"`,`A run is in flight; save when it ends`} {
		if !strings.Contains(page,want) { t.Errorf("missing %s",want) }
	}
	if strings.Contains(page,"/map/../") { t.Error("unsafe map link") }
	opt.Raw,opt.Writable=true,false
	page=f.renderPage(opt)
	if !strings.Contains(page,`aria-label="file text" readonly`) || strings.Contains(page,`id="save"`) || !strings.Contains(page,`/json?project=acme%2Fother.io" data-project="acme/other.io" selected`) { t.Error("read-only editor must still allow switching files, not saving them") }
}

// Without dashboard.port the editor opens on 7410, so the form says so. A port
// of one's own is shown as such, with 7410 as what clearing it goes back to.
func TestGlobalFormNamesTheDefaultPort(t *testing.T) {
	row := func(page string) string {
		_, tail, _ := strings.Cut(page, `<tr data-key="dashboard.port">`)
		text, _, _ := strings.Cut(tail, `</tr>`)
		return text
	}
	f := setup(t, `{}`, ``)
	page := f.renderPage(PageOptions{Writable: true})
	if got := row(page); !strings.Contains(got, `<td><span class="value inherited">7410</span></td><td>default</td>`) || !strings.Contains(got, `value="" placeholder="7410"`) || strings.Contains(got, "unset") {
		t.Errorf("without a port: %s", got)
	}
	// Only this key: others without a default still say so.
	if strings.Count(page, ">7410<") != 1 || strings.Count(page, `"7410"`) != 1 || !strings.Contains(page, `<tr data-key="limits.tokens_per_issue"><th><code>limits.tokens_per_issue</code></th><td>int</td><td><span class="value inherited">unset</span>`) {
		t.Error("the default port is named elsewhere, or another key lost its hint")
	}
	if page = f.renderPage(PageOptions{Slug: "acme/widget", Writable: true}); strings.Contains(page, ">7410<") || strings.Contains(page, `"7410"`) {
		t.Error("a project page offers the port of this machine")
	}
	f = setup(t, `{"dashboard":{"port":8300}}`, ``)
	if got := row(f.renderPage(PageOptions{Writable: true})); !strings.Contains(got, `<span class="value set">8300</span></td><td>global</td>`) || !strings.Contains(got, `value="8300" placeholder="7410"`) {
		t.Errorf("with a port of one's own: %s", got)
	}
}
