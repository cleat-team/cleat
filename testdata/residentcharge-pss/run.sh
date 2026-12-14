#!/usr/bin/env bash
# cleat#4426: compare the resident set's summed charge with a worker process's Pss, for held real Go runs. Linux (arm64 container), bounded.
#   run.sh --build            build the test binary and the guest from COMMITTED HEAD into $RCP_DIR (default $TMPDIR/rcpss)
#   run.sh <idle|live16> <N>  one fresh container, one process, appends the row to $RCP_DIR/rows.jsonl
#   run.sh --cleanup          remove this session's containers and worktree
# Safety: every container is named ${NAME_PREFIX}-*, started with --memory == --memory-swap (no swap), and removed with docker rm -f -v on every exit path. No named volumes.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
RCP_DIR=${RCP_DIR:-${TMPDIR:-/tmp}/rcpss}; NAME_PREFIX=${NAME_PREFIX:-cleat-4426-pss-${CLEW_SESSION:-x}}
IMG=golang:1.27.4-bookworm
mkdir -p "$RCP_DIR/bin"
name=""
trap '[ -n "$name" ] && docker rm -f -v "$name" >/dev/null 2>&1' EXIT INT TERM
case "${1:-}" in
--cleanup)
  for c in $(docker ps -aq --filter "name=^${NAME_PREFIX}-"); do docker rm -f -v "$c" >/dev/null 2>&1; done
  git -C "$root" worktree remove --force "$RCP_DIR/src" 2>/dev/null
  docker ps -a --filter "name=^${NAME_PREFIX}"; docker volume ls --filter "name=^${NAME_PREFIX}"; exit 0 ;;
--build)
  [ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] || { echo "UNMEASURED: tracked files are modified; commit first" >&2; exit 2; }
  sha=$(git -C "$root" rev-parse HEAD); src="$RCP_DIR/src"; rm -rf "$src"
  git -C "$root" worktree add --detach "$src" "$sha" >/dev/null || exit 2
  cp "$here/measure_test.go.txt" "$src/engine/zz_resident_charge_pss_test.go"
  name="${NAME_PREFIX}-build"
  docker run -d --name "$name" --platform linux/arm64 -v "$src":/src -v "$RCP_DIR/bin":/b -w /src "$IMG" bash -c '
    set -e
    apt-get update >/dev/null && apt-get install -y --no-install-recommends xz-utils binutils curl ca-certificates make >/dev/null
    make wasmtime-archive 2>&1 | tail -2
    CGO_ENABLED=1 go test -c -o /b/engine.test ./engine/
    cd engine && RCP_WASM_OUT=/b/residentheld.wasm /b/engine.test -test.run "^TestWriteResidentHeldProbeWasm$" -test.v | grep -- "--- PASS: TestWriteResidentHeldProbeWasm"
    echo '"$sha"' > /b/SHA' >/dev/null || exit 2
  rc=$(docker wait "$name"); docker logs "$name" 2>&1 | tail -8; git -C "$root" worktree remove --force "$src"
  [ "$rc" = 0 ] && ls -l "$RCP_DIR/bin" || { echo "UNMEASURED: build failed ($rc)" >&2; exit 2; }
  exit 0 ;;
esac
guest=${1:?usage}; n=${2:?N}
case $guest in idle) mb=0; per=24 ;; live16) mb=16; per=48 ;; *) exit 2 ;; esac
limit=$((n * per + 300))
vm=$(docker info --format '{{.MemTotal}}'); [ $((limit * 2)) -le $((vm / 1048576)) ] || { echo "UNMEASURED: $limit MiB limit exceeds half of the VM ($((vm / 1048576)) MiB)" >&2; exit 2; }
name="${NAME_PREFIX}-r${RANDOM}${RANDOM}"
docker run -d --name "$name" --platform linux/arm64 --memory="${limit}m" --memory-swap="${limit}m" -v "$RCP_DIR/bin":/b:ro \
  -e RCP_WASM=/b/residentheld.wasm -e RCP_N="$n" -e RCP_MB="$mb" "$IMG" bash -c 'cd /tmp && /b/engine.test -test.run "^TestMeasureResidentChargeAgainstPss$" -test.count=1 -test.v -test.timeout 10m; echo "TEST_EXIT $?"' >/dev/null || exit 2
docker wait "$name" >/dev/null; log=$(docker logs "$name" 2>&1)
oom=$(docker inspect --format '{{.State.OOMKilled}} {{.HostConfig.Memory}}' "$name")
row=$(grep -o 'RCP_ROW {.*' <<<"$log" | sed 's/^RCP_ROW //')
if [ -z "$row" ] || ! grep -q 'TEST_EXIT 0' <<<"$log"; then echo "FAILED $guest N=$n oom/limit=$oom"; tail -5 <<<"$log"; exit 1; fi
python3 - "$row" "$guest" "$oom" "$limit" "$(cat "$RCP_DIR/bin/SHA")" >> "$RCP_DIR/rows.jsonl" <<'PY'
import json,sys
r=json.loads(sys.argv[1]); r["guest"]=sys.argv[2]; r["oom_killed_and_limit_bytes"]=sys.argv[3]; r["limit_mib"]=int(sys.argv[4]); r["sha"]=sys.argv[5]
print(json.dumps(r))
PY
echo "ROW $guest N=$n oom/limit=$oom: $row"
