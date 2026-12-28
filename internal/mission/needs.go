package mission

import (
	"fmt"
	"strconv"
)

// action is the one link under a Needs you item. "Read the question" only for an
// item that waits on an unanswered question and has an issue address. A pull
// request link needs the PR number, which a blocked issue does not carry (only a
// held lane does), so none is offered here.
func (d *Deck) action(r issueRef) string {
	i := r.p.issues[r.n]
	if i == nil || i.ask == "" || r.p.issueBase == "" {
		return ""
	}
	return `<a class="mc-needs-act" href="` + esc(r.p.issueBase) + strconv.Itoa(r.n) + `" target="_blank" rel="noopener noreferrer">Read the question ›</a>`
}

// finishedToday counts what the deck knows ended today: merges, from the merge
// times it reads. Failed and blocked runs have no end time here, so they get no
// chip. The way to the details is shown only where Run history is part of the page.
func (d *Deck) finishedToday() string {
	if !d.opt.History {
		return ""
	}
	chips := ""
	if m := d.merges[29]; m > 0 {
		chips = fmt.Sprintf(`<p class="mc-chips"><span class="mc-chip" data-finished="merged">%d merged</span></p>`, m)
	}
	return `<div class="mc-finished"><h3>Finished today</h3>` + chips + `<p class="mc-sub">Details are in <a href="` + esc(HistoryLink(d.opt.Only)) + `">Run history</a>.</p></div>`
}
