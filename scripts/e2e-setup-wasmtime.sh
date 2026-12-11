#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# e2e-setup-wasmtime.sh -- the end-to-end evidence for `cleat setup-wasmtime`
# (cleat#4609): a fresh `cleat init` project, outside any checkout, on Go 1.27.4,
# whose `go test ./...` FAILS before the command and PASSES after it.
#
# WHY THE TOOLCHAIN IS PINNED TO go1.27.4 AND NOT "WHATEVER IS INSTALLED". Measured 2026-12-10, one probe module
# importing the unmodified wasmtime-go v48 (GOWORK=off, macos-aarch64): go1.27.4 fails with `disallowed LTO section
# __LLVM,__bitcode in #cgo LDFLAGS`, go1.27.5 passes (and the CI runner, linux, passed on go1.27.5 too). The repository
# moved to go1.27.5 for six reachable GO-2026 findings (cleat#4920), after which "the installed Go" no longer refuses the
# library and this script's first step reported "nothing left to do". That finding was true of go1.27.5 and says nothing
# about go1.27.4, where `cleat setup-wasmtime` is still the only way a user's project links wasmtime. So the script
# measures the release that refuses, by name, and the other releases are not its subject. The pin also keeps the
# measurement from drifting under a runner image update: it is the same toolchain on every run.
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
# "after passes" about something else. If upstream fixes wasmtime-go#299 the
# first step turns this red with a message saying the helper can be deleted.
#
#   0  precondition: go is exactly 1.27.4, selected by GOTOOLCHAIN (an older Go,
#      or 1.27.5 and newer, links the bundled library, so the "before" could
#      not fail) -- exit 2 otherwise
#   1  `cleat init` makes the project (needs the module proxy)
#   2  BEFORE: go test fails, and says "disallowed LTO section"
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
# Fetched through the module proxy like `cleat init` below, into GOMODCACHE, so a warm cache makes it free.
export GOTOOLCHAIN=go1.27.4

step 0 "go is exactly 1.27.4"
gov=$(go env GOVERSION 2>&1) || unmeasured "could not select the go1.27.4 toolchain: $gov"
[ "$gov" = go1.27.4 ] || unmeasured "go is $gov, not go1.27.4: the release that refuses the bundled library is the only one the BEFORE step can fail on, so nothing below would mean anything"

step 1 "cleat init, outside any checkout"
( cd "$work" && GOFLAGS=-mod=mod "$plain" init --template workflow proj >"$work/init.log" 2>&1 ) || { cat "$work/init.log" >&2; unmeasured "cleat init failed (it needs the module proxy)"; }
proj=$work/proj
[ -f "$proj/go.mod" ] || unmeasured "cleat init made no go.mod"
case $proj in "$root"/*) unmeasured "the project is inside the checkout, where go.work would apply" ;; esac

step 2 "BEFORE: go test fails with the linker's own words"
rc=0; out=$(cd "$proj" && go test ./... 2>&1) || rc=$?
if [ "$rc" -eq 0 ]; then finding "go test PASSES on $gov before setup-wasmtime ran: wasmtime-go#299 is fixed upstream or this Go accepts the library, so cleat setup-wasmtime has nothing left to do and can be deleted"; fi
printf '%s' "$out" | grep -q 'disallowed LTO section' || { printf '%s\n' "$out" | tail -5 >&2; unmeasured "go test failed before setup-wasmtime ran, but not with 'disallowed LTO section' (rc=$rc), so the failure is not the one this command exists for"; }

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
