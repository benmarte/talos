package settings

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var wrapBreaks = strings.NewReplacer("-","-<wbr>",".",".<wbr>","/","/<wbr>","_","_<wbr>")
func wrapped(text string) string { return wrapBreaks.Replace(esc(text)) }

// The profile editor only names the host and port. In particular, a token
// split in the middle of user info must not turn a user name into the host.
func endpoint(value any) string {
	switch v:=value.(type) {
	case *object:
		for _,key:=range keysOf(v) { if host:=endpoint(v.get(key)); host!="" { return host } }
	case []any:
		for _,item:=range v { if host:=endpoint(item); host!="" { return host } }
	case string:
		start:=strings.Index(v,"http://")
		if i:=strings.Index(v,"https://"); i>=0 && (start<0 || i<start) { start=i }
		if start<0 { return "" }
		url:=v[start:]
		token:=url
		if end:=strings.IndexFunc(token,func(r rune)bool {return unicode.IsSpace(r) || strings.ContainsRune("\"<>\\`{}|^",r)}); end>=0 { token=token[:end] }
		parts,ok:=parseURL(token)
		if !ok || parts.host=="" { return "-" }
		rest:=url[len(parts.scheme)+3+len(parts.netloc):]
		if i:=strings.IndexAny(rest,"/?#"); i>=0 { rest=rest[:i] }
		if strings.Contains(rest,"@") { return "-" }
		host:=parts.host
		if strings.Contains(host,":") { host="["+host+"]" }
		addr:=parts.netloc[strings.LastIndexByte(parts.netloc,'@')+1:]
		if strings.HasPrefix(addr,"[") { addr=addr[strings.IndexByte(addr,']')+1:] }
		if _,port,ok:=strings.Cut(addr,":"); ok && port!="" {
			n,err:=strconv.ParseUint(port,10,16)
			if err!=nil { return "-" }
			host+=":"+strconv.FormatUint(n,10)
		}
		return host
	}
	return ""
}

type profileCard struct {
	name, host string
	active, defaulted, refused, merged bool
	body, projectBody, roles, panelRoles *object
	model, runner, mode, address foundValue
}

func mergedBody(global,repo *object) *object {
	out:=newObject()
	for _,body:=range []*object{global,repo} {
		for _,k:=range keysOf(body) { if v:=body.get(k); v!=nil { out.set(k,v) } }
	}
	return out
}

func (p *page) profileCard(ctx context.Context, name string, rawGlobal,rawRepo *object) profileCard {
	// A card answers as if that profile had been chosen, never from the
	// active profile's overrides. The loader may decline a particular view.
	view:=&p.values
	if name!=p.active {
		view=&values{page:p,active:name}
		if cfg,err:=p.load(ctx,name); err==nil { view.readShow(cfg,"agents.") }
	}
	profile:=func(o *object)*object { return digObject(o,"agents","profiles",name) }
	g,r:=profile(p.global),profile(p.repo)
	card:=profileCard{name:name,active:name==p.active,defaulted:dig(p.global,[]string{"agents","profile"})==name,refused:view.show==nil,
		merged:g!=nil && r!=nil,body:mergedBody(g,r),projectBody:r,roles:newObject(),panelRoles:newObject(),
		model:view.effective("agents.model"),runner:view.effective("agents.runner"),mode:view.effective("agents.mode"),address:view.effective("agents.base_url")}
	for _,body:=range []*object{g,r} {
		roles:=digObject(body,"roles")
		for _,role:=range keysOf(roles) {
			v:=digObject(roles,role)
			card.panelRoles.set(role,v)
			card.roles.set(role,mergedBody(digObject(card.roles,role),v))
		}
	}
	global,repo:=profile(rawGlobal),profile(rawRepo)
	card.host=endpoint(mergedBody(global,repo))
	if card.address.value=="unset" || card.address.value=="" || card.address.value==Masked || card.address.layer=="unavailable" {
		if host:=endpoint(repo); host!="" { card.address=foundValue{host,"repo","agents.base_url"} } else if host:=endpoint(global); host!="" { card.address=foundValue{host,"global","agents.base_url"} }
	}
	return card
}

func (c profileCard) setter(key string) string {
	if !c.merged { return "" }
	file:="global"
	if c.projectBody.get(key)!=nil { file="project" }
	return ` <span class="chip `+file+`">`+file+` file</span>`
}

func (p *page) profileChoice(b *strings.Builder) {
	label,emptyLabel:="Active profile","(none)"
	if p.project!=nil { label,emptyLabel="Profile for this project","Use global" }
	parts:=[]string{"agents","profile"}
	value:=dig(p.fileData(p.file),parts)
	current,_:=value.(string)
	fmt.Fprintf(b,`<label>%s <span class="edit" data-file="%s" data-path="agents.profile" data-type="str"%s%s><select%s>`,label,p.file,oldAttr("",value),p.targetAttrs(p.file,parts,pageIndex["agents.profile"]),flag(!p.Writable || !p.files.has(p.file)," disabled"))
	option:=func(name string){ fmt.Fprintf(b,`<option value="%s"%s>%s</option>`,esc(name),flag(name==current," selected"),esc(cmp.Or(name,emptyLabel))) }
	option("")
	for _,name:=range p.profiles { option(name) }
	if current!="" && !slices.Contains(p.profiles,current) { option(current) }
	b.WriteString(`</select></span></label>`)
}

func (p *page) profileEditor(b *strings.Builder) {
	b.WriteString(`<h3>Profiles</h3><p class="choice">`)
	p.profileChoice(b)
	b.WriteString(`<small>The profile requested: a run passes over one it cannot use.</small></p><div class="pcards">`)
	if len(p.cards)==0 { b.WriteString(`<p>No profiles.</p>`) }
	disabled:=flag(!p.Writable," disabled")
	for _,c:=range p.cards {
		name:=esc(c.name)
		fmt.Fprintf(b,`<div class="pcard%s" data-profile="%s"><div class="phead"><h3>%s</h3>`,flag(c.active," active"),name,name)
		if c.active { b.WriteString(`<span class="pill green"><i></i>active`+flag(p.project!=nil," here")+`</span>`) }
		if c.defaulted { b.WriteString(`<span class="pill soft">global default</span>`) }
		b.WriteString(`</div><div class="pmodel"><small>Model</small><b>`)
		model:=""
		if c.body.has("model") {
			model=display(c.body.get("model"))
			b.WriteString(wrapped(model)+c.setter("model"))
		} else if c.refused { b.WriteString(`<span class="dim">-</span>`) } else {
			fmt.Fprintf(b,`<span class="dim">%s</span> %s`,esc(display(c.model.value)),p.chip(c.model))
		}
		b.WriteString(`</b></div><dl>`)
		for _,fact:=range []struct{label,key string; answer foundValue}{{"Runner","runner",c.runner},{"Mode","mode",c.mode},{"Endpoint","endpoint",foundValue{"none","default","agents.profiles."+c.name}}} {
			fmt.Fprintf(b,"<dt>%s</dt><dd>",fact.label)
			switch {
			case fact.key=="endpoint" && c.host!="": b.WriteString(esc(c.host))
			case fact.key!="endpoint" && c.body.has(fact.key): b.WriteString(esc(display(c.body.get(fact.key)))+c.setter(fact.key))
			case fact.answer.layer=="unavailable": b.WriteString("-")
			default: fmt.Fprintf(b,`<span class="value inherited">%s</span> %s`,esc(display(fact.answer.value)),p.chip(fact.answer))
			}
			b.WriteString(`</dd>`)
		}
		b.WriteString(`</dl><div class="proles"><small>Stages it sets`)
		if len(c.roles.keys)>0 {
			fmt.Fprintf(b,` · %d</small><ul>`,len(c.roles.keys))
			for _,role:=range c.roles.keys {
				value:=dig(c.roles,[]string{role,"model"})
				own:=!empty(value) && display(value)!=model
				fmt.Fprintf(b,`<li class="rchip%s">%s`,flag(own," own"),esc(role))
				if own { b.WriteString(`<i>`+wrapped(display(value))+`</i>`) }
				b.WriteString(`</li>`)
			}
			b.WriteString(`</ul>`)
		} else { b.WriteString(`</small><p class="dim">Uses the base stage settings</p>`) }
		b.WriteString(`</div><div class="pfoot">`)
		if p.project!=nil {
			if c.active { fmt.Fprintf(b,`<button type="button" class="btn mini inuse" data-choose-profile="%s" disabled>✓ In use here</button>`,name) } else { fmt.Fprintf(b,`<button type="button" class="btn mini" data-choose-profile="%s"%s>Use here</button>`,name,disabled) }
		} else {
			fmt.Fprintf(b,`<p data-name="%s"><button type="button" class="btn mini" data-op="activate"%s>Make active</button> <button type="button" class="btn mini" data-op="delete_profile"%s>Delete</button></p>`,name,disabled,flag(!p.Writable || c.active || c.defaulted," disabled"))
		}
		fmt.Fprintf(b,`<p data-name="%s"><input placeholder="copy name" maxlength="32"%s> <button type="button" class="btn mini" data-op="duplicate_profile"%s>Duplicate</button></p></div></div>`,name,disabled,disabled)
	}
	path:=p.store.globalPath
	if p.project!=nil && (p.mine==nil || !p.files.has("global")) { path=p.project.Path }
	fmt.Fprintf(b,`<div class="pcard newpcard" id="new-profile" data-new-profile data-prefix="%s"><div class="phead"><h3>New profile</h3></div><label class="np">Name <input data-field="name" placeholder="profile name" maxlength="32"%s></label><label class="np">Runner <select data-field="runner"%s><option value="">inherit</option>`,esc(p.prefix),disabled,disabled)
	labels:=map[string]string{"claude":"Claude Code","pi":"pi","codex":"Codex CLI","gemini":"Gemini CLI","antigravity":"Antigravity","custom":"Custom/local"}
	for _,name:=range runnerNames { fmt.Fprintf(b,`<option value="%s">%s</option>`,name,labels[name]) }
	fmt.Fprintf(b,`</select></label><label class="np">Mode <select data-field="mode"%s><option value="">inherit</option><option value="native">native</option><option value="adapter">adapter</option></select></label><label class="np">Model <input data-field="model" placeholder="model"%s></label><label class="np">Endpoint URL <input data-field="endpoint" placeholder="https://host:port/v1"%s></label><p class="to">Saves to <code data-to-file>%s</code></p><div class="pfoot"><button type="button" class="btn mini" data-op="create_profile"%s>Create</button></div></div></div>`,disabled,disabled,disabled,esc(path),disabled)
}
