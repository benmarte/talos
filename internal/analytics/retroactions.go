package analytics

import (
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RetroBackend grants the actions of an operator retro. Lock refreshes the
// ledger and holds it through the last Append; the caller releases it when
// Run or Compare returns. A dry run needs only Generate and the snapshot.
type RetroBackend struct {
	Generate func(task string) (string, error)
	Lock     func() ([]Event, error)
	File     func(title, body string) (*int64, error)
	Append   func(line string) error
	Now      func() time.Time
}

// Run shares the snapshot command's parser, report and opt-in checks. The
// model never supplies a title, a label, a baseline value or a ledger row.
func (b *RetroBackend) Run(base Env, args []string, stdout, stderr io.Writer) int {
	c := cli{Env: base, out: stdout, err: stderr, retroBackend: b}
	return c.retro(args)
}

// Compare is the report-free form used when a merge interval comes due.
func (b *RetroBackend) Compare(base Env, stdout, stderr io.Writer) int {
	c := cli{Env: base, out: stdout, err: stderr, retroBackend: b}
	return c.compareRetro()
}

func retroNumber(issue *int64) string {
	if issue == nil {
		return "?"
	}
	return strconv.FormatInt(*issue, 10)
}

func (c *cli) lockRetro() bool {
	b := c.retroBackend
	ledger, err := b.Lock()
	if err != nil {
		c.errorf("retro: unreadable, busy or unsafe proposal ledger; nothing filed\n")
		return false
	}
	c.Ledger = ledger
	return true
}

func (c *cli) recordRetro(issue *int64, line func(*int64, time.Time) string) bool {
	b := c.retroBackend
	if err := b.Append(line(issue, b.Now())); err != nil {
		c.errorf("retro: the ledger could not be written; check filed issues before trying again\n")
		return false
	}
	return true
}

func (c *cli) proposeRetro(report *RetroReport, dryRun bool) int {
	// A shared log can contain another repository's findings for the very
	// same issue numbers. Scope those before selecting the last forty.
	log := c.Log
	log.Events = ownEvents(log.Events, c.Repo)
	task, err := RetroPrompt(report, log, "")
	if err != nil {
		c.errorf("retro: could not prepare the report; nothing filed\n")
		return 1
	}
	reply, err := c.retroBackend.Generate(task)
	if err != nil {
		c.errorf("retro: the model run failed; nothing filed\n")
		return 1
	}
	// Do not hold the lane lock while the model thinks. A concurrent filing
	// must count towards deduplication even if it happened during the run.
	if !dryRun && !c.lockRetro() {
		return 1
	}
	kept, drops, err := CheckProposals(report, c.Ledger, reply)
	if err != nil {
		c.errorf("%v\n", err)
		return 1
	}
	for _, drop := range drops {
		c.errorf("%s\n", drop)
	}
	if dryRun {
		for _, p := range kept {
			c.printf("retro-propose: would file: %s\n", p.Title)
			for line := range strings.Lines(p.Body) {
				c.printf("    %s", line)
			}
		}
		c.printf("retro-propose: would_file=%d dropped=%d\n", len(kept), len(drops))
		return 0
	}
	for i, p := range kept {
		issue, err := c.retroBackend.File(p.Title, p.Body)
		if err != nil {
			c.errorf("retro: filing proposal %d failed; stopped before any later proposals\n", i+1)
			c.printf("retro-propose: filed=%d dropped=%d\n", i, len(drops))
			return 1
		}
		if !c.recordRetro(issue, p.LedgerLine) {
			return 1
		}
		c.printf("retro-propose: filed #%s %s\n", retroNumber(issue), p.Title)
	}
	c.printf("retro-propose: filed=%d dropped=%d\n", len(kept), len(drops))
	return 0
}

// The only figures that can have a value without an exact match against a
// report are absent cause and reason counts. Never let their suffixes carry
// free text from the ledger into a heading or a Markdown body.
var retroFigure = regexp.MustCompile(`^[A-Za-z0-9._:/\[\]-]{1,128}$`)

func (c *cli) compareRetro() int {
	if !c.lockRetro() {
		return 1
	}
	if len(c.Ledger) == 0 {
		return 0
	}
	seen := make(map[int64]bool)
	for _, result := range CompareProposals(c.Log, c.Repo, c.Ledger, c.Commits, c.Regresses) {
		if seen[result.Issue] {
			continue
		}
		c.printf("%s\n", result.Line)
		if result.Result == "" {
			continue
		}
		var revert *int64
		if result.Result == "worse" {
			if !result.safeRevert || !retroFigure.MatchString(result.Figure) {
				c.errorf("retro: unsafe revert proposal; nothing filed for #%d\n", result.Issue)
				return 1
			}
			var err error
			revert, err = c.retroBackend.File(result.RevertTitle, result.RevertBody)
			if err != nil {
				c.errorf("retro: filing the revert proposal failed; the next retro tries again\n")
				return 1
			}
		}
		if !c.recordRetro(revert, result.LedgerLine) {
			return 1
		}
		seen[result.Issue] = true
		if result.Result == "worse" {
			c.printf("retro-compare: filed revert proposal #%s\n", retroNumber(revert))
		}
	}
	return 0
}
