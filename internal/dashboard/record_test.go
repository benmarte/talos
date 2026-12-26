package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUIStatusRequiresPublishedOwner(t *testing.T) {
	home := filepath.Join(t.TempDir(), "new")
	inactive := func() {
		t.Helper()
		if origin, secret, stopped := StatusAddress(home); origin != "" || secret != "" || stopped {
			t.Fatal("status disclosed an unverified address")
		}
	}
	inactive()
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("status created a home")
	}
	o := startUIOwner(t, home, 7744)
	if err := o.publish(7745); err != nil {
		t.Fatal(err)
	}
	origin, secret, stopped := StatusAddress(home)
	if origin != "http://127.0.0.1:7744" || secret == "" || secret != o.bootstrap || stopped {
		t.Fatal("status did not use the live operator listener")
	}
	live := filepath.Join(home, uiLive)
	data, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	var r uiRecord
	if json.Unmarshal(data, &r) != nil || r.RemotePort != 7745 || r.PID != os.Getpid() || r.Token != secret {
		t.Fatal("incomplete live record")
	}
	for _, name := range []string{uiLive, uiBind} {
		if info, err := os.Lstat(filepath.Join(home, name)); err != nil || info.Mode() != 0600 {
			t.Fatal("record not private:", name)
		}
	}
	if err := os.Chmod(live, 0644); err != nil {
		t.Fatal(err)
	}
	inactive()
	if err := os.Chmod(live, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, live+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(live+".old", live); err != nil {
		t.Fatal(err)
	}
	inactive()
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	// Same PID and bytes, different inode: neither status nor the old
	// publisher's cleanup may mistake this for the active server.
	if err := os.WriteFile(live, data, 0600); err != nil {
		t.Fatal(err)
	}
	inactive()
	o.close()
	if _, err := os.Lstat(live); err != nil {
		t.Fatal("old server removed a replacement record")
	}
}

func TestUIRejectsUnsafeBookmarks(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, uiBind)
	const valid = `{"port":7000,"token":"0123456789abcdef"}`
	for _, data := range []string{
		`{"port":true,"token":"0123456789abcdef"}`,
		`{"port":65536,"token":"0123456789abcdef"}`,
		`{"port":7000,"token":"0123456789abcdeG"}`,
		`{"port":7000,"port":7001,"token":"0123456789abcdef"}`,
		`{"port":7000,"token":"0123456789abcdef","writable":null}`,
		valid + strings.Repeat(" ", 4096), valid + `{}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		o := startUIOwner(t, home, 0)
		if o.port != 0 || o.bootstrap != "" {
			t.Fatal("reused malformed bookmark")
		}
		o.close()
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "unrelated")
	if err := os.WriteFile(target, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	o := startUIOwner(t, home, 0)
	defer o.close()
	if o.port != 0 || o.bootstrap != "" {
		t.Fatal("read bookmark through symlink")
	}
	o.port = 7900
	if err := o.publish(0); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != valid {
		t.Fatal("publication followed a symlink")
	}
}

func TestUIBookmarkBoundToPortAndPrivilege(t *testing.T) {
	home := t.TempDir()
	prior := "0123456789abcdef"
	legacy := fmt.Sprintf(`{"port":7000,"token":%q}`, prior)
	if err := os.WriteFile(filepath.Join(home, uiBind), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name     string
		request  int
		bound    int
		writable bool
		rotate   bool
	}{
		{"legacy read-only bookmark", 0, 7000, false, false},
		{"saved port busy", 0, 7001, false, true},
		{"explicit new port", 7002, 7002, false, true},
		{"enable writes", 0, 7002, true, true},
		{"same writable server", 7002, 7002, true, false},
		{"disable writes", 0, 7002, false, true},
	} {
		o := startUIOwner(t, home, step.request)
		if step.name == "saved port busy" && o.port != 7000 {
			t.Fatal("did not try the saved port first")
		}
		o.port, o.writable = step.bound, step.writable
		if err := o.publish(0); err != nil {
			t.Fatal(err)
		}
		if (o.bootstrap != prior) != step.rotate || !uiToken.MatchString(o.bootstrap) {
			t.Fatal("wrong token rotation:", step.name)
		}
		prior = o.bootstrap
		o.close()
		if origin, secret, _ := StatusAddress(home); origin != "" || secret != "" {
			t.Fatal("status exposed a saved bookmark while offline")
		}
	}
}
