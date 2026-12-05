#!/usr/bin/env bash
# build.sh go|python   (cleat#4554) Builds the measurement guests into $TMPDIR/idlescale/wasm.
#
#   go     needs $TMPDIR/idlescale/bin/cleat (host build of ./cmd/cleat) and the worktree.
#   python needs $TMPDIR/idlescale/bin/cleat-linux and the cleat-py-toolchain:latest image, because
#          componentize-py cannot run on darwin (WORKSTREAM.md).
#
# Exit: 0 built, 1 a real build failure, 2 UNMEASURED (a toolchain is absent — a precondition, not a finding).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
I="${TMPDIR:-/tmp}/idlescale"; mkdir -p "$I"/{bin,wasm/go,wasm/py,py}

case "${1:-}" in
go)
  [ -x "$I/bin/cleat" ] || { echo "UNMEASURED: $I/bin/cleat absent (CGO_ENABLED=1 go build -o $I/bin/cleat ./cmd/cleat)" >&2; exit 2; }
  rm -rf "$I/wasm/go"; mkdir -p "$I/wasm/go"
  # The Go fixture is REUSED: testdata/updatelongwait already registers the "bump" update handler and
  # waits one hour in a single AwaitSignals, which is exactly the shape this harness measures (README).
  ( cd "$root" && "$I/bin/cleat" build --target go -o "$I/wasm/go" ./testdata/updatelongwait ) || {
    echo "FAILED: cleat build --target go failed for testdata/updatelongwait" >&2; exit 1; }
  find "$I/wasm/go" -name '*.wasm' -exec ls -l {} + || { echo "FAILED: no .wasm under $I/wasm/go" >&2; exit 1; }
  ;;
python)
  [ -x "$I/bin/cleat-linux" ] || { echo "UNMEASURED: $I/bin/cleat-linux absent (GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o $I/bin/cleat-linux ./cmd/cleat)" >&2; exit 2; }
  docker image inspect cleat-py-toolchain:latest >/dev/null 2>&1 || { echo "UNMEASURED: cleat-py-toolchain:latest absent; the Python guest cannot be built on darwin" >&2; exit 2; }
  cp "$here/guests/idle_updates.py.txt" "$I/py/idle_updates.py"; rm -rf "$I/py/out"
  name="cleat-cleat-4554-scale-report-pybuild-$RANDOM"
  trap 'docker rm -f -v "$name" >/dev/null 2>&1' EXIT INT TERM
  docker run --rm --name "$name" --platform linux/arm64 -v "$root":/src:ro \
    -v "$I/bin/cleat-linux":/usr/local/bin/cleat:ro -v "$I/py":/py -w /src \
    cleat-py-toolchain:latest cleat build --target python --entry /py/idle_updates.py:idle_updates -o /py/out 2>&1 | tail -30
  [ "${PIPESTATUS[0]}" = 0 ] || { echo "FAILED: python build failed" >&2; exit 1; }
  # One stable artifact path: IDLESCALE_PY_WASM (cleat/wasmtest/idle_wake_cost_test.go) defaults to exactly this.
  src=$(find "$I/py/out" -name '*.wasm' | head -1)
  [ -n "$src" ] || { echo "FAILED: no .wasm under $I/py/out" >&2; exit 1; }
  cp "$src" "$I/wasm/py/idle_updates.wasm"
  ls -l "$I/wasm/py/idle_updates.wasm"
  shasum -a 256 "$I/wasm/py/idle_updates.wasm"
  ;;
*) echo "usage: build.sh go|python" >&2; exit 2 ;;
esac
