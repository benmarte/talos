#!/usr/bin/env bash
# test-release-macos.sh -- scripts/release-macos.sh signs and notarizes the
# native darwin/arm64 and darwin/amd64 binaries fail-closed, offline.
# Every Apple tool (security, codesign, xcrun notarytool, ditto), uname and go
# are stubs on PATH: no keychain, certificate, network or Apple account is used.
#   AC1 no Developer ID identity: stop reason=identity-missing, nothing built, signed or submitted, no --out
#   AC2 an Apple Development identity by name: identity-not-developer-id; two same-name identities: identity-ambiguous
#   AC3 preflight refusals: not macOS, no notarytool, unset/invalid profile, unset identity, bad version, existing --out, dirty or untracked tree
#   AC4 credential options do not exist: --apple-id / --password exit 2
#   AC5 --check with a valid identity prints check=ok and builds nothing
#   AC6 happy path: both arches built thin, signed with the SHA-1 + hardened runtime + timestamp, verified, notarized with the
#       keychain profile only, ticket CDHash matched, SHA256SUMS + manifest written, --out appears only at the end
#   AC7 signature checks fail closed: no runtime flag, no timestamp, wrong authority, no Developer ID CA, verify failure -> signature-unverified, nothing submitted
#   AC8 notarization fails closed: Invalid -> notarization-rejected, log issues -> rejected, ticket without the CDHash -> unverified
#   AC9 a build for the wrong architecture -> arch-mismatch
#   AC10 the build stamps --version and the commit (-ldflags -X, reproducible flags); a binary without the stamp ->
#        version-unstamped; on a Mac whose own architecture is built, a binary that does not print
#        `Talos <version> (<commit12>)` -> version-mismatch; nothing signed either way
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
SCRIPT="$TALOS_ROOT/scripts/release-macos.sh"
STUBS="$SANDBOX/stubs"
STATE="$SANDBOX/state"
SHA_DEV="0123456789ABCDEF0123456789ABCDEF01234567"
SHA_APPLE="89ABCDEF0123456789ABCDEF0123456789ABCDEF"
DEV_NAME="Developer ID Application: Example Maintainer (ABCDE12345)"
mkdir -p "$STUBS" "$STATE"

# --- stubs -------------------------------------------------------------------
cat > "$STUBS/uname" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = -m ]; then cat "$RM_STATE/machine" 2>/dev/null || echo stub-machine; exit 0; fi
cat "$RM_STATE/uname" 2>/dev/null || echo Darwin
EOF
cat > "$STUBS/security" <<'EOF'
#!/usr/bin/env bash
echo "security $*" >> "$RM_STATE/calls"
cat "$RM_STATE/identities"
EOF
cat > "$STUBS/go" <<'EOF'
#!/usr/bin/env bash
echo "go $* GOOS=${GOOS:-} GOARCH=${GOARCH:-} CGO_ENABLED=${CGO_ENABLED:-}" >> "$RM_STATE/calls"
if [ "$1" = env ]; then echo go1.27.5; exit 0; fi
out="" ld=""; while [ "$#" -gt 0 ]; do [ "$1" = -o ] && out="$2"; [ "$1" = -ldflags ] && ld="$2"; shift; done
arch="$GOARCH"; [ -f "$RM_STATE/wrong-arch" ] && arch=amd64
[ -f "$RM_STATE/no-stamp" ] && ld=""
python3 -I -c '
import struct, sys
cpu = {"arm64": 0x0100000C, "amd64": 0x01000007}[sys.argv[2]]
# The linker writes each -X value into the binary as string data.
stamps = b"".join(v.split("=", 1)[1].encode() + b"\0" for v in sys.argv[3].split() if "=" in v)
open(sys.argv[1], "wb").write(struct.pack("<II", 0xfeedfacf, cpu) + sys.argv[2].encode() * 64 + stamps)
' "$out" "$arch" "$ld"
EOF
cat > "$STUBS/codesign" <<'EOF'
#!/usr/bin/env bash
echo "codesign $*" >> "$RM_STATE/calls"
bin=""; for a in "$@"; do bin="$a"; done
case "$1" in
  --force) touch "$bin.signed"; exit 0 ;;
  --verify) [ -f "$bin.signed" ] && [ ! -f "$RM_STATE/verify-fail" ]; exit $? ;;
  --display)
    flags="0x10000(runtime)"; [ -f "$RM_STATE/no-runtime" ] && flags="0x0(none)"
    auth="Developer ID Application: Example Maintainer (ABCDE12345)"
    [ -f "$RM_STATE/wrong-authority" ] && auth="Apple Development: Example Maintainer (ABCDE12345)"
    {
      echo "Executable=$bin"
      echo "Identifier=dev.talos.talos"
      echo "CodeDirectory v=20500 size=1000 flags=$flags hashes=20+7 location=embedded"
      echo "CDHash=$(shasum -a 1 "$bin" | cut -c1-40)"
      echo "Authority=$auth"
      [ -f "$RM_STATE/no-chain" ] || echo "Authority=Developer ID Certification Authority"
      echo "Authority=Apple Root CA"
      [ -f "$RM_STATE/no-timestamp" ] && echo "Signed Time=Dec 28, 2026" || echo "Timestamp=Dec 28, 2026 at 10:00:00"
      echo "TeamIdentifier=ABCDE12345"
      echo "Runtime Version=15.0.0"
    } >&2
    exit 0 ;;
esac
exit 1
EOF
cat > "$STUBS/ditto" <<'EOF'
#!/usr/bin/env bash
echo "ditto $*" >> "$RM_STATE/calls"
python3 -I -c '
import os, sys, zipfile
src, dst = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(dst, "w") as z:
    for root, _, files in os.walk(src):
        for f in files:
            if not f.endswith(".signed"):
                z.write(os.path.join(root, f))
' "$4" "$5"
EOF
cat > "$STUBS/xcrun" <<'EOF'
#!/usr/bin/env bash
echo "xcrun $*" >> "$RM_STATE/calls"
if [ "$1" = --find ]; then [ -f "$RM_STATE/no-notarytool" ] && exit 1; echo /stub/notarytool; exit 0; fi
[ "$1" = notarytool ] || exit 1
case "$2" in
  submit)
    zip="$3"; case "$zip" in *arm64*) id=11111111-1111-4111-8111-111111111111 ;; *) id=22222222-2222-4222-8222-222222222222 ;; esac
    python3 -I -c '
import hashlib, sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
name = [n for n in z.namelist() if n.endswith("/talos")][0]
print(hashlib.sha1(z.read(name)).hexdigest())
' "$zip" > "$RM_STATE/ticket-$id"
    status="$(cat "$RM_STATE/notary-status" 2>/dev/null || echo Accepted)"
    echo "Conducting pre-submission checks..." >&2
    printf '{"id":"%s","status":"%s","message":"Processing complete"}\n' "$id" "$status"
    exit 0 ;;
  log)
    id="$3"; out="$6"; ch="$(cat "$RM_STATE/ticket-$id")"
    [ -f "$RM_STATE/ticket-wrong" ] && ch=ffffffffffffffffffffffffffffffffffffffff
    issues=null; [ -f "$RM_STATE/log-issues" ] && issues='[{"severity":"error","message":"The binary is not signed."}]'
    printf '{"jobId":"%s","status":"Accepted","issues":%s,"ticketContents":[{"path":"x/talos","cdhash":"%s","arch":"arm64"}]}\n' "$id" "$issues" "$ch" > "$out"
    exit 0 ;;
esac
exit 1
EOF
chmod 755 "$STUBS"/*

# --- a clean source checkout ---------------------------------------------------
SRC="$SANDBOX/src"
mkdir -p "$SRC/cmd/talos"
printf 'module example.test/talos\n\ngo 1.22\n' > "$SRC/go.mod"
printf 'package main\n\nfunc main() {}\n' > "$SRC/cmd/talos/main.go"
git -C "$SRC" init -q && git -C "$SRC" add -A \
  && git -C "$SRC" -c user.name=t -c user.email=t@example.invalid commit -q -m init || exit 1

identities_dev() {
  printf '  1) %s "%s"\n  2) %s "Apple Development: Example Maintainer (ABCDE12345)"\n     2 valid identities found\n' \
    "$SHA_DEV" "$DEV_NAME" "$SHA_APPLE" > "$STATE/identities"
}
reset_state() { rm -f "${STATE:?}"/*; identities_dev; }
leftover() { for d in "$SANDBOX"/.release-macos.*; do [ -e "$d" ] && printf '%s\n' "$d"; done; return 0; }

run() {  # args -> sets OUTPUT and RC
  OUTPUT="$(env -i PATH="$STUBS:/usr/bin:/bin:/usr/sbin:/sbin:$(dirname "$(command -v git)"):$(dirname "$(command -v python3)")" \
    HOME="$SANDBOX" RM_STATE="$STATE" bash "$SCRIPT" "$@" 2>&1)"
  RC=$?
}
full() { run --version v1.2.3 --identity "$DEV_NAME" --profile talos-notary --src "$SRC" "$@"; }
calls() { cat "$STATE/calls" 2>/dev/null; }

# AC1 -------------------------------------------------------------------------
reset_state
printf '     0 valid identities found\n' > "$STATE/identities"
full --out "$SANDBOX/out1"
assert_exit_code 1 "$RC" "AC1 missing identity exits 1"
assert_contains "$OUTPUT" "stop reason=identity-missing developer_id_identities=0" "AC1 names the missing identity"
assert_file_absent "$SANDBOX/out1" "AC1 no --out"
assert_not_contains "$(calls)" "go build" "AC1 nothing built"
assert_not_contains "$(calls)" "codesign --force" "AC1 nothing signed"
assert_not_contains "$(calls)" "notarytool submit" "AC1 nothing submitted"
assert_eq "" "$(leftover)" "AC1 no work dir left"

# AC2 -------------------------------------------------------------------------
reset_state
full --identity "Apple Development: Example Maintainer (ABCDE12345)" --out "$SANDBOX/out2"
assert_contains "$OUTPUT" "stop reason=identity-not-developer-id" "AC2 Apple Development refused"
full --identity "$SHA_APPLE" --out "$SANDBOX/out2"
assert_contains "$OUTPUT" "stop reason=identity-not-developer-id" "AC2 Apple Development SHA-1 refused"
printf '  1) %s "%s"\n  2) %s "%s"\n' "$SHA_DEV" "$DEV_NAME" "$SHA_APPLE" "$DEV_NAME" > "$STATE/identities"
full --out "$SANDBOX/out2"
assert_contains "$OUTPUT" "stop reason=identity-ambiguous matches=2" "AC2 duplicate names refused"
assert_not_contains "$(calls)" "codesign --force" "AC2 nothing signed"
assert_file_absent "$SANDBOX/out2" "AC2 no --out"

# AC3 -------------------------------------------------------------------------
reset_state; echo Linux > "$STATE/uname"
full --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=not-macos" "AC3 not macOS"
reset_state; touch "$STATE/no-notarytool"
full --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=tool-missing tool=notarytool" "AC3 no notarytool"
reset_state
run --version v1.2.3 --identity "$DEV_NAME" --src "$SRC" --out "$SANDBOX/out3"
assert_contains "$OUTPUT" "stop reason=profile-unset" "AC3 profile unset"
full --profile 'bad profile;x' --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=profile-invalid" "AC3 profile invalid"
run --version v1.2.3 --profile p --src "$SRC" --out "$SANDBOX/out3"
assert_contains "$OUTPUT" "stop reason=identity-unset" "AC3 identity unset"
full --version 1.2 --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=version-invalid" "AC3 bad version"
mkdir "$SANDBOX/exists"
full --out "$SANDBOX/exists"; assert_contains "$OUTPUT" "stop reason=out-exists" "AC3 existing --out"
echo "// edit" >> "$SRC/cmd/talos/main.go"
full --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=dirty-tree" "AC3 dirty tree"
git -C "$SRC" checkout -q -- cmd/talos/main.go
printf 'package main\n' > "$SRC/cmd/talos/extra.go"
full --out "$SANDBOX/out3"; assert_contains "$OUTPUT" "stop reason=dirty-tree" "AC3 untracked Go file refused"
rm -f "$SRC/cmd/talos/extra.go"
assert_not_contains "$(calls)" "codesign --force" "AC3 nothing signed by any refusal"
assert_file_absent "$SANDBOX/out3" "AC3 no --out"

# AC4 -------------------------------------------------------------------------
full --apple-id someone@example.invalid --out "$SANDBOX/out4"
assert_exit_code 2 "$RC" "AC4 --apple-id is not an option"
full --password x --out "$SANDBOX/out4"
assert_exit_code 2 "$RC" "AC4 --password is not an option"

# AC5 -------------------------------------------------------------------------
reset_state
run --check --identity "$DEV_NAME" --profile talos-notary
assert_exit_code 0 "$RC" "AC5 check exits 0"
assert_contains "$OUTPUT" "check=ok identity=$SHA_DEV team=ABCDE12345 profile=talos-notary" "AC5 check names SHA-1 and team"
assert_not_contains "$(calls)" "go " "AC5 check builds nothing"

# AC6 -------------------------------------------------------------------------
reset_state
OUT="$SANDBOX/rel"
full --out "$OUT"
assert_exit_code 0 "$RC" "AC6 release exits 0 ($OUTPUT)"
assert_contains "$OUTPUT" "release-macos: done version=v1.2.3 team=ABCDE12345" "AC6 done line"
for arch in arm64 amd64; do
  assert_contains "$(calls)" "GOOS=darwin GOARCH=$arch CGO_ENABLED=0" "AC6 $arch built natively with CGO off"
  assert_contains "$(calls)" "codesign --force --sign $SHA_DEV --options runtime --timestamp --identifier dev.talos.talos $SANDBOX/.release-macos." "AC6 signed with SHA-1, hardened runtime, timestamp"
  assert_file_exists "$OUT/talos-v1.2.3-darwin-$arch.zip" "AC6 $arch zip"
  assert_file_exists "$OUT/notary-log-$arch.json" "AC6 $arch notary log kept"
  assert_contains "$(cat "$OUT/SHA256SUMS")" "talos-v1.2.3-darwin-$arch.zip" "AC6 $arch zip checksum"
  assert_contains "$(cat "$OUT/SHA256SUMS")" "talos-v1.2.3-darwin-$arch/talos" "AC6 $arch binary checksum"
done
assert_contains "$(calls)" "-trimpath -buildvcs=false -ldflags -X github.com/benmarte/talos/internal/buildinfo.release=v1.2.3 -X github.com/benmarte/talos/internal/buildinfo.revision=$(git -C "$SRC" rev-parse HEAD) -X github.com/benmarte/talos/internal/buildinfo.modified=false -o" "AC6 reproducible build flags with the release and commit stamped"
assert_contains "$(calls)" "notarytool submit $SANDBOX/.release-macos." "AC6 submitted"
assert_contains "$(calls)" "--keychain-profile talos-notary --wait --timeout 1h --output-format json" "AC6 keychain profile only"
assert_not_contains "$(calls)" "--apple-id" "AC6 no Apple ID passed"
assert_not_contains "$(calls)" "--password" "AC6 no password passed"
assert_eq 2 "$(calls | grep -c 'notarytool submit')" "AC6 one submission per arch"
MAN="$(python3 -I -c '
import json, sys
m = json.load(open(sys.argv[1]))
print(m["team"], m["hardened_runtime"], m["timestamp"], m["stapled"], m["commit"] == sys.argv[2],
      [a["arch"] for a in m["artifacts"]], all(len(a["cdhash"]) == 40 and a["notary_id"] for a in m["artifacts"]))
' "$OUT/release-manifest.json" "$(git -C "$SRC" rev-parse HEAD)")"
assert_eq "ABCDE12345 True True False True ['arm64', 'amd64'] True" "$MAN" "AC6 manifest"
assert_eq "" "$(leftover)" "AC6 work dir renamed away"
(cd "$OUT" && shasum -a 256 -c SHA256SUMS >/dev/null 2>&1); assert_exit_code 0 $? "AC6 SHA256SUMS verifies"

# AC7 -------------------------------------------------------------------------
for case in no-runtime:runtime no-timestamp:timestamp wrong-authority:authority no-chain:chain verify-fail:verify; do
  flag="${case%%:*}" check="${case#*:}"
  reset_state; touch "$STATE/$flag"
  full --out "$SANDBOX/out7"
  assert_exit_code 1 "$RC" "AC7 $flag exits 1"
  assert_contains "$OUTPUT" "stop reason=signature-unverified arch=arm64 check=$check" "AC7 $flag named"
  assert_not_contains "$(calls)" "notarytool submit" "AC7 $flag nothing submitted"
  assert_file_absent "$SANDBOX/out7" "AC7 $flag no --out"
done

# AC8 -------------------------------------------------------------------------
reset_state; echo Invalid > "$STATE/notary-status"
full --out "$SANDBOX/out8"
assert_contains "$OUTPUT" "stop reason=notarization-rejected arch=arm64 status=Invalid id=11111111-1111-4111-8111-111111111111" "AC8 Invalid rejected"
assert_file_absent "$SANDBOX/out8" "AC8 Invalid leaves no --out"
reset_state; touch "$STATE/log-issues"
full --out "$SANDBOX/out8"
assert_contains "$OUTPUT" "stop reason=notarization-rejected arch=arm64 id=11111111-1111-4111-8111-111111111111 check=issues" "AC8 log issues rejected"
reset_state; touch "$STATE/ticket-wrong"
full --out "$SANDBOX/out8"
assert_contains "$OUTPUT" "stop reason=notarization-unverified arch=arm64 id=11111111-1111-4111-8111-111111111111 check=ticket" "AC8 ticket without CDHash"
assert_file_absent "$SANDBOX/out8" "AC8 no --out"
assert_eq "" "$(leftover)" "AC8 no work dir left"

# AC9 -------------------------------------------------------------------------
reset_state; touch "$STATE/wrong-arch"
full --out "$SANDBOX/out9"
assert_contains "$OUTPUT" "stop reason=arch-mismatch arch=arm64 got=thin 0x1000007" "AC9 wrong arch refused"
assert_not_contains "$(calls)" "codesign --force" "AC9 nothing signed"

# AC10 ------------------------------------------------------------------------
reset_state; touch "$STATE/no-stamp"
full --out "$SANDBOX/out10"
assert_contains "$OUTPUT" "stop reason=version-unstamped arch=arm64" "AC10 unstamped binary refused"
assert_not_contains "$(calls)" "codesign --force" "AC10 unstamped: nothing signed"
assert_file_absent "$SANDBOX/out10" "AC10 unstamped: no --out"
# On an arm64 Mac the arm64 binary must print its version; the stub binary cannot run.
reset_state; echo arm64 > "$STATE/machine"
full --out "$SANDBOX/out10"
assert_contains "$OUTPUT" "stop reason=version-mismatch arch=arm64 want=Talos v1.2.3 ($(git -C "$SRC" rev-parse HEAD | cut -c1-12))" "AC10 host binary output checked"
assert_not_contains "$(calls)" "codesign --force" "AC10 mismatch: nothing signed"
assert_file_absent "$SANDBOX/out10" "AC10 mismatch: no --out"
assert_eq "" "$(leftover)" "AC10 no work dir left"

finish
