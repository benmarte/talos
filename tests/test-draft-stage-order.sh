#!/usr/bin/env bash
# test-draft-stage-order.sh -- draft-PR stage order (#332, PR 2 of 2; the default since #435).
#
# The draft stage order itself is prose (skills/pipeline/refs/draft-order.md); this
# file runs the provider calls that order makes against a model GitHub, and the
# scripts that enforce it. Covers:
#   (a) the developer prompt: --draft opens the PR as a draft
#   (b) the merge gate: `talos.sh gate merge` with PR_DRAFT = true merges only a
#       ready PR (pr-is-draft exit 1 AND stdout exactly "ready"); exit 0 (draft)
#       and exit 2 (unverified) never merge
#   (c) run-count model: a stub gh tracks draft state and emulates the tests.yml
#       trigger rule; the happy-path verb sequence yields exactly 1 CI run and a
#       QA-failure round adds exactly 1 run
#   (d) liveness (#340): "QA passed, CI failed at Step 4, fix round" reaches
#       ready-pr; without the qa:pass strip a stale approval makes step 5's
#       precondition impossible
#   (e) the QA draft guard against the real `pr-is-draft` verb
#   (f) the default path (#435): one resolver, `pr.draft` unset is true on github,
#       gitlab and azure and false on github-api and file; explicit false wins
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_RETRY_SLEEP_SCALE=0

# The documented provider-call sequences (the "replay" lines of the draft-order ref).
HAPPY_VERBS=$'create-pr --draft\nready-pr'
FAILURE_VERBS=$'draft-pr\nlabel-pr --remove qa:pass\nready-pr'
MERGE_VERBS=$'pr-ci-runs\nmerge-pr\npost_stage merged --ci-runs'

# The line moved from the playbook into the verb (#468): --draft renders it, the default prompt has none.
assert_contains "$(talos_prompt_text developer --issue 5 --draft)" "Open the PR as a DRAFT: bash $TALOS_ROOT/scripts/pipeline-vcs.sh create-pr <branch> - .talos/developer-pr-<N>.body --draft <<'TALOS_<rand>'" "developer prompt: --draft opens the PR with create-pr ... --draft, the title on stdin"
assert_not_contains "$(talos_prompt_text developer --issue 5)" 'create-pr' "developer prompt: no create-pr line without --draft"

# The guard itself runs inside `talos.sh gate merge` (#466): the real verb, every
# other gate stubbed green, PR_DRAFT = true. Only a ready PR (pr-is-draft exit 1,
# stdout exactly ready) reaches the merge verdict; exit 2 (unverified) never merges.
GATE_DIR="$SANDBOX/gate-scripts"
mkdir -p "$GATE_DIR"
cp "$TALOS_ROOT"/scripts/* "$GATE_DIR/"
printf '%s\n' '#!/usr/bin/env bash' \
  'case "$1" in' \
  '  view-pr|view-issue) printf "{\"labels\":[{\"name\":\"qa:pass\"},{\"name\":\"review:approved\"},{\"name\":\"security:approved\"},{\"name\":\"docs:done\"}]}\n" ;;' \
  '  pr-head) echo 0123456789abcdef0123456789abcdef01234567 ;;' \
  '  pr-is-draft) printf "%s" "${STUB_DRAFT_OUT:-}"; exit "${STUB_DRAFT_RC:-0}" ;;' \
  '  pr-ci-runs) echo 1 ;;' \
  'esac' 'exit 0' > "$GATE_DIR/pipeline-vcs.sh"
printf '%s\n' '#!/usr/bin/env bash' 'echo true' > "$GATE_DIR/pipeline-draft-check.sh"
gate_verdict() {  # $1 = pr-is-draft exit code, $2 = its stdout
  STUB_DRAFT_RC="$1" STUB_DRAFT_OUT="$2" bash "$GATE_DIR/talos.sh" gate merge 9 42 2>/dev/null | tr '\n' ' ' | sed 's/ $//'
}
assert_eq "verdict=merge ci_runs=1" "$(gate_verdict 1 ready)" "merge gate: PR_DRAFT = true, pr-is-draft exit 1 and ready: gate merge reaches the merge verdict"
assert_eq "verdict=redispatch reason=draft-pr" "$(gate_verdict 0 draft)" "merge gate: a draft (pr-is-draft exit 0) never merges, it goes back to the Draft stage order"
assert_eq "stop reason=draft-unverified" "$(gate_verdict 2 '')" "merge gate: pr-is-draft exit 2 is unverified: do NOT merge"
assert_eq "stop reason=draft-unverified" "$(gate_verdict 1 draft)" "merge gate: exit 1 without the word ready never merges"

# ── Provider stub: a PR with draft state and the tests.yml trigger rule ──────
# Emulates .github/workflows/tests.yml: a run is created on opened /
# synchronize / reopened / ready_for_review, and its jobs are skipped (run
# conclusion `skipped`) while the PR is a draft (`draft != true`). Anything
# else (converted_to_draft, labeled, ...) creates no run.
BIN="$SANDBOX/modelbin"
mkdir -p "$BIN"
export MODEL_STATE="$SANDBOX/model-state"
mkdir -p "$MODEL_STATE"
export PATH="$BIN:$PATH"

cat > "$BIN/gh" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" = auth ] && exit 0
exec python3 -I "$(dirname "$0")/model-gh.py" "$@"
EOF
cat > "$BIN/model-gh.py" <<'EOF'
# The model GitHub: one PR (#42) with a draft state, labels, a head SHA and a
# QA approval marker, behind the REST calls pipeline-vcs.sh makes
# (`gh api -i -X <METHOD> [--input <file>] <path>`), plus `__event <type>`.
import json, os, re, sys
from urllib.parse import unquote

S = os.environ["MODEL_STATE"]
PRN = 42


def rd(name):
    f = os.path.join(S, name)
    return open(f).read().strip() if os.path.exists(f) else ""


def wr(name, value):
    open(os.path.join(S, name), "w").write(value)


def emit(event):
    if event in ("opened", "synchronize", "reopened", "ready_for_review"):
        conclusion = "skipped" if rd("draft") == "true" else "success"
        open(os.path.join(S, "runs"), "a").write("%s %s\n" % (conclusion, PRN))


def reply(status, body, raw=False):
    sys.stdout.write("HTTP/2.0 %d Model\nX-Stub: 1\r\n\r\n%s\n" % (status, body if raw else json.dumps(body)))
    if status >= 400:
        sys.stderr.write("gh: model error (HTTP %d)\n" % status)
        sys.exit(1)
    sys.exit(0)


argv = sys.argv[1:]
if argv[:1] == ["__event"]:
    emit(argv[1])
    sys.exit(0)
if argv[:2] != ["api", "-i"]:
    if argv[:1] == ["api"]:
        print("acme/widget")   # repo auto-detection
    sys.exit(0)

method, infile, path = "GET", None, ""
i = 2
while i < len(argv):
    if argv[i] == "-X":
        method = argv[i + 1]; i += 2
    elif argv[i] == "-H":
        i += 2
    elif argv[i] == "--input":
        infile = argv[i + 1]; i += 2
    else:
        path = argv[i]; i += 1
payload = json.load(open(infile)) if infile else {}
route = re.sub(r"^repos/[^/]+/[^/]+/?", "", path.split("?")[0])

if method == "POST" and path == "graphql":
    q = payload.get("query", "")
    if "convertPullRequestToDraft" in q:
        open(os.path.join(S, "mutations"), "a").write("draft-pr\n")
        wr("draft", "true"); emit("converted_to_draft")
    elif "markPullRequestReadyForReview" in q:
        open(os.path.join(S, "mutations"), "a").write("ready-pr\n")
        wr("draft", "false"); emit("ready_for_review")
    reply(200, {"data": {"result": {}}})
if method == "POST" and route == "pulls":
    wr("draft", "true" if payload.get("draft") else "false")
    emit("opened")
    reply(201, {"number": PRN, "html_url": "https://github.com/acme/widget/pull/%d" % PRN})
if route == "pulls/%d" % PRN and method == "GET":
    if os.environ.get("MODEL_FETCH_FAIL"):
        reply(502, {"message": "Bad Gateway"})
    if os.environ.get("MODEL_GARBAGE"):
        reply(200, "nope", raw=True)
    repo = {"full_name": "acme/widget"}
    reply(200, {"number": PRN, "state": "open", "merged_at": None, "draft": rd("draft") == "true",
                "node_id": "PR_model", "mergeable": True,
                "labels": [{"name": l} for l in rd("labels").splitlines() if l],
                "head": {"ref": "feat/issue-332-x", "sha": rd("head"), "repo": repo},
                "base": {"ref": "main", "repo": repo}})
if route == "pulls/%d/merge" % PRN and method == "PUT":
    # Like GitHub: the merge removes the head branch, after which every run for
    # that head comes back with an empty pull_requests[].
    lines = [l.split()[0] + " -" for l in open(os.path.join(S, "runs")).read().splitlines() if l.strip()]
    wr("runs", "\n".join(lines) + ("\n" if lines else ""))
    reply(200, {"merged": True})
if route == "issues/%d/comments" % PRN and method == "GET":
    comments = []
    if rd("qa_sha"):
        comments.append({"id": 1, "user": {"login": "model-bot"}, "created_at": "2026-01-01T00:00:00Z",
                         "body": "QA passed\n\n<!-- talos:approval sha=%s role=qa -->" % rd("qa_sha")})
    reply(200, comments)
if route == "issues/%d/labels" % PRN and method == "POST":
    open(os.path.join(S, "labels"), "a").write("".join(l + "\n" for l in payload.get("labels", [])))
    reply(200, [])
m = re.fullmatch(r"issues/%d/labels/(.+)" % PRN, route)
if m and method == "DELETE":
    name = unquote(m.group(1))
    wr("labels", "".join(l + "\n" for l in rd("labels").splitlines() if l and l != name))
    reply(200, [])
if route == "user":
    reply(200, {"login": "model-bot"})
if route == "actions/runs":
    runs = [l.split() for l in rd("runs").splitlines() if l.strip()]
    reply(200, {"total_count": len(runs), "workflow_runs": [
        {"conclusion": c, "pull_requests": ([] if n == "-" else [{"number": int(n)}])} for c, n in runs]})
reply(200, {})
EOF
chmod +x "$BIN/gh"

printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main"}\n' > talos.pipeline.json
BODY="$SANDBOX/body.md"; printf 'the body\n' > "$BODY"

# model_reset: a fresh repo state. One run from ANOTHER PR (#99) that reused
# the same branch name is already on record: it must never be counted.
model_reset() {
  printf 'success 99\n' > "$MODEL_STATE/runs"
  echo false > "$MODEL_STATE/draft"
  : > "$MODEL_STATE/labels"
  : > "$MODEL_STATE/mutations"
  rm -f "$MODEL_STATE/qa_sha" "$MODEL_STATE/head"
}
push() {  # $1 = number of commits pushed (each is a `synchronize`)
  local i=0; while [ "$i" -lt "$1" ]; do "$BIN/gh" __event synchronize; i=$((i + 1)); done
}
ci_runs() { bash "$VCS" pr-ci-runs 42 2>/dev/null; }

# replay_verbs VERBS N : run a provider-call sequence against the stub.
# Work (pushes) happens while the PR is a draft: after the PR is opened as a
# draft (developer 3 commits, docs 1, one fix round 2) and after `draft-pr`
# (the QA-failure fix round, N commits). `ready-pr` is followed by QA, which
# pushes nothing. Prints the executed-run count seen just before each ready-pr.
replay_verbs() {
  local verb
  while IFS= read -r verb; do
    case "$verb" in
      "create-pr --draft") bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft </dev/null >/dev/null 2>&1; push 6 ;;
      "draft-pr") bash "$VCS" draft-pr 42 </dev/null >/dev/null 2>&1; push "$2" ;;
      "label-pr --remove qa:pass") bash "$VCS" label-pr 42 --remove qa:pass </dev/null >/dev/null 2>&1 ;;
      "ready-pr") echo "before-ready=$(ci_runs)"; bash "$VCS" ready-pr 42 </dev/null >/dev/null 2>&1 ;;
    esac
  done < <(printf '%s\n' "$1")
}

model_happy_runs() {  # $1 = verbs -> executed runs after the happy path
  model_reset
  replay_verbs "$1" 0 >/dev/null
  ci_runs
}

model_failure_round_added() {  # $1 = N pushes -> runs added by one round
  local before
  model_reset
  replay_verbs "$HAPPY_VERBS" 0 >/dev/null
  before="$(ci_runs)"
  replay_verbs "$FAILURE_VERBS" "$1" >/dev/null
  echo "$(( $(ci_runs) - before ))"
}

# ── (d) run-count model ──────────────────────────────────────────────────────
# The model's trigger rule is the repo's own workflow rule.
WF="$TALOS_ROOT/.github/workflows/tests.yml"
assert_contains "$(cat "$WF")" "types: [opened, synchronize, reopened, ready_for_review]" "model rule: tests.yml runs on opened/synchronize/reopened/ready_for_review"
assert_contains "$(cat "$WF")" "github.event.pull_request.draft != true" "model rule: tests.yml jobs are skipped while the PR is a draft"

# The model measures what it says: a plain (non-draft) flow spends a run on the
# open and on every push.
model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" >/dev/null 2>&1; push 6
assert_eq "7" "$(ci_runs)" "run-count model: control, a non-draft PR spends 1 + 6 runs and ignores the other PR's run"


model_reset
pre="$(replay_verbs "$HAPPY_VERBS" 0)"
assert_eq "before-ready=0" "$pre" "run-count model: no CI run executed during the developer, docs and review stages (6 pushes to a draft)"
assert_eq "1" "$(ci_runs)" "run-count model: happy path is exactly ONE executed CI run, on ready-pr"
assert_eq "1" "$(model_happy_runs "$HAPPY_VERBS")" "run-count model: happy path is exactly ONE executed CI run (fresh replay)"

for n in 3 5 8; do
  assert_eq "1" "$(model_failure_round_added "$n")" "run-count model: a QA-failure fix round with $n pushes adds exactly ONE run"
done

# Control: the same N pushes without draft-pr spend one run each.
model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft >/dev/null 2>&1; push 6
bash "$VCS" ready-pr 42 >/dev/null 2>&1
before="$(ci_runs)"; push 3
assert_eq "3" "$(( $(ci_runs) - before ))" "run-count model: control, pushing a fix round to a READY PR spends 3 runs"

# ── (f) liveness: QA passed, CI failed at Step 4, fix round (#340) ───────────
# QA passes on C1, then Step 4's pr-checks-required fails past its re-run budget.
# The failure round converts the PR to a draft and a developer fix moves the head
# to C2 (a tests/ path, so no approval waiver applies). Step 5 requires
# `check-approval-sha --stale-list` to exit 0 before `ready-pr`. A present-but-
# stale qa:pass makes that impossible: QA is forbidden on a draft, so nothing can
# re-stamp it. The documented failure round must get past that precondition.
git_commit() { git -c user.name=t -c user.email=t@t "$@" >/dev/null 2>&1; }
mkdir -p tests
echo one > tests/a; git add tests/a; git_commit commit -m c1
C1="$(git rev-parse HEAD)"
echo two > tests/a; git_commit commit -am c2
C2="$(git rev-parse HEAD)"


# replay_qa_passed_ci_failed VERBS -> "ready-pr" when the round reaches ready-pr,
# else "blocked: <stale lines>". The fix lands before step 5 (ready-pr).
replay_qa_passed_ci_failed() {
  local verb out
  model_reset
  printf 'qa:pass\n' > "$MODEL_STATE/labels"
  echo "$C1" > "$MODEL_STATE/qa_sha"; echo "$C1" > "$MODEL_STATE/head"
  while IFS= read -r verb; do
    case "$verb" in
      "draft-pr") bash "$VCS" draft-pr 42 </dev/null >/dev/null 2>&1 ;;
      "label-pr --remove qa:pass") bash "$VCS" label-pr 42 --remove qa:pass </dev/null >/dev/null 2>&1 ;;
      "ready-pr")
        echo "$C2" > "$MODEL_STATE/head"   # the developer fix round has landed
        if out="$(bash "$VCS" check-approval-sha 42 --stale-list 2>&1 </dev/null)"; then
          bash "$VCS" ready-pr 42 </dev/null >/dev/null 2>&1; echo "ready-pr"
        else
          printf 'blocked: %s\n' "$(printf '%s' "$out" | grep '^stale' | tr '\n' ' ')"
        fi ;;
    esac
  done < <(printf '%s\n' "$1")
}

# Control: the stale approval really does fail step 5's precondition.
model_reset
printf 'qa:pass\n' > "$MODEL_STATE/labels"; echo "$C1" > "$MODEL_STATE/qa_sha"; echo "$C2" > "$MODEL_STATE/head"
out="$(bash "$VCS" check-approval-sha 42 --stale-list 2>&1)"; rc=$?
assert_eq "1" "$rc" "liveness model: control, a stale qa:pass on a moved head fails check-approval-sha (exit 1)"
assert_contains "$out" "stale role=qa label=qa:pass" "liveness model: control, the stale line names qa:pass"

assert_eq "ready-pr" "$(replay_qa_passed_ci_failed "$FAILURE_VERBS")" "liveness: QA passed, CI failed at Step 4, fix round: the sequence reaches ready-pr"
assert_eq "false" "$(cat "$MODEL_STATE/draft")" "liveness: the PR is ready after the round"
assert_eq "0" "$(grep -c 'qa:pass' "$MODEL_STATE/labels")" "liveness: qa:pass is gone, so QA (step 6, qa:pass absent) runs in full on the ready PR"
# A QA FAIL leaves no qa:pass; stripping it must be a harmless no-op.
model_reset; echo "$C1" > "$MODEL_STATE/head"
bash "$VCS" label-pr 42 --remove qa:pass >/dev/null 2>&1; assert_eq "0" "$?" "liveness: stripping an absent qa:pass is a no-op (exit 0)"
# The strip removes only qa:pass: the other approvals stay for the delta re-stamps.
model_reset; printf 'qa:pass\nreview:approved\n' > "$MODEL_STATE/labels"
bash "$VCS" label-pr 42 --remove qa:pass >/dev/null 2>&1
assert_eq "review:approved" "$(cat "$MODEL_STATE/labels")" "liveness: only qa:pass is removed, review:approved stays"

# ── (d2) ci_runs is captured BEFORE merge-pr ─────────────────────────────────
# merge-pr deletes the head branch; GitHub then returns every run for that head
# with an empty pull_requests[], so pr-ci-runs can no longer attribute them and
# fails closed (exit 2). The merge sequence must capture the count first and
# carry it to the `merged` post_stage call.
# replay_merge VERBS : run the merge sequence; prints the ci_runs value that
# reaches the `merged` post_stage call ("" when none was captured).
replay_merge() {
  local tok ci="" recorded=""
  while IFS= read -r tok; do
    case "$tok" in
      "pr-ci-runs") ci="$(ci_runs)" ;;
      "merge-pr") bash "$VCS" merge-pr 42 </dev/null >/dev/null 2>&1 ;;
      "post_stage merged --ci-runs") recorded="$ci" ;;
    esac
  done < <(printf '%s\n' "$1")
  printf '%s' "$recorded"
}

model_reset
replay_verbs "$HAPPY_VERBS" 0 >/dev/null
assert_eq "1" "$(replay_merge "$MERGE_VERBS")" "ci_runs order: the count captured before merge-pr (1 run) reaches the merged event"
# Realistic stub: after the merge the branch is gone and nothing attributes.
out="$(ci_runs)"; rc=0; bash "$VCS" pr-ci-runs 42 >/dev/null 2>&1 || rc=$?
assert_eq "2" "$rc" "ci_runs order: after merge-pr, pr-ci-runs is unverified (exit 2) because runs lose their pull_requests[]"
assert_eq "" "$out" "ci_runs order: after merge-pr, pr-ci-runs prints no count"

# ── (c) the guard against the real pr-is-draft verb ──────────────────────────
# qa_may_dispatch is the documented rule: dispatch only when pr-is-draft exits 1
# AND its stdout is exactly "ready".
qa_may_dispatch() {
  local state rc
  state="$(bash "$VCS" pr-is-draft 42 2>/dev/null)"; rc=$?
  [ "$rc" -eq 1 ] && [ "$state" = "ready" ]
}
model_reset; echo true > "$MODEL_STATE/draft"
qa_may_dispatch; assert_eq "1" "$?" "QA draft guard: QA does NOT dispatch while the PR is a draft (pr-is-draft exit 0)"
echo false > "$MODEL_STATE/draft"
qa_may_dispatch; assert_eq "0" "$?" "QA draft guard: QA dispatches on a ready PR (pr-is-draft exit 1, stdout ready)"
MODEL_FETCH_FAIL=1 qa_may_dispatch; assert_eq "1" "$?" "QA draft guard: QA does NOT dispatch when the draft state cannot be fetched (exit 2)"
MODEL_GARBAGE=1 qa_may_dispatch; assert_eq "1" "$?" "QA draft guard: QA does NOT dispatch on an unparseable response (exit 2)"
out="$(MODEL_FETCH_FAIL=1 bash "$VCS" pr-is-draft 42 2>/dev/null)"; rc=$?
assert_eq "2" "$rc" "QA draft guard: an unverified draft state is exit 2, neither draft nor ready"
assert_eq "" "$out" "QA draft guard: an unverified draft state prints nothing on stdout"

# ── positive controls ────────────────────────────────────────────────────────
# Mutated sequences show the model measures what it says.

# Without the ready-pr step the PR never leaves draft, so CI never runs.
[ "$(model_happy_runs "create-pr --draft")" != "1" ]; assert_eq "0" "$?" "positive control: without the ready-pr step, the run-count happy path goes red (the PR never leaves draft, CI never runs)"

# Without the qa:pass strip the replay dead-ends before ready-pr (#340).
case "$(replay_qa_passed_ci_failed $'draft-pr\nready-pr')" in "blocked: stale role=qa label=qa:pass"*) r=0 ;; *) r=1 ;; esac
assert_eq "0" "$r" "positive control: without the qa:pass strip the failure round is blocked at step 5 (stale role=qa label=qa:pass)"

# Capturing pr-ci-runs AFTER merge-pr records no ci_runs (the defect QA found at 7562576).
model_reset; replay_verbs "$HAPPY_VERBS" 0 >/dev/null
assert_eq "" "$(replay_merge $'merge-pr\npr-ci-runs\npost_stage merged --ci-runs')" "positive control: pr-ci-runs after merge-pr records no ci_runs (runs lost their pull_requests[]), so the replay goes red"


# ── (g) the default path: one resolver (#435) ────────────────────────────────
# `pr.draft` unset is the draft flow on github, gitlab and azure and the ready
# flow on github-api and file; an explicit false always wins. The resolver is
# the one place that knows (Step 0 and pipeline-status-file.sh both call it).
DC="$TALOS_ROOT/scripts/pipeline-draft-check.sh"
RES="$SANDBOX/resolve"; mkdir -p "$RES"
resolve_with() {  # $1 = JSON config; prints "<value>|<stderr>" from an empty repo dir
  printf '%s\n' "$1" > "$RES/cfg.json"
  ( cd "$RES" && PIPELINE_CONFIG="$RES/cfg.json" bash "$DC" resolve 2>"$RES/err" | tr -d '\n'; printf '|%s' "$(cat "$RES/err")" )
}
for prov in github gitlab azure; do
  cfg_unset='{"vcs":{"provider":"'$prov'"}}'
  cfg_true='{"vcs":{"provider":"'$prov'"},"pr":{"draft":true}}'
  cfg_false='{"vcs":{"provider":"'$prov'"},"pr":{"draft":false}}'
  assert_eq "true|" "$(resolve_with "$cfg_unset")" "default: pr.draft unset on $prov resolves to true, silently"
  assert_eq "true|" "$(resolve_with "$cfg_true")" "default: explicit true on $prov resolves to true"
  assert_eq "false|" "$(resolve_with "$cfg_false")" "default: explicit false on $prov wins, silently"
done
assert_eq "true|" "$(resolve_with '{}')" "default: no provider key is github, true"
assert_eq "false|pipeline: pr.draft ignored: provider github-api cannot open draft PRs" "$(resolve_with '{"vcs":{"provider":"github-api"}}')" "default: unset on github-api resolves to false with the one-line warning"
assert_eq "false|pipeline: pr.draft ignored: provider github-api cannot open draft PRs" "$(resolve_with '{"vcs":{"provider":"github-api"},"pr":{"draft":true}}')" "default: explicit true on github-api resolves to false with the one-line warning"
assert_eq "false|" "$(resolve_with '{"vcs":{"provider":"github-api"},"pr":{"draft":false}}')" "default: explicit false on github-api is false, silently"
assert_eq "false|" "$(resolve_with '{"vcs":{"provider":"file"}}')" "default: unset on file resolves to false, silently (no PRs exist there)"
assert_eq "false|pipeline: pr.draft ignored: provider file cannot open draft PRs" "$(resolve_with '{"vcs":{"provider":"file"},"pr":{"draft":true}}')" "default: explicit true on file resolves to false with the one-line warning"
assert_eq "false|" "$(resolve_with '{"vcs":{"provider":"file"},"pr":{"draft":false}}')" "default: explicit false on file is false, silently"
assert_eq "true|" "$(resolve_with '{"pr":{"draft":"TRUE"}}')" "default: the key is case-insensitive"
assert_eq "true|" "$(resolve_with '{"pr":{"draft":"banana"}}')" "default: a junk value reads as unset (the default)"

# ── (h) the QA pre-CI gate (#535): CI-run count with pr.ready_gate qa-local ──
# QA runs on the DRAFT, before ready-pr. A QA FAIL goes through the real
# `talos.sh done qa --verdict FAIL --draft`; with the gate on it converts nothing
# (nothing was ever built) and ready-pr is never called, so no CI run exists for
# that head. A QA PASS is followed by the one ready-pr, the one CI run.
TALOS="$TALOS_ROOT/scripts/talos.sh"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "comments": {"enabled": false}, "pr": {"draft": true, "ready_gate": "qa-local"}}\n' > talos.pipeline.json
printf 'FAIL: criterion 2\n' > "$SANDBOX/qa-summary.txt"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mutations() { tr '\n' ' ' < "$MODEL_STATE/mutations" | sed 's/ $//'; }
gated_qa_fail() {  # the QA-local FAIL bookkeeping, then the fix round (pushes land on the still-draft PR)
  bash "$TALOS" done qa --issue 332 --pr 42 --verdict FAIL --summary-file "$SANDBOX/qa-summary.txt" --draft </dev/null >/dev/null 2>&1
  push "$1"
}

model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft >/dev/null 2>&1; push 6
gated_qa_fail 3
assert_eq "0" "$(ci_runs)" "AC9 gated QA FAIL leaves 0 CI runs for that head"
assert_eq "" "$(mutations)" "AC9 gated QA FAIL: ready-pr is never called and nothing is converted (the PR was never ready)"
assert_eq "true" "$(cat "$MODEL_STATE/draft")" "AC9 gated QA FAIL: the PR is still a draft"

model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft >/dev/null 2>&1; push 6
bash "$VCS" ready-pr 42 </dev/null >/dev/null 2>&1
assert_eq "1" "$(ci_runs)" "AC9 gated QA PASS then ready-pr yields exactly 1 CI run"
assert_eq "ready-pr" "$(mutations)" "AC9 gated QA PASS: ready-pr was called once"

model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft >/dev/null 2>&1; push 6
gated_qa_fail 4
assert_eq "0" "$(ci_runs)" "AC9 a QA FAIL round leaves 0 runs before the PASS"
bash "$VCS" ready-pr 42 </dev/null >/dev/null 2>&1
assert_eq "1" "$(ci_runs)" "AC9 a QA FAIL round then PASS yields exactly 1 CI run"
assert_eq "ready-pr" "$(mutations)" "AC9 FAIL round then PASS: ready-pr called once, no conversion in between"

# Control: gate off, the same FAIL on a ready PR converts it back (today's flow).
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}, "base_branch": "main", "comments": {"enabled": false}, "pr": {"draft": true}}\n' > talos.pipeline.json
model_reset
bash "$VCS" create-pr feat/issue-332-x "T" "$BODY" --draft >/dev/null 2>&1; push 6
bash "$VCS" ready-pr 42 </dev/null >/dev/null 2>&1
gated_qa_fail 3
assert_eq "ready-pr draft-pr" "$(mutations)" "AC9 control: gate off, a QA FAIL on a ready PR converts it back to a draft"


finish
