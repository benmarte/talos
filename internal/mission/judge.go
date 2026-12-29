package mission

import (
 "cmp"
 "encoding/json"
 "maps"
 "path/filepath"
 "regexp"
 "slices"
 "strconv"
 "strings"
 "syscall"
 "time"

 "github.com/benmarte/talos/internal/events"
)

const stale=6*time.Hour
var trailingDigits=regexp.MustCompile(`[0-9]+$`)
var stoppedRun=regexp.MustCompile(`^stop (?:action=wait )?reason=([a-z][a-z0-9-]*)(?: |$)`)
var failures=map[string][2]string{
 "state-unavailable":{"Guard stopped: state unavailable","Check provider access with talos doctor, then run again."},
 "config-unreadable":{"Failed startup: settings unreadable","Fix the project's settings file, then run again."},
 "config-invalid":{"Failed startup: settings invalid","Fix the project's settings, then run again."},
 "scratch-unavailable":{"Guard stopped: no scratch space","Check the temporary folder's space and permissions, then run again."},
 "scripts-missing":{"Failed startup: Talos scripts missing","Install Talos again, then run again."},
 "python-missing":{"Failed startup: python3 missing","Install python3, then run again."},
 "control-unavailable":{"Failed startup: run control unavailable","Check the Talos home folder's permissions, then run again."},
 "identity-unavailable":{"Guard stopped: identity unavailable","Check the configured bot identity, then run again."},
}

type issue struct {
 rows []events.Event
 mergedAt,since time.Time
 recorded,live,participating,merged,elsewhere,stuck,wait,running bool
 inflight,pr,queued,held,listed,building bool
 stage,prStage,why,ask string
 starts map[string]int
 tokens,total,count int
 last string
}
func(p *project) get(n int)*issue{if p.issues[n]==nil{p.issues[n]=&issue{}};return p.issues[n]}
func alive(pid int)bool{return pid>0&&pid<1<<31&&syscall.Kill(pid,0)!=syscall.ESRCH}
func (p *project) readLanes(now time.Time,shared []SharedLane) bool {
 dir:=filepath.Join(p.state,"lanes");seen:=false;local:=map[string]int{}
 for _,name:=range names(dir){if !strings.HasSuffix(name,".json"){continue};var r struct {Issue,PID,PR int;Worktree,Role,TS,Runner,Profile string;Started string `json:"stage_start"`}
 if !readJSON(filepath.Join(dir,name),&r)||r.Issue<=0||r.Worktree==""{continue};seen=true;p.get(r.Issue).recorded=true
 if t:=parse(r.TS);t.IsZero()||now.Sub(t)>stale||!alive(r.PID){continue}
 l:=lane{SharedLane:SharedLane{Repo:p.slug,Issue:r.Issue,Stage:r.Role,Worktree:r.Worktree,PID:r.PID,StartedAt:r.Started,UpdatedAt:r.TS,PR:r.PR,Runner:r.Runner,Profile:r.Profile}}
 // #1713: provider and model sit beside the lane file, for this dispatch only: every binding field must match.
 var s struct {Slug,Worktree,Provider,Model string;Issue,PID int;Started string `json:"stage_start"`}
 if r.Started!=""&&readJSON(filepath.Join(dir,strings.TrimSuffix(name,".json")+".launch"),&s)&&s.Slug==p.slug&&s.Worktree==r.Worktree&&s.Issue==r.Issue&&s.PID==r.PID&&s.Started==r.Started{l.Provider,l.Model=s.Provider,s.Model}
 local[r.Worktree]=len(p.lanes);p.lanes=append(p.lanes,l)
 }
 extra:=map[string]int{}
 for _,r:=range shared {if idx,ok:=local[r.Worktree];ok {l:=&p.lanes[idx];if l.PID==r.PID&&l.Issue==r.Issue&&l.UpdatedAt==r.UpdatedAt&&l.Stage==r.Stage{l.Profile,l.Runner,l.PR,l.Provider,l.Model,l.participating=r.Profile,r.Runner,r.PR,r.Provider,r.Model,true};continue}
 seen=true;i:=p.get(r.Issue);l:=lane{r,true,!(i.recorded&&now.Sub(parse(r.UpdatedAt))>stale)};if idx,ok:=extra[r.Worktree];ok{p.lanes[idx]=l}else{extra[r.Worktree]=len(p.lanes);p.lanes=append(p.lanes,l)} }
 slices.SortStableFunc(p.lanes,func(a,b lane)int{return strings.Compare(a.Worktree,b.Worktree)})
 for idx:=range p.lanes{l:=&p.lanes[idx];l.N=idx+1;if s:=trailingDigits.FindString(filepath.Base(l.Worktree));s!=""&&len(s)<=9{l.N,_=strconv.Atoi(s)};i:=p.get(l.Issue);i.live,i.recorded=true,true;i.participating=i.participating||l.participating;i.building=i.building||l.Stage=="developer";p.Places[l.Issue]=l.Stage}
 return seen
}

type snapshot struct{
 TS string
 CollectTS string `json:"collect_ts"`
 Run struct {Active bool;PID *int;Started,End string}
 Collect map[string]json.RawMessage
 Remote []struct{Number,Issue int;MergedAt string} `json:"merged_remote"`
}
func (p *project) collect(col map[string]json.RawMessage){
 var prs []struct{N,Issue int;Stage string};json.Unmarshal(col["prs"],&prs);byPR:=map[int]int{}
 for _,r:=range prs{if r.Issue>0{i:=p.get(r.Issue);i.pr,i.prStage=true,r.Stage;if byPR[r.N]==0{byPR[r.N]=r.Issue}}}
 var owners []struct{N int;Status,Question string};json.Unmarshal(col["owners"],&owners);for _,o:=range owners{if o.N>0&&o.Status=="unanswered"{p.get(o.N).ask=cmp.Or(o.Question,"(question not readable)")}}
 var blocks [][]json.RawMessage;json.Unmarshal(col["blocked"],&blocks);for _,b:=range blocks{var n int;if len(b)!=2||json.Unmarshal(b[1],&n)!=nil||n<=0{continue};if string(b[0])==`"PR"`{n=cmp.Or(byPR[n],n)};p.get(n).listed=true}
 for _,k:=range []string{"inflight","queued","held"}{var ns []int;json.Unmarshal(col[k],&ns);if k=="queued"{p.queued=len(ns)};for _,n:=range ns{if n<=0{continue};i:=p.get(n);switch k{case "inflight":i.inflight=true;case "held":i.held=true;case "queued":i.queued=true}}}
}
func(p *project)judge(now time.Time,shared []SharedLane){
 p.issues=map[int]*issue{};p.Places=map[int]string{};p.BudgetStopped=map[int]bool{}
 var s snapshot;readJSON(filepath.Join(p.state,"state.json"),&s);p.collect(s.Collect);col:=len(s.Collect)>0;var since,end time.Time;if col{since=parse(s.CollectTS)}
 seen:=p.readLanes(now,shared);p.Running=len(p.lanes)>0||!seen&&s.Run.Active&&(s.Run.PID==nil||alive(*s.Run.PID))&&(parse(s.TS).IsZero()||now.Sub(parse(s.TS))<=stale)
 prs:=map[int]bool{}
 for _,e:=range p.Events{if e.Kind()=="run_end"{if t:=parse(text(e,"ts"));t.After(end){end=t}}
 n,ok:=e.Int("issue");if !ok||n<=0{continue};i:=p.get(int(n));i.rows=append(i.rows,e);t,_:=e.Int("tokens");i.tokens+=int(t)
 if e.Kind()=="merged"{i.merged=true;i.mergedAt=parse(text(e,"ts"));if pr,ok:=e.Int("pr");ok{prs[int(pr)]=true}}}
 for _,m:=range s.Remote{t:=parse(m.MergedAt);if day(t,now)<23||m.Number<=0||prs[m.Number]{continue};i:=p.get(cmp.Or(m.Issue,-m.Number));if !i.merged||i.elsewhere&&(m.Issue==0||t.After(i.mergedAt)){i.merged,i.elsewhere,i.mergedAt=true,true,t}}
 if !p.Running&&!s.Run.Active {began:=parse(s.Run.Started);if found:=stoppedRun.FindStringSubmatch(s.Run.End);found!=nil&&(began.IsZero()||end.Before(began)||!end.Before(since)){if _,ok:=failures[found[1]];ok{p.failure=found[1]}}}
 for _,n:=range slices.Sorted(maps.Keys(p.issues)){i:=p.issues[n];if n<1{continue};i.activity(p,now,since,end);i.attempts();if !i.merged{
  b,moved:=i.blocks(col,since);active:=p.Running;if seen{active=i.live};i.stuck=i.ask!=""||b.open&&!i.running&&(b.hard||!active)
  if col&&!(i.queued||i.inflight||i.pr||i.stuck||i.held||i.running||i.live){moved=false}
  if i.stuck {if i.stopped(b,since){p.BudgetStopped[n]=true};if b.stage!=""{i.stage=b.stage}}else if i.inflight||i.pr||moved||i.running{p.flight++;i.inflight=true;i.wait=i.waits(now,since)}
  if i.stuck||i.inflight{p.Places[n]=cmp.Or(p.Places[n],i.stage)}
 };if i.live||!i.merged&&(i.pr||i.inflight&&!i.stuck||p.BudgetStopped[n]){p.InFlight=append(p.InFlight,n)}}
}
func(i *issue)activity(p *project,now,since,end time.Time){
 latest:=-1;var role,own string;blocked,finished:=false,false
 for j,e:=range i.rows{switch {case e.Kind()=="stage_start":latest,role,blocked,finished=j,text(e,"stage"),false,false;if i.starts==nil{i.starts=map[string]int{}};i.starts[role]=j+1
 case e.Kind()=="blocked":blocked=true
 case e.Kind()=="stage_complete"&&e.Role()==role:finished=true
 case e.Kind()!=""&&e.Kind()==e.Role():own=e.Role();if own!="orchestrator"{delete(i.starts,own)}}}
 i.stage=i.prStage;switch i.stage{case "merge","ready","ci","human-merge":i.stage="merge";case "","blocked","unverified":i.stage=own}
 if i.participating{i.running=!i.merged;return};if latest<0||i.starts[role]!=latest+1||finished{return}
 if i.recorded{if !i.live{return}}else if began:=parse(text(i.rows[latest],"ts"));!began.IsZero(){
  limit,err:=strconv.Atoi(cmp.Or(p.value("agents.roles."+role+".stage_timeout_s"),p.value("agents.stage_timeout_s")));if err!=nil||limit<0{limit=7200;if role=="developer"{limit=21600}}
  if limit>0&&now.Sub(began).Seconds()>float64(limit){i.starts=nil;return};if began.Before(since)||began.Before(end){return}}
 i.running=!blocked&&!i.merged;if i.running{i.stage=role}
}
func(i *issue)waits(now,since time.Time)bool{if i.live||i.running{return false};wait:=i.prStage=="ci";for j:=len(i.rows)-1;j>=0;j--{e:=i.rows[j];k:=e.Kind();r:=text(e,"reason");ci:=r=="ci"||r=="ci-pending";if k=="stage_start"||k!=""&&k!="orchestrator"&&k==e.Role()||k=="run_end"&&ci{if t:=parse(text(e,"ts"));t.After(since){wait,since=ci,t};break}};return wait&&!since.IsZero()&&now.Sub(since)<=stale}
func gate(role string)bool{switch role{case "qa","reviewer","security","adversarial":return true};return false}
func verdict(e events.Event)bool{return e.Kind()!="stage_complete"&&text(e,"verdict")!=""}
func isBlocked(e events.Event)bool{s:=strings.TrimSpace(text(e,"summary"));return text(e,"verdict")=="BLOCKED"||e.Kind()!=""&&e.Kind()==e.Role()&&(strings.HasPrefix(s,"BLOCKED:")||strings.HasPrefix(s,"**BLOCKED:"))}
func(i *issue)attempts(){
 sent:=func(stage string){i.total++;if i.last!=stage{i.count=0};i.count++;i.last=stage};var failed []string;qa:=false
 for _,e:=range i.rows{if !verdict(e){continue};r,v:=e.Role(),text(e,"verdict");switch {case r=="developer":if qa&&len(failed)==0{sent("qa")};failed,qa=failed[:0],false
 case r=="qa":qa=v=="FAIL"
 case gate(r)&&(v=="CHANGES"||v=="FINDINGS"):if qa&&len(failed)==0{sent("qa")};qa=false;if len(failed)==0||slices.Contains(failed,r){sent(r);failed=failed[:0]};failed=append(failed,r)}}
 if (i.building||i.starts["developer"]>0)&&qa&&len(failed)==0{sent("qa")}
}
type block struct {open,hard bool;stage string;when time.Time}
// Replay observations on either side of the collect. A sibling gate passing
// does not clear the gate that asked for help.
func(i *issue)blocks(col bool,since time.Time)(block,bool){
 var b,said block;var failed,by string;moved:=false
 apply:=func(e events.Event,t time.Time){k,v:=e.Kind(),text(e,"verdict");switch {
 case k=="blocked"||k=="budget-blocked":if failed!="closed"{if failed!=""||!b.open{by=failed};b=block{true,k!="blocked"||failed==""||b.open&&b.hard,by,t};said=b;failed=""}
 case k=="merged"||k=="issue-closed":b=block{}
 case isBlocked(e):failed,by=e.Role(),e.Role();b=block{true,true,by,t};said=b
 case k=="stage_start"||k!="stage_complete"&&k==e.Role():stage:=k;if k=="stage_start"{stage=text(e,"stage")};if failed=="closed"{failed=""};if k!="stage_start"&&v!=""&&cellState(v)!="pass"{failed=stage}else if v=="ALREADY_FIXED"||v=="DUPLICATE"{failed="closed";b=block{}}else if stage=="developer"||by==""||by==stage{b=block{}}
 }}
 for _,e:=range i.rows{t:=parse(text(e,"ts"));if !since.IsZero()&&(t.IsZero()||!t.Before(since)){moved=true;continue};apply(e,t)}
 if col {b=block{};if i.listed{b=said;b.open,b.hard=true,true};if moved{for _,e:=range i.rows{t:=parse(text(e,"ts"));if t.IsZero()||!t.Before(since){apply(e,t)}}}}else{moved=len(i.rows)>0}
 return b,moved
}
func(i *issue)stopped(b block,since time.Time)bool{
 i.since=b.when;if i.ask!=""{i.since=time.Time{}}
 if i.since.IsZero(){if len(i.rows)>0{i.since=parse(text(i.rows[len(i.rows)-1],"ts"))};if i.since.IsZero(){i.since=since}}
 why:=strings.TrimSpace(i.ask);budget,found,reason:=false,false,i.ask!=""
 for j:=len(i.rows)-1;j>=0&&(!found||!reason);j--{e:=i.rows[j];v:=text(e,"verdict");if !found&&(e.Kind()=="budget-blocked"||e.Kind()=="blocked"){found=true;budget=e.Kind()=="budget-blocked"};if !reason&&(e.Kind()=="blocked"||v=="FAIL"||v=="FINDINGS"||v=="CHANGES"||v=="RESTAMP_FAIL"||isBlocked(e)){why=cmp.Or(text(e,"summary"),v);reason=true}}
 why,_,_=strings.Cut(why,"\n");i.why=cut(why,200);return budget
}
