package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStageCannotAcquireEditorOrRecoverBookmark(t *testing.T){
 home:=t.TempDir()
 for _,key:=range []string{"TALOS_RUN_SEAL","TALOS_RUN_STARTED","TALOS_RUN_BASE_BLOB","TALOS_RUN_DRAFT","TALOS_LANE_STOP","TALOS_DETACHED","TALOS_RESULT_READONLY","TALOS_ROLE","TALOS_DISPATCH_ID"}{
  for _,writable:=range []bool{false,true}{
   o:=Options{Managed:true,AllowWrites:writable,Dir:home,Env:[]string{"TALOS_HOME="+home,key+"=1"}}
   if owner,err:=o.acquire(t.Context(),0);err==nil||owner!=nil{t.Fatalf("accepted %s with writable=%v",key,writable)}
  }
 }
 if entries,err:=os.ReadDir(home);err!=nil||len(entries)!=0{t.Fatal("refused launch touched the dashboard home")}
}

func TestManagedBootstrapReuseAndStop(t *testing.T) {
	home := t.TempDir()
	opt := Options{Dir: t.TempDir(), Managed: true, AllowWrites: true, Env: []string{"HOME=" + home, "TALOS_HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	start := func() (*url.URL, <-chan error) {
		t.Helper()
		done := make(chan error, 1)
		reader, writer := io.Pipe()
		defer reader.Close()
		go func() { err := Serve(ctx, "127.0.0.1:0", "", writer, opt); writer.CloseWithError(err); done <- err }()
		line, err := bufio.NewReader(reader).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(strings.TrimSpace(strings.TrimPrefix(line, "ui=")))
		if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Query().Get("t") == "" {
			t.Fatal("no local bootstrap")
		}
		return u, done
	}
	u, done := start()
	origin := "http://" + u.Host
	jar, _ := cookiejar.New(nil)
	client := http.Client{Jar: jar, Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	request := func(method, path string, tokens []string, csrf string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+path, nil)
		if err != nil {
			t.Fatal("request")
		}
		for _, token := range tokens {
			req.Header.Add("X-Talos-Token", token)
		}
		if csrf != "" {
			req.Header.Set("Origin", origin)
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("local request failed")
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("request returned %d instead of %d", resp.StatusCode, want)
		}
		return data
	}
	opt.SettingsPage = true
	var second bytes.Buffer
	if err := Serve(ctx, "127.0.0.1:0", "", &second, opt); err != nil || second.String() != "settings="+origin+"/global?"+u.RawQuery+"\n" {
		t.Fatal("second command did not reuse running listener", err)
	}
	opt.SettingsPage = false
	readOnly := opt
	readOnly.AllowWrites = false
	second.Reset()
	if err := Serve(ctx, "127.0.0.1:0", "", &second, readOnly); err == nil || second.Len() != 0 {
		t.Fatal("read-only launch disclosed an editor credential")
	}
	token := u.Query().Get("t")
	request("POST", "/shutdown", []string{token, token}, "", 403)
	request("POST", "/shutdown", []string{"wrong"}, "", 403)
	request("GET", "/global?"+u.RawQuery, nil, "", 200)
	var session sessionInfo
	if err := json.Unmarshal(request("GET", "/api/session", nil, "", 200), &session); err != nil || !session.Managed || !session.Writable || session.CSRF == "" {
		t.Fatal("missing managed session")
	}
	request("POST", "/shutdown", nil, "bad-csrf", 403)
	request("POST", "/shutdown", nil, session.CSRF, 200)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "ui.json")); !os.IsNotExist(err) {
		t.Fatal("active record leaked")
	}
	opt.Service = true
	if err := Serve(ctx, "127.0.0.1:0", "", io.Discard, opt); err != nil || ctx.Err() != nil {
		t.Fatal("service ignored explicit stop")
	}
	opt.Service = false
	next, again := start()
	if next.Host != u.Host || next.RawQuery != u.RawQuery {
		t.Fatal("bookmark did not survive restart")
	}
	request("GET", "/api/session", nil, "", 403)
	if err := StopUI(ctx, home, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := <-again; err != nil {
		t.Fatal(err)
	}
	opt = readOnly
	locked, last := start()
	if locked.Host != u.Host || locked.RawQuery == u.RawQuery {
		t.Fatal("old edit credential survived mode change")
	}
	request("GET", "/?"+u.RawQuery, nil, "", 403)
	readonlyPage:=request("GET","/?"+locked.RawQuery,nil,"",200)
	if bytes.Contains(readonlyPage,[]byte(`action="/shutdown"`))||bytes.Contains(readonlyPage,[]byte(`data-csrf=`)){t.Fatal("read-only page offers shutdown")}
	if err:=json.Unmarshal(request("GET","/api/session",nil,"",200),&session);err!=nil||session.Writable{t.Fatal("wrong session permissions")}
	request("POST","/shutdown",nil,session.CSRF,403)
	request("GET","/alive",nil,"",204)
	if err := StopUI(ctx, home, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := <-last; err != nil {
		t.Fatal(err)
	}
}
