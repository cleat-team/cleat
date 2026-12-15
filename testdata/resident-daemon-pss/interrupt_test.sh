#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031   # the ledger-writer case runs gate.sh in a subshell on purpose (its own RDPSS_DIR and INV); other cases read the harness's own

# cleat#4426: the interrupt and recovery cases, with NO real Docker. A shim `docker` on PATH keeps "containers" as files; its `exec` hangs, so a scheduled row is live
# when a signal arrives. Every case asserts text, status and (where it matters) a hold point, after a reset. RDPSS_CASES=<names> selects; a named case that did not
# run is UNMEASURED (exit 2). Teardown signals only what this script made (tspawn records <pgid>|<leader start>; reap kills those groups, never a pattern).
# shellcheck disable=SC2015,SC2155,SC2329,SC2016,SC1091   # `A && chk ok || chk bad`: chk never fails; `local x=$(...)` return values are not used
set -uo pipefail
set -m
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); work=$(mktemp -d "${TMPDIR:-/tmp}/rdpss-int.XXXXXX") || exit 2
work=$(cd "$work" && pwd -P)
groups_f=$work/groups; : >"$groups_f"; : >"$work/sleepers"; spawn_n=0; last=""; lastout=""
t_lstart() { local s; s=$(TZ=UTC LC_ALL=C ps -o lstart= -p "$1" 2>/dev/null) || return 1; s=${s#"${s%%[![:space:]]*}"}; printf '%s\n' "${s%"${s##*[![:space:]]}"}"; }
tspawn() { spawn_n=$((spawn_n + 1)); lastout=$work/spawn.$spawn_n.out; "$@" </dev/null >"$lastout" 2>&1 & last=$!; echo "$last|$(t_lstart "$last")" >>"$groups_f"; }
tkill() { local sig=$1; shift; local p; for p in "$@"; do [ -n "$p" ] && kill "$sig" "$p" 2>/dev/null; done; return 0; }
reap() { # KILL each recorded group whose leader is gone or unchanged, and the shim's blocked calls
  local l g s
  while IFS= read -r l; do g=${l%%|*}; s=${l#*|}
    [ -n "$g" ] || continue
    if ! kill -0 "$g" 2>/dev/null || [ "$(t_lstart "$g")" = "$s" ]; then kill -CONT "$g" 2>/dev/null; kill -KILL -- "-$g" 2>/dev/null; kill -KILL "$g" 2>/dev/null; fi
  done <"$groups_f"
  : >"$groups_f"
  while IFS= read -r l; do [ -n "$l" ] && kill -KILL "$l" 2>/dev/null; done <"$work/sleepers"; : >"$work/sleepers"
  sleep 0.3; return 0
}
trap 'reap; rm -rf "$work"' EXIT
fails=0; unmeasured=0
chk() { if [ "$2" = ok ]; then echo "ok   $1"; else echo "FAIL $1"; fails=$((fails + 1)); fi; }
um() { echo "UNMEASURED: $1"; unmeasured=$((unmeasured + 1)); }
t() { local n=$1; shift; if "$@"; then chk "$n" ok; else chk "$n" bad; fi; }
has() { grep -qF -- "$2" "$1" 2>/dev/null; }
hasre() { grep -qE -- "$2" "$1" 2>/dev/null; }
waitf() { local n=$(($1 * 10)) i=0; shift; while [ $i -lt $n ]; do "$@" && return 0; sleep 0.1; i=$((i + 1)); done; return 1; }
gone() { kill -0 "$1" 2>/dev/null || return 0; case "$(ps -o state= -p "$1" 2>/dev/null | tr -d ' ')" in Z*|"") return 0 ;; esac; return 1; }  # a zombie awaiting our `wait` is gone
exists() { [ -e "$1" ]; }
want() { [ -z "${RDPSS_CASES:-}" ] && return 0; case " $RDPSS_CASES " in *" $1 "*) ran_cases="$ran_cases $1"; return 0 ;; esac; return 1; }
ran_cases=""

mkdir -p "$work/bin" "$work/psbin" "$work/fake" "$work/real" "$work/h"
cat >"$work/bin/docker" <<'SHIM'
#!/usr/bin/env bash
F=$FAKE_DIR; W=$F/..
do_create() { echo "$run" >"$F/$name"; echo "$name" >>"$W/created.log"; }
case "$1" in
  create) name=""; run=""; prev=""
    for a in "$@"; do [ "$prev" = --name ] && name=$a; case $a in cleat.run=*) run=${a#cleat.run=} ;; esac; prev=$a; done
    if [ -n "${FAKE_DAEMON_DELAY:-}" ]; then
      ( sleep "$FAKE_DAEMON_DELAY"; do_create ) </dev/null >/dev/null 2>&1 & echo $! >"$W/daemon.pid"; echo $$ >"$W/create.pid"; sleep 600 & wait $!; exit 1; fi
    if [ -n "${FAKE_CREATE_HANG:-}" ]; then echo $$ >"$W/create.pid"; sleep "$FAKE_CREATE_HANG"; fi
    do_create; echo "id-$name" ;;
  start) ;;
  rm) [ -z "${FAKE_RM_FAIL:-}" ] || { echo "rm refused" >&2; exit 1; }; for a in "$@"; do rm -f "$F/$a"; done ;;
  inspect) n=${@: -1}
    if [ -e "$F/$n" ]; then case "$*" in *cleat.run*) cat "$F/$n" ;; *) echo "[]" ;; esac
    else case "$*" in *-f*) site=owner ;; *) site=plain ;; esac; python3 -I "$HARNESS/drive.py" absent-reply "$site" "$n"; exit $?; fi ;;
  system) echo "2026-12-15T05:00:00.000000000Z" ;;
  ps|stats) ;;
  events) echo $$ >"$W/events.pid"; echo $$ >>"$W/sleepers"; exec sleep 600 ;;
  exec) if [ -n "${FAKE_MEM_LOW:-}" ]; then
      case "$*" in *pg_isready*) exit 0 ;; *meminfo*) printf 'MemTotal: 16000000 kB\nMemAvailable: 1024 kB\n'; exit 0 ;; esac; fi
    echo $$ >>"$W/sleepers"; exec sleep 600 ;;
  *) echo "shim: unhandled $*" >&2; exit 1 ;;
esac
SHIM
chmod +x "$work/bin/docker"
cat >"$work/psbin/ps" <<'SHIM'
#!/usr/bin/env bash
case "$*" in *lstart=*) ;; *) exec /bin/ps "$@" ;; esac
n=$(cat "$PSN" 2>/dev/null || echo 0); n=$((n + 1)); echo $n >"$PSN"
if [ -n "${FAKE_PS_HOOK:-}" ] && [ ! -e "$PSN.hooked" ]; then echo "$FAKE_PS_HOOK_LINE" >>"$RDPSS_DIR/lock/kids"; : >"$PSN.hooked"; fi
[ -z "${FAKE_PS_OUT0+x}" ] || { printf '%s\n' "$FAKE_PS_OUT0"; exit 0; }
[ -z "${FAKE_PS_FULL1:-}" ] || { echo "Mon Jan  1 00:00:00 2001"; exit 1; }
if [ -n "${FAKE_PS_FAIL_FROM:-}" ] && [ "$n" -ge "$FAKE_PS_FAIL_FROM" ]; then
  [ -z "${FAKE_PS_PARTIAL:-}" ] || { echo "Tue Dec"; exit 1; }
  [ -z "${FAKE_PS_EMPTY0:-}" ] || exit 0
  exit 1; fi
exec /bin/ps "$@"
SHIM
chmod +x "$work/psbin/ps"
cat >"$work/real/campaign.json" <<EOF2
{"built_sha":"s","worker_sha256":"w","wasm_sha256":"p","wasm_unpatched_sha256":"u","go_image_id":"sha256:g","go_image_repodigest":"g","pg_image_id":"sha256:p","pg_image_repodigest":"p","L_MIB":2304,"SOFT_MIB":1844,"ROW_LIMIT_MIB":2816,"PREFLIGHT_MEM_MIB":4660,"toolchain":"t","bin_extra":[]}
EOF2
export PATH="$work/bin:$PATH" FAKE_DIR="$work/fake" HARNESS="$here" RDPSS_DIR="$work/real" RDPSS_DISK_LOW_FLAG="$work/no-such-flag" CLEW_SESSION=itest PSN="$work/ps.n"
export RDPSS_START_CUTOFF_EPOCH=$(( $(date +%s) + 3600 ))
unset RDPSS_LOCK_DIR RDPSS_LOCK_TOKEN RDPSS_LAUNCHER RDPSS_TEST_HOLD RDPSS_CASES_UNUSED 2>/dev/null
INV=itest-$$
ledger_clean() { ! find "$RDPSS_DIR/ledger" -type f -size +0c 2>/dev/null | grep -q .; }
fake_empty() { [ -z "$(ls "$work/fake" 2>/dev/null)" ]; }
reset() { reap; rm -rf "$work/fake"/* "$RDPSS_DIR/ledger" "$RDPSS_DIR/lock" "$RDPSS_DIR/attempts.jsonl" "$work/created.log" "$work/h" "$work/ps.n" "$work/ps.n.hooked" \
  "$work"/*.pid "$work/before"; mkdir -p "$work/h"; unset FAKE_RM_FAIL FAKE_CREATE_HANG FAKE_DAEMON_DELAY FAKE_MEM_LOW FAKE_PS_FAIL_FROM FAKE_PS_PARTIAL FAKE_PS_EMPTY0 FAKE_PS_FULL1 FAKE_PS_OUT0 FAKE_PS_HOOK FAKE_PS_HOOK_LINE; }
fc() { "$here/run.sh" --force-cleanup >"$work/fc.out" 2>&1; fcrc=$?; }
lock_pids() { local f=$1 l; [ -f "$RDPSS_DIR/lock/$f" ] && while IFS= read -r l; do [ -n "$l" ] && echo "${l%%|*}"; done <"$RDPSS_DIR/lock/$f"; return 0; }
dead_entry() { sleep 30 & local p=$! s; s=$(t_lstart "$p"); kill -KILL "$p"; wait "$p" 2>/dev/null; echo "$p|$s"; }
LF=$(sed -n 's/^LOCK_FORMAT=\([^ ]*\).*/\1/p' "$here/gate.sh")
mklock() { # pid-entry kids clients observers (each a literal file body; '' = empty)
  local d=$RDPSS_DIR/lock; rm -rf "$d"; mkdir -p "$d"
  printf '%s' "$1" >"$d/pid"; printf '%s' "$2" >"$d/kids"; printf '%s' "$3" >"$d/clients"; printf '%s' "$4" >"$d/observers"; echo "$INV" >"$d/token"; echo "$LF" >"$d/format"
  [ -z "$1" ] || echo >>"$d/pid"; [ -z "$2" ] || echo >>"$d/kids"; [ -z "$3" ] || echo >>"$d/clients"; [ -z "$4" ] || echo >>"$d/observers"
}
snap() { rm -rf "$work/before"; cp -R "$RDPSS_DIR/lock" "$work/before"; }
same_lock() { diff -r "$work/before" "$RDPSS_DIR/lock" >/dev/null 2>&1; }
gdrive() { rm -rf "$work/g"; RDPSS_DIR=$work/g INV=gt-$$ MODE=--rows bash -c 'die(){ echo "$*" >&2; exit 2; }; . "$1"; export RDPSS_DIR INV; mkdir -p "$RDPSS_DIR/ledger" "$RDPSS_DIR/logs"; lock_take || exit 9; trap "fwd 143" TERM; eval "$2"' _ "$here/gate.sh" "$1"; }
running() { ps -o state= -p "$1" 2>/dev/null | grep -q .; }
state_of() { ps -o state= -p "$1" 2>/dev/null | tr -d ' '; }
stopped() { case "$(state_of "$1")" in T*) return 0 ;; esac; return 1; }
ledger_write() { mkdir -p "$RDPSS_DIR/ledger"; local f=$1; shift; printf '%s\n' "$@" >"$RDPSS_DIR/ledger/$f"; }
fake_make() { echo "$2" >"$work/fake/$1"; }

# ---------------------------------------------------------------- 1 launch-shell
if want launch-shell; then reset
  mkdir -p "$work/real"; ln -sfn real "$work/ln"; realp=$(cd "$work/real" && pwd -P)
  cd "$work" || exit 2; tspawn env RDPSS_DIR=./ln/ RDPSS_TEST_HOLD=shell-kids:"$work/h" "$here/run.sh" --rows; sh=$last; o=$lastout; cd "$here" || exit 2
  if waitf 20 exists "$work/h/shell-kids.reached"; then
    wr=$(cat "$work/h/shell-kids.reached")
    [ "$(pgrep -f "^rdpss-launcher\[$realp\]" | tr '\n' ' ' | sed 's/ $//')" = "$sh" ] && chk "launch-shell: the launcher is found by its name, once" ok || chk "launch-shell: the launcher is found by its name, once" bad
    exists "$RDPSS_DIR/lock/pid" && chk "launch-shell: the lock is under the canonical directory" ok || chk "launch-shell: the lock is under the canonical directory" bad
    kill -KILL "$sh"
    t "launch-shell: the launcher search finds nothing after the kill" waitf 5 bash -c "! pgrep -f '^rdpss-launcher\[$realp\]' >/dev/null"
    t "launch-shell: the wrapper is gone" waitf 5 gone "$wr"
  else chk "launch-shell: shell-kids reached" bad; fi
  t "launch-shell: no DISPATCH" bash -c "! grep -q DISPATCH '$o'"
  t "launch-shell: no LOCK LOST" bash -c "! grep -q 'LOCK LOST' '$o'"
  fake_empty && chk "launch-shell: no fake container" ok || chk "launch-shell: no fake container" bad
  t "launch-shell: no attempts.jsonl" bash -c "[ ! -e '$RDPSS_DIR/attempts.jsonl' ]"
  fc; [ "$fcrc" = 0 ] && [ ! -e "$RDPSS_DIR/lock" ] && chk "launch-shell: --force-cleanup rc 0, lock absent" ok || chk "launch-shell: --force-cleanup rc 0, lock absent (rc=$fcrc)" bad
  # (b) a launcher whose argv[0] was not renamed (RDPSS_LAUNCHER already set): refused before any lock
  reset; RDPSS_LAUNCHER=$realp RDPSS_TEST_HOLD=shell-kids:"$work/h" timeout 20 "$here/run.sh" --rows >"$work/b.out" 2>&1; rc=$?
  [ "$rc" = 2 ] && has "$work/b.out" "LAUNCHER NAME NOT SET" && ! exists "$work/h/shell-kids.reached" && ! exists "$RDPSS_DIR/lock" && chk "launch-shell (b): refused, no lock, no hold reached" ok || chk "launch-shell (b): refused (rc=$rc)" bad
fi

# ---------------------------------------------------------------- 2 launch-sched
if want launch-sched; then reset
  RDPSS_TEST_HOLD=dispatch:"$work/h" tspawn "$here/run.sh" --rows; sh=$last; o=$lastout
  if waitf 30 exists "$work/h/dispatch.reached"; then
    read -r sched row <"$work/h/dispatch.reached"
    kill -KILL "$sh"; kill -KILL "$sched"
    t "launch-sched: the row wrapper is gone" waitf 5 gone "$row"
  else chk "launch-sched: dispatch reached" bad; fi
  t "launch-sched: no ROW line" bash -c "! grep -q '^ROW ' '$o'"
  t "launch-sched: no LOCK LOST" bash -c "! grep -q 'LOCK LOST' '$o'"
  fake_empty && chk "launch-sched: no fake container" ok || chk "launch-sched: no fake container" bad
  t "launch-sched: no started attempt" bash -c "! grep -qs '\"state\":\"started\"' '$RDPSS_DIR/attempts.jsonl'"
  fc; [ "$fcrc" = 0 ] && chk "launch-sched: --force-cleanup rc 0" ok || chk "launch-sched: --force-cleanup rc 0 (rc=$fcrc)" bad
fi

# ---------------------------------------------------------------- 2b ledger-writer
# The shell's ledger writer (run.sh's build path, which --rows never reaches) is gated and RECORDED in lock/kids before `go`, and drive.py re-proves ownership before it
# writes. Driven directly from gate.sh: (a) the writer is a recorded process and its entry lands; (b) a lock replaced while the writer is held: rc 5, nothing written.
if want ledger-writer; then
  lw="$work/lw"; rm -rf "$lw" "$work/lh"; mkdir -p "$lw/ledger" "$work/lh"
  wr() { # $1 = hold dir or empty; runs gate.sh's ledger_sh under a fresh lock; prints rc
    ( export RDPSS_DIR="$lw" INV=lw-1 MODE=; die() { echo "$*" >&2; exit 9; }; export -f die 2>/dev/null; . "$here/gate.sh"; lock_take || exit 9
      export RDPSS_LOCK_DIR="$lw/lock" RDPSS_LOCK_TOKEN=lw-1; [ -z "$1" ] || export RDPSS_TEST_HOLD="shell-ledger:$1"; ledger_sh "dir /lw-x"; echo "rc=$?" ) 2>&1
  }
  out=$(wr ""); has_rc0=$(printf '%s' "$out" | grep -c '^rc=0$')
  [ "$has_rc0" = 1 ] && grep -q '^dir /lw-x$' "$lw/ledger/lw-1" && [ "$(grep -c . "$lw/lock/kids")" = 1 ] && chk "ledger-writer (a): entry written, the writer was recorded in lock/kids" ok || chk "ledger-writer (a): entry written, the writer recorded ($out)" bad
  rm -rf "$lw"; mkdir -p "$lw/ledger"; (wr "$work/lh" >"$work/lw.out") & wp=$!
  if waitf 30 exists "$work/lh/shell-ledger.reached"; then
    printf 'someone-else\n' >"$lw/lock/token"; : >"$work/lh/shell-ledger.release"; wait "$wp"
    grep -q 'LOCK LOST\|could not be recorded' "$work/lw.out" && [ ! -e "$lw/ledger/lw-1" ] && chk "ledger-writer (b): lock replaced while the writer is held: nothing written" ok || chk "ledger-writer (b): nothing written ($(cat "$work/lw.out"))" bad
  else chk "ledger-writer (b): hold reached" bad; kill "$wp" 2>/dev/null; fi
fi

# ---------------------------------------------------------------- 3 create-hang
if want create-hang; then reset
  FAKE_CREATE_HANG=600 tspawn "$here/run.sh" --rows; sh=$last
  if waitf 30 exists "$work/create.pid" && waitf 10 exists "$work/events.pid"; then
    cp=$(cat "$work/create.pid"); kill -KILL "$sh"; for p in $(lock_pids kids); do kill -KILL "$p" 2>/dev/null; done; kill -KILL "$(cat "$work/events.pid")" 2>/dev/null; sleep 0.3
    running "$cp" && chk "create-hang: control: the create client is live" ok || chk "create-hang: control: the create client is live" bad
    snap; fc
    [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $cp " && chk "create-hang: --force-cleanup refuses naming the client" ok || chk "create-hang: --force-cleanup refuses naming the client (rc=$fcrc)" bad
    fake_empty && same_lock && chk "create-hang: no container, lock untouched" ok || chk "create-hang: no container, lock untouched" bad
    reap; fc
    [ "$fcrc" = 3 ] && has "$work/fc.out" "UNRESOLVED" && chk "create-hang: after the client is gone: rc 3, UNRESOLVED" ok || chk "create-hang: after the client is gone: rc 3, UNRESOLVED (rc=$fcrc)" bad
  else chk "create-hang: the create was reached" bad; fi
fi

# ---------------------------------------------------------------- 4 term-create
if want term-create; then reset
  FAKE_CREATE_HANG=3 tspawn "$here/run.sh" --rows; sh=$last; o=$lastout
  if waitf 30 exists "$work/create.pid"; then
    kill -TERM "$sh"; wait "$sh"; rc=$?
    [ -s "$work/created.log" ] && chk "term-create: control: the released create completed" ok || chk "term-create: control: the released create completed" bad
    [ "$rc" = 143 ] && chk "term-create: exit 143" ok || chk "term-create: exit 143 (got $rc)" bad
    fake_empty && chk "term-create: no container remains" ok || chk "term-create: no container remains" bad
    ledger_clean && chk "term-create: the ledger is clean (settled)" ok || chk "term-create: the ledger is clean" bad
    [ ! -e "$RDPSS_DIR/lock" ] && chk "term-create: the lock is released" ok || chk "term-create: the lock is released" bad
    t "term-create: no LIVE CLIENT" bash -c "! grep -q 'LIVE CLIENT' '$o'"
    grep -q '"kind":"interrupted"' "$RDPSS_DIR/attempts.jsonl" 2>/dev/null && ! grep -q cleanup_failed "$RDPSS_DIR/attempts.jsonl" && chk "term-create: recorded interrupted, not cleanup_failed" ok || chk "term-create: recorded interrupted" bad
  else chk "term-create: the create was reached" bad; fi
fi

# ---------------------------------------------------------------- 7 unreadable-entry, 13 lock-file-missing
if want unreadable-entry; then reset
  d=$(dead_entry); mklock "$d" "12345|" "" ""; snap; fc
  [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: an unreadable entry" && same_lock && chk "unreadable-entry: refused, lock untouched" ok || chk "unreadable-entry: refused (rc=$fcrc)" bad
fi
if want lock-file-missing; then reset
  d=$(dead_entry); mklock "$d" "" "" ""; rm "$RDPSS_DIR/lock/clients"; snap; fc
  [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: an unreadable lock file" && same_lock && chk "lock-file-missing: refused, lock untouched" ok || chk "lock-file-missing: refused (rc=$fcrc)" bad
fi

# ---------------------------------------------------------------- 11 gate-inflight
if want gate-inflight; then reset; rm -rf "$work/g"
  gdrive 'gate_name=W; gated clients sh -c '"'"'grep -q "^inflight W " "$RDPSS_DIR/ledger/$INV" || exit 9'"'"'; echo "W=$?"; gate_name=X; gated clients sh -c "exit 7"; gate_name=Y; gated clients sh -c '"'"'echo "Error response from daemon: Conflict" >&2; exit 125'"'"'' >"$work/g.out" 2>&1
  L=$work/g/ledger/gt-$$
  has "$work/g.out" "W=0" && chk "gate-inflight: W saw its own inflight line before go" ok || chk "gate-inflight: W saw its own inflight line before go" bad
  hasre "$L" '^inflight W ' && hasre "$L" '^inflight X ' && hasre "$L" '^inflight Y ' && chk "gate-inflight: inflight W, X, Y" ok || chk "gate-inflight: inflight W, X, Y" bad
  has "$L" "settled W gt-$$" && has "$L" "settled Y gt-$$" && ! has "$L" "settled X" && chk "gate-inflight: settled W, Y; X (exit 7, no reply) stays unresolved" ok || chk "gate-inflight: settled W, Y; not X" bad
  rm -rf "$work/g"
fi

# ---------------------------------------------------------------- 12 ps-fails-live
if want ps-fails-live; then reset
  tspawn sleep 60; SL=$last; sl_entry="$SL|$(t_lstart "$SL")"; d=$(dead_entry)
  for mode in FAKE_PS_FAIL_FROM FAKE_PS_PARTIAL; do reset
    tspawn sleep 60; SL=$last; sl_entry="$SL|$(t_lstart "$SL")"; d=$(dead_entry)
    mklock "$d" "" "$sl_entry" ""; ledger_write inv "format gated-1" "container rdpss-itest-L inv"; fake_make rdpss-itest-L inv; cp "$RDPSS_DIR/ledger/inv" "$work/ledger.before"; snap
    if [ "$mode" = FAKE_PS_PARTIAL ]; then PATH="$work/psbin:$PATH" FAKE_PS_FAIL_FROM=1 FAKE_PS_PARTIAL=1 fc; else PATH="$work/psbin:$PATH" FAKE_PS_FAIL_FROM=1 fc; fi
    [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $SL (identity unreadable" && chk "ps-fails-live ($mode): LOCKED, identity unreadable" ok || chk "ps-fails-live ($mode): LOCKED (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
    exists "$work/fake/rdpss-itest-L" && cmp -s "$work/ledger.before" "$RDPSS_DIR/ledger/inv" && same_lock && chk "ps-fails-live ($mode): container, ledger, lock untouched" ok || chk "ps-fails-live ($mode): untouched" bad
  done
  # (c)/(d): a STOPPED launcher read through a ps that answers wrongly is never "dead"
  reset; tspawn sleep 60; SL=$last; kill -STOP "$SL"; sl_entry="$SL|$(t_lstart "$SL")"; sleep 0.3
  stopped "$SL" && chk "ps-fails-live (c): control: SL is stopped" ok || chk "ps-fails-live (c): control: SL is stopped" bad
  mklock "$sl_entry" "" "" ""; snap
  for v in "Tue Dec" "Tue Dec 15 05:46:31" "garbage" "Tue Dec 15 05:46:31 2026 x"; do
    rm -f "$PSN"; PATH="$work/psbin:$PATH" FAKE_PS_OUT0="$v" fc
    [ -s "$PSN" ] || um "ps-fails-live (c): shim not reached for '$v'"
    [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $SL (identity unreadable" && chk "ps-fails-live (c) '$v': --force-cleanup keeps the lock" ok || chk "ps-fails-live (c) '$v': --force-cleanup keeps the lock (rc=$fcrc)" bad
    PATH="$work/psbin:$PATH" FAKE_PS_OUT0="$v" python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
    [ "$vrc" = 1 ] && has "$work/v.out" "KEEP: gated lock, launcher $SL not confirmed gone" && same_lock && chk "ps-fails-live (c) '$v': lock-verdict KEEP, lock identical" ok || chk "ps-fails-live (c) '$v': lock-verdict KEEP (rc=$vrc: $(head -c 160 "$work/v.out"))" bad
  done
  # (d) M22: a well-formed DIFFERENT time with ps rc 1 is unknown, never dead
  PATH="$work/psbin:$PATH" FAKE_PS_FULL1=1 fc
  [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $SL (identity unreadable" && same_lock && chk "ps-fails-live (d): a well-formed time with ps rc 1 is unknown" ok || chk "ps-fails-live (d) (rc=$fcrc: $(head -c 160 "$work/fc.out"))" bad
  # known-positive, last: a well-formed different time with rc 0 IS dead
  PATH="$work/psbin:$PATH" FAKE_PS_OUT0='Mon Jan  1 00:00:00 2001' python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
  [ "$vrc" = 0 ] && has "$work/v.out" "REMOVABLE: gated" && chk "ps-fails-live: known-positive: a different well-formed time is REMOVABLE" ok || um "ps-fails-live: shim does not decide (rc=$vrc)"
fi

# ---------------------------------------------------------------- 14 late-create
if want late-create; then reset
  FAKE_DAEMON_DELAY=10 tspawn "$here/run.sh" --rows; sh=$last
  if waitf 30 exists "$work/create.pid" && waitf 10 exists "$work/events.pid"; then
    cp=$(cat "$work/create.pid"); kill -KILL "$sh"; for p in $(lock_pids kids); do kill -KILL "$p" 2>/dev/null; done; kill -KILL "$(cat "$work/events.pid")" "$cp" 2>/dev/null; sleep 0.3
    running "$(cat "$work/daemon.pid")" && fake_empty && chk "late-create: control: the delayed create is pending and nothing exists yet" ok || um "late-create: premise"
    fc
    [ "$fcrc" = 3 ] && hasre "$work/fc.out" 'UNRESOLVED rdpss-itest-' && has "$work/fc.out" "never delete it by hand" && has "$work/fc.out" "a new RDPSS_DIR" && chk "late-create: rc 3, UNRESOLVED, never by hand, new RDPSS_DIR" ok || chk "late-create: rc 3, UNRESOLVED (rc=$fcrc: $(head -c 300 "$work/fc.out"))" bad
    hasre "$RDPSS_DIR/ledger/"* '^inflight ' && chk "late-create: container and inflight kept" ok || chk "late-create: inflight kept" bad
    waitf 15 bash -c "[ -n \"\$(ls '$work/fake')\" ]" && chk "late-create: the container appeared" ok || chk "late-create: the container appeared" bad
    "$here/run.sh" --cleanup >"$work/c.out" 2>&1; rc=$?
    [ "$rc" = 0 ] && fake_empty && ledger_clean && has "$work/c.out" "nothing recorded remains" && chk "late-create: --cleanup removes it once it appears" ok || chk "late-create: --cleanup (rc=$rc: $(head -c 300 "$work/c.out"))" bad
  else chk "late-create: the create was reached" bad; fi
fi

# ---------------------------------------------------------------- 15/16 the released row through TERM / a killed scheduler
blocked_row() { # $1 hold point suffix; leaves the row live in the blocked memory gate, scheduler held after `go`
  FAKE_MEM_LOW=1 RDPSS_TEST_HOLD=dispatch-released:"$work/h" tspawn "$here/run.sh" --rows; sh=$last; o=$lastout
  waitf 30 exists "$work/h/dispatch-released.reached" || return 1
  waitf 30 bash -c "grep -q -- '-pg' '$work/created.log' 2>/dev/null" || return 1
  waitf 30 fake_empty || return 1
  read -r sched row <"$work/h/dispatch-released.reached"
}
if want term-after-go; then reset
  if blocked_row; then
    running "$row" && chk "term-after-go: control: the row is live in the blocked gate" ok || um "term-after-go: row not live"
    kill -TERM "$sh"; t "term-after-go: the shell exits" waitf 40 gone "$sh"; wait "$sh"; rc=$?
    [ "$rc" = 143 ] && chk "term-after-go: exit 143" ok || chk "term-after-go: exit 143 (got $rc)" bad
    t "term-after-go: the row is gone" waitf 30 gone "$row"
    has "$o" "INTERRUPTED" && ! has "$o" "LIVE DESCENDANT" && chk "term-after-go: INTERRUPTED, no LIVE DESCENDANT" ok || chk "term-after-go: INTERRUPTED ($(tail -c 300 "$o"))" bad
    fake_empty && ledger_clean && [ ! -e "$RDPSS_DIR/lock" ] && chk "term-after-go: no container, ledger clean, lock released" ok || chk "term-after-go: clean state" bad
  else chk "term-after-go: the blocked row was reached" bad; fi
fi
if want kill-sched-after-go; then reset
  if blocked_row; then
    kill -KILL "$sched"; t "kill-sched-after-go: the shell exits" waitf 20 gone "$sh"; wait "$sh"; rc=$?
    [ "$rc" = 2 ] && has "$o" "LIVE DESCENDANT: process $row in kids" && chk "kill-sched-after-go: rc 2, LIVE DESCENDANT names the row" ok || chk "kill-sched-after-go: rc 2 (rc=$rc: $(tail -c 300 "$o"))" bad
    [ -d "$RDPSS_DIR/lock" ] && running "$row" && ! hasre "$o" '^cleanup:' && chk "kill-sched-after-go: lock present, row live, no cleanup ran" ok || chk "kill-sched-after-go: lock kept" bad
    kill -TERM "$row"; waitf 30 gone "$row"; fc
    [ "$fcrc" = 0 ] && fake_empty && chk "kill-sched-after-go: --force-cleanup recovers" ok || chk "kill-sched-after-go: --force-cleanup recovers (rc=$fcrc: $(head -c 300 "$work/fc.out"))" bad
  else chk "kill-sched-after-go: the blocked row was reached" bad; fi
fi

# ---------------------------------------------------------------- 17 ledger-crash
if want ledger-crash; then reset
  ledger_write inv1 "format gated-1" "container rdpss-itest-P inv1" "container rdpss-itest-X inv1" "inflight rdpss-itest-X inv1 $(date +%s)"; fake_make rdpss-itest-P inv1
  for pt in mid_write pre_replace; do
    rm -rf "$work/lbefore"; cp -R "$RDPSS_DIR/ledger" "$work/lbefore"
    RDPSS_TEST_CRASH=$pt python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" >/dev/null 2>&1; rc=$?
    [ "$rc" = 97 ] && chk "ledger-crash $pt: the crash fired (rc 97)" ok || chk "ledger-crash $pt: the crash fired (rc=$rc)" bad
    find "$RDPSS_DIR/ledger" -name '.inv1.tmp.*' -delete 2>/dev/null; cmp -s "$work/lbefore/inv1" "$RDPSS_DIR/ledger/inv1" && chk "ledger-crash $pt: the ledger is byte-identical" ok || chk "ledger-crash $pt: byte-identical" bad
    fake_make rdpss-itest-P inv1
  done
  python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" >"$work/c1.out" 2>&1; rc=$?
  [ "$rc" = 3 ] && has "$work/c1.out" "UNRESOLVED rdpss-itest-X" && chk "ledger-crash: plain cleanup rc 3, UNRESOLVED X" ok || chk "ledger-crash: plain cleanup (rc=$rc)" bad
  [ "$(cat "$RDPSS_DIR/ledger/inv1")" = "$(printf '%s\n' 'format gated-1' 'container rdpss-itest-X inv1' "$(grep '^inflight' "$RDPSS_DIR/ledger/inv1")")" ] && ! exists "$work/fake/rdpss-itest-P" && [ -z "$(find "$RDPSS_DIR/ledger" -name '*tmp*')" ] && chk "ledger-crash: kept exactly marker, X's container and inflight; P removed" ok || chk "ledger-crash: kept lines" bad
  fake_make rdpss-itest-X inv1
  python3 -I "$here/drive.py" cleanup "$RDPSS_DIR" >"$work/c2.out" 2>&1; rc=$?
  [ "$rc" = 0 ] && fake_empty && [ ! -e "$RDPSS_DIR/ledger/inv1" ] && chk "ledger-crash: once X appears, cleanup rc 0 and the file is gone" ok || chk "ledger-crash: second cleanup (rc=$rc)" bad
fi

# ---------------------------------------------------------------- 18 eperm-recycled
if want eperm-recycled; then reset
  out=$(bash -c 'LC_ALL=C kill -0 1' 2>&1); case $out in *'Operation not permitted'*) ctl=1 ;; *) ctl=0 ;; esac
  if [ "$ctl" = 0 ]; then um "eperm-recycled: running as root"; else
    d=$(dead_entry); mklock "$d" "1|Thu Jan  1 00:00:00 1970" "" ""; fc
    [ "$fcrc" = 0 ] && has "$work/fc.out" "nothing recorded remains" && [ ! -e "$RDPSS_DIR/lock" ] && chk "eperm-recycled: a recycled root pid is dead by start time" ok || chk "eperm-recycled: first (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
    mklock "$d" "1|$(t_lstart 1)" "" ""; snap; fc
    [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process 1 " && same_lock && chk "eperm-recycled: the same start time is live" ok || chk "eperm-recycled: second (rc=$fcrc)" bad
  fi
fi

# ---------------------------------------------------------------- 19 identity-agrees
if want identity-agrees; then reset
  tspawn sleep 30; P=$last
  a=$(gdrive "proc_id $P" 2>/dev/null); b=$(python3 -I -c "import sys; sys.path.insert(0,'$here'); import drive; print(drive.proc_id($P))")
  [ -n "$a" ] && [ "$a" = "$b" ] && [ "$a" = "${a% }" ] && chk "identity-agrees (a): shell and Python read the same, no trailing space" ok || chk "identity-agrees (a): '$a' vs '$b'" bad
  # (c) TZ: a STOPPED launcher read under different ambient zones
  reset; tspawn sleep 60; SZ=$last; kill -STOP "$SZ"; sleep 0.3
  stopped "$SZ" && chk "identity-agrees (c): control: SZ is stopped" ok || chk "identity-agrees (c): control: SZ is stopped" bad
  tk=$(TZ=Asia/Tokyo LC_ALL=C ps -o lstart= -p "$SZ" | sed 's/^ *//;s/ *$//'); ut=$(TZ=UTC LC_ALL=C ps -o lstart= -p "$SZ" | sed 's/^ *//;s/ *$//')
  [ "$tk" != "$ut" ] || um "identity-agrees (c): TZ not honoured by ps"
  R=$(TZ=America/New_York gdrive "proc_id $SZ" 2>/dev/null); R2=$(TZ=Asia/Tokyo python3 -I -c "import sys; sys.path.insert(0,'$here'); import drive; print(drive.proc_id($SZ))")
  [ -n "$R" ] && [ "$R" = "$R2" ] && chk "identity-agrees (c): R = R' byte for byte under different ambient TZ" ok || chk "identity-agrees (c): R='$R' R'='$R2'" bad
  d=$(dead_entry)
  for Z in Asia/Tokyo America/New_York UTC; do
    for which in z1 z2; do
      if [ $which = z1 ]; then mklock "$R" "" "" ""; where=pid; else mklock "$d" "$R2" "" ""; where=kids; fi; snap
      TZ=$Z "$here/run.sh" --force-cleanup >"$work/fc.out" 2>&1; rc=$?
      [ "$rc" != 0 ] && has "$work/fc.out" "LOCKED: process $SZ in $where" && chk "identity-agrees (c) $which TZ=$Z: --force-cleanup keeps the lock" ok || chk "identity-agrees (c) $which TZ=$Z: --force-cleanup (rc=$rc: $(head -c 200 "$work/fc.out"))" bad
      TZ=$Z python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
      [ "$vrc" = 1 ] && has "$work/v.out" "not confirmed gone" && same_lock && chk "identity-agrees (c) $which TZ=$Z: lock-verdict keeps it, lock identical" ok || chk "identity-agrees (c) $which TZ=$Z: lock-verdict (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
    done
  done
  # z3: a pre-pin build's five files (no format): written in Tokyo time; z3m: the same, marked (known-positive)
  K="$SZ|$tk"; mklock "$K" "" "" ""; rm "$RDPSS_DIR/lock/format"; snap
  "$here/run.sh" --force-cleanup >"$work/fc.out" 2>&1; rc=$?
  [ "$rc" != 0 ] && has "$work/fc.out" "LOCKED: lock/format is not" && chk "identity-agrees (c) z3: an unmarked lock is never judged by start time (shell)" ok || chk "identity-agrees (c) z3 shell (rc=$rc: $(head -c 200 "$work/fc.out"))" bad
  python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
  [ "$vrc" = 1 ] && has "$work/v.out" "KEEP: legacy or unidentified lock, launcher $SZ not confirmed gone" && same_lock && chk "identity-agrees (c) z3: lock-verdict keeps it" ok || chk "identity-agrees (c) z3 verdict (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
  mklock "$K" "" "" ""
  python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
  [ "$vrc" = 0 ] && has "$work/v.out" "REMOVABLE: gated" && chk "identity-agrees (c) z3m: the same bytes, marked, are judged by start time (known-positive)" ok || um "identity-agrees: the marker does not decide (rc=$vrc)"
  stopped "$SZ" && chk "identity-agrees (c): SZ still stopped" ok || chk "identity-agrees (c): SZ still stopped" bad
fi

# ---------------------------------------------------------------- 20 recon-orphan
if want recon-orphan; then reset
  ledger_write old1 "format gated-1" "container rdpss-itest-P old1"; fake_make rdpss-itest-P old1
  tspawn env RDPSS_TEST_HOLD=recon-pre-replace:"$work/h" "$here/run.sh" --cleanup; sh=$last
  if waitf 20 exists "$work/h/recon-pre-replace.reached"; then
    read -r wk _ <"$work/h/recon-pre-replace.reached"; rm -rf "$work/lbefore"; cp -R "$RDPSS_DIR/ledger" "$work/lbefore"
    kill -KILL "$sh"; sleep 0.3; running "$wk" && chk "recon-orphan: control: the worker outlived the shell" ok || um "recon-orphan: worker gone"
    fc
    [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $wk " && diff -r "$work/lbefore" "$RDPSS_DIR/ledger" >/dev/null && [ -d "$RDPSS_DIR/lock" ] && chk "recon-orphan: refused while the worker lives; ledger and lock untouched" ok || chk "recon-orphan: refused (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
    : >"$work/h/recon-pre-replace.release"; t "recon-orphan: the worker exits" waitf 10 gone "$wk"
    fc
    [ "$fcrc" = 0 ] && has "$work/fc.out" "nothing recorded remains" && fake_empty && [ ! -e "$RDPSS_DIR/ledger/old1" ] && [ ! -e "$RDPSS_DIR/lock" ] && chk "recon-orphan: recovery completes" ok || chk "recon-orphan: recovery (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
  else chk "recon-orphan: the worker reached its hold" bad; fi
fi

# ---------------------------------------------------------------- 21 observer-left
if want observer-left; then reset
  FAKE_MEM_LOW=1 tspawn env RDPSS_TEST_HOLD=on-exit:"$work/h" "$here/run.sh" --rows; sh=$last; o=$lastout
  if waitf 30 bash -c "grep -q -- '-pg' '$work/created.log' 2>/dev/null" && waitf 10 exists "$work/events.pid"; then
    read -r sched row <<<"$(lock_pids kids | tr '\n' ' ')"; ev=$(cat "$work/events.pid")
    kill -STOP "$sched"; [ -z "$row" ] || kill -KILL "$row"; kill -KILL "$sched"
    if waitf 20 exists "$work/h/on-exit.reached"; then
      running "$ev" && grep -qF "$ev|" "$RDPSS_DIR/lock/observers" && chk "observer-left: control: the reader is live and recorded in observers" ok || chk "observer-left: control" bad
      : >"$work/h/on-exit.release"; wait "$sh"; rc=$?
      [ "$rc" = 2 ] && has "$o" "LIVE OBSERVER: process $ev in observers" && [ -d "$RDPSS_DIR/lock" ] && ledger_clean && chk "observer-left: rc 2, LIVE OBSERVER, lock kept, ledger clean" ok || chk "observer-left (rc=$rc: $(tail -c 300 "$o"))" bad
      fc; [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $ev " && chk "observer-left: recovery refuses while the reader lives" ok || chk "observer-left: recovery refuses (rc=$fcrc)" bad
      kill -KILL "$ev"; sleep 0.3; fc; [ "$fcrc" = 0 ] && [ ! -e "$RDPSS_DIR/lock" ] && chk "observer-left: recovery after the reader is gone" ok || chk "observer-left: recovery (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
    else chk "observer-left: on-exit reached" bad; fi
  else chk "observer-left: the row reached its blocked gate" bad; fi
fi

# ---------------------------------------------------------------- 24 legacy-paused
if want legacy-paused; then reset
  mkdir -p "$work/lp/resident-daemon-pss"
  cat >"$work/lp/resident-daemon-pss/run.sh" <<'LP'
#!/usr/bin/env bash
# stand-in for ec913b40's launcher, paused between build commands: a lock with pid/kids only, one ledger line, STOP
mkdir -p "$RDPSS_DIR/lock" "$RDPSS_DIR/ledger"; printf '%s\n' "$PIDLINE" >"$RDPSS_DIR/lock/pid"; [ "${PIDLINE:-x}" != "__none__" ] || rm -f "$RDPSS_DIR/lock/pid"
: >"$RDPSS_DIR/lock/kids"; echo "dir $RDPSS_DIR/fx.L" >"$RDPSS_DIR/ledger/L"
kill -STOP $$; touch "$RDPSS_DIR/resumed"
LP
  chmod +x "$work/lp/resident-daemon-pss/run.sh"
  lp() { rm -rf "$work/lp/d"; mkdir -p "$work/lp/d"; PIDLINE="$1" RDPSS_DIR=$work/lp/d tspawn bash "$work/lp/resident-daemon-pss/run.sh"; waitf 5 exists "$work/lp/d/ledger/L"; sleep 0.3; }
  vd() { python3 -I "$here/drive.py" lock-verdict "$work/lp/d" >"$work/v.out" 2>&1; vrc=$?; }
  for pl in "" "garbage" "__none__"; do
    lp "$pl"; L1=$last; stopped "$L1" && ctl=ok || ctl=bad
    vd; [ "$vrc" = 1 ] && has "$work/v.out" "KEEP: legacy or unidentified lock, lock/pid unreadable" && has "$work/v.out" "a new RDPSS_DIR" && [ "$ctl" = ok ] && chk "legacy-paused (a) '$pl': KEEP, the launcher is stopped (control)" ok || chk "legacy-paused (a) '$pl' (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
    RDPSS_DIR=$work/lp/d "$here/run.sh" --force-cleanup >"$work/fc.out" 2>&1; rc=$?
    [ "$rc" != 0 ] && has "$work/fc.out" "LOCKED: an unreadable lock file" && chk "legacy-paused (a) '$pl': --force-cleanup refuses" ok || chk "legacy-paused (a) '$pl': --force-cleanup (rc=$rc: $(head -c 200 "$work/fc.out"))" bad
    reap
  done
  lp ""; L1=$last; kill -CONT "$L1" 2>/dev/null; kill -STOP "$L1"; reap; lp "x"  # premise: nothing of the documented searches lists the stand-in
  L1=$last; printf '%s|%s\n' "$L1" "$(LC_ALL=C ps -o lstart= -p "$L1" | sed 's/^ *//')" >"$work/lp/d/lock/pid"  # unpinned on purpose: the legacy writer
  if pgrep -f "^rdpss-launcher\[" | grep -qx "$L1" || pgrep -f 'drive\.py|rdpss-gate' | grep -qx "$L1" || pgrep -f 'docker (create|start|run) .*rdpss-' | grep -qx "$L1"; then um "legacy-paused: premise (a documented search lists the stand-in)"; fi
  vd; [ "$vrc" = 1 ] && has "$work/v.out" "launcher $L1 not confirmed gone" && chk "legacy-paused (b): the legacy writer's ambient-lstart record, launcher stopped: KEEP" ok || chk "legacy-paused (b) (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
  kill -KILL "$L1"; wait "$L1" 2>/dev/null; sleep 0.2
  vd; [ "$vrc" = 0 ] && has "$work/v.out" "REMOVABLE: legacy or unidentified" && chk "legacy-paused (d): the launcher confirmed gone (No such process): REMOVABLE" ok || chk "legacy-paused (d) (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
  tspawn sleep 30; S=$last; printf '%s|Thu Jan  1 00:00:00 1970\n' "$S" >>"$work/lp/d/lock/kids"
  vd; [ "$vrc" = 1 ] && has "$work/v.out" "in lock/kids" && chk "legacy-paused (d): a live recorded kid keeps a legacy lock" ok || chk "legacy-paused (d) kid (rc=$vrc: $(head -c 200 "$work/v.out"))" bad
  ! exists "$work/lp/d/resumed" && chk "legacy-paused: the stand-in never resumed" ok || chk "legacy-paused: resumed" bad
fi

# ---------------------------------------------------------------- 25 pid-parity: the shell and Python judge the same lock bytes the same way
if want pid-parity; then reset
  tspawn sleep 60; SL_P=$last; kill -STOP "$SL_P"; sleep 0.3; SLE="$SL_P|$(t_lstart "$SL_P")"; DL=$(dead_entry); SLs=${SLE%?}
  pp() { # $1 pid-file bytes ($'..' ok), $2 kids bytes; sets shell_held, py_held
    local d=$RDPSS_DIR/lock; rm -rf "$d"; mkdir -p "$d"; printf '%b' "$1" >"$d/pid"; printf '%b' "${2:-}" >"$d/kids"; : >"$d/clients"; : >"$d/observers"; echo "$INV" >"$d/token"; echo "$LF" >"$d/format"
    if bash -c '. "$1/gate.sh"; RDPSS_DIR=$2; lock_live >/dev/null' _ "$here" "$RDPSS_DIR"; then shell_held=1; else shell_held=0; fi
    python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1 && py_held=0 || py_held=1
    if has "$work/v.out" "Traceback"; then py_held=9; fi   # a crash is not a KEEP (O27)
  }
  agree=0; total=0
  fx() { # name pidbytes kidsbytes expect(held|free)
    pp "$2" "$3"; total=$((total + 1)); local want=1; [ "$4" = free ] && want=0
    if [ "$shell_held" = "$want" ] && [ "$py_held" = "$want" ]; then agree=$((agree + 1)); else chk "pid-parity: '$1' shell_held=$shell_held py_held=$py_held want $4 ($(head -c 120 "$work/v.out"))" bad; fi
  }
  nl='\n'
  fx empty '' '' held; fx newline "$nl" '' held; fx garbage garbage '' held; fx "space-DL" " $DL" '' held; fx "DL-CR" "$DL\r" '' held
  fx DL "$DL" '' free; fx DL-nl "$DL$nl" '' free; fx "DL-DL" "$DL$nl$DL" '' held; fx "SL-less-4" "${SLE%????}" '' held; fx SL "$SLE" '' held
  fx "DL-sp" "$DL " '' held; fx "DL kids-DL" "$DL" "$DL" free; fx "DL kids-SL" "$DL" "$SLE" held; fx "DL kids-SL-1" "$DL" "$SLs" held
  fx "huge pid" '99999999999999999999|Mon Jan  1 00:00:00 2001' '' held; fx "non-utf8" '\xff\xfe|x' '' held
  [ "$agree" = "$total" ] && chk "pid-parity: $agree of $total agree (held iff KEEP, free exactly for the dead single record)" ok || chk "pid-parity: only $agree of $total agree" bad
  # (c) an unreadable token: both refuse
  mklock "$DL" "" "" ""; chmod 000 "$RDPSS_DIR/lock/token"
  if cat "$RDPSS_DIR/lock/token" >/dev/null 2>&1; then um "pid-parity (c): running as root"; else
    fc; python3 -I "$here/drive.py" lock-verdict "$RDPSS_DIR" >"$work/v.out" 2>&1; vrc=$?
    has "$work/fc.out" "LOCKED: an unreadable lock file" && [ "$vrc" = 1 ] && has "$work/v.out" "KEEP: gated lock, lock/token unreadable" && chk "pid-parity (c): an unreadable token is refused on both paths" ok || chk "pid-parity (c) (rc=$vrc)" bad
  fi; chmod 644 "$RDPSS_DIR/lock/token" 2>/dev/null
fi

# ---------------------------------------------------------------- tier 2: 5 launch-noid, 6 lock-init, 8 kids-reread, 9 gate-loop, 10 term-gate-clients, 22 term-create-released, 23 legacy-late
if want launch-noid; then reset
  for v in a b; do rm -rf "$RDPSS_DIR/lock" "$RDPSS_DIR/ledger" "$PSN"
    if [ $v = a ]; then PATH="$work/psbin:$PATH" FAKE_PS_FAIL_FROM=2 timeout 60 "$here/run.sh" --rows >"$work/n.out" 2>&1; else PATH="$work/psbin:$PATH" FAKE_PS_FAIL_FROM=2 FAKE_PS_EMPTY0=1 timeout 60 "$here/run.sh" --rows >"$work/n.out" 2>&1; fi
    has "$work/n.out" "LAUNCH REFUSED" && ! has "$work/n.out" "DISPATCH" && ! has "$work/n.out" "LOCK LOST" && fake_empty && chk "launch-noid ($v): LAUNCH REFUSED, no DISPATCH, no LOCK LOST, no container" ok || chk "launch-noid ($v): ($(head -c 300 "$work/n.out"))" bad
  done
fi
if want lock-init; then reset
  PATH="$work/psbin:$PATH" FAKE_PS_FAIL_FROM=1 timeout 60 "$here/run.sh" --rows >"$work/n.out" 2>&1; rc=$?
  [ "$rc" = 2 ] && has "$work/n.out" "LOCK NOT TAKEN" && ! has "$work/n.out" "DISPATCH" && [ ! -e "$RDPSS_DIR/lock" ] && chk "lock-init: rc 2, LOCK NOT TAKEN, no DISPATCH, no lock" ok || chk "lock-init (rc=$rc: $(head -c 300 "$work/n.out"))" bad
fi
if want kids-reread; then reset
  tspawn sleep 60; A=$last; tspawn sleep 60; B=$last; mklock "$A|Thu Jan  1 00:00:00 1970" "" "" ""
  hl="$B|$(t_lstart "$B")"; PATH="$work/psbin:$PATH" FAKE_PS_HOOK="$A" FAKE_PS_HOOK_LINE="$hl" fc
  exists "$PSN.hooked" && has "$RDPSS_DIR/lock/kids" "$B|" && chk "kids-reread: control: the hook ran and kids holds B" ok || um "kids-reread: hook did not run"
  [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED: process $B " && chk "kids-reread: a kid added during the read is seen (LOCKED)" ok || chk "kids-reread: LOCKED (rc=$fcrc: $(head -c 200 "$work/fc.out"))" bad
fi
if want gate-loop; then reset
  n_ok=0; for i in 1 2 3; do "$here/run.sh" --row bogus 4 q >"$work/gl.$i" 2>&1; rc=$?; has "$work/gl.$i" "REFUSED:" && [ "$rc" = 64 ] && ! has "$work/gl.$i" "LAUNCH REFUSED" && ! has "$work/gl.$i" "No such file" && n_ok=$((n_ok + 1)); done
  [ "$n_ok" = 3 ] && chk "gate-loop: 3 of 3 launches REFUSED rc 64, 0 LAUNCH REFUSED, 0 No such file" ok || chk "gate-loop: only $n_ok of 3" bad
fi
if want term-gate-clients; then reset; rm -rf "$work/g"
  tspawn env RDPSS_DIR="$work/g" INV="gt-$$" MODE=--rows RDPSS_TEST_HOLD="shell-clients:$work/h" bash -c 'die(){ echo "$*" >&2; exit 2; }; . "$1"; export RDPSS_DIR INV; mkdir -p "$RDPSS_DIR/ledger" "$RDPSS_DIR/logs"; lock_take || exit 9; trap "fwd 143" TERM; eval "$2"' _ "$here/gate.sh" "gate_name=X; gated clients sh -c 'touch $work/ran'"
  dr=$last
  if waitf 10 exists "$work/h/shell-clients.reached"; then
    wr=$(cat "$work/h/shell-clients.reached"); kill -TERM "$dr"; waitf 5 gone "$dr" && chk "term-gate-clients: the driver exits within 5 s" ok || { chk "term-gate-clients: the driver exits within 5 s" bad; kill -KILL "$dr"; }
    wait "$dr" 2>/dev/null; rc=$?
    [ "$rc" = 143 ] && chk "term-gate-clients: rc 143" ok || chk "term-gate-clients: rc 143 (got $rc)" bad
    gone "$wr" && ! exists "$work/ran" && ! has "$work/g/ledger/gt-$$" "inflight X" && chk "term-gate-clients: wrapper gone, the command never ran, no inflight X" ok || chk "term-gate-clients: wrapper gone / nothing ran" bad
  else chk "term-gate-clients: the hold was reached" bad; fi
  rm -rf "$work/g" "$work/ran"
fi
if want term-create-released; then reset
  FAKE_RM_FAIL=1 RDPSS_TEST_HOLD=create-released:"$work/h" tspawn "$here/run.sh" --rows; sh=$last; o=$lastout
  if waitf 30 exists "$work/h/create-released.reached"; then
    kill -TERM "$sh"; waitf 30 bash -c "grep -q 'TERM deferred' '$o'" && chk "term-create-released: control: TERM deferred before the release" ok || chk "term-create-released: TERM deferred" bad
    : >"$work/h/create-released.release"; wait "$sh"; rc=$?
    L=$(find "$RDPSS_DIR/ledger" -type f 2>/dev/null | head -1)
    [ -n "$L" ] && hasre "$L" '^settled .*-pg ' && hasre "$L" '^inflight .*-pg ' && hasre "$L" '^container .*-pg ' && chk "term-create-released: settled beside inflight and container" ok || chk "term-create-released: settled (ledger: $(cat "$RDPSS_DIR"/ledger/* 2>/dev/null | head -5 | tr '\n' ';'))" bad
    has "$work/created.log" "-pg" && ! has "$o" "LIVE CLIENT" && ! hasre "$o" '^cleanup: UNRESOLVED' && [ "$rc" = 2 ] && chk "term-create-released: the released create finished, no LIVE CLIENT/UNRESOLVED, rc 2 (rm refused)" ok || chk "term-create-released: (rc=$rc: $(tail -c 300 "$o"))" bad
    unset FAKE_RM_FAIL; fc; [ "$fcrc" = 0 ] && fake_empty && chk "term-create-released: recovery rc 0, no container" ok || chk "term-create-released: recovery (rc=$fcrc)" bad
  else chk "term-create-released: the hold was reached" bad; fi
fi
if want legacy-late; then reset
  ledger_write old0 "container rdpss-itest-Q old0"; cp "$RDPSS_DIR/ledger/old0" "$work/ledger.before"; fc
  [ "$fcrc" = 3 ] && has "$work/fc.out" "UNRESOLVED rdpss-itest-Q" && has "$work/fc.out" "predates the gated harness" && cmp -s "$work/ledger.before" "$RDPSS_DIR/ledger/old0" && chk "legacy-late: rc 3, UNRESOLVED, predates the gated harness, ledger identical" ok || chk "legacy-late: first (rc=$fcrc: $(head -c 300 "$work/fc.out"))" bad
  fake_make rdpss-itest-Q old0; "$here/run.sh" --cleanup >"$work/c.out" 2>&1; rc=$?
  [ "$rc" = 0 ] && fake_empty && [ ! -e "$RDPSS_DIR/ledger/old0" ] && has "$work/c.out" "nothing recorded remains" && chk "legacy-late: once it appears --cleanup removes it" ok || chk "legacy-late: second (rc=$rc)" bad
fi

# ---------------------------------------------------------------- the older cases: TERM, a removal the shim refuses, and a KILLed shell
run_case() { # $1 label, $2 remove-fails (1/"")
  reset; [ -z "$2" ] || export FAKE_RM_FAIL=1
  tspawn "$here/run.sh" --rows; sh=$last
  waitf 30 bash -c "[ -n \"\$(ls '$work/fake' 2>/dev/null)\" ]" && chk "$1: a row is live (a container exists) when the signal is sent" ok || chk "$1: a row is live when the signal is sent" bad
  sleep 1
}
if want term; then run_case term ""; kill -TERM "$sh"; wait "$sh"; rc=$?
  [ "$rc" = 143 ] && chk "term: exit 143" ok || chk "term: exit 143 (got $rc)" bad
  fake_empty && chk "term: no container remains" ok || chk "term: no container remains" bad
  ledger_clean && chk "term: the ledger is empty" ok || chk "term: the ledger is empty" bad
  [ ! -e "$RDPSS_DIR/lock" ] && chk "term: the lock is released" ok || chk "term: the lock is released" bad
  grep -q '"state":"classified"' "$RDPSS_DIR/attempts.jsonl" && grep -q '"kind":"interrupted"' "$RDPSS_DIR/attempts.jsonl" && chk "term: the attempt is recorded as interrupted" ok || chk "term: the attempt is recorded as interrupted" bad
fi
if want stuck; then run_case stuck 1; kill -TERM "$sh"; wait "$sh"; rc=$?
  [ "$rc" = 2 ] && chk "stuck: exit 2" ok || chk "stuck: exit 2 (got $rc)" bad
  [ -n "$(ls "$work/fake")" ] && chk "stuck: the container the shim would not remove is still recorded" ok || chk "stuck: container remains" bad
  [ -d "$RDPSS_DIR/lock" ] && chk "stuck: the lock is KEPT" ok || chk "stuck: the lock is KEPT" bad
  "$here/run.sh" --rows >"$work/out.next" 2>&1; rc=$?
  [ "$rc" != 0 ] && grep -q "STALE LOCK" "$work/out.next" && chk "stuck: a later --rows is refused by the stale lock" ok || chk "stuck: a later --rows is refused (rc=$rc: $(head -c 200 "$work/out.next"))" bad
  unset FAKE_RM_FAIL; fc
  [ "$fcrc" = 0 ] && fake_empty && [ ! -e "$RDPSS_DIR/lock" ] && ledger_clean && chk "stuck: --force-cleanup recovers" ok || chk "stuck: --force-cleanup recovers (rc=$fcrc)" bad
fi
if want kill; then run_case kill ""; kill -KILL "$sh"; wait "$sh" 2>/dev/null; sleep 0.3
  live=""; for p in $(lock_pids kids); do kill -0 "$p" 2>/dev/null && live="$live $p"; done
  [ -n "$live" ] && chk "kill: the scheduler or row outlived the killed shell (so the case means something)" ok || chk "kill: a recorded process outlived the shell" bad
  fc; [ "$fcrc" != 0 ] && has "$work/fc.out" "LOCKED" && chk "kill: --force-cleanup refuses while they live" ok || chk "kill: --force-cleanup refuses while they live (rc=$fcrc)" bad
  "$here/run.sh" --cleanup >"$work/c1.out" 2>&1; rc=$?
  [ "$rc" != 0 ] && has "$work/c1.out" "LOCKED" && chk "kill: --cleanup refuses while they live" ok || chk "kill: --cleanup refuses while they live (rc=$rc)" bad
  [ -n "$(ls "$work/fake")" ] && [ -d "$RDPSS_DIR/lock" ] && chk "kill: the container and the lock were not touched" ok || chk "kill: the container and the lock were not touched" bad
  reap
  "$here/run.sh" --cleanup >"$work/c2.out" 2>&1; rc=$?
  [ "$rc" != 0 ] && has "$work/c2.out" "STALE LOCK" && chk "kill: with every process gone the lock is stale" ok || chk "kill: with every process gone the lock is stale (rc=$rc: $(head -c 200 "$work/c2.out"))" bad
  fc; [ "$fcrc" = 0 ] && fake_empty && [ ! -e "$RDPSS_DIR/lock" ] && ledger_clean && chk "kill: --force-cleanup then recovers" ok || chk "kill: --force-cleanup then recovers (rc=$fcrc)" bad
fi

if [ -n "${RDPSS_CASES:-}" ]; then for c in $RDPSS_CASES; do case " $ran_cases " in *" $c "*) ;; *) echo "UNMEASURED: case $c not run"; unmeasured=$((unmeasured + 1)) ;; esac; done; fi
echo "interrupt_test: $([ $fails = 0 ] && echo all passed || echo "$fails FAILED")$([ $unmeasured = 0 ] || echo ", $unmeasured UNMEASURED")"
[ $fails != 0 ] && exit 1; [ $unmeasured != 0 ] && exit 2; exit 0
