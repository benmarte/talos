package dashboard

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestInspect keeps synthetic dashboards up for a look in a local browser. It is
// skipped unless TALOS_UI_INSPECT names a directory that does not exist yet:
//
//	TALOS_UI_INSPECT=/tmp/talos-look go test -count=1 -run '^TestInspect$' -timeout 30m ./internal/dashboard
//
// The directory gets views.json, private to its owner, with the addresses of the
// editor, the local read-only view and the remote view. Everything is on
// 127.0.0.1, at ports of the system's choice, in throwaway homes. The remote
// address is a stand-in for a signed-in edge. Delete views.json to end the test.
func TestInspect(t *testing.T) {
	dir := os.Getenv("TALOS_UI_INSPECT")
	if dir == "" {
		t.Skip("set TALOS_UI_INSPECT to look at the pages")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dir)
	views := map[string]string{}
	open := func(name string, edit bool) *liveFixture {
		f := newLiveFixture(t)
		f.remote("Authorization")
		origin, _ := f.serve(edit)
		_, token, _ := StatusAddress(f.home)
		views[name] = origin + "/?t=" + token
		views[name+"-map"] = origin + "/map/acme-widget.html?t=" + token
		views[name+"-journal"] = f.journal
		return f
	}
	open("editor", true)
	f := open("read-only", false)
	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", f.port))
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	front := http.Server{Handler: &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(target)
		p.Out.Header.Set("Authorization", "Bearer "+f.jwt(nil))
	}}}
	go front.Serve(listener)
	defer front.Close()
	views["remote"] = "http://" + listener.Addr().String() + "/"
	views["remote-map"] = views["remote"] + "map/acme-widget.html"
	views["remote-journal"] = f.journal
	data, err := json.MarshalIndent(views, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "views.json")
	if err := os.WriteFile(list, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(list)
	until, _ := t.Deadline()
	for {
		if _, err := os.Lstat(list); err != nil || !until.IsZero() && time.Until(until) < 15*time.Second {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
