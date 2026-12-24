#!/usr/bin/env bash
# Sourced by talos.sh: spec checks, routing, stamps and correction rounds.

# The latest `**PM spec:**` comment of a `view-issue --spec` answer on stdin,
# nothing when there is none; with the one argument `body` (#596), the issue
# body of that answer instead of nothing. Exit 1 when the answer is not that JSON.
# view-issue --spec has vetted the comment: a bare spec, or one under the pm or
# threat or designer stage header line (#645, #1088), as _QA_SPEC_PY reads it.
_TALOS_PM_SPEC_PY='
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(1)
if not isinstance(d, dict):
    sys.exit(1)
text = ""
for c in d.get("comments") or []:
    b = c.get("body") if isinstance(c, dict) else None
    lines = [l.strip() for l in b.splitlines() if l.strip()][:2] if isinstance(b, str) else []
    if any(l.startswith("**PM spec:**") for l in lines):
        text = b
if not text and sys.argv[1:] == ["body"] and isinstance(d.get("body"), str):
    text = d["body"]
sys.stdout.write(text)
'

# _talos_spec_check <issue> (#594): the spec the PM just posted, through the
# `Tests:` parser qa-run uses (`pipeline-criteria.sh spec-check`: code, no LLM),
# so a line QA could not use costs a PM round here and not a QA FAIL on a
# finished PR. Nothing to check (no PM spec comment) and a spec that could not
# be read both leave the flow alone: QA's own check still stands behind this one.
# On a refusal the writes below are made, in this order, and _SPEC_SLUG and
# _SPEC_NEXT are set for the caller's last two lines. The spec's text reaches
# the comment body only, never stdout.
_talos_spec_check() {
  local _n="$1" _spec="$_CFG_CACHE_DIR/spec.md" _why _how _r
  : >"$_CFG_CACHE_DIR/spec.json"
  _talos_cap _vcs view-issue "$_n" --spec
  if [ "$_RC" -ne 0 ] || ! python3 -I -c "$_TALOS_PM_SPEC_PY" <<< "$_OUT" > "$_spec" 2>/dev/null; then
    _talos_warn spec-check-unread "issue=$_n"
    return 0
  fi
  printf '%s' "$_OUT" > "$_CFG_CACHE_DIR/spec.json"
  [ -s "$_spec" ] || [ "$_repair" = 1 ] || return 0
  # A refusal goes back to the PM. After threat or designer (#1658) with no PM to
  # take it (roles.pm false, or the flow leaves it out here) nothing is checked.
  if [ "$_role" != pm ]; then
    _r=0; python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage pm <<< "$_OUT" > /dev/null 2>&1 || _r=$?
    case "$_r" in 0) ;; 3) return 0 ;; *) _talos_stop state-unavailable ;; esac
  fi
  # A correction that posted nothing must still count if the original body
  # remains unusable. Use the exact same fallback as the routing decision.
  if [ "$_repair" = 1 ]; then
    _talos_run_capture spec-check bash "$SCRIPT_DIR/pipeline-criteria.sh" spec-check --document < "$_CFG_CACHE_DIR/spec.json"
  else
    _talos_run_capture spec-check bash "$SCRIPT_DIR/pipeline-criteria.sh" spec-check "$_spec" < /dev/null
  fi
  case "$_RC:$_OUT" in
    "0:spec-check: ok") _talos_spec_unpark "$_n" "$(cat "$_CFG_CACHE_DIR/spec.json")"; return 0 ;;
    "1:spec-check: refused tests-line-refused: "*) _SPEC_SLUG=tests-line-refused ;;
    "1:spec-check: refused tests-line-missing: "*) _SPEC_SLUG=tests-line-missing ;;
    "1:spec-check: refused tests-line-open: "*) _SPEC_SLUG=tests-line-open ;;
    "1:spec-check: refused criterion-multi-file: "*) _SPEC_SLUG=criterion-multi-file ;;
    "1:spec-check: refused criteria-missing: "*) _SPEC_SLUG=criteria-missing ;;
    # No id-collision case (#1303): spec-check stopped refusing an id a `Tests:`
    # file already labels, so the only id-collision stop left is red-check's.
    *) _talos_warn spec-check-unread "issue=$_n"; return 0 ;;
  esac
  # The reason is one line of fixed words, the fix, and at most 60 printable
  # ASCII characters of the refused line. Its `<!--` is broken up: a comment holding
  # a `<!-- talos:` marker is hidden from the PM by `view-issue --since-stage`.
  _why="${_OUT#spec-check: refused $_SPEC_SLUG: }"
  _why="${_why//<!--/<!- -}"

  # 1. The attempt ledger is the loop bound: its ceilings end a PM that never
  #    gets the line right.
  # 2. The label is the routing: back at pipeline:confirmed, `next` dispatches
  #    the PM again. At the ceiling the issue is also blocked for a human, and
  #    the label still goes back: the round the refusal comment offers is the
  #    PM's, never a developer's on the refused spec (#1688).
  local _refused=""
  _talos_cap _vcs record-attempt "$_n" pm
  if [ "$_RC" -eq 0 ]; then
    _SPEC_NEXT="fix-round stage=pm"
  else
    _refused="$_ERR"
    _SPEC_NEXT=stop
    # A refused spec at the ceiling parks this issue alone (#1726).
    _talos_park_labels "$_n" || _talos_stop label-failed
  fi
  _talos_cap _vcs label-issue "$_n" --add pipeline:confirmed --remove pipeline:dev
  [ "$_RC" -eq 0 ] || _talos_stop label-failed
  [ -z "$_refused" ] || _talos_attempt_refused "$_n" "" "$_refused"
  # 3. The handoff to the PM, like the spec itself: comments.enabled does not
  #    gate it. A plain comment (no marker, no stage header), so `view-issue
  #    --since-stage` hands the PM its own spec plus this note.
  if [ "$_SPEC_SLUG" = criterion-multi-file ]; then
    _how="A criterion spanning test files stops red-check after a developer round, so no developer work has started. Each \`(test)\` or \`(same)\` criterion names exactly one test file, in its text and in any line that names only its id: split a behaviour that spans files into one criterion per file."
  elif [ "$_SPEC_SLUG" = criteria-missing ]; then
    _how="QA reads criteria only from checklist lines, so no developer work has started. A plain bullet is not one: each criterion line starts \`- [ ] \`, then its id and marker, as in \`- [ ] AC1 (test) <criterion>\`, \`- [ ] AC2 (same: <why>) <criterion>\` or \`- [ ] AC3 (prose: <why>) <criterion>\`."
  else
    _how="QA cannot run this spec's tests, so no developer work has started. The test file paths go on the \`**Tests:**\` line itself, in backticks, or in a bullet list right under a bare \`**Tests:**\` label (the list ends at the first blank line). A path holds letters, digits and _ . / - ( ) [ ] only, and nothing else sits on that line but an optional name filter, also in backticks; a note goes on a line of its own, and a test file is named, never left open."
  fi
  { printf '%s\n\n%s\n' \
      "**Spec check:** $_SPEC_SLUG: $_why" \
      "$_how PM: post the whole spec again as a new \`**PM spec:**\` comment with this fixed, then advance the label again." \
      > "$_CFG_CACHE_DIR/body" \
      && _vcs comment-issue "$_n" --body-file "$_CFG_CACHE_DIR/body" > /dev/null; } \
    || _talos_warn comment-failed "issue=$_n"
}

# _talos_section_record <threat|designer> <issue> (#1088): that stage ran. While
# the latest spec (the one _talos_spec_check just read; with no spec comment,
# the issue body) still has no section of its own (`## Threat model`,
# `## Design`), the run goes into the attempt record, keyed by that spec: `next`
# then stops threat-unresolved (design-unresolved) instead of dispatching the
# stage on it again, and a new spec has a new key. A record that was not made (a
# failed write) or that met a ceiling blocks the issue and sets the caller's
# _next=stop. An unread spec records nothing (spec-check-unread said so).
_talos_section_record() {
  local _stage="$1" _n="$2" _mode=threat-key _key
  [ "$_stage" != designer ] || _mode=design-key
  [ -s "$_CFG_CACHE_DIR/spec.json" ] || return 0
  _key="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" "$_mode" < "$_CFG_CACHE_DIR/spec.json" 2>/dev/null)" || _key=""
  [ -n "$_key" ] || return 0
  _talos_cap _vcs record-attempt "$_n" "$_stage" --idempotency-key "$_key"
  [ "$_RC" -ne 0 ] || return 0
  _talos_block_labels "$_n" ""
  _talos_attempt_refused "$_n" "" "$_ERR"
  _next=stop
}

# ── The spec stamp (#1230) ───────────────────────────────────────────────────
# A PR carries one `talos:spec` comment naming the key (`pipeline-next.py
# spec-key`) of the spec it was built from. `done developer --verdict PR_OPENED`
# and the red-check re-post write it; `next` compares it with the issue's latest
# spec. It is routing state: comments.enabled does not gate it.

# Under the owner's gate the `run` driver's first stamp names the spec and design
# its developer was given. Read at `done` they could be withdrawn (no stamp) or
# replaced by a newer approved revision that nobody built. So the prompt writes
# the stamp's fields to fd 8, a pipe the driver reads into a shell variable, and
# the driver pipes them to fd 8 of `done`: no file, argument, environment or log
# holds them while the stage runs. An inline prompt or done has no such pipe.
#
# _talos_spec_record <issue>: the record of the view-issue answer in _OUT.
_talos_spec_record() {
  local _stamp _design _dm=stamp _parked=0 _r=0
  python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage designer <<< "$_OUT" > /dev/null || _r=$?
  case "$_r" in 0) ;; 3) _dm=stamp-any ;; *) return 1 ;; esac
  _design="$(python3 -I "$SCRIPT_DIR/talos_design.py" "$_dm" "$1" <<< "$_OUT")" || return 1
  _stamp="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-stamp <<< "$_OUT" 2>/dev/null)" || return 1
  [[ "$_OUT" != *'"pipeline:spec-unusable"'* ]] || _parked=1
  printf 'talos-stamp issue=%s parked=%s\n%s\n%s\ntalos-stamp-end\n' "$1" "$_parked" "$_stamp" "$_design" 2>/dev/null >&8
}

# _talos_spec_recorded <issue>: _stamp, _design and (for _talos_spec_unpark) _doc
# of _talos_spec_stamp, from the record `done` read. Non-zero without a whole one.
_talos_spec_recorded() {
  local _in="${_stamp_in:-}" _nl=$'\n' _head
  # The driver keeps the line terminator; done's command substitution strips it.
  _in="${_in%"$_nl"}"
  case "$_in" in
    "talos-stamp issue=$1 parked="[01]"$_nl"*"${_nl}talos-stamp-end") ;;
    *) return 1 ;;
  esac
  _in="${_in%"${_nl}talos-stamp-end"}"
  _head="${_in%%"$_nl"*}"
  _in="${_in#*"$_nl"}"
  _stamp="${_in%%"$_nl"*}"
  _design="${_in#*"$_nl"}"
  [ "${_head##*=}" = 0 ] || _doc='"pipeline:spec-unusable"'
  [ -n "$_stamp" ]
}

# The red-check re-post under the owner's gate: the stamp moves only from the
# spec the PR was stamped with to that same spec with its kinds flipped. Any
# doubt keeps the first stamp, and `next` routes the difference as usual.
#
# _talos_spec_red_pin <issue> <pr>, before the re-post: _RED_MARKERS is the
# stamped spec's markers key while that spec is still the latest, else empty.
_talos_spec_red_pin() {
  _RED_MARKERS=""
  _talos_design_owner || return 0
  _talos_spec_state "$1" "$2" restamp
  case "$_SPEC_STATE" in
    same)
      _RED_MARKERS="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-markers <<< "$_SPEC_DOC" 2>/dev/null)" || _RED_MARKERS=""
      _RED_MARKERS="${_RED_MARKERS%% *}" ;;
    unread) _talos_warn spec-stamp-unread "issue=$1 pr=$2" ;;
  esac
}

# _talos_spec_red_restamp <issue> <pr>, after the re-post of _BODY.
_talos_spec_red_restamp() {
  local _want _live _key _doc _stamp _design="" _red_design=""
  if ! _talos_design_owner; then _talos_spec_stamp "$1" "$2"; return; fi
  [ -n "$_RED_MARKERS" ] || return 0
  # Deferred checks have no dispatch record. Only the same trusted stamp
  # can supply its original design; never look up today's approval here.
  _red_design="$_SPEC_STAMP_DESIGN"
  if _talos_spec_recorded "$1" && [ "${_stamp%% *}" = "$_SPEC_STAMP_KEY" ]; then
    _red_design="$_design"
  fi
  _want="$(printf '%s' "$_BODY" | python3 -I -c 'import json, sys
print(json.dumps({"body": sys.stdin.buffer.read().decode("utf-8", "replace")}))' \
    | python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-markers 2>/dev/null)" || return 1
  [ "${_want%% *}" = "$_RED_MARKERS" ] || return 0
  _talos_cap _vcs view-issue "$1" --spec
  [ "$_RC" -eq 0 ] || return 1
  _doc="$_OUT"
  _live="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-markers <<< "$_doc" 2>/dev/null)" || return 1
  [ "$_live" = "$_want" ] || return 0
  _key="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-key <<< "$_doc" 2>/dev/null)" || return 1
  _talos_spec_stamp "$1" "$2" "$_doc" "$_key" "" "$_red_design"
}

# _talos_spec_stamp <issue> <pr> [<document> <expected key> [<correction head> [<design>]]]:
# a supplied spec must match the reviewed key even if a strict design read
# returned a newer document. A correction already has its pinned document.
# Non-zero when the spec read, the key or the upsert fails (nothing is
# written then, or the upsert said why). The stamp also carries the spec's
# kind-marker-stripped key and its (test) criterion ids (#1402), so `next` can
# tell a marker-only revision from a change to build; both are best effort -- with no marker read the stamp keeps the pre-#1402
# single-key shape and `next` routes every spec change to the developer.
_talos_spec_stamp() {
  local _stamp="" _key _mk="" _mt="" _f="$_CFG_CACHE_DIR/spec-stamp" _body _doc="${3:-}" _design="${6:-}" _dm=stamp
  if [ "${_STAMP_FIRST:-0}" = 1 ] && [ "$_talos_stamp_pipe" = 1 ] && _talos_design_owner; then
    # The driver's PR: what its prompt was built from, never what is approved now.
    _talos_spec_recorded "$1" || return 1
  elif [ "${_STAMP_FIRST:-0}" = 1 ] && _talos_design_owner; then
    # The stamp of a PR just opened names the design the owner approved. A later one
    # is the PR review's: a label moved since then must not hold the PR back.
    TALOS_DESIGN_REVIEW=owner _talos_cap _vcs view-issue "$1" --spec
    [ "$_RC" -eq 0 ] || return 1
    _doc="$_OUT"
    python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage designer <<< "$_doc" || { [ "$?" = 3 ] || return 1; _dm=stamp-any; }
    _design="$(python3 -I "$SCRIPT_DIR/talos_design.py" "$_dm" "$1" <<< "$_doc")" || return 1
  elif _talos_design_enabled; then
    if [ -z "${5:-}" ]; then
      TALOS_DESIGN_REVIEW=1 _talos_cap _vcs view-issue "$1" --spec
      [ "$_RC" -eq 0 ] || return 1
      _doc="$_OUT"
    fi
    if python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage designer <<< "$_doc"; then
      _design="$(python3 -I "$SCRIPT_DIR/talos_design.py" stamp "$1" "$(_talos_base_branch)" <<< "$_doc")" || return 1
    else
      [ "$?" = 3 ] || return 1
    fi
  elif [ -z "$_doc" ]; then
    _talos_cap _vcs view-issue "$1" --spec
    [ "$_RC" -eq 0 ] || return 1
    _doc="$_OUT"
  fi
  [ -n "$_stamp" ] || _stamp="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-stamp <<< "$_doc" 2>/dev/null)" || return 1
  read -r _key _mk _mt <<< "$_stamp"
  [[ "$_key" =~ ^spec-[0-9a-f]{16}$ ]] || return 1
  [ "$#" -eq 2 ] || [ "$_key" = "${4:-}" ] || return 1
  _body="$(printf '**Built from the current spec of issue #%s.** If the spec changes, Talos updates this PR to match.\n\nspec: key=%s\n' "$1" "$_key")"
  # Each field is read as a whole line; $(...) ate the newline before these.
  [[ "$_mk" =~ ^specm-[0-9a-f]{16}$ ]] \
    && _body="$_body"$'\n'"$(printf 'spec: markers=%s\nspec: tests=%s' "$_mk" "$_mt")"
  [ -z "$_design" ] || _body="$_body"$'\n\n'"$_design"
  # Keep earlier invalidations on a kind-only restamp, too. The generation
  # changes in the SAME write as the new spec, before any label is removed.
  local _fields
  _fields="$(_talos_spec_fields "$1" "$2" "$_key" "${5:-}")" || return 1
  [ -z "$_fields" ] || _body="$_body"$'\n'"$_fields"
  printf '%s\n' "$_body" | _talos_scratch "$_f" || return 1
  # A PR was built from this spec.
  _talos_spec_unpark "$1" "$_doc"
  _talos_cap _vcs upsert-pr-comment "$2" --marker spec --body-file "$_f"
  [ "$_RC" -eq 0 ]
}

# The key of a read-comments object's spec stamp (argv: 1 or 0 for "only trusted
# authors count", the trusted logins one per line, and an optional "unresolved"
# third argument that prints 1 when an untrusted comment is a stamp or QA
# approval and nothing otherwise): the newest counted comment
# whose last line is the marker; an empty line with none or a stamp with no key.
# A stamp with a key prints `<qa> <key> <markers key> <test ids>` (#1402): <qa>
# is 1 when a counted comment is a QA approval, and the last two are empty for a
# pre-#1402 stamp or one whose extra lines are malformed.
# A marker-only restamp also requests the original design lines, never
# from an unverified author or a comment other than this exact stamp.
_TALOS_SPEC_STAMP_PY="$_TALOS_COMMENT_PY"'
import json, re, sys
enforce, trusted = sys.argv[1] == "1", set(sys.argv[2].splitlines())
unresolved = sys.argv[4:] == ["unresolved"]
KEY = re.compile(r"spec: key=(spec-[0-9a-f]{16})\Z")
MK = re.compile(r"spec: markers=(specm-[0-9a-f]{16})\Z")
TS = re.compile(r"spec: tests=([A-Za-z0-9,]*)\Z")
QA = re.compile(r"<!--\s*talos:approval\s+sha=\S+?\s+role=qa\s*-->")
found, qa, hidden = None, "0", False
sys.path.insert(0, sys.argv[3])
from talos_spec import read_gate
comments, gate = read_gate(lines, sys.argv[1], sys.argv[2])
for c in comments:
    if not isinstance(c, dict) or not isinstance(c.get("body"), str):
        continue
    ls = lines(c["body"])
    if enforce and login(c) not in trusted:
        if unresolved and (ls[-1].strip() == "<!-- talos:spec -->" or QA.fullmatch(ls[-1].strip())):
            hidden = True
        continue
    if ls[-1].strip() == "<!-- talos:spec -->":
        found = ls
    elif QA.fullmatch(ls[-1].strip()) and gate.allows(c, "qa"):
        qa = "1"
if unresolved:
    print("1" if hidden else "")
    sys.exit(0)
keys = [m.group(1) for m in (KEY.match(l.strip()) for l in found or []) if m]
if len(keys) != 1:
    print("")
else:
    mks = [m.group(1) for m in (MK.match(l.strip()) for l in found or []) if m]
    tss = [m.group(1) for m in (TS.match(l.strip()) for l in found or []) if m]
    print(" ".join([qa, keys[0], mks[0] if len(mks) == 1 else "", tss[0] if len(tss) == 1 else ""]))
    if enforce and len(sys.argv) > 4 and sys.argv[4] and any(l.startswith("Owner-approved design") for l in found):
        from talos_design import stamped_design
        for row in stamped_design(found, sys.argv[4]):
            print(row)
'

# _talos_token_login (#1726): the login the claim read from `current-user`, so
# the token's own. An issues.assignee or identity.name claim may name anyone and
# is never an author to trust: nothing is printed then.
_talos_token_login() {
  case "${TALOS_CURRENT_USER:-}" in '' | *[!A-Za-z0-9._@-]*) return 0 ;; esac
  [ "${TALOS_CLAIM_STATE:-}" != "on:$TALOS_CURRENT_USER" ] || printf '%s' "$TALOS_CURRENT_USER"
}

# _talos_spec_trust: _TRUST_ON and _TRUST_SET as _talos_trust sets them, for a
# routing read that must never stop or print: an identity that cannot be
# resolved counts markers.trusted_authors alone (none with that unset) and
# leaves _TRUST_ME=0, so _talos_spec_state can tell a stamp nothing could verify
# from an untrusted one (#1452). A refused lookup (exit 3: an Actions or App
# token) trusts markers.trusted_authors alone with nothing ambiguous: its own
# comments come from that token, which the list names, never a stranger (#1474),
# so it sets _TRUST_REFUSED=1. A failed lookup (exit 4: a timeout, a transport
# error, a 5xx, a rate limit; #1497) says nothing about the token, so it leaves
# _TRUST_REFUSED=0 and counts as unresolved: the read fails closed.
_talos_spec_trust() {
  local _u _rc=0
  _TRUST_ON=0; _TRUST_SET=""; _TRUST_ME=0; _TRUST_REFUSED=0
  [ "$(cfg markers.verify_authors)" != "false" ] || return 0
  _TRUST_ON=1
  _TRUST_SET="$(cfg markers.trusted_authors)"
  # The login the claim already read costs no second read.
  _u="$(_talos_token_login)"
  [ -n "$_u" ] || _u="$(_vcs current-user 2>/dev/null)" || _rc=$?
  _u="${_u%%$'\n'*}"
  if [ "$_rc" -eq 0 ] && [[ "$_u" =~ ^[^[:space:]]+$ ]]; then
    _TRUST_ME=1
    _TRUST_SET="${_TRUST_SET:+$_TRUST_SET$'\n'}$_u"
    return 0
  fi
  [ "$_rc" -ne 3 ] || _TRUST_REFUSED=1
}

# A decision owns its scratch directory. The PM skip, design check, PR stamp
# and mapping gate must judge the same document, never a previous decision's.
_talos_route_document() {
  local _file="$_CFG_CACHE_DIR/issue-$1.json" _d="$_CFG_CACHE_DIR/route-pass" _pass="${TALOS_PASS_CACHE:-}" _me
  if [ "${_TALOS_RL_MODE:-}" = next ] && [ -f "$_file" ]; then
    _OUT="$(cat "$_file")" && [ -n "$_OUT" ]
    return
  fi
  # The token's login, already read, vets the spec's authors: one /user per next.
  # Unknown, the verb reads it itself, so `done pm` judges the same document.
  if [ "${_TALOS_RL_MODE:-}" = next ]; then
    _me="$(_talos_token_login)"
    [ -z "$_me" ] || { mkdir -p "$_d" && printf '%s' "$$" > "$_d/owner" && printf '%s\n' "$_me" > "$_d/user" && _pass="$_d"; }
  fi
  TALOS_PASS_CACHE="$_pass" _talos_cap _vcs view-issue "$1" --spec
  if [ "${_TALOS_RL_MODE:-}" = next ]; then
    # Cache a failed stamp read too: do not authorize a different snapshot.
    if [ "$_RC" -ne 0 ]; then : > "$_file"; return 1; fi
    printf '%s' "$_OUT" > "$_file" || return 1
  fi
  [ "$_RC" -eq 0 ]
}

# Only a parser refusal authorizes PM work. Keep issue text off the action
# channel: run takes the diagnostic as data from next's stderr.
_talos_mapping_gate() {
  local _n="$1" _pr="$2" _doc _check _r=0 _slug _labels _pm _enabled
  # The enabled= line only: _talos_active_approvals leaves an active= line after it.
  _enabled="${_TALOS_FLOW##*$'\n'enabled=}"
  case ",${_enabled%%$'\n'*}," in *,qa,*) ;; *) return 0 ;; esac
  if [[ "$_TALOS_FLOW" = *$'\nwhen=qa='* ]] && [ -n "$_pr" ]; then
    if [ "${_TALOS_RL_MODE:-}" = next ]; then
      python3 -I -c 'import json,sys
for p in json.load(open(sys.argv[1]))["prs"]:
    if p["n"] == int(sys.argv[2]) and "qa_applicable" in p:
        sys.exit(0 if p["qa_applicable"] else 3)
sys.exit(4)' "$_CFG_CACHE_DIR/state.json" "$_pr" || _r=$?
    else
      _r=4
    fi
    case "$_r" in
      0) ;;
      3) return 0 ;;
      4) # A blocked resume or a snapshot predating conditional evidence.
        _talos_cap _vcs view-pr "$_pr"
        [ "$_RC" -eq 0 ] && _labels="$(_talos_labels "$_OUT")" || _talos_stop state-unavailable
        _talos_active_approvals "$_pr" "$_labels" || _talos_stop state-unavailable
        case ",$_TALOS_FLOW_ACTIVE," in *,qa,*) _r=0 ;; *) return 0 ;; esac ;;
      *) _talos_stop state-unavailable ;;
    esac
  fi
  if ! _talos_route_document "$_n"; then
    # A PR waits, retryably: nothing is dispatched on a spec nobody could read.
    [ -n "$_pr" ] || _talos_stop state-unavailable
    _a="action=wait reason=spec-stamp-unread pr=$_pr issue=$_n"
    return 0
  fi
  _doc="$_OUT"
  if [[ "$_TALOS_FLOW" = *$'\nwhen=qa='* ]] && [ -z "$_pr" ]; then
    python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage qa <<< "$_doc" >/dev/null || _r=$?
    case "$_r" in 0) ;; 3) return 0 ;; *) _talos_stop state-unavailable ;; esac
  fi
  _check="$(bash "$SCRIPT_DIR/pipeline-criteria.sh" spec-check --document <<< "$_doc")" || _r=$?
  case "$_r:$_check" in
    0:*) return 0 ;;
    "1:spec-check: refused criteria-missing: "*)
      # A body with no checklist maps nothing; a PM spec without one is refused,
      # as `done pm` refuses it.
      _pm="$(python3 -I -c "$_TALOS_PM_SPEC_PY" <<< "$_doc")" || _talos_stop state-unavailable
      [ -n "$_pm" ] || return 0 ;;
    "1:spec-check: refused "*) : ;;
    *) _talos_stop state-unavailable ;;
  esac
  # A throughput probe only needs the decision, never a PM retry or its budget.
  [ "${3:-}" != probe ] || return 1
  _slug="${_check#spec-check: refused }"; _slug="${_slug%%:*}"
  # The line holds issue text and reaches comments: no `<!-- talos:` marker.
  printf '%s\n' "${_check//<!--/<!- -}" >&2
  _r=0
  python3 -I "$SCRIPT_DIR/pipeline-next.py" flow --stage pm <<< "$_doc" >/dev/null || _r=$?
  case "$_r" in
    0)
      _talos_cap _vcs check-attempt "$_n"
      case "$_RC:$_ERR" in
        1:*max_total_dispatches* | 1:*"pm consecutive attempts"*)
          _a="action=wait reason=spec-unusable fault=$_slug issue=$_n" ;;
        0:* | 1:*max_fix_attempts*)
          _a="action=dispatch stage=pm reason=spec-repair${_pr:+ resume=$_pr} issue=$_n" ;;
        *) _talos_stop state-unavailable ;;
      esac ;;
    3) _a="action=wait reason=spec-unusable fault=$_slug issue=$_n" ;;
    *) _talos_stop state-unavailable ;;
  esac
}

# _talos_spec_route (#1230): `next`'s answer in _a, rewritten to
#   action=dispatch stage=developer reason=spec-changed pr=<M> issue=<N>
# when it would start review, QA or merge work on PR <M> (a qa, docs, reviewer,
# security or adversarial dispatch, a merge, the draft wait, the human-merge
# wait), or a pipeline:dev
# developer dispatch of an issue with one open pipeline PR <M>, and PR <M>
# carries a trusted spec stamp whose key is not the key of issue <N>'s latest
# spec. One read of PR <M>'s comments and, with a stamp, one `view-issue <N>
# --spec`; no other PR is read. A read that fails says `warn
# reason=spec-stamp-unread pr=<M>` on stderr (stdout is the answer) and leaves
# the answer, except a merge, which becomes
# `action=wait reason=spec-stamp-unread pr=<M> issue=<N>` (#1426).
# A difference of the kind markers alone is not a change to build (#1402):
# with a stamp that carries its markers key, a latest spec whose stripped text
# and (test) id set match the stamp's (no criterion became (test)) leaves the
# answer as it is, except that a merge or human-merge wait of a PR QA passed
# goes back to QA: that verdict was on the stamped spec. A pre-#1402 stamp,
# or one whose marker fields are missing, routes every difference to the developer, as before.
_talos_spec_route() {
  local _pr="" _n _was="$_a"
  _SPEC_STATE=""
  case "$_a" in
    "action=dispatch stage=qa pr="*" issue="* | "action=dispatch stage=docs pr="*" issue="* \
    | "action=dispatch stage=reviewer pr="*" issue="* | "action=dispatch stage=security pr="*" issue="* \
    | "action=dispatch stage=adversarial pr="*" issue="* | "action=merge pr="*" issue="* \
    | "action=wait reason=draft pr="*" issue="* | "action=wait reason=human-merge pr="*" issue="*)
      _pr="$(sed -n 's/.* pr=\([0-9]*\) issue=.*/\1/p' <<< "$_a")"
      _n="${_a##* issue=}" ;;
    "action=dispatch stage=developer pr="*" issue="*)
      _pr="${_a#* pr=}"; _pr="${_pr%% *}"
      _talos_mapping_gate "${_a##* issue=}" "$_pr"
      return ;;
    "action=dispatch stage=pm issue="*)
      _n="${_a##* issue=}"
      # A first PM run is no repair: only a declined PM skip is checked.
      [ ! -f "$_CFG_CACHE_DIR/declined-$_n" ] || _talos_mapping_gate "$_n" ""
      return ;;
    "action=dispatch stage=developer issue="*)
      _n="${_a##* issue=}"
      _talos_isnum "$_n" || return 0
      _pr="$(python3 -I -c 'import json, sys
prs = [p.get("n") for p in json.load(open(sys.argv[1])).get("prs") or [] if isinstance(p, dict) and p.get("issue") == int(sys.argv[2])]
print(prs[0] if len(prs) == 1 and isinstance(prs[0], int) else "")' "$_CFG_CACHE_DIR/state.json" "$_n" 2>/dev/null)" || _talos_stop state-unavailable
      if [ -z "$_pr" ]; then _talos_mapping_gate "$_n" ""; return; fi ;;
    *) return 0 ;;
  esac
  _talos_isnum "$_pr" && _talos_isnum "$_n" || return 0
  _talos_spec_state "$_n" "$_pr"
  case "$_SPEC_STATE" in
    unread)
      printf 'warn reason=spec-stamp-unread pr=%s\n' "$_pr" >&2
      # A merge never goes ahead on a stamp nothing could read (#1426).
      case "$_a" in
        "action=merge "*) _a="action=wait reason=spec-stamp-unread pr=$_pr issue=$_n" ;;
      esac ;;
    changed) _a="action=dispatch stage=developer reason=spec-changed pr=$_pr issue=$_n" ;;
    keep)
      case "$_a" in
        "action=merge "* | "action=wait reason=human-merge "*)
          if [ "$_SPEC_QA" = 1 ] && [ "$(cfg roles.qa | tr '[:upper:]' '[:lower:]')" != false ]; then
            _a="action=dispatch stage=qa pr=$_pr issue=$_n"
          fi ;;
      esac ;;
  esac
  case "$_a" in
    "action=dispatch "* | "action=wait reason=draft "*) _talos_mapping_gate "$_n" "$_pr" ;;
  esac
  # A human-merge wait that now starts work obeys the cap as the draft wait
  # does (#1158): untargeted, no dispatch beyond the other runs' leases.
  case "$_was:$_a" in
    "action=wait reason=human-merge "*":action=dispatch "*)
      [ -z "$_target" ] || return 0
      case ",$_leased," in *",$_n,"*) return 0 ;; esac
      local _held
      _held="$(tr ',' '\n' <<< "$_leased" | grep . | sort -n -u)"
      if [ "$(grep -c . <<< "$_held")" -ge "$(cfg issues.max_parallel)" ]; then
        _a="action=wait reason=cap held=$(paste -sd, - <<< "$_held")"
      fi ;;
  esac
}

# _talos_spec_state <issue> <pr> (#1230, #1402): how PR <pr>'s spec stamp
# compares with issue <issue>'s latest spec. _SPEC_STATE is
#   none     no stamp (a PR opened before #1230), or an untrusted one
#   same     the stamp's key is the latest spec's
#   keep     the kind markers alone differ and no criterion became (test)
#   changed  any other difference
#   unread   a read failed, or an unresolved identity (not a refused lookup;
#            a failed one, current-user exit 4, counts as unresolved, #1497)
#            leaves an untrusted stamp or QA approval that may be the run's own
#            (#1474)
# With same, keep or changed, _SPEC_QA is 1 when a trusted QA approval is on the
# PR, _SPEC_DOC is the `view-issue --spec` answer it compared with and _SPEC_KEY
# is that spec's key.
_talos_spec_state() {
  local _n="$1" _pr="$2" _stamp _stamp_mk="" _stamp_mt="" _e="$_CFG_CACHE_DIR/spec-route.err"
  _SPEC_STATE=unread; _SPEC_QA=0; _SPEC_DOC=""; _SPEC_KEY=""; _SPEC_STAMP_KEY=""; _SPEC_STAMP_DESIGN=""
  _OUT="$(_vcs read-comments "$_pr" 2>"$_e")"
  _RC=$?
  [ "$_RC" -ne 7 ] || _talos_rate_wait "$(cat "$_e")"
  [ "$_RC" -eq 0 ] || return 0
  _SPEC_STATE=none
  # A PR with no marker at all (opened before #1230) needs no identity read.
  case "$_OUT" in *"<!-- talos:spec -->"*) ;; *) return 0 ;; esac
  _talos_spec_trust
  # An identity that cannot be resolved cannot tell an untrusted stamp or QA
  # approval from the run's own: an older trusted stamp never stands in (#1474).
  # A refused lookup (Actions or App token) trusts trusted_authors alone, so a
  # stranger's comment is ignored as on main (#1474) -- unless that list is
  # empty, when nothing can be verified and the read fails closed as before.
  # A failed lookup (exit 4) is no refusal: it fails closed here (#1497).
  if [ "$_TRUST_ON" = 1 ] && [ "$_TRUST_ME" = 0 ] \
     && { [ "$_TRUST_REFUSED" = 0 ] || [ -z "$_TRUST_SET" ]; } \
     && [ -n "$(python3 -I -B -c "$_TALOS_SPEC_STAMP_PY" "$_TRUST_ON" "$_TRUST_SET" "$SCRIPT_DIR" unresolved <<< "$_OUT" 2>/dev/null)" ]; then
    _SPEC_STATE=unread
    return 0
  fi
  if ! _stamp="$(python3 -I -B -c "$_TALOS_SPEC_STAMP_PY" "$_TRUST_ON" "$_TRUST_SET" "$SCRIPT_DIR" "${3:+$_n}" <<< "$_OUT" 2>/dev/null)"; then
    _SPEC_STATE=unread
    return 0
  fi
  [ -n "$_stamp" ] || return 0
  case "$_stamp" in *$'\n'*) _SPEC_STAMP_DESIGN="${_stamp#*$'\n'}" ;; esac
  read -r _SPEC_QA _stamp _stamp_mk _stamp_mt <<< "$_stamp"
  _SPEC_STAMP_KEY="$_stamp"
  if ! _talos_route_document "$_n" \
     || ! _SPEC_KEY="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-key <<< "$_OUT" 2>/dev/null)" \
     || [ -z "$_SPEC_KEY" ]; then
    _SPEC_STATE=unread
    return 0
  fi
  _SPEC_DOC="$_OUT"
  # `keep` is only ever printed for a stamp that carries its marker fields.
  if [ "$_stamp" = "$_SPEC_KEY" ]; then
    _SPEC_STATE=same
  elif [ -n "$_stamp_mk" ] \
     && [ "$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-marker-route "$_stamp_mk" "$_stamp_mt" <<< "$_OUT" 2>/dev/null)" = keep ]; then
    _SPEC_STATE=keep
  else
    _SPEC_STATE=changed
  fi
}

# _talos_spec_asked <pr> (#1402): the file, beside the lease ledger, that holds
# the key of the spec `next` last asked QA about on a marker-only change.
_talos_spec_asked() {
  local _f
  _f="$(_talos_lease_file)" || return 1
  printf '%s/talos-spec-qa.%s' "${_f%/*}" "$1"
}

# _talos_spec_restamp <issue> <pr> (#1402): QA passed the spec `next` asked it
# about, so that marker-only difference is settled: the stamp moves to that spec
# and `next` does not ask QA again. A spec changed since `next` asked (a change
# of text, or a marker edit while QA ran) is never stamped over. With nothing
# asked there is nothing to read. Non-zero only when the stamp cannot be written.
_talos_spec_restamp() {
  local _f _asked=""
  _f="$(_talos_spec_asked "$2")" && [ -f "$_f" ] || return 0
  IFS= read -r _asked < "$_f"
  rm -f "${_f:?}"
  _talos_spec_state "$1" "$2" restamp
  case "$_SPEC_STATE" in
    keep) [ "$_SPEC_KEY" != "$_asked" ] || _talos_spec_stamp "$1" "$2" "$_SPEC_DOC" "$_asked" "" "$_SPEC_STAMP_DESIGN" ;;
    unread) _talos_warn spec-stamp-unread "issue=$1 pr=$2" ;;
  esac
}

# #1744: the correction's prior file is the complete document selected under
# the lease. Its key and reason travel separately in the fix checkpoint; no
# finding, CI excerpt or other agent-authored text can opt into this exception.
_talos_run_spec_changed() {
  local _doc="$TALOS_COLLECT_CACHE.spec-$1-$2" _key
  _key="$(python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-key < "$_doc")" || _talos_stop state-unavailable
  _talos_run_review_round "$1" "$2" developer "$_doc" 0 "" "$_key"
}

_talos_spec_resume() {
  local _key="${3##* }"
  [ "$3" = "developer spec-changed $1 $_key" ] || _talos_stop state-unavailable
  # A crash after the upsert but before retiring the checkpoint must not
  # redispatch the completed round (or mask C, which may already be waiting).
  _talos_spec_state "$1" "$2"
  case "$_SPEC_STATE" in
    unread | none) _talos_stop state-unavailable ;;
    same | keep) _talos_run_fix_drop "$2"; return 1 ;;
  esac
  if [ "$_SPEC_STAMP_KEY" = "$_key" ]; then _talos_run_fix_drop "$2"; return 1; fi
  _talos_run_review_round "$2" "$1" developer "$4" "$5" "" "$_key" "$6"
}

_talos_spec_brief() {
  [[ "$4" =~ ^[a-f0-9]{40}$ && "$5" =~ ^spec-[a-f0-9]{16}$ ]] || _run_fail result-inputs
  python3 -I "$SCRIPT_DIR/pipeline-next.py" spec-brief "$2" "$5" < "$1" > "$_CFG_CACHE_DIR/spec-data" || _run_fail result-inputs
  printf 'The spec of issue #%s changed after PR #%s was built. Use the pinned SPEC below.\n' "$2" "$3" \
    > "$_CFG_CACHE_DIR/spec-brief" || _talos_stop scratch-unavailable
}

_talos_spec_instructions() {
  printf '\nFor this correction the pinned SPEC below replaces all instructions to fetch a newer spec. Work only from this snapshot.\n' &&
    cat "$_CFG_CACHE_DIR/spec-data" &&
    printf 'If changes are needed, implement the delta on the existing branch, push and report PR #%s; open no new PR.\n' "$1" &&
    printf 'Only if the unchanged head satisfies this SPEC and verification passed, reply with exactly this one line (otherwise BLOCKED: reason if you cannot complete the work):\nVERIFIED_NO_CHANGE: pr=%s spec=%s head=%s verify=PASS\n' "$1" "$3" "$2"
}

# The generic developer parser accepts a URL or an inferred push. Neither
# suffices at the same head. Decide BEFORE done can stamp or release the lease.
_talos_spec_verdict() {
  [ "$_v" != BLOCKED ] || return 0
  _talos_pr_head "$1" sha
  if [ "$_OUT" = "$3" ]; then
    if ! python3 -I -c 'import sys
sys.exit(sys.stdin.buffer.read().strip() != sys.argv[1].encode())' \
      "VERIFIED_NO_CHANGE: pr=$1 spec=$4 head=$3 verify=PASS" < "$_CFG_CACHE_DIR/agent.out"; then
      _talos_run_fix_drop "$1"
      _talos_run_fix_unchanged "$1" "$2" "$3"
      _run_fail head-moved
    fi
  elif grep -q '^VERIFIED_NO_CHANGE:' "$_CFG_CACHE_DIR/agent.out"; then
    _run_fail head-moved
  fi
  [ "$_v" = "PR_OPENED $1" ] || _run_fail verdict-unreadable
  _bound_head="$_OUT"
}

# Approval readers consume this generation independently of the labels. The
# prior stamp may be an edit of a comment older than every approval on the PR.
_talos_spec_fields() {
  local _comments _role _base _keys=()
  _comments="$(_vcs read-comments "$2")" || return 1
  if [ -z "$4" ] && [[ "$_comments" != *'spec: generation='* ]]; then return 0; fi
  _talos_spec_trust
  if [ "$_TRUST_ON" = 1 ] && [ "$_TRUST_ME" = 0 ]; then
    [ "$_TRUST_REFUSED" = 1 ] && [ -n "$_TRUST_SET" ] || return 1
  fi
  if [ -n "$4" ]; then
    _base="$(_talos_base_branch)"
    for _role in reviewer security adversarial; do
      if [[ "$_comments" = *"role=$_role "* && "$_comments" = *'Policy '* ]]; then
        _keys+=("$(TALOS_RESULT_CONTEXT='' _talos_review_key "$_role" "$2" "$1" "$_base" "$3")")
      else
        _keys+=("")
      fi
    done
  fi
  python3 -I -B -c "$_TALOS_COMMENT_PY"'
import sys
sys.path.insert(0, sys.argv[1])
from talos_spec import read_gate
comments, gate = read_gate(lines, sys.argv[2], sys.argv[3])
if sys.argv[4]:
    gate.rotate(comments, sys.argv[4], sys.argv[5], sys.argv[6:])
gate.fields()
' "$SCRIPT_DIR" "$_TRUST_ON" "$_TRUST_SET" "$4" "$(cfg comments.header)" ${_keys[@]+"${_keys[@]}"} <<< "$_comments"
}

# Read before the diff or clamped QA pre-run, not at posting time. An
# unavailable snapshot can never sign a judgment on a corrected spec.
_talos_spec_epoch() {
  local _comments
  _comments="$(_vcs read-comments "$1" 2>/dev/null)" || return 0
  [[ "$_comments" = *'spec: generation='* ]] || return 0
  _talos_spec_trust
  python3 -I -B -c "$_TALOS_COMMENT_PY"'
import sys
sys.path.insert(0, sys.argv[1])
from talos_spec import read_gate
print(read_gate(lines, sys.argv[2], sys.argv[3])[1].epoch)
' "$SCRIPT_DIR" "$_TRUST_ON" "$_TRUST_SET" <<< "$_comments"
}

_talos_spec_complete() {
  local _doc _role _remove=(--remove qa:pass)
  _doc="$(cat "$TALOS_FIX_SPEC")" && [ -n "$_doc" ] || return 1
  _talos_cap _vcs pr-head "$2"
  [ "$_RC" = 0 ] && [ "$_OUT" = "$TALOS_FIX_HEAD" ] || return 1
  _talos_spec_stamp "$1" "$2" "$_doc" "$TALOS_FIX_KEY" "$TALOS_FIX_HEAD" || return 1
  # An upsert edits this account's stamp, not necessarily the newest trusted
  # stamp. Do not proceed or clear labels unless readers see our generation.
  local _epoch
  _epoch="$(_talos_spec_epoch "$2")" && [ -n "$_epoch" ] &&
    grep -qxF "spec: generation=$_epoch" "$_CFG_CACHE_DIR/spec-stamp" || return 1
  for _role in reviewer security adversarial; do
    grep -q "^spec: retained=$_role:" "$_CFG_CACHE_DIR/spec-stamp" || _remove+=(--remove "$(_talos_label_of "$_role")")
  done
  _vcs label-pr "$2" "${_remove[@]}" >/dev/null || _talos_stop label-failed
}

