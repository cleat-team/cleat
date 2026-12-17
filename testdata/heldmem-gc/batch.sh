#!/usr/bin/env bash
# batch.sh fit <label> <churn_big> [mb]     N = 4 8 16 32, two repetitions each (the full fit)
# batch.sh screen <label> <churn_big>       one reading at N=4 and one at N=16 (the screen)
# batch.sh probe <label>                    the probe row: N=1, no churn, probe=1
# Each row is one run.sh call (one container each); a failure stops the batch, and a row discarded for swap is repeated once.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=testdata/heldmem-gc/lib.sh
. "$here/lib.sh"
raw="$HM_RAW"
kind=${1:?}; label=${2:?}
one() {
  "$here/run.sh" "$label" "$@" || exit "$?"
  if tail -1 "$raw" | grep -q '"discarded": *"swap"'; then
    echo "repeat once (swap)"
    "$here/run.sh" "$label" "$@" || exit "$?"
    if tail -1 "$raw" | grep -q '"discarded": *"swap"'; then
      echo "UNMEASURED: both attempts swapped" >&2
      exit 2
    fi
  fi
}
case $kind in
  fit) for _rep in 1 2; do for n in 4 8 16 32; do one "$n" "churn_big=${3:?}" "mb=${4:-0}"; done; done ;;
  screen) for n in 4 16; do one "$n" "churn_big=${3:?}"; done ;;
  probe) one 1 probe=1 ;;
  *) echo "usage" >&2; exit 2 ;;
esac
