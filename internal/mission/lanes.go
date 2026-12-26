package mission

import (
 "cmp"
 "fmt"
 "os"
 "path/filepath"
 "slices"
 "strconv"
 "strings"

 "github.com/benmarte/talos/internal/control"
)

func runState(r control.Record)(string,string,string){
 if r.Live(){switch r.Stage{
 case "ci","wait-ci","wait-ci-pending":return "waiting-ci","Waiting for CI",""
 case "wait-blocked","wait-owner","wait-human-merge":return "blocked","Blocked: waiting for a person","See Needs you, or the pull request to merge."
 case "wait-state-unavailable":return "state-unavailable","State unavailable: retrying",failures["state-unavailable"][1]
 case "wait-none":return "idle","Idle: no work found",""
 case "admitted":return "starting","Starting",""};if strings.HasPrefix(r.Stage,"wait-"){return "waiting","Waiting",""};return "active","Driver active",""}
 _,reason,_:=strings.Cut(r.Result,":");if f,ok:=failures[reason];ok{return reason,f[0],f[1]}
 switch r.Status{case control.StatusFailed:return "failed","Failed"+show(r.Stage=="admitted"," startup"),"Read the private log, then run again."
 case control.StatusInterrupted,control.StatusStale,control.StatusStopFailed:return "interrupted","Not confirmed live","Check the checkout for unfinished work before running again."};return "ended","",""
}
func(d *Deck)status()string{var out strings.Builder;for _,p:=range d.projects{if p.failure!=""&&!slices.ContainsFunc(d.controls,func(r control.Record)bool{return r.Slug==p.slug&&strings.HasSuffix(r.Result,":"+p.failure)}){f:=failures[p.failure];fmt.Fprintf(&out,`<p class="mc-note" data-state="%s"><b>%s</b> · %s. %s</p>`,p.failure,esc(p.slug),esc(f[0]),esc(f[1]))}}
 for _,r:=range d.waits[:min(5,len(d.waits))]{fmt.Fprintf(&out,`<p class="mc-note" data-state="waiting-ci"><b>#%d</b> · %s · Waiting for CI, no lane held</p>`,r.n,esc(r.p.slug))};if len(d.waits)>5{fmt.Fprintf(&out,`<p class="mc-note">and %d more waiting for CI</p>`,len(d.waits)-5)};return out.String()}
func(d *Deck)runHTML(r control.Record,old bool)string{
 key,words,step:=runState(r);if words!=""{words+="."};if !old&&step!=""{words+=" "+step};issue:="queue";if r.Issue!=0{issue=strconv.Itoa(r.Issue)};label:=esc(fmt.Sprintf("%s #%s · %s · %s",r.Slug,issue,r.Stage,r.ID));buttons:="";const now=`<button type="button" data-stop="now">Stop now</button>`
 if r.Live(){if r.Status==control.StatusRunning{buttons=`<button type="button" data-stop="graceful">Stop lane</button> `+now}else if _,err:=os.Lstat(filepath.Join(filepath.Dir(r.Log),"now"));os.IsNotExist(err){buttons=now}}
 log,err:=control.Store{Home:d.opt.Home}.Log(r.ID);if err!=nil{log="Log unavailable"}
 return fmt.Sprintf(`<div class="mc-run" data-run="%s" data-seen="%s" data-label="%s"><b>%s</b> · %s · <span role="status">%s</span> %s <span data-state="%s">%s</span> %s<details><summary>Private log</summary><small>%s</small><pre>%s</pre></details></div>`,esc(r.ID),esc(r.Seen()),label,label,esc(r.Owner),esc(r.Status),esc(r.Result),key,esc(words),buttons,esc(d.homePath(r.Log)),esc(log))
}
func(l laneRef)state(driver *control.Record)string{
 key,words,step:="held","Lane held: stage not confirmed","";i:=l.p.issues[l.Issue]
 if driver!=nil{if driver.Stage!=l.Stage||driver.Result!=""{key,words,step=runState(*driver)}else{key,words="working","Working"}}else if !l.participating&&i!=nil&&i.running&&i.starts[l.Stage]>0{key,words="working","Working"};if step!=""{words+=". "+step};return `<p class="mc-note" data-state="`+key+`">`+esc(words)+`</p>`
}
func(d *Deck)laneHTML(l laneRef,index int,driver,match *control.Record)string{
 p,role,n:=l.p,l.Stage,l.Issue;here:=!p.visitor&&!l.visiting;at:=max(0,slices.Index(p.Stages,role));progress:=percent(2*at+1,2*len(p.Stages));num:=index;if d.opt.Only!=""{num=l.N}
 details:=[]string{"lane "+strconv.Itoa(num),p.slug,cmp.Or(role,"?")};if !d.opt.Remote{if p.visitor||l.participating{details=append(details,d.homePath(l.Worktree),show(l.PR>0,fmt.Sprintf("PR #%d",l.PR)),show(l.Profile!="","profile "+l.Profile),l.Runner)}else{details=append(details,cmp.Or(p.resolve(role,"model"),"session default"),p.resolve(role,"runner"))}}
 var pills,track strings.Builder;for _,s:=range details{if s!=""{fmt.Fprintf(&pills,`<span%s>%s</span>`,show(s==role,` class="tone"`),esc(s))}};for j:=range p.Stages{track.WriteString(`<i`+show(j==at,` class="at"`)+show(j<at,` class="on"`)+`></i>`)}
 extra,round,tokens,shown:="","",0,"-";if here{i:=p.issues[n];tokens=i.tokens;if tokens!=0{shown=short(tokens)};if i.total>0{round=fmt.Sprintf(`<em class="mc-tag c-amber">fix round %d</em>`,i.total)};extra=badge([]*project{p},n,"")};if d.opt.Live{extra+=l.state(driver)};if match!=nil{extra+=d.runHTML(*match,false)}
 return fmt.Sprintf(`<article class="mc-lane c-%s" data-lane="%d" data-issue="%d" data-progress="%d">%s<div class="mc-lane-main"><h3>%s<span>%s</span>%s</h3><p class="mc-pills">%s</p>%s<div class="mc-track">%s</div></div><dl><div><dt>In stage</dt><dd data-figure="stage">%s</dd></div><div><dt>Tokens</dt><dd data-figure="tokens" data-value="%d">%s</dd></div></dl></article>`,tone(role),index,n,progress,ring(64,26,5,float64(progress),fmt.Sprintf("%d percent through the stages",progress),fmt.Sprintf("%d%%",progress)),p.link(n,"#"+strconv.Itoa(n),"b"),esc(cmp.Or(p.title(n),"in "+stageName(cmp.Or(role,"?")))),round,pills.String(),extra,track.String(),cmp.Or(d.since(parse(l.StartedAt),"long"),"-"),tokens,shown)
}
func(d *Deck)lanesHTML()string{
 var cards strings.Builder;used:=map[string]bool{}
 for j,l:=range d.lanes{var driver,match *control.Record;for idx:=range d.controls{r:=&d.controls[idx];if r.Slug==l.p.slug&&r.PID==l.PID&&r.Worktree==l.Worktree&&(r.Status==control.StatusRunning||r.Status==control.StatusStopRequested){driver=r;if match==nil&&r.Issue==l.Issue&&!used[r.ID]{match=r;used[r.ID]=true}}};cards.WriteString(d.laneHTML(l,j+1,driver,match))}
 held:=len(d.lanes);free:=max(0,d.maxLanes-held);drawn:=free;if d.opt.Only==""{drawn=min(free,max(1,4-held))}
 if drawn>0{card:=`<article class="mc-lane free" data-lane="free">`+ring(64,26,5,0,"Lane free","—")+`<div class="mc-lane-main"><h3><b>free</b><span>Waiting for the next issue</span></h3></div></article>`;for range drawn{cards.WriteString(card)}}
 more:="";if free>drawn{more=`<p class="mc-foot">and `+plural(free-drawn,"more free slot")+`</p>`}
 type work struct{slug string;n int};seen:=map[work]bool{};for _,r:=range d.controls{k:=work{r.Slug,r.Issue};if !used[r.ID]{cards.WriteString(d.runHTML(r,seen[k]))};seen[k]=true;seen[work{r.Slug,0}]=true}
 return part("lanes","mc-panel wide",head("Lanes",fmt.Sprintf("%d of %d slots held",held,d.maxLanes))+d.status()+`<div class="mc-lanes">`+cards.String()+`</div>`+more+`<p class="mc-foot">Tokens count finished stages; the running stage reports when it ends.</p>`)
}
