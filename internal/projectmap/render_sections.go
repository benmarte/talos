package projectmap

import (
 "cmp"
 "fmt"
 "strconv"
 "strings"
 "time"
)

func(v *mapView)part(name string,draw func()){
 if v.live{v.WriteString(`<div class="mc-contents" data-part="map-`+name+`">`)}
 draw()
 if v.live{v.WriteString(`</div>`)}
}

func(v *mapView)below(){
 v.WriteString(`<div class="mc-below">`)
 v.part("note",func(){if !v.collected {v.WriteString(`<p class="note">No run state yet: the queue, the next step and the owner questions appear after a <code>talos run</code>. This page shows what the events log knows.</p>`)}})
 v.part("tiles",v.tilesHTML)
 v.part("next",v.nextHTML)
 v.WriteString(`<div class="grid"><main>`)
 v.part("needs",v.needsHTML);v.part("flight",v.flightHTML);v.part("queue",v.queueHTML);v.part("merged",v.mergedHTML)
 v.WriteString(`</main><aside>`)
 v.part("lanes",v.lanesHTML);v.part("activity",v.activityHTML);v.part("track",v.trackHTML);v.part("spend",v.spendHTML)
 v.WriteString(`</aside></div></div>`)
}

func(v *mapView)tilesHTML(){
 t:=v.Tiles
 alert,missing:="",""
 if t.Needs>0 {alert=" alert"};if t.Tokens==nil {missing=" · not recorded"}
 fmt.Fprintf(v,`<div class="kpis"><a class="kpi%s" href="#needs"><b>%d</b><span>needs you</span></a><a class="kpi" href="#flight"><b>%d</b><span>in flight</span></a><a class="kpi" href="#queue"><b>%d</b><span>queued</span></a><div class="kpi"><b>%d</b><span>merged · 7 days</span></div><div class="kpi"><b>%s</b><span>tokens · 7 days%s</span></div></div>`,alert,t.Needs,t.Flight,t.Queued,t.Merged,tokens(t.Tokens),missing)
}

func(v *mapView)nextHTML(){
 if !v.collected{return}
 v.WriteString(`<div class="next"><b>Next step</b> · `+esc(cmp.Or(v.page.Next,"unknown")))
 if v.StateRead!=nil {
  at:=stamp(*v.StateRead)
  v.WriteString(` <span class="muted">(queue as of `+display(at)+` (`+v.since(v.project.age(at),at,"ago")+`))</span>`)
 }
 v.WriteString(`</div>`)
}

// Provider URLs are derived only from the checked remote in Project.locate.
func anchor(href,label string)string{
 if href==""{return esc(label)}
 return `<a href="`+esc(href)+`" target="_blank" rel="noopener noreferrer">`+esc(label)+`</a>`
}
func ref(href string,n int)string{if n<=0{return "—"};return anchor(href,"#"+strconv.Itoa(n))}

var stepClass=map[string]string{"done":" d","running":" r","failed":" f","redone":" x"}
func(v *mapView)row(i *issue,needs bool){
 v.WriteString(`<div class="row"><div><div class="t">`+ref(i.URL,i.Issue)+` `+esc(i.Title)+`</div><div class="sub">`)
 if needs {
  v.WriteString(`<span class="tag stuck">`+esc(i.Kind))
  if i.Since!=""{v.WriteString(` · `+v.since(i.Age,stamp(i.Since),"ago"))}
  v.WriteString(`</span>`)
 }else{
  switch {
  case i.Tag=="waiting for CI":v.WriteString(`<span class="tag">waiting for CI</span>`)
  case i.stalled:v.WriteString(`<span class="tag stalled">`+esc(i.Tag)+` · stalled since `+i.began.Format(time.DateOnly)+`</span>`)
  case i.Tag!="":
   v.WriteString(`<span class="tag run">`+esc(i.Tag))
   if !i.began.IsZero(){v.WriteString(` · running `+v.since(duration(v.project.now.Sub(i.began)),i.began,"words"))}
   v.WriteString(`</span>`)
  }
  if i.Rounds>0 {fmt.Fprintf(v,`fix round %d · `,i.Rounds)}
 }
 if i.PR>0 {
  v.WriteString(`PR `+ref(i.PRURL,i.PR));if i.Stage!=""{v.WriteString(` · stage `+esc(i.Stage))};v.WriteString(` · `)
 }
 if i.Tokens==nil {v.WriteString(`tokens —`)}else{v.WriteString(tokens(i.Tokens)+` tokens`)}
 if !needs && i.stalled {v.WriteString(" · data may be stale — run `talos map --refresh`")}
 v.WriteString(`</div>`)
 if needs {
  if i.asked {v.WriteString(`<div class="ask"><b>Question:</b> `+esc(i.Question)+`</div>`)}else{v.WriteString(`<div class="why">`+esc(i.Why)+`</div>`)}
  step:=i.Next
  if i.asked||i.Kind=="epic · split proposed" {step=anchor(i.URL,strings.TrimSuffix(step,"."))+"."}
  v.WriteString(`<div class="do">To continue: `+step+`</div>`)
 }else if i.Last!=""{v.WriteString(`<div class="why">Last: `+esc(i.Last)+`</div>`)}
 v.WriteString(`</div><ol class="steps">`)
 for _,s:=range i.Steps {v.WriteString(`<li class="s`+stepClass[s.Status]+`">`+s.Name+`</li>`)}
 v.WriteString(`</ol></div>`)
}

func(v *mapView)needsHTML(){
 if len(v.Stuck)==0{return}
 fmt.Fprintf(v,`<section class="needs" id="needs"><h2>Needs you <span class="n">%d</span></h2>`,len(v.Stuck))
 for _,i:=range v.Stuck {v.row(i,true)}
 v.WriteString(`</section>`)
}
func(v *mapView)flightHTML(){
 fmt.Fprintf(v,`<section id="flight"><h2>In flight <span class="n">%d</span></h2><div class="key"><span><i style="background:var(--done)"></i>done</span><span><i style="background:var(--run)"></i>running now</span><span><i style="background:var(--fail)"></i>failed</span><span><i style="background:var(--redo)"></i>redone after a failure</span><span><i style="background:var(--todo)"></i>not reached</span></div>`,len(v.Flight))
 for _,i:=range v.Flight {v.row(i,false)}
 if len(v.Flight)==0{v.WriteString(`<p class="muted">nothing in flight</p>`)}
 v.WriteString(`</section>`)
}
func(v *mapView)queueHTML(){
 if len(v.Queued)==0{return}
 fmt.Fprintf(v,`<section id="queue"><h2>Queued <span class="n">%d</span></h2><table><tr><th>#</th><th>issue</th><th>title</th><th>priority</th><th class="hide-sm">why it waits</th></tr>`,len(v.Queued))
 for _,i:=range v.Queued {
  chip:=`<span class="pri">—</span>`
  if i.Priority!="" {chip=`<span class="pri `+i.Priority+`">`+i.Priority+`</span>`}
  fmt.Fprintf(v,`<tr><td class="nw muted">%d</td><td class="nw">%s</td><td>%s</td><td class="nw">%s</td><td class="hide-sm muted">%s</td></tr>`,i.Position,ref(i.URL,i.Issue),esc(i.Title),chip,i.Wait)
 }
 v.WriteString(`</table></section>`)
}

func tokenBar(value *int64,widest int64,width int)string{
 if value==nil{return "—"}
 px:=0
 if *value>0 {px=max(1,int(float64(width)*float64(*value)/float64(widest)))}
 return `<span class="tok"><i style="width:`+strconv.Itoa(px)+`px"></i>`+tokens(value)+`</span>`
}
func(v *mapView)mergedHTML(){
 if len(v.Merged)==0{return}
 fmt.Fprintf(v,`<section><h2>Merged · last 7 days <span class="n">%d</span></h2><table><tr><th>issue</th><th>title</th><th class="hide-sm">PR</th><th class="hide-sm">merged</th><th class="num">tokens</th></tr>`,len(v.Merged))
 for j,i:=range v.Merged {
  if j==8 {fmt.Fprintf(v,`</table><details><summary>Show %d more</summary><table>`,len(v.Merged)-j)}
  cost:=`<span class="muted">merged elsewhere</span>`
  if !i.Elsewhere {cost=tokenBar(i.Tokens,v.widest,60)}
  fmt.Fprintf(v,`<tr><td class="nw">%s</td><td>%s</td><td class="nw hide-sm">%s</td><td class="nw hide-sm muted">%s</td><td class="nw num">%s</td></tr>`,ref(i.URL,i.Issue),esc(i.Title),ref(i.PRURL,i.PR),v.since(cmp.Or(i.Age,"—"),i.at,"ago"),cost)
 }
 v.WriteString(`</table>`);if len(v.Merged)>8{v.WriteString(`</details>`)};v.WriteString(`</section>`)
}
func(v *mapView)lanesHTML(){
 if len(v.Lanes)==0{return}
 fmt.Fprintf(v,`<section id="lanes"><h2>Lanes <span class="n">%d</span></h2><ul class="lanes">`,len(v.Lanes))
 for _,l:=range v.Lanes {
  what:=esc(l.Role)
  if l.Age!="" {if what!=""{what+=" · "};what+=v.since(l.Age,stamp(l.Start),"words")}
  fmt.Fprintf(v,`<li><span>lane %d · %s</span><span class="muted">%s</span></li>`,l.Number,ref(l.URL,l.Issue),what)
 }
 v.WriteString(`</ul></section>`)
}
func(v *mapView)activityHTML(){
 if len(v.Feed)==0{return}
 label:="latest";if !stamp(v.run.Started).IsZero(){label="this run"}
 v.WriteString(`<section><h2>Activity · `+label+`</h2><ul class="feed">`)
 for j,a:=range v.Feed {
  if j==7{fmt.Fprintf(v,`</ul><details><summary>Show %d earlier</summary><ul class="feed">`,len(v.Feed)-j)}
  what,verdict:=esc(a.What),esc(a.Verdict)
  if a.Class!=""{verdict=`<span class="`+a.Class+`">`+verdict+`</span>`}
  if a.Verdict=="blocked"{what=verdict+": "+what}else if verdict!=""{what+=" "+verdict}
  v.WriteString(`<li><time>`+a.At+`</time><span>`+ref(a.URL,a.Issue)+` `+what+`</span></li>`)
 }
 v.WriteString(`</ul>`);if len(v.Feed)>7 {v.WriteString(`</details>`)};v.WriteString(`</section>`)
}
func(v *mapView)trackHTML(){
 if len(v.Tiers)==0{return}
 v.WriteString(`<section><h2>Priority track</h2>`)
 for _,m:=range v.Tiers {
  name:=`<b>`+m.Name+`</b>`;if m.Current{name=`<span>`+name+`<span class="here">you are here</span></span>`}
  fmt.Fprintf(v,`<div class="tier">%s<span class="muted">%d of %d merged</span></div><div class="meter"><i style="width:%d%%"></i></div>`,name,m.Done,m.Total,m.Done*100/m.Total)
 }
 v.WriteString(`</section>`)
}
func(v *mapView)spendHTML(){
 if len(v.Spend)==0{return}
 v.WriteString(`<section><h2>Top spend · 7 days</h2><table>`)
 for _,i:=range v.Spend {v.WriteString(`<tr><td>`+ref(i.URL,i.Issue)+`</td><td class="num">`+tokenBar(i.Tokens,*v.Spend[0].Tokens,120)+`</td></tr>`)}
 v.WriteString(`<tr class="total"><td class="muted">total</td><td class="num"><b>`+tokens(v.Tiles.Tokens)+`</b></td></tr></table></section>`)
}
