#!/usr/bin/env bash
# Self-test for idle-pass-burst-under-load.sh with a STATEFUL fake `docker` and a fake `go`: no daemon, no
# database. The script under test runs from a copy committed inside a disposable git repository, so its
# provenance checks have something real to read. Prints PASS/FAIL per case and exits non-zero on any FAIL.
#
# What it covers, through the script's entry point: the mandatory disk marker; the DSN-override refusal; the
# anonymous-volume attachment checks (foreign label, volume shared with another container, failed inspect, two
# mounts), each of which must start nothing and remove the container WITHOUT -v; an ambiguous create (exit 3
# with empty inventories, and with a container that appears later); create by image ID after a tag retarget;
# a stalled inventory and a stalled create, with elapsed bounds and no surviving child; a TERM during a create
# and during the test; a removal that fails; a cleanup with no read budget; a source edit during the compile
# and during the run; a failed final git read (UNMEASURED); a dirty tree, a script that differs from the
# committed one, an assume-unchanged path; credential redaction; and exclusive publication.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE
SRC=$(cd "$(dirname "$0")" && pwd)/idle-pass-burst-under-load.sh
[ -f "${ULOAD_SELFTEST_SCRIPT:-$SRC}" ] && SRC=${ULOAD_SELFTEST_SCRIPT:-$SRC} # a mutant copy, for the mutation record
W=$(mktemp -d "${TMPDIR:-/tmp}/ulst.XXXXXX"); trap 'rm -rf "$W"' EXIT
mkdir -p "$W/bin" "$W/repo/docs/design" "$W/repo/cmd/cleat-worker"
CIDV=$(printf 'a%.0s' $(seq 64)); VOLV=$(printf 'b%.0s' $(seq 64)); GHOST=$(printf 'f%.0s' $(seq 64))
IMG1="sha256:$(printf 'd%.0s' $(seq 64))"; IMG2="sha256:$(printf 'e%.0s' $(seq 64))"
export CIDV VOLV GHOST IMG1 IMG2

cat >"$W/bin/docker" <<'D'
#!/usr/bin/env bash
S=$FAKE_STATE; A="$*"; echo "$A" >>"$S/log"; mode=${FAKE_MODE:-normal}
run_of() { grep -o 'cleat4712ul=[0-9-]*' "$S/log" | head -1 | sed 's/.*=//'; }
present() { [ -e "$S/created" ] && [ ! -e "$S/removed" ]; }
volpresent() { [ -e "$S/created" ] && [ ! -e "$S/volgone" ]; }
case "$1" in
  image) n=$(cat "$S/imgcalls" 2>/dev/null || echo 0); echo $((n+1)) >"$S/imgcalls"
         if [ "$mode" = retarget ] && [ "$n" -ge 1 ]; then echo "$IMG2"; else echo "$IMG1"; fi; exit 0 ;;
  pull) exit 0 ;;
  create)
    case $mode in
      createfail) echo "Error response from daemon: boom" >&2; exit 125 ;;
      delayedcreate) date +%s >"$S/ghost_t"; echo "Error response from daemon: timeout" >&2; exit 125 ;;
      slowcreate) echo $$ >"$S/create_pid"; touch "$S/create_started"; sleep 3 ;;
      stallcreate) echo $$ >"$S/create_pid"; exec sleep 30 ;;
    esac
    touch "$S/created"; echo "$CIDV"; exit 0 ;;
  inspect)
    case "$A" in
      *'.Config.Labels'*) echo "$CIDV $(run_of)" ;;
      *'.Mounts'*) dst=$(grep -o 'dst=[^,]*' "$S/log" | head -1 | sed 's/dst=//')
                   printf 'volume %s %s\n' "$VOLV" "$dst"; [ "$mode" = twomounts ] && printf 'volume %s /elsewhere\n' "$GHOST" ;;
    esac; exit 0 ;;
  volume)
    case "$2" in
      inspect) if [ "$mode" = lateinspectfail ]; then n=$(cat "$S/vicalls" 2>/dev/null || echo 0); echo $((n+1)) >"$S/vicalls"; [ "$n" -ge 1 ] && { run_of; exit 1; }; fi
               [ "$mode" = volinspectfail ] && exit 1; [ "$mode" = foreignvol ] && { echo someone-else; exit 0; }; run_of; exit 0 ;;
      ls) volpresent && echo "$VOLV"; exit 0 ;;
      rm) touch "$S/volrm" "$S/volgone"; exit 0 ;;
    esac ;;
  ps)
    case "$A" in
      *"filter volume="*) present && echo "$CIDV"; [ "$mode" = sharedvol ] && echo "$GHOST"; exit 0 ;;
      *"--format"*) [ "$mode" = stallps ] && { echo $$ >>"$S/sleeppids"; exec sleep 30; }
                    present && echo fake-container; [ -e "$S/ghost_t" ] && [ ! -e "$S/ghostgone" ] && echo ghost-container; exit 0 ;;
      *"filter label="*) [ "$mode" = psfail ] && exit 1
                    [ "$mode" = stallps ] && { echo $$ >>"$S/sleeppids"; exec sleep 30; }
                    present && echo "$CIDV"
                    if [ -e "$S/ghost_t" ] && [ ! -e "$S/ghostgone" ] && [ "$(date +%s)" -ge $(( $(cat "$S/ghost_t") + ${FAKE_GHOST_DELAY:-2} )) ]; then echo "$GHOST"; fi
                    exit 0 ;;
    esac; exit 0 ;;
  start) touch "$S/started"; exit 0 ;;
  port) echo "127.0.0.1:55555"; exit 0 ;;
  exec) exit 0 ;;
  logs) echo "now ready for client connections"; exit 0 ;;
  rm) id=${@: -1}
      if [ "$id" = "$CIDV" ]; then [ "$mode" = rmfail ] && exit 1; touch "$S/removed"; case " $A " in *" -v "*) [[ "$mode" = lateinspectfail ]] || touch "$S/volgone" ;; esac; fi
      [ "$id" = "$GHOST" ] && touch "$S/ghostgone"; exit 0 ;;
esac
exit 0
D
cat >"$W/bin/go" <<'G'
#!/usr/bin/env bash
S=$FAKE_STATE; echo "go $*" >>"$S/golog"
OUTP=; for ((i=1;i<=$#;i++)); do [ "${!i}" = -o ] && { j=$((i+1)); OUTP=${!j}; }; done
if [ "${FAKE_MODE:-}" = resistant ]; then
  exec perl -e '
    my $pid = fork();
    die $! unless defined $pid;
    if (!$pid) {
      $SIG{TERM} = "IGNORE";
      $| = 1;
      print "descendant owns capture writer\n";
      open my $pidfile, ">", "$ENV{FAKE_STATE}/descendant" or die $!;
      print {$pidfile} "$$\n";
      close $pidfile;
    }
    sleep 30;
  '
fi
[ "${FAKE_MODE:-}" = fastfail ] && exit 7
[ "${FAKE_MODE:-}" = buildfail ] && { echo "build error" >&2; exit 1; }
[ "${FAKE_MODE:-}" = editcompile ] && echo x >>cmd/cleat-worker/a.go
cat >"$OUTP" <<'B'
#!/usr/bin/env bash
S=$FAKE_STATE; echo $$ >"$S/bin_pid"
echo "row dsn=${CLEAT_TEST_POSTGRES:-}${CLEAT_TEST_MSSQL:-} run=$ULOAD_RUN" >"$ULOAD_OUT"
echo "log dsn=${CLEAT_TEST_POSTGRES:-}"; echo "dsn vars: $(env | grep -c '^CLEAT_TEST_')"
case "${FAKE_MODE:-}" in
  hang) exec sleep 60 ;;
  editrun) echo x >>../../cmd/cleat-worker/a.go ;;
  breakgit) mv ../../.git ../../.git.off ;;
  rmscript) rm ../../docs/design/idle-pass-burst-under-load.sh ;;
  symlink) ln -s "$FAKE_VICTIM" "$FAKE_OUT/rows-pg-${ULOAD_RUN#pg-}.txt" ;;
esac
exit 0
B
chmod +x "$OUTP"; exit 0
G
chmod +x "$W/bin/docker" "$W/bin/go"
cp "$SRC" "$W/repo/docs/design/idle-pass-burst-under-load.sh"
cd "$W/repo" && git init -q . && git config user.email t@t && git config user.name t && echo a >cmd/cleat-worker/a.go && git add . && git commit -qm init
RS="$W/repo/docs/design/idle-pass-burst-under-load.sh"
fail=0
chk() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: got '$2' want '$3'"; fail=1; fi; }
yn() { [ "$1" -ge 1 ] 2>/dev/null && echo yes || echo no; }
setup() { rm -rf "$W/st" "$W/out"; mkdir "$W/st" "$W/out"; : >"$W/st/log"; echo keep >"$W/out/unrelated.bak"; }
run() { # mode, extra args...  -> prints exit status; elapsed seconds in $W/elapsed
  local mode=$1; shift; setup; local t0; t0=$(date +%s)
  FAKE_MODE=$mode FAKE_STATE="$W/st" FAKE_OUT="$W/out" FAKE_VICTIM="$W/victim" ULOAD_DISK_MARKER="$W/no-such-marker" PATH="$W/bin:$PATH" TMPDIR="$W" \
    bash "$RS" pg "$W/out" "$@" >"$W/stdout" 2>"$W/stderr"; local r=$?
  echo $(( $(date +%s) - t0 )) >"$W/elapsed"; echo $r
}
run_sig() { # mode trigger-file : TERM the script once the fake has reached the trigger
  local mode=$1 trig=$2; setup; local t0; t0=$(date +%s)
  FAKE_MODE=$mode FAKE_STATE="$W/st" FAKE_OUT="$W/out" ULOAD_DISK_MARKER="$W/no-such-marker" PATH="$W/bin:$PATH" TMPDIR="$W" \
    bash "$RS" pg "$W/out" >"$W/stdout" 2>"$W/stderr" & local pid=$!
  for _ in $(seq 100); do [ -e "$W/st/$trig" ] && break; sleep 0.1; done
  kill -TERM $pid 2>/dev/null; wait $pid; local r=$?
  echo $(( $(date +%s) - t0 )) >"$W/elapsed"; echo $r
}
dead() {
  local f=$1 p alive=0
  [ -s "$f" ] || { echo none; return; }
  while read -r p; do
    [[ "$p" =~ ^[1-9][0-9]*$ ]] || { echo invalid; return; }
    kill -0 "$p" 2>/dev/null && alive=1
  done <"$f"
  [ "$alive" -eq 0 ] && echo dead || echo alive
}
nlog() { grep -cE "$1" "$W/st/log"; }
elapsed_le() { [ "$(cat "$W/elapsed")" -le "$1" ] && echo ok || echo "slow($(cat "$W/elapsed"))"; }

# Inject fixture-only instrumentation into a disposable copy. Require a unique
# source anchor so an edit cannot silently remove the exercised interleaving.
inject() {
  FROM=$1 TO=$2 perl -0777 -i -pe '
    my $i = index($_, $ENV{FROM});
    die "missing or repeated fixture anchor" if $i < 0 || index($_, $ENV{FROM}, $i+1) >= 0;
    substr($_, $i, length($ENV{FROM}), $ENV{TO});
  ' "$RS"
}
await_file() {
  local path=$1 i
  for ((i=0; i<150; i++)); do
    [ -s "$path" ] && return 0
    sleep 0.03
  done
  return 1
}
mono() { perl -MTime::HiRes=clock_gettime,CLOCK_MONOTONIC -e 'printf "%.6f\n", clock_gettime(CLOCK_MONOTONIC)'; }

lifetime() (
  mode=$1 runner='' reader='' waiter='' remaining=0 second_signal=0
  # Use the complete parent-side anchor, after fork and before reading readiness.
  fork_anchor=$'    close $ack;\n    close $gate;'
  trace=$(cat <<'PERL'
    close $ack;
    close $gate;
    for my $entry ([watchdog => $$], [holder => $pid], [request => "$dir/cancel"]) {
        open my $f, '>', "$ENV{FAKE_STATE}/$entry->[0]" or die $!;
        print {$f} "$entry->[1]\n";
        close $f;
    }
    if ($ENV{FAKE_MODE} eq "forkhold") {
        while (!-e "$ENV{FAKE_STATE}/release" && now() < $cutoff) { sleep 0.01; }
    }
PERL
)
  setup
  trap '
    for f in holder descendant watchdog; do
      if [ -s "$W/st/$f" ]; then
        read -r p <"$W/st/$f"
        if [[ "$p" =~ ^[1-9][0-9]*$ ]]; then kill -KILL "$p" 2>/dev/null || :; fi
      fi
    done
    for p in "$runner" "$reader"; do
      if [ -n "$p" ]; then kill -KILL "$p" 2>/dev/null || :; wait "$p" 2>/dev/null || :; fi
    done
    [ -z "$waiter" ] || wait "$waiter" 2>/dev/null || :
    git checkout -q docs/design/idle-pass-burst-under-load.sh
  ' EXIT
  inject "$fork_anchor" "$trace" || exit 1
  # shellcheck disable=SC2016 # literal Perl source anchor
  reap_anchor='            $status = $? if $waited == $pid;'
  inject "$reap_anchor" "$(cat <<'PERL'
            if ($waited == $pid) {
                $status = $?;
                open my $f, '>', "$ENV{FAKE_STATE}/leader-exit" or die $!;
                print {$f} "$status\n";
                close $f;
            }
PERL
)" || exit 1
  # shellcheck disable=SC2016 # literal shell source anchors
  inject '>"$TMP/build.log" 2>&1' '>"$FAKE_STATE/capture" 2>&1' || exit 1
  mkfifo "$W/st/capture" || exit 1
  perl -e '
    my $dir = shift;
    open my $capture, "<", "$dir/capture" or die $!;
    print while <$capture>;
    open my $eof, ">", "$dir/eof" or die $!;
    print {$eof} "eof\n";
  ' "$W/st" >"$W/st/captured" &
  reader=$!
  launched=$(mono)
  (
    FAKE_MODE=$mode FAKE_STATE="$W/st" PATH="$W/bin:$PATH" TMPDIR="$W" \
      ULOAD_DISK_MARKER="$W/no-such-marker" ULOAD_BUILD_LIMIT=5 \
      bash "$RS" pg "$W/out" ULOAD_ALLOW_DIRTY=1 >"$W/stdout" 2>"$W/stderr" &
    echo $! >"$W/st/runner"
    wait "$!"; echo $? >"$W/st/result"
  ) &
  waiter=$!
  await_file "$W/st/runner" || exit 1
  read -r runner <"$W/st/runner"
  await_file "$W/st/request" || exit 1
  if [ "$mode" = resistant ]; then
    await_file "$W/st/descendant" || exit 1
  fi
  start=$(mono)
  kill -TERM "$runner" || exit 1
  if [ "$mode" = forkhold ]; then
    read -r request <"$W/st/request"
    for ((remaining=0; remaining<100; remaining++)); do
      [ -f "$request" ] && break
      sleep 0.01
    done
    [ -f "$request" ] || exit 1
    touch "$W/st/release"
  else
    await_file "$W/st/leader-exit" || exit 1
    [ "$(dead "$W/st/descendant")" = alive ] || exit 1
    kill -TERM "$runner" 2>/dev/null && second_signal=1
  fi
  await_file "$W/st/result" || { echo "$mode: runner did not exit" >&2; exit 1; }
  if ! await_file "$W/st/eof"; then
    echo "$mode: capture did not close (descendant $(dead "$W/st/descendant"))" >&2
    exit 1
  fi
  wait "$waiter"; wait "$reader"
  stop=$(mono)
  # Check identities once all fixture-owned readers and the wrapper are joined.
  runner='' reader='' waiter=''
  if [ "$mode" = forkhold ] && [ -e "$W/st/golog" ]; then
    echo "$mode: payload executed before group registration" >&2
    exit 1
  fi
  [ "$(cat "$W/st/result")" = 1 ] || exit 1
  [ "$(dead "$W/st/watchdog")" = dead ] && [ "$(dead "$W/st/holder")" = dead ] || exit 1
  if [ "$mode" = resistant ]; then
    [ "$second_signal" = 1 ] && [ "$(dead "$W/st/descendant")" = dead ] &&
      grep -qx 'descendant owns capture writer' "$W/st/captured" || exit 1
  fi
  awk -v launch="$launched" -v a="$start" -v b="$stop" 'BEGIN {exit !(b-a <= 2.5 && b-launch <= 7.5)}'
)

# --- the normal run
chk "normal exits 0" "$(run normal)" 0
chk "unrelated .bak survives" "$(cat "$W/out/unrelated.bak" 2>/dev/null)" keep
chk "credential redacted in published rows+log" "$(grep -c 'postgres://postgres:Ul' "$W"/out/rows-* "$W"/out/test-* | awk -F: '{s+=$2} END{print s}')" 0
chk "provenance row: dirty=0, final=ok, the image id" "$(grep -c "provenance .* dirty=0 .*image_id=$IMG1 .*final=ok" "$W"/out/rows-*)" 1
chk "the test saw exactly one DSN variable" "$(grep -c 'dsn vars: 1' "$W"/out/test-*)" 1
chk "create used the image ID, not the tag" "$(grep '^create ' "$W/st/log" | grep -c "$IMG1 ")" 1
chk "create did not name the mutable tag" "$(grep '^create ' "$W/st/log" | grep -c 'postgres:17')" 0
chk "create uses an anonymous labelled volume mount (no named volume)" "$(grep '^create ' "$W/st/log" | grep -c -- '--mount type=volume,dst=/var/lib/postgresql/data,volume-label=cleat4712ul=')" 1
chk "no named volume was created" "$(nlog '^volume create')" 0
chk "start came after both volume checks" "$(awk '/^volume inspect/{v=NR} /^start /{s=NR} END{print (v>0 && s>v)?"yes":"no"}' "$W/st/log")" yes
chk "the verified container was removed with -v" "$(nlog "^rm -f -v $CIDV")" 1
chk "no private temp dir left" "$(find "$W" -maxdepth 1 -name 'uload.*' | wc -l | tr -d ' ')" 0
# --- refusals before any heavy work
chk "disk marker present: exit 1" "$(touch "$W/marker"; setup; FAKE_STATE="$W/st" ULOAD_DISK_MARKER="$W/marker" PATH="$W/bin:$PATH" TMPDIR="$W" FAKE_MODE=normal bash "$RS" pg "$W/out" >/dev/null 2>&1; echo $?)" 1
chk "disk marker present: no docker or go call" "$(cat "$W/st/log" "$W/st/golog" 2>/dev/null | wc -l | tr -d ' ')" 0
prep=$(sed -n 's/^#   \(test ! -e .*make wasmtime-archive\).*$/\1/p' "$SRC")
# The preparation command is copied verbatim from the runner's header.
# shellcheck disable=SC2329 # exported to the preparation command
make() { echo "$*" >>"$W/make.calls"; }
export -f make
export W
touch "$W/prep-marker"
chk "preparation with unset marker refuses before make" "$(
  unset ULOAD_DISK_MARKER
  bash -c "$prep" 2>/dev/null; result=$?
  [ "$result" -ne 0 ] && [ ! -e "$W/make.calls" ] && echo refused)" refused
rm -f "$W/make.calls"
chk "preparation with a present marker refuses before make" "$(
  ULOAD_DISK_MARKER="$W/prep-marker" bash -c "$prep"; result=$?
  [ "$result" -ne 0 ] && [ ! -e "$W/make.calls" ] && echo refused)" refused
rm -f "$W/make.calls"
chk "preparation with a configured absent marker calls make once" "$(
  ULOAD_DISK_MARKER="$W/absent" bash -c "$prep" && cat "$W/make.calls")" wasmtime-archive

mkdir "$W/no-perl"
for cmd in bash cat date dirname basename mktemp mkdir rm git grep shasum cut sort find xargs wc tr; do
  ln -s "$(command -v "$cmd")" "$W/no-perl/$cmd"
done
chk "missing Perl preflight exits 2 before docker or go" "$(
  setup
  PATH="$W/bin:$W/no-perl" FAKE_STATE="$W/st" TMPDIR="$W" ULOAD_DISK_MARKER="$W/no-such-marker" \
    bash "$RS" pg "$W/out" >"$W/stdout" 2>"$W/stderr"
  printf '%s/' "$?"
  [ ! -s "$W/st/log" ] && [ ! -e "$W/st/golog" ] && grep -c '^UNMEASURED: Perl' "$W/stderr")" 2/1
chk "override of the DSN refused (exit 2)" "$(run normal CLEAT_TEST_POSTGRES=postgres://elsewhere/x)" 2
chk "override: docker never called" "$(wc -l <"$W/st/log" | tr -d ' ')" 0
chk "ULOAD_OUT override refused (exit 2)" "$(run normal ULOAD_OUT=/tmp/x)" 2
# --- the anonymous attachment must be verified before -v, and before start
for m in foreignvol sharedvol volinspectfail twomounts; do
  chk "$m: exit 3 (unresolved handoff)" "$(run $m)" 3
  chk "$m: the container is never started" "$(nlog '^start ')" 0
  chk "$m: the container is removed WITHOUT -v" "$(nlog "^rm -f $CIDV\$")" 1
  chk "$m: -v is never issued" "$(nlog '^rm -f -v')" 0
  chk "$m: no volume is removed" "$(nlog '^volume rm')" 0
  [ "$m" != twomounts ] && chk "$m: the volume is named in the handoff" "$(grep -c "UNRESOLVED: volume $VOLV" "$W/stderr")" 1
done
# --- ambiguous create
chk "docker create failure exits 3 with empty inventories" "$(run createfail)" 3
chk "ambiguous create: nothing removed with -v" "$(nlog '^rm -f -v')" 0
chk "a create that fails then appears: exit 3" "$(ULOAD_CLEANUP_LIMIT=14 run delayedcreate)" 3
chk "the delayed container is named" "$(yn "$(grep -c 'ghost-container' "$W/stderr")")" yes
chk "a container visible at the first inventory is removed without -v" "$(FAKE_GHOST_DELAY=0 ULOAD_CLEANUP_LIMIT=14 run delayedcreate >/dev/null; nlog "^rm -f $GHOST\$")" 1
chk "a tag retargeted after inspection does not change the create argument" "$(run retarget >/dev/null; grep '^create ' "$W/st/log" | grep -c "$IMG1 ")" 1
# --- deadlines and children
chk "stalled inventory: exit 3" "$(ULOAD_DOCKER_LIMIT=1 ULOAD_CLEANUP_LIMIT=6 run stallps)" 3
chk "stalled inventory: elapsed within the cleanup limit plus reserve" "$(elapsed_le 30)" ok
chk "stalled inventory: the label is printed" "$(yn "$(grep -c 'UNRESOLVED: label cleat4712ul=' "$W/stderr")")" yes
chk "stalled inventory: no stalled child survives" "$(dead "$W/st/sleeppids")" dead
chk "stalled create: exit 3 within its limit" "$(ULOAD_CREATE_LIMIT=2 ULOAD_CLEANUP_LIMIT=8 run stallcreate)" 3
chk "stalled create: elapsed bounded" "$(elapsed_le 30)" ok
chk "stalled create: the create client is dead at handoff" "$(dead "$W/st/create_pid")" dead
chk "cleanup with no read budget removes nothing by the create id and hands off (exit 3)" "$(ULOAD_DOCKER_LIMIT=10 ULOAD_CLEANUP_LIMIT=12 run normal)" 3
chk "no read budget: no removal by the create response's id" "$(nlog '^rm ')" 0
chk "no read budget: the label is handed off" "$(yn "$(grep -c 'UNRESOLVED: label cleat4712ul=' "$W/stderr")")" yes
chk "an inventory that exits 1 at once with empty output is not an empty inventory (exit 3)" "$(ULOAD_CLEANUP_LIMIT=30 run psfail)" 3
chk "a failed inventory: nothing is removed by id" "$(nlog '^rm ')" 0
chk "a failed volume ownership read that prints the expected label: exit 3" "$(ULOAD_CLEANUP_LIMIT=30 run lateinspectfail)" 3
chk "a failed ownership read: no volume is removed by name" "$(nlog '^volume rm')" 0
chk "run_bounded collects fast exit 7 even after the supervisor has exited" "$(
  # shellcheck disable=SC2016 # literal shell source anchor
  anchor='  wait "$p"; r=$?'
  inject "$anchor" "  sleep 0.3; $anchor" || exit 1
  setup
  FAKE_STATE="$W/st" PATH="$W/bin:$PATH" TMPDIR="$W" ULOAD_DISK_MARKER="$W/no-such-marker" \
    FAKE_MODE=fastfail bash "$RS" pg "$W/out" ULOAD_ALLOW_DIRTY=1 >"$W/stdout" 2>"$W/stderr"
  git checkout -q docs/design/idle-pass-burst-under-load.sh
  grep -c 'did not build (exit 7)' "$W/stderr")" 1
chk "a removal that fails: exit 3" "$(ULOAD_CLEANUP_LIMIT=30 run rmfail)" 3
chk "a removal that fails: says the container may remain" "$(grep -c 'container may remain' "$W/stderr")" 1
# --- signals
chk "TERM before group registration prevents exec and joins holder and watchdog" "$(lifetime forkhold; echo $?)" 0
chk "repeated TERM drains leader, resistant descendant, watchdog and capture" "$(lifetime resistant; echo $?)" 0
chk "TERM during a create: exit 3 (the unverified attachment is handed off)" "$(run_sig slowcreate create_started)" 3
chk "TERM during a create: the create client had finished and is dead" "$(dead "$W/st/create_pid")" dead
chk "TERM during a create: the container is removed without -v" "$(nlog "^rm -f $CIDV\$")" 1
chk "TERM during a create: nothing was started" "$(nlog '^start ')" 0
chk "TERM during the test: exit 1" "$(run_sig hang bin_pid)" 1
chk "TERM during the test: the test process is dead" "$(dead "$W/st/bin_pid")" dead
chk "TERM during the test: prompt (elapsed)" "$(elapsed_le 20)" ok
chk "TERM during the test: the verified container is removed with -v" "$(nlog "^rm -f -v $CIDV")" 1
# --- provenance
chk "build failure: exit 1, no docker call" "$(run buildfail)$(wc -l <"$W/st/log" | tr -d ' ')" 10
chk "source edited during the compile: exit 1, no docker call" "$(run editcompile)$(wc -l <"$W/st/log" | tr -d ' ')" 10
git checkout -q cmd/cleat-worker/a.go
chk "source edited during the run: exit 1" "$(run editrun)" 1
chk "source edited during the run: said so" "$(grep -c 'source changed during the run' "$W/stderr")" 1
git checkout -q cmd/cleat-worker/a.go
chk "failed final git read: exit 2 (UNMEASURED), not clean" "$(run breakgit)" 2
chk "failed final git read: said UNMEASURED" "$(yn "$(grep -c '^UNMEASURED' "$W/stderr")")" yes
chk "failed final git read: the provenance row says final=UNMEASURED" "$(grep -c 'final=UNMEASURED' "$W"/out/rows-*)" 1
mv "$W/repo/.git.off" "$W/repo/.git"
chk "an unreadable script blob after the run (every other read fine): exit 2" "$(run rmscript)" 2
chk "an unreadable script blob: the provenance row says final=UNMEASURED" "$(grep -c 'final=UNMEASURED' "$W"/out/rows-*)" 1
git checkout -q docs/design/idle-pass-burst-under-load.sh
echo x >>cmd/cleat-worker/a.go
chk "dirty tree refused (exit 2)" "$(run normal)" 2
chk "dirty tree allowed with ULOAD_ALLOW_DIRTY=1 (exit 0)" "$(run normal ULOAD_ALLOW_DIRTY=1)" 0
chk "dirty recorded" "$(grep -c 'provenance .* dirty=1' "$W"/out/rows-*)" 1
chk "an edit to an already-dirty file during the run (same status, different bytes): exit 1" "$(run editrun ULOAD_ALLOW_DIRTY=1)" 1
git checkout -q cmd/cleat-worker/a.go
echo '# edit' >>"$RS"
chk "a script that differs from the committed one is refused (exit 2)" "$(run normal)" 2
chk "the script differing is recorded as dirty when allowed" "$(run normal ULOAD_ALLOW_DIRTY=1 >/dev/null; grep -c 'provenance .* dirty=1' "$W"/out/rows-*)" 1
git checkout -q docs/design/idle-pass-burst-under-load.sh
git update-index --assume-unchanged cmd/cleat-worker/a.go && echo y >>cmd/cleat-worker/a.go
chk "assume-unchanged source refused (exit 2)" "$(run normal)" 2
chk "assume-unchanged: the file was not touched" "$(tail -1 cmd/cleat-worker/a.go)" y
git update-index --no-assume-unchanged cmd/cleat-worker/a.go; git checkout -q cmd/cleat-worker/a.go
# --- publication
echo precious >"$W/victim"
chk "a symlink planted at the destination: exit 1" "$(run symlink)" 1
chk "the symlink's target was not written through" "$(cat "$W/victim")" precious
chk "nothing is announced as published after a refusal" "$(grep -c '^run=' "$W/stdout")" 0
exit $fail
