#!/usr/bin/env bash
# test-throughput-trial.sh -- the throughput trial measure: an issue counts at
# its first evidenced engineering handoff, not at its merge. The driver writes
# the evidence (`engineering_handoff`), talos_throughput.py reports on it.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
unset TALOS_RUN_PID TALOS_LEASE_PID TALOS_RESOURCE_SLOTS

GS="$SANDBOX/gs"
mkdir -p "$GS"
cp -R "$TALOS_ROOT"/scripts/. "$GS/"
TP="$GS/talos_throughput.py"
LOG="$SANDBOX/trial.jsonl"

# ev <HH:MM> <event> <issue> [extra JSON members]: one events-log line.
ev() {
  printf '{"ts":"2026-01-01T%s:00Z","event":"%s","repo":"o/r","issue":%s%s}\n' \
    "$1" "$2" "$3" "${4:+,$4}" >> "$LOG"
}
start() { ev "$1" stage_start "$2" "\"role\":\"orchestrator\",\"stage\":\"${3:-developer}\""; }
done_() { ev "$1" stage_complete "$2" "\"role\":\"developer\",\"tokens\":$3"; }
hand() { ev "$1" engineering_handoff "$2" "\"role\":\"orchestrator\",\"pr\":$2,\"sha\":\"${3:-a1}\""; }
merged() { ev "$1" merged "$2" '"role":"orchestrator"'; }
report() { python3 -I "$TP" report --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z --log "$LOG" "$@"; }
# get <report> <dotted path>: the value as compact JSON.
get() {
  printf '%s' "$1" | python3 -I -c 'import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1].split("."):
    v = v[k]
print(json.dumps(v, separators=(",", ":")))' "$2" 2>/dev/null
}

# ── AC61: the primary metric ─────────────────────────────────────────────────
for n in 1 2 3 4; do start 10:00 "$n"; done_ 10:20 "$n" 100; hand 10:30 "$n"; done
start 10:00 5                                  # local work still pending
start 10:00 6 reviewer
ev 10:10 qa 6 '"role":"qa","verdict":"PASS"'   # verdicts and a ready flag only
ev 10:11 pr-opened 6 '"role":"orchestrator"'
R="$(report)"
assert_eq "4" "$(get "$R" engineering.completed)" "AC61 four issues waiting on CI count with zero merges"
assert_eq "2.0" "$(get "$R" engineering.per_hour)" "AC61 the rate is per wall-clock hour of the window"
assert_eq "0" "$(get "$R" delivered.count)" "AC61 nothing is delivered before a merge"
assert_eq '["o/r#5","o/r#6"]' "$(get "$R" pending)" "AC61 pending work, a PR and a verdict are not proof"

hand 10:40 1 a2; hand 10:50 1 a3; merged 11:00 1; hand 11:10 1 a4   # repeats and a later merge
merged 11:00 7                                 # merged, never evidenced
R="$(report)"
assert_eq "4" "$(get "$R" engineering.completed)" "AC61 repeated handoffs, new heads and the merge count once"
assert_eq '["o/r#7"]' "$(get "$R" unknown)" "AC61 a merge with no handoff evidence is unknown"

# The emitter: which routed PR states are candidates.
pr() {  # <n> <stage> [extra JSON members]
  printf '{"n":%s,"issue":%s,"head":"a%s","owner":false,"stage":"%s"%s}' "$1" "$1" "$1" "$2" "${3:+,$3}"
}
STATE="$SANDBOX/state.json"
printf '{"prs":[%s,%s,%s,%s,%s,%s,%s]}' "$(pr 8 ready)" "$(pr 9 ci)" "$(pr 10 reviewer)" \
  "$(pr 11 blocked)" "$(pr 12 ci '"owner":true')" "$(pr 13 human-merge)" "$(pr 14 qa)" > "$STATE"
EMITTED="$SANDBOX/emitted.jsonl"
: > "$EMITTED"
emit() { python3 -I "$TP" handoffs "$STATE" --log "$EMITTED" --repo o/r --leased 13 "$@"; }
issues() { python3 -I -c 'import json, sys; print(" ".join(str(json.loads(l)["issue"]) for l in sys.stdin))'; }
assert_eq "8 9" "$(emit | issues)" \
  "AC61 stale approvals, blocked, owner-held and leased PRs are not handed off"
assert_eq "8 9 14" "$(emit --qa-after-ci | issues)" "AC61 QA that waits on CI is a handoff"
assert_eq "9/" "$(emit --only 9 | issues)/$(emit --only '' | issues)" "AC61 only the proven PRs are recorded"
emit >> "$EMITTED"
assert_eq "" "$(emit)" "AC61 the same head is handed off once"
# A failed head is not evidence again until it moves or the failed gate passes.
# rec <event> <issue> [extra JSON members]: one later record in the emitter's log.
rec() { printf '{"ts":"2099-01-01T00:00:00Z","event":"%s","repo":"o/r","issue":%s%s}\n' "$1" "$2" "${3:+,$3}" >> "$EMITTED"; }
only() { printf '{"prs":[%s]}' "$1" > "$STATE"; emit | issues; }
rec queue_eject 8 '"sha":"a8"'; rec stage_start 8 '"stage":"developer"'
assert_eq "" "$(only "$(pr 8 merge)")" "AC61 an ejected head is not handed off when its fix round changed nothing"
assert_eq "8" "$(only "$(pr 8 merge | sed 's/"a8"/"b8"/')")" "AC61 a new head after the fix round is evidence again"
rec stage_start 9 '"stage":"developer"'
assert_eq "" "$(only "$(pr 9 ci)")" "AC61 a developer round alone does not make its head evidence again"
for n in 'reviewer CHANGES APPROVED' 'security RESTAMP_FAIL RESTAMP_PASS' 'docs RESTAMP_FAIL -'; do
  read -r role bad good <<< "$n"
  : > "$EMITTED"; printf '{"prs":[%s]}' "$(pr 8 ci)" > "$STATE"; emit >> "$EMITTED"
  rec "$role" 8 "\"verdict\":\"$bad\""; rec stage_start 8 '"stage":"developer"'
  assert_eq "" "$(only "$(pr 8 ci)")" "AC61 a $role $bad stands against its head"
  if [ "$good" = - ]; then rec "$role" 8; else rec "$role" 8 "\"verdict\":\"$good\""; fi
  assert_eq "8" "$(only "$(pr 8 ci)")" "AC61 a passing $role re-run makes that head evidence again"
done

# Work the routed stage does not show: the roles still open on the head.
printf '{"prs":[%s,%s]}' "$(pr 20 ready '"open":["qa"]')" "$(pr 21 qa '"open":["qa","reviewer"]')" > "$STATE"
assert_eq "" "$(emit | issues)" "AC61 QA that runs locally after ready is pending work, not a handoff"
assert_eq "20" "$(emit --qa-after-ci | issues)" "AC61 QA ahead of open reviews is not a handoff"
{
  emit --qa-after-ci
  printf '{"ts":"2099-01-01T00:00:00Z","event":"qa","role":"qa","verdict":"FAIL","repo":"o/r","issue":20}\n'
} > "$SANDBOX/qafail.jsonl"
again() { python3 -I "$TP" handoffs "$STATE" --log "$SANDBOX/qafail.jsonl" --repo o/r --qa-after-ci | issues; }
assert_eq "" "$(again)" "AC61 a QA FAIL is not handed off again while QA is open on the same head"
printf '{"ts":"2099-01-01T00:00:00Z","event":"qa","role":"qa","verdict":"PASS","repo":"o/r","issue":20}\n' >> "$SANDBOX/qafail.jsonl"
printf '{"prs":[%s]}' "$(pr 20 merge)" > "$STATE"
assert_eq "20" "$(again)" "AC61 a passed QA on that head is evidence again"

# The router names the roles with no current approval on the head.
out="$(python3 -I - "$GS" <<'TALOS_routerprobeQm4tZx8Kd'
import importlib, sys
sys.path.insert(0, sys.argv[1])
m = importlib.import_module("pipeline-next")


class Roles:
    qa_last = False
    when, required_when = {}, None

    def active_pr(self, *a):
        return ["qa", "reviewer"]


m.flow = lambda: Roles()
m.vcs = lambda verb, *a, **kw: (0, "", "")
for n, draft, labels in ((4, True, {"review:approved"}), (5, False, set())):
    m.opts = {"pr-draft": "true"}
    m.listed_draft[n] = draft
    print(m.next_stage(n, labels, set(), {"qa", "reviewer"}), ",".join(m.open_roles[n]))
TALOS_routerprobeQm4tZx8Kd
)"
assert_eq "$(printf 'ready qa\nqa qa,reviewer')" "$out" "AC61 the roles with no current approval are named"

# The driver writes the evidence while it routes: the real collect, router and
# provider verbs over PR 109 (issue 9), with a small fake GitHub behind `gh`.
export TALOS_RETRY_SLEEP_SCALE=0 GH_WORLD="$SANDBOX/world.json" TMPDIR="$SANDBOX/tmp" XDG_RUNTIME_DIR="$SANDBOX/run"
mkdir -p "$SANDBOX/bin" "$TMPDIR"
cat > "$SANDBOX/bin/gh" <<'TALOS_ghfakeHs7pLq3Nd'
#!/usr/bin/env python3
import json, os, re, sys

argv = sys.argv[1:]
if argv[:2] == ["auth", "token"]:
    print("stub-token")
    sys.exit(0)
if argv[:2] != ["api", "-i"]:
    sys.exit(1)
method, path, i = "GET", "", 2
while i < len(argv):
    if argv[i] in ("-X", "-H", "--input"):
        method = argv[i + 1] if argv[i] == "-X" else method
        i += 2
    else:
        path, i = argv[i], i + 1
world = json.load(open(os.environ["GH_WORLD"]))
rest = re.sub(r"^repos/[^/]+/[^/]+/?", "", path)
sha = world.get("head") or "%040x" % 9
second = world.get("second")
repo = {"full_name": "o/r"}
ROLES = {"qa:pass": "qa", "docs:done": "docs", "review:approved": "reviewer", "security:approved": "security"}
pr = {"number": 109, "title": "PR", "state": "open", "draft": world["draft"], "body": "Closes #9",
      "head": {"ref": "fix/issue-9-x", "sha": sha, "repo": repo}, "base": {"ref": "main", "repo": repo},
      "labels": [{"name": l} for l in world["labels"]]}
issue = {"number": 9, "title": "t", "body": world.get("spec", "- [ ] AC1. x (test)\nTests: `tests/test-x.sh`"), "labels": [], "state": "open",
         "user": {"login": "tester"}, "assignees": [{"login": "tester"}]}
pr2 = dict(pr, number=110, body="Closes #10", head=dict(pr["head"], ref="fix/issue-10-x"))
issue2 = dict(issue, number=10, body=world.get("spec2", issue["body"]))   # null: it cannot be read
status, body = 200, None
if rest.startswith("pulls?"):
    body = [pr, pr2] if second else [pr]
elif rest == "pulls/109":
    # Each read takes the next answer; the last one repeats. "gone" fails it.
    seen = world["mergeable"]
    body = None if seen[0] == "gone" else dict(pr, mergeable=seen[0])
    if len(seen) > 1:
        world["mergeable"] = seen[1:]
        json.dump(world, open(os.environ["GH_WORLD"], "w"))
elif rest == "pulls/110":
    body = dict(pr2, mergeable=True)
elif rest.startswith(("pulls/109/files", "pulls/110/files")):
    body = []
elif rest.startswith("issues?"):
    body = [issue, issue2] if second else [issue]
elif rest.startswith(("issues/109/comments", "issues/110/comments")):
    texts = ["ok\n<!-- talos:approval sha=%s role=%s -->" % (sha, ROLES[l]) for l in world["labels"]]
    texts += [second] if rest.startswith("issues/110/") else world["comments"]
    body = [{"id": k, "body": b, "user": {"login": world.get("stamp_author", "tester") if "talos:spec" in b else "tester"}, "created_at": "2026-01-01T00:00:00Z"}
            for k, b in enumerate(texts, 1)]
elif rest.startswith(("issues/9/comments", "issues/10/comments")):
    body = []
elif rest in ("issues/9", "issues/10"):
    body = issue if rest == "issues/9" else issue2 if issue2["body"] else None
elif rest.startswith("commits/%s/check-runs" % sha):
    if world["checks"] == "unreadable":
        status = 500
    else:
        done = world["checks"] != "pending"
        body = {"total_count": 1, "check_runs": [{"id": 1, "name": "ci", "status": "completed" if done else "queued",
                                                  "conclusion": world["checks"] if done else None}]}
elif rest.startswith("commits/%s/status" % sha):
    body = {"state": "pending", "statuses": []}
elif rest == "user":
    body = {"login": "tester"}
if body is None:
    status, body = (status if status != 200 else 404), {"message": "stub"}
sys.stdout.write("HTTP/2.0 %d X\r\nContent-Type: application/json\r\n\r\n%s" % (status, json.dumps(body)))
if status >= 400:
    sys.stderr.write("gh: stub (HTTP %d)\n" % status)
    sys.exit(1)
TALOS_ghfakeHs7pLq3Nd
chmod +x "$SANDBOX/bin/gh"
export PATH="$SANDBOX/bin:$PATH"
printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/pipeline-budget.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
ALL="qa:pass docs:done review:approved security:approved"
NOQA="docs:done review:approved security:approved"

# world <draft> <labels> <checks> [mergeable answers, JSON] [extra PR comment]
# The extra comment is the current spec stamp unless given; '' is none.
STAMP=""
world() {
  python3 -I -c 'import json, sys
draft, labels, checks, mergeable, comment = sys.argv[1:6]
json.dump({"draft": draft == "true", "labels": labels.split(), "checks": checks, "mergeable": json.loads(mergeable),
           "comments": [comment] if comment else []}, open(sys.argv[6], "w"))' \
    "$1" "$2" "$3" "${4:-[true]}" "${5-$STAMP}" "$GH_WORLD"
  printf '{"vcs":{"provider":"github","repo":"o/r"},"base_branch":"main","markers":{"verify_authors":false},"merge":{"auto":true,"required_checks":["ci"]},"verify":{"qa_mode":"ci"},"roles":{"adversarial":false},"pr":{"draft":%s}}' \
    "$1" > "$PIPELINE_CONFIG"
  # Each world reuses the same PR and head, not the previous world's CI wait.
  rm -f "${SANDBOX:?}/.git/talos/events.jsonl" "$SANDBOX"/.git/talos/ci-*/109
  # next reuses the assignee map for two minutes
  rm -rf "${SANDBOX:?}/run"
}
next_() {
  rm -f "${SANDBOX:?}/.git/talos-lease.ledger"   # a leased issue is never a candidate
  ANSWER="$(bash "$GS/talos.sh" next 2>"$SANDBOX/err")"
}
# recorded: the stage of every handoff in the events log.
recorded() {
  python3 -I -c 'import json, os, sys
lines = open(sys.argv[1]) if os.path.exists(sys.argv[1]) else []
print(" ".join(r["stage"] for r in map(json.loads, lines) if r["event"] == "engineering_handoff"))' \
    "$SANDBOX/.git/talos/events.jsonl"
}
# proof <expected stage|none> <label> <world arguments...>
proof() {
  local want="$1" label="$2"
  shift 2
  world "$@"
  next_
  [ "$want" != none ] || want=""
  assert_eq_ctx "$want" "$(recorded)" "AC61 $label" "answer: $ANSWER | $(cat "$SANDBOX/err")"
}

# spec_stamp: the stamp `done developer` leaves on issue 9's PR, its keys taken by
# the real parser from the spec the configured provider answers with.
spec_stamp() {
  local key markers tests
  read -r key markers tests <<< "$(bash "$GS/pipeline-vcs.sh" view-issue 9 --spec 2>/dev/null \
    | python3 -I "$GS/pipeline-next.py" spec-stamp 2>/dev/null)"
  printf '**Built from the current spec of issue #9.**\n\nspec: key=%s\nspec: markers=%s\nspec: tests=%s\n\n<!-- talos:spec -->' \
    "$key" "$markers" "$tests"
}
world false "$ALL" pending
STAMP="$(spec_stamp)"
assert_contains "$STAMP" "spec: key=spec-" "AC61 the fixture's stamp names a real spec key"

proof ready "a draft whose CI has not run is handed off" true "$ALL" pending
proof none "a draft with a red required check is not" true "$ALL" failure
proof ci "a ready PR waiting on CI is handed off" false "$ALL" pending
proof none "failed checks read at ci is not proof" false "$ALL" unreadable
proof qa "QA that waits on CI is handed off" false "$NOQA" pending
proof none "a red required check at qa is not proof" false "$NOQA" failure
proof none "a failed checks read at qa is not proof" false "$NOQA" unreadable
proof none "a PR that conflicts with its base is not handed off" false "$ALL" success '[false]'
proof none "an unknown mergeability is not proof" false "$ALL" success '[null]'
proof none "a PR built from an older spec is not handed off" false "$ALL" success '[true]' \
  $'spec: key=spec-0000000000000000\n<!-- talos:spec -->'
proof none "a PR with no spec stamp is not handed off" false "$ALL" success '[true]' ''
assert_eq "action=merge pr=109 issue=9" "$ANSWER" "AC61 and it still merges: the missing stamp is only no evidence"
# The head and base just moved: the first read says null, and this pass merges.
proof merge "mergeability asked again before the merge answer records the handoff" false "$ALL" success '[null, true]'
assert_eq "action=merge pr=109 issue=9" "$ANSWER" "AC61 and that pass answers merge"
next_
assert_eq "merge" "$(recorded)" "AC61 the driver records a head once"
assert_eq "" "$(bash "$GS/pipeline-events.sh" cost --issue 9 2>/dev/null | grep orchestrator)" \
  "AC61 a handoff record is not counted as a stage run"
# `run` collects first and caches the state its first `next` answers from.
world false "$ALL" pending
bash "$GS/pipeline-status-file.sh" collect > "$SANDBOX/collect.cache" 2>"$SANDBOX/err"
TALOS_COLLECT_CACHE="$SANDBOX/collect.cache" next_
assert_eq_ctx "ci" "$(recorded)" "AC61 a state cached by run is as good as next's own" "$(cat "$SANDBOX/err")"

# patch <file> <python statement over the loaded JSON `d`>
patch() {
  python3 -I -c 'import json, sys
d = json.load(open(sys.argv[1]))
exec(sys.argv[2])
json.dump(d, open(sys.argv[1], "w"))' "$1" "$2"
}
world false "$ALL" success
patch "$PIPELINE_CONFIG" 'd["markers"]["verify_authors"] = True'
patch "$GH_WORLD" 'd["stamp_author"] = "stranger"'
next_
assert_eq_ctx "" "$(recorded)" "AC61 an untrusted current stamp is not evidence" "$ANSWER | $(cat "$SANDBOX/err")"
world false "$ALL" success
patch "$GH_WORLD" 'd["spec"] = "- [ ] AC1. x (test)"'
BAD_STAMP="$(spec_stamp)"
COMMENT="$BAD_STAMP" patch "$GH_WORLD" 'import os; d["comments"] = [os.environ["COMMENT"]]'
next_
assert_eq_ctx "" "$(recorded)" "AC61 a current stamp cannot cover a missing test mapping" "$ANSWER | $(cat "$SANDBOX/err")"
world false "$ALL" pending
patch "$GH_WORLD" 'd["head"] = "b" * 40'   # pushed since the collect
TALOS_COLLECT_CACHE="$SANDBOX/collect.cache" next_
assert_eq_ctx "" "$(recorded)" "AC61 a head that moved since the collect is not recorded" "$(cat "$SANDBOX/err")"

# Two PRs in one state, `next` answers the first, which is proven every time: only
# the proof reads the second one's spec stamp.
# beside <expected stages> <label> <the second PR's comment> [statement over `d`]
beside() {
  world false "$ALL" success
  COMMENT="$3" patch "$GH_WORLD" "import os; d['second'] = os.environ['COMMENT']; ${4:-}"
  next_
  assert_eq_ctx "$1" "$(recorded)" "AC61 $2" "$ANSWER | $(cat "$SANDBOX/err")"
}
beside "merge merge" "two PRs with a current stamp are both recorded" "$STAMP"
beside "merge" "a second PR with no stamp is not" "ok"
beside "merge" "a second PR whose stamp has no key is not" $'spec: key=\n<!-- talos:spec -->'
beside "merge" "a second PR built from an older spec is not" $'spec: key=spec-0000000000000000\n<!-- talos:spec -->'
beside "merge" "a second PR whose spec changed after its stamp is not" "$STAMP" "d['spec2'] = '- [ ] AC1. y (test)'"
beside "merge" "a second PR whose spec cannot be read is not" "$STAMP" "d['spec2'] = None"

world false "$ALL" success
patch "$PIPELINE_CONFIG" 'd["merge"]["required_checks"] = []'
next_
assert_eq_ctx "merge" "$(recorded)" "AC61 GitHub with no required checks records as before" "$(cat "$SANDBOX/err")"

# `vcs.ci: file` behind a hosted review: exit 2 is also an unread check, so only
# a stated pending answer counts.
EVIDENCE="$SANDBOX/.git/talos-checks"
# filed <rows of the head's evidence file, or none>
filed() {
  world false "$ALL" success
  patch "$PIPELINE_CONFIG" 'd["vcs"]["ci"] = "file"'
  rm -rf "${EVIDENCE:?}"
  [ -z "$1" ] || { mkdir -p "$EVIDENCE" && printf '%b' "$1" > "$EVIDENCE/$(printf '%040x' 9).tsv"; }
}
ROW='ci\tfail\t\t\n'
for c in "ci||no evidence file is pending" "|$ROW|a failed row is not proof" \
         "|$ROW$ROW|malformed evidence is not proof"; do
  IFS='|' read -r want rows label <<< "$c"
  filed "$rows"
  next_
  assert_eq_ctx "$want" "$(recorded)" "AC61 file CI: $label" "$ANSWER | $(cat "$SANDBOX/err")"
done
filed ""
bash "$GS/pipeline-status-file.sh" collect > "$SANDBOX/file.cache" 2>"$SANDBOX/err"
# The proof reads the PR for mergeability, then for the head its checks are of.
patch "$GH_WORLD" 'd["mergeable"] = [True, "gone", True]'
TALOS_COLLECT_CACHE="$SANDBOX/file.cache" next_
assert_eq_ctx "" "$(recorded)" "AC61 file CI: a failed head read inside the check read is not proof" "$ANSWER | $(cat "$SANDBOX/err")"
rm -rf "${EVIDENCE:?}"

# GitLab and Azure through `next`, over a collected state of one PR (9).
HEAD9=1111111111111111111111111111111111111111
CACHE="$SANDBOX/provider.cache"
# provider <provider> <stage> <required checks, JSON>
provider() {
  printf '{"prs":[{"n":9,"issue":9,"head":"%s","owner":false,"stage":"%s"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"inflight":[],"owners":[],"capped":[],"priority":{},"me":"tester","theirs":[],"unassigned":[]}' \
    "$HEAD9" "$2" > "$CACHE"
  printf '{"vcs":{"provider":"%s","repo":"widget","azure":{"org_url":"https://dev.azure.com/acme","project":"proj"}},"base_branch":"main","markers":{"verify_authors":false},"merge":{"auto":true,"required_checks":%s},"verify":{"qa_mode":"ci"},"roles":{"adversarial":false}}' \
    "$1" "$3" > "$PIPELINE_CONFIG"
  rm -f "${SANDBOX:?}/.git/talos/events.jsonl"
}
cached_next() { touch "$CACHE"; TALOS_COLLECT_CACHE="$CACHE" next_; }

# stamped <gitlab|azure>: the PR's comments as that provider answers them, with
# the current spec stamp.
stamped() {
  python3 -I -c 'import json, sys
kind, body = sys.argv[1:]
at = "2026-01-01T00:00:00Z"
print(json.dumps([{"id": 1, "body": body, "author": {"username": "tester"}, "created_at": at}] if kind == "gitlab" else
                 {"value": [{"id": 1, "comments": [{"id": 1, "content": body, "commentType": "text",
                                                    "author": {"uniqueName": "tester"}, "publishedDate": at}]}]}))' \
    "$1" "$(spec_stamp)"
}

export STUB_GITLAB_MR_VIEW='{"iid":9,"sha":"'"$HEAD9"'","state":"opened"}'
export STUB_GITLAB_ISSUE_DESCRIPTION=$'- [ ] AC1. x (test)\nTests: `tests/test-x.sh`'
provider gitlab ci '[]'
NOTES="$(stamped gitlab)"
assert_contains "$NOTES" "spec: key=spec-" "AC61 gitlab: the fixture's stamp names a real spec key"
for c in "|failed|stamped" "ci|success|stamped" "|success|no stamp"; do
  IFS='|' read -r want status how <<< "$c"
  provider gitlab ci '[]'
  export STUB_GITLAB_MR_NOTES="$NOTES"
  [ "$how" = stamped ] || export STUB_GITLAB_MR_NOTES='[]'
  export STUB_GITLAB_MR_API='{"sha":"'"$HEAD9"'","merge_status":"can_be_merged","head_pipeline":{"id":501,"sha":"'"$HEAD9"'","status":"'"$status"'"}}'
  cached_next
  assert_eq_ctx "$want" "$(recorded)" "AC61 gitlab, empty list: head pipeline $status, $how" "$ANSWER | $(cat "$SANDBOX/err")"
done

# `az` answers the mergeStatus query in tsv; the shared stub does not.
printf '#!/usr/bin/env bash\ncase "$*" in *"--query mergeStatus"*) echo succeeded; exit 0 ;; esac\nexec "%s" "$@"\n' \
  "$TALOS_ROOT/tests/stubs/az" > "$SANDBOX/bin/az"
chmod +x "$SANDBOX/bin/az"
export STUB_AZURE_WORKITEM_JSON='{"id":9,"fields":{"System.Title":"t","System.State":"New","System.Tags":"","System.Description":"<div>- [ ] AC1. x (test)</div><div>Tests: `tests/test-x.sh`</div>"}}'
export STUB_AZURE_WI_COMMENTS='{"comments":[]}'
provider azure ci '[]'
STUB_AZURE_PR_THREADS="$(stamped azure)"
export STUB_AZURE_PR_THREADS
assert_contains "$STUB_AZURE_PR_THREADS" "spec: key=spec-" "AC61 azure: the fixture's stamp names a real spec key"
export STUB_AZURE_PR_9='{"pullRequestId":9,"status":"active","repository":{"id":"r1","project":{"id":"6ce954b1-ce1f-45d1-b94d-e6bf2464ba2c"}},"lastMergeSourceCommit":{"commitId":"'"$HEAD9"'"}}'
# evals <status>: one blocking Build policy, never a build attached.
evals() {
  export STUB_AZURE_PR_EVALUATIONS='{"value":[{"configuration":{"isBlocking":true,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241"},"settings":{"displayName":"CI build"}},"status":"'"$1"'","evaluationId":"00000001-0000-0000-0000-000000000000"}]}'
}
for status in rejected approved; do
  provider azure ci '[]'
  evals "$status"
  cached_next
  want=ci; [ "$status" != rejected ] || want=""
  assert_eq_ctx "$want" "$(recorded)" "AC61 azure, empty list: blocking policy $status" "$ANSWER | $(cat "$SANDBOX/err")"
done

# A queued evaluation with no build: measuring never requeues it.
MARKERS="$SANDBOX/.git/talos/azure-requeue"
patches() { grep -c -- '\[--method\] \[patch\]' "$GH_LOG" || :; }
evals queued
for stage in ready qa; do
  provider azure "$stage" '["CI build"]'
  rm -rf "${MARKERS:?}"
  : > "$GH_LOG"
  cached_next
  assert_eq_ctx "$stage 0 no" "$(recorded) $(patches) $([ -d "$MARKERS" ] && echo yes || echo no)" \
    "AC61 azure at $stage: the proof sends no patch and writes no marker" "$ANSWER | $(cat "$SANDBOX/err")"
done
checks() { bash "$GS/pipeline-vcs.sh" pr-checks-required 9 "$@" >/dev/null 2>&1; echo "$?"; }
assert_eq "2 1" "$(checks) $(patches)" "AC61 the next normal read still requeues once"
assert_eq "1 1" "$(checks --no-requeue) $(patches)" "AC61 a requeued, still stuck check reads failed without a patch"

# ── AC62: follow-through ─────────────────────────────────────────────────────
: > "$LOG"
# 1: delayed CI, then merged. 2: fails and is repaired. 3: fails, unrepaired.
start 10:00 1; done_ 10:20 1 100; hand 10:30 1
ev 10:30 ci_timing 1 '"queued_at":"2026-01-01T10:10:00Z","started_at":"2026-01-01T10:15:00Z","completed_at":"2026-01-01T11:00:00Z"'
merged 11:30 1
merged 12:30 2
start 10:00 2; done_ 10:20 2 100; hand 10:40 2
start 10:50 2; done_ 11:00 2 50; hand 11:10 2 a2
start 10:00 3; done_ 10:20 3 100; hand 10:40 3
ev 11:00 qa 3 '"role":"qa","verdict":"FAIL"'
# 4: an infrastructure failure after the handoff keeps it.
start 10:00 4; done_ 10:20 4 200; hand 10:50 4
ev 11:00 qa 4 '"role":"qa","verdict":"FAIL","reason":"ci-pending"'
ev 11:01 run_end null '"role":"orchestrator","reason":"provider-quota"'   # an untargeted run names no issue
ev 11:02 run_end null '"role":"orchestrator","reason":"verify-timeout"'
ev 11:03 run_end 4 '"role":"orchestrator","reason":"ci-pending"'    # slow CI, no failure
start 11:50 5                                                    # unfinished
ev 09:00 trial_backlog 6 '"eligible_since":"2026-01-01T09:00:00Z"'
ev 09:00 trial_backlog 7 '"eligible_since":"2026-01-01T12:30:00Z"'   # eligible after the window
start 11:02 3; start 11:03 3                                   # one failure, a re-run, a replay
ev 09:00 run_end 4 '"role":"orchestrator","reason":"provider-quota"'   # before the window
ev 11:05 run_end 0 '"role":"orchestrator","reason":"rate-limited"'
ev 11:06 run_end 0 '"role":"orchestrator","reason":"cap","line":"stop action=wait reason=cap hint=resource:cpu"'
ev 11:07 run_end 0 '"role":"orchestrator","reason":"cap","line":"stop action=wait reason=cap held=1,2"'
R="$(report)"
assert_eq "3" "$(get "$R" engineering.completed)" "AC62 invalidated work leaves its cohort until repaired"
assert_eq "4" "$(get "$R" engineering.first_handoffs)" "AC62 a repair is never a new completion"
assert_eq "0.5" "$(get "$R" engineering.first_pass_yield)" "AC62 first-pass yield counts later failures"
assert_eq '{"product_failures":2,"infrastructure_failures":3}' "$(get "$R" failures)" \
  "AC62 infrastructure failures are not product defects"
assert_eq "3" "$(get "$R" rework.developer_reruns)" "AC62 rework counts developer re-runs"
assert_eq "300" "$(get "$R" ci.queue_s_p50)" "AC62 CI queue time"
assert_eq "2700" "$(get "$R" ci.execution_s_p50)" "AC62 CI execution time"
assert_eq "1800" "$(get "$R" ci.wait_after_handoff_s_p50)" "AC62 overlapping CI is not charged twice"
assert_eq "1800" "$(get "$R" waits.merge_s_p50)" "AC62 a merge-only wait starts when CI ends"
assert_eq "2400" "$(get "$R" cycle_time_s_p50)" "AC62 engineering cycle time runs to the first handoff"
assert_eq '{"eligible":1,"oldest_age_s":10800}' "$(get "$R" backlog)" "AC62 eligible backlog and age"
assert_eq "2" "$(get "$R" provider_throttling)" "AC62 runs stopped by a provider limit in the window"
assert_eq "1" "$(get "$R" resource_pressure)" "AC62 runs stopped by an exhausted resource in the window"
quiet="$(report --until 2026-01-01T10:30:00Z)"
assert_eq "null null" "$(get "$quiet" provider_throttling) $(get "$quiet" resource_pressure)" \
  "AC62 throttling and pressure with no record are unknown, not zero"
assert_eq "150.0" "$(get "$R" tokens_per_completed_issue)" "AC62 tokens per completed issue include rework"
start 11:55 4 qa                                  # a stage that never reported
assert_eq "null" "$(get "$(report)" tokens_per_completed_issue)" "AC62 incomplete usage is unknown"
assert_eq "1 2" "$(get "$R" delivered.count) $(get "$(report --as-of 2026-01-01T13:00:00Z)" delivered.count)" \
  "AC62 delivery is followed past the window"

# Retries: what one driver dispatch writes, joined by run, dispatch and
# attempt_index. disp <HH:MM> <event> <issue> <dispatch> [extra JSON members]
disp() { ev "$1" "$2" "$3" "\"run_id\":\"r1\",\"dispatch_id\":\"$4\"${5:+,$5}"; }
began() { disp "$1" stage_start "$2" "$3" '"role":"orchestrator","stage":"developer"'; }
# tried|ended <HH:MM> <issue> <dispatch> <attempt_index> <tokens>: a failed launch, the final one.
tried() { disp "$1" stage_attempt "$2" "$3" "\"role\":\"developer\",\"verdict\":\"FAIL\",\"attempt_index\":$4,\"tokens\":$5"; }
ended() { disp "$1" stage_complete "$2" "$3" "\"role\":\"developer\",\"verdict\":\"PASS\",\"attempt_index\":$4,\"tokens\":$5"; }
opened() { disp "$1" developer "$2" "$3" "\"role\":\"developer\",\"verdict\":\"PR_OPENED\",\"pr\":12,\"tokens\":$4"; }
docs_gate() { disp "$1" docs "$2" "$3" '"role":"docs","pr":12'; }   # a verdict the driver gives with no launch
loose() { ev "$1" stage_attempt "$2" "\"role\":\"developer\",\"verdict\":\"FAIL\",\"tokens\":$3"; }
# meter <tokens|null> <label>, stdin: issue 1's records, one call per line.
meter() {
  local line
  : > "$LOG"
  while read -r line; do $line; done
  hand 10:30 1
  assert_eq "$1" "$(get "$(report)" tokens_per_completed_issue)" "AC62 $2"
}
D=$'began 10:00 1 1-1\n'
meter 150.0 "indexed retries are charged, the verdict's repeat of the usage and a verdict with no launch are not" \
  <<< "${D}"$'tried 10:05 1 1-1 1 30\ntried 10:06 1 1-1 2 20\nended 10:20 1 1-1 3 100\nopened 10:21 1 1-1 100\ndocs_gate 10:22 1 1-2'
meter 175.0 "each dispatch adds its own launches" \
  <<< "${D}"$'ended 10:05 1 1-1 1 100\nbegan 10:06 1 1-2\ntried 10:07 1 1-2 1 25\nended 10:20 1 1-2 2 50'
meter null "a missing first launch is unknown, not free" <<< "${D}ended 10:20 1 1-1 2 100"
meter null "an indexed completion without a valid dispatch cannot be charged as a legacy completion" \
  <<< 'ended 10:20 1 invalid/id 2 100'
meter null "a gap between two launches is unknown" <<< "${D}"$'tried 10:05 1 1-1 1 30\nended 10:20 1 1-1 3 100'
meter null "a retry with no recorded usage is unknown" <<< "${D}"$'tried 10:05 1 1-1 1 null\nended 10:20 1 1-1 2 100'
meter null "a dispatch that never ended is not made up for by another one's end" \
  <<< "${D}ended 10:20 1 1-2 1 100"
meter null "a retry with no identity does not fill a gap" <<< "${D}"$'loose 10:05 1 30\nended 10:20 1 1-1 2 100'
meter null "a dispatch that ended twice is a conflict, not two charges" \
  <<< "${D}"$'ended 10:20 1 1-1 1 100\nended 10:21 1 1-1 1 100'
meter 130.0 "older records with no identity are charged as they stand" \
  <<< $'start 10:00 1\nloose 10:05 1 30\ndone_ 10:20 1 100'

# All attempts: what every dispatch begun in the window cost, completed or not.
# attempts <dispatches> <unmeasured> <tokens> <per completed issue> <label> [report arguments]
attempts() {
  local want="{\"dispatches\":$1,\"unmeasured\":$2,\"tokens\":$3,\"tokens_per_completed_issue\":$4}" label="$5"
  shift 5
  assert_eq "$want" "$(get "$(report "$@")" all_attempts)" "AC62 all attempts: $label"
}
failed() { disp "$1" stage_complete "$2" "$3" "\"role\":\"developer\",\"verdict\":\"FAIL\",\"attempt_index\":$4,\"tokens\":$5"; }
: > "$LOG"
began 09:50 5 5-1; ended 10:10 5 5-1 1 900          # began before the window
attempts 0 0 null null "no dispatch in the window is unknown, not zero"
began 10:00 2 2-1; failed 10:10 2 2-1 1 40
attempts 1 0 40 null "a failure is charged with nothing completed to divide by"
began 10:00 1 1-1; tried 10:05 1 1-1 1 30; ended 10:20 1 1-1 2 100; opened 10:21 1 1-1 100; docs_gate 10:22 1 1-2
hand 10:30 1
start 10:00 3 validator; ev 10:02 stage_complete 3 '"role":"validator","tokens":10'
ev 10:03 validator 3 '"role":"validator","verdict":"DUPLICATE"'
ev 10:04 stage_complete null '"role":"retro","tokens":5'
began 10:40 4 4-1; ended 10:50 4 4-1 1 0
attempts 5 0 185 185.0 "failed, rejected, unfinished, zero-cost and issue-less work is charged once"
assert_eq "130.0" "$(get "$(report)" tokens_per_completed_issue)" "AC62 the completed issues' own cost is unchanged"
printf '{"ts":"2026-01-01T10:00:00Z","event":"stage_complete","repo":"o/x","issue":1,"role":"developer","verdict":"PASS","run_id":"r1","dispatch_id":"1-1","attempt_index":1,"tokens":7}\n' \
  > "$SANDBOX/other.jsonl"
attempts 6 0 192 192.0 "the same identity in another repository is another dispatch" --log "$SANDBOX/other.jsonl"
began 11:55 6 6-1; start 11:56 7                      # pending at the window's end
attempts 7 2 null null "a pending dispatch makes the total unknown"
ended 12:10 6 6-1 1 50; began 12:20 6 6-2; ended 12:30 6 6-2 1 500
done_ 12:05 7 20; start 12:06 7; done_ 12:15 7 700
attempts 7 2 null null "what follows the window is not read without --as-of"
attempts 7 0 255 255.0 "follow-up completes the window's dispatches and adds none" --as-of 2026-01-01T13:00:00Z
began 11:00 8 8-1; tried 11:05 8 8-1 1 null; ended 11:10 8 8-1 2 10
attempts 8 1 null null "a retry with no recorded usage is unknown" --as-of 2026-01-01T13:00:00Z
: > "$LOG"
ended 10:05 1 1-1 1 100; ended 10:06 2 1-1 1 100
attempts 1 1 null null "one dispatch under two issues is a conflict, not two charges"
: > "$LOG"
start 10:00 1; done_ 11:00 2 10
attempts 2 1 null null "another issue's completion does not fill a gap"
: > "$LOG"
ev 10:00 qa 1 '"role":"qa","verdict":"PASS","tokens":10'
attempts 1 1 null null "usage on a verdict with no recorded launch is unknown"

ev 12:30 run_end null '"role":"orchestrator","reason":"provider-slot"'
assert_eq "null" "$(get "$(report --as-of 2026-01-01T13:00:00Z)" provider_slot_waits)" \
  "AC62 provider-slot waits with no record in the window are unknown, not zero"
ev 11:00 run_end null '"role":"orchestrator","reason":"provider-slot"'
ev 11:01 run_end 1 '"role":"orchestrator","reason":"provider-slot"'
R="$(report)"
assert_eq "2 null" "$(get "$R" provider_slot_waits) $(get "$R" provider_throttling)" \
  "AC62 recorded provider-slot waits are apart from provider limits"

# A repaired issue, a failed re-check, and work outside the window.
: > "$LOG"
start 10:00 1; hand 10:40 1; start 10:50 1
ev 10:50 ci_timing '"1"' '"queued_at":"2026-01-01T10:55:00Z","started_at":"2026-01-01T10:56:00Z","completed_at":"2026-01-01T11:05:00Z"'
hand 11:30 1 a2; merged 11:40 1
start 10:00 2; hand 10:40 2; ev 10:45 reviewer 2 '"role":"reviewer","verdict":"RESTAMP_FAIL"'
start 08:00 3; merged 09:00 4                       # before the window
start 10:00 5; ev 10:05 validator 5 '"role":"validator","verdict":"DUPLICATE"'
ev 09:00 trial_backlog 2 '"eligible_since":"2026-01-01T09:00:00Z"'   # failed, never repaired
ev 09:00 trial_backlog 5 '"eligible_since":"2026-01-01T09:00:00Z"'
start 10:00 6; hand 12:30 6                         # handed off after the window
ev 09:00 trial_backlog 6 '"eligible_since":"2026-01-01T09:00:00Z"'
ev 09:00 trial_backlog 7 '"eligible_since":"2026-01-01T09:00:00Z"'; merged 11:00 7
R="$(report --as-of 2026-01-01T13:00:00Z --log "$LOG")"
assert_eq "0 600" "$(get "$R" ci.wait_after_handoff_s_p50) $(get "$R" waits.merge_s_p50)" \
  "AC62 waits of repaired work start at the handoff that stands"
assert_eq '["o/r#1"] 2' "$(get "$R" engineering.issues) $(get "$R" failures.product_failures)" \
  "AC62 a failed re-check invalidates, and a log given twice is read once"
assert_eq '["o/r#2","o/r#6"]' "$(get "$R" pending)" \
  "AC62 pending is the window's unfinished work, an unrepaired failure included, rejected issues apart"
assert_eq '["o/r#7"]' "$(get "$R" unknown)" "AC62 unknown lists the window's merges only"
assert_eq '{"eligible":2,"oldest_age_s":10800}' "$(get "$R" backlog)" "AC62 backlog is judged at the window's end"

# Transcript usage: once per agent, and never charged beside the same launch.
use_() { ev "$1" usage "$2" "\"role\":\"developer\",\"agent_id\":\"$3\",\"tokens\":$4"; }
cut_() { disp "$1" stage_interrupted "$2" "$3" "\"role\":\"orchestrator\",\"stage\":\"${5:-developer}\",\"attempt_index\":$4,\"duration_s\":9"; }
: > "$LOG"
start 10:00 1; use_ 10:20 1 a 70; use_ 10:20 1 a 70
attempts 1 0 70 null "one agent's repeated usage fills its dispatch once"
done_ 10:21 1 70
attempts 1 0 70 null "usage that repeats a stage_complete is one charge"
use_ 10:30 1 b 5
attempts 1 0 null null "usage that fits no dispatch makes the total unknown"
: > "$LOG"
use_ 10:20 1 a 70
attempts 1 0 70 null "usage with no recorded dispatch is a launch of its own"
: > "$LOG"
cut_ 10:05 1 1-1 1
attempts 1 1 null null "an interrupted launch with no start is unmeasured, not absent"
: > "$LOG"
began 10:00 1 1-1; began 10:01 1 1-1; use_ 10:20 1 a 70
attempts 1 1 null null "usage does not fill a dispatch whose identity was used twice"
: > "$LOG"
start 10:30 1; use_ 10:20 1 a 70
attempts 1 1 null null "usage older than the only start is not that start's"
pm_() { ev "$1" stage_complete "$2" "\"role\":\"pm\",\"tokens\":$3"; }
: > "$LOG"
pm_ 10:00 5 50; pm_ 10:00 5 50
attempts 1 0 50 null "one orphan completion logged twice is one charge"
ev 10:01 usage null '"role":"pm","agent_id":"p","tokens":50'
attempts 1 0 null null "usage with no issue may repeat an orphan completion: unknown, not two charges"

# compare: a historical window (08:00) beside the pilot's (10:00).
REVIEW="$SANDBOX/review.jsonl"   # the independent reviews, apart from the log
: > "$REVIEW"
bench() {
  python3 -I "$TP" compare --log "$LOG" --review "$REVIEW" --baseline-since 2026-01-01T08:00:00Z --baseline-until 2026-01-01T10:00:00Z \
    --since 2026-01-01T10:00:00Z --until 2026-01-01T12:00:00Z --as-of 2026-01-01T13:00:00Z "$@"
}
# stage <HH:MM> <issue> <dispatch> <role> <tokens> [pr]: one finished launch, 60 s.
stage() {
  disp "$1" stage_start "$2" "$3" "\"role\":\"orchestrator\",\"stage\":\"$4\",\"pr\":${6:-null}"
  disp "$1" stage_complete "$2" "$3" "\"role\":\"$4\",\"verdict\":\"PASS\",\"attempt_index\":1,\"tokens\":$5,\"duration_s\":60"
}
merge_() { ev "$1" merged "$2" "\"role\":\"orchestrator\",\"pr\":$3"; }
# work <HH> <issue> [extra role]: a new issue from its first launch to a reviewed merge.
work() {
  local pr=$(($2 + 100))
  stage "$1:10" "$2" "$2-1" developer 100
  disp "$1:10" developer "$2" "$2-1" "\"role\":\"developer\",\"verdict\":\"PR_OPENED\",\"pr\":$pr"
  [ -z "${3:-}" ] || stage "$1:15" "$2" "$2-3" "$3" 100 "$pr"
  stage "$1:20" "$2" "$2-2" qa 100 "$pr"
  disp "$1:20" qa "$2" "$2-2" "\"role\":\"qa\",\"verdict\":\"PASS\",\"pr\":$pr"
  merge_ "$1:30" "$2" "$pr"
  LOG="$REVIEW" ev "$1:40" trial_quality "$2" "\"pr\":$pr,\"verdict\":\"PASS\",\"by\":\"owner\""
}
# states <report>: the decision, then the five checks.
states() {
  printf '%s' "$1" | python3 -I -c 'import json, sys
r = json.load(sys.stdin)
print(r["decision"], *(r["checks"][k]["status"] for k in ("tokens", "dispatches", "duration_s", "quality", "completion_rate")))'
}
: > "$LOG"
R="$(bench)"
assert_eq "unknown null null null null" \
  "$(states "$R" | cut -d' ' -f1) $(get "$R" pilot.dispatches) $(get "$R" pilot.merges) $(get "$R" pilot.cohort.completed_issues) $(get "$R" pilot.cohort.tokens.total)" \
  "compare: windows with no evidence are unknown, not zero"
for n in 1 2 3 4 5 6 7 8 9 10; do work 08 "$n" reviewer; work 10 "$((n + 10))"; done
cp "$LOG" "$SANDBOX/even.jsonl"
R="$(bench)"
assert_eq "met met met met met met" "$(states "$R")" "compare: every target and the quality floor are met"
assert_eq "33.3 200.0" "$(get "$R" checks.tokens.reduction_percent) $(get "$R" pilot.cohort.tokens.per_completed_issue)" \
  "compare: tokens per completed issue come from stage_complete"
sed 's/T10:40/T10:05/' "$REVIEW" > "$SANDBOX/early.jsonl"
assert_eq "unknown met met met unknown met" "$(states "$(REVIEW="$SANDBOX/early.jsonl"; bench)")" \
  "compare: a pre-merge review cannot attest to the merged result"
ev 12:40 trial_quality 11 '"pr":111,"verdict":"FAIL","by":"owner"'
assert_eq "not_met met met met not_met met" "$(states "$(bench)")" "compare: one failed independent review breaks the floor"
ev 12:41 trial_quality 11 '"pr":111,"verdict":"PASS","by":"owner"'
assert_eq "not_met met met met not_met met" "$(states "$(bench)")" "compare: an in-log PASS cannot undo a reported failure"
cp "$SANDBOX/even.jsonl" "$LOG"; began 11:30 30 30-1
R="$(bench)"
assert_eq "not_met unknown met unknown met not_met null 2000" \
  "$(states "$R") $(get "$R" pilot.cohort.tokens.total) $(get "$R" pilot.cohort.tokens.recorded)" \
  "compare: a pilot launch with no usage is never a saving"
cp "$SANDBOX/even.jsonl" "$LOG"; began 09:30 30 30-1
assert_eq "unknown unknown met unknown met met" "$(states "$(bench)")" "compare: a gap in the baseline leaves the saving unknown"

# gap <label> <function and arguments>: one doubtful record beside the 10+10 complete ones.
gap() {
  local label="$1"
  shift
  cp "$SANDBOX/even.jsonl" "$LOG"; "$@"
  R="$(bench)"
  assert_eq "unknown unknown unknown unknown met met null" "$(states "$R") $(get "$R" checks.dispatches.reduction_percent)" \
    "compare: no saving beside $label"
}
gap "an orphan PM completion" pm_ 11:00 null 50
gap "an orphan PM completion in the baseline" pm_ 09:00 null 50
gap "an unkeyed start" start 11:00 11 docs
gap "an identity that completed twice" ended 11:00 11 11-1 1 100
gap "usage that fits no dispatch" use_ 11:00 11 z 5
gap "a merge of unknown origin" merge_ 11:00 42 142
sed 's/"tokens":100/"tokens":0/' "$SANDBOX/even.jsonl" > "$LOG"
assert_eq "unknown unknown met met met met" "$(states "$(bench)")" "compare: a zero baseline is no saving"
cp "$SANDBOX/even.jsonl" "$LOG"; : > "$SANDBOX/none.jsonl"
assert_eq "unknown unknown unknown unknown met unknown" "$(states "$(bench --baseline-log "$SANDBOX/none.jsonl")")" \
  "compare: a missing baseline is no saving"
cat "$REVIEW" >> "$LOG"                              # the log's own PASS records
assert_eq "unknown met met met unknown met" "$(states "$(REVIEW="$SANDBOX/none.jsonl"; bench)")" \
  "compare: a PASS in the events log is not an independent review"
sed 's/"by":"owner"/"by":"qa"/' "$REVIEW" > "$SANDBOX/self.jsonl"
for f in "$LOG" "$SANDBOX/even.jsonl" "$SANDBOX/self.jsonl"; do
  assert_eq "refused" "$(bench --review "$f" 2>/dev/null || echo refused)" "compare: ${f##*/} is refused as a review"
done

# What a live window holds: a keyed start cut off, an unkeyed one still out, an orphan logged twice.
: > "$LOG"
began 10:00 1 1-1; cut_ 10:10 1 1-1 1; start 10:05 1 qa; pm_ 10:20 null 50; pm_ 10:20 null 50
D="$(get "$(bench)" pilot.dispatches)"
assert_eq "2 1 1 1 1 1 50" "$(for k in starts identified_starts unkeyed_starts interrupted outstanding completions_without_start tokens_without_start; do get "$D" "$k"; done | xargs)" \
  "compare: identified, unkeyed, interrupted, outstanding and orphan dispatches are apart"

# Carryovers, an unexplained merge, and a second PR of one issue.
: > "$LOG"
ev 09:00 pr-opened 40 '"role":"orchestrator","pr":140'; stage 10:05 40 40-1 qa 10 140; merge_ 10:10 40 140
stage 10:05 41 41-1 reviewer 10 141; merge_ 10:10 41 141          # the log starts at its review
merge_ 10:10 42 142
R="$(bench)"
assert_eq '{"new":[],"carryover":["o/r#40 pr=140","o/r#41 pr=141"],"unknown":["o/r#42 pr=142"]}' \
  "$(get "$R" pilot.merges)" "compare: only a recorded start with no PR yet is new work"
: > "$LOG"
merge_ 09:00 43 50; work 10 43
R="$(bench)"
assert_eq '["o/r#43 pr=143"] {"o/r#43":[50,143]} 1' \
  "$(get "$R" pilot.merges.new) $(get "$R" pilot.issues_with_several_prs) $(get "$R" pilot.cohort.completed_issues)" \
  "compare: a new PR of an issue whose old PR merged is new work"

# The first pilot: 12 starts, 10 completions, two aborted QA runs, a QA PASS by hand.
: > "$LOG"
stage 10:00 1 1-1 developer 100
disp 10:00 developer 1 1-1 '"role":"developer","verdict":"PR_OPENED","pr":101'
for n in 2 3 4 5 6 7 8 9; do stage "10:0$n" 1 "1-$n" reviewer 100 101; done
began 10:10 1 1-10; tried 10:11 1 1-10 1 30; ended 10:12 1 1-10 2 100
for n in 11 12; do disp "10:$n" stage_start 1 "1-$n" '"role":"orchestrator","stage":"qa","pr":101'; done
cut_ 10:20 1 1-11 1 qa
ev 10:30 qa 1 '"role":"qa","verdict":"PASS","pr":101,"source":"hand"'; merge_ 10:40 1 101
R="$(bench)"
D="$(get "$R" pilot.dispatches)"
assert_eq "12 10 1 1 1" "$(for k in starts completions failed_launches interrupted_launches retries; do get "$D" "$k"; done | xargs)" \
  "compare: starts, completions, failures, interrupts and retries are apart"
assert_eq '[{"unit":"o/r#1 pr=101","role":"qa","at":"2026-01-01T10:11:00Z","interrupted":true,"verdict":null},{"unit":"o/r#1 pr=101","role":"qa","at":"2026-01-01T10:12:00Z","interrupted":false,"verdict":null}]' \
  "$(get "$D" missing_completions)" "compare: each start with no completion is named"
assert_eq '{"local":[],"remote_or_unproven":["o/r#1 pr=101"],"missing":[]} null 1030' \
  "$(get "$R" pilot.qa) $(get "$R" pilot.cohort.tokens.total) $(get "$R" pilot.cohort.tokens.recorded)" \
  "compare: a remote QA PASS is not local QA, and its cost is unknown"
assert_eq '{"role":"reviewer","units":1,"dispatches":8,"repeat_dispatches":7,"retries":0,"repeat_tokens":700,"most_repeated":"o/r#1 pr=101"}' \
  "$(printf '%s' "$R" | python3 -I -c 'import json, sys; print(json.dumps(json.load(sys.stdin)["pilot"]["hotspots"][0], separators=(",", ":")))')" \
  "compare: the role with the most repeated work comes first"

# A QA FAIL the run stops on as flaky or environment, written by the real
# writers: `done` adds `qa` and the card's `blocked`, then the run its `run_end`.
export PIPELINE_CONFIG="$SANDBOX/events.pipeline.json"
printf '{"vcs":{"provider":"github","repo":"o/r"}}' > "$PIPELINE_CONFIG"
EVENTS="$SANDBOX/.git/talos/events.jsonl"
hook() { bash "$GS/pipeline-hooks.sh" "$@" >/dev/null 2>&1; }
qa_() { hook post_stage qa qa "$1" --pr "$1" --verdict "$2" --summary x; }
qa_fail() { qa_ "$1" FAIL; hook post_stage blocked orchestrator "$1" --pr "$1" --summary x; }
later() { python3 -I "$TP" report --since 2000-01-01T00:00:00Z --until 2099-01-01T00:00:00Z --log "$EVENTS"; }
rm -f "${EVENTS:?}"
mkdir -p "${EVENTS%/*}"
now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
for n in 1 2 3; do
  printf '{"ts":"%s","event":"engineering_handoff","repo":"o/r","issue":%s,"pr":%s,"sha":"a%s"}\n' \
    "$now" "$n" "$n" "$n" >> "$EVENTS"
done
qa_fail 1; hook run_end "stop reason=qa-flaky issue=1 pr=1"
qa_fail 2; hook run_end "stop reason=environment issue=2 pr=2"
qa_fail 3; hook stage_start developer 3 --pr 3                  # a real failure
R="$(later)"
assert_eq '{"product_failures":1,"infrastructure_failures":2}' "$(get "$R" failures)" \
  "AC62 a flaky or environment QA failure is not a product defect"
assert_eq "0" "$(get "$R" engineering.completed)" "AC62 it still leaves completed until QA passes"
assert_eq "$(python3 -I -c 'print(2 / 3)')" "$(get "$R" engineering.first_pass_yield)" \
  "AC62 and does not lower first-pass yield"
qa_ 1 PASS; qa_ 2 PASS; qa_ 3 PASS
assert_eq '["o/r#1","o/r#2"]' "$(get "$(later)" engineering.issues)" \
  "AC62 a QA PASS on that head brings it back, a real defect stays out"

finish
