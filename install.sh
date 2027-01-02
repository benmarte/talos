#!/usr/bin/env bash
# install.sh -- build native Talos from this checkout and run its installer.
#
#   bash install.sh --global [flags]        install or update ~/.talos (TALOS_HOME)
#   bash install.sh [target-repo] [flags]   set up one repository
#   bash install.sh --rollback [flags]      bring back the program the last update replaced
#
# Every run except --rollback builds cmd/talos from this checkout with the Go
# toolchain on PATH (the `go` line of go.mod or newer, CGO off; GOTOOLCHAIN
# defaults to local, so nothing is downloaded) into a private temp directory,
# then runs that program's `talos install` with the same arguments. The flags
# (--harness, --force, --no-overwrite, --no-statusline, --statusline-undo,
# --no-agent-skills, --no-oracles, --no-agents-md, --import-agents-md,
# --local-plugin, --keep-marketplace, --with-browser) and everything the
# installer writes are internal/install's; docs/reference.md#install describes
# them. A failed build installs nothing. --global publishes $TALOS_HOME/bin/talos
# by an atomic rename, so a running job or dashboard keeps the program it
# started from; a rebuild of the same source changes nothing. It never writes
# talos.pipeline.*. Over a v0.29.0 shell install it runs the upgrade in
# docs/upgrade.md, which removes the shell scripts it can prove v0.29.0 shipped
# unchanged and prints a notice for any it keeps.
#
#   --rollback [flags]   no build: run bin/talos.previous as
#                        `install --global [flags]`, which brings back its own
#                        program and playbooks and keeps the replaced one as
#                        talos.previous, so a second --rollback undoes the
#                        first. Pass the flags of the original install.
set -euo pipefail

SRC="$(cd "$(dirname "$0")" && pwd)"

rollback=false
global=false
args=()
for arg in "$@"; do
  case "$arg" in
    --rollback) rollback=true; continue ;;
    --global|--statusline-undo) global=true ;;
  esac
  args+=("$arg")
done

if [ "$rollback" = true ]; then
  previous="${TALOS_HOME:-$HOME/.talos}/bin/talos.previous"
  if [ -L "$previous" ] || [ ! -f "$previous" ] || [ ! -x "$previous" ]; then
    echo "error: no previous native program at $(printf '%q' "$previous"); nothing was changed. After an upgrade from v0.29.0, run $(printf '%q' "${TALOS_HOME:-$HOME/.talos}/bin/talos") install --rollback to restore the shell install; to go further back, run install.sh --global from an older checkout." >&2
    exit 1
  fi
  [ "$global" = true ] || args=(--global ${args[@]+"${args[@]}"})
  echo "Rolling back to $(printf '%q' "$previous")"
  exec "$previous" install ${args[@]+"${args[@]}"}
fi

go_version="$(sed -n 's/^go \([0-9][0-9.]*\)$/\1/p' "$SRC/go.mod" 2>/dev/null)"
if ! command -v go >/dev/null 2>&1; then
  echo "error: Talos installs as a native program, built from this checkout: install Go ${go_version:-} or newer (https://go.dev/dl/) and run this again; nothing was installed." >&2
  exit 1
fi
build="$(mktemp -d "${TMPDIR:-/tmp}/talos-install.XXXXXX")" || { echo "error: no temporary directory for the build; nothing was installed" >&2; exit 1; }
trap 'rm -rf "$build"' EXIT

# `talos version` names the checkout's commit and whether it had changes.
# Read only (no index refresh), and only when $SRC is itself the top of a Git
# work tree: an unpacked archive inside another repository must not take that
# repository's commit. The values are stamped with -X, so the build never
# depends on a VCS tool (-buildvcs=false) and stays reproducible; anything
# unreadable or malformed stamps nothing.
ldflags=""
top="$(git -C "$SRC" rev-parse --show-toplevel 2>/dev/null)" || top=""
if [ -n "$top" ] && [ "$(cd "$top" 2>/dev/null && pwd -P)" = "$(cd "$SRC" && pwd -P)" ]; then
  rev="$(git -C "$SRC" rev-parse --verify --quiet 'HEAD^{commit}' 2>/dev/null)" || rev=""
  if [[ "$rev" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] \
    && status="$(git --no-optional-locks -C "$SRC" status --porcelain --untracked-files=normal 2>/dev/null)"; then
    modified=false
    [ -z "$status" ] || modified=true
    ldflags="-X github.com/benmarte/talos/internal/buildinfo.revision=$rev -X github.com/benmarte/talos/internal/buildinfo.modified=$modified"
    # A clean checkout whose HEAD is exactly a vX.Y.Z tag is that release; any
    # other checkout stays a development build, never guessed to be a version.
    if [ "$modified" = false ] \
      && tag="$(git --no-optional-locks -C "$SRC" describe --exact-match --tags --match 'v[0-9]*' HEAD 2>/dev/null)" \
      && [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      ldflags="$ldflags -X github.com/benmarte/talos/internal/buildinfo.release=$tag"
    fi
  fi
fi

echo "Building Talos from $(printf '%q' "$SRC") ($(go version 2>/dev/null || echo go))"
if ! (cd "$SRC" && GOTOOLCHAIN="${GOTOOLCHAIN:-local}" CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$build/talos" ./cmd/talos); then
  echo "error: the build failed (it needs Go ${go_version:-} or newer); nothing was installed." >&2
  exit 1
fi
rc=0
"$build/talos" install ${args[@]+"${args[@]}"} || rc=$?
exit "$rc"
