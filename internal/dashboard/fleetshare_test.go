package dashboard

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFleetDirResolution(t *testing.T) {
	env := func(pairs ...string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			for i := 0; i+1 < len(pairs); i += 2 {
				if pairs[i] == name {
					return pairs[i+1], true
				}
			}
			return "", false
		}
	}
	for want, lookup := range map[string]func(string) (string, bool){
		"/u/.local/state/talos/fleet": env("HOME", "/u", "TALOS_HOME", "/elsewhere"),
		"/share":                      env("HOME", "/u", "TALOS_FLEET_DIR", "/share/"),
		"":                            env("HOME", "/u", "TALOS_FLEET_DIR", "off"),
	} {
		if got := FleetDir(lookup); got != want {
			t.Errorf("FleetDir = %q, want %q", got, want)
		}
	}
	for _, lookup := range []func(string) (string, bool){env("HOME", "/u", "TALOS_FLEET_DIR", ""),
		env("HOME", "/u", "TALOS_FLEET_DIR", "relative"), env("HOME", "relative"), env("HOME", "/"), env()} {
		if got := FleetDir(lookup); got != "" {
			t.Errorf("FleetDir = %q, want none", got)
		}
	}
	if got := FleetDirFrom([]string{"HOME=/a", "TALOS_FLEET_DIR=/x", "TALOS_FLEET_DIR=off"}); got != "" {
		t.Errorf("the last assignment does not win: %q", got)
	}
}

// TestFleetHelperProcess is one driver of TestFleetShareAcrossHomes, run as a
// child process so that each lane has a process of its own.
func TestFleetHelperProcess(t *testing.T) {
	spec := os.Getenv("FLEET_HELPER_LANE")
	if spec == "" {
		t.Skip("helper only")
	}
	var lane FleetLane
	if err := json.Unmarshal([]byte(spec), &lane); err != nil {
		os.Exit(2)
	}
	lane.StartedAt = time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	w := NewFleetWriter(os.Getenv("FLEET_HELPER_STATE"), FleetDirFrom(os.Environ()))
	if err := w.PublishFleet(lane); err != nil {
		os.Stdout.WriteString("failed " + err.Error() + "\n")
		os.Exit(2)
	}
	os.Stdout.WriteString("ready\n")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) == "clear" {
		_ = w.ClearFleet(lane.Worktree)
		os.Exit(0)
	}
	os.Exit(3) // a crash: the record stays behind
}

type fleetDriver struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

func startDriver(t *testing.T, env []string, state string, lane FleetLane) *fleetDriver {
	t.Helper()
	spec, _ := json.Marshal(lane)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetHelperProcess$")
	cmd.Env = append(env, "FLEET_HELPER_LANE="+string(spec), "FLEET_HELPER_STATE="+state)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(stdout).ReadString('\n')
	if line != "ready\n" {
		t.Fatalf("driver for issue %d: %q", lane.Issue, line)
	}
	d := &fleetDriver{cmd: cmd, stdin: stdin}
	t.Cleanup(func() { d.stdin.Close(); _ = d.cmd.Wait() })
	return d
}

func (d *fleetDriver) end(t *testing.T, how string) {
	t.Helper()
	io.WriteString(d.stdin, how+"\n")
	d.stdin.Close()
	_ = d.cmd.Wait()
}

// #1713: drivers of two clones of one repository and of another repository,
// each with its own TALOS_HOME and checkout, show on one dashboard exactly
// once with no TALOS_FLEET_DIR anywhere. A finished lane leaves; a crashed one
// drops out at once and the next publisher removes its record. A driver that
// opts out stays out, a malformed record is ignored, and nothing is written
// under any home but the share itself.
func TestFleetShareAcrossHomes(t *testing.T) {
	home := t.TempDir()
	base := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	share := FleetDirFrom(base)
	checkoutOf := func(name string) (string, string) {
		repo := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		return repo, filepath.Join(repo, ".git", "talos")
	}
	lane := func(repo, worktree string, issue int, profile string) FleetLane {
		return FleetLane{Repo: repo, Worktree: worktree, Stage: "developer", Issue: issue, Runner: "custom", Profile: profile}
	}
	repoA, stateA := checkoutOf("clone-a")
	repoB, stateB := checkoutOf("clone-b")
	repoC, stateC := checkoutOf("other")
	envFor := func(talosHome string) []string { return append(slices.Clone(base), "TALOS_HOME="+talosHome) }
	a := startDriver(t, envFor(t.TempDir()), stateA, lane("acme/widget", repoA, 1, "openai"))
	b := startDriver(t, envFor(t.TempDir()), stateB, lane("acme/widget", repoB, 2, ""))
	c := startDriver(t, envFor(t.TempDir()), stateC, lane("acme/other", repoC, 3, "claude"))
	repoD, stateD := checkoutOf("isolated")
	startDriver(t, append(envFor(t.TempDir()), "TALOS_FLEET_DIR=off"), stateD, lane("acme/hidden", repoD, 4, ""))
	writeFleetFile(t, filepath.Join(share, "lane-999999.json"), `{"slug":"x"`)

	var feed fleetFeed
	feed.configure(repoA, map[string]string{"HOME": home, "TALOS_HOME": t.TempDir()}, "acme/widget")
	issues := func() []int {
		var got []int
		for _, row := range feed.source.snapshot(t.Context(), time.Now()) {
			got = append(got, row.Issue)
		}
		return got
	}
	if got := issues(); !slices.Equal(got, []int{3, 1, 2}) {
		t.Fatalf("lanes shown: %v", got)
	}
	rows := feed.source.snapshot(t.Context(), time.Now())
	if rows[1].Profile != "openai" || rows[2].Profile != "" {
		t.Errorf("live identity: %+v", rows)
	}

	a.end(t, "clear")
	if got := issues(); !slices.Equal(got, []int{3, 2}) {
		t.Fatalf("after a finished lane: %v", got)
	}
	crashed := filepath.Join(share, laneFilename(b.cmd.Process.Pid))
	b.end(t, "crash")
	if got := issues(); !slices.Equal(got, []int{3}) {
		t.Fatalf("after a crash: %v", got)
	}
	if _, err := os.Stat(crashed); err != nil {
		t.Fatalf("the crash should leave its record for the next writer: %v", err)
	}
	repoE, stateE := checkoutOf("next")
	startDriver(t, envFor(t.TempDir()), stateE, lane("acme/widget", repoE, 5, ""))
	if _, err := os.Stat(crashed); !os.IsNotExist(err) {
		t.Errorf("the crashed record was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(share, "lane-999999.json")); err != nil {
		t.Errorf("a malformed record was removed: %v", err)
	}
	if got := issues(); !slices.Equal(got, []int{3, 5}) {
		t.Fatalf("after the next start: %v", got)
	}
	c.end(t, "clear")

	var written []string
	filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			written = append(written, path)
		}
		return nil
	})
	for _, path := range written {
		if filepath.Dir(path) != share {
			t.Errorf("written outside the share: %s", path)
		}
	}
}
