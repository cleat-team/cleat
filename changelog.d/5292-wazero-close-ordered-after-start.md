---
section: fixed
---
- **On the wazero path (the no-backend engine behind `cleat run`, `cleatctl replay`/`debug` and `cleat-bench`), closing a module and calling an export are now ordered after a still-running `_start` (cleat#5292).** A Go guest's `_start` outlasts `InitModule`'s grace, and the executor's deferred `mod.Close` then wrote wazero's module state while the guest read it, and `CallExportWithSuspend` read and grew the module's memory beside a guest `memory.grow`; `go test -race` reported both. The close is now handed to the `_start` goroutine, an export waits for `_start` to return (or for its ctx), and `Runtime.Close` waits for live `_start`s, bounded by its ctx. The worker, which runs on wasmtime, is unaffected.
