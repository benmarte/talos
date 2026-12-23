# design-gate-lib.sh -- shared setup of the design gate tests (#1660); source it
# after helpers.sh. The real talos.sh, pipeline-vcs.sh and pipeline-next.py run
# against a stateful fake GitHub (tests/stubs/gh-design in front of
# tests/stubs/gh): labels, comments and the label history live in $FH, so a pass
# sees what the pass before it wrote, and any call can be made to fail. Talos runs
# as `x`; `owner` is the one approver. $STUB_CLOCK gives every comment and label
# change its own time, in the order the test makes them.
make_sandbox || exit 1
use_stubs
export FH="$SANDBOX/fh"
mkdir -p "$FH/fail" "$FH/do" "$SANDBOX/bin"
export FH_REAL_GH="$STUBS_DIR/gh"
cp "$STUBS_DIR/gh-design" "$SANDBOX/bin/gh"
export PATH="$SANDBOX/bin:$PATH"
export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0 STUB_CURRENT_USER=x
export STUB_ISSUE_TITLE="Login hardening" STUB_ISSUE_BODY="Plain body."
export STUB_CLOCK="$SANDBOX/clock"
unset TALOS_ROLE
ERR="$SANDBOX/stderr"
GS="$SANDBOX/scripts"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/" 2>/dev/null
cp -R "$TALOS_ROOT"/templates/. "$SANDBOX/templates/"
cp "$TALOS_ROOT"/agents/*.md "$SANDBOX/agents/"
TN="$GS/talos.sh"
VCS="$GS/pipeline-vcs.sh"
NEXT="$GS/pipeline-next.py"
# The collect, built from the fake's state with issue_lists' own rules
# (pipeline-next.py): queued = ready; inflight = confirmed or dev, not ready, no
# PR, not blocked or needs-owner; design = the issues with a PR and a design label.
cat > "$GS/pipeline-status-file.sh" <<'TALOS_collectQm3Lw8Zt'
#!/usr/bin/env bash
python3 -I -c '
import glob, json, os, sys
fh = sys.argv[1]
issues = {}
for f in glob.glob(fh + "/labels.*"):
    issues[int(f.rsplit(".", 1)[1])] = set(l for l in open(f).read().split("\n") if l)
prs = json.load(open(fh + "/collect-prs.json")) if os.path.exists(fh + "/collect-prs.json") else []
pr_issues = set(p["issue"] for p in prs)
queued = sorted(n for n in issues if "pipeline:ready" in issues[n])
inflight = sorted(n for n in issues if n not in queued and n not in pr_issues
                  and not (issues[n] & {"pipeline:blocked", "pipeline:needs-owner"})
                  and (issues[n] & {"pipeline:confirmed", "pipeline:dev"}))
late = sorted(n for n in issues if n in pr_issues and any(l.lower().startswith("design:") for l in issues[n]))
print(json.dumps(dict({"prs": prs, "pr_total": len(prs), "ignored": 0, "queued": queued, "inflight": inflight,
                  "blocked": sorted(["issue", n] for n in issues if "pipeline:blocked" in issues[n]),
                  "held": [n for n in queued if "pipeline:needs-owner" in issues[n]], "owners": [], "capped": []},
                      **({"design": late} if late else {}))))
' "${FH:?}"
TALOS_collectQm3Lw8Zt
for s in pipeline-notify.sh pipeline-hooks.sh pipeline-status.sh pipeline-events.sh; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$GS/$s"
done
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
# $APPROVERS: design.approvers as JSON (default ["owner"])
# cfg [<design.approval, - for no key>] [<roles.designer>] [<risk areas JSON>] [<more top-level JSON members>]
cfg() {
  local a=""
  [ "${1-owner}" = "-" ] || a=", \"design\": {\"approval\": \"${1-owner}\", \"approvers\": ${APPROVERS-[\"owner\"]}}"
  printf '{"vcs": {"provider": "%s", "repo": "acme/widget"}, "comments": {"enabled": false}, "issues": {"max_parallel": 4}, "roles": {"validator": true, "planner": false, "pm": true, "pm_skip_when_spec_present": false, "designer": %s}, "pipeline": {"risk_areas": %s}%s%s}' \
    "${PROVIDER_UNDER_TEST:-github}" "${2:-true}" "${3:-[]}" "$a" "${4:+, $4}" > "$PIPELINE_CONFIG"
}
SPEC="**PM spec:** login

**Acceptance criteria:**
- [ ] AC1 a login with a bad MFA code is refused (test)

**Tests:** \`tests/test-login.sh\`"
# section <word>: a design section; its fence holds a `## ` line that ends nothing
section() { printf '## Design\nkind: flow\n\n```mermaid\nflowchart LR\n## %s\n  login --> %s\n```\n\n### Notes\n- %s' "$1" "$1" "$1"; }
spec() { printf '%s\n\n%s\n' "$SPEC" "$(section "$1")"; }
# sha <word> [<files digest>]: the hash of that section as the spec defines it,
# computed here: the SHA-256 of its text and, with attached files, their digest
sha() {
  section "$1" | python3 -I -c 'import hashlib, sys
t = sys.stdin.buffer.read() + (b"\n\0files=" + sys.argv[1].encode() if sys.argv[1] else b"")
print(hashlib.sha256(t).hexdigest())' "${2:-}"
}
# The gate's own comments, as it writes them (the last line is what counts)
review() { printf 'Design review needed for #22.\n\n<!-- talos:design-review sha=%s -->' "$1"; }
# (what the owner did is in the label history: approved(), below)
approval() { printf 'Approved.\n\n<!-- talos:design-approved sha=%s -->' "$1"; }
dispatched() { printf 'Design changes are requested.\n\n<!-- talos:design-dispatch sha=%s -->' "$1"; }
note() { printf 'A note.\n\n<!-- talos:design-note kind=%s sha=%s -->' "$1" "$2"; }
# thread <n> LOGIN BODY ...: issue n's comments, oldest first. The label history is
# not touched: what is in it is older than each of them.
thread() {
  local n="$1" first
  shift
  first="$(cat "$STUB_CLOCK" 2>/dev/null || echo 0)"
  "$STUBS_DIR/stub-clock" "$(($# / 2))" > /dev/null
  python3 -I -c '
import json, sys, time
first, a = int(sys.argv[2]) + 1, sys.argv[3:]
json.dump([dict(id=i + 1, user=dict(login=a[2 * i]),
                created_at=time.strftime("%Y-%m-%dT%H:%M:00Z", time.gmtime(1767225600 + 60 * (first + i))),
                html_url="https://github.com/acme/widget/issues/1#issuecomment-%d" % (i + 1), body=a[2 * i + 1])
           for i in range(len(a) // 2)], open(sys.argv[1], "w"))' "$FH/comments.$n.json" "$first" "$@"
}
# say <n> LOGIN BODY: one more comment
say() {
  python3 -I -c '
import json, os, sys
f = sys.argv[1]
c = json.load(open(f)) if os.path.exists(f) else []
c.append(dict(id=max([x["id"] for x in c] + [0]) + 1, user=dict(login=sys.argv[2]),
              created_at=sys.argv[4], body=sys.argv[3]))
json.dump(c, open(f, "w"))' "$FH/comments.$1.json" "$2" "$3" "$("$STUBS_DIR/stub-clock")"
}
# answer <n> <login> on|off <label>: what that person does with one label
answer() { FH="$FH" "$SANDBOX/bin/gh" --fh-label "$@"; }
# labels <n> <label>...: issue n's labels, set by the owner now: a design label that
# is on comes off first, so each one listed is a new act of the owner (LABEL_ACTOR);
# L <n>: read them, sorted
labels() {
  local n="$1" l; shift
  touch "$FH/labels.$n"
  while IFS= read -r l; do
    [ -z "$l" ] || answer "$n" "${LABEL_ACTOR:-owner}" off "$l"
  done <<< "$(grep -i '^design:' "$FH/labels.$n")"
  : > "$FH/labels.$n"
  for l in "$@"; do
    case "$l" in [Dd]esign:*) answer "$n" "${LABEL_ACTOR:-owner}" on "$l" ;; *) printf '%s\n' "$l" >> "$FH/labels.$n" ;; esac
  done
}
# approved <n>: the owner approves the design last put up, and Talos takes the label off
approved() { answer "$1" owner on design:approved; answer "$1" x off design:approved; }
L() { sort "$FH/labels.$1" | paste -sd' ' -; }
# matching <n> <text>: how many of issue n's comments hold it; comments <n>: how many there are
matching() { python3 -I -c 'import json, sys; print(sum(sys.argv[2] in c["body"] for c in json.load(open(sys.argv[1]))))' "$FH/comments.$1.json" "$2"; }
comments() { python3 -I -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$FH/comments.$1.json"; }
last_comment() { python3 -I -c 'import json, sys; sys.stdout.write(json.load(open(sys.argv[1]))[-1]["body"])' "$FH/comments.$1.json"; }
# outage <key> <status>[rl] [<count> [<skip>]]: the fake's failure switch (see gh-design)
outage() { local k="$1"; shift; printf '%s\n' "$*" > "$FH/fail/$k"; }
heal() { rm -f "$FH"/fail/* "$FH"/do/*; }
# during <key> <k> <shell>: what somebody else does at the k-th call of <key> in a pass
during() { printf '%s\n' "$3" > "$FH/do/$1.$2"; }
# forget: the scratch files `next` keeps beside the lease ledger
forget() { rm -f "$(git -C "$SANDBOX" rev-parse --absolute-git-dir)"/talos-design-*; }
# reads: the provider reads of the last pass (a GraphQL query is a POST)
reads() { grep -c '^api -i' "$FH/calls.log" | awk -v w="$(writes)" '{ print $1 - w }'; }
# writes: the calls of the last pass that change the issue (comments and labels)
writes() { grep -E -- '-X (POST|DELETE|PATCH|PUT) ' "$FH/calls.log" | grep -vc ' graphql$' || true; }
# nx [<n>]: talos.sh next [--issue n]; OUT, RC, stderr in $ERR
nx() {
  reset_leases
  rm -f "$FH"/count.*
  : > "$FH/calls.log"
  if [ -n "${1:-}" ]; then OUT="$(bash "$TN" next --issue "$1" 2>"$ERR")"; else OUT="$(bash "$TN" next 2>"$ERR")"; fi
  RC=$?
}
# expect <n|""> <line> <label>: that pass answers exactly this line, exit 0
expect() { nx "$1"; assert_eq_ctx "0:$2" "$RC:$OUT" "$3" "$(cat "$ERR")"; }
SUM="$SANDBOX/summary.txt"
printf 'design: done\n' > "$SUM"
done_role() { rm -f "$FH"/count.*; : > "$FH/calls.log"; OUT="$(bash "$TN" done "$1" --issue "$2" --summary-file "$SUM" 2>"$ERR" < /dev/null)"; RC=$?; }
state() { bash "$VCS" design-state "$1" 2>>"$ERR"; }
# field <key>: that key of the JSON object on stdin
field() { python3 -I -c 'import json, sys; v = json.load(sys.stdin)[sys.argv[1]]; print(v if isinstance(v, str) else json.dumps(v))' "$1"; }
DEVELOPER="action=dispatch stage=developer issue=22"
DESIGNER="action=dispatch stage=designer issue=22"
WAIT="action=wait reason=design-review issue=22"
# use_agent_stub: pipeline-agent.sh becomes a stub for `talos.sh run`.
# $FH/agent/hook.<role>[.<k>] is sourced (the stage's side effects; k = the k-th
# dispatch of that role) and its final message is $FH/agent/message.<role>, else
# "<role>: done".
use_agent_stub() {
  mkdir -p "$FH/agent"
  cat > "$GS/pipeline-agent.sh" <<'TALOS_agentHk5Rb2Xn'
#!/usr/bin/env bash
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${FH:?}/agent"; role="$1"
cat > "$d/last-prompt.$role"
printf 'agent %s issue=%s\n' "$role" "${TALOS_ISSUE-?}" >> "$d/journal"
cnt="$(grep -c "^agent $role " "$d/journal")"
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; elif [ -f "$d/hook.$role" ]; then . "$d/hook.$role"; fi
if [ -f "$d/message.$role" ]; then cat "$d/message.$role"; else printf '%s: done\n' "$role"; fi
TALOS_agentHk5Rb2Xn
}
run_talos() { reset_leases; : > "$FH/calls.log"; OUT="$(bash "$TN" run "$@" 2>"$ERR")"; RC=$?; }
journal() { [ ! -f "$FH/agent/journal" ] || paste -sd';' - < "$FH/agent/journal"; }
