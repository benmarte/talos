#!/usr/bin/env bash
# release-macos.sh -- build, sign, notarize and verify the native macOS talos
# binaries (darwin/arm64 and darwin/amd64) on a maintainer's Mac.
#
# Usage:
#   bash scripts/release-macos.sh --version <vX.Y.Z> --identity <id> --profile <name> --out <new-dir> [--src <checkout>]
#   bash scripts/release-macos.sh --check --identity <id> --profile <name>
#
#   --identity  the Developer ID Application identity: its full name as
#               `security find-identity -v -p codesigning` prints it
#               ("Developer ID Application: Name (TEAMID)") or its 40-hex
#               SHA-1. Also TALOS_SIGN_IDENTITY. It must match exactly one valid
#               identity; any other identity type (Apple Development, ad-hoc)
#               is refused.
#   --profile   a notarytool keychain profile made beforehand with
#               `xcrun notarytool store-credentials <name>`. Also
#               TALOS_NOTARY_PROFILE. This script never takes an Apple ID,
#               password, API key or team password: credentials stay in the
#               keychain and only the profile name is passed.
#   --out       a directory that must not exist yet. Work happens in a
#               temporary sibling and is renamed to --out only after every
#               check passes, so --out is either complete or absent.
#   --src       the checkout to build (default: this script's repository). It
#               must have no changed or untracked (non-ignored) files.
#   --check     preflight only (macOS, tools, identity, profile name); builds,
#               signs and submits nothing.
#
# Steps, each fail-closed (any failure prints one `release-macos: stop
# reason=<reason> ...` line on stderr, exits 1 and leaves no --out):
#   1. preflight: Darwin, codesign, ditto, security, go, python3, notarytool
#   2. identity: exactly one valid Developer ID Application identity matches
#   3. build: GOOS=darwin GOARCH=<arm64|amd64> CGO_ENABLED=0 -trimpath
#      -buildvcs=false, with --version and the commit stamped by -ldflags -X
#      (both validated first; nothing else varies the build); the output must
#      be a thin Mach-O of that architecture that holds both stamps, and the
#      binary for this Mac's own architecture must print exactly
#      `Talos <version> (<commit12>)` for `talos version`
#   4. sign: codesign --force --options runtime --timestamp --sign <SHA-1>
#   5. verify: codesign --verify --strict, and --display must show the
#      Developer ID authority chain, the team, a secure timestamp and the
#      hardened runtime flag
#   6. package: ditto -c -k --keepParent, one zip per architecture
#   7. notarize: notarytool submit --wait; the status must be Accepted, the
#      log must hold no issues and its ticket must list each binary's CDHash
#   8. record: SHA256SUMS, the notary logs and a manifest; the zips and
#      binaries must be unchanged since submission
#
# Nothing is uploaded, tagged or published. A bare Mach-O cannot be stapled, so
# Gatekeeper looks the ticket up online on first launch; that is expected.
set -u

PROG="release-macos"
IDENTIFIER="dev.talos.talos"
ARCHES="arm64 amd64"

stop() {  # $1=reason, rest=detail
  local reason="$1"; shift
  if [ "$#" -gt 0 ]; then
    printf '%s: stop reason=%s %s\n' "$PROG" "$reason" "$*" >&2
  else
    printf '%s: stop reason=%s\n' "$PROG" "$reason" >&2
  fi
  exit 1
}

usage() {
  sed -n '2,/^set -u/p' "$0" | sed -e '/^set -u/d' -e 's/^# \{0,1\}//'
}

VERSION="" IDENTITY="${TALOS_SIGN_IDENTITY:-}" PROFILE="${TALOS_NOTARY_PROFILE:-}" OUT="" SRC="" CHECK=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) [ "$#" -ge 2 ] || { echo "$PROG: --version needs a value" >&2; exit 2; }; VERSION="$2"; shift 2 ;;
    --identity) [ "$#" -ge 2 ] || { echo "$PROG: --identity needs a value" >&2; exit 2; }; IDENTITY="$2"; shift 2 ;;
    --profile) [ "$#" -ge 2 ] || { echo "$PROG: --profile needs a value" >&2; exit 2; }; PROFILE="$2"; shift 2 ;;
    --out) [ "$#" -ge 2 ] || { echo "$PROG: --out needs a value" >&2; exit 2; }; OUT="$2"; shift 2 ;;
    --src) [ "$#" -ge 2 ] || { echo "$PROG: --src needs a value" >&2; exit 2; }; SRC="$2"; shift 2 ;;
    --check) CHECK=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "$PROG: unknown argument: $1 (see --help)" >&2; exit 2 ;;
  esac
done

# --- arguments ---------------------------------------------------------------
[ -n "$IDENTITY" ] || stop identity-unset "pass --identity or TALOS_SIGN_IDENTITY"
[ -n "$PROFILE" ] || stop profile-unset "pass --profile or TALOS_NOTARY_PROFILE"
printf '%s\n' "$PROFILE" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$' \
  || stop profile-invalid "a keychain profile name is 1-64 of [A-Za-z0-9._-]"
if [ "$CHECK" -eq 0 ]; then
  printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' \
    || stop version-invalid "want vMAJOR.MINOR.PATCH[-pre]"
  [ -n "$OUT" ] || stop out-unset "pass --out <new-dir>"
  case "$OUT" in /*) ;; *) OUT="$PWD/$OUT" ;; esac
  [ ! -e "$OUT" ] && [ ! -L "$OUT" ] || stop out-exists "--out must not exist"
  [ -d "$(dirname "$OUT")" ] || stop out-parent-missing
  [ -n "$SRC" ] || SRC="$(cd "$(dirname "$0")/.." && pwd)"
  [ -f "$SRC/go.mod" ] && [ -d "$SRC/cmd/talos" ] || stop src-invalid "no go.mod and cmd/talos"
fi

# --- 1. preflight ------------------------------------------------------------
[ "$(uname -s 2>/dev/null)" = "Darwin" ] || stop not-macos
for tool in codesign ditto security python3; do
  command -v "$tool" >/dev/null 2>&1 || stop tool-missing "tool=$tool"
done
[ "$CHECK" -eq 1 ] || command -v go >/dev/null 2>&1 || stop tool-missing "tool=go"
xcrun --find notarytool >/dev/null 2>&1 || stop tool-missing "tool=notarytool"

# --- 2. identity -------------------------------------------------------------
# Only lines of valid identities; the name is never echoed back, only counts.
IDS="$(security find-identity -v -p codesigning 2>/dev/null)" || IDS=""
MATCH="$(printf '%s\n' "$IDS" | python3 -I -c '
import re, sys
want = sys.argv[1]
rows = []
for line in sys.stdin:
    m = re.match(r"\s*\d+\)\s+([0-9A-F]{40})\s+\"(.*)\"\s*$", line)
    if m:
        rows.append((m.group(1), m.group(2)))
devid = [(h, n) for h, n in rows
         if re.fullmatch(r"Developer ID Application: .+ \(([A-Z0-9]{10})\)", n)]
if re.fullmatch(r"[0-9A-Fa-f]{40}", want):
    named = [r for r in rows if r[0] == want.upper()]
    hits = [r for r in devid if r[0] == want.upper()]
else:
    named = [r for r in rows if r[1] == want]
    hits = [r for r in devid if r[1] == want]
if not hits:
    print("not-developer-id" if named else "missing", len(devid))
elif len(hits) > 1:
    print("ambiguous", len(hits))
else:
    h, n = hits[0]
    print("ok", h, re.search(r"\(([A-Z0-9]{10})\)$", n).group(1))
' "$IDENTITY")" || stop identity-unreadable
read -r M_KIND M_A M_B <<EOF
$MATCH
EOF
case "${M_KIND:-}" in
  ok) SHA1="$M_A"; TEAM="$M_B" ;;
  missing) stop identity-missing "developer_id_identities=${M_A:-0} (install the Developer ID Application certificate and its private key in the login keychain)" ;;
  not-developer-id) stop identity-not-developer-id "only a Developer ID Application identity can sign a release" ;;
  ambiguous) stop identity-ambiguous "matches=$M_A (pass the 40-hex SHA-1 instead of the name)" ;;
  *) stop identity-unreadable ;;
esac

if [ "$CHECK" -eq 1 ]; then
  printf '%s: check=ok identity=%s team=%s profile=%s\n' "$PROG" "$SHA1" "$TEAM" "$PROFILE"
  exit 0
fi

# --- tree --------------------------------------------------------------------
# Untracked files count too: an untracked .go file or embedded asset would be built in.
TREE="$(git -C "$SRC" status --porcelain --untracked-files=normal 2>/dev/null)" || stop src-not-git
[ -z "$TREE" ] || stop dirty-tree "commit, stash or remove changed and untracked files in --src first"
COMMIT="$(git -C "$SRC" rev-parse HEAD 2>/dev/null)" || stop src-not-git
printf '%s\n' "$COMMIT" | grep -Eq '^[0-9a-f]{40}$' || stop src-not-git

WORK="$(mktemp -d "$(dirname "$OUT")/.release-macos.XXXXXX")" || stop workdir-failed
[ -n "$WORK" ] && [ -d "$WORK" ] || stop workdir-failed
trap 'rm -rf "$WORK"' EXIT

machinfo() {  # $1=file -> "thin <cputype>" or "fat" or "none"
  python3 -I -c '
import struct, sys
b = open(sys.argv[1], "rb").read(8)
if len(b) < 8:
    print("none"); sys.exit()
magic = struct.unpack("<I", b[:4])[0]
if b[:4] in (b"\xca\xfe\xba\xbe", b"\xca\xfe\xba\xbf"):
    print("fat")
elif magic == 0xfeedfacf:
    print("thin", hex(struct.unpack("<I", b[4:8])[0]))
else:
    print("none")
' "$1"
}

cdhash() { codesign --display --verbose=4 "$1" 2>&1 | sed -n 's/^CDHash=//p' | head -1; }
sha256() { shasum -a 256 "$1" | awk '{print $1}'; }

GOVER="$(cd "$SRC" && GOTOOLCHAIN="${GOTOOLCHAIN:-local}" go env GOVERSION 2>/dev/null)" || GOVER=""
[ -n "$GOVER" ] || stop toolchain-unreadable

# What `talos version` names: the approved release and the commit it was built
# from. VERSION matched vMAJOR.MINOR.PATCH[-pre] and COMMIT is 40 hex digits
# from a clean tree, so neither can carry a space, quote or option.
BI="github.com/benmarte/talos/internal/buildinfo"
LDFLAGS="-X $BI.release=$VERSION -X $BI.revision=$COMMIT -X $BI.modified=false"
WANT_VERSION="Talos $VERSION (${COMMIT:0:12})"
case "$(uname -m 2>/dev/null)" in arm64) HOST_ARCH=arm64 ;; x86_64) HOST_ARCH=amd64 ;; *) HOST_ARCH="" ;; esac

# stamped <bin> -- the binary holds the release and commit strings.
stamped() {
  python3 -I -c '
import sys
data = open(sys.argv[1], "rb").read()
sys.exit(0 if all(s.encode() in data for s in sys.argv[2:]) else 1)
' "$1" "$VERSION" "$COMMIT"
}

for arch in $ARCHES; do
  case "$arch" in arm64) want=0x100000c ;; amd64) want=0x1000007 ;; esac
  dir="$WORK/talos-$VERSION-darwin-$arch"
  bin="$dir/talos"
  mkdir -p "$dir" || stop workdir-failed

  # --- 3. build --------------------------------------------------------------
  (cd "$SRC" && GOOS=darwin GOARCH="$arch" CGO_ENABLED=0 GOTOOLCHAIN="${GOTOOLCHAIN:-local}" \
    go build -trimpath -buildvcs=false -ldflags "$LDFLAGS" -o "$bin" ./cmd/talos) >&2 || stop build-failed "arch=$arch"
  [ "$(machinfo "$bin")" = "thin $want" ] || stop arch-mismatch "arch=$arch got=$(machinfo "$bin")"
  stamped "$bin" || stop version-unstamped "arch=$arch"
  if [ "$arch" = "$HOST_ARCH" ]; then
    [ "$("$bin" version 2>/dev/null)" = "$WANT_VERSION" ] || stop version-mismatch "arch=$arch want=$WANT_VERSION"
  fi

  # --- 4. sign ---------------------------------------------------------------
  codesign --force --sign "$SHA1" --options runtime --timestamp --identifier "$IDENTIFIER" "$bin" >&2 \
    || stop sign-failed "arch=$arch"

  # --- 5. verify -------------------------------------------------------------
  codesign --verify --strict --verbose=2 "$bin" >/dev/null 2>&1 || stop signature-unverified "arch=$arch check=verify"
  info="$(codesign --display --verbose=4 "$bin" 2>&1)" || stop signature-unverified "arch=$arch check=display"
  printf '%s\n' "$info" > "$WORK/codesign-$arch.txt"
  printf '%s\n' "$info" | grep -Eq '^Authority=Developer ID Application: .+ \('"$TEAM"'\)$' \
    || stop signature-unverified "arch=$arch check=authority"
  printf '%s\n' "$info" | grep -qx 'Authority=Developer ID Certification Authority' \
    || stop signature-unverified "arch=$arch check=chain"
  printf '%s\n' "$info" | grep -qx 'Authority=Apple Root CA' \
    || stop signature-unverified "arch=$arch check=root"
  printf '%s\n' "$info" | grep -qx "TeamIdentifier=$TEAM" || stop signature-unverified "arch=$arch check=team"
  printf '%s\n' "$info" | grep -qx "Identifier=$IDENTIFIER" || stop signature-unverified "arch=$arch check=identifier"
  printf '%s\n' "$info" | grep -Eq '^Timestamp=.+' || stop signature-unverified "arch=$arch check=timestamp"
  printf '%s\n' "$info" | grep -Eq '^CodeDirectory .* flags=0x[0-9a-f]*\(([a-z-]+,)*runtime(,[a-z-]+)*\)' \
    || stop signature-unverified "arch=$arch check=runtime"
  ch="$(cdhash "$bin")"
  printf '%s\n' "$ch" | grep -Eq '^[0-9a-f]{40}$' || stop signature-unverified "arch=$arch check=cdhash"
  printf '%s\n' "$ch" > "$WORK/cdhash-$arch.txt"

  # --- 6. package ------------------------------------------------------------
  zip="$WORK/talos-$VERSION-darwin-$arch.zip"
  (cd "$WORK" && ditto -c -k --keepParent "talos-$VERSION-darwin-$arch" "$zip") >&2 || stop package-failed "arch=$arch"
  [ -s "$zip" ] || stop package-failed "arch=$arch"
  sha256 "$zip" > "$WORK/zip-sha-$arch.txt"
done

# --- 7. notarize ---------------------------------------------------------------
for arch in $ARCHES; do
  zip="$WORK/talos-$VERSION-darwin-$arch.zip"
  sub="$WORK/notary-submit-$arch.json"
  xcrun notarytool submit "$zip" --keychain-profile "$PROFILE" --wait --timeout 1h --output-format json \
    > "$sub" 2> "$WORK/notary-submit-$arch.err" || true
  res="$(python3 -I -c '
import json, re, sys
text = open(sys.argv[1]).read().strip()
doc = None
for chunk in [text] + [l for l in reversed(text.splitlines()) if l.startswith("{")]:
    try:
        doc = json.loads(chunk); break
    except ValueError:
        pass
if not isinstance(doc, dict):
    print("unreadable"); sys.exit()
sid, status = str(doc.get("id", "")), str(doc.get("status", ""))
if not re.fullmatch(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", sid):
    print("unreadable"); sys.exit()
print(status if re.fullmatch(r"[A-Za-z ]{1,40}", status) else "unreadable", sid)
' "$sub")"
  read -r st sid <<EOF
$res
EOF
  [ "${st:-}" != "unreadable" ] && [ -n "${sid:-}" ] || stop notarization-failed "arch=$arch (no readable submission result; see notarytool's message)"
  [ "$st" = "Accepted" ] || stop notarization-rejected "arch=$arch status=$st id=$sid"
  log="$WORK/notary-log-$arch.json"
  xcrun notarytool log "$sid" --keychain-profile "$PROFILE" "$log" >/dev/null 2>&1 \
    || stop notarization-unverified "arch=$arch id=$sid check=log"
  verdict="$(python3 -I -c '
import json, sys
try:
    doc = json.load(open(sys.argv[1]))
except (OSError, ValueError):
    print("unreadable"); sys.exit()
if doc.get("status") != "Accepted":
    print("status"); sys.exit()
if doc.get("jobId") not in (None, sys.argv[3]):
    print("job"); sys.exit()
if doc.get("issues"):
    print("issues"); sys.exit()
hashes = {str(t.get("cdhash", "")).lower() for t in (doc.get("ticketContents") or []) if isinstance(t, dict)}
print("ok" if sys.argv[2] in hashes else "ticket")
' "$log" "$(cat "$WORK/cdhash-$arch.txt")" "$sid")"
  case "$verdict" in
    ok) ;;
    issues) stop notarization-rejected "arch=$arch id=$sid check=issues" ;;
    *) stop notarization-unverified "arch=$arch id=$sid check=$verdict" ;;
  esac
  printf '%s\n' "$sid" > "$WORK/notary-id-$arch.txt"
done

# --- 8. record -----------------------------------------------------------------
for arch in $ARCHES; do
  zip="$WORK/talos-$VERSION-darwin-$arch.zip"
  bin="$WORK/talos-$VERSION-darwin-$arch/talos"
  [ "$(sha256 "$zip")" = "$(cat "$WORK/zip-sha-$arch.txt")" ] || stop artifact-changed "arch=$arch what=zip"
  [ "$(cdhash "$bin")" = "$(cat "$WORK/cdhash-$arch.txt")" ] || stop artifact-changed "arch=$arch what=binary"
  codesign --verify --strict --verbose=2 "$bin" >/dev/null 2>&1 || stop signature-unverified "arch=$arch check=final"
done
(cd "$WORK" && shasum -a 256 talos-"$VERSION"-darwin-*.zip talos-"$VERSION"-darwin-*/talos > SHA256SUMS) \
  || stop record-failed
python3 -I -c '
import json, sys
work, version, commit, gover, team, ident, arches = sys.argv[1:8]
out = {"version": version, "commit": commit, "go": gover, "team": team, "identifier": ident,
       "hardened_runtime": True, "timestamp": True, "stapled": False, "artifacts": []}
for arch in arches.split():
    def read(name):
        return open("%s/%s-%s.txt" % (work, name, arch)).read().strip()
    out["artifacts"].append({"arch": arch, "zip": "talos-%s-darwin-%s.zip" % (version, arch),
        "zip_sha256": read("zip-sha"), "cdhash": read("cdhash"), "notary_id": read("notary-id")})
json.dump(out, open(work + "/release-manifest.json", "w"), indent=2, sort_keys=True)
' "$WORK" "$VERSION" "$COMMIT" "$GOVER" "$TEAM" "$IDENTIFIER" "$ARCHES" || stop record-failed
rm -f "$WORK"/zip-sha-*.txt "$WORK"/cdhash-*.txt "$WORK"/notary-id-*.txt

mv "$WORK" "$OUT" || stop record-failed
trap - EXIT
printf '%s: done version=%s team=%s out=%s\n' "$PROG" "$VERSION" "$TEAM" "$OUT"
