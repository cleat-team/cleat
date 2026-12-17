#!/usr/bin/env bash
# Sourced by build-guest.sh and run.sh (cleat#4440). One copy of each safety rule: the disk gate, the one-container refusal, the disk watch.
# NAME_PREFIX is the only container-name prefix this task may use; nothing here ever touches a container whose name does not start with it.
HM_PLATFORM="${HM_PLATFORM:-linux/arm64}"
case "$HM_PLATFORM" in
  linux/arm64|linux/amd64) ;;
  *) echo "Unsupported platform $HM_PLATFORM" >&2; exit 2 ;;
esac
NAME_PREFIX="cleat-heldmem-4440-${CLEW_SESSION:?set CLEW_SESSION}-${HM_PLATFORM##*/}"
: "${HM_DIR:?set HM_DIR to a session scratch directory}"
HM_RAW="${HM_RAW:-$HM_DIR/raw.jsonl}"
HM_DF_PATH="${HM_DF_PATH:-/System/Volumes/Data}"
mkdir -p "$HM_DIR/wasm" || exit 2

hm_avail_kib() { df -k "$HM_DF_PATH" | awk 'NR==2{print $4}'; }

# Refuses (exit 2) to start a container when less than 55 GiB is free.
hm_disk_gate() {
  local kib; kib=$(hm_avail_kib)
  case "$kib" in ''|*[!0-9]*) echo "UNMEASURED: cannot read free disk of $HM_DF_PATH (a check that cannot look is not a pass)" >&2; exit 2;; esac
  if [ "$kib" -lt $((55 * 1048576)) ]; then
    echo "UNMEASURED: disk gate: $((kib / 1048576)) GiB free, need 55" >&2; exit 2
  fi
}

# Refuses (exit 2) while any container of this task exists. Lists the names and removes nothing: a leftover is this task's own and is
# removed by hand with `docker rm -f -v <name>` after reading it.
hm_no_other_own_container() {
  local names; names=$(docker ps -a --filter "name=^${NAME_PREFIX}-" --format '{{.Names}}')
  if [ -n "$names" ]; then
    echo "UNMEASURED: another container of this task exists; never a build beside a run:" >&2; echo "$names" >&2; exit 2
  fi
}

# hm_disk_watch <container-name> <max-seconds> [floor-gib=50]  (run it in the background AFTER the container exists)
# Every HM_WATCH_INTERVAL seconds (default 20): if free disk is below the floor, write the marker FIRST, then remove the container by exact name.
# It ends when the container is gone or after max-seconds. The marker is cleared by hm_watch_start, never by the watcher.
hm_disk_watch() {
  local name=$1 max=$2 floor=${3:-50} t=0 kib
  while [ "$t" -lt "$max" ]; do
    docker inspect "$name" >/dev/null 2>&1 || return 0
    kib=$(hm_avail_kib)
    case "$kib" in ''|*[!0-9]*) echo "UNMEASURED: disk watch cannot read free disk of $HM_DF_PATH; removing $name" >&2; echo "unreadable at $(date -u +%FT%TZ)" > "$HM_DIR/disk-stop"; docker rm -f -v "$name" >/dev/null 2>&1; return 0;; esac
    if [ "$kib" -lt $((floor * 1048576)) ]; then
      echo "${kib} KiB free (< ${floor} GiB) at $(date -u +%FT%TZ)" > "$HM_DIR/disk-stop"
      docker rm -f -v "$name" >/dev/null 2>&1
      echo "DISK FLOOR: $((kib / 1048576)) GiB free (< $floor); removed $name" >&2
      return 0
    fi
    sleep "${HM_WATCH_INTERVAL:-20}"; t=$((t + ${HM_WATCH_INTERVAL:-20}))
  done
}

# hm_watch_start <name> <max-seconds> [floor]: clears a stale marker, starts the watcher, sets HM_WATCH_PID. Call after `docker run -d`.
hm_watch_start() { rm -f "$HM_DIR/disk-stop"; hm_disk_watch "$@" & HM_WATCH_PID=$!; }
hm_watch_stop() { [ -n "${HM_WATCH_PID:-}" ] && kill "$HM_WATCH_PID" 2>/dev/null; wait "${HM_WATCH_PID:-}" 2>/dev/null; HM_WATCH_PID=; return 0; }
# Exit 2 if the watcher fired. Call after the container has ended (the watcher is stopped first; the marker is written before the removal).
hm_floor_check() {
  hm_watch_stop
  if [ -f "$HM_DIR/disk-stop" ]; then echo "UNMEASURED: disk floor reached: $(cat "$HM_DIR/disk-stop")" >&2; return 2; fi
  return 0
}
