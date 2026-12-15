#!/usr/bin/env bash
# cleat#4426: compare the resident set's summed charge with a worker process's Pss, for held real Go runs. Linux (arm64 container), bounded.
#   run.sh --build            build the test binary and the guest from COMMITTED HEAD into $RCP_DIR (default $TMPDIR/rcpss)
#   run.sh <idle|live16> <N>  one fresh container, one process, appends the row to $RCP_DIR/rows.jsonl
#   run.sh --cleanup          remove what THIS invocation's earlier runs recorded in $RCP_DIR/created (and nothing else)
# Safety: a container or worktree is removed only if THIS script created it and recorded its container ID (or its mktemp path) in $RCP_DIR/created. Nothing is ever removed by
# name prefix, filter or a path it did not allocate, so another session's containers, or an existing directory, cannot be touched. Containers are started with --memory ==
# --memory-swap (no swap) and removed with docker rm -f -v on every exit path. No named volumes. Set RCP_DIR to a directory of your own (default: under $TMPDIR).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
RCP_DIR=${RCP_DIR:-${TMPDIR:-/tmp}/rcpss}; NAME_PREFIX=${NAME_PREFIX:-cleat-4426-pss-${CLEW_SESSION:-x}}
IMG=golang:1.27.4-bookworm
mkdir -p "$RCP_DIR/bin"
created="$RCP_DIR/created"; touch "$created"
cid=""   # the container ID docker printed for a container THIS invocation started; empty if the start failed, so a name collision never removes the other owner's container
trap '[ -n "$cid" ] && docker rm -f -v "$cid" >/dev/null 2>&1' EXIT INT TERM
case "${1:-}" in
--cleanup)
  # Remove each recorded resource, then CHECK it is gone. An entry whose resource is still present stays in the ledger, and the exit status is 1, so cleanup can be retried.
  keep="$created.keep"; : >"$keep"; failed=0
  while read -r kind ref; do
    [ -n "$kind" ] || continue
    case $kind in
    container)
      docker rm -f -v "$ref" >/dev/null 2>&1
      # Gone only if docker SAYS so ("No such ..."). Any other inspect failure (daemon unreachable) leaves absence unconfirmed, so the entry stays for a retry.
      if out=$(docker inspect "$ref" 2>&1); then echo "cleanup: container $ref is still present" >&2; echo "$kind $ref" >>"$keep"; failed=1
      elif ! printf '%s' "$out" | grep -qi 'no such'; then echo "cleanup: cannot confirm container $ref is gone ($out)" >&2; echo "$kind $ref" >>"$keep"; failed=1; fi ;;
    worktree)
      if [ -e "$ref" ]; then
        git -C "$root" worktree remove --force "$ref" 2>/dev/null
        [ -e "$ref" ] && rmdir "$ref" 2>/dev/null
      fi
      if [ -e "$ref" ]; then echo "cleanup: worktree $ref is still present" >&2; echo "$kind $ref" >>"$keep"; failed=1; fi ;;
    *) echo "cleanup: unknown ledger entry '$kind $ref' kept" >&2; echo "$kind $ref" >>"$keep"; failed=1 ;;
    esac
  done <"$created"
  mv "$keep" "$created"
  if [ "$failed" = 0 ]; then echo "cleanup: removed everything recorded in $created"; exit 0; fi
  echo "cleanup: FAILED, the entries still present remain in $created; run --cleanup again" >&2; exit 1 ;;
--build)
  [ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] || { echo "UNMEASURED: tracked files are modified; commit first" >&2; exit 2; }
  sha=$(git -C "$root" rev-parse HEAD); src=$(mktemp -d "$RCP_DIR/src.XXXXXX") || exit 2   # a path this run allocated: nothing existing is deleted or reused
  git -C "$root" worktree add --detach "$src" "$sha" >/dev/null || { rmdir "$src"; exit 2; }
  echo "worktree $src" >>"$created"
  cp "$here/measure_test.go.txt" "$src/engine/zz_resident_charge_pss_test.go"
  name="${NAME_PREFIX}-build-${RANDOM}${RANDOM}"
  cid=$(docker run -d --name "$name" --platform linux/arm64 -v "$src":/src -v "$RCP_DIR/bin":/b -w /src "$IMG" bash -c '
    set -e
    apt-get update >/dev/null && apt-get install -y --no-install-recommends xz-utils binutils curl ca-certificates make >/dev/null
    make wasmtime-archive 2>&1 | tail -2
    CGO_ENABLED=1 go test -c -o /b/engine.test ./engine/
    cd engine && RCP_WASM_OUT=/b/residentheld.wasm /b/engine.test -test.run "^TestWriteResidentHeldProbeWasm$" -test.v | grep -- "--- PASS: TestWriteResidentHeldProbeWasm"
    echo '"$sha"' > /b/SHA') || { cid=""; git -C "$root" worktree remove --force "$src"; exit 2; }
  echo "container $cid" >>"$created"
  rc=$(docker wait "$cid"); docker logs "$cid" 2>&1 | tail -8; git -C "$root" worktree remove --force "$src"
  [ "$rc" = 0 ] || { echo "UNMEASURED: build failed ($rc)" >&2; exit 2; }
  ls -l "$RCP_DIR/bin"
  exit 0 ;;
esac
guest=${1:?usage}; n=${2:?N}
case $guest in idle) mb=0; per=24 ;; live16) mb=16; per=48 ;; *) exit 2 ;; esac
limit=$((n * per + 300))
vm=$(docker info --format '{{.MemTotal}}'); [ $((limit * 2)) -le $((vm / 1048576)) ] || { echo "UNMEASURED: $limit MiB limit exceeds half of the VM ($((vm / 1048576)) MiB)" >&2; exit 2; }
name="${NAME_PREFIX}-r${RANDOM}${RANDOM}"
cid=$(docker run -d --name "$name" --platform linux/arm64 --memory="${limit}m" --memory-swap="${limit}m" -v "$RCP_DIR/bin":/b:ro \
  -e RCP_WASM=/b/residentheld.wasm -e RCP_N="$n" -e RCP_MB="$mb" "$IMG" bash -c 'cd /tmp && /b/engine.test -test.run "^TestMeasureResidentChargeAgainstPss$" -test.count=1 -test.v -test.timeout 10m; echo "TEST_EXIT $?"') || { cid=""; exit 2; }
echo "container $cid" >>"$created"
docker wait "$cid" >/dev/null; log=$(docker logs "$cid" 2>&1)
oom=$(docker inspect --format '{{.State.OOMKilled}} {{.HostConfig.Memory}}' "$cid")
row=$(grep -o 'RCP_ROW {.*' <<<"$log" | sed 's/^RCP_ROW //')
if [ -z "$row" ] || ! grep -q 'TEST_EXIT 0' <<<"$log"; then echo "FAILED $guest N=$n oom/limit=$oom"; tail -5 <<<"$log"; exit 1; fi
python3 - "$row" "$guest" "$oom" "$limit" "$(cat "$RCP_DIR/bin/SHA")" >> "$RCP_DIR/rows.jsonl" <<'PY'
import json,sys
r=json.loads(sys.argv[1]); r["guest"]=sys.argv[2]; r["oom_killed_and_limit_bytes"]=sys.argv[3]; r["limit_mib"]=int(sys.argv[4]); r["sha"]=sys.argv[5]
print(json.dumps(r))
PY
echo "ROW $guest N=$n oom/limit=$oom: $row"
