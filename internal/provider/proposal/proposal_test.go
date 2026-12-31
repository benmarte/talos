package proposal

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestPublishOnlyLinksCompleteUploadManifests(t *testing.T) {
	name := strings.Repeat("a", 64) + "-login.png"
	var buf bytes.Buffer
	z := zlib.NewWriter(&buf)
	if _, err := fmt.Fprintf(z, `{"p":[{"i":true,"w":390,"n":%q,"u":"https://example.org/%s","x":""}]}`, name, name); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	note := func(b []byte) string {
		return "<!-- talos:design-state " + base64.StdEncoding.EncodeToString(b) + " -->\n<!-- talos:design -->"
	}
	h := History{Owner: true}
	h.Note(note(buf.Bytes()))
	h.Note("Rejected.\n<!-- talos:pm-design -->")
	const spec = "**PM spec:** Log in"
	const section = "## Design\nkind: ui\n\nSign in."
	got, err := h.Publish(spec, section)
	if err != nil || !strings.HasSuffix(got, "![login.png](https://example.org/"+name+")") {
		t.Fatalf("upload: %q, %v", got, err)
	}
	for _, malformed := range []string{note(buf.Bytes()[:buf.Len()-1]), note(buf.Bytes()) + "\n" + note(buf.Bytes()), note(append(buf.Bytes(), 0))} {
		h.Note(malformed)
		if got, err = h.Publish(spec, section); err == nil || got != "" {
			t.Fatalf("used ambiguous or broken upload: %q, %v", got, err)
		}
	}
}

func TestAzureProposalReplayIgnoresLostBlankLinesNotFencedHeadings(t *testing.T) {
	const sample = "```md\n## Design\nExample\n```"
	const spec = "**PM spec:** Log in\n" + sample + "\n## Design\nkind: flow\nDesign v9\nLogin.\n## Threat model\nAudit."
	h := History{Version: 9, Owner: true, Azure: true}
	if got, err := h.Publish(spec, "## Design\nkind: flow\nLogin."); err != nil || got != "" {
		t.Fatalf("replay: %q, %v", got, err)
	}
	got, err := h.Publish(spec, "## Design\nkind: flow\nMFA.")
	if err != nil || !strings.Contains(got, sample) || !strings.HasSuffix(got, "Design v10\n\nMFA.") || strings.Contains(got, "Audit.") {
		t.Fatalf("revision: %q, %v", got, err)
	}
	for _, extra := range []string{"\n## Design\nSecond.", "\n```md\n## Design\n"} {
		if got, err := h.Publish(spec+extra, "## Design\nkind: flow\nMFA."); err == nil || got != "" {
			t.Fatalf("ambiguous boundaries: %q, %v", got, err)
		}
	}
}
