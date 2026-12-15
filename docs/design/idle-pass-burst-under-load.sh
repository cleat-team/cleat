#!/usr/bin/env bash
# cleat#4712, the burst under load: starts ONE database container for one dialect, runs
# TestTenantScaleBurstUnderLoad{Postgres,SQLServer} against it, and removes everything it made.
#
#   docs/design/idle-pass-burst-under-load.sh pg|ms <outdir> [ULOAD_<NAME>=value ...]
#
# Needs a Docker daemon and a prepared wasmtime library (`make wasmtime-archive`). If $ULOAD_DISK_MARKER names
# a file that exists (a host's low-disk marker), the script refuses to start. Only ULOAD_<NAME>=value settings are accepted; anything else is refused, so a
# caller cannot point the measurement at another server. ULOAD_ALLOW_DIRTY=1 lets a run proceed on a dirty
# source tree; the rows then say dirty=1.
#
# Every object it creates carries the label cleat4712ul=<run>; the run id is the process id and the clock,
# never $RANDOM. The database volume is created by this run: absence of the name is established by a
# SUCCESSFUL inventory before the create, and ownership by the run label after it. A volume that already
# exists under the name is refused and never mounted or removed. Every docker call is bounded (TERM, then
# KILL after a grace), and cleanup runs under one absolute deadline. Cleanup removes containers only by the
# full 64-hex id a successful label inventory returned, removes the volume only from a successful label
# inventory of a volume this run created, and confirms two consecutive empty inventories.
#
# A failed or timed-out `docker run` / `docker volume create` is AMBIGUOUS (the daemon may still create the
# object later): no pre-create failure is treated as a settled refusal, so such a run exits 3 even when both
# inventories are empty.
#
# A `kill` of this script alone is handled only when `go test` is not the foreground child: while the test runs,
# the trap is deferred until it ends (up to its 150 m timeout). SIGKILL cannot be handled at all; in either case
# the label printed at the start finds anything left behind (`docker ps -a --filter label=cleat4712ul=<run>`).
# ULOAD_DOCKER_LIMIT (default 10) and ULOAD_CLEANUP_LIMIT (default 90) are the per-call and cleanup seconds,
# overridable so the self-test can reach the timeout paths.
#
# Exit 0 measured and clean; 1 the measurement failed; 2 a precondition could not be established (usage,
# source provenance); 3 cleanup could not be verified or a create was ambiguous (a readiness stop: the run
# label is printed). Raw logs live in a private temporary directory owned by this run; only the sanitized
# copies are written to <outdir>, and no other file there is touched. No credential is printed.
set -uo pipefail
dialect=${1:?pg|ms}; out=${2:?outdir}; shift 2
export GIT_OPTIONAL_LOCKS=0
# every git read below is about the checkout this script lives in, never one a caller's environment names
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE GIT_CEILING_DIRECTORIES
DLIM=${ULOAD_DOCKER_LIMIT:-10}; CLIM=${ULOAD_CLEANUP_LIMIT:-90}

[ -n "${ULOAD_DISK_MARKER:-}" ] && [ -e "$ULOAD_DISK_MARKER" ] && { echo "disk marker $ULOAD_DISK_MARKER is present: not starting heavy work" >&2; exit 1; }
case $dialect in pg|ms) ;; *) echo "dialect must be pg or ms" >&2; exit 2 ;; esac

ENV_SETTINGS=(); ALLOW_DIRTY=0
for a in "$@"; do
  if [[ "$a" =~ ^ULOAD_[A-Z0-9_]+=.*$ ]] && [[ "$a" != ULOAD_OUT=* && "$a" != ULOAD_RUN=* ]]; then
    [ "$a" = "ULOAD_ALLOW_DIRTY=1" ] && ALLOW_DIRTY=1
    ENV_SETTINGS+=("$a")
  else
    echo "refused setting (only ULOAD_<NAME>=value, not ULOAD_OUT/ULOAD_RUN): ${a%%=*}" >&2; exit 2
  fi
done

mkdir -p "$out" || exit 1
TMP=$(mktemp -d "${TMPDIR:-/tmp}/uload.XXXXXX") || exit 1
RUN="$$-$(date +%s)"
LABEL="cleat4712ul=$RUN"
NAME="cleat4712ul-$dialect-$RUN"
VOL="cleat4712ul-vol-$dialect-$RUN"
PASS="Ul$(date +%s)x$$Aa!"
rc=0; OWNED=0; AMBIG=0; STARTED=0; CUR_P=
END=$(( $(date +%s) + 100000 )) # replaced by the cleanup deadline when cleanup starts

# run_bounded SECS cmd...: TERM at SECS, KILL two seconds later. Output goes where the caller redirects it.
# The watcher traps TERM and kills its own sleep, so no sleep outlives the call and holds a capture pipe open.
run_bounded() {
  local secs=$1; shift
  "$@" & local p=$!; CUR_P=$p
  ( local sp=; trap '[ -n "$sp" ] && kill "$sp" 2>/dev/null; exit 0' TERM
    sleep "$secs" & sp=$!; wait "$sp"; kill -TERM "$p" 2>/dev/null
    sleep 2 & sp=$!; wait "$sp"; kill -KILL "$p" 2>/dev/null ) & local w=$!
  wait "$p"; local r=$?; CUR_P=
  kill -TERM "$w" 2>/dev/null; wait "$w" 2>/dev/null
  return $r
}
# left SECONDS_WANTED: the smaller of that and what the absolute deadline still allows after the 2 s kill grace
left() { local r=$(( END - $(date +%s) - 2 )); [ "$r" -gt "$1" ] && r=$1; echo "$r"; }
inv_containers() { local l; l=$(left "$DLIM"); [ "$l" -ge 1 ] || return 1; run_bounded "$l" docker ps -aq --no-trunc --filter "label=$LABEL" 2>/dev/null; }
inv_volumes() { local l; l=$(left "$DLIM"); [ "$l" -ge 1 ] || return 1; run_bounded "$l" docker volume ls -q --filter "label=$LABEL" 2>/dev/null; }

cleanup() {
  [ $STARTED -eq 1 ] || { rm -rf "$TMP"; return; } # nothing was created: a precondition failure needs no inventory
  # an INT/TERM may have interrupted a create client that is still alive: it is ambiguous, and it must be gone
  # before the first inventory
  if [ -n "$CUR_P" ] && kill -0 "$CUR_P" 2>/dev/null; then
    AMBIG=1; kill -TERM "$CUR_P" 2>/dev/null; sleep 1; kill -KILL "$CUR_P" 2>/dev/null; wait "$CUR_P" 2>/dev/null
  fi
  END=$(( $(date +%s) + CLIM ))
  local empty=0 ids id l s
  while [ $(( END - $(date +%s) )) -gt 1 ]; do
    if ids=$(inv_containers); then
      if [ -z "$ids" ]; then
        empty=$((empty + 1)); [ $empty -ge 2 ] && break
      else
        empty=0
        for id in $ids; do
          [[ "$id" =~ ^[0-9a-f]{64}$ ]] || continue # only a complete id from a successful inventory is a target
          l=$(left "$DLIM"); [ "$l" -ge 1 ] && run_bounded "$l" docker rm -f -v "$id" >/dev/null 2>&1
        done
      fi
    else
      empty=0
    fi
    s=$(( END - $(date +%s) - 1 )); [ "$s" -gt 2 ] && s=2
    [ "$s" -ge 1 ] && sleep "$s"
  done
  local unresolved=0
  [ $empty -lt 2 ] && unresolved=1
  # the volume: only one this run created (OWNED), or one an ambiguous create may still bring into being
  # (AMBIG), and only when a successful label inventory lists it
  if [ $OWNED -eq 1 ] || [ $AMBIG -eq 1 ]; then
    local vols
    if vols=$(inv_volumes); then
      if printf '%s\n' "$vols" | grep -qx "$VOL"; then
        l=$(left "$DLIM"); [ "$l" -ge 1 ] && run_bounded "$l" docker volume rm -f "$VOL" >/dev/null 2>&1
        if vols=$(inv_volumes) && ! printf '%s\n' "$vols" | grep -qx "$VOL"; then :; else unresolved=1; echo "UNRESOLVED: volume $VOL" >&2; fi
      fi
    else
      unresolved=1; echo "UNRESOLVED: volume inventory failed for $VOL" >&2
    fi
  fi
  if [ $unresolved -eq 1 ] || [ $AMBIG -eq 1 ]; then
    local names=""
    END=$(( $(date +%s) + 12 )) # a short reserved window for the diagnostic even when the main deadline is spent
    l=$(left 5); [ "$l" -ge 1 ] && names=$(run_bounded "$l" docker ps -a --filter "label=$LABEL" --format '{{.Names}}' 2>&1 | tr '\n' ',')
    echo "UNRESOLVED: label $LABEL containers=$names ambiguous_create=$AMBIG" >&2
    rc=3
  fi
  rm -rf "$TMP"
}
trap 'cleanup; exit $rc' EXIT
trap 'rc=1; exit 1' INT TERM

# ---- provenance: what source this run measures ----
HEAD0=$(git rev-parse HEAD 2>/dev/null) || { echo "UNMEASURED: cannot read HEAD" >&2; rc=2; exit 2; }
src_state() { # path-scoped to everything that builds the binary (docs/ is outside it), untracked included
  git status --porcelain --untracked-files=all -- . ':(exclude)docs' || return 1
}
flags=$(git ls-files -v 2>/dev/null) || { echo "UNMEASURED: cannot enumerate index flags" >&2; rc=2; exit 2; }
if printf '%s\n' "$flags" | grep -E '^[a-zS] ' | grep -v ' docs/' | grep -q .; then
  echo "refused: a tracked source path carries assume-unchanged/skip-worktree, so a clean status proves nothing" >&2; rc=2; exit 2
fi
STATE0=$(src_state) || { echo "UNMEASURED: cannot read source status" >&2; rc=2; exit 2; }
DIRTY=0; [ -n "$STATE0" ] && DIRTY=1
if [ $DIRTY -eq 1 ] && [ $ALLOW_DIRTY -ne 1 ]; then
  echo "refused: source tree is not clean (set ULOAD_ALLOW_DIRTY=1 to measure it anyway; rows then say dirty=1)" >&2; rc=2; exit 2
fi
HASH0=$(printf '%s' "$STATE0" | shasum | cut -c1-12)

# ---- the volume: absence by a successful inventory, then create, then ownership ----
STARTED=1 # from here on a create may have happened or may still happen: cleanup must reconcile
if ! run_bounded 15 docker volume ls -q --filter "name=^${VOL}\$" >"$TMP/vol0" 2>/dev/null; then
  echo "UNMEASURED: cannot establish that volume $VOL is absent" >&2; rc=2; exit 2
fi
if [ -s "$TMP/vol0" ]; then echo "volume $VOL already exists: refusing to mount it" >&2; rc=1; exit 1; fi
if ! run_bounded 30 docker volume create --label "$LABEL" "$VOL" >/dev/null 2>&1; then
  AMBIG=1; echo "volume create failed or timed out: ambiguous, the daemon may still create it" >&2; rc=3; exit 3
fi
OWNED=1 # the create succeeded: cleanup removes the volume if a label inventory lists it, whatever the inspect says
if [ "$(run_bounded 15 docker volume inspect -f '{{index .Labels "cleat4712ul"}}' "$VOL" 2>/dev/null)" = "$RUN" ]; then
  :
else
  echo "volume $VOL does not carry this run's label: refusing to mount it" >&2; rc=1; exit 1
fi

case $dialect in
  pg)
    run_bounded 120 docker run -d --name "$NAME" --label "$LABEL" -v "$VOL:/var/lib/postgresql/data" -e POSTGRES_PASSWORD="$PASS" \
      -p 127.0.0.1::5432 --memory 4g --cpus 4 postgres:17 -c max_connections=300 >/dev/null 2>&1 || { AMBIG=1; echo "docker run failed or timed out: ambiguous" >&2; rc=3; exit 3; }
    PORT=$(run_bounded 15 docker port "$NAME" 5432 2>/dev/null | head -1 | cut -d: -f2)
    for _ in $(seq 60); do run_bounded 15 docker exec "$NAME" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
    DSN_ENV="CLEAT_TEST_POSTGRES=postgres://postgres:$PASS@127.0.0.1:$PORT/postgres?sslmode=disable"
    TESTRUN=TestTenantScaleBurstUnderLoadPostgres ;;
  ms)
    run_bounded 120 docker run -d --name "$NAME" --label "$LABEL" -v "$VOL:/var/opt/mssql" --platform linux/amd64 -e ACCEPT_EULA=Y \
      -e MSSQL_SA_PASSWORD="$PASS" -e MSSQL_MEMORY_LIMIT_MB="${ULOAD_MS_MEM_MB:-4000}" -p 127.0.0.1::1433 --memory "${ULOAD_MS_DOCKER_MEM:-6g}" --cpus "${ULOAD_MS_CPUS:-4}" \
      mcr.microsoft.com/mssql/server:2022-latest >/dev/null 2>&1 || { AMBIG=1; echo "docker run failed or timed out: ambiguous" >&2; rc=3; exit 3; }
    PORT=$(run_bounded 15 docker port "$NAME" 1433 2>/dev/null | head -1 | cut -d: -f2)
    for _ in $(seq 120); do run_bounded 15 docker logs "$NAME" 2>&1 | grep -q 'now ready for client connections' && break; sleep 2; done
    DSN_ENV="CLEAT_TEST_MSSQL=sqlserver://sa:$PASS@127.0.0.1:$PORT?database=master"
    TESTRUN=TestTenantScaleBurstUnderLoadSQLServer ;;
esac
[ -n "${PORT:-}" ] || { echo "no published port" >&2; rc=1; exit 1; }

# The test sees exactly one database DSN, the one for this run's container: the other dialects' variables
# are removed from its environment and the caller's settings cannot name a DSN.
env -u CLEAT_TEST_POSTGRES -u CLEAT_TEST_MYSQL -u CLEAT_TEST_MSSQL ${ENV_SETTINGS[@]+"${ENV_SETTINGS[@]}"} \
  "$DSN_ENV" ULOAD_OUT="$TMP/rows.txt" ULOAD_RUN="${dialect}-$RUN" \
  go test -tags tenantscale ./cmd/cleat-worker/ -run "^$TESTRUN\$" -count=1 -v -timeout 150m >"$TMP/test.log" 2>&1
trc=$?

HEAD1=$(git rev-parse HEAD 2>/dev/null); STATE1=$(src_state 2>/dev/null); HASH1=$(printf '%s' "$STATE1" | shasum | cut -c1-12)
if [ "$HEAD0" != "$HEAD1" ] || [ "$HASH0" != "$HASH1" ]; then
  echo "source changed during the run: rows do not establish what code produced them" >&2; rc=1
fi
# publish only sanitized output: the credential is removed before anything reaches <outdir>
pub=0
{ echo "provenance run=$RUN head=$HEAD0 dirty=$DIRTY src_status_hash=$HASH0 head_after=$HEAD1 src_status_hash_after=$HASH1 rc_test=$trc"
  [ -f "$TMP/rows.txt" ] && cat "$TMP/rows.txt"; } | sed "s/$PASS/<redacted>/g" >"$TMP/pub-rows" || pub=1
sed "s/$PASS/<redacted>/g" "$TMP/test.log" >"$TMP/pub-log" || pub=1
# never overwrite an existing file; a failed write fails the run
if [ -e "$out/rows-$dialect-$RUN.txt" ] || [ -e "$out/test-$dialect-$RUN.log" ]; then pub=1
else cp "$TMP/pub-rows" "$out/rows-$dialect-$RUN.txt" && cp "$TMP/pub-log" "$out/test-$dialect-$RUN.log" || pub=1; fi
[ $pub -eq 0 ] || { echo "publishing rows/log to $out failed or would overwrite: not published" >&2; rc=1; }
[ $trc -eq 0 ] || { echo "test exited $trc, see $out/test-$dialect-$RUN.log" >&2; rc=1; }
echo "run=$RUN rows=$out/rows-$dialect-$RUN.txt"
exit $rc
