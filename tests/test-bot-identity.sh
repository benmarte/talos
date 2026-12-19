#!/usr/bin/env bash
# test-bot-identity.sh -- Talos acting as a bot, whose token the `current-user`
# lookup refuses (exit 3): claiming takes issues.assignee as the operator, a
# refused lookup under `self` stops with the fix named, and vcs.commit_author
# signs the commits a stage makes in its worktree.
#
# A copy of scripts/ and agents/ with its own verb-level pipeline-vcs.sh stub;
# everything else is real. Offline.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
P="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-bot.XXXXXX")" || exit 1
trap '_is_trap_owner && rm -rf "$SANDBOX" "$P"' EXIT
cp -R "$TALOS_ROOT/scripts" "$TALOS_ROOT/agents" "$P/" || exit 1
export BOT_FX="$P/fx"
mkdir -p "$BOT_FX" || exit 1
unset TALOS_CLAIM_STATE

cat > "$P/scripts/pipeline-vcs.sh" <<'TALOS_botStubVcs8Qx2Lm4'
#!/usr/bin/env bash
# current-user prints $STUB_CU when set, else exits $STUB_CU_RC (3: refused).
verb="${1:-}"; shift
case "$verb" in
  current-user) [ -z "${STUB_CU:-}" ] || { echo "$STUB_CU"; exit 0; }; exit "${STUB_CU_RC:-3}" ;;
  list-assignees) echo '{"1": ["bob"], "2": ["alice"]}' ;;
  list-issues|view-issue)
    python3 -I -c '
import json, sys
issues = [{"number": n, "title": "t%d" % n, "labels": [{"name": "pipeline:ready"}], "body": "", "state": "open"} for n in (1, 2)]
print(json.dumps(issues if sys.argv[1] == "list-issues" else issues[int(sys.argv[2]) - 1]))' "$verb" "${1:-1}" ;;
  list-prs|list-needs-owner) echo '[]' ;;
  user-id) [ "${1:-}" = alice ] && echo 42 ;;
  *) exit 1 ;;
esac
TALOS_botStubVcs8Qx2Lm4

# cfg <issues.assignee> [extra JSON members]
cfg() {
  printf '{"vcs": {"provider": "github", "repo": "acme/widget"%s}, "base_branch": "main", "pr": {"draft": false}, "issues": {"assignee": "%s"}%s}\n' \
    "${3:-}" "$1" "${2:+, $2}" > talos.pipeline.json
}
next() {  # [env assignments...]: OUT / RC of talos.sh next
  rm -rf "${SANDBOX:?}/.git/talos-lease.ledger" "${SANDBOX:?}/.git/talos-lease.ledger.lock.d"
  OUT="$(env "$@" bash "$P/scripts/talos.sh" next 2>/dev/null </dev/null)"; RC=$?
}

# ── claims under a bot ───────────────────────────────────────────────────────
cfg alice; next STUB_CU_RC=3
assert_eq "0|action=dispatch stage=validator issue=2" "$RC|$OUT" \
  "AC1 a refused current-user with issues.assignee alice routes alice's #2 and skips bob's #1"

cfg self; next STUB_CU_RC=3
assert_eq "1|stop reason=identity-refused fix=issues.assignee" "$RC|$OUT" \
  "AC2 a refused current-user under issues.assignee self stops and names issues.assignee"
cfg self '"identity": {"name": "alice"}'; next STUB_CU_RC=3
assert_eq "0|action=dispatch stage=validator issue=2" "$RC|$OUT" "identity.name set: no stop, claims as that login"
cfg self; next STUB_CU_RC=1
assert_eq "0|action=dispatch stage=validator issue=1" "$RC|$OUT" "no identity to look up (file mode): unfiltered as before"

cfg self; next STUB_CU=alice
assert_eq "0|action=dispatch stage=validator issue=2" "$RC|$OUT" \
  "AC4 current-user answering normally routes the token user's issue as before"

# ── vcs.commit_author on a stage worktree commit ─────────────────────────────
commit_as() {  # <vcs extra members>: one stage commit through pipeline-agent.sh
  cfg alice '"agents": {"runner": "custom", "runner_cmd": "git commit -q --allow-empty -m stage-commit"}' "$1"
  TALOS_ISSUE=5 bash "$P/scripts/pipeline-agent.sh" developer "task" >/dev/null 2>"$P/agent.err" </dev/null
  AUTH="$(git log -1 --format='%an <%ae>|%cn <%ce>')"
  TRAILER="$(git log -1 --format='%(trailers:key=Co-authored-by,valueonly)' | sed '/^$/d')"
}
BOT="agents[bot] <1+agents[bot]@users.noreply.github.com>"
commit_as ", \"commit_author\": \"$BOT\""
assert_eq "$BOT|$BOT|alice <42+alice@users.noreply.github.com>" "$AUTH|$TRAILER" \
  "AC3 vcs.commit_author is the author and committer and the assignee's noreply address is a Co-authored-by trailer"
git config core.hooksPath missing-hooks
commit_as ", \"commit_author\": \"$BOT\""
git config --unset core.hooksPath
assert_eq "$BOT|$BOT|" "$AUTH|$TRAILER" "a hooks path that is not one existing directory: author kept, hooks left alone"
commit_as ""
assert_eq "talos-test <test@talos.invalid>|talos-test <test@talos.invalid>|" "$AUTH|$TRAILER" \
  "vcs.commit_author unset: the commit keeps today's author and carries no trailer"

finish
