package mission

import (
 "fmt"
 "os"
 "path/filepath"
 "strings"
 "testing"
 "time"
)

func fixture(t *testing.T) Options {
 t.Helper()
 home,err:=filepath.EvalSymlinks(t.TempDir());if err!=nil{t.Fatal(err)}
 root:=filepath.Join(home,"repo")
 state:=filepath.Join(root,".git","talos")
 if err:=os.MkdirAll(state,0700);err!=nil{t.Fatal(err)}
 return Options{Home:filepath.Join(home,".talos"),Env:[]string{"HOME="+home,"PATH="},Root:root,State:state,Only:"acme/repo",Now:time.Date(2026,12,7,12,0,0,0,time.UTC),Live:true}
}
func put(t *testing.T,path,body string){t.Helper();if err:=os.MkdirAll(filepath.Dir(path),0700);err!=nil{t.Fatal(err)};if err:=os.WriteFile(path,[]byte(body),0600);err!=nil{t.Fatal(err)}}
func TestCollectBoundaryAndObserverVerdict(t *testing.T){
 o:=fixture(t)
 put(t,filepath.Join(o.State,"state.json"),`{"collect_ts":"2026-12-07T10:00:00Z","collect":{"blocked":[["issue",5]],"prs":[{"issue":7,"n":22,"stage":"ci"}]}}`)
 put(t,filepath.Join(o.State,"events.jsonl"),`{"ts":"2026-12-07T11:00:00Z","event":"stage_complete","role":"qa","issue":2,"verdict":"PASS"}
{"ts":"2026-12-07T11:00:01Z","event":"qa","role":"qa","issue":2,"verdict":"FAIL","summary":"PASS: everything passed"}
{"ts":"2026-12-07T11:00:02Z","event":"blocked","issue":2,"summary":"observer fmt: 1 new finding(s) <tag>"}
{"ts":"2026-12-07T09:30:00Z","event":"developer","role":"developer","issue":5,"verdict":"PR_OPENED"}
{"ts":"2026-12-07T11:01:00Z","event":"budget-blocked","issue":6}`)
 page:=Build(t.Context(),o).Dashboard()
 for _,want:=range []string{`data-cell="observer-failed"`,`data-waiting-ci="1"`,`#5 · acme/repo`,`observer fmt: 1 new finding(s) &lt;tag&gt;`,`data-state="waiting-ci"`}{if !strings.Contains(page,want){t.Errorf("missing %s",want)}}
 _,qa,_:=strings.Cut(page,`<tr data-stage="qa">`)
 qa,_,_=strings.Cut(qa,`</tr>`)
 if !strings.Contains(qa,`data-rate="0"`)||strings.Contains(page,"<tag>"){t.Error("command completion counted as a gate, or raw summary leaked")}
 facts:=Records(o.Root,nil,o.Now);if !facts.BudgetStopped[6]||facts.Places[7]!="merge"{t.Fatalf("stopped=%v places=%v",facts.BudgetStopped,facts.Places)}
}
func TestLaneIdentityAndRemoteIsolation(t *testing.T){
 o:=fixture(t);stamp:="2026-12-07T11:15:00Z";tree:=o.Root+"-lane-7"
 put(t,filepath.Join(o.State,"lanes","one.json"),fmt.Sprintf(`{"issue":9,"role":"qa","pid":%d,"worktree":%q,"ts":%q,"stage_start":%q}`,os.Getpid(),tree,stamp,stamp))
 o.Shared=[]SharedLane{{Repo:o.Only,Worktree:tree,Issue:9,Stage:"qa",PID:os.Getpid(),StartedAt:stamp,UpdatedAt:stamp,Profile:"local-only"}}
 local:=Build(t.Context(),o).Dashboard();if strings.Count(local,`class="mc-lane c-`)!=1||!strings.Contains(local,"1 live · 1 of 4 lanes held · 3 free")||!strings.Contains(local,`data-state="held"`)||strings.Contains(local,"local-only")||strings.Contains(local,tree){t.Error("a shared dispatch is the same local lane, said once, without claiming work and without its path")}
 put(t,filepath.Join(o.State,"events.jsonl"),`{"event":"blocked","issue":8,"summary":"See /private/logs/driver for details"}`)
 o.Entries=map[string]Entry{o.Only:{Root:o.Root,File:"acme-repo.html"}};o.Only="";o.Writable=true;o.Remote=true
 remote:=Build(t.Context(),o).Fleet("");for _,secret:=range []string{o.Root,"/private/logs","local-only","/project/","data-forget=","<form","/shutdown","data-stop=","Runs start in a terminal"}{if strings.Contains(remote,secret){t.Errorf("remote page disclosed %q",secret)}}
}
func TestQualityRejectsLinkedAndForeignReports(t *testing.T){
 o:=fixture(t);path:=filepath.Join(o.State,"quality","latest.json");report:=`{"version":1,"repo":"acme/repo","period_end":"2026-12-05T23:38:12.025631-05:00","scores":0,"merged":5,"detail":"private detail"}`
 put(t,path,report);d:=Build(t.Context(),o);if page:=d.Dashboard();!strings.Contains(page,"5 merged · 0 scores")||strings.Contains(page,"private detail"){t.Error("only aggregate report facts may be shown")}
 put(t,path,strings.Replace(report,"acme/repo","acme/elsewhere",1));if strings.Contains(d.Dashboard(),"Latest report"){t.Error("foreign report displayed")}
 if err:=os.Remove(path);err!=nil{t.Fatal(err)};put(t,path+".other",report);if err:=os.Symlink(path+".other",path);err!=nil{t.Fatal(err)};if strings.Contains(d.Dashboard(),"Latest report"){t.Error("followed linked report")}
}
