#!/usr/bin/env bash
# Tests for pipeline-vcs.sh record-attempt / read-attempt / check-attempt.
# Covers all 7 [test] acceptance criteria from the PM spec (issue #56) plus:
#  - corrupted marker fails-closed
#  - per-stage count resets on stage change; total does NOT
#  - total ceiling blocks even when per-stage resets (ping-pong)
#  - no marker treated as zero attempts
# Every test can fail: disabling the feature causes RED.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

# GET /user answers "bot": the account that posted the fixture markers below
# (marker-author trust itself is test-marker-author-trust.sh's subject).
export STUB_CURRENT_USER=bot

# Isolated config — avoids bleeding in any real talos.pipeline.yml
cat > "$SANDBOX/talos.pipeline.json" <<'EOF'
{"limits": {"max_fix_attempts": 3, "max_total_dispatches": 8}}
EOF
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"

# ── Helper: build a JSON comments array with a talos:attempt marker ────────────
# mk_attempt_comment <stage> <count> <total>
# Produces a single-comment JSON array whose body ends with the marker line.
mk_attempt_comment() {
  local stage="$1" count="$2" total="$3"
  printf '[{"body":"Talos attempt record\\n<!-- talos:attempt stage=%s count=%s total=%s -->"}]' \
    "$stage" "$count" "$total"
}

# ── Helpers: run each verb, capturing output and/or exit code separately ───────

# read_attempt <comments_json>  — stdout only
read_attempt() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" read-attempt 42 2>/dev/null
}
read_attempt_rc() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" read-attempt 42 >/dev/null 2>&1; echo $?
}
read_attempt_err() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" read-attempt 42 2>&1 >/dev/null
}

# check_attempt <comments_json>  — stdout+stderr only
check_attempt_out() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" check-attempt 42 2>&1
}
check_attempt_rc() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" check-attempt 42 >/dev/null 2>&1; echo $?
}

# record_attempt <comments_json> <stage>  — stdout only
record_attempt_out() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" record-attempt 42 "$2" 2>/dev/null
}
record_attempt_rc() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" record-attempt 42 "$2" >/dev/null 2>&1; echo $?
}
record_attempt_err() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
    bash "$VCS" record-attempt 42 "$2" 2>&1 >/dev/null
}

# ═══════════════════════════════════════════════════════════════════════════════
# [test] No marker present → behaves as zero attempts (deliberate, not accidental)
# ═══════════════════════════════════════════════════════════════════════════════

out="$(read_attempt '[]')"; rc="$(read_attempt_rc '[]')"
assert_exit_code 0 "$rc" "no marker: read-attempt exits 0"
assert_contains "$out" "count=0" "no marker: count is 0"
assert_contains "$out" "total=0" "no marker: total is 0"

rc_ca="$(check_attempt_rc '[]')"
assert_exit_code 0 "$rc_ca" "no marker: check-attempt exits 0 (below limit)"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] record-attempt posts a marker comment (URL returned) and exits 0
# when below both ceilings
# ═══════════════════════════════════════════════════════════════════════════════

: > "$GH_LOG"
out_r1="$(record_attempt_out '[]' qa)"; rc_r1="$(record_attempt_rc '[]' qa)"
assert_exit_code 0 "$rc_r1" "record-attempt first qa: exits 0 (count=1 below limit)"
assert_contains "$out_r1" "stage=qa" "record-attempt first qa: stdout reports stage"
assert_contains "$out_r1" "count=1"  "record-attempt first qa: count=1"
assert_contains "$out_r1" "total=1"  "record-attempt first qa: total=1"
assert_contains "$(cat "$GH_LOG")" "issues/42/comments payload=" "record-attempt: posted via gh"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] per-stage count increments on same stage; total also increments
# ═══════════════════════════════════════════════════════════════════════════════

prior_1="$(mk_attempt_comment qa 1 1)"
out_r2="$(record_attempt_out "$prior_1" qa)"; rc_r2="$(record_attempt_rc "$prior_1" qa)"
assert_exit_code 0 "$rc_r2" "same-stage second attempt: exits 0 (count=2 below limit 3)"
assert_contains "$out_r2" "count=2" "same stage: count increments to 2"
assert_contains "$out_r2" "total=2" "same stage: total increments to 2"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] per-stage count resets when blocking stage changes; total does NOT
# ═══════════════════════════════════════════════════════════════════════════════

prior_qa2="$(mk_attempt_comment qa 2 5)"
out_sc="$(record_attempt_out "$prior_qa2" reviewer)"; rc_sc="$(record_attempt_rc "$prior_qa2" reviewer)"
assert_exit_code 0 "$rc_sc" "stage change: exits 0 (new stage count=1)"
assert_contains "$out_sc" "stage=reviewer" "stage change: new stage reported"
assert_contains "$out_sc" "count=1"        "stage change: per-stage count reset to 1"
assert_contains "$out_sc" "total=6"        "stage change: total kept incrementing (was 5 → 6)"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] per-stage ceiling (max_fix_attempts) blocks when count >= limit
# ═══════════════════════════════════════════════════════════════════════════════

# check-attempt: count=3 equals max_fix_attempts=3 → blocked
prior_qa3="$(mk_attempt_comment qa 3 3)"
out_ca3="$(check_attempt_out "$prior_qa3")"; rc_ca3="$(check_attempt_rc "$prior_qa3")"
assert_exit_code 1 "$rc_ca3" "check-attempt: per-stage limit reached → exit 1"
assert_contains "$out_ca3" "BLOCKED" "check-attempt: per-stage blocked message"

# record-attempt: the third round runs (a cap of 3 allows 3, #1688), the fourth does not
assert_exit_code 0 "$(record_attempt_rc "$(mk_attempt_comment qa 2 2)" qa)" \
  "record-attempt: the round that reaches max_fix_attempts runs"
assert_exit_code 1 "$(record_attempt_rc "$prior_qa3" qa)" "record-attempt: exits 1 over max_fix_attempts"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] total ceiling trips even when per-stage counts keep resetting
# (the ping-pong loophole: QA → reviewer → QA → reviewer … must terminate)
# ═══════════════════════════════════════════════════════════════════════════════

# check-attempt: total=8 equals max_total_dispatches=8, per-stage count=1 (would not trip)
prior_pp="$(mk_attempt_comment qa 1 8)"
out_pp="$(check_attempt_out "$prior_pp")"; rc_pp="$(check_attempt_rc "$prior_pp")"
assert_exit_code 1 "$rc_pp" "check-attempt: total ceiling blocks ping-pong → exit 1"
assert_contains "$out_pp" "BLOCKED" "check-attempt: total ceiling message"

# record-attempt: the eighth round runs, the ninth does not (#1688)
assert_exit_code 0 "$(record_attempt_rc "$(mk_attempt_comment reviewer 1 7)" qa)" \
  "record-attempt: the round that reaches max_total_dispatches runs"
assert_exit_code 1 "$(record_attempt_rc "$prior_pp" qa)" "record-attempt: exits 1 over max_total_dispatches"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] corrupted/unparseable marker FAILS CLOSED (must NOT treat as zero)
# ═══════════════════════════════════════════════════════════════════════════════

# Unknown stage — not in KNOWN_STAGES → fail-closed
corrupt_stage='[{"body":"Talos attempt record\n<!-- talos:attempt stage=badstage count=1 total=1 -->"}]'
rc_cs="$(read_attempt_rc "$corrupt_stage")"
err_cs="$(read_attempt_err "$corrupt_stage")"
assert_exit_code 1 "$rc_cs" "corrupted marker (unknown stage): read-attempt exits 1 (fail-closed)"
assert_contains "$err_cs" "fail-closed" "corrupted marker: fail-closed reason in stderr"

# total < count — logically impossible → fail-closed
corrupt_order='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count=5 total=2 -->"}]'
rc_co="$(read_attempt_rc "$corrupt_order")"
assert_exit_code 1 "$rc_co" "corrupted marker (total < count): fails closed"

# count=abc — non-numeric count; LOOSE_RE finds it, STRICT_RE cannot parse → fail-closed
corrupt_abc='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count=abc total=1 -->"}]'
rc_abc="$(read_attempt_rc "$corrupt_abc")"
err_abc="$(read_attempt_err "$corrupt_abc")"
assert_exit_code 1 "$rc_abc" "corrupt marker (count=abc): read-attempt exits 1 (fail-closed)"
assert_contains "$err_abc" "fail-closed" "corrupt marker (count=abc): fail-closed in stderr"

# count=-1 — negative count; not matched by \d+ → fail-closed
corrupt_neg='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count=-1 total=1 -->"}]'
rc_neg="$(read_attempt_rc "$corrupt_neg")"
err_neg="$(read_attempt_err "$corrupt_neg")"
assert_exit_code 1 "$rc_neg" "corrupt marker (count=-1): read-attempt exits 1 (fail-closed)"
assert_contains "$err_neg" "fail-closed" "corrupt marker (count=-1): fail-closed in stderr"

# count= (empty) — empty count field → fail-closed
corrupt_empty_count='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count= total=1 -->"}]'
rc_ec="$(read_attempt_rc "$corrupt_empty_count")"
err_ec="$(read_attempt_err "$corrupt_empty_count")"
assert_exit_code 1 "$rc_ec" "corrupt marker (count=empty): read-attempt exits 1 (fail-closed)"
assert_contains "$err_ec" "fail-closed" "corrupt marker (count=empty): fail-closed in stderr"

# total missing — no total= field at all → fail-closed
corrupt_no_total='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count=1 -->"}]'
rc_nt="$(read_attempt_rc "$corrupt_no_total")"
err_nt="$(read_attempt_err "$corrupt_no_total")"
assert_exit_code 1 "$rc_nt" "corrupt marker (total missing): read-attempt exits 1 (fail-closed)"
assert_contains "$err_nt" "fail-closed" "corrupt marker (total missing): fail-closed in stderr"

# stage=notarealstage — unknown stage name (semantic check) → fail-closed
corrupt_nostage='[{"body":"Talos attempt record\n<!-- talos:attempt stage=notarealstage count=1 total=1 -->"}]'
rc_nst="$(read_attempt_rc "$corrupt_nostage")"
err_nst="$(read_attempt_err "$corrupt_nostage")"
assert_exit_code 1 "$rc_nst" "corrupt marker (stage=notarealstage): read-attempt exits 1 (fail-closed)"
assert_contains "$err_nst" "fail-closed" "corrupt marker (stage=notarealstage): fail-closed in stderr"

# truncated marker — missing all fields → fail-closed
corrupt_trunc='[{"body":"Talos attempt record\n<!-- talos:attempt -->"}]'
rc_tr="$(read_attempt_rc "$corrupt_trunc")"
err_tr="$(read_attempt_err "$corrupt_trunc")"
assert_exit_code 1 "$rc_tr" "corrupt marker (truncated, no fields): read-attempt exits 1 (fail-closed)"
assert_contains "$err_tr" "fail-closed" "corrupt marker (truncated): fail-closed in stderr"

# marker with embedded literal \n (backslash-n) in a field value → fail-closed
# JSON \\n → literal backslash-n (two chars) in the Python string, so the
# marker stays on one last-line; LOOSE_RE sees it, STRICT_RE rejects it.
corrupt_enl='[{"body":"Talos attempt record\n<!-- talos:attempt stage=qa count=1\\ntotal=1 -->"}]'
rc_enl="$(read_attempt_rc "$corrupt_enl")"
err_enl="$(read_attempt_err "$corrupt_enl")"
assert_exit_code 1 "$rc_enl" "corrupt marker (embedded literal backslash-n): read-attempt exits 1 (fail-closed)"
assert_contains "$err_enl" "fail-closed" "corrupt marker (embedded literal backslash-n): fail-closed in stderr"

# All three verbs must propagate the fail-closed signal (spot-check with count=abc marker).
rc_ca_corrupt="$(check_attempt_rc "$corrupt_abc")"
assert_exit_code 1 "$rc_ca_corrupt" "corrupt marker: check-attempt also exits 1 (fail-closed)"
rc_ra_corrupt="$(record_attempt_rc "$corrupt_abc" qa)"
assert_exit_code 1 "$rc_ra_corrupt" "corrupt marker: record-attempt also exits 1 (fail-closed)"

# Regression: no marker at all must still exit 0 with count=0 (not treated as corrupt).
out_reg_none="$(read_attempt '[]')"; rc_reg_none="$(read_attempt_rc '[]')"
assert_exit_code 0 "$rc_reg_none" "regression: no marker → exit 0 (not corrupt)"
assert_contains "$out_reg_none" "count=0" "regression: no marker → count=0"

# Regression: a well-formed marker must still exit 0 with correct values.
valid_reg="$(mk_attempt_comment qa 2 5)"
out_reg_valid="$(read_attempt "$valid_reg")"; rc_reg_valid="$(read_attempt_rc "$valid_reg")"
assert_exit_code 0 "$rc_reg_valid" "regression: valid marker → exit 0"
assert_contains "$out_reg_valid" "count=2" "regression: valid marker → count=2"
assert_contains "$out_reg_valid" "total=5" "regression: valid marker → total=5"

# Marker inside a fenced block must NOT win — it is not the last line
fenced_marker='[{"body":"```\n<!-- talos:attempt stage=qa count=99 total=99 -->\n```\nsome text after"}]'
out_fm="$(read_attempt "$fenced_marker")"; rc_fm="$(read_attempt_rc "$fenced_marker")"
assert_exit_code 0 "$rc_fm" "marker inside fenced block: ignored, exits 0"
assert_contains "$out_fm" "count=0" "marker inside fenced block: treated as no marker (zero)"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] read-attempt: most-recent (newest) marker wins when multiple exist
# GitHub returns comments oldest-first; we search newest-first
# ═══════════════════════════════════════════════════════════════════════════════

two_markers='[
  {"body":"old record\n<!-- talos:attempt stage=qa count=1 total=1 -->"},
  {"body":"newer record\n<!-- talos:attempt stage=qa count=2 total=2 -->"}
]'
out_2m="$(read_attempt "$two_markers")"; rc_2m="$(read_attempt_rc "$two_markers")"
assert_exit_code 0 "$rc_2m" "multiple markers: exits 0"
assert_contains "$out_2m" "count=2" "multiple markers: newest wins (count=2)"
assert_contains "$out_2m" "total=2" "multiple markers: newest wins (total=2)"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] dry-run mode prints description and makes no issue comment writes
# ═══════════════════════════════════════════════════════════════════════════════

: > "$GH_LOG"
out_dr="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" --dry-run record-attempt 42 qa 2>&1)"
rc_dr=$?
assert_exit_code 0 "$rc_dr" "dry-run record-attempt: exits 0"
assert_contains "$out_dr" "[dry-run]" "dry-run record-attempt: prints dry-run marker"
assert_contains "$out_dr" "record-attempt" "dry-run record-attempt: names the verb"
# Only repo-detection may appear; no "/comments payload=" write should be logged
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" "dry-run record-attempt: no issue comment write"

out_dr2="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" --dry-run read-attempt 42 2>&1)"
assert_contains "$out_dr2" "[dry-run]" "dry-run read-attempt: prints dry-run marker"

out_dr3="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" --dry-run check-attempt 42 2>&1)"
assert_contains "$out_dr3" "[dry-run]" "dry-run check-attempt: prints dry-run marker"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] record-attempt verifies the write landed (empty URL → exit 1)
# ═══════════════════════════════════════════════════════════════════════════════

# The comment POST answers 200 with an empty body: the write cannot be confirmed.
github_leg gh
printf '%s\n' '[]' '200' > "$CURL_QUEUE"
out_nw="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" record-attempt 42 qa 2>&1)"; rc_nw=$?
assert_exit_code 1 "$rc_nw" "record-attempt: exits 1 when comment URL not returned"
assert_contains "$out_nw" "failed to post" "record-attempt: explains failed write"

# ═══════════════════════════════════════════════════════════════════════════════
# [test] custom limits from config are respected
# ═══════════════════════════════════════════════════════════════════════════════

cat > "$SANDBOX/talos-custom.json" <<'EOF'
{"limits": {"max_fix_attempts": 2, "max_total_dispatches": 4}}
EOF
prior_custom="$(mk_attempt_comment qa 2 2)"
rc_cust="$(STUB_ISSUE_COMMENTS_JSON="$prior_custom" PIPELINE_CONFIG="$SANDBOX/talos-custom.json" \
  bash "$VCS" check-attempt 42 >/dev/null 2>&1; echo $?)"
assert_exit_code 1 "$rc_cust" "custom limits: max_fix_attempts=2 triggers at count=2"

prior_tot4="$(mk_attempt_comment qa 1 4)"
rc_tot="$(STUB_ISSUE_COMMENTS_JSON="$prior_tot4" PIPELINE_CONFIG="$SANDBOX/talos-custom.json" \
  bash "$VCS" check-attempt 42 >/dev/null 2>&1; echo $?)"
assert_exit_code 1 "$rc_tot" "custom limits: max_total_dispatches=4 triggers at total=4"

# ═══════════════════════════════════════════════════════════════════════════════
# Issue #66 Part B: quoted-marker guard in read-attempt (already present — confirmed)
# The fenced-block test above already exercises the last-line rule for read-attempt.
# These additional tests confirm read-attempt rejects a marker when text follows it.
# ═══════════════════════════════════════════════════════════════════════════════

# A comment with a reply quote: the marker is inside the quote, not the last line.
quoted_attempt='[{"body":"> <!-- talos:attempt stage=qa count=99 total=99 -->\n\nI am quoting the above.","author":{"login":"trusted-bot"}}]'
out_qa="$(read_attempt "$quoted_attempt")"; rc_qa="$(read_attempt_rc "$quoted_attempt")"
assert_exit_code 0 "$rc_qa" "quoted attempt marker: read-attempt exits 0 (no marker found)"
assert_contains "$out_qa" "count=0" "quoted attempt marker: treated as no marker (zero)"

# ═══════════════════════════════════════════════════════════════════════════════
# Issue #66 Part A: trusted-author allow-list for read-attempt
# ═══════════════════════════════════════════════════════════════════════════════

# mk_attempt_comment_author <stage> <count> <total> <author-login>
mk_attempt_comment_author() {
  printf '[{"body":"Talos attempt record\\n<!-- talos:attempt stage=%s count=%s total=%s -->","author":{"login":"%s"}}]' \
    "$1" "$2" "$3" "$4"
}

# read_attempt_cfg <comments_json> <config_file> — run with specific config
read_attempt_cfg() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$2" \
    bash "$VCS" read-attempt 42 2>/dev/null
}
read_attempt_cfg_rc() {
  STUB_ISSUE_COMMENTS_JSON="$1" PIPELINE_CONFIG="$2" \
    bash "$VCS" read-attempt 42 >/dev/null 2>&1; echo $?
}

# [test] with trusted_authors configured, a marker from an untrusted author is skipped
# (treated as no marker — continues to next comment; does not fail-closed).
cat > "$SANDBOX/talos-trusted.json" <<'EOF'
{"limits": {"max_fix_attempts": 3, "max_total_dispatches": 8},
 "markers": {"trusted_authors": ["trusted-bot"]}}
EOF
_untrusted_attempt="$(mk_attempt_comment_author qa 5 5 "evil-commenter")"
out_ua="$(read_attempt_cfg "$_untrusted_attempt" "$SANDBOX/talos-trusted.json")"
rc_ua="$(read_attempt_cfg_rc "$_untrusted_attempt" "$SANDBOX/talos-trusted.json")"
assert_exit_code 0 "$rc_ua" "untrusted author attempt: read-attempt exits 0 (skip, not fail)"
assert_contains "$out_ua" "count=0" "untrusted author attempt: marker skipped → zero (untrusted)"

# [test] EXIT-ZERO PROOF: a trusted author's marker IS accepted (fix must not over-correct).
_trusted_attempt="$(mk_attempt_comment_author qa 2 5 "trusted-bot")"
out_ta="$(read_attempt_cfg "$_trusted_attempt" "$SANDBOX/talos-trusted.json")"
rc_ta="$(read_attempt_cfg_rc "$_trusted_attempt" "$SANDBOX/talos-trusted.json")"
assert_exit_code 0 "$rc_ta" "trusted author attempt: read-attempt exits 0 (exit-zero proof)"
assert_contains "$out_ta" "count=2" "trusted author attempt: marker accepted, count=2"
assert_contains "$out_ta" "total=5" "trusted author attempt: marker accepted, total=5"

# [test] with markers.trusted_authors absent/empty, the resolved operator identity
# (GET /user) is the one trusted author: the operator's own marker counts.
# Config used: $PIPELINE_CONFIG which has no markers.trusted_authors key.
_any_attempt="$(mk_attempt_comment qa 3 7)"
out_fo="$(STUB_ISSUE_COMMENTS_JSON="$_any_attempt" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" read-attempt 42 2>/dev/null)"
rc_fo="$(STUB_ISSUE_COMMENTS_JSON="$_any_attempt" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" read-attempt 42 >/dev/null 2>&1; echo $?)"
assert_exit_code 0 "$rc_fo" "unconfigured trusted_authors read-attempt: exits 0"
assert_contains "$out_fo" "count=3" \
  "unconfigured trusted_authors read-attempt: the operator's own marker counts"
assert_not_contains "$out_fo" "talos:marker-authors-unverified" \
  "unconfigured trusted_authors read-attempt: identity resolved, nothing unverified"

# GET /user refused (an Actions GITHUB_TOKEN, a GitHub App token) and no
# trusted_authors: fail closed -- the marker is not counted, and stderr says how to fix it.
err_fo="$(STUB_CURRENT_USER_STATUS=403 STUB_ISSUE_COMMENTS_JSON="$_any_attempt" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" read-attempt 42 2>&1 >/dev/null)"
out_fo="$(STUB_CURRENT_USER_STATUS=403 STUB_ISSUE_COMMENTS_JSON="$_any_attempt" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" read-attempt 42 2>/dev/null)"
assert_contains "$out_fo" "count=0" "refused identity read-attempt: the marker is not counted (fail closed)"
assert_contains "$err_fo" "markers.trusted_authors is not set" "refused identity read-attempt: stderr names the fix"

# ─────────────────────────────────────────────────────────────────────────────
# #172: record-attempt --idempotency-key idempotency
# ─────────────────────────────────────────────────────────────────────────────

# [test] first call with a key posts normally (count=1, total=1) and the
# marker on the wire carries key=<token>.
: > "$GH_LOG"
out_idem1="$(STUB_ISSUE_COMMENTS_JSON='[]' PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --idempotency-key run-abc123 2>/dev/null)"
rc_idem1=$?
assert_exit_code 0 "$rc_idem1" "idempotency-key first call: exits 0"
assert_contains "$out_idem1" "count=1" "idempotency-key first call: count=1"
assert_contains "$out_idem1" "total=1" "idempotency-key first call: total=1"
assert_contains "$(cat "$GH_LOG")" "key=run-abc123" \
  "idempotency-key first call: marker on the wire carries the key"

# [test] second call with the SAME key, against a prior marker that already
# carries stage=qa count=1 total=1 key=run-abc123 (simulating the marker the
# first call just posted): does NOT post again, count stays N+1 (not N+2),
# and only the one POST from the first call is ever logged.
_idem_prior="$(mk_attempt_comment_author qa 1 1 bot)"
_idem_prior="$(printf '%s' "$_idem_prior" | python3 -c "
import json, sys
c = json.load(sys.stdin)
c[0]['body'] = c[0]['body'].replace('-->', 'key=run-abc123 -->')
print(json.dumps(c))
")"
: > "$GH_LOG"
out_idem2="$(STUB_ISSUE_COMMENTS_JSON="$_idem_prior" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --idempotency-key run-abc123 2>/dev/null)"
rc_idem2=$?
assert_exit_code 0 "$rc_idem2" "idempotency-key second call (same key): exits 0"
assert_contains "$out_idem2" "count=1" \
  "idempotency-key second call (same key): count stays 1, not 2"
assert_contains "$out_idem2" "total=1" \
  "idempotency-key second call (same key): total stays 1, not 2"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "idempotency-key second call (same key): no second POST logged"

# [test] a DIFFERENT key against the same prior marker does NOT dedupe -- it
# is a distinct retry token, so it posts and increments normally.
: > "$GH_LOG"
out_idem3="$(STUB_ISSUE_COMMENTS_JSON="$_idem_prior" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --idempotency-key run-xyz789 2>/dev/null)"
rc_idem3=$?
assert_exit_code 0 "$rc_idem3" "idempotency-key different key: exits 0"
assert_contains "$out_idem3" "count=2" "idempotency-key different key: count increments to 2"
assert_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "idempotency-key different key: a new marker IS posted"

# [test] omitting --idempotency-key preserves today's behaviour: always
# posts and increments, even though the prior marker carries a key.
: > "$GH_LOG"
out_idem4="$(STUB_ISSUE_COMMENTS_JSON="$_idem_prior" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa 2>/dev/null)"
rc_idem4=$?
assert_exit_code 0 "$rc_idem4" "no --idempotency-key: exits 0 (back-compat)"
assert_contains "$out_idem4" "count=2" "no --idempotency-key: count increments as before"
assert_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "no --idempotency-key: always posts (back-compat)"

# [test] an invalid token (disallowed characters) is rejected, exit 1, before
# anything is posted.
: > "$GH_LOG"
out_idem5="$(STUB_ISSUE_COMMENTS_JSON='[]' PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --idempotency-key 'bad key!' 2>&1)"
rc_idem5=$?
assert_exit_code 1 "$rc_idem5" "invalid idempotency-key: exits 1"
assert_contains "$out_idem5" "idempotency-key" "invalid idempotency-key: error names the flag"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "invalid idempotency-key: nothing posted"

# [test] dry-run with --idempotency-key is unchanged: single [dry-run] line,
# no read-attempt/comment fetch attempted.
out_idem_dr="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" --dry-run record-attempt 42 qa --idempotency-key run-abc123 2>&1)"
assert_contains "$out_idem_dr" "[dry-run]" "dry-run with idempotency-key: prints dry-run marker"
assert_contains "$out_idem_dr" "record-attempt" "dry-run with idempotency-key: names the verb"

# ─────────────────────────────────────────────────────────────────────────────
# #172 QA follow-up: record-attempt --pr <pr-n> (retry-stable key derived
# server-side from the PR head SHA -- see SKILL.md's qa/reviewer/security
# call sites, which now pass --pr instead of hand-minting a token).
# ─────────────────────────────────────────────────────────────────────────────

_PR_SHA1="aabb1122ccdd3344eeff556677889900aabb1122"
_PR_SHA2="00112233445566778899aabbccddeeff00112233"  # different head, also 40 hex chars

# [test] The QA repro (#172 PR #193): run the EXACT literal command form
# documented in SKILL.md's qa/reviewer/security bullets ("bash
# scripts/pipeline-vcs.sh record-attempt <N> qa --pr <PR_NUMBER>") twice, in
# two SEPARATE `bash -c` invocations (no shared shell state between them --
# the same harness gap that made the old $(date +%s) form double-post on
# retry). The second call is run against comment state that already carries
# the marker the first call posted (the PR head has not moved), simulating
# an orchestrator retry after an ambiguous failure. count must land at N+1,
# not N+2, and only one POST may ever be logged.
: > "$GH_LOG"
out_pr1="$(STUB_PR_HEAD_SHA="$_PR_SHA1" STUB_ISSUE_COMMENTS_JSON='[]' \
  PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash -c 'bash "$0" record-attempt 42 qa --pr 9' "$VCS" 2>/dev/null)"
rc_pr1=$?
assert_exit_code 0 "$rc_pr1" "--pr first call (bash -c #1): exits 0"
assert_contains "$out_pr1" "count=1" "--pr first call (bash -c #1): count=1"
assert_contains "$(cat "$GH_LOG")" "key=qa-${_PR_SHA1}" \
  "--pr first call (bash -c #1): marker on the wire carries stage-sha key"

_pr_prior="$(printf '[{"body":"Talos attempt record — stage=qa count=1 total=1\\n<!-- talos:attempt stage=qa count=1 total=1 key=qa-%s -->"}]' "$_PR_SHA1")"
: > "$GH_LOG"
out_pr2="$(STUB_PR_HEAD_SHA="$_PR_SHA1" STUB_ISSUE_COMMENTS_JSON="$_pr_prior" \
  PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash -c 'bash "$0" record-attempt 42 qa --pr 9' "$VCS" 2>/dev/null)"
rc_pr2=$?
assert_exit_code 0 "$rc_pr2" "--pr retry (bash -c #2, same head): exits 0"
assert_contains "$out_pr2" "count=1" \
  "--pr retry (bash -c #2, same head): count stays N+1 (1), not N+2 (2)"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "--pr retry (bash -c #2, same head): no second POST logged"

# [test] a NEW head SHA (genuinely new commit -> genuinely new attempt)
# yields a different key and DOES increment, against that same prior marker.
: > "$GH_LOG"
out_pr3="$(STUB_PR_HEAD_SHA="$_PR_SHA2" STUB_ISSUE_COMMENTS_JSON="$_pr_prior" \
  PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash -c 'bash "$0" record-attempt 42 qa --pr 9' "$VCS" 2>/dev/null)"
rc_pr3=$?
assert_exit_code 0 "$rc_pr3" "--pr new head: exits 0"
assert_contains "$out_pr3" "count=2" "--pr new head: count increments to 2 (new key, new attempt)"
assert_contains "$(cat "$GH_LOG")" "key=qa-${_PR_SHA2}" \
  "--pr new head: a new marker IS posted, keyed on the new head SHA"

# [test] --pr and --idempotency-key together are rejected -- exactly one
# key-derivation strategy per call, no ambiguity about which wins.
: > "$GH_LOG"
out_pr_both="$(STUB_PR_HEAD_SHA="$_PR_SHA1" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --pr 9 --idempotency-key run-abc123 2>&1)"
rc_pr_both=$?
assert_exit_code 1 "$rc_pr_both" "--pr with --idempotency-key: exits 1"
assert_contains "$out_pr_both" "mutually exclusive" \
  "--pr with --idempotency-key: error names the conflict"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "--pr with --idempotency-key: nothing posted"

# [test] unresolvable head SHA fails closed -- exit 1, nothing posted.
: > "$GH_LOG"
out_pr_nohead="$(STUB_PR_HEAD_SHA='' PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  bash "$VCS" record-attempt 42 qa --pr 404 2>&1)"
rc_pr_nohead=$?
assert_exit_code 1 "$rc_pr_nohead" "--pr unresolvable head: exits 1"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" \
  "--pr unresolvable head: nothing posted"

# [test] grep guard: no SKILL.md record-attempt call site hand-mints a token
# with $(date -- the exact pattern that reproduced the #172 double-post bug
# on an orchestrator retry in a fresh shell (QA finding on PR #193).
_skill="$TALOS_ROOT/skills/pipeline/SKILL.md"
if grep -n 'record-attempt' "$_skill" | grep -q '\$(date'; then
  fail "SKILL.md: no record-attempt call site embeds \$(date" \
    "$(grep -n 'record-attempt' "$_skill" | grep '\$(date')"
else
  pass "SKILL.md: no record-attempt call site embeds \$(date"
fi
if grep -q -- '--idempotency-key "<N>-' "$_skill"; then
  fail "SKILL.md: no call site hand-mints an --idempotency-key token" \
    "found a literal <N>-<stage>-\$(date) style token"
else
  pass "SKILL.md: no call site hand-mints an --idempotency-key token"
fi

# ─────────────────────────────────────────────────────────────────────────────
# #1412: the attempt record starts with a plain message for a person
# ─────────────────────────────────────────────────────────────────────────────

# posted_body <comments_json> <record-attempt args...>: the comment it posted.
posted_body() {
  local c="$1"; shift
  : > "$GH_LOG"
  STUB_PR_HEAD_SHA="$_PR_SHA1" STUB_ISSUE_COMMENTS_JSON="$c" \
    bash "$VCS" record-attempt 42 "$@" >/dev/null 2>&1
  grep -o 'comments payload=.*' "$GH_LOG" | sed 's/^comments payload=//' \
    | python3 -I -c 'import json, sys; print(json.load(sys.stdin)["body"])'
}

# says <label> <prior stage count total> <record-attempt args> <message>
says() {
  local c='[]' b
  # shellcheck disable=SC2086
  [ -z "$2" ] || c="$(mk_attempt_comment $2)"
  # shellcheck disable=SC2086
  b="$(posted_body "$c" $3)"
  assert_eq "$4" "$(printf '%s\n' "$b" | sed '$d')" "$1"
  assert_contains "$(printf '%s\n' "$b" | tail -n 1)" "<!-- talos:attempt stage=" "$1: marker last"
}

says "AC61 under the limit" "" "qa --pr 12" \
  "**QA sent PR #12 back to the developer (round 1 of 3).** The reason is in the QA comment on the PR. Talos is fixing it now, so you don't need to do anything."
says "AC62 the last round for one stage" "qa 2 2" "qa --pr 12" \
  "**QA sent PR #12 back to the developer (round 3 of 3).** The reason is in the QA comment on the PR. Talos is fixing it now, so you don't need to do anything."
says "AC63 a spec with no PR" "" pm \
  "**The spec for this issue can't be used yet (try 1 of 3).** Talos is asking for a new one, so you don't need to do anything."
says "AC63 a threat record waits for a new spec" "" threat \
  "**The spec for this issue can't be used yet (try 1 of 3).** It has no threat model, so Talos waits for the spec to change. Add a \`## Threat model\` section to the spec, then run Talos again."
says "AC63 the last try with no PR" "pm 2 2" pm \
  "**The spec for this issue can't be used yet (try 3 of 3).** Talos is asking for a new one, so you don't need to do anything."

# No stage comment to point at: a docs (red CI) or developer round posts none.
for _s in docs:Docs\ sent\ PR\ #12\ back\ to\ the\ developer developer:PR\ #12\ went\ back\ to\ the\ developer; do
  says "AC61 ${_s%%:*} names no comment" "" "${_s%%:*} --pr 12" \
    "**${_s#*:} (round 1 of 3).** The reason is a problem such as a failed check, a merge conflict or a changed spec. Talos is fixing it now, so you don't need to do anything."
done
says "AC62 developer's last round names no comment" "developer 2 2" "developer --pr 12" \
  "**PR #12 went back to the developer (round 3 of 3).** The reason is a problem such as a failed check, a merge conflict or a changed spec. Talos is fixing it now, so you don't need to do anything."

# AC64 the new comment is read like the old one (the old form is used above).
_new="$(posted_body '[]' qa --pr 12 | python3 -I -c 'import json, sys; print(json.dumps([{"body": sys.stdin.read()}]))')"
assert_eq "stage=qa count=1 total=1 key=qa-$_PR_SHA1" "$(read_attempt "$_new")" "AC64 read-attempt reads the new comment"
assert_exit_code 0 "$(check_attempt_rc "$_new")" "AC64 check-attempt reads the new comment"

# ── #1688: a merge-conflict round is counted on its own ──────────────────────
# conflict_round <prior marker fields>: sets OUT (stdout and stderr) and RC.
conflict_round() {
  : > "$GH_LOG"
  OUT="$(STUB_PR_HEAD_SHA="$_PR_SHA2" STUB_ISSUE_COMMENTS_JSON="[{\"body\":\"<!-- talos:attempt $1 -->\"}]" \
    bash "$VCS" record-attempt 42 developer --pr 12 --conflict 2>&1)"; RC=$?
}
conflict_round "stage=reviewer count=1 total=8 conflicts=2"
assert_exit_code 0 "$RC" "AC10 with the total at the cap the third conflict round is allowed"
assert_contains "$OUT" "total=8" "AC10 a conflict round leaves the total unchanged"
assert_contains "$(cat "$GH_LOG")" "stage=reviewer count=1 total=8 conflicts=3 key=merge-conflict-$_PR_SHA2" \
  "AC10 the marker keeps the stage's counts and counts the conflict round"
conflict_round "stage=reviewer count=1 total=8 conflicts=3"
assert_exit_code 1 "$RC" "AC10 the fourth conflict round is refused"
assert_contains "$OUT" "(3) >= max_conflict_rounds (3)" "AC10 the refusal names the conflict cap"
assert_not_contains "$(cat "$GH_LOG")" "/comments payload=" "AC10 the refused conflict round records nothing"

_between="$(STUB_PR_HEAD_SHA="$_PR_SHA2" posted_body "$(mk_attempt_comment reviewer 1 1)" developer --pr 12 --conflict \
  | python3 -I -c 'import json, sys; print(json.dumps([{"body": sys.stdin.read()}]))')"
assert_contains "$(record_attempt_out "$_between" reviewer)" "count=2 total=2" \
  "AC11 a conflict round between two reviewer rounds does not reset the reviewer count"

finish
