package leases

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// ClaimOutcome is how a claim ended.
type ClaimOutcome string

const (
	// ClaimOff means that this operator does not claim; Reason says why.
	ClaimOff ClaimOutcome = "off"
	// ClaimTaken means that the issue was unassigned and is ours now.
	ClaimTaken ClaimOutcome = "taken"
	// ClaimOwned means that it was ours already. Nothing was written.
	ClaimOwned ClaimOutcome = "owned"
	// ClaimLost means that another operator has the issue.
	ClaimLost ClaimOutcome = "lost"
	// ClaimUnclaimed means that the assignment did not land and nobody has the
	// issue. The work may go on.
	ClaimUnclaimed ClaimOutcome = "unclaimed"
	// ClaimUnreadable means that the assignees could not be read.
	ClaimUnreadable ClaimOutcome = "unreadable"
	// ClaimReleaseFailed means that we lost a tie and could not confirm that we
	// are off the issue.
	ClaimReleaseFailed ClaimOutcome = "release-failed"
	// ClaimUnknown means that the assignment got no reply and the issue reads
	// unassigned: it may still land. v0.29.0 has no such outcome.
	ClaimUnknown ClaimOutcome = "unknown"
)

// Claim is the answer to one claim.
type Claim struct {
	Outcome ClaimOutcome

	// Owner is the login that has the issue: ours, or the winner's.
	Owner string

	// Reason is set for ClaimOff: disabled, assignee-none, identity-unresolved,
	// identity-refused or identity-failed.
	Reason string

	// Unknown says that a write was sent and its effect is not confirmed. The
	// claimer never sends it a second time; a new Claim reads first.
	Unknown bool

	// Err is the provider's error behind an outcome that is not clean. A rate
	// limit is one whose ExitCode is 7.
	Err error
}

// Claimer claims issues for one operator through the provider's assignee field.
// It never touches the lease ledger. It is safe for concurrent use.
type Claimer struct {
	client Client
	config Lookup

	mu    sync.Mutex
	state string
}

// NewClaimer returns a Claimer. inherited is the TALOS_CLAIM_STATE of the run
// that started this one, "on:<login>" or "off:<reason>", or "" to resolve it on
// first use.
func NewClaimer(client Client, config Lookup, inherited string) (*Claimer, error) {
	if client == nil {
		return nil, usageError("options", "a Client is required")
	}
	c := &Claimer{client: client, config: config}
	kind, rest, _ := strings.Cut(inherited, ":")
	if rest != "" && (kind == "on" || kind == "off") && inherited != "off:identity-failed" {
		c.state = inherited
	}
	return c, nil
}

// State resolves whether this operator claims and under which login: "on:<login>"
// or "off:<reason>". It is resolved once. Only off:identity-failed, a lookup that
// got no reliable answer, is looked up again by the next call; do not hand that
// one on to a child run either.
func (c *Claimer) State(ctx context.Context) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != "" {
		return c.state
	}
	state := c.resolve(ctx)
	if state != "off:identity-failed" {
		c.state = state
	}
	return state
}

func (c *Claimer) resolve(ctx context.Context) string {
	if strings.ToLower(configText(c.config, "issues.claim", "true")) == "false" {
		return "off:disabled"
	}
	assignee := strings.TrimSpace(configText(c.config, "issues.assignee", "self"))
	switch strings.ToLower(assignee) {
	case "", "none":
		return "off:assignee-none"
	case "self":
	default:
		return "on:" + assignee
	}
	if name := strings.TrimSpace(configText(c.config, "identity.name", "")); name != "" {
		return "on:" + name
	}
	out, err := c.client.Do(ctx, "current-user", nil, nil)
	if err != nil {
		switch code, known := exitCode(err); {
		case !known, code == 4:
			return "off:identity-failed"
		case code == 3:
			return "off:identity-refused"
		}
		return "off:identity-unresolved"
	}
	login, _, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
	if login == "" {
		return "off:identity-unresolved"
	}
	return "on:" + login
}

func exitCode(err error) (code int, known bool) {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode(), true
	}
	return 0, false
}

// IdentityStop is the check that `next` and `run` make before they route: an
// identity lookup that was refused, or that failed for now, ends them. mode is
// "next", or anything else for the shape of `run`. ok is true when there is
// nothing to stop for.
func IdentityStop(state, mode string) (line string, code int, ok bool) {
	switch state {
	case "off:identity-refused":
		return "stop reason=identity-refused fix=issues.assignee", 1, false
	case "off:identity-failed":
		line = "action=wait reason=identity-unavailable retry_after_s=60"
		if mode != "next" {
			line = "stop " + line
		}
		return line, 0, false
	}
	return "", 0, true
}

// Claim claims issue for this operator. It writes only to an unassigned issue,
// and reads the assignees back after the write. When two operators claim at once
// the lowest login, compared without case, keeps the issue and the other one
// takes itself off again, so that one owner is left.
func (c *Claimer) Claim(ctx context.Context, issue int64) Claim {
	n, err := issueText("claim", issue)
	if err != nil {
		return Claim{Outcome: ClaimUnreadable, Err: err}
	}
	state := c.State(ctx)
	if reason, off := strings.CutPrefix(state, "off:"); off {
		return Claim{Outcome: ClaimOff, Reason: reason}
	}
	me := strings.TrimPrefix(state, "on:")
	who, err := c.assignees(ctx, n)
	if err != nil {
		return Claim{Outcome: ClaimUnreadable, Err: err}
	}
	result := ClaimOwned
	var writeErr error
	if len(who) == 0 {
		if err := ctx.Err(); err != nil {
			return Claim{Outcome: ClaimUnreadable, Err: err}
		}
		// assign-issue only warns when an assignment is turned down, so the
		// read-back decides, also when the reply to the write was lost.
		result = ClaimTaken
		_, writeErr = c.client.Do(ctx, "assign-issue", []string{n}, nil)
		if who, err = c.assignees(ctx, n); err != nil {
			return Claim{Outcome: ClaimUnreadable, Unknown: true, Err: errors.Join(writeErr, err)}
		}
		if len(who) == 0 {
			if writeErr != nil {
				return Claim{Outcome: ClaimUnknown, Unknown: true, Err: writeErr}
			}
			return Claim{Outcome: ClaimUnclaimed}
		}
	}
	owner, mine := lowest(who), same(who, me)
	switch {
	case mine == "":
		// A write without a reply may still add us to the winner's issue.
		return Claim{Outcome: ClaimLost, Owner: owner, Unknown: writeErr != nil, Err: writeErr}
	case strings.ToLower(mine) == strings.ToLower(owner):
		return Claim{Outcome: result, Owner: owner}
	}
	if err := ctx.Err(); err != nil {
		return Claim{Outcome: ClaimReleaseFailed, Owner: owner, Err: err}
	}
	if _, err := c.client.Do(ctx, "unassign-issue", []string{n, mine}, nil); err != nil {
		return Claim{Outcome: ClaimReleaseFailed, Owner: owner, Unknown: true, Err: err}
	}
	return Claim{Outcome: ClaimLost, Owner: owner}
}

// assignees reads the logins on an issue, each once.
func (c *Claimer) assignees(ctx context.Context, n string) ([]string, error) {
	out, err := c.client.Do(ctx, "issue-assignees", []string{n}, nil)
	if err != nil {
		return nil, err
	}
	var who []string
	for _, line := range strings.FieldsFunc(string(out), isLineBreak) {
		login := strings.TrimFunc(line, func(r rune) bool {
			return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
		})
		if login != "" && same(who, login) == "" {
			who = append(who, login)
		}
	}
	return who, nil
}

// isLineBreak splits where Python's splitlines does.
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

func lowest(who []string) string {
	low := who[0]
	for _, login := range who[1:] {
		if strings.ToLower(login) < strings.ToLower(low) {
			low = login
		}
	}
	return low
}

// same returns the login of who that equals login without case, or "".
func same(who []string, login string) string {
	for _, w := range who {
		if strings.ToLower(w) == strings.ToLower(login) {
			return w
		}
	}
	return ""
}

// Verb is `talos.sh claim <n>`: its stdout and its exit status.
func (c *Claimer) Verb(ctx context.Context, args []string) ([]byte, int) {
	if len(args) != 1 || number(args[0]) < 0 {
		return []byte("stop reason=usage\n"), 2
	}
	claim := c.Claim(ctx, number(args[0]))
	switch claim.Outcome {
	case ClaimOff:
		return claimLine("off reason=" + claim.Reason), 0
	case ClaimTaken, ClaimOwned, ClaimLost:
		return claimLine(string(claim.Outcome) + " owner=" + claim.Owner), 0
	case ClaimUnclaimed:
		return claimLine("unclaimed reason=not-assignable"), 0
	}
	return []byte("stop reason=claim-" + string(claim.Outcome) + "\n"), 1
}

// claimLine prints one claim= pair as the driver's sanitiser does: a login is
// provider text and must not be able to start a line or hide in one.
func claimLine(value string) []byte {
	const limit = 8192
	cut := false
	if utf8.RuneCountInString(value) > limit {
		count := 0
		for at := range value {
			if count == limit {
				value, cut = value[:at], true
				break
			}
			count++
		}
	}
	line := "claim=" + escape(value)
	if cut {
		line += "[truncated]\nwarn reason=value-truncated key=claim"
	}
	return []byte(line + "\n")
}

func escape(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&out, "\\x%02x", text[i])
		case r == '\\':
			out.WriteString(`\\`)
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&out, "\\x%02x", r)
		case hidden(r) && r < 0x10000:
			fmt.Fprintf(&out, "\\u%04x", r)
		case hidden(r):
			fmt.Fprintf(&out, "\\U%08x", r)
		default:
			out.WriteRune(r)
		}
		i += size
	}
	return strings.ReplaceAll(out.String(), "[truncated]", `\x5btruncated]`)
}

// hidden reports the characters that reorder or hide text.
func hidden(r rune) bool {
	switch {
	case r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
		r >= 0xe0000 && r <= 0xe007f:
		return true
	}
	switch r {
	case 0x061c, 0x2060, 0x00ad, 0x2028, 0x2029, 0xfeff:
		return true
	}
	return false
}
