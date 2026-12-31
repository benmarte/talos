package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/mission"
)

func TestLegacyFleetSavedSnapshot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", home)
	if err := os.Mkdir(filepath.Join(home,".git"),0700); err != nil { t.Fatal(err) }
	file := filepath.Join(home,"linked.pipeline.json")
	if err := os.WriteFile(file,[]byte(`{"agents":{"profile":" private-profile "}}`),0600); err != nil { t.Fatal(err) }
	entries := map[string]mission.Entry{
		"a/old": {Root:filepath.Join(home,"gone"), File:"gone.html", Raw:json.RawMessage(`{"updated":"2026-12-04","state_read":"2026-12-02T23:59:59Z","tiles":{"merged_7d":2,"tokens_7d":null,"needs":3},"needs":[{"issue":7,"title":"<pending>","url":"javascript:bad"},{"issue":9,"since":"2026-11-10"}]}`)},
		"z/new": {Root:home, Config:file, File:"new map.html", Raw:json.RawMessage(`{"updated":"2026-12-09","provider":"github","state_read":"2025-01-01","run":{"going":true,"role":"qa","issue":4,"lanes":1},"tiles":{"merged_7d":3,"tokens_7d":1500000,"needs":1},"needs":[{"issue":8,"title":"private-title","since":"2026-12-01","url":"https://example.invalid/8?token=private-token"}]}`)},
		"b/idle": {Raw:json.RawMessage(`{"state_read":"2026-12-03T00:00:00Z","updated":"2026-12-04","run":{"going":"true","lanes":11},"tiles":{"needs":-1,"merged_7d":true,"tokens_7d":0}}`)},
	}
	d := &dashboard{}
	now := time.Date(2026,12,10,0,0,0,0,time.UTC)
	local := d.legacyFleet(entries,now,false,true)
	for _, want := range []string{
		`Running now</span><b>1</b><small>1 lane`, `Merged, last 7 days</span><b>5</b>`,
		`Tokens, last 7 days</span><b>1.5M</b>`, `All 4 blocked issues`, `qa on #4 · 1 lane`,
		`No state read since 2 Dec`, `Last run 4 Dec`, `Tokens 7d</span><b class="v">–</b>`,
		`Tokens 7d</span><b class="v">0</b>`, `folder missing`, `href="/map/new%20map.html"`,
		`href="/project/z/new"`, `>private-profile</span>`, `data-forget="a/old"`,
		`&lt;pending&gt;`, `target="_blank" rel="noopener noreferrer"`,
	} {
		if !strings.Contains(local,want) { t.Errorf("missing %q",want) }
	}
	for _, bad := range []string{"gone.html","javascript:",`href="/project/a/old"`,`id="add"`} {
		if strings.Contains(local,bad) { t.Errorf("unexpected %q",bad) }
	}
	for _, ordered := range [][]string{{`data-project="z/new"`,`data-project="a/old"`,`data-project="b/idle"`},{"a/old · #9","z/new · #8","a/old · #7"}} {
		rest := local
		for _, part := range ordered {
			_, tail, found := strings.Cut(rest,part)
			if !found { t.Fatalf("missing or out of order: %s",part) }
			rest = tail
		}
	}
	remote := d.legacyFleet(entries,now,true,true)
	for _, bad := range []string{home,"private-","/project/","data-forget","<button","<form"} {
		if strings.Contains(remote,bad) { t.Errorf("remote exposed %q",bad) }
	}
	if !strings.Contains(remote,`href="/map/new%20map.html"`) || !strings.Contains(remote,"z/new · #8") { t.Error("remote lost dashboard or blocked issue") }
	if strings.Contains(d.legacyFleet(entries,now,false,false),"data-forget") { t.Error("read-only fleet offered removal") }
}
