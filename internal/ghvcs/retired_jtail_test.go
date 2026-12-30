package ghvcs

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRetiredJTailGateIdentityFailures(t *testing.T) {
	for _, tc := range []struct {
		response answer
		code     int
		login    string
	}{
		{ok(`{"login":"talos-bot"}`), 0, "talos-bot\n"},
		{ok(`{}`), 3, ""},
		{refused(403, `{}`), 3, ""},
		{refused(503, `{}`), 4, ""},
		{refused(429, `{}`), 4, ""},
		{answer{err: errors.New("offline")}, 4, ""},
	} {
		f := newFixture(t).on("GET /user", tc.response)
		got := do(t, f.adapter(t.TempDir()), "", "current-user")
		if got.code != tc.code || got.out != tc.login {
			t.Errorf("identity %+v: got exit %d, %q; want %d, %q", tc.response, got.code, got.out, tc.code, tc.login)
		}
	}
}

func TestRetiredJTailMergedPRCarriesItsHead(t *testing.T) {
	const branch = "feat/issue-7-login"
	for _, field := range []string{`,"sha":"` + shaA + `"`, `,"sha":null`, `,"sha":""`, ""} {
		f := newFixture(t).on("GET "+repoPath+"/pulls?state=closed&per_page=100", ok(`[{"number":11,"state":"closed","merged_at":"2026-01-01T00:00:00Z","title":"login","body":"Closes #7","head":{"ref":"`+branch+`"`+field+`}}]`))
		got := do(t, f.adapter(t.TempDir()), "", "find-pr", "7", "merged")
		var pr struct{ HeadRefName, HeadRefOid string }
		want := ""
		if field == `,"sha":"`+shaA+`"` {
			want = shaA
		}
		if got.code != 0 || json.Unmarshal([]byte(got.out), &pr) != nil || pr.HeadRefName != branch || pr.HeadRefOid != want {
			t.Errorf("head field %q: exit %d, got %q", field, got.code, got.out)
		}
	}
}
