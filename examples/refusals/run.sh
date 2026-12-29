#!/usr/bin/env bash
# examples/refusals/run.sh: run every refusal example and print the exact message and status each one produces.
#
#   ./run.sh                 the static entries (02-05): no database, no worker
#   ./run.sh --static        the same
#   ./run.sh --all           every entry; 01 and 06-10 start one scratch PostgreSQL container and local workers
#   ./run.sh NN [NN...]      the named entries (01..10)
#   ./run.sh --list          print the rows without running them
#
# Each row declares its command, the exit status it wants and literal fragments the output must contain. It prints the
# command, the output, `exit=N`, and one verdict line:
#
#   VERDICT <entry>/<row>: AS DOCUMENTED | NOT AS DOCUMENTED (...) | UNMEASURED (<why>) | DECLARED UNMEASURED (<why>)
#
# and at the end `RESULT: <a> as documented, <b> not as documented, <u> unmeasured, <d> declared unmeasured, of <n> rows`.
#
# Exit status:
#   0  every row did what its README says
#   1  at least one row did not (a finding about the examples or the product)
#   2  at least one row could not be measured: a missing toolchain, docker, or a failed setup step. This is a failure of the
#      check, not a finding about the tree, and it is never the same status as 0.
# A row that is DECLARED UNMEASURED (a feature that cannot exist yet, or a row with no fixture yet, with the reason given) does not change the exit status.
#
# Environment:
#   REFUSALS_BIN      a directory holding cleat, cleat-ts-check and cleat-worker. Unset: the runner builds fresh copies into a
#                     directory it creates and removes. Set: binaries found there are reused, missing ones are built there.
#   REFUSALS_PYTHON   the Python interpreter for the Python rows (3.10 or later). Unset: the first of python3.13 ... python3.
#   REFUSALS_DISK_LOW a path; if that file exists, the database rows are UNMEASURED rather than started (a machine that marks itself
#                     short of disk can point this at its marker). Less than 2 GiB free under ${TMPDIR:-/tmp} does the same.
#
# Needs: Go (and `make wasmtime-archive` once per checkout), Python 3.10+ for the Python rows, docker with a local postgres:16-alpine
# image for the database rows (nothing is pulled). No network is used and no model is called. Bash 3.2 safe (macOS).
# The row commands are single-quoted on purpose: they are expanded by the bash -c that runs them, not here. The entry_NN functions are
# called as "entry_$e".
# shellcheck disable=SC2016,SC2329
set -uo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$HERE/../.." && pwd)
ROW_TIMEOUT=60
BUILD_TIMEOUT=300
PG_IMAGE=postgres:16-alpine

LIST=0
ENTRIES=""
N_OK=0
N_BAD=0
N_UNM=0
N_DECL=0
N_ROWS=0
ENTRY_DIR=""
ENTRY_UNMEASURED=""
ROW_UNM=""
SHOW=""
STEP_SHOW=""
WORK=""
BIN=""
OWN_BIN=1
CONTAINER=""
WORKER_PIDS=""
API=""
DSN=""
PW=""
PY=""
PY_REASON=""
BUILD_REASON=""
DB_REASON=""
DB_PORT=""
API_KEY=""
WORKER_N=0

usage() {
  sed -n '2,/^# The row commands/p' "${BASH_SOURCE[0]}" | sed -e '$d' -e 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --static) ENTRIES="02 03 04 05" ;;
    --all) ENTRIES="01 02 03 04 05 06 07 08 09 10" ;;
    --list) LIST=1 ;;
    -h | --help) usage; exit 0 ;;
    0[1-9] | 10) ENTRIES="$ENTRIES $1" ;;
    *) echo "run.sh: unknown argument '$1' (see --help)" >&2; exit 2 ;;
  esac
  shift
done
[ -n "$ENTRIES" ] || ENTRIES="02 03 04 05"

# ---------------------------------------------------------------------------------------------------------------------
# lifecycle: everything the runner creates is removed on every exit path; it kills only PIDs it started.

cleanup() {
  local p
  for p in $WORKER_PIDS; do
    kill "$p" 2>/dev/null
    wait "$p" 2>/dev/null
  done
  if [ -n "$CONTAINER" ]; then
    docker rm -f -v "$CONTAINER" >/dev/null 2>&1
    if [ -z "$(docker ps -a -q --filter "name=^${CONTAINER}\$" 2>/dev/null)" ]; then
      echo "cleanup: container $CONTAINER removed (docker rm -f -v), and docker ps -a no longer lists it"
    else
      echo "cleanup: container $CONTAINER is STILL PRESENT; remove it with: docker rm -f -v $CONTAINER" >&2
    fi
  fi
  if [ -n "$WORKER_PIDS" ]; then echo "cleanup: stopped worker pid(s)$WORKER_PIDS"; fi
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    rm -rf "$WORK"
    echo "cleanup: removed the runner's scratch directory (outputs, password file${OWN_BIN:+, built binaries})"
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ "$LIST" = 0 ]; then
  WORK=$(mktemp -d "${TMPDIR:-/tmp}/cleat-refusals.XXXXXX") || { echo "run.sh: cannot create a scratch directory" >&2; exit 2; }
  chmod 700 "$WORK"
  if [ -n "${REFUSALS_BIN:-}" ]; then
    BIN=$REFUSALS_BIN
    OWN_BIN=""
    mkdir -p "$BIN"
  else
    BIN=$WORK/bin
    mkdir -p "$BIN"
  fi
  mkdir -p "$WORK/out"
fi
OUT=$WORK/out
API_KEY=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')

with_timeout() {
  local secs=$1
  shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "$secs" "$@"
  else
    perl -e 'alarm shift; exec @ARGV' "$secs" "$@"
  fi
}

# mask rewrites what must not appear in a printed line: the checkout path, the scratch path, the database password.
mask() {
  local phys
  phys=$(cd "$REPO_ROOT" && pwd -P)
  sed -e "s|$phys|<repo>|g" -e "s|$REPO_ROOT|<repo>|g" -e "s|${WORK:-/nonexistent}|<scratch>|g" \
    -e "s|${PW:-no-password-yet}|<password>|g" -e "s|$API_KEY|\$API_KEY|g"
}

# ---------------------------------------------------------------------------------------------------------------------
# rows

verdict() { # verdict ID TEXT
  echo "VERDICT $1: $2"
}

row() { # row ID WANT_EXIT CMD FRAGMENT...   (CMD runs under bash -c in ENTRY_DIR; FRAGMENTs are literal and all must appear)
  local id=$1 want=$2 cmd=$3 out rc frag missing="" total shown
  shift 3
  if [ "$LIST" = 1 ]; then
    printf '%-34s want-exit=%s  %s\n' "$id" "$want" "$cmd"
    return
  fi
  N_ROWS=$((N_ROWS + 1))
  echo
  echo "=== $id"
  if [ -n "$ENTRY_UNMEASURED" ] || [ -n "$ROW_UNM" ]; then
    local why=${ROW_UNM:-$ENTRY_UNMEASURED}
    ROW_UNM=""
    SHOW=""
    echo "\$ $cmd"
    echo "not run: $why"
    verdict "$id" "UNMEASURED ($why)"
    N_UNM=$((N_UNM + 1))
    return
  fi
  echo "\$ $cmd"
  out="$WORK/row.out"
  (cd "$ENTRY_DIR" && with_timeout "$ROW_TIMEOUT" bash -c "$cmd") >"$out" 2>&1
  rc=$?
  total=$(grep -c '' "$out")
  if [ -n "$SHOW" ]; then
    grep -E -- "$SHOW" "$out" | mask
    shown=$(grep -c -E -- "$SHOW" "$out")
    echo "(output filtered to lines matching '$SHOW': $shown of $total lines shown)"
  else
    mask <"$out"
  fi
  SHOW=""
  echo "exit=$rc"
  for frag in "$@"; do
    grep -qF -- "$frag" "$out" || missing="$missing [$frag]"
  done
  if [ "$rc" -eq 124 ] || [ "$rc" -eq 142 ]; then
    verdict "$id" "NOT AS DOCUMENTED (timed out after ${ROW_TIMEOUT}s)"
    N_BAD=$((N_BAD + 1))
  elif [ "$rc" -ne "$want" ]; then
    verdict "$id" "NOT AS DOCUMENTED (want exit=$want, got exit=$rc)"
    N_BAD=$((N_BAD + 1))
  elif [ -n "$missing" ]; then
    verdict "$id" "NOT AS DOCUMENTED (exit=$rc as wanted, but the output lacks:$missing)"
    N_BAD=$((N_BAD + 1))
  else
    verdict "$id" "AS DOCUMENTED"
    N_OK=$((N_OK + 1))
  fi
}

declared_unmeasured() { # declared_unmeasured ID WHY: a row that cannot exist yet, or has no fixture yet, with the reason
  if [ "$LIST" = 1 ]; then
    printf '%-34s DECLARED UNMEASURED  %s\n' "$1" "$2"
    return
  fi
  N_ROWS=$((N_ROWS + 1))
  N_DECL=$((N_DECL + 1))
  echo
  echo "=== $1"
  echo "not run: $2"
  verdict "$1" "DECLARED UNMEASURED ($2)"
}

step() { # step DESCRIPTION TIMEOUT CMD: a setup command; a failure makes the entry's remaining rows UNMEASURED
  local desc=$1 secs=$2 cmd=$3 out="$WORK/step.out" rc
  [ "$LIST" = 1 ] && return 0
  [ -n "$ENTRY_UNMEASURED" ] && return 1
  echo "setup: $desc"
  (cd "$ENTRY_DIR" && with_timeout "$secs" bash -c "$cmd") >"$out" 2>&1
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "setup FAILED (exit=$rc): $desc"
    tail -n 15 "$out" | mask
    ENTRY_UNMEASURED="setup step failed: $desc (exit=$rc)"
    return 1
  fi
  if [ -n "$STEP_SHOW" ]; then
    grep -E -- "$STEP_SHOW" "$out" | cut -c1-300 | mask
    STEP_SHOW=""
  fi
  return 0
}

# ---------------------------------------------------------------------------------------------------------------------
# toolchains

BUILT=" "
build_bins() { # build_bins NAME...: go build ./cmd/NAME from the repo root into $BIN
  local b
  [ "$LIST" = 1 ] && return 0
  for b in "$@"; do
    [ -n "$BUILD_REASON" ] && return 1
    case "$BUILT" in *" $b "*) continue ;; esac
    BUILT="$BUILT$b "
    if [ -x "$BIN/$b" ]; then
      echo "reusing $BIN/$b (REFUSALS_BIN is set)"
      continue
    fi
    if ! command -v go >/dev/null 2>&1; then
      BUILD_REASON="go is not on PATH"
      return 1
    fi
    if [ ! -d "$REPO_ROOT/.wasmtime" ]; then
      BUILD_REASON="the prepared wasmtime library is missing: run 'make wasmtime-archive' once in this checkout"
      return 1
    fi
    echo "building $b (timeout ${BUILD_TIMEOUT}s)"
    if ! (cd "$REPO_ROOT" && with_timeout "$BUILD_TIMEOUT" go build -o "$BIN/$b" "./cmd/$b") >"$WORK/build.$b.log" 2>&1; then
      tail -n 15 "$WORK/build.$b.log" | mask
      BUILD_REASON="go build ./cmd/$b failed"
      return 1
    fi
  done
  return 0
}

pick_python() {
  local cands c p
  if [ -n "${REFUSALS_PYTHON:-}" ]; then
    cands=$REFUSALS_PYTHON
  else
    cands="python3.13 python3.12 python3.11 python3.10 python3"
  fi
  for c in $cands; do
    p=$(command -v "$c") || continue
    if "$p" -c 'import sys; sys.exit(0 if sys.version_info >= (3, 10) else 1)' 2>/dev/null; then
      PY=$p
      echo "python: $("$PY" --version 2>&1) at $PY"
      return 0
    fi
  done
  PY_REASON="no Python 3.10 or later found (tried $cands); the SDK needs 3.10+"
  echo "python: $PY_REASON"
  return 1
}

need_py() { # call before a Python row
  if [ -z "$PY" ]; then ROW_UNM=$PY_REASON; fi
}

db_up() { # start one scratch PostgreSQL container; sets DB_REASON when it cannot
  [ -n "$DB_REASON" ] && return 1
  [ -n "$CONTAINER" ] && return 0
  local sentinel=${REFUSALS_DISK_LOW:-} name tries=0 avail
  if [ -n "$sentinel" ] && [ -e "$sentinel" ]; then
    DB_REASON="the disk-low sentinel $sentinel exists, so no scratch database was started"
    return 1
  fi
  avail=$(df -Pk "${TMPDIR:-/tmp}" | awk 'NR == 2 {print $4}')
  if [ -n "$avail" ] && [ "$avail" -lt 2097152 ]; then
    DB_REASON="less than 2 GiB free under ${TMPDIR:-/tmp} (${avail} KiB), so no scratch database was started"
    return 1
  fi
  if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
    DB_REASON="docker is not available"
    return 1
  fi
  if ! docker image inspect "$PG_IMAGE" >/dev/null 2>&1; then
    DB_REASON="the image $PG_IMAGE is not present locally (the runner never pulls)"
    return 1
  fi
  PW=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  printf 'POSTGRES_PASSWORD=%s\n' "$PW" >"$WORK/pg.env"
  chmod 600 "$WORK/pg.env"
  name="refusals-pg-${CLEW_SESSION:-x}-$$"
  # Record the name BEFORE docker run: it creates the container and then starts
  # it, so a failure at start (port allocation, disk, runtime) leaves a Created
  # container behind. With CONTAINER set, cleanup removes it on every exit path.
  CONTAINER=$name
  if ! docker run -d --pull=never --name "$name" --env-file "$WORK/pg.env" -p 127.0.0.1::5432 "$PG_IMAGE" >/dev/null 2>"$WORK/docker.err"; then
    DB_REASON="docker run failed: $(head -n 1 "$WORK/docker.err")"
    docker rm -f -v "$name" >/dev/null 2>&1
    return 1
  fi
  DB_PORT=$(docker port "$CONTAINER" 5432/tcp | head -n 1 | sed 's/.*://')
  echo "database: scratch container $CONTAINER ($PG_IMAGE) on 127.0.0.1:$DB_PORT; waiting for postgres (up to 60s)"
  while [ "$tries" -lt 60 ]; do
    if docker exec "$CONTAINER" psql -h 127.0.0.1 -U postgres -Atc 'select 1' >/dev/null 2>&1; then
      echo "database: postgres is accepting connections after ${tries}s"
      return 0
    fi
    tries=$((tries + 1))
    sleep 1
  done
  DB_REASON="postgres in $CONTAINER did not accept connections within 60s"
  return 1
}

need_db() { # need_db DBNAME [migrate]: a fresh database for one entry; sets DSN
  [ "$LIST" = 1 ] && return 0
  [ -n "$ENTRY_UNMEASURED" ] && return 1
  if ! db_up; then
    ENTRY_UNMEASURED=$DB_REASON
    echo "database: $DB_REASON"
    return 1
  fi
  if [ -z "$BIN" ] || ! build_bins cleat-worker cleat; then
    ENTRY_UNMEASURED=${BUILD_REASON:-no binaries}
    return 1
  fi
  docker exec "$CONTAINER" psql -U postgres -Atc "CREATE DATABASE $1" >/dev/null 2>&1 || {
    ENTRY_UNMEASURED="CREATE DATABASE $1 failed"
    return 1
  }
  DSN="postgres://postgres:${PW}@127.0.0.1:${DB_PORT}/$1?sslmode=disable"
  export DSN
  echo "database: fresh database $1 (DSN shown as \$DSN; the password is never printed)"
  if [ "${2:-}" = migrate ]; then
    step "migrate $1: CLEAT_DATABASE_URL=\$DSN \$WORKER --migrate-only" 120 'CLEAT_DATABASE_URL="$DSN" "$WORKER" --migrate-only'
  fi
}

start_worker() { # start_worker: a local worker on an ephemeral port against $DSN; sets API
  [ "$LIST" = 1 ] && return 0
  [ -n "$ENTRY_UNMEASURED" ] && return 1
  WORKER_N=$((WORKER_N + 1))
  local log="$WORK/worker.$WORKER_N.log" pid tries=0
  echo "setup: start a worker: CLEAT_DATABASE_URL=\$DSN \$WORKER --api-addr 127.0.0.1:0 --require-auth=false"
  CLEAT_DATABASE_URL="$DSN" "$WORKER" --api-addr 127.0.0.1:0 --require-auth=false >"$log" 2>&1 &
  pid=$!
  WORKER_PIDS="$WORKER_PIDS $pid"
  echo "setup: waiting for the worker's 'HTTP API listening' line (up to 60s)"
  while [ "$tries" -lt 120 ]; do
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "setup FAILED: the worker exited:"
      tail -n 5 "$log" | cut -c1-300 | mask
      ENTRY_UNMEASURED="the worker did not start"
      return 1
    fi
    API=$(grep 'HTTP API listening' "$log" | sed -n 's/.*"addr":"\([^"]*\)".*/\1/p' | head -n 1)
    if [ -n "$API" ] && curl -sS --max-time 2 -o /dev/null "http://$API/healthz" 2>/dev/null; then
      export API
      echo "setup: worker pid $pid is serving on $API"
      return 0
    fi
    tries=$((tries + 1))
    sleep 0.5
  done
  ENTRY_UNMEASURED="the worker did not become healthy within 60s"
  return 1
}

stop_worker() { # stop_worker: stop the worker this runner started last
  [ "$LIST" = 1 ] && return 0
  local pid
  pid=$(echo "$WORKER_PIDS" | awk '{print $NF}')
  [ -n "$pid" ] || return 0
  kill "$pid" 2>/dev/null
  wait "$pid" 2>/dev/null
  WORKER_PIDS=$(echo "$WORKER_PIDS" | awk '{$NF=""; print}')
  [ -n "$(echo "$WORKER_PIDS" | tr -d ' ')" ] || WORKER_PIDS=""
}

# ---------------------------------------------------------------------------------------------------------------------
# entries. A row's command runs in the entry's own directory, so its output carries no checkout path; $CLEAT, $TSCHECK, $WORKER, $PY,
# $REPO_ROOT, $OUT, $API, $API_KEY and $DSN are the runner's variables.

begin_entry() { # begin_entry DIR
  ENTRY_DIR=$HERE/$1
  ENTRY_UNMEASURED=""
  ROW_UNM=""
  [ "$LIST" = 1 ] && return 0
  echo
  echo "################ entry $1"
}

entry_01() {
  begin_entry 01-same-version-redeploy
  need_db refusals_01 migrate && start_worker
  step "build the two modules: same name \"greeter\", same version, one constant differs" "$BUILD_TIMEOUT" \
    '"$CLEAT" build -o "$OUT/v1a" ./testdata/go/v1a && "$CLEAT" build -o "$OUT/v1b" ./testdata/go/v1b && "$CLEAT" build -version 2 -o "$OUT/v2b" ./testdata/go/v1b'
  step "deploy build a, then start a run that parks on a durable sleep" 60 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name greeter "$OUT/v1a/v1a.wasm" && curl -sS --max-time 15 -f -o /dev/null -H "Content-Type: application/json" -d "{}" "http://$API/api/workflows/greeter/start"'
  row 01/different-bytes-under-an-open-run 1 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name greeter "$OUT/v1b/v1b.wasm"' \
    'HTTP 409' 'refusing to replace the WASM of workflow "greeter" version 1' 'run(s) are still open'
  row 01/same-name-higher-version-accepted 0 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name greeter "$OUT/v2b/v1b.wasm"' \
    'Deployed workflow "greeter" version 2'
  stop_worker
}

entry_02() {
  begin_entry 02-clock-and-random
  build_bins cleat cleat-ts-check || ENTRY_UNMEASURED=$BUILD_REASON
  row 02/go-e003-time-now 1 '"$CLEAT" vet --lang go ./testdata/go/time_now' 'E003: time.Now() returns wall-clock time'
  row 02/go-e007-math-rand 1 '"$CLEAT" vet --lang go ./testdata/go/math_rand' 'E007: math/rand default seed depends on wall-clock time'
  need_py
  row 02/py-py004-py005 1 'PYTHONPATH="$REPO_ROOT/python-sdk" "$PY" -m cleat_sdk.vet python/sleep_and_time.py' \
    'PY004: time.sleep() is not allowed' 'PY005: time.time() is not allowed'
  row 02/ts-ts001-timers 1 '"$TSCHECK" ts/timers.ts' 'TS001 setTimeout: timers are not part of this runtime'
  row 02/ts-ts002-weakref 1 '"$TSCHECK" ts/weakref.ts' 'TS002 WeakRef: exposes garbage-collection timing'
  row 02/ts-ts003-performance 1 '"$TSCHECK" ts/performance.ts' 'TS003 performance: an ambient clock'
  row 02/ts-ts006-intl 1 '"$TSCHECK" ts/intl.ts' 'TS006 Intl: locale and timezone data are host-dependent'
  row 02/ts-date-and-random-accepted 0 '"$TSCHECK" ts/date_and_random.ts' 'clean (scanned'
}

entry_03() {
  begin_entry 03-order
  build_bins cleat cleat-ts-check || ENTRY_UNMEASURED=$BUILD_REASON
  row 03/go-e001-goroutine 1 '"$CLEAT" vet --lang go ./testdata/go/goroutine' 'E001: goroutines introduce non-deterministic scheduling across replays'
  row 03/go-e001-goroutine-build-writes-nothing 1 'rm -rf "$OUT/e001" && mkdir -p "$OUT/e001" && "$CLEAT" build -o "$OUT/e001" ./testdata/go/goroutine; rc=$?; ls "$OUT/e001" | wc -l | sed "s/^ *//; s/^/files written: /"; exit $rc' \
    'E001: Workflow:9: goroutines introduce non-deterministic scheduling across replays' 'files written: 0'
  row 03/go-e021-map-iteration 1 '"$CLEAT" vet --lang go ./testdata/go/map_iteration' 'E021: non-deterministic map iteration' 'produces non-deterministic iteration order'
  row 03/ts-ts004-shared-memory 1 '"$TSCHECK" ts/shared_memory.ts' 'TS004 SharedArrayBuffer: shared memory and threads have no deterministic replay'
}

entry_04() {
  begin_entry 04-io
  build_bins cleat cleat-ts-check || ENTRY_UNMEASURED=$BUILD_REASON
  row 04/go-e005-net-http 1 '"$CLEAT" vet --lang go ./testdata/go/net_http' 'E005: direct net/http calls are non-deterministic'
  row 04/go-e010-os-file 1 '"$CLEAT" vet --lang go ./testdata/go/os_file' 'E010: os package operations (files, env, processes) differ across replays'
  row 04/ts-ts005-fetch 1 '"$TSCHECK" ts/fetch.ts' 'TS005 fetch: ambient network I/O is not recorded'
  need_py
  row 04/py-py002-open 1 'PYTHONPATH="$REPO_ROOT/python-sdk" "$PY" -m cleat_sdk.vet python/read_file.py' 'PY002'
}

entry_05() {
  begin_entry 05-no-replay-flag
  build_bins cleat || ENTRY_UNMEASURED=$BUILD_REASON
  row 05/go-is-replaying-does-not-compile 1 '"$CLEAT" vet --lang go ./testdata/go/is_replaying' 'h.IsReplaying undefined (type cleat.HostCalls has no field or method IsReplaying)'
}

entry_06() {
  begin_entry 06-admission
  need_db refusals_06 migrate && start_worker
  step "build the two modules" "$BUILD_TIMEOUT" \
    '"$CLEAT" build -o "$OUT/needs_plugin" ./testdata/go/needs_plugin && "$CLEAT" build -o "$OUT/needs_capability" ./testdata/go/needs_capability'
  row 06/plugin-name-422 1 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name needs_plugin "$OUT/needs_plugin/needs_plugin.wasm"' \
    'HTTP 422' 'plugin dependencies are not met' '"no-such-plugin"' 'allow_missing_plugins'
  row 06/plugin-name-allowed 0 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --allow-missing-plugins --name needs_plugin "$OUT/needs_plugin/needs_plugin.wasm"' \
    'Deployed workflow "needs_plugin" version 1'
  row 06/capability-422 1 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name needs_capability "$OUT/needs_capability/needs_capability.wasm"' \
    'HTTP 422' 'capability requirements are not met' '"call.cleat_fetch" (disabled-by-deployment)' 'allow_missing_capabilities'
  row 06/capability-allowed 0 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --allow-missing-capabilities --name needs_capability "$OUT/needs_capability/needs_capability.wasm"' \
    'Deployed workflow "needs_capability" version 1'
  stop_worker
}

entry_07() {
  begin_entry 07-start-input
  need_db refusals_07 migrate && start_worker
  step "build the Go module (a struct parameter)" "$BUILD_TIMEOUT" '"$CLEAT" build -o "$OUT/typed_input" ./testdata/go/typed_input'
  step "deploy it with the CLI, which sends the entry point's input schema" 60 \
    'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name typed_input "$OUT/typed_input/typed_input.wasm"'
  row 07/go-wrong-field-type-400 0 \
    'curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order\":{\"id\":\"A1\",\"quantity\":\"three\"}}}" "http://$API/api/workflows/typed_input/start"' \
    'HTTP 400' '"error":"order.quantity (type): want integer, got string"' '"field":"order.quantity"' '"rule":"type"'
  row 07/go-wrong-shape-400 0 \
    'curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order\":\"A1\"}}" "http://$API/api/workflows/typed_input/start"' \
    'HTTP 400' '"error":"order (type): want object, got string"'
  row 07/go-valid-input-accepted 0 \
    'curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order\":{\"id\":\"A1\",\"quantity\":3}}}" "http://$API/api/workflows/typed_input/start"' \
    'HTTP 201' '"status":"ready"'
  # Python: a component built by componentize-py, so it needs the pinned componentize-py on PATH next to $PY
  # (python-sdk/componentize-py-requirements.txt; scripts/install-componentize-py.sh installs it into a venv).
  local pyunm=""
  if [ "$LIST" = 0 ] && [ -z "$ENTRY_UNMEASURED" ]; then
    if [ -z "$PY" ]; then
      pyunm=$PY_REASON
    elif ! (cd "$ENTRY_DIR" && PATH="$(dirname "$PY"):$PATH" PYTHONPATH="$REPO_ROOT/python-sdk" with_timeout "$BUILD_TIMEOUT" \
      "$CLEAT" build --target python --entry python/typed_input.py:place --output "$OUT/typed_input_py.wasm") >"$WORK/py-build.out" 2>&1; then
      echo "setup FAILED: cleat build --target python (needs componentize-py 0.25.1 on PATH next to \$PY)"
      tail -n 8 "$WORK/py-build.out" | mask
      pyunm="the Python component did not build (componentize-py 0.25.1 must be on PATH next to the interpreter: bash scripts/install-componentize-py.sh in a 3.12 venv, then REFUSALS_PYTHON=<venv>/bin/python)"
    else
      echo "setup: built the Python component: PATH=<dir of \$PY>:\$PATH \"\$CLEAT\" build --target python --entry python/typed_input.py:place --output \"\$OUT/typed_input_py.wasm\""
      step "deploy the Python component" 120 \
        'env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name typed_input_py "$OUT/typed_input_py.wasm"' || pyunm=$ENTRY_UNMEASURED
      ENTRY_UNMEASURED=""
    fi
  fi
  ROW_UNM=$pyunm
  row 07/py-wrong-field-type-400 0 \
    'curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order_id\":\"A1\",\"quantity\":\"three\"}}" "http://$API/api/workflows/typed_input_py/start"' \
    'HTTP 400' '"error":"quantity (type): want integer or null, got string"' '"rule":"type"'
  ROW_UNM=$pyunm
  row 07/py-valid-input-accepted 0 \
    'curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order_id\":\"A1\",\"quantity\":3}}" "http://$API/api/workflows/typed_input_py/start"' \
    'HTTP 201' '"status":"ready"'
  declared_unmeasured 07/ts-start-input "TypeScript builds an input schema since cleat#5320 (READ: cmd/cleat/build_ts.go:186-190, cmd/cleat-worker/server.go:1391-1412); this runner has no TypeScript fixture, so no TypeScript start was measured"
  stop_worker
}

entry_08() {
  begin_entry 08-schema-behind
  need_db refusals_08
  SHOW='refusing to start'
  row 08/worker-start-on-an-unmigrated-database 1 \
    'CLEAT_DATABASE_URL="$DSN" "$WORKER" --api-addr 127.0.0.1:0 --require-auth=false' \
    'the database schema is behind this worker' 'it has never been migrated' '--migrate-only'
}

entry_09() {
  begin_entry 09-rls-bypass
  need_db refusals_09 migrate
  # Control: the same worker and the same role, with one tenant (the default one), starts.
  if [ "$LIST" = 1 ]; then
    printf '%-34s start-worker  a worker on one tenant reaches /healthz\n' 09/control-one-tenant-starts
  else
    N_ROWS=$((N_ROWS + 1))
    echo
    echo "=== 09/control-one-tenant-starts"
    echo "\$ CLEAT_DATABASE_URL=\"\$DSN\" \"\$WORKER\" --api-addr 127.0.0.1:0 --require-auth=false   (then GET /healthz)"
    if [ -n "$ENTRY_UNMEASURED" ]; then
      verdict 09/control-one-tenant-starts "UNMEASURED ($ENTRY_UNMEASURED)"
      N_UNM=$((N_UNM + 1))
    elif start_worker; then
      verdict 09/control-one-tenant-starts "AS DOCUMENTED"
      N_OK=$((N_OK + 1))
      stop_worker
    else
      verdict 09/control-one-tenant-starts "UNMEASURED ($ENTRY_UNMEASURED)"
      N_UNM=$((N_UNM + 1))
    fi
  fi
  step "create an org: \$WORKER --create-org acme" 60 'CLEAT_DATABASE_URL="$DSN" "$WORKER" --create-org acme >"$OUT/org.out"' &&
    STEP_SHOW='now holds' step "create a second tenant: \$WORKER --create-tenant first --org <the org id>" 60 \
      'org=$(sed -n "s/^Org ID: //p" "$OUT/org.out"); CLEAT_DATABASE_URL="$DSN" "$WORKER" --create-tenant first --org "$org" >"$OUT/tenant.out" 2>"$OUT/tenant.err"; rc=$?; grep -o "now holds [0-9]* tenants" "$OUT/tenant.err" | head -n 1; exit $rc'
  SHOW='refusing to start'
  row 09/two-tenants-on-a-superuser-connection 1 \
    'CLEAT_DATABASE_URL="$DSN" "$WORKER" --api-addr 127.0.0.1:0 --require-auth=false' \
    'refusing to start: this worker connects as \"postgres\", which is not subject to row-level security' 'the database holds 2 tenants' '--require-auth=false and --rls-check=off do not lift this refusal'
}

entry_10() {
  begin_entry 10-schedule
  need_db refusals_10 migrate && start_worker
  local post='curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" --data @'
  row 10/bad-cron-400 0 "${post}bodies/bad_cron.json \"http://\$API/api/schedules\"" \
    'HTTP 400' 'cron: \"not a cron\" has 3 field(s), want 5'
  row 10/bad-timezone-400 0 "${post}bodies/bad_timezone.json \"http://\$API/api/schedules\"" \
    'HTTP 400' 'cron: timezone \"Mars/Olympus\": unknown time zone Mars/Olympus'
  row 10/bad-misfire-policy-400 0 "${post}bodies/bad_misfire_policy.json \"http://\$API/api/schedules\"" \
    'HTTP 400' 'cron: misfire policy \"sometimes\": want \"catch_up\" or \"skip\"'
  row 10/valid-schedule-accepted 0 "${post}bodies/valid.json \"http://\$API/api/schedules\"" \
    'HTTP 201'
  stop_worker
}

# ---------------------------------------------------------------------------------------------------------------------

if [ "$LIST" = 0 ]; then
  echo "refusals runner: entries:$ENTRIES (repo $REPO_ROOT, scratch $WORK)" | mask
  [ -n "$OWN_BIN" ] || echo "binaries: REFUSALS_BIN=$BIN"
  build_bins cleat cleat-ts-check || echo "build: UNMEASURED ($BUILD_REASON)"
  case " $ENTRIES " in
    *" 01 "* | *" 06 "* | *" 07 "* | *" 08 "* | *" 09 "* | *" 10 "*) build_bins cleat-worker || echo "build: UNMEASURED ($BUILD_REASON)" ;;
  esac
  pick_python || true
fi
CLEAT=$BIN/cleat
TSCHECK=$BIN/cleat-ts-check
WORKER=$BIN/cleat-worker
export CLEAT TSCHECK WORKER PY REPO_ROOT OUT API_KEY

for e in $ENTRIES; do
  "entry_$e"
done

if [ "$LIST" = 1 ]; then
  exit 0
fi

echo
echo "RESULT: $N_OK as documented, $N_BAD not as documented, $N_UNM unmeasured, $N_DECL declared unmeasured, of $N_ROWS rows"
if [ "$N_BAD" -gt 0 ]; then
  exit 1
fi
if [ "$N_UNM" -gt 0 ]; then
  echo "UNMEASURED rows are a failure of the check, not a finding about the examples: see each row's reason" >&2
  exit 2
fi
exit 0
