package dashboard

// #1713: working process evidence for the operator's Fleet page. Two sibling
// drivers, each a real child process (this test binary) with a Talos home and a
// checkout of its own, publish lane records through the real share, which is
// found from HOME alone. The served page, read as the authorized local operator,
// says what each lane recorded; a stage change shows; when one sibling exits its
// card goes and the other keeps its fields. No network, no agent and no account:
// the names below are labels in a record.

import (
	"bufio"
	"encoding/json"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const operatorLaneEnv = "OPERATOR_LANE_SPEC"

type operatorSpec struct {
	State string
	Lane  FleetLane
	// Provider and model ride beside the lane: FleetLane keeps them out of
	// its JSON (the lane file stays in the v0.29.0 keys).
	Provider, Model string
}

// operatorNext is one "next" line: the lane and its provider and model.
type operatorNext struct {
	Lane            FleetLane
	Provider, Model string
}

func withLaunchFacts(lane FleetLane, provider, model string) FleetLane {
	lane.Provider, lane.Model = provider, model
	return lane
}

// TestOperatorLaneDriver is one sibling driver. It publishes its lane, then
// follows the lines it is given: "next <json lane>" ends the stage as a driver
// does (clears its record) and publishes the next one with a fresh writer;
// "clear" ends cleanly; anything else is a crash that leaves its record behind.
func TestOperatorLaneDriver(t *testing.T) {
	raw := os.Getenv(operatorLaneEnv)
	if raw == "" {
		t.Skip("only the operator trial starts it")
	}
	var spec operatorSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		os.Exit(2)
	}
	share := FleetDirFrom(os.Environ())
	publish := func(w *FleetWriter, lane FleetLane) *FleetWriter {
		lane.StartedAt = time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		if w != nil {
			_ = w.ClearFleet(spec.Lane.Worktree)
		}
		w = NewFleetWriter(spec.State, share)
		if err := w.PublishFleet(lane); err != nil {
			os.Stdout.WriteString("failed " + err.Error() + "\n")
			os.Exit(2)
		}
		os.Stdout.WriteString("ready\n")
		return w
	}
	w := publish(nil, withLaunchFacts(spec.Lane, spec.Provider, spec.Model))
	in := bufio.NewReader(os.Stdin)
	for {
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if next, ok := strings.CutPrefix(line, "next "); ok {
			var lane operatorNext
			if json.Unmarshal([]byte(next), &lane) != nil {
				os.Exit(2)
			}
			w = publish(w, withLaunchFacts(lane.Lane, lane.Provider, lane.Model))
			continue
		}
		if line == "clear" {
			_ = w.ClearFleet(spec.Lane.Worktree)
			os.Exit(0)
		}
		os.Exit(3) // a crash: the record stays behind
	}
}

type operatorDriver struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	done   chan struct{}
}

func startOperatorDriver(t *testing.T, home string, spec operatorSpec) *operatorDriver {
	t.Helper()
	spec.Provider, spec.Model = spec.Lane.Provider, spec.Lane.Model
	raw, _ := json.Marshal(spec)
	cmd := exec.Command(os.Args[0], "-test.run=^TestOperatorLaneDriver$")
	// Its own Talos home, the machine's HOME: the share is found as a run finds it.
	cmd.Env = []string{"HOME=" + home, "TALOS_HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", operatorLaneEnv + "=" + string(raw)}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	d := &operatorDriver{t: t, cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout), done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(d.done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); stdin.Close(); <-d.done })
	d.ready()
	return d
}

func (d *operatorDriver) ready() {
	d.t.Helper()
	if line, _ := d.stdout.ReadString('\n'); line != "ready\n" {
		d.t.Fatalf("driver: %q", line)
	}
}

func (d *operatorDriver) next(lane FleetLane) {
	d.t.Helper()
	raw, _ := json.Marshal(operatorNext{Lane: lane, Provider: lane.Provider, Model: lane.Model})
	io.WriteString(d.stdin, "next "+string(raw)+"\n")
	d.ready()
}

func (d *operatorDriver) exit(how string) {
	d.t.Helper()
	io.WriteString(d.stdin, how+"\n")
	select {
	case <-d.done:
	case <-time.After(20 * time.Second):
		d.t.Fatal("driver did not exit")
	}
}

func TestOperatorFleetShowsSiblingLanes1713(t *testing.T) {
	f := newLiveFixture(t)
	clone := func(parent, name string) (string, string) {
		repo := filepath.Join(parent, name)
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		return repo, filepath.Join(repo, ".git", "talos")
	}
	away, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// One sibling is a project of this dashboard, in a checkout under its home;
	// the other is a repository the dashboard does not list, in another place.
	repoA, stateA := clone(away, "visiting-clone")
	repoB, stateB := clone(f.home, "widget-clone")
	a := startOperatorDriver(t, f.home, operatorSpec{State: stateA, Lane: FleetLane{Repo: "acme/visiting", Worktree: repoA, Stage: "developer", Issue: 31, PR: 12,
		Runner: "claude", Profile: "work", Provider: "anthropic", Model: "model-a1"}})
	b := startOperatorDriver(t, f.home, operatorSpec{State: stateB, Lane: FleetLane{Repo: "acme/widget", Worktree: repoB, Stage: "qa", Issue: 42,
		Runner: "claude", Provider: "anthropic", Model: "model-b1"}})
	origin, client := f.serve(true)

	card := func(issue string) string {
		page, _ := f.ask(client, "GET", origin+"/", 200, "", nil)
		for _, c := range servedCard.FindAllString(lanesPanel(t, page), -1) {
			if strings.Contains(c, ` data-issue="`+issue+`"`) {
				return c
			}
		}
		return ""
	}
	cardWith := func(what, issue string, texts ...string) string {
		t.Helper()
		var got string
		waitFor(t, what, func() bool {
			got = card(issue)
			for _, text := range texts {
				if !strings.Contains(got, text) {
					return false
				}
			}
			return got != ""
		})
		return got
	}
	fact := func(kind, value string) string { return `data-fact="` + kind + `">` + html.EscapeString(value) + `<` }

	// Both lanes, with what each recorded and nothing it did not.
	one := cardWith("the visiting lane", "31", fact("runner", "claude"))
	for _, want := range []string{fact("checkout", repoA), fact("pr", "PR #12"), fact("profile", "profile work"), fact("provider", "anthropic"), fact("model", "model-a1"), "acme/visiting · Build"} {
		if !strings.Contains(one, want) {
			t.Errorf("visiting lane lacks %q\n%s", want, one)
		}
	}
	two := cardWith("the project's lane", "42", fact("runner", "claude"))
	for _, want := range []string{fact("checkout", "~/widget-clone"), fact("provider", "anthropic"), fact("model", "model-b1"), "acme/widget · QA"} {
		if !strings.Contains(two, want) {
			t.Errorf("project lane lacks %q\n%s", want, two)
		}
	}
	if strings.Contains(two, `data-fact="pr"`) || strings.Contains(two, `data-fact="profile"`) || strings.Contains(two, f.home+"/widget-clone") {
		t.Errorf("the second lane shows what it did not record, or an unabbreviated checkout\n%s", two)
	}

	// A stage change is the next record of the same process: the card follows.
	a.next(FleetLane{Repo: "acme/visiting", Worktree: repoA, Stage: "qa", Issue: 31, PR: 12, Runner: "claude", Profile: "work", Provider: "anthropic", Model: "model-a2"})
	one = cardWith("the stage change", "31", "acme/visiting · QA", fact("model", "model-a2"))
	if strings.Contains(one, "model-a1") || !strings.Contains(one, fact("runner", "claude")) || !strings.Contains(one, fact("pr", "PR #12")) {
		t.Errorf("after the change\n%s", one)
	}

	// A sibling that crashes drops out; the other keeps what it recorded.
	b.exit("crash")
	waitFor(t, "the crashed sibling's card to go", func() bool { return card("42") == "" })
	if left := card("31"); !strings.Contains(left, fact("runner", "claude")) || !strings.Contains(left, fact("model", "model-a2")) || !strings.Contains(left, fact("checkout", repoA)) {
		t.Errorf("the other lane after its sibling ended\n%s", left)
	}

	// And one that ends cleanly leaves no card.
	a.exit("clear")
	waitFor(t, "the last card to go", func() bool { return card("31") == "" })
}
