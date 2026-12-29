package mission

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #1713: an operator's Fleet and project cards say which lane, checkout, pull
// request, profile, runner, provider and model a lane runs, as the lane itself
// recorded them. What it did not record leaves no pill, and no other page says
// any of it.

// factLane writes the record of one live lane of this process, as the driver's
// writer does, with only the fields given.
func factLane(t *testing.T, o Options, tree, extra string) {
	t.Helper()
	ts, began := o.Now.Add(-time.Minute).Format(time.RFC3339), o.Now.Add(-18*time.Minute).Format(time.RFC3339)
	put(t, filepath.Join(o.State, "lanes", filepath.Base(tree)+".json"),
		fmt.Sprintf(`{"issue":9,"role":"developer","pid":%d,"worktree":%q,"ts":%q,"stage_start":%q%s}`, os.Getpid(), tree, ts, began, extra))
}

// factLaunch writes the provider and model of that lane beside its record, as
// the driver's writer does: the lane file itself keeps the v0.29.0 keys.
func factLaunch(t *testing.T, o Options, tree, provider, model string) {
	t.Helper()
	began := o.Now.Add(-18 * time.Minute).Format(time.RFC3339)
	put(t, filepath.Join(o.State, "lanes", filepath.Base(tree)+".launch"),
		fmt.Sprintf(`{"slug":%q,"worktree":%q,"issue":9,"pid":%d,"stage_start":%q,"provider":%q,"model":%q}`, o.Only, tree, os.Getpid(), began, provider, model))
}

func TestLocalLaneCardSaysWhatItRecorded1713(t *testing.T) {
	o := fixture(t)
	o.Writable = true
	tree := o.Root + "-lane-3"
	factLane(t, o, tree, `,"pr":77,"runner":"claude","profile":"work"`)
	factLaunch(t, o, tree, "anthropic", "claude-sonnet-5-5")
	for name, o := range map[string]Options{"project": o, "fleet": func() Options {
		f := o
		f.Entries, f.Only = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}, ""
		return f
	}()} {
		t.Run(name, func(t *testing.T) {
			d := Build(t.Context(), o)
			page := d.Dashboard()
			number := "lane 3"
			if o.Only == "" {
				page, number = d.Fleet(""), "lane 1" // a fleet counts its cards
			}
			lanes := panel(t, page)
			wants(t, lanes, 1, `<p class="mc-pills" data-lane-facts>`, `data-fact="lane">`+number+`<`, `data-fact="checkout">~/repo-lane-3<`,
				`data-fact="pr">PR #77<`, `data-fact="profile">profile work<`, `data-fact="runner">claude<`,
				`data-fact="provider">anthropic<`, `data-fact="model">claude-sonnet-5-5<`,
				"<b>#9</b>", `data-progress=`, "acme/repo · Build", "<ol class=\"mc-stages\">")
			lacks(t, lanes, o.Root, "session default")
		})
	}
}

func TestLocalLaneCardOmitsWhatItDidNotRecord1713(t *testing.T) {
	o := fixture(t)
	o.Writable = true
	// A launch that named only its runner, and a lane of an older Talos that
	// recorded nothing: the project's configured profile, runner and model are
	// not stood in for them.
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), `{"agents":{"profile":"configured-profile","runner":"codex","model":"configured-model"}}`)
	factLane(t, o, o.Root+"-lane-1", `,"runner":"claude"`)
	lanes := panel(t, Build(t.Context(), o).Dashboard())
	wants(t, lanes, 1, `data-fact="lane">lane 1<`, `data-fact="checkout">~/repo-lane-1<`, `data-fact="runner">claude<`)
	lacks(t, lanes, `data-fact="pr"`, `data-fact="profile"`, `data-fact="provider"`, `data-fact="model"`, "configured-", "codex", "session default")

	// A launch file of another dispatch (another stage start) says nothing.
	o = fixture(t)
	o.Writable = true
	factLane(t, o, o.Root+"-lane-4", `,"runner":"claude"`)
	put(t, filepath.Join(o.State, "lanes", "repo-lane-4.launch"), fmt.Sprintf(`{"slug":%q,"worktree":%q,"issue":9,"pid":%d,"stage_start":"2020-01-01T00:00:00Z","provider":"stale-provider","model":"stale-model"}`, o.Only, o.Root+"-lane-4", os.Getpid()))
	lanes = panel(t, Build(t.Context(), o).Dashboard())
	wants(t, lanes, 1, `data-fact="runner">claude<`)
	lacks(t, lanes, `data-fact="provider"`, `data-fact="model"`, "stale-")

	o = fixture(t)
	o.Writable = true
	factLane(t, o, o.Root+"-lane-2", "")
	lanes = panel(t, Build(t.Context(), o).Dashboard())
	wants(t, lanes, 1, `data-fact="lane">lane 2<`, `data-fact="checkout">~/repo-lane-2<`)
	lacks(t, lanes, `data-fact="pr"`, `data-fact="profile"`, `data-fact="runner"`, `data-fact="provider"`, `data-fact="model"`)
}

func TestVisitingLaneCardSaysWhatItRecorded1713(t *testing.T) {
	o := fixture(t)
	o.Writable, o.Only, o.Root, o.State = true, "", "", ""
	other := "/srv/other-home/clone-2"
	o.Shared = []SharedLane{{Repo: "acme/visitor", Worktree: other, Issue: 31, Stage: "qa", PID: os.Getpid(), PR: 12, Runner: "codex", Profile: "openai",
		Provider: "openai", Model: "gpt-5.1", StartedAt: "2026-12-07T11:40:00Z", UpdatedAt: "2026-12-07T11:59:00Z"},
		{Repo: "acme/visitor", Worktree: "/srv/other-home/bare", Issue: 32, Stage: "developer", PID: os.Getpid(), Runner: "claude",
			StartedAt: "2026-12-07T11:40:00Z", UpdatedAt: "2026-12-07T11:59:00Z"}}
	lanes := panel(t, Build(t.Context(), o).Fleet(""))
	wants(t, lanes, 2, `data-fact="checkout">/srv/other-home/bare<`, `data-fact="checkout">/srv/other-home/clone-2<`,
		`data-fact="pr">PR #12<`, `data-fact="profile">profile openai<`, `data-fact="runner">codex<`, `data-fact="provider">openai<`, `data-fact="model">gpt-5.1<`,
		`data-fact="runner">claude<`)
	// The lane that recorded only a runner says only that.
	_, second, _ := strings.Cut(lanes, `data-issue="32"`)
	second, _, _ = strings.Cut(second, "</article>")
	lacks(t, second, `data-fact="pr"`, `data-fact="profile"`, `data-fact="provider"`, `data-fact="model"`)

	// Every value is escaped, and what is not a plain word or path is left out.
	o.Shared = []SharedLane{{Repo: "acme/visitor", Worktree: "/srv/<i>x</i>&y", Issue: 33, Stage: "qa", PID: os.Getpid(), Runner: `<b>claude</b>`,
		Profile: `a"b`, Provider: "x y", Model: "m\x00", StartedAt: "2026-12-07T11:40:00Z", UpdatedAt: "2026-12-07T11:59:00Z"}}
	lanes = panel(t, Build(t.Context(), o).Fleet(""))
	wants(t, lanes, 1, `data-fact="checkout">/srv/&lt;i&gt;x&lt;/i&gt;&amp;y<`)
	lacks(t, lanes, "<i>x", "<b>claude", `data-fact="runner"`, `data-fact="profile"`, `data-fact="provider"`, `data-fact="model"`)
}

// Only the operator's page says it. A page that only shows, a remote page and a
// saved page carry none of it, the checkout included.
func TestLaneFactsStayOffOtherPages1713(t *testing.T) {
	o := fixture(t)
	o.Writable = true
	tree := o.Root + "-lane-3"
	factLane(t, o, tree, `,"pr":77,"runner":"zeta-runner","profile":"zeta-profile"`)
	factLaunch(t, o, tree, "zeta-provider", "zeta-model-1")
	o.Shared = []SharedLane{{Repo: o.Only, Worktree: tree, Issue: 9, Stage: "developer", PID: os.Getpid(), PR: 77, Runner: "zeta-runner", Profile: "zeta-profile",
		Provider: "zeta-provider", Model: "zeta-model-1", StartedAt: o.Now.Add(-18 * time.Minute).Format(time.RFC3339), UpdatedAt: o.Now.Add(-time.Minute).Format(time.RFC3339)}}
	fleet := o
	fleet.Entries, fleet.Only = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}, ""
	visiting := fleet
	visiting.Shared = []SharedLane{{Repo: "acme/visitor", Worktree: "/srv/other-home/clone-2", Issue: 31, Stage: "qa", PID: os.Getpid(), PR: 12, Runner: "omega-runner",
		Profile: "omega-profile", Provider: "omega-provider", Model: "omega-model-2", StartedAt: "2026-12-07T11:40:00Z", UpdatedAt: "2026-12-07T11:59:00Z"}}
	set := map[string]func(*Options){
		"read-only": func(o *Options) { o.Writable = false },
		"remote":    func(o *Options) { o.Remote = true },
		"saved":     func(o *Options) { o.Live, o.Writable = false, false },
	}
	// Other panels use data-fact for their own facts; the lane facts' kinds and values must not appear.
	secrets := []string{"data-lane-facts", `data-fact="lane"`, `data-fact="checkout"`, `data-fact="pr"`, `data-fact="profile"`, `data-fact="runner"`,
		`data-fact="provider"`, `data-fact="model"`, "repo-lane-3", "other-home", "zeta-", "omega-", "PR #77", "PR #12"}
	for name, change := range set {
		t.Run(name, func(t *testing.T) {
			for _, o := range []Options{o, fleet, visiting} {
				change(&o)
				d := Build(t.Context(), o)
				page := d.Dashboard()
				if o.Only == "" {
					page = d.Fleet("")
				}
				lacks(t, page, secrets...)
			}
		})
	}
	// The same pages, for the operator, do say it.
	wants(t, panel(t, Build(t.Context(), fleet).Fleet("")), 1, `data-fact="runner">zeta-runner<`)
	wants(t, panel(t, Build(t.Context(), visiting).Fleet("")), 2, `data-fact="runner">omega-runner<`, `data-fact="runner">zeta-runner<`)
}
