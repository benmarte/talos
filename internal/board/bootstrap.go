package board

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

type fieldOption struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type statusField struct {
	project, id string
	options     []fieldOption
}

const fieldLookup = `query Field($owner:String!, $project:Int!, $field:String!) {
  repositoryOwner(login:$owner) { ... on ProjectV2Owner {
    projectV2(number:$project) {
      id number field(name:$field) { ... on ProjectV2SingleSelectField { id name options { id name color description } } }
    }
  } }
}`

// GitHub replaces the whole option list. An option sent without its ID gets a
// new one, even if nothing else changed, and every card in it loses its status.
const setOptions = `mutation Options($field:ID!, $options:[ProjectV2SingleSelectFieldOptionInput!]!) {
  updateProjectV2Field(input:{fieldId:$field, singleSelectOptions:$options}) {
    projectV2Field { ... on ProjectV2SingleSelectField { id } }
  }
}`

var optionColor = regexp.MustCompile(`^[A-Z][A-Z_]*$`)

// Bootstrap adds the status options Talos sets to a GitHub project, and only
// verifies the Azure states and GitLab labels, which it must not create. A
// nonempty owner or positive project overrides the configuration (GitHub only).
func (b *Board) Bootstrap(ctx context.Context, owner string, project int64, out, diag io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	enabled, err := flag(b.cfg, "board.enabled")
	if err != nil {
		return err
	}
	if !enabled || b.host == "file" {
		fmt.Fprintln(out, "board disabled")
		return nil
	}
	if (owner != "" || project != 0) && b.host != "github" && b.host != "github-api" {
		return errors.New("an owner or project override applies only to GitHub")
	}
	switch b.host {
	case "azure":
		return b.verifyStates(ctx, out, diag)
	case "gitlab":
		return b.verifyLabels(ctx, out)
	}
	if project == 0 {
		project = b.project
	}
	if project == 0 {
		fmt.Fprintln(diag, "bootstrap-board: board.project_number not configured; nothing to do")
		return nil
	}
	return b.provision(ctx, owner, project, out, diag)
}

func (b *Board) provision(ctx context.Context, owner string, project int64, out, diag io.Writer) error {
	if owner == "" {
		if value, set := b.cfg.Get("board.owner"); set {
			var ok bool
			if owner, ok = value.(string); !ok {
				return errConfig
			}
		}
	}
	if owner == "" {
		slug, err := b.client.Do(ctx, "resolve-repo", nil, nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintln(diag, "bootstrap-board: board.owner not set; skipping")
			return nil
		}
		owner, _, _ = strings.Cut(string(slug), "/")
	}
	name, _ := b.cfg.Text("board.status_field")
	if !githubPart.MatchString(owner) || strings.HasPrefix(owner, "-") || project < 0 || !valid(name) {
		return errConfig
	}
	required, err := b.requiredOptions()
	if err != nil {
		return err
	}
	token, err := b.client.BoardToken(ctx)
	if err != nil {
		return err
	}
	auth := "Bearer " + token
	fmt.Fprintf(out, "Bootstrapping board Status options for %s project #%d\n", owner, project)
	before, err := b.statusField(ctx, auth, owner, project, name)
	if err != nil {
		return fmt.Errorf("could not read project #%d for owner '%s': %w", project, owner, err)
	}
	desired := slices.Clip(before.options)
	missing := map[string]bool{}
	for _, want := range required {
		if _, found := optionID(before.options, want.Name); !found {
			missing[want.Name] = true
			desired = append(desired, want)
		}
	}
	if len(missing) == 0 {
		for _, want := range required {
			fmt.Fprintf(out, "  = %s\n", want.Name)
		}
		fmt.Fprintln(out, "Done. Status field already has every required option.")
		return nil
	}
	var updated struct{ UpdateProjectV2Field struct{ ProjectV2Field node } }
	if err := b.graphql(ctx, auth, setOptions, map[string]any{"field": before.id, "options": desired}, &updated); err != nil {
		return fmt.Errorf("GraphQL error updating field options: %w", err)
	}
	if updated.UpdateProjectV2Field.ProjectV2Field.ID != before.id {
		return errors.New("unverified status field update")
	}
	// Trust the stored options, not the write's answer, before claiming any
	// addition.
	after, err := b.statusField(ctx, auth, owner, project, name)
	if err != nil {
		return fmt.Errorf("verifying the status field after the update: %w", err)
	}
	if after.project != before.project || after.id != before.id {
		return errors.New("the project or its status field changed during the update")
	}
	var drift []string
	for _, old := range before.options {
		if id, found := optionID(after.options, old.Name); !found {
			drift = append(drift, fmt.Sprintf("%s (%s -> missing)", old.Name, old.ID))
		} else if id != old.ID {
			drift = append(drift, fmt.Sprintf("%s (%s -> %s)", old.Name, old.ID, id))
		}
	}
	if len(drift) != 0 {
		return fmt.Errorf("FATAL -- one or more pre-existing options changed id after the update (this would silently blank every card's status):\n%s", strings.Join(drift, "\n"))
	}
	for _, want := range required {
		if _, found := optionID(after.options, want.Name); !found {
			return fmt.Errorf("option '%s' is still missing after the update", want.Name)
		}
	}
	for _, want := range required {
		mark := "="
		if missing[want.Name] {
			mark = "+"
		}
		fmt.Fprintf(out, "  %s %s\n", mark, want.Name)
	}
	fmt.Fprintln(out, "Done. Status field verified: every pre-existing option kept its id.")
	return nil
}

func optionID(options []fieldOption, name string) (string, bool) {
	for _, option := range options {
		if option.Name == name {
			return option.ID, true
		}
	}
	return "", false
}

// Colors apply only to options this command adds. Two statuses may share one
// column through board.status_map.
func (b *Board) requiredOptions() ([]fieldOption, error) {
	var mapping map[string]any
	if raw, set := b.cfg.Get("board.status_map"); set {
		var ok bool
		if mapping, ok = raw.(map[string]any); !ok {
			return nil, errConfig
		}
	}
	var options []fieldOption
	for _, option := range []fieldOption{
		{Name: "Ready", Color: "GRAY"}, {Name: "In progress", Color: "YELLOW"}, {Name: "In review", Color: "PURPLE"},
		{Name: "Done", Color: "GREEN"}, {Name: "Blocked", Color: "RED"},
	} {
		if value := mapping[option.Name]; value != nil {
			mapped, ok := value.(string)
			if !ok || !valid(mapped) {
				return nil, errConfig
			}
			option.Name = mapped
		}
		if _, found := optionID(options, option.Name); !found {
			options = append(options, option)
		}
	}
	return options, nil
}

// statusField reads the options in full. Refuse an answer that could not be
// sent back unchanged: the update would drop or alter what we failed to read.
func (b *Board) statusField(ctx context.Context, auth, owner string, project int64, name string) (*statusField, error) {
	var data struct {
		RepositoryOwner struct {
			ProjectV2 struct {
				ID     string
				Number int64
				Field  struct {
					ID, Name string
					Options  []fieldOption
				}
			}
		}
	}
	vars := map[string]any{"owner": owner, "project": project, "field": name}
	if err := b.graphql(ctx, auth, fieldLookup, vars, &data); err != nil {
		return nil, err
	}
	found := data.RepositoryOwner.ProjectV2
	if !valid(found.ID) || found.Number != project {
		return nil, errors.New("no such project")
	}
	if !valid(found.Field.ID) || found.Field.Name != name {
		return nil, fmt.Errorf("status field '%s' not found -- create the field first (this command only manages its options)", name)
	}
	if found.Field.Options == nil {
		return nil, errors.New("unreadable status options")
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, option := range found.Field.Options {
		if !valid(option.ID) || option.Name == "" || !optionColor.MatchString(option.Color) || ids[option.ID] || names[option.Name] {
			return nil, errors.New("unreadable or ambiguous status options")
		}
		ids[option.ID], names[option.Name] = true, true
	}
	return &statusField{project: found.ID, id: found.Field.ID, options: found.Field.Options}, nil
}

// States belong to the organization's process, so report them and never add one.
func (b *Board) verifyStates(ctx context.Context, out, diag io.Writer) error {
	text := func(key string) string {
		value, _ := b.cfg.Text(key)
		return value
	}
	org, project, item := text("vcs.azure.org_url"), text("vcs.azure.project"), text("vcs.azure.work_item_type")
	if org == "" || project == "" {
		return errors.New("vcs.azure.org_url and vcs.azure.project must be set to validate states")
	}
	if !segment(project) || !segment(item) {
		return errConfig
	}
	org, err := organization(org)
	if err != nil {
		return err
	}
	token, err := b.client.BoardToken(ctx)
	if err != nil {
		return err
	}
	a := azureBoard{board: b, org: org, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+token))}
	if strings.HasPrefix(token, "eyJ") && strings.Count(token, ".") == 2 {
		a.auth = "Bearer " + token
	}
	var kind struct{ States []struct{ Name string } }
	path := "/" + url.PathEscape(project) + "/_apis/wit/workitemtypes/" + url.PathEscape(item)
	if err := a.get(ctx, path, &kind); err != nil {
		return fmt.Errorf("could not query states for work item type '%s': %w", item, err)
	}
	if len(kind.States) == 0 {
		return fmt.Errorf("could not read the states of work item type '%s'", item)
	}
	known := map[string]bool{}
	for _, state := range kind.States {
		known[state.Name] = true
	}
	fmt.Fprintf(out, "Validating Azure DevOps states for work item type '%s'\n", item)
	missing := false
	for _, key := range []string{"ready", "in_progress", "in_review", "done", "blocked"} {
		state := text("board.azure_states." + key)
		switch {
		case state == "":
		case known[state]:
			fmt.Fprintf(out, "  = %s (%s)\n", key, state)
		default:
			fmt.Fprintf(diag, "  ! %s (%s) missing from '%s' -- fix: board.azure_states.%s (states are org-level; this command never creates them)\n", key, state, item, key)
			missing = true
		}
	}
	if missing {
		return errors.New("a configured Azure state does not exist")
	}
	return nil
}

func (b *Board) verifyLabels(ctx context.Context, out io.Writer) error {
	labels, ok := b.client.(interface {
		HasLabel(context.Context, string) (bool, error)
	})
	if !ok {
		return errConfig
	}
	const name = "pipeline:blocked"
	found, err := labels.HasLabel(ctx, name)
	if err != nil {
		return fmt.Errorf("cannot verify board labels: %w", err)
	}
	fmt.Fprintln(out, "note: GitLab boards are label-driven -- no Status field to provision")
	if found {
		fmt.Fprintf(out, "  = %s\n", name)
	} else {
		fmt.Fprintf(out, "  ! %s missing -- run: talos bootstrap-labels\n", name)
	}
	return nil
}
