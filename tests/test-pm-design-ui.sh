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
github_leg gh ',"base_branch":"dev","issues":{"assignee":"none"},"roles":{"pm":true,"designer":true},"design":{"approval":"pm"},"comments":{"enabled":false}'
mkdir -p "$STUB_EVIDENCE_DIR" .talos/design .talos/design-shots .talos/qa-shots
# A feature-branch kit must not be able to rewrite its own design standard.
git config user.name talos-test
git config user.email test@talos.invalid
mkdir -p packages/ui/src
manifest() {
  printf '{"$schema":"https://ui.shadcn.com/schema.json","style":"%s","iconLibrary":"lucide"}\n' "$1" > packages/ui/components.json
  printf '{"name":"%s"}\n' "$2" > packages/ui/package.json
}
manifest radix-nova @acme/ui
# The remote default has shadcn but not the component shipped on the configured base.
git add packages/ui && git commit -qm 'Initialize UI package' &&
  git push -q "$SANDBOX_ORIGIN_REPO" HEAD:refs/heads/main && git fetch -q origin main &&
  git remote set-head origin main || exit 1
printf '%s\n' 'export function Button() { return <button />; }' > packages/ui/src/button.tsx
printf '%s\n' '<svg xmlns="http://www.w3.org/2000/svg"/>' > packages/ui/src/button.svg
git add packages/ui && git commit -qm 'Add shared UI kit' &&
  git push -q "$SANDBOX_ORIGIN_REPO" HEAD:refs/heads/dev && git fetch -q origin dev &&
  git checkout -qb feature/search || exit 1
manifest radix-decoy @decoy/ui
printf '%s\n' 'export function Local() { return <button />; }' > packages/ui/src/local.tsx
git add packages/ui && git commit -qm 'Change kit on feature branch only' || exit 1

prompt() {
  local out file
  out="$(bash "$RUN" prompt "$1" --issue 9 "${@:2}")" || return 1
  file="$(sed -n 's/^prompt_file=//p' <<<"$out")"
  cat "$file" || return 1
  rm -f "${file:?}"
}
assert_kit() {
  local role="$1" text="$2" item
  for item in packages/ui/components.json @acme/ui radix-nova; do
    assert_contains "$text" "$item" "$role sees $item from the base"
  done
  assert_not_contains "$text" 'radix-decoy' "$role ignores the feature branch style"
  assert_not_contains "$text" '@decoy/ui' "$role ignores the feature branch package"
}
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
components='Components: `packages/ui/src/button.tsx` — Button (outline), Dialog'
post_ui() {
  printf '## Design\nkind: ui\nShow the empty state on desktop and mobile.\n%s\n' "$1" |
    bash "$VCS" post-design 9 --body-file - >/dev/null
}
publish() { post_ui "$components" || exit 1; }
attach .talos/design-shots/*.png
before="$(cat "$STUB_COMMENT_STORE")"
for ref in '' 'Components: `packages/ui/src/missing.tsx` — Missing' \
  'Components: `packages/ui/src/local.tsx` — Local' \
  'Components: `packages/ui/src/button.svg` — Button' "$components"$'\n'"$components"; do
  if post_ui "$ref" 2>"$ERR"; then
    fail 'Invalid component reference accepted' "${ref:-missing Components line}"
  fi
  assert_eq "$before" "$(cat "$STUB_COMMENT_STORE")" "Rejected proposal creates no version: $ref"
done
# A legacy proposal can be returned for changes, but cannot be rubber-stamped.
rev="$(prompt pm --shape design-review | sed -n 's/^Revision: //p')"
decide() { bash "$RUN" done pm --shape design-review --issue 9 --summary-file - <<<"$1 $rev: inspect the shared Button"; }
decide APPROVED >"$SANDBOX/approval" 2>"$ERR"
assert_eq '1:stop reason=verdict-invalid' "$?:$(cat "$SANDBOX/approval")" 'PM cannot approve missing UI sources'
decide CHANGES >/dev/null 2>"$ERR" || exit 1
assert_eq 'action=dispatch stage=designer issue=9' "$(route)" 'Missing reference can go back to the designer'
assert_kit Designer "$(prompt designer)"
publish
reset_leases
cat > "$STUB_DIR/hook.pm.1" <<'HOOK'
[ "$TALOS_RESULT_READONLY:$TALOS_SHAPE" = '1:design-review' ] || exit 1
rev=$(sed -n 's/^Revision: //p' "$d/agent.stdin")
printf 'APPROVED %s: the empty state is visible at both widths\n' "$rev"
HOOK
rn --issue 9 --max-iterations 1
assert_eq_ctx pm "$(awk '/^agent / {print $2}' "$STUB_DIR/journal")" 'The PM reviewer runs on a designer-ready issue' "$OUT $(cat "$ERR")"
review_prompt="$(cat "$STUB_DIR/agent.stdin")"
assert_kit 'PM reviewer' "$review_prompt"
assert_contains "$review_prompt" "$components" 'The PM reviews the proposed component choices'
assert_contains "$review_prompt" 'Verified local copy: .talos/design-shots/390.png' 'The PM can inspect the matching local mobile mock'
assert_contains "$(cat "$STUB_COMMENT_STORE")" 'PM design review: APPROVED' 'The driver publishes the PM decision without an owner label'
assert_eq 'action=dispatch stage=developer issue=9' "$(route)" 'Explicit agreement releases development'
developer_prompt="$(prompt developer)"
assert_contains "$developer_prompt" "$components" 'The developer receives the approved component choices'
for text in "$review_prompt" "$developer_prompt"; do
  assert_eq 1 "$(grep -oE 'https?://[^ )]+-390\.png' <<<"$text" | wc -l | tr -d ' ')" 'One immutable mobile link per prompt'
  assert_contains "$text" 'Verified local copy: .talos/design-shots/390.png' 'Local evidence remains available beside the link'
done
cp .talos/design-shots/*.png .talos/qa-shots/
bash "$VCS" attach-design 9 --built --pr 11 .talos/qa-shots/*.png >/dev/null || exit 1
assert_contains "$(cat "$STUB_COMMENT_STORE")" '| Width | Proposed | Built |' 'The comparison stays on the issue'
assert_eq 'action=dispatch stage=developer issue=9' "$(route)" 'Built screenshots do not invalidate PM approval'
shots 2
attach .talos/design-shots/*.png
assert_eq 'action=wait reason=blocked' "$(route)" 'An upload alone cannot substitute a proposal'
publish
publish
history="$(python3 -I - "$STUB_COMMENT_STORE" "$components" <<'PY'
import json, re, sys
links = {}
for c in json.load(open(sys.argv[1])):
    if c['body'].startswith('**PM spec:**') and 'Design v' in c['body']:
        version = re.search(r'^Design v(\d+)$', c['body'], re.M)[1]
        link = re.search(r'!\[390.png\]\(([^)]+)\)', c['body'])[1]
        design = c['body'].split('## Design', 1)[1].split('![', 1)[0]
        refs = [line for line in design.splitlines() if line.startswith('Components:')]
        print(version, 'new' if link not in links else 'reused',
              'referenced' if refs == [sys.argv[2]] else 'invalid reference')
        links[link] = version
PY
)"
assert_eq $'1 new referenced\n2 new referenced' "$history" 'Both revisions retain the component line before distinct screenshots with the same display name'
assert_eq 'action=dispatch stage=pm shape=design-review issue=9' "$(route)" 'Changed pixels at the same paths require fresh review'
# A worker can retry a prompt directly, without going through next again.
out="$(bash "$RUN" prompt developer --issue 9 2>"$ERR")"; rc=$?
assert_eq '1:stop reason=render-failed' "$rc:$out" 'A resumed developer cannot start on a changed proposal'
finish
