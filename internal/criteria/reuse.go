package criteria

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// Reuse of a qa-run's test evidence (#1743, #1757). The same inputs at the same
// commits give the same evidence, so a second qa-run for an identical revision
// judges the kept outputs again instead of running the tests again. Anything
// that differs, or a kept output that is missing, cut short or changed, means a
// full run. Reused evidence is judged by the same rules as fresh evidence: an
// acknowledgement still covers only a test changed on purpose, and a frozen run
// that is missing a criterion's result still fails.

// qaInputs are what the test outputs of a qa-run depend on.
type qaInputs struct {
	Head       string   `json:"head"`
	Red        string   `json:"red"`
	RedTests   string   `json:"red_tests"`
	MergeBase  string   `json:"merge_base"`
	Base       string   `json:"base"`
	Spec       string   `json:"spec"` // sha256 of the spec text
	Tests      []string `json:"tests"`
	Missing    []string `json:"missing"`
	Regression []string `json:"regression"`
	Runner     string   `json:"runner"`
	Verify     string   `json:"verify"`
	Targeted   []string `json:"targeted"`
	Ready      []string `json:"ready"`
	Filters    []string `json:"filters"`
}

// qaEvidence is what one complete run produced before it was judged.
type qaEvidence struct {
	Version     int               `json:"version"`
	PR          string            `json:"pr"`
	Inputs      qaInputs          `json:"inputs"`
	Label       string            `json:"label"`
	Note        string            `json:"note"`
	FrozenFiles []string          `json:"frozen_files"`
	RedOfFrozen []byte            `json:"red_of_frozen"`
	Outputs     map[string][]byte `json:"outputs"`
	Head        int               `json:"head_status"`
	Rerun       int               `json:"rerun_status"`
	Regression  int               `json:"regression_status"`
	Frozen      int               `json:"frozen_status"`
}

// keptEvidence is the file: the evidence and the digest it was written with.
type keptEvidence struct {
	Evidence qaEvidence `json:"evidence"`
	Digest   string     `json:"digest"`
}

const evidenceVersion = 1

func digestOf(v any) (string, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), true
}

func (q *qaRun) inputs(present, missing, stays []string) qaInputs {
	spec := sha256.Sum256([]byte(q.spec.Spec))
	in := qaInputs{
		Head: q.result.Head, Red: q.red, RedTests: q.redTests, MergeBase: q.mergeBase, Base: q.base,
		Spec: hex.EncodeToString(spec[:]), Tests: present, Missing: missing, Regression: stays,
		Runner: q.runner, Verify: q.vline, Ready: q.ready, Filters: q.spec.Tests.Filters,
	}
	for _, e := range q.entries {
		pattern := ""
		if e.match != nil {
			pattern = e.match.String()
		}
		in.Targeted = append(in.Targeted, strconv.Itoa(e.index)+"\x00"+pattern+"\x00"+e.run+"\x00"+e.pass+"\x00"+e.fail)
	}
	return in
}

// evidencePath is the PR's kept evidence in the state directory, outside the
// checkout the PR's own code writes to; "" when Git names no common directory.
func (q *qaRun) evidencePath() string {
	common := q.gitText("rev-parse", "--path-format=absolute", "--git-common-dir")
	if common == "" || !filepath.IsAbs(common) || !validNumber(q.req.PR) {
		return ""
	}
	return filepath.Join(common, "talos", "qa-evidence", q.req.PR+".json")
}

// keepEvidence writes the evidence of a complete run. A failure to write costs
// only the reuse, never the verdict.
func (q *qaRun) keepEvidence(ev qaEvidence) {
	path := q.evidencePath()
	digest, ok := digestOf(ev)
	if path == "" || !ok {
		return
	}
	data, err := json.Marshal(keptEvidence{Evidence: ev, Digest: digest})
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".qa-evidence-*")
	if err != nil {
		return
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil || os.Rename(tmp.Name(), path) != nil {
		os.Remove(tmp.Name())
	}
}

// keptFor answers the kept evidence when it may be judged in place of a run
// with these inputs, else nil and why the run is a full one ("" when there is
// no kept evidence at all).
func (q *qaRun) keptFor(in qaInputs) (*qaEvidence, string) {
	if q.art.collects() {
		return nil, "evidence files are collected from the run itself"
	}
	path := q.evidencePath()
	if path == "" {
		return nil, ""
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, ""
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return nil, "the kept outputs are unreadable"
	}
	data, err := os.ReadFile(path)
	var kept keptEvidence
	if err != nil || json.Unmarshal(data, &kept) != nil {
		return nil, "the kept outputs are unreadable"
	}
	ev := &kept.Evidence
	if digest, ok := digestOf(ev); !ok || digest != kept.Digest || ev.Version != evidenceVersion || ev.PR != q.req.PR {
		return nil, "the kept outputs changed since they were written"
	}
	was := ev.Inputs
	switch {
	case was.Head != in.Head:
		return nil, "new head " + short(in.Head)
	case was.Red != in.Red || was.RedTests != in.RedTests:
		return nil, "new red commit"
	case was.MergeBase != in.MergeBase || was.Base != in.Base:
		return nil, "new merge-base with the base branch"
	case was.Spec != in.Spec:
		return nil, "the spec changed"
	case !slices.Equal(was.Tests, in.Tests) || !slices.Equal(was.Missing, in.Missing) || !slices.Equal(was.Regression, in.Regression):
		return nil, "the test files changed"
	case was.Runner != in.Runner || was.Verify != in.Verify || !slices.Equal(was.Targeted, in.Targeted) ||
		!slices.Equal(was.Ready, in.Ready) || !slices.Equal(was.Filters, in.Filters):
		return nil, "the test commands changed"
	}
	if !ev.complete() {
		return nil, "the kept outputs are incomplete"
	}
	// A failure at the head, in the regression files or of a missing file is
	// run again: it may not repeat. An acknowledgement judges only the frozen
	// run, so its failure may be judged again; without one it is run again too.
	switch {
	case ev.Head != 0 || ev.Regression != 0 || len(ev.Inputs.Missing) > 0:
		return nil, "the last run failed outside the frozen run"
	case ev.Frozen != 0 && q.req.AckChanged == "":
		return nil, "the last frozen run failed"
	}
	return ev, ""
}

// complete is true when every output the run's statuses name is there.
func (ev *qaEvidence) complete() bool {
	has := func(name string) bool { _, ok := ev.Outputs[name]; return ok }
	if !has("head") || !has("red") {
		return false
	}
	if ev.Head != 0 && !has("rerun") || len(ev.Inputs.Regression) > 0 && !has("regression") {
		return false
	}
	return len(ev.FrozenFiles) == 0 || has("frozen") && len(ev.Outputs["frozen"]) > 0
}

// collects is true when the run itself produces evidence files (e2e artifacts
// or a walk video): those exist only for a run, so nothing is reused.
func (a *artifacts) collects() bool { return a.on || a.walk }
