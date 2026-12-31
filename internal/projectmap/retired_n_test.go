package projectmap

import (
	"os"
	"testing"

	"github.com/benmarte/talos/internal/router"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the project map (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-title-cache-886.sh AC1/AC2/AC4/AC5/AC7: the title cache never holds an
// error body or a multi-line value, a cache file that holds one reads as no
// title (the page then says `(title not cached)`), and a clean title is cached
// under the issue's key.
func TestRetiredN_TitleCacheRefusesErrorBodies(t *testing.T) {
	p, _ := mapCheckout(t, t.TempDir(), "https://github.com/acme/widget.git", `{"vcs":{"provider":"github"}}`)
	p.StoreTitles(t.Context(), []router.IssueTitle{
		{Issue: 9, Title: "Fix login crash"},
		{Issue: 71, Title: `{"message":"Not Found","documentation_url":"https://docs.github.com"}`},
		{Issue: 72, Title: `Not Found "documentation_url": x`},
		{Issue: 73, Title: "first line\nsecond line"},
	})
	if got := p.title(9); got != "Fix login crash" {
		t.Errorf("a clean title reads %q", got)
	}
	for _, n := range []int{71, 72, 73} {
		if _, err := os.Lstat(p.titleFile(n)); err == nil {
			t.Errorf("issue %d: a bad title was cached", n)
		}
		if got := p.title(n); got != "" {
			t.Errorf("issue %d reads %q", n, got)
		}
	}
	// A JSON error body left in the cache by an older version is no title.
	mapFile(t, p.titleFile(74), `{"message":"Not Found"}`+"\n")
	if got := p.title(74); got != "" {
		t.Errorf("a cached error body reads %q", got)
	}
}
