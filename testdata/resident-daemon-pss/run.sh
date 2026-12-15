#!/usr/bin/env bash
# cleat#4426: the resident charge against the real cleat-worker DAEMON's Pss, for held Go runs. Linux (arm64 container), bounded.
#   run.sh --build                    build cleat-worker and the guest wasm from $RDPSS_SHA into $RDPSS_DIR/bin
#   run.sh --row <idle|live16> <N> <rep> [--dry-run|--control-unpatched]   one fresh row (rep a-d scheduled; x control; y dry run)
#   run.sh --rows                     the eight scheduled rows, each retried once if unusable
#   run.sh --cleanup                  remove what earlier invocations recorded in $RDPSS_DIR/ledger/* (and nothing else), then resolve interrupted attempts;
#                                     the recovery after ANY kill of --row/--rows. --force-cleanup does the same over a stale lock
#                                     (stale = the shell AND the scheduler AND the active row are all gone; while any is alive both refuse)
# Safety: every container and directory is written to the ledger BEFORE it is created, containers carry labels cleat.task/cleat.session/cleat.run,
# and cleanup removes an entry only when its cleat.run label equals the recorded invocation, then verifies "No such". Nothing is removed by prefix or filter.
# Required environment (no defaults, so no host path is committed): RDPSS_DIR (a scratch directory), RDPSS_DISK_LOW_FLAG (a path; if it exists, stop),
# RDPSS_START_CUTOFF_EPOCH for --row/--rows (no row starts after it), RDPSS_SHA (40 hex) for --build. Run from the repository checkout.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
MODE=${1:-}; [ $# -gt 0 ] && shift
SESSION=${CLEW_SESSION:-x}; INV="$$-$(date +%s)"
GO_IMAGE_REF=golang:1.27.4-bookworm; PG_IMAGE_REF=postgres:16
al() { perl -e 'alarm shift; exec @ARGV' "$@"; }
die() { echo "$*" >&2; exit 2; }
[ -n "${RDPSS_DIR:-}" ] || die "RDPSS_DIR REQUIRED"
[ -n "${RDPSS_DISK_LOW_FLAG:-}" ] || die "DISK_LOW_FLAG REQUIRED (RDPSS_DISK_LOW_FLAG)"
mkdir -p "$RDPSS_DIR/ledger" "$RDPSS_DIR/logs"
disk_ok() { [ ! -e "$RDPSS_DISK_LOW_FLAG" ] || die "DISK LOW: $RDPSS_DISK_LOW_FLAG"; }
export RDPSS_DIR RDPSS_DISK_LOW_FLAG RDPSS_SESSION="$SESSION" RDPSS_LOCK_KIDS="$RDPSS_DIR/lock/kids"

# The lock names every process that may still act on this campaign: `pid` is the shell, `kids` the scheduler and the active row (each registers itself in
# drive.py, and the shell registers the child it launched). Each entry is `pid|start time`, so a recycled pid does not read as live. A killed shell therefore
# leaves a lock that stays LIVE while its scheduler or row does, and --cleanup / --force-cleanup refuse until they have stopped.
proc_id() { echo "$1|$(ps -o lstart= -p "$1" 2>/dev/null | sed 's/^ *//')"; }
proc_live() { # $1 = pid|start time
  local p=${1%%|*} s=${1#*|}
  [ -n "$p" ] && [ -n "$s" ] && [ "$(ps -o lstart= -p "$p" 2>/dev/null | sed 's/^ *//')" = "$s" ]
}
lock_live() { # prints the first recorded process that is still alive
  local f l
  for f in "$RDPSS_DIR/lock/pid" "$RDPSS_DIR/lock/kids"; do
    [ -f "$f" ] || continue
    while IFS= read -r l; do if [ -n "$l" ] && proc_live "$l"; then echo "${l%%|*}"; return 0; fi; done <"$f"
  done
  return 1
}
lock_take() {
  if mkdir "$RDPSS_DIR/lock" 2>/dev/null; then proc_id $$ >"$RDPSS_DIR/lock/pid"; : >"$RDPSS_DIR/lock/kids"; return 0; fi
  if live=$(lock_live); then die "LOCKED: process $live (the shell, the scheduler or a row recorded in $RDPSS_DIR/lock) is still alive: stop it first"; fi
  [ "$MODE" = --force-cleanup ] || die "STALE LOCK (no recorded process is alive): run --force-cleanup"
  rm -rf "${RDPSS_DIR:?}/lock"; mkdir "$RDPSS_DIR/lock" && proc_id $$ >"$RDPSS_DIR/lock/pid" && : >"$RDPSS_DIR/lock/kids"
}
lock_release() { [ "$(cat "$RDPSS_DIR/lock/pid" 2>/dev/null)" = "$(proc_id $$)" ] && rm -rf "${RDPSS_DIR:?}/lock"; }

# cleanup_all: every ledger file, through drive.py (one implementation of the label-checked remove-and-verify-absent).
cleanup_all() { python3 -I "$here/drive.py" cleanup "$RDPSS_DIR"; }

# on_exit cleans this invocation's ledger AND the scheduled children's (<INV>-<epoch>, matched by prefix in drive.py). If that cannot be verified the lock is
# KEPT, so the next invocation sees a stale lock (run --force-cleanup) rather than dispatching beside a live worker or database.
on_exit() {
  rc=$1; trap - EXIT
  if python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" "$INV"; then lock_release
  else echo "CLEANUP FAILED: ledger entries kept and the lock retained; run --force-cleanup" >&2; rc=2; fi
  exit "$rc"
}
child=""
# a TERM/INT is forwarded to the python child, which cleans up its own row; the EXIT trap then verifies by ledger
fwd() { if [ -n "$child" ] && kill -TERM "$child" 2>/dev/null; then wait "$child" 2>/dev/null; fi; exit "$1"; }
run_child() { python3 -I "$@" & child=$!; proc_id "$child" >>"$RDPSS_DIR/lock/kids"; wait "$child"; rc=$?; child=""; return $rc; }

case "$MODE" in
--cleanup|--force-cleanup)
  lock_take; trap 'on_exit $?' EXIT; trap 'exit 130' INT; trap 'exit 143' TERM
  cleanup_all; rc=$?
  if [ "$rc" = 0 ]; then python3 -I "$here/drive.py" resolve "$RDPSS_DIR"; rc=$?; fi   # an interrupted or cleanup-failed attempt gets an outcome, and still counts as a try
  [ "$rc" = 0 ] && echo "cleanup: nothing recorded remains"; exit "$rc" ;;
--build|--row|--rows) ;;
*) die "usage: run.sh --build | --row <guest> <N> <rep> | --rows | --cleanup" ;;
esac
disk_ok
case "$MODE" in --row|--rows)
  c=${RDPSS_START_CUTOFF_EPOCH:-}; case "$c" in ''|*[!0-9]*) die "CUTOFF REQUIRED" ;; esac
  [ "$c" -gt "$(date +%s)" ] || die "CUTOFF PASSED" ;;
esac
lock_take; trap 'on_exit $?' EXIT; trap 'fwd 130' INT; trap 'fwd 143' TERM

if [ "$MODE" = --row ]; then
  g=${1:?guest}; n=${2:?N}; r=${3:?rep}; shift 3
  run_child "$here/drive.py" row "$g" "$n" "$r" "$INV" "$@"; exit $?
fi
if [ "$MODE" = --rows ]; then
  run_child "$here/drive.py" rows "$INV"; exit $?
fi

# ---- --build ----
sha=${RDPSS_SHA:-}; case "$sha" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) [ ${#sha} = 40 ] || die "RDPSS_SHA must be 40 hex" ;; *) die "RDPSS_SHA must be 40 hex" ;; esac
[ ! -e "$RDPSS_DIR/bin" ] || die "$RDPSS_DIR/bin exists: one campaign per RDPSS_DIR"
free_k=$(df -Pk "$RDPSS_DIR" | awk 'NR==2{print $4}'); [ "$free_k" -ge $((20 * 1048576)) ] || die "UNMEASURED: under 20 GiB free"
GO_ID=$(al 20 docker image inspect --format '{{.Id}}' "$GO_IMAGE_REF") || die "image $GO_IMAGE_REF absent (no pull)"
PG_ID=$(al 20 docker image inspect --format '{{.Id}}' "$PG_IMAGE_REF") || die "image $PG_IMAGE_REF absent (no pull)"
GO_RD=$(al 20 docker image inspect --format '{{index .RepoDigests 0}}' "$GO_IMAGE_REF"); PG_RD=$(al 20 docker image inspect --format '{{index .RepoDigests 0}}' "$PG_IMAGE_REF")
fx="$RDPSS_DIR/fx.$INV"; echo "dir $fx" >>"$RDPSS_DIR/ledger/$INV"; mkdir -p "$fx"
cp "$here/staging.diff" "$here/fixture_test.go.txt" "$fx/"
UPSTREAM_BLOB=39de00b4878f0578319c06bb3fb9054b69f6eeec
build_retryable() { # $1 log: retry only a network-shaped failure in a network step
  last=$(grep -o 'STEP [a-z-]*' "$1" | tail -1 | cut -d' ' -f2)
  case "$last" in apt|wasmtime-archive|go-build|go-test-c) ;; *) return 1 ;; esac
  grep -Eq 'dial tcp|i/o timeout|TLS handshake timeout|connection (reset|refused)|no such host|Temporary failure resolving|Could not connect|Failed to fetch|could not download|could not be downloaded|unexpected EOF|50[234] (Bad Gateway|Service Unavailable|Gateway Timeout)' "$1" || return 1
  ! grep -Eq '\.go:[0-9]+:[0-9]+: |^--- FAIL|does not match the pinned sha256' "$1"
}
ok=0
for k in 1 2; do
  disk_ok
  S="$RDPSS_DIR/src.$INV.a$k"; T="$RDPSS_DIR/bin.tmp.$INV.a$k"; C="rdpss-$SESSION-$INV-build$k"
  echo "dir $S" >>"$RDPSS_DIR/ledger/$INV"; echo "dir $T" >>"$RDPSS_DIR/ledger/$INV"; mkdir "$S" "$T"
  git -C "$root" archive "$sha" | tar -x -C "$S" || die "git archive $sha failed (fetch it first)"
  [ "$(git hash-object "$S/testdata/residentheld/workflow.go")" = "$UPSTREAM_BLOB" ] || die "upstream workflow.go blob differs"
  echo "container $C $INV" >>"$RDPSS_DIR/ledger/$INV"
  al 60 docker run -d --name "$C" --platform linux/arm64 --label cleat.task=resident-daemon-pss --label "cleat.session=$SESSION" --label "cleat.run=$INV" \
    --memory=4g --memory-swap=4g -v "$S":/src -v "$T":/b -v "$fx":/fx:ro -w /src "$GO_ID" bash -c '
    set -e
    echo "STEP apt"; apt-get update >/dev/null && apt-get install -y --no-install-recommends xz-utils binutils curl ca-certificates make patch >/dev/null
    echo "STEP wasmtime-archive"; make wasmtime-archive 2>&1 | tail -3
    echo "STEP go-build"; CGO_ENABLED=1 go build -buildvcs=false -o /b/cleat-worker ./cmd/cleat-worker
    echo "STEP go-test-c"; cp /fx/fixture_test.go.txt engine/zz_resident_daemon_pss_test.go
    CGO_ENABLED=1 go test -c -o /src/engine.test ./engine/
    echo "STEP fixture-unpatched"; (cd engine && RDPSS_WASM_OUT=/b/residentheld.unpatched.wasm /src/engine.test -test.run "^TestWriteResidentHeldProbeWasm$" -test.v | tee /dev/stderr | grep -- "--- PASS: TestWriteResidentHeldProbeWasm")
    echo "STEP patch"; patch -p1 < /fx/staging.diff; git hash-object testdata/residentheld/workflow.go 2>/dev/null || sha1sum testdata/residentheld/workflow.go
    echo "STEP fixture-patched"; (cd engine && RDPSS_WASM_OUT=/b/residentheld.wasm /src/engine.test -test.run "^TestWriteResidentHeldProbeWasm$" -test.v | tee /dev/stderr | grep -- "--- PASS: TestWriteResidentHeldProbeWasm")
    echo "STEP stamp"; go version > /b/TOOLCHAIN; echo '"$sha"' > /b/SHA' >/dev/null || die "docker run failed"
  rc=$(al 1500 docker wait "$C"); al 60 docker logs "$C" >"$RDPSS_DIR/logs/build.$INV.a$k.log" 2>&1
  python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" "$INV" "container $C $INV" "dir $S" || die "cleanup of the build container failed"
  if [ "$rc" = 0 ]; then ok=1; break; fi
  tail -5 "$RDPSS_DIR/logs/build.$INV.a$k.log" >&2
  if [ "$k" = 1 ] && build_retryable "$RDPSS_DIR/logs/build.$INV.a$k.log"; then echo "network-shaped failure: one retry" >&2; python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" "$INV" "dir $T"; continue; fi
  die "UNMEASURED: build failed (rc=$rc)"
done
[ "$ok" = 1 ] || die "UNMEASURED: build failed"
want="SHA TOOLCHAIN cleat-worker residentheld.unpatched.wasm residentheld.wasm"
got=""; extra=""
for p in "$T"/*; do f=${p##*/}; got="$got $f"; case " $want " in *" $f "*) ;; *) extra="$extra\"$f\"," ;; esac; done
for f in $want; do [ -f "$T/$f" ] || die "UNMEASURED: build left no $f (have: $got)"; done
[ "$(cat "$T/SHA")" = "$sha" ] || die "SHA stamp differs"
[ "$(shasum -a 256 <"$T/residentheld.wasm")" != "$(shasum -a 256 <"$T/residentheld.unpatched.wasm")" ] || die "patched and unpatched wasm are identical: the patch did nothing"
mv "$T" "$RDPSS_DIR/bin"
python3 -I "$here/drive.py" campaign "$RDPSS_DIR" "$sha" "$GO_ID" "$GO_RD" "$PG_ID" "$PG_RD" "[${extra%,}]" || die "campaign.json not written"
echo "BUILD OK $sha"; ls -l "$RDPSS_DIR/bin"
