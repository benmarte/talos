package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// boardHost answers GitHub Projects for every issue: each issue's card is on
// the project, and down makes the board fail for one issue.
type boardHost struct {
	mu     sync.Mutex
	status map[int]string // option id of each card
	sets   map[int]int    // status writes that landed
	down   map[int]bool
}

func (b *boardHost) serve(r *http.Request, body []byte) (int, any) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/graphql") || !strings.Contains(string(body), "projectV2") &&
		!strings.Contains(string(body), "updateProjectV2ItemFieldValue") {
		return 0, nil
	}
	var in struct {
		Query     string
		Variables map[string]any
	}
	if json.Unmarshal(body, &in) != nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	options := []object{{"name": "Ready", "id": "O-ready"}, {"name": "In progress", "id": "O-progress"}, {"name": "Blocked", "id": "O-blocked"}, {"name": "Done", "id": "O-done"}}
	if strings.Contains(in.Query, "updateProjectV2ItemFieldValue") {
		item, _ := in.Variables["item"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(item, "M"))
		if b.down[n] {
			return 502, object{"message": "Bad Gateway"}
		}
		option, _ := in.Variables["option"].(string)
		b.status[n], b.sets[n] = option, b.sets[n]+1
		return 200, object{"data": object{"updateProjectV2ItemFieldValue": object{"projectV2Item": object{"id": item, "project": object{"id": "P"},
			"content": object{"id": "I" + strconv.Itoa(n)}, "fieldValueByName": object{"field": object{"id": "F"}, "optionId": option}}}}}
	}
	number, _ := in.Variables["number"].(float64)
	n := int(number)
	if b.down[n] {
		return 502, object{"message": "Bad Gateway"}
	}
	card := object{"id": "M" + strconv.Itoa(n), "project": object{"id": "P"}}
	if b.status[n] != "" {
		card["fieldValueByName"] = object{"field": object{"id": "F"}, "optionId": b.status[n]}
	}
	return 200, object{"data": object{
		"repositoryOwner": object{"projectV2": object{"id": "P", "number": 4, "field": object{"id": "F", "name": "Status", "options": options}}},
		"repository": object{"nameWithOwner": oracleRepo, "issue": object{"id": "I" + strconv.Itoa(n), "number": n,
			"projectItems": object{"nodes": []object{card}, "pageInfo": object{"hasNextPage": false}}}}}}
}

// TestBoardDownDoesNotBlockTheNextMerge1755: two merges in a row with the
// board down for the first. The first merge is reported merged with its board
// move deferred, the second lands at once with no recovery run between, and a
// later run repairs the first card exactly once.
func TestBoardDownDoesNotBlockTheNextMerge1755(t *testing.T) {
	s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 7, 19); s.approved(t, 8, 20) },
		object{"board": object{"enabled": true, "project_number": 4}})
	b := &boardHost{status: map[int]string{}, sets: map[int]int{}, down: map[int]bool{7: true}}
	s.host.before = b.serve

	first := s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7")
	if !strings.Contains(first.stdout, "warn reason=board-deferred issue=7") || strings.Contains(first.stdout, "merge-failed") {
		t.Errorf("the deferred board move is not named, or the merge is called failed:\n%s", first.stdout)
	}
	if s.stateText("landing-dev") != "" {
		t.Errorf("the receipt holds the base: %q", s.stateText("landing-dev"))
	}

	// The second pull request takes the new base first; no run is spent on
	// the first one's receipt.
	var second driverRun
	for range 3 {
		r := s.drive(t, "run", "--issue", "8")
		second.stdout, second.stderr, second.writes = second.stdout+r.stdout, second.stderr+r.stderr, second.writes+r.writes
		if r.last() == "stop merged pr=20" {
			break
		}
		if r.exit != "0" || !strings.HasPrefix(r.last(), "stop verdict=wait reason=base-synced") {
			t.Fatalf("issue 8: exit %s %q", r.exit, r.last())
		}
	}
	if strings.Contains(second.stdout+second.stderr, "recovery=busy") || strings.Contains(second.stdout+second.stderr, "bookkeeping-incomplete") || second.count(put20) != 1 {
		t.Errorf("the second merge was held by the first one's board, or did not merge once")
	}
	if !strings.Contains(second.stdout, "warn reason=board-repair-pending issue=7 tries=1 max=3") || b.sets[7] != 0 {
		t.Errorf("the repair is not tried, or claimed: sets %d\n%s", b.sets[7], second.stdout)
	}

	b.mu.Lock()
	b.down[7] = false
	b.mu.Unlock()
	third := s.drive(t, "run")
	if !strings.Contains(third.stdout, "board-repaired issue=7 tries=") || b.sets[7] != 1 || b.status[7] != "O-done" {
		t.Errorf("not repaired once: sets %d status %q\n%s", b.sets[7], b.status[7], third.stdout)
	}
	fourth := s.drive(t, "run")
	if strings.Contains(fourth.stdout, "board-repair") || b.sets[7] != 1 {
		t.Errorf("repaired again: sets %d", b.sets[7])
	}
	all := first.writes + second.writes + third.writes + fourth.writes
	if strings.Count(all, put19) != 1 || strings.Count(all, put20) != 1 {
		t.Errorf("merges: %d and %d", strings.Count(all, put19), strings.Count(all, put20))
	}
}
