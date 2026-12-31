package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// These cases run pipeline-gates.sh and pipeline-eval.sh of v0.29.0 beside this
// package, on the made-up host of TestOracle. The stage that eval replays is a
// shell script with fixed answers, never an agent.

// both runs one call on each side and compares all that it left.
func both(t *testing.T, ref, own *oracleSide, exit int, call string, keep func(want, got *oracleResult)) string {
	t.Helper()
	want, got := ref.run(t, strings.Fields(call)...), own.run(t, strings.Fields(call)...)
	if want.exit != fmt.Sprint(exit) {
		t.Errorf("%s: the script exits %s, not %d as this case means to test\n%s%s", call, want.exit, exit, want.stdout, want.stderr)
	}
	if keep != nil {
		keep(&want, &got)
	}
	oracleLaunchTelemetry(t, call, &got)
	for i, part := range want.parts() {
		if other := got.parts()[i]; part[1] != other[1] {
			t.Errorf("%s: %s\n%s", call, part[0], oracleDiff(part[1], other[1]))
		}
	}
	if want.writes != "" {
		t.Errorf("%s: wrote to the host: %s", call, want.writes)
	}
	return got.stdout
}

// also sets the further answers of a host that is already serving.
func (h *oracleHost) also(more func(r *http.Request) (int, any)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.more = more
}

// oracleMissing is the host's plain answer for a number that it does not have.
func oracleMissing(r *http.Request) (int, any) {
	if r.Method == "GET" && regexp.MustCompile(`/(?:issues|pulls)/[0-9]+$`).MatchString(r.URL.Path) {
		return 404, object{"message": "Not Found"}
	}
	return 0, nil
}

func TestGatesOracle(t *testing.T) {
	t.Parallel()
	seed := func(s *oracleSide, t *testing.T) {
		mark := func(pr int, role, label, sha string) {
			s.host.note(pr, oracleOwner, fmt.Sprintf("**%s:** done\n\n<!-- talos:approval sha=%s role=%s -->", role, sha, role))
			s.host.issues[pr]["labels"] = append(s.host.issues[pr]["labels"].([]object), object{"name": label})
		}
		extra := func(n int, label string) {
			s.host.issues[n]["labels"] = append(s.host.issues[n]["labels"].([]object), object{"name": label})
		}
		pull := func(issue int) (pr int, head string) {
			pr = issue + 12
			branch := fmt.Sprintf("feat/issue-%d-part", issue)
			head = s.branch(t, branch, fmt.Sprintf("part-%d.txt", issue))
			s.host.issue(issue, "Part", "Add the part.\n")
			s.host.pull(pr, branch, "Add the part", fmt.Sprintf("Closes #%d", issue))
			return pr, head
		}
		push := func(issue int, step func()) {
			s.git(t, "checkout", "-q", fmt.Sprintf("feat/issue-%d-part", issue))
			step()
			s.git(t, "push", "-q", "origin", "HEAD")
			s.git(t, "checkout", "-q", "main")
		}
		for issue := 7; issue <= 16; issue++ {
			pr, head := pull(issue)
			if issue != 8 {
				mark(pr, "reviewer", "review:approved", head)
			}
			if issue != 9 {
				mark(pr, "qa", "qa:pass", head)
			}
			switch issue {
			case 9: // no QA, and code since the review
				push(issue, func() {
					s.write(t, "more.txt", "more\n")
					s.git(t, "add", "-A")
					s.git(t, "commit", "-qm", "more")
				})
			case 10: // code since both
				push(issue, func() {
					s.write(t, "code.go", "package x\n")
					s.git(t, "add", "-A")
					s.git(t, "commit", "-qm", "code")
				})
			case 11:
				extra(pr, "pipeline:blocked")
			case 12:
				extra(issue, "pipeline:blocked")
			case 13: // blocked as well as without its review
				s.host.issues[pr]["labels"] = oracleLabels([]string{"qa:pass", "pipeline:blocked"})
			case 14: // the label without its marker
				s.host.notes[pr] = nil
			case 15: // its issue cannot be read
				delete(s.host.issues, issue)
			}
		}
		// Only the base came in since the approvals of 16.
		s.write(t, "sibling.txt", "sibling\n")
		s.git(t, "add", "-A")
		s.git(t, "commit", "-qm", "sibling")
		s.git(t, "push", "-q", "origin", "main")
		push(16, func() { s.git(t, "merge", "-q", "--no-edit", "main") })
		s.git(t, "fetch", "-q", "origin")
	}
	policy := oraclePolicy(oracleDirect, object{"pipeline": object{"stages": []string{"validator", "developer", "reviewer", "qa"}},
		"roles": object{"pm": false, "docs": false, "security": false}})
	ref, own := newOracleSide(t, false, policy, seed), newOracleSide(t, true, policy, seed)
	ref.host.also(oracleMissing)
	own.host.also(oracleMissing)
	first := ref.host.tip("feat/issue-7-part")
	for call, want := range map[string]string{
		"gates 19": "ok", "gates 0019": "fail unreadable", "gates 19 --head " + first: "ok", "gates 19 --head " + strings.Repeat("a", 40): "fail stale role=qa stale role=reviewer",
		"gates 20": "fail missing role=reviewer", "gates 21": "", "gates 22": "fail stale role=qa stale role=reviewer", "gates 23": "fail blocked", "gates 24": "fail blocked",
		"gates 25": "fail missing role=reviewer blocked", "gates 26": "fail stale role=qa stale role=reviewer", "gates 27": "fail unreadable", "gates 28": "ok",
		"gates 99": "fail unreadable", "gates 0": "fail unreadable",
		"gates": "fail unreadable", "gates 9x": "fail unreadable", "gates -1": "fail unreadable", "gates 19 --head": "fail unreadable", "gates 19 --head abc": "fail unreadable",
		"gates 19 --head " + strings.Repeat("A", 40): "fail unreadable", "gates 19 --sha " + first: "fail unreadable", "gates 19 x --head " + first: "fail unreadable",
	} {
		exit := 1
		if want == "ok" {
			exit = 0
		}
		out := both(t, ref, own, exit, call, func(want, got *oracleResult) {
			got.stderr = strings.Replace(got.stderr, "usage: talos gates <pr> [--head <40-hex sha>]", "usage: pipeline-gates.sh <pr> [--head <40-hex sha>]", 1)
			want.stderr = strings.Replace(want.stderr, "[--head <sha>]", "[--head <40-hex sha>]", 1)
			// The scripts name the outer verb of a failed read, and find out later
			// that 0019 is no number.
			want.stderr = strings.Replace(want.stderr, "HTTP 404 on check-approval-sha", "HTTP 404 on view-pr", 1)
			want.stderr = strings.Replace(want.stderr, "check-approval-sha could not read PR #0019", "usage: pipeline-gates.sh <pr> [--head <40-hex sha>]", 1)
		})
		if want != "" && out != "talos-gates: "+want+"\n" || !strings.HasPrefix(out, "talos-gates: ") || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: %q, want %q", call, out, want)
		}
	}
}

var (
	evalAdded = regexp.MustCompile(`"added": "[^"]+"`)
	evalStamp = regexp.MustCompile(`20[0-9]{6}T[0-9]{12}Z`)
)

// evalFiles is the whole eval set of one side, times and tokens aside.
func (s *oracleSide) evalFiles(t *testing.T) string {
	t.Helper()
	root := filepath.Join(s.dir, ".git", "talos", "eval")
	var out strings.Builder
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		text := evalAdded.ReplaceAllString(string(data), `"added": "<time>"`)
		fmt.Fprintf(&out, "== %s\n%s", evalStamp.ReplaceAllString(strings.TrimPrefix(path, root), "<time>"), text)
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out.String()
}

func TestEvalOracle(t *testing.T) {
	t.Parallel()
	seed := func(s *oracleSide, t *testing.T) {
		// It answers for the case that the prompt names, and keeps the prompt.
		s.program(t, "fake-stage", `prompt=$(cat)
id=$(printf '%s\n' "$prompt" | sed -n 's/^Case: //p' | head -1)
printf '%s\n' "$prompt" > "`+s.root+`/prompt-$id"
[ ! -f "`+s.root+`/answer-$id.fail" ] || exit 1
cat "`+s.root+`/answer-$id" 2>/dev/null
exit 0`)
		s.ready(t, 7, 19)
		s.ready(t, 8, 20)
		s.host.note(7, oracleOwner, oracleSpec)
		s.host.note(7, "stranger", strings.Replace(oracleSpec, "Local output", "Another output", 1))
	}
	policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "fake-stage", "model": "made-up-1"},
		"markers": object{"verify_authors": true, "trusted_authors": []string{oracleOwner}}})
	ref, own := newOracleSide(t, false, policy, seed), newOracleSide(t, true, policy, seed)
	sides := []*oracleSide{ref, own}
	var broken atomic.Bool // the host's own goroutines read it
	for _, s := range sides {
		s.host.also(func(r *http.Request) (int, any) {
			if r.Method != "GET" || r.URL.Path != "/repos/"+oracleRepo+"/commits" {
				return oracleMissing(r)
			}
			if since := r.URL.Query().Get("since"); broken.Load() || since != "2026-10-10T00:00:00Z" {
				return 500, object{"message": "since " + since}
			}
			list := []object{}
			for _, subject := range []string{`Revert "feat: x (#40)" (#143)`, `Revert "feat: y (#20)" (#144)`, "feat: z (#99)", `Revert "feat: w" (#145)`, "feat: w (#100)", `Revert "nothing named"`} {
				list = append(list, object{"sha": strings.Repeat("c", 40), "commit": object{"message": subject + "\n\nbody", "committer": object{"date": "2026-10-11T00:00:00Z"}, "author": object{"date": "2026-10-11T00:00:00Z"}}})
			}
			return s.host.page(r.URL.Query(), list)
		})
	}
	step := func(exit int, call string) string {
		t.Helper()
		out := both(t, ref, own, exit, call, func(want, got *oracleResult) {
			for _, r := range []*oracleResult{want, got} {
				r.stdout, r.stderr = evalStamp.ReplaceAllString(r.stdout, "<time>"), strings.ReplaceAll(r.stderr, "pipeline-eval.sh ", "talos eval ")
			}
			want.stderr = strings.ReplaceAll(want.stderr, "<fixture>/widget/.git/talos/eval/runs/", "")
			// Only the native usage text ends its first line like this one.
			got.stderr = strings.Replace(got.stderr, "(--bug PATH:LINE", "(--bug <path>:<line>", 1)
		})
		if a, b := ref.evalFiles(t), own.evalFiles(t); a != b {
			t.Errorf("%s: the eval set\n%s", call, oracleDiff(a, b))
		}
		return out
	}
	answer := func(id, text string) {
		t.Helper()
		for _, s := range sides {
			if err := os.WriteFile(filepath.Join(s.root, "answer-"+id), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	log := func(rows string) {
		t.Helper()
		for _, s := range sides {
			if err := os.WriteFile(filepath.Join(s.dir, ".git", "talos", "events.jsonl"), []byte(rows), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	step(0, "eval list")
	step(0, "eval candidates")
	step(0, "eval add --pr 19 --issue 7 --role reviewer --bug part-7.txt:10 --confirmed-by ben")
	step(0, "eval add --pr 020 --issue 8 --role reviewer --clean --confirmed-by ben")
	step(0, "eval add --pr 20 --issue 8 --role security --clean --confirmed-by -b")
	step(0, "eval list")
	for call, exit := range map[string]int{
		"eval": 2, "eval bogus": 2, "eval list x": 2, "eval candidates x": 2, "eval add": 2, "eval add --pr 19": 2, "eval add --pr": 2, "eval add --pr --issue 7": 2,
		"eval add --pr x --issue 7 --role qa --clean --confirmed-by ben":                     2,
		"eval add --pr 19 --issue 7 --role developer --clean --confirmed-by ben":             2,
		"eval add --pr 19 --issue 7 --role qa --confirmed-by ben":                            2,
		"eval add --pr 19 --issue 7 --role qa --clean --bug part-7.txt:1 --confirmed-by ben": 2,
		"eval add --pr 19 --issue 7 --role qa --bug part-7.txt --confirmed-by ben":           2,
		"eval add --pr 19 --issue 7 --role qa --bug part-8.txt:1 --confirmed-by ben":         2,
		"eval add --pr 19 --issue 7 --role reviewer --bug part-7.txt:1 --confirmed-by ben":   2,
		"eval add --pr 99 --issue 7 --role qa --clean --confirmed-by ben":                    1,
		"eval add --pr 19 --issue 99 --role qa --clean --confirmed-by ben":                   1,
		"eval add --pr 19 --issue 7 --role qa --clean --confirmed-by ben --bogus":            2,
		"eval run --role bogus": 2, "eval run --max-cases x": 2, "eval run --max-cases 2": 2, "eval run --tolerance": 2, "eval run extra": 2, "eval run --role qa": 0,
		"eval compare": 2, "eval compare a": 2, "eval compare a b": 2, "eval compare a b c": 2, "eval compare --role": 2, "eval compare --bogus 1": 2, "eval compare --role reviewer": 2,
	} {
		step(exit, call)
	}

	answer("reviewer-pr19", "Looks wrong.\n- [Important] part-7.txt:12 — off by two\n- [Important] other.txt:1 — more\n")
	answer("reviewer-pr20", "- [Important] part-8.txt:1 — noise\r\n  - [Important] x:2 — indented\n- [Suggestion] x:3 — nit\n- [Important] a b:4 — no\n- [Important] y:5 — two\n")
	out := step(0, "eval run")
	for _, line := range []string{"reviewer-pr19\tbug\tfound", "reviewer-pr20\tclean\tfalse-alarm x2", "security-pr20\tclean\tclean",
		"score reviewer: 1/1 100% false_alarms=2", "score security: 0/0 n/a false_alarms=0"} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("no %q in\n%s", line, out)
		}
	}
	token := regexp.MustCompile(`(?m)(BEGIN|END) (SPEC|DIFF) [A-Za-z0-9]{24}|carrying the token [A-Za-z0-9]{24};`)
	for _, id := range []string{"reviewer-pr19", "reviewer-pr20", "security-pr20"} {
		var prompts [2]string
		for i, s := range sides {
			data, err := os.ReadFile(filepath.Join(s.root, "prompt-"+id))
			if err != nil {
				t.Fatal(err)
			}
			if n := len(token.FindAllString(string(data), -1)); n != 5 {
				t.Errorf("%s: %d fence lines", id, n)
			}
			prompts[i] = token.ReplaceAllString(strings.ReplaceAll(string(data), s.root, "<fixture>"), "$1 $2 <token>")
		}
		if i := strings.Index(prompts[0], "You are replaying"); i < 0 || !strings.HasSuffix(prompts[1], prompts[0][i:]) {
			t.Errorf("the prompt of %s\n%s", id, oracleDiff(prompts[0], prompts[1]))
		}
	}
	step(0, "eval run --role reviewer --tolerance 2")
	step(0, "eval compare")
	step(0, "eval compare --role reviewer")
	step(2, "eval compare --role security")
	if out := step(0, "eval run --role reviewer --tolerance 1"); !strings.Contains(out, "reviewer-pr19\tbug\tmissed\n") {
		t.Errorf("a finding two lines away: %s", out)
	}
	step(1, "eval compare")
	answer("reviewer-pr20", "Fine.\n")
	step(0, "eval run --role reviewer --max-cases 2")
	step(0, "eval compare --role reviewer")
	answer("reviewer-pr19.fail", "")
	answer("reviewer-pr20.fail", "")
	if out := step(0, "eval run --role reviewer"); !strings.Contains(out, "reviewer-pr19\tbug\tmissed\n") || !strings.Contains(out, "reviewer-pr20\tclean\terror\n") {
		t.Errorf("a stage run that fails: %s", out)
	}
	step(1, "eval compare")
	// A saved run by its name, without its ending and by its path.
	for _, s := range sides {
		for i, text := range []string{`{"found": 2, "bugs": 4, "false_alarms": 1, "score": 50}`, `{"found": 3, "bugs": 4, "false_alarms": 0, "score": 75, "more": [1]}`,
			`{"found": 0, "bugs": 0, "false_alarms": 0, "score": null}`, `{"found": 1}`, "[]", "{"} {
			name := filepath.Join(s.dir, ".git", "talos", "eval", "runs", fmt.Sprintf("saved-%d.json", i))
			if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for call, exit := range map[string]int{"saved-0 saved-1.json": 0, "saved-1 saved-0": 1, "saved-0 .git/talos/eval/runs/saved-2.json": 0, "saved-0 saved-3": 2, "saved-0 saved-4": 2,
		"saved-5 saved-0": 2, "saved-0 missing": 2, "--role qa saved-0 saved-1": 0} {
		step(exit, "eval compare "+call)
	}

	// Damaged case files that both sides leave out, and the candidates.
	for _, s := range sides {
		for name, text := range map[string]string{"a.json": "{", "b.json": "[]", "c.json": `{"role": "developer"}`, "d.txt": "x", "e.json": "\xff"} {
			if err := os.WriteFile(filepath.Join(s.dir, ".git", "talos", "eval", "cases", name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	step(0, "eval list")
	merged := func(pr any, ts string) string {
		row, _ := json.Marshal(object{"event": "merged", "role": "orchestrator", "issue": 5, "pr": pr, "repo": oracleRepo, "ts": ts})
		return string(row) + "\n"
	}
	log("not json\n" + merged(19, "2026-10-01T00:00:00Z") + merged(40, "someday") + merged(nil, "2026-10-02T00:00:00Z"))
	step(0, "eval candidates")
	log(merged(100, "2026-10-12T00:00:00Z") + merged(40, "2026-10-10T00:00:00Z") + merged("41", "2026-10-11T00:00:00Z") + merged(42, "2026-10-10T00:00:00Z") + merged(43, "2026-10-10T00:00:00Z") + merged(20, "2026-10-10T00:00:00Z"))
	for _, s := range sides {
		s.host.mu.Lock()
		s.host.issue(50, "Repair", "Fixes it.\n\n**Regresses:** #41\n**Regresses:** #40\n**Regresses:** #98\n")
		s.host.mu.Unlock()
	}
	if out := step(0, "eval candidates"); out != "40\trevert\n41\tfix-forward\n100\trevert\n" {
		t.Errorf("candidates: %q", out)
	}
	broken.Store(true)
	step(1, "eval candidates")
}
