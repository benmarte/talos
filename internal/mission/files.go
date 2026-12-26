package mission

import (
 "cmp"
 "encoding/json"
 "fmt"
 "io"
 "net/url"
 "os"
 "path/filepath"
 "regexp"
 "runtime"
 "slices"
 "strconv"
 "strings"
 "syscall"
 "time"
)

// Open each component without following links. State artifacts can be
// written by agents: a FIFO or a link must not turn into a dashboard read.
func directory(path string)*os.Root{
 if !filepath.IsAbs(path){return nil}
 // Darwin's standard temporary paths use system-owned aliases to /private.
 if runtime.GOOS=="darwin"&&(strings.HasPrefix(path,"/var/")||strings.HasPrefix(path,"/tmp/")){path="/private"+path}
 dir,err:=os.OpenRoot("/");if err!=nil{return nil}
 for part:=range strings.SplitSeq(filepath.Clean(path),"/"){
  if part==""{continue}
  info,err:=dir.Lstat(part)
  if err!=nil||!info.IsDir(){dir.Close();return nil}
  next,err:=dir.OpenRoot(part)
  dir.Close()
  if err!=nil{return nil}
  opened,err:=next.Stat(".")
  if err!=nil||!os.SameFile(info,opened){next.Close();return nil}
  dir=next
 }
 return dir
}
func openDir(path string)*os.File{
 dir:=directory(path);if dir==nil{return nil};defer dir.Close()
 f,_:=dir.Open(".");return f
}
func names(path string)[]string{dir:=openDir(path);if dir==nil{return nil};defer dir.Close();ns,_:=dir.Readdirnames(-1);slices.Sort(ns);return ns}
func artifact(path string,limit int64)([]byte,time.Time){
 dir:=directory(filepath.Dir(path));if dir==nil{return nil,time.Time{}};defer dir.Close()
 name:=filepath.Base(path)
 before,err:=dir.Lstat(name);if err!=nil||!before.Mode().IsRegular(){return nil,time.Time{}}
 f,err:=dir.OpenFile(name,os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK,0);if err!=nil{return nil,time.Time{}};defer f.Close()
 st,err:=f.Stat();if err!=nil||!os.SameFile(before,st)||!st.Mode().IsRegular()||st.Size()>limit||st.Mode().Perm()&0022!=0{return nil,time.Time{}}
 stat:=st.Sys().(*syscall.Stat_t);if stat.Uid!=uint32(os.Getuid())||stat.Nlink!=1{return nil,time.Time{}}
 data,err:=io.ReadAll(io.LimitReader(f,st.Size()+1));if err!=nil||int64(len(data))!=st.Size(){return nil,time.Time{}};return data,st.ModTime()
}
func readJSON(path string,v any)bool{b,_:=artifact(path,32<<20);return json.Unmarshal(b,v)==nil}
type observerKey struct {issue int;role,name string}
type finding struct {time time.Time;count int}
func(p *project)readObservers(){
 root:=filepath.Join(p.state,"observers");p.observers=map[observerKey]finding{};p.ObserverLast=map[string][2]string{};last:=map[string]time.Time{}
 take:=func(path string,n int,role,name string){data,t:=artifact(path,8<<20);var v struct{Role,Observer string;Findings []json.RawMessage};if json.Unmarshal(data,&v)!=nil||v.Findings==nil{return};role,name=cmp.Or(role,v.Role),cmp.Or(v.Observer,name);key:=observerKey{n,role,name};count:=len(v.Findings);if !t.Before(p.observers[key].time){p.observers[key]=finding{t,count}};if !t.Before(last[name]){last[name]=t;words,tone:="clean","mint";if count>0{words,tone=plural(count,"finding"),"amber"};p.ObserverLast[name]=[2]string{fmt.Sprintf("%s · #%d %s",words,n,role),tone}}}
 for _,id:=range names(root){n,err:=strconv.Atoi(id);if err!=nil||n<=0{continue};for _,role:=range names(filepath.Join(root,id)){dir:=filepath.Join(root,id,role);if role=="last.json"{take(dir,n,"","");continue};dir=filepath.Join(dir,"results");for _,file:=range names(dir){if name,ok:=strings.CutSuffix(file,".json");ok{take(filepath.Join(dir,file),n,role,name)}}}}
}
var titleUnsafe=regexp.MustCompile(`[^A-Za-z0-9_-]`)
var scp=regexp.MustCompile(`^(?:[^/@:]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
func(p *project)links(env []string,home string){
 dir:=envValue(env,"XDG_RUNTIME_DIR");if dir==""&&home!=""{dir=filepath.Join(home,".cache")};if filepath.IsAbs(dir){parts:=strings.Split(p.slug,"/");p.titlePrefix=filepath.Join(dir,"talos/meta",titleUnsafe.ReplaceAllString(strings.Join(parts[max(0,len(parts)-2):],"/"),"_")+".issue.")}
 raw,_:=artifact(filepath.Join(filepath.Dir(p.state),"config"),1<<20);origin:=false;remote:=""
 for line:=range strings.SplitSeq(string(raw),"\n"){line=strings.TrimSpace(line);if strings.HasPrefix(line,"["){origin=strings.EqualFold(line,`[remote "origin"]`);continue};k,v,ok:=strings.Cut(line,"=");if ok&&origin&&strings.EqualFold(strings.TrimSpace(k),"url"){remote=strings.Trim(strings.TrimSpace(v),`"`)}}
 if m:=scp.FindStringSubmatch(remote);m!=nil{remote="ssh://"+m[1]+"/"+m[2]}
 host:="";var parts []string
 if u,err:=url.Parse(remote);err==nil&&u.Hostname()!=""&&!strings.ContainsAny(u.Host,"@<>\"'\\ \t\r\n"){host=u.Hostname();if u.Scheme=="https"||u.Scheme=="http"{host=u.Host};parts=strings.Split(strings.TrimSuffix(strings.Trim(u.EscapedPath(),"/"),".git"),"/")}
 repo:=strings.Trim(p.value("vcs.repo"),"/")
 switch cmp.Or(p.value("vcs.provider"),p.meta.Provider,"github"){
 case "github","github-api":if strings.Count(repo,"/")!=1{repo=strings.Join(parts[max(0,len(parts)-2):],"/")};if repo!=""&&!strings.ContainsAny(repo,"?#@\\\r\n "){p.issueBase="https://"+cmp.Or(host,"github.com")+"/"+repo+"/issues/"}
 case "azure":org,project:=p.value("vcs.azure.org_url"),p.value("vcs.azure.project");if len(parts)==4&&parts[0]=="v3"{org=cmp.Or(org,"https://dev.azure.com/"+parts[1]);project=cmp.Or(project,parts[2])}else if idx:=slices.Index(parts,"_git");idx>0&&idx<len(parts)-1{org=cmp.Or(org,"https://"+host+"/"+strings.Join(parts[:idx-1],"/"));project=cmp.Or(project,parts[idx-1])};if u,err:=url.Parse(org);err==nil&&u.Scheme=="https"&&u.User==nil&&u.Host!=""&&u.RawQuery==""&&u.Fragment==""&&project!=""{if value,err:=url.PathUnescape(project);err==nil{project=value};p.issueBase=strings.TrimRight(org,"/")+"/"+url.PathEscape(project)+"/_workitems/edit/"}
 default:if host!=""{sep:="/issues/";if p.value("vcs.provider")=="gitlab"{sep="/-/issues/"};p.issueBase="https://"+host+"/"+strings.Join(parts,"/")+sep}
 }
}
func(p *project)title(n int)string{if p.titlePrefix==""{return ""};b,_:=artifact(p.titlePrefix+strconv.Itoa(n),64<<10);line,_,_:=strings.Cut(string(b),"\n");line=cut(strings.TrimSuffix(line,"\r"),300);if strings.HasPrefix(line,"{")||strings.Contains(line,`"documentation_url"`){return ""};return line}
func(p *project)link(n int,inner,tag string)string{if p.issueBase!=""{return `<a href="`+esc(p.issueBase)+strconv.Itoa(n)+`" target="_blank" rel="noopener noreferrer">`+inner+`</a>`};return "<"+tag+">"+inner+"</"+tag+">"}
