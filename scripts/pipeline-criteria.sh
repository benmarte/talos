#!/usr/bin/env bash
# pipeline-criteria.sh -- map a spec's acceptance criteria to test results by
# id (#421). ids, map and report are pure text processing: no network, no LLM,
# no git. qa-run (#549) and red-check (#747) are the verbs that drive git and the
# test runner.
#
# The PM numbers each criterion `AC<n>` and marks it `(test)`,
# `(same: <why>)` (behaviour that must not change: green at the red commit and
# at the head, #715), `(covered: <test name>)` (an existing test already proves
# it: green at the head only) or `(prose: <reason>)`; the developer makes each
# (test) criterion a case inside the feature's existing test whose label starts
# with its id
# (`AC2 rejects an expired token`), so a runner's own output maps back to the
# criterion. Talos's test helpers print one assertion label per line,
# `  ok  <label>` or `FAIL  <label>`; the id is the first word of the label.
# An id is resolved among the label lines *this branch adds or changes* (#1303),
# not anywhere in the `Tests:` files: a label an earlier issue left in the same
# file is another criterion's case, so it neither collides nor is selected.
#
# Usage:
#   pipeline-criteria.sh ids <spec-file>
#       One line per criterion: `AC<n> test|same|covered|prose`. A spec with `AC<n>` ids
#       uses them. A spec with none (no PM stage: the issue's own checklist)
#       numbers its `- [ ]` / `- [x]` items 1-based; an unmarked item is test.
#       `(same)` with or without a reason is `same`; `(prose` is checked first.
#   pipeline-criteria.sh marker-rows <spec-file|->
#       One line per criterion the shared parser reads, as
#       `<line index>\t<AC id>\t<kind>\t<marker start>\t<marker end>`: the marker
#       span is -1 when the line has none and the end is -1 when it is unclosed
#       (#1402: lets a reader strip kind markers with the shared parse_criteria,
#       never a second parser). `-` reads the spec from stdin. A spec with no
#       criteria prints nothing and exits 0.
#   pipeline-criteria.sh map <runner-output-file> [--spec <spec-file>] \
#                            [--pass-re <ERE>] [--fail-re <ERE>]
#       `AC<n> pass|fail` for each id seen in the output (`fail` when any
#       assertion for the id failed). With --spec: each (test) and (same) id of the spec,
#       `missing` when the output has no line for it (a crash, a typo).
#       Default shapes only -- never a line indented past them, which is a value
#       quoted inside a failure diagnostic rather than a result (#1283).
#       --pass-re / --fail-re (#716): extended regexes matched against one output
#       line, `{n}` replaced by the criterion number and not continuing into
#       another digit (`AC1` never matches `AC10`); a missing one is today's
#       `ok AC<n>` / `FAIL AC<n>` line. Without --spec the ids tried are AC1..AC99.
#   pipeline-criteria.sh report --spec <spec-file> --red <output> \
#                               --head <output> --red-sha <sha8> [--frozen <output>] \
#                               [--rerun <output>] [--ack-changed <reason>]
#       (--red-sha must be 7-40 hex characters, optionally followed by `+tests`
#       for the fallback red tree (#1153), else exit 2.)
#       The QA verdict lines, one per id:
#         AC<n> red@<sha8> green@head       red at the first commit, green at head
#         AC<n> green@head (red: missing)   no per-id output at red: a note
#         AC<n> FAIL vacuous (green at red@<sha8>)
#         AC<n> guard green@head (green at red@<sha8>)   #693: a vacuous line
#                                   beside a red-then-green one, no other FAIL
#         AC<n> FAIL head=<fail|missing> red=<state>
#         AC<n> prose hand-checked
#       A (covered) criterion (#1302) is checked at head only, by the name in its
#       marker (an `ok`/`FAIL` label equal to it, or starting with it and a
#       space; a Go result path equal to it; or whole ` > ` segments of a Vitest
#       or Jest result line); red and rerun never decide its line, a frozen run
#       where it fails makes it `FAIL weakened` (#1411), and it is no guard. A
#       marker no line matches as a whole may list names separated by commas,
#       and then every one must pass:
#         AC<n> PASS covered green@head
#         AC<n> FAIL covered head=<fail|missing>
#         AC<n> FAIL covered head=<fail|missing> (<name>)   one name of a list
#       A (same) criterion (#715) passes when green at red AND at head:
#         AC<n> PASS same red@<sha8> green@head
#         AC<n> PASS same green@head (red: missing)   no per-id output at red
#         AC<n> FAIL same red=<state> head=<state>    red or missing at head, or red at red
#       Exit 1 when any line is FAIL.
#       --frozen <output> (#714): the red commit's version of each Tests file the
#       PR changed since, run against the head code (parsed like --red/--head).
#       --rerun <output> (#717): the head files run a second time; a test or same
#       criterion that is fail in --head and pass in --rerun prints
#       `AC<n> FAIL flaky (failed at head, passed on re-run)`.
#       A criterion with a frozen state adds a column or fails:
#         AC<n> red@<sha8> green@head frozen@head   the red-commit test still passes
#         AC<n> FAIL weakened (red-commit test fails at head)
#         AC<n> FAIL weakened (red-commit test fails at head) same-guard-changed
#                                   #1221: a (same) criterion pass at red and at
#                                   head whose red-commit test fails at head (a
#                                   guard the fix had to change: a spec fault)
#       An existing FAIL (vacuous, head=fail) wins over weakened. No frozen state
#       for an id (its file did not change) adds no column; without --frozen the
#       output is exactly the lines above. --ack-changed <reason> (printable
#       ASCII, 1-200 chars, else usage exit 2) reports the weakened line as
#       `AC<n> weakened-ack (red-commit test fails at head; changed on purpose:
#       <reason>)`, which is not a FAIL.
#   pipeline-criteria.sh qa-run <issue> <pr> [--base <branch>] [--ack-changed <reason>]
#       The whole QA criteria check in one call (#549), run from the QA
#       worktree: tags the worktree for <issue> (best effort; the main checkout
#       is refused), checks `pr-mergeable` (CONFLICTING: nothing runs), checks
#       out the PR, reads the spec (`view-issue <issue> --spec`) and its
#       `Tests:` line, validates every item, runs the test files at the PR head
#       and at the red commit (the first commit after the merge-base), and
#       prints the `report` lines plus one verdict line.
#       Per-case selection (#1303): on the generic `verify` runner path a Tests file
#       runs with only the cases this branch added or changed -- the runner is
#       invoked once per selectable file with that file's in-scope ids: a Go
#       `*_test.go` with `-run '^<TestFunc>$/^(AC1|AC2)([^0-9]|$)'` (the enclosing
#       `func Test...` of each *in-scope* label line -- never the file's first label
#       of the id -- one invocation per func), a `*.test.*` or `*.spec.*` spec other
#       than a `.sh` one with `-t '\bAC1\b|\bAC2\b'`, or `-g` when the repo root has a
#       `playwright.config.*`. The selector goes after the file path; a `Tests:` line
#       filter still appends to every run. Everything else runs whole, as before: a
#       shell test file, a file with no id in scope or a label the runner cannot
#       locate, a `**Regression:**` file, every `verify.targeted_commands` entry and
#       the talos `tests/run-tests.sh --for` path. A spec with any (covered)
#       criterion selects nothing: every Tests file runs whole.
#       The fallback red tree (#1153): when that first commit is not tests-only,
#       the red run takes the merge-base plus the head's version of every
#       test-path file the branch changed, labelled `<mb8>+tests` in every line,
#       with `note: <why>; red proof from <mb8>+tests` (<why> is `red commit
#       <sha8> is not tests-only (...)`, or `no red commit found ...` when it is
#       the only commit). There is no frozen run then. A fallback tree git cannot
#       build (checkout, list of changed files or copy) is never a skipped proof:
#       `verdict BLOCKED environment: build the fallback red tree <mb8>+tests
#       exited <N>`, exit 5, as for verify.ready below.
#       The verdict lines:
#         qa-run: verdict PASS ...      the mechanical half passed (prose is yours);
#             `, <k> same` is named before the prose count when k > 0
#       A passing run (or one with no usable runner, exit 3) with prose criteria
#       prints `qa-run: unverifiable prose policy: note|fail ...` before the
#       verdict line (qa.unverifiable, #1095).
#       The frozen run (#714): when a Tests file differs between the red commit
#       and the head, the red commit's version of it runs against the head code
#       (one more targeted run; none when no file changed or the red proof was
#       skipped), then the head versions are put back. Each such file prints
#       `note: frozen run: <file> differs from red commit <sha8>`; the report
#       adds `frozen@head` or `FAIL weakened`. A frozen run that exits non-zero
#       with no weakened line is `qa-run: verdict FAIL frozen run exited <rc>`
#       only when it names no failed case, a criterion labelled in the red
#       versions has no result (or none has one), or a criterion has fewer
#       `ok`/`FAIL` lines than the same files gave at red (#1411; a covered
#       name's lines under a Vitest file passing whole in the frozen run are not
#       owed, #1487); else `note:
#       frozen run: exited <rc> with every criterion passing; older cases that
#       failed ...` and the names, and the verdict rests on the criteria.
#       The flaky re-run (#717): a head run that exits non-zero is run once more,
#       the same present Tests files at the head, before the red run; `report
#       --rerun <output>` turns a test or same criterion that failed at the head
#       and passed there into `AC<n> FAIL flaky (failed at head, passed on
#       re-run)`, and the verdict names it: `FAIL <n> test criteria FAIL (<k>
#       flaky)`. The driver sends a flaky-only verdict to the owner, not to a
#       fix round.
#       The regression run (#773): a `**Regression:**` line (same path parse as
#       `Tests:`; a missing file counts like a missing Tests file) names files that
#       must stay green. Each runs whole at the head, apart from the Tests run, with
#       the same runner choice; a non-zero exit is `qa-run: verdict FAIL regression
#       run exited <N>` (its FAIL lines shown). A pass adds nothing: no id in that
#       output is mapped to a criterion.
#       The e2e step (#717): verify.e2e (repo-only, default empty) is one command
#       run once from the repo root through pipeline-verify.sh, at the head, only
#       on an otherwise green verdict with tests to run. Exit 0 prints `qa-run:
#       e2e ok` and appends ` e2e ok` to the PASS line; non-zero prints `e2e
#       failure output (data):` and the last 24 lines (200 chars each) and the
#       verdict is `FAIL e2e exited <rc>`.
#       The e2e evidence (#776): verify.e2e_artifacts.{dir,include,max_files,max_mb}
#       (repo-only; dir is repo-relative, include globs match file names anywhere
#       under it; max_files 12, max_mb 25 in total; off while dir or include is
#       empty). Right after each judging run (the head run, the verify.e2e
#       command) the files of dir that match include and are not older than that
#       run are copied out of dir, so the re-run, the red run and the frozen run
#       cannot lose them; a run that wrote some replaces the earlier run's. At the
#       end of every run that got as far as the head run, PASS or FAIL, one
#       `pipeline-vcs.sh attach-files <pr> <file>...` posts them as the PR's
#       `talos:qa-evidence` comment (edited by a later round). More than max_files
#       keeps the first ones in sorted path order, a file that would push the total
#       over max_mb is skipped; each case is one `qa-run: e2e artifacts <why>`
#       line, as are `none found in <dir>` and `upload failed (exit <rc>)`. The
#       verdict line and the exit code never change. Unset: no change.
#       --ack-changed <reason> (QA, after reading the file's diff between the
#       red commit and the head) turns FAIL weakened into `weakened-ack`: the
#       frozen failure is still printed, the verdict can be PASS.
#       This runs the proof again; saved output is diagnostic only. It cannot
#       excuse missing or fewer frozen results, even for an acknowledged id,
#       or a head, flaky, missing-file or regression failure.
#       verify.ready (#751, repo-only list, default empty): shell commands run in
#       order from the repo root through pipeline-verify.sh before every run of
#       the Tests files (the head run, the re-run, the red run after its checkout,
#       the frozen run), e.g. restart the app and wait until it answers. The first
#       one to exit non-zero ends the run: HEAD and the test files are put back,
#       the verdict is `BLOCKED environment: <cmd> exited <N>` (exit 5), followed
#       by `environment failure output (data):` and the last 30 lines (200 chars
#       each); no AC line, no report. TALOS_QA_RESULTS then starts with
#       `BLOCKED environment: <cmd> exited <N>`; the driver stops `reason=
#       environment` and starts no fix round (the code is unchanged).
#       verify.teardown (#1229, repo-only list, default empty): shell commands run
#       once per call, in order, from the repo root through pipeline-verify.sh,
#       before the first verify.ready command and the head run (never again in
#       the same call), so an environment a killed verify left up is taken down
#       first. Best effort: a command that exits non-zero prints `qa-run:
#       verify.teardown: <cmd> exited <N>` (<cmd> printable characters, cut to
#       120) and the run goes on; it never changes the verdict or the exit code.
#       On a FAIL or BLOCKED verdict the run's head.out, rerun.out, red.out and
#       frozen.out (those that exist) are copied to <repo root>/.talos/qa-run-<pr>/
#       (replaced each run, removed by a run that passes) and `qa-run: raw output
#       kept in <path>` is printed before the verdict line. When verify.targeted_commands
#       loaded entries, `qa-run: targeted_commands from <config file>` says where
#       they came from.
#         qa-run: verdict FAIL <why>    exit 1
#         qa-run: verdict BLOCKED environment: <cmd> exited <N>    exit 5 (#751)
#         qa-run: verdict BLOCKED spec: <why>    exit 4 (#610): the spec is
#             unusable (the four faults of spec-usable below) and the PR was
#             not judged; no test ran
#       The Tests: line is DATA, never a command. A path must be repo-relative,
#       tracked at the PR head, match ^[A-Za-z0-9_./()[]-]+$ (the parentheses and
#       square brackets of a Next.js route group or dynamic segment, #752) and
#       not start with `-` or contain `..`; a name filter must match ^[A-Za-z0-9_|. -]+$, not
#       start with `-` and not be a runner command. Anything else is refused:
#       nothing from the spec runs and the verdict is BLOCKED. With
#       tests/run-tests.sh the files run as `--for <path> ... --strict
#       --no-cache` (a cached run cannot hide the per-id lines, and no path
#       falls back to the full suite); otherwise the first `verify:` command
#       that mentions "test" runs with the paths and filters appended as
#       separate quoted arguments. Exit 3: no usable runner.
#       verify.targeted_commands (#716, repo-only): a list of
#       {match, run, pass, fail} entries, first match wins. A Tests: file whose
#       repo-relative path fits `match` (a glob: `*` any characters but `/`, `?`
#       one, `**/` zero or more directories) runs as `run`, once per file, with
#       {file}, {class} (file name without its last extension) and {dir}
#       substituted shell-quoted (#752: already quoted, never wrap them in
#       quotes; a path of letters, digits and _ . / - is unchanged), from the
#       repo root through pipeline-verify.sh. `pass` and
#       `fail` are EREs for one output line ({n} is the criterion number; map
#       above); a missing one is today's `ok`/`FAIL` line. A file that fits no
#       entry uses the runner above. A malformed entry is skipped with one
#       stderr note naming its index. A path outside [A-Za-z0-9_./()[]-] that an
#       entry matches is `verdict BLOCKED spec`, exit 4; nothing runs.
#   pipeline-criteria.sh spec-check <spec-file>|-|--document
#       --document (#1726) reads a `view-issue --spec` JSON object from stdin
#       instead: the latest PM spec, else the issue body.
#       Would qa-run accept this spec's `Tests:` line (#594)? Pure text, the
#       parser qa-run uses; `talos.sh done pm` runs it on the spec the PM just
#       posted. `-`, /dev/stdin or a named pipe reads the spec from stdin (#892);
#       an empty one is a usage error. One line:
#         spec-check: ok
#         spec-check: refused tests-line-refused: <the parser's reason and its fix>
#         spec-check: refused tests-line-missing: <n> test criteria and no usable Tests: line (<fix>)
#         spec-check: refused tests-line-open: name the file, QA runs no file left open: <the line>
#         spec-check: refused criterion-multi-file: AC<n> names <k> Tests: files (<paths>): give each (test)/(same) criterion exactly one test file
#         spec-check: refused criteria-missing: no criteria checklist (<the line form>)
#       Each refusal is one line and says how to fix it: a note beside the list
#       moves to its own line, a path holds letters, digits and _ . / - ( ) [ ],
#       the paths go on the `Tests:` line or in a bullet list right under a bare
#       `Tests:` label (unindented bullets count; the list ends at the first
#       blank or non-bullet line), a test file is named, not left open.
#       tests-line-open (#648): the `Tests:` line or a line of its list leaves a test
#       file open (`developer's choosing`, `developer's choice`, `new or existing
#       file`, any case); every test criterion's file is on the `Tests:` line.
#       Other sections (Files likely to change) are not scanned (#752).
#       criterion-multi-file (#1479): the `Tests:` paths named on a (test)/(same)
#       criterion's own line, its indented continuation lines (up to the next
#       checkbox, blank or unindented line), or a line outside the `Tests:`
#       block that names that one id and no other; an id range (`AC1-2`,
#       `AC1-AC3`, en dash too) names every id in it. A path is named in full,
#       or by a basename no other `Tests:` path shares, also when `.,:;` end
#       the sentence after it. Two or more for one id is refused.
#       No id-collision refusal (#1303, was #975): a criterion is a case inside the
#       feature's existing test, so a `Tests:` file that already labels `AC<n>` is
#       the normal shape, not a fault. A collision is a scope question and belongs
#       to red-check, which reads the diff: only the ids this branch adds or
#       changes in two `Tests:` files collide.
#       Exit 1 on a refusal. A (same) or (covered) criterion counts as a test
#       criterion. A spec with none (prose only, or no checklist) needs no `Tests:` line and
#       is ok.
#   pipeline-criteria.sh spec-usable [--no-mapping] <issue> [<view-issue-json-file>]
#       --no-mapping (#1726, QA does not apply) skips the two `Tests:` line
#       faults and keeps every other; the file replaces the issue read.
#       Can QA use this issue's spec (#610)? The check qa-run makes, on its own:
#       the read of `view-issue <issue> --spec`, the criteria table, the
#       `Tests:` line. No git command, no test. One line:
#         spec-usable: ok                      exit 0
#         spec-usable: BLOCKED spec: <why>     exit 4
#       <why> is one of: `unreadable for issue #<N>`, `no criteria checklist`,
#       `Tests: line refused (<the parser's reason>)`, `<n> test criteria and
#       no Tests: line`, `<n> criteria describe the test suite or the diff, not
#       behaviour` (#813: a (test)/(same) criterion about test names or count,
#       skipped, removed or weakened tests, `git diff`, lint or type-check clean;
#       spec-usable prints `AC<n> describes the test suite or the diff, not
#       behaviour: mark it (prose: ...)` for each, before the BLOCKED line; a
#       (prose: ...) criterion is never read). `talos.sh run` asks it after a QA FAIL: a spec fault
#       blocks the issue instead of starting a developer fix round.
#       Before `spec-usable: ok`, advisory lines that change no exit code (#1302):
#         spec-usable: warning ticket-named-test-file <path> (...)
#             a Tests: file name holds the issue number; no `New file:` reason
#         spec-usable: warning test-cap <n> (test) criteria, ... (more than 3
#             (test) criteria and no `Test cap:` reason line)
#   pipeline-criteria.sh placement <issue>
#       Is every (test) and (same) criterion's id a case this branch added to a test
#       file the `Tests:` line names (#648; scoped to the branch in #1303)? Run from
#       the PR worktree; pure text, no test runs. The spec is read through the same
#       parse as qa-run (an unusable spec is BLOCKED). An id is in scope when it is
#       the first word of a label (`"AC2 ..."`, `ok  AC2 ...`) on a line the branch
#       adds or changes: the `+` lines of `git diff <merge-base>..HEAD`, every line
#       of a file the branch creates, and the whole file when there is no
#       merge-base to compare with. A subtest label counts as much as a top-level
#       one: `t.Run("AC2 ...`, a Go table row `{name: "AC2 ...`, `it("AC2 ...`. The
#       same id in any other file, or on a line that predates the branch, is not in
#       scope. Output and exit codes:
#         placement: ok                       exit 0
#         AC<n> not-in-tests-files            one per missing id, then
#         placement: GAP <n>                  exit 1
#         placement: BLOCKED spec: <why>      exit 4 (the spec-usable reasons)
#   pipeline-criteria.sh label-check <issue>
#       Will QA find every (test) and (same) id in the test *output*? `placement`
#       reads source labels; a runner can pass and still print none of them. The
#       developer runs this on committed work, before the final verification: the
#       `Tests:` files run once at HEAD as qa-run's head run does (same runner,
#       selection, verify.ready and verify.targeted_commands patterns, same map).
#       Prose and covered criteria are not judged. No red run, no PR, no full suite.
#         missing-label AC<n>             no result line for the id, then per file the
#                                         line shape QA reads
#         failed AC<n>                    a failing result for the id
#         label-check: ok                 exit 0
#         label-check: skipped <why>      exit 0: no (test) or (same) criteria
#         label-check: GAP <n>            exit 1: <n> ids missing
#         label-check: FAIL <why>         exit 1: a failed id or run, or a Tests file
#                                         missing or uncommitted (then nothing ran)
#         label-check: BLOCKED spec: <why>           exit 4
#         label-check: BLOCKED environment: <why>    exit 5 (verify.ready)
#       No usable runner is exit 3.
#   pipeline-criteria.sh red-check <issue> [<ref>]
#       Is each criterion's kind right at the red commit (#747)? The red proof
#       qa-run takes (the first commit after the merge-base with the base branch
#       when it is tests-only, else the fallback red tree), with the same runner
#       choice, `Tests:` parse and
#       verify.targeted_commands, but run in a throwaway detached worktree: the
#       caller's checkout, HEAD and branch are never touched. <ref> (default HEAD)
#       is the branch tip or SHA whose red commit is used. Findings first, one per
#       line, then one verdict line:
#         kind-mismatch AC<n> want=same   a (test) that is pass at the red commit
#         kind-mismatch AC<n> want=test   a (same) that is fail at the red commit
#         id-collision AC<n> file=<f>     pure text, one line per file: AC<n> is
#                                         labelled on a line the red commit adds or
#                                         changes -- the `+` lines of
#                                         `git diff <mb>..<red>` (every line of a
#                                         file absent at the merge-base; the whole
#                                         file when there is no merge-base) -- in
#                                         two or more `Tests:` files (#1303). A
#                                         merge-base label this branch leaves
#                                         untouched is out of scope and never
#                                         collides: the criterion is a case inside
#                                         that feature's existing test.
#         red-check: ok                           exit 0
#         red-check: MISMATCH <k>                 exit 1 (kind-mismatch lines only)
#         red-check: COLLISION <k>                exit 4 (wins over a mismatch, whose
#                                                 lines are still printed)
#         red-check: skipped <why>                exit 0: no `Tests:` line or no test
#                                                 criteria, no commit after the
#                                                 merge-base, or no test file in the red
#                                                 commit or tree
#         red-check: BLOCKED spec: <why>          exit 4 (the spec-usable reasons)
#         red-check: FAIL could not build the fallback red tree <mb8>+tests
#             (git exited <N>)                    exit 1 (#1153): a fault, no finding
#       A `missing` state at the red commit (no per-id output) is no finding. A
#       non-numeric issue is usage (exit 2); no usable runner is exit 3. `talos.sh
#       run` calls it once per PR after the first-round developer opens it.
#   pipeline-criteria.sh revise-spec <issue>
#       Reads `kind-mismatch AC<n> want=same|test` lines on stdin -- the only finding
#       left, `drop-file` and `to-prose` (#773) went with the drop rule they served
#       (#1303) -- and prints the issue's spec comment with just those criteria's
#       final kind markers flipped, led by
#       `**PM spec:** revised by the driver after red-check: ...` (the driver posts
#       it). Ids are read as
#       qa-run reads them: on a spec with no `AC<n>` ids (an issue body) by 1-based
#       position of the checklist line, an unmarked line counting as `(test)`; a flip
#       there inserts the marker right after the checkbox (#954). Exit 1 when no
#       finding is given or a listed criterion is not a flippable line (a
#       `revise-spec: ...` line on stderr); exit 5 when the spec is unreadable.
#   pipeline-criteria.sh test-footprint <pr>
#       The PR diff's test footprint for the reviewer (#1305): the diff is read
#       through `pipeline-vcs.sh diff-pr <pr>` (never a checkout) and counted,
#       one field per line, counts first:
#         test-lines <n>          added lines in test files (a `tests/` or `test/`
#                                 directory component, a basename starting `test_`
#                                 or `test-`, or containing `.test.`, `.spec.`,
#                                 `_test.`, or ending `.bats`)
#         prod-lines <n>          added lines in every other file
#         new-test-file <path>    one per test file the diff adds (a `new file
#                                 mode` section); modified test files print none
#         new-test-func <name>    one per added top-level test function def (a
#                                 column-0 `def test_`, `async def test_`, `func
#                                 Test` or `function test`; indented defs and
#                                 non-test defs print none)
#       Counts and lists only: duplicates, vendor tests, ticket names and the
#       3x size ratio are the reviewer's judgement (#1301), never this verb's.
#       A non-numeric PR is usage (exit 2). Exit 1 with a message on stderr
#       when diff-pr fails; exit 0 on a readable diff.
#       The classifier lives in `pipeline_footprint.py`, the module this verb
#       runs and `test-audit` imports: the two verbs cannot disagree about what
#       a test file or a top-level test function is (#1311).
#   pipeline-criteria.sh test-budget <pr> | --branch
#       The diff judged against the repo's `tests.budget` rules (#1374, #1405);
#       no LLM. `<pr>` reads the PR diff through the provider; `--branch` judges
#       the current checkout against its merge-base with the base branch with a
#       local `git diff` (staged and committed changes), for the developer to
#       run before opening the PR: same rules, same output, no provider call.
#       Each rule is its own key and an off one reports nothing:
#         over ratio test-lines=<a> prod-lines=<b> max=<N>
#                                 `max_test_to_prod_ratio`: more than N added
#                                 test lines per added production line, judged
#                                 only once the PR adds more than `free_test_lines`
#                                 test lines (#1405). A ratio of 0, or a PR with
#                                 no added production line, is never judged by it
#         over ticket-file <path> target=<fold target>
#                                 `forbid_ticket_named_files`: a new test file
#                                 whose basename has a run of 3+ digits (a `.go`
#                                 name's GOOS/GOARCH constraint aside)
#         over ticket-func <name> file=<path>
#                                 `forbid_ticket_named_funcs`: a new top-level
#                                 test function named after a ticket or AC<n>
#         over browser-spec <path>
#                                 `browser_specs_only_for_journeys`: a new
#                                 browser spec not on `tests.e2e_journeys`
#                                 (nothing when that list is unset)
#       Exit 0 within budget, 1 over, 5 when the diff is unreadable, 7 when the
#       provider is rate limited (`<pr>` only), 2 usage. `tests.budget.override_label`
#       is the driver's to apply, not this verb's.
#   pipeline-criteria.sh test-audit [--file-issues] [--max N]
#       The checkout's own test suite, audited for bloat (#1311) -- the
#       companion to `test-footprint`, which sees only a PR's diff. The audited
#       tree is the git top level of the current directory; its files are
#       `git ls-files`. Report mode is read-only (nothing is written into the
#       tree, the install directory or the provider) and prints one field per
#       line, counts first:
#         test-files <n>          the candidate test files: a tracked file
#                                 `pipeline_footprint.is_test_path` calls a test
#                                 file, with no fixtures/fixture/stubs/stub/
#                                 testdata/golden/node_modules/__pycache__ path
#                                 component and no NUL byte in its first 8 KiB
#         test-lines <n>          their lines (newlines, plus one for a final
#                                 line with no trailing newline)
#         prod-lines <n>          the lines of every other tracked file
#         ratio <n.nn>            test-lines over prod-lines, two decimals, or
#                                 `ratio n/a` when prod-lines is 0
#         ticket-file <path> target=<target>
#                                 one per candidate whose basename without its
#                                 extension carries a run of 3+ digits (a test
#                                 named after a ticket; a `.go` name's GOOS/GOARCH
#                                 constraint, as in `dial_386_test.go`, is not
#                                 one). <target> is the
#                                 non-ticket candidate in the same directory
#                                 sharing the longest contiguous stem-token run
#                                 with it (a stem is the lowercased basename
#                                 tokens, without the leading `test`/`tests` and
#                                 without any all-digit token; ties go to the
#                                 file naming the same kinds of test, then to
#                                 the alphabetically first path). Words that name a
#                                 kind of test never count for a match: `test`,
#                                 `tests`, `spec`, `dbtest`, `e2e`, `live`,
#                                 `integration`, `unit`, `issue`, `ticket`,
#                                 `bug`. With no match <target> is `new:` plus
#                                 the sibling path it should become: the file's
#                                 own name without its ticket number
#                                 (`new:web/login.spec.ts`; in Go `cases` takes
#                                 the number's place where dropping it would add
#                                 a build constraint), and
#                                 `new:...test-uncategorized...` when no
#                                 behaviour word is left
#         ticket-func <path> <name>
#                                 one per column-0 top-level test def (the same
#                                 regexes) whose own name carries `AC`+a digit or
#                                 a run of 3+ digits: a test named after a
#                                 criterion id or an issue number
#       ticket-file lines are sorted by target then path, ticket-func lines by
#       path then name. Outside a git repository: `test-audit: not a git
#       repository` on stderr, exit 1.
#       --file-issues turns the report into work items: it groups the
#       ticket-named files by target, orders the groups by folded-file count
#       descending then target path ascending, takes the first --max N of them
#       (N a non-negative integer, default 5) and files one cleanup issue per
#       group. It prints only `issue <url> <target>` and `skip <target>
#       open=<n>` lines: `pipeline-vcs.sh list-issues` is read once per run, and
#       a target whose marker line `<!-- talos:test-audit target=<target> -->`
#       is in an open issue's body is skipped, so a second run files nothing
#       new. Issues are created with `pipeline-vcs.sh create-issue <title>
#       <body-file>` and no --label at all: none carries pipeline:ready, so
#       filing them starts no run -- the owner picks which folds to do. A failed
#       create-issue names its target on stderr and the run continues, exiting
#       1 at the end; unreadable open issues fail the run the same way rather
#       than risk duplicates. `--max` without `--file-issues`, a non-integer or
#       negative N, an unknown flag or a positional argument is usage (exit 2).
#       Its `**Tests:**` line names the target without `new:`; the issue for an
#       uncategorized target has none.
#       The body of a filed issue carries the three fold criteria as prose
#       checklist lines, so the issue is a spec the developer can be held to.
#       For a `test-uncategorized` target the title and first paragraph say to
#       pick the feature file for each listed file instead of naming that path;
#       the `**Tests:**` line and the marker keep the target.
#
# Exit codes: 0 ok, 1 a failing report or an unreadable/empty input, 2 usage, 3 no usable runner, 4 an unusable spec, 5 a broken environment (qa-run, label-check), 76 no verify slot (qa-run, red-check, label-check:admission.verify_slots, #1737; nothing ran and nothing was judged).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

usage() { sed -n '/^# Usage:/,/^# Exit codes/p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }

# The one reader of a criterion's kind (#956), shared by `ids` (so spec-check,
# spec-usable, placement, red-check and qa-run read it) and revise-spec: Python
# source prefixed to each snippet that needs it, so they cannot drift.
#   parse_criteria(lines) -> ([(id, kind, line index, start, end)], positional): the
#       explicit `AC<n>` checklist lines, else (positional) every checklist line as
#       AC<position>. `start:end` is the span of the kind marker, -1 when it has none
#       (kind test).
# The kind marker is the first one directly after the id (after the checkbox on a
# positional line); failing that, the last one outside backticks (a trailing
# `(test)`). Marker-shaped text in backticks, or inside the parentheses of an
# earlier marker, is description, never a kind.
_KIND_PY='
import re, sys
_BOX = re.compile(r"^[ \t]*[-*][ \t]+\[[ xX]\][ \t]+")
_ITEM = re.compile(r"^[ \t]*[-*][ \t]+\[[ xX]\][ \t]+[*`]*(AC[0-9]+)")
_MARK = re.compile(r"\((test|prose|same|covered(?=:))[:)]")
_LEAD = re.compile(r"(?:[*`]*AC[0-9]+[*`]*[:.]?[ \t]*)?")
def _closer(ln, start):
    # the ")" that closes the "(" at start: a covered test name may hold its own
    depth = 0
    for i in range(start, len(ln)):
        depth += {"(": 1, ")": -1}.get(ln[i], 0)
        if depth == 0:
            return i
    return -1
def _kind(ln):
    pos = _BOX.match(ln).end()
    m = _MARK.match(ln, _LEAD.match(ln, pos).end())
    if not m:
        quoted = [s.span() for s in re.finditer(r"`[^`]*`", ln)]
        inside = 0  # the end of the last marker: marker text before it is its text
        for x in _MARK.finditer(ln, pos):
            if x.start() >= inside and not any(a <= x.start() < b for a, b in quoted):
                m, inside = x, _closer(ln, x.start()) + 1
        if not m:
            return ("test", -1, -1)
    end = _closer(ln, m.start()) if m.group(1) == "covered" else ln.find(")", m.start())
    return (m.group(1), m.start(), end + 1 if end >= 0 else -1)
def parse_criteria(lines):
    boxes = [i for i, ln in enumerate(lines) if _BOX.match(ln)]
    explicit = [i for i in boxes if _ITEM.match(lines[i])]
    positional = not explicit
    rows = []
    for k, i in enumerate(boxes if positional else explicit):
        kind, a, b = _kind(lines[i])
        rows.append(("AC%d" % (k + 1) if positional else _ITEM.match(lines[i]).group(1), kind, i, a, b))
    return rows, positional
'

# _covered_name SPEC ID: the test name in ID's `(covered: <name>)` marker.
_covered_name() {
  python3 -I -c "$_KIND_PY
lines = open(sys.argv[1], encoding='utf-8', errors='replace').read().split('\n')
for aid, kind, i, a, b in parse_criteria(lines)[0]:
    if aid == sys.argv[2] and kind == 'covered':
        print(lines[i][a + len('(covered:'):b - 1 if b > 0 else None].strip().strip('\`').strip())
        break" "$1" "$2"
}

# _label_state NAME FILE [count [WHOLE]]: `pass`, `fail` or nothing for the label
# lines that are NAME, or NAME followed by a space; with `count`, how many such
# result lines there are (#1470), Playwright retry lines not counted, nor a mark
# line under a Vitest file header whose path is a line of WHOLE (#1487: the
# files passing whole in the frozen run, from _vitest_whole_files; Vitest lists
# only the slow tests of such a file, so its other lines are not owed). A line
# belongs to the nearest header above it (_VITEST_HDR); a `Test Files` summary
# line ends that file. The same line
# shapes as cmd_map (#1283),
# plus Go's verbose result line `--- PASS: <path> (0.01s)` / `--- FAIL: <path>`
# (#1334): after optional leading spaces, the path up to the first space is
# matched whole against NAME (a subtest is `Parent/name`, never its last
# segment), the duration is ignored, and a `--- SKIP:` or `=== RUN` line is no
# result. Vitest and Jest result lines (#1400): `✓`/`√` pass, `×`/`✕` fail, at
# any indent; NAME must equal one or more whole ` > ` segments in a row;
# skipped and todo lines carry other marks. Playwright list-reporter lines
# (#1441) are read the same way: ` › ` separates segments like ` > `, `✓`
# passes and `✘` fails. A trailing `12ms` (Vitest), `(5 ms)` (Jest), `(1.2m)`
# or `(retry #N)` (Playwright) may be a suffix or the end of the test's own
# name, so the line is matched with it and again after each strip: at most one
# duration and one retry, in either order. A retry suffix whose removal still
# matches the name (a covered describe block matches the tests under it) is
# not a further result. LC_ALL=C: the marks and `›` are matched as bytes, and
# stray bytes in the output stop no awk.
_label_state() {
  [ -n "$1" ] || return 0
  NAME="$1" COUNT="${3:-}" WHOLE="${4:-}" HDR="$_VITEST_HDR" LC_ALL=C awk '
    BEGIN { nw = split(ENVIRON["WHOLE"], w, "\n"); for (i = 1; i <= nw; i++) if (w[i] != "") whole[w[i]] = 1 }
    function hits(l) { return index(" > " l " > ", want) > 0 }
    function extra_retry(l,    t) {
      t = l
      if (sub(/[ \t]+[(]retry #[0-9]+[)]$/, "", t) && hits(t)) return 1
      t = l
      if (sub(/[ \t]+([0-9]+ms|[(][0-9]+([.][0-9]+)? ?(ms|s|m)[)])$/, "", t) &&
          sub(/[ \t]+[(]retry #[0-9]+[)]$/, "", t) && hits(t)) return 1
      return 0
    }
    {
      s = $0; sub(/^[ \t]+/, "", s)
      if (s ~ ENVIRON["HDR"]) { hdr = s; sub(/^[^ ]+ /, "", hdr); sub(/ .*$/, "", hdr); next }
      if (s ~ /^Test Files /) { hdr = ""; next }
      if (match(s, /^--- (PASS|FAIL): /)) {
        path = substr(s, RLENGTH + 1); sub(/[ \t].*$/, "", path)
        if (path == ENVIRON["NAME"]) {
          if (s ~ /^--- FAIL:/) failed = 1; else passed = 1
          n++
        }
        next
      }
      if (match(s, /^(✓|√|×|✕|✘)[ \t]+/)) {
        label = substr(s, RLENGTH + 1); sub(/[ \t\r]+$/, "", label)
        gsub(/ › /, " > ", label)
        name = ENVIRON["NAME"]; gsub(/ › /, " > ", name)
        want = " > " name " > "
        timed = retried = 0
        for (;;) {
          if (hits(label)) {
            if (s ~ /^(×|✕|✘)/) failed = 1; else passed = 1
            # A retry is another attempt, not another result; a whole-passing file owes no line.
            if (!retried && !extra_retry(label) && !(hdr != "" && hdr in whole)) n++
            break
          }
          if (!timed && sub(/[ \t]+([0-9]+ms|[(][0-9]+([.][0-9]+)? ?(ms|s|m)[)])$/, "", label)) timed = 1
          else if (!retried && sub(/[ \t]+[(]retry #[0-9]+[)]$/, "", label)) retried = 1
          else break
        }
        next
      }
    }
    match($0, /^((FAIL)|(  )?ok)[ \t]+/) {
      label = substr($0, RLENGTH + 1); sub(/[ \t\r]+$/, "", label)
      if (label != ENVIRON["NAME"] && index(label, ENVIRON["NAME"] " ") != 1) next
      if ($0 ~ /^FAIL/) failed = 1; else passed = 1
      n++
    }
    END { if (ENVIRON["COUNT"] != "") print n + 0; else if (failed) print "fail"; else if (passed) print "pass" }' "$2"
}

# _VITEST_HDR: a Vitest file header after its leading spaces (#1487): `❯`, `✓`
# or `×`, a path with no spaces, ` (<N> test[s]...)` and an optional duration.
_VITEST_HDR='^(❯|✓|×) [^ ]+ [(][0-9]+ tests?( [|] [^)]*)?[)]( [0-9]+([.][0-9]+)?(ms|s|m))?[[:space:]]*$'

# _vitest_whole_files FILE (#1487): the paths of the Vitest files that pass whole
# in FILE, one per line: every header of the path starts with `✓` and holds no
# `failed`.
_vitest_whole_files() {
  HDR="$_VITEST_HDR" LC_ALL=C awk '
    {
      s = $0; sub(/^[ \t]+/, "", s)
      if (s !~ ENVIRON["HDR"]) next
      p = s; sub(/^[^ ]+ /, "", p); sub(/ .*$/, "", p)
      if (s ~ /^✓ / && s !~ /failed/) ok[p] = 1; else bad[p] = 1
    }
    END { for (p in ok) if (!(p in bad)) print p }' "$1"
}

# _covered_names MARKER FILE: the names MARKER stands for, one per line: the
# whole text when it holds no comma or a line of FILE matches it, else each
# comma-separated name (#1400).
_covered_names() {
  if [[ "$1" != *,* ]] || [ -n "$(_label_state "$1" "$2")" ]; then printf '%s\n' "$1"; return 0; fi
  tr ',' '\n' <<<"$1" | sed -e 's/^[[:space:]`]*//' -e 's/[[:space:]`]*$//'
}

# _covered_state MARKER FILE: _label_state of the whole marker text; when no
# line matches it and it holds commas, of each listed name (#1400): `pass` when
# all pass, else `fail (<name>)`, else `missing (<name>)`.
_covered_state() {
  local whole name state missing="" seen=""
  whole="$(_label_state "$1" "$2")"
  if [ -n "$whole" ] || [[ "$1" != *,* ]]; then echo "$whole"; return 0; fi
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    seen=1
    state="$(_label_state "$name" "$2")"
    if [ "$state" = "fail" ]; then echo "fail ($name)"; return 0; fi
    [ -n "$state" ] || missing="${missing:-$name}"
  done <<<"$(_covered_names "$1" "$2")"
  if [ -n "$missing" ]; then echo "missing ($missing)"
  elif [ -n "$seen" ]; then echo pass
  fi
}

# ids FILE: the criteria table, `AC<n> test|same|covered|prose`.
cmd_ids() {
  local file="${1:-}"
  [ -n "$file" ] || usage
  [ -f "$file" ] || { echo "pipeline-criteria: ids: no such file: $file" >&2; return 1; }
  local out
  out="$(python3 -I -c "$_KIND_PY
rows, _ = parse_criteria(open(sys.argv[1], encoding='utf-8', errors='replace').read().split('\n'))
for r in rows:
    print(r[0], r[1])" "$file")"
  [ -n "$out" ] || { echo "pipeline-criteria: ids: no criteria checklist in $file" >&2; return 1; }
  printf '%s\n' "$out"
}

# marker-rows FILE| -: the criteria with their kind-marker spans, one line per
# criterion as `<line index>\t<AC id>\t<kind>\t<start>\t<end>` (#1402). The
# shared parse_criteria is the only reader of a kind; `-` reads stdin. No
# criteria is not an error: nothing prints.
cmd_marker_rows() {
  local file="${1:-}"
  [ -n "$file" ] || usage
  if [ "$file" = "-" ]; then
    python3 -I -c "$_KIND_PY
rows, _ = parse_criteria(sys.stdin.read().split('\n'))
for aid, kind, i, a, b in rows:
    print('%d\t%s\t%s\t%d\t%d' % (i, aid, kind, a, b))"
    return
  fi
  [ -f "$file" ] || { echo "pipeline-criteria: marker-rows: no such file: $file" >&2; return 1; }
  python3 -I -c "$_KIND_PY
rows, _ = parse_criteria(open(sys.argv[1], encoding='utf-8', errors='replace').read().split('\n'))
for aid, kind, i, a, b in rows:
    print('%d\t%s\t%s\t%d\t%d' % (i, aid, kind, a, b))" "$file"
}

# _re_valid RE (#716): an extended regex grep accepts ({n} read as a digit).
_re_valid() {
  local rc=0
  grep -E -e "${1//\{n\}/1}" </dev/null >/dev/null 2>&1 || rc=$?
  [ "$rc" -le 1 ]
}

# _re_line_hit RE N FILE (#716): a line of FILE matches RE with {n} = N and does
# not continue into another digit (the same RE with N followed by a digit is
# what a longer id would match: `AC1` is not `AC10`).
_re_line_hit() {
  local exact="${1//\{n\}/$2}" longer="${1//\{n\}/$2[0-9]}"
  case "$1" in
    *'{n}'*) grep -E -e "$exact" "$3" 2>/dev/null | grep -Ev -e "$longer" >/dev/null 2>&1 ;;
    *) grep -E -e "$exact" "$3" >/dev/null 2>&1 ;;
  esac
}

# _map_patterns FILE WANT PASS_RE FAIL_RE (#716): cmd_map with a pass and a fail
# pattern. WANT is the spec's ids (a missing one is listed); empty tries AC1..AC99.
_map_patterns() {
  local file="$1" want="$2" pre="$3" fre="$4" id n i
  [ -n "$pre" ] || pre='^[[:space:]]*ok[[:space:]]+AC{n}'
  [ -n "$fre" ] || fre='^[[:space:]]*FAIL[[:space:]]+AC{n}'
  if ! _re_valid "$pre" || ! _re_valid "$fre"; then
    echo "pipeline-criteria: map: not a valid extended regex" >&2
    return 2
  fi
  if [ -z "$want" ]; then
    for ((i = 1; i < 100; i++)); do want="$want AC$i"; done
  fi
  for id in $want; do
    n="${id#AC}"
    if _re_line_hit "$fre" "$n" "$file"; then echo "$id fail"
    elif _re_line_hit "$pre" "$n" "$file"; then echo "$id pass"
    elif [ "$5" = spec ]; then echo "$id missing"
    fi
  done
}

# map FILE [--spec SPEC] [--pass-re RE] [--fail-re RE]: `AC<n> pass|fail|missing`.
cmd_map() {
  local file="${1:-}" spec="" want="" pass_re="" fail_re=""
  [ -n "$file" ] || usage
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --spec) spec="${2:-}"; shift 2 || usage ;;
      --pass-re) pass_re="${2:-}"; shift 2 || usage ;;
      --fail-re) fail_re="${2:-}"; shift 2 || usage ;;
      *) usage ;;
    esac
  done
  [ -f "$file" ] || { echo "pipeline-criteria: map: no such file: $file" >&2; return 1; }
  if [ -n "$spec" ]; then
    want="$(cmd_ids "$spec" | awk '$2 == "test" || $2 == "same" { printf "%s ", $1 }')" || return 1
  fi
  if [ -n "$pass_re$fail_re" ]; then
    _map_patterns "$file" "$want" "$pass_re" "$fail_re" "$([ -n "$spec" ] && echo spec || echo seen)"
    return $?
  fi
  # Only the helpers' own result shapes count (#1283): `FAIL` at column 0, or
  # `ok` at column 0 or after exactly two spaces. A result-looking line any
  # deeper than that is a failed assertion echoing its multi-line
  # expected:/actual: value, not a result, and must never decide a verdict.
  awk -v want="$want" '
    match($0, /^((FAIL)|(  )?ok)[ \t]+AC[0-9]+([^0-9]|$)/) {
      line = substr($0, RSTART, RLENGTH)
      status = (line ~ /^FAIL/) ? "fail" : "pass"
      sub(/^((FAIL)|(  )?ok)[ \t]+/, "", line); sub(/[^0-9]$/, "", line)
      if (!(line in state)) { order[++n] = line; state[line] = status }
      else if (status == "fail") state[line] = "fail"
    }
    END {
      if (want != "") {
        m = split(want, w, " ")
        for (i = 1; i <= m; i++) print w[i], ((w[i] in state) ? state[w[i]] : "missing")
      } else for (i = 1; i <= n; i++) print order[i], state[order[i]]
    }' "$file"
}

# _ack_reason_ok REASON (#714): non-empty, printable ASCII, at most 200 chars.
_ack_reason_ok() {
  [ -n "$1" ] || return 1
  # $(...) strips newlines, so refuse them before the character-class check.
  case "$1" in *$'\n'*) return 1 ;; esac
  [ -z "$(printf '%s' "$1" | LC_ALL=C tr -d ' -~')" ] || return 1
  [ "${#1}" -le 200 ]
}

# report --spec F --red F --head F --red-sha SHA8 [--frozen F] [--rerun F] [--ack-changed WHY]
cmd_report() {
  local spec="" red="" head="" sha="" frozen="" rerun="" ack=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --spec) spec="${2:-}"; shift 2 || usage ;;
      --red) red="${2:-}"; shift 2 || usage ;;
      --head) head="${2:-}"; shift 2 || usage ;;
      --red-sha) sha="${2:-}"; shift 2 || usage ;;
      --frozen) frozen="${2:-}"; shift 2 || usage ;;
      --rerun) rerun="${2:-}"; shift 2 || usage ;;
      --ack-changed) ack="${2:-}"; _ack_reason_ok "$ack" || usage; shift 2 || usage ;;
      *) usage ;;
    esac
  done
  [ -n "$spec" ] && [ -n "$red" ] && [ -n "$head" ] && [ -n "$sha" ] || usage
  local hex="${sha%+tests}"  # the fallback red tree's label is <mb8>+tests (#1153)
  case "$hex" in
    *[!0-9a-fA-F]*) echo "pipeline-criteria: report: --red-sha must be 7-40 hex characters" >&2; return 2 ;;
  esac
  if [ "${#hex}" -lt 7 ] || [ "${#hex}" -gt 40 ]; then
    echo "pipeline-criteria: report: --red-sha must be 7-40 hex characters" >&2; return 2
  fi
  local table red_map head_map frozen_map="" rerun_map="" id kind name r h f rr fcol sgc rc=0
  table="$(cmd_ids "$spec")" || return 1
  red_map="$(cmd_map "$red" --spec "$spec")" || return 1
  head_map="$(cmd_map "$head" --spec "$spec")" || return 1
  [ -z "$frozen" ] || frozen_map="$(cmd_map "$frozen" --spec "$spec")" || return 1
  [ -z "$rerun" ] || rerun_map="$(cmd_map "$rerun" --spec "$spec")" || return 1
  # The lines are buffered: a vacuous (test) criterion is a guard or a FAIL
  # (#693) only once every criterion is classified. `guards` holds the indexes
  # of the vacuous lines, `rtg` counts the red-then-green criteria and `rc`
  # (set by every other FAIL) is the clean-remainder check.
  local -a buf=() guards=()
  local rtg=0 i
  while read -r id kind; do
    if [ "$kind" = "prose" ]; then
      buf[${#buf[@]}]="$id prose hand-checked"
      continue
    fi
    # An existing test proves it: the head state of that label, never the red one.
    if [ "$kind" = "covered" ]; then
      name="$(_covered_name "$spec" "$id")"
      h="$(_covered_state "$name" "$head")"
      f=""; [ -z "$frozen" ] || f="$(_covered_state "$name" "$frozen")"
      if [ "$h" != "pass" ]; then buf[${#buf[@]}]="$id FAIL covered head=${h:-missing}"; rc=1
      elif [[ "$f" == fail* ]]; then buf[${#buf[@]}]="$(_weakened "$id" "$ack")" || rc=1
      else buf[${#buf[@]}]="$id PASS covered green@head"
      fi
      continue
    fi
    r="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$red_map")"
    h="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$head_map")"
    # The red commit's version of the test, run at the head (#714): `missing`
    # (no frozen column) when its file did not change or there was no run.
    f="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$frozen_map")"
    fcol=""; [ "$f" != "pass" ] || fcol=" frozen@head"
    # Failed at the head, passed on the one re-run (#717): flaky, not a finding on the PR.
    rr="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$rerun_map")"
    if [ "$h" = "fail" ] && [ "$rr" = "pass" ]; then
      buf[${#buf[@]}]="$id FAIL flaky (failed at head, passed on re-run)"; rc=1
    elif [ "$kind" = "same" ]; then
      if [ "$h" != "pass" ]; then
        buf[${#buf[@]}]="$id FAIL same red=${r:-missing} head=${h:-missing}"; rc=1
      elif [ "$r" = "fail" ]; then
        buf[${#buf[@]}]="$id FAIL same red=fail head=pass"; rc=1
      elif [ "$f" = "fail" ]; then
        # Pass at red, pass at head, the red-commit copy fails at head: a guard
        # whose assertion had to change for the fix (#1221), a spec fault.
        sgc=""; [ "$r" != "pass" ] || sgc=" same-guard-changed"
        buf[${#buf[@]}]="$(_weakened "$id" "$ack" "$sgc")" || rc=1
      elif [ "$r" = "pass" ]; then
        buf[${#buf[@]}]="$id PASS same red@$sha green@head$fcol"
      else
        buf[${#buf[@]}]="$id PASS same green@head$fcol (red: missing)"
      fi
    elif [ "$h" != "pass" ]; then
      buf[${#buf[@]}]="$id FAIL head=${h:-missing} red=${r:-missing}"; rc=1
    elif [ "$r" = "pass" ]; then
      guards[${#guards[@]}]="${#buf[@]} $id"
      buf[${#buf[@]}]="$id FAIL vacuous (green at red@$sha)"
    elif [ "$f" = "fail" ]; then
      buf[${#buf[@]}]="$(_weakened "$id" "$ack")" || rc=1
    elif [ "$r" = "fail" ]; then
      buf[${#buf[@]}]="$id red@$sha green@head$fcol"; rtg=$((rtg + 1))
    else
      buf[${#buf[@]}]="$id green@head$fcol (red: missing)"
    fi
  done <<<"$table"
  # A vacuous criterion is a regression guard (#693) when another criterion went
  # red then green and no other FAIL line exists; else it is the FAIL it was.
  if [ "${#guards[@]}" -gt 0 ]; then
    local g
    if [ "$rtg" -gt 0 ] && [ "$rc" -eq 0 ]; then
      for g in "${guards[@]}"; do
        # A guard whose red-commit copy fails at the head was loosened (#1411).
        if [ "$(awk -v i="${g#* }" '$1 == i { print $2 }' <<<"$frozen_map")" = "fail" ]; then
          buf[${g%% *}]="$(_weakened "${g#* }" "$ack")" || rc=1
        else
          buf[${g%% *}]="${g#* } guard green@head (green at red@$sha)"
        fi
      done
    else
      rc=1
    fi
  fi
  [ "${#buf[@]}" -eq 0 ] || for i in "${buf[@]}"; do printf '%s\n' "$i"; done
  return "$rc"
}

# _weakened ID ACK [SUFFIX] (#714): the line for a criterion whose red-commit
# test fails at the head. Without an ack reason it is a FAIL (status 1), SUFFIX
# (` same-guard-changed`, #1221) appended; with one it is reported, not failed.
_weakened() {
  if [ -n "$2" ]; then
    printf '%s weakened-ack (red-commit test fails at head; changed on purpose: %s)\n' "$1" "$2"
  else
    printf '%s FAIL weakened (red-commit test fails at head)%s\n' "$1" "${3:-}"; return 1
  fi
}

# ── qa-run (#549) ────────────────────────────────────────────────────────────

# The spec text from `view-issue --spec` JSON on stdin: the latest PM spec
# comment, else the issue body (no PM stage). Exit 1 when it is not that JSON.
_QA_SPEC_PY='
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, dict):
    sys.exit(1)
text = None
for c in d.get("comments") or []:
    b = c.get("body") if isinstance(c, dict) else None
    # view-issue --spec has vetted the comment: a bare spec, or one under the
    # pm stage header line (#645).
    lines = [l for l in b.splitlines() if l.strip()][:2] if isinstance(b, str) else []
    if any(l.lstrip().startswith("**PM spec") for l in lines):
        text = b
if text is None:
    text = d.get("body") if isinstance(d.get("body"), str) else ""
sys.stdout.write(text)
'

# The spec on stdin -> its `Tests:` items as data, one record per line:
#   P<TAB>path  F<TAB>filter  B<TAB>reason (refused)  N (no usable Tests: line)
#   L<TAB>index (0-based) of the Tests line or a line of its list
#   O<TAB>line (the Tests line or a line of its list leaves a test file open)
# Nothing here executes anything; a value is a path or a filter or refused.
_QA_TESTS_PY='
import re, sys
text = sys.stdin.read()
# The label parsed: Tests by default, Regression (#773) when qa-run asks for it.
LABEL = "Regression" if sys.argv[1:] == ["Regression"] else "Tests"
PATH_RE = re.compile(r"^[A-Za-z0-9_./()\[\]-]+$")
OPEN_RE = re.compile(r"developer.{1,3}s (choosing|choice)|new or existing file", re.I)
FILT_RE = re.compile(r"^[A-Za-z0-9_|. -]+$")
RUNNERS = set("npm npx yarn pnpm bun deno node pytest python python3 py.test tox nox bash sh zsh dash env make cmake ninja go cargo mvn gradle gradlew ant dotnet jest vitest mocha ava ruby rake rspec bundle php phpunit composer perl prove swift sbt mix elixir".split())

def show(v):
    v = "".join(ch if 32 <= ord(ch) < 127 else "?" for ch in v)
    return v[:60] + ("..." if len(v) > 60 else "")

def refuse(reason, v=""):
    print("B\t" + reason + ((": " + show(v)) if v else ""))
    sys.exit(0)

lines = text.splitlines()
rest = None
block = []
for i, l in enumerate(lines):
    m = re.match(r"^\s*(?:[-*+]\s+)?(?:\[[ xX]\]\s+)?\**" + LABEL + r"\**:\**\s*(.*)$", l)
    if m:
        rest = m.group(1).strip()
        block = [l]
        # A bare label takes the bullets right under it, indented or not (the
        # Azure comment round trip flattens them); a label with paths on it
        # takes indented bullets only. Either list ends at a blank or non-bullet line.
        if rest.strip("* "):
            item = r"^\s+[-*+]\s+(.*)$"
        else:
            item = r"^\s*[-*+]\s+(?!\[[ xX]\]\s)(.*)$"
        for l2 in lines[i + 1:]:
            m2 = re.match(item, l2)
            if not m2:
                break
            rest += " " + m2.group(1).strip()
            block.append(l2)
        break
for k in range(len(block)):
    print("L\t%d" % (i + k))
for b in block:
    if OPEN_RE.search(b):
        print("O\t" + show(b.strip()))
        break
if rest is None or not rest.strip("* "):
    print("N")
    sys.exit(0)

spans = re.findall(r"`([^`]*)`", rest)
if spans:
    residue = re.sub(r"`[^`]*`", " ", rest)
    if re.search(r"[;|&$<>\\{}`]", residue):
        refuse("shell syntax beside the test list (move the note to its own line)", residue.strip())
    items = spans
else:
    items = [t for t in re.split(r"[,\s]+", rest.strip("* ")) if t]

paths, filters = [], []
for raw in items:
    it = raw.strip()
    if not it:
        continue
    if ".." in it:
        refuse("path or filter contains ..", it)
    is_path = "/" in it or re.search(r"\.[A-Za-z0-9]+$", it)
    if is_path:
        if not PATH_RE.match(it):
            refuse("test path has a character outside letters, digits, _ . / - ( ) [ ]", it)
        if it.startswith("/") or it.startswith("-"):
            refuse("test path is absolute or starts with -", it)
        if it.endswith("/"):
            refuse("test path is a directory", it)
        while it.startswith("./"):
            it = it[2:]
        if it and it not in paths:
            paths.append(it)
    else:
        words = it.split()
        if not FILT_RE.match(it) or it.startswith("-"):
            refuse("name filter outside [A-Za-z0-9_|. -] or starting with -", it)
        if any(w.startswith("-") for w in words):
            refuse("name filter holds a flag", it)
        if words and words[0].lower() in RUNNERS:
            refuse("a runner command, not a test path", it)
        if it not in filters:
            filters.append(it)
if len(paths) > 20:
    refuse("more than 20 test paths")
if not paths and not filters:
    print("N")
    sys.exit(0)
for p in paths:
    print("P\t" + p)
for f in filters:
    print("F\t" + f)
'

# _tests_line SPEC: the spec's `Tests:` line through _QA_TESTS_PY, the one parse
# qa-run and spec-check share (#594). It sets the caller's paths, filters,
# refused (the parser's reason), found, open_line (a Tests-line text that
# leaves a test file open, #648) and block (the indexes of the lines it read).
_tests_line() {
  local tag val
  paths=(); filters=(); refused=""; found=0; open_line=""; block=""
  while IFS="$(printf '\t')" read -r tag val; do
    case "$tag" in
      P) paths+=("$val"); found=1 ;;
      F) filters+=("$val"); found=1 ;;
      B) refused="$val" ;;
      O) open_line="$val" ;;
      L) block="$block $val" ;;
    esac
  done <<EOF
$(python3 -I -c "$_QA_TESTS_PY" < "$1")
EOF
}

# _regression_line SPEC (#773): the spec's `**Regression:**` line, the same parse
# as `Tests:` (_QA_TESTS_PY). Sets the caller's reg_paths and reg_refused (the
# parser's reason). Filters and a missing line are no regression files.
_regression_line() {
  local tag val
  reg_paths=(); reg_refused=""
  while IFS="$(printf '\t')" read -r tag val; do
    case "$tag" in
      P) reg_paths+=("$val") ;;
      B) reg_refused="$val" ;;
    esac
  done <<EOF
$(python3 -I -c "$_QA_TESTS_PY" Regression < "$1")
EOF
}

# _multi_file SPEC BLOCK PATH...: `AC<n> names <k> Tests: files (...)` for the
# first (test)/(same) criterion tied to two or more PATHs (#1479), else nothing.
# BLOCK is the line indexes of the `Tests:` line and its list. Text only.
_multi_file() {
  python3 -I -c "$_KIND_PY
lines = open(sys.argv[1], encoding='utf-8', errors='replace').read().splitlines()
block = {int(i) for i in sys.argv[2].split()}
paths = sys.argv[3:]
bases = [p.rsplit('/', 1)[-1] for p in paths]
def named(path, base, text):
    names = [path] if bases.count(base) > 1 else [path, base]
    return any(re.search(r'(?<![A-Za-z0-9_./-])' + re.escape(n) + r'(?![A-Za-z0-9_/-]|[.][A-Za-z0-9_/-])', text) for n in names)
def line_ids(ln):
    found = set()
    for a, b in re.findall(r'(?<![A-Za-z0-9_])AC([0-9]+)(?:[-–](?:AC)?([0-9]+))?(?![A-Za-z0-9_])', ln):
        found.add('AC' + a)
        if b:  # AC<n>-<m> is every id from n to m (capped: the spec is issue text)
            found.add('AC' + b)
            found.update('AC%d' % k for k in range(int(a), min(int(b), int(a) + 100)))
    return found
def wrapped(i):
    for k in range(i + 1, len(lines)):
        if not lines[k][:1].isspace() or not lines[k].strip() or _BOX.match(lines[k]):
            return
        yield k
ids = [line_ids(ln) for ln in lines]
for aid, kind, i, _, _ in parse_criteria(lines)[0]:
    if kind not in ('test', 'same'):
        continue
    more = set(wrapped(i))
    own = [ln for k, ln in enumerate(lines) if k == i or (k not in block and (k in more or ids[k] == {aid}))]
    hit = [p for p, b in zip(paths, bases) if any(named(p, b, ln) for ln in own)]
    if len(hit) > 1:
        print('%s names %d Tests: files (%s)' % (aid, len(hit), ', '.join(hit)))
        break" "$@"
}

# spec-check FILE (#594): the `Tests:` line first, then the test criteria it
# would have to cover. One line; exit 1 on a refusal.
cmd_spec_check() {
  local spec="${1:-}" tmp="" spool="" rc=0
  [ $# -eq 1 ] && [ -n "$spec" ] || usage
  # #892: `-`, /dev/stdin (a regular file when redirected from one, but read once
  # only), /dev/fd/N or a named pipe is spooled into a scratch file, so a PM that
  # cannot write a draft can pipe it in.
  case "$spec" in
    --document|-|/dev/stdin|/dev/fd/*|/proc/self/fd/*) spool=1 ;;
    *) if [ ! -f "$spec" ] && [ -r "$spec" ] && { [ -p "$spec" ] || [ -c "$spec" ]; }; then spool=1; fi ;;
  esac
  if [ -n "$spool" ]; then
    tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-spec-check.XXXXXX")" && [ -d "$tmp" ] \
      || { echo "pipeline-criteria: spec-check: no scratch directory" >&2; return 1; }
    case "$spec" in
      # An empty body is a spec with no checklist, not a usage error.
      --document) { python3 -I -c "$_QA_SPEC_PY" && echo; } > "$tmp/spec.md" || { rm -rf "${tmp:?}"; return 2; } ;;
      -) cat > "$tmp/spec.md" ;;
      *) cat "$spec" > "$tmp/spec.md" 2>/dev/null ;;
    esac
    if [ ! -s "$tmp/spec.md" ]; then rm -rf "${tmp:?}"; usage; fi
    spec="$tmp/spec.md"
  fi
  [ -f "$spec" ] && [ -r "$spec" ] || { echo "pipeline-criteria: spec-check: no such file: $spec" >&2; return 2; }
  _spec_check_file "$spec" || rc=$?
  [ -z "$tmp" ] || rm -rf "${tmp:?}"
  return "$rc"
}

# _spec_check_file FILE: the verdict line of spec-check on a regular file.
_spec_check_file() {
  local spec="$1" paths filters refused found n_test open_line block multi
  _tests_line "$spec"
  if [ -n "$refused" ]; then
    echo "spec-check: refused tests-line-refused: $refused"
    return 1
  fi
  # #1495: spec-usable would refuse this after a whole developer round.
  if ! cmd_ids "$spec" >/dev/null 2>&1; then
    echo "spec-check: refused criteria-missing: no criteria checklist (write each criterion as \`- [ ] AC1 (test) <criterion>\`)"
    return 1
  fi
  n_test="$(cmd_ids "$spec" 2>/dev/null | awk '$2 != "prose"' | wc -l | tr -d ' ')"
  if [ "$n_test" -gt 0 ]; then
    # #648: a test file left to the developer is a file QA does not run.
    if [ -n "$open_line" ]; then
      echo "spec-check: refused tests-line-open: name the file, QA runs no file left open: $open_line"
      return 1
    fi
  fi
  if [ "$found" -eq 0 ]; then
    if [ "$n_test" -gt 0 ]; then
      echo "spec-check: refused tests-line-missing: $n_test test criteria and no usable Tests: line (put the test paths on the Tests: line or in a bullet list right under it)"
      return 1
    fi
  fi
  # #1479: a criterion spanning test files fails red-check after a whole
  # developer round; refuse it here.
  if [ "${#paths[@]}" -gt 1 ]; then
    multi="$(_multi_file "$spec" "$block" "${paths[@]}")"
    if [ -n "$multi" ]; then
      echo "spec-check: refused criterion-multi-file: $multi: give each (test)/(same) criterion exactly one test file"
      return 1
    fi
  fi
  # #1303: no id-collision refusal. A criterion is a case inside the feature's
  # existing test, so a `Tests:` file that already labels the id is the normal
  # shape, not a fault: red-check scopes a collision to the cases the branch adds.
  echo "spec-check: ok"
}

# The ids of the (test)/(same) criteria whose text is about the test suite or
# the diff, one per line (#813): no test id can carry them. Args: the spec
# file; stdin: the criteria table (`AC<n> kind`). Quoted examples (a code span
# holding a marker, "double quotes", a parenthetical, any other code span but
# a `git diff` one) are not the criterion's own wording and are dropped first.
_SUITE_PY='
import re, sys
kinds = dict(l.split()[:2] for l in sys.stdin.read().splitlines() if l.strip())
items = []
for l in open(sys.argv[1]).read().splitlines():
    m = re.match(r"\s*[-*]\s+\[[ xX]\]\s+(.*)", l)
    if m:
        a = re.match(r"[*`]*(AC[0-9]+)", m.group(1))
        items.append((a.group(1) if a else None, m.group(1)))
if any(a for a, _ in items):
    items = [i for i in items if i[0]]
else:
    items = [("AC%d" % n, t) for n, (_, t) in enumerate(items, 1)]

def strip_parens(s):
    out, depth = [], 0
    for c in s:
        if c == "(":
            depth += 1
        elif c == ")":
            depth = max(0, depth - 1)
        elif depth == 0:
            out.append(c)
    return "".join(out)

PATTERNS = [re.compile(p) for p in (
    # a test or assertion that is skipped, removed, deleted, weakened
    r"\b(no|none of the|not any|never|nor)\b[^.;]{0,30}\b(tests?|assertions?)\b[^.;]{0,30}\b(is|are|be|gets?|was|were)\b[^.;]{0,15}\b(skipped|removed|deleted|disabled|weakened|dropped|ignored|renamed)\b",
    r"\b(tests?|assertions?)\b[^.;]{0,30}\b(is|are) not\b[^.;]{0,10}\b(skipped|removed|deleted|disabled|weakened|dropped|ignored|renamed)\b",
    r"\b(without|never|not)\s+(skipping|removing|deleting|disabling|weakening|dropping|renaming)\b[^.;]{0,25}\b(tests?|assertions?)\b",
    # test names or count
    r"\b(number|count) of ([a-z0-9]+ )?(tests?|assertions?)\b[^.;]{0,30}\b(unchanged|same|stays|remains|does not change|is not changed)\b",
    r"\b(tests?|assertions?) (count|number)\b[^.;]{0,20}\b(unchanged|same|stays|remains)\b",
    r"\bsame (number|count) of\b[^.;]{0,15}\b(tests?|assertions?)\b",
    r"\bsame ([a-z0-9]+ )?tests? names?\b",
    r"\btests?\b[^.;]{0,30}\b(keep|keeps|retain|retains|have|has)\b[^.;]{0,15}\bsame\b[^.;]{0,15}\b(names?|count|number)\b",
    r"\btests? names?\b[^.;]{0,25}\b(unchanged|same|stay|remain|not (changed|renamed))\b",
    # the diff
    r"\bgit diff\b",
    r"\b(diff|pr|patch|change|commit|branch)\b[^.;]{0,25}\b(touches|modifies|changes|edits|lists|contains)\b[^.;]{0,5}\bonly\b",
    r"\bfiles? (touched|changed|modified) (by|in) the (pr|change|diff|commit|patch)\b",
    r"\bonly (these|the following|those|the listed) files (are |is )?(touched|changed|modified)\b",
    # lint, format, type-check clean
    r"\b(lint|linting|type-?check(ing|s)?|shellcheck|eslint|prettier|format check)\b[^.;]{0,30}\b(clean|passes|pass|green|succeeds|is ok|are ok|no (errors|warnings))\b",
)]

def own_words(t):
    t = re.sub(r"`[^`]*\((?:test|same|prose)[:)][^`]*`", " ", t)
    t = re.sub("\"[^\"]*\"|“[^”]*”", " ", t)
    t = strip_parens(t)
    t = re.sub(r"`(?!\s*git diff)[^`]*`", " ", t)
    return t.replace("`", "").lower()

for ident, text in items:
    if kinds.get(ident) in ("test", "same") and any(p.search(own_words(text)) for p in PATTERNS):
        print(ident)
'

# _spec_usable ISSUE FILE (#610): the one definition of "QA can use the spec",
# shared by qa-run and spec-usable. It reads `view-issue ISSUE --spec` into
# FILE and sets the caller's table (the criteria), paths, filters, refused and
# found (the `Tests:` line), suite_ids (#813) and spec_why: empty for a usable
# spec, else the fixed text of the fault. No git command, no test.
_spec_usable() {
  local issue="$1" spec="$2" n m members out rc
  table=""; paths=(); filters=(); refused=""; found=0; spec_why=""; suite_ids=""
  if ! { if [ -n "${3:-}" ]; then cat "$3"; else bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$issue" --spec 2>/dev/null; fi; } \
      | python3 -I -c "$_QA_SPEC_PY" > "$spec" || [ ! -s "$spec" ]; then
    spec_why="unreadable for issue #$issue"; return 1
  fi
  table="$(cmd_ids "$spec" 2>/dev/null)" || { spec_why="no criteria checklist"; return 1; }
  _tests_line "$spec"
  n="$(printf '%s\n' "$table" | awk '$2 != "prose"' | wc -l | tr -d ' ')"
  if [ "${4:-}" != --no-mapping ]; then
    [ -z "$refused" ] || { spec_why="Tests: line refused ($refused)"; return 1; }
    [ "$found" -eq 1 ] || [ "$n" -eq 0 ] || { spec_why="$n test criteria and no Tests: line"; return 1; }
  fi
  # #813: after the four faults above, so their text and precedence hold.
  suite_ids="$(printf '%s\n' "$table" | python3 -I -c "$_SUITE_PY" "$spec")" \
    || { suite_ids=""; spec_why="suite check failed"; return 1; }
  if [ -n "$suite_ids" ]; then
    n="$(printf '%s\n' "$suite_ids" | wc -l | tr -d ' ')"
    spec_why="$n criteria describe the test suite or the diff, not behaviour"; return 1
  fi
  # #834: a lead's batch members are checked by the lead's one criteria list, so
  # each member needs a criterion naming it (#<m>). The verb exits 3 when it read
  # and failed, which is not "no members"; any other failure (a provider without
  # the verb) behaves as unbatched.
  out="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" batch-members "$issue" 2>/dev/null)" && rc=0 || rc=$?
  [ "$rc" -ne 3 ] || { spec_why="batch members unreadable for issue #$issue"; return 1; }
  members=""
  [ "$rc" -ne 0 ] || members="$(printf '%s\n' "$out" | grep -E '^[0-9]+$')" || members=""
  for m in $members; do
    grep -Eq "^[[:space:]]*[-*][[:space:]]+\[[ xX]\].*#$m([^0-9]|\$)" "$spec" \
      || { spec_why="batch member #$m has no criterion"; return 1; }
  done
}

# spec-usable ISSUE (#610): one line; exit 4 for an unusable spec.
cmd_spec_usable() {
  local issue tmp table paths filters refused found spec_why suite_ids id mapping=""
  [ "${1:-}" != --no-mapping ] || { mapping="$1"; shift; }
  issue="${1:-}"
  [ $# -eq 1 ] || [ $# -eq 2 ] || usage
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-spec-usable.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: spec-usable: no scratch directory" >&2; return 1; }
  _spec_usable "$issue" "$tmp/spec.md" "${2:-}" "$mapping"
  [ -n "$spec_why" ] || _spec_warnings "$issue" "$tmp/spec.md"
  rm -rf "${tmp:?}"
  if [ -n "$spec_why" ]; then
    for id in $suite_ids; do echo "$id describes the test suite or the diff, not behaviour: mark it (prose: ...)"; done
    echo "spec-usable: BLOCKED spec: $spec_why"
    return 4
  fi
  echo "spec-usable: ok"
}

# _spec_warnings ISSUE FILE: the advisory lines of spec-usable on a usable spec;
# they never change the verdict. Reads the caller's paths and table. A ticket
# number in a test file name, and more than 3 (test) criteria, each need a
# reason line.
_spec_warnings() {
  local p n
  if ! grep -Eq '^[[:space:]]*\**New file\**:\**[[:space:]]*[^[:space:]*]' "$2"; then
    for p in ${paths[@]+"${paths[@]}"}; do
      grep -Eq "(^|[^0-9])$1([^0-9]|\$)" <<<"${p##*/}" \
        && echo "spec-usable: warning ticket-named-test-file $p (name it by behaviour, or give a New file: reason line)"
    done
  fi
  n="$(printf '%s\n' "$table" | awk '$2 == "test"' | wc -l | tr -d ' ')"
  if [ "$n" -gt 3 ] && ! grep -Eq '^[[:space:]]*\**Test cap\**:\**[[:space:]]*[^[:space:]*]' "$2"; then
    echo "spec-usable: warning test-cap $n (test) criteria, more than 3 and no Test cap: reason line"
  fi
}

# placement ISSUE (#648): one line per (test) criterion whose id is in no file
# of the `Tests:` line, run from the PR worktree.
cmd_placement() {
  local issue="${1:-}" tmp table paths filters refused found spec_why suite_ids top id p hit gaps=0 out=""
  [ $# -eq 1 ] || usage
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-placement.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: placement: no scratch directory" >&2; return 1; }
  _spec_usable "$issue" "$tmp/spec.md"
  rm -rf "${tmp:?}"
  if [ -n "$spec_why" ]; then
    echo "placement: BLOCKED spec: $spec_why"
    return 4
  fi
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || top="$(pwd)"
  cd "$top" || return 1
  # #1303: an id is in scope when the branch adds or changes the line that labels
  # it -- the `+` lines of `git diff <mb>..HEAD`. A label that predates the branch
  # belongs to an earlier criterion's case in the same file, not to this one. No
  # merge-base (no base branch, a fresh checkout): every line of the file counts,
  # as the whole-file grep did.
  local mb="" bref="" rev=""
  _merge_base_of HEAD ""
  [ -n "$mb" ] && rev=HEAD
  for id in $(printf '%s\n' "$table" | awk '$2 == "test" || $2 == "same" { print $1 }'); do
    hit=0
    for p in ${paths[@]+"${paths[@]}"}; do
      [ -f "$p" ] || continue
      grep -qxF "$id" <<<"$(_rc_scope_ids "$mb" "$p" "$rev")" && { hit=1; break; }
    done
    [ "$hit" -eq 1 ] || { out="$out$id not-in-tests-files"$'\n'; gaps=$((gaps + 1)); }
  done
  if [ "$gaps" -gt 0 ]; then
    printf '%s' "$out"
    echo "placement: GAP $gaps"
    return 1
  fi
  echo "placement: ok"
}

# A path a red (tests-only) commit may touch.
_qa_is_test_path() {
  case "$1" in
    tests/*|test/*|*/tests/*|*/test/*|__tests__/*|*/__tests__/*|spec/*|*/spec/*|specs/*|*/specs/*) return 0 ;;
    test_*|test-*|*/test_*|*/test-*|*_test.*|*-test.*|*.test.*|*.spec.*|*_spec.*) return 0 ;;
  esac
  return 1
}

# Put HEAD back where it was (idempotent; also an exit hook).
_QA_ORIG=""
_QA_MOVED=0
# Where the invoking checkout stood before the detached fallback of step 3 (a
# branch name, or a SHA when it started detached); _qa_restore_home puts it back.
_QA_HOME=""
# "; tracked files left modified: <paths>" when the red run left any, else nothing.
_qa_left_modified() {
  local files
  files="$(git status --porcelain --untracked-files=no 2>/dev/null | cut -c4- | tr '\n' ' ' | tr -cd '[:print:]')"
  [ -z "${files// /}" ] || printf '; tracked files left modified: %s' "${files% }"
}
# HEAD is detached at the red commit here, and the head run was already checked
# clean, so a tracked change is a run artefact (a test run that chmod'd a stub,
# #821) or a test file the fallback red tree copied in (#1153): drop it, or git
# refuses to leave a commit whose version of it differs.
_qa_restore() {
  [ "$_QA_MOVED" -eq 1 ] || return 0
  git reset -q --hard HEAD >/dev/null 2>&1
  if git checkout -q "$_QA_ORIG" >/dev/null 2>&1; then
    _QA_MOVED=0
  else
    printf 'qa-run: WARNING: could not return to %s; run: git checkout %s%s\n' "$_QA_ORIG" "$_QA_ORIG" "$(_qa_left_modified)" >&2
    return 1
  fi
}

# Return the invoking checkout to _QA_HOME (idempotent; also an exit hook).
# Same warning line as _qa_restore; the non-zero status is the caller's to use.
_qa_restore_home() {
  [ -n "$_QA_HOME" ] || return 0
  if git checkout -q "$_QA_HOME" -- >/dev/null 2>&1; then
    _QA_HOME=""
  else
    printf 'qa-run: WARNING: could not return to %s; run: git checkout %s%s\n' "$_QA_HOME" "$_QA_HOME" "$(_qa_left_modified)" >&2
    return 1
  fi
}

# The Tests files the frozen run (#714) swapped for the red commit's versions;
# _qa_restore_frozen puts the head's back (idempotent; also an exit hook, so an
# interrupt inside the frozen run leaves no red-commit test file behind).
_QA_FROZEN=()
_qa_restore_frozen() {
  [ "${#_QA_FROZEN[@]}" -gt 0 ] || return 0
  if git checkout -q HEAD -- "${_QA_FROZEN[@]}" >/dev/null 2>&1; then
    _QA_FROZEN=()
  else
    printf 'qa-run: WARNING: could not restore the head test files; run: git checkout HEAD -- %s\n' "${_QA_FROZEN[*]}" >&2
    return 1
  fi
}

# Exit hook: the restores, each tried.
_qa_exit() { _qa_restore_frozen; _qa_restore; _qa_restore_home; }

# Admission (#1737): with admission.verify_slots set, `qa-run`, `red-check` and
# `label-check` each hold one of the host's verify slots for the whole verb, claimed before
# anything they judge is read: a wait therefore leaves nothing stale, and their
# own verify runs never claim again. _slots_wanted answers whether to claim;
# _admitted VERB ARG... re-runs the verb under a slot (exit 76: none, nothing ran).
_SLOTS=""
_slots_wanted() {
  _SLOTS="$(cfg admission.verify_slots 2>/dev/null)"
  case "$_SLOTS" in '' | 0 | *[!0-9]*) return 1 ;; esac
  case " ${TALOS_ADMISSION_HELD:-} " in *" verify "*) return 1 ;; esac
}
_admitted() {
  # $2 is the issue (every verb): it names this run's place in the queue.
  TALOS_ADMISSION_ISSUE="${2:-}" \
    python3 -I "$SCRIPT_DIR/pipeline-admission.py" run --slots "$_SLOTS" -- bash "$SCRIPT_DIR/pipeline-criteria.sh" "$@"
}

# _qa_unverifiable_line N_PROSE (#1095): beside prose criteria, what
# qa.unverifiable makes of one QA cannot check. `fail` or the default `note`.
_qa_unverifiable_line() {
  [ "$1" -gt 0 ] || return 0
  if [ "$(cfg qa.unverifiable 2>/dev/null)" = fail ]; then
    echo "qa-run: unverifiable prose policy: fail (a prose criterion you cannot check is a FAIL)"
  else
    echo "qa-run: unverifiable prose policy: note (report one you cannot check as \`AC<n> prose unverified (<why>)\`; it is not a FAIL)"
  fi
}

# _qa_verdict_fail REASON -- the closing line of a refused or failed run.
_qa_fail() {
  _qa_keep_raw
  _qa_art_attach
  printf 'qa-run: verdict FAIL %s\n' "$1"
  return 1
}

# verify.e2e_artifacts (#776, repo-only): the screenshots and videos the repo's
# own e2e run wrote, attached to the PR as one evidence comment. qa-run calls
# _qa_art_begin before each judging run (the head run, the verify.e2e command)
# and _qa_art_collect right after it, which copies the files of `dir` that match
# `include` and are not older than the run into $tmp/art, before the re-run, the
# red run and the frozen run can empty `dir`. A run that wrote some replaces the
# earlier run's files; one that wrote none keeps them. _qa_art_attach, called by
# both the PASS path and _qa_fail, applies max_files and max_mb and runs
# `pipeline-vcs.sh attach-files`. Every outcome but a clean attach prints one
# `qa-run: e2e artifacts ...` line; none of them touches the verdict or the exit
# code.
_QA_ART=0 _QA_ART_RAN=0 _QA_ART_DONE=0
_QA_ART_DIR="" _QA_ART_MAXF=12 _QA_ART_MAXMB=25
_QA_ART_TMP="" _QA_ART_TOP="" _QA_ART_PR="" _QA_ART_VCS=""
_QA_ART_HEAD=""   # the commit qa-run tested: attach-files posts for no other (#1720)
_QA_ART_INC=()
# verify.walk (#827, repo-only, opt-in): with verify.walk.specs set, only the
# recordings of the e2e specs the PR adds or touches are attached, in place of
# the #776 sample. _QA_WALK_REFUSE holds the reason the require_video flag turns
# a PASS into a FAIL, else nothing.
_QA_WALK=0 _QA_WALK_RAN=0 _QA_WALK_MAXMB=50 _QA_WALK_REQ=0 _QA_WALK_REFUSE=""
_QA_WALK_SPECS=() _QA_WALK_UI=()

# _qa_art_init TMP TOP PR VCS -- read the config; the feature is on only with a
# dir and at least one include glob.
_qa_art_init() {
  local dir g
  _QA_ART=0; _QA_ART_RAN=0; _QA_ART_DONE=0; _QA_ART_INC=()
  _QA_WALK=0; _QA_WALK_RAN=0; _QA_WALK_REQ=0; _QA_WALK_REFUSE=""; _QA_WALK_SPECS=(); _QA_WALK_UI=()
  _QA_ART_TMP="$1"; _QA_ART_TOP="$2"; _QA_ART_PR="$3"; _QA_ART_VCS="$4"
  while IFS= read -r g; do
    [ -z "$g" ] || _QA_WALK_SPECS+=("$g")
  done <<EOF
$(cfg verify.walk.specs 2>/dev/null)
EOF
  if [ "${#_QA_WALK_SPECS[@]}" -gt 0 ]; then
    _QA_WALK=1
    while IFS= read -r g; do
      [ -z "$g" ] || _QA_WALK_UI+=("$g")
    done <<EOF
$(cfg verify.walk.ui_paths 2>/dev/null)
EOF
    _QA_WALK_MAXMB="$(cfg verify.walk.max_mb 2>/dev/null)"
    case "$_QA_WALK_MAXMB" in ''|*[!0-9]*|0) _QA_WALK_MAXMB=50 ;; esac
    [ "$(cfg verify.walk.require_video 2>/dev/null)" != true ] || _QA_WALK_REQ=1
  fi
  dir="$(cfg verify.e2e_artifacts.dir 2>/dev/null)"
  [ -n "$dir" ] || return 0
  while IFS= read -r g; do
    [ -z "$g" ] || _QA_ART_INC+=("$g")
  done <<EOF
$(cfg verify.e2e_artifacts.include 2>/dev/null)
EOF
  [ "${#_QA_ART_INC[@]}" -gt 0 ] || return 0
  dir="${dir%/}"
  case "/$dir/" in
    //*|*/../*|*/./*|*[[:cntrl:]]*)
      echo "qa-run: e2e artifacts ignored: dir must be a repo-relative path without .. (got '$dir')"
      return 0 ;;
  esac
  _QA_ART_MAXF="$(cfg verify.e2e_artifacts.max_files 2>/dev/null)"
  _QA_ART_MAXMB="$(cfg verify.e2e_artifacts.max_mb 2>/dev/null)"
  case "$_QA_ART_MAXF" in ''|*[!0-9]*|0) _QA_ART_MAXF=12 ;; esac
  case "$_QA_ART_MAXMB" in ''|*[!0-9]*|0) _QA_ART_MAXMB=25 ;; esac
  _QA_ART_DIR="$dir"
  _QA_ART=1
}

# _qa_art_begin -- the stamp a file must not be older than to belong to the next run.
_qa_art_begin() {
  _QA_WALK_RAN=1
  [ "$_QA_ART" -eq 1 ] || return 0
  touch "$_QA_ART_TMP/art.stamp"
}

# _qa_art_collect -- after a judging run: copy its matching files, flat, into
# $tmp/art (the name is the path under dir with `/` as `-`), listed in sorted
# path order in $tmp/art.list. Symlinks and anything outside the repo are skipped.
_qa_art_collect() {
  [ "$_QA_ART" -eq 1 ] || return 0
  _QA_ART_RAN=1
  local new="$_QA_ART_TMP/art.new"
  rm -rf "${new:?}" "${_QA_ART_TMP:?}/art.new.list" "${_QA_ART_TMP:?}/art.new.groups"
  mkdir -p "$new" || return 0
  python3 -I -c '
import fnmatch, os, re, shutil, sys
top, rel, stamp, dest = sys.argv[1:5]
globs = sys.argv[5:]
base = os.path.realpath(top)
root = os.path.realpath(os.path.join(base, rel))
if not os.path.isdir(root) or not root.startswith(base + os.sep):
    sys.exit(0)
since = os.stat(stamp).st_mtime_ns
found = []
for d, dirs, files in os.walk(root, followlinks=False):
    for f in files:
        p = os.path.join(d, f)
        if os.path.islink(p) or not os.path.isfile(p):
            continue
        if not any(fnmatch.fnmatchcase(f, g) for g in globs):
            continue
        if os.stat(p).st_mtime_ns < since:
            continue
        found.append(os.path.relpath(p, root))
found.sort()
used, out, groups = set(), [], []
for r in found:
    n = re.sub(r"[^A-Za-z0-9_.-]", "-", r.replace(os.sep, "-")).lstrip(".-") or "file"
    stem, ext = os.path.splitext(n)
    k = 2
    while n.lower() in used:
        n = "%s-%d%s" % (stem, k, ext)
        k += 1
    used.add(n.lower())
    shutil.copyfile(os.path.join(root, r), os.path.join(dest, n))
    out.append(n)
    groups.append("%s\t%s" % (n, os.path.dirname(r) or n))
if out:
    print("\n".join(out))
    with open(dest + ".groups", "w") as gf:
        gf.write("\n".join(groups) + "\n")
' "$_QA_ART_TOP" "$_QA_ART_DIR" "$_QA_ART_TMP/art.stamp" "$new" "${_QA_ART_INC[@]}" > "$_QA_ART_TMP/art.new.list" 2>/dev/null || :
  if [ -s "$_QA_ART_TMP/art.new.list" ]; then
    rm -rf "${_QA_ART_TMP:?}/art"
    mv "$new" "$_QA_ART_TMP/art" && mv "$_QA_ART_TMP/art.new.list" "$_QA_ART_TMP/art.list"
    mv "$_QA_ART_TMP/art.new.groups" "$_QA_ART_TMP/art.groups" 2>/dev/null || :
  else
    rm -rf "${new:?}" "${_QA_ART_TMP:?}/art.new.list" "${_QA_ART_TMP:?}/art.new.groups"
  fi
}

# The one glob translator (#1014), the start of the walk's and the targeted-command
# programs below: glob_re(g) is the compiled anchored regex of a path glob (`**/`
# any directories, `*` within a segment, `?` one character); glob_re(g, True) is
# the same pattern as an anchored ERE string, for bash `=~`.
_GLOB_PY='
def glob_re(g, ere=False):
    out, i = "", 0
    while i < len(g):
        if g.startswith("**/", i):
            out += "(.*/)?"; i += 3
        elif g[i] == "*":
            while i < len(g) and g[i] == "*":
                i += 1
            out += "[^/]*"
        elif g[i] == "?":
            out += "[^/]"; i += 1
        elif ere:
            out += ("\\" if g[i] in ".^$+(){}[]|\\" else "") + g[i]; i += 1
        else:
            out += re.escape(g[i]); i += 1
    return "^" + out + "$" if ere else re.compile("^" + out + "$")
'

# The walk's selection (#827). argv: repo top, merge-base, the collected files
# (<p>.list holds the flat names in sorted path order, <p>.groups name -> folder),
# max_mb, the number of spec globs, then the spec globs and the ui_paths globs.
# Prints `T <touched specs>`, `U <1 when the PR changes a ui path>`, `S <selected>`,
# `V <1 when a video was selected>`, `F <name>` per file under the cap, `K <skipped>`
# and `A <1 when a video is among the F files>`.
_QA_WALK_PY="$_GLOB_PY"'
import os, re, subprocess, sys
top, mb, art, maxmb, nspec = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4]), int(sys.argv[5])
spec_g, ui_g = sys.argv[6:6 + nspec], sys.argv[6 + nspec:]

spec_re, ui_re = [glob_re(g) for g in spec_g], [glob_re(g) for g in ui_g]
is_spec = lambda p: any(r.match(p) for r in spec_re)

def git(*a):
    r = subprocess.run(["git", "-C", top] + list(a), stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    return [x for x in r.stdout.decode("utf-8", "replace").split("\0") if x] if r.returncode == 0 else []

touched, changed = set(), []
if mb:
    changed = git("diff", "--name-only", "-z", mb + "..HEAD")
    touched = set(p for p in git("diff", "--name-only", "--diff-filter=AMR", "-z", mb + "..HEAD") if is_spec(p))
specs = set(p for p in git("ls-files", "-z") if is_spec(p)) | touched

def norm(s):
    return re.sub(r"[^a-z0-9]+", "-", s.lower()).strip("-")

def slugs(p):
    parts = p.split("/")
    parts[-1] = parts[-1].split(".")[0]
    if not norm(parts[-1]):
        return []
    parts = [x for x in (norm(x) for x in parts) if x]
    return ["-".join(parts[k:]) for k in range(len(parts))]

def lines(path):
    try:
        return [l.rstrip("\n") for l in open(path) if l.strip()]
    except OSError:
        return []

names = lines(art + ".list")
groups = dict(l.split("\t", 1) for l in lines(art + ".groups") if "\t" in l)
owned = []
for n in names:
    nn = norm(n)
    best, who = 0, set()
    for p in specs:
        for s in slugs(p):
            if nn.startswith(s + "-"):
                if len(s) > best:
                    best, who = len(s), set([p])
                elif len(s) == best:
                    who.add(p)
    if who & touched:
        owned.append(n)

VID, IMG = (".webm", ".mp4"), (".png", ".jpg", ".jpeg")
last_img = {}
for n in owned:
    if n.lower().endswith(IMG):
        last_img[groups.get(n, n)] = n
sel = [n for n in owned if n.lower().endswith(VID) or last_img.get(groups.get(n, n)) == n]
cap, total, keep, skipped = maxmb * 1024 * 1024, 0, [], 0
for n in sel:
    size = os.path.getsize(os.path.join(art, n))
    if total + size > cap:
        skipped += 1
        continue
    total += size
    keep.append(n)
print("T %d" % len(touched))
print("U %d" % (1 if not ui_re or any(r.match(p) for p in changed for r in ui_re) else 0))
print("S %d" % len(sel))
print("V %d" % (1 if any(n.lower().endswith(VID) for n in sel) else 0))
for n in keep:
    print("F " + n)
print("K %d" % skipped)
print("A %d" % (1 if any(n.lower().endswith(VID) for n in keep) else 0))
'

# _qa_walk_attach -- the walk's attach (#827): the recordings of the specs the PR
# adds or touches, one `qa-run: work video ...` line, ahead of the verdict line.
# Sets _QA_WALK_REFUSE to the reason when require_video must fail a PASS.
_qa_walk_attach() {
  local plan line files=() rc=0 bref mb="" touched=0 ui=1 sel=0 vsel=0 skipped=0 vatt=0 reason="" vreason=""
  _QA_WALK_REFUSE=""
  if [ "$_QA_ART" -ne 1 ]; then
    echo "qa-run: work video not attached (verify.e2e_artifacts.dir and include are not set)"
    return 0
  fi
  _merge_base_of HEAD
  plan="$(python3 -I -c "$_QA_WALK_PY" "$_QA_ART_TOP" "$mb" "$_QA_ART_TMP/art" "$_QA_WALK_MAXMB" \
    "${#_QA_WALK_SPECS[@]}" "${_QA_WALK_SPECS[@]}" ${_QA_WALK_UI[@]+"${_QA_WALK_UI[@]}"} 2>/dev/null)" || plan=""
  while IFS= read -r line; do
    case "$line" in
      "T "*) touched="${line#T }" ;;
      "U "*) ui="${line#U }" ;;
      "S "*) sel="${line#S }" ;;
      "V "*) vsel="${line#V }" ;;
      "K "*) skipped="${line#K }" ;;
      "A "*) vatt="${line#A }" ;;
      "F "*) files+=("$_QA_ART_TMP/art/${line#F }") ;;
    esac
  done <<EOF
$plan
EOF
  if [ "$touched" -eq 0 ]; then reason="no e2e spec touched by the PR"
  elif [ "$sel" -eq 0 ]; then reason="no recording found for the touched spec(s)"
  elif [ "${#files[@]}" -eq 0 ]; then reason="over the $_QA_WALK_MAXMB MB cap"
  fi
  if [ -n "$reason" ]; then
    printf 'qa-run: work video not attached (%s)\n' "$reason"
    vreason="$reason"
  else
    TALOS_EVIDENCE_HEAD="$_QA_ART_HEAD" bash "$_QA_ART_VCS" attach-files "$_QA_ART_PR" "${files[@]}" >/dev/null || rc=$?
    if [ "$rc" -ne 0 ]; then
      printf 'qa-run: work video not attached (upload failed (exit %s))\n' "$rc"
      return 0
    fi
    printf 'qa-run: work video attached (%s file(s))\n' "${#files[@]}"
    [ "$skipped" -eq 0 ] || printf 'qa-run: work video skipped %s file(s) over the %s MB cap\n' "$skipped" "$_QA_WALK_MAXMB"
    if [ "$vatt" -eq 0 ]; then
      if [ "$vsel" -eq 1 ]; then vreason="over the $_QA_WALK_MAXMB MB cap"; else vreason="no recording found for the touched spec(s)"; fi
    fi
  fi
  [ "$_QA_WALK_REQ" -eq 1 ] && [ "$ui" -eq 1 ] && _QA_WALK_REFUSE="$vreason"
  return 0
}

# _qa_art_attach -- once per qa-run, ahead of the verdict line, for a run that
# judged the head: the limits, then attach-files.
_qa_art_attach() {
  if [ "$_QA_WALK" -eq 1 ]; then
    [ "$_QA_WALK_RAN" -eq 1 ] && [ "$_QA_ART_DONE" -eq 0 ] || return 0
    _QA_ART_DONE=1
    _qa_walk_attach
    return 0
  fi
  [ "$_QA_ART" -eq 1 ] && [ "$_QA_ART_RAN" -eq 1 ] && [ "$_QA_ART_DONE" -eq 0 ] || return 0
  _QA_ART_DONE=1
  local plan line files=() rc=0
  if [ ! -s "$_QA_ART_TMP/art.list" ]; then
    echo "qa-run: e2e artifacts none found in $_QA_ART_DIR"
    return 0
  fi
  plan="$(python3 -I -c '
import os, sys
art, maxf, maxmb = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
names = [l.rstrip("\n") for l in open(art + ".list") if l.strip()]
notes = []
if len(names) > maxf:
    notes.append("kept the first %d of %d files (max_files %d)" % (maxf, len(names), maxf))
    names = names[:maxf]
cap, total, keep, skipped = maxmb * 1024 * 1024, 0, [], 0
for n in names:
    size = os.path.getsize(os.path.join(art, n))
    if total + size > cap:
        skipped += 1
        continue
    total += size
    keep.append(n)
if skipped:
    notes.append("skipped %d file(s) over the %d MB total (max_mb)" % (skipped, maxmb))
for n in notes:
    print("N " + n)
for n in keep:
    print("F " + n)
' "$_QA_ART_TMP/art" "$_QA_ART_MAXF" "$_QA_ART_MAXMB" 2>/dev/null)" || plan=""
  while IFS= read -r line; do
    case "$line" in
      "N "*) printf 'qa-run: e2e artifacts %s\n' "${line#N }" ;;
      "F "*) files+=("$_QA_ART_TMP/art/${line#F }") ;;
    esac
  done <<EOF
$plan
EOF
  [ "${#files[@]}" -gt 0 ] || return 0
  TALOS_EVIDENCE_HEAD="$_QA_ART_HEAD" bash "$_QA_ART_VCS" attach-files "$_QA_ART_PR" "${files[@]}" >/dev/null || rc=$?
  [ "$rc" -eq 0 ] || printf 'qa-run: e2e artifacts upload failed (exit %s)\n' "$rc"
  return 0
}

# The run's scratch directory and where its raw output is kept (#751); qa-run
# sets both, so a verb that does not (red-check) keeps nothing.
_QA_RAW_SRC=""
_QA_RAW_DST=""
# _qa_keep_raw: copy the head, rerun, red and frozen outputs that exist to the
# kept directory and name it, ahead of a FAIL or BLOCKED verdict line.
_qa_keep_raw() {
  local f n=0
  [ -n "$_QA_RAW_SRC" ] && [ -n "$_QA_RAW_DST" ] || return 0
  for f in head rerun regression red frozen; do [ ! -f "$_QA_RAW_SRC/$f.out" ] || n=$((n + 1)); done
  [ "$n" -gt 0 ] || return 0
  rm -rf "${_QA_RAW_DST:?}"
  mkdir -p "$_QA_RAW_DST" || return 0
  for f in head rerun regression red frozen; do
    [ ! -f "$_QA_RAW_SRC/$f.out" ] || cp "$_QA_RAW_SRC/$f.out" "$_QA_RAW_DST/$f.out" 2>/dev/null || :
  done
  printf 'qa-run: raw output kept in %s\n' "$_QA_RAW_DST"
}

# verify.ready (#751): the commands that make the environment fit to test, set by
# qa-run. _qa_ready (below) records the first failure in _QA_ENV_FAIL as
# `<cmd> exited <N>`; qa-run then ends BLOCKED environment (_qa_env_blocked).
_QA_READY=()
_QA_ENV_FAIL=""
_qa_ready() {
  local c r
  for c in ${_QA_READY[@]+"${_QA_READY[@]}"}; do
    bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
      bash -c "$c" > "$tmp/ready.out" 2>&1; r=$?
    if [ "$r" -ne 0 ]; then
      _QA_ENV_FAIL="$(printf '%s' "$c" | tr -cd '[:print:]' | cut -c1-120) exited $r"
      return 1
    fi
  done
}

# verify.teardown (#1229): the commands that take down an environment a killed
# verify left up, set by qa-run and run once per call by _qa_teardown, before the
# first verify.ready and the head run. Best effort: a failing command is one
# `qa-run: verify.teardown: <cmd> exited <N>` line, the later ones still run, and
# _QA_ENV_FAIL is never set (no BLOCKED environment, no verdict change).
_QA_TEARDOWN=()
_qa_teardown() {
  local c r ordinal=0
  for c in ${_QA_TEARDOWN[@]+"${_QA_TEARDOWN[@]}"}; do
    ordinal=$((ordinal + 1))
    bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
      bash -c "$c" > "$tmp/teardown.out" 2>&1 < /dev/null; r=$?
    [ "$r" -eq 0 ] && continue
    if [ -n "${TALOS_RUN_POLICY:-}" ]; then
      printf 'qa-run: verify.teardown: command %s exited %s\n' "$ordinal" "$r"
    else
      printf 'qa-run: verify.teardown: %s exited %s\n' "$(printf '%s' "$c" | tr -cd '[:print:]' | cut -c1-120)" "$r"
    fi
  done
  return 0
}

# _qa_env_blocked: the closing of a run whose verify.ready command failed. HEAD
# and the Tests files go back first; the verdict, the output tail and the
# driver's results file follow. Exit 5; no AC line, no report.
_qa_env_blocked() {
  local etail
  _qa_restore_frozen
  _qa_restore || { _qa_fail "could not return to $_QA_ORIG after the environment failure$(_qa_left_modified)"; return $?; }
  etail="$(tail -n 30 "$tmp/ready.out" 2>/dev/null | tr -d '\000-\010\013-\037\177' | cut -c1-200 | sed 's/^/  /')"
  _qa_keep_raw
  printf 'qa-run: verdict BLOCKED environment: %s\n' "$_QA_ENV_FAIL"
  echo "environment failure output (data):"
  printf '%s\n' "$etail"
  [ -z "${TALOS_QA_RESULTS:-}" ] \
    || printf 'BLOCKED environment: %s\n%s\n' "$_QA_ENV_FAIL" "$etail" > "$TALOS_QA_RESULTS" 2>/dev/null || :
  return 5
}

# verify.targeted_commands (#716) -> the entries as data: JSON on stdin, one
# record per line, `E idx ere run =pass =fail` for a usable entry (ere is the
# `match` glob as an anchored ERE; `=` guards an empty field) and `S idx reason`
# for a skipped one, `W reason` for a value that is not a list. Nothing here runs.
_TC_PY="$_GLOB_PY"'
import json, re, sys
try:
    d = json.loads(sys.stdin.read())
except ValueError:
    print("W\tnot valid JSON")
    sys.exit(0)
if not isinstance(d, list):
    print("W\tnot a list")
    sys.exit(0)
CTRL = re.compile(r"[\x00-\x1f\x7f]")

for i, e in enumerate(d):
    if not isinstance(e, dict):
        print("S\t%d\tnot an object" % i); continue
    m, r = e.get("match"), e.get("run")
    if not (isinstance(m, str) and m and isinstance(r, str) and r):
        print("S\t%d\tneeds a match and a run string" % i); continue
    opt = []
    for k in ("pass", "fail"):
        v = e.get(k)
        if v is not None and not (isinstance(v, str) and v):
            print("S\t%d\t%s is not a non-empty string" % (i, k)); break
        opt.append(v or "")
    else:
        if any(CTRL.search(x) for x in (m, r, opt[0], opt[1])):
            print("S\t%d\ta control character in a field" % i)
        else:
            print("E\t%d\t%s\t%s\t=%s\t=%s" % (i, glob_re(m, True), r, opt[0], opt[1]))
'

# _tc_load: sets the TC_* arrays (idx, glob ERE, run, pass, fail) from the config,
# and prints one stderr note per skipped entry. Absent key: no entries.
TC_IDX=(); TC_ERE=(); TC_RUN=(); TC_PASS=(); TC_FAIL=()
_VERB=qa-run  # the verb whose stderr notes _tc_load writes (red-check sets its own)
_tc_load() {
  local raw tag a b c d e
  TC_IDX=(); TC_ERE=(); TC_RUN=(); TC_PASS=(); TC_FAIL=()
  raw="$(cfg verify.targeted_commands 2>/dev/null)"
  [ -n "$raw" ] || return 0
  while IFS=$'\t' read -r tag a b c d e; do
    case "$tag" in
      W) printf '%s: verify.targeted_commands ignored: %s\n' "$_VERB" "$a" >&2 ;;
      S) printf '%s: verify.targeted_commands entry %s skipped: %s\n' "$_VERB" "$a" "$b" >&2 ;;
      E)
        c="${c#=}"; d="${d#=}"; e="${e#=}"
        if { [ -z "$d" ] || _re_valid "$d"; } && { [ -z "$e" ] || _re_valid "$e"; }; then
          TC_IDX+=("$a"); TC_ERE+=("$b"); TC_RUN+=("$c"); TC_PASS+=("$d"); TC_FAIL+=("$e")
        else
          printf '%s: verify.targeted_commands entry %s skipped: pass or fail is not a valid regex\n' "$_VERB" "$a" >&2
        fi ;;
    esac
  done <<EOF
$(python3 -I -c "$_TC_PY" <<<"$raw")
EOF
}
# The tab-split above reads `E idx ere run pass fail`: with `=` on pass and fail
# no field is empty, so the tab (whitespace to read) cannot collapse one.

# _tc_origin (#751): after _tc_load took entries, one line names the config file
# that set verify.targeted_commands, so nobody has to guess the layer.
_tc_origin() {
  local layer f
  [ "${#TC_IDX[@]}" -gt 0 ] || return 0
  layer="$(bash "$SCRIPT_DIR/pipeline-config.sh" --show --origin-only verify.targeted_commands 2>/dev/null \
    | awk -F'\t' '$1 == "verify.targeted_commands" { print $2 }')"
  case "$layer" in
    repo)
      f="${PIPELINE_CONFIG:-talos.pipeline.json}"
      case "$f" in /*) ;; *) f="$PWD/$f" ;; esac ;;
    *) f="the $layer layer" ;;
  esac
  printf 'qa-run: targeted_commands from %s\n' "$f"
}

# _tc_pick PATH: sets TC_SEL to the index of the first entry whose glob fits, else -1.
TC_SEL=-1
_tc_pick() {
  local i=0 n="${#TC_ERE[@]}"
  TC_SEL=-1
  while [ "$i" -lt "$n" ]; do
    if [[ "$1" =~ ${TC_ERE[$i]} ]]; then TC_SEL="$i"; return 0; fi
    i=$((i + 1))
  done
  return 1
}

# _merge_base_of REF BASE: sets the caller's bref (BASE, else base_branch, else
# origin/HEAD, else main) and mb (the merge-base of REF with it, empty when none).
_merge_base_of() {
  bref="${2:-$(cfg base_branch 2>/dev/null)}"
  [ -n "$bref" ] || bref="$(git symbolic-ref refs/remotes/origin/HEAD 2>/dev/null | sed 's|^refs/remotes/origin/||')"
  [ -n "$bref" ] || bref=main
  mb="$(git merge-base "$1" "origin/$bref" 2>/dev/null || git merge-base "$1" "$bref" 2>/dev/null)"
}

# _red_commit REF BASE (#747): the red proof qa-run and red-check share. REF is a
# commit SHA (the red checkout moves HEAD). Sets the caller's bref (BASE, else
# base_branch, else origin/HEAD, else main), mb (the merge-base of REF with it),
# red (the commit to check out for the red run, empty when there is none), red8
# (the red run's label), red_why (empty for a usable red commit, else why the
# first commit after mb is none) and red_tests. When that first commit is not
# tests-only the run takes the fallback red tree (#1153): red is mb, red8 is
# <mb8>+tests and red_tests is REF, whose test files _red_overlay copies in; else
# red_tests is empty. With no commit after mb there is no change to remove, so no
# red run.
_red_commit() {
  local ref="$1" f bad_path=""
  _merge_base_of "$ref" "${2:-}"
  red=""; red8=""; red_why=""; red_tests=""
  [ -z "$mb" ] || red="$(git rev-list --reverse "$mb".."$ref" 2>/dev/null | head -n 1)"
  if [ -z "$red" ]; then
    red_why="no red commit found after the merge-base with $bref"
    return 0
  fi
  red8="${red:0:8}"
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    _qa_is_test_path "$f" || { bad_path="$f"; break; }
  done <<EOF
$(git diff-tree --no-commit-id --name-only -r --root "$red" 2>/dev/null)
EOF
  [ -n "$bad_path" ] || return 0
  if [ "$(git rev-list --count "$mb".."$ref" 2>/dev/null)" = 1 ]; then
    red_why="no red commit found after the merge-base with $bref"
  else
    red_why="red commit $red8 is not tests-only ($(printf '%s' "$bad_path" | tr -cd '[:print:]' | head -c 80))"
  fi
  red="$mb"; red8="${mb:0:8}+tests"; red_tests="$ref"
}

# _red_rev PATH: the commit whose version of PATH the red tree holds. Reads red
# and red_tests (_red_commit).
_red_rev() {
  if [ -n "$red_tests" ] && _qa_is_test_path "$1" && git cat-file -e "$red_tests:$1" 2>/dev/null; then
    printf '%s' "$red_tests"
  else
    printf '%s' "$red"
  fi
}

# _red_overlay DIR LIST (#1153): DIR is a checkout of the merge-base mb; copy into
# it red_tests' version of every test-path file changed since (the Tests files,
# their helpers and fixtures). LIST is a scratch file for the changed paths. A real
# red commit (red_tests empty) copies nothing. Paths are literal: a route-group
# `[id]` is not a glob. Non-zero, with git's status and stderr: DIR is not the red
# tree, so no result may be read from it.
_red_overlay() {
  local f
  [ -n "$red_tests" ] || return 0
  # Into a file first: a process substitution loses the diff's exit status.
  git diff --name-only --no-renames --diff-filter=d -z "$mb" "$red_tests" > "$2" || return
  while IFS= read -r -d '' f; do
    _qa_is_test_path "$f" || continue
    git -C "$1" --literal-pathspecs checkout -q "$red_tests" -- "$f" >/dev/null || return
  done < "$2"
}

# _qa_no_red_tree RC (#1153): git (its stderr in $tmp/ready.out) could not build
# the fallback red tree. There is no red proof, the PR was not judged and a round
# on the code cannot help: BLOCKED environment, as for verify.ready.
_qa_no_red_tree() {
  _QA_ENV_FAIL="build the fallback red tree $red8 exited $1"
  _qa_env_blocked
}

# _runner_pick DIR FILE... (#747): the runner for the Tests files FILE... (the
# ones present), looked for under DIR. Sets the caller's runner (talos|verify|
# empty: only verify.targeted_commands entries run), vline and runner_why, and
# returns 0, 4 (a path no entry may take: runner_why is the spec fault) or 3 (no
# usable runner). Needs paths and the _tc_load entries.
_runner_pick() {
  local dir="$1" p n_entry=0 bad_re='[^]A-Za-z0-9_./()[-]'
  shift
  runner=""; vline=""; runner_why=""
  for p in ${paths[@]+"${paths[@]}"}; do
    _tc_pick "$p" || continue
    if [[ "$p" =~ $bad_re ]]; then
      runner_why="$(printf 'Tests: path outside letters, digits, _ . / - ( ) [ ] fits verify.targeted_commands entry %s: %s' \
        "${TC_IDX[$TC_SEL]}" "$(printf '%s' "$p" | tr -cd '[:print:]' | head -c 60)")"
      return 4
    fi
  done
  for p in "$@"; do _tc_pick "$p" && n_entry=$((n_entry + 1)); done
  if [ -f "$dir/tests/run-tests.sh" ]; then
    runner=talos
  else
    vline="$(cfg verify 2>/dev/null | grep -i 'test' | head -n 1)"
    [ -z "$vline" ] || runner=verify
  fi
  if [ -z "$runner" ] && { [ "$n_entry" -eq 0 ] || [ "$n_entry" -lt "$#" ]; }; then
    return 3
  fi
  return 0
}

# The base every command qa-run and red-check start through pipeline-verify.sh
# sees as TALOS_BASE_BRANCH (#1218): `--base <branch>` for pipeline-verify.sh,
# set once per verb (_verify_base_set), empty when no resolution is available.
_VERIFY_BASE=()
# _verify_base_set [BRANCH]: BRANCH (qa-run --base), else the resolved base of
# the repo the verb was started in, never that of a throwaway worktree.
_verify_base_set() {
  local b="${1:-}"
  [ -n "$b" ] || ! type _talos_resolved_base >/dev/null 2>&1 || b="$(_talos_resolved_base)"
  _VERIFY_BASE=()
  [ -z "$b" ] || _VERIFY_BASE=(--base "$b")
}

# _tc_exec OUTFILE SEL FILE -- one run of a verify.targeted_commands entry; its
# lines are appended to OUTFILE. Reads the caller's tmp, issue, top and spec.
_tc_exec() {
  local out="$1" sel="$2" f="$3" cmd base cls dir raw rc id st
  base="${f##*/}"; cls="${base%.*}"; [ -n "$cls" ] || cls="$base"
  dir="${f%/*}"; [ "$dir" != "$f" ] || dir="."
  # Shell-quoted (#752): a route-group path holds ( ) [ ]; one in the old
  # charset has nothing to quote and goes in unchanged.
  printf -v f '%q' "$f"; printf -v cls '%q' "$cls"; printf -v dir '%q' "$dir"
  cmd="${TC_RUN[$sel]}"
  cmd="${cmd//\{file\}/$f}"; cmd="${cmd//\{class\}/$cls}"; cmd="${cmd//\{dir\}/$dir}"
  raw="$tmp/entry.out"
  bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
    bash -c "$cmd" > "$raw" 2>&1; rc=$?
  cat "$raw" >> "$out"
  if [ -n "${TC_PASS[$sel]}${TC_FAIL[$sel]}" ]; then
    while read -r id st; do
      case "$st" in
        pass) printf '  ok  %s (verify.targeted_commands entry %s)\n' "$id" "${TC_IDX[$sel]}" >> "$out" ;;
        fail) printf 'FAIL  %s (verify.targeted_commands entry %s)\n' "$id" "${TC_IDX[$sel]}" >> "$out" ;;
      esac
    done <<EOF
$(cmd_map "$raw" --spec "$spec" --pass-re "${TC_PASS[$sel]}" --fail-re "${TC_FAIL[$sel]}")
EOF
  fi
  return "$rc"
}

# ---- Per-case selection (#1303) ------------------------------------------------
# A criterion is a case inside the feature's existing test, so on the generic
# `verify` runner path a Tests file runs with only the cases the branch put in
# scope: the ids whose label line the commit being run adds or changes (see
# _rc_scope_ids). cmd_qa_run and cmd_red_check arm a run and disarm it. Unarmed --
# the talos run-tests.sh path, every verify.targeted_commands entry, and any file
# with no selectable case -- the file runs whole, exactly as before.
_QA_PC_ON="" _QA_PC_MB="" _QA_PC_REV=""
# _qa_pc_arm REV: arm for the run of REV (HEAD by default). Needs the caller's
# runner (verify only) and mb (no merge-base: nothing is out of scope to leave out).
_qa_pc_arm() {
  _QA_PC_ON="" _QA_PC_MB=""; _QA_PC_REV=""
  [ "${runner:-}" = verify ] || return 0
  [ -n "${mb:-}" ] || return 0
  _QA_PC_ON=1; _QA_PC_MB="$mb"; _QA_PC_REV="${1:-HEAD}"
}
_qa_pc_disarm() { _QA_PC_ON=""; _QA_PC_MB=""; _QA_PC_REV=""; }

# Go: the enclosing `func Test...` of an in-scope label line. t/g: the id as a whole
# word. argv3 is the 1-based line numbers of the in-scope lines (_rc_scope_linenos);
# empty when every line is in scope (no merge-base, or the file is new).
_CASE_SEL_PY='
import re, sys
mode, ids = sys.argv[1], sys.argv[2].split()
scope = frozenset(int(x) for x in sys.argv[3].split()) if len(sys.argv) > 3 else frozenset()
lines = sys.stdin.read().split("\n")
# The label rule of _rc_label_re: the id first in a quoted string or after ok/FAIL.
label = re.compile(r"(?:[\x22\x27]|\b(?:ok|FAIL)\s+)(AC[0-9]+)(?![A-Za-z0-9_])")
first = {}
for n, l in enumerate(lines):
    if scope and (n + 1) not in scope:
        continue
    for m in label.finditer(l):
        if m.group(1) in ids and m.group(1) not in first:
            first[m.group(1)] = n
if any(a not in first for a in ids):
    sys.exit(0)                      # a label this tree does not hold: run whole
if mode == "go":
    func, byf, order = re.compile(r"^\s*func\s+(Test\w*)\s*\("), {}, []
    for a in ids:
        n, f = first[a], ""
        while n >= 0:
            m = func.match(lines[n])
            if m:
                f = m.group(1)
                break
            n -= 1
        if not f:
            sys.exit(0)              # no enclosing test: run whole
        if f not in byf:
            byf[f] = []
            order.append(f)
        byf[f].append(a)
    for f in order:
        pat = "|".join(byf[f])
        pat = "^(%s)([^0-9]|$)" % pat if len(byf[f]) > 1 else "^%s([^0-9]|$)" % pat
        sys.stdout.write("-run\t^%s$/%s\n" % (f, pat))
else:
    sys.stdout.write("-%s\t%s\n" % (mode, "|".join(r"\b" + a + r"\b" for a in ids)))
'

# _qa_case_select PATH: one `-flag<TAB>pattern` line per runner invocation for
# PATH, in the order their cases appear in the file. Prints nothing (and the
# caller runs the file whole) when the file has no selectable kind of case, is not
# in the tree being run, or brings no id in scope.
_qa_case_select() {
  local p="$1" rev ids="" mode="" g
  [ -n "$_QA_PC_ON" ] || return 0
  # A (covered) criterion names a case that predates the branch: run whole, so
  # the selector cannot filter it out. $table is the calling verb's criteria.
  ! grep -q ' covered$' <<<"${table:-}" || return 0
  case "$p" in
    *_test.go) mode=go ;;
    *.test.sh|*.spec.sh) return 0 ;;   # a shell spec has no -t: it runs whole
    *.test.*|*.spec.*)
      mode=t
      for g in playwright.config.*; do [ -e "$g" ] && mode=g; done ;;
    *) return 0 ;;
  esac
  rev="${_QA_PC_REV:-HEAD}"
  git cat-file -e "$rev:$p" 2>/dev/null || return 0
  ids="$(_rc_scope_ids "$_QA_PC_MB" "$p" "$rev")"
  [ -n "$ids" ] || return 0
  git show "$rev:$p" 2>/dev/null | python3 -I -c "$_CASE_SEL_PY" "$mode" "$(printf '%s ' $ids)" \
    "$(_rc_scope_linenos "$_QA_PC_MB" "$p" "$rev" | tr '\n' ' ')"
}

# _qa_exec OUTFILE PATH... -- one run of the Tests files, from the current
# directory; output (stdout+stderr) to OUTFILE. Reads the caller's tmp, issue,
# top, spec, runner, vline and filters. verify.ready (#751) runs first; when it
# fails the files do not run and _QA_ENV_FAIL is set (the caller checks it).
# Armed per-case selection (#1303) runs a selectable file once per selector.
_qa_exec() {
  local out="$1" a=() rest=() whole=() flags=() pats=() q rc=0 r flag pat i
  shift
  : > "$out"
  _qa_ready || return 1
  for q in "$@"; do
    if _tc_pick "$q"; then
      _tc_exec "$out" "$TC_SEL" "$q"; r=$?
      [ "$rc" -ne 0 ] || rc="$r"
    else
      rest+=("$q")
    fi
  done
  [ "${#rest[@]}" -gt 0 ] || return "$rc"
  if [ "$runner" = talos ]; then
    for q in "${rest[@]}"; do a+=(--for "$q"); done
    bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
      bash tests/run-tests.sh "${a[@]}" --strict --no-cache >> "$out" 2>&1; r=$?
    [ "$rc" -ne 0 ] || rc="$r"
    return "$rc"
  fi
  # The generic verify runner: a selectable file runs once per selector, the
  # selector after the file path; a Tests: line filter still appends to every run.
  # The files with no selector run together, in one invocation, as before.
  for q in "${rest[@]}"; do
    flags=(); pats=()
    while IFS=$'\t' read -r flag pat; do
      [ -n "$flag$pat" ] || continue
      flags+=("$flag"); pats+=("$pat")
    done <<EOF
$(_qa_case_select "$q")
EOF
    if [ "${#flags[@]}" -eq 0 ]; then whole+=("$q"); continue; fi
    i=0
    while [ "$i" -lt "${#flags[@]}" ]; do
      bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
        bash -c "$vline \"\$@\"" talos-qa "$q" "${flags[$i]}" "${pats[$i]}" ${filters[@]+"${filters[@]}"} >> "$out" 2>&1; r=$?
      [ "$rc" -ne 0 ] || rc="$r"
      i=$((i + 1))
    done
  done
  [ "${#whole[@]}" -gt 0 ] || return "$rc"
  bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
    bash -c "$vline \"\$@\"" talos-qa "${whole[@]}" ${filters[@]+"${filters[@]}"} >> "$out" 2>&1; r=$?
  [ "$rc" -ne 0 ] || rc="$r"
  return "$rc"
}

# _frozen_unfinished OUTFILE (#1411): true when the failed frozen run may not have
# judged the criteria:
#   - OUTFILE names no failed case, so nothing explains the exit;
#   - a (test)/(same)/(covered) criterion the frozen files hold has no result, or
#     none has a result at all. They hold it when it had a result in their run at
#     the red commit ($tmp/red.frozen); with no result there either, when their
#     source names it;
#   - a criterion has fewer result lines than in that red run: the run
#     stopped between two of them.
# For a (covered) name, a line under a Vitest file passing whole in OUTFILE is
# not owed (#1487): neither run counts it, and a name with no result here that
# has counted red lines, each under such a file, counts as judged and passing.
# A weakened-ack judges the reported failure, not later missing assertions.
# Reads the caller's spec, table, tmp, red and frozen_files. $2 holds the
# bounded list of named failures for the verdict.
_frozen_unfinished() {
  local map red_map src id kind st red_st key keys seg whole found=0
  # A pytest setup/teardown or collection error is not an older failing
  # assertion. A separate FAILED node cannot explain away an ERROR.
  LC_ALL=C grep -Eq '^[[:space:]]*ERROR([[:space:]]|$)' "$1" && return 0
  [ -n "$2" ] || return 0
  whole="$(_vitest_whole_files "$1")"
  map="$(cmd_map "$1" --spec "$spec")" || return 0
  red_map="$(cmd_map "$tmp/red.frozen" --spec "$spec")" || return 0
  # Held, not piped into grep: one that stops at its first match leaves the
  # writer to die of SIGPIPE, and pipefail would read the match as no match.
  src="$(_frozen_source)"
  while read -r id kind; do
    case "$kind" in
      test|same) keys="$id" ;;
      covered) keys="$(_covered_names "$(_covered_name "$spec" "$id")" "$tmp/head.out")" ;;
      *) continue ;;
    esac
    # A marker that lists names is judged name by name (#1400).
    while IFS= read -r key; do
      if [ "$kind" = covered ]; then
        st="$(_label_state "$key" "$1")"
        red_st="$(_label_state "$key" "$tmp/red.frozen")"
      else
        st="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$map")"
        red_st="$(awk -v i="$id" '$1 == i { print $2 }' <<<"$red_map")"
      fi
      case "$st" in
        fail|pass)
          found=1
          if [ "$kind" = covered ]; then
            [ "$(_label_state "$key" "$1" count "$whole")" -ge "$(_label_state "$key" "$tmp/red.frozen" count "$whole")" ] || return 0
          else
            [ "$(_result_count "$key" "$1")" -ge "$(_result_count "$key" "$tmp/red.frozen")" ] || return 0
          fi
          continue ;;
      esac
      # No result here. One at red says the frozen files hold the case, unless
      # it has counted lines at red and each sits under a Vitest file passing
      # whole here (retry lines alone vouch for nothing); only with none in
      # either run is their source searched.
      case "$red_st" in
        pass|fail)
          if [ "$kind" = covered ] && [ "$(_label_state "$key" "$tmp/red.frozen" count)" -gt 0 ] &&
            [ "$(_label_state "$key" "$tmp/red.frozen" count "$whole")" -eq 0 ]; then
            found=1; continue
          fi
          return 0 ;;
      esac
      if [ "$kind" = covered ]; then
        # A runner's path is seldom literal in source: its last segment, as a
        # whole word (a name that ends in `/` is kept whole).
        seg="${key// › / > }"; seg="${seg##* > }"; key="${seg##*/}"; key="${key:-$seg}"
        [ -n "$key" ] && grep -Fw -e "$key" -e "${key//_/ }" >/dev/null <<<"$src" && return 0
      else
        # The id anywhere in a line of code, also inside an identifier (TestAC2_x).
        grep -E "(^|[^A-Z0-9])$id([^0-9]|\$)" >/dev/null <<<"$src" && return 0
      fi
    done <<<"$keys"
  done <<<"$table"
  [ "$found" -eq 0 ]
}

# _result_count ID FILE (#1411): how many `ok`/`FAIL` lines of FILE (cmd_map's
# shapes) have a label that starts with ID and no further digit. For (test) and
# (same) ids; a (covered) name is counted by _label_state.
_result_count() {
  KEY="$1" awk '
    match($0, /^((FAIL)|(  )?ok)[ \t]+/) {
      s = substr($0, RLENGTH + 1)
      if (index(s, ENVIRON["KEY"]) == 1 && substr(s, length(ENVIRON["KEY"]) + 1, 1) !~ /[0-9]/) n++
    }
    END { print n + 0 }' "$2"
}

# _frozen_source (#1411): the red commit's version of the caller's frozen_files,
# without comment-only lines (a comment that names a criterion is no case).
_frozen_source() {
  local p
  for p in "${frozen_files[@]}"; do git show "$red:$p" 2>/dev/null; done \
    | grep -Ev '^[[:space:]]*(#|//|/\*|\*)'
}

# _frozen_failed_cases OUTFILE (#1411): the names of the failed cases in OUTFILE
# (a `FAIL  <name>` line, Go's `--- FAIL:`, Vitest's or Jest's cross, pytest's
# `FAILED <path>::<name>`), as data; nothing when it names none. A `FAILED` line
# needs that node id: unittest's `FAILED (failures=1)` names no case (#1709).
_frozen_failed_cases() {
  LC_ALL=C awk '
    {
      s = $0; sub(/^[ \t]+/, "", s)
      if (sub(/^--- FAIL: /, "", s)) sub(/ \([0-9.]+s\)$/, "", s)
      else if (s ~ /^FAILED +[^ ]+::[^ ]/) { sub(/^FAILED +/, "", s); sub(/ - .*$/, "", s) }
      else if (!sub(/^FAIL  +/, "", s) && !sub(/^(×|✕|✗|✘) +/, "", s)) next
      if (!seen[s]++) print s
    }' "$1" | cut -c1-200 | head -n 24 | sed 's/^/  /'
}

cmd_qa_run() {
  local issue="${1:-}" pr="${2:-}" base="" ack="" top _argv=("$@")
  [ $# -ge 2 ] || usage
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --base) base="${2:-}"; shift 2 || usage ;;
      --ack-changed) ack="${2:-}"; _ack_reason_ok "$ack" || usage; shift 2 || usage ;;
      *) usage ;;
    esac
  done
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  case "$pr" in ''|*[!0-9]*) usage ;; esac
  case "$base" in *[!A-Za-z0-9_./-]*) usage ;; esac

  top="$(git rev-parse --show-toplevel 2>/dev/null)" || { echo "pipeline-criteria: qa-run: not inside a git checkout" >&2; return 1; }
  cd "$top" || return 1

  if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
    # shellcheck source=pipeline-cfg-cache.sh
    . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
    _talos_on_exit '_qa_exit'
  else
    cfg() { :; }
    trap '_qa_exit' EXIT
  fi
  local vcs="$SCRIPT_DIR/pipeline-vcs.sh" tmp
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-qa-run.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: qa-run: no scratch directory" >&2; return 1; }
  if type _talos_on_exit >/dev/null 2>&1; then _talos_on_exit "rm -rf \"$tmp\""; fi
  # #1737: teardown never waits for a slot, so it runs before the claim. The
  # admitted run is told so, once: no test command it starts inherits that.
  local _torn="${TALOS_QA_TORN_DOWN:-}"
  unset TALOS_QA_TORN_DOWN
  if _slots_wanted; then
    local _c
    _QA_TEARDOWN=()
    while IFS= read -r _c; do [ -z "$_c" ] || _QA_TEARDOWN+=("$_c"); done <<EOF
$(cfg verify.teardown 2>/dev/null)
EOF
    _verify_base_set "$base"
    ( export TALOS_ADMISSION_HELD=verify; _qa_teardown )
    TALOS_QA_TORN_DOWN=1 _admitted qa-run "${_argv[@]}"
    return $?
  fi
  # The raw outputs of an earlier run of this PR are replaced (#751).
  _QA_RAW_SRC="$tmp"; _QA_RAW_DST="$top/.talos/qa-run-$pr"
  rm -rf "${_QA_RAW_DST:?}"
  _QA_READY=(); _QA_TEARDOWN=(); _QA_ENV_FAIL=""
  _qa_art_init "$tmp" "$top" "$pr" "$vcs"

  # 1. Let the sweeps find this working copy again once the PR is done (#240).
  #    Best effort: the main checkout is refused, a missing script is ignored.
  [ ! -f "$SCRIPT_DIR/pipeline-worktree.sh" ] \
    || bash "$SCRIPT_DIR/pipeline-worktree.sh" tag "$issue" >/dev/null 2>&1 || :

  # 2. A conflicting PR gets no CI run: stop before anything waits on one.
  local mg mg_rc
  mg="$(bash "$vcs" pr-mergeable "$pr" 2>/dev/null)"; mg_rc=$?
  if [ "$mg_rc" -eq 1 ] && [ "$mg" = CONFLICTING ]; then
    echo "qa-run: PR #$pr is CONFLICTING with its base; nothing ran"
    _qa_fail "PR conflicts with base; no CI run will be scheduled"
    return $?
  elif [ "$mg_rc" -ne 0 ]; then
    echo "qa-run: pr-mergeable did not answer for PR #$pr (exit $mg_rc); nothing ran"
    _qa_fail "mergeability unverified"
    return $?
  fi

  # 3. The PR at its head. Another worktree holding the PR branch (the
  #    developer's, under isolation: worktree) makes git refuse the named
  #    checkout: run detached at the PR's head SHA instead (#589).
  if ! bash "$vcs" checkout-pr "$pr" >/dev/null 2>"$tmp/checkout.err"; then
    local held_sha=""
    if grep -qE 'used by worktree|checked out at' "$tmp/checkout.err" 2>/dev/null; then
      held_sha="$(bash "$vcs" pr-head "$pr" 2>/dev/null)"
      if [[ "$held_sha" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
        git cat-file -e "$held_sha^{commit}" 2>/dev/null \
          || git fetch -q origin "$(bash "$vcs" pr-head-ref "$pr" 2>/dev/null)" >/dev/null 2>&1 || :
        _QA_HOME="$(git symbolic-ref -q --short HEAD 2>/dev/null || git rev-parse HEAD 2>/dev/null)"
        git checkout -q --detach "$held_sha" >/dev/null 2>&1 || { held_sha=""; _QA_HOME=""; }
      else
        held_sha=""
      fi
    fi
    if [ -z "$held_sha" ]; then
      echo "qa-run: checkout-pr $pr failed: $(head -c 200 "$tmp/checkout.err" | tr -cd '[:print:]')"
      _qa_fail "could not check out the PR"
      return $?
    fi
    echo "qa-run: PR #$pr's branch is held by another worktree; running detached at ${held_sha:0:8}"
  fi
  local head head8
  head="$(git rev-parse HEAD 2>/dev/null)" || { _qa_fail "no HEAD after checkout"; return $?; }
  head8="${head:0:8}"
  _QA_ART_HEAD="$head"

  # 4. The spec, its criteria table and its Tests: line, as data. A spec QA
  #    cannot use is a fault of the spec, not a finding on the PR (#610).
  local spec="$tmp/spec.md" table paths filters refused found spec_why suite_ids
  if ! _spec_usable "$issue" "$spec"; then
    printf 'qa-run: verdict BLOCKED spec: %s\n' "$spec_why"
    return 4
  fi
  local n_test n_same n_prose
  n_test="$(printf '%s\n' "$table" | awk '$2 == "test"' | wc -l | tr -d ' ')"
  n_same="$(printf '%s\n' "$table" | awk '$2 == "same"' | wc -l | tr -d ' ')"
  n_prose="$(printf '%s\n' "$table" | awk '$2 == "prose"' | wc -l | tr -d ' ')"

  # 5. No Tests: line on a usable spec: every criterion is prose.
  if [ "$found" -eq 0 ]; then
    printf '%s\n' "$table" | awk '{ printf "%s prose hand-checked\n", $1 }'
    _qa_unverifiable_line "$n_prose"
    printf 'qa-run: verdict PASS (prose only: %s criteria to hand-check; no tests to run)\n' "$n_prose"
    return 0
  fi

  # 6. Paths must be tracked files at the PR head.
  #    The `**Regression:**` files (#773) are held to the same rules.
  local p present=() missing=() reg_paths reg_refused reg_present=()
  _regression_line "$spec"
  if [ -n "$reg_refused" ]; then
    printf 'qa-run: verdict BLOCKED spec: Regression: line refused (%s)\n' "$reg_refused"
    return 4
  fi
  for p in ${paths[@]+"${paths[@]}"} ${reg_paths[@]+"${reg_paths[@]}"}; do
    if [ -d "$p" ]; then
      printf 'qa-run: verdict BLOCKED spec: Tests: path is a directory: %s\n' "$p"
      return 4
    fi
  done
  for p in ${paths[@]+"${paths[@]}"}; do
    if [ -f "$p" ] && git cat-file -e "$head:$p" 2>/dev/null; then present+=("$p"); else missing+=("$p"); fi
  done
  for p in ${reg_paths[@]+"${reg_paths[@]}"}; do
    if [ -f "$p" ] && git cat-file -e "$head:$p" 2>/dev/null; then reg_present+=("$p"); else missing+=("$p"); fi
  done
  for p in ${missing[@]+"${missing[@]}"}; do echo "qa-run: missing test file: $p"; done

  # 7. The runner. A Tests file that fits a verify.targeted_commands entry (#716)
  #    runs as that entry; the runner below is for the files that fit none.
  local runner vline runner_why label runner_rc=0 c
  _verify_base_set "$base"
  _tc_load
  _tc_origin
  while IFS= read -r c; do [ -z "$c" ] || _QA_READY+=("$c"); done <<EOF
$(cfg verify.ready 2>/dev/null)
EOF
  while IFS= read -r c; do [ -z "$c" ] || _QA_TEARDOWN+=("$c"); done <<EOF
$(cfg verify.teardown 2>/dev/null)
EOF
  _runner_pick . ${present[@]+"${present[@]}"} ${reg_present[@]+"${reg_present[@]}"} || runner_rc=$?
  case "$runner_rc" in
    4) printf 'qa-run: verdict BLOCKED spec: %s\n' "$runner_why"; return 4 ;;
    3)
      echo "qa-run: no tests/run-tests.sh and no test command in verify:"
      _qa_unverifiable_line "$n_prose"
      printf 'qa-run: verdict FAIL no usable test runner; hand-check the criteria and say so\n'
      return 3 ;;
  esac
  label="${runner:-targeted}"

  # verify.teardown (#1229): once per call, before the first verify.ready and
  # the head run; never again before the re-run, regression, red or frozen run.
  [ -n "$_torn" ] || _qa_teardown

  # The red commit, resolved before the head run: per-case selection (#1303) needs
  # its merge-base to tell the cases this branch added from the ones that predate
  # it, and the head run is the first run that needs it. Read-only; step 9 still
  # looks at the tree the head run leaves behind.
  local note="" bref mb red="" red8="" red_why="" red_tests="" frozen_files=() frozen_rc=0
  [ "${#present[@]}" -eq 0 ] || _red_commit "$head" "$base"

  # 8. Head run.
  : > "$tmp/head.out"; : > "$tmp/red.out"
  local head_rc=0
  if [ "${#present[@]}" -gt 0 ]; then
    _qa_art_begin
    _qa_pc_arm "$head"
    _qa_exec "$tmp/head.out" "${present[@]}"; head_rc=$?
    [ -z "$_QA_ENV_FAIL" ] || { _qa_env_blocked; return $?; }
    _qa_art_collect
  fi
  # A failing head run is run once more (#717): the same present Tests files, at
  # the head, before the red run checks anything out. The combined head output
  # has no id-to-file map, so it is the whole set, not one file.
  local rerun_rc=0 rerun_ran=0
  if [ "$head_rc" -ne 0 ] && [ "${#present[@]}" -gt 0 ]; then
    : > "$tmp/rerun.out"
    _qa_exec "$tmp/rerun.out" "${present[@]}"; rerun_rc=$?
    [ -z "$_QA_ENV_FAIL" ] || { _qa_env_blocked; return $?; }
    rerun_ran=1
  fi
  # The **Regression:** files (#773), whole, at the head and apart from the Tests
  # run. Nothing from this output reaches the report: a pass is no evidence for a
  # criterion; a non-zero exit fails the gate below. Never per-case selected: this
  # is the whole file's behaviour, and its cases are not this issue's (#1303).
  _qa_pc_disarm
  local reg_rc=0
  if [ "${#reg_present[@]}" -gt 0 ]; then
    : > "$tmp/regression.out"
    _qa_exec "$tmp/regression.out" "${reg_present[@]}"; reg_rc=$?
    [ -z "$_QA_ENV_FAIL" ] || { _qa_env_blocked; return $?; }
  fi

  # 9. Red run: the first commit after the merge-base when its own change is
  #    tests-only, else the fallback red tree (#1153). _red_commit ran above,
  #    before the head run (#1303); the tree it left is checked here.
  if [ "${#present[@]}" -eq 0 ]; then
    note="no test file to run; red proof skipped"
  elif [ -z "$red" ]; then
    note="$red_why; red proof skipped"
  elif [ -n "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]; then
    note="the head run left tracked files modified; red proof skipped"
    red=""
  elif [ -n "$red_why" ]; then
    note="$red_why; red proof from $red8"
  fi
  if [ -n "$red" ]; then
    local at_red=()
    for p in "${present[@]}"; do
      git cat-file -e "$(_red_rev "$p"):$p" 2>/dev/null && at_red+=("$p")
    done
    if [ "${#at_red[@]}" -eq 0 ]; then
      note="no test file exists at the red commit $red8; red proof skipped"
    else
      _QA_ORIG="$(git symbolic-ref -q --short HEAD 2>/dev/null || git rev-parse HEAD)"
      # The files the PR changed since the red commit are the frozen run's. The
      # fallback tree (red_tests) holds the head's tests: nothing to freeze. They
      # run apart at red, so their result lines there can be counted (#1411).
      local changed=() unchanged=()
      for p in "${at_red[@]}"; do
        if [ -n "$red_tests" ] || git diff --quiet "$red" HEAD -- "$p" 2>/dev/null; then unchanged+=("$p")
        else changed+=("$p")
        fi
      done
      if git checkout -q --detach "$red" >/dev/null 2>"$tmp/ready.out"; then
        _QA_MOVED=1
        _red_overlay . "$tmp/overlay.list" 2>"$tmp/ready.out" || { _qa_no_red_tree $?; return $?; }
        _qa_pc_arm "${red_tests:-$red}"
        [ "${#unchanged[@]}" -eq 0 ] || _qa_exec "$tmp/red.out" "${unchanged[@]}"
        if [ -z "$_QA_ENV_FAIL" ] && [ "${#changed[@]}" -gt 0 ]; then
          _qa_exec "$tmp/red.frozen" "${changed[@]}"
          cat "$tmp/red.frozen" >> "$tmp/red.out"
        fi
        _qa_pc_disarm
        [ -z "$_QA_ENV_FAIL" ] || { _qa_env_blocked; return $?; }
        _qa_restore || { _qa_fail "could not return to $_QA_ORIG after the red run$(_qa_left_modified)"; return $?; }
        # The frozen run (#714): the red commit's version of each Tests file the
        # PR changed since, against the head code. The head versions go back on
        # every path out (_qa_exit covers an interrupt).
        frozen_files=(${changed[@]+"${changed[@]}"})
        if [ "${#frozen_files[@]}" -gt 0 ]; then
          : > "$tmp/frozen.out"
          _QA_FROZEN=("${frozen_files[@]}")
          if git checkout -q "$red" -- "${frozen_files[@]}" >/dev/null 2>&1; then
            _qa_pc_arm "$red"
            _qa_exec "$tmp/frozen.out" "${frozen_files[@]}"; frozen_rc=$?
            _qa_pc_disarm
            [ -z "$_QA_ENV_FAIL" ] || { _qa_env_blocked; return $?; }
          else
            frozen_rc=-1
          fi
          _qa_restore_frozen
          if [ -n "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]; then
            _qa_fail "could not restore the head test files after the frozen run"
            return $?
          fi
          [ "$frozen_rc" -ge 0 ] || { _qa_fail "could not check out the red commit's test files for the frozen run"; return $?; }
        fi
      else
        local tree_rc=$?
        [ -z "$red_tests" ] || { _qa_no_red_tree "$tree_rc"; return $?; }
        note="could not check out the red commit $red8; red proof skipped"
      fi
    fi
  fi

  # 10. The report.
  local lines rep_rc=0 n_fail
  local tests_s=""
  for p in ${present[@]+"${present[@]}"}; do tests_s="${tests_s:+$tests_s }$p"; done
  echo "qa-run: issue #$issue PR #$pr head $head8 red ${red8:-none} runner $label tests ${tests_s:-none}"
  [ -z "$note" ] || echo "note: $note"
  local rep_args=(--spec "$spec" --red "$tmp/red.out" --head "$tmp/head.out" --red-sha "${red8:-$head8}")
  for p in ${frozen_files[@]+"${frozen_files[@]}"}; do
    printf 'note: frozen run: %s differs from red commit %s\n' "$p" "$red8"
  done
  [ "${#frozen_files[@]}" -eq 0 ] || rep_args+=(--frozen "$tmp/frozen.out")
  [ "$rerun_ran" -eq 0 ] || rep_args+=(--rerun "$tmp/rerun.out")
  [ -z "$ack" ] || rep_args+=(--ack-changed "$ack")
  lines="$(cmd_report "${rep_args[@]}")"; rep_rc=$?
  printf '%s\n' "$lines"
  # The driver's spec-fault check reads these lines, not QA's prose (#678).
  [ -z "${TALOS_QA_RESULTS:-}" ] || printf '%s\n' "$lines" > "$TALOS_QA_RESULTS" 2>/dev/null || :
  n_fail="$(printf '%s\n' "$lines" | grep -cE '^AC[0-9]+ FAIL ')"
  if [ "$n_fail" -gt 0 ] || [ "$head_rc" -ne 0 ] || [ "${#missing[@]}" -gt 0 ]; then
    if grep -qE '^FAIL' "$tmp/head.out" 2>/dev/null; then
      echo "head run failures (test output, data):"
      grep -E -A2 '^FAIL' "$tmp/head.out" | cut -c1-200 | head -n 24 | sed 's/^/  /'
    fi
  fi
  if [ "$reg_rc" -ne 0 ] && grep -qE '^FAIL' "$tmp/regression.out" 2>/dev/null; then
    echo "regression run failures (test output, data):"
    grep -E -A2 '^FAIL' "$tmp/regression.out" | cut -c1-200 | head -n 24 | sed 's/^/  /'
  fi
  # The frozen failure is always shown (#714), also when --ack-changed lets it pass.
  if [ "${#frozen_files[@]}" -gt 0 ] && grep -q 'weakened' <<<"$lines" && grep -qE '^FAIL' "$tmp/frozen.out" 2>/dev/null; then
    echo "frozen run failures (test output, data):"
    grep -E -A2 '^FAIL' "$tmp/frozen.out" | cut -c1-200 | head -n 24 | sed 's/^/  /'
  fi
  local why="" n_flaky
  n_flaky="$(printf '%s\n' "$lines" | grep -cE '^AC[0-9]+ FAIL flaky ')"
  [ "$n_fail" -eq 0 ] || why="$n_fail test criteria FAIL"
  [ "$n_flaky" -eq 0 ] || why="$why ($n_flaky flaky)"
  # A frozen run that failed fails QA only when it may hide a criterion (#1411);
  # otherwise only older cases failed, which are named, not judged.
  if [ "${#frozen_files[@]}" -gt 0 ] && [ "$frozen_rc" -ne 0 ] && ! grep -qE '^AC[0-9]+ FAIL weakened' <<<"$lines"; then
    local failed_cases
    failed_cases="$(_frozen_failed_cases "$tmp/frozen.out")"
    if _frozen_unfinished "$tmp/frozen.out" "$failed_cases"; then
      why="${why:+$why; }frozen run exited $frozen_rc"
      if [ -n "$failed_cases" ]; then
        printf 'incomplete frozen run: failed cases (test output, data):\n%s\n' "$failed_cases"
      fi
    elif ! grep -q 'weakened' <<<"$lines"; then
      printf 'note: frozen run: exited %s with every criterion passing; older cases that failed (test output, data):\n' "$frozen_rc"
      printf '%s\n' "$failed_cases"
    fi
  fi
  [ "${#missing[@]}" -eq 0 ] || why="${why:+$why; }${#missing[@]} test file(s) missing"
  # A head run that failed only by a flake (the re-run was clean) is already named.
  [ "$head_rc" -eq 0 ] || [ "${#present[@]}" -eq 0 ] || { [ "$n_flaky" -gt 0 ] && [ "$rerun_rc" -eq 0 ]; } \
    || why="${why:+$why; }head run exited $head_rc"
  [ "$reg_rc" -eq 0 ] || why="${why:+$why; }regression run exited $reg_rc"
  [ "$rep_rc" -eq 0 ] || [ -n "$why" ] || why="report failed"
  if [ -n "$why" ]; then
    _qa_fail "$why"
    return $?
  fi
  # The optional e2e step (#717): verify.e2e is repo config, run once at the
  # head, only on an otherwise green verdict that had tests to run.
  local e2e e2e_rc=0 e2e_s=""
  e2e="$(cfg verify.e2e 2>/dev/null)"
  if [ -n "$e2e" ] && [ "${#present[@]}" -gt 0 ]; then
    _qa_art_begin
    bash "$SCRIPT_DIR/pipeline-verify.sh" --issue "$issue" --worktree "$top" ${_VERIFY_BASE[@]+"${_VERIFY_BASE[@]}"} -- \
      bash -c "$e2e" > "$tmp/e2e.out" 2>&1; e2e_rc=$?
    _qa_art_collect
    if [ "$e2e_rc" -ne 0 ]; then
      echo "e2e failure output (data):"
      tail -n 24 "$tmp/e2e.out" | cut -c1-200 | sed 's/^/  /'
      _qa_fail "e2e exited $e2e_rc"
      return $?
    fi
    echo "qa-run: e2e ok"
    e2e_s=" e2e ok"
  fi
  _qa_art_attach
  if [ -n "$_QA_WALK_REFUSE" ]; then
    _qa_fail "work video not attached ($_QA_WALK_REFUSE)"
    return $?
  fi
  _qa_unverifiable_line "$n_prose"
  printf 'qa-run: verdict PASS (%s test criteria green,%s %s prose to hand-check)%s\n' "$n_test" "$([ "$n_same" -eq 0 ] || printf ' %s same,' "$n_same")" "$n_prose" "$e2e_s"
  return 0
}

# _lc_tail FILE: the last lines of a run's output, as data.
_lc_tail() {
  echo "test output (data):"
  tail -n 30 "$1" 2>/dev/null | tr -d '\000-\010\013-\037\177' | cut -c1-200 | sed 's/^/  /'
}

# label-check ISSUE: qa-run's head run and map, for the developer, before a PR or
# a review is paid for. It judges only what the runner printed.
cmd_label_check() {
  local issue="${1:-}" top tmp
  [ $# -eq 1 ] || usage
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  top="$(git rev-parse --show-toplevel 2>/dev/null)" || { echo "pipeline-criteria: label-check: not inside a git checkout" >&2; return 1; }
  cd "$top" || return 1
  _VERB=label-check
  if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
    # shellcheck source=pipeline-cfg-cache.sh
    . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
  else
    cfg() { :; }
  fi
  if _slots_wanted; then _admitted label-check "$issue"; return $?; fi
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-label-check.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: label-check: no scratch directory" >&2; return 1; }
  if type _talos_on_exit >/dev/null 2>&1; then _talos_on_exit "rm -rf \"$tmp\""; fi
  _verify_base_set

  local spec="$tmp/spec.md" table paths filters refused found spec_why suite_ids
  if ! _spec_usable "$issue" "$spec"; then
    printf 'label-check: BLOCKED spec: %s\n' "$spec_why"
    return 4
  fi
  grep -Eq ' (test|same)$' <<<"$table" || { echo "label-check: skipped no (test) or (same) criteria"; return 0; }

  # QA judges the commit: a Tests file that is not in it would prove nothing.
  local p present=() n_bad=0
  for p in ${paths[@]+"${paths[@]}"}; do
    if [ -d "$p" ]; then
      printf 'label-check: BLOCKED spec: Tests: path is a directory: %s\n' "$p"
      return 4
    elif [ ! -f "$p" ] || ! git cat-file -e "HEAD:$p" 2>/dev/null; then
      echo "label-check: missing at HEAD: $p"; n_bad=$((n_bad + 1))
    elif ! git --literal-pathspecs diff --quiet HEAD -- "$p" 2>/dev/null; then
      echo "label-check: uncommitted changes: $p"; n_bad=$((n_bad + 1))
    else
      present+=("$p")
    fi
  done
  if [ "$n_bad" -gt 0 ]; then
    echo "label-check: FAIL $n_bad test file(s) missing or uncommitted; nothing ran"
    return 1
  fi

  local runner vline runner_why runner_rc=0 c
  _tc_load
  _QA_READY=(); _QA_ENV_FAIL=""
  while IFS= read -r c; do [ -z "$c" ] || _QA_READY+=("$c"); done <<EOF
$(cfg verify.ready 2>/dev/null)
EOF
  _runner_pick . ${present[@]+"${present[@]}"} || runner_rc=$?
  case "$runner_rc" in
    4) printf 'label-check: BLOCKED spec: %s\n' "$runner_why"; return 4 ;;
    3) echo "label-check: no tests/run-tests.sh and no test command in verify:"; return 3 ;;
  esac

  local bref mb run_rc=0 map id st n_miss=0 n_fail=0
  _merge_base_of HEAD
  _qa_pc_arm HEAD
  _qa_exec "$tmp/head.out" ${present[@]+"${present[@]}"} || run_rc=$?
  _qa_pc_disarm
  if [ -n "$_QA_ENV_FAIL" ]; then
    printf 'label-check: BLOCKED environment: %s\n' "$_QA_ENV_FAIL"
    _lc_tail "$tmp/ready.out"
    return 5
  fi
  map="$(cmd_map "$tmp/head.out" --spec "$spec")" && [ -n "$map" ] \
    || { echo "label-check: FAIL could not map the test output"; return 1; }
  while read -r id st; do
    case "$st" in
      pass) ;;
      missing) echo "missing-label $id"; n_miss=$((n_miss + 1)) ;;
      *) echo "failed $id"; n_fail=$((n_fail + 1)) ;;
    esac
  done <<<"$map"
  if [ "$n_miss" -gt 0 ]; then
    for p in ${present[@]+"${present[@]}"}; do
      if _tc_pick "$p" && [ -n "${TC_PASS[$TC_SEL]}" ]; then
        printf 'label-check: %s: a passing line must match %s ({n} is the criterion number)\n' "$p" "${TC_PASS[$TC_SEL]}"
      else
        printf 'label-check: %s: a passing line must start with: ok  AC<n>\n' "$p"
      fi
    done
  fi
  [ "$run_rc" -eq 0 ] || _lc_tail "$tmp/head.out"
  if [ "$n_miss" -gt 0 ]; then
    echo "label-check: GAP $n_miss"
    return 1
  elif [ "$n_fail" -gt 0 ] || [ "$run_rc" -ne 0 ]; then
    echo "label-check: FAIL $n_fail criteria failed, run exited $run_rc"
    return 1
  fi
  echo "label-check: ok"
}

# The throwaway worktree of red-check's red commit (removed on every path out).
_RC_HOME=""
_RC_WT=""
_rc_exit() {
  [ -n "$_RC_WT" ] || return 0
  git -C "$_RC_HOME" worktree remove --force "$_RC_WT" >/dev/null 2>&1 || :
  git -C "$_RC_HOME" worktree prune >/dev/null 2>&1 || :
  _RC_WT=""
}

# _rc_label_re ID: the ERE for a label of ID, the placement parse: the id first
# in a quoted string or after ok/FAIL.
_rc_label_re() { printf '%s' "([\"']|(ok|FAIL)[[:space:]]+)$1([^A-Za-z0-9_]|\$)"; }

# _rc_diff ARG...: a `git diff` whose output is parsed -- the user's external
# diff, textconv, color and inter-hunk context settings are turned off.
_rc_diff() { git diff --no-ext-diff --no-textconv --no-color --inter-hunk-context=0 "$@" 2>/dev/null; }

# _rc_scope_lines MB PATH REV (#1303): the lines of PATH that are *in scope* for
# this branch -- the lines it adds or changes. MB is the merge-base (empty: no
# base to compare with), REV the commit whose version is read (empty: the working
# tree). The `+` lines of `git diff MB..REV` without their leading `+`; a file
# with no MB or absent at MB is all its own, so every line counts.
_rc_scope_lines() {
  local mb_="$1" p="$2" rev="${3:-}"
  if [ -z "$mb_" ] || ! git cat-file -e "$mb_:$p" 2>/dev/null; then
    if [ -n "$rev" ]; then git show "$rev:$p" 2>/dev/null; else cat "$p" 2>/dev/null; fi
    return 0
  fi
  _rc_diff "$mb_" ${rev:+"$rev"} -- "$p" | awk '/^\+\+\+/{next} /^\+/{print substr($0,2)}'
}

# _rc_scope_ids MB PATH REV: the AC ids labelled on those in-scope lines, in the
# order they appear, deduplicated. The same label rule as _rc_label_re.
_rc_scope_ids() {
  _rc_scope_lines "$1" "$2" "$3" \
    | grep -oE "$(_rc_label_re 'AC[0-9]+')" \
    | grep -oE 'AC[0-9]+' | awk '!seen[$0]++'
}

# _rc_scope_linenos MB PATH REV (#1303): the 1-based line numbers, in REV's version
# of PATH, of the in-scope lines (_rc_scope_lines) -- the new-side line each `+` of
# `git diff -U0` lands on. Prints nothing when every line is in scope (no MB, or
# PATH absent at MB), which callers read as "whole file".
_rc_scope_linenos() {
  local mb_="$1" p="$2" rev="${3:-}"
  if [ -z "$mb_" ] || ! git cat-file -e "$mb_:$p" 2>/dev/null; then
    return 0
  fi
  _rc_diff -U0 "$mb_" ${rev:+"$rev"} -- "$p" | awk '/^@@/{split($3,h,","); n=substr(h[1],2)+0; next} /^\+\+\+/{next} /^\+/{print n++; next}'
}

# _rc_collisions (#1303): one `id-collision AC<n> file=<f>` per file for every
# (test)/(same) criterion whose id is in scope -- a label line the red commit adds
# or changes (_red_commit/_red_rev, see _rc_scope_lines) -- in two or more `Tests:`
# files. A merge-base label this branch leaves untouched is out of scope and never
# collides: a criterion is a case inside the feature's existing test. Pure text,
# one diff per file.
_rc_collisions() {
  local id p i n_scope scope_lab=()
  local scope=()
  for p in ${paths[@]+"${paths[@]}"}; do
    scope+=("$(_rc_scope_ids "$mb" "$p" "$(_red_rev "$p")")")
  done
  for id in $(printf '%s\n' "$table" | awk '$2 == "test" || $2 == "same" { print $1 }'); do
    n_scope=0; i=0
    scope_lab=()
    for p in ${paths[@]+"${paths[@]}"}; do
      scope_lab+=(0)
      if grep -qxF "$id" <<<"${scope[$i]}"; then scope_lab[$i]=1; n_scope=$((n_scope + 1)); fi
      i=$((i + 1))
    done
    [ "$n_scope" -ge 2 ] || continue
    i=0
    for p in ${paths[@]+"${paths[@]}"}; do
      [ "${scope_lab[$i]}" -eq 1 ] && printf 'id-collision %s file=%s\n' "$id" "$p"
      i=$((i + 1))
    done
  done
}

# _rc_no_tree RC: red-check has no tree for its red run. For a real red commit that
# is `skipped`, exit 0. A fallback tree that cannot be built (#1153) is a fault,
# never a skip: exit 1 with no MISMATCH line, which the driver relays; qa-run, the
# gate, blocks on the same fault.
_rc_no_tree() {
  if [ -n "$red_tests" ]; then
    echo "red-check: FAIL could not build the fallback red tree $red8 (git exited $1)"
    return 1
  fi
  echo "red-check: skipped could not check out the red commit $red8"
}

# red-check ISSUE [REF] (#747): each criterion's kind against its state at the
# red commit (or the fallback red tree, #1153), in a throwaway worktree (the
# caller's checkout is never touched).
cmd_red_check() {
  local issue="${1:-}" ref="${2:-HEAD}" home sha tmp
  [ $# -ge 1 ] && [ $# -le 2 ] || usage
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  case "$ref" in ''|-*|*[!A-Za-z0-9_./~^@{}-]*) usage ;; esac

  home="$(git rev-parse --show-toplevel 2>/dev/null)" || { echo "pipeline-criteria: red-check: not inside a git checkout" >&2; return 1; }
  cd "$home" || return 1
  _VERB=red-check
  if [ -f "$SCRIPT_DIR/pipeline-cfg-cache.sh" ]; then
    # shellcheck source=pipeline-cfg-cache.sh
    . "$SCRIPT_DIR/pipeline-cfg-cache.sh"
    _talos_on_exit '_rc_exit'
  else
    cfg() { :; }
    trap '_rc_exit' EXIT
  fi
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-red-check.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: red-check: no scratch directory" >&2; return 1; }
  if type _talos_on_exit >/dev/null 2>&1; then _talos_on_exit "rm -rf \"$tmp\""; fi
  if _slots_wanted; then _admitted red-check "$@"; return $?; fi
  _verify_base_set

  # 1. The spec, as data; what there is to check.
  local spec="$tmp/spec.md" table paths filters refused found spec_why suite_ids n_test
  if ! _spec_usable "$issue" "$spec"; then
    printf 'red-check: BLOCKED spec: %s\n' "$spec_why"
    return 4
  fi
  n_test="$(printf '%s\n' "$table" | awk '$2 == "test" || $2 == "same"' | wc -l | tr -d ' ')"
  if [ "$found" -eq 0 ]; then echo "red-check: skipped no Tests: line (prose-only spec)"; return 0; fi
  if [ "$n_test" -eq 0 ]; then echo "red-check: skipped no test criteria"; return 0; fi

  # 2. The red commit of REF.
  sha="$(git rev-parse --verify -q "$ref^{commit}" 2>/dev/null)"
  if [ -z "$sha" ] && [[ "$ref" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
    git fetch -q origin "$ref" >/dev/null 2>&1 || :
    sha="$(git rev-parse --verify -q "$ref^{commit}" 2>/dev/null)"
  fi
  [ -n "$sha" ] || { echo "pipeline-criteria: red-check: cannot resolve $ref" >&2; return 1; }
  local bref mb red red8 red_why red_tests p
  _red_commit "$sha" ""
  if [ -z "$red" ]; then echo "red-check: skipped $red_why"; return 0; fi
  local at_red=()
  for p in ${paths[@]+"${paths[@]}"}; do
    git cat-file -e "$(_red_rev "$p"):$p" 2>/dev/null && at_red+=("$p")
  done
  if [ "${#at_red[@]}" -eq 0 ]; then echo "red-check: skipped no test file exists at the red commit $red8"; return 0; fi

  # 3. The id collisions (text), then the red run in a detached worktree.
  # #1303: a collision is a scope question only -- the id the branch adds or
  # changes in two Tests files. #773's droppable shape (a pre-existing file that
  # labels the id beside a file the branch adds) is no finding at all: the
  # pre-existing label is out of scope, both files run and each case is judged.
  local out="" cols n_col=0 n_mis=0 line
  out="$(_rc_collisions)"
  cols="$(printf '%s\n' "$out" | grep '^id-collision ')"
  [ -z "$cols" ] || n_col="$(printf '%s\n' "$cols" | wc -l | tr -d ' ')"
  local runner vline runner_why runner_rc=0 top="$tmp/wt"
  git worktree add -q --detach "$top" "$red" >/dev/null 2>&1 || { _rc_no_tree $?; return $?; }
  _RC_HOME="$home"; _RC_WT="$top"
  _red_overlay "$top" "$tmp/overlay.list" 2>/dev/null || { _rc_no_tree $?; return $?; }
  _tc_load
  _runner_pick "$top" "${at_red[@]}" || runner_rc=$?
  case "$runner_rc" in
    4) printf 'red-check: BLOCKED spec: %s\n' "$runner_why"; return 4 ;;
    3) echo "red-check: no tests/run-tests.sh and no test command in verify:"; return 3 ;;
  esac
  : > "$tmp/red.out"
  _qa_pc_arm "${red_tests:-$red}"
  ( cd "$top" && _qa_exec "$tmp/red.out" "${at_red[@]}" ) >/dev/null 2>&1 || :
  _qa_pc_disarm
  _rc_exit

  # 4. Each (test) that passed at red and each (same) that failed there.
  local id st kind mis=""
  while read -r id st; do
    kind="$(printf '%s\n' "$table" | awk -v i="$id" '$1 == i { print $2 }')"
    if [ "$kind" = test ] && [ "$st" = pass ]; then mis="${mis}kind-mismatch $id want=same"$'\n'; n_mis=$((n_mis + 1))
    elif [ "$kind" = same ] && [ "$st" = fail ]; then mis="${mis}kind-mismatch $id want=test"$'\n'; n_mis=$((n_mis + 1)); fi
  done <<EOF
$(cmd_map "$tmp/red.out" --spec "$spec")
EOF
  [ -z "$mis" ] || printf '%s' "$mis"
  [ -z "$cols" ] || printf '%s\n' "$cols"
  if [ "$n_col" -gt 0 ]; then echo "red-check: COLLISION $n_col"; return 4; fi
  if [ "$n_mis" -gt 0 ]; then echo "red-check: MISMATCH $n_mis"; return 1; fi
  echo "red-check: ok"
}

# The spec text on argv[1] with the red-check findings on stdin applied: each
# `kind-mismatch AC<n> want=same|test` flips the final kind marker of that
# criterion's checklist line. The spec's leading `**PM spec:**` is followed by a
# line saying the driver revised it. Every other byte is unchanged. Exit 1 when no
# finding is given or a listed criterion is not a flippable line of the spec.
# A spec with no `AC<n>` ids numbers its checklist lines by position (#954).
# #1303: `to-prose` and `drop-file` (#773) are gone with the drop rule they served.
_REVISE_PY='
import re, sys
text = open(sys.argv[1], encoding="utf-8", newline="").read()
want, order = {}, []
for ln in sys.stdin:
    ln = ln.strip()
    m = re.match(r"^kind-mismatch (AC[0-9]+) want=(same|test)$", ln)
    if m and m.group(1) not in want:
        want[m.group(1)] = m.group(2)
        order.append(m.group(1))
if not want:
    sys.stderr.write("revise-spec: no finding to apply\n")
    sys.exit(1)
done = set()
lines = text.split("\n")
# The ids and kind markers exactly as `ids` reads them (the shared parse_criteria):
# the explicit AC<n> of a checklist line when any line has one; else (a body spec) the
# 1-based position, an unmarked line (test). The marker is the one after the id.
rows, positional = parse_criteria(lines)
for aid, mkind, i, start, end in rows:
    ln = lines[i]
    if aid not in want or aid in done:
        continue
    if start < 0:
        # Only a positional line may lack a marker: it is read as (test), and the
        # flip inserts the new marker right after the checkbox.
        if not positional or want[aid] != "same":
            continue
        new = "(same: green at the red commit, found by red-check)"
        at = _BOX.match(ln).end()
        lines[i] = ln[:at] + new + " " + ln[at:]
        done.add(aid)
        continue
    if end < 0:
        continue
    # (test) is flipped to (same), (same...) to (test); anything else is not a kind to flip.
    if mkind != ("test" if want[aid] == "same" else "same"):
        continue
    new = "(same: green at the red commit, found by red-check)" if want[aid] == "same" else "(test)"
    lines[i] = ln[:start] + new + ln[end:]
    done.add(aid)
if len(done) != len(order):
    sys.stderr.write("revise-spec: not a flippable criterion line: " + " ".join(a for a in order if a not in done) + "\n")
    sys.exit(1)
text = "\n".join(lines)
why = ", ".join(("%s is (same) (green at the red commit)" if want[a] == "same" else "%s is (test) (red at the red commit)") % a for a in order)
lead = "**PM spec:**"
note = lead + " revised by the driver after red-check: " + why + "\n\n"
# The header is the `**PM spec:**` line of the spec itself, one of its first two non-blank
# lines (as the spec reader vets it, #645); the same text mid-prose (in backticks, in a
# bullet) is not the header (#956), and then the note leads the unchanged spec.
at, pos, seen = -1, 0, 0
for ln in text.split("\n"):
    if ln.strip():
        seen += 1
        if seen > 2:
            break
        if ln.lstrip().startswith(lead):
            at = pos + len(ln) - len(ln.lstrip())
            break
    pos += len(ln) + 1
if at < 0:
    sys.stdout.write(note + text)
else:
    rest = text[at + len(lead):].lstrip(" \t")
    if rest.startswith("\n"):
        rest = rest[1:]
    sys.stdout.write(text[:at] + note + rest)
'

# revise-spec ISSUE (#747): the issue's spec with the red-check findings on
# stdin applied (see _REVISE_PY); the new spec comment on stdout. Reads only.
cmd_revise_spec() {
  local issue="${1:-}" tmp rc=0
  [ $# -eq 1 ] || usage
  case "$issue" in ''|*[!0-9]*) usage ;; esac
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/talos-revise-spec.XXXXXX")" && [ -d "$tmp" ] \
    || { echo "pipeline-criteria: revise-spec: no scratch directory" >&2; return 5; }
  if bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$issue" --spec 2>/dev/null | python3 -I -c "$_QA_SPEC_PY" > "$tmp/spec.md" && [ -s "$tmp/spec.md" ]; then
    python3 -I -c "$_KIND_PY$_REVISE_PY" "$tmp/spec.md" || rc=$?
  else
    echo "pipeline-criteria: revise-spec: spec unreadable for issue #$issue" >&2; rc=5
  fi
  rm -rf "${tmp:?}"
  return "$rc"
}

# test-footprint PR (#1305): the PR diff's test footprint for the reviewer
# (#1301). The diff is read through pipeline-vcs.sh diff-pr, never a checkout;
# the verb only counts and lists -- the reviewer judges hygiene from the
# output and the diff.
cmd_test_footprint() {
  local pr="${1:-}" tmp rc=0
  [ $# -eq 1 ] || usage
  case "$pr" in ''|*[!0-9]*) usage ;; esac
  tmp="$(mktemp "${TMPDIR:-/tmp}/talos-footprint.XXXXXX")" \
    || { echo "pipeline-criteria: test-footprint: no scratch file" >&2; return 5; }
  if ! bash "$SCRIPT_DIR/pipeline-vcs.sh" diff-pr "$pr" > "$tmp"; then
    echo "pipeline-criteria: test-footprint: diff unreadable for PR #$pr" >&2
    rm -f "$tmp"
    return 1
  fi
  python3 -I "$SCRIPT_DIR/pipeline_footprint.py" < "$tmp" || rc=$?
  rm -f "$tmp"
  return "$rc"
}

# test-budget PR (#1374): the PR diff judged against tests.budget. The diff is
# the one test-footprint reads; the rules are pipeline_test_budget.py's. No LLM.
cmd_test_budget() {
  local pr="${1:-}" tmp rc=0 ratio files funcs specs journeys free top bref mb
  [ $# -eq 1 ] || usage
  tmp="$(mktemp "${TMPDIR:-/tmp}/talos-budget.XXXXXX")" \
    || { echo "pipeline-criteria: test-budget: no scratch file" >&2; return 5; }
  if [ "$pr" = "--branch" ]; then
    # #1405: judge the current checkout against its merge-base with the base
    # branch, with a local git diff (staged and committed changes), for the
    # developer to run before opening the PR. No provider call.
    top="$(git rev-parse --show-toplevel 2>/dev/null)" || top="$(pwd)"
    if ! ( cd "$top" || exit 1
           _merge_base_of HEAD "$(bash "$SCRIPT_DIR/pipeline-config.sh" base_branch 2>/dev/null)"
           [ -n "$mb" ] || { echo "pipeline-criteria: test-budget: --branch: no merge-base with $bref to judge against" >&2; exit 5; }
           git diff --cached --no-color --no-ext-diff --no-textconv "$mb" ) > "$tmp"; then
      rm -f "$tmp"
      return 5
    fi
  else
    case "$pr" in ''|*[!0-9]*) usage ;; esac
    bash "$SCRIPT_DIR/pipeline-vcs.sh" diff-pr "$pr" --git > "$tmp" || rc=$?
    if [ "$rc" -ne 0 ]; then
      echo "pipeline-criteria: test-budget: diff unreadable for PR #$pr" >&2
      rm -f "$tmp"
      # 7 is the rate limit (#1004): the caller waits.
      [ "$rc" -eq 7 ] && return 7
      return 5
    fi
  fi
  if ! {
    ratio="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.budget.max_test_to_prod_ratio)" &&
    free="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.budget.free_test_lines 2>/dev/null)" &&
    files="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.budget.forbid_ticket_named_files 2>/dev/null)" &&
    funcs="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.budget.forbid_ticket_named_funcs 2>/dev/null)" &&
    specs="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.budget.browser_specs_only_for_journeys 2>/dev/null)" &&
    journeys="$(bash "$SCRIPT_DIR/pipeline-config.sh" tests.e2e_journeys 2>/dev/null)"
  }; then
    rm -f "$tmp"
    return 5
  fi
  TALOS_BUDGET_RATIO="$ratio" TALOS_BUDGET_FREE="$free" TALOS_BUDGET_FILES="$files" TALOS_BUDGET_FUNCS="$funcs" \
    TALOS_BUDGET_SPECS="$specs" TALOS_BUDGET_JOURNEYS="$journeys" \
    python3 -I "$SCRIPT_DIR/pipeline_test_budget.py" < "$tmp" || rc=$?
  rm -f "$tmp"
  return "$rc"
}

# _AUDIT_OPEN_PY (#1311): reads the `pipeline-vcs.sh list-issues` JSON array on
# stdin and prints `target<TAB>issue number` for every open issue carrying a
# test-audit dedup marker as a whole line of its body. Input that is not a JSON
# array -- unparsable, empty, or a valid JSON value of another shape -- exits
# non-zero: the header contract is fail-closed ("unreadable open issues fail
# the run ... rather than risk duplicates"), and the real providers print `[]`
# for zero issues, so anything else here is a broken read, not an empty board.
_AUDIT_OPEN_PY='
import json, re, sys
MARKER = re.compile(r"^<!-- talos:test-audit target=(.*?) -->$", re.M)
try:
    issues = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(issues, list):
    sys.exit(1)
for it in issues:
    if not isinstance(it, dict):
        continue
    body, num = it.get("body"), it.get("number")
    if not isinstance(body, str) or num is None:
        continue
    for m in MARKER.finditer(body):
        sys.stdout.write("%s\t%s\n" % (m.group(1), num))
'

# test-audit [--file-issues] [--max N] (#1311): the checkout's own test suite,
# audited for bloat. The tree walk, the classifier and every field of the report
# are pipeline_test_audit.py's; this function owns the flags and, with
# --file-issues, the provider side: one list-issues read for the whole run, one
# create-issue per fold group, and the marker line in each body that keeps a
# second run from filing the same cleanup twice. Issues are created with no
# --label at all, so a filed cleanup carries no pipeline:ready and starts no
# run -- folding tests is the owner's decision, never this verb's.
cmd_test_audit() {
  local file_issues="" max=5 max_given="" groups target count files open title body url
  local tmpd rc=0 n=0 folded intro lead dir
  while [ $# -gt 0 ]; do
    case "$1" in
      --file-issues) file_issues=1 ;;
      --max)
        [ $# -ge 2 ] || usage
        case "$2" in ''|*[!0-9]*) usage ;; esac
        max="$2"; max_given=1; shift ;;
      *) usage ;;
    esac
    shift
  done
  # --max only bounds the filing loop; on its own it names no action.
  [ -n "$file_issues" ] || [ -z "$max_given" ] || usage

  [ -n "$file_issues" ] || { python3 -I "$SCRIPT_DIR/pipeline_test_audit.py"; return $?; }

  tmpd="$(mktemp -d "${TMPDIR:-/tmp}/talos-test-audit.XXXXXX")" \
    || { echo "pipeline-criteria: test-audit: no scratch directory" >&2; return 5; }
  # The groups first: a tree with nothing to fold must not reach the provider.
  if ! groups="$(python3 -I "$SCRIPT_DIR/pipeline_test_audit.py" --groups)"; then
    rm -rf "${tmpd:?}"
    return 1   # the module said why (outside a git repository, exit 1)
  fi
  if ! bash "$SCRIPT_DIR/pipeline-vcs.sh" list-issues > "$tmpd/issues.json" 2>"$tmpd/issues.err"; then
    cat "$tmpd/issues.err" >&2
    echo "pipeline-criteria: test-audit: open issues unreadable, nothing filed" >&2
    rm -rf "${tmpd:?}"
    return 1
  fi
  python3 -I -c "$_AUDIT_OPEN_PY" < "$tmpd/issues.json" > "$tmpd/open.txt" \
    || { echo "pipeline-criteria: test-audit: open issues unparsable" >&2; rm -rf "${tmpd:?}"; return 1; }

  while IFS=$'\t' read -r target count files; do
    [ -n "$target" ] || continue
    [ "$n" -lt "$max" ] || break
    n=$((n + 1))
    open="$(awk -F'\t' -v t="$target" '$1 == t { print $2; exit }' "$tmpd/open.txt")"
    if [ -n "$open" ]; then
      printf 'skip %s open=%s\n' "$target" "$open"
      continue
    fi
    body="$tmpd/body.$n"
    title="test suite cleanup: fold $count ticket-named test files into $target"
    intro="found $count ticket-named test file(s) that fold into $target."
    lead="Fold these files into the target, one test per behaviour:"
    # A placeholder, not a file to create: ask for the feature file instead.
    case "$target" in
      new:test-uncategorized*|new:*/test-uncategorized*)
        dir="$(dirname "${target#new:}")"
        title="test suite cleanup: pick the feature file for each of $count ticket-named test files in $dir"
        intro="found $count ticket-named test file(s) in $dir whose names say no behaviour: pick the feature file for each listed file."
        lead="Fold each file into the feature file you pick for it, one test per behaviour:" ;;
    esac
    {
      printf 'The test-suite audit (`talos.sh test-audit`) %s\n\n' "$intro"
      printf '%s\n' "$lead"
      # The group's tab-separated file list, one markdown bullet per file.
      folded="${files//$'\t'/$'\n'- }"
      printf -- '- %s\n' "$folded"
      # An uncategorized target is no file to create, so it names no test path.
      case "$target" in
        new:test-uncategorized*|new:*/test-uncategorized*) printf '\n' ;;
        *) printf '\n**Tests:** %s\n\n' "${target#new:}" ;;
      esac
      printf -- '- [ ] AC1 (prose: every folded case still runs, under a behaviour name that carries no ticket number)\n'
      printf -- '- [ ] AC2 (prose: each folded case still fails when its behaviour is broken -- one positive control per case, listed in the PR)\n'
      printf -- '- [ ] AC3 (prose: no assertion is dropped unless the PR names it as an exact duplicate)\n'
      printf '\n<!-- talos:test-audit target=%s -->\n' "$target"
    } > "$body"
    if ! url="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" create-issue "$title" "$body")"; then
      echo "pipeline-criteria: test-audit: create-issue failed for $target" >&2
      rc=1
      continue
    fi
    printf 'issue %s %s\n' "$url" "$target"
  done <<< "$groups"

  rm -rf "${tmpd:?}"
  return "$rc"
}

sub="${1:-}"
[ $# -gt 0 ] && shift
case "$sub" in
  ids) cmd_ids "$@" ;;
  marker-rows) cmd_marker_rows "$@" ;;
  map) cmd_map "$@" ;;
  report) cmd_report "$@" ;;
  qa-run)
    cmd_qa_run "$@"; qa_rc=$?
    # The detached fallback's way home, on every path out of qa-run; a failure
    # is the warning line and a non-zero exit, never silence.
    _qa_restore_home || [ "$qa_rc" -ne 0 ] || qa_rc=1
    exit "$qa_rc" ;;
  spec-check) cmd_spec_check "$@" ;;
  spec-usable) cmd_spec_usable "$@" ;;
  placement) cmd_placement "$@" ;;
  label-check) cmd_label_check "$@" ;;
  red-check) cmd_red_check "$@" ;;
  revise-spec) cmd_revise_spec "$@" ;;
  test-footprint) cmd_test_footprint "$@" ;;
  test-budget) cmd_test_budget "$@" ;;
  test-audit) cmd_test_audit "$@" ;;
  *) usage ;;
esac
