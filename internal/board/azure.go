package board

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/provider"
)

const azureVersion = "?api-version=7.1"

var errNoColumn = errors.New("board: reason=board-column-unresolved")

var azureMoves = [...]struct {
	key   string
	names []string
}{
	{"ready", []string{"New", "Ready", "To Do", "Proposed"}},
	{"in_progress", []string{"In Progress", "Active", "Doing"}},
	{"in_review", []string{"In Review", "Review", "Ready for Review", "Code Review"}},
	{"done", []string{"Done", "Closed", "Resolved"}},
}

func azureStatus(status string) string {
	switch strings.ToLower(status) {
	case "ready", "to do":
		return "ready"
	case "in progress":
		return "in_progress"
	case "in review":
		return "in_review"
	case "done":
		return "done"
	case "blocked":
		return "blocked"
	}
	return ""
}

// Don't give an Azure credential to an arbitrary HTTPS host supplied by a
// checkout. Accept the two hosted organization forms and a bare org name.
func organization(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if !strings.Contains(raw, "://") {
		raw = "https://dev.azure.com/" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.ContainsAny(raw, "?#\\") {
		return "", errConfig
	}
	host := strings.ToLower(u.Host)
	org := strings.TrimPrefix(u.Path, "/")
	if host != "dev.azure.com" {
		var ok bool
		if host, ok = strings.CutSuffix(host, ".visualstudio.com"); !ok || org != "" {
			return "", errConfig
		}
		org = host
	}
	if !segment(org) || strings.ContainsAny(org, "/\\") {
		return "", errConfig
	}
	return raw, nil
}

func segment(s string) bool {
	return valid(s) && s != "." && s != ".."
}

type azureBoard struct {
	board                    *Board
	org, project, auth       string
	team, area, name, wiType string
}

func (a *azureBoard) get(ctx context.Context, path string, out any) error {
	return a.board.request(ctx, http.MethodGet, a.org+path+azureVersion, a.auth, nil, out)
}

func (a *azureBoard) findTeam(ctx context.Context, snapshot *azureSnapshot) (string, error) {
	if a.team != "" {
		return a.team, nil
	}
	if a.area != "" {
		var teams struct{ Value []struct{ ID string } }
		if err := a.get(ctx, "/_apis/projects/"+a.project+"/teams", &teams); err != nil {
			return "", err
		}
		area := strings.ReplaceAll(a.area, "/", `\`)
		for _, team := range teams.Value {
			if !segment(team.ID) {
				continue
			}
			var fields struct{ DefaultValue string }
			path := "/" + a.project + "/" + url.PathEscape(team.ID) + "/_apis/work/teamsettings/teamfieldvalues"
			if a.get(ctx, path, &fields) == nil && strings.EqualFold(strings.ReplaceAll(fields.DefaultValue, "/", `\`), area) {
				return team.ID, nil
			}
		}
		snapshot.Unmatched = true
	}
	var project struct{ DefaultTeam struct{ ID string } }
	err := a.get(ctx, "/_apis/projects/"+a.project, &project)
	return project.DefaultTeam.ID, err
}

type azureColumns []struct {
	Name          string
	StateMappings map[string]string
}

func (a *azureBoard) columns(ctx context.Context, snapshot *azureSnapshot) azureColumns {
	team, err := a.findTeam(ctx, snapshot)
	if err != nil || !segment(team) {
		snapshot.Unavailable = "teams"
		return nil
	}
	base := "/" + a.project + "/" + url.PathEscape(team) + "/_apis/work/"
	name := a.name
	if name == "" {
		var backlogs struct{ Value []struct{ Type, Name string } }
		if a.get(ctx, base+"backlogs", &backlogs) != nil {
			snapshot.Unavailable = "backlogs"
			return nil
		}
		for _, backlog := range backlogs.Value {
			if backlog.Type == "requirement" {
				name = backlog.Name
				break
			}
		}
	}
	if !segment(name) {
		snapshot.Unavailable = "backlogs"
		return nil
	}
	var columns struct{ Value azureColumns }
	if a.get(ctx, base+"boards/"+url.PathEscape(name)+"/columns", &columns) != nil || columns.Value == nil {
		snapshot.Unavailable = "columns"
		return nil
	}
	return columns.Value
}

func (columns azureColumns) state(names []string, wiType string) string {
	for _, candidate := range names {
		for _, c := range columns {
			if strings.EqualFold(candidate, c.Name) {
				return c.StateMappings[wiType]
			}
		}
	}
	return ""
}

// Resolve all four moves against the same board. A readable board without a
// matching column leaves the item alone; only an unreadable board permits the
// table defaults. Blocked has no column and never participates in collisions.
func (a *azureBoard) discover(ctx context.Context) azureSnapshot {
	s := azureSnapshot{States: make(map[string]string, len(azureMoves))}
	columns := a.columns(ctx, &s)
	for _, move := range azureMoves {
		key, names := move.key, move.names
		stateKey := "board.azure_states." + key
		if explicit, _ := a.board.cfg.Has(stateKey); explicit || columns == nil {
			s.States[key], _ = a.board.cfg.Text(stateKey)
			continue
		}
		if custom, _ := a.board.cfg.Text("board.azure_columns." + key); custom != "" {
			names = []string{custom}
		}
		s.States[key] = columns.state(names, a.wiType)
	}
	return s
}

func (s azureSnapshot) warnings(notify func(string), area string) {
	if s.Unmatched {
		notify("warn reason=board-team-unmatched area=" + area)
	}
	if s.Unavailable != "" {
		notify("warn reason=board-columns-unavailable step=" + s.Unavailable)
	}
	for i, move := range azureMoves {
		state := s.States[move.key]
		if !valid(state) {
			continue
		}
		group := move.key
		for _, other := range azureMoves[i+1:] {
			if s.States[other.key] == state {
				group += "," + other.key
			}
		}
		if group != move.key {
			notify("warn reason=board-states-collide statuses=" + group + " (a move between them cannot change the column)")
			return
		}
	}
}

type azureResult struct{ state, column string }

// A state lookup shares the move's column resolution, but can never reach
// update. Dry runs also skip credential acquisition and board discovery.
func (b *Board) azureMove(ctx context.Context, issue int, status string, result *azureResult, preview, offline bool) error {
	key := azureStatus(status)
	if key == "" {
		return errors.New("board: unknown Azure status")
	}
	stateKey := "board.azure_states." + key
	explicit, err := b.cfg.Has(stateKey)
	if err != nil {
		return err
	}
	var state, custom, org, project string
	a := azureBoard{board: b}
	for path, dest := range map[string]*string{
		stateKey: &state, "board.azure_columns." + key: &custom,
		"vcs.azure.org_url": &org, "vcs.azure.project": &project,
		"vcs.azure.area_path": &a.area, "vcs.azure.work_item_type": &a.wiType,
		"board.azure_team": &a.team, "board.azure_board": &a.name,
	} {
		if value, set := b.cfg.Get(path); set {
			s, ok := value.(string)
			if !ok || s != "" && !valid(s) {
				return errConfig
			}
			*dest = s
		}
	}
	if key == "blocked" && state == "" {
		return nil // intentionally unmapped unless the operator provides a State
	}
	if preview && (offline || explicit || project == "" || org == "") {
		result.state = state
		return nil
	}
	if !segment(project) || a.team != "" && !segment(a.team) || a.name != "" && !segment(a.name) {
		return errConfig
	}
	a.project = url.PathEscape(project)
	if a.org, err = organization(org); err != nil {
		return err
	}
	token, err := b.client.BoardToken(ctx)
	if err != nil {
		return err
	}
	if strings.HasPrefix(token, "eyJ") && strings.Count(token, ".") == 2 {
		a.auth = "Bearer " + token
	} else {
		a.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+token))
	}
	if !explicit && key != "blocked" {
		notify := provider.NoticeSink(ctx)
		snapshot, warn := b.azure.resolve(ctx, &a, notify != nil)
		if warn {
			snapshot.warnings(notify, a.area)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		state = snapshot.States[key]
		if state == "" {
			if notify != nil {
				notify("warn reason=board-column-unresolved status=" + key + " (set board.azure_columns." + key + ")")
			}
			return errNoColumn
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid(state) {
		return errors.New("board: invalid Azure state")
	}
	if result != nil {
		result.state = state
	}
	if preview {
		return nil
	}
	return a.update(ctx, issue, state, result)
}

func (a *azureBoard) update(ctx context.Context, issue int, state string, result *azureResult) error {
	path := "/" + a.project + "/_apis/wit/workitems/" + strconv.Itoa(issue)
	type workItem struct {
		ID, Rev int
		Fields  struct {
			State  string `json:"System.State"`
			Column string `json:"System.BoardColumn"`
		}
	}
	// Reconcile a previous move before dispatch. Test the revision in the
	// patch so we cannot silently overwrite an intervening operator edit.
	var before, after workItem
	if err := a.get(ctx, path, &before); err != nil {
		return err
	}
	if before.ID != issue || before.Rev <= 0 || !valid(before.Fields.State) {
		return errors.New("board: unverified Azure work item")
	}
	if before.Fields.State == state {
		if result != nil {
			result.column = before.Fields.Column
		}
		return nil
	}
	patch := []map[string]any{
		{"op": "test", "path": "/rev", "value": before.Rev},
		{"op": "add", "path": "/fields/System.State", "value": state},
	}
	if err := a.board.request(ctx, http.MethodPatch, a.org+path+azureVersion, a.auth, patch, &after); err != nil {
		return err
	}
	if after.ID != issue || after.Rev <= before.Rev || after.Fields.State != state {
		return errors.New("board: unverified Azure state update")
	}
	if result != nil {
		result.column = after.Fields.Column
	}
	return nil
}
