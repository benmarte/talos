#!/usr/bin/env bash
# test-attach-design.sh -- `pipeline-vcs.sh attach-design <issue> <file>...` and
# `renders-mermaid` (#1659): the designer's comp and diagram images are committed
# to the talos-evidence branch at issue-<n>/design/<name> and shown in ONE
# `talos:design` comment on the issue. Offline: the az, glab, gh and curl stubs.
#   AC1 github: both files are committed, one comment with the marker, the PNG
#       inline and the HTML as a link
#   AC2 a second attach-design edits that comment; its files replace the earlier ones (#1661)
#   AC3 a symlink or a missing file exits 1 before any provider call; file exits 2
#   AC6 renders-mermaid: 0 on github, github-api, gitlab; 1 on azure and file
#   AC7 azure: one work-item comment with the marker and the PNG as an image
#   AC8 design-write: stdin to .talos/design/<name>; `../` or a symlink exits 1
#   AC10 attach-design takes files from .talos/design and .talos/design-shots only
#   AC5 the render page configures Mermaid before it loads and reports only a drawn SVG
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
export TALOS_RETRY_SLEEP_SCALE=0
git config user.email "test@talos.invalid"
git config user.name "talos-test"

MARK='<!-- talos:design -->'
# The designer's two folders (#1659): design-write fills DD, the browser server's
# --output-dir is EV; attach-design takes files from those two only.
DD="$SANDBOX/.talos/design"
EV="$SANDBOX/.talos/design-shots"
OUT="$SANDBOX/elsewhere"
mkdir -p "$DD" "$EV" "$OUT" || exit 1
printf '\211PNG\r\n\032\n\000\001outside' > "$OUT/x.png"
printf '\211PNG\r\n\032\n\000\001binary-a' > "$EV/a.png"
printf '\211PNG\r\n\032\n\000\001binary-b' > "$EV/b.png"
printf '\211PNG\r\n\032\n\000\001flow-1' > "$EV/flow-1.png"
printf '<!doctype html><title>mock</title>' > "$DD/mock.html"
ln -s a.png "$EV/link.png"
export STUB_GH_FIXTURES=1

count_log() { local _n; _n="$(grep -cE -- "$2" "$1" || true)"; printf '%s' "${_n:-0}"; }
store_bodies() {  # the comment store's bodies, one JSON string per line
  python3 -I -c '
import json, sys
for c in json.load(open(sys.argv[1])):
    print(json.dumps(c["body"]))' "$1"
}
put_check() {  # <log> <file>...: every PUT carried its file at issue-7/design/<name> on the evidence branch
  python3 -I - "$@" <<'TALOS_PY_ad1659Kq7w'
import base64, hashlib, json, sys
log, files = sys.argv[1], sys.argv[2:]
puts = []
for line in open(log):
    f = line.rstrip("\n").split("\t")
    if len(f) >= 4 and f[3] == "PUT":
        puts.append((f[0], json.loads(f[1])))
ok = len(puts) == len(files)
for (url, body), path in zip(puts, files):
    data = open(path, "rb").read()
    name = hashlib.sha256(data).hexdigest() + "-" + path.rsplit("/", 1)[1]
    ok = ok and url.endswith("/contents/issue-7/design/" + name)
    ok = ok and body.get("branch") == "talos-evidence"
    ok = ok and base64.b64decode(body["content"]) == data
print("yes" if ok else "no")
TALOS_PY_ad1659Kq7w
}

# ── AC1 + AC2 (github, both transports) ──────────────────────────────────────
RAW='https://github.com/acme/widget/blob/talos-evidence/issue-7/design'
proposal_name() {
  python3 -I -c 'import hashlib, pathlib, sys; p = pathlib.Path(sys.argv[1]); print(hashlib.sha256(p.read_bytes()).hexdigest() + "-" + p.name)' "$1"
}
a="$(proposal_name "$EV/a.png")"
b="$(proposal_name "$EV/b.png")"
mock="$(proposal_name "$DD/mock.html")"
flow="$(proposal_name "$EV/flow-1.png")"
for LEG in gh curl; do
  github_leg "$LEG"
  EVD="$SANDBOX/evid-$LEG"; STORE="$SANDBOX/store-$LEG.json"
  mkdir -p "$EVD" || exit 1
  export STUB_EVIDENCE_DIR="$EVD" STUB_COMMENT_STORE="$STORE" STUB_CURRENT_USER=owner
  printf '[]' > "$STORE"; : > "$CURL_LOG"; : > "$GH_LOG"

  out="$(bash "$VCS" attach-design 7 "$EV/a.png" "$DD/mock.html" 2>"$SANDBOX/err")"; rc=$?
  assert_eq "0" "$rc" "AC1 [$LEG] attach-design exits 0"
  [ "$rc" -eq 0 ] && : || cat "$SANDBOX/err" >&2
  assert_eq "yes" "$(put_check "$CURL_LOG" "$EV/a.png" "$DD/mock.html")" "AC1 [$LEG] both files are committed to talos-evidence at issue-7/design/<name>"
  body="$(store_bodies "$STORE")"
  assert_eq "1" "$(printf '%s\n' "$body" | grep -c .)" "AC1 [$LEG] exactly one design comment is posted"
  assert_contains "$body" 'Design for #7' "AC1 [$LEG] the heading names the issue"
  assert_contains "$body" "![$a]($RAW/$a?raw=true)" "AC1 [$LEG] the PNG is inline"
  assert_contains "$body" "[$mock]($RAW/$mock?raw=true)" "AC1 [$LEG] the HTML mock is a link"
  assert_not_contains "$body" "![$mock]" "AC1 [$LEG] the HTML mock is not an inline image"
  assert_contains "$body" "$MARK\"" "AC1 [$LEG] the comment ends with the talos:design marker"

  : > "$CURL_LOG"
  out="$(bash "$VCS" attach-design 7 "$EV/b.png" 2>"$SANDBOX/err")"; rc=$?
  assert_eq "0" "$rc" "AC2 [$LEG] a second attach-design exits 0"
  body="$(store_bodies "$STORE")"
  assert_eq "1" "$(printf '%s\n' "$body" | grep -c .)" "AC2 [$LEG] still exactly one design comment"
  assert_eq "1" "$(awk -F'\t' '$4=="PATCH"' "$CURL_LOG" | wc -l | tr -d ' ')" "AC2 [$LEG] the existing comment is PATCHed"
  assert_eq "0" "$(awk -F'\t' '$4=="POST" && $1 ~ /\/comments$/' "$CURL_LOG" | wc -l | tr -d ' ')" "AC2 [$LEG] no second comment is POSTed"
  assert_contains "$body" "![$b]($RAW/$b?raw=true)" "AC2 [$LEG] the new PNG is listed"
  assert_not_contains "$body" "a.png?raw" "AC2 [$LEG] the call replaced the earlier PNG (#1661)"
  assert_not_contains "$body" "mock.html?raw" "AC2 [$LEG] the call replaced the earlier mock"
done

# ── gitlab: one commit, one note on the ISSUE, edited by the next round ──────
git remote set-url origin git@gitlab.com:acme/widget.git
printf '%s\n' '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}}' > talos.pipeline.json
export STUB_CURRENT_USER="bot" STUB_GITLAB_POST_AUTHOR="bot"
STUB_GITLAB_STATE_DIR="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-gl-1659.XXXXXX")" || exit 1
export STUB_GITLAB_STATE_DIR
GL_NOTES="projects/acme%2Fwidget/issues/7/notes"
: > "$GH_LOG"
out="$(bash "$VCS" attach-design 7 "$EV/a.png" "$DD/mock.html" 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC1 gitlab attach-design exits 0"
assert_eq "https://gitlab.com/acme/widget/-/issues/7" "$(printf '%s\n' "$out" | head -n 1)" "AC1 gitlab: the first stdout line links the issue the note is on"
assert_eq "1" "$(count_log "$GH_LOG" '^GLAB api --method POST projects/acme%2Fwidget/repository/commits')" "AC1 gitlab: both files are one commit"
assert_contains "$(grep '^GLAB BODY: ' "$GH_LOG" | head -n 1)" 'Design for #7' "AC1 gitlab: the note has the design heading"
assert_eq "1" "$(count_log "$GH_LOG" "^GLAB api --method POST $GL_NOTES")" "AC1 gitlab: exactly one note is posted on the issue"
: > "$GH_LOG"
bash "$VCS" attach-design 7 "$EV/b.png" >/dev/null 2>"$SANDBOX/err"; rc=$?
assert_eq "0" "$rc" "AC2 gitlab: a second attach-design exits 0"
assert_eq "0" "$(count_log "$GH_LOG" "^GLAB api --method POST $GL_NOTES")" "AC2 gitlab: no second note is posted"
assert_eq "1" "$(count_log "$GH_LOG" "^GLAB api --method PUT $GL_NOTES/")" "AC2 gitlab: the design note is edited"
edited="$(grep '^GLAB BODY: ' "$GH_LOG" | tail -n 1)"
assert_contains "$edited" "$b" "AC2 gitlab: the edited note links the new picture"
assert_not_contains "$edited" "a.png" "AC2 gitlab: the edited note holds this call's files only"

# ── AC3: refused before any provider call ────────────────────────────────────
no_calls() {  # <label> <args...>: exit 1, and not one request or CLI call
  local _l="$1"; shift
  : > "$GH_LOG"; : > "$CURL_LOG"
  out="$(bash "$VCS" attach-design "$@" 2>&1)"; rc=$?
  assert_eq "1" "$rc" "${NC_AC:-AC3} $_l: exit 1"
  assert_eq "0" "$(wc -c < "$GH_LOG" | tr -d ' ')" "${NC_AC:-AC3} $_l: no gh/glab/az call"
  assert_eq "0" "$(wc -c < "$CURL_LOG" | tr -d ' ')" "${NC_AC:-AC3} $_l: no curl call"
}
github_leg gh
no_calls "a symlink" 7 "$EV/link.png"
no_calls "a symlink beside a good file" 7 "$EV/a.png" "$EV/link.png"
no_calls "a missing file" 7 "$EV/nope.png"
no_calls "a non-numeric issue" x7 "$EV/a.png"

# ── AC10: only the designer's two folders ────────────────────────────────────
out="$(bash "$VCS" attach-design 7 "$OUT/x.png" 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC10 attach-design refuses a file outside .talos/design and .talos/design-shots"
assert_contains "$out" ".talos/design-shots" "AC10 the refusal names the two folders"
NC_AC=AC10
no_calls "a file outside the designer's folders" 7 "$OUT/x.png"
no_calls "a good file beside one outside" 7 "$EV/a.png" "$OUT/x.png"
mkdir -p "$DD/sub" && cp "$EV/a.png" "$DD/sub/n.png"
no_calls "a file in a subfolder of .talos/design" 7 "$DD/sub/n.png"
rm -rf "${DD:?}/sub"
mkdir -p "$SANDBOX/real" && cp "$EV/a.png" "$SANDBOX/real/s.png"
mv "$DD" "$SANDBOX/design-moved" && ln -s "$SANDBOX/real" "$DD"
no_calls "a .talos/design that is a symlink" 7 "$DD/s.png"
rm "$DD" && mv "$SANDBOX/design-moved" "$DD"
NC_AC=AC3

printf '%s\n' '{"vcs": {"provider": "file"}}' > talos.pipeline.json
out="$(bash "$VCS" attach-design 7 "$EV/a.png" 2>&1)"; rc=$?
assert_eq "2" "$rc" "AC3 the file provider exits 2"
assert_contains "$out" "not implemented for provider 'file'" "AC3 the file provider says not implemented"

# ── AC6: renders-mermaid ─────────────────────────────────────────────────────
: > "$GH_LOG"; : > "$CURL_LOG"
for P in github github-api gitlab azure file; do
  printf '{"vcs": {"provider": "%s", "repo": "acme/widget"}}\n' "$P" > talos.pipeline.json
  bash "$VCS" renders-mermaid >/dev/null 2>&1; rc=$?
  case "$P" in azure|file) want=1 ;; *) want=0 ;; esac
  assert_eq "$want" "$rc" "AC6 renders-mermaid on $P exits $want"
done
assert_eq "0" "$(cat "$GH_LOG" "$CURL_LOG" | wc -c | tr -d ' ')" "AC6 renders-mermaid makes no provider call"

# ── AC7: azure ───────────────────────────────────────────────────────────────
cat > talos.pipeline.json <<'EOF'
{"vcs": {"provider": "azure", "repo": "widget", "azure": {"org_url": "https://dev.azure.com/acme", "project": "proj"}}}
EOF
export STUB_CURRENT_USER="bot@acme.com" STUB_AZURE_POST_AUTHOR="bot@acme.com"
export CURL_ARGV_LOG="$SANDBOX/curl.argv.log" STUB_AZURE_GIT_LOG="$SANDBOX/az-git.log"
STUB_AZURE_STATE_DIR="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-az-1659.XXXXXX")" || exit 1
STUB_AZURE_GIT_DIR="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-azg-1659.XXXXXX")" || exit 1
export STUB_AZURE_STATE_DIR STUB_AZURE_GIT_DIR
: > "$GH_LOG"; : > "$CURL_LOG"; : > "$CURL_ARGV_LOG"; : > "$STUB_AZURE_GIT_LOG"
out="$(bash "$VCS" attach-design 7 "$EV/flow-1.png" 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC7 azure attach-design exits 0"
assert_eq "https://dev.azure.com/acme/proj/_workitems/edit/7" "$(printf '%s\n' "$out" | head -n 1)" "AC7 azure: the first stdout line links the work item the comment is on"
[ "$rc" -eq 0 ] || cat "$SANDBOX/err" >&2
assert_eq "1" "$(count_log "$STUB_AZURE_GIT_LOG" '^PUSH')" "AC7 the file is one push to the evidence branch"
assert_contains "$(cat "$STUB_AZURE_GIT_LOG")" "/issue-7/design/$flow" "AC7 the push uses the content-addressed flow image"
assert_eq "1" "$(count_log "$GH_LOG" '^AZ ARGS: \[rest\] \[--method\] \[post\].*workItems/7/comments')" "AC7 exactly one work-item comment is posted"
C="$(grep '^AZ BODY: ' "$GH_LOG" | head -n 1)"
assert_contains "$C" 'talos:design' "AC7 the comment carries the talos:design marker"
assert_contains "$C" '<img' "AC7 flow-1.png is shown as an image"
assert_contains "$C" "$flow" "AC7 the image is the versioned flow-1.png"

# A second round replaces the picture in that work-item comment.
: > "$GH_LOG"
out="$(bash "$VCS" attach-design 7 "$EV/a.png" 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC7 azure: a second attach-design exits 0"
assert_eq "0" "$(count_log "$GH_LOG" '^AZ ARGS: \[rest\] \[--method\] \[post\].*workItems/7/comments')" "AC7 azure: a second attach-design posts no second comment"
assert_eq "1" "$(count_log "$GH_LOG" '^AZ ARGS: \[rest\] \[--method\] \[patch\].*workItems/7/comments/900')" "AC7 azure: a second attach-design edits the design comment"
C="$(cat "$STUB_AZURE_STATE_DIR/wi_posts")"
assert_eq "1" "$(printf '%s\n' "$C" | grep -c .)" "AC7 azure: the work item still has one design comment"
assert_contains "$C" "$a" "AC7 azure: the edited comment lists the new picture"
assert_not_contains "$C" 'flow-1.png' "AC7 azure: the edited comment holds this call's files only"

# ── AC8: design-write ────────────────────────────────────────────────────────
cd "$SANDBOX" || exit 1
out="$(printf '<p>x</p>' | bash "$VCS" design-write 7 new.html 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC8 design-write exits 0"
assert_eq ".talos/design/new.html" "$out" "AC8 design-write prints the path"
assert_eq "<p>x</p>" "$(cat "$DD/new.html" 2>/dev/null)" "AC8 design-write wrote stdin to .talos/design/<name>"
out="$(printf 'x' | bash "$VCS" design-write 7 'my mock.html' 2>&1)"
assert_eq ".talos/design/my-mock.html" "$out" "AC8 design-write sanitises the name"
for bad in '../up.html' 'a/../../up.html' '/abs.html' 'sub/x.html'; do
  out="$(printf 'x' | bash "$VCS" design-write 7 "$bad" 2>&1)"; rc=$?
  assert_eq "1" "$rc" "AC8 design-write refuses the name '$bad'"
done
assert_file_absent "$SANDBOX/.talos/up.html" "AC8 '../up.html' wrote nothing above .talos/design"
assert_file_absent "$DD/sub" "AC8 a name with a path separator made no folder"
ln -s "$SANDBOX/victim.txt" "$DD/link.html"
out="$(printf 'x' | bash "$VCS" design-write 7 link.html 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC8 design-write refuses a name that is a symlink"
assert_file_absent "$SANDBOX/victim.txt" "AC8 the symlink's target was not written"
out="$(printf 'x' | bash "$VCS" design-write x7 new.html 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC8 design-write refuses a non-numeric issue"
rm -f "$DD/link.html"
out="$(printf 'x' | bash "$VCS" --dry-run design-write 7 dry.html 2>&1)"; rc=$?
assert_eq "0" "$rc" "AC8 design-write --dry-run exits 0"
assert_file_absent "$DD/dry.html" "AC8 design-write --dry-run writes nothing"

# ── design-serve is the designer's only way to serve .talos/design ─────
# The permission rule is the verb, so the verb fixes the host and the folder and takes one
# port; a repeated --directory or --bind cannot reach it (http.server keeps the last).
SRV="$SANDBOX/srv"; mkdir -p "$SRV/bin" || exit 1
cat > "$SRV/bin/python3" <<'TALOS_PY_serve1659Kx9'
#!/usr/bin/env bash
# Only intercept the server; config resolution needs the caller's policy environment.
if [ "${1:-}" = -m ] && [ "${2:-}" = http.server ]; then
  echo "python3 $*" > "$SERVE_LOG"
else
  PATH="$REAL_PATH" exec python3 "$@"
fi
TALOS_PY_serve1659Kx9
chmod +x "$SRV/bin/python3"
export SERVE_LOG="$SRV/argv" REAL_PATH="$PATH"
out="$(PATH="$SRV/bin:$PATH" bash "$VCS" design-serve 8765 2>&1)"; rc=$?
assert_eq "0" "$rc" "design-serve 8765 exits 0"
assert_eq "python3 -m http.server 8765 --bind 127.0.0.1 --directory .talos/design" "$(cat "$SERVE_LOG" 2>/dev/null)" "design-serve serves .talos/design on loopback, the port in front"
for bad in "" "80" "99999" "87a5" "--directory"; do
  rm -f "$SERVE_LOG"
  out="$(PATH="$SRV/bin:$PATH" bash "$VCS" design-serve $bad 2>&1)"; rc=$?
  assert_eq "1" "$rc" "design-serve refuses the port '$bad'"
  assert_file_absent "$SERVE_LOG" "design-serve '$bad' started no server"
done
rm -f "$SERVE_LOG"
out="$(PATH="$SRV/bin:$PATH" bash "$VCS" design-serve 8765 --directory / --bind 0.0.0.0 2>&1)"; rc=$?
assert_eq "1" "$rc" "design-serve refuses extra words"
assert_file_absent "$SERVE_LOG" "design-serve extra words started no server"
out="$(PATH="$SRV/bin:$PATH" bash "$VCS" --dry-run design-serve 8765 2>&1)"; rc=$?
assert_eq "0" "$rc" "design-serve --dry-run exits 0"
assert_file_absent "$SERVE_LOG" "design-serve --dry-run started no server"

# ── AC5: design-kit puts the render page and the pinned Mermaid in .talos/design ──
KIT="$SANDBOX/kit"; mkdir -p "$KIT/bin" || exit 1
cat > "$KIT/bin/npm" <<'TALOS_NPM_kit1659Zq3'
#!/usr/bin/env bash
[ "${STUB_NPM_FAIL:-}" = 1 ] && { echo "npm ERR! offline" >&2; exit 1; }
[ "$1 $2 $3 $4" = "install --no-save --ignore-scripts --prefix" ] && [ "$6" = "mermaid@11.4.1" ] || exit 9
mkdir -p "$5/node_modules/mermaid/dist" && echo "/* mermaid */" > "$5/node_modules/mermaid/dist/mermaid.min.js"
TALOS_NPM_kit1659Zq3
chmod +x "$KIT/bin/npm"
cd "$KIT" || exit 1
out="$(PATH="$KIT/bin:$PATH" bash "$VCS" design-kit 2>"$SANDBOX/err")"; rc=$?
assert_eq "0" "$rc" "AC5 design-kit exits 0"
assert_eq ".talos/design" "$out" "AC5 design-kit prints the directory"
assert_eq "$(cat "$TALOS_ROOT/templates/mermaid/render.html")" "$(cat .talos/design/render.html)" "AC5 design-kit copies this install's render page"
assert_file_exists .talos/design/mermaid.min.js "AC5 design-kit puts the pinned Mermaid beside the page"
PAGE="$(cat "$TALOS_ROOT/templates/mermaid/render.html")"
# Mermaid draws every .mermaid node on `load` unless startOnLoad is off by then, so the
# configuration comes before the fetch, and `yes` needs an <svg> in #diagram.
assert_eq "yes" "$(python3 -I -c '
import sys
s = sys.stdin.read()
i, f = s.find("startOnLoad: false"), s.find("fetch(")
print("yes" if 0 <= i < f else "no")' <<< "$PAGE")" "AC5 the page turns startOnLoad off before it fetches the diagram source"
assert_contains "$PAGE" "querySelector('svg')" "AC5 the page checks for a drawn SVG"
assert_contains "$PAGE" "? 'yes' : 'no'" "AC5 a page that drew nothing reports no"
rm -rf .talos
out="$(STUB_NPM_FAIL=1 PATH="$KIT/bin:$PATH" bash "$VCS" design-kit 2>&1)"; rc=$?
assert_eq "1" "$rc" "AC5 design-kit exits 1 when npm cannot install Mermaid"
assert_contains "$out" "design-kit: npm could not install" "AC5 design-kit says why"
rm -rf .talos
out="$(PATH="$KIT/bin:$PATH" bash "$VCS" --dry-run design-kit 2>&1)"; rc=$?
assert_eq "0" "$rc" "AC5 design-kit --dry-run exits 0"
assert_file_absent .talos "AC5 design-kit --dry-run writes nothing"

finish
