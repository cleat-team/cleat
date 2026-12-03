#!/usr/bin/env bash
# build.sh go|python   (cleat#4395) Builds the measurement guests into $TMPDIR/gml/wasm. Needs $TMPDIR/gml/bin/cleat (host) and, for python,
# $TMPDIR/gml/bin/cleat-linux and the cleat-py-toolchain:latest image. Exit 0 built, 1 refused, 2 UNMEASURED (a precondition is absent).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); root=$(cd "$here/../.." && pwd)
G="${TMPDIR:-/tmp}/gml"; mkdir -p "$G"/{bin,src,wasm,py}
case "${1:-}" in
go)
  [ -x "$G/bin/cleat" ] || { echo "UNMEASURED: $G/bin/cleat absent (GOWORK=off CGO_ENABLED=0 go build -o $G/bin/cleat ./cmd/cleat)" >&2; exit 2; }
  mkdir -p "$G/src/hello"; cp "$root/testdata/hello/hello.go" "$G/src/hello/hello.go"
  for n in idleheld longhist; do mkdir -p "$G/src/$n"; cp "$here/guests/$n/main.go.txt" "$G/src/$n/main.go"; done
  for n in hello idleheld longhist; do
    d="$G/src/$n"; sed -e "s#GUESTNAME#$n#" -e "s#WORKTREE#$root#" "$here/guest.go.mod.txt" > "$d/go.mod"
    cp "$root/examples/go.sum" "$d/go.sum"
    ( cd "$d" && GOWORK=off go mod tidy >"$G/tidy-$n.log" 2>&1 ) || { tail -20 "$G/tidy-$n.log" >&2; echo "REFUSED: go mod tidy failed for $n" >&2; exit 1; }
    ( cd "$d" && GOWORK=off "$G/bin/cleat" build --target go -o "$G/wasm/$n" . >"$G/build-$n.log" 2>&1 ) || { tail -20 "$G/build-$n.log" >&2; echo "REFUSED: build failed for $n" >&2; exit 1; }
    find "$G/wasm/$n" -name "*.wasm" -exec ls -l {} +
  done ;;
python)
  [ -x "$G/bin/cleat-linux" ] || { echo "UNMEASURED: $G/bin/cleat-linux absent" >&2; exit 2; }
  docker image inspect cleat-py-toolchain:latest >/dev/null 2>&1 || { echo "UNMEASURED: cleat-py-toolchain:latest absent; heldpy rows cannot be built" >&2; exit 2; }
  cp "$here/guests/heldpy/heldpy.py.txt" "$G/py/heldpy.py"; rm -rf "$G/py/out"
  name="cleat-cleat-4395-gomemlimit-mixed-load-measurement-pybuild-$RANDOM"
  trap 'docker rm -f -v "$name" >/dev/null 2>&1' EXIT INT TERM
  docker run --rm --name "$name" --platform linux/arm64 -v "$root":/src:ro -v "$G/bin/cleat-linux":/usr/local/bin/cleat:ro -v "$G/py":/py -w /src \
    cleat-py-toolchain:latest cleat build --target python --entry /py/heldpy.py:heldpy -o /py/out 2>&1 | tail -30
  [ "${PIPESTATUS[0]}" = 0 ] || { echo "UNMEASURED: python build failed or was refused" >&2; exit 2; }
  find "$G/py/out" -type f | head ;;
*) echo "usage: build.sh go|python" >&2; exit 2 ;;
esac
