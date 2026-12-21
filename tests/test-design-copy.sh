#!/usr/bin/env bash
# test-design-copy.sh -- `pipeline-vcs.sh design-copy <issue> <repo path>` (#1659): the
# designer's mock gets the app's styles by copy, because `design-serve` serves only
# .talos/design and a link to a repo path cannot load. Offline, no provider call.
#   AC11 a repo stylesheet lands in .talos/design under the same path, byte for byte, the
#        path is printed, and a mock linking it gets it from design-serve with HTTP 200
#   AC12 .env, a symlinked stylesheet, ../outside.css, .git/config and web/app.js exit 1
#        and write nothing
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
DD=".talos/design"

mkdir -p web/fonts .git || exit 1
printf 'body { color: #123; }\n' > web/styles.css
printf '\000font-bytes\377' > web/fonts/app.woff2
printf 'SECRET=1\n' > .env
printf 'alert(1)\n' > web/app.js
printf '[core]\n' > .git/config
ln -s styles.css web/linked.css
ln -s web linkdir

# ── AC11 ─────────────────────────────────────────────────────────────────────
out="$(bash "$VCS" design-copy 7 web/styles.css 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC11 design-copy exits 0"
assert_eq "$DD/web/styles.css" "$out" "AC11 design-copy prints the copied path"
assert_eq "$(cat web/styles.css)" "$(cat "$DD/web/styles.css" 2>/dev/null)" "AC11 design-copy copies the same bytes"
out="$(bash "$VCS" design-copy 7 web/fonts/app.woff2 2>&1)"; rc=$?
assert_eq "0" "$rc" "AC11 design-copy takes a font in a nested folder"
assert_eq "yes" "$(cmp -s web/fonts/app.woff2 "$DD/web/fonts/app.woff2" && echo yes)" "AC11 a font is copied byte for byte"

printf '<link rel="stylesheet" href="web/styles.css">' | bash "$VCS" design-write 7 mock.html >/dev/null
PORT="$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')"
bash "$VCS" design-serve "$PORT" >/dev/null 2>&1 &
SERVE_PID=$!
trap 'kill "$SERVE_PID" 2>/dev/null' EXIT
status_of() {  # <path>: the HTTP status design-serve answers for it
  python3 -I -c '
import sys, urllib.error, urllib.request
try:
    print(urllib.request.urlopen("http://127.0.0.1:" + sys.argv[1] + sys.argv[2], timeout=2).status)
except urllib.error.HTTPError as e:
    print(e.code)
except OSError:
    print("down")' "$PORT" "$1"
}
wait_until 10 test "$(status_of /mock.html)" = 200
assert_eq "200" "$(status_of /web/styles.css)" "AC11 a mock linking web/styles.css gets it from design-serve with 200"
assert_eq "404" "$(status_of /web/app.js)" "AC11 a file design-copy never copied is not served"
kill "$SERVE_PID" 2>/dev/null; wait "$SERVE_PID" 2>/dev/null

# ── AC12 ─────────────────────────────────────────────────────────────────────
rm -rf "$DD"
for bad in .env web/linked.css ../outside.css .git/config web/app.js linkdir/styles.css /etc/hosts.css web/missing.css; do
  out="$(bash "$VCS" design-copy 7 "$bad" 2>&1)"; rc=$?
  assert_eq "1" "$rc" "AC12 design-copy refuses '$bad'"
  assert_file_absent "$DD" "AC12 design-copy '$bad' wrote nothing"
done
out="$(bash "$VCS" design-copy x7 web/styles.css 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC12 design-copy refuses a non-numeric issue"
out="$(bash "$VCS" design-copy 7 web/styles.css web/fonts/app.woff2 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC12 design-copy refuses a second path"

# a symlinked .talos/design is not written through
mkdir -p elsewhere .talos && ln -s ../elsewhere "$DD"
out="$(bash "$VCS" design-copy 7 web/styles.css 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC12 design-copy refuses a symlinked .talos/design"
assert_file_absent elsewhere/web "AC12 design-copy wrote nothing through the symlink"
rm -f "$DD"

out="$(bash "$VCS" --dry-run design-copy 7 web/styles.css 2>&1)"; rc=$?
assert_eq "0" "$rc" "AC12 design-copy --dry-run exits 0"
assert_file_absent "$DD" "AC12 design-copy --dry-run writes nothing"

finish
