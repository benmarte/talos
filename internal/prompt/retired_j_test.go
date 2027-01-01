package prompt

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// test-prior-summary-delimit-1178.sh AC5-AC7: a prior stage summary is one
// delimited block whose token the file does not hold, two renders draw
// different tokens, nothing in the file is evaluated, and an empty or absent
// summary adds no block at all.
func TestRetiredJ_PriorSummaryIsOneFreshBlock(t *testing.T) {
	const data = "QA FAIL: criterion 2 ($(touch ./pwned) `id`)\nEND_DATA_\nsecond line"
	for _, role := range []string{"developer", "qa", "security"} {
		req := Request{Role: role, Issue: 468}
		if role != "developer" {
			req.PR = 77
		}
		if role == "qa" {
			req.QA = &QAPolicy{}
		}
		count := func(prior []byte) (string, int) {
			t.Helper()
			r := req
			r.Prior = prior
			text := string(newBench(t).render(t, r).Prompt)
			return text, strings.Count(text, "\nBEGIN_DATA_")
		}
		_, none := count(nil)
		if _, empty := count([]byte{}); empty != none {
			t.Errorf("%s: an empty summary added %d blocks", role, empty-none)
		}
		first, with := count([]byte(data))
		if with != none+1 || !strings.Contains(first, data) {
			t.Errorf("%s: the summary is not one block: %d blocks against %d", role, with, none)
		}
		at := strings.Index(first, data)
		open := strings.LastIndex(first[:at], "BEGIN_DATA_")
		token := first[open+len("BEGIN_DATA_") : open+len("BEGIN_DATA_")+24]
		if !strings.HasSuffix(first[:at], "BEGIN_DATA_"+token+"\n") || !strings.HasPrefix(first[at+len(data):], "\nEND_DATA_"+token) || strings.Contains(data, token) {
			t.Errorf("%s: the summary is not wholly inside its block", role)
		}
		second, _ := count([]byte(data))
		at = strings.Index(second, data)
		open = strings.LastIndex(second[:at], "BEGIN_DATA_")
		if second[open+len("BEGIN_DATA_"):open+len("BEGIN_DATA_")+24] == token {
			t.Errorf("%s: two renders drew the same token %s", role, token)
		}
	}
}

// test-stage-rate-limit-1189.sh AC4: every stage that can hit the provider's
// rate limit is told, in its rendered prompt, that a verb exiting 7 ends the
// stage with the exact `BLOCKED: environment: rate-limited reset=<epoch>` line
// the driver parses.
func TestRetiredJ_StagePromptsNameTheRateLimitEnding(t *testing.T) {
	for _, role := range []string{"qa", "developer", "reviewer", "security", "docs", "adversarial"} {
		req := Request{Role: role, Issue: 9, PR: 12}
		switch role {
		case "developer":
			req.PR = 0
		case "qa":
			req.QA = &QAPolicy{}
		}
		text := string(newBench(t).render(t, req).Prompt)
		if !strings.Contains(text, "exits 7 (rate-limited) ends the stage") || !strings.Contains(text, "`BLOCKED: environment: rate-limited reset=<epoch>`") {
			t.Errorf("%s: the prompt lacks the exit-7 rate-limit ending", role)
		}
	}
}

// test-prompt-embed-change.sh AC4: a docs prompt with the change embedded but
// no docs paths list carries the whole diff, in one DIFF section.
func TestRetiredJ_DocsEmbedWithoutPathsCarriesTheWholeDiff(t *testing.T) {
	const patch = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-a\n+b\n" +
		"diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-x\n+code\n"
	b := newBench(t)
	b.client.answers["diff-pr"] = say(patch)
	text := string(b.render(t, Request{Role: "docs", Issue: 468, PR: 77, EmbedChange: true}).Prompt)
	if !strings.Contains(text, patch) {
		t.Errorf("the docs prompt lacks the whole diff:\n%s", text)
	}
	if n := strings.Count(text, "----- BEGIN DIFF "); n != 1 {
		t.Errorf("%d DIFF sections, want 1", n)
	}
	if strings.Contains(text, "not embedded") {
		t.Error("the change was not embedded")
	}
}

// test-qa-no-runner-824.sh AC1-AC3 (#824): in a repo without
// tests/run-tests.sh the QA prompt, in the CI shape and the pre-CI draft shape,
// carries one `Targeted run:` line naming qa-run and verify.targeted_commands
// and no `run-tests.sh --changed`; with the runner present the line is gone
// and the prompt is otherwise the same.
func TestRetiredJ_QAPromptNamesTheTargetedRunWithoutARunner(t *testing.T) {
	render := func(t *testing.T, config string, runner bool) string {
		t.Helper()
		b := newBench(t)
		b.config = goldenConfigs[config]
		if runner {
			mustDir(t, filepath.Join(b.opt.Checkout, "tests"))
			mustWrite(t, filepath.Join(b.opt.Checkout, "tests", "run-tests.sh"), "")
		}
		req := Request{Role: "qa", Issue: 468, PR: 77, QA: &QAPolicy{}}
		if config == "gate" {
			req.QA.ReadyGateLocal = true
			b.client.answers["pr-is-draft"] = say("draft")
		}
		res, err := b.try(t, req)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.ReplaceAll(string(res.Prompt), b.opt.Checkout, "<SANDBOX>")
		got = sectionRE.ReplaceAllString(got, "----- $1 $2 <TOKEN> -----")
		got = pinRE.ReplaceAllString(got, " TALOS_DISPATCH_ID=<ID> ")
		return dataRE.ReplaceAllString(got, "${1}_DATA_<TOKEN>")
	}
	for _, config := range []string{"default", "gate"} {
		t.Run(config, func(t *testing.T) {
			without, with := render(t, config, false), render(t, config, true)
			var line string
			kept := []string{}
			for _, l := range strings.Split(without, "\n") {
				if strings.HasPrefix(l, "Targeted run:") {
					if line != "" {
						t.Errorf("a second Targeted run: line %q", l)
					}
					line = l
					continue
				}
				kept = append(kept, l)
			}
			if !strings.Contains(line, "qa-run") || !strings.Contains(line, "verify.targeted_commands") {
				t.Errorf("no runner: the Targeted run: line is %q", line)
			}
			if strings.Contains(without, "run-tests.sh --changed") || strings.Contains(without, "{{") {
				t.Errorf("no runner: the prompt still names run-tests.sh --changed or a marker:\n%s", without)
			}
			if config == "gate" && !strings.Contains(without, "Pre-CI gate") {
				t.Error("the draft did not render the pre-CI shape")
			}
			if strings.Contains(with, "Targeted run:") {
				t.Error("runner present: a Targeted run: line")
			}
			if strings.Join(kept, "\n") != with {
				t.Errorf("runner present: the prompt differs beyond the Targeted run: line\n--- without the line\n%s\n--- with the runner\n%s", strings.Join(kept, "\n"), with)
			}
		})
	}
}

// test-qa-run-driver-1131.sh AC3/AC4/AC5 (#1131): a QA dispatched after the
// driver's own qa-run is told qa-run already ran, with its exit status and the
// absolute path of its output file as step 1's output, and not to run it
// again; no line is the bare qa-run command. Without the pre-run the prompt
// keeps that command line. A claude verify.timeout_ms over the 600000 ms cap
// warns with its advice and says the driver runs qa-run before QA.
func TestRetiredJ_QAPromptAfterTheDriversQARun(t *testing.T) {
	render := func(t *testing.T, status *int, values config) (string, []string) {
		t.Helper()
		b := newBench(t)
		b.config = values
		mustDir(t, filepath.Join(b.opt.Checkout, "tests"))
		mustWrite(t, filepath.Join(b.opt.Checkout, "tests", "run-tests.sh"), "")
		req := Request{Role: "qa", Issue: 9, PR: 12, QA: &QAPolicy{}, QARunStatus: status}
		if status != nil {
			req.Worktree = b.opt.Checkout
		}
		res, err := b.try(t, req)
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Prompt), res.Warnings
	}
	bare := func(text string) int {
		n := 0
		for _, line := range strings.Split(text, "\n") {
			if strings.HasSuffix(strings.TrimSpace(line), "pipeline-criteria.sh qa-run 9 12") {
				n++
			}
		}
		return n
	}
	one := 1
	text, _ := render(t, &one, config{})
	for _, want := range []string{"`qa-run` already ran", "exit status 1). The file", "/.talos/qa-run-12.out", "step 1's output", "Do not run `qa-run 9 12` again"} {
		if !strings.Contains(text, want) {
			t.Errorf("after the pre-run the prompt lacks %q", want)
		}
	}
	if n := bare(text); n != 0 {
		t.Errorf("after the pre-run %d lines are the bare qa-run command", n)
	}
	text, _ = render(t, nil, config{})
	if n := bare(text); n != 1 {
		t.Errorf("without a pre-run %d lines are the qa-run command, want 1", n)
	}

	_, warnings := render(t, nil, config{"verify.timeout_ms": 900000, "agents.runner": "claude"})
	warn := strings.Join(warnings, "\n")
	if !strings.Contains(warn, "split verify.commands or use qa_mode ci") || !strings.Contains(warn, "`talos run` runs `qa-run` in the driver before") {
		t.Errorf("clamp warning: %q", warnings)
	}
	if _, warnings = render(t, nil, config{"verify.timeout_ms": 900000, "agents.runner": "codex"}); len(warnings) != 0 {
		t.Errorf("a codex runner is not clamped: %q", warnings)
	}
}

// test-qa-skip-targeted-859.sh AC3 (#859): with merge.required_checks set, a
// repo without tests/run-tests.sh gets the no-runner line and no skip line, and
// the pre-CI draft shape never skips.
func TestRetiredJ_QASkipLineYieldsToNoRunnerAndPreCI(t *testing.T) {
	checks := config{"merge.required_checks": []string{"ci / test"}, "verify.qa_mode": "ci"}
	b := newBench(t)
	b.config = checks
	res, err := b.try(t, Request{Role: "qa", Issue: 468, PR: 77, QA: &QAPolicy{}})
	if err != nil {
		t.Fatal(err)
	}
	text := string(res.Prompt)
	if !strings.Contains(text, "Targeted run: this repo has no") || strings.Contains(text, "Targeted run skipped:") {
		t.Errorf("no runner, required_checks set:\n%s", text)
	}

	b = newBench(t)
	b.config = checks
	mustDir(t, filepath.Join(b.opt.Checkout, "tests"))
	mustWrite(t, filepath.Join(b.opt.Checkout, "tests", "run-tests.sh"), "")
	b.client.answers["pr-is-draft"] = say("draft")
	res, err = b.try(t, Request{Role: "qa", Issue: 468, PR: 77, QA: &QAPolicy{ReadyGateLocal: true}})
	if err != nil {
		t.Fatal(err)
	}
	text = string(res.Prompt)
	if !strings.Contains(text, "Pre-CI gate") || strings.Contains(text, "Targeted run skipped:") {
		t.Errorf("pre-CI draft with required_checks:\n%s", text)
	}
}

// test-qa-skip-rule-866.sh AC2 (#866): agents/qa.md step 2 states the skip
// rule, no tests/run-tests.sh command of any form and naming --for, before the
// --changed command and before the --for text.
func TestRetiredJ_QAProfileStatesTheSkipRuleFirst(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "agents", "qa.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start, end := strings.Index(text, "\n2. "), strings.Index(text, "\n3. ")
	if start < 0 || end < start {
		t.Fatalf("agents/qa.md has no step 2")
	}
	step := strings.Join(strings.Fields(text[start:end]), " ")
	skip := strings.Index(step, "no `tests/run-tests.sh` command")
	changed := strings.Index(step, "run-tests.sh --changed origin/")
	forText := strings.Index(step, "--for <each path from pr-files>")
	if skip < 0 || changed < 0 || forText < 0 || skip > changed || skip > forText {
		t.Errorf("rule at %d, --changed at %d, --for text at %d in step 2:\n%s", skip, changed, forText, step)
	}
	if skip >= 0 && !strings.Contains(step[skip:min(len(step), skip+160)], "--for") {
		t.Errorf("the rule does not name --for: %s", step[skip:])
	}
}

// test-repo-guides-789.sh AC1, AC2, AC4 and AC5: security and adversarial
// carry the base branch's REVIEW.md as the reviewer does, without the reviewer's
// "Guide rules applied:" ask; QA carries VERIFY.md and none of REVIEW.md, and
// the reviewer none of VERIFY.md; with no guide on the base the prompt is the
// same byte for byte; the default cap is 8192 bytes.
var jTokens = regexp.MustCompile(`[A-Za-z0-9]{16,}`)

func TestRetiredJ_RepoGuidesPerRole(t *testing.T) {
	const review, verify = "Review rule: name the file\n", "Verify rule: run the smoke test\n"
	guides := map[string]string{"origin/main:REVIEW.md": review, "origin/main:VERIFY.md": verify}
	for _, c := range []struct {
		role, want, not string
		ask             bool
	}{
		{"reviewer", review, verify, true},
		{"security", review, verify, false},
		{"adversarial", review, verify, false},
		{"qa", verify, review, false},
	} {
		req := Request{Role: c.role, Issue: 468, PR: 77, ReviewIdentity: tipC + ":spec"}
		if c.role == "qa" {
			req = Request{Role: "qa", Issue: 468, PR: 77, QA: &QAPolicy{}}
		}
		b := newBench(t)
		b.repo.blobs = guides
		text := string(b.render(t, req).Prompt)
		if !strings.Contains(text, "-----\n"+c.want+"----- END GUIDE ") || strings.Contains(text, c.not) {
			t.Errorf("%s: the guide block is wrong:\n%s", c.role, text)
		}
		if strings.Contains(text, "Guide rules applied:") != c.ask {
			t.Errorf("%s: the Guide rules applied ask is %v", c.role, !c.ask)
		}

		bare, other := newBench(t), newBench(t)
		other.repo.blobs = map[string]string{"origin/main:NOTES.md": "not a guide\n"}
		// Every render draws fresh delimiter and pin tokens, so those are
		// masked before the byte-for-byte comparison.
		mask := func(p []byte) string {
			return jTokens.ReplaceAllString(pinRE.ReplaceAllString(string(p), " PIN "), "TOKEN")
		}
		if a, o := mask(bare.render(t, req).Prompt), mask(other.render(t, req).Prompt); a != o || strings.Contains(a, "GUIDE") {
			t.Errorf("%s: with no guide the prompt is not today's", c.role)
		}
	}
	req := Request{Role: "reviewer", Issue: 468, PR: 77, ReviewIdentity: tipC + ":spec"}
	b := newBench(t)
	b.repo.blobs = map[string]string{"origin/main:REVIEW.md": strings.Repeat("r", 9000) + "\n"}
	if text := string(b.render(t, req).Prompt); !strings.Contains(text, "[guide truncated at 8192 bytes]\n----- END GUIDE ") ||
		strings.Contains(text, strings.Repeat("r", 8193)) {
		t.Error("the default cap is not 8192 bytes")
	}
}

// test-ready-gate.sh PB1-PB5: the draft-order reference a draft wait points to
// (ref=draft-order) branches its QA draft guard on READY_GATE, asks pr-is-draft
// on every QA dispatch, and keeps its Order list at seven steps, one per line.
func TestRetiredJ_DraftOrderReferenceGuardAndOrder(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "skills", "pipeline", "refs", "draft-order.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	section := func(from, to string) string {
		_, rest, ok := strings.Cut(text, "\n"+from)
		if !ok {
			t.Fatalf("no %q section", from)
		}
		body, _, ok := strings.Cut(rest, "\n"+to)
		if !ok {
			t.Fatalf("no %q after %q", to, from)
		}
		return body
	}
	guard := section("## QA draft guard", "## Merge")
	for _, want := range []string{"READY_GATE", "QA is dispatched while the PR is a draft", "ready-pr follows only a QA PASS"} {
		if !strings.Contains(guard, want) {
			t.Errorf("the QA draft guard lacks %q", want)
		}
	}
	if strings.Contains(guard, "first QA dispatch") {
		t.Error("the QA draft guard asks pr-is-draft only on the first QA dispatch")
	}
	order := section("## Order", "## QA draft guard")
	steps := 0
	for _, line := range strings.Split(order, "\n") {
		if len(line) > 2 && line[0] >= '0' && line[0] <= '9' && strings.HasPrefix(line[1:], ". ") {
			steps++
			if want := strconv.Itoa(steps) + ". **"; !strings.HasPrefix(line, want) {
				t.Errorf("Order step %d does not start its own line with %q: %s", steps, want, line)
			}
		}
	}
	if steps != 7 {
		t.Errorf("the Order list has %d steps, want 7", steps)
	}
}

// test-repo-guides-789.sh AC11-AC13: the guides render the same on github,
// gitlab and azure and come from local Git, so turning them on adds no provider
// read; the repo ships its own REVIEW.md, naming a gate that fails open and a
// verb missing on one provider, and both example templates, all within the cap.
func TestRetiredJ_RepoGuidesAcrossProvidersAndShippedFiles(t *testing.T) {
	guides := map[string]string{"origin/main:REVIEW.md": "base-review-needle\n", "origin/main:VERIFY.md": "base-verify-needle\n"}
	want := map[string]string{}
	for _, p := range []string{"github", "gitlab", "azure"} {
		for _, req := range []Request{
			{Role: "reviewer", Issue: 9, PR: 77, ReviewIdentity: tipC + ":spec"},
			{Role: "qa", Issue: 9, PR: 77, QA: &QAPolicy{}},
		} {
			b, off := newBench(t), newBench(t)
			b.repo.blobs, off.repo.blobs = guides, guides
			b.config["vcs.provider"], off.config["vcs.provider"] = p, p
			off.config["review.guide"], off.config["verify.guide"] = "", ""
			text := jTokens.ReplaceAllString(pinRE.ReplaceAllString(string(b.render(t, req).Prompt), " PIN "), "TOKEN")
			text = strings.Replace(text, "VCS provider: "+p+"\n", "VCS provider: P\n", 1)
			control := string(off.render(t, req).Prompt)
			if !strings.Contains(text, "-----\nbase-") || strings.Contains(control, "GUIDE") {
				t.Errorf("%s %s: the guide is not in the prompt, or is there when off", p, req.Role)
			}
			if !slices.Equal(b.client.calls, off.client.calls) {
				t.Errorf("%s %s: the guides add provider reads: %v against %v", p, req.Role, b.client.calls, off.client.calls)
			}
			if first, ok := want[req.Role]; !ok {
				want[req.Role] = text
			} else if text != first {
				t.Errorf("%s %s: the prompt differs from github's", p, req.Role)
			}
		}
	}

	root := repoRoot(t)
	for file, phrases := range map[string][]string{
		"REVIEW.md":                   {"fails open", "GitLab"},
		"templates/REVIEW.md.example": nil,
		"templates/VERIFY.md.example": nil,
	} {
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil || len(data) > 8192 {
			t.Errorf("%s: %d bytes, err %v; want a file within the 8192-byte cap", file, len(data), err)
		}
		for _, phrase := range phrases {
			if !strings.Contains(string(data), phrase) {
				t.Errorf("%s does not name %q", file, phrase)
			}
		}
	}
}

// test-rereview-785.sh AC7 and AC11: a review role re-reviews only from its own
// findings comment, never from another role's, and the three review profiles
// define the two finding tags, that only Important blocks, the pattern rule and
// the Re-review block.
func TestRetiredJ_RereviewTakesOnlyTheRolesOwnFindings(t *testing.T) {
	req := Request{Role: "security", Issue: 468, PR: 77, EmbedChange: true, ReviewKey: keyK}
	b := reviewedBench(t)
	if res := b.render(t, req); res.Review != "full:no-reviewed-sha" {
		t.Errorf("security took the reviewer's findings: state %s", res.Review)
	}
	b = reviewedBench(t)
	own := strings.Replace(findingsAt(headB, keyK, leak), "**Agent:** reviewer (talos)", "**Agent:** security (talos)", 1)
	b.client.answers["read-comments"] = thread(t, said(bot, findingsAt(headB, keyK, leak)), said(bot, own))
	if res := b.render(t, req); res.Review != "delta" {
		t.Errorf("security's own findings: state %s, want delta", res.Review)
	}

	for _, role := range []string{"reviewer", "security", "adversarial"} {
		data, err := os.ReadFile(filepath.Join(repoRoot(t), "agents", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(strings.Fields(string(data)), " ")
		for _, words := range []string{"[Important|Nit] <path>:<line> — <text>", "Only `Important` findings block", "lists every instance", "Re-review"} {
			if !strings.Contains(text, words) {
				t.Errorf("agents/%s.md does not say %q", role, words)
			}
		}
	}
}

// test-review-convergence.sh AC31 and AC32: the developer profile's risk check
// names characters against UTF-8 bytes, a retry after a state change and test
// evidence or an explicit gap; a re-stamp prompt asks for this head's Coverage
// line in the approval body.
func TestRetiredJ_DeveloperRiskCheckAndRestampCoverage(t *testing.T) {
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(repoRoot(t), name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
	developer := read("agents/developer.md")
	for _, risk := range []string{"characters vs UTF-8 bytes", "retry after a state change", "test evidence or an explicit gap"} {
		if !strings.Contains(developer, risk) {
			t.Errorf("agents/developer.md does not check %q", risk)
		}
	}
	if !strings.Contains(read("templates/prompts/restamp.md"), "add `--body-file -`; the body carries this head's `Coverage` line") {
		t.Error("the re-stamp prompt does not ask for the Coverage line")
	}
}

// test-role-pilot.sh: a nominated issue's pilot keeps its full duty and is
// narrowed only for proven repeat work, a reviewer delta re-review or a
// developer fix round, never on a full or not-embedded change; automatic
// selection is off unless pipeline.consolidate_roles is true, and then adds
// the docs and boundary checks to the developer and the adversarial and
// security duties to the reviewer, which earns no other role's approval.
func TestRetiredJ_RolePilotNarrowingAndAutomaticText(t *testing.T) {
	const rereview, fixRound = "Re-review: trace new commits", "Fix round: recheck only affected docs"
	prior, err := FindingsBatch([]RoleReport{{"reviewer", tagged}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := Request{Role: "reviewer", Issue: 468, PR: 77, EmbedChange: true, ReviewKey: keyK}
	developer := Request{Role: "developer", Issue: 468}
	fix := Request{Role: "developer", Issue: 468, PR: 77, Shape: FixRound, Prior: prior}
	render := func(b *bench, req Request, config map[string]any) string {
		for k, v := range config {
			b.config[k] = v
		}
		return string(b.render(t, req).Prompt)
	}
	nominated := map[string]any{"pipeline.role_pilot_issue": 468}
	plainReviewer := reviewer
	plainReviewer.EmbedChange = false
	tooLarge := reviewedBench(t)
	tooLarge.opt.ChangeMaxBytes = 50
	changed := reviewedBench(t)
	changed.repo.below = nil
	for _, c := range []struct {
		name    string
		text    string
		line    string
		narrows bool
	}{
		{"reviewer delta", render(reviewedBench(t), reviewer, nominated), rereview, true},
		{"reviewer, no embed", render(reviewedBench(t), plainReviewer, nominated), rereview, false},
		{"reviewer too-large", render(tooLarge, reviewer, nominated), rereview, false},
		{"reviewer full diff", render(changed, reviewer, nominated), rereview, false},
		{"developer first", render(newBench(t), developer, nominated), fixRound, false},
		{"developer fix round", render(newBench(t), fix, nominated), fixRound, true},
	} {
		if !strings.Contains(c.text, "Role pilot:") || strings.Contains(c.text, c.line) != c.narrows {
			t.Errorf("%s: pilot narrowed %v, want %v", c.name, !c.narrows, c.narrows)
		}
	}
	if text := render(reviewedBench(t), reviewer, nominated); !strings.Contains(text, "validation, injection, authorization") {
		t.Error("a re-review lost the security trace")
	}
	for _, off := range []map[string]any{{"pipeline.consolidate_roles": false}, {}} {
		if strings.Contains(render(newBench(t), developer, off)+render(reviewedBench(t), plainReviewer, off), "Role pilot") {
			t.Errorf("automatic mode with %v selected a pilot", off)
		}
	}
	auto := map[string]any{"pipeline.consolidate_roles": true}
	for _, text := range []string{render(newBench(t), developer, auto), render(newBench(t), fix, auto)} {
		if !strings.Contains(text, "update affected README, docs") || !strings.Contains(text, "absent vs inherited fields, failures, equality and retries") {
			t.Error("the automatic developer lacks the docs or boundary checks")
		}
	}
	text := render(reviewedBench(t), plainReviewer, auto)
	for _, duty := range []string{"try to break the change", "validation, injection, authorization", "Return only reviewer judgments, never security,"} {
		if !strings.Contains(text, duty) {
			t.Errorf("the automatic reviewer lacks %q", duty)
		}
	}
	if strings.Contains(render(newBench(t), developer, nominated)+render(reviewedBench(t), plainReviewer, nominated), "break the change") ||
		strings.Contains(render(newBench(t), developer, nominated), "absent vs inherited") {
		t.Error("a nomination took the automatic text")
	}
}

// Ported from tests/test-run-developer-brief-1111.sh AC1-AC3, AC5: the developer
// brief the driver dispatches says the stage works in the driver's checkout under
// either isolation, with no worktree placeholder or flag and the commit rule;
// without the driver the interactive worktree note and --worktree hint stay.
func TestRetiredJ_DeveloperBriefUnderTheDriver(t *testing.T) {
	for _, isolation := range []string{"worktree", "branch"} {
		b := newBench(t)
		b.config["execution.isolation"] = isolation
		sent := string(b.render(t, Request{Role: "developer", Issue: 9, DriverCheckout: true}).Prompt)
		for _, want := range []string{
			"You are the Developer.",
			"You are NOT worktree-isolated. Your working directory IS the driver's checkout",
			"pipeline-verify.sh --issue 9 -- <cmd...>",
			"Commit only the files this issue needs, and never an untracked file you did not create.",
			"it leaves the untracked files that predate this stage",
		} {
			if !strings.Contains(sent, want) {
				t.Errorf("isolation %s, driver: no %q", isolation, want)
			}
		}
		for _, unwanted := range []string{"ABSOLUTE_PATH_OF_THIS_WORKTREE", "You ARE worktree-isolated.", "--worktree",
			"clean and level with", "skip the checkpoint"} {
			if strings.Contains(sent, unwanted) {
				t.Errorf("isolation %s, driver: the brief has %q", isolation, unwanted)
			}
		}
	}

	b := newBench(t)
	b.config["execution.isolation"] = "worktree"
	inter := string(b.render(t, Request{Role: "developer", Issue: 9}).Prompt)
	for _, want := range []string{
		"Worktree path: <ABSOLUTE_PATH_OF_THIS_WORKTREE>\nYou ARE worktree-isolated.",
		"pipeline-verify.sh --issue 9 [--worktree <ABSOLUTE_PATH_OF_THIS_WORKTREE>] -- <cmd...>\n(worktree isolation: pass --worktree; branch isolation: omit it.)",
	} {
		if !strings.Contains(inter, want) {
			t.Errorf("interactive: no %q", want)
		}
	}
	if strings.Contains(inter, "driver's checkout") {
		t.Error("the interactive brief speaks of a driver")
	}
}

// Ported from tests/test-run-docs-worktree.sh AC8: the docs prompt carries the
// PR worktree's absolute path and leaves no placeholder for the agent to fill.
func TestRetiredJ_DocsPromptNamesItsWorktree(t *testing.T) {
	work := t.TempDir()
	sent := string(newBench(t).render(t, Request{Role: "docs", Issue: 9, PR: 12, Worktree: work}).Prompt)
	if !strings.Contains(sent, "Worktree path: "+work+"\n") {
		t.Errorf("the docs prompt does not name %s", work)
	}
	if strings.Contains(sent, "ABSOLUTE_PATH") || strings.Contains(sent, "{{WORKTREE_PATH}}") {
		t.Error("the docs prompt left a worktree placeholder")
	}
}

// Ported from tests/test-run-repeat-stamped-671.sh AC1 (#671): the docs prompt
// names the issue it documents, with no {{ISSUE}} left unrendered.
func TestRetiredJ_DocsPromptNamesTheIssue(t *testing.T) {
	sent := string(newBench(t).render(t, Request{Role: "docs", Issue: 9, PR: 12}).Prompt)
	if !strings.Contains(sent, "issue #9") {
		t.Errorf("the docs prompt does not name issue #9:\n%s", sent)
	}
	if strings.Contains(sent, "{{ISSUE}}") {
		t.Error("the docs prompt left {{ISSUE}} unrendered")
	}
}

// ── test-role-profile-quoting.sh (#340, #342, #452, #1540) ───────────────────
// The role profiles and the pipeline playbook are the instructions an agent
// copies into its shell. Issue titles and bodies are reporter-controlled, so a
// recipe that puts a free-text placeholder inside shell quotes, behind a fixed
// or unquoted heredoc delimiter, or in a fixed /tmp path lets that text run.
// jQuotingScan is the retired test's scanner, rule for rule: Go's regexp has
// no lookbehind, so the two places that used one check the byte by hand.

var (
	jNumeric = regexp.MustCompile(`<(N|PR|PR_NUMBER|id|K|J|E|i|n|M|pr|issue-n)>`)
	jAngle   = regexp.MustCompile(`<[^<>]+>|…|\.\.\.`)
	jBrace   = regexp.MustCompile(`\{[A-Za-z_][^{}\n]*\}`)
	jNames   = `(?:[A-Z][A-Z0-9]*_)*(?:SUMMARY|DETAILS|BLOCKED_BY|ATTENTION_REPORT|SPEC_BODY|COMMENT_BODY` +
		`|TITLE|MSG|MESSAGE|TEXT|REPORT|FINDINGS|REASON|DESCRIPTION|PROMPT)`
	// verb -> index of the free-text positional argument after the verb
	jVCS = map[string]int{"create-pr": 1, "create-issue": 0, "slug-for": 0, "comment-issue": 1,
		"comment-pr": 1, "approve-pr": 1, "close-issue": 1}
	jCommand   = regexp.MustCompile(`(?:pipeline-|/bin/talos" )(vcs|notify)\b(?:\.sh)?`)
	jFlagText  = regexp.MustCompile(`(?s)--(?:summary|verdict)(?:=|\s+)("(?:[^"\\]|\\.)*"|'[^']*')`)
	jPiped     = regexp.MustCompile(`(?s)(?:printf\s+'[^']*'|echo(?:\s+-[a-zA-Z]+)?)\s+("(?:[^"\\]|\\.)*"|'[^']*')\s*\|\s*(?:bash\s+)?\S*(?:pipeline-|/bin/talos" )`)
	jPrintf    = regexp.MustCompile(`(?s)printf\s+'%s'\s+("(?:[^"\\]|\\.)*")`)
	jHereStr   = regexp.MustCompile(`(?s)<<<\s*("(?:[^"\\]|\\.)*"|'[^']*'|\$'[^']*')`)
	jAssign    = regexp.MustCompile(`(?s)\b(?:` + jNames + `)=("(?:[^"\\]|\\.)*"|'[^']*'|\$'[^']*'|<[^<>\s]+>)`)
	jDelimiter = regexp.MustCompile(`\A-?[ \t]*(?:'([^'\n]*)'|"([^"\n]*)"|(\\?[A-Za-z_][A-Za-z0-9_<>.-]*))`)
	jTmp       = regexp.MustCompile(`/tmp/[A-Za-z0-9_<$-]|/tmp\}/[A-Za-z0-9_<$-]`)
	jMktempU   = regexp.MustCompile(`mktemp\s+(?:-\w+\s+)*-u\b`)
	jOther     = regexp.MustCompile("(?:pipeline-status\\.sh|/bin/talos\" status)\\s+\\S+\\s+(\"(?:[^\"\\\\]|\\\\.)*\")|\\bgh\\s+pr\\s+comment\\b[^\\n`]*?--body\\s+(\"(?:[^\"\\\\]|\\\\.)*\")")
)

// jFree says whether text holds a placeholder: <...>, {x} not after a $, or an
// ellipsis; bare issue and PR number placeholders do not count.
func jFree(text string) bool {
	text = jNumeric.ReplaceAllString(text, "")
	if jAngle.MatchString(text) {
		return true
	}
	for _, m := range jBrace.FindAllStringIndex(text, -1) {
		if m[0] == 0 || text[m[0]-1] != '$' {
			return true
		}
	}
	return false
}

type jToken struct{ kind, text string }

// jShellWords reads up to limit shell words after pos; a newline is
// whitespace, so a command wrapped across prose lines is still one command.
func jShellWords(text string, pos, limit int) []jToken {
	var out []jToken
	i, n := pos, len(text)
	for len(out) < limit {
		for i < n && (strings.IndexByte(" \t\r\n", text[i]) >= 0 || strings.HasPrefix(text[i:], "\\\n")) {
			if strings.HasPrefix(text[i:], "\\\n") {
				i += 2
			} else {
				i++
			}
		}
		if i >= n || strings.IndexByte("`;|&)", text[i]) >= 0 || strings.HasPrefix(text[i:], "<<") {
			break
		}
		switch text[i] {
		case '"':
			j := i + 1
			for j < n && text[j] != '"' {
				if text[j] == '\\' {
					j += 2
				} else {
					j++
				}
			}
			out = append(out, jToken{"dq", text[i+1 : min(j, n)]})
			i = j + 1
		case '\'':
			j := n
			if k := strings.IndexByte(text[i+1:], '\''); k >= 0 {
				j = i + 1 + k
			}
			out = append(out, jToken{"sq", text[i+1 : j]})
			i = j + 1
		case '<':
			j := n
			if k := strings.IndexByte(text[i:], '>'); k >= 0 {
				j = i + k + 1
			}
			out = append(out, jToken{"bare", text[i:j]})
			i = j
		default:
			j := i
			for j < n && strings.IndexByte(" \t\r\n`;|&)", text[j]) < 0 {
				j++
			}
			out = append(out, jToken{"bare", text[i:j]})
			i = j
		}
	}
	return out
}

// jQuotingScan returns the 1-based lines of text that hold an unsafe form.
func jQuotingScan(text string) []int {
	seen := map[int]bool{}
	hit := func(pos int) { seen[strings.Count(text[:pos], "\n")+1] = true }
	quoted := func(t jToken) bool { return (t.kind == "dq" || t.kind == "sq") && jFree(t.text) }
	// (a) the free-text argument of a vcs or notify command, wrapped or not
	for _, m := range jCommand.FindAllStringSubmatchIndex(text, -1) {
		toks := jShellWords(text, m[1], 12)
		var idx int
		if text[m[2]:m[3]] == "vcs" {
			vi := slices.IndexFunc(toks, func(t jToken) bool { return !strings.HasPrefix(t.text, "--") })
			if vi < 0 {
				continue
			}
			off, ok := jVCS[toks[vi].text]
			if !ok {
				continue
			}
			idx = vi + 1 + off
		} else {
			if len(toks) > 0 && toks[0].text == "--render" {
				continue
			}
			idx = 2 // <event> <ref> <message> [thread_key]
		}
		switch {
		case idx < len(toks) && quoted(toks[idx]):
			hit(m[0])
		case idx < len(toks) && toks[idx].kind == "bare" && jFree(toks[idx].text) && !strings.HasPrefix(toks[idx].text, "-"):
			hit(m[0]) // form 5: comment-issue <N> <summary>
		case slices.ContainsFunc(toks[:min(idx+1, len(toks))], quoted):
			hit(m[0]) // form 7: a quoted placeholder in another slot
		}
	}
	// (b) --summary/--verdict, printf or echo piped into a stdin route,
	// printf '%s' "...", here-strings, free-text variable assignments
	for _, re := range []*regexp.Regexp{jFlagText, jPiped, jPrintf, jHereStr, jAssign} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			if jFree(text[m[2]:m[3]]) {
				hit(m[0])
			}
		}
	}
	// (c) a heredoc delimiter must be quoted and exactly the TALOS_<rand>
	// placeholder; <<< is a here-string, not a heredoc
	for i := 0; i+2 <= len(text); i++ {
		if text[i:i+2] != "<<" || i > 0 && text[i-1] == '<' || i+2 < len(text) && text[i+2] == '<' {
			continue
		}
		m := jDelimiter.FindStringSubmatchIndex(text[i+2:])
		if m == nil {
			continue
		}
		single, double := m[2] >= 0, m[4] >= 0
		switch {
		case !single && !double:
			hit(i)
		case single && text[i+2+m[2]:i+2+m[3]] != "TALOS_<rand>", double && text[i+2+m[4]:i+2+m[5]] != "TALOS_<rand>":
			hit(i)
		}
		i += 2 + m[1] - 1
	}
	// (d) fixed temp paths, and mktemp -u, which names a path without making it
	for _, re := range []*regexp.Regexp{jTmp, jMktempU} {
		for _, m := range re.FindAllStringIndex(text, -1) {
			hit(m[0])
		}
	}
	// form 8: commands outside vcs/notify that take free text
	for _, m := range jOther.FindAllStringSubmatchIndex(text, -1) {
		arg := ""
		if m[2] >= 0 {
			arg = text[m[2]:m[3]]
		} else if m[4] >= 0 {
			arg = text[m[4]:m[5]]
		}
		if jFree(arg) {
			hit(m[0])
		}
	}
	var lines []int
	for line := range seen {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

// test-role-profile-quoting.sh: no shipped role profile, playbook or playbook
// reference puts free text inside quotes, behind a fixed heredoc delimiter or
// in a fixed /tmp path, and the scan covers a non-empty, readable file list.
func TestRetiredJ_ProfilesKeepFreeTextOutOfTheShell(t *testing.T) {
	root := repoRoot(t)
	var files []string
	for _, pattern := range []string{"agents/*.md", "skills/*/SKILL.md", "skills/*/refs/*.md"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	if len(files) < 10 {
		t.Fatalf("the scan has %d files: the file list is broken", len(files))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("cannot scan %s: %v", file, err)
		}
		lines := strings.Split(string(data), "\n")
		for _, n := range jQuotingScan(string(data)) {
			rel, _ := filepath.Rel(root, file)
			t.Errorf("%s:%d: free text in the shell: %.140s", rel, n, strings.TrimSpace(lines[n-1]))
		}
	}
}

// test-role-profile-quoting.sh AC8 (#1540): each judging role posts its verdict
// or approval body on stdin behind the quoted fresh delimiter, opens no other
// heredoc and never takes a body from a double-quoted --body-file argument;
// the developer opens its PR with the title on stdin the same way.
func TestRetiredJ_ProfilesPostBodiesBehindAFreshDelimiter(t *testing.T) {
	const fresh = "<<'TALOS_<rand>'"
	quotedBody := regexp.MustCompile(`--body-file[[:space:]]+"|--body-file="`)
	read := func(role string) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(repoRoot(t), "agents", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(string(data), "\n")
	}
	for _, role := range []string{"reviewer", "security", "adversarial", "validator", "qa", "docs"} {
		stdin, other, quoted := 0, 0, 0
		for _, line := range read(role) {
			if strings.Contains(line, fresh) && strings.Contains(line, "--body-file -") {
				stdin++
			}
			if strings.Contains(line, "<<") && !strings.Contains(line, fresh) {
				other++
			}
			if quotedBody.MatchString(line) {
				quoted++
			}
		}
		if stdin < 1 || other != 0 || quoted != 0 {
			t.Errorf("agents/%s.md: %d stdin body lines (want at least 1), %d other heredocs, %d quoted --body-file arguments", role, stdin, other, quoted)
		}
	}
	titles := 0
	for _, line := range read("developer") {
		if strings.Contains(line, fresh) && strings.Contains(line, "create-pr <branch> - ") {
			titles++
		}
	}
	if titles != 1 {
		t.Errorf("agents/developer.md has %d create-pr lines with the title on stdin behind the fresh delimiter, want 1", titles)
	}
}

// jPre340 holds the nine unsafe recipes on main before #340 (29dc539),
// verbatim from tests/fixtures/pre-340-unsafe-recipes.md; ~ stands for a
// backtick.
const jPre340 = `<!-- The nine unsafe recipes on main before #340 (29dc539), verbatim. tests/test-role-profile-quoting.sh asserts the scanner flags every case. -->

<!-- case 1: wrapped printf with a double-quoted placeholder body (agents/developer.md) -->
6. Write the PR body to a temp file (multi-line OK):
   ~printf '%s' "<spec summary>\n\nTest types: <unit / regression / e2e — list
   what you added; for any type skipped, say why>\n\nCloses #<N>" >
   /tmp/pr-body-<N>.md~. Use "Part of #<N>" instead of "Closes #<N>" for all
   but the last PR on multi-PR issues.

<!-- case 2: create-pr with a double-quoted title (agents/developer.md) -->
7. **Open the PR** — this is the completion signal:
   ~bash scripts/pipeline-vcs.sh create-pr <branch> "<title>" /tmp/pr-body-<N>.md~.

<!-- case 3: comment-issue with a double-quoted spec (agents/pm.md) -->
Post: ~bash scripts/pipeline-vcs.sh comment-issue <N> "**PM spec:** ..."~. If
the post fails, report it in your final message and do not advance the label.

<!-- case 4: printf body to a fixed temp path (skills/pipeline/SKILL.md) -->
   - Write the body to a temp file: ~printf '%s' "<body>" > /tmp/sub-issue-<i>.md~

<!-- case 5: create-issue, independent sub-task (skills/pipeline/SKILL.md) -->
     ~~~bash
     bash scripts/pipeline-vcs.sh create-issue "<sub-task title>" /tmp/sub-issue-<i>.md \
       --label pipeline:ready --label epic:<N>

<!-- case 6: create-issue, dependent sub-task (skills/pipeline/SKILL.md) -->
     ~~~bash
     bash scripts/pipeline-vcs.sh create-issue "<sub-task title>" /tmp/sub-issue-<i>.md \
       --label epic:<N>

<!-- case 7: wrapped comment-issue, quoted argument on the next line (skills/pipeline/SKILL.md) -->
   bash scripts/pipeline-vcs.sh comment-issue <N> \
     "**Planner:** decomposed into sub-issues: <list of #SUB_N>"

<!-- case 8: slug-for with a double-quoted title (skills/pipeline/SKILL.md) -->
is ~bash scripts/pipeline-vcs.sh slug-for "<title>"~; prefix is ~feat/~ when the

<!-- case 9: create-pr --draft, verb on the line after the script name (skills/pipeline/SKILL.md) -->
after ~Verify timeout:~: ~Open the PR as a DRAFT: bash scripts/pipeline-vcs.sh
create-pr <branch> "<title>" <body-file> --draft~. Every developer dispatch
`

// test-role-profile-quoting.sh controls: the scanner flags every unsafe form
// the #351 security verdict listed (here-strings, piped echo/printf, unquoted
// and fixed delimiters, bare and ANSI-C placeholders, free-text variable
// names, other slots, other commands, --summary=/--verdict, mktemp -u and
// /tmp paths, wrapped commands), leaves the safe forms alone, and flags each
// of the nine recipes that were unsafe before #340.
func TestRetiredJ_QuotingScannerControls(t *testing.T) {
	for _, bad := range []string{
		`"${TALOS_HOME:-$HOME/.talos}/bin/talos" vcs create-pr <branch> "<title>" body.md`,
		`bash scripts/pipeline-vcs.sh create-pr <branch> "<title>" body.md`,
		`bash scripts/pipeline-vcs.sh create-issue "<sub-task title>" f.md --label x`,
		`bash scripts/pipeline-vcs.sh slug-for "<title>"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> "**PM spec:** ..."`,
		`bash scripts/pipeline-vcs.sh comment-pr <pr> "<findings>"`,
		`bash scripts/pipeline-vcs.sh approve-pr <pr> "<summary>"`,
		`bash scripts/pipeline-vcs.sh close-issue <id> "implemented on branch <branch>"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> "done …"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> "done {summary}"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> '<summary>'`,
		`bash scripts/pipeline-notify.sh qa "#<N>" "<subagent summary>" <N>`,
		`bash scripts/pipeline-notify.sh blocked "#<N>" "QA failed: <criterion>" <N>`,
		`bash scripts/pipeline-hooks.sh post_stage qa qa 42 --summary "<what happened>"`,
		`printf '%s' "<body>" > f.md`,
		`SUMMARY="<one-line>" DETAILS="<bullets>"`,
		`BLOCKED_BY="<file>:<quoted line>"`,
		`cat > f <<'EOF'`,
		`cat > f <<'TALOS_EOF'`,
		`cat > f <<EOF`,
		`read -r -d '' X <<"EOF" || true`,
		`body in /tmp/pr-body-<N>.md`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> - <<< "<summary>"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> --body-file - <<< "<summary>"`,
		`echo "<summary>" | bash scripts/pipeline-notify.sh qa "#<N>" - <N>`,
		`printf '%s\n' "<summary>" | bash scripts/pipeline-vcs.sh comment-pr <PR> --body-file -`,
		`cat > f <<TALOS_<rand>`,
		`cat > f <<-TALOS_<rand>`,
		`cat > f <<\EOF`,
		`cat > f <<'END OF BODY'`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> <summary>`,
		`bash scripts/pipeline-notify.sh qa "#<N>" <summary> <N>`,
		`SUMMARY=<one-line>`,
		`SUMMARY=$'<one-line>'`,
		`MSG="<summary>"`,
		`TITLE="<issue title>"`,
		`bash scripts/pipeline-notify.sh info "<issue title>" - <N>`,
		`bash scripts/pipeline-status.sh <N> "<text>"`,
		`gh pr comment <PR> --body "<findings>"`,
		`bash scripts/pipeline-hooks.sh post_stage qa qa 42 --summary="<what happened>"`,
		`bash scripts/pipeline-hooks.sh post_stage qa qa 42 --verdict "<verdict>"`,
		`F="${TMPDIR:-/tmp}/pr-body-<N>.md"`,
		`F=/tmp/$N-body.md`,
		`F="$(mktemp -u)"`,
		// a quoted argument on a backslash continuation line
		"bash scripts/pipeline-vcs.sh comment-issue <N> \\\n  \"**Planner:** done <list>\"",
		// a command wrapped across prose lines, no backslash
		"run `bash scripts/pipeline-vcs.sh\ncreate-pr <branch> \"<title>\" <body-file> --draft`",
		// a printf body wrapped across prose lines
		"use `printf '%s' \"<spec summary>\\n\\nTest types: <unit>\n  say why>\" >\n  f.md`",
		// a placeholder that itself spans a line break
		"bash scripts/pipeline-vcs.sh comment-issue <N> \"done <the\n   findings list>\"",
		// a notify message wrapped across lines
		"bash scripts/pipeline-notify.sh info \"merge-base\" \"#<N> sibling PR #<PR>\n   synced (<mechanism>)\" <N>",
	} {
		if len(jQuotingScan(bad+"\n")) == 0 {
			t.Errorf("not flagged: %q", bad)
		}
	}
	for _, good := range []string{
		`bash scripts/pipeline-vcs.sh create-pr <branch> "$PR_TITLE" "$BODY_FILE"`,
		`bash scripts/pipeline-vcs.sh slug-for "$ISSUE_TITLE"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> "**PM:** skipped, issue body is the spec"`,
		`bash scripts/pipeline-vcs.sh comment-pr <PR_NUMBER> "$COMMENT_BODY"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> --body-file - <<'TALOS_<rand>'`,
		`bash scripts/pipeline-vcs.sh approve-pr <pr> --body-file - <<'TALOS_<rand>'`,
		`bash scripts/pipeline-vcs.sh close-issue <N> "closed by PR #<PR_NUMBER>"`,
		`bash scripts/pipeline-vcs.sh label-issue <N> --add pipeline:dev --remove pipeline:confirmed`,
		`bash scripts/pipeline-notify.sh qa "#<N>" - <N> <<'TALOS_<rand>'`,
		`bash scripts/pipeline-notify.sh merged "#<N>" "PR #<PR_NUMBER> merged" <N>`,
		`bash scripts/pipeline-notify.sh info "backlog" "K blocked issues, J blocked PRs: #a, PR #b" backlog`,
		`bash scripts/pipeline-notify.sh --render slack qa "#42" "<sample>"`,
		`BODY_FILE="$(mktemp)"`,
		`DETAILS="$ITEMS"`,
		`HEADER="<HEADER>" VERDICT="<VERDICT>"`,
		`bash scripts/pipeline-hooks.sh post_stage qa qa 42 --summary - <<'TALOS_<rand>'`,
		`bash scripts/pipeline-hooks.sh post_stage qa qa 42 --summary-file "$SUMMARY_FILE"`,
		`bash scripts/pipeline-vcs.sh comment-issue <N> - <<'TALOS_<rand>'`,
		`bash scripts/pipeline-notify.sh qa "#<N>" - <N> <<-'TALOS_<rand>'`,
		"printf \"%s\n\" \"$SUMMARY\" | bash scripts/pipeline-notify.sh qa \"#<N>\" - <N>",
		`cat > f <<"TALOS_<rand>"`,
		`F="$(mktemp)"`,
	} {
		if lines := jQuotingScan(good + "\n"); len(lines) != 0 {
			t.Errorf("a safe form was flagged: %q", good)
		}
	}
	fixture := strings.ReplaceAll(jPre340, "~", "`")
	lines := strings.Split(fixture, "\n")
	var starts []int
	for i, line := range lines {
		if strings.HasPrefix(line, "<!-- case ") {
			starts = append(starts, i+1)
		}
	}
	if len(starts) != 9 {
		t.Fatalf("the fixture holds %d recipes, want 9", len(starts))
	}
	starts = append(starts, len(lines)+2)
	hits := jQuotingScan(fixture)
	for n := range 9 {
		if !slices.ContainsFunc(hits, func(h int) bool { return starts[n] <= h && h < starts[n+1] }) {
			t.Errorf("pre-#340 recipe %d is not flagged", n+1)
		}
	}
}

// #1787 AC1: with verify.qa_mode=ci and the driver's qa-run already run, the QA
// prompt takes that run as the head's verify evidence: it directs no separate
// foreground verify (no targeted run, no full-suite gate) and no CI wait over
// the claude harness's 600000 ms foreground cap.
func TestRetiredJ_DriversQARunIsTheVerifyEvidence1787(t *testing.T) {
	const evidence = "Verify evidence: the driver's `qa-run`"
	render := func(t *testing.T, policy *QAPolicy, draft bool, status *int) string {
		t.Helper()
		b := newBench(t)
		b.config = config{"merge.required_checks": []string{"ci / test"}, "verify.qa_mode": "ci",
			"verify.timeout_ms": 2400000, "verify.ci_wait_s": 900, "agents.runner": "claude"}
		if draft {
			b.client.answers["pr-is-draft"] = say("draft\n")
		}
		mustDir(t, filepath.Join(b.opt.Checkout, "tests"))
		mustWrite(t, filepath.Join(b.opt.Checkout, "tests", "run-tests.sh"), "")
		res, err := b.try(t, Request{Role: "qa", Issue: 9, PR: 12, QA: policy, QARunStatus: status, Worktree: b.opt.Checkout})
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Prompt)
	}
	for _, tc := range []struct {
		name   string
		policy *QAPolicy
		draft  bool
	}{{"AC1 ci", &QAPolicy{}, false}, {"AC1 a draft with a local gate", &QAPolicy{ReadyGateLocal: true}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ran := 0
			text := render(t, tc.policy, tc.draft, &ran)
			if !strings.Contains(text, evidence) {
				t.Errorf("the prompt does not take the driver's qa-run as the verify evidence:\n%s", text)
			}
			for _, bad := range []string{"Targeted run skipped:", "Pre-CI gate", "pipeline-verify.sh --all"} {
				if strings.Contains(text, bad) {
					t.Errorf("a separate verify is still directed (%q):\n%s", bad, text)
				}
			}
			waits := regexp.MustCompile(`--wait (\d+)`).FindAllStringSubmatch(text, -1)
			if len(waits) == 0 && !tc.draft {
				t.Errorf("no CI wait rendered, so the cap is untested:\n%s", text)
			}
			for _, m := range waits {
				if wait, _ := strconv.Atoi(m[1]); wait > 600 {
					t.Errorf("the CI wait is %s s, over the 600 s foreground cap", m[1])
				}
			}
			// Without the driver's run the prompt keeps its own verify.
			without := render(t, tc.policy, tc.draft, nil)
			if strings.Contains(without, evidence) || !strings.Contains(without, "qa-run 9 12") {
				t.Errorf("without the driver's qa-run the prompt changed shape:\n%s", without)
			}
		})
	}
}

// #1787 AC1: verify.ci_covers=false keeps the budgeted targeted run in both QA
// forms, ci and the draft pre-ci one, with the driver's qa-run present.
func TestRetiredJ_CiCoversFalseKeepsTargetedRun1787(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *QAPolicy
		draft  bool
	}{{"AC1 ci form", &QAPolicy{}, false}, {"AC1 pre-ci form", &QAPolicy{ReadyGateLocal: true}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			b.config = config{"merge.required_checks": []string{"ci / test"}, "verify.qa_mode": "ci", "verify.ci_covers": "false",
				"verify.timeout_ms": 2400000, "agents.runner": "claude"}
			if tc.draft {
				b.client.answers["pr-is-draft"] = say("draft\n")
			}
			mustDir(t, filepath.Join(b.opt.Checkout, "tests"))
			mustWrite(t, filepath.Join(b.opt.Checkout, "tests", "run-tests.sh"), "")
			ran := 0
			res, err := b.try(t, Request{Role: "qa", Issue: 9, PR: 12, QA: tc.policy, QARunStatus: &ran, Worktree: b.opt.Checkout})
			if err != nil {
				t.Fatal(err)
			}
			text := string(res.Prompt)
			if tc.draft && !strings.Contains(text, "--budget-s") {
				t.Errorf("draft lost the budgeted targeted run:\n%s", text)
			}
			for _, bad := range []string{"run no `tests/run-tests.sh` command of any form", "Step 2: none", "run no test command of your own."} {
				if strings.Contains(text, bad) {
					t.Errorf("the targeted run is forbidden (%q) although CI does not cover every command:\n%s", bad, text)
				}
			}
		})
	}
}
