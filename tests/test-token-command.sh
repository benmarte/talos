#!/usr/bin/env bash
# tests/test-token-command.sh -- vcs.token_command: short-lived tokens from a
# command, cached, handed to pipeline-vcs.sh calls and stage sessions. A stub
# command prints a fake token; a gh shim records what it saw. Offline.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
unset GH_TOKEN GITHUB_TOKEN GH_CONFIG_DIR TALOS_NOW
INST="$SANDBOX/inst"; mkdir -p "$INST" "$SANDBOX/bin"
cp -R "$TALOS_ROOT/scripts" "$INST/scripts"; cp -R "$TALOS_ROOT/agents" "$INST/agents"
printf '#!/usr/bin/env bash\nexit 2\n' > "$INST/scripts/pipeline-worktree.sh"
TOK="fake-tok-Zq81Lr"; T0=1900000000; OUT="$SANDBOX/run"; mkdir -p "$OUT"
CACHE="$HOME/.cache/talos/token"
cat > "$SANDBOX/bin/gh" <<'GHSHIM'
#!/usr/bin/env bash
printf 'gh=%s github=%s cfgdir=%s\n' "${GH_TOKEN-unset}" "${GITHUB_TOKEN-unset}" "${GH_CONFIG_DIR-unset}" >> "$SANDBOX/gh.env"
[ "$1" = auth ] && exit 0
printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n\r\n{"login":"agent-bot"}'
GHSHIM
cat > "$SANDBOX/mint.sh" <<'MINT'
echo x >> "$SANDBOX/mint.count"
[ -n "${MINT_FAIL:-}" ] && exit 1
[ -n "${MINT_EMPTY:-}" ] && exit 0
printf '%s\n' "fake-tok-Zq81Lr"
[ -z "${MINT_EXP:-}" ] || printf '%s\n' "$((TALOS_NOW + MINT_EXP))"
MINT
chmod +x "$SANDBOX/bin/gh"; export PATH="$SANDBOX/bin:$PATH" SANDBOX
cat > "$SANDBOX/runner.sh" <<'RUNNER'
cat >/dev/null
{ printf 'gh=%s github=%s count=%s\n' "${GH_TOKEN-unset}" "${GITHUB_TOKEN-unset}" "${GIT_CONFIG_COUNT-unset}"
  if [ -d "${GH_CONFIG_DIR:-/nonexistent}" ] && [ -z "$(ls -A "$GH_CONFIG_DIR")" ]; then echo cfgdir=empty; else echo cfgdir=none; fi
  echo "helper=$(git config --get-all credential.https://github.com.helper | tail -n 1)"
  printf 'protocol=https\nhost=github.com\n\n' | GIT_TERMINAL_PROMPT=0 git credential fill 2>/dev/null | grep '^password=' | sed 's/^/cred-/'
} > "$SANDBOX/stage.env"
RUNNER
cfg() { printf '{"vcs":{"provider":"github","repo":"acme/widget"%s},"agents":{"runner":"custom","runner_cmd":"bash %s/runner.sh"}}\n' "$1" "$SANDBOX" > talos.pipeline.json; }
WITH=",\"token_command\":\"bash $SANDBOX/mint.sh\""
# vcs <now> [VAR=val ...] -- one current-user call; rc in RC.
vcs() { local _n="$1"; shift; env TALOS_NOW="$_n" "$@" bash "$INST/scripts/pipeline-vcs.sh" current-user >>"$OUT/vcs.out" 2>"$OUT/vcs.err"; RC=$?; }
count() { [ -f "$SANDBOX/mint.count" ] && wc -l < "$SANDBOX/mint.count" | tr -d ' ' || echo 0; }
fresh() { rm -rf "${CACHE:?}"; rm -f "$SANDBOX/mint.count" "$SANDBOX/gh.env"; }
stage() { rm -f "$SANDBOX/stage.env"; env TALOS_NOW="$T0" bash "$INST/scripts/pipeline-agent.sh" validator "task" >>"$OUT/stage.out" 2>>"$OUT/stage.err"; }

cfg "$WITH"; fresh
vcs "$T0"; vcs "$((T0 + 60))"
assert_eq "gh=$TOK github=$TOK" "$(tail -n 1 "$SANDBOX/gh.env" | cut -d' ' -f1-2)" "AC1 the gh call sees GH_TOKEN and GITHUB_TOKEN equal to the command token"
assert_eq "1" "$(count)" "AC1 a second call within the cache window does not run the command again"
R2="$SANDBOX/repo2"; git -c init.defaultBranch=main init -q "$R2"; cp talos.pipeline.json "$R2/"; (cd "$R2" && vcs "$((T0 + 60))")
assert_eq "2 2" "$(count) $(ls "$CACHE"/*.token | wc -l | tr -d ' ')" "AC1 two repos with the same command get different cache files and tokens"

fresh; vcs "$T0" MINT_EXP=200; vcs "$((T0 + 1))" MINT_EXP=200
assert_eq "2" "$(count)" "AC2 a cached token expiring in under 5 minutes makes the next call run the command again"
fresh; vcs "$T0"; vcs "$((T0 + 2999))"; _c="$(count)"; vcs "$((T0 + 3001))"
assert_eq "1 2" "$_c $(count)" "AC2 with no expiry line only a cache older than 50 minutes runs the command again"

for _mode in MINT_FAIL MINT_EMPTY; do
  fresh; vcs "$T0" "$_mode=1"
  assert_eq "1 0" "$RC $(grep -c . "$SANDBOX/gh.env" 2>/dev/null || echo 0)" "AC3 $_mode exits 1 and never reaches gh"
  assert_contains "$(cat "$OUT/vcs.err")" "reason=token-command-failed" "AC3 $_mode names reason=token-command-failed"
done

fresh; stage
assert_eq "gh=$TOK github=$TOK cfgdir=empty cred-password=$TOK" "$(sed -n '1p;2p;4p' "$SANDBOX/stage.env" | cut -d' ' -f1-2 | tr '\n' ' ' | sed 's/ $//')" \
  "AC4 a stage session gets the token variables and an empty GH_CONFIG_DIR and git gets the token from the helper"
Q="$SANDBOX/it's"; mkdir -p "$Q"; printf 'printf "username=u\\npassword=quoted-ok\\n"\n' > "$Q/talos.sh"
assert_eq "password=quoted-ok" "$( (cfg() { :; }; export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0='!printf "username=u\npassword=operator\n"; :'
  . "$INST/scripts/pipeline-token.sh"; _talos_token_stage_env "$Q"
  printf 'protocol=https\nhost=github.com\n\n' | GIT_TERMINAL_PROMPT=0 git credential fill 2>/dev/null | grep '^password=') )" \
  "AC4 a scripts path holding a quote gets the git-credential helper and the inherited helper is cleared"
_g() { printf 'protocol=https\nhost=%s\n\n' "$1" | env TALOS_NOW="$T0" bash "$INST/scripts/talos.sh" git-credential get 2>>"$OUT/cred.err"; }
assert_eq "username=x-access-token password=$TOK|" "$(_g github.com | tr '\n' ' ' | sed 's/ $//')|$(_g example.com)" \
  "AC4 git-credential get answers the token for github.com and nothing for another host"

cfg ""; fresh; vcs "$T0" GH_TOKEN=operator-tok; stage
assert_eq "gh=operator-tok github=unset cfgdir=unset" "$(tail -n 1 "$SANDBOX/gh.env")" "AC5 unset key leaves the pipeline-vcs.sh environment as it was"
assert_eq "gh=unset github=unset count=unset cfgdir=none helper=" "$(sed -n '1,3p' "$SANDBOX/stage.env" | tr '\n' ' ' | sed 's/ $//')" "AC5 unset key adds nothing to a stage session and sets no credential helper"

cfg "$WITH"; fresh; vcs "$T0"; stage
assert_eq "-rw-------" "$(ls -l "$CACHE"/*.token | cut -c1-10)" "AC6 the cache file is mode 0600"
assert_not_contains "$(cat "$OUT"/* "$(git rev-parse --git-common-dir)/talos/events.jsonl" 2>/dev/null)" "$TOK" "AC6 the token appears in no stdout or stderr or events line"
finish
