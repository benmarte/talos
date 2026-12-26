#!/bin/bash
# Run directly, not through run-tests.sh's cache: the native binary is an input.
set -eu
if [[ ${TALOS_GO_BIN:-} != /* || ! -f ${TALOS_GO_BIN:-} || ! -x ${TALOS_GO_BIN:-} ]]; then
  printf '%s\n' 'TALOS_GO_BIN must be the absolute path to an executable native Talos binary' >&2
  exit 2
fi
umask 077
exec /usr/bin/env -i PATH=/usr/bin:/bin LC_ALL=C TZ=UTC \
  python3 -I -B "$(/usr/bin/dirname "$0")/go_offline_parity.py" "$TALOS_GO_BIN"
