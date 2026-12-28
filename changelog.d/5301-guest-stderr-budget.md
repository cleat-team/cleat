---
section: fixed
---
- **A guest's stderr was written to the worker's stderr with no limit (cleat#5301).** Both module paths, a core module writing to fd 2 and a component writing to `wasi:cli/stderr`, used wasmtime's inherit-stderr, so one guest could write as many bytes as it liked to the host. Each execution attempt now keeps the first 64 KiB (`DefaultWasmtimeGuestStderrBytes`), then writes one marker line of the host's own saying how many bytes were kept and drops the rest. Output under the budget is unchanged byte for byte. The budget is per execution attempt, not per run id: a suspension and resume, a replay or a retry starts a new store and a new budget.
