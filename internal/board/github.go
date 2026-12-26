package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// Ask for this repository's issue, not the first matching number on a project
// that may contain issues from many repositories. ProjectV2Owner covers both
// organizations and users. Names and opaque IDs are always GraphQL variables.
const lookup = `query Board($owner:String!, $project:Int!, $org:String!, $repo:String!, $number:Int!, $field:String!, $after:String) {
  repositoryOwner(login:$owner) { ... on ProjectV2Owner {
    projectV2(number:$project) {
      id number field(name:$field) { ... on ProjectV2SingleSelectField { id name options { id name } } }
    }
  } }
  repository(owner:$org, name:$repo) { nameWithOwner issue(number:$number) {
    id number projectItems(first:100, after:$after) {
      nodes { id project { id } fieldValueByName(name:$field) {
        ... on ProjectV2ItemFieldSingleSelectValue { optionId field { ... on ProjectV2SingleSelectField { id } } }
      } }
      pageInfo { hasNextPage endCursor }
    }
  } }
}`

const addItem = `mutation Add($project:ID!, $issue:ID!) {
  addProjectV2ItemByContentId(input:{projectId:$project, contentId:$issue}) {
    item { id project { id } content { ... on Issue { id } } }
  }
}`

const setItem = `mutation Move($project:ID!, $item:ID!, $field:ID!, $option:String!, $name:String!) {
  updateProjectV2ItemFieldValue(input:{projectId:$project, itemId:$item, fieldId:$field, value:{singleSelectOptionId:$option}}) {
    projectV2Item { id project { id } content { ... on Issue { id } }
      fieldValueByName(name:$name) {
        ... on ProjectV2ItemFieldSingleSelectValue { optionId field { ... on ProjectV2SingleSelectField { id } } }
      }
    }
  }
}`

type node struct{ ID string }

type item struct {
	ID               string
	Project, Content node
	FieldValueByName struct {
		OptionID string
		Field    node
	}
}

type discovery struct {
	RepositoryOwner struct {
		ProjectV2 struct {
			ID     string
			Number int64
			Field  struct {
				ID, Name string
				Options  []struct{ ID, Name string }
			}
		}
	}
	Repository struct {
		NameWithOwner string
		Issue         struct {
			ID           string
			Number       int
			ProjectItems struct {
				Nodes    []item
				PageInfo struct {
					HasNextPage *bool
					EndCursor   string
				}
			}
		}
	}
}

func (b *Board) denied() error {
	vcs, _ := b.cfg.Get("vcs.token_command")
	board, _ := b.cfg.Get("board.token_command")
	if vcs != "" && board == "" {
		return errors.New("board: reason=board-token-needed")
	}
	return errors.New("board: GitHub refused access")
}

func (b *Board) graphql(ctx context.Context, auth, query string, variables map[string]any, result any) error {
	payload := map[string]any{"query": query, "variables": variables}
	var answer struct {
		Data   any
		Errors []struct{ Type, Message string }
	}
	answer.Data = result
	if err := b.request(ctx, http.MethodPost, "https://api.github.com/graphql", auth, payload, &answer); err != nil {
		return err
	}
	for _, e := range answer.Errors {
		if e.Type == "FORBIDDEN" || e.Type == "INSUFFICIENT_SCOPES" || strings.Contains(e.Message, "not accessible by integration") ||
			strings.Contains(e.Message, "does not have permission") || strings.Contains(e.Message, "required scopes") {
			return b.denied()
		}
	}
	if len(answer.Errors) != 0 || answer.Data == nil {
		return errors.New("board: GraphQL response unverified")
	}
	return nil
}

func (b *Board) github(ctx context.Context, number int, status string) error {
	owner, configured := b.cfg.Get("board.owner")
	field, _ := b.cfg.Get("board.status_field")
	ownerName, ownerOK := owner.(string)
	fieldName, fieldOK := field.(string)
	if configured && !ownerOK || !fieldOK || !valid(fieldName) {
		return errConfig
	}
	if raw, set := b.cfg.Get("board.status_map"); set {
		mapping, ok := raw.(map[string]any)
		if !ok {
			return errConfig
		}
		if value := mapping[status]; value != nil {
			status, ok = value.(string)
			if !ok || !valid(status) {
				return errConfig
			}
		}
	}
	out, err := b.client.Do(ctx, "resolve-repo", nil, nil)
	if err != nil {
		return err
	}
	slug := strings.TrimSuffix(string(out), "\n")
	org, repo, _ := strings.Cut(slug, "/")
	if ownerName == "" {
		ownerName = org
	}
	if !valid(org) || !valid(repo) || strings.Contains(repo, "/") || !valid(ownerName) {
		return errors.New("board: cannot resolve repository or owner")
	}
	token, err := b.client.BoardToken(ctx)
	if err != nil {
		return err
	}
	auth := "Bearer " + token
	vars := map[string]any{"owner": ownerName, "project": b.project, "field": fieldName, "org": org, "repo": repo, "number": number}
	var projectID, issueID, fieldID, optionID string
	var found item
	for page := 0; ; page++ {
		if page >= b.pages {
			return errors.New("board: project item pagination capped")
		}
		var data discovery
		if err := b.graphql(ctx, auth, lookup, vars, &data); err != nil {
			return err
		}
		project, issue := data.RepositoryOwner.ProjectV2, data.Repository.Issue
		if project.Number != b.project || !valid(project.ID) || project.Field.Name != fieldName || !valid(project.Field.ID) || project.Field.Options == nil ||
			!strings.EqualFold(data.Repository.NameWithOwner, slug) || issue.Number != number || !valid(issue.ID) {
			return errors.New("board: project, single-select field or issue unverified")
		}
		var option string
		for _, opt := range project.Field.Options {
			if opt.Name == status {
				if option != "" || !valid(opt.ID) {
					return errors.New("board: invalid or ambiguous status option")
				}
				option = opt.ID
			}
		}
		if page > 0 && (projectID != project.ID || issueID != issue.ID || fieldID != project.Field.ID || optionID != option) {
			return errors.New("board: project or issue changed during discovery")
		}
		projectID, issueID, fieldID, optionID = project.ID, issue.ID, project.Field.ID, option
		items := issue.ProjectItems
		if items.Nodes == nil || items.PageInfo.HasNextPage == nil {
			return errors.New("board: unreadable project items")
		}
		for _, it := range items.Nodes {
			if !valid(it.ID) || !valid(it.Project.ID) {
				return errors.New("board: invalid item identity")
			}
			if it.Project.ID == projectID {
				if found.ID != "" {
					return errors.New("board: ambiguous project item")
				}
				found = it
			}
		}
		if found.ID != "" || !*items.PageInfo.HasNextPage {
			break
		}
		cursor := items.PageInfo.EndCursor
		if !valid(cursor) || vars["after"] == cursor {
			return errors.New("board: invalid project item cursor")
		}
		vars["after"] = cursor
	}
	if found.ID == "" {
		// Even a board missing an option should receive the issue in its
		// default column. An ambiguous add must never be followed by an edit.
		var added struct{ AddProjectV2ItemByContentID struct{ Item item } }
		if err := b.graphql(ctx, auth, addItem, map[string]any{"project": projectID, "issue": issueID}, &added); err != nil {
			return err
		}
		found = added.AddProjectV2ItemByContentID.Item
		if !valid(found.ID) || found.Project.ID != projectID || found.Content.ID != issueID {
			return errors.New("board: unverified item addition")
		}
	}
	if optionID == "" {
		return errors.New("board: status option missing; item left on project")
	}
	if value := found.FieldValueByName; value.Field.ID == fieldID && value.OptionID == optionID {
		return nil
	}
	var updated struct{ UpdateProjectV2ItemFieldValue struct{ ProjectV2Item item } }
	set := map[string]any{"project": projectID, "item": found.ID, "field": fieldID, "option": optionID, "name": fieldName}
	if err := b.graphql(ctx, auth, setItem, set, &updated); err != nil {
		return err
	}
	got := updated.UpdateProjectV2ItemFieldValue.ProjectV2Item
	if got.ID != found.ID || got.Project.ID != projectID || got.Content.ID != issueID ||
		got.FieldValueByName.Field.ID != fieldID || got.FieldValueByName.OptionID != optionID {
		return errors.New("board: unverified project status")
	}
	return nil
}
