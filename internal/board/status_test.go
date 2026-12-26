package board

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestBoardPreviewWithPrivateURLs(t *testing.T) {
	for _, raw := range []string{
		`{"vcs":{"provider":"github-api","repo":"https://user:secret@github.com/org/repo"},"board":{"project_number":7}}`,
		`{"vcs":{"provider":"azure","azure":{"org_url":"https://user:secret@dev.azure.com/org"}},"board":{"azure_states":{"in_progress":"Doing"}}}`,
	} {
		b := fixture(t, raw)
		p := &recorder{}
		b.client = p
		var text bytes.Buffer
		_ = b.Status(t.Context(), 23, "In progress", true, false, &text, &text)
		if strings.Contains(text.String(), "secret") || len(p.calls) != 0 {
			t.Fatal("preview used credentials or leaked private URL")
		}
	}
}

func TestStatusPreviewNeverClaimsOrResolvesCredentials(t *testing.T) {
	for _, tc := range []struct {
		config string
		state  bool
		want   string
	}{
		{`{"vcs":{"provider":"github","repo":"acme/project"},"board":{"project_number":7}}`, false, "https://github.com/acme/project/issues/23"},
		{`{"vcs":{"provider":"github-api","repo":"acme/project"},"board":{"project_number":7}}`, false, "#23 → In progress (dry-run via token-graphql)"},
		{`{"vcs":{"provider":"azure"},"board":{"azure_states":{"in_progress":"Doing"}}}`, false, "--id 23 --state Doing"},
		{`{"vcs":{"provider":"azure"},"board":{"enabled":false,"azure_states":{"in_progress":"Doing"}}}`, true, "Doing\n"},
	} {
		b := fixture(t, tc.config)
		p := &recorder{}
		b.client = p
		var out bytes.Buffer
		if err := b.Status(t.Context(), 23, "In progress", !tc.state, tc.state, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) || len(p.calls) > 0 {
			t.Errorf("preview %q, provider calls %v", out.String(), p.calls)
		}
	}
}
