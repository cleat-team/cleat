#!/usr/bin/env bash
# Put the official wasmtime C API library, with its own C headers and with the LLVM bitcode sections removed, where the Go build can link it.
#
# WHY THIS EXISTS. wasmtime-go ships a prebuilt libwasmtime.a under build/<platform>/ and links it through a #cgo directive. From go1.27.4 the go command
# refuses a linker input that carries LLVM bitcode (`disallowed LTO section ".llvmbc"`; ELF `.llvmbc`/`.llvmcmd`, Mach-O `__LLVM,__bitcode`/`__LLVM,__cmdline`),
# and upstream's archives carry it (wasmtime-go#299). A rebuild without LTO does NOT clear it: the precompiled std and core still carry about 9 MB of bitcode.
# What clears it is removing the sections from the official archive, which is what this does, so cleat builds nothing itself and uses the library upstream
# released and signed off on. The check also applies only to libraries under the working directory, GOMODCACHE or the temp dir, so a test of "does Go accept it"
# has to put the archive there: an archive outside those places is accepted without being looked at.
#
# WHAT IT DOES, for each requested platform:
#   1. take the pinned tarball (scripts/wasmtime-archive.pins) from the cache, or download it with a bounded retry window, and check its sha256 either way. A
#      cached file that fails the check is replaced, with a warning; a download that fails it is refused and not retried (wrong bytes are not an outage).
#   2. remove the LLVM sections from lib/libwasmtime.a with the objcopy for that platform's format, then LOOK: the sections are counted in the archive before
#      and after, and the "before" count must be above zero, or the count cannot see what it exists to find.
#   3. copy the archive's own C headers over the module's build/include. They come from the same tarball as the library, so the headers a build compiles
#      against and the library it links are one release, whatever version go.mod names for the Go module.
# and it copies the wasmtime-go module's Go sources (from the module cache, so the version go.mod names) around them to <dest>, which go.work replaces the module
# with. go.mod is not touched: a `replace` there is refused by `go install pkg@version`, a go.work one is ignored by it.
#
# THE RETRY BOUND. As scripts/fetch-wasm-tools.sh: no new attempt starts once 240 s have gone, one attempt is bounded by --connect-timeout 15 and --max-time 120,
# sleeps between attempts are 5, 10, 20, 40 s plus a random 0 to half of themselves.
#
# EXIT: 0 prepared (or already up to date); 1 a finding (a digest does not match, sections remain after the strip, two platforms carry different headers);
#       2 could not establish (no network and nothing cached, no objcopy for the platform, the module is not in the module cache, a usage error). 1 says "look
#       at what I named", 2 says "this check is broken, the subject may be fine".
#
# Usage:
#   scripts/wasmtime-archive.sh prepare [--platforms P1,P2] [--dest DIR] [--cache DIR]
#   scripts/wasmtime-archive.sh embed --out DIR [--from DIR] [--platforms P1,P2]   pack the prepared libraries for the cleat CLI (cleat#4609)
#   scripts/wasmtime-archive.sh version           the pinned wasmtime release
#   scripts/wasmtime-archive.sh self-test
#
# Platforms are wasmtime-go's directory names: linux-x86_64 linux-aarch64 macos-aarch64 macos-x86_64. The default is the host's.
# Environment (WASMTIME_ARCHIVE_OBJCOPY is a supported override; the two NO_* variables are test seams that nothing in CI or a build sets):
#   WASMTIME_ARCHIVE_PINS         the pins file
#   WASMTIME_ARCHIVE_BASE_URL     where releases are downloaded from (default the GitHub releases URL)
#   WASMTIME_ARCHIVE_MODULE_DIR   use this directory as the wasmtime-go module instead of asking `go list`
#   WASMTIME_ARCHIVE_BUDGET_S, WASMTIME_ARCHIVE_FIRST_DELAY_S   the 240 and 5 above
#   WASMTIME_ARCHIVE_OBJCOPY      a SUPPORTED override: the objcopy to strip with, used instead of looking for one. The Homebrew formula sets it to llvm's on macOS
#                                 (packaging/homebrew/Formula/cleat.rb.tmpl), which is not on PATH there; the self-test sets it to a stand-in.
#   WASMTIME_ARCHIVE_NO_OBJDUMP, WASMTIME_ARCHIVE_NO_OBJCOPY   self-test only: "no objdump exists", "no objcopy exists". Nothing in a build sets them.
#
# Needs: bash, curl, tar with xz, sha256sum or shasum, and an objcopy that can edit the platform's archives: for linux-* the binutils objcopy (or
# aarch64-linux-gnu-objcopy for a cross build, which the release workflow already installs) or llvm-objcopy; for macos-* llvm-objcopy (`brew install llvm`,
# or `rustup component add llvm-tools`, which provides rust-objcopy). The sections are counted before and after with the objdump that matches
# the objcopy (or llvm-objdump or the host's objdump); with none, the strip cannot be verified and the script exits 2 rather than carry on.

set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/.." && pwd)
PINS=${WASMTIME_ARCHIVE_PINS:-$here/wasmtime-archive.pins}
BASE_URL=${WASMTIME_ARCHIVE_BASE_URL:-https://github.com/bytecodealliance/wasmtime/releases/download}
ALL_PLATFORMS="linux-x86_64 linux-aarch64 macos-aarch64 macos-x86_64"

# Exit statuses, INSIDE the script: 2 could not look, 97 a finding. on_exit maps them to the documented 0/1/2 and turns anything ELSE into 2, because a tool that
# fails on its own (an objcopy that exists but errors, a copy that dies) exits with the status of that tool, usually 1, and 1 means "look at what I named" (the
# first version let exactly that through: a failing objcopy read as a finding with no FINDING line, found in review of cleat#4567). A finding raised inside a
# command substitution still arrives as 97 in the parent, which is why it is not simply `exit 1`.
# 97, NOT 64: 64 is BSD's EX_USAGE, which a tool run here (cp with no arguments on macOS) exits with, so a tool's own usage error would have read as a finding.
# 97 is not a status any tool the script runs is known to use; if one does, the explicit `|| unmeasured` after the call that matters (objcopy) still wins.
FINDING_STATUS=97
CLEANUP=()
on_exit() {
  local rc=$? d
  for d in ${CLEANUP[@]+"${CLEANUP[@]}"}; do
    [ -n "$d" ] || continue
    chmod -R u+w "$d" 2>/dev/null || true
    rm -rf "$d" 2>/dev/null || true
  done
  case $rc in
    0 | 2) exit "$rc" ;;
    "$FINDING_STATUS") exit 1 ;;
    *)
      echo "UNMEASURED: wasmtime-archive.sh stopped with status $rc that it did not raise itself (a tool it ran failed). This is a failure of the check, not a finding about the archive." >&2
      exit 2
      ;;
  esac
}
trap on_exit EXIT

unmeasured() {
  echo "UNMEASURED: $*" >&2
  echo "  This is a failure of the check, not a finding about the archive." >&2
  exit 2
}
finding() {
  echo "FINDING: $*" >&2
  exit "$FINDING_STATUS"
}

# need_tools <tool>...: UNMEASURED naming every missing tool, with the package that usually carries it. xz is the one that is easy to be without: the official
# golang image has none, and the failure without this is tar's "Child returned status 127", which names neither xz nor the package.
need_tools() {
  local missing="" tool
  for tool in "$@"; do command -v "$tool" >/dev/null 2>&1 || missing="$missing $tool"; done
  [ -z "$missing" ] || unmeasured "not installed:$missing (Debian and Ubuntu: apt-get install xz-utils for xz, build-essential for cc and ar; macOS: brew install xz)"
}

# --- pins -----------------------------------------------------------------------------------------------------------------------------------------------

pin_version() {
  awk '$1=="version" {print $2}' "$PINS" | head -1
}
# pin_field <platform> <2|3>: 2 is the sha256, 3 the asset name.
pin_field() {
  awk -v p="$1" -v f="$2" '$1=="archive" && $2==p {print $(f+1)}' "$PINS" | head -1
}

# --- platform and tools ---------------------------------------------------------------------------------------------------------------------------------

host_platform() {
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64) echo linux-x86_64 ;;
    Linux-aarch64 | Linux-arm64) echo linux-aarch64 ;;
    Darwin-arm64) echo macos-aarch64 ;;
    Darwin-x86_64) echo macos-x86_64 ;;
    *) unmeasured "no wasmtime platform is known for $(uname -s) $(uname -m)" ;;
  esac
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# objcopy_for <platform>: the path of an objcopy that can edit that platform's archives, or nothing. An ELF archive for another architecture needs that
# architecture's own objcopy (or LLVM's, which reads any), so the plain objcopy is only a candidate when the host is the platform's own architecture.
objcopy_for() {
  local plat=$1 host cand n
  # For the self-test: a stand-in that fails, to prove a failing objcopy is "could not look" and not a finding.
  if [ -n "${WASMTIME_ARCHIVE_OBJCOPY:-}" ]; then echo "$WASMTIME_ARCHIVE_OBJCOPY"; return 0; fi
  # For the self-test: "this machine has no objcopy", which no real machine reproduces reliably (rustup, Homebrew and cross toolchains each supply one).
  if [ -n "${WASMTIME_ARCHIVE_NO_OBJCOPY:-}" ]; then return 1; fi
  host=$(host_platform 2>/dev/null || true)
  local cands=()
  case $plat in
    linux-x86_64)
      [ "$host" = linux-x86_64 ] && cands+=(objcopy)
      cands+=(x86_64-linux-gnu-objcopy)
      ;;
    linux-aarch64)
      [ "$host" = linux-aarch64 ] && cands+=(objcopy)
      cands+=(aarch64-linux-gnu-objcopy)
      ;;
  esac
  cands+=(llvm-objcopy)
  for n in 22 21 20 19 18 17 16 15 14; do cands+=("llvm-objcopy-$n"); done
  cands+=(rust-objcopy)
  for cand in "${cands[@]}"; do
    if command -v "$cand" >/dev/null 2>&1; then command -v "$cand"; return 0; fi
  done
  if command -v rustc >/dev/null 2>&1; then
    local sysroot rhost
    sysroot=$(rustc --print sysroot) && rhost=$(rustc -vV | sed -n 's/^host: //p')
    if [ -x "$sysroot/lib/rustlib/$rhost/bin/rust-objcopy" ]; then echo "$sysroot/lib/rustlib/$rhost/bin/rust-objcopy"; return 0; fi
  fi
  for cand in /opt/homebrew/opt/llvm/bin/llvm-objcopy /usr/local/opt/llvm/bin/llvm-objcopy; do
    if [ -x "$cand" ]; then echo "$cand"; return 0; fi
  done
  return 1
}

# sections_to_remove <platform>: the section names, one per line, for the platform's object format.
sections_to_remove() {
  case $1 in
    linux-*) printf '%s\n' .llvmbc .llvmcmd ;;
    macos-*) printf '%s\n' __LLVM,__bitcode __LLVM,__cmdline ;;
    *) unmeasured "no object format is known for platform $1" ;;
  esac
}

# objdump_for <objcopy>: an objdump that can list sections of the archives that objcopy edits: the one beside it (llvm-objcopy-18 -> llvm-objdump-18,
# aarch64-linux-gnu-objcopy -> aarch64-linux-gnu-objdump), then LLVM's, then the host's own, which reads its own platform's format (Apple's is LLVM's).
objdump_for() {
  # For the self-test: pretend no objdump exists, to prove that an unverifiable strip is "could not look" and not a pass.
  if [ -n "${WASMTIME_ARCHIVE_NO_OBJDUMP:-}" ]; then return 1; fi
  local d=${1/objcopy/objdump} c n
  if [ -x "$d" ]; then echo "$d"; return 0; fi
  if command -v "$d" >/dev/null 2>&1; then command -v "$d"; return 0; fi
  for c in llvm-objdump llvm-objdump-22 llvm-objdump-21 llvm-objdump-20 llvm-objdump-19 llvm-objdump-18 llvm-objdump-17 llvm-objdump-16 llvm-objdump-15 llvm-objdump-14 objdump; do
    n=$(command -v "$c" 2>/dev/null) && { echo "$n"; return 0; }
  done
  return 1
}

# lto_sections_in <objcopy> <archive>: how many LLVM bitcode or command-line sections the archive's members carry, read with the objdump that sits beside
# the objcopy. Prints "unverified" when there is no such objdump. The pattern is the section names above, not the string "bitcode": a search for a word finds
# it in archives Go accepts and in ones it rejects alike (measured 2026-11-28), which is why this reads section headers.
lto_sections_in() {
  local dump
  dump=$(objdump_for "$1") || { echo unverified; return 0; }
  { "$dump" -h "$2" 2>/dev/null || true; } | { grep -cE '(^|[[:space:]])(\.llvmbc|\.llvmcmd|__bitcode|__cmdline)([[:space:]]|$)' || true; }
}

# strip_archive <platform> <in.a> <out.a>: removes the sections, and counts them before and after. Exit 2 if the count cannot see them in the input, 1 if
# any remain in the output.
strip_archive() {
  local plat=$1 in=$2 out=$3 tool before after args=() s
  tool=$(objcopy_for "$plat") || unmeasured "no objcopy was found that can edit a $plat archive (looked for objcopy, the target's own objcopy, llvm-objcopy[-N], rust-objcopy)"
  while IFS= read -r s; do args+=("--remove-section=$s"); done < <(sections_to_remove "$plat")
  before=$(lto_sections_in "$tool" "$in")
  if [ "$before" = unverified ]; then
    # Not a pass with a warning: a strip nobody could count is a strip nobody verified, and a 0 here would be an unmeasured green. The go build would catch a
    # section that remained, but only on go1.27.4 and newer and only where the library sits under a directory go scans, so it is not this script's evidence.
    unmeasured "no objdump was found beside $tool or on this machine, so the LLVM sections in the $plat archive cannot be counted before or after the strip (looked for the objdump that matches the objcopy, llvm-objdump[-N], objdump); install binutils or LLVM"
  elif [ "$before" -eq 0 ]; then
    unmeasured "the section count finds no LLVM section in the UNSTRIPPED $plat archive, so it cannot be trusted to find any in the stripped one (objdump beside $tool)"
  fi
  "$tool" "${args[@]}" "$in" "$out" || unmeasured "$tool failed to remove the LLVM sections from the $plat archive (see its message above); the archive was not stripped"
  after=$(lto_sections_in "$tool" "$out")
  if [ "$after" != unverified ] && [ "$after" -ne 0 ]; then
    finding "$plat: $after LLVM section(s) remain in the stripped archive (before: $before) -- $tool did not remove them"
  fi
  echo "wasmtime-archive: $plat: stripped with ${tool##*/}: LLVM sections ${before} -> ${after}"
}

# --- download -------------------------------------------------------------------------------------------------------------------------------------------

backoff_wait() { WAIT_S=$(($1 + RANDOM % ($1 / 2 + 1))); }

# fetch_tarball <platform> <cachedir>: prints the path of a verified tarball.
fetch_tarball() {
  local plat=$1 cache=$2 want name version url dest part attempt=0 delay budget start wait
  want=$(pin_field "$plat" 2); name=$(pin_field "$plat" 3); version=$(pin_version)
  [ -n "$want" ] && [ -n "$name" ] && [ -n "$version" ] || unmeasured "no pin for $plat in $PINS"
  mkdir -p "$cache"
  dest="$cache/$name"
  if [ -f "$dest" ]; then
    if [ "$(sha256_of "$dest")" = "$want" ]; then
      echo "wasmtime-archive: $plat: using the cached $name (sha256 verified, no download)" >&2
      echo "$dest"; return 0
    fi
    echo "::warning::wasmtime-archive: the cached $dest failed its sha256 check and was NOT used; downloading it again. Delete it by hand if this repeats." >&2
    rm -f "$dest"
  fi
  url="$BASE_URL/v$version/$name"
  part="$dest.partial"
  budget=${WASMTIME_ARCHIVE_BUDGET_S:-240}; delay=${WASMTIME_ARCHIVE_FIRST_DELAY_S:-5}; start=$SECONDS
  while :; do
    attempt=$((attempt + 1))
    rm -f "$part"
    if curl -sSLf --connect-timeout 15 --max-time 120 -o "$part" "$url"; then break; fi
    backoff_wait "$delay"; wait=$WAIT_S
    if [ $((SECONDS - start + wait)) -gt "$budget" ]; then
      rm -f "$part"
      unmeasured "could not download $url after $attempt attempt(s) in $((SECONDS - start))s (retry budget ${budget}s)"
    fi
    echo "wasmtime-archive: $plat: attempt $attempt failed after $((SECONDS - start))s; retrying in ${wait}s" >&2
    sleep "$wait"
    delay=$((delay * 2)); [ "$delay" -gt 60 ] && delay=60
  done
  if [ "$(sha256_of "$part")" != "$want" ]; then
    rm -f "$part"
    finding "$plat: the downloaded $name does not match the pinned sha256 $want; refusing it (not retried: wrong bytes are not an outage)"
  fi
  mv "$part" "$dest"
  echo "wasmtime-archive: $plat: downloaded $name in $attempt attempt(s), sha256 verified" >&2
  echo "$dest"
}

# --- headers --------------------------------------------------------------------------------------------------------------------------------------------

# headers_agree <dirA> <dirB>: 0 when the C headers (*.h; the C++ *.hh are not used) are the same set with the same contents.
headers_agree() {
  diff -r -q -x '*.hh' -x '*.md' -x '*.go' "$1" "$2" >/dev/null 2>&1
}

# --- prepare --------------------------------------------------------------------------------------------------------------------------------------------

module_dir() {
  local d
  if [ -n "${WASMTIME_ARCHIVE_MODULE_DIR:-}" ]; then d=$WASMTIME_ARCHIVE_MODULE_DIR
  else
  # GOWORK=off: this runs BEFORE go.work's replace has anything to point at, and `go list -m` under it would fail on the missing directory.
  d=$(cd "$root" && GOWORK=off go list -m -f '{{.Dir}}' github.com/bytecodealliance/wasmtime-go/v48 2>/dev/null) || d=""
  if [ -z "$d" ] || [ ! -d "$d" ]; then
    (cd "$root" && GOWORK=off go mod download github.com/bytecodealliance/wasmtime-go/v48) >&2 || unmeasured "the wasmtime-go module is not in the module cache and could not be downloaded"
    d=$(cd "$root" && GOWORK=off go list -m -f '{{.Dir}}' github.com/bytecodealliance/wasmtime-go/v48)
  fi
  fi
  # A directory that is not the wasmtime-go module must stop here, before prepare touches anything: a `go` that is not the real one (a test's stand-in, a
  # wrapper that prints a banner) answers `go list` with some text, and copying from "some text" after the old directory had been removed left no directory at all.
  [ -f "$d/go.mod" ] && [ -f "$d/ffi.go" ] && [ -d "$d/build" ] || unmeasured "'$d' is not the wasmtime-go module (no go.mod, ffi.go and build/ in it), so there is nothing to copy the Go sources from"
  echo "$d"
}

module_version() {
  if [ -n "${WASMTIME_ARCHIVE_MODULE_DIR:-}" ]; then echo test; return 0; fi
  (cd "$root" && GOWORK=off go list -m -f '{{.Version}}' github.com/bytecodealliance/wasmtime-go/v48)
}

prepare() {
  local platforms="" dest="$root/.wasmtime/wasmtime-go" cache="${WASMTIME_ARCHIVE_CACHE:-$root/.wasmtime/cache}"
  while [ "$#" -gt 0 ]; do
    case $1 in
      --platforms) platforms=${2:?--platforms needs a value}; shift ;;
      --dest) dest=${2:?--dest needs a value}; shift ;;
      --cache) cache=${2:?--cache needs a value}; shift ;;
      *) unmeasured "unknown argument $1 (a usage error)" ;;
    esac
    shift
  done
  [ -n "$platforms" ] || platforms=$(host_platform)
  platforms=${platforms//,/ }
  local p
  for p in $platforms; do
    case " $ALL_PLATFORMS " in *" $p "*) ;; *) unmeasured "unknown platform $p (usage error; known: $ALL_PLATFORMS)" ;; esac
    [ -n "$(pin_field "$p" 2)" ] || unmeasured "$PINS has no pin for $p"
  done
  need_tools curl tar xz

  local mod modver version stamp
  mod=$(module_dir); modver=$(module_version); version=$(pin_version)
  stamp=$( { cat "$PINS"; echo "module $modver"; echo "platforms $platforms"; cat "${BASH_SOURCE[0]}"; } | { if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi; } | cut -d' ' -f1)
  if [ -f "$dest/.wasmtime-archive.stamp" ] && [ "$(cat "$dest/.wasmtime-archive.stamp")" = "$stamp" ]; then
    local ok=1
    for p in $platforms; do [ -f "$dest/build/$p/libwasmtime.a" ] || ok=0; done
    if [ "$ok" = 1 ]; then echo "wasmtime-archive: $dest is up to date (wasmtime $version, module $modver, $platforms)"; return 0; fi
  fi

  local work
  work=$(mktemp -d "${TMPDIR:-/tmp}/wasmtime-archive.XXXXXX")
  CLEANUP+=("$work")
  # Go sources, headers' directory skeleton and the empty.go package stubs from the module, but none of its libraries: every build/<platform>/ directory is a Go
  # package that `cleat build` loads whatever the platform, so all five directories stay, and a platform not requested here simply has no library in it.
  # An earlier run that was interrupted can leave read-only directories (copied from the module cache, which is read-only), and rm -rf cannot remove those.
  # Built in a staging directory beside $dest and swapped in at the end, so that a run that fails anywhere (a download that does not match its pin, no network,
  # a missing tool) leaves the previous, working $dest exactly as it was. The first version removed $dest first and built in place: a test that runs `make` with a
  # stand-in `go` made it fail after the removal, and every build that followed in that run died on "reading .wasmtime/wasmtime-go/go.mod".
  # A directory of its own per run (mktemp), so two prepares at once, or one beside a leftover of an interrupted one, never share a staging directory.
  mkdir -p "$(dirname "$dest")"
  local stage
  stage=$(mktemp -d "$dest.staging.XXXXXX")
  # on_exit removes it, so a failed run leaves nothing but the previous $dest.
  CLEANUP+=("$stage")
  # Not `tar cf - | tar xf -`: the module cache's directories are read-only (0555), GNU tar creates each with that mode BEFORE writing into it, and the copy
  # then dies with "Cannot mkdir: Permission denied" (measured on Linux 2026-11-29; macOS tolerated it). Directories are made first, then the files copied.
  (cd "$mod" && find . -type d) | while IFS= read -r d; do mkdir -p "$stage/$d"; done
  (cd "$mod" && find . -type f ! -name '*.a' ! -name '*_test.go') | while IFS= read -r f; do cp "$mod/$f" "$stage/$f"; done
  chmod -R u+w "$stage"
  find "$stage/build/include" -name '*.h' -type f -delete

  local first="" tarball name dir
  for p in $platforms; do
    tarball=$(fetch_tarball "$p" "$cache")
    name=$(pin_field "$p" 3); dir="$work/$p"; mkdir -p "$dir"
    tar -xJf "$tarball" -C "$dir" || unmeasured "could not unpack $tarball (is xz installed?)"
    local inner="$dir/${name%.tar.xz}"
    [ -f "$inner/lib/libwasmtime.a" ] && [ -d "$inner/include" ] || finding "$p: $name does not contain lib/libwasmtime.a and include/"
    if [ -z "$first" ]; then
      first="$inner/include"
      (cd "$first" && find . -name '*.h' -type f) | while IFS= read -r f; do mkdir -p "$stage/build/include/$(dirname "$f")"; cp "$first/$f" "$stage/build/include/$f"; done
    else
      headers_agree "$first" "$inner/include" || finding "the C headers in $name differ from those of the first platform's archive; one release is expected to carry one set"
    fi
    mkdir -p "$stage/build/$p"
    strip_archive "$p" "$inner/lib/libwasmtime.a" "$stage/build/$p/libwasmtime.a"
  done

  {
    echo "wasmtime $version  (module wasmtime-go $modver, platforms: $platforms)"
    for p in $platforms; do echo "$(sha256_of "$stage/build/$p/libwasmtime.a")  build/$p/libwasmtime.a"; done
  } > "$stage/.wasmtime-archive.manifest"
  echo "$stamp" > "$stage/.wasmtime-archive.stamp"
  # Swap. Everything above has succeeded; only now is the previous directory replaced.
  [ -e "$dest" ] && chmod -R u+w "$dest"
  rm -rf "$dest"
  # mktemp -d makes the staging directory 0700, and a rename keeps the mode: the prepared directory would be readable by its owner only, so a build run as a
  # different user (a container's build user, a CI step under sudo) could not read the module it replaces. A directory a `go mod download` made is 0755.
  chmod 755 "$stage"
  mv "$stage" "$dest"
  echo "wasmtime-archive: prepared $dest (wasmtime $version, module $modver, $platforms)"
}

# --- embed ----------------------------------------------------------------------------------------------------------------------------------------------

# embed [--from DIR] --out DIR [--platforms P1,P2]: packs what `cleat setup-wasmtime` carries inside the cleat CLI (cleat#4609): for each platform one
# <platform>.tar.gz holding the prepared build/<platform>/libwasmtime.a and the release's C headers (build/include/**/*.h), and one <platform>.manifest.
# THE EMBEDDED BYTES ARE THE ONES PREPARE VERIFIED. They are read out of the prepared directory (default .wasmtime/wasmtime-go), the same one a checkout links,
# and the library's sha256 must still equal the one prepare recorded in .wasmtime-archive.manifest (a library edited since is a finding). Then the tarball
# is unpacked again and THE BYTES THAT WILL BE EMBEDDED are counted for LLVM sections: not zero is a finding (exit 1) and a count that cannot be made is
# UNMEASURED (exit 2), so a release cannot ship a library the strip did not clean.
# Manifest, one `key value` per line: release, platform, library_sha256 (the stripped library: the strip is not byte-deterministic across objcopy versions,
# so this cannot be pinned in the repository and is recorded instead), tarball_sha256.
embed() {
  local from="$root/.wasmtime/wasmtime-go" out="" platforms=""
  while [ "$#" -gt 0 ]; do
    case $1 in
      --from) from=${2:?--from needs a value}; shift ;;
      --out) out=${2:?--out needs a value}; shift ;;
      --platforms) platforms=${2:?--platforms needs a value}; shift ;;
      *) unmeasured "unknown argument $1 (a usage error)" ;;
    esac
    shift
  done
  [ -n "$out" ] || unmeasured "embed needs --out DIR (a usage error)"
  [ -f "$from/.wasmtime-archive.manifest" ] || unmeasured "$from is not a prepared directory (no .wasmtime-archive.manifest): run scripts/wasmtime-archive.sh prepare first"
  need_tools tar gzip
  local p
  if [ -z "$platforms" ]; then
    for p in $ALL_PLATFORMS; do [ -s "$from/build/$p/libwasmtime.a" ] && platforms="$platforms $p"; done
    platforms=${platforms# }
  fi
  [ -n "$platforms" ] || unmeasured "$from holds no prepared library for any platform"
  platforms=${platforms//,/ }
  local version work x lib want got tool n
  version=$(pin_version)
  work=$(mktemp -d "${TMPDIR:-/tmp}/wasmtime-embed.XXXXXX")
  CLEANUP+=("$work")
  mkdir -p "$out"
  for p in $platforms; do
    case " $ALL_PLATFORMS " in *" $p "*) ;; *) unmeasured "unknown platform $p (usage error; known: $ALL_PLATFORMS)" ;; esac
    lib="$from/build/$p/libwasmtime.a"
    [ -s "$lib" ] || unmeasured "$from has no prepared library for $p"
    want=$(awk -v f="build/$p/libwasmtime.a" '$2==f {print $1}' "$from/.wasmtime-archive.manifest")
    [ -n "$want" ] || unmeasured "$from/.wasmtime-archive.manifest records no digest for build/$p/libwasmtime.a"
    [ "$(sha256_of "$lib")" = "$want" ] || finding "$p: the library in $from no longer matches the digest prepare recorded; it was changed after it was verified"
    # A .part is removed by on_exit if a check below refuses the library, so a refusal leaves no tarball and no half of one for a release step to pick up.
    CLEANUP+=("$out/$p.tar.gz.part")
    # COPYFILE_DISABLE: on macOS, bsdtar writes a file's extended attributes (com.apple.provenance, which a sandboxed process puts on everything it creates) as an
    # AppleDouble sibling entry, ._name, beside it. bsdtar HIDES those entries when it lists or extracts, so a listing looks clean; the Go that unpacks the tarball
    # on a user's machine saw them as files, wrote build/<platform>/._libwasmtime.a, and the linker rejected it ("invalid linker input file"). Found by the
    # end-to-end run (cleat#4609); the check just below looks at the raw bytes for the same reason.
    ( cd "$from" && { echo "build/$p/libwasmtime.a"; find build/include -name '*.h' -type f | sort; } | COPYFILE_DISABLE=1 tar -cf - -T - ) | gzip -n -9 > "$out/$p.tar.gz.part"
    # Raw bytes, not `tar -t`: a listing by the tar that made it is the thing that hides the entry. "/._" is how a name appears in a header.
    if gzip -dc "$out/$p.tar.gz.part" | LC_ALL=C grep -aq '/\._'; then
      finding "$p: the tarball carries an AppleDouble (._*) entry, which would be written into a user's project as a file the linker rejects"
    fi
    x="$work/$p"; mkdir -p "$x"
    tar -xzf "$out/$p.tar.gz.part" -C "$x" || unmeasured "could not unpack the tarball just made for $p"
    # The round trip: what comes OUT of the tarball is what is counted below and what the manifest records. This guards a tar or gzip that mangles a file
    # silently; it has no self-test of its own (a mangling tar cannot be provoked), so it is read, not measured, that it refuses.
    got=$(sha256_of "$x/build/$p/libwasmtime.a")
    [ "$got" = "$want" ] || finding "$p: the library inside the tarball differs from the prepared one"
    tool=$(objcopy_for "$p") || unmeasured "no objcopy was found for $p, so the sections in the bytes to be embedded cannot be counted"
    n=$(lto_sections_in "$tool" "$x/build/$p/libwasmtime.a")
    [ "$n" != unverified ] || unmeasured "no objdump was found beside $tool, so the LLVM sections in the bytes to be embedded for $p cannot be counted"
    [ "$n" -eq 0 ] || finding "$p: $n LLVM section(s) in the library about to be embedded; the release would ship what the strip did not clean"
    mv "$out/$p.tar.gz.part" "$out/$p.tar.gz"
    {
      echo "release $version"
      echo "platform $p"
      echo "library_sha256 $got"
      echo "tarball_sha256 $(sha256_of "$out/$p.tar.gz")"
    } > "$out/$p.manifest"
    echo "wasmtime-archive: embed: $p: $(wc -c < "$out/$p.tar.gz" | tr -d ' ') bytes, library $got, LLVM sections 0"
  done
}

# --- self-test ------------------------------------------------------------------------------------------------------------------------------------------

self_test() {
  local me=$here/wasmtime-archive.sh fails=0 work
  need_tools curl tar xz cc ar
  work=$(mktemp -d "${TMPDIR:-/tmp}/wasmtime-archive-selftest.XXXXXX")
  CLEANUP+=("$work")

  expect() { # expect <name> <condition: 0 holds>
    if [ "$2" = 0 ]; then echo "ok   $1"; else echo "FAIL $1"; [ -n "${out:-}" ] && printf '%s\n' "$out" | sed 's/^/       | /' | head -12; fails=$((fails + 1)); fi
  }

  # 1. the real pins file parses: a version, and for every platform a 64-hex digest and an asset name that carries the version.
  local v p bad=0
  v=$(pin_version)
  [ -n "$v" ] || bad=1
  for p in $ALL_PLATFORMS; do
    [[ "$(pin_field "$p" 2)" =~ ^[0-9a-f]{64}$ ]] || bad=1
    case "$(pin_field "$p" 3)" in *"v$v-"*) ;; *) bad=1 ;; esac
  done
  expect "the pins file names one version and a digest and asset for every platform" "$bad"

  # 2. a synthetic release for the host platform: one object that carries a .llvmbc / __LLVM,__bitcode section, in an archive, with a header.
  local plat triple
  plat=$(host_platform)
  case $plat in linux-x86_64) triple=x86_64-linux ;; linux-aarch64) triple=aarch64-linux ;; macos-aarch64) triple=aarch64-macos ;; macos-x86_64) triple=x86_64-macos ;; esac
  local tool sec
  tool=$(objcopy_for "$plat") || unmeasured "the self-test needs an objcopy for $plat"
  sec=$(sections_to_remove "$plat" | head -1)
  mkdir -p "$work/rel/v9.9.9" "$work/pkg/wasmtime-v9.9.9-$triple-c-api/lib" "$work/pkg/wasmtime-v9.9.9-$triple-c-api/include/wasmtime"
  printf 'int cleat_selftest(void) { return 1; }\n' > "$work/x.c"
  cc -c -o "$work/x.o" "$work/x.c"
  printf 'not really bitcode' > "$work/bc.bin"
  "$tool" --add-section "$sec=$work/bc.bin" "$work/x.o" || unmeasured "$tool could not add a $sec section to a test object, so the self-test cannot build its positive control"
  ar rcs "$work/pkg/wasmtime-v9.9.9-$triple-c-api/lib/libwasmtime.a" "$work/x.o"
  printf '#define WASMTIME_VERSION "9.9.9"\n' > "$work/pkg/wasmtime-v9.9.9-$triple-c-api/include/wasmtime.h"
  printf '/* nested */\n' > "$work/pkg/wasmtime-v9.9.9-$triple-c-api/include/wasmtime/x.h"
  printf '// C++ only\n' > "$work/pkg/wasmtime-v9.9.9-$triple-c-api/include/wasm.hh"
  local tarname=wasmtime-v9.9.9-$triple-c-api.tar.xz
  tar -cJf "$work/rel/v9.9.9/$tarname" -C "$work/pkg" "wasmtime-v9.9.9-$triple-c-api"
  local good_sha
  good_sha=$(sha256_of "$work/rel/v9.9.9/$tarname")
  printf 'version 9.9.9\narchive %s %s %s\n' "$plat" "$good_sha" "$tarname" > "$work/pins"

  # the module the Go sources come from: Go files, stubs for every platform, an OLD header and OLD libraries that must not survive.
  local m=$work/mod q
  mkdir -p "$m/build/include/wasmtime"
  printf 'module github.com/bytecodealliance/wasmtime-go/v48\n' > "$m/go.mod"
  printf 'package wasmtime\n' > "$m/ffi.go"
  printf 'package wasmtime\n' > "$m/ffi_test.go"
  printf 'package include\n' > "$m/build/include/empty.go"
  printf '#define WASMTIME_VERSION "OLD"\n' > "$m/build/include/wasmtime.h"
  printf '/* old only */\n' > "$m/build/include/wasmtime/old-only.h"
  for q in $ALL_PLATFORMS; do mkdir -p "$m/build/$q"; printf 'package x\n' > "$m/build/$q/empty.go"; printf 'OLD' > "$m/build/$q/libwasmtime.a"; done

  run() { # run <extra env...> -- args: runs prepare against the synthetic release, prints output, returns its status
    WASMTIME_ARCHIVE_PINS="$work/pins" WASMTIME_ARCHIVE_MODULE_DIR="$m" "$@"
  }

  # 3. a detector known-positive: the unstripped archive must read as having sections, or the count is blind.
  local raw
  raw=$(lto_sections_in "$tool" "$work/pkg/wasmtime-v9.9.9-$triple-c-api/lib/libwasmtime.a")
  expect "the section count sees the section in the unstripped test archive (got: $raw)" "$([ "$raw" != unverified ] && [ "$raw" -gt 0 ] && echo 0 || echo 1)"

  # 4. a good prepare.
  local out rc d=$work/dest
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  expect "prepare succeeds on a good release (rc=$rc)" "$rc"
  local after
  after=$(lto_sections_in "$tool" "$d/build/$plat/libwasmtime.a")
  expect "the installed archive carries no LLVM section (got: $after)" "$([ "$after" = 0 ] && echo 0 || echo 1)"
  expect "the installed archive still holds the object" "$(ar t "$d/build/$plat/libwasmtime.a" 2>/dev/null | grep -q 'x.o' && echo 0 || echo 1)"
  expect "the headers are the release's, not the module's (and the module's old-only header is gone)" "$(grep -q 9.9.9 "$d/build/include/wasmtime.h" && [ ! -e "$d/build/include/wasmtime/old-only.h" ] && [ -f "$d/build/include/wasmtime/x.h" ] && echo 0 || echo 1)"
  expect "the prepared directory is mode 755, not the 0700 that mktemp -d makes" "$(find "$d" -maxdepth 0 -perm 755 | grep -q . && echo 0 || echo 1)"
  expect "the C++ headers are not installed" "$([ ! -e "$d/build/include/wasm.hh" ] && echo 0 || echo 1)"
  expect "the module's own libraries are gone and its package stubs are kept for every platform" "$(
    ok=0; for q in $ALL_PLATFORMS; do [ -f "$d/build/$q/empty.go" ] || ok=1; [ "$q" = "$plat" ] || [ ! -e "$d/build/$q/libwasmtime.a" ] || ok=1; done; echo $ok)"
  expect "the module's Go sources are copied and its tests are not" "$([ -f "$d/ffi.go" ] && [ ! -e "$d/ffi_test.go" ] && echo 0 || echo 1)"

  # 5. a second run is a no-op, and a changed pin is not.
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file:///nonexistent" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  expect "a second prepare with the same pins is up to date and needs no network" "$([ "$rc" = 0 ] && printf '%s' "$out" | grep -q 'up to date' && echo 0 || echo 1)"

  # 6. the cached tarball is used when the network is gone.
  rm -rf "$d"
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file:///nonexistent" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  expect "a verified cached tarball is used with no network" "$([ "$rc" = 0 ] && printf '%s' "$out" | grep -q 'using the cached' && echo 0 || echo 1)"

  # 7. a corrupt cache entry is warned about and replaced.
  rm -rf "$d"; printf 'corrupt' > "$work/cache/$tarname"
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  expect "a corrupt cache entry is warned about and replaced" "$([ "$rc" = 0 ] && printf '%s' "$out" | grep -q 'failed its sha256 check' && echo 0 || echo 1)"

  # 8. wrong bytes from the network are a FINDING (1), not an outage, and nothing is installed.
  rm -rf "$d" "$work/cache2"; mkdir -p "$work/bad/v9.9.9"; printf 'wrong bytes' > "$work/bad/v9.9.9/$tarname"
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/bad" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache2" 2>&1) || rc=$?
  expect "a download that does not match its pin is exit 1 and says so (rc=$rc)" "$([ "$rc" = 1 ] && printf '%s' "$out" | grep -q 'does not match the pinned sha256' && [ ! -e "$d/build/$plat/libwasmtime.a" ] && echo 0 || echo 1)"

  # 8b. a prepare that FAILS does not take the previous, working directory with it. Make the directory good, force a re-prepare (drop the stamp), then fail
  # the re-prepare with wrong bytes: exit 1, and the library and the Go sources of the previous directory must still be there. Before staging, this was a
  # removal followed by a failure, and left nothing.
  rm -rf "$d"
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  rm -f "$d/.wasmtime-archive.stamp"; before=$(cat "$d/build/$plat/libwasmtime.a" | wc -c | tr -d ' ')
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/bad" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache2c" 2>&1) || rc=$?
  expect "a failed prepare leaves the previous directory intact (rc=$rc)" "$([ "$rc" = 1 ] && [ -f "$d/ffi.go" ] && [ "$(wc -c < "$d/build/$plat/libwasmtime.a" | tr -d ' ')" = "$before" ] && ! compgen -G "$d.staging.*" >/dev/null && echo 0 || echo 1)"

  # 8c. a module directory that is not wasmtime-go is UNMEASURED before anything is touched, and the previous directory survives.
  mkdir -p "$work/notamodule"
  rm -f "$d/.wasmtime-archive.stamp"
  rc=0; out=$(run env WASMTIME_ARCHIVE_MODULE_DIR="$work/notamodule" WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache" 2>&1) || rc=$?
  expect "a module directory that is not wasmtime-go is exit 2 and touches nothing (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'is not the wasmtime-go module' && [ -f "$d/ffi.go" ] && [ -f "$d/build/$plat/libwasmtime.a" ] && echo 0 || echo 1)"

  # 8d. an objcopy that EXISTS and FAILS is "could not look" (2), not a finding (1): it has no FINDING line and says nothing about the archive. Before this
  # case a failing objcopy exited with its own status, 1, and read as a finding (found in review of cleat#4567).
  printf '#!/bin/sh\necho "stand-in objcopy: refusing" >&2\nexit 1\n' > "$work/failing-objcopy"; chmod +x "$work/failing-objcopy"
  rm -rf "$d" "$work/cache4"
  rc=0; out=$(run env WASMTIME_ARCHIVE_OBJCOPY="$work/failing-objcopy" WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache4" 2>&1) || rc=$?
  expect "an objcopy that fails is exit 2 with UNMEASURED, not a finding (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'failed to remove the LLVM sections' && ! printf '%s' "$out" | grep -q '^FINDING' && [ ! -e "$d/build/$plat/libwasmtime.a" ] && echo 0 || echo 1)"

  # 8d2. a tool that exits with the old finding status (64, BSD's EX_USAGE) or the current one (97) is still "could not look": the status a tool uses is its own
  # business and must never be read as ours. 97 is the case that goes red if the explicit `|| unmeasured` is removed; 64 is the one that went red when 64 was ours.
  for st in 64 97; do
    printf '#!/bin/sh\necho "stand-in objcopy: exiting %s" >&2\nexit %s\n' "$st" "$st" > "$work/status-objcopy"; chmod +x "$work/status-objcopy"
    rm -rf "$d" "$work/cache4b"
    rc=0; out=$(run env WASMTIME_ARCHIVE_OBJCOPY="$work/status-objcopy" WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache4b" 2>&1) || rc=$?
    expect "an objcopy that exits $st is exit 2 with UNMEASURED, not a finding (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'failed to remove the LLVM sections' && ! printf '%s' "$out" | grep -q '^FINDING' && echo 0 || echo 1)"
  done

  # 8e. no objdump means the strip cannot be counted, which is "could not look" (2), never a pass with a warning (the coordinator's ruling on cleat#4567).
  rm -rf "$d" "$work/cache5"
  rc=0; out=$(run env WASMTIME_ARCHIVE_NO_OBJDUMP=1 WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache5" 2>&1) || rc=$?
  expect "no objdump is exit 2 with UNMEASURED and nothing installed (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'cannot be counted before or after the strip' && ! printf '%s' "$out" | grep -q '^FINDING' && [ ! -e "$d/build/$plat/libwasmtime.a" ] && echo 0 || echo 1)"

  # 9. no network and nothing cached is UNMEASURED (2), with a retry budget short enough to test.
  rm -rf "$d" "$work/cache3"
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file:///nonexistent" WASMTIME_ARCHIVE_BUDGET_S=1 WASMTIME_ARCHIVE_FIRST_DELAY_S=1 "$me" prepare --platforms "$plat" --dest "$d" --cache "$work/cache3" 2>&1) || rc=$?
  expect "no network and no cache is exit 2, not 0 or 1 (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'UNMEASURED' && echo 0 || echo 1)"

  # 10. an archive with nothing to strip cannot be told from a count that sees nothing: UNMEASURED, not a pass.
  local clean=$work/clean
  mkdir -p "$clean/rel/v9.9.9" "$clean/pkg/wasmtime-v9.9.9-$triple-c-api/lib" "$clean/pkg/wasmtime-v9.9.9-$triple-c-api/include"
  cc -c -o "$clean/y.o" "$work/x.c"; ar rcs "$clean/pkg/wasmtime-v9.9.9-$triple-c-api/lib/libwasmtime.a" "$clean/y.o"
  printf '#define X 1\n' > "$clean/pkg/wasmtime-v9.9.9-$triple-c-api/include/wasmtime.h"
  tar -cJf "$clean/rel/v9.9.9/$tarname" -C "$clean/pkg" "wasmtime-v9.9.9-$triple-c-api"
  printf 'version 9.9.9\narchive %s %s %s\n' "$plat" "$(sha256_of "$clean/rel/v9.9.9/$tarname")" "$tarname" > "$clean/pins"
  rc=0; out=$(WASMTIME_ARCHIVE_PINS="$clean/pins" WASMTIME_ARCHIVE_MODULE_DIR="$m" WASMTIME_ARCHIVE_BASE_URL="file://$clean/rel" "$me" prepare --platforms "$plat" --dest "$clean/d" --cache "$clean/c" 2>&1) || rc=$?
  local res=1
  if [ "$(lto_sections_in "$tool" "$clean/y.o")" = unverified ]; then
    res=0 # no objdump beside the objcopy: the count is not in play on this host, which strip_archive says out loud
  elif [ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'cannot be trusted'; then
    res=0
  fi
  expect "an archive with no LLVM section at all is not read as a successful strip (rc=$rc)" "$res"

  # 11. headers_agree, with its known-positive.
  mkdir -p "$work/ha/a" "$work/ha/b" "$work/ha/c"
  printf 'x\n' > "$work/ha/a/h.h"; printf 'x\n' > "$work/ha/b/h.h"; printf 'y\n' > "$work/ha/c/h.h"
  expect "headers_agree: equal sets agree" "$(headers_agree "$work/ha/a" "$work/ha/b" && echo 0 || echo 1)"
  expect "headers_agree: a changed header disagrees" "$(headers_agree "$work/ha/a" "$work/ha/c" && echo 1 || echo 0)"
  printf 'z\n' > "$work/ha/b/extra.h"
  expect "headers_agree: an extra header disagrees" "$(headers_agree "$work/ha/a" "$work/ha/b" && echo 1 || echo 0)"

  # 12. embed (cleat#4609), with its known-positives: a prepared directory embeds and its manifest records the library; a library still carrying sections is a
  # finding (exit 1), a library edited since prepare is a finding, and a directory that was never prepared is UNMEASURED (exit 2), not a pass.
  local e=$work/emb e_dest=$work/emb-dest
  rc=0; out=$(run env WASMTIME_ARCHIVE_BASE_URL="file://$work/rel" "$me" prepare --platforms "$plat" --dest "$e_dest" --cache "$work/cache" 2>&1) || rc=$?
  rc=0; out=$(run "$me" embed --from "$e_dest" --out "$e" 2>&1) || rc=$?
  expect "embed packs a prepared directory (rc=$rc)" "$rc"
  expect "embed wrote a tarball and a manifest that names the release and the library digest" "$([ -s "$e/$plat.tar.gz" ] && grep -q '^release 9.9.9$' "$e/$plat.manifest" && grep -q "^library_sha256 $(sha256_of "$e_dest/build/$plat/libwasmtime.a")$" "$e/$plat.manifest" && echo 0 || echo 1)"
  expect "the tarball holds the library and the release's headers and nothing else" "$([ "$(tar -tzf "$e/$plat.tar.gz" | grep -vc -e "^build/$plat/libwasmtime.a$" -e '^build/include/.*\.h$' || true)" = 0 ] && tar -tzf "$e/$plat.tar.gz" | grep -q "^build/include/wasmtime/x.h$" && echo 0 || echo 1)"
  # a library that still carries the section, recorded as if prepared (the digest matches, so only the section count can refuse it)
  mkdir -p "$work/emb-bad/build/$plat" "$work/emb-bad/build/include"
  cp "$work/pkg/wasmtime-v9.9.9-$triple-c-api/lib/libwasmtime.a" "$work/emb-bad/build/$plat/libwasmtime.a"
  printf '#define X 1\n' > "$work/emb-bad/build/include/wasmtime.h"
  printf 'wasmtime 9.9.9\n%s  build/%s/libwasmtime.a\n' "$(sha256_of "$work/emb-bad/build/$plat/libwasmtime.a")" "$plat" > "$work/emb-bad/.wasmtime-archive.manifest"
  rc=0; out=$(run "$me" embed --from "$work/emb-bad" --out "$work/emb-bad-out" 2>&1) || rc=$?
  expect "embed refuses a library that still carries LLVM sections (rc=$rc, want 1)" "$([ "$rc" = 1 ] && printf '%s' "$out" | grep -q 'LLVM section' && echo 0 || echo 1)"
  expect "and wrote no tarball for it" "$([ ! -e "$work/emb-bad-out/$plat.tar.gz" ] && echo 0 || echo 1)"
  # a library edited after prepare recorded its digest
  cp -R "$e_dest" "$work/emb-edit"; chmod -R u+w "$work/emb-edit"; printf 'x' >> "$work/emb-edit/build/$plat/libwasmtime.a"
  rc=0; out=$(run "$me" embed --from "$work/emb-edit" --out "$work/emb-edit-out" 2>&1) || rc=$?
  expect "embed refuses a library changed since prepare recorded it (rc=$rc, want 1)" "$([ "$rc" = 1 ] && printf '%s' "$out" | grep -q 'no longer matches' && echo 0 || echo 1)"
  # the count cannot be made: no objdump, then no objcopy. UNMEASURED (exit 2) and no tarball, never a pass and never a finding (cleat-review on #4619).
  rc=0; out=$(run env WASMTIME_ARCHIVE_NO_OBJDUMP=1 "$me" embed --from "$e_dest" --out "$work/emb-noobjdump" 2>&1) || rc=$?
  expect "embed with no objdump is exit 2 and UNMEASURED, and wrote no tarball (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'UNMEASURED' && printf '%s' "$out" | grep -q 'cannot be counted' && [ ! -e "$work/emb-noobjdump/$plat.tar.gz" ] && echo 0 || echo 1)"
  rc=0; out=$(run env WASMTIME_ARCHIVE_NO_OBJCOPY=1 "$me" embed --from "$e_dest" --out "$work/emb-noobjcopy" 2>&1) || rc=$?
  expect "embed with no objcopy is exit 2 and UNMEASURED, and wrote no tarball (rc=$rc)" "$([ "$rc" = 2 ] && printf '%s' "$out" | grep -q 'UNMEASURED' && printf '%s' "$out" | grep -q 'no objcopy was found' && [ ! -e "$work/emb-noobjcopy/$plat.tar.gz" ] && echo 0 || echo 1)"
  expect "a refusal leaves no .part behind" "$([ -z "$(find "$work/emb-bad-out" "$work/emb-noobjdump" "$work/emb-noobjcopy" -name '*.part' 2>/dev/null)" ] && echo 0 || echo 1)"
  # extended attributes: on macOS bsdtar would write each as a hidden ._ entry (see embed). The files get an attribute, embed must still pack only the library and
  # headers, and the RAW bytes of the tarball must hold no ._ name. Only where bsdtar does this; GNU tar writes no AppleDouble entries and has nothing to test.
  if [ "$(uname -s)" = Darwin ]; then
    cp -R "$e_dest" "$work/emb-xattr"; chmod -R u+w "$work/emb-xattr"
    xattr -w com.cleat.selftest 1 "$work/emb-xattr/build/$plat/libwasmtime.a" "$work/emb-xattr/build/include/wasmtime.h" 2>/dev/null || xattr -w com.cleat.selftest 1 "$work/emb-xattr/build/$plat/libwasmtime.a"
    rc=0; out=$(run "$me" embed --from "$work/emb-xattr" --out "$work/emb-xattr-out" 2>&1) || rc=$?
    expect "embed of files that carry extended attributes packs no AppleDouble entry (rc=$rc)" "$([ "$rc" = 0 ] && ! gzip -dc "$work/emb-xattr-out/$plat.tar.gz" | LC_ALL=C grep -aq '/\._' && echo 0 || echo 1)"
  else
    echo "ok   (not run: only bsdtar on macOS writes AppleDouble entries; this host is $(uname -s))"
  fi
  mkdir -p "$work/emb-none"
  rc=0; out=$(run "$me" embed --from "$work/emb-none" --out "$work/emb-none-out" 2>&1) || rc=$?
  expect "embed on a directory that was never prepared is UNMEASURED, not a pass (rc=$rc, want 2)" "$([ "$rc" = 2 ] && echo 0 || echo 1)"

  if [ "$fails" -ne 0 ]; then echo "wasmtime-archive self-test: $fails case(s) FAILED" >&2; exit "$FINDING_STATUS"; fi
  echo "wasmtime-archive self-test: all cases passed"
}

case "${1:-}" in
  prepare) shift; prepare "$@" ;;
  embed) shift; embed "$@" ;;
  version) pin_version ;;
  self-test | --self-test) self_test ;;
  *) echo "usage: $0 prepare [--platforms P1,P2] [--dest DIR] [--cache DIR] | embed --out DIR [--from DIR] [--platforms P1,P2] | version | self-test" >&2; exit 2 ;;
esac
