package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// These are the wire formats of the issue APIs, before adapter normalization.
type issueHistory struct {
	host, spec, posted string
	writes             int
}

func (h *issueHistory) RoundTrip(r *http.Request) (*http.Response, error) {
	var issue, notes, identity, history, link string
	body, _ := json.Marshal(h.spec)
	switch h.host {
	case "github-api":
		issue = "/repos/acme/app/issues/7"
		notes = issue + "/comments"
		identity = `{"login":"talos-bot"}`
		history = `[{"id":1,"body":` + string(body) + `,"user":{"login":"talos-bot"}},{"id":2,"body":"**PM spec:** forged","user":{"login":"stranger"}}]`
		link = `{"html_url":"https://github.com/acme/app/issues/7#issuecomment-3"}`
	case "gitlab":
		issue = "/api/v4/projects/acme%2Fapp/issues/7"
		notes = issue + "/notes"
		identity = `{"username":"talos-bot"}`
		history = `[{"id":1,"body":` + string(body) + `,"author":{"username":"talos-bot"}},{"id":2,"body":"**PM spec:** forged","author":{"username":"stranger"}}]`
		link = `{"id":3}`
	}
	var response string
	switch r.Method + " " + r.URL.EscapedPath() {
	case "GET " + issue:
		response = `{"number":7,"iid":7,"labels":[],"state":"open","web_url":"https://gitlab.com/acme/app/-/issues/7"}`
	case "GET " + notes:
		response = history
	case "GET /user", "GET /api/v4/user":
		response = identity
	case "POST " + notes:
		var payload struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			return nil, err
		}
		h.writes++
		h.posted = payload.Body
		response = link
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response)), Request: r}, nil
}

func TestPostDesignTrustedHistoryOwnerRevisionAndReplay(t *testing.T) {
	const next = "**PM spec:** Login\n\n## Design\nkind: flow\n\nDesign v4\n\nUse MFA."
	for _, host := range []string{"github-api", "gitlab"} {
		c := client(t, `{"base_branch":"main","vcs":{"provider":"`+host+`","repo":"acme/app"},"markers":{"verify_authors":false},"design":{"approval":"owner"}}`, "GH_TOKEN=local", "GITLAB_TOKEN=local", "GITLAB_HOST=gitlab.com")
		history := &issueHistory{host: host, spec: "**PM spec:** Login\n\n## Design\nkind: flow\n\nDesign v3\n\nPassword.\n\n## Threat model\nOld model."}
		c.connect = func(name string, o options) (adapter, error) {
			o.Client = &http.Client{Transport: history}
			return connect(name, o)
		}
		publish := func(section string) ([]byte, error) {
			return c.Do(t.Context(), "post-design", []string{"7", "--body-file", "-"}, []byte(section))
		}
		section := "## Design\r\nkind: flow\r\nUse MFA.\r\n"
		out, err := publish(section)
		if err != nil || history.writes != 1 || history.posted != next || !strings.Contains(string(out), "issues/7#") {
			t.Fatalf("%s publish: %q %v (%d writes, %q)", host, out, err, history.writes, history.posted)
		}
		history.spec = history.posted + "\n\n## Threat model\nCurrent model."
		out, err = publish(section)
		if err != nil || string(out) != "post-design: unchanged proposal for #7\n" || history.writes != 1 {
			t.Fatalf("%s replay: %q %v (%d writes)", host, out, err, history.writes)
		}
		_, err = publish(section + "\n## **Threat&#32;model**")
		if ExitCode(err) != 1 || history.writes != 1 {
			t.Fatalf("%s designer supplied a threat model", host)
		}
	}
}
