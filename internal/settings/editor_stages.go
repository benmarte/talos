package settings

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

var pageRoles=[]string{"validator","pm","developer","qa","reviewer","security","adversarial","docs","planner","designer"}
var roleText=map[string]string{
	"validator":"Checks the issue is clear enough to build",
	"pm":"Writes the spec and its acceptance criteria",
	"developer":"Implements the spec and opens the PR",
	"qa":"Runs the acceptance tests on the PR",
	"reviewer":"Reviews the diff for correctness",
	"security":"Reviews the diff for security problems",
	"adversarial":"Tries to break the change",
	"docs":"Updates the docs the change touches",
	"planner":"Splits an epic into issues",
	"designer":"Draws what the issue will build",
	"threat":"Threat-models a spec that names a risk area",
}

func defaultTimeout(role string) string {
	if role=="developer" { return "21600" }
	return "7200"
}

func (p *page) summary(b *strings.Builder) {
	b.WriteString(`<section class="card summary" id="summary"><small class="title">What runs in this project</small>`)
	if p.show==nil { b.WriteString(`<h2>Not known: the config loader did not answer</h2></section>`); return }
	profile:=strings.TrimSpace(p.show["agents.profile"].text)
	model,runner:=p.show["agents.model"].text,p.show["agents.runner"].text
	modelText:=cmp.Or(model,defaultText("agents.model"))
	heading:="No profile"
	if profile!="" { heading=profile+" profile" }
	fmt.Fprintf(b,`<h2>%s, on %s</h2><p>`,esc(heading),esc(modelText))
	var differs,unknown []string
	on:=0
	type group struct {model,runner string}
	main:=group{modelText,cmp.Or(runner,"-")}
	groups:=map[group][]string{}
	var order []group
	for _,role:=range pageRoles {
		if p.roleOn(role) { on++ }
		answer,ok:=p.resolved[role]
		if !ok { unknown=append(unknown,fmt.Sprintf(`<span data-unresolved="%s">%s</span>`,role,role)); continue }
		if answer.model!=model || answer.runner!=runner {
			differs=append(differs,fmt.Sprintf(`<span data-differs="%s">%s on %s with %s</span>`,role,role,esc(cmp.Or(answer.runner,"-")),esc(cmp.Or(answer.model,"the session default"))))
		}
		key:=group{cmp.Or(answer.model,"session default"),cmp.Or(answer.runner,"-")}
		if groups[key]==nil { order=append(order,key) }
		groups[key]=append(groups[key],role)
	}
	if len(unknown)==len(pageRoles) { b.WriteString(`Which runner and model each stage uses is not known: the role resolver did not answer.`) } else {
		if len(unknown)>0 { b.WriteString("Every stage the role resolver answered for runs") } else { b.WriteString("Every stage runs") }
		fmt.Fprintf(b," on %s with %s",esc(main.runner),esc(main.model))
		if len(differs)>0 { b.WriteString(", except "+strings.Join(differs,", ")) }
		b.WriteString(".")
		if len(unknown)>0 {
			pronoun:="them"
			if len(unknown)==1 { pronoun="it" }
			fmt.Fprintf(b," Not known for %s: the role resolver could not resolve %s.",strings.Join(unknown,", "),pronoun)
		}
	}
	where:=map[string]string{"user-project":"your user file for this project","repo":"the repo file","global":"the global file","env":"the environment (TALOS_PROFILE)"}
	if label:=where[p.show["agents.profile"].layer]; profile!="" && label!="" { fmt.Fprintf(b,` The profile is chosen in <span class="where">%s</span>.`,label) }
	b.WriteString(`</p>`)
	if len(order)>0 {
		slices.SortStableFunc(order,func(a,c group)int {
			if a==c { return 0 }; if a==main {return -1}; if c==main {return 1}
			return len(groups[c])-len(groups[a])
		})
		b.WriteString(`<div class="runs">`)
		for _,key:=range order {
			fmt.Fprintf(b,`<div class="run%s"><span class="runon"><b>%s</b><em>%s</em></span><ul>`,flag(key==main," main"),wrapped(key.model),esc(key.runner))
			for _,role:=range groups[key] {
				state:="off"
				if p.roleOn(role) { state="on" }
				fmt.Fprintf(b,`<li class="%s">%s</li>`,state,role)
			}
			b.WriteString(`</ul></div>`)
		}
		b.WriteString(`</div>`)
	}
	window:=p.effective("agents.context_window")
	context:="default"
	if window.layer!="default" { context=display(window.value) }
	b.WriteString(`<div class="minitiles">`)
	for _,tile:=range [][3]string{{"stages","Stages on",fmt.Sprintf("%d / %d",on,len(pageRoles))},{"context","Context window",context},{"base","Base branch",display(p.effective("base_branch").value)}} {
		fmt.Fprintf(b,`<div class="minitile" data-summary="%s"><small>%s</small><b>%s</b></div>`,tile[0],tile[1],esc(tile[2]))
	}
	b.WriteString(`</div></section>`)
}

func (p *page) stageLayers(b *strings.Builder, keys []string) {
	b.WriteString(`<span class="layers" hidden>`)
	start:=b.Len()
	for _,layer:=range [][2]string{{"global","global"},{"project","this project"}} {
		if layer[0]=="project" && p.project==nil { continue }
		for _,key:=range keys {
			if value:=p.layerValue(layer[0],key); value!=nil { fmt.Fprintf(b,`<small>%s: %s%s</small>`,layer[1],esc(display(value)),flag(key!=keys[0]," ("+esc(key)+")")) }
		}
	}
	if mine:=dig(p.mine,strings.Split(keys[0],".")); mine!=nil { fmt.Fprintf(b,`<small>your user file: %s</small>`,esc(display(mine))) }
	if b.Len()==start { b.WriteString(`<small>no file sets it</small>`) }
	b.WriteString(`</span>`)
}

func (p *page) switchCell(b *strings.Builder, role string) {
	key:="roles."+role
	if row,ok:=pageIndex[key]; !ok {
		fmt.Fprintf(b,`<td data-col="on" data-source="default"><span class="switch"><input type="checkbox" role="switch" checked disabled aria-label="%s always runs"></span>`,role)
	} else {
		f:=p.find(key)
		held:=dig(p.fileData(p.file),row.parts)
		fmt.Fprintf(b,`<td data-col="on" data-source="%s"><span class="edit switch" data-file="%s" data-path="%s" data-type="switch"%s%s><input type="checkbox" role="switch"%s%s aria-label="Run the %s stage"></span>%s`,esc(p.source(f)),p.file,key,oldAttr("",held),p.targetAttrs(p.file,row.parts,row),flag(p.roleOn(role)," checked"),flag(!p.Writable || !p.files.has(p.file) || p.show==nil," disabled"),role,p.sourceLine(f))
	}
	p.stageLayers(b,[]string{key})
	b.WriteString(`</td>`)
}

func (p *page) stageCell(b *strings.Builder,role,column,text string) {
	name:=column
	if name=="timeout" { name="stage_timeout_s" }
	keys:=roleChain(role,name)
	f:=p.find(keys...)
	if column=="timeout" && f.layer=="default" { text=defaultTimeout(role) }
	fmt.Fprintf(b,`<td data-col="%s" data-source="%s"`,column,esc(p.source(f)))
	edit:=p.Writable && p.files.has(p.file) && p.show!=nil
	if edit {
		row:=pageRow(keys[0])
		kind:="str"
		if row.Type=="int" || row.Type=="float" { kind="int" }
		parts:=strings.Split(keys[0],".")
		held:=dig(p.fileData(p.file),parts)
		hint:=display(p.inherited(p.file,keys,"").value)
		fmt.Fprintf(b,` data-edit data-file="%s" data-path="%s" data-type="%s"%s%s data-hint="%s" data-label="%s %s"><button type="button" class="cellv" aria-label="Edit %s %s">`,p.file,keys[0],kind,oldAttr("",held),p.targetAttrs(p.file,parts,row),esc(hint),role,column,role,column)
	} else { b.WriteString(">") }
	if text=="" && f.layer=="default" {
		fmt.Fprintf(b,`<span class="value dim" title="%s">%sdefault</span>`,esc(defaultText(keys[len(keys)-1])),flag(column=="model","session "))
	} else {
		if text=="" { text=display(f.value) }
		fmt.Fprintf(b,`<span class="value pill">%s</span>`,esc(text))
	}
	if edit { b.WriteString(`</button>`) }
	b.WriteString(p.sourceLine(f))
	p.stageLayers(b,keys)
	b.WriteString(`</td>`)
}

func (p *page) stageEditor(b *strings.Builder) {
	query:="?scope=global"
	if p.project!=nil { query="?project="+slugQuery(p.Slug) }
	b.WriteString(`<div class="bhead"><h3>Stages</h3><button type="button" class="btn mini" id="show-sources" aria-pressed="false">Show sources</button></div><p class="sintro">What each stage runs on. A stage that sets nothing takes the value in effect above it. Timeouts are in seconds: 21600 for developer, 7200 for other roles. Set 0 to turn a timeout off. Slow local models may need a higher value.</p><div class="tablebox"><table class="stages" id="stages"><tr><th>Stage</th><th>On</th><th>Model</th><th>Runner</th><th>Effort</th><th>Timeout</th></tr>`)
	for _,role:=range pageRoles {
		fmt.Fprintf(b,`<tr data-role="%s"><th scope="row"><a href="/agent/%s%s">%s</a><small class="desc">%s</small></th>`,role,role,query,role,esc(roleText[role]))
		p.switchCell(b,role)
		a:=p.resolved[role]
		p.stageCell(b,role,"model",a.model)
		p.stageCell(b,role,"runner",a.runner)
		p.stageCell(b,role,"effort",a.effort)
		p.stageCell(b,role,"timeout","")
		b.WriteString(`</tr>`)
	}
	b.WriteString(`</table></div>`)
}
