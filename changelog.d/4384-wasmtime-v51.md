---
section: changed
---
- **The bundled wasmtime moved from 48.0.10 to 51.0.2, and the `wasmtime-go` module from v48 to v51 (cleat#4384).** Container images,
  release binaries and Homebrew-installed workers link the official wasmtime 51.0.2 C library, whose archives are digest-checked for all four
  platforms; a checkout prepares the same release with `make wasmtime-archive`. No behaviour changed: the Go API is identical, the default memory
  initialization is still copy-on-write, and the one Component Model C call that changed in 51 was ported. Compiling a large Go guest with
  `memory_init_cow` disabled already worked on the pinned 48.0.10 and keeps working; the abort the issue reports is specific to the 48.0.0 library
  that the `wasmtime-go` module ships, which cleat does not link.
