#!/usr/bin/env bash
# Regenerates the checked-in component the guest-stderr budget tests read (cleat#5301). The .wasm is committed so the tests need no toolchain;
# this script is the only way it is made and needs `wasm-tools`. Usage: ./build.sh
#
# stderr-0.2.0.wasm is a guest that writes 20 x 1000 bytes of the pattern 0123456789 to wasi:cli/stderr and returns {"ok":true}. It lives in
# its own directory so that ../wasi_p2_policy/build.sh cannot rewrite it. The WASI WIT is extracted from the same shipped componentize-py build
# the policy fixtures use, for the reason that script gives.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
SRC=../../../tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
WIT0="$WORK/extract"
wasm-tools component wit "$SRC" --out-dir "$WIT0" >/dev/null
mkdir -p "$WORK/wit/deps"
for f in io cli; do cp "$WIT0/deps/$f.wit" "$WORK/wit/deps/$f.wit"; done
cat > "$WORK/wit/world.wit" <<WIT
package test:guest-stderr;
world probe {
  import wasi:cli/stderr@0.2.0;
  import wasi:io/streams@0.2.0;
  variant run-outcome { completed(string), suspended, failed(string) }
  export run: func(args: string) -> run-outcome;
  export run-deferred: func() -> u32;
}
WIT
wasm-tools parse stderr.wat -o "$WORK/core.wasm"
wasm-tools component embed "$WORK/wit" "$WORK/core.wasm" --world probe -o "$WORK/core-embedded.wasm"
wasm-tools component new "$WORK/core-embedded.wasm" -o stderr-0.2.0.wasm
echo "stderr-0.2.0.wasm: $(wc -c < stderr-0.2.0.wasm) bytes, imports: $(wasm-tools component wit stderr-0.2.0.wasm | grep -oE 'import wasi:[a-z/-]+@[0-9.]+' | tr '\n' ' ')"
