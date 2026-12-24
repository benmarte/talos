#!/usr/bin/env bash
# Tests for #1425: a checkout git refuses (ownership) is a partial read, not "no
# checkout"; talos.sh ui needs talos_ui_answers.py; the Fleet keeps its 60 s limit.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
AGENT_SH="$TALOS_ROOT/scripts/pipeline-agent.sh"
export TALOS_HOME="$SANDBOX/home"
mkdir -p "$TALOS_HOME" "$SANDBOX/repo" "$SANDBOX/bin" "$SANDBOX/empty" || exit 1
git -C "$SANDBOX/repo" init -q || exit 1
echo '{"projects": {"acme/widget": {"agents": {"model": "m"}}}}' > "$TALOS_HOME/talos.pipeline.json"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG

# A git that refuses every checkout for its ownership, as git 2.35+ does.
cat > "$SANDBOX/bin/git" <<'FAKE'
#!/bin/sh
echo "fatal: detected dubious ownership in repository at '$PWD'" >&2
exit 128
FAKE
chmod +x "$SANDBOX/bin/git"

refused_show="$(cd "$SANDBOX/repo" && PATH="$SANDBOX/bin:$PATH" bash "$CFG_SH" --show 2>&1 >/dev/null)"
assert_contains "$refused_show" "reason=partial-read" "AC1 a refused checkout marks the --show answer partial-read"
outside_show="$(cd "$SANDBOX/empty" && GIT_CEILING_DIRECTORIES="$SANDBOX" bash "$CFG_SH" --show 2>&1 >/dev/null)"
assert_not_contains "$outside_show" "reason=partial-read" "AC1 outside any repository the --show answer is kept"

(cd "$SANDBOX/repo" && PATH="$SANDBOX/bin:$PATH" bash "$AGENT_SH" --down-rows >/dev/null 2>&1); rc=$?
assert_eq "3" "$rc" "AC1 --down-rows on a refused checkout does not read as nothing down"
(cd "$SANDBOX/empty" && GIT_CEILING_DIRECTORIES="$SANDBOX" bash "$AGENT_SH" --down-rows >/dev/null 2>&1); rc=$?
assert_eq "0" "$rc" "AC1 --down-rows outside a repository is nothing down"

COPY="$SANDBOX/scripts-copy"
cp -R "$TALOS_ROOT/scripts" "$COPY" || exit 1
rm -f "$COPY/talos_ui_answers.py"
out="$(bash "$COPY/talos.sh" ui 2>/dev/null)"
assert_eq "stop reason=scripts-missing" "$out" "AC3 talos.sh ui without talos_ui_answers.py is scripts-missing"

cp "$TALOS_ROOT/scripts/talos_ui_answers.py" "$COPY/talos_ui_answers.py" || exit 1
for mod in talos_ui.py talos_ui_live.py talos_mission_control.py talos_judge.py talos_fleet.py talos_runs.py; do
  rm -f "$COPY/$mod"
  out="$(bash "$COPY/talos.sh" settings --no-open 2>&1)"
  assert_eq "stop reason=scripts-missing" "$out" "AC1 talos.sh settings without $mod is scripts-missing"
  cp "$TALOS_ROOT/scripts/$mod" "$COPY/$mod" || exit 1
done

rm -f "$COPY/talos_events.py"
out="$(bash "$COPY/talos.sh" settings --no-open 2>&1)"
assert_eq "stop reason=scripts-missing" "$out" "AC2 talos.sh settings without talos_events.py is scripts-missing"

finish
