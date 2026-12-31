package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/settings"
)

func TestDashboardStopUsesLiveVisibleSnapshot(t *testing.T) {
	home := t.TempDir()
	d := &dashboard{host: "127.0.0.1:32014", localhost: "localhost:32014", session: token()}
	if err := d.initSettings(t.Context(), Options{Dir: t.TempDir(), Env: []string{"TALOS_HOME=" + home, "PATH=/usr/bin:/bin"}, AllowWrites: true}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, "run-control")
	active := filepath.Join(base, "active")
	if err := os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	id, private := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for _, key := range []string{id, private} {
		dir := filepath.Join(base, key)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		rec := control.Record{ID: key, Visible: key == id, Slug: "example/test", Issue: 19, PID: os.Getpid(), Worktree: "/private/location", Owner: "private-owner"}
		for file, content := range map[string]string{filepath.Join(dir, "info"): rec.JSON(), filepath.Join(dir, "stage"): "developer 19\n", filepath.Join(active, key): ""} {
			if err := os.WriteFile(file, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		life, err := os.OpenFile(filepath.Join(dir, "live"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer life.Close()
		if err := syscall.Flock(int(life.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	req := func(path, body, origin, csrf string, want int) []byte {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "http://"+d.host+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:9999"
		r.AddCookie(&http.Cookie{Name: cookieName, Value: d.session})
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set(settings.CSRFHeader, csrf)
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got HTTP %d want %d", path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	origin := "http://" + d.host
	data := req("/api/runs", "", origin, "", 200)
	var cards []runCard
	if json.Unmarshal(data, &cards) != nil || len(cards) != 1 || cards[0].ID != id || cards[0].Seen != "19:developer" || bytes.Contains(data, []byte("private")) {
		t.Fatalf("unsafe or incorrect cards: %s", data)
	}
	body := `{"id":"` + id + `","mode":"graceful","seen":"19:developer"}`
	stop := func(data string, want int) { t.Helper(); req("/stop-lane", data, origin, d.info.CSRF, want) }
	stop(strings.Replace(body, id, private, 1), 403)
	stop(strings.Replace(body, "19:developer", "", 1), 400)
	stop(strings.Replace(body, "19:developer", "19:reviewer", 1), 409)
	req("/stop-lane", body, "http://evil.invalid", d.info.CSRF, 403)
	req("/stop-lane", body, origin, "wrong", 403)
	d.info.Writable = false
	stop(body, 403)
	d.info.Writable = true
	if _, err := os.Stat(filepath.Join(base, id, "stop")); !os.IsNotExist(err) {
		t.Fatal("rejected request stopped a run")
	}
	draft, err := json.Marshal(settings.SaveRequest{Files: []settings.FileDraft{{File: "global", Path: filepath.Join(home, "talos.pipeline.json"), Changes: []settings.Change{{Op: "set", Key: "dashboard.port", Value: json.RawMessage(`4949`)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if b := req("/api/settings/save", string(draft), origin, d.info.CSRF, 409); !bytes.Contains(b, []byte("run-going")) {
		t.Fatal("unprotected gap between dispatches")
	}
	stop(body, 202)
	if rec, err := d.runs.Status(id); err != nil || rec.Status != control.StatusStopRequested {
		t.Fatalf("stop not requested: %v %s", err, rec.Status)
	}
}
