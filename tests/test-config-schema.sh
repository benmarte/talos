#!/usr/bin/env bash
# test-config-schema.sh -- the generated JSON Schema for talos.pipeline.json:
# the checked-in copy, its drift check, its validator and the loader's $schema
# opt-in. The defaults table is the only source; the schema is generated.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox

GEN="$TALOS_ROOT/tests/gen-config-schema.py"
SCHEMA="$TALOS_ROOT/talos.pipeline.schema.json"

# ── AC1: the checked-in schema is the generated one, and --check can fail ─────
rc=0
python3 "$GEN" --check "$SCHEMA" >/dev/null 2>&1 || rc=$?
assert_eq "0" "$rc" "AC1 the checked-in schema equals the one generated from the defaults table"

drift="$SANDBOX/drift.schema.json"
python3 - "$SCHEMA" "$drift" <<'PY'
import json
import sys
src, dst = sys.argv[1], sys.argv[2]
with open(src) as f:
    data = json.load(f)
data["properties"]["limits"]["properties"]["max_fix_attempts"]["type"] = "string"
with open(dst, "w") as f:
    json.dump(data, f, indent=2)
    f.write("\n")
PY
rc=0
python3 "$GEN" --check "$drift" >/dev/null 2>&1 || rc=$?
assert_eq "1" "$rc" "AC1 --check exits 1 when one property's type is changed"

# ── AC2: --validate accepts the example and names each offending path ────────
rc=0
python3 "$GEN" --validate "$TALOS_ROOT/talos.pipeline.json.example" >/dev/null 2>&1 || rc=$?
assert_eq "0" "$rc" "AC2 --validate accepts the shipped example"

printf '%s\n' '{"limits": {"bogus": 1}}' > "$SANDBOX/unknown.json"
rc=0
out="$(python3 "$GEN" --validate "$SANDBOX/unknown.json" 2>&1)" || rc=$?
assert_eq "1" "$rc" "AC2 --validate rejects an unknown key"
assert_contains "$out" "limits.bogus" "AC2 the unknown-key problem names limits.bogus"

printf '%s\n' '{"limits": {"max_fix_attempts": "three"}}' > "$SANDBOX/wrong-type.json"
rc=0
out="$(python3 "$GEN" --validate "$SANDBOX/wrong-type.json" 2>&1)" || rc=$?
assert_eq "1" "$rc" "AC2 --validate rejects a wrong-typed value"
assert_contains "$out" "limits.max_fix_attempts" \
  "AC2 the wrong-type problem names limits.max_fix_attempts"

# ── AC3: $schema is an opt-in, not a config key ──────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"$schema": "./talos.pipeline.schema.json", "limits": {"bogus": 1}}
EOF
err_file="$SANDBOX/config.err"
show="$(bash "$TALOS_ROOT/scripts/pipeline-config.sh" --show 2>"$err_file")"
assert_not_contains "$show" '$schema' "AC3 --show prints no \$schema line"
dump_err="$(bash "$TALOS_ROOT/scripts/pipeline-config.sh" --dump 2>&1 1>/dev/null)"
assert_not_contains "$dump_err" "unknown config key '\$schema'" \
  "AC3 the \$schema opt-in produces no unknown-key warning"
assert_contains "$dump_err" "limits.bogus" \
  "AC3 a genuinely unknown key beside \$schema still warns"

finish
