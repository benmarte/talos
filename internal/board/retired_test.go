package board

import (
	"net/http"
	"testing"
)

// test-azure-board-team-default.sh AC1 (#743): with no board.azure_team and no
// area path, the board calls use the project's default team (the backlogs API
// fails without one), and the move lands on the State its column maps to.
func TestRetiredAzureBoardUsesTheProjectDefaultTeam(t *testing.T) {
	b := fixture(t, `{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/example/","project":"Space Team","work_item_type":"Story"}},"board":{}}`)
	seen := []string{}
	b.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		call := req.Method + " " + req.URL.EscapedPath()
		seen = append(seen, call)
		switch call {
		case "GET /example/_apis/projects/Space%20Team":
			return response(`{"id":"p","defaultTeam":{"id":"default-team"}}`)
		case "GET /example/Space%20Team/default-team/_apis/work/backlogs":
			return response(`{"value":[{"type":"requirement","name":"Stories"}]}`)
		case "GET /example/Space%20Team/default-team/_apis/work/boards/Stories/columns":
			return response(`{"value":[{"name":"Doing","stateMappings":{"Story":"Active"}}]}`)
		case "GET /example/Space%20Team/_apis/wit/workitems/3":
			return response(`{"id":3,"rev":1,"fields":{"System.State":"New"}}`)
		case "PATCH /example/Space%20Team/_apis/wit/workitems/3":
			return response(`{"id":3,"rev":2,"fields":{"System.State":"Active","System.BoardColumn":"Doing"}}`)
		}
		t.Fatalf("unexpected request %s (a team lookup other than the default team?)", call)
		return nil, nil
	})
	if err := b.Move(t.Context(), 3, "In progress"); err != nil {
		t.Fatalf("move: %v after %v", err, seen)
	}
	if len(seen) != 5 || seen[0] != "GET /example/_apis/projects/Space%20Team" {
		t.Errorf("requests = %v", seen)
	}
}
