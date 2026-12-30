// Package board mirrors pipeline progress on GitHub Projects v2 and Azure Boards.
// A move is best effort for the pipeline, but an unverified move is an error
// here: the caller owns warning and recovery policy.
package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/provider"
)

type backend interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
	BoardToken(context.Context) (string, error)
}

// Board holds the policy for a checkout. Board credentials are scoped to one
// move, never passed to assign-issue or label-issue, and never cached on disk.
type Board struct {
	client backend
	http   http.Client
	cfg    *config.Config
	host   string
	active bool
	claim  bool
	stage  bool

	azure   *azureCache
	project int64
	pages   int
	pauses  []time.Duration // before each repeat of a read GitHub gave up on
}

var errConfig = errors.New("board: invalid configuration")

func valid(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func flag(c *config.Config, key string) (bool, error) {
	v, _ := c.Get(key)
	switch v {
	case true, "true":
		return true, nil
	case false, "false":
		return false, nil
	}
	return false, errConfig
}

// New does not contact a provider or acquire credentials. Use the same resolved
// configuration and environment as the provider client. A nil client is opened
// with these settings.
func New(dir string, env []string, c *config.Config, client *provider.Client) (*Board, error) {
	if c == nil || len(c.LoadErrors()) != 0 {
		return nil, errConfig
	}
	if client == nil {
		var err error
		client, err = provider.Open(context.Background(), dir, env, c)
		if err != nil {
			return nil, err
		}
	}
	if v, set := c.Get("board"); set {
		settings, ok := v.(map[string]any)
		if !ok {
			return nil, errConfig
		}
		for _, key := range []string{"azure_states", "azure_columns", "status_map"} {
			if _, ok := settings[key].(map[string]any); !ok && settings[key] != nil {
				return nil, errConfig
			}
		}
	}
	enabled, err := flag(c, "board.enabled")
	if err != nil {
		return nil, err
	}
	stage, err := flag(c, "board.stage_label")
	if err != nil {
		return nil, err
	}
	host, _, _ := strings.Cut(c.VCSPolicy(), " ")
	// Capabilities is an offline read. Don't route a provider's credential
	// to a different host, even if the caller handed us the wrong client.
	raw, err := client.Do(context.Background(), "capabilities", nil, nil)
	var plan struct{ Host, Tracker string }
	if err != nil || json.Unmarshal(raw, &plan) != nil || plan.Host != host && !(host == "file" && plan.Tracker == "file") {
		return nil, errConfig
	}
	assignee, _ := c.Text("issues.assignee")
	b := &Board{
		client: client, cfg: c, host: host, stage: stage,
		claim: host != "file" && !strings.EqualFold(assignee, "none"),
		http: http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		pauses: []time.Duration{time.Second, 3 * time.Second},
	}
	switch host {
	case "gitlab", "file": // no board integration
		return b, nil
	case "azure":
		b.active = enabled
		b.azure = newAzureCache(env, c)
		return b, nil
	case "github", "github-api":
	default:
		return nil, errConfig
	}
	if !enabled {
		return b, nil
	}
	// A rejected number also reads as unset. Only a genuinely absent project
	// is a disabled integration, never turn a bad override into success.
	n, set := c.Get("board.project_number")
	if !set && c.Origin("board.project_number") == "default" {
		return b, nil
	}
	var ok bool
	if b.project, ok = n.(int64); !ok || b.project <= 0 {
		return nil, errConfig
	}
	b.active = true
	if env == nil {
		env = os.Environ()
	}
	for _, entry := range env {
		if raw, ok := strings.CutPrefix(entry, "TALOS_BOARD_MAX_PAGES="); ok {
			n, err := strconv.ParseUint(raw, 10, 31)
			if err != nil {
				n = 0
			}
			b.pages = int(n)
		}
	}
	if b.pages <= 0 {
		b.pages = 50
	}
	return b, nil
}

// Move takes a pipeline display name, not an already mapped column. Claiming
// an unassigned issue is independent of whether there is a board (#299).
func (b *Board) Move(ctx context.Context, issue int, status string) error {
	return b.move(ctx, issue, status, nil)
}

func (b *Board) move(ctx context.Context, issue int, status string, result *azureResult) error {
	if issue <= 0 || !valid(status) || b.client == nil {
		return errors.New("board: invalid move")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.claim && strings.EqualFold(status, "In progress") {
		// Like pipeline-status, a failed claim never blocks the move.
		_, _ = b.client.Do(ctx, "assign-issue", []string{strconv.Itoa(issue)}, nil)
	}
	if !b.active {
		return nil
	}
	if b.host == "azure" {
		return b.azureMove(ctx, issue, status, result, false, false)
	}
	return b.github(ctx, issue, status)
}

// AddIssue mirrors a newly created GitHub issue only when its labels put it in
// the pipeline. Blocked outranks development, which in turn outranks ready.
// A non-nil error names its cause with a Cause() string method (#1770).
func (b *Board) AddIssue(ctx context.Context, issue int, labels []string) error {
	err := b.addIssue(ctx, issue, labels)
	return because(Cause(err), err)
}

func (b *Board) addIssue(ctx context.Context, issue int, labels []string) error {
	if !b.active || b.host == "azure" {
		return nil
	}
	status := ""
	for _, label := range labels {
		switch label {
		case "pipeline:blocked":
			return b.Move(ctx, issue, "Blocked")
		case "pipeline:dev", "pipeline:confirmed":
			status = "In progress"
		case "pipeline:ready":
			if status == "" {
				status = "Ready"
			}
		}
	}
	if status == "" {
		return nil
	}
	return b.Move(ctx, issue, status)
}

// StageStatus maps a completed role verdict to its column. An empty result
// leaves the card alone; waiting for CI is not a negative QA verdict.
func StageStatus(role, verdict string, ciPending bool) string {
	switch {
	case verdict == "BLOCKED":
		return "Blocked"
	case role == "validator" && verdict == "CONFIRMED":
		return "In progress"
	case role == "validator":
		return "Blocked"
	case role == "developer" && verdict == "PR_OPENED":
		return "In review"
	case role == "qa" && (verdict == "RESTAMP_FAIL" || verdict == "FAIL" && !ciPending),
		role == "reviewer" && (verdict == "CHANGES" || verdict == "RESTAMP_FAIL"),
		(role == "security" || role == "adversarial") && (verdict == "FINDINGS" || verdict == "RESTAMP_FAIL"):
		return "Blocked"
	}
	return ""
}

// StageLabel moves the opt-in display marker at stage start. "-" clears all
// markers. These are issue labels, independent of board.enabled and routing.
func (b *Board) StageLabel(ctx context.Context, issue int, role string) error {
	roles := [...]string{"validator", "pm", "designer", "developer", "reviewer", "security", "adversarial", "docs", "qa"}
	if !b.stage || role != "-" && !slices.Contains(roles[:], role) {
		return nil
	}
	if issue <= 0 {
		return errors.New("board: invalid issue")
	}
	args := make([]string, 1, 1+2*len(roles))
	args[0] = strconv.Itoa(issue)
	for _, name := range roles {
		action := "--remove"
		if role == name {
			action = "--add"
		}
		args = append(args, action, "talos:stage:"+name)
	}
	_, err := b.client.Do(ctx, "label-issue", args, nil)
	return err
}

// request sends one request, never repeating a write whose response was lost.
// No remote diagnostics, credentials or URLs are copied into errors.
func (b *Board) request(ctx context.Context, method, endpoint, auth string, payload, result any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return errConfig
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errConfig
	}
	req.GetBody = nil
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/json-patch+json")
	} else if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("board: request failed; outcome unverified")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden && b.host != "azure" {
			return b.denied()
		}
		return fmt.Errorf("board: HTTP %d; outcome unverified", resp.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) || json.Unmarshal(data, result) != nil {
		return errors.New("board: unreadable response; outcome unverified")
	}
	return nil
}
