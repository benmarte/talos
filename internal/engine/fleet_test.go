package engine

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/prompt"
)

func assertLaneCleanup(t *testing.T, e *Engine, share string) {
	t.Helper()
	for _, dir := range []string{share, filepath.Join(e.Dir, ".git", "talos", "lanes")} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("expected empty lane directory %s: %v %v", dir, entries, err)
		}
	}
}

func TestExecutionFleetObserverAndFallback(t *testing.T) {
	// Observe the actual files from a configured observer and then from the
	// selected fallback command. Neither command runs an installed provider.
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/sh -c 'exit 1'","roles":{"validator":{"profile":"borrowed","fallback":["spare"]}},"profiles":{
		"borrowed":{"runner":"custom","runner_cmd":"/bin/sh -c 'exit 75'"},
		"spare":{"runner":"custom","runner_cmd":"/bin/sh -c 'cat .git/talos/lanes/*.json >\"$OBSERVED/fallback\" && cat \"$TALOS_FLEET_DIR/lane-$TALOS_RUN_PID.json\"'"}
	}}`, `,"observers":[{"name":"visible","stages":"*","start":"cat .git/talos/lanes/*.json >\"$OBSERVED/local\" && cat \"$TALOS_FLEET_DIR/lane-$TALOS_RUN_PID.json\" >\"$OBSERVED/shared\"","collect":"printf '[]'"}]`)
	seen := t.TempDir()
	share := filepath.Join(seen, "fleet")
	e.Env = append(e.Env, "TALOS_FLEET_DIR="+share, "OBSERVED="+seen, "SERVICE_SECRET=private-observer-value")
	start := time.Now().UTC().Truncate(time.Second)
	x, err := e.Execute(t.Context(), prompt.Request{Role: "validator", Issue: 18, PR: 37}, false, io.Discard)
	if err != nil || len(x.Result.Attempts) != 2 {
		t.Fatalf("expected two provider attempts: %v (%d attempts)", err, len(x.Result.Attempts))
	}
	var ts string
	for _, name := range []string{"local", "shared", "fallback", "final"} {
		data := x.Message
		if name != "final" {
			data, err = os.ReadFile(filepath.Join(seen, name))
			if err != nil {
				t.Fatal(err)
			}
		}
		profile := "borrowed"
		if name == "fallback" || name == "final" {
			profile = "spare"
		}
		var row struct {
			Slug, Worktree, Role, Runner, Profile, TS string
			Start                                     string `json:"stage_start"`
			Issue, PR, PID                            int
		}
		if json.Unmarshal(data, &row) != nil || row.Slug != "example/project" || row.Worktree != e.Lanes.Dir() ||
			row.Role != "validator" || row.PID != os.Getpid() || row.Issue != 18 || row.PR != 37 || row.Runner != "custom" ||
			row.Profile != profile || row.Start != row.TS || ts != "" && row.Start != ts ||
			strings.Contains(string(data), "private-observer-value") || strings.Contains(string(data), "/bin/") {
			t.Fatalf("%s did not see the active dispatch and selected connection", name)
		}
		ts = row.Start
		if at, err := time.Parse(time.RFC3339, ts); err != nil || at.Before(start) || at.After(time.Now()) {
			t.Fatalf("%s: incorrect dispatch time %q", name, ts)
		}
	}
	assertLaneCleanup(t, e, share)
}

func TestExecutionFleetClearsOnObserverFailureAndCancellation(t *testing.T) {
	for _, policy := range []string{"fail", "warn"} {
		t.Run(policy, func(t *testing.T) {
			e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`,
				`,"observers":[{"name":"trace","stages":"*","start":"exit 1","collect":"printf '[]'","on_error":"`+policy+`"}]`)
			share := filepath.Join(t.TempDir(), "fleet")
			e.Env = append(e.Env, "TALOS_FLEET_DIR="+share)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.Warn = func(line string) {
				if !strings.Contains(line, "observer trace unavailable") {
					return
				}
				sum := sha1.Sum([]byte(e.Lanes.Dir()))
				for _, path := range []string{filepath.Join(share, fmt.Sprintf("lane-%d.json", os.Getpid())),
					filepath.Join(e.Dir, ".git", "talos", "lanes", fmt.Sprintf("%x.json", sum[:6]))} {
					if info, err := os.Stat(path); err != nil || info.Size() == 0 {
						t.Errorf("missing live lane before cancellation: %v", err)
					}
				}
				cancel()
			}
			x, err := e.Execute(ctx, prompt.Request{Role: "validator", Issue: 16}, false, io.Discard)
			var stop *prompt.Stop
			if err == nil || len(x.Result.Attempts) != 0 || policy == "warn" && ctx.Err() == nil ||
				policy == "fail" && (!errors.As(err, &stop) || stop.Reason != "observer-error") {
				t.Fatalf("unexpected observer outcome: %v", err)
			}
			assertLaneCleanup(t, e, share)
		})
	}
}

func TestExecutionFailedRunnerWithProjectOnlyLane(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/sh -c 'cat .git/talos/lanes/*.json; exit 9'"}`, "")
	x, err := e.Execute(t.Context(), prompt.Request{Role: "validator", Issue: 23}, false, io.Discard)
	var row struct {
		Issue int
		PR    *int
	}
	if err == nil || x.Result.ExitCode != 9 || json.Unmarshal(x.Message, &row) != nil || row.Issue != 23 || row.PR != nil {
		t.Fatalf("failed command did not see its local-only issue lane (exit=%d)", x.Result.ExitCode)
	}
	if entries, err := os.ReadDir(filepath.Join(e.Dir, ".git", "talos", "lanes")); err != nil || len(entries) != 0 {
		t.Fatalf("failed runner left a lane: %v %v", entries, err)
	}
}

func TestExecutionMapDisabledDoesNotPublish(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"map":{"enabled":false}`)
	share := filepath.Join(t.TempDir(), "fleet")
	e.Env = append(e.Env, "TALOS_FLEET_DIR="+share)
	if _, err := e.Execute(t.Context(), prompt.Request{Role: "validator", Issue: 12}, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{share, filepath.Join(e.Dir, ".git", "talos", "lanes")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("map-disabled dispatch touched %s", dir)
		}
	}
}
