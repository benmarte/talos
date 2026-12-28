package history

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/benmarte/talos/internal/mission"
)

// reasons are the driver's reason words. Without a result of its own, a word
// goes by the exit: an end without an error is completed, any other one failed.
var reasons = map[string]struct {
	result Result
	text   string
}{
	"ci":         {Waiting, "Its checks were still running"},
	"ci-pending": {Waiting, "Its checks were still running"},

	"blocked":         {Blocked, "Needs a person before it can go on"},
	"stage-blocked":   {Blocked, "A step asked for help"},
	"owner":           {Blocked, "Needs an answer"},
	"ask-owner":       {Blocked, "Needs an answer"},
	"handoff":         {Blocked, "Handed over to a person"},
	"human-merge":     {Blocked, "Waits for a person to merge it"},
	"ci-still-red":    {Blocked, "Its checks still fail after a fix that changed nothing"},
	"draft":           {Blocked, "Its pull request is still a draft"},
	"spec-unusable":   {Blocked, "Its written spec cannot be used"},
	"dependency":      {Blocked, "Waits for another issue"},
	"checkout-held":   {Blocked, "Other unfinished work holds the checkout"},
	"checkout-in-use": {"", "Another run was using the checkout"},

	"merged":                 {"", "Merged"},
	"finished":               {"", "Run ended normally"},
	"none":                   {"", "Nothing was left to do"},
	"issue-closed":           {"", "The issue is closed"},
	"iterations-exhausted":   {"", "Reached its limit of passes"},
	"theirs":                 {"", "The issue belongs to somebody else"},
	"unassigned":             {"", "The issue is not assigned to this account"},
	"batched":                {"", "The issue is handled together with another one"},
	"cap":                    {"", "No room for another issue at that time"},
	"no-free-lane":           {"", "No lane was free"},
	"lease":                  {"", "Another run was working on the issue"},
	"lease-held":             {"", "Another run was working on the issue"},
	"landing-busy":           {"", "Another merge was in progress"},
	"landing-pending":        {"", "A merge was sent and not confirmed yet"},
	"rate-limited":           {"", "The provider's request limit was reached"},
	"provider-quota":         {"", "The model account's limit was reached"},
	"provider-slot":          {"", "No model slot was free"},
	"verify-slot":            {"", "No slot for checks was free"},
	"identity-unavailable":   {"", "The bot account could not be confirmed"},
	"identity-refused":       {"", "The bot account was refused"},
	"spec-stamp-unread":      {"", "The issue's spec could not be read"},
	"state-unavailable":      {"", "The issues and pull requests could not be read"},
	"merge-failed":           {"", "A merge failed"},
	"bookkeeping-pending":    {"", "Merged; labels or the board are updated on the next run"},
	"auto-merge-armed":       {"", "Merges by itself once the provider's rules allow it"},
	"merge-policy-unread":    {"", "The repository's merge settings could not be read"},
	"handoff-unconfirmed":    {"", "The hand-over to a person was not confirmed"},
	"checkout-return-failed": {"", "The checkout could not be put back"},
	"work-unsaved":           {Failed, "Unfinished work could not be saved, so check the checkout"},
	"dispatch-failed":        {"", "A step could not be started"},
	"driver-exited":          {"", "The run ended without saying why"},
	"config-unreadable":      {"", "The project's settings could not be read"},
	"config-invalid":         {"", "The project's settings are not valid"},
	"scratch-unavailable":    {"", "Talos could not use its scratch space"},
	"scripts-missing":        {"", "Parts of Talos are missing"},
	"python-missing":         {"", "Python is missing"},
	"control-unavailable":    {"", "Run control was not available"},
	"lease-unavailable":      {"", "The issue could not be reserved"},
	"lease-release-failed":   {"", "The issue's reservation could not be released"},
	"result-readonly":        {"", "The run was not allowed to write"},
	"usage":                  {"", "The run was started with wrong options"},
	"interrupted":            {Interrupted, "Interrupted before it could finish"},
}

var (
	// A path of this machine. "and/or", "acme/shop" and "/api/items" are none.
	pathForm = regexp.MustCompile("(^|[^\\w/.-])(?:file://)?(?:~[\\w.-]*/|/(?:Users|home|private|var|tmp|opt|etc|Volumes|root|mnt|srv|usr|Applications|Library|nix|run|proc|data|workspace)/)[^\\s\"'`<>)\\]]*")
	drive    = regexp.MustCompile(`\b[A-Za-z]:\\[^\s"']+`)
	setting  = regexp.MustCompile(`\b[A-Z][A-Z0-9_]{2,}=\S+`)
	mail     = regexp.MustCompile(`[^\s@<>()"']+@[^\s@<>()"']+\.[A-Za-z]{2,}`)
	login    = regexp.MustCompile(`([a-z][a-z0-9+.-]*://)[^\s/@]+@`)
	bearer   = regexp.MustCompile(`(?i)\b(bearer\s+|(?:token|password|passwd|secret|api[_-]?key|authorization)\s*[:=]\s*)["']?[^\s"',;]{6,}`)
	secret   = regexp.MustCompile(`(?i)(gh[pousr]_|github_pat_|glpat-|sk-|xox[baprs]-|AKIA|ASIA|AIza|nsec1|eyJ[a-z0-9_-]+\.|env:)[A-Za-z0-9_./+=-]{4,}|[A-Za-z0-9+_-]{40,}`)
	hexWord  = regexp.MustCompile(`\b[0-9a-fA-F]{7,}\b`)
)

const withheld = "[withheld]"

// Plain is the first line of text that somebody else wrote, as text for a page:
// bounded, without control characters, and without what only this machine or its
// operator should know. local are strings that name this machine's own places.
func Plain(text string, limit int, local ...string) string {
	if len(text) > 4096 {
		text = text[:4096]
	}
	text = strings.TrimSpace(strings.ToValidUTF8(text, "�"))
	text, _, _ = strings.Cut(text, "\n")
	text = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || !unicode.IsPrint(r) && r != ' ' {
			return -1
		}
		return r
	}, text)
	for _, place := range local {
		if len(place) > 1 {
			text = strings.ReplaceAll(text, place, withheld)
		}
	}
	text = login.ReplaceAllString(text, "${1}"+withheld+"@")
	text = pathForm.ReplaceAllString(text, "${1}"+withheld)
	text = drive.ReplaceAllString(text, withheld)
	text = setting.ReplaceAllString(text, withheld)
	text = mail.ReplaceAllString(text, withheld)
	text = bearer.ReplaceAllString(text, "${1}"+withheld)
	text = secret.ReplaceAllString(text, withheld)
	text = hexWord.ReplaceAllStringFunc(text, func(word string) string {
		if strings.ContainsAny(word, "0123456789") && strings.ContainsAny(word, "abcdefABCDEF") {
			return withheld
		}
		return word
	})
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > limit {
		text = strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return text
}

var logForm = regexp.MustCompile(`^([a-z][a-z0-9-]{0,79}) ([0-9]{1,10})$`)

func logStage(line string) (string, int, bool) {
	m := logForm.FindStringSubmatch(line)
	if m == nil || m[1] == "admitted" {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	return m[1], n, err == nil
}

// plainLog says each line of a lifecycle log in words. Such a log holds steps
// and result codes, never a runner's output; `talos run --logs` has it verbatim.
func plainLog(text string, local ...string) []string {
	var out []string
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		on := func(n int) string {
			if n == 0 {
				return ""
			}
			return fmt.Sprintf(", issue #%d", n)
		}
		if n, ok := strings.CutPrefix(line, "admitted "); ok {
			if n, err := strconv.Atoi(n); err == nil {
				out = append(out, "Run started"+on(max(0, n)))
				continue
			}
		}
		if name, n, ok := logStage(line); ok {
			reason, waits := strings.CutPrefix(name, "wait-")
			switch {
			case name == "ci" || reason == "ci" || reason == "ci-pending":
				line = "Waiting for checks"
			case name == "merge":
				line = "Merging"
			case waits && reasons[reason].text != "":
				line = "Waiting: " + lower(reasons[reason].text)
			case waits:
				line = "Waiting"
			default:
				line = mission.StageName(name) + " started"
			}
			out = append(out, line+on(n))
			continue
		}
		kind, code, coded := strings.Cut(line, ":")
		switch {
		case line == "stop-requested":
			line = "Ended: stopped on request"
		case line == "aborted":
			line = "Ended: stopped at once on request"
		case line == "interrupted":
			line = "Ended: interrupted"
		case coded && (kind == "ok" || kind == "failed") && codeForm.MatchString(code):
			end := reasons[code].text
			switch {
			case end != "" && kind == "ok":
				line = "Ended: " + lower(end)
			case end != "":
				line = "Ended with an error: " + lower(end)
			case kind == "ok":
				line = "Ended without an error"
			default:
				line = "Ended with an error"
			}
		default:
			line = Plain(line, 500, local...)
		}
		out = append(out, line)
	}
	return out
}

var codeForm = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
