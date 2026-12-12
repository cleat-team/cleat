#!/usr/bin/env bash
# Regenerate (--write, the default) or verify (--check) the generated flag table at the end of
# docs/reference/worker-config.md, from the flags cleat-worker registers (cleat#4176).
#
# Usage: scripts/gen-worker-config-table.sh [--write|--check]
# Exit:  0 ok
#        1 the table is stale (--check)
#        2 UNMEASURED: the table test did not run (build failure, or `make wasmtime-archive`
#          has not been run in this checkout). This is a failure of the check, not a finding
#          about the table.
#
# -count=1 is load-bearing: the doc is read from outside the package directory, which go test's
# cache does not track. -short stops the package's TestMain probing a database; the table test
# does not skip under it.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 2

mode="${1:---write}"
case "$mode" in
  --write) export CLEAT_WRITE_WORKER_CONFIG_TABLE=1 ;;
  --check) unset CLEAT_WRITE_WORKER_CONFIG_TABLE ;;
  *) echo "usage: $0 [--write|--check]" >&2; exit 2 ;;
esac

out=$(go test ./cmd/cleat-worker/ -run '^TestTheWorkerConfigFlagTableIsCurrent$' -count=1 -short -v 2>&1)
rc=$?
printf '%s\n' "$out"

if ! grep -q '^=== RUN   TestTheWorkerConfigFlagTableIsCurrent$' <<<"$out"; then
  echo "UNMEASURED: the table test did not run (build failure, or run 'make wasmtime-archive' first)." >&2
  echo "This is a failure of the check, not a finding about the table." >&2
  exit 2
fi
[ "$rc" -eq 0 ] || exit 1
