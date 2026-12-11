---
section: upgrade
---
- **`cleat setup-wasmtime` no longer writes anything; only `--check` remains (cleat#4926, cleat#4928).** The command wrote the wasmtime library a
  release cleat carries into a per-user cache and pointed a project's `go.work` at it, because Go 1.27.4's linker rejected the library the
  wasmtime-go module ships (`disallowed LTO section`). Go 1.27.4 was the last toolchain that needed it: Go 1.27.5 links that library, and 1.27.4
  and earlier are out of support. A bare `cleat setup-wasmtime` now exits 2 with a message naming `--check`, and `--force` was removed; drop the
  command from any script that runs it. `cleat setup-wasmtime --check` behaves as before (0 set up or nothing to set up, 1 not set up, 2 the
  check could not run), and a project an earlier cleat set up keeps working. `cleat init` no longer prints a line telling you to run it.
