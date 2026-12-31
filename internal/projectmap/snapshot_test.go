package projectmap

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestConcurrentScopedUpdatesPreserveOtherTickets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "talos")
	first := []byte(`{"prs":[{"n":3,"issue":1},{"n":40,"issue":4}],"queued":[1,2],"priority":{"1":1,"2":2,"4":0}}`)
	run := Run{PID: 74, Started: "first", Active: true}
	if err := Update(t.Context(), dir, first, []byte(`[{"n":7}]`), &run); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	for n := 1; n <= 3; n++ {
		go func() {
			raw := []byte(fmt.Sprintf(`{"scope":%d,"prs":[{"n":%d,"issue":%d}],"inflight":[%d]}`, n, 10*n, n, n))
			done <- Update(t.Context(), dir, raw, nil, nil)
		}()
	}
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := Update(t.Context(), dir, nil, nil, &Run{PID: 78, Started: "second", Active: true}); err != nil {
		t.Fatal(err)
	}
	run.Active = false
	if err := Update(t.Context(), dir, nil, nil, &run); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Collect struct {
			PRs   []struct{ N int }
			Scope *int
		}
		Priority map[string]int
		Merged   []struct{ N int } `json:"merged_remote"`
		Run      Run
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, pr := range s.Collect.PRs {
		got = append(got, pr.N)
	}
	if !slices.Equal(got, []int{10, 20, 30, 40}) || s.Collect.Scope != nil || len(s.Priority) != 1 || len(s.Merged) != 1 || s.Merged[0].N != 7 || !s.Run.Active || s.Run.PID != 78 {
		t.Fatalf("lost snapshot state: %s", raw)
	}
	if _, ok := s.Priority["4"]; !ok {
		t.Fatal("lost priority for unrelated issue")
	}
}

func TestSnapshotRejectsLinkedState(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(target, []byte(`{"collect":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := Update(t.Context(), dir, []byte(`{"queued":[7]}`), nil, nil); err == nil {
		t.Fatal("accepted external snapshot")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != `{"collect":{}}` {
		t.Fatal("wrote through linked state")
	}
}
