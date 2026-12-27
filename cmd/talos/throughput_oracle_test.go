package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run talos_throughput.py of v0.29.0 and this package over the same
// made-up logs, and compare the whole JSON byte for byte. It reads files only.

func throughputOracle(t *testing.T, scripts, dir string, args ...string) (exit int, stdout, stderr string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("the scripts need python3:", err)
	}
	cmd := exec.CommandContext(t.Context(), python, append([]string{"-I", "-B", filepath.Join(scripts, "talos_throughput.py")}, args...)...)
	var out, diag bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, []string{"LC_ALL=C.UTF-8", "TZ=UTC"}, &out, &diag
	err = cmd.Run()
	var status *exec.ExitError
	if err != nil && !errors.As(err, &status) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), diag.String()
}

func throughputNative(t *testing.T, args ...string) (exit int, stdout, stderr string) {
	t.Helper()
	var out, diag bytes.Buffer
	exit, ok := runTools(t.Context(), append([]string{"throughput"}, args...), &out, &diag)
	if !ok {
		t.Fatal("throughput is not a command")
	}
	return exit, out.String(), diag.String()
}

// throughputLog is a log full of what makes the joins hard: reused and missing
// identities, retries out of order, repeats, two repositories, issues as text,
// unrecorded and impossible figures, and lines that are no record.
func throughputLog(r *rand.Rand) string {
	pick := func(values ...string) string { return values[r.IntN(len(values))] }
	clean := r.IntN(3) == 0 // a log with whole evidence reaches the figures that doubt hides
	var b strings.Builder
	for range 5 + r.IntN(70) {
		if !clean && r.IntN(40) == 0 {
			b.WriteString(pick("", "not json", "[1]", `{"ts":`, "null", `{"event":"stage_complete","tokens":NaN,"ts":"2026-01-01T10:00:00Z","issue":1}`) + "\n")
			continue
		}
		row := map[string]json.RawMessage{}
		set := func(key, value string) {
			if value != "" {
				row[key] = json.RawMessage(value)
			}
		}
		minute := r.IntN(6 * 60)
		set("ts", fmt.Sprintf(`"2026-01-01T%02d:%02d:%02dZ"`, 8+minute/60, minute%60, r.IntN(3)*20))
		issue := pick("1", "2", "3", "4")
		set("issue", issue)
		set("repo", `"o/r"`)
		role := pick(`"developer"`, `"qa"`, `"reviewer"`, `"docs"`, `"pm"`)
		event := pick("stage_start", "stage_start", "stage_complete", "stage_complete", "stage_attempt", "stage_interrupted", "stage_effect", "verdict",
			"verdict", "verdict", "engineering_handoff", "merged", "ci_timing", "trial_backlog", "usage", "run_end", "blocked", "queue_eject", "trial_quality", "validator", "pr-opened")
		set("role", role)
		set("pr", pick("", "null", "101", "102", "10"+issue))
		if r.IntN(3) != 0 {
			set("run_id", `"r1"`)
			set("dispatch_id", fmt.Sprintf(`"%s-%d"`, issue, r.IntN(5)))
		}
		if !clean {
			set("ts", pick(string(row["ts"]), string(row["ts"]), string(row["ts"]), string(row["ts"]), `"2026-01-01T09:30:00+01:00"`, `"2026-01-01 10:00"`, `"2026-01-01"`, `"soon"`, "7", "null"))
			set("issue", pick(issue, issue, issue, issue, `"`+issue+`"`, "0", "null", issue+".0"))
			set("repo", pick(`"o/r"`, `"o/r"`, `"o/r"`, `"o/x"`, "null", `""`))
			set("run_id", pick(string(row["run_id"]), string(row["run_id"]), string(row["run_id"]), `"r2"`, `"bad id"`, "3"))
			set("pr", pick(string(row["pr"]), string(row["pr"]), "0", `"101"`, "101.0", "true"))
			set("source", pick("", "", `"hand"`))
		}
		figure := func() string {
			if clean {
				return pick("10", "20", "100")
			}
			return pick("10", "20", "100", "0", "null", "1.5", "-4", `"9"`, "", "9223372036854775807", "9223372036854775808", "true")
		}
		switch event {
		case "stage_start", "stage_interrupted", "stage_effect":
			set("role", pick(`"orchestrator"`, `"orchestrator"`, `"orchestrator"`, role))
			set("stage", role)
			set("state", pick("", `"started"`, `"applied"`))
			if event == "stage_interrupted" {
				set("attempt_index", pick("", "1", "2"))
				set("duration_s", figure())
			}
		case "stage_complete", "stage_attempt":
			set("verdict", pick(`"PASS"`, `"PASS"`, `"PASS"`, `"FAIL"`, "null"))
			set("attempt_index", pick("", "1", "1", "1", "2", "3", "0", `"1"`))
			set("tokens", figure())
			set("duration_s", pick(figure(), "60", "2.5"))
		case "verdict":
			event = strings.Trim(role, `"`)
			set("verdict", map[string]func() string{"developer": func() string { return `"PR_OPENED"` },
				"qa":       func() string { return pick(`"PASS"`, `"PASS"`, `"FAIL"`, `"RESTAMP_PASS"`, `"RESTAMP_FAIL"`) },
				"reviewer": func() string { return pick(`"APPROVED"`, `"APPROVED"`, `"CHANGES"`, `"RESTAMP_FAIL"`) },
				"docs":     func() string { return pick("", "null", `"RESTAMP_PASS"`, `"RESTAMP_FAIL"`) },
				"pm":       func() string { return "" }}[event]())
			set("reason", pick("", "", `"ci-pending"`))
			set("tokens", pick("", "", figure()))
		case "merged", "pr-opened":
			set("role", pick(`"orchestrator"`, `"orchestrator"`, `"merged"`))
		case "engineering_handoff":
			set("role", `"orchestrator"`)
			set("sha", pick(`"a1"`, `"b2"`))
		case "ci_timing":
			for _, key := range []string{"queued_at", "started_at", "completed_at"} {
				set(key, pick("", `"2026-01-01T10:10:00Z"`, `"2026-01-01T10:20:30Z"`, `"2026-01-01T11:00:00Z"`, `"2026-01-01T11:40:00.250Z"`))
			}
		case "trial_backlog":
			set("eligible_since", pick(`"2026-01-01T09:00:00Z"`, `"2026-01-01T09:45:30.500Z"`, `"2026-01-01T12:30:00Z"`, "null"))
		case "usage":
			set("agent_id", pick("", `"a"`, `"b"`, `"c"`, "5", `""`))
			set("tokens", figure())
			set("duration_s", figure())
		case "run_end":
			set("role", `"orchestrator"`)
			set("reason", pick(`"provider-quota"`, `"rate-limited"`, `"verify-timeout"`, `"qa-flaky"`, `"environment"`, `"provider-slot"`, `"cap"`, "null"))
			set("line", pick("", `"stop action=wait hint=resource:cpu"`, `"stop held=1"`, "null"))
		case "trial_quality":
			set("verdict", pick(`"PASS"`, `"FAIL"`))
			set("by", `"owner"`)
		case "validator":
			set("role", `"validator"`)
			set("verdict", pick(`"CONFIRMED"`, `"DUPLICATE"`, `"ALREADY_FIXED"`))
		}
		set("event", `"`+event+`"`)
		line, _ := json.Marshal(row)
		b.Write(append(line, '\n'))
	}
	return b.String()
}

// trialLog is a whole trial: issues that start, pass a local QA and merge, with
// a doubt here and there.
func trialLog(r *rand.Rand, hour, first, n int) (log, reviews string) {
	var b, reviewed strings.Builder
	for issue := first; issue < first+n; issue++ {
		at := func(minute int) string { return fmt.Sprintf("2026-01-01T%02d:%02d:00Z", hour, minute) }
		row := func(minute int, event, rest string) {
			fmt.Fprintf(&b, "{\"ts\":%q,\"event\":%q,\"repo\":\"o/r\",\"issue\":%d%s}\n", at(minute), event, issue, rest)
		}
		stages := []string{"developer", "reviewer", "qa"}
		if r.IntN(3) == 0 {
			stages = append(stages, stages[r.IntN(3)])
		}
		for i, stage := range stages {
			pr := "null"
			if i > 0 {
				pr = fmt.Sprint(100 + issue)
			}
			id := fmt.Sprintf(`,"run_id":"r1","dispatch_id":"%d-%d","pr":%s`, issue, i, pr)
			row(5+i*10, "stage_start", `,"role":"orchestrator","stage":"`+stage+`"`+id)
			if r.IntN(25) == 0 {
				continue // it never ended
			}
			row(8+i*10, "stage_complete", fmt.Sprintf(`,"role":%q,"verdict":"PASS","attempt_index":1,"tokens":%d,"duration_s":%d%s`, stage, 50+r.IntN(100), 30+r.IntN(90), id))
			verdict := map[string]string{"developer": "PR_OPENED", "reviewer": "APPROVED", "qa": "PASS"}[stage]
			row(9+i*10, stage, fmt.Sprintf(`,"role":%q,"verdict":%q%s`, stage, verdict, strings.Replace(id, "null", fmt.Sprint(100+issue), 1)))
		}
		if r.IntN(12) != 0 {
			row(50, "merged", fmt.Sprintf(`,"role":"orchestrator","pr":%d`, 100+issue))
			if r.IntN(30) != 0 {
				verdict := "PASS"
				if r.IntN(40) == 0 {
					verdict = "FAIL"
				}
				fmt.Fprintf(&reviewed, "{\"event\":\"trial_quality\",\"ts\":%q,\"repo\":\"o/r\",\"issue\":%d,\"pr\":%d,\"verdict\":%q,\"by\":\"owner\"}\n", at(55), issue, 100+issue, verdict)
			}
		}
	}
	return b.String(), reviewed.String()
}

func TestThroughputOracle(t *testing.T) {
	scripts := oracleScripts(t)
	report := "report --log a.jsonl --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z"
	compare := "compare --log a.jsonl --baseline-since 2026-01-01T08:00:00Z --baseline-until 2026-01-01T10:00:00Z --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z"
	check := func(t *testing.T, dir string, args []string) string {
		t.Helper()
		full := make([]string, len(args))
		for i, arg := range args { // this process stays in its own directory
			if full[i] = arg; strings.HasSuffix(arg, ".jsonl") {
				full[i] = filepath.Join(dir, arg)
			}
		}
		exit, want, diag := throughputOracle(t, scripts, dir, full...)
		if strings.Contains(diag, "Traceback") {
			t.Fatalf("%v: the script broke: %s", args, diag)
		}
		if got, out, own := throughputNative(t, full...); got != exit || out != want {
			t.Errorf("%v: exit %d, want %d\n%s\nscript: %s\nnative: %s", args, got, exit, oracleDiff(want, out), diag, own)
		}
		return want
	}
	write := func(t *testing.T, dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for group := range 8 {
		t.Run(fmt.Sprintf("logs %d", group), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for seed := range 12 {
				r := rand.New(rand.NewPCG(uint64(group), uint64(seed)))
				write(t, dir, "a.jsonl", throughputLog(r))
				write(t, dir, "b.jsonl", throughputLog(r))
				check(t, dir, strings.Fields(report))
				check(t, dir, strings.Fields(report+" --log b.jsonl --log a.jsonl --as-of 2026-01-01T13:00:00Z"))
				check(t, dir, strings.Fields(compare+" --as-of 2026-01-01T14:00:00Z"))
				check(t, dir, strings.Fields(compare+" --baseline-log b.jsonl --baseline-as-of 2026-01-01T11:00:00Z"))
				if t.Failed() {
					t.Fatalf("seed %d", seed)
				}
			}
		})
	}
	t.Run("trials", func(t *testing.T) {
		t.Parallel()
		dir, decisions := t.TempDir(), map[string]int{}
		for seed := range 40 {
			r := rand.New(rand.NewPCG(99, uint64(seed)))
			old, before := trialLog(r, 8, 1, 10+r.IntN(4))
			pilot, after := trialLog(r, 10, 20, 9+r.IntN(5))
			write(t, dir, "a.jsonl", old+pilot)
			write(t, dir, "review.jsonl", before+after)
			var answer struct{ Decision string }
			if err := json.Unmarshal([]byte(check(t, dir, strings.Fields(compare+" --as-of 2026-01-01T13:00:00Z --review review.jsonl"))), &answer); err != nil {
				t.Fatal(err)
			}
			decisions[answer.Decision]++
		}
		if len(decisions) < 2 {
			t.Errorf("the made-up trials all decide alike: %v", decisions)
		}
	})
	t.Run("arguments and files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		old, _ := trialLog(rand.New(rand.NewPCG(1, 1)), 8, 1, 3)
		write(t, dir, "a.jsonl", old)
		write(t, dir, "empty.jsonl", "")
		write(t, dir, "blank.jsonl", "\n \r\n")
		write(t, dir, "junk.jsonl", "{\"event\": 5\nnull\n\xff\xfe\n{\"event\":\"merged\"}\n")
		review := `{"event":"trial_quality","ts":"2026-01-01T09:00:00Z","repo":"o/r","issue":1,"pr":101,"verdict":"PASS","by":"%s"}` + "\n"
		write(t, dir, "owner.jsonl", fmt.Sprintf(review, "owner"))
		write(t, dir, "self.jsonl", fmt.Sprintf(review, " QA "))
		write(t, dir, "half.jsonl", fmt.Sprintf(review, "owner")+"{\n")
		write(t, dir, "bytes.jsonl", fmt.Sprintf(review, "\xff"))
		if err := os.Symlink("a.jsonl", filepath.Join(dir, "link.jsonl")); err != nil {
			t.Fatal(err)
		}
		times := " --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z"
		for call, want := range map[string]int{
			"": 2, "bogus": 2, "report": 2, "report --log a.jsonl": 2, "report" + times: 2, "report --log a.jsonl --since x --until y": 2,
			"report --log": 2, "report --log --since": 2, report + " extra": 2, report + " --bogus": 2, report + " --review owner.jsonl": 2,
			report + " --as-of 2026-01-01T11:00:00Z": 2, report + " --as-of=2026-01-01T12:00:00Z": 0, report + " --until 2026-01-01": 2,
			"report --log a.jsonl --sin 2026-01-01 --unt 2026-01-02T00:00:00+02:00": 0, "report --log a.jsonl --since 2026-01-01T12:00 --until 2026-01-01T12:00": 2,
			"report --log missing.jsonl" + times: 1, "report --log ." + times: 1, "report --log -5" + times: 1,
			"report --log empty.jsonl" + times: 0, "report --log blank.jsonl" + times: 0, "report --log junk.jsonl" + times: 0,
			"report --log link.jsonl --log a.jsonl" + times: 0,
			compare: 0, "compare --log a.jsonl" + times: 2, compare + " --base 5": 2, compare + " --baseline-until 2026-01-01T10:30:00Z": 2,
			compare + " --baseline-until 2026-01-01T10:30:00Z --baseline-log empty.jsonl": 0, compare + " --baseline-log empty.jsonl": 0,
			compare + " --review owner.jsonl": 0, compare + " --review owner.jsonl --review blank.jsonl": 0,
			compare + " --review a.jsonl": 1, compare + " --review link.jsonl": 1, compare + " --review self.jsonl": 1,
			compare + " --review half.jsonl": 1, compare + " --review bytes.jsonl": 1, compare + " --review missing.jsonl": 1, compare + " --baseline-log missing.jsonl": 1,
		} {
			check(t, dir, strings.Fields(call))
			if got, _, _ := throughputOracle(t, scripts, dir, strings.Fields(call)...); got != want && !strings.Contains(call, "-5") {
				t.Errorf("%q: the script exits %d, not %d as this case means to test", call, got, want)
			}
		}
	})
}

// What the operator records, the release's own report reads as this one does.
func TestThroughputRecords(t *testing.T) {
	scripts := oracleScripts(t) // before this test leaves its directory
	path := os.Getenv("PATH")
	dir := offlineProject(t, `{"vcs":{"provider":"github","repo":"o/r"}}`)
	t.Setenv("PATH", path)
	git := exec.Command("git", "init", "-q", "--template=")
	git.Dir = dir
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte(`{"ts":"2026-01-01T10:00:00Z","event":"stage_start","role":"orchestrator","stage":"developer","issue":1,"repo":"o/r"}
{"ts":"2026-01-01T10:30:00Z","event":"engineering_handoff","role":"orchestrator","issue":1,"pr":9,"repo":"o/r"}
{"ts":"2026-01-01T11:30:00Z","event":"merged","role":"orchestrator","issue":1,"pr":9,"repo":"o/r"}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	record := func(want int, args string) string {
		t.Helper()
		code, out, diag := throughputNative(t, append([]string{"record"}, strings.Fields(args)...)...)
		if code != want {
			t.Fatalf("record %s: exit %d, want %d: %s%s", args, code, want, out, diag)
		}
		return out
	}
	ci := "ci_timing --issue 1 --queued-at 2026-01-01T10:10:00Z --started-at 2026-01-01T11:15:00+01:00 --completed-at 2026-01-01T11:00:00.1234567Z"
	if out := record(0, ci+" --pr 9"); out != "recorded=ci_timing issue=1 ts=2026-01-01T11:00:00Z\n" {
		t.Error(out)
	}
	record(0, "trial_backlog --issue 6 --eligible-since 2026-01-01T09:00:00Z")
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"event": "ci_timing", "role": "orchestrator", "issue": 1, "pr": 9, "repo": "o/r", "completed_at": "2026-01-01T11:00:00Z", "queued_at": "2026-01-01T10:10:00Z", "started_at": "2026-01-01T10:15:00Z", "ts": "2026-01-01T11:00:00Z"}
{"event": "trial_backlog", "role": "orchestrator", "issue": 6, "repo": "o/r", "eligible_since": "2026-01-01T09:00:00Z", "ts": "2026-01-01T09:00:00Z"}
`
	if _, added, _ := strings.Cut(string(data), `"pr":9,"repo":"o/r"}`+"\n{\"ts\":\"2026-01-01T11:30"); !strings.HasSuffix(added, want) {
		t.Errorf("the log ends in\n%s", added)
	}
	args := []string{"report", "--log", log, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T12:00:00Z"}
	_, script, diag := throughputOracle(t, scripts, dir, args...)
	_, own, _ := throughputNative(t, args...)
	if own != script || !strings.Contains(own, `"queue_s_p50": 300`) || !strings.Contains(own, `"execution_s_p50": 2700`) || !strings.Contains(own, `"merge_s_p50": 1800`) {
		t.Errorf("%s\n%s", oracleDiff(script, own), diag)
	}
	before := string(data)
	soon := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, bad := range []string{"", "bogus", "ci_timing", "ci_timing --issue 1", strings.Replace(ci, "--issue 1", "--issue x", 1), strings.Replace(ci, "--issue 1", "--issue 0", 1),
		strings.Replace(ci, "11:00:00.1234567Z", "10:12:00Z", 1), strings.Replace(ci, "2026-01-01T11:00:00.1234567Z", soon, 1), ci + " --eligible-since 2026-01-01",
		"trial_backlog --issue 6 --eligible-since soon", "trial_backlog --issue 6 --eligible-since " + soon, "trial_backlog --issue 6 --eligible-since 2026-01-01 --log="} {
		record(2, bad)
	}
	t.Setenv("TALOS_ROLE", "developer")
	if out := record(1, ci); out != "stop reason=result-readonly\n" {
		t.Error(out)
	}
	t.Setenv("TALOS_ROLE", "")
	if data, _ := os.ReadFile(log); string(data) != before {
		t.Error("a refused record reached the log")
	}
	apart := filepath.Join(t.TempDir(), "trial.jsonl")
	record(0, "trial_backlog --issue 6 --eligible-since 2026-01-01T09:00:00Z --log "+apart)
	if data, _ := os.ReadFile(apart); !strings.HasPrefix(string(data), `{"event": "trial_backlog"`) {
		t.Errorf("%s", data)
	}
	wtWrite(t, "talos.pipeline.json", `{"vcs":{"provider":"github","repo":"o/r"},"events":{"enabled":false}}`)
	record(1, ci)
}
