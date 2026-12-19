#!/usr/bin/env bash
# test-queue-written-order.sh -- one copy of the "written last" talos:queue
# marker ordering: STAMP, written() and newest() live in
# scripts/pipeline_queue_order.py, which both readers (pipeline-vcs.sh's
# _vcs_queue_ejected_at and talos.sh's _TALOS_QUEUE_PY) read as text and run.
# Which marker each reader picks is checked in test-merge-queue-929.sh and
# test-gate-fix-round.sh.
#   AC1 scripts/ defines STAMP and written() once, in the shared file
# No network, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"

S="$TALOS_ROOT/scripts"
hits() { grep -rIlF -- "$1" "$S" | sed "s|^$S/||" | sort | tr '\n' ' '; }  # files under scripts/ holding $1
assert_eq "pipeline_queue_order.py " "$(hits 'STAMP = re.compile(')" "AC1 shared written order: STAMP is defined only in scripts/pipeline_queue_order.py"
assert_eq "pipeline_queue_order.py " "$(hits 'def written(')" "AC1 shared written order: written() is defined only in scripts/pipeline_queue_order.py"
assert_eq "1 1 1" "$(for d in 'STAMP = re.compile(' 'def written(' 'def newest('; do grep -cF -- "$d" "$S/pipeline_queue_order.py" 2>/dev/null; done | tr '\n' ' ' | sed 's/ $//')" \
  "AC1 shared written order: the shared file defines STAMP and written() once and newest()"

finish
