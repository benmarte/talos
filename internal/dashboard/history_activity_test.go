package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/history"
	"github.com/benmarte/talos/internal/webui"
)

// activityRows appends stage events of one driver process to the project's log:
// each line is "+<seconds> <json without ts and run_id>", after began.
func activityRows(t *testing.T, journal string, pid int, began time.Time, lines ...string) {
	t.Helper()
	var out strings.Builder
	for _, line := range lines {
		var after int
		at, body, _ := strings.Cut(line, " ")
		if _, err := fmt.Sscanf(at, "+%d", &after); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, `{"ts":%q,"run_id":"%d-%s",%s`+"\n", began.Add(time.Duration(after)*time.Second).UTC().Format(time.RFC3339),
			pid, began.UTC().Format("20060102T150405Z"), body[1:])
	}
	f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(out.String()); err != nil {
		t.Fatal(err)
	}
}

// ownAndSibling records one run's stages, with a retry and a launch without usage,
// and the same issue's stages in a sibling run, which must never show with it.
func ownAndSibling(t *testing.T, journal string, pid int, began time.Time) {
	t.Helper()
	activityRows(t, journal, pid, began,
		`+2 {"event":"stage_start","role":"orchestrator","stage":"developer","issue":31,"dispatch_id":"7001-1"}`,
		`+5 {"event":"stage_attempt","role":"developer","issue":31,"dispatch_id":"7001-1","attempt_index":1,"verdict":"FAIL","runner":"claude","model":"claude-first","tokens":10}`,
		`+9 {"event":"stage_complete","role":"developer","issue":31,"dispatch_id":"7001-1","attempt_index":2,"verdict":"PASS","runner":"codex","model":"gpt-second","tokens":0,"input_tokens":0,"duration_s":4}`,
		`+10 {"event":"developer","role":"developer","issue":31,"pr":131,"dispatch_id":"7001-1","verdict":"PR_OPENED"}`,
		`+11 {"event":"stage_start","role":"orchestrator","stage":"qa","issue":31,"pr":131,"dispatch_id":"7001-2"}`,
		`+15 {"event":"stage_complete","role":"qa","issue":31,"pr":131,"dispatch_id":"7001-2","verdict":"PASS","duration_s":3}`)
	activityRows(t, journal, pid+1000, began.Add(-time.Hour),
		`+2 {"event":"stage_complete","role":"qa","issue":31,"dispatch_id":"7001-1","verdict":"PASS","runner":"claude","model":"sibling-model","tokens":999}`)
}

func attemptText(a history.Attempt) string {
	val := func(p *int64) string {
		if p == nil {
			return "missing"
		}
		return fmt.Sprint(*p)
	}
	name := func(p *string) string {
		if p == nil {
			return "missing"
		}
		return *p
	}
	return fmt.Sprintf("%s/%d/%s/%s/%s", a.Step, a.Launch, name(a.Runner), name(a.Model), val(a.Tokens))
}

func TestHistoryDetailHoldsTheAgentActivityOfTheRun(t *testing.T) {
	f := newLiveFixture(t)
	f.ended(1, "acme/widget", 31, "ok:merged", 3*time.Hour, true)
	origin, local := f.serve(true)
	list := f.runs(local, origin+"/api/history")
	began, err := time.Parse(time.RFC3339, list.Rows[0].Started)
	if err != nil {
		t.Fatal(err)
	}
	ownAndSibling(t, f.journal, 40001, began)

	text, _ := f.ask(local, "GET", origin+"/api/history/run?run="+list.Rows[0].Run, 200, "", nil)
	var detail history.Detail
	if err := json.Unmarshal([]byte(text), &detail); err != nil || detail.Activity == nil {
		t.Fatalf("%v %s", err, text)
	}
	var got []string
	for _, a := range detail.Activity.Attempts {
		got = append(got, attemptText(a))
	}
	// The retry is its own row, a recorded 0 is 0, no usage is missing, and the sibling run's row is not here.
	if want := "Build/1/claude/claude-first/10 Build/2/codex/gpt-second/0 QA/0/missing/missing/missing"; strings.Join(got, " ") != want {
		t.Errorf("got %v\nwant %s", got, want)
	}
	if tot := detail.Activity.Totals; tot == nil || tot.Tokens == nil || *tot.Tokens != 10 || tot.Recorded != 2 || tot.Attempts != 3 || !tot.Partial {
		t.Errorf("%+v", tot)
	}
	// What is not recorded is not filled in, and nothing names the dispatch, the run or this machine.
	for _, a := range detail.Activity.Attempts {
		if a.Provider != nil || a.Effort != nil || a.Pool != nil {
			t.Errorf("%+v", a)
		}
		if len(a.Label) != 8 || a.Dispatch == 0 {
			t.Errorf("%+v", a)
		}
	}
	for _, secret := range []string{"7001-", "sibling-model", "999", "40001", f.home, f.root, "run-control", "marker-"} {
		if strings.Contains(text, secret) {
			t.Errorf("the detail shows %q", secret)
		}
	}
}

func TestHistoryPageCarriesNoActivityAndItsScriptNoControl(t *testing.T) {
	f := newLiveFixture(t)
	f.ended(1, "acme/widget", 31, "ok:merged", 3*time.Hour, true)
	origin, local := f.serve(true)
	page, _ := f.ask(local, "GET", origin+"/history", 200, "", nil)
	if strings.Contains(page, "Agent activity") || strings.Contains(page, "gpt-") {
		t.Error("the page itself holds a run's activity")
	}
	script, _ := f.ask(local, "GET", origin+"/history.js", 200, "", nil)
	start, end := strings.Index(script, "// Agent activity"), strings.Index(script, "function logBox")
	if start < 0 || end < start || script != webui.HistoryJS {
		t.Fatal("the script has no Agent activity before its log")
	}
	part := script[start:end]
	for _, want := range []string{`"Agent activity"`, `"Not recorded"`, `make("details"`, `make("summary"`, "Partial: "} {
		if !strings.Contains(part, want) {
			t.Errorf("the activity lacks %s", want)
		}
	}
	// Read only: the activity makes details and summaries and nothing to press, type in or leave by, and sends nothing.
	for _, no := range []string{`make("button"`, `make("input"`, `make("select"`, `make("a"`, `make("form"`, "fetch(", "link(", "addEventListener", "innerHTML"} {
		if strings.Contains(part, no) {
			t.Errorf("the activity holds %s", no)
		}
	}
	for _, want := range []string{".h-abox{", "overflow-x:auto", ".h-arow", "@media (max-width:860px)"} {
		if !strings.Contains(webui.HistoryCSS, want) {
			t.Errorf("the style lacks %s", want)
		}
	}
	// Somebody who is not signed in gets none of it.
	stranger := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer stranger.CloseIdleConnections()
	for _, path := range []string{"/api/history/run?run=x", "/history.js"} {
		if body, _ := f.ask(stranger, "GET", origin+path, 403, "", nil); strings.Contains(body, "Agent activity") {
			t.Errorf("%s: %q", path, body)
		}
	}
}

// A viewer reads the same activity of the projects they may see, and of no other.
func TestHistoryActivityOfAViewerIsTheAdminsAndNoMore(t *testing.T) {
	f := newOnePort(t, nil)
	vault := "hidden/vault-" + marker
	f.share("acme/widget", Stages)
	f.past(1, "acme/widget", f.root, 31, "ok:merged", 5*time.Hour)
	f.past(2, vault, f.vault, 4242, "ok:merged", 4*time.Hour)
	admin, _ := f.signIn("ann")
	limited, _ := f.signIn("lim")
	var own history.Row
	for _, row := range f.list("", admin).Rows {
		if row.Issue == 31 {
			own = row
		}
	}
	began, err := time.Parse(time.RFC3339, own.Started)
	if err != nil {
		t.Fatal(err)
	}
	ownAndSibling(t, f.journal, 50001, began)
	read := func(cookie []string) history.Detail {
		got := f.send("GET", "/api/history/run?run="+own.Run, "", cookie...)
		var detail history.Detail
		if err := json.Unmarshal([]byte(got.body), &detail); err != nil || got.status != 200 || detail.Activity == nil {
			t.Fatalf("%d %v %s", got.status, err, got.body)
		}
		return detail
	}
	a, b := read(admin), read(limited)
	one, _ := json.Marshal(a.Activity)
	two, _ := json.Marshal(b.Activity)
	if len(a.Activity.Attempts) != 3 || string(one) != string(two) {
		t.Errorf("%s\n%s", one, two)
	}
	for _, row := range f.list("", admin).Rows {
		if row.Issue == 4242 {
			if got := f.send("GET", "/api/history/run?run="+row.Run, "", limited...); got.status != 404 || got.body != noRun {
				t.Errorf("a run that is kept from them: %d %s", got.status, got.body)
			}
		}
	}
}
