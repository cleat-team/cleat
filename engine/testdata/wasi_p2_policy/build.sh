#!/usr/bin/env bash
# Regenerates the checked-in components the WASI preview 2 policy tests read (cleat#1381). The .wasm files are committed so the tests need no
# toolchain; this script is the only way they are made and needs `wasm-tools`. Usage: ./build.sh
#
# WHERE THE WASI WIT COMES FROM: it is not written here and the tree vendors none. It is EXTRACTED from the real componentize-py build at
# tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm (which imports all 27 interfaces at @0.2.0) with `wasm-tools component wit
# --out-dir`, so the signatures a fixture is built against are the ones a shipped guest was built against, not a transcription. A fixture built
# for another minor rewrites the version in that extract.
#
#   refuse-<tag>.wasm        a component that only IMPORTS one name the policy must refuse. Nothing is linked for it: it is refused first.
#   trap-<what>-<ver>.wasm   a guest that CALLS a function the policy traps, at that version; it returns {"ok":true} if the call was not refused.
#   empty-fs-<ver>.wasm      a guest that calls wasi:filesystem/preopens get-directories and returns {"n":<directories it was given>}.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
SRC=../../../tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm
WIT0=$(mktemp -d)
trap 'rm -rf "$WIT0"' EXIT
wasm-tools component wit "$SRC" --out-dir "$WIT0" >/dev/null

# refuse-*: `(import "<name>" (instance))`, component text. A name with no @version, one at a later generation, an unknown interface and wasi:http.
refuse() { # tag name
  printf '(component (import "%s" (instance)))\n' "$2" > "$WIT0/r.wat"
  wasm-tools parse "$WIT0/r.wat" -o "refuse-$1.wasm"
}
refuse foo-bar          "wasi:foo/bar@0.2.0"
refuse http-types       "wasi:http/types@0.2.0"
refuse gen3-clock       "wasi:clocks/monotonic-clock@0.3.0"
refuse noversion-clock  "wasi:clocks/wall-clock"

# embed <tag> <ver> <wit imports> <core.wat>
build() {
  local tag=$1 ver=$2 imports=$3 core=$4 work
  work=$(mktemp -d)
  mkdir -p "$work/wit/deps"
  for f in io cli clocks filesystem sockets random; do sed "s/@0\.2\.0/@$ver/g" "$WIT0/deps/$f.wit" > "$work/wit/deps/$f.wit"; done
  cat > "$work/wit/world.wit" <<WIT
package test:p2policy;
world probe {
$imports
  variant run-outcome { completed(string), suspended, failed(string) }
  export run: func(args: string) -> run-outcome;
  export run-deferred: func() -> u32;
}
WIT
  wasm-tools component embed "$work/wit" "$core" --world probe -o "$work/core.wasm"
  wasm-tools component new "$work/core.wasm" -o "$tag.wasm"
  rm -rf "$work"
  echo "$tag.wasm: $(wc -c < "$tag.wasm") bytes, imports: $(wasm-tools component wit "$tag.wasm" | grep -oE 'import wasi:[a-z/-]+@[0-9.]+' | tr '\n' ' ')"
}

# core(<import module> <import func> <import params/result> <call>)
core() {
  sed -e "s|@MODULE@|$1|" -e "s|@FUNC@|$2|" -e "s|@SIG@|$3|" -e "s|@CALL@|$4|" trap.wat.tmpl > "$WIT0/core.wat"
  echo "$WIT0/core.wat"
}
for V in 0.2.0 0.2.6; do
  build "trap-tcp-$V" "$V" "  import wasi:sockets/tcp-create-socket@$V;" \
    "$(core "wasi:sockets/tcp-create-socket@$V" create-tcp-socket '(param i32 i32)' "(call \$f (i32.const 0) (i32.const 64))")"
done
build trap-udp-0.2.6 0.2.6 "  import wasi:sockets/udp-create-socket@0.2.6;" \
  "$(core wasi:sockets/udp-create-socket@0.2.6 create-udp-socket '(param i32 i32)' "(call \$f (i32.const 0) (i32.const 64))")"
build trap-network-0.2.6 0.2.6 "  import wasi:sockets/instance-network@0.2.6;" \
  "$(core wasi:sockets/instance-network@0.2.6 instance-network '(result i32)' "(drop (call \$f))")"
for V in 0.2.0 0.2.6; do
  build "empty-fs-$V" "$V" "  import wasi:filesystem/preopens@$V;" \
    "$(sed -e "s|@MODULE@|wasi:filesystem/preopens@$V|" -e 's|@FUNC@|get-directories|' fs.wat.tmpl > "$WIT0/fs$V.wat"; echo "$WIT0/fs$V.wat")"
done
