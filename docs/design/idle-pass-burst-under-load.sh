#!/usr/bin/env bash
# cleat#4712, the burst under load: starts ONE database container for one dialect, runs
# TestTenantScaleBurstUnderLoad{Postgres,SQLServer} against it, and removes everything it made.
#
#   docs/design/idle-pass-burst-under-load.sh pg|ms <outdir> [ULOAD_* settings as VAR=value ...]
#
# Needs a Docker daemon and a prepared wasmtime library (`make wasmtime-archive`). Every object it creates
# carries the label cleat4712ul=<run>; the run id is the process id and the clock, never $RANDOM. The database
# volume is created by this run with that label and is verified fresh and run-owned before a container mounts
# it; a volume that already exists under the name is refused and never mounted or removed. Cleanup lists by
# label, removes containers only by the full 64-hex id a successful inventory returned, removes a volume only
# if its own label matches, and confirms two consecutive empty inventories. Exit 0 measured and clean, 1 the
# measurement failed, 3 cleanup could not be verified (a readiness stop: the run label is printed).
# No credential is printed: the DSN is exported to the test process only and the password is run-local.
set -uo pipefail
dialect=${1:?pg|ms}; out=${2:?outdir}; shift 2
[ -e /Users/Shared/localssd/rcownie/DISK-LOW ] && { echo "DISK-LOW is present: not starting heavy work" >&2; exit 1; }
mkdir -p "$out" || exit 1
RUN="$$-$(date +%s)"
LABEL="cleat4712ul=$RUN"
NAME="cleat4712ul-$dialect-$RUN"
VOL="cleat4712ul-vol-$dialect-$RUN"
PASS="Ul$(date +%s)x$$Aa!"
ENV_SETTINGS=("$@")
rc=0

inventory() { # prints full ids of this run's containers; fails if docker fails
  docker ps -aq --no-trunc --filter "label=$LABEL" 2>/dev/null
}
cleanup() {
  local end=$((SECONDS + 90)) empty=0 ids id
  while [ $SECONDS -lt $end ]; do
    if ids=$(inventory); then
      if [ -z "$ids" ]; then empty=$((empty + 1)); [ $empty -ge 2 ] && break; sleep 1; continue; fi
      empty=0
      for id in $ids; do
        [[ "$id" =~ ^[0-9a-f]{64}$ ]] || continue # only a complete id from a successful inventory is a target
        docker rm -f -v "$id" >/dev/null 2>&1
      done
    fi
    sleep 1
  done
  if [ $empty -lt 2 ]; then
    echo "UNRESOLVED: label $LABEL containers=$(docker ps -a --filter "label=$LABEL" --format '{{.Names}}' 2>&1 | tr '\n' ',')" >&2
    rc=3
  fi
  # the volume: only if this run created it (its label says so)
  if docker volume inspect "$VOL" >/dev/null 2>&1; then
    if [ "$(docker volume inspect -f '{{index .Labels "cleat4712ul"}}' "$VOL" 2>/dev/null)" = "$RUN" ]; then
      docker volume rm -f "$VOL" >/dev/null 2>&1 || { echo "UNRESOLVED: volume $VOL" >&2; rc=3; }
    fi
  fi
}
trap 'cleanup; exit $rc' EXIT
trap 'rc=1; exit 1' INT TERM

if docker volume inspect "$VOL" >/dev/null 2>&1; then echo "volume $VOL already exists: refusing to mount it" >&2; rc=1; exit 1; fi
docker volume create --label "$LABEL" "$VOL" >/dev/null || { rc=1; exit 1; }
[ "$(docker volume inspect -f '{{index .Labels "cleat4712ul"}}' "$VOL")" = "$RUN" ] || { echo "volume label mismatch" >&2; rc=1; exit 1; }

case $dialect in
  pg)
    docker run -d --name "$NAME" --label "$LABEL" -v "$VOL:/var/lib/postgresql/data" -e POSTGRES_PASSWORD="$PASS" \
      -p 127.0.0.1::5432 --memory 4g --cpus 4 postgres:17 -c max_connections=300 >/dev/null || { rc=1; exit 1; }
    PORT=$(docker port "$NAME" 5432 | head -1 | cut -d: -f2)
    for _ in $(seq 60); do docker exec "$NAME" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
    export CLEAT_TEST_POSTGRES="postgres://postgres:$PASS@127.0.0.1:$PORT/postgres?sslmode=disable"
    TESTRUN=TestTenantScaleBurstUnderLoadPostgres ;;
  ms)
    docker run -d --name "$NAME" --label "$LABEL" -v "$VOL:/var/opt/mssql" --platform linux/amd64 -e ACCEPT_EULA=Y \
      -e MSSQL_SA_PASSWORD="$PASS" -e MSSQL_MEMORY_LIMIT_MB="${ULOAD_MS_MEM_MB:-4000}" -p 127.0.0.1::1433 --memory "${ULOAD_MS_DOCKER_MEM:-6g}" --cpus "${ULOAD_MS_CPUS:-4}" \
      mcr.microsoft.com/mssql/server:2022-latest >/dev/null || { rc=1; exit 1; }
    PORT=$(docker port "$NAME" 1433 | head -1 | cut -d: -f2)
    for _ in $(seq 120); do docker logs "$NAME" 2>&1 | grep -q 'now ready for client connections' && break; sleep 2; done
    export CLEAT_TEST_MSSQL="sqlserver://sa:$PASS@127.0.0.1:$PORT?database=master"
    TESTRUN=TestTenantScaleBurstUnderLoadSQLServer ;;
  *) echo "dialect must be pg or ms" >&2; rc=1; exit 1 ;;
esac
[ -n "${PORT:-}" ] || { echo "no published port" >&2; rc=1; exit 1; }

env ${ENV_SETTINGS[@]+"${ENV_SETTINGS[@]}"} ULOAD_OUT="$out/rows-$dialect-$RUN.txt" ULOAD_RUN="${dialect}-$RUN" \
  go test -tags tenantscale ./cmd/cleat-worker/ -run "^$TESTRUN\$" -count=1 -v -timeout 150m >"$out/test-$dialect-$RUN.log" 2>&1
trc=$?
# never print the credential: the log is filtered before it is shown
sed -i.bak "s/$PASS/<redacted>/g" "$out/test-$dialect-$RUN.log" "$out/rows-$dialect-$RUN.txt" 2>/dev/null; rm -f "$out"/*.bak
[ $trc -eq 0 ] || { echo "test exited $trc, see $out/test-$dialect-$RUN.log" >&2; rc=1; }
echo "run=$RUN rows=$out/rows-$dialect-$RUN.txt"
exit $rc
