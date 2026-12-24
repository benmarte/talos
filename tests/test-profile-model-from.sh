#!/usr/bin/env bash
# tests/test-profile-model-from.sh -- a profile resolves its stage model from a
# loopback OpenAI-compatible /v1/models at stage start (#1216):
# agents.model_from, agents.model_match and the user-file-only
# agents.model_from_allow.
#
#   AC1   model auto + model_from: claude gets --model <id> and the four
#         ANTHROPIC_*MODEL variables; a custom runner gets TALOS_MODEL
#   AC2   model_match picks the first matching id; none matching stops
#   AC3   unreachable / non-2xx stop the stage before any runner starts
#   AC4   a non-loopback host is refused at config load unless the USER file
#         allow-lists it
#   AC5   no model_from: today's resolve line, argv and env
#   AC7   --resolve-roles prints model=auto(<id>)
#   AC8   the stage_complete event records the resolved id
#   AC9   MODEL_FROM_TOKEN from the user-level .env is sent as a bearer token
#   AC10  the three keys load with no unknown-key warning
#
# Stub CLIs only (tests/stubs/) and a stub HTTP server on 127.0.0.1. The token
# is assembled at run time and never handed to an assert that prints it.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

AGENT="$TALOS_ROOT/scripts/pipeline-agent.sh"
CONFIG="$TALOS_ROOT/scripts/pipeline-config.sh"

# A user-level .env inside a git work tree is refused, and the sandbox repo
# encloses HOME: work from a project repo of its own, TALOS_HOME outside it (as
# tests/test-api-credits.sh does).
rm -rf "${SANDBOX:?}/.git"
PROJ="$SANDBOX/proj"
TH="$SANDBOX/th"
mkdir -p "$PROJ" "$TH" || exit 1
git -C "$PROJ" init -q
git -C "$PROJ" remote add origin git@github.com:acme/widget.git
cd "$PROJ" || exit 1
export TALOS_HOME="$TH"

# A real stage runs this suite with some of these set: none may answer here.
unset ANTHROPIC_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL \
      ANTHROPIC_DEFAULT_HAIKU_MODEL ANTHROPIC_BASE_URL MODEL_FROM_TOKEN PIPELINE_CONFIG \
      TALOS_WRITE_LOG TALOS_STAGE_TIMEOUT_DIVISOR TALOS_PR TALOS_STAGE_DURATION_S TALOS_SHAPE \
      TALOS_CONTEXT_WINDOW CLAUDE_CODE_AUTO_COMPACT_WINDOW

export RUNNER_LOG="$SANDBOX/runner.log"
OUT_F="$SANDBOX/stage.out"
ERR_F="$SANDBOX/stage.err"
EVENTS="$PROJ/.git/talos/events.jsonl"
export CL_ENV="$SANDBOX/claude.env"
export STUB_CLAUDE_HOOK='env > "$CL_ENV"'
CUSTOM_OUT="$SANDBOX/custom.model"

# ── The stub /v1/models server ──────────────────────────────────────────────
# /ok -> m-1; /two -> a-1, b-2; /nf -> 404. Every request appends
# "<path><TAB><Authorization or ->" to $REQ_LOG.
REQ_LOG="$SANDBOX/requests.log"
PORT_F="$SANDBOX/port"
cat > "$SANDBOX/srv.py" <<'TALOS_PYsrvR7mK2qX9wLb'
import http.server, json, sys
port_f, log_f = sys.argv[1], sys.argv[2]
BODIES = {"/ok/v1/models": {"data": [{"id": "m-1"}]},
          "/two/v1/models": {"data": [{"id": "a-1"}, {"id": "b-2"}]}}
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with open(log_f, "a") as f:
            f.write("%s\t%s\n" % (self.path, self.headers.get("Authorization") or "-"))
        body = BODIES.get(self.path)
        if body is None:
            self.send_response(404); self.end_headers(); return
        raw = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
    def log_message(self, *a):
        pass
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
with open(port_f + ".tmp", "w") as f:
    f.write(str(srv.server_address[1]))
import os
os.rename(port_f + ".tmp", port_f)
srv.serve_forever()
TALOS_PYsrvR7mK2qX9wLb
python3 -I "$SANDBOX/srv.py" "$PORT_F" "$REQ_LOG" </dev/null >/dev/null 2>&1 &
SRV_PID=$!
trap 'kill "$SRV_PID" 2>/dev/null; _sandbox_cleanup' EXIT
for _i in $(seq 1 50); do [ -s "$PORT_F" ] && break; sleep 0.1; done
PORT="$(cat "$PORT_F" 2>/dev/null)"
[ -n "$PORT" ] || { fail "the stub server started"; finish; exit 1; }
BASE="http://127.0.0.1:$PORT"
# A port with nothing listening.
CLOSED="$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')"

# ── Helpers ─────────────────────────────────────────────────────────────────
set_cfg() { printf '%s\n' "$1" > "$PROJ/talos.pipeline.json"; }
user_cfg() { printf '%s\n' "$1" > "$TH/talos.pipeline.json"; chmod 600 "$TH/talos.pipeline.json"; }
# prof_cfg <url> [extra profile json] [runner]: profile `local`, model auto.
prof_cfg() {
  set_cfg '{"agents": {"profile": "local", "capture_usage": false, "profiles": {"local": {"runner": "'"${3:-claude}"'", "model": "auto", "model_from": "'"$1"'"'"${2:-}"'}}}}'
}
fresh() {
  rm -rf "${PROJ:?}/.talos" "${PROJ:?}/.git/talos"
  rm -f "$TH/.env" "$TH/talos.pipeline.json" "$CL_ENV" "$CUSTOM_OUT"
  : > "$REQ_LOG"
}
# stage [role]: stdout in $OUT_F, stderr in $ERR_F, exit code in $RC, the
# claude argv in $ARGV.
stage() {
  : > "$RUNNER_LOG"
  bash "$AGENT" "${1:-developer}" "the task text" > "$OUT_F" 2> "$ERR_F"; RC=$?
  ARGV="$(grep '^CLAUDE ARGS' "$RUNNER_LOG" | head -1)"
}
claude_calls() { grep -c '^CLAUDE ARGS' "$RUNNER_LOG"; }
env_val() { [ -f "$CL_ENV" ] && grep "^$1=" "$CL_ENV" | head -1 | cut -d= -f2-; }
event_model() {
  python3 -I - "$EVENTS" <<'TALOS_PYevM4nQ8sZ1kTd'
import json, os, sys
m = "<no-event>"
if os.path.isfile(sys.argv[1]):
    for l in open(sys.argv[1]).read().splitlines():
        e = json.loads(l)
        if e.get("event") == "stage_complete":
            m = e.get("model")
print(m)
TALOS_PYevM4nQ8sZ1kTd
}
resolve_line() { bash "$AGENT" --resolve-roles "$1" 2>/dev/null | tr '\0' '\n' | sed -n 3p; }

# A profile selected at runtime gets its own model, aliases and role window.
fresh
set_cfg '{"agents":{"runner":"codex","context_window":8192,"fallback":["backup"],
  "profiles":{"backup":{"runner":"claude","model":"auto","model_from":"'"$BASE"'/two/v1/models",
  "model_match":"^b","context_window":16384,"roles":{"developer":{"context_window":32768}}}}}}'
STUB_CODEX_EXIT=75 stage
assert_eq "0" "$RC" "fallback profile runs after provider failure"
assert_contains "$ARGV" "[--model] [b-2]" "fallback resolves its own gateway and pattern"
assert_eq "b-2" "$(env_val ANTHROPIC_MODEL)" "fallback gets its own gateway alias"
assert_eq "32768" "$(env_val CLAUDE_CODE_AUTO_COMPACT_WINDOW)" "fallback uses its own role's context window"
assert_eq "b-2" "$(event_model)" "fallback event records the resolved model"

fresh
set_cfg '{"agents":{"profile":"primary","fallback":["backup"],"profiles":{
  "primary":{"runner":"codex","context_window":8192},
  "backup":{"runner":"custom","runner_cmd":"printenv TALOS_CONTEXT_WINDOW > '"$CUSTOM_OUT"' || echo uncapped > '"$CUSTOM_OUT"'"}}}}'
STUB_CODEX_EXIT=75 stage
assert_eq "uncapped" "$(cat "$CUSTOM_OUT")" "a fallback without a window does not inherit the primary cap"

fresh
set_cfg '{"agents":{"profile":"primary","fallback":["backup","pi"],"profiles":{
  "primary":{"runner":"codex","runner_cmd":"echo wrong-endpoint"},
  "backup":{"runner":"claude","roles":{"developer":{"runner":"custom"}}}}}}'
STUB_CODEX_EXIT=75 stage
assert_eq "pi-stub-ok" "$(cat "$OUT_F")" "fallback role without its own custom command skips rather than invoking the primary endpoint"

# ── AC1 / AC8: model auto resolves to the gateway's first id ───────────────
fresh
prof_cfg "$BASE/ok/v1/models"
stage
assert_eq "0" "$RC" "AC1 the stage runs (rc)"
assert_contains "$ARGV" "[--model] [m-1]" "AC1 claude gets --model m-1"
assert_not_contains "$ARGV" "[auto]" "AC1 claude never gets the literal auto"
assert_eq "m-1" "$(env_val ANTHROPIC_MODEL)" "AC1 claude env ANTHROPIC_MODEL=m-1"
assert_eq "m-1" "$(env_val ANTHROPIC_DEFAULT_OPUS_MODEL)" "AC1 claude env ANTHROPIC_DEFAULT_OPUS_MODEL=m-1"
assert_eq "m-1" "$(env_val ANTHROPIC_DEFAULT_SONNET_MODEL)" "AC1 claude env ANTHROPIC_DEFAULT_SONNET_MODEL=m-1"
assert_eq "m-1" "$(env_val ANTHROPIC_DEFAULT_HAIKU_MODEL)" "AC1 claude env ANTHROPIC_DEFAULT_HAIKU_MODEL=m-1"
assert_eq "m-1" "$(env_val TALOS_MODEL)" "AC1 claude env TALOS_MODEL=m-1"
assert_eq "m-1" "$(event_model)" "AC8 the stage_complete event records model m-1"

fresh
set_cfg '{"agents": {"profile": "local", "profiles": {"local": {"runner": "custom", "runner_cmd": "printenv TALOS_MODEL > '"$CUSTOM_OUT"'", "model": "auto", "model_from": "'"$BASE/ok/v1/models"'"}}}}'
stage
assert_eq "0" "$RC" "AC1 the custom stage runs (rc)"
assert_eq "m-1" "$(cat "$CUSTOM_OUT" 2>/dev/null)" "AC1 a custom runner gets TALOS_MODEL=m-1"

# Unset model with model_from: resolved the same way.
fresh
set_cfg '{"agents": {"profile": "local", "capture_usage": false, "profiles": {"local": {"runner": "claude", "model_from": "'"$BASE/ok/v1/models"'"}}}}'
stage
assert_contains "$ARGV" "[--model] [m-1]" "AC1 an unset model resolves through model_from too"

# ── AC2: model_match ────────────────────────────────────────────────────────
fresh
prof_cfg "$BASE/two/v1/models" ', "model_match": "^b"'
stage
assert_eq "0" "$RC" "AC2 the matched stage runs (rc)"
assert_contains "$ARGV" "[--model] [b-2]" "AC2 the first id matching ^b is chosen"
fresh
prof_cfg "$BASE/two/v1/models" ', "model_match": "^z"'
stage
check_rc() { if [ "$RC" -ne 0 ]; then pass "$1"; else fail "$1" "rc=$RC"; fi; }
check_rc "AC2 no match stops the stage (non-zero exit)"
assert_contains "$(cat "$ERR_F")" "reason=model-resolve-failed" "AC2 no match names reason=model-resolve-failed"
assert_contains "$(cat "$ERR_F")" "why=no-match" "AC2 no match names why=no-match"
assert_eq "0" "$(claude_calls)" "AC2 no match: the runner is never invoked"

# ── AC3: unreachable and non-2xx ────────────────────────────────────────────
fresh
prof_cfg "http://127.0.0.1:$CLOSED/v1/models"
stage
check_rc "AC3 an unreachable URL stops the stage (non-zero exit)"
assert_contains "$(cat "$ERR_F")" "reason=model-resolve-failed" "AC3 unreachable names reason=model-resolve-failed"
assert_contains "$(cat "$ERR_F")" "why=unreachable" "AC3 unreachable names why=unreachable"
assert_eq "0" "$(claude_calls)" "AC3 unreachable: the runner is never invoked"
fresh
prof_cfg "$BASE/nf/v1/models"
stage
check_rc "AC3 a 404 stops the stage (non-zero exit)"
assert_contains "$(cat "$ERR_F")" "reason=model-resolve-failed" "AC3 a 404 names reason=model-resolve-failed"
assert_contains "$(cat "$ERR_F")" "why=http-404" "AC3 a 404 names why=http-404"
assert_eq "0" "$(claude_calls)" "AC3 a 404: the runner is never invoked"

# ── AC4: the loopback rule and the user-file allow-list ────────────────────
FAR="http://models.example.test:9000/v1/models"
fresh
set_cfg '{"agents": {"model_from": "'"$FAR"'"}}'
bash "$CONFIG" agents.model > /dev/null 2> "$ERR_F"; RC=$?
assert_eq "4" "$RC" "AC4 a non-loopback model_from fails config load with exit 4"
assert_contains "$(cat "$ERR_F")" "reason=model-from-refused" "AC4 the refusal names reason=model-from-refused"
fresh
set_cfg '{"agents": {"profiles": {"far": {"model": "auto", "model_from": "'"$FAR"'"}}}}'
bash "$CONFIG" agents.model > /dev/null 2> "$ERR_F"; RC=$?
assert_eq "4" "$RC" "AC4 a non-loopback model_from in an inactive profile is refused too"
fresh
set_cfg '{"agents": {"model_from": "'"$FAR"'"}}'
user_cfg '{"agents": {"model_from_allow": ["models.example.test"]}}'
bash "$CONFIG" agents.model_from > "$OUT_F" 2> "$ERR_F"; RC=$?
assert_eq "0" "$RC" "AC4 a host in the user file's allow-list loads"
assert_eq "$FAR" "$(cat "$OUT_F")" "AC4 the allow-listed model_from is kept"
fresh
set_cfg '{"agents": {"model_from": "'"$FAR"'", "model_from_allow": ["models.example.test"]}}'
bash "$CONFIG" agents.model > /dev/null 2> "$ERR_F"; RC=$?
assert_eq "4" "$RC" "AC4 a host allow-listed only in the repo file is still refused"
assert_contains "$(cat "$ERR_F")" "model_from_allow" "AC4 the dropped repo-file allow-list is named"

# ── AC5: no model_from is today's path ──────────────────────────────────────
fresh
set_cfg '{"agents": {"capture_usage": false, "model": "sonnet"}}'
assert_eq "runner=claude runner_cmd= model=sonnet effort=" "$(resolve_line developer)" "AC5 --resolve-roles line unchanged without model_from"
stage
assert_contains "$ARGV" "[--model] [sonnet]" "AC5 claude argv unchanged without model_from"
assert_eq "" "$(env_val ANTHROPIC_MODEL)" "AC5 no ANTHROPIC_MODEL without model_from"
assert_eq "0" "$(wc -l < "$REQ_LOG" | tr -d ' ')" "AC5 no fetch without model_from"
fresh
set_cfg '{"agents": {"capture_usage": false, "model": "auto"}}'
stage
assert_contains "$ARGV" "[--model] [auto]" "AC5 model auto without model_from passes as today"

# ── AC7: --resolve-roles ────────────────────────────────────────────────────
fresh
prof_cfg "$BASE/ok/v1/models"
assert_contains "$(resolve_line developer)" "model=auto(m-1) " "AC7 --resolve-roles prints model=auto(m-1)"
fresh
prof_cfg "http://127.0.0.1:$CLOSED/v1/models"
bash "$AGENT" --resolve-roles developer > "$OUT_F" 2>/dev/null; RC=$?
assert_eq "0" "$RC" "AC7 an unreachable gateway still resolves (rc 0)"
assert_contains "$(tr '\0' '\n' < "$OUT_F" | sed -n 3p)" "model=auto " "AC7 an unreachable gateway prints model=auto"
fresh
prof_cfg "$BASE/ok/v1/models"
bash "$AGENT" --resolve-roles developer qa reviewer > /dev/null 2>&1
assert_eq "1" "$(wc -l < "$REQ_LOG" | tr -d ' ')" "AC7 one fetch per URL for several roles"

# ── A role that borrows another profile's connection (#1214) ───────────────
# model_from and model_match follow the profile the stage model comes from:
# the borrowed one when agents.roles.<role>.profile names it, else the active.
# (a) `local` active with model_from; developer borrows `claude` (no model, no
# model_from): no fetch, no gateway id on the Anthropic connection.
fresh
set_cfg '{"agents": {"profile": "local", "capture_usage": false, "roles": {"developer": {"profile": "claude"}}, "profiles": {
  "local": {"runner": "claude", "model": "auto", "model_from": "'"$BASE/ok/v1/models"'"},
  "claude": {"runner": "claude"}}}}'
stage
assert_eq "0" "$RC" "AC5 a role borrowing a profile without model_from runs (rc)"
assert_not_contains "$ARGV" "[m-1]" "AC5 a role borrowing a profile without model_from never gets the gateway id"
assert_not_contains "$ARGV" "[--model]" "AC5 a role borrowing a profile without model or model_from passes no --model"
assert_eq "" "$(env_val ANTHROPIC_MODEL)" "AC5 a role borrowing a profile without model_from gets no ANTHROPIC_MODEL"
assert_eq "0" "$(wc -l < "$REQ_LOG" | tr -d ' ')" "AC5 a role borrowing a profile without model_from fetches nothing"
assert_eq "runner=claude runner_cmd= model= effort= profile=claude origin=role-profile" "$(resolve_line developer)" "AC5 --resolve-roles: a role borrowing a profile without model_from shows its own model"
assert_contains "$(resolve_line qa)" "model=auto(m-1) " "AC7 --resolve-roles: a role on the active model_from profile still resolves"
# (b) `claude` active without model_from; developer borrows `local` (model auto
# + model_from): the borrowed profile's gateway decides the model.
fresh
set_cfg '{"agents": {"profile": "claude", "capture_usage": false, "roles": {"developer": {"profile": "local"}}, "profiles": {
  "local": {"runner": "claude", "model": "auto", "model_from": "'"$BASE/two/v1/models"'", "model_match": "^b"},
  "claude": {"runner": "claude"}}}}'
stage
assert_eq "0" "$RC" "AC1 a role borrowing a model_from profile runs (rc)"
assert_contains "$ARGV" "[--model] [b-2]" "AC1 a role borrowing a model_from profile gets the borrowed gateway's matching id"
assert_not_contains "$ARGV" "[auto]" "AC1 a role borrowing a model_from profile never gets the literal auto"
assert_eq "b-2" "$(env_val ANTHROPIC_MODEL)" "AC1 a role borrowing a model_from profile gets ANTHROPIC_MODEL=b-2"
assert_contains "$(resolve_line developer)" "model=auto(b-2) " "AC7 --resolve-roles: a role borrowing a model_from profile prints model=auto(b-2)"
assert_eq "runner=claude runner_cmd= model= effort=" "$(resolve_line qa)" "AC5 --resolve-roles: a role on the active profile without model_from is unchanged"
fresh
set_cfg '{"agents": {"profile": "claude", "capture_usage": false, "roles": {"developer": {"profile": "local"}}, "profiles": {
  "local": {"runner": "claude", "model": "auto", "model_from": "'"$BASE/nf/v1/models"'"},
  "claude": {"runner": "claude"}}}}'
stage
check_rc "AC3 a borrowed model_from that answers 404 stops the stage (non-zero exit)"
assert_contains "$(cat "$ERR_F")" "role=developer why=http-404" "AC3 the failure names the role and the borrowed endpoint's HTTP status"
assert_not_contains "$(cat "$ERR_F")" "$BASE/nf/v1/models" "AC3 credential-bearing gateway addresses stay out of errors"
assert_eq "0" "$(claude_calls)" "AC3 a borrowed 404: the runner is never invoked"

# ── AC9: MODEL_FROM_TOKEN ───────────────────────────────────────────────────
TOKV="mft$RANDOM$RANDOM-$RANDOM"
fresh
printf 'MODEL_FROM_TOKEN=%s\n' "$TOKV" > "$TH/.env"; chmod 600 "$TH/.env"
prof_cfg "$BASE/ok/v1/models"
stage
if grep -qxF -- "/ok/v1/models	Bearer $TOKV" "$REQ_LOG"; then
  pass "AC9 the stub receives Authorization: Bearer <token>"
else
  fail "AC9 the stub receives Authorization: Bearer <token>"
fi
if grep -qF -- "$TOKV" "$ERR_F" "$OUT_F" "$RUNNER_LOG"; then
  fail "AC9 the token is in no output"
else
  pass "AC9 the token is in no output"
fi
fresh
prof_cfg "$BASE/ok/v1/models"
stage
assert_eq "/ok/v1/models	-" "$(head -1 "$REQ_LOG")" "AC9 with no token no Authorization header is sent"

# ── AC10: the three keys are known ──────────────────────────────────────────
fresh
set_cfg '{"agents": {"model_from": "'"$BASE/ok/v1/models"'", "model_match": "^m", "profiles": {"local": {"model_from": "'"$BASE/ok/v1/models"'", "model_match": "^m"}}}}'
user_cfg '{"agents": {"model_from_allow": ["models.example.test"]}}'
bash "$CONFIG" agents.model > /dev/null 2> "$ERR_F"; RC=$?
assert_eq "0" "$RC" "AC10 the config with the three keys loads"
assert_not_contains "$(cat "$ERR_F")" "unknown config key" "AC10 no unknown-key warning for model_from, model_match, model_from_allow"

finish
