package board

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const azureVersion = "?api-version=7.1"

func azureStatus(status string) (string, []string) {
	switch strings.ToLower(status) {
	case "ready", "to do":
		return "ready", []string{"New", "Ready", "To Do", "Proposed"}
	case "in progress":
		return "in_progress", []string{"In Progress", "Active", "Doing"}
	case "in review":
		return "in_review", []string{"In Review", "Review", "Ready for Review", "Code Review"}
	case "done":
		return "done", []string{"Done", "Closed", "Resolved"}
	case "blocked":
		return "blocked", nil
	}
	return "", nil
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

func (a *azureBoard) findTeam(ctx context.Context) (string, error) {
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
	}
	var project struct{ DefaultTeam struct{ ID string } }
	err := a.get(ctx, "/_apis/projects/"+a.project, &project)
	return project.DefaultTeam.ID, err
}

// A readable board with no matching mapping is different from an unavailable
// board. Only the latter permits the schema's Scrum fallback.
func (a *azureBoard) column(ctx context.Context, names []string) (state string, available bool) {
	team, err := a.findTeam(ctx)
	if err != nil || !segment(team) {
		return "", false
	}
	base := "/" + a.project + "/" + url.PathEscape(team) + "/_apis/work/"
	name := a.name
	if name == "" {
		var backlogs struct{ Value []struct{ Type, Name string } }
		if a.get(ctx, base+"backlogs", &backlogs) != nil {
			return "", false
		}
		for _, backlog := range backlogs.Value {
			if backlog.Type == "requirement" {
				name = backlog.Name
				break
			}
		}
	}
	var columns struct {
		Value []struct {
			Name          string
			StateMappings map[string]string
		}
	}
	if !segment(name) || a.get(ctx, base+"boards/"+url.PathEscape(name)+"/columns", &columns) != nil || columns.Value == nil {
		return "", false
	}
	for _, candidate := range names {
		for _, c := range columns.Value {
			if strings.EqualFold(candidate, c.Name) {
				return c.StateMappings[a.wiType], true
			}
		}
	}
	return "", true
}

type azureResult struct{ state, column string }

// A state lookup shares the move's column resolution, but can never reach
// update. Dry runs also skip credential acquisition and board discovery.
func (b *Board) azureMove(ctx context.Context, issue int, status string, result *azureResult, preview, offline bool) error {
	key, names := azureStatus(status)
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
		if custom != "" {
			names = []string{custom}
		}
		if mapped, available := a.column(ctx, names); available {
			state = mapped
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid(state) {
		return errors.New("board: reason=board-column-unresolved")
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
