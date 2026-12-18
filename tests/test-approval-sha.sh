#!/usr/bin/env bash
# Regression tests for pipeline-vcs.sh check-approval-sha and pr-head subcommands.
# Covers all [test] acceptance criteria from the PM spec (issue #53).
# Every test can fail: disabling the feature causes it to go RED.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"

# ── Sandbox git setup ─────────────────────────────────────────────────────────
git config user.email "test@talos.invalid"
git config user.name "talos-test"

# Use an isolated config file so sandbox commits never interfere with cfg reads.
printf '{}' > test-approval-config.json
export PIPELINE_CONFIG="$SANDBOX/test-approval-config.json"

# SHA_A — baseline commit (no special paths)
printf 'initial\n' > feature.txt
git add feature.txt
git commit -q -m "initial commit"
SHA_A="$(git rev-parse HEAD)"
# The PR's base: without it the own-file listing fails and stales (#1463).
git update-ref refs/remotes/origin/main "$SHA_A"

# SHA_B — docs-only delta: only README.md changed (covered by default *.md waiver)
printf 'readme update\n' > README.md
git add README.md
git commit -q -m "docs: update readme"
SHA_B="$(git rev-parse HEAD)"

# SHA_C — scripts/ path changed (hard-coded non-waivable prefix)
mkdir -p scripts
printf '#!/bin/bash\n# stub\n' > scripts/fake.sh
git add scripts/fake.sh
git commit -q -m "scripts: add fake helper"
SHA_C="$(git rev-parse HEAD)"

# SHA_D — talos.pipeline.yml path changed (hard-coded non-waivable exact match)
# We write it in the sandbox git repo; PIPELINE_CONFIG above prevents it from
# being picked up as the Talos config for subsequent cfg() calls.
printf '# pipeline config change\n' > talos.pipeline.yml
git add talos.pipeline.yml
git commit -q -m "chore: edit pipeline config"
SHA_D="$(git rev-parse HEAD)"

# SHA_E — arbitrary source file changed (not in waiver list)
printf 'source change\n' > src_core.js
git add src_core.js
git commit -q -m "src: core change"
SHA_E="$(git rev-parse HEAD)"

# SHA_F — *.example config files only, branched directly off SHA_A so the
# delta contains ONLY the two .example files (issue #196: must be covered by
# DEFAULT_WAIVER). Built on its own branch to avoid inheriting the scripts/,
# talos.pipeline.yml, and src_core.js changes from SHA_C/SHA_D/SHA_E.
_orig_branch="$(git symbolic-ref --short HEAD)"
git checkout -q -b tmp-example-only "$SHA_A"
printf '{"example": true}\n' > talos.pipeline.json.example
printf 'example: true\n' > talos.pipeline.yml.example
git add talos.pipeline.json.example talos.pipeline.yml.example
git commit -q -m "docs: regenerate example pipeline configs"
SHA_F="$(git rev-parse HEAD)"
git checkout -q "$_orig_branch"

# ── Helpers ───────────────────────────────────────────────────────────────────

# mk_comment_with_marker <sha> <role> — produce a single-element JSON comments array
mk_comment_with_marker() {
  printf '[{"body":"approval done\\n<!-- talos:approval sha=%s role=%s -->"}]' "$1" "$2"
}

# vcs_check <head_sha> <labels_json> <comments_json> [extra-env...] — run check-approval-sha
vcs_check() {
  local head="$1" labels="$2" comments="$3"; shift 3
  STUB_PR_HEAD_SHA="$head" \
  STUB_PR_LABELS_JSON="$labels" \
  STUB_PR_COMMENTS_JSON="$comments" \
  PIPELINE_CONFIG="$PIPELINE_CONFIG" \
  "$@" \
  bash "$VCS" check-approval-sha 9 2>&1
}

# ── [test] no approval labels → exit 0 immediately ────────────────────────────
out="$(vcs_check "$SHA_B" '[]' '[]')"; rc=$?
assert_exit_code 0 "$rc" "no approval labels: exits 0"
assert_contains "$out" "no approval labels" "no approval labels: explains itself"

# ── [test] approval label present + marker matches head SHA → exit 0 ──────────
_c="$(mk_comment_with_marker "$SHA_B" qa)"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 0 "$rc" "matching SHA: exits 0"
assert_contains "$out" "all approval labels are current" "matching SHA: reports all current"

# ── [test] approval label present + no marker → exit 1 (fail-closed) ──────────
# Case A regression guard: no talos:approval text at all -> existing message, byte-identical.
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' '[{"body":"qa pass no marker"}]')"; rc=$?
assert_exit_code 1 "$rc" "missing marker (Case A): exits 1 (fail-closed)"
assert_contains "$out" "no SHA marker in PR comments" "missing marker (Case A): existing message byte-identical"
assert_contains "$out" "qa:pass" "missing marker (Case A): names the label"
assert_not_contains "$out" "found talos:approval text" "missing marker (Case A): no near-miss message when no approval text"

# -- [test] Issue #142: near-miss -- unwrapped marker text present but no valid wrapper --
# Case B: talos:approval sha= text in a comment but no HTML-comment wrapper.
# RED before fix: gate reported "no SHA marker" instead of naming the expected form.
_near_miss_sha="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
_near_miss_comment="[{\"body\":\"talos:approval sha=${_near_miss_sha} role=qa\"}]"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_near_miss_comment")"; rc=$?
assert_exit_code 1 "$rc" "#142 near-miss (Case B): exits 1 (fail-closed, unchanged)"
assert_contains "$out" "found talos:approval text but no valid marker" \
  "#142 near-miss (Case B): names near-miss condition (RED before fix)"
assert_contains "$out" "expected <!-- talos:approval sha=<40-hex-lowercase> role=<role> -->" \
  "#142 near-miss (Case B): names expected form"
assert_contains "$out" "as the last non-whitespace line" \
  "#142 near-miss (Case B): names last-line requirement"
assert_not_contains "$out" "no SHA marker in PR comments" \
  "#142 near-miss (Case B): old generic message NOT shown when near-miss present"

# Exit status is identical for both Case A and Case B (both exit 1, proven above).

# ── [test] SHA mismatch + changed file is waivable → exit 0 ───────────────────
# SHA_A → SHA_B only changed README.md, which matches default *.md waiver
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 0 "$rc" "waivable delta (README.md): exits 0"
assert_contains "$out" "all approval labels are current" "waivable delta: reports current"

# ── [test] SHA mismatch + non-waivable source file changed → exit 1 ───────────
# SHA_A → SHA_E includes src_core.js which is not in the default waiver list
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "non-waivable source file: exits 1"
assert_contains "$out" "STALE qa:pass" "non-waivable source file: names stale label"
assert_contains "$out" "non-waivable files changed" "non-waivable source file: explains reason"

# ── [test] scripts/ path is never waivable regardless of config ───────────────
# SHA_A → SHA_C includes scripts/fake.sh (hard-coded non-waivable prefix)
_c="$(mk_comment_with_marker "$SHA_A" qa)"

# With default waiver — scripts/ must still block
out="$(vcs_check "$SHA_C" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "scripts/ path with default waiver: exits 1"
assert_contains "$out" "STALE" "scripts/ path: stale reported"

# Even with a very permissive custom waiver that includes 'docs/**' and '*.md',
# scripts/ is still blocked because it is hard-coded non-waivable.
printf '{"merge": {"approval_waiver_paths": ["*.md", "docs/**", "CHANGELOG.md"]}}\n' \
  > test-approval-config.json
out="$(vcs_check "$SHA_C" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "scripts/ path with custom waiver: exits 1 (hard-coded block)"
printf '{}' > test-approval-config.json   # restore empty config

# ── [test] talos.pipeline.yml change is never waivable ────────────────────────
# SHA_A → SHA_D includes talos.pipeline.yml (hard-coded exact non-waivable)
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_D" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "talos.pipeline.yml change: exits 1 (never waivable)"
assert_contains "$out" "STALE" "talos.pipeline.yml change: stale reported"

# ── [test] fail-closed when head SHA cannot be resolved ───────────────────────
# When STUB_PR_HEAD_SHA is unset or empty the combined JSON has headRefOid:"".
# The stub uses ${VAR-default} (not :-) so empty string is preserved (not substituted).
# The stub cannot force an empty headRefOid through this path (a sentinel call here
# asserted nothing); the pr-head and check-approval-sha unresolvable-SHA cases and
# the git diff failure test below cover it.
pass "unresolvable SHA: fail-closed behavior covered via pr-head test and git diff failure test"

# ── [test] all four approval labels match head SHA → exit 0 ───────────────────
_allc='[{"body":"<!-- talos:approval sha=SHA_B role=qa -->"},{"body":"<!-- talos:approval sha=SHA_B role=reviewer -->"},{"body":"<!-- talos:approval sha=SHA_B role=security -->"},{"body":"<!-- talos:approval sha=SHA_B role=docs -->"}]'
_allc="${_allc//SHA_B/$SHA_B}"
out="$(vcs_check "$SHA_B" \
  '[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"docs:done"}]' \
  "$_allc")"; rc=$?
assert_exit_code 0 "$rc" "all four labels match: exits 0"
assert_contains "$out" "all approval labels are current" "all four labels: all current"

# ── [test] reads merge.approval_waiver_paths from config ──────────────────────
# Custom waiver: only CHANGELOG.md.  SHA_A→SHA_B changed README.md → not waived.
printf '{"merge": {"approval_waiver_paths": ["CHANGELOG.md"]}}\n' \
  > test-approval-config.json
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "custom waiver excludes README.md: exits 1"
assert_contains "$out" "STALE" "custom waiver excludes README.md: stale reported"

# Same delta passes when custom waiver includes *.md
printf '{"merge": {"approval_waiver_paths": ["*.md", "CHANGELOG.md"]}}\n' \
  > test-approval-config.json
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 0 "$rc" "custom waiver includes *.md: exits 0"
printf '{}' > test-approval-config.json   # restore

# ── [test] issue #428: agent instructions are non-waivable ────────────────────
# One isolated one-file delta per path, each branched off SHA_A, so a stale
# verdict cannot be caused by scripts/ or any other path in the shared history.
_orig_branch="$(git symbolic-ref --short HEAD)"
# A delta is a commit off SHA_A that adds the given paths, built with git plumbing
# (no checkout, no work tree). Every path in a group shares one check-approval-sha
# call: the stale reason names up to five blocked files, so a path counts as stale
# when it is one of the names in that list (groups are at most five paths), and as
# waived when the whole group exits 0. A path the group does not settle is re-run
# alone, so each path is still judged on its own one-file delta.
_UE="$(printf '\303\274')"
_c="$(mk_comment_with_marker "$SHA_A" qa)"
_commit_428() {  # <path>... -- prints a commit off SHA_A whose tree adds every path
  local _idx="$SANDBOX/.idx428" _blob _p _tree
  _blob="$(printf 'edit\n' | git hash-object -w --stdin)"
  rm -f "$_idx"
  GIT_INDEX_FILE="$_idx" git read-tree "$SHA_A"
  for _p in "$@"; do printf '100644 blob %s\t%s\n' "$_blob" "$_p"; done \
    | GIT_INDEX_FILE="$_idx" git -c core.ignorecase=false update-index --index-info
  _tree="$(GIT_INDEX_FILE="$_idx" git write-tree)"
  rm -f "$_idx"
  git commit-tree "$_tree" -p "$SHA_A" -m "edit"
}
_delta_428() {  # <path> -- one-file commit off SHA_A on a throwaway branch; prints SHA
  git checkout -q -B tmp-428 "$SHA_A"
  mkdir -p "$(dirname "$1")"
  printf 'edit\n' > "$1"
  git add "$1"
  git commit -q -m "edit $1"
  git rev-parse HEAD
}
_run_428() {  # <path>... -- out/rc of check-approval-sha on ONE commit holding every path
  local _h
  _h="$(_commit_428 "$@")"
  out="$(vcs_check "$_h" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
}
_batch_428() {  # <callback> <stale|waived> <path>... -- calls "<callback> <path>" with out/rc set
  local _cb="$1" _mode="$2" _max=5 _grp _p _lst _gout _grc
  shift 2
  [ "$_mode" = waived ] && _max=100
  while [ "$#" -gt 0 ]; do
    _grp=()
    while [ "$#" -gt 0 ] && [ "${#_grp[@]}" -lt "$_max" ]; do _grp[${#_grp[@]}]="$1"; shift; done
    _run_428 "${_grp[@]}"
    _gout="$out"; _grc="$rc"
    _lst="$(printf '%s\n' "$_gout" | sed -n 's/.*non-waivable files changed since [0-9a-f]*: //p' | head -n 1)"
    for _p in "${_grp[@]}"; do
      case "$_mode:$_grc" in
        stale:1) case ", $_lst, " in *", $_p, "*) out="$_gout"; rc="$_grc" ;; *) _run_428 "$_p" ;; esac ;;
        waived:0) out="$_gout"; rc="$_grc" ;;
        *) _run_428 "$_p" ;;
      esac
      "$_cb" "$_p"
    done
  done
}
_cb_stale_428() {
  assert_exit_code 1 "$rc" "#428 $1 only: default waiver does not cover it, exits 1"
  assert_contains "$out" "STALE qa:pass (qa)" "#428 $1 only: qa approval stale"
}
_cb_waived_428() {
  if [ "$1" = "docs/$_UE.md" ]; then
    assert_exit_code 0 "$rc" "#428 docs/<non-ASCII>.md only: stays waived, exits 0"
  else
    assert_exit_code 0 "$rc" "#428 $1 only: stays waived by default, exits 0"
  fi
}
_batch_428 _cb_stale_428 stale agents/qa.md skills/pipeline/SKILL.md templates/prompts/qa.md AGENTS.md CLAUDE.md \
          sub/AGENTS.md a/b/CLAUDE.md .claude/agents/developer.md .claude/skills/x/SKILL.md \
          .claude/commands/pr.md .claude/talos/scripts/x.sh .agents/x.md \
          Skills/pipeline/SKILL.md Agents/qa.md AGENTS.MD claude.md .Claude/agents/x.md \
          GEMINI.md sub/GEMINI.md .gemini/system.md .agent/rules/x.md .pi/SYSTEM.md AGENTS.override.md a/b/AGENTS.override.md \
          .codex/config.toml .codex/notes.md .claude/rules/x.md CLAUDE.local.md sub/CLAUDE.local.md \
          GEMINI.MD Gemini.md .Gemini/x.md .PI/x.md AGENTS.OVERRIDE.MD claude.LOCAL.md .Claude/Rules/x.md \
          sub/.claude/rules/x.md sub/.agents/rules/x.md sub/.agent/rules/x.md sub/.gemini/system.md sub/.pi/SYSTEM.md sub/.codex/notes.md \
          a/b/.claude/skills/x/SKILL.md a/.claude/agents/x.md a/.Claude/Commands/x.md a/.AGENTS/x.md \
          .claude/oracles/skills/x/SKILL.md .claude/oracles/docs/x.md sub/.Claude/Oracles/docs/x.md
_batch_428 _cb_waived_428 waived README.md docs/reference.md templates/comments/qa-verdict.md \
          docs/agents/x.md docs/skills/x.md .pip/x.md .agentx/x.md .gemini-notes/x.md .codexx/x.md \
          GEMINI.md.example sub/.pip/x.md sub/.claude/notes.md "docs/$_UE.md"

# #431: a broad config waiver cannot widen the runner instruction paths.
_cb_431() {
  assert_exit_code 1 "$rc" "#431 $1 with *.md* config waiver: exits 1"
  assert_contains "$out" "STALE qa:pass (qa)" "#431 $1 with *.md* config waiver: stale"
}
printf '%s\n' '{"merge": {"approval_waiver_paths": ["*.md*"]}}' > test-approval-config.json
_batch_428 _cb_431 stale GEMINI.md .pi/SYSTEM.md sub/.claude/rules/x.md sub/.agents/rules/x.md
printf '{}' > test-approval-config.json

# Non-ASCII paths: git would quote them without -z, hiding the prefix. Stale
# under the default waiver and under a broad *.md* config waiver; a non-ASCII
# docs name stays waived (in the waived group above).
_cb_nonascii() {
  assert_exit_code 1 "$rc" "#428 non-ASCII $1 (config $_cfg): exits 1"
  assert_contains "$out" "STALE qa:pass (qa)" "#428 non-ASCII $1 (config $_cfg): stale"
}
for _cfg in '{}' '{"merge": {"approval_waiver_paths": ["*.md*"]}}'; do
  printf '%s\n' "$_cfg" > test-approval-config.json
  _batch_428 _cb_nonascii stale "skills/$_UE/SKILL.md" "Skills/$_UE/x.md"
done
printf '{}' > test-approval-config.json

# #449 (C33): a changed path that is not valid UTF-8 cannot be decoded, so it
# cannot be judged waivable: fail closed. Name it `\377.md` (waivable by *.md if
# it could be read) and write the commit with plumbing, because some file systems
# (APFS) refuse to create such a file.
_BADNAME="$(printf '\377.md')"
_bad_tree="$( { git ls-tree -z "$SHA_A"; printf '100644 blob %s\t%s\0' "$(printf 'x\n' | git hash-object -w --stdin)" "$_BADNAME"; } | git mktree -z)"
_bad_head="$(git commit-tree "$_bad_tree" -p "$SHA_A" -m "449 invalid UTF-8 path")"
assert_eq "ff2e6d6400" "$(git diff --name-only -z "$SHA_A" "$_bad_head" | od -An -tx1 | tr -d ' \n')" \
  "#449 control: the fixture commit carries the raw invalid-UTF-8 path"
out="$(vcs_check "$_bad_head" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "#449 invalid UTF-8 path in the delta: exits 1 (fail closed)"
assert_contains "$out" "STALE qa:pass (qa): cannot list the files the PR changes" "#449 invalid UTF-8 path in the delta: qa approval stale, path unreadable"
printf '%s\n' '{"merge": {"approval_waiver_paths": ["*.md*"]}}' > test-approval-config.json
out="$(vcs_check "$_bad_head" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
printf '{}' > test-approval-config.json
assert_exit_code 1 "$rc" "#449 invalid UTF-8 path with a broad config waiver: still exits 1"

# A rename out of skills/ into docs/ reports the old path too (--no-renames).
git checkout -q -B tmp-428 "$SHA_A"
mkdir -p skills/x
printf 'instructions\n' > skills/x/SKILL.md
git add skills/x/SKILL.md
git commit -q -m "428 add skills/x/SKILL.md"
_R0="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$_R0"   # the skill is on the base
mkdir -p docs
git mv skills/x/SKILL.md docs/x.md
git commit -q -m "428 mv skills/x/SKILL.md docs/x.md"
_R1="$(git rev-parse HEAD)"
out="$(vcs_check "$_R1" '[{"name":"qa:pass"}]' "$(mk_comment_with_marker "$_R0" qa)")"; rc=$?
assert_exit_code 1 "$rc" "#428 rename skills/x/SKILL.md -> docs/x.md: exits 1"
assert_contains "$out" "skills/x/SKILL.md" "#428 rename out of skills/: old path named"
git update-ref refs/remotes/origin/main "$SHA_A"

# A config that lists skills/** as waivable is ignored for those paths, with a stderr note.
printf '{"merge": {"approval_waiver_paths": ["skills/**", "*.md"]}}\n' > test-approval-config.json
_h="$(_delta_428 skills/pipeline/SKILL.md)"
out="$(vcs_check "$_h" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "#428 config lists skills/**: skills/ delta still stale, exits 1"
assert_contains "$out" "entry 'skills/**' ignored for agent-instruction paths" "#428 config lists skills/**: stderr note"
printf '{}' > test-approval-config.json   # restore
git checkout -q "$_orig_branch"

# ── [test] git diff failure → treat as non-waivable → exit 1 ─────────────────
# Use a bogus current head SHA that git cannot find → diff fails → fail-closed
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(STUB_PR_HEAD_SHA="deadbeef0000000000000000000000000000000000" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "git diff failure: exits 1 (fail-closed)"
assert_contains "$out" "STALE" "git diff failure: reported as stale"

# ── [test] talos.pipeline.yml parse error → safe degradation to defaults ───────
# Write an unparseable config (not valid JSON or YAML the python3 block uses).
# When cfg() can't parse, it returns "" → Python uses DEFAULT_WAIVER (*.md etc.).
# SHA_A→SHA_B: README.md changes; *.md is in DEFAULT_WAIVER → should waive.
# If degradation is WRONG (raises instead of falling back), we'd get an exit!=0 with traceback.
printf 'not: valid: yaml: !!python/object: foo\n  bad_indent\n' \
  > test-approval-config.json  # deliberately invalid
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c" 2>&1)"; rc_unused=$?
assert_not_contains "$out" "Traceback" "config parse error: no Python traceback on bad config"
printf '{}' > test-approval-config.json   # restore

# ── [test] catch-all waiver entries are rejected → blocks ─────────────────────
_assert_waiver_rejected() {
  # $1=entry $2=description
  printf '{"merge": {"approval_waiver_paths": ["%s"]}}\n' "$1" > test-approval-config.json
  _c2="$(mk_comment_with_marker "$SHA_A" qa)"
  _out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_c2")"; _rc=$?
  assert_exit_code 1 "$_rc" "waiver validation $2: exits 1"
  assert_contains "$_out" "$1" "waiver validation $2: offending entry named"
  printf '{}' > test-approval-config.json   # restore
}

_assert_waiver_rejected '*'       "catch-all '*'"
_assert_waiver_rejected '**'      "catch-all '**'"
_assert_waiver_rejected '*/*'     "path-wildcard '*/*'"
_assert_waiver_rejected '**/*'    "path-wildcard '**/*'"

# Regression guard specifically named in the issue #196 PM spec canary set.
_assert_waiver_rejected '*.sh'    "generic script glob '*.sh'"

# ── [test] issue #196: *.example files are covered by DEFAULT_WAIVER ──────────
# SHA_A → SHA_F only touches talos.pipeline.json.example / talos.pipeline.yml.example.
# No config override (waiver_entries falls back to DEFAULT_WAIVER) — RED on
# unpatched main (where DEFAULT_WAIVER lacked '*.example'), GREEN after the fix.
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_F" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 0 "$rc" "#196 *.example-only delta: DEFAULT_WAIVER covers it, exits 0"
assert_contains "$out" "all approval labels are current" "#196 *.example-only delta: reports current"

# ── [test] issue #196: hypothetical catch-all DEFAULT_WAIVER still fails validation ──
# validate_waiver_entries() runs unconditionally against whatever waiver_entries
# resolves to -- including DEFAULT_WAIVER when no config override is present.
# Prove that invariant holds even if a future edit widened the default to a
# catch-all, by running against a throwaway copy of the script with DEFAULT_WAIVER
# mutated to include '*'. This must NOT be achieved by weakening VALIDATION_CANARIES.
# Written inside the real scripts/ dir (not $SANDBOX) so SCRIPT_DIR resolves
# and cfg()'s pipeline-config.sh sibling is found; removed via trap below.
_hypothetical_vcs="$TALOS_ROOT/scripts/.vcs-hypothetical-catchall.sh.tmp"
_cleanup_hypothetical_vcs() { rm -f "$_hypothetical_vcs"; }
trap '_is_trap_owner && _cleanup_hypothetical_vcs' EXIT
sed "s/CHANGELOG.md', '\*\.example'\]/CHANGELOG.md', '*.example', '*']/" \
  "$VCS" > "$_hypothetical_vcs"
# Sanity: the substitution must have actually changed something. Since #177
# slice 2, DEFAULT_WAIVER is defined exactly once (in the shared
# _vcs_shared_check_approval_sha helper both adapters call) instead of once
# per provider block, so the patch touches exactly one line.
_changed_lines="$(diff "$VCS" "$_hypothetical_vcs" | grep -c '^>' || true)"
assert_eq "1" "$_changed_lines" "#196 hypothetical catch-all default: sed patched the single shared definition"
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_B" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$_hypothetical_vcs" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "#196 hypothetical catch-all default: still rejected, exits 1"
assert_contains "$out" "rejected (catch-all or covers non-waivable paths)" \
  "#196 hypothetical catch-all default: validation error reported"

# ── [test] issue #196: check-approval-sha --stale-list stdout format ──────────
# Without the flag: stdout has no "stale role=" line (behavior unchanged).
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "#196 stale without --stale-list: still exits 1"
assert_not_contains "$out" "stale role=" "#196 stale without --stale-list: no stdout stale-list line"

# With the flag: stdout gains one "stale role=<role> label=<label>" line per stale role.
out="$(STUB_PR_HEAD_SHA="$SHA_E" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 --stale-list 2>"$SANDBOX/stale-list.err")"; rc=$?
assert_exit_code 1 "$rc" "#196 --stale-list: still exits 1"
assert_contains "$out" "stale role=qa label=qa:pass" "#196 --stale-list: stdout carries greppable stale line"
err_only="$(cat "$SANDBOX/stale-list.err")"
assert_contains "$err_only" "STALE qa:pass" "#196 --stale-list: existing stderr prose unchanged"

# ── [test] issue #590: the stale line names the SHA the marker carried ────────
# AC1: a role stale through a SHA mismatch gets a third pair, sha=<marker sha>
# (docs-gate diffs from it); a role stale through a marker fault (here: no
# marker at all) keeps the two-pair line.
_c="[{\"body\":\"docs posted\\n<!-- talos:approval sha=${SHA_A} role=docs -->\"},{\"body\":\"qa pass, no marker\"}]"
out="$(STUB_PR_HEAD_SHA="$SHA_E" \
       STUB_PR_LABELS_JSON='[{"name":"docs:done"},{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 --stale-list 2>"$SANDBOX/stale-sha.err")"; rc=$?
assert_exit_code 1 "$rc" "AC1 --stale-list with a stale role and a marker-less role: exits 1"
assert_eq "stale role=docs label=docs:done sha=$SHA_A" "$(grep '^stale role=docs ' <<<"$out")" \
  "AC1 a stale role whose marker carried a SHA: the line ends with sha=<marker sha>"
assert_eq "stale role=qa label=qa:pass" "$(grep '^stale role=qa ' <<<"$out")" \
  "AC1 a role stale through a marker fault: the two-pair line, no sha="

# ── [test] pr-head: prints head SHA, fails when unresolvable ──────────────────
out="$(STUB_PR_HEAD_SHA="$SHA_B" PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" pr-head 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "pr-head: exits 0 on success"
assert_eq "$SHA_B" "$(printf '%s' "$out" | tr -d '[:space:]')" "pr-head: returns head SHA"

# pr-head fails when the PR reports no head SHA (STUB_PR_HEAD_SHA set but empty).
out="$(STUB_PR_HEAD_SHA='' PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" pr-head 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "pr-head: exits 1 when SHA unresolvable"
assert_contains "$out" "could not resolve head SHA" "pr-head: descriptive error"

# Also test check-approval-sha fail-closed on an unresolvable head SHA:
out="$(STUB_PR_HEAD_SHA='' STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "unresolvable SHA: check-approval-sha exits 1 (fail-closed)"
assert_contains "$out" "could not resolve head SHA" "unresolvable SHA: descriptive error"

# ── Dry-run: new verbs emit [dry-run] and make no live gh calls ───────────────
: > "$GH_LOG"
out="$(PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" --dry-run pr-head 9
       PIPELINE_CONFIG="$PIPELINE_CONFIG" bash "$VCS" --dry-run check-approval-sha 9)"
assert_contains "$out" "[dry-run]" "new verbs support --dry-run"
log_no_repo="$(grep -v "jq .full_name" "$GH_LOG" 2>/dev/null || true)"
assert_eq "" "$log_no_repo" "dry-run makes no live GitHub calls"

# ── Issue #66 Part B: quoted-marker MUST NOT satisfy check-approval-sha ───────

# mk_comment_with_marker_author <sha> <role> <author-login> — includes author field
mk_comment_with_marker_author() {
  printf '[{"body":"approval done\\n<!-- talos:approval sha=%s role=%s -->","author":{"login":"%s"}}]' \
    "$1" "$2" "$3"
}

# mk_quoted_comment <sha> <role> — marker buried in a quote-reply block (not last line)
mk_quoted_comment() {
  printf '[{"body":"> <!-- talos:approval sha=%s role=%s -->\\n\\nI am quoting the above.","author":{"login":"trusted-bot"}}]' \
    "$1" "$2"
}

# [test] Part B: a marker inside a quoted block does NOT satisfy check-approval-sha.
# The marker must be the last non-whitespace line of the body.
_qc="$(mk_quoted_comment "$SHA_B" qa)"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_qc")"; rc=$?
assert_exit_code 1 "$rc" "quoted marker: check-approval-sha exits 1 (marker not on last line)"
assert_contains "$out" "no SHA marker" "quoted marker: treated as missing, not as approval"

# [test] Part B regression: a marker that IS the last line still passes (no over-correction).
_lc="$(mk_comment_with_marker_author "$SHA_B" qa "trusted-bot")"
out="$(STUB_CURRENT_USER=trusted-bot vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_lc")"; rc=$?
assert_exit_code 0 "$rc" "last-line marker: check-approval-sha exits 0 (happy path)"
assert_contains "$out" "all approval labels are current" "last-line marker: reports all current"

# ── Issue #66 Part A: trusted-author allow-list for check-approval-sha ────────

# [test] with trusted_authors configured, a marker from an untrusted author is treated as stale.
printf '{"markers": {"trusted_authors": ["trusted-bot"]}}\n' > test-approval-config.json
_untrusted="$(printf '[{"body":"approval done\\n<!-- talos:approval sha=%s role=qa -->","author":{"login":"evil-commenter"}}]' "$SHA_B")"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_untrusted")"; rc=$?
assert_exit_code 1 "$rc" "untrusted author: check-approval-sha exits 1 (marker skipped)"
assert_contains "$out" "no SHA marker" "untrusted author: treated as missing marker"
printf '{}' > test-approval-config.json  # restore

# [test] with trusted_authors configured, a trusted author's marker satisfies the gate
# (EXIT-ZERO PROOF: proves the fix does not over-correct into rejecting everything).
printf '{"markers": {"trusted_authors": ["trusted-bot"]}}\n' > test-approval-config.json
_trusted="$(mk_comment_with_marker_author "$SHA_B" qa "trusted-bot")"
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_trusted")"; rc=$?
assert_exit_code 0 "$rc" "trusted author + last-line marker: exits 0 (exit-zero proof)"
assert_contains "$out" "all approval labels are current" "trusted author: gate satisfied"
printf '{}' > test-approval-config.json  # restore

# [test] with markers.trusted_authors absent, the resolved operator identity (GET /user)
# is the one trusted author: the marker the operator's own account posted is accepted.
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$(mk_comment_with_marker "$SHA_B" qa)")"; rc=$?
assert_exit_code 0 "$rc" "unconfigured trusted_authors: the operator's own marker exits 0"
assert_contains "$out" "all approval labels are current" \
  "unconfigured trusted_authors: the operator's own marker is accepted"
# GET /user refused (an Actions GITHUB_TOKEN) and no trusted_authors: fail closed, saying how to fix it.
out="$(STUB_CURRENT_USER_STATUS=403 vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$(mk_comment_with_marker "$SHA_B" qa)")"; rc=$?
assert_exit_code 1 "$rc" "refused identity, trusted_authors unset: exits 1 (fail closed)"
assert_contains "$out" "markers.trusted_authors is not set" \
  "refused identity, trusted_authors unset: the warning names the fix"

# ── Issue #81: fabricated-SHA diagnostic improvements ────────────────────────

BOGUS_SHA="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
ABBREV_SHA="bed2e4a"

# [test A] case (b): marker SHA not in repo → new distinct message, still exit 1
# Regression spec: must say "does not exist in this repository"
# and must NOT say "Invalid revision range"
_c="$(mk_comment_with_marker "$BOGUS_SHA" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "fabricated SHA: exits 1 (fail-closed)"
assert_contains "$out" "does not exist in this repository" \
  "fabricated SHA: new distinct message emitted"
assert_not_contains "$out" "Invalid revision range" \
  "fabricated SHA: old confusing git-layer message suppressed"

# [test B] case (a) regression guard: real-but-old SHA still gets stale-approval message
# This is the highest-priority regression: a broken probe would hit the
# does-not-exist path for every real SHA, silently breaking the gate.
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "real old SHA: exits 1 (stale)"
assert_contains "$out" "non-waivable files changed since" \
  "real old SHA: stale-approval message is UNCHANGED"
assert_not_contains "$out" "does not exist in this repository" \
  "real old SHA: does NOT hit the fabricated-SHA path"

# [test D] exit-zero proof: marker SHA == head SHA → exit 0
# Without this, a crashing probe would make every case block (appearing healthy
# while permanently broken).
_c="$(mk_comment_with_marker "$SHA_E" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 0 "$rc" "matching SHA (exit-zero proof): exits 0"
assert_contains "$out" "all approval labels are current" \
  "matching SHA (exit-zero proof): gate is satisfied"

# [test E] abbreviated SHA is rejected at parse time (format check)
# Abbreviated SHAs can expand to the wrong commit; stages must use full SHAs.
_c="$(mk_comment_with_marker "$ABBREV_SHA" qa)"
out="$(vcs_check "$SHA_E" '[{"name":"qa:pass"}]' "$_c")"; rc=$?
assert_exit_code 1 "$rc" "abbreviated SHA: exits 1 (rejected at parse)"
assert_contains "$out" "is not a valid 40-character commit SHA" \
  "abbreviated SHA: format-check message emitted"
# [test F] remediation text names pr-head as correct source (issue #101).
# Assertions are non-vacuous: they pin the rendered sentence, not incidental
# error text.  bash command-substitution failures also write "command
# substitution" / "syntax error" to stderr — caught by the last two checks.
assert_contains "$out" "must obtain the SHA via pipeline-vcs.sh pr-head" \
  "abbreviated SHA: remediation names pr-head (full rendered clause)"
assert_not_contains "$out" "must post the full SHA from git rev-parse HEAD" \
  "abbreviated SHA: old remediation instruction is gone"
assert_not_contains "$out" "command substitution" \
  "abbreviated SHA: no bash command-substitution error in output"
assert_not_contains "$out" "syntax error" \
  "abbreviated SHA: no bash syntax error in output"

# ── Issue #102: base-sync false-invalidation fix ──────────────────────────────
# Build a branching git history to simulate a base-branch sync.
#
# Timeline:
#   SHA_A            — common ancestor (only feature.txt; scripts/ absent)
#   SHA_ORIGIN_MAIN  — origin/main advances: adds scripts/new_helper.sh (non-waivable)
#   SHA_PR_OWN       — PR branch: adds agents/pr-agent.md (PR's own waivable file)
#   SHA_AFTER_SYNC   — PR branch after merging SHA_ORIGIN_MAIN (base sync)
#
# With the fix:
#   git diff SHA_PR_OWN..SHA_AFTER_SYNC  = scripts/new_helper.sh  (from sync)
#   git diff origin/main...SHA_AFTER_SYNC = agents/pr-agent.md    (PR's own file)
#   Intersection = {} → exit 0 (no false invalidation)
#
# Note: mkdir -p is required after git checkout SHA_A because SHA_A predates
# both the scripts/ and agents/ directories.

# Branch 1: origin/main advances with a non-waivable file.
git checkout "$SHA_A" -b _sync_main_sim -q 2>/dev/null
mkdir -p scripts
printf '#!/bin/bash\n# helper from another merged PR\n' > scripts/new_helper.sh
git add scripts/new_helper.sh
git commit -q -m "scripts: helper from another merged PR"
SHA_ORIGIN_MAIN="$(git rev-parse HEAD)"

# Branch 2: PR only adds agents/pr-agent.md (no scripts/ change).
git checkout "$SHA_A" -b _sync_pr_sim -q 2>/dev/null
mkdir -p agents
printf 'agent content\n' > agents/pr-agent.md
git add agents/pr-agent.md
git commit -q -m "agents: add pr agent (PR own change)"
SHA_PR_OWN="$(git rev-parse HEAD)"

# Set the origin/main tracking ref so the three-dot diff resolves.
git update-ref refs/remotes/origin/main "$SHA_ORIGIN_MAIN"

# Base sync: merge origin/main advances into PR branch (no conflict — different files).
git merge "$SHA_ORIGIN_MAIN" --no-edit -q 2>/dev/null
SHA_AFTER_SYNC="$(git rev-parse HEAD)"

# [test #102-1] Base sync bringing unrelated non-waivable file does NOT invalidate.
# This is the headline regression from PR #99.
# RED on original code: git diff SHA_PR_OWN..SHA_AFTER_SYNC = scripts/new_helper.sh
# (non-waivable) → old code emitted STALE; new code filters it out via pr_own_files.
_c="$(mk_comment_with_marker "$SHA_PR_OWN" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_AFTER_SYNC" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "#102-1 base-sync unrelated non-waivable: exits 0 (no false invalidation)"
assert_contains "$out" "all approval labels are current" \
  "#102-1 base-sync unrelated non-waivable: gate satisfied"
assert_not_contains "$out" "STALE" \
  "#102-1 base-sync unrelated non-waivable: no STALE emitted"

# [test #102-2] Genuine post-approval edit to a non-waivable path DOES invalidate.
# Regression guard (highest priority): PR author edits scripts/fake.sh after approval.
# origin/main = SHA_A; SHA_C = SHA_A + README.md + scripts/fake.sh.
# pr_own_files = {README.md, scripts/fake.sh} (all files PR changed vs origin/main).
# scripts/fake.sh survives the filter (is in pr_own_files) → STALE.
# Message MUST be byte-identical to main's rendered format (PM rule 3).
git update-ref refs/remotes/origin/main "$SHA_A"

_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_C" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "#102-2 genuine post-approval edit to scripts/: exits 1 (STALE)"
assert_contains "$out" "STALE qa:pass (qa)" "#102-2 genuine edit: STALE label named"
assert_contains "$out" "non-waivable files changed since" "#102-2 genuine edit: stale reason present"
assert_contains "$out" "scripts/fake.sh" "#102-2 genuine edit: offending file named"

# Byte-identical check: extract and display the rendered stale message.
_stale_msg="$(printf '%s' "$out" | grep 'STALE qa:pass')"
printf 'RENDERED STALE MSG: %s\n' "$_stale_msg"
assert_contains "$_stale_msg" \
  "pipeline-vcs: check-approval-sha: STALE qa:pass (qa): non-waivable files changed since" \
  "#102-2 genuine edit: message format byte-identical to main"

# [test #102-3] File touched by BOTH the PR and a base-branch update → STALE (fail-closed).
# PM decision 2: same-file-touched-by-both is intentionally invalidated.
# A merge resolution the reviewer never saw may exist; re-review is warranted.
#
# Scenario (no merge conflict needed):
#   origin/main has scripts/shared.sh="v1" (SHA_BOTH_ORIGIN).
#   PR edits scripts/shared.sh to "v2" (SHA_BOTH_HEAD), approval at SHA_BOTH_ORIGIN.
#   pr_own_files = {scripts/shared.sh} (v2 differs from origin/main's v1).
#   changed = {scripts/shared.sh} (approval at v1, head at v2).
#   Intersection = {scripts/shared.sh} → STALE.
git checkout "$SHA_A" -b _sync_both_sim -q 2>/dev/null
mkdir -p scripts
printf 'v1-from-main\n' > scripts/shared.sh
git add scripts/shared.sh
git commit -q -m "scripts: shared.sh v1 (origin/main state)"
SHA_BOTH_ORIGIN="$(git rev-parse HEAD)"
git update-ref refs/remotes/origin/main "$SHA_BOTH_ORIGIN"

# PR edits the same file after approval
printf 'v2-from-pr\n' > scripts/shared.sh
git add scripts/shared.sh
git commit -q -m "scripts: shared.sh v2 (PR edit after approval)"
SHA_BOTH_HEAD="$(git rev-parse HEAD)"

_c="$(mk_comment_with_marker "$SHA_BOTH_ORIGIN" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_BOTH_HEAD" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "#102-3 same-file-touched-by-both: exits 1 (STALE — fail-closed)"
assert_contains "$out" "STALE" "#102-3 same-file-touched-by-both: STALE emitted"
assert_contains "$out" "scripts/shared.sh" "#102-3 same-file-touched-by-both: offending file named"

# [test #102-4] Waiver path: base sync brings waivable file → exit 0.
# PR only adds agents/another.md; base sync brought README.md (waivable via *.md).
# git diff SHA_WAIVER_PR_OWN..SHA_WAIVER_SYNC = {README.md} (from sync)
# git diff origin/main...SHA_WAIVER_SYNC = {agents/another.md} (PR's own file)
# Intersection = {} → filter removes README.md → exit 0.
git checkout "$SHA_A" -b _sync_waiver_main -q 2>/dev/null
printf 'readme from main\n' >> README.md
git add README.md
git commit -q -m "docs: README update from main"
SHA_WAIVER_MAIN="$(git rev-parse HEAD)"

git checkout "$SHA_A" -b _sync_waiver_pr -q 2>/dev/null
mkdir -p agents
printf 'another agent\n' > agents/another.md
git add agents/another.md
git commit -q -m "agents: another"
SHA_WAIVER_PR_OWN="$(git rev-parse HEAD)"

git update-ref refs/remotes/origin/main "$SHA_WAIVER_MAIN"
git merge "$SHA_WAIVER_MAIN" --no-edit -q 2>/dev/null
SHA_WAIVER_SYNC="$(git rev-parse HEAD)"

_c="$(mk_comment_with_marker "$SHA_WAIVER_PR_OWN" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_WAIVER_SYNC" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "#102-4 waiver path via base-sync: exits 0"
assert_contains "$out" "all approval labels are current" "#102-4 waiver path: gate satisfied"

# [test #102-5] EXIT-ZERO PROOF: current marker (SHA == HEAD) exits 0.
# Sanity guard: the fix must not break the happy path where marker SHA equals head SHA.
_c="$(mk_comment_with_marker "$SHA_AFTER_SYNC" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_AFTER_SYNC" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 0 "$rc" "#102-5 exit-zero proof: current marker exits 0"
assert_contains "$out" "all approval labels are current" "#102-5 exit-zero proof: gate satisfied"

# [test #102-6] Three-dot diff failure → fail closed (#1463).
# A non-existent base_ref_name means the PR's own files cannot be listed: STALE.
git update-ref refs/remotes/origin/main "$SHA_A"
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_C" \
       STUB_PR_BASE_REF_NAME="nonexistent-branch-xyz" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" "#102-6 three-dot diff failure: exits 1"
assert_contains "$out" "STALE" "#102-6 three-dot diff failure: STALE emitted"

# ── Issue #128: Role validation — VALID_ROLES enforcement ────────────────────
#
# M1 (unknown role — new behaviour): marker with role=qa-extra is logged to
# stderr as unknown and skipped; gate exits 1 (STALE, no valid marker).
# Without Change: gate exits 1 too (role-equality fails qa-extra!=qa) but the
# new stderr line is absent. RED comes from missing log line, not exit code.

_invalid_role_comment='[{"body":"approval done\n<!-- talos:approval sha='"$SHA_B"' role=qa-extra -->"}]'
out="$(vcs_check "$SHA_B" '[{"name":"qa:pass"}]' "$_invalid_role_comment")"; rc=$?
assert_exit_code 1 "$rc" \
  "#128 M1 unknown role: exits 1 (no valid marker for qa:pass)"
assert_contains "$out" "ignoring marker with unknown role 'qa-extra'" \
  "#128 M1 unknown role: stderr log line emitted (RED without Change)"
assert_contains "$out" "valid: adversarial, docs, qa, reviewer, security" \
  "#128 M1 unknown role: valid set listed in log line"
assert_contains "$out" "no SHA marker" \
  "#128 M1 unknown role: gate falls through to STALE no-marker path"

# role=review is the specific invalid value from PR #125.
_review_role_comment='[{"body":"approval done\n<!-- talos:approval sha='"$SHA_B"' role=review -->"}]'
out="$(vcs_check "$SHA_B" '[{"name":"review:approved"}]' "$_review_role_comment")"; rc=$?
assert_exit_code 1 "$rc" \
  "#128 M1 role=review (PR#125 case): exits 1 (not a valid role)"
assert_contains "$out" "ignoring marker with unknown role 'review'" \
  "#128 M1 role=review: stderr log line emitted"

# M2 (regression — valid role passes): each of the four canonical roles is accepted.
for _r in qa reviewer security docs; do
  _label=""
  case "$_r" in
    qa)       _label="qa:pass"           ;;
    reviewer) _label="review:approved"   ;;
    security) _label="security:approved" ;;
    docs)     _label="docs:done"         ;;
  esac
  _c="$(mk_comment_with_marker "$SHA_B" "$_r")"
  out="$(vcs_check "$SHA_B" "[{\"name\":\"$_label\"}]" "$_c")"; rc=$?
  assert_exit_code 0 "$rc" \
    "#128 M2 valid role=$_r: exits 0 (regression guard)"
  assert_contains "$out" "all approval labels are current" \
    "#128 M2 valid role=$_r: gate satisfied"
done

# M3 (regression — full four-role approval set still passes, byte-identical).
# This is the regression guard the spec calls most important: genuinely
# dispatched approvals must still merge, unchanged.
_all4='[{"body":"<!-- talos:approval sha=HSHA role=qa -->"},{"body":"<!-- talos:approval sha=HSHA role=reviewer -->"},{"body":"<!-- talos:approval sha=HSHA role=security -->"},{"body":"<!-- talos:approval sha=HSHA role=docs -->"}]'
_all4="${_all4//HSHA/$SHA_B}"
out="$(vcs_check "$SHA_B" \
  '[{"name":"qa:pass"},{"name":"review:approved"},{"name":"security:approved"},{"name":"docs:done"}]' \
  "$_all4")"; rc=$?
assert_exit_code 0 "$rc" \
  "#128 M3 full four-role set: exits 0 (regression guard — must not break real approvals)"
assert_contains "$out" "all approval labels are current" \
  "#128 M3 full four-role set: all current reported"
assert_not_contains "$out" "ignoring marker" \
  "#128 M3 full four-role set: no spurious unknown-role warnings"

# M4 (regression — stale SHA still blocked after role validation added).
# role=qa is valid; but the marker SHA is old and non-waivable files changed.
git update-ref refs/remotes/origin/main "$SHA_A"
_c="$(mk_comment_with_marker "$SHA_A" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_C" \
       STUB_PR_BASE_REF_NAME="main" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 2>&1)"; rc=$?
assert_exit_code 1 "$rc" \
  "#128 M4 stale SHA: exits 1 (VALID_ROLES check must not disturb stale-SHA path)"
assert_contains "$out" "STALE" \
  "#128 M4 stale SHA: STALE reported as before"
assert_not_contains "$out" "ignoring marker" \
  "#128 M4 stale SHA: no spurious unknown-role warning for valid role"

# ── [test] AC1 (#1539): --stale-list and --head combine ───────────────────────
# The merge gate binds its approval-SHA check to the head it will merge or
# enqueue at, so the two flags must work together: the labels are judged against
# the given head, and --stale-list still prints its machine-readable lines.
# Marker at SHA_B (docs-only delta); the freshly read PR head is SHA_E, whose
# delta from SHA_B touches the non-waivable src_core.js.
_c="$(mk_comment_with_marker "$SHA_B" qa)"
out="$(STUB_PR_HEAD_SHA="$SHA_E" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 --stale-list --head "$SHA_B" 2>&1)"; rc=$?
assert_exit_code 0 "$rc" \
  "AC1 (#1539) --stale-list --head <sha>: the labels are judged against the given head, not the fresh read (exit 0)"
out="$(STUB_PR_HEAD_SHA="$SHA_E" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 --stale-list 2>&1)"; rc=$?
assert_exit_code 1 "$rc" \
  "AC1 (#1539) control, same fixture without --head: the fresh head is stale (exit 1)"
assert_contains "$out" "stale role=qa label=qa:pass" \
  "AC1 (#1539) control: the stale line is printed (the --head form must print them too)"
out="$(STUB_PR_HEAD_SHA="$SHA_E" \
       STUB_PR_LABELS_JSON='[{"name":"qa:pass"}]' \
       STUB_PR_COMMENTS_JSON="$_c" \
       PIPELINE_CONFIG="$PIPELINE_CONFIG" \
       bash "$VCS" check-approval-sha 9 --stale-list --head "$SHA_E" 2>&1)"; rc=$?
assert_exit_code 1 "$rc" \
  "AC1 (#1539) --stale-list --head at the fresh head: stale (exit 1), the flag order changes nothing"
assert_contains "$out" "stale role=qa label=qa:pass sha=$SHA_B" \
  "AC1 (#1539) --stale-list --head still prints the stale line with the marker sha"

finish
