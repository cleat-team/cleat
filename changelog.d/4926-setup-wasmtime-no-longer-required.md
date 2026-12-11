---
section: changed
---
- **On Go 1.27.5 the linker accepts wasmtime-go's bundled library, so `cleat setup-wasmtime` is no longer required (cleat#4926).** The command still
  works and remains idempotent; existing projects that ran it need no change. The end-to-end check reports the premise as gone instead of failing on
  it, and retirement is a separate decision.
