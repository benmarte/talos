package azvcs

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// scanCap is how much of an untrusted text any pattern runs over, in characters.
const scanCap = 65536

// ── Words of the previews: the az flags of the reference ─────────────────────

func (c *call) orgArg() string {
	if c.a.opts.Org == "" {
		return ""
	}
	return "--org " + c.a.opts.Org
}

func (c *call) projectArgs() string {
	out := c.orgArg()
	if c.a.opts.Project != "" {
		out = strings.TrimSpace(out + " --project " + c.a.opts.Project)
	}
	return out
}

func (c *call) repoArgs() string {
	return strings.TrimSpace(c.projectArgs() + " --repository " + c.shared.repo)
}

// id returns the first argument, which must be a number: it goes into a path.
func (c *call) id() (string, bool) {
	n := c.arg(0)
	return n, c.requireID(n)
}

func (c *call) requireID(n string) bool {
	if numeric(n) {
		return true
	}
	c.say("pipeline-vcs: %s: expected a numeric id, got '%s'", c.verb, printable(n))
	return false
}

// repoBase returns the repository path, or says what is missing.
func (c *call) repoBase(message string) (string, bool) {
	base := c.gitBase()
	if base == "" {
		c.say("%s", message)
		return "", false
	}
	return base, true
}

func (c *call) needsRepo() string {
	return "pipeline-vcs: " + c.verb + ": needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)"
}

// outcome words a failed write: only a definite refusal left things as they were.
func outcome(err *apiError, unchanged string) string {
	if err != nil && err.ambiguous {
		return "outcome unknown, look before repeating it"
	}
	return unchanged
}

// ── Assignees ────────────────────────────────────────────────────────────────

var angleName = regexp.MustCompile(`<([^>]+)>`)

// assigneeNames returns every form of a work item's assignee.
func (c *call) assigneeNames(n string) ([]string, *apiError) {
	item, err := c.workItem(n)
	if err != nil {
		return nil, err
	}
	out := []string{}
	switch v := field(item, "fields", "System.AssignedTo").(type) {
	case map[string]any:
		for _, key := range []string{"uniqueName", "displayName"} {
			if name := str(v[key]); name != "" {
				out = append(out, name)
			}
		}
	case string:
		if v != "" {
			out = append(out, v)
			if m := angleName.FindStringSubmatch(v); m != nil {
				out = append(out, m[1])
			}
		}
	}
	return out, nil
}

// assigneeLogin returns the assignee as `current-user` prints a person, ""
// without one.
func (c *call) assigneeLogin(n string) (string, *apiError) {
	item, err := c.workItem(n)
	if err != nil {
		return "", err
	}
	switch v := field(item, "fields", "System.AssignedTo").(type) {
	case map[string]any:
		return str(v["uniqueName"]), nil
	case string:
		if m := angleName.FindStringSubmatch(v); m != nil {
			return m[1], nil
		}
		return v, nil
	}
	return "", nil
}

// assigneeWanted returns issues.assignee, false when assignment is off.
func (c *call) assigneeWanted(verb string) (string, bool) {
	want := strings.TrimSpace(c.a.cfg("issues.assignee"))
	if want == "" {
		c.say("pipeline-vcs: %s: issues.assignee is empty -- treating it as 'none' (not assigning); remove the key for 'self'", verb)
		return "", false
	}
	return want, !strings.EqualFold(want, "none")
}

func unrouted(n string) string {
	return fmt.Sprintf("; Talos routes only assigned issues, so #%s will not route until it is assigned (or run: talos.sh claim %s)", n, n)
}

func holds(names []string, want string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, want) })
}

// assignIssue assigns an unassigned work item. A failure is a warning: an
// assignment never fails the stage that asked for it.
func (c *call) assignIssue(n string) {
	want, on := c.assigneeWanted("assign-issue")
	if !on {
		return
	}
	if !numeric(n) {
		c.say("pipeline-vcs: assign-issue: WARNING -- issue number must be an integer, got '%s'; not assigned", printable(n))
		return
	}
	if c.dry {
		c.dryRun("assign-issue #" + n + ": read the current assignee; if empty, assign '" + want + "' and read it back")
		return
	}
	current, err := c.assigneeNames(n)
	if err != nil {
		c.say("pipeline-vcs: assign-issue: WARNING -- could not read #%s's current assignee; leaving it untouched", n)
		return
	}
	if len(current) > 0 {
		c.say("pipeline-vcs: assign-issue: #%s already assigned to %s; preserving", n, strings.Join(current, ","))
		return
	}
	id := want
	if strings.EqualFold(want, "self") {
		if id = strings.TrimSpace(c.a.cfg("identity.name")); id == "" {
			id, _ = c.login()
		}
		if id == "" {
			c.say("pipeline-vcs: assign-issue: WARNING -- could not resolve the operator identity (issues.assignee: self); #%s left unassigned%s", n, unrouted(n))
			return
		}
	}
	if err := c.patchWorkItem(n, fieldPatch("add", "System.AssignedTo", id)); err != nil {
		c.say("pipeline-vcs: assign-issue: WARNING -- could not assign #%s to '%s': %s%s", n, id, err.Error(), unrouted(n))
		return
	}
	if names, err := c.assigneeNames(n); err == nil && holds(names, id) {
		c.println("assign-issue: #" + n + " assigned to " + id)
		return
	}
	c.say("pipeline-vcs: assign-issue: WARNING -- '%s' is not #%s's assignee on read-back (not assignable in this project?); left unassigned%s", id, n, unrouted(n))
}

func (c *call) assignIssueVerb() int {
	c.assignIssue(c.arg(0))
	return 0
}

// assignPR writes nothing: a pull request here has no assignee.
func (c *call) assignPR() int {
	if _, on := c.assigneeWanted("assign-pr"); !on {
		return 0
	}
	if n := c.arg(0); numeric(n) {
		c.println("assign-pr: #" + n + " azure pull requests have no assignee; the creator is the account user")
	} else {
		c.say("pipeline-vcs: assign-pr: WARNING -- PR number must be an integer, got '%s'; not assigned", printable(n))
	}
	return 0
}

func (c *call) issueAssignees() int {
	n := c.arg(0)
	if !numeric(n) {
		return c.fail(1, "pipeline-vcs: issue-assignees: issue number must be an integer, got '%s'", printable(n))
	}
	if c.dry {
		return c.dryRun("issue-assignees #" + n + ": read the assignees")
	}
	login, err := c.assigneeLogin(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: issue-assignees: could not read #%s's assignees", n)
	}
	if strings.TrimSpace(login) != "" {
		c.println(login)
	}
	return 0
}

func (c *call) unassignIssue() int {
	n, login := c.arg(0), c.arg(1)
	if !numeric(n) {
		return c.fail(1, "pipeline-vcs: unassign-issue: issue number must be an integer, got '%s'", printable(n))
	}
	if login == "" {
		return c.fail(1, "pipeline-vcs: unassign-issue: usage: unassign-issue <n> <login>")
	}
	if c.dry {
		return c.dryRun("unassign-issue #" + n + ": read the assignees; if '" + login + "' is one, remove it and read it back")
	}
	current, err := c.assigneeLogin(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not read #%s's assignees; nothing changed", n)
	}
	if !strings.EqualFold(current, login) {
		c.println("unassign-issue: #" + n + " not assigned to " + login)
		return 0
	}
	if err := c.patchWorkItem(n, fieldPatch("add", "System.AssignedTo", "")); err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not unassign '%s' from #%s: %s", login, n, err.Error())
	}
	if current, err = c.assigneeLogin(n); err != nil {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- could not read #%s's assignees back; '%s' may still be one", n, login)
	}
	if strings.EqualFold(current, login) {
		return c.fail(1, "pipeline-vcs: unassign-issue: WARNING -- '%s' is still #%s's assignee on read-back", login, n)
	}
	c.println("unassign-issue: #" + n + " unassigned " + login)
	return 0
}

const openItems = "WHERE [System.State] NOT IN ('Closed', 'Done', 'Removed') ORDER BY [System.ChangedDate] DESC"

func (c *call) listAssignees() int {
	if c.dry {
		return c.dryRun("az boards query", c.projectArgs(),
			`--wiql "SELECT [System.Id], [System.AssignedTo] FROM WorkItems ..." --output json`)
	}
	items, err := c.query("SELECT [System.Id], [System.AssignedTo] FROM WorkItems "+openItems, "System.Id", "System.AssignedTo")
	if err != nil {
		return 1
	}
	out := record()
	for _, item := range items {
		n, ok := integer(field(item, "id"))
		who := ""
		switch v := field(item, "fields", "System.AssignedTo").(type) {
		case map[string]any:
			who = str(v["uniqueName"])
		case string:
			who = v
		}
		if ok && who != "" {
			out.set(strconv.FormatInt(n, 10), []string{who})
		}
	}
	c.println(pyJSON(out))
	return 0
}

// ── Work items ───────────────────────────────────────────────────────────────

// normalItem adds the keys that every provider's issues have.
func normalItem(item map[string]any) *ordered {
	out := sortedRecord(item)
	fields, _ := item["fields"].(map[string]any)
	labels := []any{}
	for _, tag := range tagList(str(fields["System.Tags"])) {
		labels = append(labels, record("name", tag))
	}
	author := str(fields["System.CreatedBy"])
	if by, ok := fields["System.CreatedBy"].(map[string]any); ok {
		author = str(by["uniqueName"])
	}
	out.set("number", item["id"])
	out.set("title", fields["System.Title"])
	out.set("state", fields["System.State"])
	out.set("body", str(fields["System.Description"]))
	out.set("labels", labels)
	out.set("author", record("login", author))
	return out
}

func tagList(tags string) []string {
	out := []string{}
	for _, tag := range strings.Split(tags, ";") {
		if tag = strings.TrimSpace(tag); tag != "" {
			out = append(out, tag)
		}
	}
	return out
}

const blockTags = `(?:p|div|li|ul|ol|h[1-6]|tr|blockquote|pre)`

var (
	bodyBreak  = regexp.MustCompile(`(?i)<br(?:[\s/][^<>]*)?>|</` + blockTags + `>`)
	bodyOpen   = regexp.MustCompile(`(?i)<` + blockTags + `(?:[\s/][^<>]*)?>`)
	anyTag     = regexp.MustCompile(`<[^<>]*>`)
	openAtLine = regexp.MustCompile(`(^|\n)\x00+`)
	openRun    = regexp.MustCompile(`\x00+`)
)

// bodyText turns an HTML description into text lines.
func bodyText(body string) string {
	text := bodyBreak.ReplaceAllString(cut(body, scanCap), "\n")
	text = anyTag.ReplaceAllString(bodyOpen.ReplaceAllString(text, "\x00"), "")
	// An opening block tag breaks the line only if nothing has yet.
	text = openRun.ReplaceAllString(openAtLine.ReplaceAllString(text, "$1"), "\n")
	return html.UnescapeString(text)
}

// openIssues is the list-issues answer.
func (c *call) openIssues() ([]*ordered, *apiError) {
	items, err := c.query("SELECT [System.Id], [System.Title], [System.State], [System.Tags], [System.Description], [System.CreatedBy] FROM WorkItems "+openItems,
		"System.Id", "System.Title", "System.State", "System.Tags", "System.Description", "System.CreatedBy")
	if err != nil {
		return nil, err
	}
	if len(items) == wiqlMax {
		c.say("pipeline-vcs: list-issues: WARNING result capped at %d (ADO flat-WIQL 20000-item server ceiling) -- some work items may be missing", wiqlMax)
	}
	out := make([]*ordered, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, c.unreadable("work item list")
		}
		row := normalItem(m)
		row.set("body", bodyText(str(row.vals["body"])))
		out = append(out, row)
	}
	return out, nil
}

func (c *call) listIssues() int {
	if c.dry {
		return c.dryRun("az boards query", c.projectArgs(), `--wiql "SELECT [System.Id], ... FROM WorkItems ..." --output json`)
	}
	rows, err := c.openIssues()
	if err != nil {
		return 1
	}
	c.println(pyJSON(anyList(rows)))
	return 0
}

func anyList(rows []*ordered) []any {
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}

// postWorkComment adds a comment, given in markdown, to a work item. It returns
// the created comment.
func (c *call) postWorkComment(n, body string) (any, bool) {
	project := c.projectPath()
	if project == "" {
		c.say("pipeline-vcs: azure comment needs an org URL + project — set vcs.azure.org_url and vcs.azure.project")
		return nil, false
	}
	path := project + "/_apis/wit/workItems/" + n + "/comments?" + wiCommentAPI
	text := markdownHTML(body)
	if c.dry {
		c.dryRun("az rest --method post --url " + c.webBase() + path + ` --body {"text":` + text + "}")
		return nil, true
	}
	answer, err := c.do(request{method: http.MethodPost, path: path, body: map[string]any{"text": text}})
	return answer, err == nil
}

func (c *call) commentIssue() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if _, ok := c.postWorkComment(n, c.arg(1)); !ok {
		return 1
	}
	return 0
}

func (c *call) closeIssue() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if !c.noComment {
		if len(c.args) < 2 {
			return c.fail(1, "pipeline-vcs: close-issue: Usage: close-issue <n> <comment> | <n> --body-file <path|-> | <n> --no-comment")
		}
		if _, ok := c.postWorkComment(n, c.args[1]); !ok {
			return 1
		}
	}
	if c.dry {
		if c.noComment {
			c.dryRun("close-issue " + n + ": --no-comment, no comment posted")
		}
		c.dryRun("az boards work-item update --id", n, "--state", c.a.cfg("board.azure_states.done"), c.orgArg())
	} else if err := c.patchWorkItem(n, fieldPatch("add", "System.State", c.doneState())); err != nil {
		return 1
	}
	// A closed work item keeps its tags, and the next run would read a
	// pipeline tag as work in flight.
	item, err := c.workItem(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: close-issue: could not read the tags of work item #%s; pipeline:* tags not stripped", n)
	}
	args := []string{n}
	for _, tag := range tagList(str(field(item, "fields", "System.Tags"))) {
		if strings.HasPrefix(tag, "pipeline:") {
			args = append(args, "--remove", tag)
		}
	}
	if len(args) == 1 {
		return 0
	}
	strip := c.child("label-issue", args...)
	code := strip.labelIssue()
	c.out.Write(strip.out.Bytes())
	c.notes = append(c.notes, strip.notes...)
	if code != 0 {
		return c.fail(1, "pipeline-vcs: close-issue: could not strip the pipeline:* tags of work item #%s", n)
	}
	return 0
}

// doneState returns the State that closes a work item: board.azure_states.done
// when it is configured, else the State of the team board's Done column, else
// the default.
func (c *call) doneState() string {
	if state, ok := c.a.configured("board.azure_states.done"); ok && state != "" {
		return state
	}
	state, step := c.columnState()
	switch {
	case step != "":
		c.tolerated()
		c.say("warn reason=board-columns-unavailable step=%s (could not read the team board; set board.azure_team to a team you can read; using board.azure_states and the table defaults)", step)
	case state == "":
		c.say("warn reason=board-column-unresolved status=done (no board column matched; set board.azure_columns.done)")
	default:
		return state
	}
	return configDefaults["board.azure_states.done"]
}

// columnState reads the State of the board's Done column for the configured
// work item type. step names the read that failed.
func (c *call) columnState() (state, step string) {
	base := c.boardBase()
	if base == "" {
		return "", "teams"
	}
	board := c.a.cfg("board.azure_board")
	if board == "" {
		backlogs, err := c.values(base + "/_apis/work/backlogs?" + stable)
		if err != nil {
			return "", "backlogs"
		}
		for _, backlog := range backlogs {
			if str(field(backlog, "type")) == "requirement" {
				board = str(field(backlog, "name"))
				break
			}
		}
		if board == "" {
			return "", "backlogs"
		}
	}
	columns, err := c.values(base + "/_apis/work/boards/" + quote(board, "") + "/columns?" + stable)
	if err != nil {
		return "", "columns"
	}
	names := []string{"Done", "Closed", "Resolved"}
	if custom := c.a.cfg("board.azure_columns.done"); custom != "" {
		names = []string{custom}
	}
	for _, name := range names {
		for _, column := range columns {
			if strings.EqualFold(str(field(column, "name")), name) {
				return str(field(column, "stateMappings", c.a.cfg("vcs.azure.work_item_type"))), ""
			}
		}
	}
	return "", ""
}

// boardBase returns "/<project>/<team>": the configured team, else the one whose
// default area is vcs.azure.area_path, else the project's default team.
func (c *call) boardBase() string {
	project := c.projectPath()
	if project == "" {
		return ""
	}
	team, area := c.a.cfg("board.azure_team"), c.a.cfg("vcs.azure.area_path")
	plain := func(path string) string { return strings.ToLower(strings.ReplaceAll(path, "/", `\`)) }
	if team == "" && area != "" {
		teams, err := c.values("/_apis/projects" + project + "/teams?" + stable)
		if err != nil {
			return ""
		}
		for _, t := range teams {
			id := str(field(t, "id"))
			if id == "" {
				continue
			}
			answer, err := c.get(project + "/" + quote(id, "") + "/_apis/work/teamsettings/teamfieldvalues?" + stable)
			if err != nil {
				c.tolerated()
				continue
			}
			if plain(str(field(answer, "defaultValue"))) == plain(area) {
				team = id
				break
			}
		}
		if team == "" {
			c.say("warn reason=board-team-unmatched area=%s (no team has this default area path; using the project's default team)", area)
		}
	}
	if team == "" {
		answer, err := c.get("/_apis/projects" + project + "?" + stable)
		if err != nil {
			return ""
		}
		if team = str(field(answer, "defaultTeam", "id")); team == "" {
			return ""
		}
	}
	return project + "/" + quote(team, "")
}

// labelArgs parses [--add <label>]... [--remove <label>]...; a label with
// spaces is several labels.
func (c *call) labelArgs(args []string) (add, remove []string, code int) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--add", "--remove":
			if i+1 >= len(args) {
				return nil, nil, c.fail(2, "pipeline-vcs: %s: %s needs a value; Usage: %s <n> [--add <label>]... [--remove <label>]...",
					c.verb, args[i], c.verb)
			}
			if args[i] == "--add" {
				add = append(add, strings.Fields(args[i+1])...)
			} else {
				remove = append(remove, strings.Fields(args[i+1])...)
			}
			i++
		default:
			add = append(add, strings.Fields(args[i])...)
		}
	}
	return add, remove, 0
}

// labelIssue replaces the whole tag field: only that can remove a tag.
func (c *call) labelIssue() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	add, remove, code := c.labelArgs(c.args[1:])
	if code != 0 {
		return code
	}
	if c.a.api == "" {
		return c.fail(1, "pipeline-vcs: azure label-issue needs an org URL — set vcs.azure.org_url or run 'az devops configure --defaults organization=<url>'")
	}
	item, err := c.workItem(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: azure label-issue: could not read the tags of work item #%s; no tag changed", n)
	}
	current := str(field(item, "fields", "System.Tags"))
	tags := set(tagList(current)...)
	for _, tag := range add {
		tags[tag] = true
	}
	for _, tag := range remove {
		delete(tags, tag)
	}
	names := make([]string, 0, len(tags))
	for tag := range tags {
		names = append(names, tag)
	}
	// "replace" needs the field to exist.
	op := "add"
	if strings.TrimSpace(current) != "" {
		op = "replace"
	}
	value := strings.Join(sorted(names), "; ")
	if c.dry {
		patch := []any{record("op", op, "path", "/fields/System.Tags", "value", value)}
		return c.dryRun("az rest --method patch --url " + c.webBase() + "/_apis/wit/workitems/" + n + "?" + stable + " --body " + pyJSON(patch))
	}
	if c.patchWorkItem(n, fieldPatch(op, "System.Tags", value)) != nil {
		return 1
	}
	return 0
}

func (c *call) createIssue() int {
	title, tags := c.arg(0), []string{}
	for i := 2; i < len(c.args); i++ {
		if c.args[i] != "--label" {
			continue
		}
		if i++; i >= len(c.args) {
			return c.fail(2, "pipeline-vcs: create-issue: --label needs a value; Usage: create-issue <title> <body-file> [--label <label>]...")
		}
		tags = append(tags, c.args[i])
	}
	kind, area := c.a.cfg("vcs.azure.work_item_type"), c.a.cfg("vcs.azure.area_path")
	description := markdownHTML(c.body)
	patch := []any{fieldPatch("add", "System.Title", title)}
	words := []string{"az boards work-item create --title", title, "--type", kind, c.projectArgs()}
	if area != "" {
		patch = append(patch, fieldPatch("add", "System.AreaPath", area))
		words = append(words, "--area", area)
	}
	if description != "" {
		patch = append(patch, fieldPatch("add", "System.Description", description))
		words = append(words, "--description", description)
	}
	if len(tags) > 0 {
		patch = append(patch, fieldPatch("add", "System.Tags", strings.Join(tags, "; ")))
		words = append(words, "--fields System.Tags="+strings.Join(tags, "; "))
	}
	if c.dry {
		return c.dryRun(append(words, "--output json")...)
	}
	project := c.projectPath()
	if project == "" {
		return c.fail(1, "pipeline-vcs: create-issue: needs org/project (vcs.azure.org_url, vcs.azure.project)")
	}
	answer, err := c.do(request{method: http.MethodPost, path: project + "/_apis/wit/workitems/$" + quote(kind, "") + "?" + stable,
		body: patch, patch: true})
	if err != nil {
		return 1
	}
	if answer != nil {
		c.println(azJSON(answer))
	}
	id := ""
	if n, ok := integer(field(answer, "id")); ok {
		id = strconv.FormatInt(n, 10)
	}
	assign := c.child("assign-issue", id)
	assign.assignIssue(id)
	c.notes = append(c.notes, assign.notes...)
	if line := strings.TrimRight(assign.out.String(), "\n"); line != "" {
		c.say("%s", line)
	}
	return 0
}

// ── Scoreboard reads ─────────────────────────────────────────────────────────

func (c *call) since() (string, bool) {
	if len(c.args) == 0 {
		return "", true
	}
	if len(c.args) == 2 && c.args[0] == "--since" {
		if _, err := time.Parse(time.DateOnly, c.args[1]); err == nil {
			return c.args[1], true
		}
	}
	c.say("pipeline-vcs: %s: usage: %s [--since YYYY-MM-DD]", c.verb, c.verb)
	return "", false
}

// day returns the date of a timestamp.
func day(at any) string { return cut(str(at), 10) }

func (c *call) listDefaultCommits() int {
	since, ok := c.since()
	if !ok {
		return 1
	}
	build := func(escape func(string) string) string {
		q := "searchCriteria.$top=100"
		if base := c.base(); base != "" {
			q += "&searchCriteria.itemVersion.version=" + escape(base) + "&searchCriteria.itemVersion.versionType=branch"
		}
		if since != "" {
			q += "&searchCriteria.fromDate=" + since
		}
		return q
	}
	if c.dry {
		plain := build(func(s string) string { return s })
		return c.dryRun(fmt.Sprintf("az rest GET <git base>/commits?%s&searchCriteria.$skip=<n>&api-version=7.1 (up to %d pages)", plain, pageMax))
	}
	base, ok := c.repoBase(c.needsRepo())
	if !ok {
		return 1
	}
	query := build(func(s string) string { return quote(s, "/") })
	out := []any{}
	for page := 0; ; page++ {
		if page == pageMax {
			return c.fail(1, "pipeline-vcs: %s: read stopped at the %d-page cap (ADO commits API); a partial list of commits is not printed", c.verb, pageMax)
		}
		rows, err := c.values(fmt.Sprintf("%s/commits?%s&searchCriteria.$skip=%d&%s", base, query, page*100, stable))
		if err != nil {
			return 1
		}
		for _, row := range rows {
			sha, okSHA := field(row, "commitId").(string)
			date, okDate := field(row, "committer", "date").(string)
			if !okSHA || !okDate {
				return c.fail(1, "pipeline-vcs: list-default-commits: unreadable commit list")
			}
			subject := ""
			if lines := splitLines(str(field(row, "comment"))); len(lines) > 0 {
				subject = lines[0]
			}
			out = append(out, record("sha", sha, "subject", subject, "date", date))
		}
		if len(rows) < 100 {
			c.println(pyJSON(out))
			return 0
		}
	}
}

var (
	strongTag     = regexp.MustCompile(`(?is)<\s*strong\s*>(.*?)<\s*/\s*strong\s*>`)
	boldTag       = regexp.MustCompile(`(?is)<\s*b\s*>(.*?)<\s*/\s*b\s*>`)
	lineEndTag    = regexp.MustCompile(`(?i)<\s*(?:br|/p|/div|/li|/h[1-6]|/tr|/pre|/blockquote)\s*/?\s*>`)
	lineStartTag  = regexp.MustCompile(`(?i)<\s*(?:p|div|li|h[1-6]|pre|blockquote)(?:\s[^<>]*)?>`)
	regressesLine = regexp.MustCompile(`^\*\*Regresses:\*\*\s+#(\d+)`)
)

// writtenLines turns an HTML description back into the lines its author wrote.
func writtenLines(source string) string {
	source = strongTag.ReplaceAllString(source, "**$1**")
	source = boldTag.ReplaceAllString(source, "**$1**")
	source = lineStartTag.ReplaceAllString(lineEndTag.ReplaceAllString(source, "\n"), "\n")
	return html.UnescapeString(anyTag.ReplaceAllString(source, ""))
}

func (c *call) listRegresses() int {
	since, ok := c.since()
	if !ok {
		return 1
	}
	where := "[System.Id] > 0"
	if since != "" {
		where = "[System.CreatedDate] >= '" + since + "'"
	}
	const columns = "SELECT [System.Id], [System.Description], [System.CreatedDate] FROM WorkItems WHERE "
	if c.dry {
		return c.dryRun("az boards query", c.projectArgs(), `--wiql "`+columns+where+`" --output json; az repos pr list --status all --top 100 --skip <n>`,
			c.repoArgs(), fmt.Sprintf("--output json (up to %d pages) | the **Regresses:** lines", pageMax))
	}
	items, err := c.query(columns+where+" ORDER BY [System.CreatedDate] DESC", "System.Id", "System.Description", "System.CreatedDate")
	if err != nil {
		return 1
	}
	if len(items) >= wiqlMax {
		return c.fail(1, "pipeline-vcs: %s: read stopped at the ADO 20000-work-item ceiling; a partial list is not printed", c.verb)
	}
	prs := []any{}
	for page := 0; ; page++ {
		if page == pageMax {
			return c.fail(1, "pipeline-vcs: %s: read stopped at the %d-page cap (az repos pr list); a partial list is not printed", c.verb, pageMax)
		}
		rows, err := c.prPage("all", "", 100, page*100)
		if err != nil {
			return 1
		}
		prs = append(prs, rows...)
		oldest := ""
		for i, row := range rows {
			if at := day(field(row, "creationDate")); i == 0 || at < oldest {
				oldest = at
			}
		}
		if len(rows) < 100 || since != "" && oldest < since {
			break
		}
	}
	out := []any{}
	collect := func(number any, kind string, date any, body string) bool {
		at, ok := date.(string)
		if number == nil || !ok {
			return false
		}
		if since != "" && cut(at, 10) < since {
			return true
		}
		for _, line := range splitLines(body) {
			if m := regressesLine.FindStringSubmatch(line); m != nil {
				out = append(out, record("number", number, "kind", kind, "date", at, "regresses", json.Number(plainInt(m[1]))))
			}
		}
		return true
	}
	for _, item := range items {
		if !collect(field(item, "id"), "issue", field(item, "fields", "System.CreatedDate"),
			writtenLines(str(field(item, "fields", "System.Description")))) {
			return c.fail(1, "pipeline-vcs: list-regresses: unreadable issue or PR list")
		}
	}
	for _, pr := range prs {
		if !collect(field(pr, "pullRequestId"), "pr", field(pr, "creationDate"), str(field(pr, "description"))) {
			return c.fail(1, "pipeline-vcs: list-regresses: unreadable issue or PR list")
		}
	}
	c.println(pyJSON(out))
	return 0
}

// plainInt drops leading zeros: a JSON number has none.
func plainInt(digits string) string {
	if digits = strings.TrimLeft(digits, "0"); digits == "" {
		return "0"
	}
	return digits
}

var (
	issueBranch = regexp.MustCompile(`(?:^|/)issue-(\d+)(?:-|$)`)
	closingRef  = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_-])(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)(?:\s*:\s*|\s+)#(\d+)`)
	numberRef   = regexp.MustCompile(`#(\d+)`)
)

// mentions reports whether a pattern's first group is n somewhere in a text.
func mentions(pattern *regexp.Regexp, text, n string) bool {
	for _, m := range pattern.FindAllStringSubmatch(text, -1) {
		if m[1] == n {
			return true
		}
	}
	return false
}

// branch drops the prefix that branch refs have.
func branch(ref any) string { return strings.TrimPrefix(str(ref), "refs/heads/") }

func (c *call) listMergedPRs() int {
	since, ok := c.since()
	if !ok {
		return 1
	}
	base := c.base()
	if c.dry {
		target := ""
		if base != "" {
			target = "--target-branch " + base
		}
		return c.dryRun("az repos pr list --status completed --top 100 --skip <n>", target, c.repoArgs(),
			fmt.Sprintf("--output json (up to %d pages); az repos pr work-item list --id <n> for a PR that names no issue", pageMax))
	}
	floor, old := time.Time{}, ""
	if since != "" {
		floor, _ = time.Parse(time.DateOnly, since)
		old = floor.AddDate(0, 0, -30).Format(time.DateOnly)
	}
	prs := []any{}
	for page := 0; ; page++ {
		if page == pageMax {
			return c.fail(1, "pipeline-vcs: %s: read stopped at the %d-page cap (az repos pr list); a partial list is not printed", c.verb, pageMax)
		}
		rows, err := c.prPage("completed", base, 100, page*100)
		if err != nil {
			return 1
		}
		prs = append(prs, rows...)
		// Pages are ordered by creation: the read ends at the first page whose
		// pull requests were all created 30 days before the date.
		past := old != "" && !slices.ContainsFunc(rows, func(row any) bool {
			at := day(field(row, "creationDate"))
			return at == "" || at >= old
		})
		if len(rows) < 100 || past {
			break
		}
	}
	type merged struct {
		at  time.Time
		row *ordered
	}
	list := []merged{}
	for _, pr := range prs {
		title, okTitle := field(pr, "title").(string)
		number, okNumber := integer(field(pr, "pullRequestId"))
		if !okTitle || !okNumber {
			return c.fail(1, "pipeline-vcs: list-merged-prs: unreadable PR list")
		}
		closed := str(field(pr, "closureDate"))
		if str(field(pr, "status")) != "completed" || closed == "" {
			continue
		}
		at, ok := instant(closed)
		if !ok {
			return c.fail(1, "pipeline-vcs: list-merged-prs: unreadable PR list")
		}
		if since != "" && at.Before(floor) {
			continue
		}
		var issue any
		if m := issueBranch.FindStringSubmatch(branch(field(pr, "sourceRefName"))); m != nil {
			issue = json.Number(plainInt(m[1]))
		} else if m := closingRef.FindStringSubmatch(cut(title+" "+str(field(pr, "description")), scanCap)); m != nil {
			issue = json.Number(plainInt(m[1]))
		}
		list = append(list, merged{at, record("number", number, "issue", issue, "title", title, "mergedAt", closed)})
	}
	slices.SortStableFunc(list, func(a, b merged) int { return b.at.Compare(a.at) })
	out := []any{}
	for _, entry := range list {
		if entry.row.vals["issue"] == nil {
			linked, err := c.linkedWorkItems(strconv.FormatInt(entry.row.vals["number"].(int64), 10))
			if err != nil {
				c.tolerated()
			}
			lowest := int64(0)
			for _, id := range linked {
				if n, err := strconv.ParseInt(id, 10, 64); err == nil && (lowest == 0 || n < lowest) {
					lowest = n
				}
			}
			if lowest > 0 {
				entry.row.set("issue", lowest)
			}
		}
		out = append(out, entry.row)
	}
	c.println(pyJSON(out))
	return 0
}

// ── Epics and specs ──────────────────────────────────────────────────────────

const (
	openBox = "\ue000"
	doneBox = "\ue001"
)

var (
	htmlTag     = regexp.MustCompile(`<(/?)([A-Za-z][A-Za-z0-9]*)([^<>]*)>`)
	tagAttr     = regexp.MustCompile(`([^\s"'<>/=]+)(?:\s*=\s*("[^"]*"|'[^']*'|[^\s"'<>=` + "`" + `]+))?`)
	boxMark     = regexp.MustCompile("[" + openBox + doneBox + "]")
	writtenBox  = regexp.MustCompile(`^\[(?:\s|x|X)\]`)
	untickedBox = regexp.MustCompile(`(?m)^\s*-\s*\[\s\]\s*(.*)$`)
	blockNames  = set("p", "div", "br", "li", "ul", "ol", "tr", "table", "blockquote", "pre", "h1", "h2", "h3", "h4", "h5", "h6")
)

// checklistText turns an HTML description into lines, every checkbox as a
// "- [ ] " or "- [x] " one. A box takes the text of its line after it, or the
// text before it when the line ends in a box.
func checklistText(source string) string {
	source = boxMark.ReplaceAllString(source, "")
	source = htmlTag.ReplaceAllStringFunc(source, func(tag string) string {
		m := htmlTag.FindStringSubmatch(tag)
		name := strings.ToLower(m[2])
		if name == "input" && m[1] == "" {
			attrs := map[string]string{}
			for _, attr := range tagAttr.FindAllStringSubmatch(m[3], -1) {
				key := strings.ToLower(attr[1])
				if _, ok := attrs[key]; !ok {
					attrs[key] = strings.Trim(attr[2], `"'`)
				}
			}
			if strings.ToLower(attrs["type"]) != "checkbox" {
				return ""
			}
			if _, ticked := attrs["checked"]; ticked {
				return doneBox
			}
			return openBox
		}
		if blockNames[name] {
			return "\n"
		}
		return ""
	})
	source = strings.NewReplacer("☐", openBox, "☑", doneBox, "☒", doneBox).Replace(html.UnescapeString(source))
	lines := []string{}
	for _, line := range splitLines(source) {
		marks := boxMark.FindAllString(line, -1)
		parts := boxMark.Split(line, -1)
		if len(marks) == 0 {
			if line = strings.TrimSpace(line); writtenBox.MatchString(line) {
				line = "- " + line
			}
			if line != "" {
				lines = append(lines, line)
			}
			continue
		}
		texts := parts[:len(parts)-1]
		if len(marks) == 1 {
			texts = []string{parts[0] + " " + parts[1]}
		} else if strings.TrimSpace(parts[len(parts)-1]) != "" {
			texts = parts[1:]
		}
		for i, mark := range marks {
			text := strings.Join(strings.Fields(texts[i]), " ")
			if text == "" {
				text = "(checkbox without text)"
			}
			if mark == openBox {
				lines = append(lines, "- [ ] "+text)
			} else {
				lines = append(lines, "- [x] "+text)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func (c *call) checkEpicAcceptance() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az boards work-item show --id", n, c.orgArg(), "| System.Description | scan for unticked checkboxes")
	}
	item, err := c.workItem(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: check-epic-acceptance: could not fetch work item #%s -- not closing", n)
	}
	fields, ok := item["fields"].(map[string]any)
	description, isText := fields["System.Description"].(string)
	if !ok || !isText && truthy(fields["System.Description"]) {
		return c.fail(1, "pipeline-vcs: check-epic-acceptance: could not read the description of work item #%s -- not closing", n)
	}
	if utf8.RuneCountInString(description) > scanCap {
		c.println(fmt.Sprintf("(description exceeds %d characters; not scanned — review manually)", scanCap))
		return c.fail(1, "pipeline-vcs: check-epic-acceptance: the description of work item #%s is longer than %d characters -- not scanned, not closing", n, scanCap)
	}
	open := untickedBox.FindAllStringSubmatch(checklistText(description), -1)
	for _, m := range open {
		c.println(strings.TrimSpace(m[1]))
	}
	if len(open) > 0 {
		return 1
	}
	return 0
}

var specBox = regexp.MustCompile(`^\s*-\s*\[[ xX]\]\s*\S`)

// criteriaHeading reports whether a line is the heading of the acceptance
// criteria.
func criteriaHeading(line string) bool {
	line = strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(line, "#"):
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
	case strings.HasPrefix(line, "**") && strings.HasSuffix(line, "**") && len(line) > 4:
		line = strings.TrimSpace(line[2 : len(line)-2])
	default:
		return false
	}
	return strings.ToLower(strings.TrimSpace(strings.TrimRight(line, ":"))) == "acceptance criteria"
}

func (c *call) hasSpec() int {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: has-spec: missing issue number")
	}
	if c.dry {
		return c.dryRun("has-spec: view-issue " + n + " | scan for an 'acceptance criteria' heading with a checklist item, or a spec:ready label")
	}
	view := c.child("view-issue", n)
	code := view.viewIssue()
	c.notes = append(c.notes, view.notes...)
	if code != 0 {
		return c.fail(1, "pipeline-vcs: has-spec: could not fetch issue #%s", printable(n))
	}
	issue, err := decode(view.out.Bytes())
	if err != nil {
		return c.fail(1, "pipeline-vcs: has-spec: could not fetch issue #%s", n)
	}
	labels, _ := field(issue, "labels").([]any)
	for _, label := range labels {
		if str(field(label, "name")) == "spec:ready" {
			return 0
		}
	}
	lines := splitLines(str(field(issue, "body")))
	at := slices.IndexFunc(lines, criteriaHeading)
	if at < 0 {
		return 1
	}
	for _, line := range lines[at+1:] {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			break
		}
		if specBox.MatchString(line) {
			return 0
		}
	}
	return 1
}

var batchedInto = regexp.MustCompile(`(?m)^[ \t]*Batched into:[ \t]*#(\d+)`)

func (c *call) batchMembers() int {
	lead := c.arg(0)
	if !numeric(lead) {
		return c.fail(2, "pipeline-vcs: batch-members: usage: batch-members <lead>")
	}
	if c.dry {
		return c.dryRun("list-issues, then the open issues with a line 'Batched into: #" + lead + "'")
	}
	rows, err := c.openIssues()
	if err != nil {
		return c.fail(3, "pipeline-vcs: batch-members: could not read the issue list")
	}
	found := []int64{}
	for _, row := range rows {
		n, ok := integer(row.vals["number"])
		labels, _ := row.vals["labels"].([]any)
		epic := slices.ContainsFunc(labels, func(label any) bool {
			return strings.HasPrefix(str(label.(*ordered).vals["name"]), "epic:")
		})
		if ok && epic && mentions(batchedInto, str(row.vals["body"]), lead) {
			found = append(found, n)
		}
	}
	slices.Sort(found)
	for _, n := range slices.Compact(found) {
		c.println(strconv.FormatInt(n, 10))
	}
	return 0
}

// ── Pull requests: reads ─────────────────────────────────────────────────────

// labelledPR reads a pull request with its work items, and its labels from the
// labels API: a pull request itself never carries them.
func (c *call) labelledPR(id string) (map[string]any, bool) {
	base, ok := c.repoBase(c.needsRepo())
	if !ok {
		return nil, false
	}
	pr, err := c.pullRequest(id)
	if err != nil {
		return nil, false
	}
	path, err := c.ownPath(pr)
	if err != nil {
		return nil, false
	}
	answer, err := c.get(path + "?includeWorkItemRefs=true&" + stable)
	if err != nil {
		return nil, false
	}
	if pr, ok = answer.(map[string]any); !ok {
		c.unreadable("pull request")
		return nil, false
	}
	names, ok := c.labelNames(base, id)
	if !ok {
		return nil, false
	}
	labels := []any{}
	for _, name := range names {
		labels = append(labels, map[string]any{"name": name})
	}
	pr["labels"] = labels
	return pr, true
}

// labelNames reads the names of a pull request's labels.
func (c *call) labelNames(base, id string) ([]string, bool) {
	rows, err := c.values(base + "/pullRequests/" + id + "/labels?" + threadsAPI)
	if err != nil {
		return nil, false
	}
	out := []string{}
	for _, row := range rows {
		name, ok := field(row, "name").(string)
		if !ok {
			c.unreadable("label list")
			return nil, false
		}
		out = append(out, name)
	}
	return out, true
}

func (c *call) viewPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		c.dryRun("az repos pr show --id", n, c.orgArg(), "--output json")
		return c.dryRun("az rest --method get --url <git base>/pullRequests/" + n + "/labels?" + threadsAPI)
	}
	pr, ok := c.labelledPR(n)
	if !ok {
		return 1
	}
	c.println(pyJSON(pr))
	return 0
}

var prStates = map[string]string{"active": "open", "abandoned": "closed", "completed": "merged"}

func (c *call) prState() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(), "--output json  # .status, labels API")
	}
	labels := []string{}
	if c.arg(1) == "--labels" {
		base, ok := c.repoBase(c.needsRepo())
		if !ok {
			return 1
		}
		if labels, ok = c.labelNames(base, n); !ok {
			return 1
		}
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return 1
	}
	state, ok := prStates[str(pr["status"])]
	if !ok {
		return c.fail(1, "pipeline-vcs: pr-state: PR #%s has no readable state", n)
	}
	c.println(strings.Join(append([]string{state}, labels...), "\n"))
	return 0
}

// prValue prints one value of a pull request, or fails with nothing printed.
func (c *call) prValue(comment, missing string, pick func(map[string]any) string) int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(), "--output json  # "+comment)
	}
	value := ""
	if pr, err := c.pullRequest(n); err == nil {
		value = pick(pr)
	}
	if value == "" {
		return c.fail(1, "pipeline-vcs: %s: could not resolve the %s", c.verb, fmt.Sprintf(missing, n))
	}
	c.println(value)
	return 0
}

func (c *call) prHead() int {
	return c.prValue(".lastMergeSourceCommit.commitId", "head SHA for PR #%s", headSHA)
}

func headSHA(pr map[string]any) string {
	return strings.ToLower(str(field(pr, "lastMergeSourceCommit", "commitId")))
}

func (c *call) prHeadRef() int {
	return c.prValue(".sourceRefName", "head branch of PR #%s", func(pr map[string]any) string { return branch(pr["sourceRefName"]) })
}

func (c *call) prMergeCommit() int {
	return c.prValue(".lastMergeCommit.commitId", "merge commit of PR #%s", func(pr map[string]any) string {
		if str(pr["status"]) != "completed" {
			return ""
		}
		return strings.ToLower(str(field(pr, "lastMergeCommit", "commitId")))
	})
}

func (c *call) prIsDraft() int {
	n := c.arg(0)
	if !numeric(n) {
		return c.fail(2, "pipeline-vcs: pr-is-draft: PR id must be numeric (got '%s') -- unverified", printable(n))
	}
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(), "--output json")
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return c.fail(2, "pipeline-vcs: pr-is-draft: could not fetch PR #%s -- unverified", n)
	}
	draft, ok := pr["isDraft"].(bool)
	if !ok {
		return c.fail(2, "pipeline-vcs: pr-is-draft: PR #%s response has no boolean 'isDraft' -- unverified", n)
	}
	if draft {
		c.println("draft")
		return 0
	}
	c.println("ready")
	return 1
}

func (c *call) prMergeable() int {
	n, ok := c.id()
	if !ok {
		return 2
	}
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(), "--query mergeStatus --output tsv")
	}
	status := ""
	if pr, err := c.pullRequest(n); err == nil {
		status = str(pr["mergeStatus"])
	}
	switch status {
	case "succeeded":
		c.println("MERGEABLE")
		return 0
	case "conflicts":
		c.println("CONFLICTING")
		return 1
	}
	c.println("UNKNOWN")
	return c.fail(2, "pipeline-vcs: pr-mergeable: azure mergeStatus '%s' not conclusive — reporting UNKNOWN", printable(status))
}

func (c *call) prChecks() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(), "--query {status:status,mergeStatus:mergeStatus} --output json")
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return 1
	}
	c.println(azJSON(map[string]any{"status": pr["status"], "mergeStatus": pr["mergeStatus"]}))
	return 0
}

func (c *call) listPRs() int {
	if c.dry {
		return c.dryRun("az repos pr list --status active --top 1000 --skip <n>", c.repoArgs(), "--output json")
	}
	prs, _, ok := c.prPages("active", false)
	if !ok {
		return 1
	}
	out := make([]any, 0, len(prs))
	for _, pr := range prs {
		m, ok := pr.(map[string]any)
		if !ok {
			c.unreadable("PR list")
			return 1
		}
		row := sortedRecord(m)
		row.set("number", m["pullRequestId"])
		row.set("headRefName", branch(m["sourceRefName"]))
		row.set("baseRefName", branch(m["targetRefName"]))
		row.set("isDraft", truthy(m["isDraft"]))
		row.set("isCrossRepository", truthy(m["forkSource"]))
		out = append(out, row)
	}
	c.println(pyJSON(out))
	return 0
}

func (c *call) diffPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	source, target := "", ""
	if pr, err := c.pullRequest(n); err == nil {
		source, target = branch(pr["sourceRefName"]), branch(pr["targetRefName"])
	}
	if source == "" {
		return c.fail(1, "pipeline-vcs: could not resolve PR #%s source branch", n)
	}
	// Never guess the base: a PR into another branch would show the wrong change.
	if target == "" {
		return c.fail(1, "pipeline-vcs: could not resolve PR #%s target branch", n)
	}
	stat := c.arg(1) == "--stat"
	between := "origin/" + target + "...origin/" + source
	if c.dry {
		if stat {
			return c.dryRun("git fetch origin", target, source, "&& git diff --numstat", between, "| git-diff-stat-style summary")
		}
		return c.dryRun("git fetch origin", target, source, "&& git diff", between)
	}
	// A failed fetch leaves an earlier one's refs: diffing them shows a stale
	// head. Full names, so a branch that starts with "-" is no option.
	if _, _, code := c.git("fetch", "-q", "origin", "refs/heads/"+target, "refs/heads/"+source); code != 0 {
		return c.fail(1, "pipeline-vcs: diff-pr: git fetch origin %s %s failed", target, source)
	}
	if !stat {
		out, message, code := c.git("diff", between)
		c.out.Write(out)
		if message = strings.TrimSpace(message); message != "" {
			c.say("%s", message)
		}
		return code
	}
	out, _, code := c.git("diff", "--numstat", "-z", between)
	lines, added, deleted, ok := statLines(string(out))
	if code != 0 || !ok {
		return c.fail(1, "pipeline-vcs: diff-pr: git diff --numstat %s failed", between)
	}
	noun := "files"
	if len(lines) == 1 {
		noun = "file"
	}
	lines = append(lines, fmt.Sprintf(" %d %s changed, %d insertions(+), %d deletions(-)", len(lines), noun, added, deleted))
	c.println(strings.Join(lines, "\n"))
	return 0
}

// statLines reads `git diff --numstat -z`: "<a>\t<d>\t<path>\0", and for a rename
// "<a>\t<d>\t\0<old>\0<new>\0". A binary file counts 0.
func statLines(raw string) (lines []string, added, deleted int, ok bool) {
	count := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n
	}
	parts := strings.Split(raw, "\x00")
	for i := 0; i < len(parts) && parts[i] != ""; i++ {
		cells := strings.SplitN(parts[i], "\t", 3)
		if len(cells) != 3 {
			return nil, 0, 0, false
		}
		path := cells[2]
		if path == "" {
			if i += 2; i >= len(parts) {
				return nil, 0, 0, false
			}
			path = parts[i]
		}
		a, d := count(cells[0]), count(cells[1])
		added, deleted = added+a, deleted+d
		lines = append(lines, fmt.Sprintf(" %s | +%d -%d", path, a, d))
	}
	return lines, added, deleted, true
}

// checkoutPR detaches at the fetched head: the branch itself may be checked out
// in another worktree.
func (c *call) checkoutPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	source := ""
	if pr, err := c.pullRequest(n); err == nil {
		source = branch(pr["sourceRefName"])
	}
	if source == "" {
		return c.fail(1, "pipeline-vcs: could not resolve PR #%s source branch", n)
	}
	if c.dry {
		c.dryRun("git fetch origin refs/heads/" + source)
		return c.dryRun("git checkout --detach FETCH_HEAD")
	}
	for i, args := range [][]string{{"fetch", "origin", "refs/heads/" + source}, {"checkout", "--detach", "FETCH_HEAD"}} {
		out, message, code := c.git(args...)
		c.out.Write(out)
		if message = strings.TrimSpace(message); message != "" {
			c.say("%s", message)
		}
		if code != 0 {
			if i == 0 {
				return c.fail(1, "pipeline-vcs: checkout-pr: git fetch origin %s failed", source)
			}
			return code
		}
	}
	return 0
}

// conflictFiles tries the merge in a throwaway detached worktree outside the
// checkout and prints the conflicting paths.
func (c *call) conflictFiles() int {
	n := c.arg(0)
	if n == "" {
		return c.fail(1, "pipeline-vcs: conflict-files: missing PR number")
	}
	if !numeric(n) {
		return c.fail(1, "pipeline-vcs: conflict-files: PR number must be an integer, got '%s'", printable(n))
	}
	base := c.baseOrDefault()
	source := ""
	if pr, err := c.pullRequest(n); err == nil {
		source = branch(pr["sourceRefName"])
	}
	if source == "" {
		return c.fail(2, "pipeline-vcs: conflict-files: could not resolve PR #%s source branch", n)
	}
	head := "refs/heads/" + source
	if c.dry {
		return c.dryRun("conflict-files: git fetch origin " + head + " " + base +
			"; attempt a throwaway merge in a detached temp worktree; print conflicting paths")
	}
	baseRef := base
	if !strings.HasPrefix(baseRef, "refs/") {
		baseRef = "refs/heads/" + baseRef
	}
	if _, _, code := c.git("fetch", "-q", "origin", baseRef); code != 0 {
		return c.fail(2, "pipeline-vcs: conflict-files: git fetch origin %s failed", base)
	}
	if _, _, code := c.git("rev-parse", "-q", "--verify", "origin/"+base); code != 0 {
		return c.fail(2, "pipeline-vcs: conflict-files: origin/%s does not resolve after fetch", base)
	}
	if _, _, code := c.git("fetch", "-q", "origin", head); code != 0 {
		return c.fail(2, "pipeline-vcs: conflict-files: git fetch origin %s failed", head)
	}
	commit, _, code := c.git("rev-parse", "-q", "--verify", "FETCH_HEAD")
	at := strings.TrimSpace(string(commit))
	if code != 0 || at == "" {
		return c.fail(2, "pipeline-vcs: conflict-files: could not resolve PR #%s head", n)
	}
	parent := c.environ("TMPDIR")
	tree, err := os.MkdirTemp(parent, "talos-conflict-files.")
	if err != nil {
		return c.fail(2, "pipeline-vcs: conflict-files: mktemp failed")
	}
	lock := filepath.Join(c.commonDir(), "talos-worktree")
	added := 0
	c.locked(lock, func() { _, _, added = c.git("worktree", "add", "-q", "--detach", tree, at) })
	result, paths := 2, ""
	if added != 0 {
		c.say("pipeline-vcs: conflict-files: could not create temp worktree for PR #%s head", n)
	} else {
		_, _, merge := c.gitIn(tree, "-c", "user.email=talos@local", "-c", "user.name=talos-conflict-files",
			"merge", "--no-commit", "--no-ff", "origin/"+base)
		switch merge {
		case 0:
			result = 0
		case 1:
			out, _, _ := c.gitIn(tree, "diff", "--name-only", "--diff-filter=U")
			result, paths = 0, strings.TrimRight(string(out), "\n")
		default:
			c.say("pipeline-vcs: conflict-files: merge attempt exited %d", merge)
		}
	}
	c.locked(lock, func() { c.git("worktree", "remove", "--force", tree) })
	_ = os.RemoveAll(tree)
	if paths != "" {
		c.println(paths)
	}
	return result
}

// locked runs a step under the lock that the shell scripts take for the same
// resource: a directory holding the owner's "<pid>:<token>". After ten seconds
// the step runs without it, as there.
func (c *call) locked(resource string, step func()) {
	dir := resource + ".lock.d"
	token := fmt.Sprintf("%d:%d-1", os.Getpid(), rand.Uint64())
	owned := false
	for tries := 0; tries < 50; tries++ {
		err := os.Mkdir(dir, 0o777)
		if err == nil {
			owned = os.WriteFile(filepath.Join(dir, "pid"), []byte(token+"\n"), 0o666) == nil
			break
		}
		if !errors.Is(err, fs.ErrExist) || !c.sleep(200*time.Millisecond) {
			break
		}
	}
	if !owned {
		c.say("pipeline-lock: no lock on '%s' -- proceeding without it", resource)
	}
	step()
	if !owned {
		return
	}
	if held, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil && strings.TrimSpace(string(held)) == token {
		_ = os.RemoveAll(dir)
	}
}

// prFiles returns every path a pull request changes, from its last iteration
// against the common commit. It is never a short list.
func (c *call) prFiles(n string) ([]string, bool) {
	base, ok := c.repoBase(c.needsRepo())
	if !ok {
		return nil, false
	}
	path := base + "/pullRequests/" + n + "/iterations"
	rows, err := c.values(path + "?" + stable)
	if err != nil {
		return nil, false
	}
	last := int64(0)
	for _, row := range rows {
		id, ok := integer(field(row, "id"))
		if !ok {
			c.unreadable("iteration list")
			return nil, false
		}
		last = max(last, id)
	}
	if last == 0 {
		c.unreadable("iteration list")
		return nil, false
	}
	out := []string{}
	for skip := int64(0); ; {
		answer, err := c.get(fmt.Sprintf("%s/%d/changes?$top=2000&$skip=%d&%s", path, last, skip, stable))
		if err != nil {
			return nil, false
		}
		changes, ok := field(answer, "changeEntries").([]any)
		if !ok {
			c.unreadable("change list")
			return nil, false
		}
		for _, change := range changes {
			item, ok := field(change, "item").(map[string]any)
			if !ok {
				c.unreadable("change list")
				return nil, false
			}
			if truthy(item["isFolder"]) {
				continue
			}
			// A delete has its name in originalPath only; a rename has both.
			now, before := str(item["path"]), str(field(change, "originalPath"))
			if now == "" && before == "" {
				c.unreadable("change list")
				return nil, false
			}
			if now != "" {
				out = append(out, strings.TrimPrefix(now, "/"))
			}
			if before != "" && before != now {
				out = append(out, strings.TrimPrefix(before, "/"))
			}
		}
		next, _ := integer(field(answer, "nextSkip"))
		if next <= skip {
			return out, true
		}
		skip = next
	}
}

func (c *call) prFilesVerb() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az rest GET .../pullRequests/" + n + "/iterations, then .../iterations/<last>/changes (every page)")
	}
	paths, ok := c.prFiles(n)
	if !ok {
		return c.fail(1, "pipeline-vcs: pr-files: could not fetch the changed files of PR #%s", n)
	}
	for _, path := range paths {
		c.println(path)
	}
	return 0
}

// ── Pull requests: links between them and work items ─────────────────────────

func normalPR(pr any) *ordered {
	state, ok := map[string]string{"active": "OPEN", "completed": "MERGED"}[str(field(pr, "status"))]
	if !ok {
		state = "CLOSED"
	}
	return record("number", field(pr, "pullRequestId"), "state", state, "title", str(field(pr, "title")),
		"headRefName", branch(field(pr, "sourceRefName")))
}

// named reports whether a configured name is the id or the name of an object.
func named(want string, object any) bool {
	return want != "" && (fold(want) == fold(str(field(object, "id"))) || fold(want) == fold(str(field(object, "name"))))
}

// findPR prefers the work item's own links. A link can lead to another
// repository or project, so a linked pull request counts only when it is this
// repository's.
func (c *call) findPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	state := c.arg(1)
	if state == "" {
		state = "open"
	}
	status, wanted := "active", ""
	switch state {
	case "open":
		wanted = "OPEN"
	case "merged":
		status, wanted = "completed", "MERGED"
	case "closed":
		status, wanted = "abandoned", "CLOSED"
	case "all":
		status = "all"
	}
	if c.dry {
		return c.dryRun("az boards work-item show --id", n, "--expand relations", c.orgArg(),
			"| az repos pr show --id <linked>; else az repos pr list --status", status, c.repoArgs(), "| filter issue-"+n)
	}
	item, err := c.workItem(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: find-pr: could not read work item #%s relations", n)
	}
	found := false
	for _, id := range linkedPRs(item) {
		pr, err := c.pullRequest(id)
		if err != nil {
			c.tolerated()
			continue
		}
		if !named(c.shared.repo, pr["repository"]) ||
			c.a.opts.Project != "" && !named(c.a.opts.Project, field(pr["repository"], "project")) {
			continue
		}
		if row := normalPR(pr); wanted == "" || row.vals["state"] == wanted {
			c.println(pyJSON(row))
			found = true
		}
	}
	if found {
		return 0
	}
	prs, _, ok := c.prPages(status, false)
	if !ok {
		return c.fail(1, "pipeline-vcs: find-pr: az repos pr list failed")
	}
	pattern := numberRef
	if state == "merged" {
		pattern = closingRef
	}
	for _, pr := range prs {
		text := str(field(pr, "title")) + " " + str(field(pr, "description"))
		if row := normalPR(pr); mentions(issueBranch, str(row.vals["headRefName"]), n) || mentions(pattern, text, n) {
			c.println(pyJSON(row))
		}
	}
	return 0
}

// siblings returns the other active pull requests of a work item: linked to it,
// or on one of its branches.
func (c *call) siblings(self, n string) (list []string, capped, ok bool) {
	item, err := c.workItem(n)
	if err != nil {
		return nil, false, false
	}
	found := map[int64]bool{}
	for _, id := range linkedPRs(item) {
		if id == self {
			continue
		}
		pr, err := c.pullRequest(id)
		if err != nil {
			return nil, false, false
		}
		number, ok := integer(pr["pullRequestId"])
		if !ok {
			c.unreadable("pull request")
			return nil, false, false
		}
		if str(pr["status"]) == "active" {
			found[number] = true
		}
	}
	active, capped, ok := c.prPages("active", true)
	if !ok {
		return nil, false, false
	}
	for _, pr := range active {
		number, ok := integer(field(pr, "pullRequestId"))
		if !ok {
			c.unreadable("PR list")
			return nil, false, false
		}
		if mentions(issueBranch, cut(str(field(pr, "sourceRefName")), scanCap), n) {
			found[number] = true
		}
	}
	ids := []int64{}
	for id := range found {
		if strconv.FormatInt(id, 10) != self {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		list = append(list, strconv.FormatInt(id, 10))
	}
	return list, capped, true
}

// checkClosingKeyword is link-based here: a completed pull request closes the
// work items it links to. A failed read does not block, but says so.
func (c *call) checkClosingKeyword() int {
	pr, issue := c.arg(0), c.arg(1)
	if !c.requireID(pr) || !c.requireID(issue) {
		return 1
	}
	if c.dry {
		return c.dryRun("check-closing-keyword "+pr+" "+issue+": az repos pr work-item list, then work item "+issue+
			"'s linked PRs and az repos pr list --status active", c.repoArgs())
	}
	unverified := func(reason string) int {
		c.println("talos:closing-keyword-unverified pr=" + pr + " issue=" + issue + " reason=" + reason)
		return 0
	}
	linked, err := c.linkedWorkItems(pr)
	if err != nil {
		c.say("pipeline-vcs: check-closing-keyword: could not read the work items linked to PR #%s — skipping check", pr)
		return unverified("pr-fetch-failed")
	}
	if !slices.Contains(linked, issue) {
		return 0
	}
	siblings, capped, ok := c.siblings(pr, issue)
	if !ok {
		c.say("pipeline-vcs: check-closing-keyword: could not fetch the active PRs for work item #%s — skipping sibling check", issue)
		return unverified("sibling-fetch-failed")
	}
	if len(siblings) == 0 {
		if !capped {
			return 0
		}
		c.say("pipeline-vcs: check-closing-keyword: the open-PR list hit its cap, so a sibling of #%s may be missing -- check the open PRs by hand before merging", issue)
		return unverified("siblings-capped")
	}
	return c.fail(1, "pipeline-vcs: check-closing-keyword: PR #%s is linked to work item #%s, so completing it closes the item, but open sibling PR(s) still reference the same issue: #%s — merge the siblings first, or unlink work item #%s from this PR",
		pr, issue, strings.Join(siblings, " #"), issue)
}

func (c *call) prClosesIssue() int {
	pr, issue := c.arg(0), c.arg(1)
	if !numeric(pr) || !numeric(issue) {
		return c.fail(2, "pipeline-vcs: pr-closes-issue: PR and work item ids must be numeric (got '%s' '%s') -- unverified", printable(pr), printable(issue))
	}
	if c.dry {
		return c.dryRun("pr-closes-issue " + pr + " " + issue + ": az repos pr work-item list --id " + pr)
	}
	linked, err := c.linkedWorkItems(pr)
	if err != nil {
		return c.fail(2, "pipeline-vcs: pr-closes-issue: could not read PR #%s -- unverified", pr)
	}
	if slices.Contains(linked, issue) {
		c.println("closes")
	} else {
		c.println("part-of")
	}
	return 0
}

// ── Pull requests: content gates ─────────────────────────────────────────────

var bodySections = []struct {
	name  string
	label *regexp.Regexp
}{
	{"positive-control list", regexp.MustCompile(`(?i)^positive controls[*_ \t]*(?::(.*))?$`)},
	{"AC to test map", regexp.MustCompile(`(?i)^ac[ -]to[ -]test map[*_ \t]*(?::(.*))?$`)},
}

func sectionLabel(line string) (name, rest string) {
	line = strings.TrimLeft(line, " \t#*->")
	for _, section := range bodySections {
		if m := section.label.FindStringSubmatch(line); m != nil {
			return section.name, m[1]
		}
	}
	return "", ""
}

func hasText(s string) bool { return strings.Trim(s, " \t*>#-") != "" }

func (c *call) checkPRBody() int {
	n := c.arg(0)
	if c.dry {
		return c.dryRun("az repos pr show --id", n, c.orgArg(),
			"--output json | .description | check for the positive-control list and the AC to test map")
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return c.fail(1, "pipeline-vcs: check-pr-body: could not fetch the description of PR #%s -- failing closed", n)
	}
	lines := splitLines(str(pr["description"]))
	code := 0
	for _, section := range bodySections {
		found := false
		for i, line := range lines {
			name, rest := sectionLabel(line)
			if name != section.name {
				continue
			}
			if found = hasText(rest); found {
				break
			}
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) != "" {
					label, _ := sectionLabel(next)
					found = label == "" && hasText(next)
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			code = c.fail(1, "check-pr-body: missing %s", section.name)
		}
	}
	return code
}

const forbiddenDefaults = `.env
.env.*
*.pem
*.key
*.p12
*.pfx
*.secrets
secrets.*
*id_rsa*
*id_ecdsa*
*id_ed25519*
*id_dsa*
*.ppk
*.jks
*.keystore
*.pkcs12
*.kdbx
*.ovpn
.netrc
_netrc
.npmrc
.pypirc
.git-credentials
credentials.json
*-credentials.json
*_credentials.json
.aws/credentials
*/.aws/credentials
.docker/config.json
*/.docker/config.json`

var bracketClass = regexp.MustCompile(`\[[^\]]*\]`)

// globMatch is a shell pattern over a whole text: "*" and "?" match any
// character, "/" too.
func globMatch(pattern, text string) bool {
	var out strings.Builder
	out.WriteString(`(?s)\A(?:`)
	runes := []rune(pattern)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '*':
			out.WriteString(".*")
		case '?':
			out.WriteString(".")
		case '[':
			end := i + 1
			if end < len(runes) && runes[end] == '!' {
				end++
			}
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end >= len(runes) {
				out.WriteString(`\[`)
				continue
			}
			out.WriteString(classPattern(runes[i+1 : end]))
			i = end
		default:
			out.WriteString(regexp.QuoteMeta(string(runes[i])))
		}
	}
	out.WriteString(`)\z`)
	compiled, err := regexp.Compile(out.String())
	return err == nil && compiled.MatchString(text)
}

// classPattern translates the inside of a bracket expression.
func classPattern(class []rune) string {
	negated := class[0] == '!'
	if negated {
		class = class[1:]
	}
	var parts strings.Builder
	for i := 0; i < len(class); i++ {
		low, high := class[i], class[i]
		if i+2 < len(class) && class[i+1] == '-' {
			high = class[i+2]
			i += 2
		}
		if low <= high {
			fmt.Fprintf(&parts, `\x{%x}-\x{%x}`, low, high)
		}
	}
	switch {
	case parts.Len() == 0 && negated:
		return "."
	case parts.Len() == 0:
		return `[^\x{0}-\x{10ffff}]`
	case negated:
		return "[^" + parts.String() + "]"
	}
	return "[" + parts.String() + "]"
}

// matchesAny matches a path, or its last part, without case.
func matchesAny(path string, globs []string) bool {
	path = strings.ToLower(path)
	base := path[strings.LastIndex(path, "/")+1:]
	return slices.ContainsFunc(globs, func(glob string) bool {
		glob = strings.ToLower(glob)
		return globMatch(glob, base) || globMatch(glob, path)
	})
}

func trimmedLines(text string) []string {
	out := []string{}
	for _, line := range splitLines(text) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// refusedAllow returns an error line for every allow entry that would exempt a
// name the deny patterns guard. Only an entry equal to a literal deny pattern is
// a deliberate exception.
func refusedAllow(patterns, allow []string) []string {
	type canary struct{ path, literal string }
	canaries := []canary{}
	add := func(name, literal string) {
		for _, dir := range []string{"", "sub/dir/", "config/"} {
			canaries = append(canaries, canary{dir + name, literal})
		}
	}
	for _, pattern := range patterns {
		if !strings.ContainsAny(pattern, "*?[]") {
			add(pattern, pattern)
			continue
		}
		name := bracketClass.ReplaceAllString(pattern, "x")
		add(strings.NewReplacer("*", "x", "?", "x").Replace(name), "")
	}
	if len(canaries) == 0 {
		add("x.env", "")
		add("x.pem", "")
	}
	errs := []string{}
	for _, entry := range allow {
		for _, known := range canaries {
			if (known.literal == "" || entry != known.literal) && matchesAny(known.path, []string{entry}) {
				errs = append(errs, fmt.Sprintf("pipeline-vcs: ERROR: merge.forbidden_files_allow entry '%s' would exempt '%s' — rejected", entry, known.path))
				break
			}
		}
	}
	return errs
}

func (c *call) checkPRFiles() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("pr-files " + n + " | match against forbidden patterns")
	}
	paths, ok := c.prFiles(n)
	if !ok {
		return c.fail(1, "pipeline-vcs: check-pr-files: could not fetch the changed files of PR #%s -- failing closed, do not merge", n)
	}
	extra := c.a.cfg("merge.forbidden_files")
	patterns, active := trimmedLines(forbiddenDefaults+"\n"+extra), "in-force"
	if extra != "" && c.a.cfg("merge.forbidden_files_replace") == "true" {
		c.say("pipeline-vcs: WARNING: merge.forbidden_files_replace=true — built-in secret-protection defaults are SUPPRESSED; only configured patterns are active")
		patterns, active = trimmedLines(extra), "replaced"
	}
	c.println(fmt.Sprintf("talos:forbidden-files-active patterns=%d defaults=%s", len(patterns), active))
	if active == "replaced" {
		c.println(fmt.Sprintf("talos:forbidden-files-defaults-replaced patterns=%d", len(patterns)))
	}
	allow := trimmedLines(c.a.cfg("merge.forbidden_files_allow"))
	if errs := refusedAllow(patterns, allow); len(errs) > 0 {
		c.notes = append(c.notes, errs...)
		return 1
	}
	bad := []string{}
	for _, path := range strings.Split(strings.Join(paths, "\n"), "\n") {
		forbidden := slices.ContainsFunc(strings.Split(path, "\r"), func(line string) bool {
			line = strings.TrimSpace(line)
			return line != "" && !matchesAny(line, allow) && matchesAny(line, patterns)
		})
		if forbidden {
			bad = append(bad, "  "+strings.TrimSpace(path))
		}
	}
	if len(bad) > 0 {
		c.println("FORBIDDEN FILES in PR — human review required before merge:\n" + strings.Join(bad, "\n"))
		return 1
	}
	c.println(fmt.Sprintf("no forbidden files [%d patterns: defaults=%s]", len(patterns), active))
	return 0
}

// ── Pull requests: checks ────────────────────────────────────────────────────

const buildPolicy = "0609b952-1397-4640-95ec-e00a01b2c241"

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// evaluations are the policy evaluations of a pull request.
type evaluations struct {
	project  string
	source   string // the head they are for, "" when it is not known
	complete bool   // the answer's own count is the number of its records
	records  []map[string]any
}

// policies reads the evaluations of a pull request. With all, a policy that
// does not apply has its record too, and a page that may be truncated is a
// failed read.
func (c *call) policies(n string, all bool) (*evaluations, bool) {
	pr, err := c.pullRequest(n)
	if err != nil {
		c.say("pipeline-vcs: %s: could not read PR #%s", c.verb, n)
		return nil, false
	}
	out := &evaluations{project: str(field(pr, "repository", "project", "id")), source: str(field(pr, "lastMergeSourceCommit", "commitId"))}
	if !guidPattern.MatchString(out.project) || out.source != "" && !shaPattern.MatchString(strings.ToLower(out.source)) {
		c.say("pipeline-vcs: %s: could not read the project id of PR #%s", c.verb, n)
		return nil, false
	}
	path := "/" + out.project + "/_apis/policy/evaluations?artifactId=" +
		quote("vstfs:///CodeReview/CodeReviewId/"+out.project+"/"+n, "")
	if all {
		path += "&includeNotApplicable=true&$top=1000"
	}
	answer, err := c.get(path + "&" + threadsAPI)
	if err != nil {
		c.say("pipeline-vcs: %s: could not list the policies of PR #%s", c.verb, n)
		return nil, false
	}
	rows, ok := field(answer, "value").([]any)
	for _, row := range rows {
		record, isRecord := row.(map[string]any)
		ok = ok && isRecord
		out.records = append(out.records, record)
	}
	if !ok || all && len(rows) >= 1000 {
		c.say("pipeline-vcs: %s: could not parse the policies of PR #%s (not a list of evaluations, or a full page of 1000 that may be truncated)", c.verb, n)
		return nil, false
	}
	count, counted := integer(field(answer, "count"))
	out.complete = counted && count == int64(len(rows))
	return out, true
}

// requeue asks for a policy evaluation to run again.
func (c *call) requeue(project, id string) *apiError {
	_, err := c.do(request{method: http.MethodPatch, path: "/" + project + "/_apis/policy/evaluations/" + id + "?" + threadsAPI})
	return err
}

func (c *call) rerunCI() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az repos pr policy queue --id", n, "--evaluation-id <each failed build policy of PR #"+n+">", c.orgArg())
	}
	found, ok := c.policies(n, false)
	if !ok {
		return 1
	}
	builds, failed := 0, []string{}
	for _, row := range found.records {
		if str(field(row, "configuration", "type", "id")) != buildPolicy {
			continue
		}
		builds++
		if status := str(row["status"]); status == "rejected" || status == "broken" {
			id := str(row["evaluationId"])
			if !guidPattern.MatchString(id) {
				return c.fail(1, "pipeline-vcs: rerun-ci: could not parse the policies of PR #%s", n)
			}
			failed = append(failed, id)
		}
	}
	if builds == 0 {
		return c.fail(2, "pipeline-vcs: rerun-ci: PR #%s has no build-validation policy to re-queue -- not supported, wait for a human", n)
	}
	for _, id := range failed {
		if c.requeue(found.project, id) != nil {
			return c.fail(1, "pipeline-vcs: rerun-ci: re-queue of policy evaluation %s failed", id)
		}
	}
	if len(failed) == 0 {
		c.println("rerun-ci: no failed build policies found for PR #" + n)
	} else {
		c.println(fmt.Sprintf("rerun-ci: re-queued %d failed build policy evaluation(s) for PR #%s", len(failed), n))
	}
	return 0
}

// word is a value as a lower-case word, a missing one "none".
func word(v any) string {
	switch t := v.(type) {
	case nil:
		return "none"
	case string:
		return strings.ToLower(t)
	}
	return strings.ToLower(strings.Trim(pyJSON(v), `"`))
}

// stuck reports a queued build evaluation that never started a build.
func stuck(row map[string]any) bool {
	if word(field(row, "configuration", "type", "id")) != buildPolicy || word(row["status"]) != "queued" {
		return false
	}
	build := field(row, "context", "buildId")
	started := build != nil && strings.TrimSpace(word(build)) != ""
	return !started && guidPattern.MatchString(str(row["evaluationId"]))
}

// outdated reports an approval that was given for another head.
func outdated(row map[string]any, source string) bool {
	if word(field(row, "context", "isExpired")) == "true" {
		return true
	}
	seen := field(row, "context", "lastMergeSourceCommitId")
	return seen != nil && word(seen) != strings.ToLower(source)
}

// policyName is the name a policy is required by, "" when it has none.
func policyName(row map[string]any, blockingOnly bool) string {
	name, ok := field(row, "configuration", "settings", "displayName").(string)
	if !ok || name == "" {
		name = str(field(row, "configuration", "type", "displayName"))
	}
	if blockingOnly && strings.TrimSpace(name) == "" {
		name = str(row["evaluationId"])
	}
	return strings.Join(strings.Fields(name), " ")
}

var (
	policyVerdict = map[string]string{"approved": "pass", "notapplicable": "pass", "rejected": "fail", "broken": "fail",
		"queued": "pending", "running": "pending"}
	severity = map[string]int{"pass": 0, "skipping": 1, "pending": 1, "fail": 2}
)

// judgeChecks ends a checks verb: 0 when every required check passed, 1 when
// one failed or none is required, 2 when one is pending or missing.
func (c *call) judgeChecks(required []string, status map[string]string) int {
	if len(required) == 0 {
		return c.fail(1, "pr-checks-required: merge.required_checks is empty -- refusing to vacuously pass (see #195)")
	}
	failed, pending := []string{}, []string{}
	for _, name := range required {
		switch status[name] {
		case "pass":
		case "fail":
			failed = append(failed, name)
		default:
			pending = append(pending, name)
		}
	}
	switch {
	case len(failed) > 0:
		return c.fail(1, "pr-checks-required: failed: %s", strings.Join(failed, ", "))
	case len(pending) > 0:
		return c.fail(2, "pr-checks-required: pending or missing: %s", strings.Join(pending, ", "))
	}
	c.say("pr-checks-required: all required checks passed: %s", strings.Join(required, ", "))
	return 0
}

// waitFlag checks and drops --wait <seconds>: Azure DevOps is read once.
func (c *call) waitFlag() bool {
	kept := []string{}
	for i := 0; i < len(c.args); i++ {
		if c.args[i] != "--wait" {
			kept = append(kept, c.args[i])
			continue
		}
		i++
		value := c.arg(i)
		seconds, err := strconv.Atoi(value)
		if !numeric(value) || len(value) > 4 || err != nil || seconds > 3600 {
			c.say("pipeline-vcs: pr-checks-required: --wait needs <seconds>, digits, at most 3600")
			c.say("Usage: pipeline-vcs.sh pr-checks-required <n> [--wait <seconds>]")
			return false
		}
	}
	c.args = kept
	return true
}

// prChecksRequired judges merge.required_checks against the policy evaluations
// of the head, or every blocking policy when the list is empty. A name without
// an evaluation is missing, never passed.
func (c *call) prChecksRequired() int {
	if !c.waitFlag() {
		return 2
	}
	n, ok := c.id()
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az rest --method get --url <org>/<projectId>/_apis/policy/evaluations?artifactId=vstfs:///CodeReview/CodeReviewId/<projectId>/" + n +
			"&includeNotApplicable=true; evaluate against merge.required_checks, or the PR's blocking policies when it is empty")
	}
	required := trimmedLines(c.a.cfg("merge.required_checks"))
	blocking := c.a.cfg("merge.required_checks") == ""
	found, ok := c.policies(n, true)
	if !ok {
		return 1
	}
	wanted := map[string]bool{}
	for _, name := range required {
		wanted[fold(name)] = true
	}
	failed, code := c.requeueStuck(n, found, wanted, blocking)
	if code != 0 {
		return code
	}
	worst, shown, order := map[string]string{}, map[string]string{}, []string{}
	whole := found.complete
	for _, row := range found.records {
		if blocking && field(row, "configuration", "isBlocking") != true {
			continue
		}
		name := policyName(row, blocking)
		if name == "" {
			whole = false
			continue
		}
		key := fold(name)
		status, known := policyVerdict[word(row["status"])]
		switch {
		case !known || failed[str(row["evaluationId"])]:
			status = "fail"
		case word(row["status"]) == "approved" && outdated(row, found.source):
			status = "pending"
		}
		before, seen := worst[key]
		if !seen {
			shown[key] = name
			order = append(order, key)
		}
		if !seen || severity[status] >= severity[before] {
			worst[key] = status
		}
	}
	status := map[string]string{}
	if blocking {
		if len(order) == 0 {
			return c.fail(2, "pr-checks-required: pending or missing: no blocking policy evaluations on PR #%s", n)
		}
		for _, key := range order {
			required = append(required, shown[key])
			status[shown[key]] = worst[key]
		}
		return c.judgeChecks(required, status)
	}
	absent := []string{}
	for _, name := range required {
		if verdict, ok := worst[fold(name)]; ok {
			status[name] = verdict
		} else {
			absent = append(absent, name)
		}
	}
	code = c.judgeChecks(required, status)
	// A policy has an evaluation from the pull request's creation on, so a
	// whole answer without one proves that the check will never run.
	if code == 2 && whole && shaPattern.MatchString(found.source) && len(absent) > 0 {
		c.say("pr-checks-required: missing: head=%s %s", found.source, strings.Join(absent, ", "))
	}
	return code
}

// requeueStuck asks once per head for a build that never started. A second read
// that finds it still stuck counts it as failed. Nothing is asked where the
// "once" cannot be recorded.
func (c *call) requeueStuck(n string, found *evaluations, wanted map[string]bool, blocking bool) (failed map[string]bool, code int) {
	failed = map[string]bool{}
	if strings.ToLower(c.a.cfg("verify.ci_requeue_stuck")) == "false" {
		return failed, 0
	}
	state := c.stateDir()
	if state == "" {
		return failed, 0
	}
	readOnly := slices.Contains(c.args, "--no-requeue")
	dir := filepath.Join(state, "azure-requeue")
	for _, row := range found.records {
		name := policyName(row, blocking)
		if name == "" || !stuck(row) || blocking && field(row, "configuration", "isBlocking") != true || !blocking && !wanted[fold(name)] {
			continue
		}
		id := str(row["evaluationId"])
		marker := filepath.Join(dir, "pr"+n+"-"+id+"-"+found.source)
		if info, err := os.Stat(marker); err == nil && info.Mode().IsRegular() {
			c.say("pr-checks-required: stuck: %s (queued without a build after one requeue)", name)
			failed[id] = true
			continue
		}
		if readOnly {
			continue
		}
		err := c.requeue(found.project, id)
		if err != nil && !err.ambiguous {
			return nil, c.fail(1, "pipeline-vcs: pr-checks-required: requeue of policy evaluation %s failed", id)
		}
		// An unknown outcome counts as the one requeue: it is not sent again.
		if os.MkdirAll(dir, 0o777) != nil || os.WriteFile(marker, nil, 0o666) != nil {
			return nil, c.fail(1, "pipeline-vcs: pr-checks-required: could not record the requeue of policy evaluation %s", id)
		}
		if err != nil {
			return nil, c.fail(1, "pipeline-vcs: pr-checks-required: requeue of policy evaluation %s got no reliable answer; it is not sent again", id)
		}
		c.say("pr-checks-required: requeued stuck policy evaluation %s (%s)", id, name)
	}
	return failed, 0
}

var refPattern = regexp.MustCompile(`^[0-9A-Za-z._/][0-9A-Za-z._/-]*$`)

// refChecksRequired judges the latest commit statuses of a ref. Status 3 is "not
// judged", never a red result.
func (c *call) refChecksRequired() int {
	fail := func(format string, args ...any) int {
		return c.fail(3, "pipeline-vcs: ref-checks-required: "+format, args...)
	}
	if len(c.args) != 1 {
		return fail("usage: ref-checks-required <sha|branch>")
	}
	ref := c.args[0]
	if !refPattern.MatchString(ref) || strings.Contains(ref, "..") {
		return fail("not a sha or a valid branch name")
	}
	required := trimmedLines(c.a.cfg("merge.required_checks"))
	if len(required) == 0 {
		return fail("merge.required_checks is empty: nothing to judge")
	}
	if c.dry {
		return c.dryRun("az rest GET <git base>/refs?filter=heads/<branch>&api-version=7.1 (a branch only); az rest GET <git base>/commits/<sha>/statuses?latestOnly=true&api-version=7.1; evaluate against merge.required_checks")
	}
	base := c.gitBase()
	if base == "" {
		return fail("needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)")
	}
	sha := ref
	if !shaPattern.MatchString(ref) {
		refs, err := c.values(base + "/refs?filter=heads/" + quote(ref, "") + "&" + stable)
		if err != nil {
			return fail("could not resolve %s", ref)
		}
		sha = ""
		for _, row := range refs {
			if str(field(row, "name")) == "refs/heads/"+ref {
				sha = strings.ToLower(str(field(row, "objectId")))
				break
			}
		}
		if sha == "" {
			return fail("could not resolve %s (no refs/heads/%s)", ref, ref)
		}
		if !shaPattern.MatchString(sha) {
			return fail("could not parse the refs of %s (no sha)", ref)
		}
	}
	rows, err := c.values(base + "/commits/" + sha + "/statuses?latestOnly=true&" + stable)
	if err != nil {
		return fail("could not read the statuses of %s", sha)
	}
	type verdict struct{ state, url string }
	worst := map[string]verdict{}
	states := map[string]string{"succeeded": "pass", "failed": "fail", "error": "fail", "pending": "pending",
		"notset": "pending", "notapplicable": "skipping"}
	for _, row := range rows {
		if _, ok := row.(map[string]any); !ok {
			return fail("could not parse the statuses of %s", sha)
		}
		name, genre := str(field(row, "context", "name")), str(field(row, "context", "genre"))
		if strings.TrimSpace(name) == "" {
			continue
		}
		keys := []string{fold(name)}
		if strings.TrimSpace(genre) != "" {
			keys = append(keys, fold(genre+"/"+name))
		}
		state, ok := states[word(field(row, "state"))]
		if !ok {
			state = "fail"
		}
		for _, key := range keys {
			if before, ok := worst[key]; !ok || severity[state] > severity[before.state] {
				worst[key] = verdict{state, str(field(row, "targetUrl"))}
			}
		}
	}
	status := map[string]string{}
	for _, name := range required {
		found, ok := worst[fold(name)]
		if !ok {
			continue
		}
		c.println(strings.Join([]string{name, found.state, "0", strings.Join(strings.Fields(found.url), " ")}, "\t"))
		if status[name] = found.state; found.state == "skipping" {
			status[name] = "pending"
		}
	}
	return c.judgeChecks(required, status)
}

// ── Pull requests: writes ────────────────────────────────────────────────────

func (c *call) createPR() int {
	source, title := c.arg(0), c.arg(1)
	target := c.base()
	if target == "" {
		target = "main"
	}
	method := c.a.cfg("merge.method")
	words := []string{"az repos pr create --source-branch", source, "--target-branch", target, "--title", title, "--description", c.body}
	options := map[string]any{}
	change := map[string]any{"title": title, "description": c.body, "sourceRefName": fullRef(source), "targetRefName": fullRef(target)}
	if m := issueBranch.FindStringSubmatch(source); m != nil {
		words = append(words, "--work-items", m[1], "--transition-work-items true")
		change["workItemRefs"] = []any{map[string]any{"id": m[1]}}
		options["transitionWorkItems"] = true
	}
	switch method {
	case "merge":
		words = append(words, "--squash false")
	case "rebase":
	default:
		words = append(words, "--squash true")
		options["squashMerge"] = true
	}
	words = append(words, c.repoArgs(), "--output json")
	if c.draft {
		words = append(words, "--draft true")
		change["isDraft"] = true
	}
	if c.dry {
		return c.dryRun(words...)
	}
	base, ok := c.repoBase(c.needsRepo())
	if !ok {
		return 1
	}
	answer, err := c.do(request{method: http.MethodPost, path: base + "/pullrequests?" + stable, body: change})
	if err != nil {
		return 1
	}
	pr, _ := answer.(map[string]any)
	number, ok := integer(pr["pullRequestId"])
	if !ok {
		return c.fail(1, "pipeline-vcs: create-pr: the answer names no pull request; it may have been created, look for it before repeating this")
	}
	if len(options) > 0 {
		updated, err := c.updatePR(pr, map[string]any{"completionOptions": options})
		if err != nil {
			return c.fail(1, "pipeline-vcs: create-pr: PR #%d was created, but its completion options could not be set; do not create it again", number)
		}
		if updated != nil {
			answer = updated
		}
	}
	c.println(azJSON(answer))
	return 0
}

func fullRef(name string) string {
	if strings.HasPrefix(name, "refs/") {
		return name
	}
	return "refs/heads/" + name
}

func (c *call) setDraft() int {
	n, draft := c.arg(0), c.verb == "draft-pr"
	if !numeric(n) {
		return c.fail(1, "pipeline-vcs: %s: PR id must be numeric (got '%s')", c.verb, printable(n))
	}
	if c.dry {
		return c.dryRun("az repos pr update --id", n, "--draft", strconv.FormatBool(draft), c.orgArg(), "--output json")
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return 1
	}
	answer, err := c.updatePR(pr, map[string]any{"isDraft": draft})
	if err != nil {
		return 1
	}
	c.println(azJSON(answer))
	return 0
}

// approvePR votes and comments as well as it can: a vote on one's own pull
// request is refused, and the review label is the gate.
func (c *call) approvePR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	body := c.arg(1)
	if c.dry {
		c.dryRun("az repos pr set-vote --id", n, "--vote approve", c.orgArg())
		if body != "" {
			c.dryRun("(comment via PR thread REST)")
		}
		return 0
	}
	if err := c.vote(n); err != nil {
		c.say("pipeline-vcs: approve-pr: the vote on PR #%s was not recorded: %s", n, err.Error())
	}
	if base := c.gitBase(); body != "" && base != "" {
		if err := c.postThread(base, n, body); err != nil {
			c.say("pipeline-vcs: approve-pr: the approval comment was not posted on PR #%s: %s", n, err.Error())
		}
	}
	return 0
}

func (c *call) vote(n string) *apiError {
	pr, err := c.pullRequest(n)
	if err != nil {
		return err
	}
	path, err := c.ownPath(pr)
	if err != nil {
		return err
	}
	user, err := c.identity()
	if err != nil {
		return err
	}
	id := str(user["id"])
	if id == "" {
		return c.unreadable("identity")
	}
	_, err = c.do(request{method: http.MethodPut, path: path + "/reviewers/" + quote(id, "") + "?" + stable,
		body: map[string]any{"id": id, "vote": 10}})
	return err
}

func (c *call) labelPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	args := []string{}
	for i := 1; i < len(c.args); i++ {
		if c.args[i] == "--add" && i+1 >= len(c.args) {
			return c.fail(2, "pipeline-vcs: label-pr: --add needs a value; Usage: label-pr <n> [--add <label>]... [--remove <label>]... [--require-marker]")
		}
		if c.args[i] != "--require-marker" {
			args = append(args, c.args[i])
		}
	}
	add, remove, code := c.labelArgs(args)
	if code != 0 {
		return code
	}
	base, ok := c.repoBase("pipeline-vcs: azure label-pr needs org/project/repo (vcs.azure.org_url, vcs.azure.project, vcs.repo)")
	if !ok {
		return 1
	}
	path := base + "/pullRequests/" + n + "/labels"
	if c.dry {
		for _, label := range add {
			c.dryRun("az rest POST " + c.webBase() + path + ` {"name":"` + label + `"}`)
		}
		for _, label := range remove {
			c.dryRun("az rest DELETE (resolve id for '" + label + "') " + c.webBase() + path + "/<id>")
		}
		return 0
	}
	for _, label := range add {
		if c.post(path+"?"+threadsAPI, map[string]any{"name": label}) != nil {
			code = c.fail(1, "pipeline-vcs: label-pr add '%s' failed on PR #%s", label, n)
		}
	}
	if len(remove) == 0 {
		return code
	}
	// The service refuses ":" in a path, and every Talos label has one, so a
	// label is removed by its id.
	rows, err := c.values(path + "?" + threadsAPI)
	if err != nil {
		c.say("pipeline-vcs: label-pr: could not read the labels of PR #%s; none removed: %s", n, err.Error())
		return code
	}
	for _, label := range remove {
		for _, row := range rows {
			if str(field(row, "name")) != label {
				continue
			}
			if err := c.deleteLabel(path, row); err != nil {
				c.say("pipeline-vcs: label-pr remove '%s' failed on PR #%s: %s", label, n, err.Error())
			}
			break
		}
	}
	return code
}

var labelID = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

func (c *call) deleteLabel(path string, row any) *apiError {
	id := str(field(row, "id"))
	if !labelID.MatchString(id) {
		return c.unreadable("label id")
	}
	_, err := c.do(request{method: http.MethodDelete, path: path + "/" + id + "?" + threadsAPI})
	return err
}

func (c *call) commentPR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	base, ok := c.repoBase("pipeline-vcs: azure comment-pr needs org/project/repo")
	if !ok {
		return 1
	}
	if c.dry {
		return c.dryRun("az rest POST " + c.webBase() + base + "/pullRequests/" + n + "/threads?" + threadsAPI + ` {"comments":[{"content":<body>}]}`)
	}
	if c.postThread(base, n, c.arg(1)) != nil {
		return 1
	}
	return 0
}

const descriptionMax = 4000 // characters of a pull request description

func (c *call) editPRBody() int {
	n, body := c.arg(0), c.arg(1)
	base, ok := c.repoBase("pipeline-vcs: azure edit-pr-body needs org/project/repo")
	if !ok {
		return 1
	}
	if utf8.RuneCountInString(body) > descriptionMax {
		return c.fail(1, "pipeline-vcs: edit-pr-body: body is longer than %d characters (Azure DevOps' pull request description limit); nothing changed.", descriptionMax)
	}
	path := base + "/pullRequests/" + n + "?" + stable
	if c.dry {
		return c.dryRun("az rest PATCH " + c.webBase() + path + ` {"description":<body>}`)
	}
	if _, err := c.do(request{method: http.MethodPatch, path: path, body: map[string]any{"description": body}}); err != nil {
		return c.fail(1, "pipeline-vcs: edit-pr-body: PATCH failed for PR %s; %s", n, outcome(err, "nothing changed"))
	}
	c.println("edited pr=" + n + " body")
	return 0
}

// mergePR completes a pull request. With --sha the service itself refuses a head
// that moved. A guarded merge ends with 5 when nothing was merged for certain,
// 6 when the request was accepted but the merge is not confirmed, and 1 when
// nothing says which.
func (c *call) mergePR() int {
	n, ok := c.id()
	if !ok {
		return 1
	}
	method := c.a.cfg("merge.method")
	if c.sha == "" {
		return c.mergeCurrent(n, method)
	}
	refused := 1
	if c.guarded {
		refused = 5
	}
	base, ok := c.repoBase("pipeline-vcs: azure merge-pr needs org/project/repo")
	if !ok {
		return refused
	}
	path := base + "/pullRequests/" + n + "?" + stable
	if c.dry {
		return c.dryRun("az rest PATCH " + c.webBase() + path + ` {"status":"completed","lastMergeSourceCommit":{"commitId":"` + c.sha +
			`"},"completionOptions":<merge.method>}`)
	}
	if c.a.authErr != "" {
		return c.fail(refused, "pipeline-vcs: merge-pr: %s; nothing merged", c.a.authErr)
	}
	options := map[string]any{}
	switch method {
	case "merge":
		options["squashMerge"] = false
	case "rebase":
	default:
		options["squashMerge"] = true
		if pr, err := c.pullRequest(n); err != nil {
			c.tolerated()
		} else if title := str(pr["title"]); title != "" {
			options["mergeCommitMessage"] = title
		}
	}
	if c.guarded && !c.landingGuard(n) {
		return 5
	}
	answer, err := c.do(request{method: http.MethodPatch, path: path, body: map[string]any{
		"status": "completed", "lastMergeSourceCommit": map[string]any{"commitId": c.sha}, "completionOptions": options}})
	switch {
	case err != nil && err.status >= 200 && err.status < 300:
		return c.fail(6, "pipeline-vcs: merge-pr: PR %s completion unverified; do not repeat the merge", n)
	case err != nil && !c.guarded:
		return c.fail(1, "pipeline-vcs: merge-pr: PATCH failed for PR %s (head moved from %s?)", n, c.sha)
	case err != nil:
		c.say("pipeline-vcs: merge-pr: no completion confirmed for PR %s (HTTP %s)", n, err.code())
		if slices.Contains([]int{400, 401, 403, 404, 405, 406, 413, 415, 422, 429}, err.status) ||
			err.status == http.StatusConflict && err.typeKey == "GitPullRequestStaleException" {
			return 5
		}
		return 1
	}
	number, _ := integer(field(answer, "pullRequestId"))
	if strconv.FormatInt(number, 10) != plainInt(n) || str(field(answer, "status")) != "completed" {
		return c.fail(6, "pipeline-vcs: merge-pr: PR %s completion unverified; do not repeat the merge", n)
	}
	c.println("Merged PR #" + n)
	return 0
}

// mergeCurrent completes a pull request at the head it has now.
func (c *call) mergeCurrent(n, method string) int {
	squash := "--squash true"
	switch method {
	case "merge":
		squash = "--squash false"
	case "rebase":
		squash = ""
	}
	if c.dry {
		return c.dryRun("az repos pr update --id", n, "--status completed", squash, c.orgArg(), "--output json")
	}
	pr, err := c.pullRequest(n)
	if err != nil {
		return 1
	}
	options, ok := pr["completionOptions"].(map[string]any)
	if !ok {
		options = map[string]any{}
	}
	if squash != "" {
		options["squashMerge"] = method != "merge"
	}
	if title := str(pr["title"]); squash == "--squash true" && title != "" {
		options["mergeCommitMessage"] = title
	}
	change := map[string]any{"status": "completed", "lastMergeSourceCommit": pr["lastMergeSourceCommit"]}
	if len(options) > 0 {
		change["completionOptions"] = options
	}
	answer, err := c.updatePR(pr, change)
	if err != nil {
		return 1
	}
	c.println(azJSON(answer))
	return 0
}

// landingGuard reads the pull request and the work item again right before the
// merge and compares them with the snapshot the decision was made on.
func (c *call) landingGuard(n string) bool {
	pr, ok := c.labelledPR(n)
	if !ok {
		return false
	}
	issue := c.environ("TALOS_MERGE_ISSUE")
	item, err := c.workItem(issue)
	if err != nil {
		return false
	}
	base, expected := c.baseOrDefault(), c.environ("TALOS_MERGE_BASE_SHA")
	target := "refs/heads/" + base
	current := expected == ""
	if expected != "" {
		refs, err := c.values(c.gitBase() + "/refs?filter=heads/" + quote(base, "") + "&" + stable)
		if err != nil {
			return false
		}
		heads := []string{}
		for _, ref := range refs {
			if str(field(ref, "name")) == target {
				heads = append(heads, str(field(ref, "objectId")))
			}
		}
		current = len(heads) == 1 && heads[0] == expected
	}
	number, _ := integer(pr["pullRequestId"])
	itemNumber, _ := integer(item["id"])
	state := strings.TrimSpace(str(field(item, "fields", "System.State")))
	tags, isText := field(item, "fields", "System.Tags").(string)
	fields, _ := item["fields"].(map[string]any)
	if _, present := fields["System.Tags"]; !present {
		isText = true
	}
	labels := []string{}
	rows, _ := pr["labels"].([]any)
	for _, row := range rows {
		labels = append(labels, str(field(row, "name")))
	}
	if current && isText &&
		strconv.FormatInt(number, 10) == n && strconv.FormatInt(itemNumber, 10) == issue &&
		str(pr["status"]) == "active" && !truthy(pr["isDraft"]) &&
		str(field(pr, "lastMergeSourceCommit", "commitId")) == c.sha && str(pr["targetRefName"]) == target &&
		state != "" && !slices.Contains([]string{"closed", "done", "removed"}, fold(state)) &&
		sameLabels(labels, c.environ("TALOS_MERGE_PR_LABELS")) && sameLabels(tagList(tags), c.environ("TALOS_MERGE_ISSUE_LABELS")) {
		return true
	}
	c.say("pipeline-vcs: merge-pr: stale or unreadable landing snapshot; nothing merged")
	return false
}

// sameLabels compares labels with a saved list, one per line. A label that holds
// the work back never passes.
func sameLabels(names []string, saved string) bool {
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, "\x00\r\n") || name == "pipeline:blocked" || name == needsOwner {
			return false
		}
	}
	want := []string{}
	if saved != "" {
		want = strings.Split(saved, "\n")
	}
	return slices.Equal(sorted(slices.Clone(names)), sorted(want))
}
