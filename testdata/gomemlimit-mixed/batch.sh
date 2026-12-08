#!/usr/bin/env bash
# batch.sh <rowlist-file>   (cleat#4395) Runs rows one at a time. Each line of the file: the arguments of gml_row.py after the script name.
# Before each row it waits for the host gates, re-checking every 60 s for at most 15 min (CLAUDE.md "a run that waits has a bounded timeout and
# prints what it was waiting for"); if they stay closed the batch stops, and the remaining rows are NOT run (UNMEASURED, the caller says so).
# It stops at once when the stamp file $TMPDIR/gml/stop exists, which is how a time budget is enforced between rows.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); G="${TMPDIR:-/tmp}/gml"
while IFS= read -r line; do
  [ -z "$line" ] && continue
  [ -e "$G/stop" ] && { echo "stop file present; not starting: $line"; exit 3; }
  ok=0
  for _ in $(seq 1 15); do
    if python3 -I "$here/gml_row.py" --gate-only --load kp-empty --label gate --out /dev/null; then ok=1; break; fi
    sleep 60
  done
  [ "$ok" = 1 ] || { echo "UNMEASURED: host gates stayed closed for 15 min; stopping before: $line"; exit 2; }
  # shellcheck disable=SC2086
  python3 -I "$here/gml_row.py" $line
done < "$1"
