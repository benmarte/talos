package tunnel

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the dashboard tunnel (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes.

// test-tunnel.sh AC3: verify fails when the public URL answers 200, a page
// anyone can reach without the Access login.
func TestRetiredN_PublicPageWithoutLoginFails(t *testing.T) {
	for _, c := range []struct {
		status int
		code   int
		line   string
	}{
		{200, 1, "verify public FAIL public-without-login"},
		{403, 0, "verify public ok"},
	} {
		op, buf := fixture(t)
		put(t, op.userPath(), `{"dashboard":{"remote":{"port":7411,"team":"acme","aud":"AUD1","emails":["me@example.com"]}}}`)
		put(t, op.configPath(), string(renderConfig("talos-dash", "dash.example.com", id, "/private/creds.json", remote{Port: 7411, Team: "acme", Aud: "AUD1"})))
		op.cloud = func(context.Context, string, ...string) ([]byte, error) {
			return []byte(`{"conns":[{"id":"edge"}]}`), nil
		}
		op.http = transport(func(req *http.Request) (*http.Response, error) {
			resp := &http.Response{StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("page"))}
			if req.Method+" "+req.URL.String() == "GET https://dash.example.com/" {
				resp.StatusCode = c.status
			}
			return resp, nil
		})
		got := op.run(t.Context(), []string{"tunnel", "verify"})
		if !strings.Contains(buf.String(), c.line+"\n") || c.code == 1 && got == 0 {
			t.Errorf("public answer %d: exit %d\n%s", c.status, got, buf)
		}
	}
}
