package board

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/benmarte/talos/internal/provider"
)

// Status is the user-facing board adapter. A preview must never claim the
// issue or ask the provider for credentials, even when claims are enabled.
func (b *Board) Status(ctx context.Context, issue int, status string, dry, stateOnly bool, out, diag io.Writer) error {
	if !valid(status) || issue <= 0 {
		return errors.New("invalid issue or status")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if stateOnly && b.host != "azure" {
		return nil
	}
	if b.host == "azure" {
		ctx = provider.WithNotices(ctx, func(line string) { fmt.Fprintln(diag, line) })
	}
	var result azureResult
	if stateOnly || dry && b.active && b.host == "azure" {
		if azureStatus(status) != "" {
			if err := b.azureMove(ctx, issue, status, &result, true, dry); err != nil && !errors.Is(err, errNoColumn) {
				return err
			}
		}
		state := result.state
		if stateOnly {
			fmt.Fprintln(out, state)
			return nil
		}
		if state == "" {
			fmt.Fprintf(diag, "#%d → %s (no ADO state mapping; leaving work-item state unchanged)\n", issue, status)
			return nil
		}
		org, _ := b.cfg.Text("vcs.azure.org_url")
		if org != "" {
			if _, err := organization(org); err != nil || strings.Contains(org, "@") {
				return errConfig
			}
			org = " --org " + org
		}
		fmt.Fprintf(out, "[dry-run] az boards work-item update --id %d --state %s%s\n#%d → %s (ADO state: %s, dry-run)\n", issue, state, org, issue, status, state)
		return nil
	}
	if b.host == "azure" && b.active {
		key := azureStatus(status)
		if mapped, _ := b.cfg.Text("board.azure_states." + key); key == "" || key == "blocked" && mapped == "" {
			fmt.Fprintf(diag, "#%d → %s (no ADO state mapping; leaving work-item state unchanged)\n", issue, status)
			return nil
		}
	}
	if !dry {
		err := b.move(ctx, issue, status, &result)
		if err != nil {
			if errors.Is(err, errNoColumn) {
				fmt.Fprintf(diag, "#%d → %s (no ADO state mapping; leaving work-item state unchanged)\n", issue, status)
				return nil
			}
			if errors.Is(err, errNoOption) {
				fmt.Fprintf(out, "talos:board-unverified project=%d\n", b.project)
				fmt.Fprintln(diag, err)
				return nil
			}
			return err
		}
	} else if b.claim && strings.EqualFold(status, "In progress") {
		fmt.Fprintf(diag, "[dry-run] assign-issue %d\n", issue)
	}
	if !b.active {
		if enabled, _ := flag(b.cfg, "board.enabled"); !enabled {
			fmt.Fprintf(diag, "board disabled; skipping status update for #%d\n", issue)
		} else if b.host == "gitlab" || b.host == "file" {
			fmt.Fprintf(diag, "board unsupported for %s; #%d → %s not applied\n", b.host, issue, status)
		} else {
			fmt.Fprintln(diag, "board.project_number not configured; skipping")
		}
		return nil
	}
	if dry {
		// The same owner and repository as a live move (#1770): a local read
		// of the settings and the origin remote, no request, no credential.
		owner, slug, err := b.target(ctx)
		if cause := Cause(err); cause == CauseRepository {
			fmt.Fprintf(diag, "pipeline-status: board update skipped cause=%s; set vcs.repo (PIPELINE_REPO) or use a github.com origin\n", cause)
			return nil
		} else if err != nil {
			return err
		}
		if b.host == "github-api" {
			fmt.Fprintf(out, "[dry-run] token-graphql: addProjectV2ItemById for https://github.com/%s/issues/%d\n", slug, issue)
			fmt.Fprintln(out, "[dry-run] token-graphql: updateProjectV2ItemFieldValue project=<project-id> item=<item-id> field=<field-id> option=<option-id>")
			fmt.Fprintf(out, "#%d → %s (dry-run via token-graphql)\n", issue, status)
			return nil
		}
		fmt.Fprintf(out, "[dry-run] gh project item-add %d --owner %s --url https://github.com/%s/issues/%d\n", b.project, owner, slug, issue)
		fmt.Fprintln(out, "[dry-run] gh project item-edit --id <item-id> --project-id <project-id> --field-id <field-id> --single-select-option-id <option-id>")
		fmt.Fprintf(out, "#%d → %s (dry-run)\n", issue, status)
		return nil
	}
	if b.host == "azure" {
		detail := "ADO state: " + result.state
		if valid(result.column) && result.column != "None" {
			detail += ", column: " + result.column
		}
		fmt.Fprintf(out, "#%d → %s (%s)\n", issue, status, detail)
		return nil
	}
	fmt.Fprintf(out, "#%d → %s\n", issue, status)
	return nil
}

var errNoOption = errors.New("board: status option missing")
var githubPart = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
