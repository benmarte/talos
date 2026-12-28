package board

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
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

var errDenied = errors.New("board: GitHub refused access")

func (b *Board) denied() error {
	vcs, _ := b.cfg.Get("vcs.token_command")
	board, _ := b.cfg.Get("board.token_command")
	if vcs != "" && board == "" {
		return fmt.Errorf("%w: reason=board-token-needed", errDenied)
	}
	return errDenied
}

type graphqlError struct {
	Type, Message string
	Path          []any
}

// GitHub answers a query it gave up on with HTTP 200 and this untyped error. It
// says nothing about the request, so the same read can succeed a moment later.
const gaveUp = "Something went wrong while executing your query"

var errTransient = errors.New("board: GraphQL response unverified: GitHub did not finish the request")

var errRateLimited = errors.New("board: GraphQL response unverified: rate limited")

// unverified names a refused answer in fixed words, never in GitHub's own. It
// is transient only when every error in it is. Error codes and field paths are
// GitHub's schema words, kept only when they look like one (#1755).
func unverified(refused []graphqlError, data bool) error {
	transient := len(refused) > 0
	for _, e := range refused {
		switch e.Type {
		case "RATE_LIMITED":
			return errRateLimited
		case "NOT_FOUND":
			return errors.New("board: GraphQL response unverified: owner, project, repository or issue not found")
		}
		transient = transient && e.Type == "" && strings.HasPrefix(e.Message, gaveUp)
	}
	if transient {
		return errTransient
	}
	if len(refused) == 0 {
		return errors.New("board: GraphQL response unverified: no data")
	}
	var types, paths []string
	for _, e := range refused {
		kind := "untyped"
		if schemaWord.MatchString(e.Type) {
			kind = e.Type
		}
		if !slices.Contains(types, kind) {
			types = append(types, kind)
		}
		var path []string
		for _, part := range e.Path {
			if s, ok := part.(string); ok && schemaWord.MatchString(s) {
				path = append(path, s)
			}
		}
		if p := strings.Join(path, "."); p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	why := "board: GraphQL response unverified: errors=" + strings.Join(types[:min(len(types), 4)], ",")
	if len(paths) > 0 {
		why += " path=" + strings.Join(paths[:min(len(paths), 2)], ",")
	}
	if data {
		why += " partial-data"
	}
	return errors.New(why)
}

var schemaWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// during names the board operation that failed, keeping the error itself.
func during(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w (operation=%s)", err, op)
}

func (b *Board) graphql(ctx context.Context, auth, query string, variables map[string]any, result any) error {
	payload := map[string]any{"query": query, "variables": variables}
	var answer struct {
		Data   any
		Errors []graphqlError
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
		return unverified(answer.Errors, answer.Data != nil)
	}
	return nil
}

// discover reads one page of the lookup. Only this read is ever repeated, only
// after errTransient, and each time into an empty answer: nothing of a refused
// one is kept, and the last refusal stands.
func (b *Board) discover(ctx context.Context, auth string, vars map[string]any) (discovery, error) {
	for attempt := 0; ; attempt++ {
		var data discovery
		err := b.graphql(ctx, auth, lookup, vars, &data)
		if err == nil {
			return data, nil
		}
		if !errors.Is(err, errTransient) || attempt >= len(b.pauses) {
			return discovery{}, err
		}
		select {
		case <-ctx.Done():
			return discovery{}, ctx.Err()
		case <-time.After(b.pauses[attempt]):
		}
	}
}

// place is where one complete discovery saw the issue on the project.
type place struct {
	project, issue, field, option string
	item                          item // no ID when the issue is not on the project
}

// shown reports that the card is in the wanted column.
func (p place) shown() bool {
	value := p.item.FieldValueByName
	return p.item.ID != "" && p.option != "" && value.Field.ID == p.field && value.OptionID == p.option
}

// same reports that q is the same card and the same wanted column.
func (p place) same(q place) bool {
	return p.project == q.project && p.issue == q.issue && p.field == q.field && p.option == q.option && p.item.ID == q.item.ID
}

// locate finds the project, its status option and the issue's card, page by
// page, and refuses an answer that is incomplete, ambiguous or changing.
func (b *Board) locate(ctx context.Context, auth string, target map[string]any, slug, status string) (place, error) {
	refuse := func(why string) (place, error) { return place{}, errors.New("board: " + why) }
	vars := maps.Clone(target)
	var at place
	for page := 0; ; page++ {
		if page >= b.pages {
			return refuse("project item pagination capped")
		}
		data, err := b.discover(ctx, auth, vars)
		if err != nil {
			return place{}, err
		}
		project, issue := data.RepositoryOwner.ProjectV2, data.Repository.Issue
		if project.Number != b.project || !valid(project.ID) || project.Field.Name != vars["field"] || !valid(project.Field.ID) || project.Field.Options == nil ||
			!strings.EqualFold(data.Repository.NameWithOwner, slug) || issue.Number != vars["number"] || !valid(issue.ID) {
			return refuse("project, single-select field or issue unverified")
		}
		var option string
		for _, opt := range project.Field.Options {
			if opt.Name == status {
				if option != "" || !valid(opt.ID) {
					return refuse("invalid or ambiguous status option")
				}
				option = opt.ID
			}
		}
		if page > 0 && (at.project != project.ID || at.issue != issue.ID || at.field != project.Field.ID || at.option != option) {
			return refuse("project or issue changed during discovery")
		}
		at.project, at.issue, at.field, at.option = project.ID, issue.ID, project.Field.ID, option
		items := issue.ProjectItems
		if items.Nodes == nil || items.PageInfo.HasNextPage == nil {
			return refuse("unreadable project items")
		}
		for _, it := range items.Nodes {
			if !valid(it.ID) || !valid(it.Project.ID) {
				return refuse("invalid item identity")
			}
			if it.Project.ID == at.project {
				if at.item.ID != "" {
					return refuse("ambiguous project item")
				}
				at.item = it
			}
		}
		if at.item.ID != "" || !*items.PageInfo.HasNextPage {
			return at, nil
		}
		cursor := items.PageInfo.EndCursor
		if !valid(cursor) || vars["after"] == cursor {
			return refuse("invalid project item cursor")
		}
		vars["after"] = cursor
	}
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
	target := map[string]any{"owner": ownerName, "project": b.project, "field": fieldName, "org": org, "repo": repo, "number": number}
	at, err := b.locate(ctx, auth, target, slug, status)
	if err != nil {
		return during("read-item", err)
	}
	if at.item.ID == "" {
		// Even a board missing an option should receive the issue in its
		// default column. An ambiguous add must never be followed by an edit.
		var added struct{ AddProjectV2ItemByContentID struct{ Item item } }
		if err := b.graphql(ctx, auth, addItem, map[string]any{"project": at.project, "issue": at.issue}, &added); err != nil {
			return during("add-item", err)
		}
		at.item = added.AddProjectV2ItemByContentID.Item
		if !valid(at.item.ID) || at.item.Project.ID != at.project || at.item.Content.ID != at.issue {
			return during("add-item", errors.New("board: unverified item addition"))
		}
	}
	if at.option == "" {
		return during("map-status", errNoOption)
	}
	if at.shown() {
		return nil
	}
	var updated struct{ UpdateProjectV2ItemFieldValue struct{ ProjectV2Item item } }
	set := map[string]any{"project": at.project, "item": at.item.ID, "field": at.field, "option": at.option, "name": fieldName}
	err = b.graphql(ctx, auth, setItem, set, &updated)
	got := updated.UpdateProjectV2ItemFieldValue.ProjectV2Item
	if err == nil && (got.ID != at.item.ID || got.Project.ID != at.project || got.Content.ID != at.issue ||
		got.FieldValueByName.Field.ID != at.field || got.FieldValueByName.OptionID != at.option) {
		err = errors.New("board: unverified project status")
	}
	if err == nil {
		return nil
	}
	// The write may have landed. It is never sent again: only a new read that
	// shows the same card in its column makes this a success. A refusal or a
	// rate limit is not read again.
	if ctx.Err() == nil && !errors.Is(err, errRateLimited) && !errors.Is(err, errDenied) {
		if now, readErr := b.locate(ctx, auth, target, slug, status); readErr == nil && now.shown() && now.same(at) {
			return nil
		}
	}
	return during("set-status", err)
}
