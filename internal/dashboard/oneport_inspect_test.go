package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/access"
)

// TestInspectAccess keeps one synthetic dashboard up that has an address of its
// own, for tests/go_auth_browser.js or a look by hand. It is skipped unless
// TALOS_ACCESS_INSPECT names a directory that does not exist yet:
//
//	TALOS_ACCESS_INSPECT=/tmp/talos-access go test -count=1 -run '^TestInspectAccess$' -timeout 30m ./internal/dashboard
//
// The directory gets views.json, private to its owner: the two addresses, both on
// this machine, and the names and the password of made-up accounts. Everything is
// in throwaway homes on a port of the system's choice. Delete views.json to end it.
func TestInspectAccess(t *testing.T) {
	dir := os.Getenv("TALOS_ACCESS_INSPECT")
	if dir == "" {
		t.Skip("set TALOS_ACCESS_INSPECT to look at the pages")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dir)
	f := newOnePort(t, nil)
	docs := f.project("acme/docs", "docs")
	for i, days := range []int{0, 0, 2, 5} {
		f.event(f.root, `"event":"merged","issue":`+string(rune('1'+i))+`,"pr":`+string(rune('1'+i)), days)
	}
	f.past(1, "acme/widget", f.root, 1, "ok:merged", 50*time.Hour)
	f.past(2, "hidden/vault-"+marker, f.vault, 4242, "failed:state-unavailable", 20*time.Hour)
	f.past(3, "acme/docs", docs, 12, "ok:finished", 5*time.Hour)
	f.past(4, "acme/widget", f.root, 21, "failed:state-unavailable", time.Hour)
	// What makes the earlier layout's table wide: long titles, and merges that name
	// no tokens. The browser script looks at it on a phone.
	when := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	f.write(filepath.Join(f.root, ".git", "talos", "state.json"), `{"ts":"`+when+`","collect_ts":"`+when+`","collect":{},"merged_remote":[`+
		`{"issue":123456,"number":123457,"title":"Let the import of old customers go on after a record without an address or a name","mergedAt":"`+when+`"},`+
		`{"number":123459,"title":"internal/importer/customers_without_an_address_or_a_name_test.go","mergedAt":"`+when+`"}]}`)
	port := f.origin[strings.LastIndexByte(f.origin, ':'):]
	// TALOS_ACCESS_INSPECT_SHARED=none turns public pages on and shares nothing.
	shared := os.Getenv("TALOS_ACCESS_INSPECT_SHARED")
	f.change(func(s *access.State) error {
		s.Config.URL = "http://talos.localhost" + port
		s.Config.Public.Enabled = true
		if shared == "none" {
			return nil // the signed-out pages with nothing shared
		}
		if err := SetPublic(s, "acme/docs", "", docs, Summary); err != nil {
			return err
		}
		return SetPublic(s, "acme/widget", "", f.root, Stages)
	})
	_, key, _ := StatusAddress(f.home)
	raw, err := json.MarshalIndent(map[string]string{
		"away": "http://talos.localhost" + port, "local": f.origin, "link": f.origin + "/?t=" + key,
		"admin": "ann", "viewer": "vic", "limited": "lim", "password": testPassword, "marker": marker, "shared": shared,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "views.json")
	if err := os.WriteFile(list, append(raw, '\n'), 0600); err != nil {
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
