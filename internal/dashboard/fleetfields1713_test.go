package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The v0.29.0 reader (scripts/talos_fleet.py) takes a record only when its
// keys are within this set; the 8d17163d reader decodes the same names strictly.
var legacyLaneKeys = map[string]bool{
	"pid": true, "worktree": true, "role": true, "issue": true, "pr": true,
	"stage_start": true, "ts": true, "slug": true, "profile": true, "runner": true,
}

func fileKeys(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for k := range raw {
		keys[k] = true
	}
	return keys
}

// The strict field list of the reader before provider and model existed.
func oldClientReads(t *testing.T, path string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s string
	var n int
	return decodeFields(data, map[string]any{"slug": &s, "worktree": &s, "pid": &n, "role": &s, "issue": &n,
		"pr": &n, "runner": &s, "profile": &s, "ts": &s, "stage_start": &s})
}

// #1713: the provider and model a lane launched with are in a sidecar beside
// its record, for the operator's page. The record itself keeps the keys older
// clients check, and the feeds, which carry no paths or models, stay as they were.
func TestLaneRecordKeepsProviderAndModel1713(t *testing.T) {
	for word, ok := range map[string]bool{"claude-sonnet-5-5": true, "gpt-5.1": true, "anthropic": true, "us.model:v1": true,
		"": false, "has space": false, "a/b": false, "-x": false, "<b>": false, "ghp_" + strings.Repeat("a", 36): false, strings.Repeat("a", 101): false} {
		if FleetWord(word) != ok {
			t.Errorf("FleetWord(%q) = %v", word, !ok)
		}
	}
	repo := filepath.Join(t.TempDir(), "clone")
	state := filepath.Join(t.TempDir(), "talos")
	share := filepath.Join(t.TempDir(), "fleet")
	lane := FleetLane{Repo: "acme/widget", Worktree: repo, Stage: "qa", Issue: 5, PR: 9, Runner: "claude", Profile: "work", Provider: "anthropic", Model: "model-x", StartedAt: time.Now().UTC().Truncate(time.Second).Add(-time.Minute)}
	w := NewFleetWriter(state, share)
	if err := w.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	lanes := filepath.Join(state, "lanes")
	bases := []string{filepath.Join(lanes, projectFilename(repo)), filepath.Join(share, laneFilename(os.Getpid()))}
	for _, base := range bases {
		for key := range fileKeys(t, base) {
			if !legacyLaneKeys[key] {
				t.Errorf("%s: key %q is not one older clients accept", base, key)
			}
		}
		if !oldClientReads(t, base) {
			t.Errorf("%s: the 8d17163d field list does not read it", base)
		}
		if _, err := os.Stat(launchName(base)); err != nil || strings.HasSuffix(launchName(base), ".json") {
			t.Errorf("sidecar of %s: %v", base, err)
		}
	}
	source := fleetSource{state: state, project: "acme/widget", shared: share}
	records := source.records(t.Context(), time.Now())
	if len(records) != 1 || records[0].Provider != "anthropic" || records[0].Model != "model-x" || records[0].PR != 9 {
		t.Fatalf("records %+v", records)
	}
	rows, _ := json.Marshal(source.snapshot(t.Context(), time.Now()))
	for _, word := range []string{"anthropic", "model-x", "provider", "model", repo} {
		if strings.Contains(string(rows), word) {
			t.Errorf("the feed rows name %q: %s", word, rows)
		}
	}

	// A new model rewrites the sidecar alone; the lane file is not touched.
	before, _ := os.Lstat(bases[1])
	sidecar, _ := os.Lstat(launchName(bases[1]))
	lane.Model = "model-y"
	if err := w.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Lstat(bases[1]); !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Error("a model change rewrote the lane file")
	}
	if after, _ := os.Lstat(launchName(bases[1])); os.SameFile(sidecar, after) {
		t.Error("a model change left the sidecar as it was")
	}
	if records = source.records(t.Context(), time.Now()); len(records) != 1 || records[0].Model != "model-y" {
		t.Fatalf("records after the change %+v", records)
	}
	// Repeating what is on disk writes nothing.
	sidecar, _ = os.Lstat(launchName(bases[1]))
	if err := w.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Lstat(launchName(bases[1])); !os.SameFile(sidecar, after) || !after.ModTime().Equal(sidecar.ModTime()) {
		t.Error("an unchanged publication wrote the sidecar")
	}

	// A launch that is not a plain word is refused by the writer's own check.
	bad := lane
	bad.Worktree, bad.Model = filepath.Join(t.TempDir(), "other"), "not a model"
	if err := NewFleetWriter("", share).PublishFleet(bad); err == nil {
		t.Error("a record with a model that is not a plain word was written")
	}

	// Clearing takes the sidecars with the lane files.
	if err := w.ClearFleet(repo); err != nil {
		t.Fatal(err)
	}
	for _, base := range bases {
		for _, name := range []string{base, launchName(base)} {
			if _, err := os.Lstat(name); !os.IsNotExist(err) {
				t.Errorf("%s survived the clear: %v", name, err)
			}
		}
	}
}

func goodLane1713(t *testing.T, dir string) (base, ts, worktree string) {
	t.Helper()
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	worktree = filepath.Join(t.TempDir(), "clone")
	ts = time.Now().UTC().Truncate(time.Second).Add(-time.Minute).Format(time.RFC3339)
	base = filepath.Join(dir, laneFilename(os.Getpid()))
	writeFleetFile(t, base, fmt.Sprintf(`{"slug":"acme/widget","worktree":%q,"pid":%d,"issue":5,"role":"qa","stage_start":%q,"ts":%q}`, worktree, os.Getpid(), ts, ts))
	return base, ts, worktree
}

// An older client's record has no sidecar: the lane is read, nothing is said
// about its provider or model.
func TestOldLaneRecordHasNoProviderOrModel1713(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	goodLane1713(t, dir)
	records := fleetSource{shared: dir}.records(t.Context(), time.Now())
	if len(records) != 1 || records[0].Issue != 5 || records[0].Provider != "" || records[0].Model != "" {
		t.Fatalf("records %+v", records)
	}
}

// A sidecar counts only for the exact dispatch it names; one that is stale,
// foreign or malformed never drops the lane.
func TestLaunchSidecarMustNameThisDispatch1713(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	base, ts, worktree := goodLane1713(t, dir)
	good := fmt.Sprintf(`{"slug":"acme/widget","worktree":%q,"issue":5,"pid":%d,"stage_start":%q,"provider":"anthropic","model":"model-x"}`, worktree, os.Getpid(), ts)
	read := func() laneRecord {
		t.Helper()
		records := fleetSource{shared: dir}.records(t.Context(), time.Now())
		if len(records) != 1 || records[0].Issue != 5 {
			t.Fatalf("the lane was dropped: %+v", records)
		}
		return records[0]
	}
	side := launchName(base)
	writeFleetFile(t, side, good)
	if r := read(); r.Provider != "anthropic" || r.Model != "model-x" {
		t.Fatalf("a matching sidecar was not used: %+v", r)
	}
	other := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute).Format(time.RFC3339)
	for name, raw := range map[string]string{
		"pid":          strings.Replace(good, fmt.Sprintf(`"pid":%d`, os.Getpid()), `"pid":1`, 1),
		"stage start":  strings.Replace(good, ts, other, 1),
		"checkout":     strings.Replace(good, worktree, worktree+"-2", 1),
		"issue":        strings.Replace(good, `"issue":5`, `"issue":6`, 1),
		"repository":   strings.Replace(good, "acme/widget", "acme/other", 1),
		"no pid":       strings.Replace(good, fmt.Sprintf(`"pid":%d,`, os.Getpid()), "", 1),
		"no stage":     strings.Replace(good, fmt.Sprintf(`"stage_start":%q,`, ts), "", 1),
		"extra key":    good[:len(good)-1] + `,"token":"x"}`,
		"duplicate":    good[:len(good)-1] + `,"model":"model-z"}`,
		"null":         strings.Replace(good, `"anthropic"`, "null", 1),
		"not a word":   strings.Replace(good, "model-x", "not a model", 1),
		"credential":   strings.Replace(good, "model-x", "ghp_"+strings.Repeat("a", 36), 1),
		"trailing":     good + " {}",
		"not json":     "nope",
		"empty":        "",
		"huge":         strings.Repeat(" ", 16384) + good,
		"invalid utf8": strings.Replace(good, "model-x", "m\xff", 1),
	} {
		writeFleetFile(t, side, raw)
		if r := read(); r.Provider != "" || r.Model != "" {
			t.Errorf("%s: the sidecar was used: %+v", name, r)
		}
	}
	writeFleetFile(t, side, good)
	if err := os.Chmod(side, 0644); err != nil {
		t.Fatal(err)
	}
	if r := read(); r.Provider != "" || r.Model != "" {
		t.Errorf("a sidecar others can read was used: %+v", r)
	}
	if err := os.Remove(side); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, side); err != nil {
		t.Fatal(err)
	}
	if r := read(); r.Provider != "" || r.Model != "" {
		t.Errorf("a symlinked sidecar was used: %+v", r)
	}
}

// Pruning takes the sidecars of lane files that are gone or of dead drivers,
// and no other file; a live neighbour's sidecar stays.
func TestPruneRemovesOnlyOrphanLaunchSidecars1713(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Truncate(time.Second).Add(-time.Minute).Format(time.RFC3339)
	side := func(pid int) string {
		return fmt.Sprintf(`{"slug":"acme/widget","worktree":"/x/%d","issue":5,"pid":%d,"stage_start":%q,"provider":"anthropic"}`, pid, pid, ts)
	}
	record := func(pid int) string {
		return fmt.Sprintf(`{"slug":"acme/widget","worktree":"/x/%d","pid":%d,"issue":5,"role":"qa","stage_start":%q,"ts":%q}`, pid, pid, ts, ts)
	}
	const dead = 2147483000
	live := os.Getppid()
	for name, body := range map[string]string{
		laneFilename(live):                    record(live),
		launchName(laneFilename(live)):        side(live),
		laneFilename(dead):                    record(dead),
		launchName(laneFilename(dead)):        side(dead),
		launchName(laneFilename(2147482000)):  side(2147482000), // no lane file
		"lane-5.launch.json":                  "{}",
		"lane-6.launch":                       "orphan",
		"notes.launch":                        "keep",
		"0123456789ab.launch":                 "keep", // a project name, not this folder's
		"lane-0.launch":                       "keep",
		".lane-" + fmt.Sprint(dead) + ".json": "keep",
	} {
		writeFleetFile(t, filepath.Join(dir, name), body)
	}
	lane := FleetLane{Repo: "acme/widget", Worktree: filepath.Join(t.TempDir(), "clone"), Stage: "dev", Issue: 8, Provider: "openai", Model: "gpt-5.1"}
	w := NewFleetWriter("", dir)
	if err := w.PublishFleet(lane); err != nil {
		t.Fatal(err)
	}
	exists := func(name string) bool { _, err := os.Lstat(filepath.Join(dir, name)); return err == nil }
	for _, gone := range []string{laneFilename(dead), launchName(laneFilename(dead)), launchName(laneFilename(2147482000)), "lane-6.launch"} {
		if exists(gone) {
			t.Errorf("%s was not pruned", gone)
		}
	}
	for _, kept := range []string{laneFilename(live), launchName(laneFilename(live)), "lane-5.launch.json", "notes.launch",
		"0123456789ab.launch", "lane-0.launch", ".lane-" + fmt.Sprint(dead) + ".json", launchName(laneFilename(os.Getpid()))} {
		if !exists(kept) {
			t.Errorf("%s was removed", kept)
		}
	}
	if err := w.ClearFleet(lane.Worktree); err != nil {
		t.Fatal(err)
	}
	if exists(laneFilename(os.Getpid())) || exists(launchName(laneFilename(os.Getpid()))) {
		t.Error("the writer's own files survived its clear")
	}
	if !exists(launchName(laneFilename(live))) {
		t.Error("a neighbour's sidecar was removed by the clear")
	}
}
