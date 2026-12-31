package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var pageGroups = []struct {id,label string; sections []string}{
	{"agents-models", "Agents & models", []string{"agents", "roles", "execution"}},
	{"pipeline", "Pipeline", []string{"base_branch", "repo", "vcs", "pipeline", "identity", "comments", "markers", "hooks", "events", "map", "dashboard"}},
	{"review-gates", "Review gates", []string{"review", "developer", "docs", "pr"}},
	{"verify-tests", "Verify & tests", []string{"verify", "qa"}},
	{"merge-ci", "Merge & CI", []string{"merge", "ci"}},
	{"board-issues", "Board & issues", []string{"board", "issues"}},
	{"notifications", "Notifications", []string{"notifications"}},
	{"limits-spend", "Limits & spend", []string{"limits", "spend"}},
}

type editorSection struct {name string; count int; keys []string}

func (p *page) sections() (map[string][]*editorSection,int) {
	groups := make(map[string][]*editorSection)
	seen := make(map[string]*editorSection)
	total := 0
	for _, row := range pageRows {
		if row.Key=="projects.*" || row.Key=="dashboard.remote" { continue }
		name:=row.parts[0]
		section := seen[name]
		if section==nil {
			id:="pipeline"
			for _,g := range pageGroups { if slices.Contains(g.sections,name) { id=g.id; break } }
			section=&editorSection{name:name}
			seen[name]=section
			groups[id]=append(groups[id],section)
		}
		total++
		section.count++
		if strings.HasPrefix(row.Key,"agents.roles.*.") || p.project!=nil && row.Scope=="user" || p.project==nil && row.Scope=="repo" { continue }
		if prefix, ok:=strings.CutSuffix(row.Key,"*"); ok {
			added:=map[string]bool{}
			for _,data:=range []*object{p.global,p.repo} {
				if row.Scope=="repo" && data==p.global { continue }
				for _,child:=range keysOf(digObject(data,row.parts[:len(row.parts)-1]...)) {
					key:=prefix+child
					if _,exact:=pageIndex[key]; !exact && !added[key] { section.keys=append(section.keys,key); added[key]=true }
				}
			}
		}
		section.keys=append(section.keys,row.Key)
	}
	return groups,total
}

func (p *page) scopePage() string {
	groups,total:=p.sections()
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="mc-deck"><aside class="mc-rail"><nav class="side" aria-label="Settings"><a href="#part-facts" data-group="facts" aria-current="true"><span>What runs here</span></a><a href="#part-profiles" data-group="profiles"><span>Profiles</span><span class="count">%d</span></a>`,len(p.profiles))
	for _,g:=range pageGroups {
		count:=0
		for _,s:=range groups[g.id] { count+=s.count }
		fmt.Fprintf(&b,`<a href="#grp-%s" data-group="%s"><span>%s</span><span class="count">%d</span></a>`,g.id,g.id,esc(g.label),count)
	}
	raw:="/json?file=global"
	if p.project!=nil { raw="/json?project="+slugQuery(p.Slug) }
	fmt.Fprintf(&b,`<a href="#part-observers" data-group="observers"><span>Observers</span></a><a href="#part-skills" data-group="skills"><span>Skills</span></a><span class="rule"></span><a href="#advanced" data-group="advanced"><span>Advanced</span></a><a href="%s" data-group="raw"><span>Raw JSON</span></a></nav><div class="mc-legend"><h2>Where values come from</h2><p>Later layers win.</p><ul>`,esc(raw))
	for _,name:=range []string{"default","global","repo","user-project","env"} { fmt.Fprintf(&b,`<li data-legend="%s">%s</li>`,name,layerBadge(name)) }
	b.WriteString(`</ul></div></aside><main class="mc-main">`)
	p.panels(&b)
	b.WriteString(`<details class="mc-fold"><summary>Edit agents &amp; models<small>profiles, stages, agent-wide keys</small></summary>`)
	if p.project!=nil { p.summary(&b) }
	b.WriteString(`<section class="card group" id="grp-agents-models"><h2>Agents &amp; models</h2>`)
	p.profileEditor(&b)
	p.stageEditor(&b)
	b.WriteString(`<h3>Agent-wide</h3><p class="sintro">Keys every stage shares unless its profile or role overrides them.</p><div class="kvcards">`)
	for _,kv:=range [][3]string{{"agents.context_window","Context window","Caps a stage's auto-compaction window, in tokens."},{"agents.provider_down_s","Provider cooldown","Seconds a provider that failed is passed over before it is tried again."}} {
		f:=p.effective(kv[0])
		fmt.Fprintf(&b,`<div class="kv" data-kv="%s"><b>%s</b>%s%s<small>%s</small>%s</div>`,kv[0],kv[1],p.valueSpan(f),p.sourceLine(f),esc(kv[2]),p.control(p.file,[]string{kv[0]},""))
	}
	fmt.Fprintf(&b,`</div></section></details><details class="mc-fold"><summary>Edit every key<small>%d keys in %d groups</small></summary><section class="card group" id="advanced"><h2>Advanced</h2><p>Every key, as the side menu groups them.</p><p>Global file: <code>%s</code></p>`,total,len(pageGroups),esc(p.store.globalPath))
	if p.project!=nil { fmt.Fprintf(&b,`<p>Project file: <code id="project-file">%s</code></p>`,esc(p.project.Path)) }
	for _,g:=range pageGroups {
		fmt.Fprintf(&b,`<h3%s>%s</h3>`,flag(g.id!="agents-models",` id="grp-`+g.id+`"`),esc(g.label))
		for _,s:=range groups[g.id] {
			fmt.Fprintf(&b,`<section id="sec-%s" data-section="%s" data-count="%d"><h4>%s</h4>`,s.name,s.name,s.count,s.name)
			if len(s.keys)>0 { p.keyTable(&b,s.keys) } else { fmt.Fprintf(&b,"<p>Every key here (%d) is set per project.</p>",s.count) }
			b.WriteString(`</section>`)
		}
	}
	b.WriteString(`</section></details></main></div>`)
	return b.String()
}

func (p *page) keyTable(b *strings.Builder, keys []string) {
	b.WriteString(`<div class="tablebox"><table><tr><th>Key</th><th>Type</th>`)
	if p.project==nil { b.WriteString(`<th>Value</th><th>Source</th>`) } else { b.WriteString(`<th>In effect</th><th>Source</th><th>Global</th><th>Project</th>`) }
	b.WriteString(`<th>Edit</th></tr>`)
	for _,key:=range keys {
		f:=p.effective(key)
		fmt.Fprintf(b,`<tr data-key="%s"><th><code>%s</code></th><td>%s</td><td>%s</td><td>%s</td>`,esc(key),esc(key),pageRow(key).Type,p.valueSpan(f),esc(p.source(f)+flag(f.key!=key," via "+f.key)))
		if p.project!=nil {
			for _,layer:=range []string{"global","project"} {
				text:="-"
				if value:=p.layerValue(layer,key); value!=nil { text=display(value) }
				fmt.Fprintf(b,"<td>%s</td>",esc(text))
			}
		}
		b.WriteString(`<td>`)
		if key=="agents.profile" { b.WriteString(`<small>chosen under Profiles</small>`) } else { b.WriteString(p.control(p.file,[]string{key},"")) }
		b.WriteString(`</td></tr>`)
	}
	b.WriteString(`</table></div>`)
}

func oldAttr(suffix string,value any) string {
	if value==nil { return "" }
	return ` data-old`+suffix+`="`+esc(dumps(value))+`"`
}

func (p *page) targetAttrs(file string, parts []string, row Key) string {
	if file!="project" || p.project==nil { return "" }
	return flag(row.Scope=="repo"," data-repo")+oldAttr("-me",dig(p.mine,parts))+oldAttr("-all",fieldValue(p.global,parts))
}

func (p *page) control(file string, keys []string, profile string) string {
	key:=keys[0]
	row:=pageRow(key)
	if file=="global" && row.Scope=="repo" { return `<small>read-only: set per project</small>` }
	parts:=strings.Split(key,".")
	if profile!="" {
		if !profileKey(parts) { return `<small>not a profile key</small>` }
		parts=append([]string{"agents","profiles",profile},parts[1:]...)
	}
	if !p.files.has(file) { return `<small>read-only: the file cannot be read</small>` }
	disabled:=flag(!p.Writable," disabled")
	if i:=slices.Index(parts,"*"); i>=0 {
		entry:=`<input class="new" placeholder="value"`+disabled+`>`
		if row.Type=="list" { entry=`<textarea class="new" rows="2" placeholder="one item per line"`+disabled+`></textarea>` }
		return fmt.Sprintf(`<span class="add" data-file="%s" data-prefix="%s" data-type="%s"%s><input class="name" placeholder="name"%s>%s<button type="button"%s>Add</button></span>`,file,esc(strings.Join(parts[:i],".")+"."),row.Type,flag(file=="project" && profile=="" && row.Scope=="repo"," data-repo"),disabled,entry,disabled)
	}
	data:=p.fileData(file)
	value:=fieldValue(data,parts)
	if alias,ok:=data.get("verify").([]any); key=="verify.commands" && ok { value=alias }
	kind:="str"
	switch row.Type { case "bool","int","float","list": kind=row.Type }
	_,objectValue:=value.(*object)
	items,_:=value.([]any)
	if key=="verify.targeted_commands" || objectValue || complexList(items) { kind="json" }
	old:=oldAttr("",value)
	if value==Masked { kind,value="str",nil }
	if profile=="" { old+=p.targetAttrs(file,parts,row) }
	field:=fieldHTML(kind,value,p.inherited(file,keys,profile).value,disabled)
	return fmt.Sprintf(`<span class="edit" data-file="%s" data-path="%s" data-type="%s"%s>%s<button type="button" class="clear" title="remove from this file"%s>&times;</button></span>`,file,esc(strings.Join(parts,".")),kind,old,field,disabled)
}

func fieldHTML(kind string, value, below any, disabled string) string {
	items,_:=below.([]any)
	var hint string
	if len(items)>0 { hint=listText(items,"\n") } else { hint=display(below) }
	if kind=="bool" { return `<input type="checkbox"`+flag(value!=nil && strings.EqualFold(display(value),"true")," checked")+disabled+`><small>inherited: `+esc(hint)+`</small>` }
	text:=""
	if !empty(value) {
		if list,ok:=value.([]any); kind=="list" && ok { text=listText(list,"\n") } else if kind=="json" {
			var buf bytes.Buffer
			text=dumps(value)
			if json.Indent(&buf,[]byte(text),""," ")==nil { text=buf.String() }
		} else { text=display(value) }
	}
	switch kind {
	case "int","float":
		step:="1"
		if kind=="float" { step="any" }
		return `<input type="number" step="`+step+`" value="`+esc(text)+`" placeholder="`+esc(hint)+`"`+disabled+`>`
	case "list","json":
		if kind=="list" && len(items)==0 { hint=strings.ReplaceAll(hint,", ","\n") }
		return `<textarea rows="3" placeholder="`+esc(hint)+`"`+disabled+">\n"+esc(text)+`</textarea>`
	default: return `<input type="text" value="`+esc(text)+`" placeholder="`+esc(hint)+`"`+disabled+`>`
	}
}

type editTarget struct {id,label,file,profile string}

func (p *page) agentEditor() string {
	layers:=[]string{"default","global"}
	targets:=[]editTarget{{"global","Global agents.*","global",""}}
	for _,name:=range p.profiles {
		file:="project"
		if digObject(p.global,"agents","profiles",name)!=nil { file="global"; layers=append(layers,"profile:"+name) }
		targets=append(targets,editTarget{"profile:"+name,"Profile "+name,file,name})
	}
	if p.project!=nil {
		layers=append(layers,"project")
		for _,name:=range p.profiles { if digObject(p.repo,"agents","profiles",name)!=nil { layers=append(layers,"project-profile:"+name) } }
		targets=append(targets,editTarget{"project","Project","project",""})
	}
	layers=append(layers,"env")
	var b strings.Builder
	fmt.Fprintf(&b,`<main><h1>Agent %s</h1><p>The value in effect is outlined.</p><p class="targets">`,esc(p.Role))
	for _,t:=range targets { fmt.Fprintf(&b,`<button type="button" data-pick="%s"%s>%s</button> `,esc(t.id),flag(t.id==p.file,` class="on"`),esc(t.label)) }
	b.WriteString(`</p>`)
	for _,t:=range targets {
		path:=p.store.globalPath
		if t.file=="project" && p.project!=nil { path=p.project.Path }
		fmt.Fprintf(&b,`<small data-target="%s"%s>Writes to <code>%s</code>%s</small>`,esc(t.id),flag(t.id!=p.file," hidden"),esc(path),flag(t.profile!="",`, under agents.profiles.`+esc(t.profile)+` (its roles mapping merges role by role over the base agents.roles)`))
	}
	b.WriteString(`<table><tr><th>Key</th>`)
	for _,layer:=range layers { fmt.Fprintf(&b,`<th>%s</th>`,esc(strings.NewReplacer("project-profile:","project profile ","profile:","profile ").Replace(layer))) }
	b.WriteString(`<th>Edit</th></tr>`)
	var chains [][]string
	for _,row:=range pageRows { if name,ok:=strings.CutPrefix(row.Key,"agents.roles.*."); ok { chains=append(chains,roleChain(p.Role,name)) } }
	if _,ok:=pageIndex["roles."+p.Role]; ok { chains=append(chains,[]string{"roles."+p.Role}) }
	if p.project!=nil { chains=append(chains,[]string{"roles.required_when."+p.Role}) }
	for _,keys:=range chains {
		f:=p.find(keys...)
		fmt.Fprintf(&b,`<tr data-key="%s"><th><code>%s</code></th>`,esc(keys[0]),esc(keys[0]))
		for _,layer:=range layers {
			fmt.Fprintf(&b,`<td data-layer="%s">`,esc(layer))
			start:=b.Len()
			for i,key:=range keys {
				var value any
				if layer=="default" { if i!=len(keys)-1 { continue }; value=defaultText(key) } else { value=p.layerValue(layer,key) }
				if value==nil { continue }
				fmt.Fprintf(&b,`<div><span class="value%s">%s</span>%s</div>`,flag(layer==f.layer && key==f.key," effective"),esc(display(value)),flag(i>0,"<small>"+esc(key)+"</small>"))
			}
			if b.Len()==start { b.WriteString("-") }
			b.WriteString(`</td>`)
		}
		b.WriteString(`<td>`)
		for _,t:=range targets { fmt.Fprintf(&b,`<div data-target="%s"%s>%s</div>`,esc(t.id),flag(t.id!=p.file," hidden"),p.control(t.file,keys,t.profile)) }
		b.WriteString(`</td></tr>`)
	}
	b.WriteString(`</table></main>`)
	return b.String()
}

func (p *page) rawEditor(raw *RawFile) string {
	var b strings.Builder
	fmt.Fprintf(&b,`<main id="raw" data-file="%s"><h1>Raw JSON</h1><p><label>File <select id="raw-file"><option value="/json?file=global"%s>Global · %s</option>`,raw.File,flag(p.project==nil," selected"),esc(p.store.globalPath))
	entries,_:=p.store.registry()
	slices.Sort(entries.keys)
	if p.project!=nil && !entries.has(p.Slug) { entries.keys=append(entries.keys,p.Slug) }
	for _,slug:=range entries.keys {
		var project *Project
		switch {
		case slug==p.Slug: project=p.project
		case p.store.own!=nil && p.store.own.Slug==slug: project=p.store.resolve(slug)
		default: project=projectAt(slug,entries)
		}
		if project==nil { continue }
		p.store.linkMu.Lock()
		linked:=p.store.links[slug]
		p.store.linkMu.Unlock()
		if linked!="" { project.Path=linked }
		fmt.Fprintf(&b,`<option value="/json?project=%s" data-project="%s"%s>%s · %s</option>`,slugQuery(slug),esc(slug),flag(slug==p.Slug," selected"),esc(slug),esc(project.Path))
	}
	readonly:=!p.Writable || raw.SHA256==nil
	fmt.Fprintf(&b,`</select></label> <button type="button" id="format"%s>Format</button></p><div class="editor"><pre id="gutter" aria-hidden="true">`,flag(readonly," disabled"))
	count:=strings.Count(raw.Text,"\n")+1
	for i:=1; i<=count; i++ { b.WriteString(strconv.Itoa(i)); b.WriteByte('\n') }
	fmt.Fprintf(&b,`</pre><textarea id="raw-text" spellcheck="false" wrap="off" aria-label="file text"%s>`,flag(readonly," readonly"))
	b.WriteByte('\n')
	b.WriteString(esc(raw.Text))
	b.WriteString(`</textarea></div><h2>Problems</h2><ul id="problems"></ul><h2>Checks</h2><ul id="checks"></ul></main>`)
	return b.String()
}
