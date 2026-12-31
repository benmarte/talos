package settings

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
)

// Keep only the facts the notifier needs, never the value from a secrets file.
type sinkPresence struct { set, valid, https bool }

func presence(value []byte) sinkPresence {
	return sinkPresence{len(value)>0,bytes.IndexFunc(value,unicode.IsControl)<0,bytes.HasPrefix(value,[]byte("https://")) && len(value)>8}
}

func sinkFile(path string, user bool, wanted map[string]bool) map[string]sinkPresence {
	if !filepath.IsAbs(path) { return nil }
	if user {
		dir,err:=filepath.EvalSymlinks(filepath.Dir(path))
		if err!=nil { return nil }
		for ; ; dir=filepath.Dir(dir) {
			if _,err:=os.Lstat(filepath.Join(dir,".git")); !os.IsNotExist(err) { return nil }
			if filepath.Dir(dir)==dir { break }
		}
	}
	raw,info,err:=readOwn(path)
	if err!=nil || info==nil || info.Size()>1<<20 || info.Mode().Perm()&0022!=0 || user && info.Mode()!=0600 { return nil }
	if stat,ok:=info.Sys().(*syscall.Stat_t); !ok || stat.Nlink!=1 { return nil }
	out:=make(map[string]sinkPresence)
	for line:=range bytes.Lines(raw) {
		line=bytes.TrimSuffix(bytes.TrimSuffix(line,[]byte("\n")),[]byte("\r"))
		key,value,ok:=bytes.Cut(bytes.TrimPrefix(line,[]byte("export ")),[]byte("="))
		if !ok || !wanted[string(key)] { continue }
		if _,seen:=out[string(key)]; seen { continue }
		if n:=len(value); n>=2 && (value[0]=='\'' || value[0]=='"') && value[n-1]==value[0] { value=value[1:n-1] }
		out[string(key)]=presence(value)
	}
	return out
}

func (p *page) sinks() map[string]string {
	wanted:=map[string]bool{}
	for _,name:=range []string{"SLACK_WEBHOOK_URL","DISCORD_WEBHOOK_URL","TEAMS_WEBHOOK_URL","SLACK_BOT_TOKEN","DISCORD_BOT_TOKEN","BUZZ_BOT_PRIVATE_KEY","BUZZ_RELAY_URL","PIPELINE_SLACK_CHANNEL","PIPELINE_DISCORD_CHANNEL","PIPELINE_BUZZ_CHANNEL","PIPELINE_BUZZ_RELAY"} { wanted[name]=true }
	// The loader has already applied its deny list to env:NAME. Never
	// probe a denied name (even through a repository-supplied alias).
	refs:=map[string]string{}
	for _,key:=range builtinSecrets {
		text:=p.show[key].text
		ref,_,_:=strings.Cut(text," ")
		if !IsReference(ref) || !strings.HasSuffix(text," (set)") { continue }
		alias:=strings.TrimPrefix(ref,"env:")
		if alias=="MODEL_FROM_TOKEN" || alias=="CLAUDE_API_CREDITS_KEY" { continue }
		refs[key]=alias
		wanted[alias]=true
	}
	var repo map[string]sinkPresence
	if p.project!=nil { repo=sinkFile(filepath.Join(p.project.Root,".env"),false,wanted) }
	user:=sinkFile(filepath.Join(p.home,".env"),true,wanted)
	legacy,set:=p.env["TALOS_HERMES_ENV"]
	if !set && p.env["HOME"]!="" { legacy=filepath.Join(p.env["HOME"],".hermes",".env") }
	hermes:=sinkFile(legacy,true,wanted)
	local:=func(name string)sinkPresence {
		if value:=p.env[name]; value!="" { return presence([]byte(value)) }
		return repo[name]
	}
	secret:=func(name,key string)bool {
		hit:=local(name)
		viaRef:=false
		if !hit.set && key!="" && p.show[key].text!="" {
			name=refs[key]
			if name=="" {return false}
			viaRef=true
			hit=local(name)
		}
		if !hit.set {hit=user[name]}
		if !hit.set {hit=hermes[name]}
		return hit.set && hit.valid && (!viaRef || !strings.HasSuffix(key,".webhook") || hit.https)
	}
	configured:=func(key string)bool {return local("PIPELINE_"+strings.ToUpper(key)).set || p.show["notifications."+key].text!=""}
	out:=make(map[string]string)
	for _,sink:=range []string{"slack","discord","teams"} {
		prefix:="notifications."+sink+"."
		hook,token:=prefix+"webhook",prefix+"bot_token"
		channel:=sink!="teams" && configured(sink+"_channel")
		switch {
		case secret(strings.ToUpper(sink)+"_WEBHOOK_URL",hook) || channel && secret(strings.ToUpper(sink)+"_BOT_TOKEN",token): out[sink]="configured"
		case channel:out[sink]="channel set, no key found"
		case p.show[hook].text!="" || p.show[token].text!="":out[sink]="its secret was not found"
		}
	}
	var lacks []string
	if !configured("buzz_channel") { lacks=append(lacks,"channel") }
	if !secret("BUZZ_BOT_PRIVATE_KEY","notifications.buzz.bot_key") { lacks=append(lacks,"key") }
	if !secret("BUZZ_RELAY_URL","") && !configured("buzz_relay") { lacks=append(lacks,"relay") }
	if len(lacks)==0 { out["buzz"]="configured" } else if len(lacks)<3 { out["buzz"]="no "+strings.Join(lacks," or ")+" found" }
	if p.show["notifications.cmd"].text!="" { out["cmd"]="configured" }
	return out
}

func (p *page) panelNotifications(b *strings.Builder) {
	panelStart(b,"notifications","mc-panel half")
	b.WriteString(`<h2>Notifications</h2><p class="mc-sub">Where messages go, and which events send one. No event picked means all.</p><ul class="mc-sinks">`)
	sinks:=p.sinks()
	for _,name:=range []string{"slack","discord","teams","buzz","cmd"} {
		status:=cmp.Or(sinks[name],"not configured")
		fmt.Fprintf(b,`<li class="%s" data-sink="%s"><i></i>%s<span class="mc-sr"> %s</span></li>`,flag(status=="configured","lit"),name,name,status)
	}
	b.WriteString(`</ul><h3>notifications.events</h3><div class="mc-events">`)
	text:=strings.ReplaceAll(p.show["notifications.events"].text,`\n`," ")
	events:=strings.FieldsFunc(text,func(r rune)bool { return r==',' || unicode.IsSpace(r) })
	chosen:=make(map[string]bool,len(events))
	for _,name:=range events { chosen[name]=true }
	seen:=make(map[string]bool)
	for _,name:=range append([]string{"merged","blocked","pr-opened","issue-closed","orchestrator","info"},events...) {
		if seen[name] {continue};seen[name]=true
		fmt.Fprintf(b,`<button type="button" class="%s" data-event="%s" aria-pressed="%t"%s>%s</button>`,flag(chosen[name],"on"),esc(name),chosen[name],flag(!p.Writable," disabled"),esc(name))
	}
	b.WriteString(`</div></section>`)
}
