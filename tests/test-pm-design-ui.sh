#!/usr/bin/env bash
# Drive an actual PM dispatch against the stateful issue and evidence stores.
set -u
. "$(dirname "$0")/helpers.sh"
TALOS_RUN_PART=0 TALOS_RUN_EMBED=1 . "$(dirname "$0")/talos-run-sections.sh"
reset_stubs
cp "$TALOS_ROOT/scripts/pipeline-vcs.sh" "$GS/"
VCS="$GS/pipeline-vcs.sh"
export STUB_CURRENT_USER=owner STUB_GH_FIXTURES=1 TALOS_RETRY_SLEEP_SCALE=0
export STUB_ISSUE_LABELS_JSON='[{"name":"pipeline:dev"}]' STUB_ISSUE_TITLE='Search' STUB_ISSUE_BODY='Search the catalog'
export STUB_EVIDENCE_DIR="$SANDBOX/evidence" STUB_COMMENT_STORE="$SANDBOX/comments.json"
github_leg gh ',"issues":{"assignee":"none"},"roles":{"pm":true,"designer":true},"design":{"approval":"pm"},"comments":{"enabled":false}'
mkdir -p "$STUB_EVIDENCE_DIR" .talos/design .talos/design-shots .talos/qa-shots
printf '%s' '[{"id":1,"user":{"login":"owner"},"body":"**PM spec:** Search\n\n- [ ] AC1 (prose) Show the empty state\n\n## Design\nkind: ui\nShow the empty state on desktop and mobile."}]' > "$STUB_COMMENT_STORE"
printf '<!doctype html><title>No results</title>' > .talos/design/mock.html
# All calls use the same filenames. Different content must never silently
# replace a previously approved proposal, even when QA updates its own column.
shots() {
  python3 -I - "$1" <<'PY'
import struct, sys, zlib
from pathlib import Path
def chunk(tag, data):
    return struct.pack('>I', len(data)) + tag + data + struct.pack('>I', zlib.crc32(tag + data))
for width in (1280, 390):
    data = bytes([int(sys.argv[1])] * width)
    Path('.talos/design-shots/%d.png' % width).write_bytes(b'\x89PNG\r\n\x1a\n' +
        chunk(b'IHDR', struct.pack('>IIBBBBB', width, 1, 8, 0, 0, 0, 0)) +
        chunk(b'IDAT', zlib.compress(b'\0' + data)) + chunk(b'IEND', b''))
PY
}
attach() { bash "$VCS" attach-design 9 .talos/design/mock.html "$@" > /dev/null || exit 1; }
route() { reset_leases; bash "$RUN" next --issue 9; }
shots 1
attach .talos/design-shots/1280.png
assert_eq 'action=wait reason=blocked' "$(route)" 'An incomplete proposal cannot be approved from a description alone'
publish() { bash "$VCS" post-design 9 --body-file - <<<'## Design
kind: ui
Show the empty state on desktop and mobile.' >/dev/null || exit 1; }
attach .talos/design-shots/*.png
publish
reset_leases
cat > "$STUB_DIR/hook.pm.1" <<'HOOK'
[ "$TALOS_RESULT_READONLY:$TALOS_SHAPE" = '1:design-review' ] || exit 1
rev=$(sed -n 's/^Revision: //p' "$d/agent.stdin")
printf 'APPROVED %s: the empty state is visible at both widths\n' "$rev"
HOOK
rn --issue 9 --max-iterations 1
assert_eq_ctx pm "$(awk '/^agent / {print $2}' "$STUB_DIR/journal")" 'The PM reviewer runs on a designer-ready issue' "$OUT $(cat "$ERR")"
assert_contains "$(cat "$STUB_DIR/agent.stdin")" 'Verified local copy: .talos/design-shots/390.png' 'The PM can inspect the matching local mobile mock'
assert_contains "$(cat "$STUB_COMMENT_STORE")" 'PM design review: APPROVED' 'The driver publishes the PM decision without an owner label'
assert_eq 'action=dispatch stage=developer issue=9' "$(route)" 'Explicit agreement releases development'
cp .talos/design-shots/*.png .talos/qa-shots/
bash "$VCS" attach-design 9 --built --pr 11 .talos/qa-shots/*.png >/dev/null || exit 1
assert_contains "$(cat "$STUB_COMMENT_STORE")" '| Width | Proposed | Built |' 'The comparison stays on the issue'
assert_eq 'action=dispatch stage=developer issue=9' "$(route)" 'Built screenshots do not invalidate PM approval'
shots 2
attach .talos/design-shots/*.png
assert_eq 'action=wait reason=blocked' "$(route)" 'An upload alone cannot substitute a proposal'
publish
publish
history="$(python3 -I - "$STUB_COMMENT_STORE" <<'PY'
import json, re, sys
links = {}
for c in json.load(open(sys.argv[1])):
    if c['body'].startswith('**PM spec:**') and 'Design v' in c['body']:
        version = re.search(r'^Design v(\d+)$', c['body'], re.M)[1]
        link = re.search(r'!\[390.png\]\(([^)]+)\)', c['body'])[1]
        print(version, 'new' if link not in links else 'reused')
        links[link] = version
PY
)"
assert_eq $'1 new\n2 new' "$history" 'both issue comments retain distinct screenshots with the same display name'
assert_eq 'action=dispatch stage=pm shape=design-review issue=9' "$(route)" 'Changed pixels at the same paths require fresh review'
# A worker can retry a prompt directly, without going through next again.
out="$(bash "$RUN" prompt developer --issue 9 2>"$ERR")"; rc=$?
assert_eq '1:stop reason=render-failed' "$rc:$out" 'A resumed developer cannot start on a changed proposal'
finish
