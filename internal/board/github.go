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
  addProjectV2ItemById(input:{projectId:$project, contentId:$issue}) {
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
	RepositoryOwner *struct { // null when board.owner names no user or organization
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
		return because(CauseTokenNeeded, fmt.Errorf("%w: reason=board-token-needed", errDenied))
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

// shape is one GitHub error Talos recognizes. A shape matches on GitHub's error
// type, the first element of its path and fixed fragments of its message, all
// compared internally; only category and hint, both fixed words, are printed.
type shape struct {
	category string
	kind     string   // GitHub's error type; empty matches any
	path     string   // first path element; empty matches any
	phrases  []string // lower case; one must occur in the message, none matches any
	hint     string
}

// shapes is the table of recognized GitHub error shapes, first match wins. Add
// a row for a shape seen from GitHub (#1755); a phrase that never occurs only
// leaves an error untyped. Whatever graphql maps to a refusal of access never
// reaches this table. A row only names the error: it never decides whether an
// uncertain add is read back, so a phrase matched too broadly cannot skip it.
var shapes = []shape{
	{
		category: "project-full",
		phrases:  []string{"maximum number of items", "item limit"},
		hint:     "the project is at its item limit: archive or delete items on it, or use another project",
	},
	{
		category: "project-access",
		phrases:  []string{"not accessible by personal access token", "read:project"},
		hint:     "use a board token with project scope (project, or read:project to read) that can see this project",
	},
	{
		// The issue or project read a moment ago no longer resolves: it was
		// transferred, deleted or removed in between.
		category: "content-gone",
		kind:     "NOT_FOUND",
		path:     "addProjectV2ItemById",
		hint:     "the issue or project no longer resolves (transferred or deleted); check the issue and board.project_number",
	},
}

// checkUntyped is the hint for an error no row recognizes.
const checkUntyped = "check board.project_number and board.owner, the board token's project scope, and the project's item count"

func classify(e graphqlError) *shape {
	message := strings.ToLower(e.Message)
	for i := range shapes {
		s := &shapes[i]
		if s.kind != "" && s.kind != e.Type {
			continue
		}
		if s.path != "" && (len(e.Path) == 0 || e.Path[0] != s.path) {
			continue
		}
		if len(s.phrases) == 0 || slices.ContainsFunc(s.phrases, func(p string) bool { return strings.Contains(message, p) }) {
			return s
		}
	}
	return nil
}

// answerError is a refused answer in fixed words. The hint follows the
// operation name, so it is printed by during, not by Error.
type answerError struct{ text, hint, category string }

func (e *answerError) Error() string { return e.text }

// final reports that a new read would only be refused as well: a rate limit, a
// refusal of access or a cancelled context.
func final(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, errRateLimited) || errors.Is(err, errDenied)
}

// unverified names a refused answer in fixed words, never in GitHub's own. It
// is transient only when every error in it is. Error codes and field paths are
// GitHub's schema words, kept only when they look like one; a recognized shape
// is named by its category instead (#1755).
func unverified(refused []graphqlError, data bool) error {
	transient := len(refused) > 0
	known := make([]*shape, len(refused))
	for i, e := range refused {
		known[i] = classify(e)
		switch {
		case e.Type == "RATE_LIMITED":
			return errRateLimited
		case e.Type == "NOT_FOUND" && known[i] == nil:
			return because(notFound(e.Path), errors.New("board: GraphQL response unverified: owner, project, repository or issue not found"))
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
	answer := &answerError{}
	for i, e := range refused {
		kind := "untyped"
		switch {
		case known[i] != nil:
			kind = known[i].category
			if answer.hint == "" {
				answer.hint, answer.category = known[i].hint, known[i].category
			}
		case schemaWord.MatchString(e.Type):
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
	if answer.hint == "" && slices.Contains(types, "untyped") {
		answer.hint = checkUntyped
	}
	answer.text = why
	return answer
}

var schemaWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// notFound names what a NOT_FOUND error's path in the lookup points at.
func notFound(path []any) string {
	at := make([]string, 0, 2)
	for _, part := range path[:min(len(path), 2)] {
		s, _ := part.(string)
		at = append(at, s)
	}
	switch strings.Join(at, ".") {
	case "repositoryOwner":
		return CauseOwner
	case "repositoryOwner.projectV2":
		return CauseProject
	case "repository":
		return CauseRepoHidden
	case "repository.issue":
		return CauseIssue
	}
	return CauseUnverified
}

// during names the board operation that failed, keeping the error itself, and
// then the fixed hint of a recognized or untyped GitHub error.
func during(op string, err error) error {
	if err == nil {
		return nil
	}
	var answer *answerError
	if errors.As(err, &answer) && answer.hint != "" {
		return fmt.Errorf("%w (operation=%s); hint: %s", err, op, answer.hint)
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

// landed reports that p, read after an uncertain add from before, shows a card
// for the same issue on the same project, and the one the add's receipt named
// when it named one.
func (p place) landed(before place, receipt item) bool {
	return p.item.ID != "" && p.project == before.project && p.issue == before.issue && p.field == before.field && p.option == before.option &&
		(!valid(receipt.ID) || receipt.ID == p.item.ID)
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
		// One fixed text, but each check names its own cause (#1770).
		unseen := func(cause string) (place, error) {
			return place{}, because(cause, errors.New("board: project, single-select field or issue unverified"))
		}
		if data.RepositoryOwner == nil {
			return unseen(CauseOwner)
		}
		project, issue := data.RepositoryOwner.ProjectV2, data.Repository.Issue
		switch {
		case project.Number != b.project || !valid(project.ID):
			return unseen(CauseProject)
		case project.Field.Name != vars["field"] || !valid(project.Field.ID) || project.Field.Options == nil:
			return unseen(CauseField)
		case !strings.EqualFold(data.Repository.NameWithOwner, slug) || issue.Number != vars["number"] || !valid(issue.ID):
			return unseen(CauseIssue)
		}
		var option string
		for _, opt := range project.Field.Options {
			if opt.Name == status {
				if option != "" || !valid(opt.ID) {
					return place{}, because(CauseField, errors.New("board: invalid or ambiguous status option"))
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

// errRepository is the one text for a repository Talos cannot name. The
// provider's own refusal is not kept: it adds nothing the cause does not say.
var errRepository = errors.New("board: cannot resolve the repository; set vcs.repo (PIPELINE_REPO) or use a github.com origin")

// target names the project owner and the repository of a GitHub move, the
// same for a dry run, a status update and create-issue's board add (#1770).
// The repository is the provider's resolve-repo, never a second parser:
// vcs.repo (PIPELINE_REPO) as configured, else the origin remote when it is a
// github.com repository, read by git in the checkout, linked worktrees
// included. The owner is board.owner (PIPELINE_BOARD_OWNER), which may name a
// user or an organization other than the repository's, else the repository's
// owner. It reads no network and no credential.
func (b *Board) target(ctx context.Context) (owner, slug string, err error) {
	raw, configured := b.cfg.Get("board.owner")
	owner, ok := raw.(string)
	if configured && !ok || owner != "" && !githubPart.MatchString(owner) {
		return "", "", because(CauseConfig, errConfig)
	}
	out, err := b.client.Do(ctx, "resolve-repo", nil, nil)
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	slug = strings.TrimSuffix(string(out), "\n")
	org, repo, found := strings.Cut(slug, "/")
	if err != nil || !found || !githubPart.MatchString(org) || !githubPart.MatchString(repo) {
		return "", "", because(CauseRepository, errRepository)
	}
	if owner == "" {
		owner = org
	}
	return owner, slug, nil
}

func (b *Board) github(ctx context.Context, number int, status string) error {
	field, _ := b.cfg.Get("board.status_field")
	fieldName, fieldOK := field.(string)
	if !fieldOK || !valid(fieldName) {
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
	ownerName, slug, err := b.target(ctx)
	if err != nil {
		return err
	}
	org, repo, _ := strings.Cut(slug, "/")
	token, err := b.client.BoardToken(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return because(CauseToken, err)
	}
	auth := "Bearer " + token
	target := map[string]any{"owner": ownerName, "project": b.project, "field": fieldName, "org": org, "repo": repo, "number": number}
	at, err := b.locate(ctx, auth, target, slug, status)
	if err != nil {
		return during("read-item", err)
	}
	if at.item.ID == "" {
		// Even a board missing an option should receive the issue in its
		// default column.
		var added struct{ AddProjectV2ItemByID struct{ Item item } }
		err := b.graphql(ctx, auth, addItem, map[string]any{"project": at.project, "issue": at.issue}, &added)
		got := added.AddProjectV2ItemByID.Item
		if err == nil && (!valid(got.ID) || got.Project.ID != at.project || got.Content.ID != at.issue) {
			err = errors.New("board: unverified item addition")
		}
		if err != nil {
			// The add may have landed. It is never sent again: only one new
			// read that shows the issue's card on this very project lets the
			// move go on. A refusal or a rate limit is not read again.
			if final(ctx, err) {
				return during("add-item", err)
			}
			now, readErr := b.locate(ctx, auth, target, slug, status)
			if readErr != nil || !now.landed(at, got) {
				return during("add-item", err)
			}
			got = now.item
		}
		at.item = got
	}
	if at.option == "" {
		return during("map-status", fmt.Errorf("%w from project #%d: %s; item left on project; run talos bootstrap-board", errNoOption, b.project, status))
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
	if !final(ctx, err) {
		if now, readErr := b.locate(ctx, auth, target, slug, status); readErr == nil && now.shown() && now.same(at) {
			return nil
		}
	}
	return during("set-status", err)
}
