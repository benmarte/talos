package mission

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTickerScalarsAndSavedRunCommand(t *testing.T) {
	o := fixture(t)
	put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"2026-12-07T10:00:00Z","event":"blocked","issue":5,"summary":true}
{"ts":"2026-12-07T10:00:00Z","event":"blocked","issue":6,"summary":0}
{"ts":"2026-12-07T10:00:00Z","event":"scorer","issue":7,"scorer":"judge","score":0}
{"ts":"2026-12-07T10:00:00Z","event":"scorer","issue":8,"scorer":"judge"}
`)
	o.Writable = true
	page := Build(t.Context(), o).Dashboard()
	for _, want := range []string{"#5 · True</span>", "<span>#6</span>", "#7 · judge 0</span>", "#8 · judge None</span>", "cd " + o.Root + " &amp;&amp; talos run"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q", want)
		}
	}
	o.Writable = false
	if page = Build(t.Context(), o).Dashboard(); strings.Contains(page, o.Root) || strings.Contains(page, "Runs start in a terminal") || strings.Contains(page, "Run the queue") || !strings.Contains(page, "#7 · judge 0</span>") {
		t.Error("a served page that only shows says how to start a run, or lost its events")
	}
	o.Live = false
	if page = Build(t.Context(), o).Dashboard(); strings.Contains(page, o.Root) || !strings.Contains(page, "<code>talos run</code>") {
		t.Error("the saved page says where the checkout is, or lost the command")
	}
	o.Entries, o.Only = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}, ""
	if page = Build(t.Context(), o).Fleet(""); strings.Contains(page, o.Root) || strings.Count(page, "<code>talos run</code>") != 2 {
		t.Error("the saved Fleet page says where a checkout is, or lost a command")
	}
	o.Live, o.Writable = true, true
	if page = Build(t.Context(), o).Fleet(""); !strings.Contains(page, "cd "+o.Root+" &amp;&amp; talos run") {
		t.Error("the served Fleet page lost the full command")
	}
	o.Writable = false
	if page = Build(t.Context(), o).Fleet(""); strings.Contains(page, o.Root) || strings.Contains(page, "Runs start in a terminal") || !strings.Contains(page, `href="/map/acme-repo.html">Dashboard</a>`) {
		t.Error("a Fleet page that only shows says how to start a run, or lost its links")
	}
}
