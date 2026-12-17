#!/usr/bin/env bash
# The served dashboard stays up under an open hidden tab (AC1, AC2), the page
# recovers on its own (AC3), and concurrent starts leave one server (AC4).
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/repo"
COPY="$SANDBOX/scripts-copy"
mkdir -p "$GHOME" "$REPO" || exit 1
git -c init.defaultBranch=main -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}}' > "$REPO/talos.pipeline.json" || exit 1
REPO="$(cd "$REPO" && pwd -P)" || exit 1
export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S \
      TALOS_SETTINGS_NO_OPEN TALOS_STATUSLINE_LINKS TALOS_STATUS_DEBUG
# A slow adopt holds every start between "no live record" and "record written".
cp -R "$TALOS_ROOT/scripts" "$COPY" || exit 1
cat >> "$COPY/talos_settings_projects.py" <<'STUB' || exit 1

_real_adopt = adopt
def adopt(*args):
    import time
    time.sleep(2)
    return _real_adopt(*args)
STUB

pids() { pgrep -f "$SANDBOX.*talos-settings\.py|talos-settings\.py.*--repo $REPO" 2>/dev/null | tr '\n' ' '; }
count() { printf '%s' "$(pids)" | wc -w | tr -d ' '; }
gone() { [ -z "$(pids)" ]; }
stop_all() { local p; for p in $(pids); do kill "$p" 2>/dev/null; done; wait_until 10 gone || :; }
trap '_is_trap_owner && stop_all; _sandbox_cleanup' EXIT
# ui <name>: `talos.sh ui` in the background; the output is in $SANDBOX/<name>.out.
ui() {
  ( cd "$REPO" && exec bash "$COPY/talos.sh" ui --no-open --repo "$REPO" ) \
    > "$SANDBOX/$1.out" 2> "$SANDBOX/$1.err" &
}
url_of() { sed -n 's/^ui=//p' "$SANDBOX/$1.out" | head -1; }
printed() { [ -n "$(url_of "$1")" ]; }
req() { curl -s --max-time 10 --noproxy '*' "$@"; }

# AC4: a start already in flight (a fresh lock) is waited for, not raced.
: > "$GHOME/ui.start.lock"
ui held
sleep 4
assert_eq "no" "$([ -e "$GHOME/ui.json" ] && echo yes || echo no)" "AC4 a hand start does not serve while another start holds the lock"
rm -f "$GHOME/ui.start.lock"
wait_until 20 printed held
assert_eq "1" "$(count)" "AC4 it starts its server once the lock is free"
stop_all
rm -f "$GHOME/ui.json" "$GHOME/ui.bind.json" "$GHOME/ui.start.lock"

# AC4: the status line autostart and a hand start at the same moment.
( cd "$REPO" && printf '' | bash "$COPY/talos-status.sh" --line >/dev/null 2>&1 )
ui hand
wait_until 20 printed hand
sleep 4  # time for a second server to bind, were there one
assert_eq "1" "$(count)" "AC4 concurrent starts leave one server"
PORT="$(sed -n 's/.*"port": *\([0-9]*\).*/\1/p' "$GHOME/ui.json")"
assert_contains "$(url_of hand)" "http://127.0.0.1:${PORT:-none}/" "AC4 the hand start names the server in the one ui.json"
assert_file_absent "$GHOME/ui.start.lock" "AC4 the lock is released once the server is recorded"
stop_all
rm -f "$GHOME/ui.json" "$GHOME/ui.bind.json" "$GHOME/ui.start.lock"

# AC1 + AC2 on a real server with a 2 s idle window.
export TALOS_SETTINGS_IDLE_S=2
ui idle
wait_until 20 printed idle
URL="$(url_of idle)"
BASE="${URL%%/map/*}"; BASE="${BASE%%/project/*}"; BASE="${BASE%%/global*}"; BASE="${BASE%%/\?t=*}"
CODE=""
for _ in 1 2 3 4 5; do
  sleep 1
  CODE="$CODE $(req -o /dev/null -w '%{http_code}' -b "talos_settings=${URL##*\?t=}" "$BASE/alive")"
done
assert_eq " 204 204 204 204 204" "$CODE" "AC1 a server receiving keep-alives does not exit as idle"
wait_until 6 gone
assert_contains "$(cat "$SANDBOX/idle.out")" "settings: closed reason=idle" "AC2 with no request the server still exits as idle"

# AC1 + AC3: the served script under node, on a clock the test moves.
if ! command -v node >/dev/null 2>&1; then
  echo "  skip  AC1, AC3 page script: node is not on PATH"
  finish
  exit
fi
python3 -I -B -c 'import sys
sys.path.insert(0, sys.argv[1])
import talos_ui_live
print(talos_ui_live.LIVE_JS)' "$TALOS_ROOT/scripts" > "$SANDBOX/live.js"
cat > "$SANDBOX/harness.mjs" <<'TALOS_NODE_Qw7rT2mZk9Lp'
import fs from "node:fs";
import vm from "node:vm";

let now = 0, id = 0, up = true, stamp = "1";
const timers = new Map(), listeners = {}, asked = [];
const add = (fn, ms, every) => { timers.set(++id, { fn, at: now + ms, every }); return id; };
async function advance(ms) {
  const end = now + ms;
  for (;;) {
    for (let i = 0; i < 20; i++) await new Promise(setImmediate);
    const next = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
    if (!next) break;
    now = next[1].at;
    if (next[1].every) next[1].at += next[1].every; else timers.delete(next[0]);
    next[1].fn();
  }
  now = end;
}
const node = () => ({ setAttribute() {}, remove() {} });
const document = {
  hidden: false, activeElement: null, body: { dataset: { stamp }, append() {} },
  createElement: node, querySelectorAll: () => [],
  addEventListener: (type, run) => (listeners[type] ||= []).push(run),
};
const show = (hidden) => { document.hidden = hidden; for (const run of listeners.visibilitychange) run(); };
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), {
  document, location: { pathname: "/", reload: () => asked.push({ url: "reload", at: now }) },
  window: { addEventListener() {}, getSelection: () => null }, AbortSignal, encodeURIComponent, Date,
  DOMParser: class { parseFromString() { return document; } },
  setTimeout: (fn, ms) => add(fn, ms), setInterval: (fn, ms) => add(fn, ms, ms), clearTimeout: (k) => timers.delete(k),
  fetch: async (url) => {
    asked.push({ url, at: now });
    if (!up) throw new TypeError("fetch failed");
    return { ok: true, json: async () => ({ stamp }), text: async () => "" };
  },
});
const say = (ok, label) => console.log((ok ? "ok\t" : "FAIL\t") + label);

await advance(5000);
show(true);
const from = now, before = asked.length;
await advance(600000);
const hidden = asked.slice(before);
const times = [from, ...hidden.map((a) => a.at), now];
say(times.every((at, i) => i === 0 || at - times[i - 1] <= 60000) && hidden.length <= 11
  && hidden.every((a) => a.url === "/alive"), "AC1 a hidden tab sends only a keep-alive, at least once every 60 s");

show(false);
up = false;
await advance(10000);
const lost = asked.length;
await advance(60000);
const tries = asked.length - lost;
say(tries >= 2 && tries <= 12, "AC3 a lost server is retried at a slow interval (" + tries + " in 60 s)");
up = true;
stamp = "2";
const back = asked.length;
await advance(15000);
const after = asked.slice(back).map((a) => a.url);
say(after.includes("/") && !after.includes("reload"), "AC3 it resumes updating when the server answers, without a reload");
TALOS_NODE_Qw7rT2mZk9Lp
OUT="$(node "$SANDBOX/harness.mjs" "$SANDBOX/live.js" 2>&1)"
assert_eq "3" "$(grep -c "$(printf '^\\(ok\\|FAIL\\)\t')" <<<"$OUT")" "AC1/AC3 the page script ran"
while IFS=$'\t' read -r verdict label; do
  case "$verdict" in ok) pass "$label" ;; FAIL) fail "$label" "see above" ;; esac
done <<<"$OUT"

finish
