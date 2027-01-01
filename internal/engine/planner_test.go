package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
)

// plannerHost is a made-up GitHub, GitLab or Azure DevOps behind the real
// adapter. It numbers new issues from 101 and keeps what it was asked to write.
type plannerHost struct {
	kind    string
	fail    int // the create that is refused, 0 for none
	made    int
	created []string // title | labels | the text as it was sent
	writes  []string
	unknown []string

	// epicOpen makes the issue list answer with an open sub-issue of epic 42,
	// as a resumed pass over an epic that was already decomposed would.
	epicOpen bool
}

func (h *plannerHost) RoundTrip(r *http.Request) (*http.Response, error) {
	var sent any
	if r.Body != nil {
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &sent)
	}
	status, answer := h.serve(r.Method, r.URL, sent)
	if status == 0 {
		h.unknown = append(h.unknown, r.Method+" "+r.URL.String())
		status, answer = 404, `{"message":"Not Found"}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
		Body: io.NopCloser(strings.NewReader(answer))}, nil
}

func (h *plannerHost) create(title, labels, text, answer string) (int, string) {
	if h.made++; h.made == h.fail {
		return 422, `{"message":"refused"}`
	}
	h.created = append(h.created, title+" | "+labels+" | "+text)
	return 201, strings.ReplaceAll(answer, "N", fmt.Sprint(100+h.made))
}

func (h *plannerHost) serve(method string, at *url.URL, sent any) (int, string) {
	in, _ := sent.(map[string]any)
	text := func(key string) string { s, _ := in[key].(string); return s }
	write := func(what string) { h.writes = append(h.writes, what) }
	last := at.Path[strings.LastIndex(at.Path, "/")+1:]
	switch h.kind + " " + method {
	case "github GET", "gitlab GET":
		switch {
		case last == "user":
			return 200, `{"login":"operator","username":"operator","id":1}`
		case last == "comments" || last == "notes" || last == "labels":
			return 200, `[]`
		case last == "issues" && h.epicOpen:
			return 200, `[{"number":101,"state":"open","labels":[{"name":"epic:42"}]}]`
		}
		return 200, `{"number":42,"iid":42,"state":"open","labels":[],"body":"","html_url":"https://github.com/o/r/issues/42","web_url":"https://gitlab.com/o/r/-/issues/42"}`
	case "github POST":
		switch {
		case strings.HasSuffix(at.Path, "/repos/o/r/issues"):
			var labels []string
			list, _ := in["labels"].([]any)
			for _, l := range list {
				labels = append(labels, l.(string))
			}
			return h.create(text("title"), strings.Join(labels, ","), text("body"), `{"number":N,"html_url":"https://github.com/o/r/issues/N"}`)
		case last == "comments":
			write(at.Path + " " + text("body"))
			return 201, `{"id":7,"html_url":"https://github.com/o/r/issues/42#issuecomment-7"}`
		case last == "labels":
			write(fmt.Sprint(at.Path, " +", in["labels"]))
			return 200, `[]`
		}
	case "github DELETE":
		write("-" + last)
		return 200, `[]`
	case "github PATCH":
		write(at.Path + " " + text("state"))
		return 200, `{"number":42,"state":"closed"}`
	case "gitlab POST":
		if last == "issues" {
			return h.create(text("title"), text("labels"), text("description"), `{"iid":N,"web_url":"https://gitlab.com/o/r/-/issues/N"}`)
		}
		if last == "notes" {
			write(at.Path + " " + text("body"))
			return 201, `{"id":7}`
		}
	case "gitlab PUT":
		write(at.Path + " +" + text("add_labels") + " -" + text("remove_labels") + " " + text("state_event"))
		return 200, `{"iid":42,"state":"opened","labels":[]}`
	case "azure GET":
		if last == "connectionData" {
			return 200, `{"authenticatedUser":{"id":"me","properties":{"Account":{"$value":"bot@example.com"}}}}`
		}
		if last == "comments" {
			return 200, `{"comments":[],"totalCount":0}`
		}
		return 200, `{"id":42,"rev":1,"fields":{"System.Tags":"","System.State":"New","System.WorkItemType":"Issue","System.Title":"Epic"}}`
	case "azure POST", "azure PATCH":
		fields := map[string]string{}
		list, _ := sent.([]any)
		for _, one := range list {
			patch, _ := one.(map[string]any)
			path, _ := patch["path"].(string)
			fields[strings.TrimPrefix(path, "/fields/")] = fmt.Sprint(patch["value"])
		}
		if method == "POST" && strings.HasPrefix(last, "$") {
			return h.create(fields["System.Title"], fields["System.Tags"], fields["System.Description"], `{"id":N,"url":"https://dev.azure.com/acme/shop/_apis/wit/workItems/N"}`)
		}
		write(fmt.Sprint(method, " ", at.Path, " ", text("text"), fields))
		return 200, `{"id":42,"rev":2,"fields":{"System.Tags":"","System.State":"New"}}`
	}
	return 0, ""
}

// The planner's answer goes through the engine's own keeper and client and the
// adapter of each host, down to the request. The keeper's own tests stand in
// for the client, and the adapters' own tests name a file.
func TestPlannerCreatesSubIssuesOnEveryHost(t *testing.T) {
	message := []byte("PLAN:\n1. Add the parser\nContext: Parse the plan.\n2. Add the act path\nContext: Create the sub-issues.\nDepends on: 1\n3. Add the note\nContext: Say so.\nBatch into: 1\n")
	html := strings.NewReplacer("\n\n", "</p>\n<p>", "\n", "<br>")
	for kind, setup := range map[string]struct {
		vcs, token, separator string
	}{
		"github": {`{"provider":"github-api","repo":"o/r"}`, "GITHUB_TOKEN=fixture", ","},
		"gitlab": {`{"provider":"gitlab","repo":"o/r"}`, "GITLAB_TOKEN=fixture", ","},
		"azure":  {`{"provider":"azure","repo":"r","azure":{"org_url":"https://dev.azure.com/acme","project":"shop"}}`, "AZURE_DEVOPS_EXT_PAT=fixture", "; "},
	} {
		for _, fail := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s fail=%d", kind, fail), func(t *testing.T) {
				host := &plannerHost{kind: kind, fail: fail}
				old := http.DefaultTransport // process-wide, so no test here is parallel
				http.DefaultTransport = host
				defer func() { http.DefaultTransport = old }()
				tmp := t.TempDir()
				t.Setenv("TMPDIR", tmp)
				e, store := leaseEngine(t, `{"base_branch":"main","vcs":`+setup.vcs+`,"board":{"enabled":false},"map":{"enabled":false},"issues":{"assignee":"none"},"comments":{"enabled":false}}`,
					setup.token, "TALOS_RETRY_SLEEP_SCALE=0")
				var notes []string
				e.Warn = func(line string) { notes = append(notes, line) }
				k, err := e.Bookkeeper(t.Context(), store)
				if err != nil {
					t.Fatal(err)
				}
				o := k.Resolve(t.Context(), bookkeeping.StageRun{Role: "planner", Issue: 42, Message: message})
				all := strings.Join(host.writes, "\n")
				if len(host.unknown) != 0 {
					t.Errorf("unexpected requests: %q", host.unknown)
				}
				body := func(text string) string {
					if kind == "azure" {
						return "<p>" + html.Replace(text) + "</p>"
					}
					return text
				}
				want := []string{
					"Add the parser | pipeline:ready" + setup.separator + "epic:42 | " + body("Parse the plan.\n\nPart of #42"),
					"Add the act path | epic:42 | " + body("Create the sub-issues.\n\nPart of #42\nDepends on: #101"),
					"Add the note | epic:42 | " + body("Say so.\n\nBatched into: #101\nPart of #42"),
				}
				if fail != 0 {
					want = want[:1]
					if !o.Ended() || o.Step.Line != "reason=stage-blocked role=planner" || !strings.Contains(all, "101") ||
						!strings.Contains(all, "pipeline:blocked") || strings.Contains(all, "epic-decomposed") {
						t.Errorf("a plan in part: %+v\n%s\n%s", o.Step, all, strings.Join(notes, "\n"))
					}
				} else if o.Ended() || !strings.Contains(all, "pipeline:epic-decomposed") || !strings.Contains(all, "decomposed into sub-issues: #101, #102, #103") {
					t.Errorf("%+v\n%s\n%s", o.Step, all, strings.Join(notes, "\n"))
				}
				for i, text := range host.created {
					host.created[i] = strings.TrimRight(text, "\n")
				}
				if !slices.Equal(host.created, want) {
					t.Errorf("created\n%q\nwant\n%q\n%s", host.created, want, strings.Join(notes, "\n"))
				}
				if left, _ := os.ReadDir(tmp); len(left) != 0 {
					t.Errorf("the text of an issue was left behind: %v", left)
				}
			})
		}
	}
}

// AC4 splits an epic into pieces that can each be tested on their own and say
// where they came from, and never plans the same epic twice.
func TestAC4DecompositionIsTraceableAndNotRepeated(t *testing.T) {
	message := []byte("PLAN:\n1. Add the parser\nContext: Parse the plan.\n2. Add the act path\nContext: Create the sub-issues.\nDepends on: 1\n")
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	host := &plannerHost{kind: "github"}
	http.DefaultTransport = host
	e, store := leaseEngine(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r"},"board":{"enabled":false},"map":{"enabled":false},"issues":{"assignee":"none"},"comments":{"enabled":false}}`,
		"GITHUB_TOKEN=fixture", "TALOS_RETRY_SLEEP_SCALE=0")
	k, err := e.Bookkeeper(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("AC4 each piece traces to the epic and stands alone", func(t *testing.T) {
		if o := k.Resolve(t.Context(), bookkeeping.StageRun{Role: "planner", Issue: 42, Message: message}); o.Ended() {
			t.Fatalf("the first pass did not decompose: %+v", o.Step)
		}
		if len(host.created) != 2 {
			t.Fatalf("AC4 two pieces were expected, got %q", host.created)
		}
		for i, text := range host.created {
			if !strings.Contains(text, "Part of #42") {
				t.Errorf("AC4 piece %d does not trace to the epic: %q", i+1, text)
			}
			if !strings.Contains(text, "Context:") && !strings.Contains(text, "\n\n") {
				t.Errorf("AC4 piece %d is not independently testable: %q", i+1, text)
			}
		}
	})

	t.Run("AC4 a resumed pass must not plan the epic again", func(t *testing.T) {
		host.epicOpen = true
		host.created = nil
		_, _, s := k.PlanReady(t.Context(), 42)
		if !strings.Contains(s.Line, "stage-blocked") {
			t.Errorf("AC4 a resumed pass must not plan the epic again: %q", s.Line)
		}
		if len(host.created) != 0 {
			t.Errorf("AC4 a resumed pass duplicated children: %q", host.created)
		}
	})
}
