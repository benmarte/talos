package settings

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/mission"
)

func observerProblem(one *object, seen map[string]bool) string {
	name,_:=one.get("name").(string)
	if !observerName.MatchString(name) { return "name is invalid" }
	if seen[name] { return "name is used twice" }
	stages,_:=one.get("stages").([]any)
	if one.get("stages")!="*" && (len(stages)==0 || !eachString(stages, func(s string)bool {return slices.Contains(observerRoles,s)})) { return "stages names an unknown stage" }
	if collect,_:=one.get("collect").(string); strings.TrimSpace(collect)=="" { return "collect is missing" }
	if rules:=one.get("on_findings"); rules!=nil {
		o,ok:=rules.(*object)
		if !ok { return "on_findings is invalid" }
		for _,key:=range o.keys {
			if key!="*" && !slices.Contains(observerRoles,key) || !oneOf(o.get(key),[]string{"fail","warn","attach"}) { return "on_findings is invalid" }
		}
	}
	if onError:=one.get("on_error"); onError!=nil && !oneOf(onError,[]string{"fail","warn"}) { return "on_error is not fail or warn" }
	seen[name]=true
	return ""
}

func (p *page) panelObservers(b *strings.Builder, last map[string][2]string) {
	panelStart(b,"observers","mc-panel")
	b.WriteString(`<div class="mc-head"><div><h2>Observers</h2><p class="mc-sub">Commands that watch a stage and report findings. Repo key <code>observers</code>; off until a project adds one.</p></div>`)
	if p.project!=nil { b.WriteString(`<a class="btn dashed" href="#sec-observers">+ Add observer</a>`) }
	b.WriteString(`</div>`)
	value:=p.repo.get("observers")
	if text,ok:=value.(string); ok {
		if parsed,err:=parseStrict(text); err==nil { value=p.store.schema.mask([]string{"observers"},parsed) }
	}
	items,_:=value.([]any)
	seen:=map[string]bool{}
	cards:=false
	for _,item:=range items {
		one,ok:=item.(*object)
		if !ok { continue }
		if !cards { b.WriteString(`<div class="mc-observers">`); cards=true }
		name,_:=one.get("name").(string)
		name=cmp.Or(name,"unnamed")
		result,tone:="no result recorded","dim"
		if problem:=observerProblem(one,seen); problem!="" { result,tone="ignored: "+problem,"pink" } else if found,ok:=last[name]; ok { result,tone=found[0],found[1] }
		seconds,_:=wholeNumber(one.get("timeout_s"))
		if seconds<=0 || !isInt(one.get("timeout_s")) { seconds=60 }
		fmt.Fprintf(b,`<article class="mc-observer c-%s" data-observer="%s"><header><h3><svg class="mc-ico" width="12" height="12" viewBox="0 0 10 10" aria-hidden="true"><circle cx="5" cy="5" r="4" fill="none" stroke="currentColor" stroke-width="1.4"/><circle cx="5" cy="5" r="1.5" fill="currentColor"/></svg>%s</h3><span>timeout %ds</span></header><p class="mc-pills"><em>stages</em>`,esc(tone),esc(name),esc(name),seconds)
		stages,ok:=one.get("stages").([]any)
		if !ok {
			stage:=one.get("stages")
			if empty(stage) { stage="*" }
			stages=[]any{stage}
		}
		for _,stage:=range stages { fmt.Fprintf(b,`<span class="mc-stage-chip">%s</span>`,esc(display(stage))) }
		b.WriteString(`</p>`)
		if rules:=digObject(one,"on_findings"); len(keysOf(rules))>0 {
			b.WriteString(`<ul class="mc-rules"><li>on_findings</li>`)
			for _,key:=range slices.Sorted(maps.Keys(rules.vals)) {
				rule:=display(rules.get(key))
				class:=map[string]string{"fail":"pink","warn":"amber","attach":"blue"}[rule]
				fmt.Fprintf(b,`<li class="mc-rule c-%s" data-rule="%s">%s → %s</li>`,cmp.Or(class,"dim"),esc(key),esc(key),esc(rule))
			}
			b.WriteString(`</ul>`)
		}
		onError:=one.get("on_error")
		if empty(onError) { onError="default" }
		fmt.Fprintf(b,`<p class="mc-onerror">on_error %s</p><p class="mc-last">%s</p></article>`,esc(display(onError)),esc(scrub(result)))
	}
	if cards { b.WriteString(`</div>`) } else { b.WriteString(`<p class="mc-empty" data-empty="observers">No observers yet. Add one to watch a stage.</p>`) }
	b.WriteString(`</section>`)
}

func tokenCount(n int64) string {
	for _,u:=range []struct{size int64; suffix string}{{1000000000,"B"},{1000000,"M"},{1000,"K"}} {
		if n<u.size { continue }
		if n>=10*u.size || n%u.size==0 { return strconv.FormatInt(n/u.size,10)+u.suffix }
		return fmt.Sprintf("%.1f%s",float64(n)/float64(u.size),u.suffix)
	}
	return strconv.FormatInt(n,10)
}

func (p *page) panelLimits(b *strings.Builder, facts mission.Facts) {
	panelStart(b,"limits","mc-panel half")
	cap,err:=strconv.ParseInt(strings.TrimSpace(p.show["limits.tokens_per_issue"].text),10,64)
	if err!=nil { cap=0 }
	warn,_:=strconv.ParseFloat(cmp.Or(p.show["limits.warn_at"].text,"0.8"),64)
	warnLabel,percent:="not a share from 0 to 1",""
	if warn>0 && warn<=1 { warnLabel=strconv.FormatFloat(warn,'g',6,64);percent=strconv.Itoa(int(100*warn)) } else { warn=0 }
	label,sentence:="unset","With no cap, no issue is stopped for its tokens."
	if cap!=0 { label,sentence=tokenCount(cap),"An issue over the cap is budget-blocked." }
	fmt.Fprintf(b,`<h2>Limits &amp; spend</h2><p class="mc-sub">limits.tokens_per_issue <b>%s</b> · warn_at <b>%s</b>. %s</p><ul class="mc-spend %s" data-warn="%s"%s>`,label,warnLabel,sentence,meter(100*warn),percent,flag(cap==0 || warn==0," data-uncapped"))
	if len(facts.InFlight)==0 { b.WriteString(`<li class="mc-empty">No issue is in flight.</li></ul></section>`); return }
	type issueTotals struct {tokens,grants int64}
	totals:=make(map[int]issueTotals,len(facts.InFlight))
	for _,issue:=range facts.InFlight { totals[issue]=issueTotals{} }
	for _,e:=range facts.Events {
		issue,ok:=e.Int("issue")
		if !ok { continue }
		sum,staged:=totals[int(issue)]
		if !staged { continue }
		if n,ok:=e.Int("tokens"); ok {sum.tokens+=n}
		if e.Kind()=="budget-blocked" {sum.grants++}
		totals[int(issue)]=sum
	}
	top:=int64(1)
	if cap==0 { for _,t:=range totals { top=max(top,t.tokens) } }
	for _,issue:=range facts.InFlight {
		sum,stopped:=totals[issue],facts.BudgetStopped[issue]
		// A block the owner has lifted grants another full limit. One
		// still pending has not earned that extension yet.
		if !stopped { sum.grants++ }
		limit:=cap*sum.grants
		share:=100*float64(sum.tokens)/float64(cmp.Or(limit,top))
		state,tone:="","cyan"
		if cap!=0 && (stopped || share>=100) {state,tone="budget-blocked","pink"} else if cap!=0 && warn>0 && share>=100*warn {state,tone="warn","amber"}
		fmt.Fprintf(b,`<li data-issue="%d" data-tokens="%d" data-limit="%d" class="%s c-%s"><span>#%d</span><i class="%s"></i><b>%s</b>`,issue,sum.tokens,limit,state,tone,issue,meter(share),tokenCount(sum.tokens))
		var notes []string
		if cap!=0 && sum.grants>1 { notes=append(notes,"of "+tokenCount(limit)+": raised by an earlier block") }
		if stopped { notes=append(notes,"budget-blocked") } else if cap!=0 && share>=100 { notes=append(notes,"over the limit") }
		if len(notes)>0 { b.WriteString("<em>"+strings.Join(notes," · ")+"</em>") }
		b.WriteString(`</li>`)
	}
	b.WriteString(`</ul>`)
	if cap!=0 && warn>0 { fmt.Fprintf(b,`<p class="mc-warnkey">┆ warn at %s%%</p>`,percent) }
	b.WriteString(`</section>`)
}

var skillName=regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Count only concrete skill directories with regular SKILL.md files. Neither
// the skill contents nor a command from them is needed to list the winners.
func installedSkills(dir string, names map[string]bool) {
	entries,_:=os.ReadDir(dir)
	for _,entry:=range entries {
		name:=entry.Name()
		if !entry.IsDir() || !skillName.MatchString(name) || names[name] { continue }
		if info,err:=os.Lstat(filepath.Join(dir,name,"SKILL.md")); err==nil && info.Mode().IsRegular() { names[name]=true }
	}
}

func (p *page) panelSkills(b *strings.Builder,root string,stages []string) {
	panelStart(b,"skills","mc-panel half")
	b.WriteString(`<h2>Skills</h2><p class="mc-sub">One skill per name: role, then repo, then global wins.</p><ul>`)
	repo,global:=map[string]bool{},map[string]bool{}
	roles:=map[string][]string{}
	names:=map[string]bool{}
	roleCount:=0
	if root!="" {
		installedSkills(filepath.Join(root,"skills"),repo)
		installedSkills(filepath.Join(p.home,"skills"),global)
		maps.Copy(names,repo);maps.Copy(names,global)
		for _,role:=range stages {
			if !slices.Contains(pageRoles,role) { continue }
			roleCount++
			found:=map[string]bool{}
			for _,base:=range []string{root,p.home} { installedSkills(filepath.Join(base,"agents",role,"skills"),found) }
			for name:=range found { names[name]=true;roles[name]=append(roles[name],role) }
		}
	}
	start:=b.Len()
	for _,name:=range slices.Sorted(maps.Keys(names)) {
		// A role-specific winner can coexist with the lower scope used by
		// the other roles. Sort by (name, scope) like the list command.
		lower:=len(roles[name])<roleCount
		for _,entry:=range []struct{scope,tone string; applies bool}{{"global","blue",lower && !repo[name] && global[name]},{"repo","violet",lower && repo[name]},{"role","mint",len(roles[name])>0}} {
			if !entry.applies {continue}
			from:=entry.scope+" skills/"
			if entry.scope=="role" { from="role · "+strings.Join(roles[name],", ") }
			fmt.Fprintf(b,`<li data-skill="%s" data-scope="%s"><b>%s</b><span class="c-%s">%s</span>`,esc(name),entry.scope,esc(name),entry.tone,esc(from))
			var shadowed []string
			if entry.scope=="role" && repo[name] { shadowed=append(shadowed,"<s>repo</s>") }
			if entry.scope!="global" && global[name] { shadowed=append(shadowed,"<s>global</s>") }
			if len(shadowed)>0 { b.WriteString("<p>shadows "+strings.Join(shadowed,", ")+"</p>") }
			b.WriteString(`</li>`)
		}
	}
	if b.Len()==start { b.WriteString(`<li class="mc-empty">No skill is installed in any scope.</li>`) }
	b.WriteString(`</ul></section>`)
}
