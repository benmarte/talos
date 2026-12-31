package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/router"
)

func TestMapLocalAndForgetWithoutCheckout(t *testing.T) {
	root := eventCheckout(t, `{"vcs":{"provider":"github","repo":"team/demo"},"map":{"enabled":false}}`)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("TALOS_NOW", "1767225600")
	promptFile(t, root, ".git/talos/events.jsonl", `{"event":"developer","role":"developer","issue":31,"verdict":"BLOCKED","summary":"cannot continue","ts":"2025-12-31T23:59:00Z"}`+"\n")
	home := os.Getenv("TALOS_HOME")
	path := filepath.Join(home, "maps", "team-demo.html")
	check := func(code int, want string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if got := runMap(t.Context(), args, &stdout, &stderr); got != code || stdout.String() != want+"\n" {
			t.Fatalf("map %v: status %d output %q stderr %q", args, got, stdout.String(), stderr.String())
		}
	}
	check(0, "map="+path)
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte("cannot continue")) || !bytes.Contains(before, []byte("No run state yet")) {
		t.Fatalf("offline page: %v %s", err, before)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "talos", "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("plain map wrote a snapshot")
	}
	t.Chdir(t.TempDir())
	t.Setenv("PATH", "")
	t.Setenv("TALOS_PROFILE", "nonexistent")
	for _, args := range [][]string{{"--refresh", "extra"}, {"--forget"}, {"--forget", "../demo"}, {"--forget", "team/unknown"}, {"--bogus"}} {
		check(2, "stop reason=usage", args...)
	}
	check(0, "forgot=team/demo", "--forget", "team/demo")
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("forget changed saved page")
	}
	if fleet, err := os.ReadFile(filepath.Join(home, "maps", "fleet.html")); err != nil || bytes.Contains(fleet, []byte("team/demo")) {
		t.Fatal("fleet still lists forgotten project")
	}
}

func TestMapRefreshRetainsHistoryAndAvoidsRedundantReads(t *testing.T) {
	root := eventCheckout(t, `{"vcs":{"provider":"github","repo":"team/demo"},"map":{"enabled":false}}`)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("TALOS_NOW", "1767225600")
	ctx := t.Context()
	cfg, err := config.Load(ctx, root, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	p, err := projectmap.Resolve(ctx, root, os.Environ(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = projectmap.Update(ctx, p.StateDir(), nil, nil, &projectmap.Run{PID: 10, End: "finished"}); err != nil {
		t.Fatal(err)
	}
	state := &router.State{Queued: []int{17}, Inflight: []int{18}}
	var calls []string
	var diag bytes.Buffer
	unavailable := false
	read := func(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
		calls = append(calls, verb+" "+strings.Join(args, " "))
		switch verb {
		case "list-merged-prs":
			if unavailable {
				return nil, errors.New("private detail")
			}
			return []byte(`[{"number":23,"issue":18,"title":"remote work","mergedAt":"2025-12-31T22:00:00Z"}]`), nil
		case "list-issues":
			return []byte(`[{"number":17,"title":"cached title"},{"id":18,"title":"completed"},{"number":55,"title":"bad\nline"}]`), nil
		default:
			t.Fatalf("unexpected call: %s", verb)
			return nil, nil
		}
	}
	if err = refreshMap(ctx, p, state, read, &diag); err != nil {
		t.Fatal(err)
	}
	unavailable = true
	if err = refreshMap(ctx, p, state, read, &diag); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"list-merged-prs --since 2025-12-25", "list-issues --no-body", "list-merged-prs --since 2025-12-25"}) || diag.String() != "warn reason=merged-unavailable\n" {
		t.Fatalf("reads=%v warnings=%q", calls, diag.String())
	}
	if _, err = p.Publish(ctx, true); err != nil {
		t.Fatal(err)
	}
	page, err := projectmap.Read(os.Getenv("TALOS_HOME"), "team/demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cached title", "completed", "merged elsewhere", "last run ended: <code>finished</code>", "nothing in flight"} {
		if !bytes.Contains(page, []byte(want)) {
			t.Errorf("refresh lost %s", want)
		}
	}
	if !p.MissingTitles(&router.State{Inflight: []int{55}}) {
		t.Error("cached a multiline title")
	}
}
