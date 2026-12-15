# shellcheck shell=bash
# shellcheck disable=SC2016,SC2094   # GATE_SH is a script for a child shell; `cat` of a lock file is not written in that pipeline
# cleat#4426: the launch gate, the recovery lock and process identity. Sourced by run.sh (needs RDPSS_DIR, INV, MODE, die). README, "Recovery lock".
# Rules: nothing that may create or dispatch starts before its parent records it and re-checks the lock; "gone" means CONFIRMED gone; a TERM never
# abandons a released creator. Lock directory, six files: pid (the shell's pid|lstart), kids (scheduler, row, py_sh workers, the ledger writer), clients (docker CLIs that
# may create), observers (the `docker events` reader), token ($INV), format ($LOCK_FORMAT, written last: every record was read with TZ=UTC LC_ALL=C).
GATE_SH='IFS= read -r g || exit 5; [ "$g" = go ] || exit 5; exec "$@" </dev/null'
gate_n=0; child=""; child_kind=""; gate_name=""; gate_ef=/dev/null; released=0
LOCK_FORMAT=rdpss-lock-utc-1  # the identity format, ONE definition (drive.py's LOCK_FORMAT: unit `gate: one LOCK_FORMAT`)

gate_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

lstart() { # TZ and locale PINNED: the same process reads the same text under any ambient TZ. Trimmed as .strip(); rc 1 if ps failed. ONLY caller: proc_id
  local s; s=$(TZ=UTC LC_ALL=C ps -o lstart= -p "$1" 2>/dev/null 4>&-) || return 1
  s=${s#"${s%%[![:space:]]*}"}; s=${s%"${s##*[![:space:]]}"}; printf '%s\n' "$s"
}
# One record format, drive.py's ENTRY: digits|UTC, C-locale lstart, whole. A truncated record fails it, so it never reads as "a different start time".
LSG='[[:upper:]][[:lower:]][[:lower:]] [[:upper:]][[:lower:]][[:lower:]] [ 0-9][0-9] [0-9][0-9]:[0-9][0-9]:[0-9][0-9] [0-9][0-9][0-9][0-9]'
# shellcheck disable=SC2254   # $LSG is a glob pattern ON PURPOSE
entry_ok() { case ${1%%|*} in ''|*[!0-9]*) return 1 ;; esac; case ${1#*|} in $LSG) return 0 ;; esac; return 1; }
proc_id() { local s; s=$(lstart "$1") && entry_ok "$1|$s" || return 1; printf '%s|%s\n' "$1" "$s"; }  # writes only what entry_ok reads
proc_state() { # pid|lstart -> live|dead|unknown; dead ONLY on confirmed absence or a start time READ, WELL-FORMED and different, of a WELL-FORMED record
  local p=${1%%|*} e now
  entry_ok "$1" || { echo unknown; return; }
  if ! e=$(LC_ALL=C kill -0 "$p" 2>&1); then
    case "$e" in *'No such process'*) echo dead; return ;; *'Operation not permitted'*) ;; *) echo unknown; return ;; esac  # EPERM: compare start times
  fi
  # the FRESH identity goes through proc_id (entry_ok), as Python's goes through its proc_id (ENTRY)
  if now=$(proc_id "$p"); then if [ "$now" = "$1" ]; then echo live; else echo dead; fi; else echo unknown; fi
}
lock_read() { # ONE snapshot, each file on its own (no concatenation); rc 1 if ANY of the five is missing or unreadable
  local d=$RDPSS_DIR/lock
  lk_pid=$(cat "$d/pid" 2>/dev/null) && lk_kids=$(cat "$d/kids" 2>/dev/null) && lk_clients=$(cat "$d/clients" 2>/dev/null) \
    && lk_observers=$(cat "$d/observers" 2>/dev/null) && lk_token=$(cat "$d/token" 2>/dev/null)
}
lock_marked() { [ "$(cat "$RDPSS_DIR/lock/format" 2>/dev/null)" = "$LOCK_FORMAT" ]; }  # after lock_read: a legacy lock still reads "an unreadable lock file"
lock_live() { # prints why held; rc 1 ONLY when the lock is marked, lock/pid is ONE well-formed record, it and every entry are confirmed dead, and two snapshots agree
  local f l e unk P K C O T t=0
  while [ $t -lt 5 ]; do
    lock_read || { echo "an unreadable lock file in $RDPSS_DIR/lock"; return 0; }
    lock_marked || { echo "lock/format is not $LOCK_FORMAT: start times of unknown time zone prove nothing (README, Recovery lock)"; return 0; }
    P=$lk_pid K=$lk_kids C=$lk_clients O=$lk_observers T=$lk_token
    entry_ok "$P" || { echo "lock/pid holds no single well-formed launcher record ('$(printf '%s' "$P" | head -1 | LC_ALL=C cut -c1-40)'): its exit cannot be confirmed (README, Recovery lock)"; return 0; }
    unk=""
    for f in pid kids clients observers; do
      case $f in pid) e=$P ;; kids) e=$K ;; clients) e=$C ;; observers) e=$O ;; esac
      while IFS= read -r l; do  # a here-string ends in a newline: the last record is read
        [ -n "$l" ] || continue
        entry_ok "$l" || { echo "an unreadable entry '$l' in $f"; return 0; }
        case "$(proc_state "$l")" in
          live) echo "process ${l%%|*} in $f ($(ps -o command= -p "${l%%|*}" 2>/dev/null | cut -c1-80))"; return 0 ;;
          unknown) unk=${l%%|*} ;;
        esac
      done <<<"$e"
    done
    lock_read || { echo "an unreadable lock file in $RDPSS_DIR/lock"; return 0; }
    [ -z "$unk" ] && [ "$P" = "$lk_pid" ] && [ "$K" = "$lk_kids" ] && [ "$C" = "$lk_clients" ] && [ "$O" = "$lk_observers" ] && [ "$T" = "$lk_token" ] && return 1
    t=$((t + 1)); sleep 0.2
  done
  if [ -n "$unk" ]; then echo "process $unk (identity unreadable: whether it is alive cannot be confirmed)"; else echo "a lock file that kept changing"; fi
  return 0
}
descendants_live() { # $@ = lock files; rc 1 only when every entry is confirmed dead, else prints why
  local f l e
  for f in "$@"; do
    e=$(cat "$RDPSS_DIR/lock/$f" 2>/dev/null) || { echo "an unreadable lock file $f"; return 0; }  # no [ -r ] then `<`: a vanished file read as empty
    while IFS= read -r l; do
      [ -n "$l" ] || continue
      entry_ok "$l" || { echo "an unreadable entry '$l' in $f"; return 0; }
      case "$(proc_state "$l")" in dead) ;; live) echo "process ${l%%|*} in $f"; return 0 ;; *) echo "process ${l%%|*} in $f (identity unreadable)"; return 0 ;; esac
    done <<<"$e"
  done
  return 1
}
ledger_sh() { # the shell's only ledger writer: gated like any creator (its own FIFO, fds 6/7), RECORDED in lock/kids before `go`, so a launcher killed while it is
  # live leaves a live recorded process for recovery to see, and drive.py's ledger_add re-proves ownership before it writes (a replaced lock: LockLost, nothing written)
  local g w id rc; gate_n=$((gate_n + 1)); g="$RDPSS_DIR/lock/gate.$INV.w$gate_n"
  if ! { mkfifo "$g" && exec 6<>"$g" 7<"$g"; }; then rm -f "$g"; echo "LAUNCH REFUSED: no gate for the ledger writer" >&2; return 2; fi
  rm -f "$g"
  /bin/sh -c "$GATE_SH" rdpss-gate python3 -I "$gate_here/drive.py" ledger-add "$RDPSS_DIR" "$INV" "$1" <&7 4>&- 5<&- 6>&- 7<&- & w=$!
  exec 7<&-
  test_hold "shell-ledger" "$w"
  if id=$(proc_id "$w" 4>&- 6>&-) && printf '%s\n' "$id" >>"$RDPSS_DIR/lock/kids" && lock_is_ours; then printf 'go\n' >&6
  else echo "LAUNCH REFUSED: ledger writer $w could not be recorded in the lock" >&2; fi
  exec 6>&-; wait "$w"; rc=$?; return $rc
}
lock_init() { proc_id $$ >"$RDPSS_DIR/lock/pid" && : >"$RDPSS_DIR/lock/kids" && : >"$RDPSS_DIR/lock/clients" && : >"$RDPSS_DIR/lock/observers" && printf '%s\n' "$INV" >"$RDPSS_DIR/lock/token" \
  && printf '%s\n' "$LOCK_FORMAT" >"$RDPSS_DIR/lock/format"; }  # last: a marked lock is complete
lock_take() {
  local live
  if mkdir "$RDPSS_DIR/lock" 2>/dev/null; then lock_init && return 0; rm -rf "${RDPSS_DIR:?}/lock"; return 1; fi
  if live=$(lock_live); then die "LOCKED: $live is recorded in $RDPSS_DIR/lock. A named process: stop it (kill <pid>), then run --force-cleanup. Anything else: README, Recovery lock, 'no killable pid'"; fi
  [ "$MODE" = --force-cleanup ] || die "STALE LOCK (every recorded process is confirmed gone): run --force-cleanup"
  rm -rf "${RDPSS_DIR:?}/lock" && mkdir "$RDPSS_DIR/lock" && { lock_init || { rm -rf "${RDPSS_DIR:?}/lock"; return 1; }; }
}
lock_is_ours() { [ "$(cat "$RDPSS_DIR/lock/token" 2>/dev/null 4>&-)" = "$INV" ]; }
lock_release() { local id; id=$(proc_id $$) && [ "$(cat "$RDPSS_DIR/lock/pid" 2>/dev/null)" = "$id" ] && rm -rf "${RDPSS_DIR:?}/lock"; }
test_hold() { # test-only: inert unless RDPSS_TEST_HOLD is "<point>:<existing dir>"
  local v=${RDPSS_TEST_HOLD:-} d k=0; [ "${v%%:*}" = "$1" ] || return 0; d=${v#*:}; [ -d "$d" ] || return 0
  echo "${2:-$child}" >"$d/$1.reached"; while [ ! -e "$d/$1.release" ] && [ $k -lt 600 ]; do sleep 0.1 4>&-; k=$((k + 1)); done  # `4>&-` on the sleep only: on a function call bash would SAVE fd 4 and keep the writer open
}

# gated KIND CMD...: KIND kids (Python) | clients (docker CLI). FIFO opened both ends and unlinked before the fork; the child inherits fd 5.
# While fd 4 is open, fork nothing long-lived without 4>&-. With $gate_name set, `inflight` is fsynced BEFORE `go`.
gated() {
  local kind=$1 g id rc ep; shift
  ep=$(date +%s); gate_n=$((gate_n + 1)); g="$RDPSS_DIR/lock/gate.$INV.$gate_n"; released=0; gate_ef=/dev/null
  if ! { mkfifo "$g" && exec 4<>"$g" 5<"$g"; }; then rm -f "$g"; echo "LAUNCH REFUSED: no gate" >&2; return 2; fi
  rm -f "$g"; child_kind=$kind
  if [ "$kind" = clients ]; then gate_ef="$RDPSS_DIR/logs/client.$INV.$gate_n.err"
    /bin/sh -c "$GATE_SH" rdpss-gate "$@" <&5 4>&- 5<&- 2>"$gate_ef" & child=$!
  else /bin/sh -c "$GATE_SH" rdpss-gate "$@" <&5 4>&- 5<&- & child=$!; fi
  exec 5<&-
  test_hold "shell-$kind"
  if id=$(proc_id "$child" 4>&-) && printf '%s\n' "$id" >>"$RDPSS_DIR/lock/$kind" && lock_is_ours \
     && { [ -z "$gate_name" ] || ledger_sh "inflight $gate_name $INV $ep"; }; then
    released=1; printf 'go\n' >&4  # flag first: a TERM between reads as "maybe sent"
  else echo "LAUNCH REFUSED: process $child could not be recorded in the lock" >&2; fi
  exec 4>&-  # no `go`: the wrapper reads EOF, exits 5
  wait "$child"; rc=$?; gate_done "$rc"; return $rc
}
gate_done() { # settled only if never released, or drive.py's ONE `settles` says so
  if [ "$child_kind" = clients ] && [ -n "$gate_name" ]; then
    if [ "$released" = 0 ] || python3 -I "$gate_here/drive.py" settles "$1" "$gate_ef" 4>&-; then
      ledger_sh "settled $gate_name $INV" || echo "settled $gate_name not recorded: it stays unresolved (the safe side)" >&2; fi
  fi
  [ "$gate_ef" = /dev/null ] || { cat "$gate_ef" >&2; rm -f "$gate_ef"; }
  child=""; child_kind=""; gate_name=""; gate_ef=/dev/null
}
fwd() { # TERM/INT
  local r
  exec 4>&-  # fwd: close the gate writer first
  if [ -n "$child" ]; then
    [ "$child_kind" = clients ] || kill -TERM "$child" 2>/dev/null  # a client is waited for, never signalled (alarm-bounded)
    wait "$child" 2>/dev/null; r=$?; gate_done "$r"
  fi
  exit "$1"
}
run_child() { gated kids python3 -I "$@"; }
py_sh() { gated kids python3 -I "$gate_here/drive.py" "$@"; }  # every drive.py but `ledger-add`/`settles`/`lock-verdict`
