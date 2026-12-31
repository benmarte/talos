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
		// The provider itself resolves the repository: a URL in vcs.repo is
		// not a repository, and nothing of it is printed.
		b := fixture(t, raw)
		spy := &spy{t: t, next: b.client}
		b.client = spy
		var text bytes.Buffer
		_ = b.Status(t.Context(), 23, "In progress", true, false, &text, &text)
		if strings.Contains(text.String(), "secret") || strings.Contains(text.String(), "user") || spy.wrote() {
			t.Fatalf("preview used credentials or leaked private URL: %q %v", text.String(), spy.verbs)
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
		p := &recorder{repo: "acme/project"}
		b.client = p
		var out bytes.Buffer
		if err := b.Status(t.Context(), 23, "In progress", !tc.state, tc.state, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		// The repository is a local read (#1770); nothing else is asked.
		for _, call := range p.calls {
			if call[0] != "resolve-repo" {
				t.Errorf("preview %q, provider calls %v", out.String(), p.calls)
			}
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("preview %q, provider calls %v", out.String(), p.calls)
		}
	}
}
