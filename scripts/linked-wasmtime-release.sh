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
# What does say is the binary, read two ways:
#   symbols  a few of the library's exported symbols carry the release in their names (wasmtime_using_libunwind_48_0_10),
#            read with `go tool nm`. They are in the symbol table, and `-ldflags='-s -w'` removes the symbol table from an
#            ELF binary (measured on linux/arm64: no .symtab, "no symbol section"; a Mach-O binary keeps them). goreleaser's
#            default ldflags include -s, so a release worker is exactly the binary this cannot read.
#   string   the library's own `version: 48.0.10` string, which is data and survives stripping. Both 48.0.0 and 48.0.10
#            were measured carrying exactly one such line. It is read with grep -a, which needs no binutils.
# When both can be read they must agree; when only the string can be read, the string is the answer; more than one
# distinct release by either route, or two routes that disagree, is exit 2 rather than a guess. The same reading is
# TestTheLinkedWasmtimeIsThePinnedRelease's, applied to a built artifact (a release worker, an image's worker).
# ---------------------------------------------------------------------------
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" && pwd)
PINS="${LINKED_WASMTIME_PINS:-$here/wasmtime-archive.pins}"

unmeasured() { echo "UNMEASURED: $*" >&2; echo "  This is a failure of the check, not a finding about the binary." >&2; exit 2; }

# symbol_releases <binary>: releases named by versioned wasmtime symbols, comma separated; empty if none or the table is stripped.
symbol_releases() {
  command -v go >/dev/null 2>&1 || return 0
  { go tool nm "$1" 2>/dev/null || true; } \
    | sed -nE 's/.*[[:space:]]_?wasmtime_[a-z0-9_]*_([0-9]+)_([0-9]+)_([0-9]+)$/\1.\2.\3/p' | sort -u | paste -sd, -
}

# string_releases <binary>: releases in `version: x.y.z` strings, comma separated.
string_releases() {
  { grep -aoE 'version: [0-9]+\.[0-9]+\.[0-9]+' "$1" 2>/dev/null || true; } | sed 's/^version: //' | sort -u | paste -sd, -
}

# releases_in <binary>: print the release, and which reading gave it on stderr.
releases_in() {
  local sym str
  sym=$(symbol_releases "$1")
  str=$(string_releases "$1")
  if [ -n "$sym" ] && [ -n "$str" ] && [ "$sym" != "$str" ]; then
    unmeasured "the two readings of $1 disagree: symbols say $sym, the version string says $str"
  fi
  case "${sym:-$str}" in
    *,*) unmeasured "$1 names more than one wasmtime release (${sym:-$str}), so which one is linked cannot be told" ;;
  esac
  if [ -n "$sym" ]; then echo "linked-wasmtime-release: read from symbols${str:+ and the version string, which agree}" >&2; echo "$sym"
  elif [ -n "$str" ]; then echo "linked-wasmtime-release: read from the version string (no versioned symbols: a stripped binary?)" >&2; echo "$str"
  else unmeasured "$1 carries neither a version-suffixed wasmtime symbol nor a 'version: x.y.z' string, so the release it links cannot be read (is the library linked at all, or did both change shape?)"
  fi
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
  mk() { # mk <name> <string|-> <symbol>...: a C binary defining the given global functions and, unless "-", carrying a version string
    local name=$1 str=$2; shift 2
    {
      for s in "$@"; do echo "int $s(void){return 1;}"; done
      if [ "$str" != "-" ]; then echo "const volatile char vs_${name}[] = \"$str\";"; echo "int main(void){return vs_${name}[0] == 0;}"; else echo "int main(void){return 0;}"; fi
    } > "$work/$name.c"
    cc -o "$work/$name" "$work/$name.c"
  }
  mk good "version: 48.0.10" wasmtime_using_libunwind_48_0_10
  mk stringonly "version: 48.0.10"
  mk old "version: 48.0.0" wasmtime_using_libunwind_48_0_0
  mk symonly - wasmtime_using_libunwind_48_0_0
  mk disagree "version: 48.0.10" wasmtime_using_libunwind_48_0_0
  mk two - wasmtime_a_48_0_0 wasmtime_b_48_0_10
  mk twostr "version: 48.0.0 and version: 48.0.10"
  mk none - wasmtime_new foo_1_2_3 go_wasmtime_x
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
  expect "the pinned release is printed" 0 "48.0.10" "agree" -- "$work/good"
  expect "--expect-pinned accepts the pinned release" 0 "48.0.10" "" -- --expect-pinned "$work/good"
  expect "a stripped binary (string only, no symbols) is read from the string" 0 "48.0.10" "version string (no versioned symbols" -- --expect-pinned "$work/stringonly"
  expect "--expect-pinned refuses the previous release (finding, exit 1, names both)" 1 "48.0.0" "pins 48.0.10" -- --expect-pinned "$work/old"
  expect "symbols only, no string, is still read" 0 "48.0.0" "from symbols" -- "$work/symonly"
  expect "symbols and string that disagree are UNMEASURED, not a guess" 2 "" "disagree" -- --expect-pinned "$work/disagree"
  expect "two releases among the symbols is UNMEASURED" 2 "" "more than one" -- --expect-pinned "$work/two"
  expect "two releases among the strings is UNMEASURED" 2 "" "more than one" -- --expect-pinned "$work/twostr"
  expect "neither symbol nor string is UNMEASURED, exit 2, not a pass" 2 "" "UNMEASURED" -- --expect-pinned "$work/none"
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
