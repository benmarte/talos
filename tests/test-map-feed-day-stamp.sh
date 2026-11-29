#!/usr/bin/env bash
# test-map-feed-day-stamp.sh -- an Activity entry from an earlier UTC day reads
# `YYYY-MM-DD HH:MM UTC`, the page's one dated format (#1120). A same-day entry
# keeps `HH:MM`. The clock is pinned with TALOS_NOW and every fixture stamp is
# fixed against it, so no time of day the test runs at changes the result.
#   AC1 clock 2 min after a UTC midnight, an event 11 min earlier: date and UTC
#   AC2 clock at midday, an event 30 min earlier: HH:MM and no date
#   AC3 the page just after midnight has no dated stamp without ` UTC`
# AC4 (the changelog line) is prose.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

TALOS="$TALOS_ROOT/scripts/talos.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$PIPELINE_CONFIG"
MAP="$HOME/.talos/maps/acme-widget.html"
STATE="$SANDBOX/.git/talos"
mkdir -p "$STATE" "$HOME/.cache/talos/meta" "$SANDBOX/bin"
# A gh, curl, glab and az that fail: rendering makes no call.
printf '#!/bin/sh\nexit 1\n' > "$SANDBOX/bin/gh"; chmod +x "$SANDBOX/bin/gh"
for c in curl glab az; do cp "$SANDBOX/bin/gh" "$SANDBOX/bin/$c"; done

# fixture <run started> <event ts>: one run and one QA verdict for issue 21.
fixture() {
  python3 -I -c '
import json, sys
state, started, ts = sys.argv[1:]
with open(state + "/events.jsonl", "w") as f:
    f.write(json.dumps({"event": "qa", "role": "qa", "issue": 21, "pr": None, "verdict": "PASS", "ts": ts}) + "\n")
with open(state + "/state.json", "w") as f:
    json.dump({"ts": ts, "collect_ts": ts, "run": {"active": True, "started": started}, "collect": {}}, f)' "$STATE" "$@"
}
render() {  # <ISO UTC the clock is pinned to>: the map page
  local now
  now="$(python3 -I -c '
import datetime, sys
print(int(datetime.datetime.strptime(sys.argv[1], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc).timestamp()))' "$1")"
  rm -f "$MAP"
  TALOS_NOW="$now" PATH="$SANDBOX/bin:$PATH" bash "$TALOS" map >/dev/null 2>"$SANDBOX/err" || return 1
  cat "$MAP"
}
# feed_times: the Activity entries' times, one per line
feed_times() { grep -o '<li><time>[^<]*</time>' <<< "$1" | sed -e 's/<li><time>//' -e 's#</time>##'; }

# 11 minutes before 2026-06-15T00:02:00Z, on the day before it.
fixture 2026-06-14T23:00:00Z 2026-06-14T23:51:00Z
PAGE="$(render 2026-06-15T00:02:00Z)"
assert_eq "2026-06-14 23:51 UTC" "$(feed_times "$PAGE")" "AC1 an event from the day before reads its date, time and UTC" "$(cat "$SANDBOX/err")"

STAMPS="$(grep -oE '[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}( UTC)?' <<< "$PAGE")"
assert_contains "$STAMPS" '2026-06-14 23:' "AC3 the page holds a dated stamp from the day before, so the scan has something to read"
assert_eq "" "$(grep -v ' UTC$' <<< "$STAMPS")" "AC3 no dated stamp on the page lacks the UTC suffix"

fixture 2026-06-15T11:00:00Z 2026-06-15T11:30:00Z
PAGE="$(render 2026-06-15T12:00:00Z)"
assert_eq "11:30" "$(feed_times "$PAGE")" "AC2 a same-day event reads HH:MM with no date" "$(cat "$SANDBOX/err")"

finish
