package mission

import (
 "cmp"
 "encoding/json"
 "fmt"
 "maps"
 "math"
 "path/filepath"
 "regexp"
 "slices"
 "strings"
 "time"

 "github.com/benmarte/talos/internal/analytics"
)

// Only the report's window and bounded counts are safe for the page.
func(p *project)report()string{
 data,_:=artifact(filepath.Join(p.state,"quality","latest.json"),64<<10)
 var doc struct {Version int;Repo string;End string `json:"period_end"`;Merged,Scores *int;Judging json.RawMessage}
 if json.Unmarshal(data,&doc)!=nil||doc.Version!=1||doc.Repo!=p.slug||doc.Merged==nil||doc.Scores==nil{return ""}
 t,err:=time.Parse(time.RFC3339Nano,doc.End);layout:="2006-01-02T15:04:05";if t.Nanosecond()!=0{layout+=".000000"};if err!=nil||t.Year()==0||t.Format(layout+"-07:00")!=doc.End{return ""}
 var judging analytics.QualityJudging
 if doc.Judging!=nil{
  var values map[string]json.RawMessage
  if json.Unmarshal(doc.Judging,&values)!=nil||values==nil{return ""}
  for key,dst:=range map[string]*int{"recorded":&judging.Recorded,"skipped":&judging.Skipped,"failed":&judging.Failed}{
   if raw,ok:=values[key];ok{
    var n *int32
    if json.Unmarshal(raw,&n)!=nil||n==nil||*n<0{return ""}
    *dst=int(*n)
   }
  }
 }
 merged,scores:=*doc.Merged,*doc.Scores;if merged<0||merged>math.MaxInt32||scores<0||scores>math.MaxInt32{return ""}
 var results []string;for _,v:=range []struct{n int;label string}{{judging.Recorded,"recorded"},{judging.Skipped,"skipped"},{judging.Failed,"failed"}}{if v.n!=0{results=append(results,fmt.Sprintf("%d %s",v.n,v.label))}}
 note:="";if len(results)>0{note=`<p class="mc-note">Judging · `+strings.Join(results," · ")+`</p>`}
 return fmt.Sprintf(`<div class="mc-report" data-merged="%d" data-scores="%d"><b>Latest report</b><p class="mc-note">Window ending <time datetime="%s">%s</time></p><p>%d merged · %s</p>%s</div>`,merged,scores,doc.End,t.Format("2006-01-02"),merged,plural(scores,"score"),note)
}
var scorerName=regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
type rubric struct{Roles []string;Pass *float64 `json:"pass_score"`}
func(d *Deck)rubrics()map[string]rubric{
 found:=map[string]rubric{};for _,p:=range d.projects{dir:=filepath.Join(p.root,"scorers");for _,name:=range names(dir){if _,ok:=found[name];ok||!scorerName.MatchString(name){continue};var spec map[string]json.RawMessage;if readJSON(filepath.Join(dir,name,"scorer.json"),&spec)&&spec!=nil{var r rubric;json.Unmarshal(spec["roles"],&r.Roles);json.Unmarshal(spec["pass_score"],&r.Pass);found[name]=r}}};return found
}
type scoreSum struct{total float64;count int}
func(d *Deck)quality()string{
 report:="";if d.opt.Only!=""&&len(d.projects)>0{report=d.projects[0].report()}
 var specs map[string]rubric;groups:=[3]map[string]scoreSum{{},{},{}};count:=0;total:=0.0
 for _,row:=range d.all{e:=row.e;if e.Kind()!="scorer"{continue};score,ok:=e.Amount("score");if !ok||score>1{continue};if specs==nil{specs=d.rubrics()};stage:=text(e,"stage");if stage==""{stage="several stages";if roles:=specs[text(e,"scorer")].Roles;len(roles)==1{stage=roles[0]}}
 for j,key:=range []string{stage,cmp.Or(text(e,"stage_profile"),"none"),cmp.Or(text(e,"model"),"unknown")}{a:=groups[j][key];a.total+=score;a.count++;groups[j][key]=a};total+=score;count++}
 counts:=`<p class="mc-foot">Event log · `+plural(count,"advisory score")+` · `+plural(d.runs,"stage run")+`</p>`
 if count==0{if report!=""{return part("quality","mc-panel narrow",head("Quality","")+report+counts)};hint:="No project has recorded an advisory score yet.";if d.opt.Only!=""{hint=`Run <code>talos quality run</code> for a report. Model scoring is optional.`};return part("quality","mc-panel narrow hollow",head("Quality","")+`<p class="mc-empty" data-empty="scores">No scores yet</p><p class="mc-sub">`+hint+`</p>`+counts)}
 var tabs,rows strings.Builder;for j,by:=range []string{"stage","profile","model"}{standing:=show(j==0," standing");fmt.Fprintf(&tabs,`<a class="mc-seg%s" href="#by-%s" data-group-chip="%s"%s>%s</a>`,standing,by,by,show(j==2,` title="the judge's model"`),by);fmt.Fprintf(&rows,`<ul class="mc-scores%s" id="by-%s">`,standing,by);for _,key:=range slices.Sorted(maps.Keys(groups[j])){a:=groups[j][key];avg:=a.total/float64(a.count);color:="amber";if avg>=0.8{color="mint"}else if avg>=0.7{color="cyan"};fmt.Fprintf(&rows,`<li class="c-%s" data-%s="%s" data-score="%.3f"><span>%s</span><i class="%s"></i><b>%.2f</b></li>`,color,by,esc(key),avg,esc(key),vc(100*avg),avg)};rows.WriteString("</ul>")}
 low,high:=math.Inf(1),math.Inf(-1);for _,r:=range specs{if r.Pass!=nil{low=min(low,*r.Pass);high=max(high,*r.Pass)}};passing:="of 1";if low<=high{passing=fmt.Sprintf("pass %.2f",low);if low!=high{passing+=fmt.Sprintf(" to %.2f",high)}};avg:=total/float64(count)
 return part("quality","mc-panel narrow c-cyan",fmt.Sprintf(`<div class="mc-head"><h2>Quality</h2><nav class="mc-segs" aria-label="Group scores by">%s</nav></div>%s<div class="mc-quality"><div class="mc-gauge-big" data-score="%.3f">%s<p><b>%.2f</b><span>%s</span></p></div><div class="mc-score-groups">%s</div></div>%s`,tabs.String(),report,avg,ring(132,56,10,100*avg,fmt.Sprintf("Average judge score %.2f of 1",avg),""),avg,passing,rows.String(),counts))
}
