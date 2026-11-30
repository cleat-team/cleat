#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# verify-release-cleat.sh -- make a release `cleat` artifact prove it carries
# the wasmtime library `cleat setup-wasmtime` writes (cleat#4609).
#
# Called as a goreleaser post-build hook, once per cleat binary, before the
# publish stage. A non-zero exit aborts the release.
#
# Usage:  scripts/verify-release-cleat.sh <binary> <goos> <goarch>
#         scripts/verify-release-cleat.sh --self-test
#
# Why it exists. The release `cleat` is built CGO_ENABLED=0 and cross-compiled, so
# nothing about the build says whether the library was embedded: without the build
# tag cleat_embed_wasmtime it still builds, runs, and `setup-wasmtime` exits 2. A
# release whose CLI says "this cleat was built without the wasmtime library" would
# ship green. The check is on the ARTIFACT:
#   1. the binary holds the manifest of ITS OWN platform, and its library_sha256
#      is the one scripts/wasmtime-archive.sh embed recorded for it;
#   2. it holds no other platform's manifest (a binary carries one library, not
#      four -- the size argument for the per-platform build-tagged files);
#   3. where this host can run it (same OS: Linux for the linux binaries, with
#      qemu for arm64), `setup-wasmtime --check` in a directory that does not use
#      wasmtime must say "nothing to set up" and exit 0. A cleat without the
#      library exits 2 before it reads the directory, so this separates the two.
# A darwin binary cannot run on the Linux release runner; it gets 1 and 2 only,
# and the output says so rather than skipping silently.
#
# Exit: 0 verified; 1 a finding; 2 could not look (a tool is missing, a usage error).
#
# Negative controls, measured when this was written (see the PR): a cleat built
# WITHOUT the tag exits 1; the right binary with the wrong platform named exits 1.
# ---------------------------------------------------------------------------
set -euo pipefail

self_test() {
  local me d fails=0 rc out sha m
  me=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/verify-release-cleat.sh
  d=$(mktemp -d "${TMPDIR:-/tmp}/verify-release-cleat-selftest.XXXXXX")
  trap 'rm -rf "$d"' RETURN
  mkdir -p "$d/emb"
  sha=$(printf 'x%.0s' $(seq 1 64) | tr x a)
  for m in linux-x86_64 linux-aarch64; do printf 'release 9.9.9\nplatform %s\nlibrary_sha256 %s\ntarball_sha256 %s\n' "$m" "$sha" "$sha" > "$d/emb/$m.manifest"; done
  # fake "binaries": text that holds the manifest lines. Execution is switched off (the seam below), so only the content checks are exercised.
  mk() { cp "$d/emb/$1.manifest" "$d/$2"; chmod +x "$d/$2"; }
  mk linux-x86_64 good
  { cat "$d/emb/linux-x86_64.manifest"; cat "$d/emb/linux-aarch64.manifest"; } > "$d/two"; chmod +x "$d/two"
  printf 'nothing embedded here\n' > "$d/none"; chmod +x "$d/none"
  sed 's/^library_sha256 .\{8\}/library_sha256 00000000/' "$d/emb/linux-x86_64.manifest" > "$d/wrongsha"; chmod +x "$d/wrongsha"
  cp "$d/emb/linux-x86_64.manifest" "$d/notexec"
  expect() { # expect <name> <want-rc> <want-text> <args...>
    local name=$1 want=$2 text=$3; shift 3
    rc=0; out=$(VERIFY_RELEASE_CLEAT_NO_EXEC=1 CLEAT_EMBEDDED_DIR="$d/emb" "$me" "$@" 2>&1) || rc=$?
    if [ "$rc" = "$want" ] && printf '%s' "$out" | grep -qF -- "$text"; then echo "ok   $name (rc=$rc)"; else echo "FAIL $name (rc=$rc, want $want, text '$text')"; printf '%s\n' "$out" | sed 's/^/       | /' | head -6; fails=$((fails + 1)); fi
  }
  expect "a binary holding its own platform's recorded manifest passes" 0 "carries the linux-x86_64 library" "$d/good" linux amd64
  expect "a binary with no manifest at all is a finding (built without the tag)" 1 "holds no manifest for linux-x86_64" "$d/none" linux amd64
  expect "a binary holding another platform's manifest is a finding" 1 "holds no manifest for linux-aarch64" "$d/good" linux arm64
  expect "a binary that also carries a second platform is a finding" 1 "also carries the linux-aarch64 manifest" "$d/two" linux amd64
  expect "a library digest that is not the recorded one is a finding" 1 "not the one embed recorded" "$d/wrongsha" linux amd64
  expect "a file that is not executable is a finding" 1 "is not an executable file" "$d/notexec" linux amd64
  expect "no manifest recorded for the platform is UNMEASURED, not a pass" 2 "embed has not run" "$d/good" darwin arm64
  expect "an unknown platform is UNMEASURED" 2 "no wasmtime platform" "$d/good" plan9 mips
  expect "a usage error is exit 2" 2 "usage:" "$d/good"
  if [ "$fails" -ne 0 ]; then echo "verify-release-cleat self-test: $fails case(s) FAILED" >&2; exit 1; fi
  echo "verify-release-cleat self-test: all cases passed"
}
if [ "${1:-}" = "--self-test" ]; then self_test; exit $?; fi

if [ "$#" -ne 3 ]; then echo "usage: $0 <binary> <goos> <goarch>" >&2; exit 2; fi
bin=$1; goos=$2; goarch=$3
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/.." && pwd)
embedded=${CLEAT_EMBEDDED_DIR:-$root/cmd/cleat/wasmtime_embedded}

finding() { echo "verify-release-cleat: FINDING: $*" >&2; exit 1; }
unmeasured() { echo "verify-release-cleat: UNMEASURED: $*" >&2; echo "  This is a failure of the check, not a finding about the binary." >&2; exit 2; }

case "$goos/$goarch" in
  linux/amd64) plat=linux-x86_64 ;;
  linux/arm64) plat=linux-aarch64 ;;
  darwin/amd64) plat=macos-x86_64 ;;
  darwin/arm64) plat=macos-aarch64 ;;
  *) unmeasured "no wasmtime platform for $goos/$goarch" ;;
esac
[ -x "$bin" ] || finding "$bin is not an executable file"
[ -f "$embedded/$plat.manifest" ] || unmeasured "$embedded/$plat.manifest does not exist: scripts/wasmtime-archive.sh embed has not run, so there is nothing to compare the binary with"

want=$(grep -E '^library_sha256 [0-9a-f]{64}$' "$embedded/$plat.manifest" | head -1 || true)
[ -n "$want" ] || unmeasured "$embedded/$plat.manifest has no library_sha256 line"

# -a: the binary is not text. The manifest is embedded verbatim, so its lines are in the file as written.
grep -aqE "^platform $plat\$" "$bin" || finding "$bin holds no manifest for $plat: it was built without the tag cleat_embed_wasmtime, or for another platform"
grep -aqFx "$want" "$bin" || finding "$bin's embedded library is not the one embed recorded for $plat (wanted: $want)"
for other in linux-x86_64 linux-aarch64 macos-x86_64 macos-aarch64; do
  [ "$other" = "$plat" ] && continue
  if grep -aqE "^platform $other\$" "$bin"; then finding "$bin also carries the $other manifest: a binary must carry only its own platform's library"; fi
done
echo "verify-release-cleat: $bin carries the $plat library ($want) and no other platform's"

host=$(uname -s | tr '[:upper:]' '[:lower:]')
# VERIFY_RELEASE_CLEAT_NO_EXEC is for the self-test only: its fake binaries are text. Nothing in a release sets it.
if [ "$host" != "$goos" ] || [ -n "${VERIFY_RELEASE_CLEAT_NO_EXEC:-}" ]; then
  echo "verify-release-cleat: not executed: this is a $host host and the binary is $goos (content checks only)"
  exit 0
fi
tmp=$(mktemp -d "${TMPDIR:-/tmp}/verify-release-cleat.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
printf 'module example.com/verify\n\ngo 1.21\n' > "$tmp/go.mod"
rc=0; out=$("$bin" setup-wasmtime --check --dir "$tmp" 2>&1) || rc=$?
if [ "$rc" -ne 0 ] || ! printf '%s' "$out" | grep -q 'nothing to set up'; then
  finding "$bin setup-wasmtime --check exited $rc, wanted 0 and 'nothing to set up': $out"
fi
echo "verify-release-cleat: executed $bin setup-wasmtime --check: nothing to set up, exit 0"
