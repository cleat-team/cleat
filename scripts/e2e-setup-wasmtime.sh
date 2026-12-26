#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# e2e-setup-wasmtime.sh -- the end-to-end evidence for `cleat setup-wasmtime`
# (cleat#4609, check-only since cleat#4928).
#
# This script used to prove that a fresh `cleat init` project's `go test ./...` failed with "disallowed LTO
# section" on Go 1.27.4 before `cleat setup-wasmtime` wrote the library, and passed after. That premise ended
# with Go 1.27.5, whose linker accepts the library the wasmtime-go module ships (cleat#4926), and the write path
# was retired (cleat#4928). It now proves two things about a supported toolchain:
#   - a project's `go test ./...` passes with NO setup, and
#   - `cleat setup-wasmtime` changes nothing: a bare run is refused, `--check` only reads.
#
# Usage: scripts/e2e-setup-wasmtime.sh <cleat-built-with-the-tag> <cleat-built-without>
#
# Exit: 0 every step held; 1 a finding; 2 could not establish (a precondition failed).
# 1 says "look at what I named", 2 says "this check could not run, the subject may be fine".
#
# A project `cleat init` makes carries no `toolchain` line, so its `go test` runs on the Go you have installed
# (or GOTOOLCHAIN selects), not on the one a cleat checkout pins. The toolchain gate therefore reads
# `go env GOVERSION` INSIDE the project, after `cleat init`. To select a supported one locally:
# GOTOOLCHAIN=go1.27.5.
#
#   0  preconditions: two executables, go on PATH
#   1  `cleat init` makes the project (needs the module proxy)
#   2  the toolchain the project's tests will use is go1.27.5 or newer -- exit 2 otherwise
#   3  `go test ./...` passes with no setup (and no go.work in the project)
#   4  snapshot the project
#   5  a bare `setup-wasmtime` (tagged build) exits 2, naming --check and "no longer writes"
#   6  the same for the build WITHOUT the library: the refusal comes before the library check
#   7  `setup-wasmtime --check` exits 1 for this project (it does not link the carried library)
#   8  nothing changed: the project, go.work, and the per-user cache
#   9  the release-gate case: `--check` on a project that does not use wasmtime-go is exit 0 "nothing to set up"
#      with the tagged build, and exit 2 "built without the wasmtime library" with the plain build
#  10  `go test ./...` still passes
# ---------------------------------------------------------------------------
# shellcheck disable=SC2015,SC2016  # "A && B || report" is meant: report when either grep fails; the backticks are literal text to match
set -uo pipefail

if [ "$#" -ne 2 ]; then echo "usage: $0 <cleat-with-tag> <cleat-without-tag>" >&2; exit 2; fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/.." && pwd)
abs() { (cd "$(dirname "$1")" && printf '%s/%s\n' "$(pwd)" "$(basename "$1")"); }

finding() { echo "e2e-setup-wasmtime: FINDING: $*" >&2; exit 1; }
unmeasured() { echo "e2e-setup-wasmtime: UNMEASURED: $*" >&2; echo "  This is a failure of the check, not a finding about the command." >&2; exit 2; }
step() { echo "e2e-setup-wasmtime: step $1: $2"; }

step 0 "two executables, go on PATH"
[ -f "$1" ] && [ -f "$2" ] || unmeasured "$1 or $2 does not exist"
tagged=$(abs "$1"); plain=$(abs "$2")
[ -x "$tagged" ] && [ -x "$plain" ] || unmeasured "$tagged or $plain is not an executable file"
command -v go >/dev/null 2>&1 || unmeasured "go is not on PATH"

# sha256 of a file: sha256sum on GNU, shasum on macOS.
sha_of() { sha256sum "$1" 2>/dev/null || shasum -a 256 "$1"; }
# snapshot DIR OUT: every file under DIR, sorted, with its sha256.
snapshot() { (cd "$1" && find . -type f | LC_ALL=C sort | while read -r f; do sha_of "$f"; done) >"$2"; }

# The caches are kept where they are so the run is not a cold download; only HOME moves, because the per-user cache the command once wrote to hangs off it.
gomodcache=$(go env GOMODCACHE) || unmeasured "go env failed"
gocache=$(go env GOCACHE) || unmeasured "go env failed"
work=$(mktemp -d "${TMPDIR:-/tmp}/e2e-setup-wasmtime.XXXXXX")
cleanup() { chmod -R u+w "$work" 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT
mkdir -p "$work/home"
export HOME="$work/home" XDG_CACHE_HOME="$work/home/.cache" GOMODCACHE="$gomodcache" GOCACHE="$gocache"
unset GOWORK

step 1 "cleat init, outside any checkout"
( cd "$work" && GOFLAGS=-mod=mod "$plain" init --template workflow proj >"$work/init.log" 2>&1 ) || { cat "$work/init.log" >&2; unmeasured "cleat init failed (it needs the module proxy)"; }
proj=$work/proj
[ -f "$proj/go.mod" ] || unmeasured "cleat init made no go.mod"
case $proj in "$root"/*) unmeasured "the project is inside the checkout, where go.work would apply" ;; esac

step 2 "the toolchain the project's tests will use is go1.27.5 or newer"
gov=$(cd "$proj" && go env GOVERSION) || unmeasured "go env GOVERSION failed in the project"
goos=$(cd "$proj" && go env GOOS) || unmeasured "go env GOOS failed in the project"
goarch=$(cd "$proj" && go env GOARCH) || unmeasured "go env GOARCH failed in the project"
echo "e2e-setup-wasmtime: toolchain in the project: $gov ($goos/$goarch)"
case $gov in
  go1.27.[0-4]|go1.27.[0-4]-*|go1.27|go1.27rc*|go1.2[0-6]*|go1.[0-9].*|go1.[0-9])
    unmeasured "the project's go is $gov: go1.27.4 and earlier are out of support, and go1.27.4 rejects the bundled library, so step 3 would measure the toolchain and not the command. GOTOOLCHAIN=go1.27.5 selects a supported one" ;;
esac

step 3 "go test ./... passes with no setup"
# This step is non-vacuous only because step 7 proves the project depends on wasmtime-go: `--check` can exit 1
# only once `go list -m` has found a wasmtime-go version, and the template's own test imports cleat/cleattest
# (cmd/cleat/templates/workflow/main_test.go), which is what links the library. If the template ever stops
# linking wasmtime, step 7 goes red. Do not delete step 7 without replacing that proof.
[ ! -e "$proj/go.work" ] || unmeasured "the project has a go.work before the run"
rc=0; out=$(cd "$proj" && go test ./... 2>&1) || rc=$?
if [ "$rc" -ne 0 ]; then
  if printf '%s' "$out" | grep -q 'disallowed LTO section'; then
    printf '%s\n' "$out" | tail -8 >&2
    finding "go test failed with 'disallowed LTO section' on $gov ($goos/$goarch): the premise of retiring the write path does not hold on this toolchain"
  fi
  printf '%s\n' "$out" | tail -15 >&2
  unmeasured "go test failed on $gov, but not with 'disallowed LTO section' (rc=$rc), so it says nothing about the premise"
fi

step 4 "snapshot the project"
snapshot "$proj" "$work/before"
[ -s "$work/before" ] || unmeasured "the snapshot of $proj is empty"

step 5 "a bare setup-wasmtime is refused, and says what to run"
rc=0; err=$(cd "$proj" && "$tagged" setup-wasmtime 2>&1 >/dev/null) || rc=$?
[ "$rc" -eq 2 ] || finding "a bare setup-wasmtime exited $rc, wanted 2 (the write path is retired)"
printf '%s' "$err" | grep -q -e '--check' && printf '%s' "$err" | grep -q 'no longer writes' || { printf '%s\n' "$err" >&2; finding "the refusal does not name --check and say it no longer writes"; }

step 6 "the build without the library gives the same refusal (it comes before the library check)"
rc=0; err=$(cd "$proj" && "$plain" setup-wasmtime 2>&1 >/dev/null) || rc=$?
[ "$rc" -eq 2 ] || finding "a bare setup-wasmtime (no library) exited $rc, wanted 2"
printf '%s' "$err" | grep -q -e '--check' && printf '%s' "$err" | grep -q 'no longer writes' || { printf '%s\n' "$err" >&2; finding "the refusal in the build without the library does not name --check and say it no longer writes"; }

step 7 "--check exits 1: this project does not link the carried library"
rc=0; out=$(cd "$proj" && "$tagged" setup-wasmtime --check 2>&1) || rc=$?
[ "$rc" -eq 1 ] || { printf '%s\n' "$out" >&2; finding "setup-wasmtime --check exited $rc, wanted 1"; }
case $out in *'run `cleat setup-wasmtime`'*) finding "--check still tells the reader to run the command that used to write" ;; esac

step 8 "nothing changed"
snapshot "$proj" "$work/after"
cmp -s "$work/before" "$work/after" || { diff "$work/before" "$work/after" >&2; finding "the project changed while setup-wasmtime ran"; }
[ ! -e "$proj/go.work" ] || finding "setup-wasmtime wrote a go.work"
# $XDG_CACHE_HOME/cleat on Linux and $HOME/Library/Caches/cleat on macOS (os.UserCacheDir ignores XDG there).
wrote=$(find "$HOME" -path '*/cleat/wasmtime*' 2>/dev/null | head -3)
[ -z "$wrote" ] || finding "setup-wasmtime wrote into the per-user cache: $wrote"

step 9 "the release-gate case: a project that does not use wasmtime-go"
mkdir -p "$work/nodep"
printf 'module example.com/nodep\n\ngo 1.21\n' >"$work/nodep/go.mod"
rc=0; out=$("$tagged" setup-wasmtime --check --dir "$work/nodep" 2>&1) || rc=$?
[ "$rc" -eq 0 ] || { printf '%s\n' "$out" >&2; finding "--check on a project without wasmtime-go exited $rc, wanted 0 (the Homebrew test and verify-release-cleat.sh expect it)"; }
printf '%s' "$out" | grep -q 'nothing to set up' || { printf '%s\n' "$out" >&2; finding "--check on a project without wasmtime-go did not say 'nothing to set up'"; }
rc=0; out=$("$plain" setup-wasmtime --check --dir "$work/nodep" 2>&1) || rc=$?
[ "$rc" -eq 2 ] || { printf '%s\n' "$out" >&2; finding "the build without the library exited $rc on --check, wanted 2"; }
printf '%s' "$out" | grep -q 'built without the wasmtime library' || { printf '%s\n' "$out" >&2; finding "the build without the library did not say 'built without the wasmtime library'"; }

step 10 "go test ./... still passes"
rc=0; out=$(cd "$proj" && go test ./... 2>&1) || rc=$?
[ "$rc" -eq 0 ] || { printf '%s\n' "$out" | tail -15 >&2; finding "go test fails after setup-wasmtime ran (rc=$rc)"; }

echo "e2e-setup-wasmtime: all 11 steps held; the project's tests ran on $gov ($goos/$goarch)"
