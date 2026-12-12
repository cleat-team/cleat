#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# e2e-setup-wasmtime.sh -- the end-to-end evidence for `cleat setup-wasmtime`
# (cleat#4609): a fresh `cleat init` project, outside any checkout, on Go 1.27.4
# or newer, whose `go test ./...` FAILS before the command and PASSES after it.
#
# Usage: scripts/e2e-setup-wasmtime.sh <cleat-built-with-the-tag> <cleat-built-without> [prepared-dir]
#   prepared-dir defaults to .wasmtime/wasmtime-go (what `make wasmtime-archive` made).
#
# Exit: 0 every step held; 1 a finding; 2 could not establish (a precondition failed).
# 1 says "look at what I named", 2 says "this check could not run, the subject may be fine".
#
# The order is the argument. The FIRST step asserts the project fails, with the
# linker's own words: a "before" that passes would make every later step a green
# that measured nothing, and a "before" that fails for another reason would make
# "after passes" about something else. If upstream fixes wasmtime-go#299 -- and on
# go1.27.5 it HAS: the linker accepts the bundled library -- the first step now
# reports that as a warning annotation (the premise is gone, so the command is no
# longer REQUIRED on this toolchain, cleat#4926) and still runs steps 3-7, which
# check the command is correct, idempotent and writes the same directory as
# `prepare`: what a command people still run must be until the owner retires it.
# A "before" that fails for a reason OTHER than the linker's words is still exit 2.
#
#   0  precondition: go is 1.27.4 or newer (an older Go links the bundled
#      library, so the "before" could not fail) -- exit 2 otherwise
#   1  `cleat init` makes the project (needs the module proxy)
#   2  BEFORE: go test fails, and says "disallowed LTO section" -- or passes, in
#      which case the premise-gone warning is emitted and steps 3-7 still run
#   3  `setup-wasmtime --check` says "not set up" (exit 1)
#   4  `setup-wasmtime` exits 0 and writes go.work
#   5  AFTER: go test passes
#   6  a second run changes nothing (go.work, the library's mtime), and --check exits 0
#   7  the directory it wrote equals the one `prepare` made, file for file, except
#      the two stamp files each tool keeps for itself
# ---------------------------------------------------------------------------
set -uo pipefail

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then echo "usage: $0 <cleat-with-tag> <cleat-without-tag> [prepared-dir]" >&2; exit 2; fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/.." && pwd)
abs() { (cd "$(dirname "$1")" && printf '%s/%s\n' "$(pwd)" "$(basename "$1")"); }
tagged=$(abs "$1"); plain=$(abs "$2")
prepared=${3:-$root/.wasmtime/wasmtime-go}

finding() { echo "e2e-setup-wasmtime: FINDING: $*" >&2; exit 1; }
unmeasured() { echo "e2e-setup-wasmtime: UNMEASURED: $*" >&2; echo "  This is a failure of the check, not a finding about the command." >&2; exit 2; }
step() { echo "e2e-setup-wasmtime: step $1: $2"; }

[ -x "$tagged" ] && [ -x "$plain" ] || unmeasured "$tagged or $plain is not an executable file"
[ -d "$prepared" ] || unmeasured "$prepared does not exist: run make wasmtime-archive first"

# The caches are kept where they are so the run is not a cold download; only HOME moves, because the per-user cache the command writes to hangs off it.
gomodcache=$(go env GOMODCACHE) || unmeasured "go env failed"
gocache=$(go env GOCACHE) || unmeasured "go env failed"
work=$(mktemp -d "${TMPDIR:-/tmp}/e2e-setup-wasmtime.XXXXXX")
cleanup() { chmod -R u+w "$work" 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT
mkdir -p "$work/home"
export HOME="$work/home" XDG_CACHE_HOME="$work/home/.cache" GOMODCACHE="$gomodcache" GOCACHE="$gocache"
unset GOWORK

step 0 "go is 1.27.4 or newer"
gov=$(go env GOVERSION) || unmeasured "go env GOVERSION failed"
case $gov in go1.27.[0-3]|go1.27.[0-3]-*|go1.2[0-6]*|go1.[0-9].*|go1.[0-9]) unmeasured "go is $gov: older than go1.27.4 links the bundled library, so the BEFORE step could not fail and nothing below would mean anything" ;; esac

step 1 "cleat init, outside any checkout"
( cd "$work" && GOFLAGS=-mod=mod "$plain" init --template workflow proj >"$work/init.log" 2>&1 ) || { cat "$work/init.log" >&2; unmeasured "cleat init failed (it needs the module proxy)"; }
proj=$work/proj
[ -f "$proj/go.mod" ] || unmeasured "cleat init made no go.mod"
case $proj in "$root"/*) unmeasured "the project is inside the checkout, where go.work would apply" ;; esac

step 2 "BEFORE: go test fails with the linker's own words (or the premise is gone)"
rc=0; out=$(cd "$proj" && go test ./... 2>&1) || rc=$?
if [ "$rc" -eq 0 ]; then
  # THE PREMISE CHANGED, AND THE CHECK SAYS SO RATHER THAN FAILING THE PR. On go1.27.5
  # the linker accepts wasmtime-go's bundled library: wasmtime-go#299 is fixed upstream,
  # so `cleat setup-wasmtime` is no longer REQUIRED there (cleat#4926). The finding is
  # reported, not swallowed (a warning annotation, plus the retirement issue), and steps
  # 3-7 still measure that the command is correct, idempotent and writes the same
  # directory as `scripts/wasmtime-archive.sh prepare` -- what a command that people
  # still run must be, until the owner retires it. Failing the job here would have made
  # the toolchain bump unmergeable for a reason that is not a defect in the change.
  echo "e2e-setup-wasmtime: premise gone on $gov: go test PASSES before setup-wasmtime ran, so the command is no longer required on this toolchain; steps 3-7 still check it is correct (retirement tracked on cleat#4926)"
  echo "::warning title=setup-wasmtime premise gone::go test passes before setup-wasmtime on $gov: the linker accepts wasmtime-go's bundled library, so the command is no longer required on this toolchain (cleat#4926)"
else
  printf '%s' "$out" | grep -q 'disallowed LTO section' || { printf '%s\n' "$out" | tail -5 >&2; unmeasured "go test failed before setup-wasmtime ran, but not with 'disallowed LTO section' (rc=$rc), so the failure is not the one this command exists for"; }
fi

step 3 "--check says not set up"
rc=0; (cd "$proj" && "$tagged" setup-wasmtime --check >/dev/null 2>&1) || rc=$?
[ "$rc" -eq 1 ] || finding "setup-wasmtime --check before setup exited $rc, wanted 1"

step 4 "setup-wasmtime"
rc=0; out=$(cd "$proj" && "$tagged" setup-wasmtime 2>&1) || rc=$?
[ "$rc" -eq 0 ] || { printf '%s\n' "$out" >&2; finding "setup-wasmtime exited $rc, wanted 0"; }
[ -f "$proj/go.work" ] || finding "setup-wasmtime exited 0 and wrote no go.work"
dest=$(sed -n 's/^replace .* => //p' "$proj/go.work" | head -1)
[ -n "$dest" ] && [ -d "$dest" ] || finding "go.work names no replace directory that exists (got '$dest')"

step 5 "AFTER: go test passes"
rc=0; out=$(cd "$proj" && go test ./... 2>&1) || rc=$?
[ "$rc" -eq 0 ] || { printf "%s\n" "$out" | tail -15 >&2; finding "go test still fails after setup-wasmtime (rc=$rc)"; }

# GNU first: on GNU stat `-f` means "filesystem status", so BSD-first printed the library's filesystem report (free blocks and all) before the fallback ran,
# and step 6 compared free-space counts (found in review of #4626). BSD stat prints nothing to stdout for `-c`.
mtime_of() { stat -c %Y "$1" 2>/dev/null || stat -f %m "$1"; }

step 6 "idempotent: nothing changes on a second run"
cp "$proj/go.work" "$work/go.work.1"
lib=$(find "$dest/build" -name libwasmtime.a | head -1)
[ -n "$lib" ] || finding "no libwasmtime.a under $dest/build"
m1=$(mtime_of "$lib")
rc=0; (cd "$proj" && "$tagged" setup-wasmtime >/dev/null 2>&1) || rc=$?
[ "$rc" -eq 0 ] || finding "the second setup-wasmtime exited $rc, wanted 0"
cmp -s "$proj/go.work" "$work/go.work.1" || finding "the second run changed go.work"
m2=$(mtime_of "$lib")
[ "$m1" = "$m2" ] || finding "the second run rewrote the library (mtime $m1 -> $m2)"
rc=0; (cd "$proj" && "$tagged" setup-wasmtime --check >/dev/null 2>&1) || rc=$?
[ "$rc" -eq 0 ] || finding "setup-wasmtime --check after setup exited $rc, wanted 0"

step 7 "the written directory equals the one prepare made"
rc=0; out=$(diff -rq --exclude='.wasmtime-archive.*' --exclude='.cleat-setup-wasmtime.stamp' "$prepared" "$dest" 2>&1) || rc=$?
[ "$rc" -eq 0 ] || { printf '%s\n' "$out" | head -20 >&2; finding "$dest differs from $prepared (diff exit $rc); the command and scripts/wasmtime-archive.sh prepare no longer build the same directory"; }

echo "e2e-setup-wasmtime: all 7 steps held on $gov"
