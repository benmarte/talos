package mission

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// PublicProject is everything that somebody without an account may learn about
// one shared project. It is filled field by field from the private facts: a new
// private fact stays private until somebody adds it here. It has numbers and one
// name, which the owner chose, and no text of a repository, an issue, a journal
// or a setting.
type PublicProject struct {
	Name    string        `json:"name"`
	Address string        `json:"address"` // its page
	Working bool          `json:"working"`
	Merged  [7]int        `json:"merged"`           // a day each, today last
	Detail  *PublicDetail `json:"detail,omitempty"` // only if the owner shares the stages too
}

// PublicDetail is how far the changes in progress are. Steps and Done are
// indexed like publicNames; Order is publicNames in the order the project runs
// them. Order and Done are set only while a change is counted, so the stamp of
// an idle card does not follow its settings.
type PublicDetail struct {
	Changes int               `json:"changes"`
	Steps   [publicSteps]bool `json:"steps"` // where at least one of them is
	Order   [publicSteps]int  `json:"order"`
	Done    [publicSteps]bool `json:"done"` // finished in this round by every change that is furthest
}

// PublicFleet is one projection. Its totals count the shared projects only.
type PublicFleet struct {
	Projects []PublicProject `json:"projects"`
	// Updated is the clock in steps of five minutes and nothing else: a finer
	// time would say when something happened that is not shown.
	Updated string `json:"updated"`
	now     time.Time
}

// PublicEntry binds a shared project to its registered checkout.
type PublicEntry struct {
	Slug, Name, Address string
	Stages              bool
	Entry               Entry
}

const publicSteps = 5

var publicNames = [publicSteps]string{"Plan", "Build", "QA", "Review", "Merge"}

// publicStep puts a stage under one of the five names, as a lane card does
// (steps), whatever a project calls its own. A stage that is not known counts as
// building and is never named.
func publicStep(stage string) int {
	if at := stepOf(stage); at >= 0 {
		return at
	}
	return 1
}

// order is Order when it names each step once, else publicNames' own order.
func (d *PublicDetail) order() [publicSteps]int {
	seen := 0
	for _, j := range d.Order {
		if j >= 0 && j < publicSteps {
			seen |= 1 << j
		}
	}
	if seen != 1<<publicSteps-1 {
		return [publicSteps]int{0, 1, 2, 3, 4}
	}
	return d.Order
}

// Publish reads only the given projects. Others are not opened, listed or
// counted, so nothing here can tell that they exist.
func Publish(ctx context.Context, home string, env []string, now time.Time, approved []PublicEntry) *PublicFleet {
	now = now.UTC()
	entries := make(map[string]Entry, len(approved))
	for _, a := range approved {
		entries[a.Slug] = Entry{Root: a.Entry.Root, Config: a.Entry.Config}
	}
	deck := Build(ctx, Options{Home: home, Env: env, Now: now, Remote: true, Live: true, Entries: entries})
	loaded := make(map[string]*project, len(deck.projects))
	for _, p := range deck.projects {
		loaded[p.slug] = p
	}
	fleet := &PublicFleet{Updated: now.Truncate(5*time.Minute).Format("15:04") + " UTC", now: now, Projects: []PublicProject{}}
	for _, a := range approved {
		one := PublicProject{Name: a.Name, Address: a.Address}
		if a.Stages {
			one.Detail = &PublicDetail{}
		}
		if p := loaded[a.Slug]; p != nil {
			one.Working = p.Running || slices.ContainsFunc(deck.loose, func(l looseRun) bool {
				if l.p.slug != a.Slug || l.run == nil {
					return l.p.slug == a.Slug
				}
				key, _, _ := doing(l.run)
				return key != "idle"
			})
			order, furthest := p.stepOrder(), -1
			for _, i := range p.issues {
				if at := day(i.mergedAt, now) - 23; !i.mergedAt.IsZero() && at >= 0 && at < 7 {
					one.Merged[at]++
				}
				if one.Detail != nil && i.inflight && !i.stuck && !i.merged {
					step := publicStep(i.stage)
					one.Detail.Changes++
					one.Detail.Steps[step] = true
					done := i.finished()
					switch place := slices.Index(order[:], step); {
					case place > furthest:
						furthest, one.Detail.Done = place, done
					case place == furthest:
						for k := range done {
							one.Detail.Done[k] = one.Detail.Done[k] && done[k]
						}
					}
				}
			}
			if one.Detail != nil && one.Detail.Changes > 0 {
				one.Detail.Order = order
			}
		}
		fleet.Projects = append(fleet.Projects, one)
	}
	slices.SortStableFunc(fleet.Projects, func(a, b PublicProject) int { return strings.Compare(a.Name, b.Name) })
	return fleet
}

// Only returns the projection of one project, or nil.
func (f *PublicFleet) Only(address string) *PublicFleet {
	for _, p := range f.Projects {
		if p.Address == address {
			return &PublicFleet{Updated: f.Updated, now: f.now, Projects: []PublicProject{p}}
		}
	}
	return nil
}

func (d *PublicDetail) html() string {
	at, order := -1, d.order()
	for _, i := range order {
		if d.Steps[i] {
			at = i // the one that is furthest
		}
	}
	if at < 0 {
		return ""
	}
	where := "In " + strings.ToLower(publicNames[at])
	if publicNames[at] == "QA" {
		where = "In QA"
	}
	if d.Changes > 1 {
		where = "The furthest is i" + where[1:]
	}
	done := percentDone(d.Done)
	var track strings.Builder
	for _, i := range order {
		class, now := "", ""
		if i == at {
			class, now = ` class="at"`, ` aria-current="step"`
		} else if d.Done[i] {
			class = ` class="done"`
		}
		fmt.Fprintf(&track, `<span%s%s><i></i>%s</span>`, class, now, publicNames[i])
	}
	return `<div class="px-now">` + ring(64, 26, 5, float64(done), fmt.Sprintf("%d percent of the steps are done", done), fmt.Sprintf("%d%%", done)) +
		`<p><b>` + plural(d.Changes, "change") + ` in progress</b><small>` + where + `</small></p></div><div class="px-track">` + track.String() + `</div>`
}

// rest is what an idle card shows in place of the stages: that nothing is under
// way, when the last of the merges it already counts was, and that the next
// change starts by itself. It tells nothing that the card does not show anyway.
func (f *PublicFleet) rest(merged [7]int) string {
	last := "No merge in the last 7 days"
	for i := 6; i >= 0; i-- {
		if merged[i] == 0 {
			continue
		}
		switch i {
		case 6:
			last = "Last merge today"
		case 5:
			last = "Last merge yesterday"
		default:
			last = "Last merge on " + f.now.AddDate(0, 0, i-6).Weekday().String()
		}
		break
	}
	return `<div class="px-now">` + ring(64, 26, 5, 0, "No change in progress", "–") + `<p><b>No change in progress</b><small>` + last +
		`</small></p></div><div class="px-rest"><i></i><span>The next change starts by itself.</span></div>`
}

func (f *PublicFleet) bars(merged [7]int) string {
	most := max(3, slices.Max(merged[:]))
	var out strings.Builder
	for i, n := range merged {
		day := f.now.AddDate(0, 0, i-6).Weekday().String()
		fmt.Fprintf(&out, `<li title="%s: %d merged"><i%s style="height:%dpx"></i><span aria-hidden="true">%s</span><span class="mc-sr">%s: %d</span></li>`, day, n, show(n > 0, ` class="on"`), max(4, 44*n/most), day[:1], day, n)
	}
	return `<ul class="px-bars" aria-label="Merged each day">` + out.String() + `</ul>`
}

func (f *PublicFleet) card(p *PublicProject, single bool) string {
	state := "Idle"
	if p.Working {
		state = "Working"
	}
	name := esc(p.Name)
	if !single {
		name = `<a href="` + esc(p.Address) + `">` + name + `</a>`
	}
	detail := ""
	if p.Detail != nil {
		detail = p.Detail.html()
	}
	if detail == "" && !p.Working {
		detail = f.rest(p.Merged)
	}
	return fmt.Sprintf(`<article class="px-card" data-project="%s" data-state="%s"><header><h2>%s</h2><span class="px-state">%s</span></header>%s<footer><p><b>%d</b><span>merged in 7 days</span><small>Updated %s</small></p>%s</footer></article>`,
		esc(p.Name), strings.ToLower(state), name, state, detail, sum(p.Merged[:]), f.Updated, f.bars(p.Merged))
}

func publicTile(key, label, value, note string) string {
	return `<article class="px-tile" data-kpi="` + key + `"><span>` + label + `</span><p><b>` + value + `</b><small>` + note + `</small></p></article>`
}

// HTML draws a projection. It sees nothing but f. single is the page of one
// project, and below comes after the cards.
func (f *PublicFleet) HTML(single bool, below string) string {
	working, merged, changes := 0, 0, 0
	told := true // every project that is at work shares its stages
	for _, p := range f.Projects {
		merged += sum(p.Merged[:])
		if p.Working {
			working++
			told = told && p.Detail != nil
		}
		if p.Detail != nil {
			changes += p.Detail.Changes
		}
	}
	title, lead := "What we are building now", "Live progress for the projects their owner chose to share."
	if single && len(f.Projects) == 1 {
		title, lead = f.Projects[0].Name, "Live progress of a project that its owner chose to share."
	}
	page := part("hero", "px-hero", `<h1>`+esc(title)+`</h1><p>`+lead+`</p>`)
	if !single {
		note, across := "", ""
		if working > 0 && told && changes > 0 {
			note = plural(changes, "change") + " in progress"
		}
		if len(f.Projects) > 1 {
			across = "across " + show(len(f.Projects) == 2, "both projects") + show(len(f.Projects) > 2, fmt.Sprintf("all %d projects", len(f.Projects)))
		}
		page += part("kpis", "px-tiles", publicTile("shared", "Shared projects", fmt.Sprint(len(f.Projects)), "")+
			publicTile("working", "Working now", fmt.Sprint(working), note)+
			publicTile("merged", "Merged, 7 days", fmt.Sprint(merged), across))
	}
	var cards strings.Builder
	for i := range f.Projects {
		cards.WriteString(f.card(&f.Projects[i], single))
	}
	if cards.Len() == 0 {
		page = part("hero", "px-hero", `<h1>`+esc(title)+`</h1><p>Nothing is shared at the moment.</p>`) +
			part("projects", "px-none", `<h2>No project is shared yet</h2><p>When the owner shares a project, its progress shows here by itself.</p>`)
	} else {
		page += part("projects", "px-cards"+show(single, " single"), cards.String())
	}
	return `<main class="px-main">` + page + below + `<p class="px-foot">Shared by the project owner. Names, progress and merge counts only.</p></main>`
}
