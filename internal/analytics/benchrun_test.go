package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestBenchPlanPinsPromptsAndStreamsFailures(t *testing.T) {
	verify := "verify private-policy"
	suite := &Suite{Stage: "reviewer", Configurations: []BenchConfiguration{{Name: "alpha"}, {Name: "beta"}}, Tasks: []BenchTask{
		{ID: "unavailable", Prompt: "same"}, {ID: "checked", Prompt: "same", Verify: &verify},
	}}
	source := "pinned prompt\n"
	plan, err := suite.PlanBench(func(string) ([]byte, error) { return []byte(source), nil }, false)
	if err != nil {
		t.Fatal(err)
	}
	source = "edited"
	var table bytes.Buffer
	err = plan.Run(BenchIdentity{}, &table, nil, func(c BenchConfiguration, task BenchTask, p []byte) (BenchRun, error) {
		if string(p) != "pinned prompt\n" {
			t.Fatalf("reopened workload: %q", p)
		}
		if task.ID == "unavailable" {
			return BenchRun{NoWorktree: true}, nil
		}
		status, elapsed := 0, 2200*time.Millisecond
		if c.Name == "beta" {
			status = 1
		}
		return BenchRun{Elapsed: &elapsed, VerifyExit: &status, Stderr: []byte("talos:usage tokens=9\ntalos:usage tokens=42\n")}, nil
	})
	want := "configuration\ttask\toutcome\tcost\ttime_s\n" +
		"alpha\tunavailable\terror=base-sha\tn/a\t0\nalpha\tchecked\ttests=pass\t51\t2\n" +
		"beta\tunavailable\terror=base-sha\tn/a\t0\nbeta\tchecked\ttests=fail\t51\t2\n"
	if err != nil || table.String() != want {
		t.Fatalf("replay: %v, %q", err, table.String())
	}
}

func TestBenchExportRequiresCompletePreflight(t *testing.T) {
	comment := " \n  # not a command\n# still a comment"
	read := func(path string) ([]byte, error) {
		if path == "missing" {
			return nil, errors.New("unreadable")
		}
		return []byte("task"), nil
	}
	one := []BenchConfiguration{{Name: "alpha"}}
	good := BenchTask{ID: "valid", Prompt: "ok"}
	for _, suite := range []Suite{
		{Configurations: []BenchConfiguration{{Name: "alpha"}, {Name: "beta"}}, Tasks: []BenchTask{good}},
		{Configurations: one, Tasks: []BenchTask{good, {ID: "bad", Prompt: "missing"}}},
		{Configurations: one, Tasks: []BenchTask{good, {ID: "bad", Prompt: "ok", Verify: &comment}}},
		{Configurations: one, Tasks: []BenchTask{good, {ID: "bad\tforged", Prompt: "ok"}}},
	} {
		if _, err := suite.PlanBench(read, true); err == nil {
			t.Errorf("allowed invalid export: %+v", suite)
		}
	}
}

func TestBenchExportStopsOnLostPolicy(t *testing.T) {
	verify := "# recipe\nprivate-check"
	suite := &Suite{Stage: "developer", Configurations: []BenchConfiguration{{Name: "private-config"}}, Tasks: []BenchTask{
		{ID: "private-task", Prompt: "prompt", Verify: &verify}, {ID: "interrupted", Prompt: "prompt"}, {ID: "later", Prompt: "prompt"},
	}}
	plan, err := suite.PlanBench(func(string) ([]byte, error) { return []byte("private-prompt"), nil }, true)
	if err != nil {
		t.Fatal(err)
	}
	var receipts bytes.Buffer
	stop := errors.New("policy changed")
	err = plan.Run(BenchIdentity{Repo: "acme/demo", RunID: "run"}, io.Discard, &receipts, func(_ BenchConfiguration, task BenchTask, _ []byte) (BenchRun, error) {
		switch task.ID {
		case "interrupted":
			return BenchRun{}, stop
		case "later":
			t.Fatal("dispatched after policy failure")
		}
		return BenchRun{VerifyExit: new(int)}, nil
	})
	var event Event
	if !errors.Is(err, stop) || json.Unmarshal(receipts.Bytes(), &event) != nil || event["verdict"] != "PASS" || event["repo"] != "acme/demo" || strings.Contains(receipts.String(), "private-") {
		t.Fatalf("partial export: %v, %q", err, receipts.String())
	}
}
