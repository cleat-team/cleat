#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# linked-wasmtime-release.sh -- which wasmtime release does this binary link?
#
# Usage:
#   scripts/linked-wasmtime-release.sh <binary>                 print the release(s) linked, e.g. 48.0.10
#   scripts/linked-wasmtime-release.sh --expect-pinned <binary> ... and fail unless it is the one in
#                                                                scripts/wasmtime-archive.pins
#   scripts/linked-wasmtime-release.sh --self-test
#
# Exit status:  0 the answer is printed (and, with --expect-pinned, is the pin)
#               1 a finding: the binary links a release other than the pin, or more than one
#               2 could not establish it: no such file, no `go`, or no versioned symbol in the binary.
#                 This is a failure of the check, not a finding about the binary.
#
# Why this exists: go.mod names the wasmtime-go MODULE (v48.0.0), and that module publishes one tag per wasmtime
# major while wasmtime ships patch releases, so nothing in the Go tooling says which wasmtime a build contains.
# What does say is the binary: a few of the library's exported symbols carry the release in their names
# (wasmtime_using_libunwind_48_0_10), and they survive `-ldflags='-s -w'`. `go tool nm` reads them on ELF and Mach-O
# without a separate nm on the machine. The same reading is TestTheLinkedWasmtimeIsThePinnedRelease's, applied to a
# built artifact (a release worker, an image's worker) rather than to the test binary.
# ---------------------------------------------------------------------------
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" && pwd)
PINS="${LINKED_WASMTIME_PINS:-$here/wasmtime-archive.pins}"

unmeasured() { echo "UNMEASURED: $*" >&2; echo "  This is a failure of the check, not a finding about the binary." >&2; exit 2; }

# releases_in <binary>: the distinct releases named by versioned wasmtime symbols, comma separated.
releases_in() {
  command -v go >/dev/null 2>&1 || unmeasured "go is not installed (go tool nm reads the binary's symbols)"
  local out
  out=$(go tool nm "$1" 2>&1) || unmeasured "go tool nm could not read $1: $(printf '%s' "$out" | head -1)"
  printf '%s\n' "$out" | sed -nE 's/.*[[:space:]]_?wasmtime_[a-z0-9_]*_([0-9]+)_([0-9]+)_([0-9]+)$/\1.\2.\3/p' | sort -u | paste -sd, -
}

pinned_release() {
  [ -r "$PINS" ] || unmeasured "cannot read $PINS"
  local v
  v=$(awk '$1=="version" {print $2; exit}' "$PINS")
  [ -n "$v" ] || unmeasured "$PINS names no version"
  printf '%s' "$v"
}

run() {
  local expect=0
  if [ "${1:-}" = "--expect-pinned" ]; then expect=1; shift; fi
  [ "$#" -eq 1 ] || { echo "usage: $0 [--expect-pinned] <binary> | --self-test" >&2; exit 2; }
  [ -f "$1" ] || unmeasured "no such file: $1"
  local got
  got=$(releases_in "$1")
  [ -n "$got" ] || unmeasured "$1 carries no version-suffixed wasmtime symbol, so the release it links cannot be read (is the library linked at all, or did its symbols change shape?)"
  echo "$got"
  if [ "$expect" = 1 ]; then
    local want
    want=$(pinned_release)
    if [ "$got" != "$want" ]; then
      echo "linked-wasmtime-release: $1 links wasmtime $got, and $PINS pins $want." >&2
      exit 1
    fi
  fi
}

self_test() {
  command -v cc >/dev/null 2>&1 || unmeasured "the self-test needs a C compiler"
  local work fails=0
  work=$(mktemp -d "${TMPDIR:-/tmp}/linked-wasmtime.XXXXXX")
  # shellcheck disable=SC2064
  trap "rm -rf '$work'" EXIT
  mk() { # mk <name> <symbol>...: a C binary defining the given global functions
    local name=$1; shift
    { for s in "$@"; do echo "int $s(void){return 1;}"; done; echo "int main(void){return 0;}"; } > "$work/$name.c"
    cc -o "$work/$name" "$work/$name.c"
  }
  mk good wasmtime_using_libunwind_48_0_10
  mk old wasmtime_using_libunwind_48_0_0
  mk two wasmtime_a_48_0_0 wasmtime_b_48_0_10
  mk none wasmtime_new foo_1_2_3 go_wasmtime_x
  printf 'version 48.0.10\n' > "$work/pins"
  expect() { # expect <label> <want rc> <want stdout> <want stderr substring> -- args...
    local label=$1 wrc=$2 wout=$3 werr=$4; shift 5
    local rc=0 out err
    out=$(LINKED_WASMTIME_PINS="${PINS_FOR:-$work/pins}" bash "$here/linked-wasmtime-release.sh" "$@" 2>"$work/err") || rc=$?
    err=$(cat "$work/err")
    if [ "$rc" != "$wrc" ] || [ "$out" != "$wout" ] || { [ -n "$werr" ] && ! printf '%s' "$err" | grep -qF -- "$werr"; }; then
      echo "FAIL $label: want rc=$wrc out='$wout' err~'$werr'; got rc=$rc out='$out' err='$err'"; fails=1
    else
      echo "ok   $label"
    fi
  }
  expect "the pinned release is printed" 0 "48.0.10" "" -- "$work/good"
  expect "--expect-pinned accepts the pinned release" 0 "48.0.10" "" -- --expect-pinned "$work/good"
  expect "--expect-pinned refuses the previous release (finding, exit 1, names both)" 1 "48.0.0" "pins 48.0.10" -- --expect-pinned "$work/old"
  expect "two releases linked at once is a finding" 1 "48.0.0,48.0.10" "pins 48.0.10" -- --expect-pinned "$work/two"
  expect "no versioned symbol is UNMEASURED, exit 2, not a pass" 2 "" "UNMEASURED" -- --expect-pinned "$work/none"
  expect "a missing file is UNMEASURED, exit 2" 2 "" "no such file" -- --expect-pinned "$work/nope"
  printf '# no version line here\n' > "$work/emptypins"
  PINS_FOR="$work/emptypins" expect "a pins file with no version is UNMEASURED" 2 "48.0.10" "names no version" -- --expect-pinned "$work/good"
  PINS_FOR="$work/nopins" expect "an unreadable pins file is UNMEASURED" 2 "48.0.10" "cannot read" -- --expect-pinned "$work/good"
  [ "$fails" = 0 ] || { echo "linked-wasmtime-release self-test: FAILED"; exit 1; }
  echo "linked-wasmtime-release self-test: all cases passed"
}

case "${1:-}" in
  --self-test) self_test ;;
  *) run "$@" ;;
esac
