package board

import (
	"context"
	"errors"
)

// Cause words name why a board update was skipped or failed (#1770). They are
// fixed words, never GitHub's text, a token, a URL or a local path, so callers
// may print them as they are: create-issue's
// `warn reason=board-add-failed issue=N cause=<word>` and the dry run's skip
// line carry one.
const (
	CauseRepository  = "repository-unresolved"   // no vcs.repo / PIPELINE_REPO and no github.com origin
	CauseConfig      = "config-invalid"          // board settings Talos cannot use
	CauseToken       = "token-unavailable"       // no board credential (board.token_command, token env, gh login)
	CauseTokenNeeded = "board-token-needed"      // GitHub refused the vcs token; set board.token_command
	CauseDenied      = "access-denied"           // GitHub refused the board credential
	CauseOwner       = "owner-not-found"         // board.owner names no user or organization
	CauseProject     = "project-not-found"       // no such board.project_number for that owner
	CauseRepoHidden  = "repository-not-found"    // the board credential cannot see the repository
	CauseIssue       = "issue-not-found"         // the issue is not in the resolved repository
	CauseField       = "field-or-option-missing" // no single-select board.status_field, or no option for the status
	CauseRate        = "rate-limited"            // GitHub's rate limit
	CauseUnavailable = "provider-unavailable"    // GitHub did not finish the request
	CauseCancelled   = "cancelled"               // the context ended first
	CauseUnverified  = "unverified"              // anything else; the outcome is unknown
)

// caused names the cause of err in a fixed word; Error stays err's own text.
type caused struct {
	cause string
	err   error
}

func (e *caused) Error() string { return e.err.Error() }
func (e *caused) Unwrap() error { return e.err }

// Cause lets callers outside this package (the GitHub create-issue verb)
// read the word through an interface, without importing board.
func (e *caused) Cause() string { return e.cause }

func because(cause string, err error) error {
	if err == nil {
		return nil
	}
	return &caused{cause: cause, err: err}
}

// Cause is the fixed word for a board error; empty for nil. The recognized
// GitHub error categories of #1755 (project-full, project-access,
// content-gone) are causes as they are.
func Cause(err error) string {
	var named *caused
	var answer *answerError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &named):
		return named.cause
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return CauseCancelled
	case errors.Is(err, errRateLimited):
		return CauseRate
	case errors.Is(err, errDenied):
		return CauseDenied
	case errors.Is(err, errTransient):
		return CauseUnavailable
	case errors.Is(err, errNoOption):
		return CauseField
	case errors.Is(err, errConfig):
		return CauseConfig
	case errors.As(err, &answer) && answer.category != "":
		return answer.category
	}
	return CauseUnverified
}
