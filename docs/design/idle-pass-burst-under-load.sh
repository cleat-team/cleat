#!/usr/bin/env bash
# cleat#4712, the burst under load: starts ONE database container for one dialect, runs
# TestTenantScaleBurstUnderLoad{Postgres,SQLServer} against it, and removes everything it made.
#
#   test ! -e "${ULOAD_DISK_MARKER:?set it to the shared host low-disk marker path}" && make wasmtime-archive      # once per checkout
#   docs/design/idle-pass-burst-under-load.sh pg|ms <outdir> [ULOAD_<NAME>=value ...]
#
# Needs a Docker daemon and a prepared wasmtime library. The shared host's low-disk marker
# ($ULOAD_DISK_MARKER, which defaults to that host's marker path) is checked FIRST, always: if it exists
# the script exits 1 before any build or Docker call. Only ULOAD_<NAME>=value settings are accepted; anything
# else is refused, so a caller cannot point the measurement at another server. ULOAD_ALLOW_DIRTY=1 lets a run
# proceed on a dirty source tree or a script that differs from the committed one; the rows then say dirty=1.
#
# Every object it creates carries the label cleat4712ul=<run>; the run id is the process id and the clock,
# never $RANDOM. The database directory is a daemon-generated ANONYMOUS volume, so its name cannot collide
# with anything: the container is created (not started) with a volume-label, and before it starts the script
# verifies, while the container is pinned, that the container's one volume mount is that volume, that the
# volume carries this run's label, and that no other container uses it. Only then is `docker rm -f -v` ever
# issued, and only for that container; anything unverified is removed without -v and its volume is named
# in the unresolved handoff (exit 3), never deleted. Containers are created by the image ID resolved (and
# recorded) first, never by a mutable tag.
#
# Every docker call is bounded (TERM, then KILL after a grace) and joined before the next step, so no create
# client outlives its call. Setup, the test, cleanup and the diagnostic readback share ONE absolute deadline
# (ULOAD_TOTAL_LIMIT seconds, default 12600): the test is given only what is left after the cleanup reserve
# (ULOAD_CLEANUP_LIMIT, default 90) and a 12 s diagnostic reserve, and cleanup never starts a fresh deadline.
# A TERM or INT only sets a flag while a docker call is in flight, and is acted on when it returns; while the
# compile or the test runs it stops the command group, including descendants that stay in it. SIGKILL cannot be handled: the label printed at the start finds
# anything left behind (`docker ps -a --filter label=cleat4712ul=<run>`).
#
# A failed or timed-out `docker create` is AMBIGUOUS (the daemon may still create the object later): no
# failure is treated as a settled refusal, so such a run exits 3 even when both inventories are empty.
#
# Provenance fails closed. The test binary is compiled ONCE (`go test -c`) and then run, so what is measured is
# what was fingerprinted. The fingerprint is HEAD, the porcelain status, a hash of the content of every
# build input (`git diff HEAD` plus the bytes of every untracked file, outside docs/), the content hash of every file in the
# generated .wasmtime directory, and the blob hash of this script against HEAD's. It is read before the compile,
# after it and after the run, and every read's exit status is checked: a read that fails is UNMEASURED (exit 2),
# never an empty fingerprint. The index-flag refusal (assume-unchanged / skip-worktree) runs before and after.
# Residual: an edit made and reverted entirely inside the compile window is not seen. Descendants
# that leave the command group are outside the watchdog's coverage.
#
# Exit 0 measured and clean; 1 the measurement failed; 2 a precondition could not be established (usage,
# provenance); 3 cleanup could not be verified or a create was ambiguous (a readiness stop: the run label is
# printed). Raw logs live in a private temporary directory owned by this run; sanitized copies are created
# in <outdir> exclusively (an existing file or symlink there is never written through), and only after the
# sanitizer succeeded; paths are announced only once published. No credential is printed.
set -uo pipefail
dialect=${1:?pg|ms}; out=${2:?outdir}; shift 2
export GIT_OPTIONAL_LOCKS=0
# every git read below is about the checkout this script lives in, never one a caller's environment names
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE GIT_CEILING_DIRECTORIES

MARKER=${ULOAD_DISK_MARKER:-/Users/Shared/localssd/rcownie/DISK-LOW}
[ -e "$MARKER" ] && { echo "disk marker $MARKER is present: not starting any build or Docker work" >&2; exit 1; }
case $dialect in pg|ms) ;; *) echo "dialect must be pg or ms" >&2; exit 2 ;; esac

DLIM=${ULOAD_DOCKER_LIMIT:-10}; CLIM=${ULOAD_CLEANUP_LIMIT:-90}; DIAG=12
BLIM=${ULOAD_BUILD_LIMIT:-2400}
START=$(date +%s); CEND=$(( START + ${ULOAD_TOTAL_LIMIT:-12600} ))
END=$(( CEND - CLIM - DIAG )) # the end of setup and the test; cleanup moves it

ENV_SETTINGS=(); ALLOW_DIRTY=0
for a in "$@"; do
  if [[ "$a" =~ ^ULOAD_[A-Z0-9_]+=.*$ ]] && [[ "$a" != ULOAD_OUT=* && "$a" != ULOAD_RUN=* ]]; then
    [ "$a" = "ULOAD_ALLOW_DIRTY=1" ] && ALLOW_DIRTY=1
    ENV_SETTINGS+=("$a")
  else
    echo "refused setting (only ULOAD_<NAME>=value, not ULOAD_OUT/ULOAD_RUN): ${a%%=*}" >&2; exit 2
  fi
done

SELF_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) || exit 2
SELF_REL=docs/design/$(basename "${BASH_SOURCE[0]}")
ROOT=$(cd "$SELF_DIR/../.." && pwd -P) || exit 2
mkdir -p "$out" || exit 1
out=$(cd "$out" && pwd -P) || exit 1
cd "$ROOT" || exit 2
TMP=$(mktemp -d "${TMPDIR:-/tmp}/uload.XXXXXX") || exit 1
RUN="$$-$(date +%s)"
LABEL="cleat4712ul=$RUN"
NAME="cleat4712ul-$dialect-$RUN"
PASS="Ul$(date +%s)x$$Aa!"
rc=0; AMBIG=0; STARTED=0; CANCEL=; GOT_SIG=0
CID=; VNAME=; VOLOK=0; IMGID=

# A signal only sets a flag except during an interruptible call. Publish the request path
# before forking so a signal during launch does not need the supervisor's PID.
# shellcheck disable=SC2329 # invoked by trap
on_sig() {
  GOT_SIG=1
  if [ -n "$CANCEL" ]; then : >"$CANCEL"; fi
}
trap on_sig INT TERM
check_sig() { [ "$GOT_SIG" -eq 1 ] && { echo "interrupted" >&2; rc=1; exit 1; }; return 0; }

PERL_SUPPORT=('-MPOSIX=setpgid,WNOHANG' '-MTime::HiRes=clock_gettime,CLOCK_MONOTONIC,time,sleep')
if ! perl "${PERL_SUPPORT[@]}" -e 'clock_gettime(CLOCK_MONOTONIC)' >/dev/null 2>&1; then
  echo "UNMEASURED: Perl with POSIX and a high-resolution monotonic clock is required" >&2
  rm -rf "$TMP"
  exit 2
fi

# Keep the watchdog outside the command group. The command waits for release so that
# cancellation before registration cannot escape as an untracked exec.
IFS= read -r -d '' SUPERVISOR <<'PERL'
use strict;
use warnings;
my ($dir, $failed, $secs, $end, @cmd) = @ARGV;
$SIG{INT} = $SIG{TERM} = $SIG{PIPE} = 'IGNORE';
sub now { clock_gettime(CLOCK_MONOTONIC) }
my $start = now();
my $hard = $start + $end - time();
$hard = $start + $secs + 2 if $hard > $start + $secs + 2;
my $cutoff = $hard - 2;
sub cancelled { -e "$dir/cancel" }
sub unresolved {
    open my $flag, '>', $failed or die "cannot record unresolved watchdog: $!";
    close $flag;
    warn "UNRESOLVED: command group teardown could not be verified\n";
    return 125;
}

sub supervise {
    return 124 if cancelled() || now() >= $cutoff;
    pipe(my $ready, my $ack) or return 125;
    pipe(my $gate, my $release) or return 125;
    my $pid = fork();
    return 125 unless defined $pid;
    if (!$pid) {
        close $ready;
        close $release;
        defined(setpgid(0, 0)) or POSIX::_exit(125);
        syswrite($ack, "R") == 1 or POSIX::_exit(125);
        close $ack;
        my $token;
        sysread($gate, $token, 1) == 1 && $token eq 'G' && !cancelled()
            or POSIX::_exit(124);
        close $gate;
        $SIG{INT} = $SIG{TERM} = $SIG{PIPE} = 'DEFAULT';
        { exec { $cmd[0] } @cmd; }
        warn "cannot exec bounded command: $!\n";
        POSIX::_exit(126);
    }
    close $ack;
    close $gate;
    my ($registered, $timed_out, $status, $kill_at, $killed);
    my $reader = '';
    vec($reader, fileno($ready), 1) = 1;
    while (!cancelled() && now() < $cutoff) {
        my $fds = $reader;
        next unless select($fds, undef, undef, 0.01) > 0;
        my $token;
        $registered = sysread($ready, $token, 1) == 1
            && $token eq 'R' && getpgrp($pid) == $pid;
        last;
    }
    close $ready;
    $timed_out = cancelled() || now() >= $cutoff;
    my $released = $registered && !$timed_out && syswrite($release, 'G') == 1;
    close $release;
    # A holder without release cannot have descendants. Kill by PID if its group
    # was never verified, including when cancelled while it was still setting up.
    if (!$released) {
        kill 'KILL', $pid;
        $killed = 1;
    }
    while (1) {
        if (!defined $status) {
            my $waited = waitpid($pid, WNOHANG);
            $status = $? if $waited == $pid;
            return unresolved() if $waited < 0 && !$!{EINTR};
        }
        my $alive = $registered && (kill(0, -$pid) || $!{EPERM});
        last if defined $status && !$alive;
        my $now = now();
        if (!$killed && !defined $kill_at && (cancelled() || $now >= $cutoff || defined $status)) {
            $timed_out = 1 if cancelled() || $now >= $cutoff;
            kill 'TERM', -$pid;
            $kill_at = $now + 1.9;
            $kill_at = $hard - 0.1 if $kill_at > $hard - 0.1;
        }
        if (defined $kill_at && !$killed && $now >= $kill_at) {
            kill 'KILL', -$pid;
            $killed = 1;
        }
        return unresolved() if $now >= $hard;
        sleep 0.01;
    }
    return 124 if $timed_out;
    return 125 unless $released;
    return ($status & 127) ? 128 + ($status & 127) : $status >> 8;
}

my $result = supervise();
open my $status, '>', "$dir/status" or die "cannot record bounded status: $!";
print {$status} "$result\n";
close $status or die "cannot close bounded status: $!";
exit $result;
PERL

# run_bounded [-i] SECS cmd...: collect the supervisor's status even if a trap
# interrupts wait concurrently with exit. The status file lives until the join.
run_bounded() {
  local intr=0 secs state p r
  [ "$1" = -i ] && { intr=1; shift; }
  secs=$1; shift
  state=$(mktemp -d "$TMP/call.XXXXXX") || return 125
  if [ "$intr" -eq 1 ]; then
    CANCEL=$state/cancel
    [ "$GOT_SIG" -eq 1 ] && : >"$CANCEL"
  fi
  perl "${PERL_SUPPORT[@]}" -e "$SUPERVISOR" -- "$state" "$TMP/unresolved-supervisor" "$secs" "$END" "$@" &
  p=$!
  wait "$p"; r=$?
  while [ "$r" -gt 128 ] && kill -0 "$p" 2>/dev/null; do wait "$p"; r=$?; done
  CANCEL=
  if [ -s "$state/status" ]; then
    read -r r <"$state/status" || r=125
  else
    : >"$TMP/unresolved-supervisor"
    r=125
  fi
  rm -rf "$state"
  return "$r"
}
# left WANT: the smaller of WANT and what the absolute deadline still allows after the 2 s kill grace
left() { local r=$(( END - $(date +%s) - 2 )); [ "$r" -gt "$1" ] && r=$1; echo "$r"; }
# need WANT: set NEED to left(WANT), or stop UNMEASURED when the shared deadline has no room
need() { NEED=$(left "$1"); [ "$NEED" -ge 1 ] || { echo "UNMEASURED: the shared deadline is spent" >&2; rc=2; exit 2; }; }

# ---- cleanup ----
RMRES=$(( DLIM < 10 ? DLIM : 10 )) # the removal allowance every cleanup read leaves untouched
# shellcheck disable=SC2329 # invoked by trap or by name from the main flow below
cap() { local l=$(( END - $(date +%s) - 2 - RMRES )); [ "$l" -gt "$DLIM" ] && l=$DLIM; echo "$l"; }
# shellcheck disable=SC2329 # invoked by trap or by name from the main flow below
rm_one() { # rm_one ID: -v only for the verified container
  local id=$1 l flag=""
  [ "$id" = "$CID" ] && [ "$VOLOK" -eq 1 ] && flag="-v"
  l=$(left "$DLIM"); [ "$l" -ge 1 ] || return 1
  # shellcheck disable=SC2086 # $flag is empty or the single word -v, and must vanish when empty
  run_bounded "$l" docker rm -f $flag "$id" >/dev/null 2>&1
}
# shellcheck disable=SC2329 # invoked by trap or by name from the main flow below
cleanup() {
  if [ "$STARTED" -ne 1 ]; then
    [ ! -e "$TMP/unresolved-supervisor" ] || rc=3
    rm -rf "$TMP"
    return
  fi
  local CE=$(( $(date +%s) + CLIM + DIAG )); [ "$CE" -gt "$CEND" ] && CE=$CEND
  END=$(( CE - DIAG ))
  local empty=0 ids id l s unresolved=0
  while [ $(( END - $(date +%s) )) -gt 1 ]; do
    l=$(cap)
    if [ "$l" -ge 1 ] && ids=$(END=$(( END - RMRES )) run_bounded "$l" docker ps -aq --no-trunc --filter "label=$LABEL" 2>/dev/null); then
      if [ -z "$ids" ]; then
        empty=$((empty + 1)); [ "$empty" -ge 2 ] && break
      else
        empty=0
        for id in $ids; do
          [[ "$id" =~ ^[0-9a-f]{64}$ ]] || continue # only a complete id from a successful inventory is a target
          rm_one "$id"
        done
      fi
    else
      # the inventory failed or had no budget: nothing is removed, because no validated id came from a
      # successful label inventory; the run ends unresolved and the label is handed off
      empty=0
    fi
    s=$(( END - $(date +%s) - 1 )); [ "$s" -gt 2 ] && s=2
    [ "$s" -ge 1 ] && sleep "$s"
  done
  [ "$empty" -lt 2 ] && unresolved=1
  if [ "$VOLOK" -eq 1 ]; then
    # the verified anonymous volume: gone with the container's -v; anything left is removed only while it
    # still carries this run's label
    local vols lab
    l=$(left "$DLIM")
    if [ "$l" -ge 1 ] && vols=$(run_bounded "$l" docker volume ls -q --filter "label=$LABEL" 2>/dev/null); then
      if printf '%s\n' "$vols" | grep -qx "$VNAME"; then
        l=$(left "$DLIM")
        # the ownership read must succeed within the remaining allowance before anything is removed by name
        if [ "$l" -ge 1 ] && lab=$(run_bounded "$l" docker volume inspect -f '{{index .Labels "cleat4712ul"}}' "$VNAME" 2>/dev/null) && [ "$lab" = "$RUN" ]; then
          l=$(left "$DLIM"); [ "$l" -ge 1 ] && run_bounded "$l" docker volume rm -f "$VNAME" >/dev/null 2>&1
        fi
        l=$(left "$DLIM")
        if [ "$l" -ge 1 ] && vols=$(run_bounded "$l" docker volume ls -q --filter "label=$LABEL" 2>/dev/null) && ! printf '%s\n' "$vols" | grep -qx "$VNAME"; then :
        else unresolved=1; echo "UNRESOLVED: volume $VNAME" >&2; fi
      fi
    else
      unresolved=1; echo "UNRESOLVED: volume inventory failed for $VNAME" >&2
    fi
  elif [ -n "$VNAME" ]; then
    unresolved=1; echo "UNRESOLVED: volume $VNAME was not verified as this run's and is left in place; its container was removed without -v" >&2
  elif [ "$AMBIG" -eq 1 ] || [ -n "$CID" ]; then
    unresolved=1; echo "UNRESOLVED: an anonymous volume of a container of this run may remain (not verified, never removed with -v)" >&2
  fi
  if [ "$unresolved" -eq 1 ] || [ "$AMBIG" -eq 1 ] || [ -e "$TMP/unresolved-supervisor" ]; then
    local names=""
    END=$CE # the reserved diagnostic window, even when the main deadline is spent
    l=$(left 5); [ "$l" -ge 1 ] && names=$(run_bounded "$l" docker ps -a --filter "label=$LABEL" --format '{{.Names}}' 2>&1 | tr '\n' ',')
    echo "UNRESOLVED: label $LABEL containers=$names ambiguous_create=$AMBIG; if removal was refused or failed, the container may remain" >&2
    rc=3
  fi
  rm -rf "$TMP"
}
trap 'cleanup; exit $rc' EXIT

# ---- provenance: what source this run measures ----
git rev-parse --git-dir >/dev/null 2>&1 || { echo "UNMEASURED: $ROOT is not a git checkout" >&2; rc=2; exit 2; }
flags_ok() { # no tracked source path may carry assume-unchanged / skip-worktree: a clean status would prove nothing
  local f; f=$(git ls-files -v) || { echo "UNMEASURED: cannot enumerate index flags" >&2; return 2; }
  if printf '%s\n' "$f" | grep -E '^[a-zS] ' | grep -v ' docs/' | grep -q .; then
    echo "refused: a tracked source path carries assume-unchanged/skip-worktree, so a clean status proves nothing" >&2; return 1
  fi
  return 0
}
fp() { # one line: head, status hash, build-input content hash, generated-input identity, script blob
  local h st ct wt sb f
  h=$(git rev-parse HEAD) || return 1
  st=$(git status --porcelain --untracked-files=all -- . ':(exclude)docs') || return 1
  git diff HEAD --binary -- . ':(exclude)docs' >"$TMP/fp.diff" || return 1
  git ls-files -o --exclude-standard -z -- . ':(exclude)docs' >"$TMP/fp.untr" || return 1
  : >"$TMP/fp.hashes"
  while IFS= read -r -d '' f; do shasum -- "$f" >>"$TMP/fp.hashes" || return 1; done <"$TMP/fp.untr"
  ct=$(cat "$TMP/fp.diff" "$TMP/fp.hashes" | shasum | cut -c1-12) || return 1
  if [ -d .wasmtime ]; then
    find .wasmtime -type f -print0 | sort -z >"$TMP/fp.wt" || return 1
    wt=$(xargs -0 shasum <"$TMP/fp.wt" | shasum | cut -c1-12) || return 1
  else wt=none; fi
  sb=$(git hash-object "$SELF_REL") || return 1
  echo "head=$h status=$(printf '%s' "$st" | shasum | cut -c1-12) content=$ct generated=$wt script=${sb:0:12} dirty_paths=$(printf '%s' "$st" | grep -c .)"
}
flags_ok; r=$?; [ $r -ne 0 ] && { rc=2; exit 2; }
FP0=$(fp) || { echo "UNMEASURED: cannot fingerprint the source" >&2; rc=2; exit 2; }
SCRIPT_COMMITTED=$(git rev-parse "HEAD:$SELF_REL" 2>/dev/null) || SCRIPT_COMMITTED=none
SCRIPT_NOW=$(git hash-object "$SELF_REL") || { echo "UNMEASURED: cannot hash this script" >&2; rc=2; exit 2; }
DIRTY=0
case $FP0 in *"dirty_paths=0") ;; *) DIRTY=1 ;; esac
[ "$SCRIPT_COMMITTED" = "$SCRIPT_NOW" ] || DIRTY=1
if [ $DIRTY -eq 1 ] && [ $ALLOW_DIRTY -ne 1 ]; then
  echo "refused: source tree or this script is not the committed one (ULOAD_ALLOW_DIRTY=1 measures it anyway; rows then say dirty=1)" >&2; rc=2; exit 2
fi

# ---- compile once, then check nothing moved ----
need "$BLIM"
run_bounded -i "$NEED" go test -c -tags tenantscale -o "$TMP/t.test" ./cmd/cleat-worker/ >"$TMP/build.log" 2>&1
brc=$?
check_sig
[ $brc -eq 0 ] && [ -x "$TMP/t.test" ] || { echo "the test binary did not build (exit $brc); tail of the build log:" >&2; tail -5 "$TMP/build.log" | sed "s/$PASS/<redacted>/g" >&2; rc=1; exit 1; }
flags_ok; r=$?; [ $r -ne 0 ] && { rc=2; exit 2; }
FP1=$(fp) || { echo "UNMEASURED: cannot fingerprint the source after the compile" >&2; rc=2; exit 2; }
[ "$FP0" = "$FP1" ] || { echo "source changed during the compile: not measuring" >&2; rc=1; exit 1; }

# ---- the container: image by ID, create without starting, verify the anonymous volume, then start ----
case $dialect in
  pg) TAG=postgres:17; DATADIR=/var/lib/postgresql/data; CPORT=5432; TESTRUN=TestTenantScaleBurstUnderLoadPostgres ;;
  ms) TAG=mcr.microsoft.com/mssql/server:2022-latest; DATADIR=/var/opt/mssql; CPORT=1433; TESTRUN=TestTenantScaleBurstUnderLoadSQLServer ;;
esac
STARTED=1 # from here on a create may have happened or may still happen: cleanup must reconcile
imgid() { run_bounded "$1" docker image inspect -f '{{.Id}}' "$TAG" 2>/dev/null; }
need 30; IMGID=$(imgid "$NEED") || IMGID=
if ! [[ "$IMGID" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  need 600; run_bounded "$NEED" docker pull "$TAG" >/dev/null 2>&1
  need 30; IMGID=$(imgid "$NEED") || IMGID=
fi
check_sig
[[ "$IMGID" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "UNMEASURED: cannot resolve $TAG to an image id" >&2; rc=2; exit 2; }
MOUNT="type=volume,dst=$DATADIR,volume-label=$LABEL"
need "${ULOAD_CREATE_LIMIT:-120}"
case $dialect in
  pg) run_bounded "$NEED" docker create --name "$NAME" --label "$LABEL" --mount "$MOUNT" -e POSTGRES_PASSWORD="$PASS" \
        -p "127.0.0.1::$CPORT" --memory 4g --cpus 4 "$IMGID" -c max_connections=300 >"$TMP/cid" 2>/dev/null ;;
  ms) run_bounded "$NEED" docker create --name "$NAME" --label "$LABEL" --mount "$MOUNT" --platform linux/amd64 -e ACCEPT_EULA=Y \
        -e MSSQL_SA_PASSWORD="$PASS" -e MSSQL_MEMORY_LIMIT_MB="${ULOAD_MS_MEM_MB:-4000}" -p "127.0.0.1::$CPORT" \
        --memory "${ULOAD_MS_DOCKER_MEM:-6g}" --cpus "${ULOAD_MS_CPUS:-4}" "$IMGID" >"$TMP/cid" 2>/dev/null ;;
esac
crc=$?
if [ $crc -ne 0 ]; then AMBIG=1; echo "docker create failed or timed out: ambiguous, the daemon may still create it" >&2; rc=3; exit 3; fi
CID=$(head -1 "$TMP/cid" | tr -d '[:space:]')
if ! [[ "$CID" =~ ^[0-9a-f]{64}$ ]]; then CID=; AMBIG=1; echo "docker create returned no container id: ambiguous" >&2; rc=3; exit 3; fi
check_sig

# Verify, while the created container is pinned and not started: its id and label, its one volume mount, the
# volume's own label, and that no other container uses that volume. Any failure leaves VOLOK=0: the container
# is then removed WITHOUT -v and the volume is named in the handoff.
verify_attachment() {
  local l idl mounts mt mn md lab users
  l=$(left 15); [ "$l" -ge 1 ] || return 1
  idl=$(run_bounded "$l" docker inspect -f '{{.Id}} {{index .Config.Labels "cleat4712ul"}}' "$CID" 2>/dev/null) || return 1
  [ "$idl" = "$CID $RUN" ] || return 1
  l=$(left 15); [ "$l" -ge 1 ] || return 1
  mounts=$(run_bounded "$l" docker inspect -f '{{range .Mounts}}{{.Type}} {{.Name}} {{.Destination}}{{println}}{{end}}' "$CID" 2>/dev/null) || return 1
  [ "$(printf '%s\n' "$mounts" | grep -c .)" -eq 1 ] || return 1
  read -r mt mn md <<<"$mounts"
  VNAME=$mn # named from here on, so a refusal can hand it off
  [ "$mt" = volume ] && [ "$md" = "$DATADIR" ] && [[ "$mn" =~ ^[0-9a-f]{64}$ ]] || return 1
  l=$(left 15); [ "$l" -ge 1 ] || return 1
  lab=$(run_bounded "$l" docker volume inspect -f '{{index .Labels "cleat4712ul"}}' "$mn" 2>/dev/null) || return 1
  [ "$lab" = "$RUN" ] || return 1
  l=$(left 15); [ "$l" -ge 1 ] || return 1
  users=$(run_bounded "$l" docker ps -aq --no-trunc --filter "volume=$mn" 2>/dev/null) || return 1
  [ "$users" = "$CID" ] || return 1
  return 0
}
if verify_attachment; then VOLOK=1; else
  echo "the container's volume attachment could not be verified as fresh and this run's: not starting it" >&2; rc=1; exit 1
fi
need 60; run_bounded "$NEED" docker start "$CID" >/dev/null 2>&1 || { echo "docker start failed" >&2; rc=1; exit 1; }
check_sig
need 15; PORT=$(run_bounded "$NEED" docker port "$CID" "$CPORT" 2>/dev/null | head -1 | cut -d: -f2) || PORT=
ready=0
case $dialect in
  pg) for _ in $(seq 60); do l=$(left 15); [ "$l" -ge 1 ] || break; check_sig
        run_bounded "$l" docker exec "$CID" pg_isready -U postgres >/dev/null 2>&1 && { ready=1; break; }; sleep 1; done
      DSN_ENV="CLEAT_TEST_POSTGRES=postgres://postgres:$PASS@127.0.0.1:$PORT/postgres?sslmode=disable" ;;
  ms) for _ in $(seq 120); do l=$(left 15); [ "$l" -ge 1 ] || break; check_sig
        run_bounded "$l" docker logs "$CID" 2>&1 | grep -q 'now ready for client connections' && { ready=1; break; }; sleep 2; done
      DSN_ENV="CLEAT_TEST_MSSQL=sqlserver://sa:$PASS@127.0.0.1:$PORT?database=master" ;;
esac
[ -n "${PORT:-}" ] || { echo "no published port" >&2; rc=1; exit 1; }
[ $ready -eq 1 ] || { echo "the database was not ready within the deadline" >&2; rc=1; exit 1; }

# ---- the test: exactly one database DSN, the one for this run's container ----
TL=$(left 9120); [ "$TL" -ge 60 ] || { echo "UNMEASURED: no deadline left for the test" >&2; rc=2; exit 2; }
# shellcheck disable=SC2016 # arguments expand in the command child
run_bounded -i "$TL" sh -c 'cd "$1" || exit 126; shift; exec "$@"' sh "$ROOT/cmd/cleat-worker" \
  env -u CLEAT_TEST_DB -u CLEAT_TEST_POSTGRES -u CLEAT_TEST_MYSQL -u CLEAT_TEST_MSSQL ${ENV_SETTINGS[@]+"${ENV_SETTINGS[@]}"} \
  "$DSN_ENV" ULOAD_OUT="$TMP/rows.txt" ULOAD_RUN="${dialect}-$RUN" \
  "$TMP/t.test" -test.run "^$TESTRUN\$" -test.count=1 -test.v -test.timeout 150m >"$TMP/test.log" 2>&1
trc=$?
check_sig

# ---- provenance after the run, every read checked ----
FINAL=ok
flags_ok; r=$?
if [ $r -ne 0 ]; then FINAL=UNMEASURED; fi
FP2=$(fp) || { FINAL=UNMEASURED; FP2="unreadable"; }
if [ "$FINAL" = ok ] && [ "$FP0" != "$FP2" ]; then
  FINAL=changed; echo "source changed during the run: rows do not establish what code produced them" >&2; rc=1
fi
if [ "$FINAL" = UNMEASURED ]; then
  echo "UNMEASURED: the source could not be fingerprinted after the run, so the rows do not establish what code produced them" >&2
  echo "(this is a failure of the check, not a finding about the tree)" >&2; rc=2
fi

# ---- publish only sanitized output, created exclusively ----
pub=0
{ echo "provenance run=$RUN dirty=$DIRTY image=$TAG image_id=$IMGID before: $FP0 after: $FP2 final=$FINAL rc_test=$trc"
  [ -f "$TMP/rows.txt" ] && cat "$TMP/rows.txt"; } | sed "s/$PASS/<redacted>/g" >"$TMP/pub-rows" || pub=1
sed "s/$PASS/<redacted>/g" "$TMP/test.log" >"$TMP/pub-log" || pub=1
grep -qF -- "$PASS" "$TMP/pub-rows" "$TMP/pub-log" 2>/dev/null && pub=1
publish_one() { # src dst: exit 9 = dst existed (untouched), 8 = created but not filled (removed)
  ( set -C; exec 3>"$2" || exit 9; set +C; cat "$1" >&3 || { rm -f "$2"; exit 8; } )
}
PUBROWS="$out/rows-$dialect-$RUN.txt"; PUBLOG="$out/test-$dialect-$RUN.log"
if [ $pub -eq 0 ]; then
  publish_one "$TMP/pub-rows" "$PUBROWS" 2>/dev/null; p1=$?
  if [ $p1 -eq 0 ]; then
    publish_one "$TMP/pub-log" "$PUBLOG" 2>/dev/null; p2=$?
    [ $p2 -eq 0 ] || { pub=1; rm -f "$PUBROWS"; }
  else pub=1; fi
fi
if [ $pub -ne 0 ]; then
  echo "publishing rows/log to $out failed, was refused, or would overwrite: nothing was published" >&2; rc=1
fi
[ $trc -eq 0 ] || { echo "test exited $trc" >&2; rc=1; }
[ $pub -eq 0 ] && echo "run=$RUN rows=$PUBROWS log=$PUBLOG"
exit $rc
