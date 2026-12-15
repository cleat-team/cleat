#!/usr/bin/env bash
# cleat#4426: the interrupt case, with NO real Docker. A shim `docker` on PATH keeps "containers" as files; its `exec` hangs, so a scheduled row is live (its pg is
# created and ledgered) when `run.sh --rows` is sent TERM. Asserts the lock, the ledger and the attempt record afterwards, once with a removable container and
# once with one the shim refuses to remove (the lock must then be KEPT and --force-cleanup must recover).
# shellcheck disable=SC2015   # `A && chk ok || chk bad`: chk never fails, so the A && B || C shape is the intended if/else
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); work=$(mktemp -d "${TMPDIR:-/tmp}/rdpss-int.XXXXXX") || exit 2
reap() { # kill what a test left alive: the recorded scheduler/row and the shim's blocked calls
  local l
  [ ! -f "$RDPSS_DIR/lock/kids" ] || while IFS= read -r l; do [ -n "$l" ] && kill -KILL "${l%%|*}" 2>/dev/null; done <"$RDPSS_DIR/lock/kids"
  [ ! -f "$work/sleepers" ] || { while IFS= read -r l; do [ -n "$l" ] && kill -KILL "$l" 2>/dev/null; done <"$work/sleepers"; : >"$work/sleepers"; }
  sleep 0.5
}
trap 'reap; rm -rf "$work"' EXIT
fails=0; chk() { if [ "$2" = ok ]; then echo "ok   $1"; else echo "FAIL $1"; fails=$((fails + 1)); fi; }
mkdir -p "$work/bin" "$work/fake" "$work/dir"
cat >"$work/bin/docker" <<'SHIM'
#!/usr/bin/env bash
F=$FAKE_DIR
case "$1" in
  create) name=""; run=""; prev=""
    for a in "$@"; do [ "$prev" = --name ] && name=$a; case $a in cleat.run=*) run=${a#cleat.run=} ;; esac; prev=$a; done
    echo "$run" >"$F/$name"; echo "id-$name" ;;
  start) ;;
  rm) [ -z "${FAKE_RM_FAIL:-}" ] || { echo "rm refused" >&2; exit 1; }; for a in "$@"; do rm -f "$F/$a"; done ;;
  inspect) n=${@: -1}
    if [ -e "$F/$n" ]; then case "$*" in *cleat.run*) cat "$F/$n" ;; *) echo "[]" ;; esac; else echo "Error: No such object: $n" >&2; exit 1; fi ;;
  system) echo "2026-12-15T05:00:00.000000000Z" ;;
  ps|stats) ;;
  events|exec) echo $$ >>"$F/../sleepers"; exec sleep 600 ;;
  *) echo "shim: unhandled $*" >&2; exit 1 ;;
esac
SHIM
chmod +x "$work/bin/docker"
cat >"$work/dir/campaign.json" <<EOF2
{"built_sha":"s","worker_sha256":"w","wasm_sha256":"p","wasm_unpatched_sha256":"u","go_image_id":"sha256:g","go_image_repodigest":"g","pg_image_id":"sha256:p","pg_image_repodigest":"p","L_MIB":2304,"SOFT_MIB":1844,"ROW_LIMIT_MIB":2816,"PREFLIGHT_MEM_MIB":4660,"toolchain":"t","bin_extra":[]}
EOF2
export PATH="$work/bin:$PATH" FAKE_DIR="$work/fake" RDPSS_DIR="$work/dir" RDPSS_DISK_LOW_FLAG="$work/no-such-flag" CLEW_SESSION=itest RDPSS_START_CUTOFF_EPOCH=$(( $(date +%s) + 3600 ))
ledger_clean() { ! find "$RDPSS_DIR/ledger" -type f -size +0c 2>/dev/null | grep -q .; }

run_case() { # $1 label, $2 remove-fails (1/"")
  rm -rf "$work/fake"/* "$RDPSS_DIR/ledger" "$RDPSS_DIR/lock" "$RDPSS_DIR/attempts.jsonl"
  [ -z "$2" ] || export FAKE_RM_FAIL=1; [ -n "$2" ] || unset FAKE_RM_FAIL
  "$here/run.sh" --rows >"$work/out.$1" 2>&1 & sh=$!
  for _ in $(seq 1 100); do [ -n "$(ls "$work/fake" 2>/dev/null)" ] && break; sleep 0.2; done
  [ -n "$(ls "$work/fake")" ] && chk "$1: a row is live (a container exists) when TERM is sent" ok || chk "$1: a row is live when TERM is sent" bad
  sleep 1; kill -TERM "$sh"; wait "$sh"; rc=$?
  echo "$rc" >"$work/rc"
}
run_case term ""; rc=$(cat "$work/rc")
[ "$rc" = 143 ] && chk "term: exit 143" ok || chk "term: exit 143 (got $rc)" bad
[ -z "$(ls "$work/fake")" ] && chk "term: no container remains" ok || chk "term: no container remains" bad
ledger_clean && chk "term: the ledger is empty" ok || chk "term: the ledger is empty" bad
[ ! -e "$RDPSS_DIR/lock" ] && chk "term: the lock is released" ok || chk "term: the lock is released" bad
grep -q '"state":"classified"' "$RDPSS_DIR/attempts.jsonl" && grep -q '"kind":"interrupted"' "$RDPSS_DIR/attempts.jsonl" && chk "term: the attempt is recorded as interrupted" ok || chk "term: the attempt is recorded as interrupted" bad

run_case stuck 1; rc=$(cat "$work/rc")
[ "$rc" = 2 ] && chk "stuck: exit 2" ok || chk "stuck: exit 2 (got $rc)" bad
[ -n "$(ls "$work/fake")" ] && chk "stuck: the container the shim would not remove is still recorded" ok || chk "stuck: container remains" bad
[ -d "$RDPSS_DIR/lock" ] && chk "stuck: the lock is KEPT" ok || chk "stuck: the lock is KEPT" bad
"$here/run.sh" --rows >"$work/out.next" 2>&1; rc=$?
[ "$rc" != 0 ] && grep -q "STALE LOCK" "$work/out.next" && chk "stuck: a later --rows is refused by the stale lock" ok || chk "stuck: a later --rows is refused (rc=$rc)" bad
unset FAKE_RM_FAIL
"$here/run.sh" --force-cleanup >"$work/out.fc" 2>&1; rc=$?
[ "$rc" = 0 ] && [ -z "$(ls "$work/fake")" ] && [ ! -e "$RDPSS_DIR/lock" ] && ledger_clean && chk "stuck: --force-cleanup recovers" ok || chk "stuck: --force-cleanup recovers (rc=$rc)" bad

# SIGKILL of the shell: the scheduler and the active row survive it, so the lock must stay live and --force-cleanup must refuse until they are gone
rm -rf "$work/fake"/* "$RDPSS_DIR/ledger" "$RDPSS_DIR/lock" "$RDPSS_DIR/attempts.jsonl"; unset FAKE_RM_FAIL
"$here/run.sh" --rows >"$work/out.kill" 2>&1 & sh=$!
for _ in $(seq 1 100); do [ -n "$(ls "$work/fake" 2>/dev/null)" ] && break; sleep 0.2; done
sleep 1; kill -KILL "$sh"; wait "$sh" 2>/dev/null
live=""; while IFS= read -r l; do [ -n "$l" ] && kill -0 "${l%%|*}" 2>/dev/null && live="$live ${l%%|*}"; done <"$RDPSS_DIR/lock/kids"
[ -n "$live" ] && chk "kill: the scheduler or row outlived the killed shell (so the case means something)" ok || chk "kill: a recorded process outlived the shell" bad
"$here/run.sh" --force-cleanup >"$work/out.fk1" 2>&1; rc=$?
[ "$rc" != 0 ] && grep -q "LOCKED" "$work/out.fk1" && chk "kill: --force-cleanup refuses while they live" ok || chk "kill: --force-cleanup refuses while they live (rc=$rc)" bad
"$here/run.sh" --cleanup >"$work/out.c1" 2>&1; rc=$?
[ "$rc" != 0 ] && grep -q "LOCKED" "$work/out.c1" && chk "kill: --cleanup refuses while they live" ok || chk "kill: --cleanup refuses while they live (rc=$rc)" bad
[ -n "$(ls "$work/fake")" ] && [ -d "$RDPSS_DIR/lock" ] && chk "kill: the container and the lock were not touched" ok || chk "kill: the container and the lock were not touched" bad
reap
"$here/run.sh" --cleanup >"$work/out.c2" 2>&1; rc=$?
[ "$rc" != 0 ] && grep -q "STALE LOCK" "$work/out.c2" && chk "kill: with every process gone the lock is stale" ok || chk "kill: with every process gone the lock is stale (rc=$rc)" bad
"$here/run.sh" --force-cleanup >"$work/out.fk2" 2>&1; rc=$?
[ "$rc" = 0 ] && [ -z "$(ls "$work/fake")" ] && [ ! -e "$RDPSS_DIR/lock" ] && ledger_clean && chk "kill: --force-cleanup then recovers" ok || chk "kill: --force-cleanup then recovers (rc=$rc)" bad
echo "interrupt_test: $([ $fails = 0 ] && echo all passed || echo "$fails FAILED")"; exit $((fails > 0))
