package mission

import (
 "cmp"
 "fmt"
 "maps"
 "regexp"
 "slices"
 "strconv"
 "strings"
)

func(d *Deck)throughput()string{
 var groups,chips strings.Builder
 for _,days:=range []int{7,14,30}{chunk:=d.merges[30-days:];top,total:=max(1,slices.Max(chunk)),sum(chunk);standing:=show(days==14," standing")
 fmt.Fprintf(&chips,`<a class="mc-seg%s" href="#range-%dd" data-range-chip="%dD">%dD</a>`,standing,days,days,days)
 fmt.Fprintf(&groups,`<div class="mc-range%s" id="range-%dd" data-range="%dD"><p class="mc-total" data-total="%d"><b>%d</b><span>merged in %d days</span></p><ol class="mc-bars">`,standing,days,days,total,total,days)
 for j,n:=range chunk{t:=d.opt.Now.AddDate(0,0,j+1-days);tag:="";if days<=14{tag=t.Weekday().String()[:1]}else if j%5==4{tag=strconv.Itoa(t.Day())};fmt.Fprintf(&groups,`<li data-day="%s" data-count="%d" title="%d merged on %s"><i class="%s"></i><span>%s</span></li>`,t.Format("2006-01-02"),n,n,t.Format("02 Jan"),vc(100*float64(n)/float64(top)),tag)};groups.WriteString(`</ol></div>`)}
 return part("throughput","mc-panel half",`<div class="mc-head"><h2>Throughput</h2><nav class="mc-segs" aria-label="Range">`+chips.String()+`</nav></div>`+groups.String())
}
func(d *Deck)tokensHTML()string{roles:=slices.Sorted(maps.Keys(d.byRole));slices.SortStableFunc(roles,func(a,b string)int{return cmp.Compare(d.byRole[b],d.byRole[a])});var rows strings.Builder;total:=d.cached
 for j,r:=range roles{n:=d.byRole[r];total+=n;if j>=10{continue};fmt.Fprintf(&rows,`<li data-role="%s" data-tokens="%d"><span>%s</span><i class="%s"></i><b>%s</b></li>`,esc(r),n,esc(r),vc(100*float64(n)/float64(max(1,d.byRole[roles[0]]))),short(n))}
 share:=percent(d.cached,total);return part("tokens","mc-panel half",fmt.Sprintf(`<div class="mc-head"><div><h2>Tokens by stage</h2><p class="mc-sub">Last 7 days%s.</p></div><div class="mc-cache c-violet" data-cache-share="%d">%s<p><b>%d%%</b><span>from cache</span></p></div></div><ul class="mc-token-rows">%s</ul>`,show(d.opt.Only=="",", all projects"),share,ring(56,22,6,float64(share),fmt.Sprintf("%d percent of tokens served from cache",share),""),share,cmp.Or(rows.String(),`<li class="mc-empty">No stage has reported its tokens this week.</li>`)))
}
func cellState(v string)string{switch v{
 case "PASS","APPROVED","CLEAR","CONFIRMED","RESTAMP_PASS","PR_OPENED","ALREADY_FIXED","DUPLICATE":return "pass"
 case "CHANGES","FINDINGS","RESTAMP_FAIL":return "fix-round"
 case "BLOCKED","FAIL","NEEDS_MORE_INFO","SECURITY_THREAT":return "blocked"};return ""}
var observerReason=regexp.MustCompile(`observer \S+(?:: \d+ new finding\(s\)| collect failed)`)
var summaryWord=regexp.MustCompile(`^\W*([A-Z_]+)`)
func failureSummary(s string)bool{if m:=summaryWord.FindStringSubmatch(s);m!=nil{state:=cellState(m[1]);return state=="fix-round"||state=="blocked"};return false}

type cell struct{pos int;state string}
// A command completion isn't another vote. Pair it with the next gate
// verdict on that project's issue before deciding which cells to keep.
func(d *Deck)verdicts(stage string)[]cell{
 pending:=map[issueRef][]cell{};owned:=map[issueRef]bool{};var merged,ran []cell
 for j,row:=range d.all{p,e:=row.p,row.e;n,ok:=e.Int("issue");key:=issueRef{p,int(n)};k:=e.Kind()
 if k=="merged"&&ok&&len(p.When[stage])>0&&slices.Contains(p.Stages,stage){merged=append(merged,cell{j,"skipped"})}
 if stage!=e.Role()&&stage!=text(e,"stage")||k=="stage_start"||k=="scorer"{continue};v:=text(e,"verdict");state:=cellState(v)
 if k=="stage_complete"{pending[key]=append(pending[key],cell{j,state});continue}
 switch{case isBlocked(e):state="blocked";case row.observerFailed:state="observer-failed";case k==stage&&v==""&&!gate(stage):state="pass"};if state==""{continue}
 owned[key]=true;ran=append(ran,cell{j,state});if rows:=pending[key];len(rows)>0{pending[key]=rows[:len(rows)-1]}}
 for key,rows:=range pending{hasOwn:=owned[key];for _,c:=range rows{if c.state!=""&&(c.state!="pass"||!hasOwn){ran=append(ran,c);owned[key]=true}}}
 for _,c:=range merged{r:=d.all[c.pos];n,_:=r.e.Int("issue");if !owned[issueRef{r.p,int(n)}]{ran=append(ran,c)}}
 slices.SortFunc(ran,func(a,b cell)int{return cmp.Compare(a.pos,b.pos)});return ran[max(0,len(ran)-14):]
}
func(d *Deck)gates()string{
 var out strings.Builder;out.WriteString(head("Gate verdicts","last 14 runs per stage · pass rate")+`<table class="mc-gates"><tbody>`)
 for _,stage:=range d.flow{cells:=d.verdicts(stage);fmt.Fprintf(&out,`<tr data-stage="%s"><th scope="row">%s</th><td><div class="mc-cells">`,esc(stage),esc(stage));out.WriteString(strings.Repeat(`<i class="mc-cell no-run" data-cell="no-run"></i>`,14-len(cells)));passed,ran:=0,0
 for _,c:=range cells{e:=d.all[c.pos].e;v:=cmp.Or(text(e,"verdict"),"finished");if c.state=="skipped"{v="skipped"}else{ran++};if c.state=="pass"{passed++};if n,ok:=e.Int("issue");ok{v=fmt.Sprintf("#%d %s",n,v)};fmt.Fprintf(&out,`<i class="mc-cell %s" data-cell="%s" title="%s"></i>`,c.state,c.state,esc(v))}
 rate,label:="","—";if ran>0{rate=strconv.Itoa(percent(passed,ran));label=rate+"%"};fmt.Fprintf(&out,`</div></td><td data-rate="%s">%s</td></tr>`,rate,label)}
 out.WriteString(`</tbody></table><p class="mc-key">`);for _,x:=range [][2]string{{"pass","PASS · APPROVED · CLEAR"},{"fix-round","CHANGES · FINDINGS (fix round)"},{"blocked","BLOCKED · FAIL"},{"observer-failed","observer failed it"},{"skipped","skipped: condition not met"},{"no-run","no run"}}{fmt.Fprintf(&out,`<span><i class="mc-cell %s"></i>%s</span>`,x[0],x[1])};out.WriteString(`</p>`);return part("gates","mc-panel wide",out.String())
}
