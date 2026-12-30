package board

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/provider"
)

// test-run-id-740.sh AC2 and AC5 (docs/reference.md, Azure DevOps board): two
// status moves in one run (one PIPELINE_RUN_ID) read the team board's columns
// once, and when two statuses resolve to one State the run prints
// warn reason=board-states-collide once.
func TestRetiredJ_AzureBoardIsReadOncePerRun(t *testing.T) {
	b := fixture(t, fmt.Sprintf(azureConfig, `{"enabled":true}`), "PIPELINE_RUN_ID=ac5-run")
	columns := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch path := req.URL.EscapedPath(); {
		case strings.HasSuffix(path, "/teams"):
			return response(`{"value":[{"id":"selected"}]}`)
		case strings.HasSuffix(path, "/teamfieldvalues"):
			return response(`{"defaultValue":"Team\\App"}`)
		case strings.HasSuffix(path, "/backlogs"):
			return response(`{"value":[{"type":"requirement","name":"Team Stories"}]}`)
		case strings.HasSuffix(path, "/columns"):
			columns++
			return response(`{"value":[{"name":"In Progress","stateMappings":{"Story":"Approved"}},{"name":"In Review","stateMappings":{"Story":"Approved"}}]}`)
		case strings.HasSuffix(path, "/workitems/3") && req.Method == "GET":
			return response(`{"id":3,"rev":7,"fields":{"System.State":"New","System.BoardColumn":"New"}}`)
		case strings.HasSuffix(path, "/workitems/3") && req.Method == "PATCH":
			return response(`{"id":3,"rev":8,"fields":{"System.State":"Approved","System.BoardColumn":"In Progress"}}`)
		}
		t.Errorf("unexpected request %s %s", req.Method, req.URL)
		return response(`{}`)
	})
	var out, diag bytes.Buffer
	for _, status := range []string{"In progress", "In review"} {
		if err := b.Status(t.Context(), 3, status, false, false, &out, &diag); err != nil {
			t.Fatalf("%s: %v (%s)", status, err, &diag)
		}
	}
	if columns != 1 || strings.Count(diag.String(), "warn reason=board-states-collide") != 1 {
		t.Errorf("two Azure board moves in one run read the columns %d times and warn board-states-collide %d times; want one of each",
			columns, strings.Count(diag.String(), "warn reason=board-states-collide"))
	}
}

// Separate board commands share the run's read, but a different project, team,
// run ID, or a command without a run ID must resolve its own columns (#740).
func TestAzureColumnCacheScope(t *testing.T) {
	runtime := "XDG_RUNTIME_DIR=" + t.TempDir()
	const settings = `{"azure_team":"A","azure_board":"Stories"}`
	cfg := fmt.Sprintf(azureConfig, settings)
	reads, warnings := 0, 0
	for _, tc := range []struct {
		run, config, want string
		reads             int
	}{
		{"run/one", cfg, "State1", 1},
		{"run/one", cfg, "State1", 1},
		{"run_one", cfg, "State2", 2},
		{"run/one", strings.Replace(cfg, "Space Team", "Other", 1), "State3", 3},
		{"run/one", strings.Replace(cfg, `"A"`, `"B"`, 1), "State4", 4},
		{"", cfg, "State5", 5},
		{"", cfg, "State6", 6},
	} {
		b := fixture(t, tc.config, runtime, "PIPELINE_RUN_ID="+tc.run)
		b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" || !strings.HasSuffix(req.URL.Path, "/columns") {
				t.Fatalf("unexpected request %s %s", req.Method, req.URL)
			}
			reads++
			return response(fmt.Sprintf(`{"value":[{"name":"Doing","stateMappings":{"Story":"State%[1]d"}},{"name":"Review","stateMappings":{"Story":"State%[1]d"}}]}`, reads))
		})
		var out, diag bytes.Buffer
		if err := b.Status(t.Context(), 3, "In review", false, true, &out, &diag); err != nil {
			t.Fatal(err)
		}
		warnings += strings.Count(diag.String(), "warn reason=board-states-collide")
		if reads != tc.reads || warnings != tc.reads || out.String() != tc.want+"\n" {
			t.Fatalf("run=%q config=%s: reads=%d warnings=%d state=%q, want %d reads and warnings and %s", tc.run, tc.config, reads, warnings, &out, tc.reads, tc.want)
		}
	}
}

func TestAzureColumnLookupOutsideRunRetriesFailedRead(t *testing.T) {
	b := fixture(t, fmt.Sprintf(azureConfig, `{"azure_team":"A","azure_board":"Stories"}`))
	reads := 0
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || !strings.HasSuffix(req.URL.Path, "/columns") {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		reads++
		if reads == 1 {
			return response(`{"value":null}`)
		}
		return response(`{"value":[{"name":"Review","stateMappings":{"Story":"Approved"}}]}`)
	})
	var out, diag bytes.Buffer
	for range 2 {
		if err := b.Status(t.Context(), 3, "In review", false, true, &out, &diag); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != "Committed\nApproved\n" || strings.Count(diag.String(), "warn reason=board-columns-unavailable step=columns") != 1 {
		t.Fatalf("without a run ID, a fallback must not mask the next read: out=%q diag=%q", &out, &diag)
	}
}

func TestAzureColumnWarningsUseEffectiveStates(t *testing.T) {
	b := fixture(t, fmt.Sprintf(azureConfig, `{"azure_team":"A","azure_board":"Stories","azure_states":{"ready":"Approved"},"azure_columns":{"in_review":"Inspect"}}`), "PIPELINE_RUN_ID=effective")
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/columns"):
			return response(`{"value":[{"name":"New","stateMappings":{"Story":"New"}},{"name":"Inspect","stateMappings":{"Story":"Approved"}}]}`)
		case strings.HasSuffix(req.URL.Path, "/workitems/3") && req.Method == "GET":
			return response(`{"id":3,"rev":1,"fields":{"System.State":"Approved"}}`)
		}
		t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		return nil, nil
	})
	// A move with no diagnostic sink may cache the board, but must not
	// consume the warning intended for the first operator-visible move.
	if err := b.Move(t.Context(), 3, "In review"); err != nil {
		t.Fatal(err)
	}
	var diag bytes.Buffer
	ctx := provider.WithNotices(t.Context(), func(line string) { fmt.Fprintln(&diag, line) })
	if err := b.Move(ctx, 3, "In review"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diag.String(), "warn reason=board-states-collide statuses=ready,in_review") {
		t.Fatalf("engine missed collision between configured and discovered states: %s", &diag)
	}
	if err := b.Status(t.Context(), 3, "Done", false, false, io.Discard, &diag); err != nil {
		t.Fatal(err)
	}
	if strings.Count(diag.String(), "board-states-collide") != 1 || !strings.Contains(diag.String(), "warn reason=board-column-unresolved status=done") {
		t.Fatalf("wanted one collision warning and an unresolved status: %s", &diag)
	}
}

// test-providers.sh board status: with the board enabled on Azure DevOps and
// no state configured, a preview maps "In progress" to the table's Committed
// and "Done" to Done, and leaves the work-item state unchanged for Blocked,
// which has no default mapping. A preview sends no request.
func TestRetiredJ_AzureStatusPreviewUsesTheTableStates(t *testing.T) {
	for status, want := range map[string]string{
		"In progress": "[dry-run] az boards work-item update --id 5 --state Committed --org https://dev.azure.com/testorg\n",
		"Done":        "[dry-run] az boards work-item update --id 5 --state Done --org https://dev.azure.com/testorg\n",
		"Blocked":     "",
	} {
		b := fixture(t, `{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/testorg"}},"board":{"enabled":true}}`)
		p := &recorder{}
		b.client = p
		var out, diag bytes.Buffer
		if err := b.Status(t.Context(), 5, status, true, false, &out, &diag); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
		if want == "" {
			if out.Len() != 0 || !strings.Contains(diag.String(), "unchanged") {
				t.Errorf("%s: out %q diag %q, want the state left unchanged", status, out.String(), diag.String())
			}
		} else if !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: preview %q (diag %q), want %q", status, out.String(), diag.String(), want)
		}
		if len(p.calls) != 0 {
			t.Errorf("%s: a preview asked the provider %v", status, p.calls)
		}
	}
}
