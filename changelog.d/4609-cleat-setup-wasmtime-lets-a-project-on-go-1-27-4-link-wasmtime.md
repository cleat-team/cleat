---
section: added
---
- **`cleat setup-wasmtime` (cleat#4609).** On Go 1.27.4 or newer, a project that imports cleat's test packages could not link the wasmtime library the wasmtime-go module ships. In a release `cleat`, `cleat setup-wasmtime` writes the library cleat itself builds against to a per-user cache and points the project's `go.work` at it; it downloads no library and needs no `objcopy` (it still fetches the wasmtime-go module's Go sources through `go` if they are not in the module cache), and `--check` reports whether a project is set up. A `cleat` built from source, or installed with `go install`, does not carry the library and says so; for `go install ...@version` keep using `GOTOOLCHAIN=go1.27.3`.
