# Vendored wasmtime C headers

These are the C headers from the pinned wasmtime release archive (see
`scripts/wasmtime-archive.pins`), copied verbatim. They are **not** maintained
here: `scripts/wasmtime-archive.sh prepare` copies the archive's headers over
the wasmtime-go module's `build/include` skeleton in `.wasmtime/wasmtime-go`,
which `go.work` replaces the module with, and `wasmtime_headers_test.go` diffs
this tree against that prepared copy and fails on any divergence. So a version
bump in either place that is not accompanied by re-copying these files is a red
test rather than a silent header/library skew.

## Why they are vendored

`engine/component_cgo.go` calls wasmtime's Component Model C API directly.

This was originally because wasmtime-go v44 exposed no Go binding for it: the
module shipped exactly one component-related Go file,
`config_feat_component_model.go`, a config flag and nothing more, so types like
`wasmtime_component_val_t` were reachable only from C.

**That reason expired at v48, and the vendoring outlived it.** wasmtime-go v48
ships real Component Model bindings — `component.go`, `component_linker.go`,
`component_instance.go`, `component_type.go`, `component_valtype.go` and their
tests (`ls $(go list -m -f '{{.Dir}}' github.com/bytecodealliance/wasmtime-go/v51)
| grep component`). The headers are still vendored here because the v44→v48 bump
was a security upgrade off an end-of-life branch and deliberately changed nothing
else; porting `component_cgo.go` onto the native bindings would delete this
directory and the drift test guarding it, and is tracked as follow-up rather than
done here. Do not cite the "no Go binding" reason above as current.

cgo therefore needs an `-I` to these headers, and there is no way to point one at
another module: `${SRCDIR}` in a `#cgo` directive expands to the directory of the
file containing it, never to an imported module's directory, and the module cache
path varies with `GOMODCACHE`. That left the native component path behind the
`wasmtime_component_cgo` build tag, which **no build, CI job, Makefile or
Dockerfile set** — so every build got the stub, and every Component Model guest
(i.e. every Python workflow) fell through to the hand-rolled decomposition path,
where it does not instantiate. See IMPROVEMENT-PLAN.md §2.72 and §1.5/§2.28.

Vendoring is what makes `-I${SRCDIR}/wasmtimeinc` expressible, so a plain
`go build ./...` — and anything embedding the engine as a library, which
`cleat/embedded` exists to support — carries the component path with no flags to
remember.

## Scope

C headers only (48 files). The `.hh` C++ headers in the upstream directory are
not used by any cgo file here and are deliberately not copied; verified by
building and running the component path against this tree alone.

No `.a`/`.dylib` is vendored. Linking against `libwasmtime` already works through
wasmtime-go's own `#cgo LDFLAGS` in `ffi.go`, which is combined at final link
time — which is also why these headers must stay in lockstep with the module
version, and why the drift test exists.

## Upstream

Apache-2.0 WITH LLVM-exception; each file carries its own upstream header. See
https://github.com/bytecodealliance/wasmtime.

## Updating

Run `make wasmtime-archive` first. Under `go.work`'s replace, `go list -m`
resolves `github.com/bytecodealliance/wasmtime-go/v51` to the prepared copy in
`.wasmtime/wasmtime-go`, whose `build/include` holds the pinned archive's
headers (including its version defines, which differ from the Go module tag's).
Copy from there, not from the module cache:

    WTDIR=$(go list -m -f '{{.Dir}}' github.com/bytecodealliance/wasmtime-go/v51)
    rm -rf engine/wasmtimeinc/*.h engine/wasmtimeinc/wasmtime
    (cd "$WTDIR/build/include" && find . -name '*.h' | while read -r f; do
        mkdir -p "$OLDPWD/engine/wasmtimeinc/$(dirname "$f")"
        cp "$f" "$OLDPWD/engine/wasmtimeinc/$f"
    done)
    chmod -R u+w engine/wasmtimeinc
