#!/usr/bin/env bash
# Regression tests for pipeline-config.sh — key lookup, defaults, type coercion.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"

# JSON config works without PyYAML, so it is the baseline format for tests.
cat > talos.pipeline.json <<'EOF'
{
  "merge": {"method": "rebase"},
  "board": {"enabled": true, "project_number": 7},
  "notifications": {"slack_channel": "C0TEST", "events": ["merged", "blocked"]},
  "roles": {"qa": false}
}
EOF

assert_eq "rebase"  "$(bash "$CFG_SH" merge.method squash)"          "AC7: the single-canonical-file fixture resolves the same values (nested key lookup)"
assert_eq "true"    "$(bash "$CFG_SH" board.enabled false)"          "bool normalised to lowercase string"
assert_eq "false"   "$(bash "$CFG_SH" roles.qa true)"                "false bool wins over default"
assert_eq "7"       "$(bash "$CFG_SH" board.project_number "")"      "numeric value"
assert_eq "C0TEST"  "$(bash "$CFG_SH" notifications.slack_channel)"  "string value, no default arg"
assert_eq "$(printf 'merged\nblocked')" "$(bash "$CFG_SH" notifications.events "")" \
  "list returned newline-separated"
assert_eq "fallback" "$(bash "$CFG_SH" no.such.key fallback)"        "missing key returns default"
assert_eq ""        "$(bash "$CFG_SH" no.such.key)"                  "missing key, no default → empty"

# PIPELINE_CONFIG env var takes priority over local files
mkdir -p elsewhere
cat > elsewhere/other.json <<'EOF'
{"merge": {"method": "merge"}}
EOF
assert_eq "merge" "$(PIPELINE_CONFIG="$SANDBOX/elsewhere/other.json" bash "$CFG_SH" merge.method squash)" \
  "PIPELINE_CONFIG env var overrides local config"

# No config anywhere → default
rm talos.pipeline.json
assert_eq "squash" "$(bash "$CFG_SH" merge.method squash)" "no config file returns default"

# Corrupt config never crashes
echo "{ not json" > talos.pipeline.json
assert_eq "safe" "$(bash "$CFG_SH" merge.method safe)" "corrupt config returns default"
rm talos.pipeline.json

# YAML is never parsed at load (#526): a legacy .yml/.yaml beside the canonical
# json fails the load closed (covered in tests/test-config-json-only.sh), and a
# lone one too. The old "legacy names still honored" behavior is gone: a
# non-canonical name (.claude-pipeline.json, pipeline.json, ...) is simply not
# read -- the canonical json, if present, answers every lookup.
printf '{"merge": {"method": "merge"}}\n' > .claude-pipeline.json
assert_eq "squash" "$(bash "$CFG_SH" merge.method)" \
  "a legacy .claude-pipeline.json beside the canonical json is not read"
cat > talos.pipeline.json <<'EOF'
{"merge": {"required_checks": ["test"]}}
EOF
assert_eq "ci" "$(bash "$CFG_SH" verify.qa_mode local)" \
  "verify.qa_mode defaults to ci when merge.required_checks is non-empty (#195)"

cat > talos.pipeline.json <<'EOF'
{"merge": {"required_checks": []}}
EOF
assert_eq "local" "$(bash "$CFG_SH" verify.qa_mode local)" \
  "verify.qa_mode defaults to local when merge.required_checks is empty (#195)"

rm talos.pipeline.json
assert_eq "local" "$(bash "$CFG_SH" verify.qa_mode local)" \
  "verify.qa_mode defaults to local when no config / merge.required_checks is absent (#195)"

# Fail-closed guard: an explicit verify.qa_mode: ci with an empty
# merge.required_checks list must not pass QA vacuously -- it resolves to
# local instead, with a one-line warning on stderr (#195 review finding 3).
cat > talos.pipeline.json <<'EOF'
{"merge": {"required_checks": []}, "verify": {"qa_mode": "ci"}}
EOF
qa_mode_out="$(bash "$CFG_SH" verify.qa_mode local 2>/tmp/qa_mode_stderr.$$)"
assert_eq "local" "$qa_mode_out" \
  "explicit verify.qa_mode: ci with empty required_checks falls back to local (#195)"
assert_contains "$(cat /tmp/qa_mode_stderr.$$)" "qa_mode=ci" \
  "empty-required_checks fallback prints a stderr warning naming the reason (#195)"
rm -f /tmp/qa_mode_stderr.$$
rm talos.pipeline.json

assert_eq "true" "$(bash "$CFG_SH" verify.targeted true)" \
  "verify.targeted defaults to true when unset (#195)"

cat > talos.pipeline.json <<'EOF'
{
  "merge": {"required_checks": ["test"]},
  "verify": {"commands": ["pytest -q"], "qa_mode": "local", "targeted": false, "ci_wait_s": 60}
}
EOF
assert_eq "local" "$(bash "$CFG_SH" verify.qa_mode ci)" \
  "an explicit verify.qa_mode wins over the required_checks-derived default (#195)"
assert_eq "false" "$(bash "$CFG_SH" verify.targeted true)" \
  "explicit verify.targeted: false overrides the true default (#195)"
assert_eq "60" "$(bash "$CFG_SH" verify.ci_wait_s 900)" \
  "explicit verify.ci_wait_s overrides the 900 default (#195)"
assert_eq "pytest -q" "$(bash "$CFG_SH" verify "")" \
  "verify dict form still returns its commands list for the plain verify key (#195)"
rm talos.pipeline.json

# ── verify.timeout_ms (#205): default, explicit override, non-integer rejection ──
assert_eq "600000" "$(bash "$CFG_SH" verify.timeout_ms 600000)" \
  "verify.timeout_ms defaults to 600000 when absent (#205)"

cat > talos.pipeline.json <<'EOF'
{"verify": {"timeout_ms": 120000}}
EOF
assert_eq "120000" "$(bash "$CFG_SH" verify.timeout_ms 600000)" \
  "explicit verify.timeout_ms overrides the 600000 default (#205)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"verify": {"timeout_ms": "soon"}}
EOF
assert_eq "600000" "$(bash "$CFG_SH" verify.timeout_ms 600000)" \
  "non-integer verify.timeout_ms falls back to the default (#205)"
timeout_ms_err="$(bash "$CFG_SH" verify.timeout_ms 600000 2>&1 >/dev/null)"
assert_contains "$timeout_ms_err" "must be a positive integer" \
  "non-integer verify.timeout_ms warns on stderr (#205)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"verify": {"timeout_ms": 0}}
EOF
assert_eq "600000" "$(bash "$CFG_SH" verify.timeout_ms 600000)" \
  "non-positive verify.timeout_ms falls back to the default (#205)"
rm talos.pipeline.json

# ── verify.ci_wait_s (#205 security follow-up): default, explicit override, ──
# non-integer/non-positive rejection -- mirrors verify.timeout_ms exactly,
# because ci_wait_s is interpolated unquoted into a literal agent-executed
# shell test (`[ "$SECONDS" -ge <VERIFY_CI_WAIT_S> ]`).
assert_eq "900" "$(bash "$CFG_SH" verify.ci_wait_s 900)" \
  "verify.ci_wait_s defaults to 900 when absent (#205)"

cat > talos.pipeline.json <<'EOF'
{"verify": {"ci_wait_s": 120}}
EOF
assert_eq "120" "$(bash "$CFG_SH" verify.ci_wait_s 900)" \
  "explicit verify.ci_wait_s overrides the 900 default (#205)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"verify": {"ci_wait_s": "soon; rm -rf /"}}
EOF
assert_eq "900" "$(bash "$CFG_SH" verify.ci_wait_s 900)" \
  "non-integer verify.ci_wait_s (incl. shell metacharacters) falls back to the default (#205)"
ci_wait_s_err="$(bash "$CFG_SH" verify.ci_wait_s 900 2>&1 >/dev/null)"
assert_contains "$ci_wait_s_err" "must be a positive integer" \
  "non-integer verify.ci_wait_s warns on stderr (#205)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"verify": {"ci_wait_s": 0}}
EOF
assert_eq "900" "$(bash "$CFG_SH" verify.ci_wait_s 900)" \
  "non-positive verify.ci_wait_s falls back to the default (#205)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"merge": {"method": "rebase"}}
EOF
assert_eq "rebase" "$(bash "$CFG_SH" merge.method)" \
  "AC7: the canonical talos.pipeline.json answers the lookup; the legacy name is ignored (a single-file dir is a clean load)"
rm .claude-pipeline.json talos.pipeline.json

# roles.docs_mode (#200): default resolution — auto unless explicitly set
assert_eq "auto" "$(bash "$CFG_SH" roles.docs_mode auto)" \
  "roles.docs_mode: no config file returns the caller-supplied 'auto' default (#200)"

cat > talos.pipeline.json <<'EOF'
{"roles": {"docs_mode": "always"}}
EOF
assert_eq "always" "$(bash "$CFG_SH" roles.docs_mode auto)" \
  "roles.docs_mode: explicit 'always' overrides the 'auto' default (#200)"
rm talos.pipeline.json

cat > talos.pipeline.json <<'EOF'
{"roles": {"docs": true}}
EOF
assert_eq "auto" "$(bash "$CFG_SH" roles.docs_mode auto)" \
  "roles.docs_mode: absent key falls back to the caller default even with sibling roles.* keys set (#200)"
rm talos.pipeline.json

# ── --dump / single-key parity (#169 invariant, #212 review follow-up) ──────
# The header comment on --dump promises "a lookup against this dump is
# byte-identical to calling this script for that key directly". _dump_get
# parses --dump's NUL-delimited output the same way pipeline-cfg-cache.sh's
# cfg() does; a key absent from the dump means "apply the caller's own
# default", exactly like a missing key on the single-key path.
_dump_get() {
  local _key="$1" _dump_file="$2" _k _v
  while IFS= read -r -d '' _k && IFS= read -r -d '' _v; do
    if [ "$_k" = "$_key" ]; then
      printf '%s' "$_v"
      return 0
    fi
  done < "$_dump_file"
  return 1
}

# Baseline parity: a valid config with several already-covered special
# cases (verify dict-form, verify.qa_mode, plain scalars) -- --dump's output
# for each key equals the single-key lookup for that key, unchanged by this
# PR.
cat > talos.pipeline.json <<'EOF'
{
  "merge": {"method": "rebase", "required_checks": ["test"]},
  "board": {"enabled": true, "project_number": 7},
  "verify": {"commands": ["pytest -q"], "qa_mode": "local", "ci_wait_s": 120, "timeout_ms": 120000}
}
EOF
dump_baseline="$SANDBOX/dump-baseline"
bash "$CFG_SH" --dump > "$dump_baseline" 2>/dev/null
for k in merge.method board.enabled board.project_number verify verify.qa_mode \
         verify.ci_wait_s verify.timeout_ms; do
  single="$(bash "$CFG_SH" "$k" "")"
  dumped="$(_dump_get "$k" "$dump_baseline")" || dumped=""
  assert_eq "$single" "$dumped" \
    "--dump matches single-key lookup for $k on a valid config (#169 parity)"
done
rm talos.pipeline.json

# Injection parity: verify.ci_wait_s carrying shell metacharacters and
# verify.timeout_ms carrying a non-positive value must resolve to their
# defaults -- and warn on stderr -- identically on both paths. Before this
# fix, --dump (what cfg() actually reads) returned the raw unvalidated
# value with no warning, reopening the injection surface the single-key
# path closed.
cat > talos.pipeline.json <<'EOF'
{"verify": {"ci_wait_s": "; rm -rf /", "timeout_ms": -5}}
EOF

single_ci_wait_s="$(bash "$CFG_SH" verify.ci_wait_s 900)"
assert_eq "900" "$single_ci_wait_s" \
  "single-key verify.ci_wait_s falls back to the default for an injection payload (#212)"
single_ci_wait_s_err="$(bash "$CFG_SH" verify.ci_wait_s 900 2>&1 >/dev/null)"
assert_contains "$single_ci_wait_s_err" "must be a positive integer" \
  "single-key verify.ci_wait_s warns on stderr for an injection payload (#212)"

single_timeout_ms="$(bash "$CFG_SH" verify.timeout_ms 600000)"
assert_eq "600000" "$single_timeout_ms" \
  "single-key verify.timeout_ms falls back to the default for a non-positive value (#212)"
single_timeout_ms_err="$(bash "$CFG_SH" verify.timeout_ms 600000 2>&1 >/dev/null)"
assert_contains "$single_timeout_ms_err" "must be a positive integer" \
  "single-key verify.timeout_ms warns on stderr for a non-positive value (#212)"

dump_injection="$SANDBOX/dump-injection"
dump_injection_err="$SANDBOX/dump-injection.stderr"
bash "$CFG_SH" --dump > "$dump_injection" 2>"$dump_injection_err"

dump_ci_wait_s="$(_dump_get verify.ci_wait_s "$dump_injection")" || dump_ci_wait_s="900"
assert_eq "900" "$dump_ci_wait_s" \
  "--dump verify.ci_wait_s falls back to the default for an injection payload, same as the single-key path (#212)"

dump_timeout_ms="$(_dump_get verify.timeout_ms "$dump_injection")" || dump_timeout_ms="600000"
assert_eq "600000" "$dump_timeout_ms" \
  "--dump verify.timeout_ms falls back to the default for a non-positive value, same as the single-key path (#212)"

assert_contains "$(cat "$dump_injection_err")" "verify.ci_wait_s must be a positive integer" \
  "--dump warns on stderr for verify.ci_wait_s, same as the single-key path (#212)"
assert_contains "$(cat "$dump_injection_err")" "verify.timeout_ms must be a positive integer" \
  "--dump warns on stderr for verify.timeout_ms, same as the single-key path (#212)"
rm talos.pipeline.json

# ── agents.restamp_model / agents.roles.<role>.restamp_model (#258) ────────
# Documented precedence: role restamp_model -> global restamp_model ->
# agents.model. A re-stamp dispatch should default to the same cheap tier
# as agents.model rather than the session default an unset
# agents.roles.<role>.model would fall back to.

# No agents.restamp_model anywhere -> falls all the way back to agents.model,
# for both a role with no override at all and a role with an unrelated
# (.model, not .restamp_model) override.
cat > talos.pipeline.json <<'EOF'
{"agents": {"model": "claude-haiku-4-5", "roles": {"reviewer": {"model": "claude-opus-5"}}}}
EOF
assert_eq "claude-haiku-4-5" "$(bash "$CFG_SH" agents.restamp_model "")" \
  "agents.restamp_model with no override falls back to agents.model (#258)"
assert_eq "claude-haiku-4-5" "$(bash "$CFG_SH" agents.roles.reviewer.restamp_model "")" \
  "agents.roles.<role>.restamp_model falls back to agents.model when neither restamp key is set (#258)"
assert_eq "claude-haiku-4-5" "$(bash "$CFG_SH" agents.roles.docs.restamp_model "")" \
  "agents.roles.<role>.restamp_model falls back to agents.model for a role with no agents.roles entry at all (#258)"
rm talos.pipeline.json

# Global agents.restamp_model set, no per-role override -> role inherits the
# global restamp_model, not agents.model.
cat > talos.pipeline.json <<'EOF'
{"agents": {"model": "claude-sonnet-5", "restamp_model": "claude-haiku-4-5", "roles": {"reviewer": {"model": "claude-opus-5"}}}}
EOF
assert_eq "claude-haiku-4-5" "$(bash "$CFG_SH" agents.restamp_model "")" \
  "agents.restamp_model returns its own explicit value (#258)"
assert_eq "claude-haiku-4-5" "$(bash "$CFG_SH" agents.roles.reviewer.restamp_model "")" \
  "agents.roles.<role>.restamp_model falls back to the global restamp_model, not agents.model, when set (#258)"
rm talos.pipeline.json

# Role restamp_model set -> wins over both the global restamp_model and
# agents.model.
cat > talos.pipeline.json <<'EOF'
{
  "agents": {
    "model": "claude-sonnet-5",
    "restamp_model": "claude-haiku-4-5-global",
    "roles": {"qa": {"restamp_model": "claude-haiku-4-5-role"}}
  }
}
EOF
assert_eq "claude-haiku-4-5-role" "$(bash "$CFG_SH" agents.roles.qa.restamp_model "")" \
  "agents.roles.<role>.restamp_model wins over both agents.restamp_model and agents.model (#258)"
assert_eq "claude-haiku-4-5-global" "$(bash "$CFG_SH" agents.restamp_model "")" \
  "the global agents.restamp_model is unaffected by a role-specific override (#258)"

# --dump parity: the derived value matches the single-key lookup exactly.
dump_restamp="$SANDBOX/dump-restamp"
bash "$CFG_SH" --dump > "$dump_restamp" 2>/dev/null
for k in agents.restamp_model agents.roles.qa.restamp_model; do
  single="$(bash "$CFG_SH" "$k" "")"
  dumped="$(_dump_get "$k" "$dump_restamp")" || dumped=""
  assert_eq "$single" "$dumped" \
    "--dump matches single-key lookup for $k (#258 parity)"
done
rm talos.pipeline.json

# ── agents.effort / agents.roles.<role>.effort / agents.restamp_effort (#271) ──
# Same chain shapes as agents.model/.restamp_model above, plus allowed-value
# validation (low/medium/high/max) that neither model nor runner has.

# No agents.effort anywhere -> empty (no session-default fallback the way
# restamp_model borrows agents.model -- an unset effort really does mean
# "let the runner apply its own default").
cat > talos.pipeline.json <<'EOF'
{"agents": {"model": "claude-haiku-4-5"}}
EOF
assert_eq "" "$(bash "$CFG_SH" agents.effort "")" \
  "agents.effort with no override is empty (#271)"
assert_eq "" "$(bash "$CFG_SH" agents.roles.developer.effort "")" \
  "agents.roles.<role>.effort with no override is empty (#271)"
rm talos.pipeline.json

# Explicit agents.effort value round-trips.
cat > talos.pipeline.json <<'EOF'
{"agents": {"effort": "medium"}}
EOF
assert_eq "medium" "$(bash "$CFG_SH" agents.effort "")" \
  "agents.effort returns its explicit value (#271)"
rm talos.pipeline.json

# Invalid agents.effort value fails validation with a clear message and
# falls back to the caller's default, same fail-closed shape as
# verify.timeout_ms / verify.ci_wait_s.
cat > talos.pipeline.json <<'EOF'
{"agents": {"effort": "ultra-mega"}}
EOF
assert_eq "" "$(bash "$CFG_SH" agents.effort "")" \
  "invalid agents.effort falls back to the default (#271)"
effort_err="$(bash "$CFG_SH" agents.effort "" 2>&1 >/dev/null)"
assert_contains "$effort_err" "must be one of low, medium, high, max" \
  "invalid agents.effort warns on stderr with a clear message (#271)"
assert_contains "$effort_err" "ultra-mega" \
  "invalid agents.effort error names the offending value (#271)"
rm talos.pipeline.json

# Invalid agents.roles.<role>.effort value fails the same way.
cat > talos.pipeline.json <<'EOF'
{"agents": {"roles": {"qa": {"effort": "not-a-level"}}}}
EOF
assert_eq "" "$(bash "$CFG_SH" agents.roles.qa.effort "")" \
  "invalid agents.roles.<role>.effort falls back to the default (#271)"
role_effort_err="$(bash "$CFG_SH" agents.roles.qa.effort "" 2>&1 >/dev/null)"
assert_contains "$role_effort_err" "must be one of low, medium, high, max" \
  "invalid agents.roles.<role>.effort warns on stderr (#271)"
rm talos.pipeline.json

# ── agents.restamp_effort / agents.roles.<role>.restamp_effort (#271) ──
# Documented precedence: role restamp_effort -> global restamp_effort ->
# agents.effort (mirrors agents.restamp_model exactly, base key
# agents.effort instead of agents.model).

# No agents.restamp_effort anywhere -> falls back to agents.effort, for both
# a role with no override at all and a role with an unrelated (.effort, not
# .restamp_effort) override.
cat > talos.pipeline.json <<'EOF'
{"agents": {"effort": "low", "roles": {"reviewer": {"effort": "high"}}}}
EOF
assert_eq "low" "$(bash "$CFG_SH" agents.restamp_effort "")" \
  "agents.restamp_effort with no override falls back to agents.effort (#271)"
assert_eq "low" "$(bash "$CFG_SH" agents.roles.reviewer.restamp_effort "")" \
  "agents.roles.<role>.restamp_effort falls back to agents.effort when neither restamp key is set (#271)"
assert_eq "low" "$(bash "$CFG_SH" agents.roles.docs.restamp_effort "")" \
  "agents.roles.<role>.restamp_effort falls back to agents.effort for a role with no agents.roles entry at all (#271)"
rm talos.pipeline.json

# Global agents.restamp_effort set, no per-role override -> role inherits the
# global restamp_effort, not agents.effort.
cat > talos.pipeline.json <<'EOF'
{"agents": {"effort": "high", "restamp_effort": "low", "roles": {"reviewer": {"effort": "max"}}}}
EOF
assert_eq "low" "$(bash "$CFG_SH" agents.restamp_effort "")" \
  "agents.restamp_effort returns its own explicit value (#271)"
assert_eq "low" "$(bash "$CFG_SH" agents.roles.reviewer.restamp_effort "")" \
  "agents.roles.<role>.restamp_effort falls back to the global restamp_effort, not agents.effort, when set (#271)"
rm talos.pipeline.json

# Role restamp_effort set -> wins over both the global restamp_effort and
# agents.effort.
cat > talos.pipeline.json <<'EOF'
{
  "agents": {
    "effort": "high",
    "restamp_effort": "medium",
    "roles": {"qa": {"restamp_effort": "low"}}
  }
}
EOF
assert_eq "low" "$(bash "$CFG_SH" agents.roles.qa.restamp_effort "")" \
  "agents.roles.<role>.restamp_effort wins over both agents.restamp_effort and agents.effort (#271)"
assert_eq "medium" "$(bash "$CFG_SH" agents.restamp_effort "")" \
  "the global agents.restamp_effort is unaffected by a role-specific override (#271)"

# --dump parity: the derived value matches the single-key lookup exactly.
dump_restamp_effort="$SANDBOX/dump-restamp-effort"
bash "$CFG_SH" --dump > "$dump_restamp_effort" 2>/dev/null
for k in agents.restamp_effort agents.roles.qa.restamp_effort; do
  single="$(bash "$CFG_SH" "$k" "")"
  dumped="$(_dump_get "$k" "$dump_restamp_effort")" || dumped=""
  assert_eq "$single" "$dumped" \
    "--dump matches single-key lookup for $k (#271 parity)"
done
rm talos.pipeline.json

# ── tests.e2e_journeys: the declared critical browser journeys ─────────────
# A list of repo-relative spec paths. Anything else is refused whole: one
# warning naming the key, and the key reads as unset on both lookup paths.
journeys_dump="$SANDBOX/dump-journeys"
journeys_err="$SANDBOX/journeys-err"
journeys_cfg() { printf '{"tests": {"e2e_journeys": %s}}\n' "$1" > talos.pipeline.json; }
absent_out="$(bash "$CFG_SH" tests.e2e_journeys 2>/dev/null)"; absent_rc=$?

journeys_cfg '["e2e/sign-in.spec.ts", "e2e/checkout.spec.ts", "app/(shop)/[id]/a_b-c.spec.ts"]'
want="$(printf 'e2e/sign-in.spec.ts\ne2e/checkout.spec.ts\napp/(shop)/[id]/a_b-c.spec.ts')"
assert_eq "$want" "$(bash "$CFG_SH" tests.e2e_journeys 2>"$journeys_err")" "AC1 tests.e2e_journeys prints each spec path"
assert_eq "" "$(cat "$journeys_err")" "AC1 tests.e2e_journeys is a known key: no warning"
bash "$CFG_SH" --dump > "$journeys_dump" 2>"$journeys_err"
assert_eq "$want" "$(_dump_get tests.e2e_journeys "$journeys_dump")" "AC1 --dump carries the same journey list"
assert_eq "" "$(cat "$journeys_err")" "AC1 --dump prints no warning for the journey list"

journeys_refused() {  # $1=assertion label, $2=JSON value of tests.e2e_journeys
  local out rc
  journeys_cfg "$2"
  out="$(bash "$CFG_SH" tests.e2e_journeys 2>"$journeys_err")"; rc=$?
  assert_eq "$absent_out/$absent_rc" "$out/$rc" "$1 reads as unset: $2"
  assert_eq "1" "$(grep -c '^pipeline-config: tests\.e2e_journeys' "$journeys_err")" "$1 one warning names the key: $2"
  bash "$CFG_SH" --dump > "$journeys_dump" 2>"$journeys_err"
  assert_eq "0" "$(tr '\0' '\n' < "$journeys_dump" | grep -c '^tests\.e2e_journeys')" "$1 --dump drops the key: $2"
  assert_eq "1" "$(grep -c '^pipeline-config: tests\.e2e_journeys' "$journeys_err")" "$1 --dump warns once: $2"
}
for bad in '"e2e/sign-in.spec.ts"' '7' '{"sign_in": "e2e/sign-in.spec.ts"}'; do
  journeys_refused "AC2 a value that is not a list" "$bad"
done
for bad in '7' '""' '"/etc/x.spec.ts"' '"../x.spec.ts"' '"e2e/../x.spec.ts"' '"a b.spec.ts"' '"x;rm.spec.ts"' '"x.spec.ts\n"'; do
  journeys_refused "AC3 an entry that is not a spec path" "[\"e2e/ok.spec.ts\", $bad]"
done
rm talos.pipeline.json

finish
